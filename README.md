# ble

`samuelks.com/ble` is a Bluetooth Low Energy client library for Go. It scans for peripherals, connects
to them, and uses their GATT services. It doesn't use cgo, so it builds with `CGO_ENABLED=0`.

**Status:** in development. macOS and Linux work. On other platforms `Open` returns an error matching
`errors.ErrUnsupported`. The API can change.

| Platform | Status |
| --- | --- |
| macOS | Works, through CoreBluetooth |
| Linux | Works, through BlueZ |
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

## Tools

```sh
go install samuelks.com/ble/cmd/...@latest
```

- `lsble` lists nearby devices, nearest first. `-name` and `-service` filter, `-json` prints everything
  the devices advertise, and `-t` sets how long to scan.
- `blegatt DEVICE` connects to a device, by an ID from `lsble` or part of its name, and lists its services
  and characteristics. `-values` also reads them, `-read UUID` prints one value, and `-subscribe UUID`
  prints values as the device sends them.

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
- A scan can miss a device that advertises rarely, because macOS listened as little as a tenth of the time
  in testing. Scan for up to 30 seconds for a device that advertises every second or two.
- Connecting usually takes 1 to 5 seconds, but can take much longer if the device advertises rarely. macOS
  looks for it often only for the first 6 seconds of an attempt.
- When Bluetooth is turned off, connections end with `ErrDisconnected` and scans with `ErrPoweredOff`. The
  same `Adapter` works again after Bluetooth is turned on.
- If a read is waiting when the device sends a notification for the same characteristic, the read can
  return the notification's value, and the subscription doesn't get it. CoreBluetooth doesn't tell the two
  apart.

## Linux

- BlueZ (`bluetoothd`) must be running, and the user must be allowed to use it over the D-Bus system bus.
  BlueZ 5.82 and 5.88 were tested. Before 5.62 it doesn't provide the packet size, so
  `MaxWriteWithoutResponse` stays 20.
- `Open` returns `ErrPoweredOff` if Bluetooth is off or blocked. `rfkill unblock bluetooth` and
  `bluetoothctl power on` turn it on.
- When Bluetooth is turned off, connections end with `ErrDisconnected` and scans with `ErrPoweredOff`. The
  same `Adapter` works again after Bluetooth is turned on.
- To pair with a device that shows a code, set `Config.Passkey` to a function that asks the user for it.
  While the adapter is open, it handles every pairing on the computer. Without it, the desktop asks the user.
  If there is no desktop, such as over SSH, the device usually disconnects when it isn't paired yet.
- `Conn.Close` disconnects the device even if another program is also using it, because BlueZ shares
  connections and would otherwise keep this one after the program ends.
- `MaxWriteWithoutResponse` is 20 until the first call that discovers services or characteristics.
- `WriteWithoutResponse` returns once BlueZ queues the value. BlueZ doesn't limit the queue, so a program that
  sends much data needs the device to say when it can take more.
- Disconnecting, and canceling an attempt to connect, take about 2 seconds.
- With a weak signal, connections drop easily, because Linux gives up after 0.42 seconds without an answer by
  default. `ConnectionSupervisionTimeout` in `/etc/bluetooth/main.conf` can raise this.

## Tested with

| System | Peripheral | What was tested |
| --- | --- | --- |
| macOS 27.3, arm64 | Flipper Zero, paired | Scanning, reconnecting, discovery, reads, subscribing, and a two-way stream over writes without response and indications |
| macOS 27.3, arm64 | Nix Spectro L, not paired | Scanning, reconnecting, discovery, reads, and subscribing, without receiving a notification |
| Linux 7.3 arm64, BlueZ 5.82 | Flipper Zero, paired | Pairing with a code, scanning, reconnecting, discovery, reads, subscribing, and a two-way stream over writes without response and indications |
| Linux 7.3 arm64, BlueZ 5.82 | Nix Spectro L, not paired | Scanning, reconnecting, discovery, reads, and subscribing, without receiving a notification |
| Linux x86-64 virtual machine, BlueZ 5.82 and 5.88 | Virtual, not paired | Scanning, reconnecting, reads, writes, notifications, indications, and turning Bluetooth off |

## Development

`scripts/check.sh` formats, tests, lints, and builds for every target.

`scripts/qemu-test.sh` tests against BlueZ in a virtual machine with two virtual Bluetooth controllers, so it
needs no Bluetooth hardware. It runs on Linux and macOS, and needs QEMU for x86-64 and
[`qemu-test`](https://github.com/samuel/qemu-test):

```sh
go install samuelks.com/qemu-test@v0.1.0
scripts/qemu-test.sh
```

BlueZ comes from Debian 13 (trixie). `SUITE=forky scripts/qemu-test.sh` uses the newer one in Debian testing.

The hardware tests need a device, chosen by part of its name. They read and subscribe, but don't write:

```sh
BLE_TEST_DEVICE="My device" go test -count=1 -tags blehw -run Hardware -v .
```

They read the battery level unless `BLE_TEST_READ=SERVICE/CHARACTERISTIC` names something else.
`BLE_TEST_NOTIFY`, in the same form, adds a test with a characteristic that sends values by itself.
