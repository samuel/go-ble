# ble

`samuelks.com/ble` is a Bluetooth Low Energy client library for Go. It scans for peripherals, connects
to them, and uses their GATT services. It doesn't use cgo, so it builds with `CGO_ENABLED=0`.

**Status:** in development. The API is in place and tested against a fake device, but no platform has a
backend yet, so `Open` returns an error matching `errors.ErrUnsupported`. The API can change.

| Platform | Status |
| --- | --- |
| macOS | Next, through CoreBluetooth |
| Linux | Planned, through BlueZ |
| Others | Build, but `Open` returns an error |

Acting as a peripheral, Bluetooth Classic, and L2CAP channels aren't supported.

## Usage

```go
adapter, err := ble.Open(ctx)
if err != nil {
	return err
}
defer adapter.Close()

battery := ble.UUID16(0x180f)
for ad, err := range adapter.Scan(ctx, battery) {
	if err != nil {
		return err
	}
	conn, err := adapter.Connect(ctx, ad.ID)
	if err != nil {
		return err
	}
	defer conn.Close()

	level, err := conn.Characteristic(ctx, battery, ble.UUID16(0x2a19))
	if err != nil {
		return err
	}
	value, err := level.Read(ctx)
	if err != nil {
		return err
	}
	fmt.Println(ad.LocalName, value)
	break
}
```

`Subscribe` returns a `Subscription`, whose `Next` method returns each notification or indication in
order. Values received before a disconnect can still be read after it.

## Timeouts and pairing

Every method that waits takes a context, and the library adds no timeouts of its own. Opening the
adapter can wait for the user to allow access to Bluetooth, and the first use of a protected
characteristic can wait for them to type a pairing code, so allow a minute or more for these.

## Development

`scripts/check.sh` formats, tests, lints, and builds for every target.
