package ble

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func openFake(t *testing.T, f *fakeBluez, cfg Config) (context.Context, *Adapter) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	a, err := f.open(ctx, cfg)
	check(t, err)
	t.Cleanup(func() { check(t, a.Close()) })
	return ctx, a
}

func connectFake(t *testing.T, f *fakeBluez) (context.Context, *Conn, *Characteristic) {
	t.Helper()
	ctx, a := openFake(t, f, Config{})
	c, err := a.Connect(ctx, fakeID)
	check(t, err)
	ch, err := c.Characteristic(ctx, testService, testChar)
	check(t, err)
	return ctx, c, ch
}

func TestBluezOpen(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(f *fakeBluez)
		want  error
	}{
		{"off", func(f *fakeBluez) { f.update(fakeAdapterPath, adapterIface, props("Powered", false)) }, ErrPoweredOff},
		{"no adapter", func(f *fakeBluez) { clear(f.objects) }, ErrUnsupported},
		{"no BlueZ", func(f *fakeBluez) {
			f.fail("GetManagedObjects", "org.freedesktop.DBus.Error.ServiceUnknown: unknown")
		}, ErrUnsupported},
		{"denied", func(f *fakeBluez) {
			f.fail("GetManagedObjects", "org.freedesktop.DBus.Error.AccessDenied: denied")
		}, ErrNotAuthorized},
	} {
		f := newFakeBluez(t)
		tt.setup(f)
		_, err := f.open(t.Context(), Config{})
		if !errors.Is(err, tt.want) {
			t.Errorf("%s: error = %v, want %v", tt.name, err, tt.want)
		}
	}
}

func TestBluezScan(t *testing.T) {
	f := newFakeBluez(t)
	ctx, a := openFake(t, f, Config{})
	var filter variants
	f.on("SetDiscoveryFilter", func(_ dbus.ObjectPath, body []any) ([]any, error) {
		return nil, dbus.Store(body, &filter)
	})
	other := fakeAdapterPath + "/dev_00_00_00_00_00_02"
	f.on("StartDiscovery", func(dbus.ObjectPath, []any) ([]any, error) {
		// A change to a device that wasn't seen isn't an advertisement, and the other device has none of
		// the services.
		f.set(fakeDevicePath, deviceIface, "Name", "Renamed")
		f.signal("/", objectsIface+".InterfacesAdded", other,
			object{deviceIface: props("Address", "00:00:00:00:00:02", "RSSI", int16(-40))})
		f.signal(fakeDevicePath, propsIface+".PropertiesChanged", deviceIface, props("RSSI", int16(-60),
			"ManufacturerData", map[uint16]dbus.Variant{0x1234: dbus.MakeVariant([]byte{1, 2})}), []string{})
		return nil, nil
	})
	for ad, err := range a.Scan(ctx, testService) {
		check(t, err)
		if ad.ID != fakeID || ad.LocalName != "Renamed" || ad.RSSI != -60 || !slices.Equal(ad.Services, []UUID{testService}) ||
			len(ad.ManufacturerData) != 1 || ad.ManufacturerData[0].Company != 0x1234 || len(ad.ManufacturerData[0].Data) != 2 {
			t.Errorf("advertisement = %+v", ad)
		}
		break
	}
	uuids, _ := filter["UUIDs"].Value().([]string)
	if !slices.Equal(uuids, []string{testService.String()}) || filter["Transport"].Value() != "le" {
		t.Errorf("filter = %v", filter)
	}
	if n := f.count("StopDiscovery"); n != 1 {
		t.Errorf("discovery was stopped %d times", n)
	}

	f.on("StartDiscovery", func(dbus.ObjectPath, []any) ([]any, error) {
		f.set(fakeAdapterPath, adapterIface, "Powered", false)
		return nil, nil
	})
	var err error
	for _, err = range a.Scan(ctx, UUID16(0xfff0)) {
	}
	wantErr(t, err, ErrPoweredOff)
}

