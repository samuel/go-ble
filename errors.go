package ble

import (
	"errors"
	"fmt"
	"io/fs"
)

// Methods return these inside an *OpError, which adds the "ble:" prefix.
var (
	// ErrUnsupported is returned when the platform, adapter, or characteristic doesn't support an
	// operation. It matches errors.ErrUnsupported.
	ErrUnsupported error = &sentinel{"not supported", errors.ErrUnsupported}
	// ErrNotAuthorized is returned when the user or system denies access to Bluetooth. It matches
	// fs.ErrPermission.
	ErrNotAuthorized error = &sentinel{"access to Bluetooth not authorized", fs.ErrPermission}
	// ErrPoweredOff is returned when Bluetooth is turned off.
	ErrPoweredOff = errors.New("adapter is powered off")
	// ErrNotFound is returned when a device, service, or characteristic doesn't exist. It matches
	// fs.ErrNotExist.
	ErrNotFound error = &sentinel{"not found", fs.ErrNotExist}
	// ErrBusy is returned for a second scan on an adapter, connection to a device, or subscription
	// to a characteristic.
	ErrBusy = errors.New("already in use")
	// ErrPairingFailed is returned when pairing fails or is refused, or when the device no longer has
	// the keys from an earlier pairing.
	ErrPairingFailed = errors.New("pairing failed")
	// ErrDisconnected is returned when a connection ends without Close.
	ErrDisconnected = errors.New("device disconnected")
	// ErrTooLong is returned for a value longer than the connection or protocol allows.
	ErrTooLong = errors.New("value too long")
	// ErrOverflow is returned by Subscription.Next when values arrived faster than they were read.
	ErrOverflow = errors.New("too many unread values")
)

// sentinel is an error that also matches a standard error.
type sentinel struct {
	msg string
	is  error
}

func (e *sentinel) Error() string        { return e.msg }
func (e *sentinel) Is(target error) bool { return target == e.is }

// OpError records an error from an operation.
type OpError struct {
	Op     string // operation, such as "open", "connect" or "read"
	Target string // device ID or UUID the operation was on; can be empty
	Err    error
}

func (e *OpError) Error() string {
	if e.Target == "" {
		return "ble: " + e.Op + ": " + e.Err.Error()
	}
	return "ble: " + e.Op + " " + e.Target + ": " + e.Err.Error()
}

func (e *OpError) Unwrap() error { return e.Err }

// opError wraps err in an OpError unless it is nil or already one.
func opError(op, target string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*OpError](err); ok {
		return err
	}
	return &OpError{Op: op, Target: target, Err: err}
}

// ATTError is an error code a device returned for a GATT operation.
type ATTError uint8

// Error codes from the Attribute Protocol. Codes 0x80 to 0x9f are defined by each service, and 0xe0 to
// 0xff by the Core Specification Supplement.
const (
	ATTInvalidHandle                 ATTError = 0x01
	ATTReadNotPermitted              ATTError = 0x02
	ATTWriteNotPermitted             ATTError = 0x03
	ATTInvalidPDU                    ATTError = 0x04
	ATTInsufficientAuthentication    ATTError = 0x05
	ATTRequestNotSupported           ATTError = 0x06
	ATTInvalidOffset                 ATTError = 0x07
	ATTInsufficientAuthorization     ATTError = 0x08
	ATTPrepareQueueFull              ATTError = 0x09
	ATTAttributeNotFound             ATTError = 0x0a
	ATTAttributeNotLong              ATTError = 0x0b
	ATTInsufficientEncryptionKeySize ATTError = 0x0c
	ATTInvalidAttributeLength        ATTError = 0x0d
	ATTUnlikelyError                 ATTError = 0x0e
	ATTInsufficientEncryption        ATTError = 0x0f
	ATTUnsupportedGroupType          ATTError = 0x10
	ATTInsufficientResources         ATTError = 0x11
	ATTDatabaseOutOfSync             ATTError = 0x12
	ATTValueNotAllowed               ATTError = 0x13
)

var attErrorText = map[ATTError]string{
	ATTInvalidHandle:                 "invalid handle",
	ATTReadNotPermitted:              "read not permitted",
	ATTWriteNotPermitted:             "write not permitted",
	ATTInvalidPDU:                    "invalid PDU",
	ATTInsufficientAuthentication:    "insufficient authentication",
	ATTRequestNotSupported:           "request not supported",
	ATTInvalidOffset:                 "invalid offset",
	ATTInsufficientAuthorization:     "insufficient authorization",
	ATTPrepareQueueFull:              "prepare queue full",
	ATTAttributeNotFound:             "attribute not found",
	ATTAttributeNotLong:              "attribute not long",
	ATTInsufficientEncryptionKeySize: "insufficient encryption key size",
	ATTInvalidAttributeLength:        "invalid attribute length",
	ATTUnlikelyError:                 "unlikely error",
	ATTInsufficientEncryption:        "insufficient encryption",
	ATTUnsupportedGroupType:          "unsupported group type",
	ATTInsufficientResources:         "insufficient resources",
	ATTDatabaseOutOfSync:             "database out of sync",
	ATTValueNotAllowed:               "value not allowed",
}

func (e ATTError) Error() string {
	if text, ok := attErrorText[e]; ok {
		return fmt.Sprintf("device returned %s (ATT error 0x%02x)", text, uint8(e))
	}
	return fmt.Sprintf("device returned ATT error 0x%02x", uint8(e))
}
