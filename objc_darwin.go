package ble

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const coreBluetoothPath = "/System/Library/Frameworks/CoreBluetooth.framework/CoreBluetooth"

var (
	dispatchQueueCreate func(label string, attr uintptr) uintptr
	dispatchSyncF       func(queue, context, work uintptr)
	autoreleasePoolPush func() uintptr
	autoreleasePoolPop  func(pool uintptr)

	// Advertisement dictionary keys.
	keyLocalName, keyServices, keyOverflowServices, keyManufacturerData, keyServiceData, keyConnectable objc.ID
	// Error domains.
	attErrorDomain, cbErrorDomain string
	optionAllowDuplicates         objc.ID

	delegateClass objc.Class
)

// load loads CoreBluetooth and registers the delegate class, once per process.
var load = sync.OnceValue(func() error {
	lib, err := purego.Dlopen(coreBluetoothPath, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return fmt.Errorf("load CoreBluetooth: %w", err)
	}
	purego.RegisterLibFunc(&dispatchQueueCreate, purego.RTLD_DEFAULT, "dispatch_queue_create")
	purego.RegisterLibFunc(&dispatchSyncF, purego.RTLD_DEFAULT, "dispatch_sync_f")
	purego.RegisterLibFunc(&autoreleasePoolPush, purego.RTLD_DEFAULT, "objc_autoreleasePoolPush")
	purego.RegisterLibFunc(&autoreleasePoolPop, purego.RTLD_DEFAULT, "objc_autoreleasePoolPop")

	for name, id := range map[string]*objc.ID{
		"CBAdvertisementDataLocalNameKey":              &keyLocalName,
		"CBAdvertisementDataServiceUUIDsKey":           &keyServices,
		"CBAdvertisementDataOverflowServiceUUIDsKey":   &keyOverflowServices,
		"CBAdvertisementDataManufacturerDataKey":       &keyManufacturerData,
		"CBAdvertisementDataServiceDataKey":            &keyServiceData,
		"CBAdvertisementDataIsConnectable":             &keyConnectable,
		"CBCentralManagerScanOptionAllowDuplicatesKey": &optionAllowDuplicates,
	} {
		if *id, err = loadObject(lib, name); err != nil {
			return err
		}
	}
	for name, s := range map[string]*string{"CBATTErrorDomain": &attErrorDomain, "CBErrorDomain": &cbErrorDomain} {
		id, err := loadObject(lib, name)
		if err != nil {
			return err
		}
		*s = goString(id)
	}
	delegateClass, err = registerDelegate()
	return err
})

// loadObject returns the object a framework constant holds.
func loadObject(lib uintptr, name string) (objc.ID, error) {
	addr, err := purego.Dlsym(lib, name)
	if err != nil {
		return 0, fmt.Errorf("load %s: %w", name, err)
	}
	// Reinterpreting addr in place, rather than converting it, satisfies go vet's unsafeptr check.
	return **(**objc.ID)(unsafe.Pointer(&addr)), nil
}

// queue is a serial dispatch queue. CoreBluetooth runs its delegate methods on it.
type queue uintptr

// sharedQueue returns the queue for all adapters. It is never released, so a connection can use it even
// after its adapter closes.
var sharedQueue = sync.OnceValue(func() queue { return queue(dispatchQueueCreate("samuelks.com/ble", 0)) })

// work holds the functions passed to queue.do, by the context value given to runWork. Go pointers can't
// be passed to C.
var work struct {
	sync.Mutex
	next  uintptr
	funcs map[uintptr]func()
}

var runWork = sync.OnceValue(func() uintptr {
	return purego.NewCallback(func(key uintptr) {
		work.Lock()
		f := work.funcs[key]
		delete(work.funcs, key)
		work.Unlock()
		withPool(f)
	})
})

// do runs f on the queue and waits for it. f must not block, or call do.
func (q queue) do(f func()) {
	work.Lock()
	if work.funcs == nil {
		work.funcs = make(map[uintptr]func())
	}
	work.next++
	key := work.next
	work.funcs[key] = f
	work.Unlock()
	dispatchSyncF(uintptr(q), key, runWork())
}

// withPool runs f with an autorelease pool. It must be called from a C callback or with the OS thread
// locked, because a pool belongs to a thread.
func withPool(f func()) {
	pool := autoreleasePoolPush()
	defer autoreleasePoolPop(pool)
	f()
}

var (
	selMu sync.RWMutex
	sels  = make(map[string]objc.SEL)
)

// sel returns a selector, caching it because looking one up takes a global lock.
func sel(name string) objc.SEL {
	selMu.RLock()
	s, ok := sels[name]
	selMu.RUnlock()
	if !ok {
		s = objc.RegisterName(name)
		selMu.Lock()
		sels[name] = s
		selMu.Unlock()
	}
	return s
}

