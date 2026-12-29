package ble_test

import (
	"context"
	"errors"
	"fmt"
	"time"

	"samuelks.com/ble"
)

// Read a device's battery level.
func Example() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	adapter, err := ble.Open(ctx)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer adapter.Close() //nolint:errcheck // nothing to do about it

	battery := ble.UUID16(0x180f)
	for ad, err := range adapter.Scan(ctx, battery) {
		if err != nil {
			fmt.Println(err)
			return
		}
		conn, err := adapter.Connect(ctx, ad.ID)
		if err != nil {
			fmt.Println(err)
			return
		}
		defer conn.Close() //nolint:errcheck // nothing to do about it
		level, err := conn.Characteristic(ctx, battery, ble.UUID16(0x2a19))
		if err != nil {
			fmt.Println(err)
			return
		}
		value, err := level.Read(ctx)
		if err != nil || len(value) != 1 {
			fmt.Println("no battery level:", err)
			return
		}
		fmt.Printf("%s: %d%%\n", ad.LocalName, value[0])
		return
	}
}

// Print a heart rate monitor's measurements until it disconnects.
func ExampleCharacteristic_Subscribe() {
	heartRate := func(ctx context.Context, conn *ble.Conn) error {
		measurement, err := conn.Characteristic(ctx, ble.UUID16(0x180d), ble.UUID16(0x2a37))
		if err != nil {
			return err
		}
		sub, err := measurement.Subscribe(ctx)
		if err != nil {
			return err
		}
		for {
			value, err := sub.Next(ctx)
			if errors.Is(err, ble.ErrDisconnected) {
				return nil
			}
			if err != nil {
				return err
			}
			if len(value) >= 2 && value[0]&1 == 0 {
				fmt.Println(value[1], "bpm")
			}
		}
	}
	_ = heartRate
}
