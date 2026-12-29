// Command lsble lists nearby Bluetooth Low Energy devices.
//
//	lsble [-t 5s] [-json] [-all] [-name text] [-service 180f]
package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"iter"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"samuelks.com/ble"
	"samuelks.com/ble/internal/cli"
)

type scanFunc func(ctx context.Context, services ...ble.UUID) iter.Seq2[ble.Advertisement, error]

func main() {
	cli.Main("lsble", func(ctx context.Context) error {
		return run(ctx, os.Args[1:], os.Stdout, os.Stderr, open)
	})
}

// open waits for the adapter, which can include the user allowing access to Bluetooth.
func open(ctx context.Context) (scanFunc, error) {
	a, err := ble.Open(ctx)
	if err != nil {
		return nil, err
	}
	return a.Scan, nil // The process exits after the scan, which closes the adapter.
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, open func(context.Context) (scanFunc, error)) error {
	fs := flag.NewFlagSet("lsble", flag.ContinueOnError)
	fs.SetOutput(stderr)
	duration := fs.Duration("t", 5*time.Second, "how long to scan; an interrupt ends the scan early")
	asJSON := fs.Bool("json", false, "print JSON")
	all := fs.Bool("all", false, "include devices without a name in the table")
	name := fs.String("name", "", "only devices whose name contains `text`, ignoring case")
	var services []ble.UUID
	fs.Func("service", "only devices that advertise this service `UUID`; can be repeated", func(s string) error {
		u, err := ble.ParseUUID(s)
		services = append(services, u)
		return err
	})
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}

	scan, err := open(ctx)
	if err != nil {
		return err
	}
	devices, err := collect(ctx, *duration, services, scan)
	if err != nil {
		return err
	}
	unnamed := 0
	devices = slices.DeleteFunc(devices, func(d ble.Advertisement) bool {
		if !strings.Contains(strings.ToLower(d.LocalName), strings.ToLower(*name)) {
			return true
		}
		if d.LocalName == "" && !*all && !*asJSON && len(services) == 0 {
			unnamed++
			return true
		}
		return false
	})
	if *asJSON {
		return writeJSON(stdout, devices)
	}
	if err := writeTable(stdout, devices); err != nil {
		return err
	}
	if unnamed > 0 {
		fmt.Fprintf(stderr, "%d without a name not shown; use -all to list them\n", unnamed) //nolint:errcheck // only a hint
	}
	return nil
}

// collect scans for a while and returns one merged advertisement for each device, nearest first.
func collect(ctx context.Context, d time.Duration, services []ble.UUID, scan scanFunc) ([]ble.Advertisement, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	found := make(map[ble.DeviceID]ble.Advertisement)
	for ad, err := range scan(ctx, services...) {
		if err != nil {
			return nil, err
		}
		found[ad.ID] = merge(found[ad.ID], ad)
	}
	var devices []ble.Advertisement
	for _, ad := range found {
		devices = append(devices, ad)
	}
	slices.SortFunc(devices, func(a, b ble.Advertisement) int {
		return cmp.Or(cmp.Compare(b.RSSI, a.RSSI), strings.Compare(a.ID.String(), b.ID.String()))
	})
	return devices, nil
}

// merge adds what an older advertisement had to a newer one. A device can split its data between
// advertisements and scan responses.
func merge(old, ad ble.Advertisement) ble.Advertisement {
	ad.LocalName = cmp.Or(ad.LocalName, old.LocalName)
	ad.Connectable = ad.Connectable || old.Connectable
	for _, u := range old.Services {
		if !slices.Contains(ad.Services, u) {
			ad.Services = append(ad.Services, u)
		}
	}
	if len(ad.ManufacturerData) == 0 {
		ad.ManufacturerData = old.ManufacturerData
	}
	for _, sd := range old.ServiceData {
		if !slices.ContainsFunc(ad.ServiceData, func(n ble.ServiceData) bool { return n.Service == sd.Service }) {
			ad.ServiceData = append(ad.ServiceData, sd)
		}
	}
	slices.SortFunc(ad.Services, func(a, b ble.UUID) int { return bytes.Compare(a[:], b[:]) })
	return ad
}

func writeTable(w io.Writer, devices []ble.Advertisement) error {
	var buf bytes.Buffer
	tw := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tRSSI\tNAME\tSERVICES") //nolint:errcheck // Flush reports errors
	for _, d := range devices {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\n", d.ID, d.RSSI, cli.Text(d.LocalName), cli.UUIDs(d.Services)) //nolint:errcheck // Flush reports errors
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	// Empty trailing columns leave padding at the ends of lines.
	var out bytes.Buffer
	for line := range bytes.Lines(buf.Bytes()) {
		out.Write(bytes.TrimRight(line, " \n"))
		out.WriteByte('\n')
	}
	_, err := w.Write(out.Bytes())
	return err
}

type jsonDevice struct {
	ID               ble.DeviceID      `json:"id"`
	Name             string            `json:"name,omitempty"`
	RSSI             int               `json:"rssi"`
	Connectable      bool              `json:"connectable"`
	Services         []string          `json:"services,omitempty"`
	ManufacturerData map[string]string `json:"manufacturer_data,omitempty"` // hex, by company ID
	ServiceData      map[string]string `json:"service_data,omitempty"`      // hex, by service
}

func writeJSON(w io.Writer, devices []ble.Advertisement) error {
	out := make([]jsonDevice, len(devices))
	for i, d := range devices {
		j := jsonDevice{ID: d.ID, Name: d.LocalName, RSSI: d.RSSI, Connectable: d.Connectable}
		for _, u := range d.Services {
			j.Services = append(j.Services, cli.UUID(u))
		}
		for _, m := range d.ManufacturerData {
			if j.ManufacturerData == nil {
				j.ManufacturerData = make(map[string]string)
			}
			j.ManufacturerData[fmt.Sprintf("%04x", m.Company)] = hex.EncodeToString(m.Data)
		}
		for _, s := range d.ServiceData {
			if j.ServiceData == nil {
				j.ServiceData = make(map[string]string)
			}
			j.ServiceData[cli.UUID(s.Service)] = hex.EncodeToString(s.Data)
		}
		out[i] = j
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}
