// Command blegatt connects to a Bluetooth Low Energy device and lists its services and
// characteristics. It can also read and subscribe to them.
//
//	blegatt [-values] [-read UUID] [-subscribe UUID [-n 10]] [-timeout 1m] DEVICE
//
// DEVICE is an ID from lsble, or part of a name.
package main

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"samuelks.com/ble"
	"samuelks.com/ble/internal/cli"
)

type options struct {
	device          string
	values          bool
	read, subscribe *ble.UUID
	count           int
	timeout         time.Duration
}

func main() {
	cli.Main("blegatt", func(ctx context.Context) error {
		o, err := parse(os.Args[1:], os.Stderr)
		if err != nil {
			return err
		}
		return run(ctx, o, os.Stdout)
	})
}

func parse(args []string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("blegatt", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: blegatt [flags] DEVICE\n\nDEVICE is an ID from lsble, or part of a name.\n\n") //nolint:errcheck // nowhere to report it
		fs.PrintDefaults()
	}
	uuid := func(to **ble.UUID) func(string) error {
		return func(s string) error {
			u, err := ble.ParseUUID(s)
			*to = &u
			return err
		}
	}
	fs.BoolVar(&o.values, "values", false, "list the value of every readable characteristic; the system may ask to pair")
	fs.Func("read", "print the value of the characteristic with this `UUID`, instead of the list", uuid(&o.read))
	fs.Func("subscribe", "print values the characteristic with this `UUID` sends, instead of the list", uuid(&o.subscribe))
	fs.IntVar(&o.count, "n", 0, "with -subscribe, exit after this many values")
	fs.DurationVar(&o.timeout, "timeout", time.Minute, "how long to try finding, connecting to, and reading the device")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	switch {
	case fs.NArg() != 1 || fs.Arg(0) == "":
		return o, errors.New("one device is required")
	case o.read != nil && o.subscribe != nil:
		return o, errors.New("-read and -subscribe can't be combined")
	case o.count < 0:
		return o, errors.New("-n can't be negative")
	}
	o.device = fs.Arg(0)
	return o, nil
}

func run(ctx context.Context, o options, w io.Writer) (err error) {
	setup, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	a, err := ble.Config{Passkey: cli.Passkey}.Open(setup)
	if err != nil {
		return err
	}
	defer func() { err = cmp.Or(err, a.Close()) }()

	id, err := ble.ParseDeviceID(o.device)
	if err != nil {
		if id, err = find(setup, a, o.device); err != nil {
			return err
		}
	}
	conn, err := a.Connect(setup, id)
	if err != nil {
		return err
	}
	switch {
	case o.read != nil:
		ch, err := characteristic(setup, conn, *o.read)
		if err != nil {
			return err
		}
		v, err := ch.Read(setup)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(w, format(v))
		return err
	case o.subscribe != nil:
		ch, err := characteristic(setup, conn, *o.subscribe)
		if err != nil {
			return err
		}
		sub, err := ch.Subscribe(setup)
		if err != nil {
			return err
		}
		return watch(ctx, sub, o.count, w)
	default:
		return list(setup, conn, o.values, w)
	}
}

// find returns the first device whose name contains name.
func find(ctx context.Context, a *ble.Adapter, name string) (ble.DeviceID, error) {
	for ad, err := range a.Scan(ctx) {
		if err != nil {
			return ble.DeviceID{}, err
		}
		if ad.Connectable && strings.Contains(strings.ToLower(ad.LocalName), strings.ToLower(name)) {
			return ad.ID, nil
		}
	}
	return ble.DeviceID{}, fmt.Errorf("no device with %q in its name found", name)
}

// characteristic returns the first characteristic with a UUID, in any service.
func characteristic(ctx context.Context, conn *ble.Conn, u ble.UUID) (*ble.Characteristic, error) {
	services, err := conn.Services(ctx)
	if err != nil {
		return nil, err
	}
	for _, s := range services {
		chars, err := s.Characteristics(ctx, u)
		if err != nil {
			return nil, err
		}
		if len(chars) > 0 {
			return chars[0], nil
		}
	}
	return nil, fmt.Errorf("the device has no characteristic %s", cli.UUID(u))
}

func list(ctx context.Context, conn *ble.Conn, values bool, w io.Writer) error {
	services, err := conn.Services(ctx)
	if err != nil {
		return err
	}
	for _, s := range services {
		if _, err := fmt.Fprintln(w, "service", cli.UUID(s.UUID())); err != nil {
			return err
		}
		chars, err := s.Characteristics(ctx)
		if err != nil {
			return err
		}
		for _, ch := range chars {
			line := fmt.Sprintf("  %s: %s", cli.UUID(ch.UUID()), ch.Properties())
			if values && ch.Properties()&ble.PropertyRead != 0 {
				v, err := ch.Read(ctx)
				switch {
				case err == nil:
					line += "\n    " + format(v)
				case ctx.Err() != nil || conn.Err() != nil:
					return err
				default:
					line += "\n    " + err.Error()
				}
			}
			if _, err := fmt.Fprintln(w, line); err != nil {
				return err
			}
		}
	}
	return nil
}

// values is a *ble.Subscription.
type values interface {
	Next(ctx context.Context) ([]byte, error)
}

// watch prints values until there have been n, if it isn't 0, or an interrupt.
func watch(ctx context.Context, sub values, n int, w io.Writer) error {
	for i := 0; n == 0 || i < n; i++ {
		v, err := sub.Next(ctx)
		if errors.Is(err, context.Canceled) {
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(w, format(v)); err != nil {
			return err
		}
	}
	return nil
}

// format returns a value as hex, followed by the text if it looks like any. One or two printable bytes
// are more likely to be a number.
func format(v []byte) string {
	if len(v) == 0 {
		return "(empty)"
	}
	s := hex.EncodeToString(v)
	text := strings.TrimRight(string(v), "\x00")
	if len(text) < 3 || !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return s
	}
	return fmt.Sprintf("%s %q", s, text)
}
