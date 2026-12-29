//go:build !darwin

package ble

import "context"

func openBackend(context.Context) (adapterBackend, error) {
	return nil, ErrUnsupported
}
