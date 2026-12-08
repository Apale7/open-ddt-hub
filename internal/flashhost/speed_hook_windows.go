//go:build windows

package flashhost

import (
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

// In-process Flash 19 timeline & timer speed controller (0.01x .. 256.0x UI range):
//
// Flash64_19_0_0_162.ocx drives its frame loop (MovieClip timelines, Event.ENTER_FRAME,
// flash.utils.Timer, setInterval, and getTimer()) via:
//   1. Monotonic clocks: KERNEL32!QueryPerformanceCounter, WINMM!timeGetTime, KERNEL32!GetTickCount
//   2. High-res scheduler wakeup: KERNEL32!SetWaitableTimerEx (dynamically resolved via GetProcAddress)
//      and fallback KERNEL32!SetWaitableTimer / USER32!SetTimer.
//
// Patching ONLY Flash64_19_0_0_162.ocx's own PE64 IAT keeps Go's HTTP/TCP proxy, TLS certificates,
// WinINet sockets, battle turn countdowns, and ScaleGuard timers 100% on real wall-clock time.
//
// Above 40.0x (25fps * 40 = 1000fps = 1ms hardware tick, matching AS3's native 1000fps ceiling),
// the underlying engine silently clamps to 40.0x so 40.0x..256.0x never starves Win32 mouse/keyboard
// input or burns CPU spins while preserving full 0.01..256.0 UI display & presets.

const (
	MinSpeedMultiplier          = 0.01
	MaxSpeedMultiplier          = 256.0
	MaxEffectiveSpeedMultiplier = 40.0

	DefaultSpeedCenti uint32 = 100 // 1.00x

	// Cap any single waitable-timer sleep chunk to 40ms real wall-clock time while slowed down (<1x)
	// so switching 0.01x -> 1.0x responds naturally within <=1 normal frame (~20ms avg) with zero
	// cross-thread handle tracking or CloseHandle hooks.
	maxSlowdownRealWait100ns int64 = -400_000 // 40ms in negative 100ns relative units

	// Floor scaled relative waits at 1.0ms for 1x..10x so 2x..10x frame scheduling stays 100% exact.
	// Above 10.0x (10.1x..40x+), floor waits at 5.5ms so QPC/timeGetTime/getTimer/Timers advance
	// at exact speed up to 40x while preventing Flash 19's <4ms 1000Hz busy-wait spin loop.
	// Foreground and background workers share the exact same floor, keeping multi-account dungeons in lockstep.
	minFastRealWait100ns      int64 = -10_000 // 1.0ms in negative 100ns relative units (1x..10x)
	minUltraFastRealWait100ns int64 = -55_000 // 5.5ms in negative 100ns relative units (>10x)
	ultraFastFloorRate              = 10.0
)

// NormalizeSpeedMultiplier enforces the exact user-facing precision & range rules:
//   - Range clamped to [0.01, 256.0]
//   - Below 1.0 (0.01 ~ 0.99): 2 decimal places, 0.01 precision
//   - At or above 1.0 (1.0 ~ 256.0): 1 decimal place, 0.1 precision
func NormalizeSpeedMultiplier(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 1.0
	}
	if v < MinSpeedMultiplier {
		return MinSpeedMultiplier
	}
	if v > MaxSpeedMultiplier {
		return MaxSpeedMultiplier
	}
	if v < 1.0 {
		rounded := math.Round(v*100.0) / 100.0
		if rounded >= 1.0 {
			return 1.0
		}
		if rounded < MinSpeedMultiplier {
			return MinSpeedMultiplier
		}
		return rounded
	}
	rounded := math.Round(v*10.0) / 10.0
	if rounded > MaxSpeedMultiplier {
		return MaxSpeedMultiplier
	}
	return rounded
}

// SpeedToCenti encodes a normalized multiplier into integer hundredths (1 = 0.01x, 100 = 1.0x, 25600 = 256.0x)
// for lock-free cross-process shared-memory transport without float rounding drift.
func SpeedToCenti(v float64) uint32 {
	norm := NormalizeSpeedMultiplier(v)
	if norm < 1.0 {
		return uint32(math.Round(norm * 100.0))
	}
	return uint32(math.Round(norm*10.0)) * 10
}

