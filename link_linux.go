package ble

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// minWrite is the longest value that fits in the smallest packet.
const minWrite = 20

// disconnectDelay is how long to wait for BlueZ to announce a disconnect after a request fails. It took 0.1
// seconds in testing.
const disconnectDelay = 500 * time.Millisecond

// bluezLink is the connBackend for Linux.
type bluezLink struct {
	b    *bluez
	path dbus.ObjectPath
	// busy holds a token from the start of a request until its reply, even if the caller is gone.
	busy chan struct{}
	done chan struct{}

	// These are protected by b.mu.
	err      error // set when done is closed
	pairing  bool  // whether the agent was asked for a code
	maxWrite int
	subs     map[dbus.ObjectPath]*bluezSub // by characteristic
}

type bluezSub struct {
	value func([]byte)
	// reading is whether a read of the characteristic is in progress, and held the values received
	// since it started. BlueZ also announces the value that was read, and sends that first.
	reading bool
	held    [][]byte
}

// end ends a connection. b.mu must be held.
func (l *bluezLink) end(err error) {
	if l == nil || l.err != nil {
		return
	}
	if l.pairing && err == ErrDisconnected && !l.b.objects[l.path].bool(deviceIface, "Paired") {
		err = fmt.Errorf("%w: %w", ErrPairingFailed, err) // BlueZ doesn't say why the device disconnected.
	}
	l.err = err
	for _, s := range l.subs {
		s.release()
	}
	delete(l.b.links, l.path)
	close(l.done)
}

// receive handles a new value of a characteristic. b.mu must be held.
func (l *bluezLink) receive(path dbus.ObjectPath, v []byte) {
	if l == nil || l.subs[path] == nil {
		return
	}
	s := l.subs[path]
	v = slices.Clone(v)
	if s.reading {
		s.held = append(s.held, v)
		return
	}
	s.value(v)
}

func (s *bluezSub) release() {
	for _, v := range s.held {
		s.value(v)
	}
	s.held, s.reading = nil, false
}

// do starts a request once the last one has its reply, and waits for its reply. finish is called
// with the reply. If ctx ended first, it is called with abandoned set, perhaps for a second time, and must
// undo the request.
func (l *bluezLink) do(ctx context.Context, start func() *dbus.Call, finish func(call *dbus.Call, abandoned bool) error) error {
	select {
	case l.busy <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-l.done:
		return l.Err()
	}
	call := start()
	abandoned := make(chan struct{})
	result := make(chan error) // Either the caller receives from it or abandoned is closed.
	go func() {
		defer func() { <-l.busy }()
		<-call.Done
		select {
		case <-abandoned:
			_ = finish(call, true) // The caller has ctx's error.
			return
		default:
		}
		err := finish(call, false)
		select {
		case result <- err:
		case <-abandoned:
			_ = finish(call, true) // The caller has ctx's error.
		}
	}()
	select {
	case err := <-result:
		if err == ATTUnlikelyError {
			return l.unlikelyError(ctx)
		}
		return err
	case <-ctx.Done():
		close(abandoned)
		return ctx.Err()
	case <-l.done:
		close(abandoned)
		return l.Err()
	}
}

// unlikelyError returns the reason for an ATTUnlikelyError. BlueZ also reports it for requests that a
// disconnect ended, before it announces the disconnect.
func (l *bluezLink) unlikelyError(ctx context.Context) error {
	select {
	case <-l.done:
		return l.Err()
	case <-time.After(disconnectDelay):
	case <-ctx.Done():
	}
	return ATTUnlikelyError
}

