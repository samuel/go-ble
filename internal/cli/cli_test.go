package cli

import (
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
