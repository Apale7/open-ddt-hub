//go:build windows

package worker

import (
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	memTrimBootDelay          = 6 * time.Second
	memTrimBootFollowupDelay  = 35 * time.Second
	memTrimPostBattleDelay    = 4 * time.Second
	memTrimBackgroundDelay    = 3 * time.Second
	memTrimBootCapDelay       = 12 * time.Second
	memTrimHideCapDelay       = 3 * time.Second
	memTrimIdleHiddenInterval = 75 * time.Second
	memTrimFullCooldown       = 25 * time.Second
	memTrimLightCooldown      = 20 * time.Second
	memTrimMaxHeapsToCompact  = 64

	quotaLimitsHardWSMinDisable = 0x00000002
	quotaLimitsHardWSMaxEnable  = 0x00000004
	quotaLimitsHardWSMaxDisable = 0x00000008

	// Adaptive Win32 working-set cap for settled zero-paint hidden background workers:
	// Keeps cold Flash assets (unpainted hall/shop/bag/dungeon bitmaps) in OS Standby RAM
	// rather than bloating Active Private Working Set during MMgc sweeps, while staying well
	// above the ~60-110MB hot AVM2 working set. Automatically steps up or releases if page
	// fault rate ever rises, and releases synchronously (<20us) on switching back to foreground.
	bgWSMinBytes            = uintptr(16 * 1024 * 1024)
	bgWSReleaseMaxBytes     = uintptr(512 * 1024 * 1024)
	bgWSNormalMaxBytes      = uintptr(176 * 1024 * 1024)
	bgWSBattleMaxBytes      = uintptr(208 * 1024 * 1024)
	bgWSAdaptiveStepBytes   = uintptr(32 * 1024 * 1024)
	bgWSAdaptiveMaxBytes    = uintptr(272 * 1024 * 1024)
	bgWSFaultCheckInterval  = 2 * time.Second
	bgWSFaultSpikeThreshold = 4000.0 // faults/sec (>~16MB/s continuous re-faulting)
)

type processMemoryCountersBasic struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

var (
	modKernel32Mem                = syscall.NewLazyDLL("kernel32.dll")
	modPsapiMem                   = syscall.NewLazyDLL("psapi.dll")
	procGetCurrentProcessMem      = modKernel32Mem.NewProc("GetCurrentProcess")
	procGetProcessHeapsMem        = modKernel32Mem.NewProc("GetProcessHeaps")
	procHeapCompactMem            = modKernel32Mem.NewProc("HeapCompact")
	procSetProcessWorkingSetMem   = modKernel32Mem.NewProc("SetProcessWorkingSetSize")
	procSetProcessWorkingSetExMem = modKernel32Mem.NewProc("SetProcessWorkingSetSizeEx")
	procGetProcessMemoryInfoMem   = modPsapiMem.NewProc("GetProcessMemoryInfo")
)

// TuneWorkerRuntimeMemory lowers Go's per-worker GC headroom so multi-account workers
// keep their Go runtime footprint compact without extra CPU churn.
func TuneWorkerRuntimeMemory() {
	debug.SetGCPercent(35)
}

type workerMemoryTrimAction int

const (
	memTrimNone workerMemoryTrimAction = iota
	memTrimLight
	memTrimFull
)

// workerMemoryTrimmer schedules non-intrusive, cooldown-protected memory compaction, working-set
// trimming, and self-healing hidden-background working-set bounding on natural lifecycle transitions.
// Foreground workers are NEVER hard-capped and active battles NEVER run full working-set flushes.
type workerMemoryTrimmer struct {
	mu                  sync.Mutex
	settled             bool
	settledAt           time.Time
	inBattle            bool
	foreground          bool
	bgCapture           bool
	hiddenSince         time.Time
	pendingDue          time.Time
	pendingFull         bool
	pendingAllowFg      bool
	bootFollowupDue     time.Time
	lastLightTrimAt     time.Time
	lastFullTrimAt      time.Time
	activeCapBytes      uintptr
	adaptiveExtraBytes  uintptr
	capDisabledByThrash bool
	faultBaselineReady  bool
	lastFaultCount      uint32
	lastFaultAt         time.Time
	running             atomic.Bool

	execFn       func(fullWorkingSet bool)
	setCapFn     func(maxBytes uintptr) bool
	releaseCapFn func() bool
	readFaultsFn func() (uint32, bool)
}