// SpeedFromCenti decodes integer hundredths back to a normalized multiplier (0 defaults to 1.0x).
func SpeedFromCenti(centi uint32) float64 {
	if centi == 0 {
		return 1.0
	}
	return NormalizeSpeedMultiplier(float64(centi) / 100.0)
}

// EffectiveEngineMultiplier maps a UI multiplier [0.01, 256.0] to the physical engine multiplier [0.01, 40.0].
func EffectiveEngineMultiplier(uiMult float64) float64 {
	norm := NormalizeSpeedMultiplier(uiMult)
	if norm > MaxEffectiveSpeedMultiplier {
		return MaxEffectiveSpeedMultiplier
	}
	return norm
}

type speedClockQPC struct {
	mu   sync.Mutex
	init bool
	rate float64
	base int64
	virt float64
}

type speedClockU32 struct {
	mu   sync.Mutex
	init bool
	rate float64
	base uint32
	virt float64
}

type speedClockU64 struct {
	mu   sync.Mutex
	init bool
	rate float64
	base uint64
	virt float64
}

var (
	gSpeedRateMu   sync.Mutex
	gSpeedUIBits   atomic.Uint64
	gSpeedEffBits  atomic.Uint64
	gSpeedAdjusted atomic.Bool

	gClockQPC   = speedClockQPC{rate: 1.0}
	gClockTGT   = speedClockU32{rate: 1.0}
	gClockGTC   = speedClockU32{rate: 1.0}
	gClockGTC64 = speedClockU64{rate: 1.0}

	speedInstallOnce sync.Once

	origSpeedQPC                uintptr
	origSpeedGetTickCount       uintptr
	origSpeedGetTickCount64     uintptr
	origSpeedTimeGetTime        uintptr
	origSpeedSetWaitableTimer   uintptr
	origSpeedSetWaitableTimerEx uintptr
	origSpeedGetProcAddress     uintptr
	origSpeedSetTimer           uintptr

	cbSpeedQPC                uintptr
	cbSpeedGetTickCount       uintptr
	cbSpeedGetTickCount64     uintptr
	cbSpeedTimeGetTime        uintptr
	cbSpeedSetWaitableTimer   uintptr
	cbSpeedSetWaitableTimerEx uintptr
	cbSpeedGetProcAddress     uintptr
	cbSpeedSetTimer           uintptr

	procSpeedQPC              = modKernel32.NewProc("QueryPerformanceCounter")
	procSpeedGetTickCount     = modKernel32.NewProc("GetTickCount")
	procSpeedGetTickCount64   = modKernel32.NewProc("GetTickCount64")
	procSpeedTimeGetTime      = modWinMM.NewProc("timeGetTime")
	procSpeedSetWaitableTimer = modKernel32.NewProc("SetWaitableTimer")
	procSpeedGetProcAddress   = modKernel32.NewProc("GetProcAddress")
	procSpeedSetTimer         = modUser32.NewProc("SetTimer")
)

func init() {
	gSpeedUIBits.Store(math.Float64bits(1.0))
	gSpeedEffBits.Store(math.Float64bits(1.0))
}

func currentEffRateAtomic() float64 {
	r := math.Float64frombits(gSpeedEffBits.Load())
	if r <= 0 || math.IsNaN(r) || math.IsInf(r, 0) {
		return 1.0
	}
	return r
}

func rawQPC() (int64, uintptr) {
	var raw int64
	if origSpeedQPC != 0 {
		r, _, _ := syscall.SyscallN(origSpeedQPC, uintptr(unsafe.Pointer(&raw)))
		return raw, r
	}
	r, _, _ := procSpeedQPC.Call(uintptr(unsafe.Pointer(&raw)))
	return raw, r
}

func rawTimeGetTime() uint32 {
	if origSpeedTimeGetTime != 0 {
		r, _, _ := syscall.SyscallN(origSpeedTimeGetTime)
		return uint32(r)
	}
	r, _, _ := procSpeedTimeGetTime.Call()
	return uint32(r)
}

