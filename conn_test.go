package ble

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func connect(t *testing.T) (*Conn, *fakeConn, *Characteristic) {
	t.Helper()
	f := &fakeAdapter{}
	a := testAdapter(t, f)
	c, err := a.Connect(t.Context(), testID)
	check(t, err)
	ch, err := c.Characteristic(t.Context(), testService, testChar)
	check(t, err)
	return c, f.conns[0], ch
}

func TestDiscovery(t *testing.T) {
	c, fake, _ := connect(t)
	ctx := t.Context()
	services, err := c.Services(ctx)
	check(t, err)
	if len(services) != 1 || services[0].UUID() != testService {
		t.Fatalf("services = %v", services)
	}
	chars, err := services[0].Characteristics(ctx)
	check(t, err)
	if len(chars) != 2 || chars[1].UUID() != readOnly || chars[1].Properties() != PropertyRead {
		t.Fatalf("characteristics = %v", chars)
	}
	_, err = c.Characteristic(ctx, UUID16(1), testChar)
	wantErr(t, err, ErrNotFound)
	_, err = c.Characteristic(ctx, testService, UUID16(1))
	wantErr(t, err, ErrNotFound)
	fake.fail["characteristics"] = ATTInsufficientResources
	_, err = c.Characteristic(ctx, testService, testChar)
	wantErr(t, err, ATTInsufficientResources)
}

func TestReadAndWrite(t *testing.T) {
	c, fake, ch := connect(t)
	ctx := t.Context()
	v, err := ch.Read(ctx)
	check(t, err)
	if string(v) != "value" {
		t.Fatalf("value = %q", v)
	}
	check(t, ch.Write(ctx, make([]byte, 512)))
	wantErr(t, ch.Write(ctx, make([]byte, 513)), ErrTooLong)
	check(t, ch.WriteWithoutResponse(ctx, make([]byte, c.MaxWriteWithoutResponse())))
	wantErr(t, ch.WriteWithoutResponse(ctx, make([]byte, c.MaxWriteWithoutResponse()+1)), ErrTooLong)
	if len(fake.written) != 2 {
		t.Fatalf("%d values written, want 2", len(fake.written))
	}
	fake.fail["read"] = ATTReadNotPermitted
	v, err = ch.Read(ctx)
	wantErr(t, err, ATTReadNotPermitted)
	if v != nil {
		t.Fatalf("value with an error = %q", v)
	}

	ro, err := c.Characteristic(ctx, testService, readOnly)
	check(t, err)
	wantErr(t, ro.Write(ctx, nil), ErrUnsupported)
	wantErr(t, ro.WriteWithoutResponse(ctx, nil), errors.ErrUnsupported)
	_, err = ro.Subscribe(ctx)
	wantErr(t, err, ErrUnsupported)
}

// operations runs each operation that waits for the device, by the fake's name for it.
var operations = map[string]func(context.Context, *Conn, *Characteristic) error{
	"services": func(ctx context.Context, c *Conn, _ *Characteristic) error {
		_, err := c.Services(ctx)
		return err
	},
	"characteristics": func(ctx context.Context, c *Conn, _ *Characteristic) error {
		_, err := c.Characteristic(ctx, testService, testChar)
		return err
	},
	"read":    func(ctx context.Context, _ *Conn, ch *Characteristic) error { _, err := ch.Read(ctx); return err },
	"write":   func(ctx context.Context, _ *Conn, ch *Characteristic) error { return ch.Write(ctx, nil) },
	"command": func(ctx context.Context, _ *Conn, ch *Characteristic) error { return ch.WriteWithoutResponse(ctx, nil) },
	"subscribe": func(ctx context.Context, _ *Conn, ch *Characteristic) error {
		_, err := ch.Subscribe(ctx)
		return err
	},
}

func TestBlockedOperations(t *testing.T) {
	ends := map[string]struct {
		end  func(*Conn, *fakeConn, context.CancelFunc)
		want error
	}{
		"cancel":     {func(_ *Conn, _ *fakeConn, cancel context.CancelFunc) { cancel() }, context.Canceled},
		"disconnect": {func(_ *Conn, f *fakeConn, _ context.CancelFunc) { f.drop(ErrDisconnected) }, ErrDisconnected},
		"close":      {func(c *Conn, _ *fakeConn, _ context.CancelFunc) { _ = c.Close() }, os.ErrClosed},
	}
	for name, run := range operations {
		for how, end := range ends {
			t.Run(name+"/"+how, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					c, fake, ch := connect(t)
					fake.block[name] = true
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					result := make(chan error)
					// The second call is waiting for the first.
					for range 2 {
						go func() { result <- run(ctx, c, ch) }()
					}
					synctest.Wait()
					end.end(c, fake, cancel)
					for range 2 {
						wantErr(t, <-result, end.want)
					}
					if how != "cancel" {
						wantErr(t, run(t.Context(), c, ch), end.want)
						return
					}
					delete(fake.block, name)
					check(t, run(t.Context(), c, ch))
				})
			})
		}
	}
}

func TestRequestsDoNotOverlap(t *testing.T) {
	c, fake, ch := connect(t)
	var wg sync.WaitGroup
	for name, run := range operations {
		if name == "subscribe" {
			continue
		}
		for range 20 {
			wg.Go(func() {
				if err := run(t.Context(), c, ch); err != nil {
					t.Error(err)
				}
			})
		}
	}
	wg.Wait()
	if fake.overlap {
		t.Fatal("requests overlapped")
	}
}

func TestWriteWithoutResponseDuringRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, fake, ch := connect(t)
		fake.block["read"] = true
		ctx, cancel := context.WithCancel(t.Context())
		go func() { _, _ = ch.Read(ctx) }()
		synctest.Wait()
		check(t, ch.WriteWithoutResponse(t.Context(), []byte("x")))
		cancel()
		synctest.Wait()
	})
}