func newWorkerMemoryTrimmer() *workerMemoryTrimmer {
	return &workerMemoryTrimmer{
		execFn:       performWorkerMemoryTrim,
		setCapFn:     applyBgWorkingSetCap,
		releaseCapFn: releaseBgWorkingSetCap,
		readFaultsFn: readProcessPageFaultCount,
	}
}

func (t *workerMemoryTrimmer) scheduleLocked(due time.Time, full, allowForeground bool) {
	if t.pendingDue.IsZero() || due.Before(t.pendingDue) {
		t.pendingDue = due
	}
	if full {
		t.pendingFull = true
	}
	if allowForeground {
		t.pendingAllowFg = true
	}
}

func (t *workerMemoryTrimmer) OnSettled(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.settled {
		return
	}
	t.settled = true
	t.settledAt = now
	if !t.foreground && !t.bgCapture && t.hiddenSince.IsZero() {
		t.hiddenSince = now
	}
	t.scheduleLocked(now.Add(memTrimBootDelay), true, true)
	t.bootFollowupDue = now.Add(memTrimBootFollowupDelay)
}

func (t *workerMemoryTrimmer) OnReload() {
	t.mu.Lock()
	needRelease := t.activeCapBytes != 0
	t.settled = false
	t.settledAt = time.Time{}
	t.hiddenSince = time.Time{}
	t.pendingDue = time.Time{}
	t.pendingFull = false
	t.pendingAllowFg = false
	t.bootFollowupDue = time.Time{}
	t.activeCapBytes = 0
	t.adaptiveExtraBytes = 0
	t.capDisabledByThrash = false
	t.faultBaselineReady = false
	releaseFn := t.releaseCapFn
	t.mu.Unlock()

	if needRelease && releaseFn != nil {
		releaseFn()
	}
}

func (t *workerMemoryTrimmer) OnBattleState(now time.Time, inBattle bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	wasBattle := t.inBattle
	t.inBattle = inBattle
	if wasBattle && !inBattle && t.settled {
		// Leaving a dungeon/battle leaves 100-200MB of cold map/monster bitmaps in Flash.
		// Reset battle-time adaptive extra headroom and reclaim immediately even on foreground.
		t.adaptiveExtraBytes = 0
		t.capDisabledByThrash = false
		t.scheduleLocked(now.Add(memTrimPostBattleDelay), true, true)
	}
}

func (t *workerMemoryTrimmer) OnStageCompacted(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.settled || t.foreground || t.bgCapture {
		return
	}
	if t.hiddenSince.IsZero() {
		t.hiddenSince = now
	}
	// Right after shrinking hidden stage to 80x48 and disabling WM_PAINT, reclaim the cold
	// full-size backbuffer and sprite bitmaps cleanly.
	t.scheduleLocked(now.Add(memTrimBackgroundDelay), !t.inBattle, false)
}

func (t *workerMemoryTrimmer) OnPresentation(now time.Time, foreground, bgCapture, settled bool) {
	t.mu.Lock()
	wasHidden := !t.foreground && !t.bgCapture
	nowHidden := !foreground && !bgCapture
	t.foreground = foreground
	t.bgCapture = bgCapture
	if settled && !t.settled {
		t.settled = true
		t.settledAt = now
		t.scheduleLocked(now.Add(memTrimBootDelay), true, true)
		t.bootFollowupDue = now.Add(memTrimBootFollowupDelay)
	}

	var releaseFn func() bool
	if !nowHidden {
		t.hiddenSince = time.Time{}
		if t.activeCapBytes != 0 {
			t.activeCapBytes = 0
			t.faultBaselineReady = false
			releaseFn = t.releaseCapFn
		}
	} else if !wasHidden || t.hiddenSince.IsZero() {
		t.hiddenSince = now
	}

	if foreground {
		// Keep foreground-allowed trims (boot settle / post-battle), cancel queued background-only trims.
		if wasHidden && !t.pendingAllowFg {
			t.pendingDue = time.Time{}
			t.pendingFull = false
		}
		t.mu.Unlock()
		if releaseFn != nil {
			releaseFn()
		}
		return
	}
	if nowHidden && !wasHidden && t.settled {
		t.scheduleLocked(now.Add(memTrimBackgroundDelay), !t.inBattle, false)
	}
	t.mu.Unlock()

	if releaseFn != nil {
		releaseFn()
	}
}

