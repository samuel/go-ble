package ble

import "context"

// adapterBackend is a platform's implementation of an open adapter. openBackend returns one.
//
// Backend methods return unwrapped errors; the exported types add the OpError. They are safe for
// concurrent use, and return promptly with ctx's error when ctx ends.
type adapterBackend interface {
	// Scan calls found for each advertisement until ctx ends or scanning fails. found doesn't block,
	// is called by one goroutine at a time, and isn't called after Scan returns. Services are the UUIDs
	// to look for, any of which matches; none means every device. There is one Scan at a time.
	Scan(ctx context.Context, services []UUID, found func(Advertisement)) error
	// Connect connects to a device. A canceled attempt leaves no connection behind.
	Connect(ctx context.Context, id DeviceID) (connBackend, error)
	// Close releases the adapter. It is called once, after every other call has returned and every
	// connection is closed.
	Close() error
}

// connBackend is a connection to a device.
//
// Discovery, Read, Write, Subscribe and Unsubscribe are called one at a time. When ctx ends one early,
// the backend must not mistake its late result for that of the next call.
type connBackend interface {
	// Services and Characteristics return those the device has among uuids, or all of them if uuids is
	// empty.
	Services(ctx context.Context, uuids []UUID) ([]gattService, error)
	Characteristics(ctx context.Context, s gattService, uuids []UUID) ([]gattCharacteristic, error)
	Read(ctx context.Context, c gattCharacteristic) ([]byte, error)
	// Write returns once the device confirms the write.
	Write(ctx context.Context, c gattCharacteristic, p []byte) error
	// WriteWithoutResponse returns once the system accepts p, which it must not keep. An error means
	// that p wasn't sent. It can run at the same time as the other methods, but not as itself.
	WriteWithoutResponse(ctx context.Context, c gattCharacteristic, p []byte) error
	// Subscribe calls value in order for each notification or indication, from before it returns until
	// Unsubscribe returns or the connection ends. value doesn't block and keeps its argument. If
	// Subscribe fails, the characteristic isn't subscribed.
	Subscribe(ctx context.Context, c gattCharacteristic, value func([]byte)) error
	Unsubscribe(ctx context.Context, c gattCharacteristic) error
	// MaxWriteWithoutResponse is the longest value WriteWithoutResponse can send.
	MaxWriteWithoutResponse() int
	// Done is closed when the connection ends, after the last call to a value function. Err then
	// returns the reason, which wraps ErrDisconnected unless Close ended it.
	Done() <-chan struct{}
	Err() error
	// Close disconnects if still connected, waits for the system to confirm, and closes Done. It is
	// called once. It must return even if the device doesn't respond.
	Close() error
}

// gattService and gattCharacteristic are discovery results. Their handles belong to the backend. A
// characteristic's handle is comparable and always the same for one characteristic.
type (
	gattService struct {
		uuid   UUID
		handle any
	}
	gattCharacteristic struct {
		uuid       UUID
		properties Properties
		handle     any
	}
)
