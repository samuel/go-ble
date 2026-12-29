// Package ble is a Bluetooth Low Energy client without cgo. It scans for peripherals, connects to
// them, and uses their GATT services (the central role).
//
// Open the adapter, find a device, and connect to it:
//
//	adapter, err := ble.Open(ctx)
//	if err != nil {
//		return err
//	}
//	defer adapter.Close()
//
//	for ad, err := range adapter.Scan(ctx, ble.UUID16(0x180f)) {
//		if err != nil {
//			return err
//		}
//		conn, err := adapter.Connect(ctx, ad.ID)
//		...
//	}
//
// Methods that wait take a context, and the package adds no timeouts of its own. Allow for the
// time a person needs: the operating system can ask for permission in Open, and for a pairing code
// in the first operation on a protected characteristic.
//
// Errors are *OpError values wrapping the cause, so errors.Is works with the sentinel errors here
// and with os.ErrClosed, context.Canceled, and context.DeadlineExceeded.
package ble
