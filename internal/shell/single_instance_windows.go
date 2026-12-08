//go:build windows

package shell

import (
	"syscall"
	"unsafe"
)

var (
	procCreateMutexW        = modKernel32.NewProc("CreateMutexW")
	procCloseHandleMain     = modKernel32.NewProc("CloseHandle")
	procFindWindowW         = modUser32.NewProc("FindWindowW")
	procSetForegroundWindow = modUser32.NewProc("SetForegroundWindow")
)

const errAlreadyExists = 183

// AcquireSingleInstance creates a per-user named mutex. If another main shell instance is already
// running, it restores and brings the existing window to the foreground and returns (nil, false).
func AcquireSingleInstance(mutexName string) (release func(), ok bool) {
	namePtr, err := syscall.UTF16PtrFromString(mutexName)
	if err != nil {
		return func() {}, true
	}
	h, _, lastErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	if h == 0 {
		return func() {}, true
	}
	if errno, isErrno := lastErr.(syscall.Errno); isErrno && errno == errAlreadyExists {
		procCloseHandleMain.Call(h)
		if clsPtr, err := syscall.UTF16PtrFromString("DDTHubMainWindow"); err == nil {
			if existing, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(clsPtr)), 0); existing != 0 {
				if vis, _, _ := procIsWindowVisible.Call(existing); vis == 0 {
					procPostMessageW.Call(existing, wmTrayRestore, 0, 0)
				} else {
					if iconic, _, _ := procIsIconic.Call(existing); iconic != 0 {
						procShowWindow.Call(existing, swRestore)
					}
					procSetForegroundWindow.Call(existing)
				}
			}
		}
		return nil, false
	}
	return func() { procCloseHandleMain.Call(h) }, true
}
