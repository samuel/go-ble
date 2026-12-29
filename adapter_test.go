package ble

import (
	"context"
	"errors"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

var testID = AddressID([6]byte{1, 2, 3, 4, 5, 6})

func wantErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("error = %v, want %v", err, target)
	}
	if _, ok := errors.AsType[*OpError](err); !ok {
		t.Fatalf("error %v (%T) is not an *OpError", err, err)
	}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// testAdapter returns an adapter that is closed when the test ends.
func testAdapter(t *testing.T, f *fakeAdapter) *Adapter {
	a := newAdapter(f)
	t.Cleanup(func() { check(t, a.Close()) })
	return a
}

func TestOpen(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := Open(ctx)
	wantErr(t, err, context.Canceled)
}

// scanEvery reports an advertisement each second, with a count as its RSSI, until ctx ends.
func scanEvery(ctx context.Context, _ []UUID, found func(Advertisement)) error {
	for i := 1; ; i++ {
		select {
		case <-time.After(time.Second):
			found(Advertisement{ID: testID, RSSI: i})
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func TestScanEndsWithContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := testAdapter(t, &fakeAdapter{scan: scanEvery})
		for range 2 { // The adapter can scan again.
			ctx, cancel := context.WithTimeout(t.Context(), 3500*time.Millisecond)
			var got []int
			for ad, err := range a.Scan(ctx, testService) {
				check(t, err)
				got = append(got, ad.RSSI)
			}
			cancel()
			if len(got) != 3 || got[0] != 1 || got[2] != 3 {
				t.Fatalf("scan results = %v", got)
			}
		}
	})
}

func TestScanStopsBeforeLoopExits(t *testing.T) {
	stopped := false
	a := testAdapter(t, &fakeAdapter{scan: func(ctx context.Context, services []UUID, found func(Advertisement)) error {
		if len(services) != 1 || services[0] != testService {
			t.Errorf("services = %v", services)
		}
		found(Advertisement{ID: testID})
		<-ctx.Done()
		stopped = true
		return ctx.Err()
	}})
	for _, err := range a.Scan(t.Context(), testService) {
		check(t, err)
		break
	}
	if !stopped {
		t.Fatal("scan still running after the loop")
	}
}

func TestScanErrorIsLast(t *testing.T) {
	a := testAdapter(t, &fakeAdapter{scan: func(_ context.Context, _ []UUID, found func(Advertisement)) error {
		found(Advertisement{RSSI: 1})
		found(Advertisement{RSSI: 2})
		return ErrPoweredOff
	}})
	var ads int
	var last error
	for _, err := range a.Scan(t.Context()) {
		if last != nil {
			t.Fatal("iteration after the error")
		}
		if err == nil {
			ads++
		}
		last = err
	}
	wantErr(t, last, ErrPoweredOff)
	if ads != 2 {
		t.Fatalf("%d advertisements before the error, want 2", ads)
	}
}

func TestScanSlowLoopDropsOldest(t *testing.T) {
	const total = scanBuffer + 10
	a := testAdapter(t, &fakeAdapter{scan: func(ctx context.Context, _ []UUID, found func(Advertisement)) error {
		for i := range total {
			found(Advertisement{RSSI: i})
		}
		return nil
	}})
	last := -1
	for ad, err := range a.Scan(t.Context()) {
		check(t, err)
		if ad.RSSI <= last {
			t.Fatalf("%d after %d", ad.RSSI, last)
		}
		last = ad.RSSI
		if last < total-1 {
			time.Sleep(time.Millisecond)
		}
	}
	if last != total-1 {
		t.Fatalf("newest advertisement = %d, want %d", last, total-1)
	}
}

func TestScanBusyAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeAdapter{scan: scanEvery}
		a := newAdapter(f)
		var last error
		for _, err := range a.Scan(t.Context()) {
			if err != nil {
				last = err
				continue
			}
			for _, err := range a.Scan(t.Context()) {
				wantErr(t, err, ErrBusy)
			}
			check(t, a.Close()) // closing from inside the loop must not deadlock
		}
		wantErr(t, last, os.ErrClosed)
		for _, err := range a.Scan(t.Context()) {
			wantErr(t, err, os.ErrClosed)
		}
		check(t, a.Close())
		if f.closed != 1 {
			t.Fatalf("backend closed %d times", f.closed)
		}
	})
}

func TestConnectErrors(t *testing.T) {
	a := testAdapter(t, &fakeAdapter{connect: func(ctx context.Context, _ DeviceID) (connBackend, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	_, err := a.Connect(t.Context(), DeviceID{})
	wantErr(t, err, ErrNotFound)
	for range 2 { // A failed attempt doesn't leave the device busy.
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		_, err = a.Connect(ctx, testID)
		cancel()
		wantErr(t, err, context.DeadlineExceeded)
	}
	check(t, a.Close())
	_, err = a.Connect(t.Context(), testID)
	wantErr(t, err, os.ErrClosed)
}

func TestConnectBusyUntilClosed(t *testing.T) {
	a := newAdapter(&fakeAdapter{})
	c, err := a.Connect(t.Context(), testID)
	check(t, err)
	_, err = a.Connect(t.Context(), testID)
	wantErr(t, err, ErrBusy)
	check(t, c.Close())
	c, err = a.Connect(t.Context(), testID)
	check(t, err)
	if c.ID() != testID {
		t.Fatalf("ID = %v", c.ID())
	}
}

func TestCloseDuringConnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		late := newFakeConn()
		f := &fakeAdapter{connect: func(ctx context.Context, _ DeviceID) (connBackend, error) {
			<-ctx.Done()
			return late, nil // The connection completes as it is canceled.
		}}
		a := newAdapter(f)
		result := make(chan error)
		go func() {
			_, err := a.Connect(context.Background(), testID)
			result <- err
		}()
		synctest.Wait()
		go func() { _ = a.Close() }()
		wantErr(t, <-result, os.ErrClosed)
		synctest.Wait()
		if late.closed != 1 || f.closed != 1 {
			t.Fatalf("connection closed %d times and adapter %d, want 1 and 1", late.closed, f.closed)
		}
	})
}

func TestAdapterCloseClosesConnections(t *testing.T) {
	f := &fakeAdapter{}
	a := newAdapter(f)
	c1, err := a.Connect(t.Context(), testID)
	check(t, err)
	c2, err := a.Connect(t.Context(), AddressID([6]byte{9}))
	check(t, err)
	check(t, a.Close())
	for i, c := range []*Conn{c1, c2} {
		<-c.Done()
		if c.Err() != os.ErrClosed || f.conns[i].closed != 1 {
			t.Fatalf("connection %d: error %v, closed %d times", i, c.Err(), f.conns[i].closed)
		}
	}
}
