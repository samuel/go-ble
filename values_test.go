package ble

import (
	"encoding/json"
	"errors"
	"io/fs"
	"testing"
)

func TestUUID(t *testing.T) {
	const long = "0000180f-0000-1000-8000-00805f9b34fb"
	for _, s := range []string{"180f", "180F", "0000180f", long, "0000180F-0000-1000-8000-00805F9B34FB"} {
		u, err := ParseUUID(s)
		if err != nil || u != UUID16(0x180f) || u.String() != long {
			t.Errorf("ParseUUID(%q) = %v, %v", s, u, err)
		}
	}
	if v, ok := UUID32(0x12345678).Short(); !ok || v != 0x12345678 {
		t.Errorf("Short = %#x, %v", v, ok)
	}
	custom := MustParseUUID("19ed82ae-ed21-4c9d-4145-228e61fe0000")
	if _, ok := custom.Short(); ok {
		t.Error("custom UUID has a short form")
	}
	for _, s := range []string{"", "180", "180g", "0000180f0000100080000080005f9b34fb", "0000180f-0000-1000-8000+00805f9b34fb", "0000180f-0000-1000-8000-00805f9b34fg"} {
		if u, err := ParseUUID(s); err == nil {
			t.Errorf("ParseUUID(%q) = %v, want an error", s, u)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("MustParseUUID didn't panic")
		}
	}()
	MustParseUUID("x")
}

func TestDeviceID(t *testing.T) {
	addr, err := ParseDeviceID("80:e1:26:00:0a:01")
	if err != nil || addr != AddressID([6]byte{0x80, 0xe1, 0x26, 0, 0x0a, 1}) || addr.String() != "80:E1:26:00:0A:01" {
		t.Errorf("address = %v, %v", addr, err)
	}
	if b, ok := addr.Address(); !ok || b[0] != 0x80 {
		t.Errorf("Address = %v, %v", b, ok)
	}
	if _, ok := addr.UUID(); ok {
		t.Error("address has a UUID")
	}
	const s = "e2b5a1c4-0000-4000-8000-000000000001"
	id, err := ParseDeviceID(s)
	if err != nil || id.String() != s || id != UUIDID(MustParseUUID(s)) {
		t.Errorf("UUID = %v, %v", id, err)
	}
	for _, s := range []string{"", "180f", "80:e1:26:00:0a", "80-e1-26-00-0a-01", "8:0e:1:260:00a:01", "80:e1:26:00:0a:0g"} {
		if id, err := ParseDeviceID(s); err == nil {
			t.Errorf("ParseDeviceID(%q) = %v, want an error", s, id)
		}
	}
	if !(DeviceID{}).IsZero() || addr.IsZero() || AddressID([6]byte{}).IsZero() {
		t.Error("IsZero is wrong")
	}
}

func TestTextMarshaling(t *testing.T) {
	type saved struct {
		Device, None DeviceID
		Service      UUID
	}
	in := saved{Device: testID, Service: testService}
	b, err := json.Marshal(in)
	check(t, err)
	var out saved
	check(t, json.Unmarshal(b, &out))
	if in != out {
		t.Fatalf("%s decoded as %v", b, out)
	}
	if json.Unmarshal([]byte(`{"Device":"x"}`), &out) == nil || json.Unmarshal([]byte(`{"Service":"x"}`), &out) == nil {
		t.Fatal("invalid text accepted")
	}
}

func TestErrors(t *testing.T) {
	for _, tt := range []struct{ err, is error }{
		{ErrUnsupported, errors.ErrUnsupported}, {ErrNotAuthorized, fs.ErrPermission}, {ErrNotFound, fs.ErrNotExist},
	} {
		if !errors.Is(opError("x", "", tt.err), tt.is) {
			t.Errorf("%v doesn't match %v", tt.err, tt.is)
		}
	}
	err := opError("read", "2a37", ATTReadNotPermitted)
	if got, want := err.Error(), "ble: read 2a37: device returned read not permitted (ATT error 0x02)"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
	if got, want := opError("scan", "", ATTError(0x80)).Error(), "ble: scan: device returned ATT error 0x80"; got != want {
		t.Errorf("error = %q, want %q", got, want)
	}
	if opError("outer", "", err) != err || opError("x", "", nil) != nil {
		t.Error("opError wrapped nil or an OpError")
	}
}

func TestPropertiesString(t *testing.T) {
	if got, want := (PropertyRead | PropertyIndicate).String(), "read, indicate"; got != want {
		t.Errorf("String = %q, want %q", got, want)
	}
	if got := Properties(0).String(); got != "" {
		t.Errorf("String of none = %q", got)
	}
}
