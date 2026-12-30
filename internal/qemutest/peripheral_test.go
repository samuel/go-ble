//go:build linux && qemu

package qemutest

import (
	"fmt"
	"sync"

	"github.com/godbus/dbus/v5"
	"samuelks.com/ble"
)

const (
	charIface = "org.bluez.GattCharacteristic1"
	advIface  = "org.bluez.LEAdvertisement1"
	propIface = "org.freedesktop.DBus.Properties"

	advPath    = dbus.ObjectPath("/advertisement")
	deviceName = "qemu-ble"
)

var (
	service    = ble.UUID16(0xfff0)
	charValue  = ble.UUID16(0xfff1) // read and write
	charIn     = ble.UUID16(0xfff2) // write without response; charOut sends what it gets
	charOut    = ble.UUID16(0xfff3) // notify
	charInd    = ble.UUID16(0xfff4) // indicate
	charDenied = ble.UUID16(0xfff5) // can't be read
	charSilent = ble.UUID16(0xfff6) // reading it gets no answer
)

type (
	props  = map[string]dbus.Variant
	object = map[string]props
)

// peripheral is a device that BlueZ provides on one of its adapters.
type peripheral struct {
	bus     *dbus.Conn
	adapter dbus.BusObject
	objects map[dbus.ObjectPath]object
	chars   map[ble.UUID]*characteristic
}

// characteristic's exported methods are those of org.bluez.GattCharacteristic1.
type characteristic struct {
	bus   *dbus.Conn
	path  dbus.ObjectPath
	read  func() ([]byte, *dbus.Error) // if not nil, replaces reading value
	wrote func(p []byte)

	mu    sync.Mutex
	value []byte
}

func (c *characteristic) ReadValue(props) ([]byte, *dbus.Error) {
	if c.read != nil {
		return c.read()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.value, nil
}

func (c *characteristic) WriteValue(p []byte, _ props) *dbus.Error {
	c.mu.Lock()
	c.value = p
	c.mu.Unlock()
	if c.wrote != nil {
		c.wrote(p)
	}
	return nil
}

func (c *characteristic) StartNotify() *dbus.Error { return nil }
func (c *characteristic) StopNotify() *dbus.Error  { return nil }
func (c *characteristic) Confirm() *dbus.Error     { return nil }

// send sends a notification or an indication.
func (c *characteristic) send(p []byte) error {
	return c.bus.Emit(c.path, propIface+".PropertiesChanged", charIface, props{"Value": dbus.MakeVariant(p)}, []string{})
}

// GetManagedObjects is the method of org.freedesktop.DBus.ObjectManager.
func (p *peripheral) GetManagedObjects() (map[dbus.ObjectPath]object, *dbus.Error) {
	return p.objects, nil
}

type advertisement struct{ props props }

func (a *advertisement) GetAll(string) (props, *dbus.Error) { return a.props, nil }
func (a *advertisement) Release() *dbus.Error               { return nil }

func newPeripheral(bus *dbus.Conn, hci string) (*peripheral, error) {
	const path = dbus.ObjectPath("/app")
	const servicePath = path + "/service"
	p := &peripheral{
		bus:     bus,
		adapter: adapter(bus, hci),
		objects: map[dbus.ObjectPath]object{servicePath: {"org.bluez.GattService1": {
			"UUID": dbus.MakeVariant(service.String()), "Primary": dbus.MakeVariant(true),
		}}},
		chars: make(map[ble.UUID]*characteristic),
	}
	for u, flags := range map[ble.UUID][]string{
		charValue:  {"read", "write"},
		charIn:     {"write-without-response"},
		charOut:    {"notify"},
		charInd:    {"indicate"},
		charDenied: {"read"},
		charSilent: {"read"},
	} {
		short, _ := u.Short()
		c := &characteristic{bus: bus, path: servicePath + dbus.ObjectPath(fmt.Sprintf("/char%04x", short))}
		if err := bus.Export(c, c.path, charIface); err != nil {
			return nil, err
		}
		p.objects[c.path] = object{charIface: {
			"UUID": dbus.MakeVariant(u.String()), "Service": dbus.MakeVariant(servicePath), "Flags": dbus.MakeVariant(flags),
		}}
		p.chars[u] = c
	}
	p.chars[charIn].wrote = func(v []byte) {
		_ = p.chars[charOut].send(v) // The test that waits for it shows that it failed.
	}
	p.chars[charDenied].read = func() ([]byte, *dbus.Error) {
		return nil, dbus.NewError("org.bluez.Error.NotPermitted", nil)
	}
	p.chars[charSilent].read = func() ([]byte, *dbus.Error) {
		select {}
	}
	if err := bus.Export(p, path, "org.freedesktop.DBus.ObjectManager"); err != nil {
		return nil, err
	}
	adv := &advertisement{props{
		"Type":             dbus.MakeVariant("peripheral"),
		"LocalName":        dbus.MakeVariant(deviceName),
		"ServiceUUIDs":     dbus.MakeVariant([]string{service.String()}),
		"ManufacturerData": dbus.MakeVariant(map[uint16]dbus.Variant{0xffff: dbus.MakeVariant([]byte{1, 2, 3})}),
	}}
	for _, iface := range []string{propIface, advIface} {
		if err := bus.Export(adv, advPath, iface); err != nil {
			return nil, err
		}
	}
	if err := p.adapter.Call("org.bluez.GattManager1.RegisterApplication", 0, path, props{}).Err; err != nil {
		return nil, fmt.Errorf("register the service: %w", err)
	}
	return p, p.startAdvertising()
}

func (p *peripheral) startAdvertising() error {
	return p.adapter.Call("org.bluez.LEAdvertisingManager1.RegisterAdvertisement", 0, advPath, props{}).Err
}

// advertiseAgain sends an advertisement now. The virtual controller sends one only when advertising or a scan
// starts, and BlueZ ignores the one at the start of a scan if it isn't ready yet.
func (p *peripheral) advertiseAgain() error {
	if err := p.adapter.Call("org.bluez.LEAdvertisingManager1.UnregisterAdvertisement", 0, advPath).Err; err != nil {
		return err
	}
	return p.startAdvertising()
}
