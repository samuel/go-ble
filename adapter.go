package ble

import (
	"context"
	"iter"
	"os"
	"sync"
)

// scanBuffer is how many advertisements Scan holds for a slow loop.
const scanBuffer = 64

// Advertisement is what a device broadcasts about itself. Any field but ID can be missing, and
// nothing in it is authenticated.
type Advertisement struct {
	ID               DeviceID
	LocalName        string
	Services         []UUID
	ManufacturerData []ManufacturerData
	ServiceData      []ServiceData
	// RSSI is the signal strength in dBm. Values closer to 0 are stronger.
	RSSI int
	// Connectable is whether the device accepts connections. It is true if the system doesn't say.
	Connectable bool
}

// ManufacturerData is data in an advertisement in a manufacturer's own format.
type ManufacturerData struct {
	Company uint16 // company identifier assigned by the Bluetooth SIG
	Data    []byte
}

// ServiceData is data in an advertisement for a service.
type ServiceData struct {
	Service UUID
	Data    []byte
}

// Adapter is the computer's Bluetooth adapter. Its methods can be called concurrently.
type Adapter struct {
	b adapterBackend

	// ctx ends when Close is called.
	ctx    context.Context
	cancel context.CancelFunc
	// calls counts running backend calls, which Close waits for.
	calls sync.WaitGroup

	closeOnce sync.Once
	closeErr  error

	mu       sync.Mutex
	closed   bool
	scanning bool
	// conns has an entry for each device in use. It is nil while connecting.
	conns map[DeviceID]*Conn
}

// Config has options for opening an adapter. The zero value is ready to use.
type Config struct {
	// Passkey returns the code that a device shows for pairing, from 0 to 999999. It is called when the
	// use of a protected characteristic starts pairing, and ctx ends if pairing does.
	//
	// It is only used on Linux, where it handles every pairing on the computer while the adapter is open.
	// Without it, the desktop asks the user, and pairing fails if there is no desktop. macOS always asks
	// the user itself.
	Passkey func(ctx context.Context, id DeviceID) (uint32, error)
}

// Open opens the default adapter with the default options. It waits until Bluetooth is ready, which
// includes the user answering a permission prompt.
func Open(ctx context.Context) (*Adapter, error) { return Config{}.Open(ctx) }

// Open opens the default adapter. See the function Open.
func (cfg Config) Open(ctx context.Context) (*Adapter, error) {
	if err := ctx.Err(); err != nil {
		return nil, opError("open", "", err)
	}
	b, err := openBackend(ctx, cfg)
	if err != nil {
		return nil, opError("open", "", err)
	}
	return newAdapter(b), nil
}

func newAdapter(b adapterBackend) *Adapter {
	ctx, cancel := context.WithCancel(context.Background())
	return &Adapter{b: b, ctx: ctx, cancel: cancel, conns: make(map[DeviceID]*Conn)}
}

// Close ends any scan, closes the adapter's connections, and releases it.
func (a *Adapter) Close() error {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		a.closed = true
		var conns []*Conn
		for _, c := range a.conns {
			if c != nil {
				conns = append(conns, c)
			}
		}
		a.mu.Unlock()
		a.cancel()

		var closing sync.WaitGroup
		for _, c := range conns {
			closing.Go(func() {
				_ = c.Close() // The connection's own Close reports it.
			})
		}
		closing.Wait()
		a.calls.Wait()
		a.closeErr = opError("close", "", a.b.Close())
	})
	return a.closeErr
}

// Scan looks for devices that advertise any of the given services, or all devices if there are none.
// It scans while the loop runs:
//
//	for ad, err := range adapter.Scan(ctx, service) {
//
// A device is usually reported more than once, for example with a new signal strength. If the loop
// body is slow, the oldest waiting advertisements are dropped.
//
// The loop ends without an error when ctx ends, so a context with a timeout sets the length of the
// scan. If scanning fails, the last iteration has the error. An adapter runs one scan at a time.
func (a *Adapter) Scan(ctx context.Context, services ...UUID) iter.Seq2[Advertisement, error] {
	return func(yield func(Advertisement, error) bool) {
		if ctx.Err() != nil {
			return
		}
		a.mu.Lock()
		var err error
		switch {
		case a.closed:
			err = os.ErrClosed
		case a.scanning:
			err = ErrBusy
		default:
			a.scanning = true
			a.calls.Add(1)
		}
		a.mu.Unlock()
		if err != nil {
			yield(Advertisement{}, opError("scan", "", err))
			return
		}

		scanCtx, cancel := joinContext(ctx, a.ctx)
		ads := make(chan Advertisement, scanBuffer)
		done := make(chan struct{})
		var scanErr error
		go func() {
			defer close(done)
			scanErr = a.b.Scan(scanCtx, services, func(ad Advertisement) {
				select {
				case ads <- ad:
					return
				default:
				}
				select {
				case <-ads:
				default:
				}
				ads <- ad // There is room: nothing else sends.
			})
			a.mu.Lock()
			a.scanning = false
			a.mu.Unlock()
			a.calls.Done()
		}()
		defer func() {
			cancel()
			<-done
		}()

		for {
			select {
			case ad := <-ads:
				if ctx.Err() != nil || !yield(ad, nil) {
					return
				}
				continue
			case <-ctx.Done():
				return
			case <-done:
			}
			for len(ads) > 0 {
				if ctx.Err() != nil || !yield(<-ads, nil) {
					return
				}
			}
			if a.ctx.Err() != nil {
				scanErr = os.ErrClosed
			}
			if ctx.Err() == nil && scanErr != nil {
				yield(Advertisement{}, opError("scan", "", scanErr))
			}
			return
		}
	}
}

// Connect connects to a device, waiting until it is in range or ctx ends. The ID can come from a
// scan or be saved from an earlier one. An adapter has one connection to a device at a time.
func (a *Adapter) Connect(ctx context.Context, id DeviceID) (*Conn, error) {
	c, err := a.connect(ctx, id)
	return c, opError("connect", id.String(), err)
}

func (a *Adapter) connect(ctx context.Context, id DeviceID) (*Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if id.IsZero() {
		return nil, ErrNotFound
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil, os.ErrClosed
	}
	if _, ok := a.conns[id]; ok {
		a.mu.Unlock()
		return nil, ErrBusy
	}
	a.conns[id] = nil
	a.calls.Add(1)
	a.mu.Unlock()
	defer a.calls.Done()

	connectCtx, cancel := joinContext(ctx, a.ctx)
	defer cancel()
	b, err := a.b.Connect(connectCtx, id)

	a.mu.Lock()
	if err == nil && !a.closed {
		c := newConn(a, id, b)
		a.conns[id] = c
		a.mu.Unlock()
		return c, nil
	}
	closed := a.closed
	a.mu.Unlock()
	if err == nil {
		_ = b.Close() // The caller gets the reason the connection isn't usable.
	}
	a.remove(id)
	if closed {
		return nil, os.ErrClosed
	}
	return nil, err
}

func (a *Adapter) remove(id DeviceID) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.conns, id)
}

// joinContext returns a copy of ctx that also ends when other does.
func joinContext(ctx, other context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(other, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}
