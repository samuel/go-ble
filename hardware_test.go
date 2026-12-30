//go:build blehw

package ble

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests use the device whose name contains BLE_TEST_DEVICE. They don't write to it.
//
// BLE_TEST_READ is a characteristic to read, as SERVICE/CHARACTERISTIC. The default is the battery
// level. BLE_TEST_NOTIFY is one that sends values without being asked, and is optional.

// hardwareID scans for the device once.
var hardwareID = sync.OnceValues(func() (DeviceID, error) {
	name := os.Getenv("BLE_TEST_DEVICE")
	if name == "" {
		return DeviceID{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a, err := Open(ctx)
	if err != nil {
		return DeviceID{}, err
	}
	defer a.Close() //nolint:errcheck // the tests check Close
	for ad, err := range a.Scan(ctx) {
		if err != nil {
			return DeviceID{}, err
		}
		if strings.Contains(ad.LocalName, name) {
			return ad.ID, nil
		}
	}
	return DeviceID{}, ErrNotFound
})

func hardware(t *testing.T) (context.Context, *Adapter, DeviceID) {
	t.Helper()
	id, err := hardwareID()
	check(t, err)
	if id.IsZero() {
		t.Skip("BLE_TEST_DEVICE isn't set")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	a, err := Open(ctx)
	check(t, err)
	t.Cleanup(func() { check(t, a.Close()) })
	return ctx, a, id
}

// envCharacteristic returns the service and characteristic an environment variable names.
func envCharacteristic(t *testing.T, name, def string) (service, char UUID) {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		v = def
	}
	if v == "" {
		t.Skipf("%s isn't set", name)
	}
	s, c, _ := strings.Cut(v, "/")
	service, err := ParseUUID(s)
	check(t, err)
	char, err = ParseUUID(c)
	check(t, err)
	return service, char
}

func readHardware(ctx context.Context, t *testing.T, c *Conn) *Characteristic {
	t.Helper()
	service, char := envCharacteristic(t, "BLE_TEST_READ", "180f/2a19")
	ch, err := c.Characteristic(ctx, service, char)
	check(t, err)
	v, err := ch.Read(ctx)
	check(t, err)
	if len(v) == 0 {
		t.Fatal("the value is empty")
	}
	return ch
}

func TestHardwareReconnect(t *testing.T) {
	ctx, a, id := hardware(t)
	for i := range 5 {
		// A canceled attempt must not affect the next.
		short, cancel := context.WithTimeout(ctx, time.Duration(i)*20*time.Millisecond)
		if c, err := a.Connect(short, id); err == nil {
			check(t, c.Close())
		}
		cancel()
		start := time.Now()
		c, err := a.Connect(ctx, id)
		check(t, err)
		connected := time.Since(start)
		readHardware(ctx, t, c)
		t.Logf("connected in %v, max write %d", connected.Round(time.Millisecond), c.MaxWriteWithoutResponse())
		check(t, c.Close())
		if c.Err() != os.ErrClosed || c.MaxWriteWithoutResponse() <= 0 {
			t.Fatalf("after Close: %v, max write %d", c.Err(), c.MaxWriteWithoutResponse())
		}
	}
}

func TestHardwareDiscovery(t *testing.T) {
	ctx, a, id := hardware(t)
	c, err := a.Connect(ctx, id)
	check(t, err)
	services, err := c.Services(ctx)
	check(t, err)
	if len(services) == 0 {
		t.Fatal("no services")
	}
	for _, s := range services {
		chars, err := s.Characteristics(ctx)
		check(t, err)
		for _, ch := range chars {
			t.Logf("%v %v: %v", s.UUID(), ch.UUID(), ch.Properties())
		}
	}
	_, err = c.Characteristic(ctx, services[0].UUID(), UUID16(0xfff0))
	wantErr(t, err, ErrNotFound)
}

func TestHardwareSubscribe(t *testing.T) {
	ctx, a, id := hardware(t)
	c, err := a.Connect(ctx, id)
	check(t, err)
	ch := readHardware(ctx, t, c)
	if ch.Properties()&(PropertyNotify|PropertyIndicate) == 0 {
		t.Skip("the characteristic doesn't send values")
	}
	for range 3 {
		canceled, cancel := context.WithTimeout(ctx, time.Millisecond)
		if sub, err := ch.Subscribe(canceled); err == nil {
			check(t, sub.Unsubscribe(ctx))
		}
		cancel()
		sub, err := ch.Subscribe(ctx)
		check(t, err)
		readHardware(ctx, t, c)
		check(t, sub.Unsubscribe(ctx))
	}
}

func TestHardwareNotify(t *testing.T) {
	service, char := envCharacteristic(t, "BLE_TEST_NOTIFY", "")
	ctx, a, id := hardware(t)
	c, err := a.Connect(ctx, id)
	check(t, err)
	ch, err := c.Characteristic(ctx, service, char)
	check(t, err)
	sub, err := ch.Subscribe(ctx)
	check(t, err)
	for range 3 {
		v, err := sub.Next(ctx)
		check(t, err)
		t.Logf("value %x", v)
	}
	check(t, sub.Unsubscribe(ctx))
}

// Closing the adapter ends a connection that is in use.
func TestHardwareCloseDuringRead(t *testing.T) {
	ctx, a, id := hardware(t)
	c, err := a.Connect(ctx, id)
	check(t, err)
	ch := readHardware(ctx, t, c)
	reading := make(chan error)
	go func() {
		for {
			if _, err := ch.Read(ctx); err != nil {
				reading <- err
				return
			}
		}
	}()
	time.Sleep(200 * time.Millisecond)
	check(t, a.Close())
	wantErr(t, <-reading, os.ErrClosed)
}
