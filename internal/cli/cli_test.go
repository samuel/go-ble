package cli

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"samuelks.com/ble"
)

func TestUUIDs(t *testing.T) {
	custom := ble.MustParseUUID("19ed82ae-ed21-4c9d-4145-228e61fe0000")
	got := UUIDs([]ble.UUID{ble.UUID16(0x180f), ble.UUID32(0x12345678), custom})
	if want := "180f 12345678 19ed82ae-ed21-4c9d-4145-228e61fe0000"; got != want {
		t.Errorf("UUIDs = %q, want %q", got, want)
	}
}

func TestText(t *testing.T) {
	for in, want := range map[string]string{
		"Heart ♥":      "Heart ♥",
		"":             "",
		"a\u00a0b":     "a\u00a0b",
		"a\x1b[2Jb":    `"a\x1b[2Jb"`,
		"two\nlines":   `"two\nlines"`,
		"\xff invalid": `"\xff invalid"`,
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestReadPasskey(t *testing.T) {
	for text, want := range map[string]uint32{"012345\n": 12345, " 7 \r\n": 7, "x\n": 0, "1": 0} {
		code, err := readPasskey(t.Context(), strings.NewReader(text))
		if code != want || (err == nil) != (want != 0) {
			t.Errorf("%q = %d, %v", text, code, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r, w := io.Pipe()
	defer w.Close() //nolint:errcheck // it can't fail
	if _, err := readPasskey(ctx, r); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v", err)
	}
}
