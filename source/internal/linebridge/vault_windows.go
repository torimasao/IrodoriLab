//go:build windows

package linebridge

import (
	"errors"
	"runtime"
	"syscall"
	"unsafe"
)

type dpapiBlob struct {
	Size uint32
	Data *byte
}

var (
	crypt32  = syscall.NewLazyDLL("crypt32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
)

func transformDPAPI(b []byte, encrypt bool) ([]byte, error) {
	if len(b) == 0 {
		return nil, errors.New("empty secret store")
	}
	in := dpapiBlob{uint32(len(b)), &b[0]}
	var out dpapiBlob
	var r uintptr
	var err error
	if encrypt {
		r, _, err = crypt32.NewProc("CryptProtectData").Call(uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 1, uintptr(unsafe.Pointer(&out)))
	} else {
		r, _, err = crypt32.NewProc("CryptUnprotectData").Call(uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 1, uintptr(unsafe.Pointer(&out)))
	}
	runtime.KeepAlive(b)
	if r == 0 {
		return nil, err
	}
	defer kernel32.NewProc("LocalFree").Call(uintptr(unsafe.Pointer(out.Data)))
	if out.Size > 16<<20 {
		return nil, errors.New("invalid vault size")
	}
	return append([]byte(nil), unsafe.Slice(out.Data, int(out.Size))...), nil
}

func protectData(b []byte) ([]byte, error)   { return transformDPAPI(b, true) }
func unprotectData(b []byte) ([]byte, error) { return transformDPAPI(b, false) }
