//go:build !darwin || !cgo

package platform

import (
	"errors"
	"net"
)

func LaunchdListener(string, int) (net.Listener, error) {
	return nil, errors.ErrUnsupported
}
