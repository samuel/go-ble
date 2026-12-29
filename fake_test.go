package ble

import (
	"context"
	"slices"
	"sync"
)

// fakeAdapter is an adapterBackend whose behavior tests set through its fields.
type fakeAdapter struct {
	scan    func(ctx context.Context, services []UUID, found func(Advertisement)) error
	connect func(ctx context.Context, id DeviceID) (connBackend, error)

	mu     sync.Mutex
	closed int
	conns  []*fakeConn
}

func (a *fakeAdapter) Scan(ctx context.Context, services []UUID, found func(Advertisement)) error {
	return a.scan(ctx, services, found)
}

func (a *fakeAdapter) Connect(ctx context.Context, id DeviceID) (connBackend, error) {
	if a.connect != nil {
		return a.connect(ctx, id)
	}
	c := newFakeConn()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.conns = append(a.conns, c)
	return c, nil
}

func (a *fakeAdapter) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed++
	return nil
}

var (
	testService = UUID16(0x180d)
	testChar    = UUID16(0x2a37) // every property
	readOnly    = UUID16(0x2a38)
)

// fakeConn is a connBackend with one service. An operation named in block waits for its context.
type fakeConn struct {
	block map[string]bool
	fail  map[string]error

	mu      sync.Mutex
	running int // requests in progress
	overlap bool
	started chan string // receives the name of each operation, if not nil
	written [][]byte
	value   func([]byte)
	err     error
	closed  int

	doneOnce sync.Once
	done     chan struct{}
}

func newFakeConn() *fakeConn {
	return &fakeConn{block: map[string]bool{}, fail: map[string]error{}, done: make(chan struct{})}
}

func (c *fakeConn) op(ctx context.Context, name string) error {
	if name != "command" {
		c.mu.Lock()
		c.running++
		c.overlap = c.overlap || c.running > 1
		c.mu.Unlock()
		defer func() {
			c.mu.Lock()
			c.running--
			c.mu.Unlock()
		}()
	}
	if c.started != nil {
		c.started <- name
	}
	if c.block[name] {
		<-ctx.Done()
		return ctx.Err()
	}
	return c.fail[name]
}

func (c *fakeConn) Services(ctx context.Context, uuids []UUID) ([]gattService, error) {
	if err := c.op(ctx, "services"); err != nil {
		return nil, err
	}
	if len(uuids) > 0 && !slices.Contains(uuids, testService) {
		return nil, nil
	}
	return []gattService{{testService, 1}}, nil
}

func (c *fakeConn) Characteristics(ctx context.Context, s gattService, uuids []UUID) ([]gattCharacteristic, error) {
	if err := c.op(ctx, "characteristics"); err != nil {
		return nil, err
	}
	var found []gattCharacteristic
	for _, ch := range []gattCharacteristic{
		{testChar, PropertyRead | PropertyWrite | PropertyWriteWithoutResponse | PropertyNotify, [2]any{s.handle, 1}},
		{readOnly, PropertyRead, [2]any{s.handle, 2}},
	} {
		if len(uuids) == 0 || slices.Contains(uuids, ch.uuid) {
			found = append(found, ch)
		}
	}
	return found, nil
}

func (c *fakeConn) Read(ctx context.Context, _ gattCharacteristic) ([]byte, error) {
	return []byte("value"), c.op(ctx, "read")
}

func (c *fakeConn) Write(ctx context.Context, _ gattCharacteristic, p []byte) error {
	return c.write(ctx, "write", p)
}

func (c *fakeConn) WriteWithoutResponse(ctx context.Context, _ gattCharacteristic, p []byte) error {
	return c.write(ctx, "command", p)
}

func (c *fakeConn) write(ctx context.Context, name string, p []byte) error {
	if err := c.op(ctx, name); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.written = append(c.written, slices.Clone(p))
	return nil
}

func (c *fakeConn) Subscribe(ctx context.Context, _ gattCharacteristic, value func([]byte)) error {
	c.mu.Lock()
	c.value = value
	c.mu.Unlock()
	return c.op(ctx, "subscribe")
}

func (c *fakeConn) Unsubscribe(ctx context.Context, _ gattCharacteristic) error {
	return c.op(ctx, "unsubscribe")
}

func (c *fakeConn) MaxWriteWithoutResponse() int { return 20 }
func (c *fakeConn) Done() <-chan struct{}        { return c.done }

func (c *fakeConn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *fakeConn) Close() error {
	c.mu.Lock()
	c.closed++
	c.mu.Unlock()
	c.doneOnce.Do(func() { close(c.done) })
	return nil
}

// notify sends a value from the device.
func (c *fakeConn) notify(v []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.value(v)
}

// drop ends the connection from the device's side.
func (c *fakeConn) drop(err error) {
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
	c.doneOnce.Do(func() { close(c.done) })
}