// children returns the paths of the objects below parent with an interface, in the device's order, once
// BlueZ has discovered the services.
func (l *bluezLink) children(ctx context.Context, parent dbus.ObjectPath, iface string, uuids []UUID, add func(dbus.ObjectPath, object, UUID)) error {
	err := l.b.wait(ctx, func() (bool, error) {
		if l.err != nil {
			return false, l.err
		}
		if !l.b.objects[l.path].bool(deviceIface, "ServicesResolved") {
			return false, nil
		}
		var paths []dbus.ObjectPath
		for p, o := range l.b.objects {
			if o[iface] != nil && strings.HasPrefix(string(p), string(parent)+"/") {
				paths = append(paths, p)
			}
		}
		slices.Sort(paths) // The names end with the handle, in hexadecimal.
		for _, p := range paths {
			u, err := ParseUUID(l.b.objects[p].string(iface, "UUID"))
			if err == nil && (len(uuids) == 0 || slices.Contains(uuids, u)) {
				add(p, l.b.objects[p], u)
			}
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	return l.loadMaxWrite(ctx)
}

func (l *bluezLink) Services(ctx context.Context, uuids []UUID) ([]gattService, error) {
	var found []gattService
	err := l.children(ctx, l.path, serviceIface, uuids, func(p dbus.ObjectPath, _ object, u UUID) {
		found = append(found, gattService{u, p})
	})
	return found, err
}

// characteristicFlags are BlueZ's names for the properties. It has more flags, which describe
// permissions.
var characteristicFlags = map[string]Properties{
	"broadcast":                   PropertyBroadcast,
	"read":                        PropertyRead,
	"write-without-response":      PropertyWriteWithoutResponse,
	"write":                       PropertyWrite,
	"notify":                      PropertyNotify,
	"indicate":                    PropertyIndicate,
	"authenticated-signed-writes": PropertySignedWrite,
	"extended-properties":         PropertyExtended,
}

func (l *bluezLink) Characteristics(ctx context.Context, s gattService, uuids []UUID) ([]gattCharacteristic, error) {
	var found []gattCharacteristic
	err := l.children(ctx, s.handle.(dbus.ObjectPath), charIface, uuids, func(p dbus.ObjectPath, o object, u UUID) {
		c := gattCharacteristic{uuid: u, handle: p}
		flags, _ := o[charIface]["Flags"].Value().([]string)
		for _, f := range flags {
			c.properties |= characteristicFlags[f]
		}
		found = append(found, c)
	})
	return found, err
}

func (l *bluezLink) Read(ctx context.Context, c gattCharacteristic) ([]byte, error) {
	path := c.handle.(dbus.ObjectPath)
	var value []byte
	err := l.do(ctx, func() *dbus.Call {
		l.b.mu.Lock()
		if s := l.subs[path]; s != nil {
			s.reading = true
		}
		l.b.mu.Unlock()
		return l.b.goCall(path, charIface+".ReadValue", map[string]dbus.Variant{})
	}, func(call *dbus.Call, abandoned bool) error {
		var v []byte
		err := call.Store(&v)
		l.b.mu.Lock()
		if s := l.subs[path]; s != nil {
			if err == nil {
				for i, held := range slices.Backward(s.held) {
					if bytes.Equal(held, v) {
						s.held = slices.Delete(s.held, i, i+1)
						break
					}
				}
			}
			s.release()
		}
		l.b.mu.Unlock()
		if !abandoned {
			value = v
		}
		return bluezError(err)
	})
	if err != nil {
		return nil, err
	}
	return value, nil
}

func (l *bluezLink) writeCall(c gattCharacteristic, p []byte, kind string) *dbus.Call {
	if p == nil {
		p = []byte{}
	}
	return l.b.goCall(c.handle.(dbus.ObjectPath), charIface+".WriteValue", p, map[string]dbus.Variant{"type": dbus.MakeVariant(kind)})
}

func (l *bluezLink) Write(ctx context.Context, c gattCharacteristic, p []byte) error {
	return l.do(ctx, func() *dbus.Call { return l.writeCall(c, p, "request") }, func(call *dbus.Call, _ bool) error {
		return bluezError(call.Err)
	})
}

func (l *bluezLink) WriteWithoutResponse(ctx context.Context, c gattCharacteristic, p []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// BlueZ replies when it has queued the value. Waiting for that even if ctx ends is brief, and an
	// error then always means that the value wasn't sent.
	call := l.writeCall(c, p, "command")
	select {
	case <-call.Done:
		return bluezError(call.Err)
	case <-l.done:
		return l.Err()
	}
}

func (l *bluezLink) Subscribe(ctx context.Context, c gattCharacteristic, value func([]byte)) error {
	path := c.handle.(dbus.ObjectPath)
	return l.do(ctx, func() *dbus.Call {
		l.b.mu.Lock()
		if l.err == nil {
			l.subs[path] = &bluezSub{value: value}
		}
		l.b.mu.Unlock()
		return l.b.goCall(path, charIface+".StartNotify")
	}, func(call *dbus.Call, abandoned bool) error {
		if abandoned && call.Err == nil {
			l.stopNotify(path)
		}
		if abandoned || call.Err != nil {
			l.b.mu.Lock()
			delete(l.subs, path)
			l.b.mu.Unlock()
		}
		return bluezError(call.Err)
	})
}

// stopNotify ends a subscription without reporting an error, which means that it ended already.
func (l *bluezLink) stopNotify(path dbus.ObjectPath) {
	ctx, cancel := context.WithTimeout(context.Background(), bluezCallLimit)
	defer cancel()
	_ = l.b.call(ctx, path, charIface+".StopNotify").Err
}

func (l *bluezLink) Unsubscribe(ctx context.Context, c gattCharacteristic) error {
	path := c.handle.(dbus.ObjectPath)
	return l.do(ctx, func() *dbus.Call {
		return l.b.goCall(path, charIface+".StopNotify")
	}, func(call *dbus.Call, _ bool) error {
		if call.Err == nil {
			l.b.mu.Lock()
			delete(l.subs, path)
			l.b.mu.Unlock()
		}
		return bluezError(call.Err)
	})
}

func (l *bluezLink) MaxWriteWithoutResponse() int {
	l.b.mu.Lock()
	defer l.b.mu.Unlock()
	return max(l.maxWrite, minWrite)
}

// loadMaxWrite asks BlueZ for the packet size, which it has on each characteristic. BlueZ doesn't announce it
// for a device whose services it already knew.
func (l *bluezLink) loadMaxWrite(ctx context.Context) error {
	var char dbus.ObjectPath
	l.b.mu.Lock()
	known := l.maxWrite > 0
	for p, o := range l.b.objects {
		if o[charIface] != nil && devicePath(p) == l.path {
			char = p
			break
		}
	}
	l.b.mu.Unlock()
	if known || char == "" {
		return nil
	}
	var mtu uint16
	if err := l.b.call(ctx, char, propsIface+".Get", charIface, "MTU").Store(&mtu); err != nil {
		return ctx.Err() // Old versions of BlueZ don't have it.
	}
	l.b.mu.Lock()
	defer l.b.mu.Unlock()
	l.maxWrite = min(max(int(mtu)-3, minWrite), maxValueLen)
	return nil
}

func (l *bluezLink) Done() <-chan struct{} { return l.done }

func (l *bluezLink) Err() error {
	l.b.mu.Lock()
	defer l.b.mu.Unlock()
	return l.err
}

func (l *bluezLink) Close() error {
	l.b.mu.Lock()
	subs := make([]dbus.ObjectPath, 0, len(l.subs))
	for path := range l.subs {
		subs = append(subs, path)
	}
	connected := l.err == nil
	l.b.mu.Unlock()
	// BlueZ keeps subscriptions of a device that disconnects, and refuses a second one after it is
	// connected again.
	calls := make([]*dbus.Call, 0, len(subs))
	for _, path := range subs {
		calls = append(calls, l.b.goCall(path, charIface+".StopNotify"))
	}
	limit := time.After(bluezCallLimit)
	if connected {
		l.b.disconnect(l.path)
		select {
		case <-l.done:
		case <-limit:
			l.b.mu.Lock()
			l.end(os.ErrClosed)
			l.b.mu.Unlock()
		}
	}
	for _, call := range calls {
		select {
		case <-call.Done:
		case <-limit:
			return nil
		}
	}
	return nil
}
