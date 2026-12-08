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
// Architecture (Native SetWaitableTimerEx Scheduler + Lock-Free 100ns Hardware-QPC Clocks):
//   1. Clocks: KERNEL32!QueryPerformanceCounter, WINMM!timeGetTime, KERNEL32!GetTickCount/64.
//      - At 1.0x before any speed change: 100% pure native Win32 pass-through (exact 100ns hardware
//        resolution, zero drift, zero Go coarse-clock quantization).
//      - Once speed has ever changed: single lock-free atomic.Pointer[speedClockSnapshot] driven by
//        hardware QueryPerformanceCounter (100ns resolution, 0 mutexes on hot read paths, exact 1:1
//        coherence across QPC / timeGetTime / GetTickCount / GetTickCount64 with zero timeline jumps).
//   2. Native Scheduler: Preserves Flash 19's real CreateWaitableTimerW/A + SetWaitableTimerEx /
//      SetWaitableTimer + SetTimer paths so audio, MMgc incremental GC, loaders, and 25fps stage
//      pacing stay 100% stock at 1.0x.
//   3. High-Speed Responsiveness: Relative waits above 1.0x floor cleanly at 1.0ms (preventing sub-ms
//      busy-wait spin storms while preserving full 1000fps ceiling), combined with input-priority
//      yielding when keyboard/mouse messages are pending; slowdown (<1.0x) chunks at 40ms for
//      instant 0.01x -> 1.0x hot-switch wakeup.

