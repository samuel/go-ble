package ble

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/ebitengine/purego/objc"
)

const (
	// disconnectTimeout and cancelTimeout bound waiting for CoreBluetooth to report the end of a
	// connection or of an attempt.
	disconnectTimeout = 5 * time.Second
	cancelTimeout     = time.Second
	// settleTime is how long a peripheral isn't used after that. CoreBluetooth reports the end up to
	// about 30 ms before the system is done. An attempt started in between can get only the slow
	// background scan, which can take over 30 s, or never be reported on if it is canceled.
	settleTime = 100 * time.Millisecond
)

// CBManagerState and CBManagerAuthorization values.
const (
	stateUnsupported  = 2
	stateUnauthorized = 3
	statePoweredOff   = 4
	statePoweredOn    = 5

	authorizationNotDetermined = 0
)

// central is an adapterBackend for a CBCentralManager.
//
// CoreBluetooth objects are used, and state and the fields below it accessed, only on q. Delegate methods run
// there, and everything else goes through q.do.
type central struct {
	q        queue
	delegate objc.ID
	manager  objc.ID
	// ending counts canceled connection attempts that are being cleaned up.
	ending sync.WaitGroup

	state int
	// changed is closed and replaced when state changes.
	changed chan struct{}
	scan    *centralScan
	// links has the peripherals that are connected, connecting, or disconnecting.
	links map[objc.ID]*link
}

type centralScan struct {
	found  func(Advertisement)
	failed chan error
}

// centrals finds the central for a delegate object. All of them share a class, whose methods are Go
// functions without a receiver.
var centrals struct {
	sync.RWMutex
	m map[objc.ID]*central
}

