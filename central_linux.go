package ble

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	bluezName      = "org.bluez"
	adapterIface   = "org.bluez.Adapter1"
	deviceIface    = "org.bluez.Device1"
	serviceIface   = "org.bluez.GattService1"
	charIface      = "org.bluez.GattCharacteristic1"
	propsIface     = "org.freedesktop.DBus.Properties"
	objectsIface   = "org.freedesktop.DBus.ObjectManager"
	busIface       = "org.freedesktop.DBus"
	bluezCallLimit = 5 * time.Second
	// connectRetryDelay is the pause after an attempt to connect that can be repeated.
	connectRetryDelay = 500 * time.Millisecond
)

// object has the properties of a BlueZ object by interface.
type object map[string]map[string]dbus.Variant

func (o object) bool(iface, name string) bool {
	v, _ := o[iface][name].Value().(bool)
	return v
}

func (o object) string(iface, name string) string {
	v, _ := o[iface][name].Value().(string)
	return v
}

// bluez is the adapterBackend for Linux. It keeps a copy of BlueZ's objects, updated by signals.
//
// It is also the D-Bus connection's signal handler. The connection calls it for each signal before it
// reads the next message, so by the time a call returns, every signal sent before the reply has been
// handled.
type bluez struct {
	bus     *dbus.Conn
	passkey func(context.Context, DeviceID) (uint32, error)

	// loading and searching hold a token while ready or updateSearch runs.
	loading   chan struct{}
	searching chan struct{}
	searches  map[*search]struct{} // changed while holding searching
	started   bool                 // whether discovery is on, changed while holding searching

	mu      sync.Mutex
	changed chan struct{} // closed at the next change to the fields below
	loaded  bool
	replay  []*dbus.Signal // signals received while loading; nil if not loading
	objects map[dbus.ObjectPath]object
	scan    *bluezScan
	links   map[dbus.ObjectPath]*bluezLink // by device
}

type bluezScan struct {
	services []UUID
	found    func(Advertisement)
	failed   chan error // has room for one
}

// search is a reason for discovery to be on.
type search struct{ services []UUID }

func openBackend(ctx context.Context, cfg Config) (adapterBackend, error) {
	return openBluez(ctx, cfg, func(opts ...dbus.ConnOption) (*dbus.Conn, error) {
		bus, err := dbus.ConnectSystemBus(opts...)
		switch {
		case errors.Is(err, fs.ErrPermission):
			return nil, fmt.Errorf("%w: %w", ErrNotAuthorized, err)
		case err != nil:
			return nil, fmt.Errorf("%w: connect to D-Bus: %w", ErrUnsupported, err)
		}
		return bus, nil
	})
}

func openBluez(ctx context.Context, cfg Config, connect func(...dbus.ConnOption) (*dbus.Conn, error)) (adapterBackend, error) {
	b := &bluez{
		passkey:   cfg.Passkey,
		loading:   make(chan struct{}, 1),
		searching: make(chan struct{}, 1),
		searches:  make(map[*search]struct{}),
		changed:   make(chan struct{}),
		links:     make(map[dbus.ObjectPath]*bluezLink),
	}
	bus, err := connect(dbus.WithSignalHandler(b))
	if err != nil {
		return nil, err
	}
	b.bus = bus
	err = func() error {
		if err := bus.AddMatchSignalContext(ctx, dbus.WithMatchSender(bluezName)); err != nil {
			return bluezError(err)
		}
		if err := bus.AddMatchSignalContext(ctx, dbus.WithMatchSender(busIface), dbus.WithMatchInterface(busIface),
			dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, bluezName)); err != nil {
			return bluezError(err)
		}
		if b.passkey != nil {
			if err := bus.Export(&agent{b: b}, agentPath, agentIface); err != nil {
				return err
			}
		}
		_, err := b.ready(ctx)
		return err
	}()
	if err != nil {
		_ = bus.Close() // err is the reason
		return nil, err
	}
	return b, nil
}