func rawGetTickCount() uint32 {
	if origSpeedGetTickCount != 0 {
		r, _, _ := syscall.SyscallN(origSpeedGetTickCount)
		return uint32(r)
	}
	r, _, _ := procSpeedGetTickCount.Call()
	return uint32(r)
}

func rawGetTickCount64() uint64 {
	if origSpeedGetTickCount64 != 0 {
		r, _, _ := syscall.SyscallN(origSpeedGetTickCount64)
		return uint64(r)
	}
	r, _, _ := procSpeedGetTickCount64.Call()
	return uint64(r)
}

// SetSpeedMultiplier updates the process-wide Flash speed multiplier seamlessly without timeline jumps.
func SetSpeedMultiplier(uiMult float64) {
	norm := NormalizeSpeedMultiplier(uiMult)
	eff := EffectiveEngineMultiplier(norm)

	gSpeedRateMu.Lock()
	defer gSpeedRateMu.Unlock()

	if eff != 1.0 {
		gSpeedAdjusted.Store(true)
	}

	gClockQPC.mu.Lock()
	if gClockQPC.init {
		if raw, ok := rawQPC(); ok != 0 && raw > gClockQPC.base {
			gClockQPC.virt += float64(raw-gClockQPC.base) * gClockQPC.rate
			gClockQPC.base = raw
		}
	}
	gClockQPC.rate = eff
	gClockQPC.mu.Unlock()

	gClockTGT.mu.Lock()
	if gClockTGT.init {
		raw := rawTimeGetTime()
		if d := raw - gClockTGT.base; int32(d) > 0 {
			gClockTGT.virt += float64(d) * gClockTGT.rate
			gClockTGT.base = raw
		}
	}
	gClockTGT.rate = eff
	gClockTGT.mu.Unlock()

	gClockGTC.mu.Lock()
	if gClockGTC.init {
		raw := rawGetTickCount()
		if d := raw - gClockGTC.base; int32(d) > 0 {
			gClockGTC.virt += float64(d) * gClockGTC.rate
			gClockGTC.base = raw
		}
	}
	gClockGTC.rate = eff
	gClockGTC.mu.Unlock()

	gClockGTC64.mu.Lock()
	if gClockGTC64.init {
		raw := rawGetTickCount64()
		if raw > gClockGTC64.base {
			gClockGTC64.virt += float64(raw-gClockGTC64.base) * gClockGTC64.rate
			gClockGTC64.base = raw
		}
	}
	gClockGTC64.rate = eff
	gClockGTC64.mu.Unlock()

	gSpeedUIBits.Store(math.Float64bits(norm))
	gSpeedEffBits.Store(math.Float64bits(eff))
}

// CurrentSpeedMultiplier returns the active UI multiplier and effective engine multiplier for this process.
func CurrentSpeedMultiplier() (uiMult, effMult float64) {
	uiMult = math.Float64frombits(gSpeedUIBits.Load())
	effMult = currentEffRateAtomic()
	if uiMult <= 0 || math.IsNaN(uiMult) || math.IsInf(uiMult, 0) {
		uiMult = 1.0
	}
	return
}

// SetSpeedMultiplier on Host sets the process-local Flash OCX speed multiplier.
func (h *Host) SetSpeedMultiplier(uiMult float64) {
	SetSpeedMultiplier(uiMult)
	if h != nil && EffectiveEngineMultiplier(uiMult) <= paintThrottleRateThreshold && gPaintHasPending.Load() {
		h.scheduleScaleCheckAsync()
	}
}

func hookedSpeedQPC(lpCount uintptr) uintptr {
	raw, ok := rawQPC()
	if ok == 0 || lpCount == 0 {
		return ok
	}
	if !gSpeedAdjusted.Load() {
		*(*int64)(nativePtr(lpCount)) = raw
		return ok
	}
	gClockQPC.mu.Lock()
	if !gClockQPC.init {
		gClockQPC.base = raw
		gClockQPC.virt = float64(raw)
		gClockQPC.init = true
	} else if raw > gClockQPC.base {
		gClockQPC.virt += float64(raw-gClockQPC.base) * gClockQPC.rate
		gClockQPC.base = raw
	}
	out := int64(gClockQPC.virt)
	gClockQPC.mu.Unlock()
	*(*int64)(nativePtr(lpCount)) = out
	return ok
}