const (
	MinSpeedMultiplier          = 0.01
	MaxSpeedMultiplier          = 256.0
	MaxEffectiveSpeedMultiplier = 40.0

	DefaultSpeedCenti uint32 = 100 // 1.00x

	// Cap any single waitable-timer sleep chunk to 40ms real wall-clock time while slowed down (<1x)
	// so switching 0.01x -> 1.0x wakes naturally within <=1 normal frame (~20ms avg).
	maxSlowdownRealWait100ns int64 = -400_000 // 40.0ms in negative 100ns relative units

	// Minimum real wall-clock wait floor for speedups (>1x): 1.0ms (-10,000) prevents sub-ms catch-up
	// busy-wait storms while delivering exact 1x..40x scaling up to Flash's native 1000fps ceiling.
	minFastRealWait100ns int64 = -10_000 // 1.0ms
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

type speedClockSnapshot struct {
	baseQPC   int64
	virtQPC   float64
	virtTGT   float64
	virtGTC   float64
	virtGTC64 float64
	rate      float64
}

var (
	gSpeedRateMu    sync.Mutex
	gSpeedUIBits    atomic.Uint64
	gSpeedEffBits   atomic.Uint64
	gSpeedAdjusted  atomic.Bool
	gUIInputPending atomic.Bool
	gClockSnap      atomic.Pointer[speedClockSnapshot]

	gQPCFreq  int64
	gMsPerQPC float64

	gHostUITIDs [16]atomic.Uint32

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

	procSpeedQPF              = modKernel32.NewProc("QueryPerformanceFrequency")
	procSpeedQPC              = modKernel32.NewProc("QueryPerformanceCounter")
	procSpeedGetTickCount     = modKernel32.NewProc("GetTickCount")
	procSpeedGetTickCount64   = modKernel32.NewProc("GetTickCount64")
	procSpeedTimeGetTime      = modWinMM.NewProc("timeGetTime")
	procSpeedSetWaitableTimer = modKernel32.NewProc("SetWaitableTimer")
	procSpeedSwitchToThread   = modKernel32.NewProc("SwitchToThread")
	procSpeedGetProcAddress   = modKernel32.NewProc("GetProcAddress")
	procSpeedSetTimer         = modUser32.NewProc("SetTimer")
)

func init() {
	gSpeedUIBits.Store(math.Float64bits(1.0))
	gSpeedEffBits.Store(math.Float64bits(1.0))
	var freq int64
	if r, _, _ := procSpeedQPF.Call(uintptr(unsafe.Pointer(&freq))); r != 0 && freq > 0 {
		gQPCFreq = freq
	} else {
		gQPCFreq = 10_000_000
	}
	gMsPerQPC = 1000.0 / float64(gQPCFreq)
}

func registerHostUIThread(tid uint32) {
	if tid == 0 {
		return
	}
	for i := range gHostUITIDs {
		if gHostUITIDs[i].CompareAndSwap(0, tid) {
			return
		}
	}
}

func unregisterHostUIThread(tid uint32) {
	if tid == 0 {
		return
	}
	for i := range gHostUITIDs {
		if gHostUITIDs[i].CompareAndSwap(tid, 0) {
			return
		}
	}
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
	if procSpeedGetTickCount64.Find() == nil {
		r, _, _ := procSpeedGetTickCount64.Call()
		return uint64(r)
	}
	return uint64(rawGetTickCount())
}

// SetSpeedMultiplier updates the process-wide Flash speed multiplier seamlessly without timeline jumps.
func SetSpeedMultiplier(uiMult float64) {
	norm := NormalizeSpeedMultiplier(uiMult)
	eff := EffectiveEngineMultiplier(norm)

	gSpeedRateMu.Lock()
	defer gSpeedRateMu.Unlock()

	if eff != 1.0 || gSpeedAdjusted.Load() {
		raw, ok := rawQPC()
		prev := gClockSnap.Load()
		if prev == nil {
			tgt := rawTimeGetTime()
			gtc := rawGetTickCount()
			gtc64 := rawGetTickCount64()
			if ok == 0 {
				raw = 0
			}
			gClockSnap.Store(&speedClockSnapshot{
				baseQPC:   raw,
				virtQPC:   float64(raw),
				virtTGT:   float64(tgt),
				virtGTC:   float64(gtc),
				virtGTC64: float64(gtc64),
				rate:      eff,
			})
		} else {
			if ok == 0 || raw < prev.baseQPC {
				raw = prev.baseQPC
			}
			dq := float64(raw - prev.baseQPC)
			dms := dq * gMsPerQPC
			gClockSnap.Store(&speedClockSnapshot{
				baseQPC:   raw,
				virtQPC:   prev.virtQPC + dq*prev.rate,
				virtTGT:   prev.virtTGT + dms*prev.rate,
				virtGTC:   prev.virtGTC + dms*prev.rate,
				virtGTC64: prev.virtGTC64 + dms*prev.rate,
				rate:      eff,
			})
		}
		gSpeedAdjusted.Store(true)
	}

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
	if gPerfTelemetryEnabled.Load() {
		gPerfQPC.Add(1)
	}
	raw, ok := rawQPC()
	if ok == 0 || lpCount == 0 {
		return ok
	}
	if !gSpeedAdjusted.Load() {
		*(*int64)(nativePtr(lpCount)) = raw
		return ok
	}
	snap := gClockSnap.Load()
	if snap == nil {
		*(*int64)(nativePtr(lpCount)) = raw
		return ok
	}
	dq := float64(raw - snap.baseQPC)
	if dq < 0 {
		dq = 0
	}
	*(*int64)(nativePtr(lpCount)) = int64(snap.virtQPC + dq*snap.rate)
	return ok
}

func hookedSpeedTimeGetTime() uintptr {
	if gPerfTelemetryEnabled.Load() {
		gPerfTimeCalls.Add(1)
	}
	if !gSpeedAdjusted.Load() {
		return uintptr(rawTimeGetTime())
	}
	snap := gClockSnap.Load()
	if snap == nil {
		return uintptr(rawTimeGetTime())
	}
	raw, ok := rawQPC()
	if ok == 0 {
		return uintptr(uint32(int64(snap.virtTGT)))
	}
	dq := float64(raw - snap.baseQPC)
	if dq < 0 {
		dq = 0
	}
	return uintptr(uint32(int64(snap.virtTGT + dq*gMsPerQPC*snap.rate)))
}

func hookedSpeedGetTickCount() uintptr {
	if gPerfTelemetryEnabled.Load() {
		gPerfTimeCalls.Add(1)
	}
	if !gSpeedAdjusted.Load() {
		return uintptr(rawGetTickCount())
	}
	snap := gClockSnap.Load()
	if snap == nil {
		return uintptr(rawGetTickCount())
	}
	raw, ok := rawQPC()
	if ok == 0 {
		return uintptr(uint32(int64(snap.virtGTC)))
	}
	dq := float64(raw - snap.baseQPC)
	if dq < 0 {
		dq = 0
	}
	return uintptr(uint32(int64(snap.virtGTC + dq*gMsPerQPC*snap.rate)))
}

func hookedSpeedGetTickCount64() uintptr {
	if gPerfTelemetryEnabled.Load() {
		gPerfTimeCalls.Add(1)
	}
	if !gSpeedAdjusted.Load() {
		return uintptr(rawGetTickCount64())
	}
	snap := gClockSnap.Load()
	if snap == nil {
		return uintptr(rawGetTickCount64())
	}
	raw, ok := rawQPC()
	if ok == 0 {
		return uintptr(uint64(int64(snap.virtGTC64)))
	}
	dq := float64(raw - snap.baseQPC)
	if dq < 0 {
		dq = 0
	}
	return uintptr(uint64(int64(snap.virtGTC64 + dq*gMsPerQPC*snap.rate)))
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
		f := float64(scaledDue) / rate
		if rate > 1.0 {
			if f > float64(minFastRealWait100ns) {
				scaledDue = minFastRealWait100ns
			} else {
				scaledDue = int64(f)
			}
		} else {
			// Slowdown (<1x): cap each real sleep chunk at 40ms so 0.01x -> 1.0x wakes promptly.
			if f < float64(maxSlowdownRealWait100ns) {
				scaledDue = maxSlowdownRealWait100ns
			} else if f > -1.0 {
				scaledDue = -1
			} else {
				scaledDue = int64(f)
			}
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
		// Disable Windows timer coalescing so sub-16ms frame ticks fire cleanly without 15ms batching.
		scaledTol = 0
		if gUIInputPending.Load() && rate > paintThrottleRateThreshold {
			procSpeedSwitchToThread.Call()
		}
	}
	return
}

func hookedSpeedSetWaitableTimer(hTimer, lpDueTime, lPeriod, pfnCompletion, lpArg, fResume uintptr) uintptr {
	if gPerfTelemetryEnabled.Load() {
		gPerfSwtCalls.Add(1)
	}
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

func hookedSpeedSetWaitableTimerEx(hTimer, lpDueTime, lPeriod, pfnCompletion, lpArg, wakeCtx, tolerable uintptr) uintptr {
	if gPerfTelemetryEnabled.Load() {
		gPerfSwtCalls.Add(1)
	}
	sd, useDue, sp, st := scaleWaitableTimerArgs(lpDueTime, int32(lPeriod), uint32(tolerable))
	duePtr := lpDueTime
	if useDue {
		duePtr = uintptr(unsafe.Pointer(&sd))
	}
	if origSpeedSetWaitableTimerEx != 0 {
		r, _, _ := syscall.SyscallN(origSpeedSetWaitableTimerEx, hTimer, duePtr, uintptr(uint32(sp)), pfnCompletion, lpArg, wakeCtx, uintptr(st))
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
