//go:build !windows

package linebridge

import "errors"

func protectData(b []byte) ([]byte, error) {
	return nil, errors.New("OS vault protection requires Windows DPAPI")
}

func unprotectData(b []byte) ([]byte, error) {
	return nil, errors.New("OS vault protection requires Windows DPAPI")
}
