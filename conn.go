package ble

import (
	"context"
	"os"
	"sync"
)

// maxValueLen is the longest value an attribute can have.
const maxValueLen = 512

// Conn is a connection to a device. Its methods, and those of its services and characteristics, can be
// called concurrently. Requests to the device run one at a time.
type Conn struct {
	a  *Adapter
	id DeviceID
	b  connBackend

	// ctx ends with the connection.
	ctx    context.Context
	cancel context.CancelFunc

	// request and command hold a token while a request, or a write without response, runs.
	request chan struct{}
	command chan struct{}

	releaseOnce sync.Once
	releaseErr  error

	mu   sync.Mutex
	err  error
	subs map[any]*Subscription // by characteristic handle
}

func newConn(a *Adapter, id DeviceID, b connBackend) *Conn {
	ctx, cancel := context.WithCancel(context.Background())
	c := &Conn{
		a:       a,
		id:      id,
		b:       b,
		ctx:     ctx,
		cancel:  cancel,
		request: make(chan struct{}, 1),
		command: make(chan struct{}, 1),
		subs:    make(map[any]*Subscription),
	}
	go func() {
		<-b.Done()
		err := b.Err()
		if err == nil {
			err = ErrDisconnected
		}
		// Release first, so that the device can be connected again once Done is closed.
		_ = c.release() // Close returns the error.
		c.end(err)
	}()
	return c
}

// ID returns the ID of the connected device.
func (c *Conn) ID() DeviceID { return c.id }

// Done returns a channel that is closed when the connection ends.
func (c *Conn) Done() <-chan struct{} { return c.ctx.Done() }

// Err returns nil while connected, and then why the connection ended: an error wrapping
// ErrDisconnected, or os.ErrClosed after Close.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close disconnects. Pending operations return an error wrapping os.ErrClosed.
func (c *Conn) Close() error {
	c.end(os.ErrClosed)
	return opError("close", c.id.String(), c.release())
}

// end records why the connection ended and stops everything that uses it. Only the first call has an
// effect.
func (c *Conn) end(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	c.err = err
	for _, s := range c.subs {
		s.end(err, err == os.ErrClosed)
	}
	c.cancel()
}

func (c *Conn) release() error {
	c.releaseOnce.Do(func() {
		c.releaseErr = c.b.Close()
		c.a.remove(c.id)
	})
	return c.releaseErr
}

// run calls f while holding the token of queue, which is c.request or c.command. The context f gets
// also ends with the connection, and the connection's error replaces f's if that happens.
func (c *Conn) run(ctx context.Context, queue chan struct{}, f func(context.Context) error) error {
	if err := c.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case queue <- struct{}{}:
		defer func() { <-queue }()
	case <-ctx.Done():
		return ctx.Err()
	case <-c.ctx.Done():
		return c.Err()
	}
	opCtx, cancel := joinContext(ctx, c.ctx)
	defer cancel()
	err := f(opCtx)
	if err != nil {
		if connErr := c.Err(); connErr != nil {
			return connErr
		}
	}
	return err
}

// Services returns the device's services among uuids, or all of them if there are none. A service the
// device doesn't have is left out.
func (c *Conn) Services(ctx context.Context, uuids ...UUID) ([]*Service, error) {
	var services []*Service
	err := c.run(ctx, c.request, func(ctx context.Context) error {
		found, err := c.b.Services(ctx, uuids)
		for _, s := range found {
			services = append(services, &Service{c: c, s: s})
		}
		return err
	})
	if err != nil {
		return nil, opError("discover services", c.id.String(), err)
	}
	return services, nil
}

// Characteristic finds one characteristic of a service. The error matches ErrNotFound if the device
// doesn't have it. If there are several, it returns the first.
func (c *Conn) Characteristic(ctx context.Context, service, characteristic UUID) (*Characteristic, error) {
	services, err := c.Services(ctx, service)
	if err != nil {
		return nil, err
	}
	if len(services) == 0 {
		return nil, opError("find service", service.String(), ErrNotFound)
	}
	for _, s := range services {
		found, err := s.Characteristics(ctx, characteristic)
		if err != nil {
			return nil, err
		}
		if len(found) > 0 {
			return found[0], nil
		}
	}
	return nil, opError("find characteristic", characteristic.String(), ErrNotFound)
}

// MaxWriteWithoutResponse returns the longest value that WriteWithoutResponse accepts, which is also
// what fits in one packet. It can grow shortly after connecting, or once services are discovered.
func (c *Conn) MaxWriteWithoutResponse() int { return c.b.MaxWriteWithoutResponse() }

// Service is a group of characteristics on a device.
type Service struct {
	c *Conn
	s gattService
}

// UUID returns the service's UUID.
func (s *Service) UUID() UUID { return s.s.uuid }

// Characteristics returns the service's characteristics among uuids, or all of them if there are none.
// A characteristic the service doesn't have is left out.
func (s *Service) Characteristics(ctx context.Context, uuids ...UUID) ([]*Characteristic, error) {
	var chars []*Characteristic
	err := s.c.run(ctx, s.c.request, func(ctx context.Context) error {
		found, err := s.c.b.Characteristics(ctx, s.s, uuids)
		for _, ch := range found {
			chars = append(chars, &Characteristic{c: s.c, ch: ch})
		}
		return err
	})
	if err != nil {
		return nil, opError("discover characteristics", s.UUID().String(), err)
	}
	return chars, nil
}
