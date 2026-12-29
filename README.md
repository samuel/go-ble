# ble

`samuelks.com/ble` is a Bluetooth Low Energy client library for Go. It scans for peripherals, connects
to them, and uses their GATT services. It doesn't use cgo, so it builds with `CGO_ENABLED=0`.

**Status:** in development. macOS works. On other platforms `Open` returns an error matching
`errors.ErrUnsupported`. The API can change.

| Platform | Status |
| --- | --- |
| macOS | Works, through CoreBluetooth |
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

## macOS

- The app that runs the program needs access to Bluetooth, which macOS asks the user for on first use. For
  a command, that app is the terminal or IDE. It can be changed in System Settings, under Privacy &
  Security > Bluetooth. Without access, `Open` returns `ErrNotAuthorized`.
- An app bundle that uses this package must have `NSBluetoothAlwaysUsageDescription` in its
  `Info.plist`. macOS aborts the process if it doesn't, and the program can't handle that.
- Devices are identified by a UUID that macOS makes up for each one. It isn't valid on other computers.
- `MaxWriteWithoutResponse` can be 20 just after connecting, and grow within seconds.
- If a read is waiting when the device sends a notification for the same characteristic, the read can
  return the notification's value, and the subscription doesn't get it. CoreBluetooth doesn't tell the two
  apart.

## Development

`scripts/check.sh` formats, tests, lints, and builds for every target.

The hardware test needs a device with the standard battery service, and only reads from and subscribes to
it. It is skipped unless `BLE_TEST_DEVICE` has part of the device's name:

```sh
BLE_TEST_DEVICE="My device" go test -run Hardware -v .
```