func (t *workerMemoryTrimmer) desiredBgCapLocked(now time.Time) uintptr {
	if !t.settled || t.foreground || t.bgCapture || t.capDisabledByThrash {
		return 0
	}
	if t.settledAt.IsZero() || now.Sub(t.settledAt) < memTrimBootCapDelay {
		return 0
	}
	if t.hiddenSince.IsZero() || now.Sub(t.hiddenSince) < memTrimHideCapDelay {
		return 0
	}
	base := bgWSNormalMaxBytes
	if t.inBattle {
		base = bgWSBattleMaxBytes
	}
	target := base + t.adaptiveExtraBytes
	if target > bgWSAdaptiveMaxBytes {
		t.capDisabledByThrash = true
		return 0
	}
	return target
}

func (t *workerMemoryTrimmer) evaluateLocked(now time.Time) workerMemoryTrimAction {
	if !t.settled {
		return memTrimNone
	}
	// Schedule the second post-boot pass once hall/initial SWFs have finished loading.
	if !t.bootFollowupDue.IsZero() && !now.Before(t.bootFollowupDue) {
		t.bootFollowupDue = time.Time{}
		if !t.inBattle {
			t.scheduleLocked(now, true, true)
		}
	}
	// Periodic gentle maintenance for idle zero-paint hidden background sessions:
	// when hard WS cap is active, use light Go/heap compaction only (avoid redundant full flush).
	hidden := !t.foreground && !t.bgCapture
	if hidden && !t.inBattle && t.pendingDue.IsZero() && !t.lastFullTrimAt.IsZero() && now.Sub(t.lastFullTrimAt) >= memTrimIdleHiddenInterval {
		t.scheduleLocked(now, t.activeCapBytes == 0, false)
	}

	if t.pendingDue.IsZero() || now.Before(t.pendingDue) {
		return memTrimNone
	}
	wantFull := t.pendingFull && !t.inBattle && (!t.foreground || t.pendingAllowFg || t.lastFullTrimAt.IsZero())
	t.pendingDue = time.Time{}
	t.pendingFull = false
	t.pendingAllowFg = false

	if wantFull {
		if t.lastFullTrimAt.IsZero() || now.Sub(t.lastFullTrimAt) >= memTrimFullCooldown {
			t.lastFullTrimAt = now
			t.lastLightTrimAt = now
			return memTrimFull
		}
	}
	if t.lastLightTrimAt.IsZero() || now.Sub(t.lastLightTrimAt) >= memTrimLightCooldown {
		t.lastLightTrimAt = now
		return memTrimLight
	}
	return memTrimNone
}

func (t *workerMemoryTrimmer) syncBgWorkingSetCap(now time.Time) {
	t.mu.Lock()
	// 1. Self-healing thrash guard: monitor page fault velocity while capped.
	if t.activeCapBytes > 0 && t.readFaultsFn != nil && (t.lastFaultAt.IsZero() || now.Sub(t.lastFaultAt) >= bgWSFaultCheckInterval) {
		readFn := t.readFaultsFn
		wasReady := t.faultBaselineReady
		prevCount := t.lastFaultCount
		prevAt := t.lastFaultAt
		t.mu.Unlock()

		curCount, ok := readFn()

		t.mu.Lock()
		if ok && t.activeCapBytes > 0 {
			if !wasReady {
				t.faultBaselineReady = true
				t.lastFaultCount = curCount
				t.lastFaultAt = now
			} else if dt := now.Sub(prevAt).Seconds(); dt > 0 {
				var delta uint32
				if curCount >= prevCount {
					delta = curCount - prevCount
				}
				t.lastFaultCount = curCount
				t.lastFaultAt = now
				if float64(delta)/dt > bgWSFaultSpikeThreshold {
					t.adaptiveExtraBytes += bgWSAdaptiveStepBytes
				}
			}
		}
	}

	wantCap := t.desiredBgCapLocked(now)
	curCap := t.activeCapBytes
	if wantCap == curCap {
		t.mu.Unlock()
		return
	}
	setFn := t.setCapFn
	relFn := t.releaseCapFn
	t.mu.Unlock()

	if wantCap == 0 {
		if relFn != nil {
			relFn()
		}
		t.mu.Lock()
		t.activeCapBytes = 0
		t.faultBaselineReady = false
		t.mu.Unlock()
		return
	}

	if setFn != nil && setFn(wantCap) {
		t.mu.Lock()
		// Re-check that worker did not switch to foreground concurrently.
		if t.foreground || t.bgCapture || !t.settled {
			t.activeCapBytes = 0
			t.faultBaselineReady = false
			t.mu.Unlock()
			if relFn != nil {
				relFn()
			}
			return
		}
		t.activeCapBytes = wantCap
		t.faultBaselineReady = false
		t.lastFaultAt = now
		t.mu.Unlock()
	}
}

