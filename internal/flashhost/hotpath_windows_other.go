//go:build windows && !amd64

package flashhost

import "syscall"

func paintUpdateWindowCallback() uintptr {
	return syscall.NewCallback(func(hwnd uintptr) uintptr {
		if suppressPaintUpdateWindow(hwnd) != 0 {
			return 1
		}
		return callOrigUpdateWindow(hwnd)
	})
}

func syncHotpathPerfFlag(bool)                                     {}
func syncHotpathClockAddrs()                                       {}
func syncHotpathSpeedOrigPtrs()                                    {}
func publishHotpathClockSnapshot(bool, *speedClockSnapshot)        {}
func setHotpathFastChild(uintptr, uintptr)                         {}
func clearHotpathFastChild(uintptr)                                {}
func speedClockCallbacks(qpc, tgt, gtc, gtc64 uintptr) (uintptr, uintptr, uintptr, uintptr) {
	return qpc, tgt, gtc, gtc64
}
func flashChildWndProcCallback(goCB, _ uintptr) uintptr {
	return goCB
}