func hookedSpeedTimeGetTime() uintptr {
	raw := rawTimeGetTime()
	if !gSpeedAdjusted.Load() {
		return uintptr(raw)
	}
	gClockTGT.mu.Lock()
	if !gClockTGT.init {
		gClockTGT.base = raw
		gClockTGT.virt = float64(raw)
		gClockTGT.init = true
	} else if d := raw - gClockTGT.base; int32(d) > 0 {
		gClockTGT.virt += float64(d) * gClockTGT.rate
		gClockTGT.base = raw
	}
	out := uint32(int64(gClockTGT.virt))
	gClockTGT.mu.Unlock()
	return uintptr(out)
}

func hookedSpeedGetTickCount() uintptr {
	raw := rawGetTickCount()
	if !gSpeedAdjusted.Load() {
		return uintptr(raw)
	}
	gClockGTC.mu.Lock()
	if !gClockGTC.init {
		gClockGTC.base = raw
		gClockGTC.virt = float64(raw)
		gClockGTC.init = true
	} else if d := raw - gClockGTC.base; int32(d) > 0 {
		gClockGTC.virt += float64(d) * gClockGTC.rate
		gClockGTC.base = raw
	}
	out := uint32(int64(gClockGTC.virt))
	gClockGTC.mu.Unlock()
	return uintptr(out)
}

func hookedSpeedGetTickCount64() uintptr {
	raw := rawGetTickCount64()
	if !gSpeedAdjusted.Load() {
		return uintptr(raw)
	}
	gClockGTC64.mu.Lock()
	if !gClockGTC64.init {
		gClockGTC64.base = raw
		gClockGTC64.virt = float64(raw)
		gClockGTC64.init = true
	} else if raw > gClockGTC64.base {
		gClockGTC64.virt += float64(raw-gClockGTC64.base) * gClockGTC64.rate
		gClockGTC64.base = raw
	}
	out := uint64(gClockGTC64.virt)
	gClockGTC64.mu.Unlock()
	return uintptr(out)
}

func scaleWaitableTimerArgs(lpDueTime uintptr, lPeriod int32, tolerable uint32) (scaledDue int64, useDue bool, scaledPer int32, scaledTol uint32) {
	scaledPer = lPeriod
	scaledTol = tolerable
	if lpDueTime != 0 {
		scaledDue = *(*int64)(nativePtr(lpDueTime))
		useDue = true
	}

	rate := currentEffRateAtomic()
	if rate == 1.0 || rate <= 0 {
		if IsBackgroundSyncActive() {
			scaledTol = 0
		}
		return
	}

	if useDue && scaledDue < 0 {
		// Negative lpDueTime is relative 100-nanosecond intervals.
		floorWait := minFastRealWait100ns
		if rate > ultraFastFloorRate {
			floorWait = minUltraFastRealWait100ns
		}
		f := float64(scaledDue) / rate
		if rate > 1.0 && f > float64(floorWait) {
			if scaledDue < floorWait {
				scaledDue = floorWait
			} else if f > -1.0 {
				scaledDue = -1
			} else {
				scaledDue = int64(f)
			}
		} else if f > -1.0 {
			scaledDue = -1
		} else if rate < 1.0 && f < float64(maxSlowdownRealWait100ns) {
			// Wake every <=40ms during heavy slowdown; Flash checks virtual QPC and re-arms cleanly.
			scaledDue = maxSlowdownRealWait100ns
		} else {
			scaledDue = int64(f)
		}
	}
	if scaledPer > 0 {
		sp := int32(math.Round(float64(scaledPer) / rate))
		if sp < 1 {
			sp = 1
		}
		scaledPer = sp
	}
	if rate > 1.0 {
		// Disable Windows timer coalescing so sub-16ms frame ticks fire accurately without 15ms batching.
		scaledTol = 0
	}
	return
}

