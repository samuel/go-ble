package ble

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
)

// UUID identifies a service, characteristic, or descriptor. UUIDs are comparable: the 16- and
// 32-bit forms are stored as the 128-bit UUID they stand for.
type UUID [16]byte

// baseUUID is the Bluetooth Base UUID, which the short forms are offsets into.
var baseUUID = UUID{4: 0x00, 5: 0x00, 6: 0x10, 7: 0x00, 8: 0x80, 9: 0x00, 10: 0x00, 11: 0x80, 12: 0x5f, 13: 0x9b, 14: 0x34, 15: 0xfb}

// UUID16 returns the UUID for a 16-bit assigned number, such as 0x180f for the battery service.
func UUID16(v uint16) UUID { return UUID32(uint32(v)) }

// UUID32 returns the UUID for a 32-bit assigned number.
func UUID32(v uint32) UUID {
	u := baseUUID
	binary.BigEndian.PutUint32(u[:4], v)
	return u
}

// ParseUUID parses 4, 8, or 32 hex digits, the last grouped as in
// 0000180f-0000-1000-8000-00805f9b34fb. Case doesn't matter.
func ParseUUID(s string) (UUID, error) {
	switch len(s) {
	case 4, 8:
		var b [4]byte
		if _, err := hex.Decode(b[4-len(s)/2:], []byte(s)); err == nil {
			return UUID32(binary.BigEndian.Uint32(b[:])), nil
		}
	case 36:
		if s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			break
		}
		var u UUID
		if _, err := hex.Decode(u[:], []byte(s[:8]+s[9:13]+s[14:18]+s[19:23]+s[24:])); err == nil {
			return u, nil
		}
	}
	return UUID{}, fmt.Errorf("ble: invalid UUID %q", s)
}

// MustParseUUID is like ParseUUID but panics if s is invalid. It is meant for package variables.
func MustParseUUID(s string) UUID {
	u, err := ParseUUID(s)
	if err != nil {
		panic(err)
	}
	return u
}

// Short returns the assigned number of a UUID that has a 16- or 32-bit form.
func (u UUID) Short() (uint32, bool) {
	v := binary.BigEndian.Uint32(u[:4])
	return v, u == UUID32(v)
}

// String returns the 128-bit form in lowercase.
func (u UUID) String() string {
	return fmt.Sprintf("%x-%x-%x-%x-%x", u[:4], u[4:6], u[6:8], u[8:10], u[10:])
}

// MarshalText returns the same form as String.
func (u UUID) MarshalText() ([]byte, error) { return []byte(u.String()), nil }

// UnmarshalText accepts the same forms as ParseUUID.
func (u *UUID) UnmarshalText(text []byte) error {
	v, err := ParseUUID(string(text))
	if err != nil {
		return err
	}
	*u = v
	return nil
}