func TestDisconnect(t *testing.T) {
	f := &fakeAdapter{}
	a := testAdapter(t, f)
	c, err := a.Connect(t.Context(), testID)
	check(t, err)
	if c.Err() != nil {
		t.Fatalf("Err while connected = %v", c.Err())
	}
	reason := fmt.Errorf("%w: timed out", ErrDisconnected)
	f.conns[0].drop(reason)
	<-c.Done()
	if c.Err() != reason {
		t.Fatalf("Err = %v, want %v", c.Err(), reason)
	}
	// The device can be connected as soon as Done is closed, without calling Close.
	c2, err := a.Connect(t.Context(), testID)
	check(t, err)
	check(t, c.Close())
	if c.Err() != reason || c2.Err() != nil || f.conns[0].closed != 1 {
		t.Fatalf("after Close: Err = %v, second connection = %v, closed %d times", c.Err(), c2.Err(), f.conns[0].closed)
	}
	_, err = a.Connect(t.Context(), testID)
	wantErr(t, err, ErrBusy) // Closing the old connection didn't release the new one.
}

func TestConcurrentClose(t *testing.T) {
	c, fake, ch := connect(t)
	sub, err := ch.Subscribe(t.Context())
	check(t, err)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := c.Close(); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() { _, _ = ch.Read(t.Context()) })
		wg.Go(func() { _, _ = sub.Next(t.Context()) })
		wg.Go(func() { fake.notify([]byte("x")) })
		wg.Go(func() { fake.drop(ErrDisconnected) })
	}
	wg.Wait()
	if fake.closed != 1 {
		t.Fatalf("closed %d times", fake.closed)
	}
}

func TestSubscriptionOrderAndDisconnect(t *testing.T) {
	_, fake, ch := connect(t)
	sub, err := ch.Subscribe(t.Context())
	check(t, err)
	go func() {
		for i := range 1000 {
			fake.notify([]byte{byte(i >> 8), byte(i)})
		}
		fake.drop(ErrDisconnected)
	}()
	for i := range 1000 {
		v, err := sub.Next(t.Context())
		check(t, err)
		if !bytes.Equal(v, []byte{byte(i >> 8), byte(i)}) {
			t.Fatalf("value %d = %v", i, v)
		}
	}
	for range 2 {
		_, err = sub.Next(t.Context())
		wantErr(t, err, ErrDisconnected)
	}
	check(t, sub.Unsubscribe(t.Context()))
	_, err = sub.Next(t.Context())
	wantErr(t, err, os.ErrClosed)
}

func TestSubscriptionNextCanceled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, fake, ch := connect(t)
		sub, err := ch.Subscribe(t.Context())
		check(t, err)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err = sub.Next(ctx)
		wantErr(t, err, context.DeadlineExceeded)
		fake.notify([]byte("kept"))
		v, err := sub.Next(t.Context())
		check(t, err)
		if string(v) != "kept" {
			t.Fatalf("value = %q", v)
		}
	})
}

func TestSubscriptionSeveralReaders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, fake, ch := connect(t)
		sub, err := ch.Subscribe(t.Context())
		check(t, err)
		var wg sync.WaitGroup
		for range 5 {
			wg.Go(func() {
				if _, err := sub.Next(t.Context()); err != nil {
					t.Error(err)
				}
			})
		}
		synctest.Wait()
		for range 5 {
			fake.notify([]byte("x"))
		}
		wg.Wait()
	})
}

func TestUnsubscribe(t *testing.T) {
	_, fake, ch := connect(t)
	ctx := t.Context()
	sub, err := ch.Subscribe(ctx)
	check(t, err)
	_, err = ch.Subscribe(ctx)
	wantErr(t, err, ErrBusy)

	fake.notify([]byte("unread"))
	fake.fail["unsubscribe"] = ATTUnlikelyError
	wantErr(t, sub.Unsubscribe(ctx), ATTUnlikelyError)
	_, err = sub.Next(ctx)
	wantErr(t, err, os.ErrClosed)
	delete(fake.fail, "unsubscribe")
	check(t, sub.Unsubscribe(ctx))

	again, err := ch.Subscribe(ctx)
	check(t, err)
	check(t, sub.Unsubscribe(ctx)) // The old subscription doesn't affect the new one.
	fake.notify([]byte("new"))
	v, err := again.Next(ctx)
	check(t, err)
	if string(v) != "new" {
		t.Fatalf("value = %q", v)
	}
}

func TestSubscribeFailure(t *testing.T) {
	_, fake, ch := connect(t)
	fake.fail["subscribe"] = ErrPairingFailed
	_, err := ch.Subscribe(t.Context())
	wantErr(t, err, ErrPairingFailed)
	delete(fake.fail, "subscribe")
	_, err = ch.Subscribe(t.Context())
	check(t, err)
}

func TestSubscriptionOverflow(t *testing.T) {
	c, fake, ch := connect(t)
	sub, err := ch.Subscribe(t.Context())
	check(t, err)
	value := make([]byte, 512-valueOverhead)
	const fits = maxUnread / 512
	for range fits + 5 {
		fake.notify(value)
	}
	for range fits {
		_, err := sub.Next(t.Context())
		check(t, err)
	}
	_, err = sub.Next(t.Context())
	wantErr(t, err, ErrOverflow)
	if c.Err() != nil {
		t.Fatalf("connection ended: %v", c.Err())
	}
	check(t, sub.Unsubscribe(t.Context()))
	_, err = ch.Subscribe(t.Context())
	check(t, err)
}