func (t *workerMemoryTrimmer) Tick(now time.Time) {
	t.syncBgWorkingSetCap(now)

	t.mu.Lock()
	action := t.evaluateLocked(now)
	fn := t.execFn
	t.mu.Unlock()

	if action == memTrimNone || fn == nil {
		return
	}
	if !t.running.CompareAndSwap(false, true) {
		return
	}
	go func(full bool) {
		defer t.running.Store(false)
		fn(full)
	}(action == memTrimFull)
}

func performWorkerMemoryTrim(fullWorkingSet bool) {
	// 1. Return unused Go runtime heap pages to Windows.
	debug.FreeOSMemory()

	// 2. Compact all native process heaps (merges free blocks & decommits empty segments).
	compactProcessHeaps()

	// 3. Gently release cold physical working-set pages (Loading.swf, finished dungeon assets,
	//    unused DLL/font pages, and untouched hidden-session bitmaps) back to Windows' Standby
	//    list so multi-account RAM stays lean with sub-millisecond soft page-fault recovery.
	if fullWorkingSet {
		trimProcessWorkingSet()
	}
}

func compactProcessHeaps() {
	if procGetProcessHeapsMem.Find() != nil || procHeapCompactMem.Find() != nil {
		return
	}
	var heaps [memTrimMaxHeapsToCompact]uintptr
	n, _, _ := procGetProcessHeapsMem.Call(uintptr(len(heaps)), uintptr(unsafe.Pointer(&heaps[0])))
	count := int(n)
	if count > len(heaps) {
		count = len(heaps)
	}
	for i := 0; i < count; i++ {
		if heaps[i] != 0 {
			procHeapCompactMem.Call(heaps[i], 0)
		}
	}
}

func trimProcessWorkingSet() {
	if procSetProcessWorkingSetMem.Find() != nil {
		return
	}
	hProc, _, _ := procGetCurrentProcessMem.Call()
	if hProc == 0 {
		return
	}
	allOnes := ^uintptr(0) // (SIZE_T)-1 tells Windows to trim unused working-set pages cleanly
	procSetProcessWorkingSetMem.Call(hProc, allOnes, allOnes)
}

func applyBgWorkingSetCap(maxBytes uintptr) bool {
	if maxBytes <= bgWSMinBytes || procSetProcessWorkingSetExMem.Find() != nil {
		return false
	}
	hProc, _, _ := procGetCurrentProcessMem.Call()
	if hProc == 0 {
		return false
	}
	r, _, _ := procSetProcessWorkingSetExMem.Call(
		hProc,
		bgWSMinBytes,
		maxBytes,
		quotaLimitsHardWSMinDisable|quotaLimitsHardWSMaxEnable,
	)
	return r != 0
}

func releaseBgWorkingSetCap() bool {
	if procSetProcessWorkingSetExMem.Find() != nil {
		return false
	}
	hProc, _, _ := procGetCurrentProcessMem.Call()
	if hProc == 0 {
		return false
	}
	r, _, _ := procSetProcessWorkingSetExMem.Call(
		hProc,
		bgWSMinBytes,
		bgWSReleaseMaxBytes,
		quotaLimitsHardWSMinDisable|quotaLimitsHardWSMaxDisable,
	)
	return r != 0
}

func readProcessPageFaultCount() (uint32, bool) {
	if procGetProcessMemoryInfoMem.Find() != nil {
		return 0, false
	}
	hProc, _, _ := procGetCurrentProcessMem.Call()
	if hProc == 0 {
		return 0, false
	}
	var pmc processMemoryCountersBasic
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	r, _, _ := procGetProcessMemoryInfoMem.Call(hProc, uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
	if r == 0 {
		return 0, false
	}
	return pmc.PageFaultCount, true
}
