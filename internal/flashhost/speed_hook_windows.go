//go:build windows

package flashhost

import (
	"errors"
	"math"
	"runtime"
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
	baseQPC    int64
	virtQPC    float64
	virtQPCInt int64 // exact integer QPC at snapshot start for zero-float 1.0x fast path
	virtTGT    float64
	virtGTC    float64
	virtGTC64  float64
	rate       float64
}

type winTimerKey struct {
	hwnd uintptr
	id   uintptr
}

type winTimerEntry struct {
	origElapse    uint32
	appliedElapse uint32
	lpTimerFunc   uintptr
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
	origSpeedKillTimer          uintptr

	cbSpeedQPC                uintptr
	cbSpeedGetTickCount       uintptr
	cbSpeedGetTickCount64     uintptr
	cbSpeedTimeGetTime        uintptr
	cbSpeedSetWaitableTimer   uintptr
	cbSpeedSetWaitableTimerEx uintptr
	cbSpeedGetProcAddress     uintptr
	cbSpeedSetTimer           uintptr
	cbSpeedKillTimer          uintptr

	gWinTimerMu      sync.Mutex
	gScaledWinTimers = make(map[winTimerKey]winTimerEntry)

	procSpeedQPF              = modKernel32.NewProc("QueryPerformanceFrequency")
	procSpeedQPC              = modKernel32.NewProc("QueryPerformanceCounter")
	procSpeedGetTickCount     = modKernel32.NewProc("GetTickCount")
	procSpeedGetTickCount64   = modKernel32.NewProc("GetTickCount64")
	procSpeedTimeGetTime      = modWinMM.NewProc("timeGetTime")
	procSpeedSetWaitableTimer = modKernel32.NewProc("SetWaitableTimer")
	procSpeedSwitchToThread   = modKernel32.NewProc("SwitchToThread")
	procSpeedGetProcAddress   = modKernel32.NewProc("GetProcAddress")
	procSpeedSetTimer         = modUser32.NewProc("SetTimer")
	procSpeedKillTimer        = modUser32.NewProc("KillTimer")
	procSpeedIsWindow         = modUser32.NewProc("IsWindow")

	// Cached native function addresses so hot IAT callbacks invoke syscall.SyscallN directly
	// with zero LazyProc.Call variadic-slice heap escapes (eliminating up to 47k allocs/s on QPC).
	addrSpeedQPC              uintptr
	addrSpeedGetTickCount     uintptr
	addrSpeedGetTickCount64   uintptr
	addrSpeedTimeGetTime      uintptr
	addrSpeedSetWaitableTimer uintptr
	addrSpeedSwitchToThread   uintptr
	addrSpeedGetProcAddress   uintptr
	addrSpeedSetTimer         uintptr
	addrSpeedKillTimer        uintptr
	addrSpeedIsWindow         uintptr
)

func init() {
	gSpeedUIBits.Store(math.Float64bits(1.0))
	gSpeedEffBits.Store(math.Float64bits(1.0))
	if procSpeedQPC.Find() == nil {
		addrSpeedQPC = procSpeedQPC.Addr()
	}
	if procSpeedGetTickCount.Find() == nil {
		addrSpeedGetTickCount = procSpeedGetTickCount.Addr()
	}
	if procSpeedGetTickCount64.Find() == nil {
		addrSpeedGetTickCount64 = procSpeedGetTickCount64.Addr()
	}
	if procSpeedTimeGetTime.Find() == nil {
		addrSpeedTimeGetTime = procSpeedTimeGetTime.Addr()
	}
	if procSpeedSetWaitableTimer.Find() == nil {
		addrSpeedSetWaitableTimer = procSpeedSetWaitableTimer.Addr()
	}
	if procSpeedSwitchToThread.Find() == nil {
		addrSpeedSwitchToThread = procSpeedSwitchToThread.Addr()
	}
	if procSpeedGetProcAddress.Find() == nil {
		addrSpeedGetProcAddress = procSpeedGetProcAddress.Addr()
	}
	if procSpeedSetTimer.Find() == nil {
		addrSpeedSetTimer = procSpeedSetTimer.Addr()
	}
	if procSpeedKillTimer.Find() == nil {
		addrSpeedKillTimer = procSpeedKillTimer.Addr()
	}
	if procSpeedIsWindow.Find() == nil {
		addrSpeedIsWindow = procSpeedIsWindow.Addr()
	}
	var freq int64
	if procSpeedQPF.Find() == nil {
		if r, _, _ := syscall.SyscallN(procSpeedQPF.Addr(), uintptr(unsafe.Pointer(&freq))); r != 0 && freq > 0 {
			gQPCFreq = freq
		}
	}
	if gQPCFreq <= 0 {
		gQPCFreq = 10_000_000
	}
	gMsPerQPC = 1000.0 / float64(gQPCFreq)
	syncHotpathClockAddrs()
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
	fn := origSpeedQPC
	if fn == 0 {
		fn = addrSpeedQPC
	}
	if fn == 0 {
		return 0, 0
	}
	r, _, _ := syscall.SyscallN(fn, uintptr(unsafe.Pointer(&raw)))
	runtime.KeepAlive(&raw)
	return raw, r
}

