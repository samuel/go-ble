package ble

import (
	"bufio"
	"context"
	"encoding/binary"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	fakeAdapterPath = dbus.ObjectPath("/org/bluez/hci0")
	fakeDevicePath  = fakeAdapterPath + "/dev_80_E1_26_00_00_01"
	fakeServicePath = fakeDevicePath + "/service0010"
	fakeCharPath    = fakeServicePath + "/char0011" // every property
	fakeOtherPath   = fakeServicePath + "/char0014" // read only
)

var fakeID = AddressID([6]byte{0x80, 0xe1, 0x26, 0, 0, 1})

type variants = map[string]dbus.Variant

func props(kv ...any) variants {
	v := variants{}
	for i := 0; i < len(kv); i += 2 {
		v[kv[i].(string)] = dbus.MakeVariant(kv[i+1])
	}
	return v
}

// fakeBluez is a D-Bus connection's other end, with BlueZ on it. Tests change what it does by replacing
// functions in handle, which are named by method.
type fakeBluez struct {
	t    *testing.T
	conn net.Conn

	write sync.Mutex

	mu      sync.Mutex
	objects map[dbus.ObjectPath]object
	handle  map[string]func(path dbus.ObjectPath, body []any) ([]any, error)
	calls   []string
	replies map[uint32]chan *dbus.Message // calls to the client by serial number
	serial  uint32
}

// newFakeBluez returns a fake with an adapter that is on and a device that it hasn't seen yet.
func newFakeBluez(t *testing.T) *fakeBluez {
	f := &fakeBluez{t: t, replies: make(map[uint32]chan *dbus.Message)}
	f.objects = map[dbus.ObjectPath]object{
		fakeAdapterPath: {adapterIface: props("Powered", true)},
		fakeDevicePath: {deviceIface: props("Address", fakeID.String(), "Name", "Device", "Connected", false,
			"ServicesResolved", false, "UUIDs", []string{testService.String()})},
		fakeServicePath: {serviceIface: props("UUID", testService.String())},
		fakeCharPath: {charIface: props("UUID", testChar.String(),
			"Flags", []string{"read", "write", "write-without-response", "notify", "encrypt-read"})},
		fakeOtherPath: {charIface: props("UUID", readOnly.String(), "Flags", []string{"read"})},
	}
	f.handle = map[string]func(dbus.ObjectPath, []any) ([]any, error){
		"GetManagedObjects": func(dbus.ObjectPath, []any) ([]any, error) { return []any{f.objects}, nil },
		"Connect": func(path dbus.ObjectPath, _ []any) ([]any, error) {
			f.set(path, deviceIface, "Connected", true)
			f.set(path, deviceIface, "ServicesResolved", true)
			return nil, nil
		},
		"Disconnect": func(path dbus.ObjectPath, _ []any) ([]any, error) {
			f.set(path, deviceIface, "Connected", false)
			return nil, nil
		},
		// BlueZ doesn't include the packet size in what it sends without being asked.
		"Get": func(path dbus.ObjectPath, body []any) ([]any, error) {
			if slices.Equal(body, []any{charIface, "MTU"}) {
				return []any{dbus.MakeVariant(uint16(103))}, nil
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			v, ok := f.objects[path][body[0].(string)][body[1].(string)]
			if !ok {
				return nil, fmt.Errorf("org.freedesktop.DBus.Error.InvalidArgs: %v", body)
			}
			return []any{v}, nil
		},
		// BlueZ announces a value that is read.
		"ReadValue": func(path dbus.ObjectPath, _ []any) ([]any, error) {
			f.set(path, charIface, "Value", []byte("read"))
			return []any{[]byte("read")}, nil
		},
	}
	return f
}

// open connects a backend to the fake.
func (f *fakeBluez) open(ctx context.Context, cfg Config) (*Adapter, error) {
	b, err := openBluez(ctx, cfg, func(opts ...dbus.ConnOption) (*dbus.Conn, error) {
		client, server := net.Pipe()
		f.conn = server
		f.t.Cleanup(func() { _ = server.Close() })
		go f.serve()
		conn, err := dbus.NewConn(client, opts...)
		if err != nil {
			return nil, err
		}
		if err := conn.Auth([]dbus.Auth{dbus.AuthAnonymous()}); err != nil {
			return nil, err
		}
		return conn, conn.Hello()
	})
	if err != nil {
		return nil, err
	}
	return newAdapter(b), nil
}

func (f *fakeBluez) serve() {
	r := bufio.NewReader(f.conn)
	for _, reply := range []string{"REJECTED ANONYMOUS\r\n", "OK 00\r\n", ""} {
		if _, err := r.ReadString('\n'); err != nil {
			return
		}
		_, _ = f.conn.Write([]byte(reply)) // The client's next line shows whether it arrived.
	}
	for {
		m, err := dbus.DecodeMessage(r)
		if err != nil {
			return
		}
		if m.Type != dbus.TypeMethodCall {
			serial, _ := m.Headers[dbus.FieldReplySerial].Value().(uint32)
			f.mu.Lock()
			reply := f.replies[serial]
			f.mu.Unlock()
			if reply != nil {
				reply <- m
			}
			continue
		}
		go f.call(m)
	}
}

func (f *fakeBluez) call(m *dbus.Message) {
	method, _ := m.Headers[dbus.FieldMember].Value().(string)
	path, _ := m.Headers[dbus.FieldPath].Value().(dbus.ObjectPath)
	f.mu.Lock()
	f.calls = append(f.calls, method)
	h := f.handle[method]
	f.mu.Unlock()
	var body []any
	var err error
	switch {
	case method == "Hello":
		body = []any{":1.1"}
	case h != nil:
		body, err = h(path, m.Body)
	}
	headers := map[dbus.HeaderField]dbus.Variant{dbus.FieldReplySerial: dbus.MakeVariant(m.Serial())}
	if err != nil {
		name, text, _ := strings.Cut(err.Error(), ": ")
		headers[dbus.FieldErrorName] = dbus.MakeVariant(name)
		f.send(dbus.TypeError, headers, text)
		return
	}
	f.send(dbus.TypeMethodReply, headers, body...)
}

func (f *fakeBluez) send(kind dbus.Type, headers map[dbus.HeaderField]dbus.Variant, body ...any) {
	if len(body) > 0 {
		headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(body...))
	}
	var b strings.Builder
	f.mu.Lock()
	err := (&dbus.Message{Type: kind, Headers: headers, Body: body}).EncodeTo(&b, binary.LittleEndian)
	f.mu.Unlock()
	if err != nil {
		f.t.Errorf("encode: %v", err)
		return
	}
	f.sendRaw([]byte(b.String()))
}