func openBackend(ctx context.Context, _ Config) (adapterBackend, error) {
	if err := load(); err != nil {
		return nil, err
	}
	c := &central{q: sharedQueue(), changed: make(chan struct{}), links: make(map[objc.ID]*link)}
	c.q.do(func() {
		c.delegate = send(objc.ID(delegateClass), "new")
		centrals.Lock()
		if centrals.m == nil {
			centrals.m = make(map[objc.ID]*central)
		}
		centrals.m[c.delegate] = c
		centrals.Unlock()
		c.manager = send(send(class("CBCentralManager"), "alloc"), "initWithDelegate:queue:", c.delegate, uintptr(c.q))
	})
	for {
		var changed chan struct{}
		var err error
		ready := false
		c.q.do(func() {
			changed = c.changed
			ready = c.state == statePoweredOn
			err = c.stateErr()
		})
		if ready {
			return c, nil
		}
		if err == nil {
			select {
			case <-changed:
				continue
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		_ = c.Close() // err is the reason
		return nil, err
	}
}

// stateErr returns why the manager can't be used, or nil if it can or its state isn't known yet. It
// runs on q.
func (c *central) stateErr() error {
	switch c.state {
	case stateUnsupported:
		return ErrUnsupported
	case stateUnauthorized:
		if get[int](class("CBCentralManager"), "authorization") == authorizationNotDetermined {
			return nil // The user hasn't answered yet.
		}
		return ErrNotAuthorized
	case statePoweredOff:
		return ErrPoweredOff
	default:
		return nil
	}
}

// ready returns an error unless the manager can take commands. It runs on q.
func (c *central) ready() error {
	if c.state == statePoweredOn {
		return nil
	}
	if err := c.stateErr(); err != nil {
		return err
	}
	return errors.New("adapter is resetting")
}

func (c *central) didUpdateState(state int) {
	c.state = state
	close(c.changed)
	c.changed = make(chan struct{})
	err := c.ready()
	if err == nil {
		return
	}
	if c.scan != nil {
		c.scan.failed <- err
		c.scan = nil
	}
	// The system disconnects everything, and doesn't always report it.
	for _, l := range c.links {
		l.ended(fmt.Errorf("%w: %w", ErrDisconnected, err))
	}
}

func (c *central) Close() error {
	c.ending.Wait()
	c.q.do(func() {
		send(c.manager, "setDelegate:", objc.ID(0))
		centrals.Lock()
		delete(centrals.m, c.delegate)
		centrals.Unlock()
		send(c.manager, "release")
		send(c.delegate, "release")
	})
	return nil
}

func (c *central) Scan(ctx context.Context, services []UUID, found func(Advertisement)) error {
	s := &centralScan{found: found, failed: make(chan error, 1)}
	var err error
	c.q.do(func() {
		if err = c.ready(); err != nil {
			return
		}
		c.scan = s
		// Without duplicates, a device is reported only once and its signal strength never changes.
		options := send(class("NSDictionary"), "dictionaryWithObject:forKey:",
			send(class("NSNumber"), "numberWithBool:", true), optionAllowDuplicates)
		send(c.manager, "scanForPeripheralsWithServices:options:", cbUUIDs(services), options)
	})
	if err != nil {
		return err
	}
	select {
	case err = <-s.failed:
	case <-ctx.Done():
		err = ctx.Err()
	}
	c.q.do(func() {
		c.scan = nil
		if c.state == statePoweredOn {
			send(c.manager, "stopScan")
		}
	})
	return err
}

func (c *central) didDiscover(p, data objc.ID, rssi int) {
	if c.scan == nil {
		return
	}
	value := func(key objc.ID) objc.ID { return send(data, "objectForKey:", key) }
	ad := Advertisement{
		ID:          peripheralID(p),
		LocalName:   goString(value(keyLocalName)),
		Services:    append(goUUIDs(value(keyServices)), goUUIDs(value(keyOverflowServices))...),
		RSSI:        rssi,
		Connectable: true,
	}
	if ad.LocalName == "" {
		ad.LocalName = goString(send(p, "name")) // from an earlier advertisement or connection
	}
	if b := goBytes(value(keyManufacturerData)); len(b) >= 2 {
		ad.ManufacturerData = []ManufacturerData{{Company: uint16(b[0]) | uint16(b[1])<<8, Data: b[2:]}}
	}
	if services := value(keyServiceData); services != 0 {
		for _, u := range goSlice(send(services, "allKeys")) {
			ad.ServiceData = append(ad.ServiceData, ServiceData{Service: goUUID(u), Data: goBytes(send(services, "objectForKey:", u))})
		}
	}
	if v := value(keyConnectable); v != 0 {
		ad.Connectable = get[bool](v, "boolValue")
	}
	c.scan.found(ad)
}

func (c *central) Connect(ctx context.Context, id DeviceID) (connBackend, error) {
	u, ok := id.UUID()
	if !ok {
		return nil, fmt.Errorf("%w: macOS identifies devices by UUID, not address", ErrNotFound)
	}
	for {
		var l, previous *link
		var err error
		c.q.do(func() {
			if err = c.ready(); err != nil {
				return
			}
			nsUUID := send(send(send(class("NSUUID"), "alloc"), "initWithUUIDString:", nsString(u.String())), "autorelease")
			found := goSlice(send(c.manager, "retrievePeripheralsWithIdentifiers:", send(class("NSArray"), "arrayWithObject:", nsUUID)))
			if len(found) == 0 {
				err = ErrNotFound
				return
			}
			p := found[0]
			if previous = c.links[p]; previous != nil {
				return
			}
			l = newLink(c, send(p, "retain"))
			c.links[p] = l
			send(p, "setDelegate:", c.delegate)
			send(c.manager, "connectPeripheral:options:", p, objc.ID(0))
		})
		switch {
		case err != nil:
			return nil, err
		case previous != nil:
			// A canceled attempt is still ending. Its callbacks would look like this one's.
			select {
			case <-previous.released:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		select {
		case <-l.connected:
			return l, nil
		case <-l.done:
			err = l.err
			l.disconnect()
			return nil, err
		case <-ctx.Done():
			c.ending.Go(l.disconnect)
			return nil, ctx.Err()
		}
	}
}

// link is a connBackend for a CBPeripheral. Its fields are accessed only on c.q, apart from the
// channels, and err once done is closed.
type link struct {
	c *central
	p objc.ID

	connected chan struct{}
	// done is closed when the connection ends or the attempt fails, and gone when CoreBluetooth has
	// nothing more to report about it. released is closed when p can be used by another link.
	done, gone, released chan struct{}
	isUp, isDone, isGone bool
	err                  error

	// calls has the calls waiting for a delegate method. A canceled call stays until its result
	// arrives.
	calls map[callKey]*call
	// writable is closed and replaced when the peripheral can take more writes without response.
	writable chan struct{}
	// values has the function for each subscribed characteristic.
	values map[objc.ID]func([]byte)
	// kept has the services and characteristics to release.
	kept     map[objc.ID]bool
	maxWrite int
}

// callKey identifies the result of a call: the delegate method, and the object it is about.
type callKey struct {
	kind   callKind
	object objc.ID
}

type callKind int

const (
	callServices callKind = iota
	callCharacteristics
	callRead
	callWrite
	callNotify
)

type call struct {
	finished chan struct{}
	err      error
	value    []byte
	// undo runs on q if the call succeeds after it was canceled.
	undo func()
}

func newLink(c *central, p objc.ID) *link {
	return &link{
		c: c, p: p,
		connected: make(chan struct{}), done: make(chan struct{}), gone: make(chan struct{}), released: make(chan struct{}),
		calls:    make(map[callKey]*call),
		writable: make(chan struct{}),
		values:   make(map[objc.ID]func([]byte)),
		kept:     make(map[objc.ID]bool),
	}
}

// didConnect, end, and ended run on q.

func (l *link) didConnect() {
	if !l.isUp && !l.isDone {
		l.isUp = true
		l.updateMaxWrite()
		close(l.connected)
	}
}

// end stops everything waiting on the link.
func (l *link) end(err error) {
	if !l.isDone {
		l.isDone = true
		l.err = err
		clear(l.values)
		close(l.done)
	}
}

// ended is called when CoreBluetooth reports that the link is gone.
func (l *link) ended(err error) {
	l.end(err)
	if !l.isGone {
		l.isGone = true
		close(l.gone)
	}
}

// disconnect ends the link, waits for CoreBluetooth to confirm, and releases its objects.
func (l *link) disconnect() {
	canceled := false
	limit := cancelTimeout
	l.c.q.do(func() {
		if l.isGone {
			return
		}
		canceled = true
		if l.isUp {
			limit = disconnectTimeout
		}
		send(l.c.manager, "cancelPeripheralConnection:", l.p)
	})
	if canceled {
		timeout := time.NewTimer(limit)
		defer timeout.Stop()
		select {
		case <-l.gone:
		case <-timeout.C:
		}
		time.Sleep(settleTime)
	}
	l.c.q.do(func() {
		l.ended(os.ErrClosed)
		send(l.p, "setDelegate:", objc.ID(0))
		for id := range l.kept {
			send(id, "release")
		}
		delete(l.c.links, l.p)
		send(l.p, "release")
		close(l.released)
	})
}

func (l *link) Close() error {
	l.disconnect()
	return nil
}

func (l *link) Done() <-chan struct{} { return l.done }

func (l *link) Err() error {
	select {
	case <-l.done:
		return l.err
	default:
		return nil
	}
}

func (l *link) updateMaxWrite() {
	const withoutResponse = 1
	l.maxWrite = int(objc.Send[uint](l.p, sel("maximumWriteValueLengthForType:"), withoutResponse))
}

func (l *link) MaxWriteWithoutResponse() int {
	var n int
	l.c.q.do(func() {
		if !l.isDone {
			l.updateMaxWrite()
		}
		n = l.maxWrite
	})
	return n
}

// do runs start on q and waits for the delegate method that key stands for.
func (l *link) do(ctx context.Context, key callKey, start func()) ([]byte, error) {
	own := &call{finished: make(chan struct{})}
	for {
		var waitFor *call
		ended := false
		l.c.q.do(func() {
			if ended = l.isDone; ended {
				return
			}
			if waitFor = l.calls[key]; waitFor == nil {
				waitFor = own
				l.calls[key] = own
				start()
			}
		})
		if ended {
			return nil, l.err
		}
		select {
		case <-waitFor.finished:
		case <-l.done:
			return nil, l.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if waitFor == own {
			return own.value, own.err
		}
		// That was a canceled call. Now its result can't be taken for this one's.
	}
}

// finish gives a result to the call waiting for it, and reports whether there was one. It runs on q.
func (l *link) finish(kind callKind, object objc.ID, value []byte, err error) bool {
	key := callKey{kind, object}
	c := l.calls[key]
	if c == nil {
		return false
	}
	delete(l.calls, key)
	c.value, c.err = value, err
	close(c.finished)
	if c.undo != nil && err == nil {
		c.undo()
	}
	return true
}

func (l *link) keep(id objc.ID) objc.ID {
	if !l.kept[id] {
		l.kept[id] = true
		send(id, "retain")
	}
	return id
}

func (l *link) Services(ctx context.Context, uuids []UUID) ([]gattService, error) {
	_, err := l.do(ctx, callKey{callServices, l.p}, func() {
		send(l.p, "discoverServices:", cbUUIDs(uuids))
	})
	if err != nil {
		return nil, err
	}
	var services []gattService
	l.c.q.do(func() {
		if err = l.err; l.isDone {
			return
		}
		// The array also has services found earlier.
		for _, s := range goSlice(send(l.p, "services")) {
			if u := goUUID(send(s, "UUID")); matches(uuids, u) {
				services = append(services, gattService{uuid: u, handle: l.keep(s)})
			}
		}
	})
	return services, err
}

func (l *link) Characteristics(ctx context.Context, s gattService, uuids []UUID) ([]gattCharacteristic, error) {
	service := s.handle.(objc.ID)
	_, err := l.do(ctx, callKey{callCharacteristics, service}, func() {
		send(l.p, "discoverCharacteristics:forService:", cbUUIDs(uuids), service)
	})
	if err != nil {
		return nil, err
	}
	var chars []gattCharacteristic
	l.c.q.do(func() {
		if err = l.err; l.isDone {
			return
		}
		for _, ch := range goSlice(send(service, "characteristics")) {
			if u := goUUID(send(ch, "UUID")); matches(uuids, u) {
				chars = append(chars, gattCharacteristic{
					uuid:       u,
					properties: goProperties(get[uint](ch, "properties")),
					handle:     l.keep(ch),
				})
			}
		}
	})
	return chars, err
}

func (l *link) Read(ctx context.Context, c gattCharacteristic) ([]byte, error) {
	ch := c.handle.(objc.ID)
	return l.do(ctx, callKey{callRead, ch}, func() { send(l.p, "readValueForCharacteristic:", ch) })
}

func (l *link) Write(ctx context.Context, c gattCharacteristic, p []byte) error {
	ch := c.handle.(objc.ID)
	_, err := l.do(ctx, callKey{callWrite, ch}, func() { l.write(ch, p, 0) })
	return err
}

func (l *link) write(ch objc.ID, p []byte, kind int) {
	send(l.p, "writeValue:forCharacteristic:type:", nsData(p), ch, kind)
}

func (l *link) WriteWithoutResponse(ctx context.Context, c gattCharacteristic, p []byte) error {
	for {
		var writable chan struct{}
		ended, sent := false, false
		l.c.q.do(func() {
			if ended = l.isDone; ended {
				return
			}
			writable = l.writable
			if sent = get[bool](l.p, "canSendWriteWithoutResponse"); sent {
				l.write(c.handle.(objc.ID), p, 1)
			}
		})
		if ended {
			return l.err
		}
		if sent {
			return nil
		}
		select {
		case <-writable:
		case <-l.done:
			return l.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (l *link) isWritable() {
	close(l.writable)
	l.writable = make(chan struct{})
}

func (l *link) Subscribe(ctx context.Context, c gattCharacteristic, value func([]byte)) error {
	ch := c.handle.(objc.ID)
	started := false
	_, err := l.do(ctx, callKey{callNotify, ch}, func() {
		started = true
		l.values[ch] = value
		send(l.p, "setNotifyValue:forCharacteristic:", true, ch)
	})
	if err == nil || !started {
		return err
	}
	l.c.q.do(func() {
		delete(l.values, ch)
		key := callKey{callNotify, ch}
		undo := func() {
			// Being in calls makes the next call for ch wait for this result.
			l.calls[key] = &call{finished: make(chan struct{})}
			send(l.p, "setNotifyValue:forCharacteristic:", false, ch)
		}
		if l.isDone {
			return
		}
		if pending := l.calls[key]; pending != nil {
			pending.undo = undo
		} else if ctx.Err() != nil {
			undo() // It finished just as it was canceled.
		}
	})
	return err
}

func (l *link) Unsubscribe(ctx context.Context, c gattCharacteristic) error {
	ch := c.handle.(objc.ID)
	_, err := l.do(ctx, callKey{callNotify, ch}, func() {
		send(l.p, "setNotifyValue:forCharacteristic:", false, ch)
	})
	if err == nil {
		l.c.q.do(func() { delete(l.values, ch) })
	}
	return err
}

// didUpdateValue handles both the result of a read and a value the device sent, which CoreBluetooth
// doesn't tell apart. A waiting read gets the first of them.
func (l *link) didUpdateValue(ch objc.ID, err error) {
	var v []byte
	if err == nil {
		v = goBytes(send(ch, "value"))
	}
	if l.finish(callRead, ch, v, err) || err != nil {
		return
	}
	if f := l.values[ch]; f != nil {
		f(v)
	}
}

// goProperties converts CBCharacteristicProperties, which adds two bits to those of the specification.
func goProperties(p uint) Properties {
	const (
		notifyEncryptionRequired   = 0x100
		indicateEncryptionRequired = 0x200
	)
	props := Properties(p & 0xff)
	if p&notifyEncryptionRequired != 0 {
		props |= PropertyNotify
	}
	if p&indicateEncryptionRequired != 0 {
		props |= PropertyIndicate
	}
	return props
}

func matches(uuids []UUID, u UUID) bool {
	if slices.Contains(uuids, u) {
		return true
	}
	return len(uuids) == 0
}

// registerDelegate creates the class that implements CBCentralManagerDelegate and
// CBPeripheralDelegate.
func registerDelegate() (objc.Class, error) {
	// onCentral and onLink run f for the central, or the link, that a delegate method is about. It can
	// be gone if the method was already waiting on the queue.
	onCentral := func(delegate objc.ID, f func(*central)) {
		centrals.RLock()
		c := centrals.m[delegate]
		centrals.RUnlock()
		if c != nil {
			withPool(func() { f(c) })
		}
	}
	onLink := func(delegate, p objc.ID, f func(*link)) {
		onCentral(delegate, func(c *central) {
			if l := c.links[p]; l != nil {
				f(l)
			}
		})
	}
	type (
		id = objc.ID
		s  = objc.SEL
	)
	finish := func(kind callKind) func(id, s, id, id, id) {
		return func(self id, _ s, p, object, err id) {
			onLink(self, p, func(l *link) { l.finish(kind, object, nil, goError(err)) })
		}
	}
	return objc.RegisterClass("SamuelksBLEDelegate", objc.GetClass("NSObject"), nil, nil, []objc.MethodDef{
		{Cmd: sel("centralManagerDidUpdateState:"), Fn: func(self id, _ s, manager id) {
			onCentral(self, func(c *central) { c.didUpdateState(get[int](manager, "state")) })
		}},
		{Cmd: sel("centralManager:didDiscoverPeripheral:advertisementData:RSSI:"), Fn: func(self id, _ s, _, p, data, rssi id) {
			onCentral(self, func(c *central) { c.didDiscover(p, data, get[int](rssi, "integerValue")) })
		}},
		{Cmd: sel("centralManager:didConnectPeripheral:"), Fn: func(self id, _ s, _, p id) {
			onLink(self, p, (*link).didConnect)
		}},
		{Cmd: sel("centralManager:didFailToConnectPeripheral:error:"), Fn: func(self id, _ s, _, p, err id) {
			onLink(self, p, func(l *link) {
				if err := goError(err); err != nil {
					l.ended(err)
					return
				}
				l.ended(errors.New("connection failed"))
			})
		}},
		{Cmd: sel("centralManager:didDisconnectPeripheral:error:"), Fn: func(self id, _ s, _, p, err id) {
			onLink(self, p, func(l *link) {
				reason := goError(err)
				switch {
				case reason == nil:
					reason = ErrDisconnected
				case !errors.Is(reason, ErrDisconnected):
					reason = fmt.Errorf("%w: %w", ErrDisconnected, reason)
				}
				l.ended(reason)
			})
		}},
		{Cmd: sel("peripheral:didDiscoverServices:"), Fn: func(self id, _ s, p, err id) {
			onLink(self, p, func(l *link) { l.finish(callServices, p, nil, goError(err)) })
		}},
		{Cmd: sel("peripheral:didDiscoverCharacteristicsForService:error:"), Fn: finish(callCharacteristics)},
		{Cmd: sel("peripheral:didWriteValueForCharacteristic:error:"), Fn: finish(callWrite)},
		{Cmd: sel("peripheral:didUpdateNotificationStateForCharacteristic:error:"), Fn: finish(callNotify)},
		{Cmd: sel("peripheral:didUpdateValueForCharacteristic:error:"), Fn: func(self id, _ s, p, ch, err id) {
			onLink(self, p, func(l *link) { l.didUpdateValue(ch, goError(err)) })
		}},
		{Cmd: sel("peripheralIsReadyToSendWriteWithoutResponse:"), Fn: func(self id, _ s, p id) {
			onLink(self, p, (*link).isWritable)
		}},
	})
}