func TestBluezCharacteristics(t *testing.T) {
	f := newFakeBluez(t)
	ctx, c, ch := connectFake(t, f)
	if p := PropertyRead | PropertyWrite | PropertyWriteWithoutResponse | PropertyNotify; ch.Properties() != p {
		t.Errorf("properties = %v, want %v", ch.Properties(), p)
	}
	if n := c.MaxWriteWithoutResponse(); n != 100 {
		t.Errorf("max write = %d, want 100", n)
	}
	services, err := c.Services(ctx)
	check(t, err)
	chars, err := services[0].Characteristics(ctx)
	check(t, err)
	if len(services) != 1 || len(chars) != 2 || chars[0].UUID() != testChar || chars[1].UUID() != readOnly {
		t.Errorf("found %d services, characteristics %v", len(services), chars)
	}

	var mu sync.Mutex
	var kinds []string
	f.on("WriteValue", func(_ dbus.ObjectPath, body []any) ([]any, error) {
		var p []byte
		var options variants
		err := dbus.Store(body, &p, &options)
		mu.Lock()
		defer mu.Unlock()
		kinds = append(kinds, options["type"].Value().(string)+" "+string(p))
		return nil, err
	})
	check(t, ch.Write(ctx, []byte("a")))
	check(t, ch.WriteWithoutResponse(ctx, []byte("b")))
	check(t, ch.Write(ctx, nil))
	if want := []string{"request a", "command b", "request "}; !slices.Equal(kinds, want) {
		t.Errorf("writes = %q, want %q", kinds, want)
	}

	for text, want := range map[string]error{
		"org.bluez.Error.NotPermitted: Not paired":                        ErrPairingFailed,
		"org.bluez.Error.NotPermitted: Read not permitted":                ATTReadNotPermitted,
		"org.bluez.Error.Failed: Operation failed with ATT error: 0x0e":   ATTUnlikelyError,
		"org.bluez.Error.Failed: Operation failed with ATT error: 0x05":   ErrPairingFailed,
		"org.bluez.Error.Failed: Not connected":                           ErrDisconnected,
		"org.bluez.Error.NotSupported: Operation is not supported":        ErrUnsupported,
		"org.freedesktop.DBus.Error.UnknownObject: Object does not exist": ErrNotFound,
	} {
		f.fail("ReadValue", text)
		_, err := ch.Read(ctx)
		wantErr(t, err, want)
	}
}

// BlueZ announces a value that is read in the same way as a notification.
func TestBluezNotifyDuringRead(t *testing.T) {
	f := newFakeBluez(t)
	ctx, c, ch := connectFake(t, f)
	sub, err := ch.Subscribe(ctx)
	check(t, err)
	f.on("ReadValue", func(path dbus.ObjectPath, _ []any) ([]any, error) {
		for _, v := range []string{"one", "read", "two", "read"} { // The last is the read's.
			f.set(path, charIface, "Value", []byte(v))
		}
		return []any{[]byte("read")}, nil
	})
	v, err := ch.Read(ctx)
	check(t, err)
	if string(v) != "read" {
		t.Errorf("read %q", v)
	}
	f.set(fakeCharPath, charIface, "Value", []byte("three"))
	f.set(fakeDevicePath, deviceIface, "Connected", false)
	for _, want := range []string{"one", "read", "two", "three"} {
		v, err := sub.Next(ctx)
		check(t, err)
		if string(v) != want {
			t.Errorf("value %q, want %q", v, want)
		}
	}
	_, err = sub.Next(ctx)
	wantErr(t, err, ErrDisconnected)
	<-c.Done()
	f.waitFor("StopNotify", 1) // Otherwise BlueZ refuses the next subscription.
}

// BlueZ ends a request with an error from the device before it announces a disconnect.
func TestBluezDisconnectDuringRequest(t *testing.T) {
	f := newFakeBluez(t)
	ctx, _, ch := connectFake(t, f)
	f.on("ReadValue", func(dbus.ObjectPath, []any) ([]any, error) {
		time.AfterFunc(50*time.Millisecond, func() { f.set(fakeDevicePath, deviceIface, "Connected", false) })
		return nil, errors.New("org.bluez.Error.Failed: Operation failed with ATT error: 0x0e")
	})
	_, err := ch.Read(ctx)
	wantErr(t, err, ErrDisconnected)
	if errors.Is(err, ATTUnlikelyError) {
		t.Errorf("error = %v", err)
	}
}

