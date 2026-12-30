package ble

import (
	"context"
	"sync"

	"github.com/godbus/dbus/v5"
)

const (
	agentPath  = dbus.ObjectPath("/com/samuelks/ble/agent")
	agentIface = "org.bluez.Agent1"
	maxPasskey = 999999
)

// agent answers BlueZ's questions during pairing. Its exported methods are those of org.bluez.Agent1. It
// can only enter a code that the device shows, so other questions are refused.
type agent struct {
	b *bluez

	mu     sync.Mutex
	cancel context.CancelFunc // ends the question in progress
}

var errRejected = dbus.NewError(bluezName+".Error.Rejected", nil)

// RequestPasskey asks for the code that a device shows. The device can be one that another program is
// pairing, because the agent is the system's default, so only this program's connections are answered.
func (a *agent) RequestPasskey(device dbus.ObjectPath) (uint32, *dbus.Error) {
	a.b.mu.Lock()
	l := a.b.links[device]
	if l != nil {
		l.pairing = true
	}
	id, err := ParseDeviceID(a.b.objects[device].string(deviceIface, "Address"))
	a.b.mu.Unlock()
	if l == nil || err != nil {
		return 0, errRejected
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a.mu.Lock()
	a.cancel = cancel
	a.mu.Unlock()
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-l.done:
			cancel()
		case <-stop:
		}
	}()
	code, err := a.b.passkey(ctx, id)
	if err != nil || code > maxPasskey {
		return 0, errRejected
	}
	return code, nil
}

// Cancel ends a question that has no answer yet.
func (a *agent) Cancel() *dbus.Error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel != nil {
		a.cancel()
	}
	return nil
}

// Release is called when BlueZ stops using the agent.
func (a *agent) Release() *dbus.Error { return a.Cancel() }

// RequestPinCode refuses a legacy pairing.
func (a *agent) RequestPinCode(dbus.ObjectPath) (string, *dbus.Error) { return "", errRejected }

// RequestConfirmation refuses to confirm a code.
func (a *agent) RequestConfirmation(dbus.ObjectPath, uint32) *dbus.Error { return errRejected }

// RequestAuthorization refuses an incoming pairing.
func (a *agent) RequestAuthorization(dbus.ObjectPath) *dbus.Error { return errRejected }

// AuthorizeService refuses an incoming connection.
func (a *agent) AuthorizeService(dbus.ObjectPath, string) *dbus.Error { return errRejected }