func hookedSpeedSetWaitableTimer(hTimer, lpDueTime, lPeriod, pfnCompletion, lpArg, fResume uintptr) uintptr {
	sd, useDue, sp, _ := scaleWaitableTimerArgs(lpDueTime, int32(lPeriod), 0)
	duePtr := lpDueTime
	if useDue {
		duePtr = uintptr(unsafe.Pointer(&sd))
	}
	if origSpeedSetWaitableTimer != 0 {
		r, _, _ := syscall.SyscallN(origSpeedSetWaitableTimer, hTimer, duePtr, uintptr(uint32(sp)), pfnCompletion, lpArg, fResume)
		return r
	}
	r, _, _ := procSpeedSetWaitableTimer.Call(hTimer, duePtr, uintptr(uint32(sp)), pfnCompletion, lpArg, fResume)
	return r
}

func hookedSpeedSetWaitableTimerEx(hTimer, lpDueTime, lPeriod, pfnCompletion, lpArg, wakeContext, tolerableDelay uintptr) uintptr {
	sd, useDue, sp, st := scaleWaitableTimerArgs(lpDueTime, int32(lPeriod), uint32(tolerableDelay))
	duePtr := lpDueTime
	if useDue {
		duePtr = uintptr(unsafe.Pointer(&sd))
	}
	if origSpeedSetWaitableTimerEx != 0 {
		r, _, _ := syscall.SyscallN(origSpeedSetWaitableTimerEx, hTimer, duePtr, uintptr(uint32(sp)), pfnCompletion, lpArg, wakeContext, uintptr(st))
		return r
	}
	return hookedSpeedSetWaitableTimer(hTimer, lpDueTime, lPeriod, pfnCompletion, lpArg, 0)
}

func hookedSpeedGetProcAddress(hModule, lpProcName uintptr) uintptr {
	var origAddr uintptr
	if origSpeedGetProcAddress != 0 {
		origAddr, _, _ = syscall.SyscallN(origSpeedGetProcAddress, hModule, lpProcName)
	} else {
		origAddr, _, _ = procSpeedGetProcAddress.Call(hModule, lpProcName)
	}
	// Guard against ordinal imports (HIWORD(lpProcName) == 0).
	if origAddr == 0 || lpProcName <= 0xFFFF {
		return origAddr
	}
	name := readCStringAt(lpProcName, 64)
	switch name {
	case "SetWaitableTimerEx":
		if origSpeedSetWaitableTimerEx == 0 && origAddr != cbSpeedSetWaitableTimerEx {
			origSpeedSetWaitableTimerEx = origAddr
		}
		return cbSpeedSetWaitableTimerEx
	case "GetTickCount64":
		if origSpeedGetTickCount64 == 0 && origAddr != cbSpeedGetTickCount64 {
			origSpeedGetTickCount64 = origAddr
		}
		return cbSpeedGetTickCount64
	}
	return origAddr
}

func hookedSpeedSetTimer(hwnd, nIDEvent, uElapse, lpTimerFunc uintptr) uintptr {
	rate := currentEffRateAtomic()

	elapse := uint32(uElapse)
	if rate != 1.0 && rate > 0 && elapse > 0 {
		// Only scale timers created by Flash itself (never our own host window's ScaleGuard timers,
		// though Go calls user32 directly anyway).
		scaled := math.Round(float64(elapse) / rate)
		if scaled < 10 {
			// Win32 USER_TIMER_MINIMUM is 0x0A (10ms)
			scaled = 10
		} else if scaled > 0x7FFFFFFF {
			scaled = 0x7FFFFFFF
		}
		elapse = uint32(scaled)
	}
	if origSpeedSetTimer != 0 {
		r, _, _ := syscall.SyscallN(origSpeedSetTimer, hwnd, nIDEvent, uintptr(elapse), lpTimerFunc)
		return r
	}
	r, _, _ := procSpeedSetTimer.Call(hwnd, nIDEvent, uintptr(elapse), lpTimerFunc)
	return r
}

