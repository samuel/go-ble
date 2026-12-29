package main

import (
	"bytes"
	"context"
	"errors"
	"iter"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"samuelks.com/ble"
)

var (
	near = ble.AddressID([6]byte{0xaa})
	far  = ble.AddressID([6]byte{0xbb})
	anon = ble.AddressID([6]byte{0xcc})
)

// fakeScan yields its advertisements, then waits for the context, or fails if err is set.
func fakeScan(err error, ads ...ble.Advertisement) func(context.Context) (scanFunc, error) {
	scan := func(ctx context.Context, services ...ble.UUID) iter.Seq2[ble.Advertisement, error] {
		return func(yield func(ble.Advertisement, error) bool) {
			for _, ad := range ads {
				if len(services) > 0 && !slices.ContainsFunc(services, func(u ble.UUID) bool { return slices.Contains(ad.Services, u) }) {
					continue
				}
				if !yield(ad, nil) {
					return
				}
			}
			if err != nil {
				yield(ble.Advertisement{}, err)
				return
			}
			<-ctx.Done()
		}
	}
	return func(context.Context) (scanFunc, error) { return scan, nil }
}

var ads = []ble.Advertisement{
	{ID: far, LocalName: "Far\x1b[2J", RSSI: -90},
	{ID: near, RSSI: -70, Services: []ble.UUID{ble.UUID16(0x180f)}, Connectable: true},
	{ID: near, LocalName: "Near", RSSI: -40, Services: []ble.UUID{ble.UUID16(0x180d)}, ManufacturerData: []ble.ManufacturerData{{Company: 0x4c, Data: []byte{1, 2}}}},
	{ID: near, RSSI: -50, ServiceData: []ble.ServiceData{{Service: ble.UUID16(0x180f), Data: []byte{0x64}}}},
	{ID: anon, RSSI: -60},
}

func TestRun(t *testing.T) {
	for _, tt := range []struct {
		name, args, want, stderr string
	}{
		{"table", "", `ID                 RSSI  NAME          SERVICES
AA:00:00:00:00:00  -50   Near          180d 180f
BB:00:00:00:00:00  -90   "Far\x1b[2J"
`, "1 without a name"},
		{"all", "-all -t 1s", `ID                 RSSI  NAME          SERVICES
AA:00:00:00:00:00  -50   Near          180d 180f
CC:00:00:00:00:00  -60
BB:00:00:00:00:00  -90   "Far\x1b[2J"
`, ""},
		{"filters", "-name nEa -service 180d", `ID                 RSSI  NAME  SERVICES
AA:00:00:00:00:00  -40   Near  180d
`, ""},
		{"json", "-json -name near", `[
  {
    "id": "AA:00:00:00:00:00",
    "name": "Near",
    "rssi": -50,
    "connectable": true,
    "services": [
      "180d",
      "180f"
    ],
    "manufacturer_data": {
      "004c": "0102"
    },
    "service_data": {
      "180f": "64"
    }
  }
]
`, ""},
		{"json none", "-json -name nothing", "[]\n", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var out, errOut bytes.Buffer
				start := time.Now()
				if err := run(t.Context(), strings.Fields(tt.args), &out, &errOut, fakeScan(nil, ads...)); err != nil {
					t.Fatal(err)
				}
				if out.String() != tt.want {
					t.Errorf("output:\n%s\nwant:\n%s", out.String(), tt.want)
				}
				if !strings.Contains(errOut.String(), tt.stderr) || tt.stderr == "" && errOut.Len() > 0 {
					t.Errorf("stderr = %q", errOut.String())
				}
				if d := time.Since(start); d > 5*time.Second {
					t.Errorf("scanned for %v", d)
				}
			})
		})
	}
}

func TestRunErrors(t *testing.T) {
	var out, errOut bytes.Buffer
	if err := run(t.Context(), nil, &out, &errOut, fakeScan(ble.ErrPoweredOff, ads...)); !errors.Is(err, ble.ErrPoweredOff) {
		t.Errorf("error = %v", err)
	}
	denied := func(context.Context) (scanFunc, error) { return nil, ble.ErrNotAuthorized }
	if err := run(t.Context(), nil, &out, &errOut, denied); !errors.Is(err, ble.ErrNotAuthorized) {
		t.Errorf("error = %v", err)
	}
	for _, args := range []string{"-service xyz", "extra", "-nope"} {
		if err := run(t.Context(), strings.Fields(args), &out, &errOut, fakeScan(nil)); err == nil {
			t.Errorf("%s: no error", args)
		}
	}
	if out.Len() > 0 {
		t.Errorf("output with an error: %q", out.String())
	}
}
