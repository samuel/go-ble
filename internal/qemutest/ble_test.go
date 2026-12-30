//go:build linux && qemu

package qemutest

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"samuelks.com/ble"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T) (context.Context, *ble.Adapter) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	a, err := ble.Open(ctx)
	check(t, err)
	t.Cleanup(func() { check(t, a.Close()) })
	return ctx, a
}

// find scans for the peripheral.
func find(ctx context.Context, t *testing.T, a *ble.Adapter) ble.Advertisement {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	var advertising sync.WaitGroup
	defer advertising.Wait()
	defer cancel()
	advertising.Go(func() {
		for {
			select {
			case <-time.After(200 * time.Millisecond):
			case <-ctx.Done():
				return
			}
			if err := dev.advertiseAgain(); err != nil {
				t.Errorf("advertise: %v", err)
				return
			}
		}
	})
	for {
		for ad, err := range a.Scan(ctx, service) {
			if errors.Is(err, ble.ErrPoweredOff) {
				// BlueZ announces that an adapter is on after it answers the request to turn it on.
				time.Sleep(50 * time.Millisecond)
				break
			}
			if err != nil {
				t.Fatalf("find the device: %v", err)
			}
			if ad.LocalName == deviceName {
				return ad
			}
		}
	}
}

func connect(t *testing.T) (context.Context, *ble.Conn) {
	t.Helper()
	ctx, a := open(t)
	c, err := a.Connect(ctx, find(ctx, t, a).ID)
	check(t, err)
	t.Cleanup(func() { check(t, c.Close()) })
	return ctx, c
}

func char(ctx context.Context, t *testing.T, c *ble.Conn, u ble.UUID) *ble.Characteristic {
	t.Helper()
	ch, err := c.Characteristic(ctx, service, u)
	check(t, err)
	return ch
}

func next(ctx context.Context, t *testing.T, sub *ble.Subscription, want []byte) {
	t.Helper()
	got, err := sub.Next(ctx)
	check(t, err)
	if !bytes.Equal(got, want) {
		t.Fatalf("got % x, want % x", got, want)
	}
}

func TestScan(t *testing.T) {
	ctx, a := open(t)
	ad := find(ctx, t, a)
	if !slices.Contains(ad.Services, service) {
		t.Errorf("services = %v", ad.Services)
	}
	if len(ad.ManufacturerData) != 1 || ad.ManufacturerData[0].Company != 0xffff ||
		!bytes.Equal(ad.ManufacturerData[0].Data, []byte{1, 2, 3}) {
		t.Errorf("manufacturer data = %v", ad.ManufacturerData)
	}
}

func TestReconnect(t *testing.T) {
	ctx, a := open(t)
	for range 5 {
		// BlueZ handles the events of a connection in a different order after some scans.
		c, err := a.Connect(ctx, find(ctx, t, a).ID)
		check(t, err)
		char(ctx, t, c, charValue)
		check(t, c.Close())
	}
}

func TestWriteAndRead(t *testing.T) {
	ctx, c := connect(t)
	ch := char(ctx, t, c, charValue)
	for _, want := range [][]byte{[]byte("short"), bytes.Repeat([]byte("0123456789"), 40)} {
		check(t, ch.Write(ctx, want))
		got, err := ch.Read(ctx)
		check(t, err)
		if !bytes.Equal(got, want) {
			t.Fatalf("read %q, want %q", got, want)
		}
	}
	_, err := char(ctx, t, c, charDenied).Read(ctx)
	if _, ok := errors.AsType[ble.ATTError](err); !ok {
		t.Errorf("error = %v, want an ATTError", err)
	}
}

func TestNotify(t *testing.T) {
	ctx, c := connect(t)
	sub, err := char(ctx, t, c, charOut).Subscribe(ctx)
	check(t, err)
	in := char(ctx, t, c, charIn)
	if n := c.MaxWriteWithoutResponse(); n < 200 {
		t.Fatalf("max write = %d", n)
	}
	for i := range 50 {
		p := bytes.Repeat([]byte{byte(i)}, 200)
		check(t, in.WriteWithoutResponse(ctx, p))
		next(ctx, t, sub, p)
	}
	for i := range 300 {
		check(t, dev.chars[charOut].send([]byte{byte(i), byte(i >> 8)}))
	}
	for i := range 300 {
		next(ctx, t, sub, []byte{byte(i), byte(i >> 8)})
	}
	check(t, sub.Unsubscribe(ctx))
}

func TestIndicate(t *testing.T) {
	ctx, c := connect(t)
	sub, err := char(ctx, t, c, charInd).Subscribe(ctx)
	check(t, err)
	check(t, dev.chars[charInd].send([]byte("indication")))
	next(ctx, t, sub, []byte("indication"))
	check(t, sub.Unsubscribe(ctx))
}

const powered = "org.bluez.Adapter1.Powered"

func TestPowerOff(t *testing.T) {
	ctx, a := open(t)
	c, err := a.Connect(ctx, find(ctx, t, a).ID)
	check(t, err)
	char(ctx, t, c, charValue)
	check(t, adapter(dev.bus, "hci0").SetProperty(powered, false))
	select {
	case <-c.Done():
	case <-ctx.Done():
		t.Fatal("the connection didn't end")
	}
	if err := c.Err(); !errors.Is(err, ble.ErrDisconnected) {
		t.Errorf("connection error = %v, want ErrDisconnected", err)
	}
	check(t, c.Close())
	if _, err := ble.Open(ctx); !errors.Is(err, ble.ErrPoweredOff) {
		t.Errorf("open error = %v, want ErrPoweredOff", err)
	}

	check(t, adapter(dev.bus, "hci0").SetProperty(powered, true))
	c, err = a.Connect(ctx, find(ctx, t, a).ID)
	check(t, err)
	_, err = char(ctx, t, c, charValue).Read(ctx)
	check(t, err)
	check(t, c.Close())
}

// TestPowerOffDuringRead is last because BlueZ 5.82 can crash when a connection ends before its peripheral
// answers a read.
func TestPowerOffDuringRead(t *testing.T) {
	ctx, c := connect(t)
	ch := char(ctx, t, c, charSilent)
	done := make(chan error, 1)
	go func() {
		_, err := ch.Read(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the read ended early: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	check(t, adapter(dev.bus, "hci0").SetProperty(powered, false))
	if err := <-done; !errors.Is(err, ble.ErrDisconnected) {
		t.Errorf("read error = %v, want ErrDisconnected", err)
	}
}