func TestBluezCanceledRequests(t *testing.T) {
	f := newFakeBluez(t)
	ctx, _, ch := connectFake(t, f)
	release := make(chan struct{})
	f.on("StartNotify", func(dbus.ObjectPath, []any) ([]any, error) {
		<-release
		return nil, nil
	})
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	_, err := ch.Subscribe(short)
	wantErr(t, err, context.DeadlineExceeded)
	f.on("StartNotify", nil)
	close(release)
	sub, err := ch.Subscribe(ctx)
	check(t, err)
	if n := f.count("StopNotify"); n != 1 {
		t.Errorf("the canceled subscription was stopped %d times", n)
	}

	release = make(chan struct{})
	f.on("ReadValue", func(path dbus.ObjectPath, _ []any) ([]any, error) {
		<-release
		f.set(path, charIface, "Value", []byte("late"))
		return []any{[]byte("late")}, nil
	})
	short, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	_, err = ch.Read(short)
	wantErr(t, err, context.DeadlineExceeded)
	close(release)
	f.waitFor("ReadValue", 1)
	f.on("ReadValue", func(dbus.ObjectPath, []any) ([]any, error) { return []any{[]byte("next")}, nil })
	v, err := ch.Read(ctx)
	check(t, err)
	if string(v) != "next" {
		t.Errorf("read %q after a canceled read", v)
	}
	f.set(fakeCharPath, charIface, "Value", []byte("value"))
	if v, err := sub.Next(ctx); err != nil || string(v) != "value" {
		t.Errorf("value %q, %v after a canceled read", v, err)
	}
	check(t, sub.Unsubscribe(ctx))
}

func TestBluezConnect(t *testing.T) {
	f := newFakeBluez(t)
	ctx, a := openFake(t, f, Config{})
	_, err := a.Connect(ctx, UUIDID(testService))
	wantErr(t, err, ErrNotFound)

	// The device doesn't answer the first time.
	connect := f.handle["Connect"]
	f.on("Connect", func(path dbus.ObjectPath, body []any) ([]any, error) {
		f.on("Connect", connect)
		return nil, errors.New("org.bluez.Error.Failed: le-connection-abort-by-local")
	})
	c, err := a.Connect(ctx, fakeID)
	check(t, err)
	check(t, c.Close())

	// An attempt that is canceled is ended.
	release := make(chan struct{})
	f.on("Connect", func(dbus.ObjectPath, []any) ([]any, error) {
		<-release
		return nil, errors.New("org.bluez.Error.Failed: le-connection-abort-by-local")
	})
	disconnect := f.handle["Disconnect"]
	f.on("Disconnect", func(path dbus.ObjectPath, body []any) ([]any, error) {
		close(release)
		return nil, nil
	})
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	_, err = a.Connect(short, fakeID)
	wantErr(t, err, context.DeadlineExceeded)
	f.on("Disconnect", disconnect)

	f.fail("Connect", "org.bluez.Error.Failed: le-connection-abort-by-remote")
	_, err = a.Connect(ctx, fakeID)
	wantErr(t, err, ErrDisconnected)
	f.on("Connect", connect)

	// BlueZ forgot the device, so it has to be found first.
	device := f.objects[fakeDevicePath]
	f.signal("/", objectsIface+".InterfacesRemoved", fakeDevicePath, []string{deviceIface})
	f.on("StartDiscovery", func(dbus.ObjectPath, []any) ([]any, error) {
		f.signal("/", objectsIface+".InterfacesAdded", fakeDevicePath, device)
		return nil, nil
	})
	b := a.b.(*bluez)
	check(t, b.wait(ctx, func() (bool, error) { return b.objects[fakeDevicePath] == nil, nil }))
	c, err = a.Connect(ctx, fakeID)
	check(t, err)
	check(t, c.Close())
	f.waitFor("StartDiscovery", 1)
	f.waitFor("StopDiscovery", 1)
}

