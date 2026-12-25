//go:build windows
// +build windows

package main

import (
	"encoding/base64"
	"fmt"
	"syscall"
	"unsafe"
)

var (
	crypt32 = syscall.NewLazyDLL("crypt32.dll")
	ole32   = syscall.NewLazyDLL("ole32.dll")
)

type dataobj struct {
	CbData uint32
	Data   *byte
}

func dpapiProtect(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	b := []byte(plain)
	in := dataobj{CbData: uint32(len(b)), Data: &b[0]}
	var out dataobj
	r1, _, _ := syscall.NewLazyDLL("crypt32.dll").NewProc("CryptProtectData").Call(
		uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 0,
		uintptr(unsafe.Pointer(&out)),
	)
	if r1 == 0 {
		return "", fmt.Errorf("CryptProtectData failed")
	}
	defer syscall.NewLazyDLL("ole32.dll").NewProc("CoTaskMemFree").Call(uintptr(unsafe.Pointer(out.Data)))
	enc := make([]byte, out.CbData)
	copy(enc, unsafe.Slice(out.Data, out.CbData))
	return base64.StdEncoding.EncodeToString(enc), nil
}

func main() {
	pass := "Admin@2026!"
	enc, err := dpapiProtect(pass)
	if err != nil {
		fmt.Printf("ERROR: %v\n", err)
		return
	}
	fmt.Printf("DPAPI encrypted:\n%s\n", enc)
}