func class(name string) objc.ID { return objc.ID(objc.GetClass(name)) }

// send sends a message whose result is an object or not used.
func send(id objc.ID, name string, args ...any) objc.ID { return id.Send(sel(name), args...) }

// get sends a message without arguments and returns a result of type T.
func get[T any](id objc.ID, name string) T { return objc.Send[T](id, sel(name)) }

// The functions below return autoreleased objects, so they need a pool. The Go conversions accept nil,
// which is what a missing value is.

func nsString(s string) objc.ID { return send(class("NSString"), "stringWithUTF8String:", s) }

func goString(id objc.ID) string {
	if id == 0 {
		return ""
	}
	return get[string](id, "UTF8String")
}

func nsData(b []byte) objc.ID {
	if len(b) == 0 {
		return send(class("NSData"), "data")
	}
	d := send(class("NSData"), "dataWithBytes:length:", unsafe.Pointer(&b[0]), uint(len(b)))
	runtime.KeepAlive(b)
	return d
}

// goBytes returns a copy of an NSData's bytes. It isn't nil even if there are none.
func goBytes(id objc.ID) []byte {
	if id == 0 {
		return []byte{}
	}
	n := get[uint](id, "length")
	b := make([]byte, n)
	if n > 0 {
		copy(b, unsafe.Slice((*byte)(get[unsafe.Pointer](id, "bytes")), n))
	}
	return b
}

func goSlice(array objc.ID) []objc.ID {
	if array == 0 {
		return nil
	}
	ids := make([]objc.ID, get[uint](array, "count"))
	for i := range ids {
		ids[i] = send(array, "objectAtIndex:", uint(i))
	}
	return ids
}

func cbUUID(u UUID) objc.ID {
	b := u[:]
	if v, ok := u.Short(); ok && v <= 0xffff {
		b = u[2:4]
	}
	return send(class("CBUUID"), "UUIDWithData:", nsData(b))
}

func goUUID(id objc.ID) UUID {
	switch b := goBytes(send(id, "data")); len(b) {
	case 2:
		return UUID16(uint16(b[0])<<8 | uint16(b[1]))
	case 4:
		return UUID32(uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3]))
	case 16:
		return UUID(b)
	default:
		return UUID{}
	}
}

// cbUUIDs returns an array of CBUUIDs, or nil if there are none, which CoreBluetooth takes as any UUID.
func cbUUIDs(uuids []UUID) objc.ID {
	if len(uuids) == 0 {
		return 0
	}
	array := send(class("NSMutableArray"), "array")
	for _, u := range uuids {
		send(array, "addObject:", cbUUID(u))
	}
	return array
}

func goUUIDs(array objc.ID) []UUID {
	var uuids []UUID
	for _, id := range goSlice(array) {
		uuids = append(uuids, goUUID(id))
	}
	return uuids
}

// peripheralID returns a CBPeripheral's identifier.
func peripheralID(p objc.ID) DeviceID {
	u, err := ParseUUID(goString(send(send(p, "identifier"), "UUIDString")))
	if err != nil {
		return DeviceID{}
	}
	return UUIDID(u)
}

// CBError codes.
const (
	cbErrorNotConnected                  = 3
	cbErrorConnectionTimeout             = 6
	cbErrorPeripheralDisconnected        = 7
	cbErrorPeerRemovedPairingInformation = 14
	cbErrorEncryptionTimedOut            = 15
)

// goError converts an NSError. A nil one is a nil error.
func goError(id objc.ID) error {
	if id == 0 {
		return nil
	}
	return convertError(goString(send(id, "domain")), get[int](id, "code"), goString(send(id, "localizedDescription")))
}

func convertError(domain string, code int, text string) error {
	err := errors.New(text)
	switch domain {
	case attErrorDomain:
		if code <= 0 || code > 0xff {
			return err
		}
		att := ATTError(code)
		switch att {
		case ATTInsufficientAuthentication, ATTInsufficientEncryption:
			// The system pairs when a characteristic needs it, and reports this if that didn't work.
			return fmt.Errorf("%w: %w", ErrPairingFailed, att)
		}
		return att
	case cbErrorDomain:
		switch code {
		case cbErrorNotConnected, cbErrorConnectionTimeout, cbErrorPeripheralDisconnected,
			cbErrorEncryptionTimedOut: // The link was lost while restarting encryption. The keys are still good.
			return fmt.Errorf("%w: %w", ErrDisconnected, err)
		case cbErrorPeerRemovedPairingInformation:
			return fmt.Errorf("%w: %w", ErrPairingFailed, err)
		}
	}
	return err
}
