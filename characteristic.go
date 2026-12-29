package ble

import (
	"context"
	"os"
	"strings"
	"sync"
)

const (
	// maxUnread limits the values a Subscription holds, counted in bytes with valueOverhead for each.
	maxUnread     = 1 << 20
	valueOverhead = 64
)

// Properties are the operations a characteristic supports. The values are those of the Bluetooth
// specification.
type Properties uint8

// Characteristic properties.
const (
	PropertyBroadcast            Properties = 0x01
	PropertyRead                 Properties = 0x02
	PropertyWriteWithoutResponse Properties = 0x04
	PropertyWrite                Properties = 0x08
	PropertyNotify               Properties = 0x10
	PropertyIndicate             Properties = 0x20
	PropertySignedWrite          Properties = 0x40
	PropertyExtended             Properties = 0x80
)

var propertyNames = [8]string{
	"broadcast", "read", "write without response", "write", "notify", "indicate", "signed write", "extended",
}

// String returns the names of the properties, separated by commas.
func (p Properties) String() string {
	var names []string
	for i, name := range propertyNames {
		if p&(1<<i) != 0 {
			names = append(names, name)
		}
	}
	return strings.Join(names, ", ")
}

// Characteristic is a value on a device. An operation that its Properties don't include returns an
// error matching ErrUnsupported.
//
// The first operation on a protected characteristic starts pairing if needed, and returns once pairing
// is complete.
type Characteristic struct {
	c  *Conn
	ch gattCharacteristic
}

// UUID returns the characteristic's UUID.
func (ch *Characteristic) UUID() UUID { return ch.ch.uuid }

// Properties returns the operations the characteristic supports.
func (ch *Characteristic) Properties() Properties { return ch.ch.properties }

// run checks that the characteristic has one of the properties and runs f. See Conn.run.
func (ch *Characteristic) run(ctx context.Context, op string, any Properties, queue chan struct{}, f func(context.Context) error) error {
	if ch.ch.properties&any == 0 {
		return opError(op, ch.UUID().String(), ErrUnsupported)
	}
	return opError(op, ch.UUID().String(), ch.c.run(ctx, queue, f))
}

// Read returns the current value.
func (ch *Characteristic) Read(ctx context.Context) ([]byte, error) {
	var value []byte
	err := ch.run(ctx, "read", PropertyRead, ch.c.request, func(ctx context.Context) error {
		var err error
		value, err = ch.c.b.Read(ctx, ch.ch)
		return err
	})
	if err != nil {
		return nil, err
	}
	return value, nil
}

// Write sets the value and waits for the device to confirm it. If ctx ends first, the device may still
// receive the value. A value can be up to 512 bytes; one that is too long for a packet is sent in parts,
// which not every device supports.
func (ch *Characteristic) Write(ctx context.Context, p []byte) error {
	return ch.run(ctx, "write", PropertyWrite, ch.c.request, func(ctx context.Context) error {
		if len(p) > maxValueLen {
			return ErrTooLong
		}
		return ch.c.b.Write(ctx, ch.ch, p)
	})
}

// WriteWithoutResponse sends a value of up to Conn.MaxWriteWithoutResponse bytes. It returns when the
// system accepts the value, before the device receives it, and the device can't report an error. An
// error means that the value wasn't sent. Values from one goroutine are sent in order.
func (ch *Characteristic) WriteWithoutResponse(ctx context.Context, p []byte) error {
	return ch.run(ctx, "write without response", PropertyWriteWithoutResponse, ch.c.command, func(ctx context.Context) error {
		if len(p) > ch.c.b.MaxWriteWithoutResponse() {
			return ErrTooLong
		}
		return ch.c.b.WriteWithoutResponse(ctx, ch.ch, p)
	})
}

// Subscribe asks the device to send the value when it changes, by notification or indication. A
// characteristic has one subscription at a time.
func (ch *Characteristic) Subscribe(ctx context.Context) (*Subscription, error) {
	s := &Subscription{ch: ch, wake: make(chan struct{}, 1), ended: make(chan struct{})}
	err := ch.run(ctx, "subscribe", PropertyNotify|PropertyIndicate, ch.c.request, func(ctx context.Context) error {
		c := ch.c
		c.mu.Lock()
		if err := c.err; err != nil {
			c.mu.Unlock()
			return err
		}
		if _, ok := c.subs[ch.ch.handle]; ok {
			c.mu.Unlock()
			return ErrBusy
		}
		c.subs[ch.ch.handle] = s
		c.mu.Unlock()
		err := c.b.Subscribe(ctx, ch.ch, s.push)
		if err != nil {
			c.mu.Lock()
			delete(c.subs, ch.ch.handle)
			c.mu.Unlock()
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return s, nil
}

// Subscription receives a characteristic's values in the order the device sent them.
type Subscription struct {
	ch *Characteristic
	// wake holds a token while there may be values to read.
	wake chan struct{}
	// ended is closed when err is set.
	ended chan struct{}

	mu     sync.Mutex
	values [][]byte
	unread int // size of values, as limited by maxUnread
	err    error
}

// Next returns the next value, waiting for one if needed. After the device disconnects, it returns the
// values already received and then an error wrapping ErrDisconnected. After Unsubscribe or
// Conn.Close, it returns an error wrapping os.ErrClosed.
//
// Values wait until Next returns them. If about 1 MiB is waiting, the subscription fails: Next returns
// the waiting values and then an error wrapping ErrOverflow. The connection isn't affected.
func (s *Subscription) Next(ctx context.Context) ([]byte, error) {
	for {
		s.mu.Lock()
		if len(s.values) > 0 {
			v := s.values[0]
			s.values[0] = nil
			s.values = s.values[1:]
			s.unread -= len(v) + valueOverhead
			if len(s.values) > 0 {
				s.signal() // for another goroutine in Next
			}
			s.mu.Unlock()
			return v, nil
		}
		err := s.err
		s.mu.Unlock()
		if err == nil {
			select {
			case <-s.wake:
				continue
			case <-s.ended:
				continue
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
		return nil, opError("receive", s.ch.UUID().String(), err)
	}
}

// Unsubscribe asks the device to stop sending values and discards the unread ones. If it fails, it can be
// called again.
func (s *Subscription) Unsubscribe(ctx context.Context) error {
	s.end(os.ErrClosed, true)
	c := s.ch.c
	err := c.run(ctx, c.request, func(ctx context.Context) error {
		c.mu.Lock()
		current := c.subs[s.ch.ch.handle] == s
		c.mu.Unlock()
		if !current {
			return nil // already unsubscribed
		}
		if err := c.b.Unsubscribe(ctx, s.ch.ch); err != nil {
			return err
		}
		c.mu.Lock()
		delete(c.subs, s.ch.ch.handle)
		c.mu.Unlock()
		return nil
	})
	if err != nil && c.Err() != nil {
		return nil // The subscription ended with the connection.
	}
	return opError("unsubscribe", s.ch.UUID().String(), err)
}

// push adds a value from the backend.
func (s *Subscription) push(v []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return
	}
	size := len(v) + valueOverhead
	if s.unread+size > maxUnread {
		s.err = ErrOverflow
		close(s.ended)
		return
	}
	s.values = append(s.values, v)
	s.unread += size
	s.signal()
}

func (s *Subscription) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// end makes Next return err once the values are read. With discard, Next returns err at once, even if
// the subscription ended earlier.
func (s *Subscription) end(err error, discard bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	first := s.err == nil
	if first || discard {
		s.err = err
	}
	if discard {
		s.values, s.unread = nil, 0
	}
	if first {
		close(s.ended)
	}
}
