//go:build windows && amd64

package flashhost

import (
	"sync/atomic"
	"syscall"
	"unsafe"
)

type hotpathAsmState struct {
	seq                uint64
	adjusted           uint64
	perfOn             uint64
	origQPC            uintptr
	origTGT            uintptr
	origGTC            uintptr
	origGTC64          uintptr
	goCbQPC            uintptr
	goCbTGT            uintptr
	goCbGTC            uintptr
	goCbGTC64          uintptr
	baseQPC            int64
	virtQPCInt         int64
	virtQPC            float64
	rate               float64
	rateIsOne          uint64
	virtTGT            float64
	virtGTC            float64
	virtGTC64          float64
	msPerQPCScaled     float64
	fastChildHWND      uintptr
	fastChildOrig      uintptr
	callWindowProcAddr uintptr
	goCbChildWndProc   uintptr
	addrQPC            uintptr
	addrTGT            uintptr
	addrGTC            uintptr
	addrGTC64          uintptr
}

var (
	gHotpathState    hotpathAsmState
	gHotpathStatePtr uintptr
)

func init() {
	gHotpathStatePtr = uintptr(unsafe.Pointer(&gHotpathState))
}

func speedQPCThunkPC() uintptr
func speedTGTThunkPC() uintptr
func speedGTCThunkPC() uintptr
func speedGTC64ThunkPC() uintptr
func flashChildWndProcThunkPC() uintptr
func paintUpdateWindowThunkPC() uintptr

var cbSuppressPaintUpdateWindow uintptr
var cbTraceFlashFocus = syscall.NewCallback(traceFlashFocus)

func paintUpdateWindowCallback() uintptr {
	cbSuppressPaintUpdateWindow = syscall.NewCallback(suppressPaintUpdateWindow)
	return paintUpdateWindowThunkPC()
}

func syncHotpathPerfFlag(enabled bool) {
	var v uint64
	if enabled {
		v = 1
	}
	atomic.StoreUint64(&gHotpathState.perfOn, v)
}

func syncHotpathClockAddrs() {
	atomic.StoreUintptr(&gHotpathState.addrQPC, addrSpeedQPC)
	atomic.StoreUintptr(&gHotpathState.addrTGT, addrSpeedTimeGetTime)
	atomic.StoreUintptr(&gHotpathState.addrGTC, addrSpeedGetTickCount)
	atomic.StoreUintptr(&gHotpathState.addrGTC64, addrSpeedGetTickCount64)
}

func syncHotpathSpeedOrigPtrs() {
	atomic.StoreUintptr(&gHotpathState.origQPC, origSpeedQPC)
	atomic.StoreUintptr(&gHotpathState.origTGT, origSpeedTimeGetTime)
	atomic.StoreUintptr(&gHotpathState.origGTC, origSpeedGetTickCount)
	atomic.StoreUintptr(&gHotpathState.origGTC64, origSpeedGetTickCount64)
}

func syncHotpathSpeedGoCallbacks(qpc, tgt, gtc, gtc64 uintptr) {
	atomic.StoreUintptr(&gHotpathState.goCbQPC, qpc)
	atomic.StoreUintptr(&gHotpathState.goCbTGT, tgt)
	atomic.StoreUintptr(&gHotpathState.goCbGTC, gtc)
	atomic.StoreUintptr(&gHotpathState.goCbGTC64, gtc64)
}

func publishHotpathClockSnapshot(adjusted bool, snap *speedClockSnapshot) {
	if snap == nil {
		if !adjusted {
			atomic.StoreUint64(&gHotpathState.adjusted, 0)
		}
		return
	}
	// Seqlock write: odd -> write payload -> even. Caller already holds gSpeedRateMu.
	atomic.AddUint64(&gHotpathState.seq, 1)
	gHotpathState.baseQPC = snap.baseQPC
	gHotpathState.virtQPCInt = snap.virtQPCInt
	gHotpathState.virtQPC = snap.virtQPC
	gHotpathState.rate = snap.rate
	if snap.rate == 1.0 {
		gHotpathState.rateIsOne = 1
	} else {
		gHotpathState.rateIsOne = 0
	}
	gHotpathState.virtTGT = snap.virtTGT
	gHotpathState.virtGTC = snap.virtGTC
	gHotpathState.virtGTC64 = snap.virtGTC64
	gHotpathState.msPerQPCScaled = gMsPerQPC * snap.rate
	atomic.AddUint64(&gHotpathState.seq, 1)
	if adjusted {
		atomic.StoreUint64(&gHotpathState.adjusted, 1)
	} else {
		atomic.StoreUint64(&gHotpathState.adjusted, 0)
	}
}

func syncHotpathChildWndProc(goCB, callWndProcAddr uintptr) {
	atomic.StoreUintptr(&gHotpathState.goCbChildWndProc, goCB)
	atomic.StoreUintptr(&gHotpathState.callWindowProcAddr, callWndProcAddr)
}

func setHotpathFastChild(hwnd, orig uintptr) {
	// Clear HWND first so concurrent calls never pair old HWND with new orig.
	atomic.StoreUintptr(&gHotpathState.fastChildHWND, 0)
	atomic.StoreUintptr(&gHotpathState.fastChildOrig, orig)
	atomic.StoreUintptr(&gHotpathState.fastChildHWND, hwnd)
}

func clearHotpathFastChild(hwnd uintptr) {
	if hwnd == 0 || atomic.LoadUintptr(&gHotpathState.fastChildHWND) == hwnd {
		atomic.StoreUintptr(&gHotpathState.fastChildHWND, 0)
		atomic.StoreUintptr(&gHotpathState.fastChildOrig, 0)
	}
}

func speedClockCallbacks(goQPC, goTGT, goGTC, goGTC64 uintptr) (qpc, tgt, gtc, gtc64 uintptr) {
	syncHotpathClockAddrs()
	syncHotpathSpeedGoCallbacks(goQPC, goTGT, goGTC, goGTC64)
	return speedQPCThunkPC(), speedTGTThunkPC(), speedGTCThunkPC(), speedGTC64ThunkPC()
}

func flashChildWndProcCallback(goCB, callWndProcAddr uintptr) uintptr {
	syncHotpathChildWndProc(goCB, callWndProcAddr)
	return flashChildWndProcThunkPC()
}