func (b *bluez) Close() error { return b.bus.Close() }

func (b *bluez) goCall(path dbus.ObjectPath, method string, args ...any) *dbus.Call {
	return b.bus.Object(bluezName, path).Go(method, 0, make(chan *dbus.Call, 1), args...)
}

func (b *bluez) call(ctx context.Context, path dbus.ObjectPath, method string, args ...any) *dbus.Call {
	return b.bus.Object(bluezName, path).CallWithContext(ctx, method, 0, args...)
}

// ready returns the adapter's path if it can be used. It gets BlueZ's objects first if they aren't
// known, which includes after bluetoothd restarts.
func (b *bluez) ready(ctx context.Context) (dbus.ObjectPath, error) {
	select {
	case b.loading <- struct{}{}:
		defer func() { <-b.loading }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	b.mu.Lock()
	loaded := b.loaded
	if !loaded {
		b.replay = []*dbus.Signal{}
	}
	b.mu.Unlock()
	if !loaded {
		if err := b.load(ctx); err != nil {
			return "", err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.adapter()
}

func (b *bluez) load(ctx context.Context) error {
	var objects map[dbus.ObjectPath]object
	err := b.call(ctx, "/", objectsIface+".GetManagedObjects").Store(&objects)
	b.mu.Lock()
	replay := b.replay
	b.replay = nil
	if err == nil {
		b.objects, b.loaded = objects, true
		// Some of these came before the reply. Applying them again ends with the same result.
		for _, s := range replay {
			b.apply(s)
		}
	}
	b.mu.Unlock()
	if err != nil {
		return bluezError(err)
	}
	if b.passkey == nil {
		return nil
	}
	err = b.call(ctx, "/org/bluez", "org.bluez.AgentManager1.RegisterAgent", agentPath, "KeyboardOnly").Err
	if err == nil {
		// BlueZ asks the default agent when using a characteristic starts pairing.
		err = b.call(ctx, "/org/bluez", "org.bluez.AgentManager1.RequestDefaultAgent", agentPath).Err
	}
	if err != nil {
		b.mu.Lock()
		b.loaded = false
		b.mu.Unlock()
		return fmt.Errorf("register pairing agent: %w", bluezError(err))
	}
	return nil
}

// adapter returns the first adapter if it is on. b.mu must be held.
func (b *bluez) adapter() (dbus.ObjectPath, error) {
	if !b.loaded {
		return "", errBluezStopped
	}
	var path dbus.ObjectPath
	for p, o := range b.objects {
		if o[adapterIface] != nil && (path == "" || p < path) {
			path = p
		}
	}
	switch {
	case path == "":
		return "", fmt.Errorf("%w: no Bluetooth adapter", ErrUnsupported)
	case !b.objects[path].bool(adapterIface, "Powered"):
		return "", ErrPoweredOff
	}
	return path, nil
}

// wait calls done after each change until it returns true or an error. done is called with b.mu held.
func (b *bluez) wait(ctx context.Context, done func() (bool, error)) error {
	for {
		b.mu.Lock()
		ok, err := done()
		changed := b.changed
		b.mu.Unlock()
		if ok || err != nil {
			return err
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// DeliverSignal implements dbus.SignalHandler.
func (b *bluez) DeliverSignal(_, _ string, s *dbus.Signal) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.replay != nil:
		b.replay = append(b.replay, s)
	case b.loaded:
		b.apply(s)
	}
}

// Terminate implements dbus.Terminator. It is called when the connection to D-Bus ends.
func (b *bluez) Terminate() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stopped()
}

// stopped handles the end of bluetoothd. b.mu must be held.
func (b *bluez) stopped() {
	b.loaded = false
	b.objects = nil
	b.scan.fail(errBluezStopped)
	for _, l := range b.links {
		l.end(fmt.Errorf("%w: the Bluetooth service stopped", ErrDisconnected))
	}
	b.wake()
}

func (b *bluez) wake() {
	close(b.changed)
	b.changed = make(chan struct{})
}

// apply updates the state for a signal. b.mu must be held.
func (b *bluez) apply(s *dbus.Signal) {
	switch s.Name {
	case propsIface + ".PropertiesChanged":
		var iface string
		var changed map[string]dbus.Variant
		var invalidated []string
		if dbus.Store(s.Body, &iface, &changed, &invalidated) != nil {
			return
		}
		props := b.objects[s.Path][iface]
		if props == nil {
			return
		}
		maps.Copy(props, changed)
		for _, name := range invalidated {
			delete(props, name)
		}
		b.propertiesChanged(s.Path, iface, changed)
	case objectsIface + ".InterfacesAdded":
		var path dbus.ObjectPath
		var added object
		if dbus.Store(s.Body, &path, &added) != nil {
			return
		}
		if b.objects[path] == nil {
			b.objects[path] = make(object)
		}
		maps.Copy(b.objects[path], added)
		if added[deviceIface] != nil {
			b.scan.report(b.objects[path])
		}
	case objectsIface + ".InterfacesRemoved":
		var path dbus.ObjectPath
		var removed []string
		if dbus.Store(s.Body, &path, &removed) != nil {
			return
		}
		for _, iface := range removed {
			delete(b.objects[path], iface)
			switch iface {
			case deviceIface:
				b.links[path].end(ErrDisconnected)
			case adapterIface:
				b.scan.fail(fmt.Errorf("%w: the adapter was removed", ErrPoweredOff))
			}
		}
		if len(b.objects[path]) == 0 {
			delete(b.objects, path)
		}
	case busIface + ".NameOwnerChanged":
		var name, before, after string
		if dbus.Store(s.Body, &name, &before, &after) == nil && name == bluezName && before != "" {
			b.stopped()
		}
	}
	b.wake()
}

func (b *bluez) propertiesChanged(path dbus.ObjectPath, iface string, changed map[string]dbus.Variant) {
	switch iface {
	case adapterIface:
		if on, ok := changed["Powered"].Value().(bool); ok && !on {
			b.scan.fail(ErrPoweredOff)
		}
	case deviceIface:
		if connected, ok := changed["Connected"].Value().(bool); ok && !connected {
			b.links[path].end(ErrDisconnected)
		}
		for _, name := range []string{"RSSI", "ManufacturerData", "ServiceData", "UUIDs", "Name"} {
			if _, ok := changed[name]; ok {
				b.scan.report(b.objects[path])
				break
			}
		}
	case charIface:
		if v, ok := changed["Value"].Value().([]byte); ok {
			b.links[devicePath(path)].receive(path, v)
		}
	}
}

// devicePath returns the path of the device that a service or characteristic belongs to.
func devicePath(path dbus.ObjectPath) dbus.ObjectPath {
	parts := strings.SplitN(string(path), "/", 6) // "", "org", "bluez", "hci0", "dev_..." and the rest
	return dbus.ObjectPath(strings.Join(parts[:min(len(parts), 5)], "/"))
}

func (s *bluezScan) fail(err error) {
	if s == nil {
		return
	}
	select {
	case s.failed <- err:
	default:
	}
}

// report reports a device that was seen. BlueZ also has devices that weren't, which have no RSSI.
func (s *bluezScan) report(o object) {
	if s == nil {
		return
	}
	rssi, ok := o[deviceIface]["RSSI"].Value().(int16)
	if !ok {
		return
	}
	ad, ok := advertisement(o)
	if !ok {
		return
	}
	ad.RSSI = int(rssi)
	// Discovery can be wider than this scan, because of another program or a connection attempt.
	if len(s.services) > 0 && !slices.ContainsFunc(s.services, func(u UUID) bool {
		return slices.Contains(ad.Services, u) ||
			slices.ContainsFunc(ad.ServiceData, func(d ServiceData) bool { return d.Service == u })
	}) {
		return
	}
	s.found(ad)
}

func advertisement(o object) (Advertisement, bool) {
	id, err := ParseDeviceID(o.string(deviceIface, "Address"))
	if err != nil {
		return Advertisement{}, false
	}
	ad := Advertisement{ID: id, LocalName: o.string(deviceIface, "Name"), Connectable: true}
	uuids, _ := o[deviceIface]["UUIDs"].Value().([]string)
	for _, s := range uuids {
		if u, err := ParseUUID(s); err == nil {
			ad.Services = append(ad.Services, u)
		}
	}
	manufacturer, _ := o[deviceIface]["ManufacturerData"].Value().(map[uint16]dbus.Variant)
	for _, company := range slices.Sorted(maps.Keys(manufacturer)) {
		data, _ := manufacturer[company].Value().([]byte)
		ad.ManufacturerData = append(ad.ManufacturerData, ManufacturerData{company, slices.Clone(data)})
	}
	service, _ := o[deviceIface]["ServiceData"].Value().(map[string]dbus.Variant)
	for _, s := range slices.Sorted(maps.Keys(service)) {
		if u, err := ParseUUID(s); err == nil {
			data, _ := service[s].Value().([]byte)
			ad.ServiceData = append(ad.ServiceData, ServiceData{u, slices.Clone(data)})
		}
	}
	return ad, true
}

func (b *bluez) Scan(ctx context.Context, services []UUID, found func(Advertisement)) error {
	adapter, err := b.ready(ctx)
	if err != nil {
		return err
	}
	s := &bluezScan{services: services, found: found, failed: make(chan error, 1)}
	b.mu.Lock()
	b.scan = s
	// These were seen by a discovery that is already on, and BlueZ might not report them again.
	for path, o := range b.objects {
		if strings.HasPrefix(string(path), string(adapter)+"/") {
			s.report(o)
		}
	}
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.scan = nil
		b.mu.Unlock()
	}()
	stop, err := b.search(ctx, adapter, services)
	if err != nil {
		return err
	}
	defer stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-s.failed:
		return err
	}
}

// search turns on discovery for devices with any of the services, or for all devices if there are none.
// BlueZ allows each program one discovery, so concurrent searches share it.
func (b *bluez) search(ctx context.Context, adapter dbus.ObjectPath, services []UUID) (stop func(), err error) {
	s := &search{services}
	update := func(change func()) error {
		b.searching <- struct{}{}
		defer func() { <-b.searching }()
		change()
		return b.updateSearch(adapter)
	}
	stop = func() {
		// If this fails, discovery ended already or ends with the connection to D-Bus.
		_ = update(func() { delete(b.searches, s) })
	}
	if err := update(func() { b.searches[s] = struct{}{} }); err != nil {
		stop()
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		stop()
		return nil, err
	}
	return stop, nil
}

func (b *bluez) updateSearch(adapter dbus.ObjectPath) error {
	ctx, cancel := context.WithTimeout(context.Background(), bluezCallLimit)
	defer cancel()
	if len(b.searches) == 0 {
		if !b.started {
			return nil
		}
		b.started = false
		return bluezError(b.call(ctx, adapter, adapterIface+".StopDiscovery").Err)
	}
	filter := map[string]dbus.Variant{
		"Transport":     dbus.MakeVariant("le"),
		"DuplicateData": dbus.MakeVariant(true),
	}
	var uuids []string
	all := false
	for s := range b.searches {
		all = all || len(s.services) == 0
		for _, u := range s.services {
			uuids = append(uuids, u.String())
		}
	}
	if !all {
		filter["UUIDs"] = dbus.MakeVariant(uuids)
	}
	if err := b.call(ctx, adapter, adapterIface+".SetDiscoveryFilter", filter).Err; err != nil {
		return bluezError(err)
	}
	if b.started {
		return nil
	}
	if err := b.call(ctx, adapter, adapterIface+".StartDiscovery").Err; err != nil {
		return bluezError(err)
	}
	b.started = true
	return nil
}

func (b *bluez) Connect(ctx context.Context, id DeviceID) (connBackend, error) {
	if _, ok := id.Address(); !ok {
		return nil, fmt.Errorf("%w: Linux identifies devices by address, not UUID", ErrNotFound)
	}
	for {
		adapter, err := b.ready(ctx)
		if err != nil {
			return nil, err
		}
		path, err := b.findDevice(ctx, adapter, id)
		if err != nil {
			return nil, err
		}
		l, err := b.connectDevice(ctx, path)
		if err == nil {
			return l, nil
		}
		if !canRetryConnect(err) {
			return nil, bluezError(err)
		}
		select {
		case <-time.After(connectRetryDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// findDevice returns the path of a device, looking for it if BlueZ doesn't know it. BlueZ forgets devices
// that aren't paired soon after a scan.
func (b *bluez) findDevice(ctx context.Context, adapter dbus.ObjectPath, id DeviceID) (dbus.ObjectPath, error) {
	var path dbus.ObjectPath
	known := func() (bool, error) {
		if _, err := b.adapter(); err != nil {
			return false, err
		}
		for p, o := range b.objects {
			if strings.HasPrefix(string(p), string(adapter)+"/") && strings.EqualFold(o.string(deviceIface, "Address"), id.String()) {
				path = p
				return true, nil
			}
		}
		return false, nil
	}
	b.mu.Lock()
	ok, err := known()
	b.mu.Unlock()
	if ok || err != nil {
		return path, err
	}
	stop, err := b.search(ctx, adapter, nil)
	if err != nil {
		return "", err
	}
	defer stop() // Connecting is more reliable with discovery off.
	return path, b.wait(ctx, known)
}

func (b *bluez) connectDevice(ctx context.Context, path dbus.ObjectPath) (*bluezLink, error) {
	l := &bluezLink{b: b, path: path, busy: make(chan struct{}, 1), done: make(chan struct{}), subs: make(map[dbus.ObjectPath]*bluezSub)}
	b.mu.Lock()
	b.links[path] = l // before connecting, because the device can start pairing at once
	b.mu.Unlock()
	call := b.goCall(path, deviceIface+".Connect")
	var err error
	select {
	case <-call.Done:
		err = call.Err
		if isBluezError(err, "AlreadyConnected") {
			err = nil
		}
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err == nil {
		err = b.loadConnected(ctx, path)
	}
	b.mu.Lock()
	connected := b.objects[path].bool(deviceIface, "Connected")
	if err == nil && (l.err != nil || !connected) {
		err = ErrDisconnected
	}
	if err != nil {
		l.end(err)
		if errors.Is(l.err, ErrPairingFailed) {
			err = l.err
		}
	}
	b.mu.Unlock()
	switch {
	case err == nil:
		return l, nil
	case ctx.Err() != nil:
		b.disconnect(path) // This also cancels the attempt.
		select {
		case <-call.Done:
		case <-time.After(bluezCallLimit):
		}
	case connected && !isBluezError(err, "InProgress"):
		b.disconnect(path)
	}
	return nil, err
}

// loadConnected gets whether a device is connected if BlueZ hasn't announced that it is. BlueZ 5.82 doesn't
// if it handles the connection before the kernel's event for it.
func (b *bluez) loadConnected(ctx context.Context, path dbus.ObjectPath) error {
	b.mu.Lock()
	connected := b.objects[path].bool(deviceIface, "Connected")
	b.mu.Unlock()
	if connected {
		return nil
	}
	var v dbus.Variant
	if err := b.call(ctx, path, propsIface+".Get", deviceIface, "Connected").Store(&v); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if o := b.objects[path]; o[deviceIface] != nil {
		o[deviceIface]["Connected"] = v
	}
	return nil
}

func (b *bluez) disconnect(path dbus.ObjectPath) {
	ctx, cancel := context.WithTimeout(context.Background(), bluezCallLimit)
	defer cancel()
	// An error means that the device isn't connected, or that it is gone.
	_ = b.call(ctx, path, deviceIface+".Disconnect").Err
}
