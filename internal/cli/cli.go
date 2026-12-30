// Package cli has what the commands share.
package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"samuelks.com/ble"
)

// Main runs a command with a context that ends on an interrupt, and exits with its status.
func Main(name string, run func(ctx context.Context) error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx)
	stop()
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
	default:
		fmt.Fprintf(os.Stderr, "%s: %s\n", name, message(err))
		os.Exit(1)
	}
}

func message(err error) string {
	text := strings.TrimPrefix(err.Error(), "ble: ")
	switch {
	case errors.Is(err, ble.ErrNotAuthorized):
		return text + "\nAllow Bluetooth for the app this command runs in, such as the terminal."
	case errors.Is(err, ble.ErrPoweredOff):
		return text + "\nTurn on Bluetooth and try again."
	}
	return text
}

// Passkey asks for the pairing code that a device shows. It is for ble.Config.
func Passkey(ctx context.Context, id ble.DeviceID) (uint32, error) {
	fmt.Fprintf(os.Stderr, "Pairing code shown on %s: ", id)
	return readPasskey(ctx, os.Stdin)
}

// readPasskey reads a line with a code. If ctx ends first, the read is left waiting.
func readPasskey(ctx context.Context, r io.Reader) (uint32, error) {
	type result struct {
		code uint32
		err  error
	}
	done := make(chan result, 1)
	go func() {
		line, err := bufio.NewReader(r).ReadString('\n')
		if err != nil {
			done <- result{0, err}
			return
		}
		code, err := strconv.ParseUint(strings.TrimSpace(line), 10, 32)
		done <- result{uint32(code), err}
	}()
	select {
	case r := <-done:
		return r.code, r.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// UUID formats a UUID as briefly as ble.ParseUUID accepts.
func UUID(u ble.UUID) string {
	v, ok := u.Short()
	switch {
	case !ok:
		return u.String()
	case v <= 0xffff:
		return fmt.Sprintf("%04x", v)
	default:
		return fmt.Sprintf("%08x", v)
	}
}

// UUIDs formats a list of UUIDs.
func UUIDs(uuids []ble.UUID) string {
	s := make([]string, len(uuids))
	for i, u := range uuids {
		s[i] = UUID(u)
	}
	return strings.Join(s, " ")
}

// Text returns s, which a device sent, as text that is safe to print in a terminal.
func Text(s string) string {
	q := strconv.QuoteToGraphic(s)
	if q == `"`+s+`"` {
		return s
	}
	return q
}
