package ble

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/ebitengine/purego/objc"
)

// onQueue runs f where CoreBluetooth objects can be used.
func onQueue(t *testing.T, f func()) {
	t.Helper()
	check(t, load())
	sharedQueue().do(f)
}

func TestObjCConversions(t *testing.T) {
	onQueue(t, func() {
		for _, s := range []string{"", "Heart rate ♥"} {
			if got := goString(nsString(s)); got != s {
				t.Errorf("string %q converted to %q", s, got)
			}
		}
		for _, b := range [][]byte{{}, {0, 1, 0}} {
			if got := goBytes(nsData(b)); got == nil || !bytes.Equal(got, b) {
				t.Errorf("data %v converted to %v", b, got)
			}
		}
		uuids := []UUID{testService, UUID32(0x12345678), MustParseUUID("19ed82ae-ed21-4c9d-4145-228e61fe0000")}
		if got := goUUIDs(cbUUIDs(uuids)); !slices.Equal(got, uuids) {
			t.Errorf("UUIDs %v converted to %v", uuids, got)
		}
		if goString(0) != "" || len(goBytes(0)) != 0 || goUUIDs(0) != nil || goError(0) != nil || cbUUIDs(nil) != 0 {
			t.Error("nil isn't converted to a zero value")
		}
	})
}

func TestQueueConcurrent(t *testing.T) {
	check(t, load())
	n := 0 // The queue runs one function at a time, so this isn't a race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 500 {
				sharedQueue().do(func() { n++ })
			}
		})
	}
	wg.Wait()
	if n != 4000 {
		t.Fatalf("ran %d functions, want 4000", n)
	}
}

func TestConvertError(t *testing.T) {
	check(t, load())
	for _, tt := range []struct {
		domain string
		code   int
		want   error
	}{
		{attErrorDomain, 2, ATTReadNotPermitted},
		{attErrorDomain, 5, ErrPairingFailed},
		{attErrorDomain, 15, ATTInsufficientEncryption},
		{cbErrorDomain, cbErrorPeripheralDisconnected, ErrDisconnected},
		{cbErrorDomain, cbErrorEncryptionTimedOut, ErrDisconnected},
		{cbErrorDomain, cbErrorPeerRemovedPairingInformation, ErrPairingFailed},
	} {
		if err := convertError(tt.domain, tt.code, "text"); !errors.Is(err, tt.want) {
			t.Errorf("%s %d = %v, want %v", tt.domain, tt.code, err, tt.want)
		}
	}
	if err := convertError("other", 5, "text"); err.Error() != "text" {
		t.Errorf("other domain = %v", err)
	}
	onQueue(t, func() {
		e := send(class("NSError"), "errorWithDomain:code:userInfo:", nsString(attErrorDomain), 3, objc.ID(0))
		if err := goError(e); err != ATTWriteNotPermitted {
			t.Errorf("NSError = %v", err)
		}
	})
}

// A canceled call's late result must not be taken for the next call's.
func TestCanceledCall(t *testing.T) {
	check(t, load())
	l := newLink(&central{q: sharedQueue()}, 1)
	key := callKey{callRead, 2}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	started := 0
	start := func() { started++ }
	if _, err := l.do(ctx, key, start); !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
	type result struct {
		v   []byte
		err error
	}
	second := make(chan result)
	secondStarted := make(chan struct{})
	go func() {
		v, err := l.do(t.Context(), key, func() { start(); close(secondStarted) })
		second <- result{v, err}
	}()
	finish := func(s string) { l.c.q.do(func() { l.finish(callRead, 2, []byte(s), nil) }) }
	finish("first")
	<-secondStarted
	finish("second")
	if r := <-second; string(r.v) != "second" || r.err != nil || started != 2 {
		t.Fatalf("second call = %q, %v; %d started", r.v, r.err, started)
	}

	l.c.q.do(func() { l.ended(ErrDisconnected) })
	if _, err := l.do(t.Context(), key, start); err != ErrDisconnected || started != 2 {
		t.Fatalf("after the end: %v", err)
	}
}
