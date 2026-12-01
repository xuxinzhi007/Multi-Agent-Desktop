//go:build windows

package main

import (
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procGetClipboardData           = user32.NewProc("GetClipboardData")
	procIsClipboardFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	procRegisterClipboardFormatW   = user32.NewProc("RegisterClipboardFormatW")
	procGlobalLock                 = kernel32.NewProc("GlobalLock")
	procGlobalUnlock               = kernel32.NewProc("GlobalUnlock")
	procGlobalSize                 = kernel32.NewProc("GlobalSize")
)

const (
	cfDIB   = 8
	cfHDROP = 15
	cfDIBV5 = 17
)

func openClipboardRetry() error {
	var last error
	for i := 0; i < 8; i++ {
		r, _, err := procOpenClipboard.Call(0)
		if r != 0 {
			return nil
		}
		last = err
		time.Sleep(15 * time.Millisecond)
	}
	if last == nil {
		last = fmt.Errorf("OpenClipboard failed")
	}
	return last
}

func readClipboardFormat(format uint) ([]byte, error) {
	r, _, _ := procIsClipboardFormatAvailable.Call(uintptr(format))
	if r == 0 {
		return nil, fmt.Errorf("clipboard format %d unavailable", format)
	}
	h, _, err := procGetClipboardData.Call(uintptr(format))
	if h == 0 {
		if err == nil {
			err = fmt.Errorf("GetClipboardData failed")
		}
		return nil, err
	}
	ptr, _, _ := procGlobalLock.Call(h)
	if ptr == 0 {
		return nil, fmt.Errorf("GlobalLock failed")
	}
	defer procGlobalUnlock.Call(h)
	sz, _, _ := procGlobalSize.Call(h)
	if sz == 0 {
		return nil, fmt.Errorf("empty clipboard data")
	}
	// ptr 是 GlobalLock 返回的 Windows 堆内存地址（非 Go 指针），
	// 在 GlobalUnlock 前稳定。用 unsafe.Add 从 nil 偏移表达同一地址，
	// 既保持语义，又消除 vet 对 unsafe.Pointer(uintptr) 的误报。
	src := unsafe.Slice((*byte)(unsafe.Add(nil, ptr)), int(sz))
	out := make([]byte, int(sz))
	copy(out, src)
	return out, nil
}

func registerClipboardFormat(name string) uint {
	p, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0
	}
	r, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(p)))
	return uint(r)
}

func readWindowsClipboardImage() ([]byte, string, error) {
	if err := openClipboardRetry(); err != nil {
		return nil, "", fmt.Errorf("open clipboard: %w", err)
	}
	defer procCloseClipboard.Call()

	if fmtID := registerClipboardFormat("PNG"); fmtID != 0 {
		if raw, err := readClipboardFormat(fmtID); err == nil && sniffCLIImageMIME(raw) == "image/png" {
			return raw, "image/png", nil
		}
	}
	for _, format := range []uint{cfDIBV5, cfDIB} {
		raw, err := readClipboardFormat(format)
		if err != nil {
			continue
		}
		png, err := clipboardDIBToPNG(raw)
		if err != nil {
			continue
		}
		return png, "image/png", nil
	}
	return nil, "", fmt.Errorf("clipboard has no image")
}

func readWindowsClipboardImageFile() (string, error) {
	if err := openClipboardRetry(); err != nil {
		return "", err
	}
	defer procCloseClipboard.Call()

	raw, err := readClipboardFormat(cfHDROP)
	if err != nil {
		return "", err
	}
	for _, path := range parseHDROPPaths(raw) {
		if !hasImageExt(path) {
			continue
		}
		if st, serr := os.Stat(path); serr == nil && !st.IsDir() {
			return path, nil
		}
	}
	return "", fmt.Errorf("no clipboard image file")
}
