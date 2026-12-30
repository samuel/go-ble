//go:build !darwin && !linux

package ble

import "context"

func openBackend(context.Context, Config) (adapterBackend, error) {
	return nil, ErrUnsupported
}
