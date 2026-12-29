package ble

import (
	"encoding/hex"
	"fmt"
	"strings"
)

// DeviceID identifies a peripheral to this computer. It is comparable, and its text form can be
// saved and parsed later.
//
// Its form depends on the platform. It is a Bluetooth address such as 80:E1:26:00:00:01 where the
// system provides one. macOS hides addresses and provides a UUID, which other computers don't know.
// A peripheral that changes its address for privacy can get a new ID unless it is paired.
type DeviceID struct {
	kind idKind
	b    [16]byte
}

type idKind uint8

const (
	idNone idKind = iota
	idAddress
	idUUID
)

// AddressID returns the ID for a Bluetooth address, most significant byte first, as it is written.
func AddressID(addr [6]byte) DeviceID {
	id := DeviceID{kind: idAddress}
	copy(id.b[:], addr[:])
	return id
}

// UUIDID returns the ID for a device UUID, as macOS provides.
func UUIDID(u UUID) DeviceID { return DeviceID{kind: idUUID, b: u} }

// ParseDeviceID parses the text form of an ID. Case doesn't matter.
func ParseDeviceID(s string) (DeviceID, error) {
	switch len(s) {
	case 17:
		var addr [6]byte
		if strings.Count(s, ":") != 5 {
			break
		}
		if n, err := hex.Decode(addr[:], []byte(strings.ReplaceAll(s, ":", ""))); err == nil && n == len(addr) {
			if id := AddressID(addr); strings.EqualFold(id.String(), s) {
				return id, nil
			}
		}
	case 36:
		if u, err := ParseUUID(s); err == nil {
			return UUIDID(u), nil
		}
	}
	return DeviceID{}, fmt.Errorf("ble: invalid device ID %q", s)
}

// IsZero reports whether id is the zero value, which identifies no device.
func (id DeviceID) IsZero() bool { return id == DeviceID{} }

// Address returns the Bluetooth address, if the ID is one.
func (id DeviceID) Address() ([6]byte, bool) { return [6]byte(id.b[:6]), id.kind == idAddress }

// UUID returns the device UUID, if the ID is one.
func (id DeviceID) UUID() (UUID, bool) { return id.b, id.kind == idUUID }

// String returns the text form: an address in uppercase, a UUID in lowercase, or an empty string for
// the zero value.
func (id DeviceID) String() string {
	switch id.kind {
	case idAddress:
		return fmt.Sprintf("%02X:%02X:%02X:%02X:%02X:%02X", id.b[0], id.b[1], id.b[2], id.b[3], id.b[4], id.b[5])
	case idUUID:
		return UUID(id.b).String()
	default:
		return ""
	}
}

// MarshalText returns the same form as String.
func (id DeviceID) MarshalText() ([]byte, error) { return []byte(id.String()), nil }

// UnmarshalText accepts the same forms as ParseDeviceID, and empty text for the zero value.
func (id *DeviceID) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*id = DeviceID{}
		return nil
	}
	v, err := ParseDeviceID(string(text))
	if err != nil {
		return err
	}
	*id = v
	return nil
}