// InstallFlashSpeedIATHook patches ONLY the in-process PE64 IAT of Flash64_19_0_0_162.ocx
// so timeline frame rate and ActionScript timers scale smoothly across [0.01x, 256.0x].
func InstallFlashSpeedIATHook(ocxModuleHandle uintptr) (int, error) {
	if ocxModuleHandle == 0 {
		return 0, errors.New("nil OCX module handle")
	}

	speedInstallOnce.Do(func() {
		cbSpeedQPC = syscall.NewCallback(hookedSpeedQPC)
		cbSpeedGetTickCount = syscall.NewCallback(hookedSpeedGetTickCount)
		cbSpeedGetTickCount64 = syscall.NewCallback(hookedSpeedGetTickCount64)
		cbSpeedTimeGetTime = syscall.NewCallback(hookedSpeedTimeGetTime)
		cbSpeedSetWaitableTimer = syscall.NewCallback(hookedSpeedSetWaitableTimer)
		cbSpeedSetWaitableTimerEx = syscall.NewCallback(hookedSpeedSetWaitableTimerEx)
		cbSpeedGetProcAddress = syscall.NewCallback(hookedSpeedGetProcAddress)
		cbSpeedSetTimer = syscall.NewCallback(hookedSpeedSetTimer)
	})

	total := 0
	nK, errK := patchModuleIAT(ocxModuleHandle, "KERNEL32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"QueryPerformanceCounter": {hook: cbSpeedQPC, orig: &origSpeedQPC},
		"GetTickCount":            {hook: cbSpeedGetTickCount, orig: &origSpeedGetTickCount},
		"GetTickCount64":          {hook: cbSpeedGetTickCount64, orig: &origSpeedGetTickCount64},
		"SetWaitableTimer":        {hook: cbSpeedSetWaitableTimer, orig: &origSpeedSetWaitableTimer},
		"SetWaitableTimerEx":      {hook: cbSpeedSetWaitableTimerEx, orig: &origSpeedSetWaitableTimerEx},
		"GetProcAddress":          {hook: cbSpeedGetProcAddress, orig: &origSpeedGetProcAddress},
	})
	total += nK
	if errK != nil {
		return total, errK
	}

	nM, errM := patchModuleIAT(ocxModuleHandle, "WINMM.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"timeGetTime": {hook: cbSpeedTimeGetTime, orig: &origSpeedTimeGetTime},
	})
	total += nM
	if errM != nil {
		return total, errM
	}

	nU, errU := patchModuleIAT(ocxModuleHandle, "USER32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"SetTimer": {hook: cbSpeedSetTimer, orig: &origSpeedSetTimer},
	})
	total += nU
	if errU != nil {
		return total, errU
	}
	return total, nil
}

// RestoreFlashSpeedIATHook reverts the KERNEL32/WINMM/USER32 speed IAT entries patched on ocxModuleHandle.
func RestoreFlashSpeedIATHook(ocxModuleHandle uintptr) int {
	if ocxModuleHandle == 0 {
		return 0
	}
	total := 0
	total += restoreModuleIAT(ocxModuleHandle, "KERNEL32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"QueryPerformanceCounter": {hook: cbSpeedQPC, orig: &origSpeedQPC},
		"GetTickCount":            {hook: cbSpeedGetTickCount, orig: &origSpeedGetTickCount},
		"GetTickCount64":          {hook: cbSpeedGetTickCount64, orig: &origSpeedGetTickCount64},
		"SetWaitableTimer":        {hook: cbSpeedSetWaitableTimer, orig: &origSpeedSetWaitableTimer},
		"SetWaitableTimerEx":      {hook: cbSpeedSetWaitableTimerEx, orig: &origSpeedSetWaitableTimerEx},
		"GetProcAddress":          {hook: cbSpeedGetProcAddress, orig: &origSpeedGetProcAddress},
	})
	total += restoreModuleIAT(ocxModuleHandle, "WINMM.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"timeGetTime": {hook: cbSpeedTimeGetTime, orig: &origSpeedTimeGetTime},
	})
	total += restoreModuleIAT(ocxModuleHandle, "USER32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"SetTimer": {hook: cbSpeedSetTimer, orig: &origSpeedSetTimer},
	})
	return total
}
