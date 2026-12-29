package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"samuelks.com/ble"
)

func TestParse(t *testing.T) {
	o, err := parse(strings.Fields("-subscribe 2a37 -n 3 -timeout 5s Name"), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if o.device != "Name" || *o.subscribe != ble.UUID16(0x2a37) || o.read != nil || o.count != 3 || o.timeout != 5*time.Second {
		t.Errorf("options = %+v", o)
	}
	for _, args := range []string{"", "a b", "-read x a", "-read 2a19 -subscribe 2a19 a", "-n -1 a"} {
		if _, err := parse(strings.Fields(args), io.Discard); err == nil {
			t.Errorf("%q: no error", args)
		}
	}
}

func TestFormat(t *testing.T) {
	for in, want := range map[string]string{
		"":           "(empty)",
		"\x64":       "64",
		"\x00\x01":   "0001",
		"\x00\x00":   "0000",
		"Acme\x00":   `41636d6500 "Acme"`,
		"\xff\xfe":   "fffe",
		"a\x1b[2Jbc": "611b5b324a6263",
	} {
		if got := format([]byte(in)); got != want {
			t.Errorf("format(%q) = %s, want %s", in, got, want)
		}
	}
}

type fakeValues struct {
	n   int
	err error
}

func (f *fakeValues) Next(context.Context) ([]byte, error) {
	if f.n == 0 {
		return nil, f.err
	}
	f.n--
	return []byte{0xff}, nil
}

func TestWatch(t *testing.T) {
	for _, tt := range []struct {
		name  string
		sub   fakeValues
		n     int
		lines int
		err   error
	}{
		{"count", fakeValues{n: 5}, 3, 3, nil},
		{"interrupt", fakeValues{n: 2, err: context.Canceled}, 0, 2, nil},
		{"disconnect", fakeValues{n: 1, err: ble.ErrDisconnected}, 3, 1, ble.ErrDisconnected},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := watch(t.Context(), &tt.sub, tt.n, &out); !errors.Is(err, tt.err) {
				t.Errorf("error = %v, want %v", err, tt.err)
			}
			if got := strings.Count(out.String(), "ff\n"); got != tt.lines {
				t.Errorf("printed %d values, want %d", got, tt.lines)
			}
		})
	}
}
