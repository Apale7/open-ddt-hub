//go:build windows

package flashhost

import (
	"errors"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

// In-process Flash 19 background anti-throttle & Windows EcoQoS controller:
//
// Empirical verification against Flash64_19_0_0_162.ocx confirms that Adobe Flash Player 19
// checks GDI32!RectVisible on the ActiveX child window DC (alongside USER32!IsWindowVisible /
// USER32!IsIconic) to engage invisible-window sleep throttling (~3.3fps when hidden).
//
// Patching ONLY Flash64_19_0_0_162.ocx's own PE64 IAT allows a background worker's OS window to
// remain genuinely hidden (SW_HIDE — zero DWM compositing, zero focus/Z-order interference, and
// zero OS WM_PAINT delivery) while Flash's AVM2 frame scheduler continues stepping at full 25fps
// whenever background sync is active (during startup/reload loading or smart/always sync modes).

const (
	gaRoot = 2

	processPowerThrottlingInfoClass     = 4
	processPowerThrottlingVersion       = 1
	processPowerThrottlingExecSpeed     = 0x00000001
	processPowerThrottlingIgnoreTimeRes = 0x00000004
)

type processPowerThrottlingState struct {
	Version     uint32
	ControlMask uint32
	StateMask   uint32
}

var (
	bgSyncInstallOnce sync.Once
	gBgSyncActiveCnt  atomic.Int32

	origBgIsWindowVisible uintptr
	origBgIsIconic        uintptr
	origBgRectVisible     uintptr

	cbBgIsWindowVisible uintptr
	cbBgIsIconic        uintptr
	cbBgRectVisible     uintptr

	procGetAncestor           = modUser32.NewProc("GetAncestor")
	procWindowFromDC          = modUser32.NewProc("WindowFromDC")
	procBgIsWindowVisible     = modUser32.NewProc("IsWindowVisible")
	procBgIsIconic            = modUser32.NewProc("IsIconic")
	procBgRectVisible         = modGdi32.NewProc("RectVisible")
	procSetProcessInformation = modKernel32.NewProc("SetProcessInformation")
)

// IsBackgroundSyncActive reports whether at least one Host in this process currently has
// background anti-throttle sync enabled (used by SetWaitableTimerEx to disable coalescing).
func IsBackgroundSyncActive() bool {
	return gBgSyncActiveCnt.Load() > 0
}

// SetBackgroundSyncActive toggles in-process Flash 19 invisible-window anti-throttling for this Host.
// Safe to call from any goroutine; takes effect immediately without reloading or showing the window.
func (h *Host) SetBackgroundSyncActive(active bool) {
	if h == nil {
		return
	}
	prev := h.bgSync.Swap(active)
	if prev == active {
		return
	}
	if active {
		gBgSyncActiveCnt.Add(1)
	} else {
		gBgSyncActiveCnt.Add(-1)
	}
}

// BackgroundSyncActive reports whether anti-throttle background sync is currently active on this Host.
func (h *Host) BackgroundSyncActive() bool {
	if h == nil {
		return false
	}
	return h.bgSync.Load()
}

func hostForFlashWindow(hwnd uintptr) *Host {
	if hwnd == 0 {
		return nil
	}
	if v, ok := gHwndHost.Load(hwnd); ok {
		return v.(*Host)
	}
	root, _, _ := procGetAncestor.Call(hwnd, gaRoot)
	if root != 0 && root != hwnd {
		if v, ok := gHwndHost.Load(root); ok {
			return v.(*Host)
		}
	}
	return nil
}

func hookedBgIsWindowVisible(hwnd uintptr) uintptr {
	if gBgSyncActiveCnt.Load() > 0 {
		if h := hostForFlashWindow(hwnd); h != nil && h.bgSync.Load() {
			return 1
		}
	}
	if origBgIsWindowVisible != 0 {
		r, _, _ := syscall.SyscallN(origBgIsWindowVisible, hwnd)
		return r
	}
	r, _, _ := procBgIsWindowVisible.Call(hwnd)
	return r
}

func hookedBgIsIconic(hwnd uintptr) uintptr {
	if gBgSyncActiveCnt.Load() > 0 {
		if h := hostForFlashWindow(hwnd); h != nil && h.bgSync.Load() {
			return 0
		}
	}
	if origBgIsIconic != 0 {
		r, _, _ := syscall.SyscallN(origBgIsIconic, hwnd)
		return r
	}
	r, _, _ := procBgIsIconic.Call(hwnd)
	return r
}

func hookedBgRectVisible(hdc, lprect uintptr) uintptr {
	if gBgSyncActiveCnt.Load() > 0 && hdc != 0 {
		hwnd, _, _ := procWindowFromDC.Call(hdc)
		if h := hostForFlashWindow(hwnd); h != nil && h.bgSync.Load() {
			return 1
		}
	}
	if origBgRectVisible != 0 {
		r, _, _ := syscall.SyscallN(origBgRectVisible, hdc, lprect)
		return r
	}
	r, _, _ := procBgRectVisible.Call(hdc, lprect)
	return r
}

// InstallFlashBgSyncIATHook patches ONLY the in-process PE64 IAT of Flash64_19_0_0_162.ocx for
// GDI32!RectVisible, USER32!IsWindowVisible, and USER32!IsIconic so background-sync mode keeps
// Flash's timeline stepping at full 25fps while the Win32 host HWND stays genuinely SW_HIDE.
func InstallFlashBgSyncIATHook(ocxModuleHandle uintptr) (int, error) {
	if ocxModuleHandle == 0 {
		return 0, errors.New("nil OCX module handle")
	}
	bgSyncInstallOnce.Do(func() {
		cbBgIsWindowVisible = syscall.NewCallback(hookedBgIsWindowVisible)
		cbBgIsIconic = syscall.NewCallback(hookedBgIsIconic)
		cbBgRectVisible = syscall.NewCallback(hookedBgRectVisible)
	})
	n1, err1 := patchModuleIAT(ocxModuleHandle, "USER32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"IsWindowVisible": {hook: cbBgIsWindowVisible, orig: &origBgIsWindowVisible},
		"IsIconic":        {hook: cbBgIsIconic, orig: &origBgIsIconic},
	})
	if err1 != nil {
		return n1, err1
	}
	n2, err2 := patchModuleIAT(ocxModuleHandle, "GDI32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"RectVisible": {hook: cbBgRectVisible, orig: &origBgRectVisible},
	})
	return n1 + n2, err2
}

