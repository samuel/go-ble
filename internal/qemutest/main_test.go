//go:build linux && qemu

package qemutest

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// root is where the VM has the directory with BlueZ.
const root = "/bluez"

const busConfig = `<busconfig>
<type>system</type>
<listen>unix:path=/run/dbus/system_bus_socket</listen>
<auth>EXTERNAL</auth>
<policy context="default">
<allow user="*"/><allow own="*"/><allow send_type="method_call"/><allow send_destination="*"/><allow receive_sender="*"/>
</policy>
</busconfig>`

// dev is the peripheral that the tests use.
var dev *peripheral

func init() {
	// The programs that start runs end when this thread does.
	runtime.LockOSThread()
}

func TestMain(m *testing.M) {
	if os.Getpid() == 1 || os.Getuid() != 0 {
		fatal("start", "run this with scripts/qemu-test.sh")
	}
	if _, err := os.Stat(root + "/usr/libexec/bluetooth/bluetoothd"); err != nil {
		fatal("find BlueZ (run this with scripts/qemu-test.sh)", err)
	}
	stop := setUp()
	code := m.Run()
	stop()
	if code != 0 {
		log, err := os.ReadFile("/run/log")
		fmt.Printf("Output of the Bluetooth programs (%v):\n%s\n", err, log)
	}
	os.Exit(code)
}

func fatal(what string, err any) {
	fmt.Printf("%s: %v\n", what, err)
	os.Exit(1)
}

// setUp starts BlueZ with two virtual controllers, and the peripheral on the second.
func setUp() (stop func()) {
	for _, d := range []string{"/dev", "/proc", "/sys"} {
		if err := syscall.Mount(d, root+d, "", syscall.MS_BIND|syscall.MS_REC, ""); err != nil {
			fatal("mount "+d, err)
		}
	}
	for _, d := range []string{"/run", "/tmp", "/var/lib"} {
		if err := syscall.Mount("tmpfs", root+d, "tmpfs", 0, ""); err != nil {
			fatal("mount "+d, err)
		}
	}
	if err := syscall.Chroot(root); err != nil {
		fatal("chroot", err)
	}
	if err := os.Chdir("/"); err != nil {
		fatal("chdir", err)
	}
	if err := os.Mkdir("/run/dbus", 0o755); err != nil {
		fatal("mkdir", err)
	}
	if err := os.WriteFile("/run/bus.conf", []byte(busConfig), 0o644); err != nil {
		fatal("write the D-Bus configuration", err)
	}
	log, err := os.Create("/run/log")
	if err != nil {
		fatal("create the log", err)
	}
	var running []*exec.Cmd
	start := func(name string, args ...string) {
		c := exec.Command(name, args...)
		c.Stdout, c.Stderr = log, log
		c.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := c.Start(); err != nil {
			fatal("start "+name, err)
		}
		running = append(running, c)
	}
	start("/usr/bin/dbus-daemon", "--config-file=/run/bus.conf", "--nofork", "--nopidfile")
	start("/usr/bin/btvirt", "-L", "-l2") // two linked LE controllers
	var bus *dbus.Conn
	wait("D-Bus", func() (err error) {
		bus, err = dbus.ConnectSystemBus()
		return err
	})
	start("/usr/libexec/bluetooth/bluetoothd", "-n")
	for _, hci := range []string{"hci0", "hci1"} {
		wait(hci, func() error {
			v, err := adapter(bus, hci).GetProperty("org.bluez.Adapter1.Powered")
			if err == nil && v.Value() != true {
				err = fmt.Errorf("powered = %v", v)
			}
			return err
		})
	}
	dev, err = newPeripheral(bus, "hci1")
	if err != nil {
		fatal("start the peripheral", err)
	}
	return func() {
		for _, c := range running {
			_ = c.Process.Kill() // It fails if the program ended, which the log explains.
			_ = c.Wait()
		}
	}
}

func adapter(bus *dbus.Conn, hci string) dbus.BusObject {
	return bus.Object("org.bluez", dbus.ObjectPath("/org/bluez/"+hci))
}

func wait(what string, ready func() error) {
	var err error
	for range 300 {
		if err = ready(); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	log, _ := os.ReadFile("/run/log") // Without it, there is still the error.
	fmt.Printf("%s\n", log)
	fatal("wait for "+what, err)
}
