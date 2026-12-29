package ble

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestHardware uses the device whose name contains BLE_TEST_DEVICE. It only reads and subscribes to
// the standard battery service, which the device must have.
func TestHardware(t *testing.T) {
	name := os.Getenv("BLE_TEST_DEVICE")
	if name == "" {
		t.Skip("BLE_TEST_DEVICE isn't set")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	a, err := Open(ctx)
	check(t, err)
	defer func() { check(t, a.Close()) }()

	var id DeviceID
	scanCtx, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	for ad, err := range a.Scan(scanCtx) {
		check(t, err)
		if strings.Contains(ad.LocalName, name) {
			t.Logf("found %+v", ad)
			id = ad.ID
			break
		}
	}
	if id.IsZero() {
		t.Fatal("device not found")
	}

	battery, level := UUID16(0x180f), UUID16(0x2a19)
	readLevel := func(c *Conn) *Characteristic {
		t.Helper()
		ch, err := c.Characteristic(ctx, battery, level)
		check(t, err)
		v, err := ch.Read(ctx)
		check(t, err)
		if len(v) != 1 || v[0] > 100 {
			t.Fatalf("battery level = %v", v)
		}
		return ch
	}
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
		t.Logf("connected in %v, max write %d", time.Since(start).Round(time.Millisecond), c.MaxWriteWithoutResponse())
		readLevel(c)
		check(t, c.Close())
		if c.Err() != os.ErrClosed || c.MaxWriteWithoutResponse() <= 0 {
			t.Fatalf("after Close: %v, max write %d", c.Err(), c.MaxWriteWithoutResponse())
		}
	}

	c, err := a.Connect(ctx, id)
	check(t, err)
	services, err := c.Services(ctx)
	check(t, err)
	for _, s := range services {
		chars, err := s.Characteristics(ctx)
		check(t, err)
		for _, ch := range chars {
			t.Logf("%v %v: %v", s.UUID(), ch.UUID(), ch.Properties())
		}
	}
	_, err = c.Characteristic(ctx, battery, UUID16(0xfff0))
	wantErr(t, err, ErrNotFound)
	ch := readLevel(c)
	if ch.Properties()&PropertyNotify != 0 {
		for range 3 {
			canceled, cancel := context.WithTimeout(ctx, time.Millisecond)
			if sub, err := ch.Subscribe(canceled); err == nil {
				check(t, sub.Unsubscribe(ctx))
			}
			cancel()
			sub, err := ch.Subscribe(ctx)
			check(t, err)
			readLevel(c)
			check(t, sub.Unsubscribe(ctx))
		}
	}
	// Closing the adapter ends a connection that is in use.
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
