//go:build windows

package shell

import (
	"errors"
	"fmt"
	"syscall"
	"time"
	"unsafe"
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

var (
	procOpenClipboard    = modUser32.NewProc("OpenClipboard")
	procCloseClipboard   = modUser32.NewProc("CloseClipboard")
	procEmptyClipboard   = modUser32.NewProc("EmptyClipboard")
	procSetClipboardData = modUser32.NewProc("SetClipboardData")
	procGlobalAlloc      = modKernel32.NewProc("GlobalAlloc")
	procGlobalFree       = modKernel32.NewProc("GlobalFree")
	procGlobalLock       = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock     = modKernel32.NewProc("GlobalUnlock")
)

// writeClipboardText is a package-level seam so unit tests can intercept clipboard writes without touching OS state.
var writeClipboardText = writeWindowsClipboardText

func writeWindowsClipboardText(text string) error {
	if text == "" {
		return errors.New("剪贴板写入内容为空")
	}
	u16, err := syscall.UTF16FromString(text)
	if err != nil {
		return fmt.Errorf("编码剪贴板文本失败: %w", err)
	}
	defer func() {
		for i := range u16 {
			u16[i] = 0
		}
	}()

	opened := false
	for attempt := 0; attempt < 6; attempt++ {
		if r, _, _ := procOpenClipboard.Call(0); r != 0 {
			opened = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !opened {
		return errors.New("无法访问系统剪贴板（可能正被其他程序占用），请稍后重试")
	}
	defer procCloseClipboard.Call()

	if r, _, err := procEmptyClipboard.Call(); r == 0 {
		return fmt.Errorf("清空系统剪贴板失败: %w", err)
	}

	byteLen := uintptr(len(u16) * 2)
	hMem, _, err := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return fmt.Errorf("分配剪贴板内存失败: %w", err)
	}

	ptr, _, err := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("锁定剪贴板内存失败: %w", err)
	}
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(u16))
	copy(dst, u16)
	procGlobalUnlock.Call(hMem)

	if r, _, err := procSetClipboardData.Call(cfUnicodeText, hMem); r == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("写入系统剪贴板失败: %w", err)
	}
	return nil
}
