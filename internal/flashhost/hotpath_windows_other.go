//go:build windows && !amd64

package flashhost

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
