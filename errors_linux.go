package ble

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/godbus/dbus/v5"
)

var errBluezStopped = fmt.Errorf("%w: the Bluetooth service (bluetoothd) isn't running", ErrUnsupported)

// isBluezError reports whether err is the BlueZ error with a name, without its prefix.
func isBluezError(err error, name string) bool {
	e, ok := errors.AsType[dbus.Error](err)
	return ok && e.Name == bluezName+".Error."+name
}

// bluezError converts an error from a call to BlueZ.
func bluezError(err error) error {
	e, ok := errors.AsType[dbus.Error](err)
	if !ok {
		if errors.Is(err, dbus.ErrClosed) {
			return errBluezStopped
		}
		return err
	}
	text := e.Error()
	wrap := func(kind error) error { return fmt.Errorf("%w: %s", kind, text) }
	switch name := e.Name; name {
	case busIface + ".Error.AccessDenied":
		return wrap(ErrNotAuthorized)
	case busIface + ".Error.ServiceUnknown", busIface + ".Error.NameHasNoOwner":
		return errBluezStopped
	case busIface + ".Error.UnknownObject":
		return wrap(ErrNotFound)
	}
	name, ok := strings.CutPrefix(e.Name, bluezName+".Error.")
	if !ok {
		return err
	}
	switch name {
	case "NotReady":
		return ErrPoweredOff
	case "NotConnected":
		return ErrDisconnected
	case "NotSupported":
		return wrap(ErrUnsupported)
	case "NotAuthorized":
		return ATTInsufficientAuthorization
	case "InvalidOffset":
		return ATTInvalidOffset
	case "InvalidValueLength":
		return ATTInvalidAttributeLength
	case "AuthenticationFailed", "AuthenticationCanceled", "AuthenticationRejected", "AuthenticationTimeout":
		return wrap(ErrPairingFailed)
	case "NotPermitted":
		switch text {
		case "Read not permitted":
			return ATTReadNotPermitted
		case "Write not permitted":
			return ATTWriteNotPermitted
		case "Not paired":
			return wrap(ErrPairingFailed)
		}
	case "Failed":
		if _, code, ok := strings.Cut(text, "ATT error: 0x"); ok {
			if n, err := strconv.ParseUint(code, 16, 8); err == nil && n > 0 {
				switch att := ATTError(n); att {
				case ATTInsufficientAuthentication, ATTInsufficientEncryption:
					return fmt.Errorf("%w: %w", ErrPairingFailed, att)
				default:
					return att
				}
			}
		}
		if text == "Not connected" || strings.HasPrefix(text, "le-connection-") {
			return wrap(ErrDisconnected)
		}
	}
	return fmt.Errorf("BlueZ: %s", cmpText(text, name))
}

func cmpText(text, name string) string {
	if text == "" {
		return name
	}
	return text
}

// canRetryConnect reports whether a failed attempt to connect can be repeated: the device didn't answer,
// another program is connecting to it, or BlueZ forgot it.
func canRetryConnect(err error) bool {
	e, ok := errors.AsType[dbus.Error](err)
	if !ok {
		return false
	}
	switch e.Name {
	case bluezName + ".Error.InProgress", busIface + ".Error.UnknownObject", busIface + ".Error.UnknownMethod":
		return true
	case bluezName + ".Error.Failed":
		switch e.Error() {
		case "le-connection-abort-by-local", "Operation already in progress", "Connection timed out", "Host is down":
			return true
		}
	}
	return false
}
