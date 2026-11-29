//go:build !darwin

package platform

import "errors"

func readBootID() (string, error) { return "", errors.New("unsupported-platform") }
