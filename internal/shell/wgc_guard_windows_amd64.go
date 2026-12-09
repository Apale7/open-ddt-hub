//go:build windows && amd64

package shell

import (
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

const wgcMSVCExceptionCode = 0xE06D7363

// wgcGuardState matches the exact byte offsets used by wgc_guard_windows_amd64.s.
type wgcGuardState struct {
	savedCtx      [1232]byte // Windows x64 CONTEXT (must be 16-byte aligned)
	activeTID     uint64
	rtlCaptureCtx uint64
	rtlRestoreCtx uint64
	caughtCode    uint64
	caughtParam0  uint64
	caughtParam1  uint64
	vchHits       uint64
	callFn        uint64
	callArg0      uint64
	callArg1      uint64
	callArg2      uint64
	callArg3      uint64
}

var (
	// Pointer-free static backing storage (.noptrbss) with 16-byte alignment slack for CONTEXT.
	gWGCGuardBuf      [16 + unsafe.Sizeof(wgcGuardState{})]byte
	gWGCGuardStatePtr uintptr // read directly by wgc_guard_windows_amd64.s

	wgcGuardOnce  sync.Once
	wgcGuardMu    sync.Mutex
	wgcGuardReady bool

	procAddVectoredContinueHandlerWGC = modKernel32.NewProc("AddVectoredContinueHandler")
	procRtlCaptureContextWGC          = modKernel32.NewProc("RtlCaptureContext")
	procRtlRestoreContextWGC          = modNtdll.NewProc("RtlRestoreContext")
)

func wgcGuardedCall4PC() uintptr
func wgcGuardVCHPC() uintptr

func ensureWGCGuardVCH() *wgcGuardState {
	wgcGuardOnce.Do(func() {
		if procAddVectoredContinueHandlerWGC.Find() != nil ||
			procRtlCaptureContextWGC.Find() != nil ||
			procRtlRestoreContextWGC.Find() != nil {
			return
		}
		base := uintptr(unsafe.Pointer(&gWGCGuardBuf[0]))
		aligned := (base + 15) &^ 15
		st := (*wgcGuardState)(wgcNativePtr(aligned))
		st.rtlCaptureCtx = uint64(procRtlCaptureContextWGC.Addr())
		st.rtlRestoreCtx = uint64(procRtlRestoreContextWGC.Addr())
		atomic.StoreUintptr(&gWGCGuardStatePtr, aligned)

		hVCH, _, _ := procAddVectoredContinueHandlerWGC.Call(1, wgcGuardVCHPC())
		if hVCH == 0 {
			atomic.StoreUintptr(&gWGCGuardStatePtr, 0)
			return
		}
		wgcGuardReady = true
	})
	if !wgcGuardReady {
		return nil
	}
	ptr := atomic.LoadUintptr(&gWGCGuardStatePtr)
	if ptr == 0 {
		return nil
	}
	return (*wgcGuardState)(wgcNativePtr(ptr))
}

func wgcGuardVCHHits() uint64 {
	ptr := atomic.LoadUintptr(&gWGCGuardStatePtr)
	if ptr == 0 {
		return 0
	}
	st := (*wgcGuardState)(wgcNativePtr(ptr))
	return atomic.LoadUint64(&st.vchHits)
}

// wgcGuardedCall4Raw invokes a 4-argument Windows x64 native function while guarding the calling
// OS thread against uncaught MSVC C++ exceptions (0xE06D7363).
//
//go:uintptrescapes
func wgcGuardedCall4Raw(fn, a0, a1, a2, a3 uintptr) (hr uintptr, caughtCXX bool, param0, param1 uintptr) {
	if fn == 0 {
		return ePointerHR, false, 0, 0
	}
	st := ensureWGCGuardVCH()
	if st == nil {
		r, _, _ := syscall.SyscallN(fn, a0, a1, a2, a3)
		return r, false, 0, 0
	}
	wgcGuardMu.Lock()
	defer wgcGuardMu.Unlock()

	r, _, _ := syscall.SyscallN(
		wgcGuardedCall4PC(),
		fn, a0, a1, a2, a3,
		uintptr(unsafe.Pointer(st)),
	)
	if st.caughtCode == wgcMSVCExceptionCode {
		return r, true, uintptr(st.caughtParam0), uintptr(st.caughtParam1)
	}
	return r, false, 0, 0
}

// wgcComCallGuarded4 invokes a 3-argument COM vtable slot (4 total args including `this`)
// while guarding against uncaught 0xE06D7363 exceptions from WinRT/COM interop DLLs.
//
//go:uintptrescapes
func wgcComCallGuarded4(obj uintptr, slot int, a1, a2, a3 uintptr) (hr uintptr, caughtCXX bool, param0, param1 uintptr) {
	if obj == 0 {
		return ePointerHR, false, 0, 0
	}
	vtbl := *(*uintptr)(wgcNativePtr(obj))
	if vtbl == 0 {
		return ePointerHR, false, 0, 0
	}
	fn := *(*uintptr)(unsafe.Add(wgcNativePtr(vtbl), uintptr(slot)*unsafe.Sizeof(uintptr(0))))
	if fn == 0 {
		return ePointerHR, false, 0, 0
	}
	return wgcGuardedCall4Raw(fn, obj, a1, a2, a3)
}