// After bluetoothd ends, everything fails, and works again once it is back.
// BlueZ doesn't always announce that a device is connected.
func TestBluezConnectNotAnnounced(t *testing.T) {
	f := newFakeBluez(t)
	ctx, a := openFake(t, f, Config{})
	f.on("Connect", func(path dbus.ObjectPath, _ []any) ([]any, error) {
		f.update(path, deviceIface, props("Connected", true))
		f.set(path, deviceIface, "ServicesResolved", true)
		return nil, nil
	})
	c, err := a.Connect(ctx, fakeID)
	check(t, err)
	_, err = c.Characteristic(ctx, testService, testChar)
	check(t, err)
	f.set(fakeDevicePath, deviceIface, "Connected", false)
	<-c.Done()
	if !errors.Is(c.Err(), ErrDisconnected) {
		t.Errorf("connection error = %v, want ErrDisconnected", c.Err())
	}

	// The device disconnected before the reply.
	f.on("Connect", func(dbus.ObjectPath, []any) ([]any, error) { return nil, nil })
	_, err = a.Connect(ctx, fakeID)
	wantErr(t, err, ErrDisconnected)
}

func TestBluezRestart(t *testing.T) {
	f := newFakeBluez(t)
	ctx, a := openFake(t, f, Config{})
	c, err := a.Connect(ctx, fakeID)
	check(t, err)
	f.on("StartDiscovery", func(dbus.ObjectPath, []any) ([]any, error) {
		f.update(fakeDevicePath, deviceIface, props("Connected", false))
		f.signal("/org/freedesktop/DBus", busIface+".NameOwnerChanged", bluezName, ":1.0", "")
		return nil, nil
	})
	for _, err = range a.Scan(ctx) {
	}
	wantErr(t, err, ErrUnsupported)
	<-c.Done()
	if !errors.Is(c.Err(), ErrDisconnected) || errors.Is(c.Err(), ErrUnsupported) {
		t.Errorf("connection error = %v", c.Err())
	}
	c, err = a.Connect(ctx, fakeID)
	check(t, err)
	check(t, c.Close())
}

func TestBluezPasskey(t *testing.T) {
	f := newFakeBluez(t)
	asked := make(chan DeviceID, 1)
	waiting := make(chan struct{}, 2)
	canceled := make(chan struct{}, 2)
	ctx, a := openFake(t, f, Config{Passkey: func(ctx context.Context, id DeviceID) (uint32, error) {
		select {
		case asked <- id:
			return 12345, nil
		default:
		}
		waiting <- struct{}{}
		<-ctx.Done()
		canceled <- struct{}{}
		return 0, ctx.Err()
	}})
	if f.count("RegisterAgent") != 1 || f.count("RequestDefaultAgent") != 1 {
		t.Error("the agent wasn't registered")
	}
	if m := f.callAgent("RequestPasskey", fakeDevicePath); m.Type != dbus.TypeError {
		t.Errorf("reply for a device that isn't in use = %v", m)
	}
	c, err := a.Connect(ctx, fakeID)
	check(t, err)
	if m := f.callAgent("RequestPasskey", fakeDevicePath); len(m.Body) != 1 || m.Body[0] != uint32(12345) {
		t.Errorf("reply = %v", m)
	}
	if m := f.callAgent("RequestConfirmation", fakeDevicePath, uint32(1)); m.Type != dbus.TypeError {
		t.Errorf("reply to a confirmation = %v", m)
	}
	// Nothing receives from asked, so the next question waits until the connection ends.
	go f.callAgent("RequestPasskey", fakeDevicePath)
	<-waiting
	check(t, c.Close())
	<-canceled

	c, err = a.Connect(ctx, fakeID)
	check(t, err)
	answered := make(chan struct{})
	go func() {
		f.callAgent("RequestPasskey", fakeDevicePath)
		close(answered)
	}()
	<-waiting
	f.set(fakeDevicePath, deviceIface, "Connected", false)
	<-c.Done()
	<-answered
	if !errors.Is(c.Err(), ErrPairingFailed) || !errors.Is(c.Err(), ErrDisconnected) {
		t.Errorf("error after a failed pairing = %v", c.Err())
	}
}