func (f *fakeBluez) sendRaw(p []byte) {
	f.write.Lock()
	defer f.write.Unlock()
	_, _ = f.conn.Write(p) // It fails when the client has closed the connection.
}

func (f *fakeBluez) signal(path dbus.ObjectPath, name string, body ...any) {
	i := strings.LastIndex(name, ".")
	f.send(dbus.TypeSignal, map[dbus.HeaderField]dbus.Variant{
		dbus.FieldPath:      dbus.MakeVariant(path),
		dbus.FieldInterface: dbus.MakeVariant(name[:i]),
		dbus.FieldMember:    dbus.MakeVariant(name[i+1:]),
		dbus.FieldSender:    dbus.MakeVariant(":1.0"),
	}, body...)
}

// set changes a property and announces it.
func (f *fakeBluez) set(path dbus.ObjectPath, iface, name string, value any) {
	f.mu.Lock()
	if o := f.objects[path]; o != nil {
		o[iface][name] = dbus.MakeVariant(value)
	}
	f.mu.Unlock()
	f.signal(path, propsIface+".PropertiesChanged", iface, props(name, value), []string{})
}

func (f *fakeBluez) on(method string, h func(path dbus.ObjectPath, body []any) ([]any, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handle[method] = h
}

// fail makes a method return an error, given as its name, a colon and its text.
func (f *fakeBluez) fail(method, err string) {
	f.on(method, func(dbus.ObjectPath, []any) ([]any, error) { return nil, fmt.Errorf("%s", err) })
}

func (f *fakeBluez) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == method {
			n++
		}
	}
	return n
}

func (f *fakeBluez) waitFor(method string, n int) {
	f.t.Helper()
	for range 500 {
		if f.count(method) >= n {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.t.Fatalf("%s was called %d times, want %d", method, f.count(method), n)
}

// callAgent calls the client's pairing agent.
func (f *fakeBluez) callAgent(method string, args ...any) *dbus.Message {
	f.t.Helper()
	// The library doesn't let a caller choose the serial number, so it is set in the encoded message.
	headers := map[dbus.HeaderField]dbus.Variant{
		dbus.FieldPath:        dbus.MakeVariant(agentPath),
		dbus.FieldInterface:   dbus.MakeVariant(agentIface),
		dbus.FieldMember:      dbus.MakeVariant(method),
		dbus.FieldDestination: dbus.MakeVariant(":1.1"),
		dbus.FieldSender:      dbus.MakeVariant(":1.0"),
	}
	if len(args) > 0 {
		headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(args...))
	}
	var b strings.Builder
	if err := (&dbus.Message{Type: dbus.TypeMethodCall, Headers: headers, Body: args}).EncodeTo(&b, binary.LittleEndian); err != nil {
		f.t.Errorf("encode: %v", err)
		return &dbus.Message{}
	}
	p := []byte(b.String())
	reply := make(chan *dbus.Message, 1)
	f.mu.Lock()
	f.serial++
	serial := f.serial
	f.replies[serial] = reply
	f.mu.Unlock()
	binary.LittleEndian.PutUint32(p[8:], serial)
	f.sendRaw(p)
	select {
	case m := <-reply:
		return m
	case <-time.After(5 * time.Second):
		f.t.Errorf("no reply to %s", method)
		return &dbus.Message{}
	}
}

func (f *fakeBluez) update(path dbus.ObjectPath, iface string, p variants) {
	f.mu.Lock()
	defer f.mu.Unlock()
	maps.Copy(f.objects[path][iface], p)
}