// RestoreFlashBgSyncIATHook reverts the USER32/GDI32 background-sync IAT entries patched on ocxModuleHandle.
func RestoreFlashBgSyncIATHook(ocxModuleHandle uintptr) int {
	if ocxModuleHandle == 0 {
		return 0
	}
	n1 := restoreModuleIAT(ocxModuleHandle, "USER32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"IsWindowVisible": {hook: cbBgIsWindowVisible, orig: &origBgIsWindowVisible},
		"IsIconic":        {hook: cbBgIsIconic, orig: &origBgIsIconic},
	})
	n2 := restoreModuleIAT(ocxModuleHandle, "GDI32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"RectVisible": {hook: cbBgRectVisible, orig: &origBgRectVisible},
	})
	return n1 + n2
}

// SetProcessPowerThrottlingDisabled opts the current worker process out of Windows 10/11 EcoQoS
// CPU downclocking and Win11 timer-resolution throttling when disable=true (foreground or active
// background sync), and restores OS-managed automatic power throttling when disable=false.
func SetProcessPowerThrottlingDisabled(disable bool) bool {
	if procSetProcessInformation.Find() != nil {
		return false
	}
	hProc, _, _ := procGetCurrentProcess.Call()
	if hProc == 0 {
		return false
	}
	if !disable {
		st := processPowerThrottlingState{
			Version:     processPowerThrottlingVersion,
			ControlMask: 0,
			StateMask:   0,
		}
		r, _, _ := procSetProcessInformation.Call(
			hProc,
			processPowerThrottlingInfoClass,
			uintptr(unsafe.Pointer(&st)),
			unsafe.Sizeof(st),
		)
		return r != 0
	}

	// Win11 22H2+ supports both EXECUTION_SPEED and IGNORE_TIMER_RESOLUTION; fall back to
	// EXECUTION_SPEED alone on Windows 10 where IGNORE_TIMER_RESOLUTION is unrecognized.
	stFull := processPowerThrottlingState{
		Version:     processPowerThrottlingVersion,
		ControlMask: processPowerThrottlingExecSpeed | processPowerThrottlingIgnoreTimeRes,
		StateMask:   0,
	}
	if r, _, _ := procSetProcessInformation.Call(
		hProc,
		processPowerThrottlingInfoClass,
		uintptr(unsafe.Pointer(&stFull)),
		unsafe.Sizeof(stFull),
	); r != 0 {
		return true
	}

	stCompat := processPowerThrottlingState{
		Version:     processPowerThrottlingVersion,
		ControlMask: processPowerThrottlingExecSpeed,
		StateMask:   0,
	}
	r, _, _ := procSetProcessInformation.Call(
		hProc,
		processPowerThrottlingInfoClass,
		uintptr(unsafe.Pointer(&stCompat)),
		unsafe.Sizeof(stCompat),
	)
	return r != 0
}