func rawTimeGetTime() uint32 {
	fn := origSpeedTimeGetTime
	if fn == 0 {
		fn = addrSpeedTimeGetTime
	}
	if fn == 0 {
		return 0
	}
	r, _, _ := syscall.SyscallN(fn)
	return uint32(r)
}

func rawGetTickCount() uint32 {
	fn := origSpeedGetTickCount
	if fn == 0 {
		fn = addrSpeedGetTickCount
	}
	if fn == 0 {
		return 0
	}
	r, _, _ := syscall.SyscallN(fn)
	return uint32(r)
}

func rawGetTickCount64() uint64 {
	fn := origSpeedGetTickCount64
	if fn == 0 {
		fn = addrSpeedGetTickCount64
	}
	if fn != 0 {
		r, _, _ := syscall.SyscallN(fn)
		return uint64(r)
	}
	return uint64(rawGetTickCount())
}

// SetSpeedMultiplier updates the process-wide Flash speed multiplier seamlessly without timeline jumps.
func SetSpeedMultiplier(uiMult float64) {
	norm := NormalizeSpeedMultiplier(uiMult)
	eff := EffectiveEngineMultiplier(norm)

	gSpeedRateMu.Lock()
	prevEff := currentEffRateAtomic()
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
				baseQPC:    raw,
				virtQPC:    float64(raw),
				virtQPCInt: raw,
				virtTGT:    float64(tgt),
				virtGTC:    float64(gtc),
				virtGTC64:  float64(gtc64),
				rate:       eff,
			})
			publishHotpathClockSnapshot(true, gClockSnap.Load())
		} else {
			if ok == 0 || raw < prev.baseQPC {
				raw = prev.baseQPC
			}
			dqInt := raw - prev.baseQPC
			dq := float64(dqInt)
			dms := dq * gMsPerQPC
			var nextVirtQPC float64
			var nextVirtQPCInt int64
			if prev.rate == 1.0 {
				nextVirtQPCInt = prev.virtQPCInt + dqInt
				nextVirtQPC = float64(nextVirtQPCInt)
			} else {
				nextVirtQPC = prev.virtQPC + dq*prev.rate
				nextVirtQPCInt = int64(math.Ceil(nextVirtQPC))
			}
			gClockSnap.Store(&speedClockSnapshot{
				baseQPC:    raw,
				virtQPC:    nextVirtQPC,
				virtQPCInt: nextVirtQPCInt,
				virtTGT:    prev.virtTGT + dms*prev.rate,
				virtGTC:    prev.virtGTC + dms*prev.rate,
				virtGTC64:  prev.virtGTC64 + dms*prev.rate,
				rate:       eff,
			})
			publishHotpathClockSnapshot(true, gClockSnap.Load())
		}
		gSpeedAdjusted.Store(true)
	}

	gSpeedUIBits.Store(math.Float64bits(norm))
	gSpeedEffBits.Store(math.Float64bits(eff))
	gSpeedRateMu.Unlock()

	if eff != prevEff {
		reconcileTrackedWinTimers(eff, isNativeWindow, applyNativeWinTimer)
	}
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
	if h != nil && paintThrottleIntervalForRate(EffectiveEngineMultiplier(uiMult)) == 0 && gPaintHasPending.Load() {
		h.scheduleScaleCheckAsync()
	}
}

