//go:build windows

package shell

import (
	"crypto/sha256"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	taskbarStoreIID    = comGUID{0x886d8eeb, 0x8cf2, 0x4446, [8]byte{0x8d, 0x02, 0xcd, 0xba, 0x1d, 0xbd, 0xcf, 0x99}}
	taskbarAppModel    = comGUID{0x9f4c2855, 0x9f79, 0x4b39, [8]byte{0xa8, 0xd0, 0xe1, 0xd4, 0x2d, 0xe1, 0xd5, 0xf3}}
	taskbarGetStore    = modShell32.NewProc("SHGetPropertyStoreForWindow")
	taskbarDestroyIcon = modUser32.NewProc("DestroyIcon")
)

func taskbarIdentity(id string) string {
	if id == "" {
		return "DDTHub.Game.Default"
	}
	return fmt.Sprintf("DDTHub.Game.G%x", sha256.Sum256([]byte(id)))
}

// setTaskbarIdentity binds an explicit per-window AppUserModelID on a native
// detached top-level frame so Windows natively groups windows of the same
// logical team under one taskbar button while keeping the workbench separate
// and preserving full native Alt+Tab / Win+Tab window switching.
// Always call with clear=true before destroying the window.
func setTaskbarIdentity(hwnd uintptr, id string, clear bool) bool {
	if hwnd == 0 || taskbarGetStore.Find() != nil {
		return false
	}
	var store uintptr
	hr, _, _ := taskbarGetStore.Call(hwnd, uintptr(unsafe.Pointer(&taskbarStoreIID)), uintptr(unsafe.Pointer(&store)))
	if !wgcHRSucceeded(hr) || store == 0 {
		return false
	}
	defer wgcRelease(store)
	type propertyKey struct {
		fmtid comGUID
		pid   uint32
	}
	type variant struct {
		vt          uint16
		_           [3]uint16
		data, extra uintptr
	}
	set := func(pid uint32, v variant) bool {
		key := propertyKey{taskbarAppModel, pid}
		return wgcHRSucceeded(wgcComCall(store, 6, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&v))))
	}
	if clear {
		set(5, variant{})
		set(9, variant{})
		return true
	}
	text, _ := syscall.UTF16PtrFromString(taskbarIdentity(id))
	set(9, variant{vt: 11, data: 0xffff}) // PreventPinning must precede ID
	ok := set(5, variant{vt: 31, data: uintptr(unsafe.Pointer(text))})
	runtime.KeepAlive(text)
	return ok
}