func hookedSpeedQPC(lpCount uintptr) uintptr {
	if gPerfTelemetryEnabled.Load() {
		gPerfQPC.Add(1)
	}
	if lpCount == 0 {
		return 0
	}
	fn := origSpeedQPC
	if fn == 0 {
		fn = addrSpeedQPC
	}
	if fn == 0 {
		return 0
	}
	// CRITICAL: Always query hardware QPC into a private per-call local `raw` instead of passing
	// Flash's `lpCount` directly to QueryPerformanceCounter!
	// When the virtual clock is offset from hardware QPC (after 16x load_boost or any speedup),
	// writing unscaled hardware QPC into `*lpCount` and then reading it back to overwrite with
	// virtual QPC creates a catastrophic multi-thread race on shared QPC fields inside Flash OCX:
	//   1) Reader threads observe a massive backward time jump (-(virtQPC - rawQPC), e.g. -40s..-70s).
	//   2) Concurrent QPC callers read another thread's already-transformed `virtQPC` back as `raw`
	//      and apply the offset a SECOND time (+40s..+200s into the future), causing Flash's frame
	//      scheduler to stall ENTER_FRAME / InvalidateRect / C->S packets for tens of seconds or forever!
	var raw int64
	ok, _, _ := syscall.SyscallN(fn, uintptr(unsafe.Pointer(&raw)))
	runtime.KeepAlive(&raw)
	if ok == 0 {
		return 0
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
	if snap.rate == 1.0 {
		dqInt := raw - snap.baseQPC
		if dqInt < 0 {
			dqInt = 0
		}
		*(*int64)(nativePtr(lpCount)) = snap.virtQPCInt + dqInt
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

	// Never scale periodic waitable timers (lPeriod > 0). In Flash64_19_0_0_162.ocx,
	// all periodic SetWaitableTimer calls belong to AudioThread/AudioInterface (2/30/50ms),
	// whereas the timeline/frame scheduler exclusively uses one-shot SetWaitableTimerEx (lPeriod == 0).
	// Scaling lPeriod > 0 leaves periodic kernel timers permanently stuck at 1~3ms (333~1000 Hz)
	// even after SetSpeedMultiplier restores 1.0x.
	if lPeriod > 0 {
		return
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
	if rate > 1.0 {
		// Disable Windows timer coalescing so sub-16ms frame ticks fire cleanly without 15ms batching.
		scaledTol = 0
		if gUIInputPending.Load() && rate > paintThrottleRateThreshold && addrSpeedSwitchToThread != 0 {
			syscall.SyscallN(addrSpeedSwitchToThread)
		}
	}
	return
}

func hookedSpeedSetWaitableTimer(hTimer, lpDueTime, lPeriod, pfnCompletion, lpArg, fResume uintptr) uintptr {
	if h := gSingleActiveHost.Load(); h != nil {
		h.hiddenWait.forgetIfReused(hTimer)
	}
	perfOn := gPerfTelemetryEnabled.Load()
	if perfOn {
		gPerfSwtCalls.Add(1)
		if int32(lPeriod) > 0 {
			gPerfSwtPeriodic.Add(1)
		} else {
			gPerfSwtOneShot.Add(1)
		}
	}
	var origDue int64
	if lpDueTime != 0 {
		origDue = *(*int64)(nativePtr(lpDueTime))
	}
	sd, useDue, sp, _ := scaleWaitableTimerArgs(lpDueTime, int32(lPeriod), 0)
	fn := origSpeedSetWaitableTimer
	if fn == 0 {
		fn = addrSpeedSetWaitableTimer
	}
	if fn == 0 {
		return 0
	}
	if perfOn && useDue {
		recordSwtDuePerf(sd)
	}
	var r uintptr
	if useDue && (lpDueTime == 0 || sd != origDue) {
		sdVal := sd
		r, _, _ = syscall.SyscallN(fn, hTimer, uintptr(unsafe.Pointer(&sdVal)), uintptr(uint32(sp)), pfnCompletion, lpArg, fResume)
		runtime.KeepAlive(&sdVal)
	} else {
		r, _, _ = syscall.SyscallN(fn, hTimer, lpDueTime, uintptr(uint32(sp)), pfnCompletion, lpArg, fResume)
	}
	if perfOn && r == 0 {
		gPerfSwtFail.Add(1)
	}
	return r
}

func hookedSpeedSetWaitableTimerEx(hTimer, lpDueTime, lPeriod, pfnCompletion, lpArg, wakeCtx, tolerable uintptr) uintptr {
	perfOn := gPerfTelemetryEnabled.Load()
	if perfOn {
		gPerfSwtCalls.Add(1)
		if int32(lPeriod) > 0 {
			gPerfSwtPeriodic.Add(1)
		} else {
			gPerfSwtOneShot.Add(1)
		}
	}
	var origDue int64
	if lpDueTime != 0 {
		origDue = *(*int64)(nativePtr(lpDueTime))
	}
	sd, useDue, sp, st := scaleWaitableTimerArgs(lpDueTime, int32(lPeriod), uint32(tolerable))
	if origSpeedSetWaitableTimerEx != 0 {
		var idle *hiddenFrameWait
		if h := gSingleActiveHost.Load(); h != nil {
			if hTimer != 0 && isHiddenFrameWait(origDue, int32(lPeriod), pfnCompletion, lpArg, wakeCtx, uint32(tolerable)) {
				idle = h.beginHiddenWait(hTimer)
			}
			if idle == nil {
				h.hiddenWait.forgetIfReused(hTimer)
			}
		}
		if perfOn && useDue {
			recordSwtDuePerf(sd)
		}
		var r uintptr
		if useDue && (lpDueTime == 0 || sd != origDue) {
			sdVal := sd
			r, _, _ = syscall.SyscallN(origSpeedSetWaitableTimerEx, hTimer, uintptr(unsafe.Pointer(&sdVal)), uintptr(uint32(sp)), pfnCompletion, lpArg, wakeCtx, uintptr(st))
			runtime.KeepAlive(&sdVal)
		} else {
			r, _, _ = syscall.SyscallN(origSpeedSetWaitableTimerEx, hTimer, lpDueTime, uintptr(uint32(sp)), pfnCompletion, lpArg, wakeCtx, uintptr(st))
		}
		if idle != nil {
			idle.finishRegistration(r != 0, sd)
		}
		if perfOn && r == 0 {
			gPerfSwtFail.Add(1)
		}
		return r
	}
	return hookedSpeedSetWaitableTimer(hTimer, lpDueTime, lPeriod, pfnCompletion, lpArg, 0)
}

func hookedSpeedGetProcAddress(hModule, lpProcName uintptr) uintptr {
	var origAddr uintptr
	fn := origSpeedGetProcAddress
	if fn == 0 {
		fn = addrSpeedGetProcAddress
	}
	if fn != 0 {
		origAddr, _, _ = syscall.SyscallN(fn, hModule, lpProcName)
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
			syncHotpathSpeedOrigPtrs()
		}
		return cbSpeedGetTickCount64
	}
	return origAddr
}

func calcScaledWinTimerElapse(origElapse uint32, rate float64) uint32 {
	if rate == 1.0 || rate <= 0 || origElapse == 0 {
		return origElapse
	}
	scaled := math.Round(float64(origElapse) / rate)
	if scaled < 10 {
		// Win32 USER_TIMER_MINIMUM is 0x0A (10ms)
		scaled = 10
	} else if scaled > 0x7FFFFFFF {
		scaled = 0x7FFFFFFF
	}
	return uint32(scaled)
}

func isNativeWindow(hwnd uintptr) bool {
	if hwnd == 0 || addrSpeedIsWindow == 0 {
		return false
	}
	r, _, _ := syscall.SyscallN(addrSpeedIsWindow, hwnd)
	return r != 0
}

func applyNativeWinTimer(hwnd, id uintptr, elapse uint32, lpTimerFunc uintptr) bool {
	fn := origSpeedSetTimer
	if fn == 0 {
		fn = addrSpeedSetTimer
	}
	if fn == 0 {
		return false
	}
	r, _, _ := syscall.SyscallN(fn, hwnd, id, uintptr(elapse), lpTimerFunc)
	return r != 0
}

func reconcileTrackedWinTimers(rate float64, isWindowFn func(uintptr) bool, applyFn func(hwnd, id uintptr, elapse uint32, lpTimerFunc uintptr) bool) {
	gWinTimerMu.Lock()
	defer gWinTimerMu.Unlock()
	if len(gScaledWinTimers) == 0 {
		return
	}
	for k, ent := range gScaledWinTimers {
		if !isWindowFn(k.hwnd) {
			delete(gScaledWinTimers, k)
			continue
		}
		targetElapse := calcScaledWinTimerElapse(ent.origElapse, rate)
		if targetElapse == ent.appliedElapse {
			continue
		}
		if applyFn(k.hwnd, k.id, targetElapse, ent.lpTimerFunc) {
			ent.appliedElapse = targetElapse
			gScaledWinTimers[k] = ent
		}
	}
}

func activeWinTimerSummary() (count int, minElapseMs uint32) {
	gWinTimerMu.Lock()
	defer gWinTimerMu.Unlock()
	for _, ent := range gScaledWinTimers {
		count++
		if ent.appliedElapse > 0 && (minElapseMs == 0 || ent.appliedElapse < minElapseMs) {
			minElapseMs = ent.appliedElapse
		}
	}
	return count, minElapseMs
}

func hookedSpeedSetTimer(hwnd, nIDEvent, uElapse, lpTimerFunc uintptr) uintptr {
	if gPerfTelemetryEnabled.Load() {
		gPerfSetTimerCalls.Add(1)
	}
	origElapse := uint32(uElapse)
	fn := origSpeedSetTimer
	if fn == 0 {
		fn = addrSpeedSetTimer
	}
	if fn == 0 {
		return 0
	}
	// Do not scale NULL-HWND timers: they bind to the calling thread's message queue and
	// cannot be safely restored cross-thread when SetSpeedMultiplier returns to 1.0x.
	if hwnd == 0 || origElapse == 0 {
		r, _, _ := syscall.SyscallN(fn, hwnd, nIDEvent, uElapse, lpTimerFunc)
		return r
	}

	gWinTimerMu.Lock()
	rate := currentEffRateAtomic()
	elapse := calcScaledWinTimerElapse(origElapse, rate)
	r, _, _ := syscall.SyscallN(fn, hwnd, nIDEvent, uintptr(elapse), lpTimerFunc)
	if r != 0 {
		if len(gScaledWinTimers) >= 128 {
			for k := range gScaledWinTimers {
				if !isNativeWindow(k.hwnd) {
					delete(gScaledWinTimers, k)
				}
			}
		}
		gScaledWinTimers[winTimerKey{hwnd: hwnd, id: nIDEvent}] = winTimerEntry{
			origElapse:    origElapse,
			appliedElapse: elapse,
			lpTimerFunc:   lpTimerFunc,
		}
	}
	gWinTimerMu.Unlock()
	return r
}

func hookedSpeedKillTimer(hwnd, uIDEvent uintptr) uintptr {
	fn := origSpeedKillTimer
	if fn == 0 {
		fn = addrSpeedKillTimer
	}
	if hwnd != 0 {
		gWinTimerMu.Lock()
		delete(gScaledWinTimers, winTimerKey{hwnd: hwnd, id: uIDEvent})
		var r uintptr
		if fn != 0 {
			r, _, _ = syscall.SyscallN(fn, hwnd, uIDEvent)
		}
		gWinTimerMu.Unlock()
		return r
	}
	if fn == 0 {
		return 0
	}
	r, _, _ := syscall.SyscallN(fn, hwnd, uIDEvent)
	return r
}

// InstallFlashSpeedIATHook patches ONLY the in-process PE64 IAT of Flash64_19_0_0_162.ocx
// so timeline frame rate and ActionScript timers scale smoothly across [0.01x, 256.0x].
func InstallFlashSpeedIATHook(ocxModuleHandle uintptr) (int, error) {
	if ocxModuleHandle == 0 {
		return 0, errors.New("nil OCX module handle")
	}

	speedInstallOnce.Do(func() {
		goQPC := syscall.NewCallback(hookedSpeedQPC)
		goGTC := syscall.NewCallback(hookedSpeedGetTickCount)
		goGTC64 := syscall.NewCallback(hookedSpeedGetTickCount64)
		goTGT := syscall.NewCallback(hookedSpeedTimeGetTime)
		cbSpeedQPC, cbSpeedTimeGetTime, cbSpeedGetTickCount, cbSpeedGetTickCount64 = speedClockCallbacks(goQPC, goTGT, goGTC, goGTC64)
		cbSpeedSetWaitableTimer = syscall.NewCallback(hookedSpeedSetWaitableTimer)
		cbSpeedSetWaitableTimerEx = syscall.NewCallback(hookedSpeedSetWaitableTimerEx)
		cbSpeedGetProcAddress = syscall.NewCallback(hookedSpeedGetProcAddress)
		cbSpeedSetTimer = syscall.NewCallback(hookedSpeedSetTimer)
		cbSpeedKillTimer = syscall.NewCallback(hookedSpeedKillTimer)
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
		"SetTimer":  {hook: cbSpeedSetTimer, orig: &origSpeedSetTimer},
		"KillTimer": {hook: cbSpeedKillTimer, orig: &origSpeedKillTimer},
	})
	total += nU
	if errU != nil {
		return total, errU
	}
	syncHotpathSpeedOrigPtrs()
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
		"SetTimer":  {hook: cbSpeedSetTimer, orig: &origSpeedSetTimer},
		"KillTimer": {hook: cbSpeedKillTimer, orig: &origSpeedKillTimer},
	})
	return total
}
