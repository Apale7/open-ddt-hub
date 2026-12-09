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
	memTrimIdleHiddenInterval = 90 * time.Second
	memTrimFullCooldown       = 25 * time.Second
	memTrimLightCooldown      = 20 * time.Second
	memTrimMaxHeapsToCompact  = 64
)

var (
	modKernel32Mem              = syscall.NewLazyDLL("kernel32.dll")
	procGetCurrentProcessMem    = modKernel32Mem.NewProc("GetCurrentProcess")
	procGetProcessHeapsMem      = modKernel32Mem.NewProc("GetProcessHeaps")
	procHeapCompactMem          = modKernel32Mem.NewProc("HeapCompact")
	procSetProcessWorkingSetMem = modKernel32Mem.NewProc("SetProcessWorkingSetSize")
)

// TuneWorkerRuntimeMemory balances Go GC frequency and memory ceiling in multi-account workers:
// GOGC=75 halves STW GC interruptions against Flash IAT callbacks compared to GOGC=35 while the
// 64MiB soft memory limit keeps per-worker Go runtime overhead strictly bounded.
func TuneWorkerRuntimeMemory() {
	debug.SetGCPercent(75)
	debug.SetMemoryLimit(64 << 20)
}

type workerMemoryTrimAction int

const (
	memTrimNone workerMemoryTrimAction = iota
	memTrimLight
	memTrimFull
)

// workerMemoryTrimmer schedules non-intrusive, cooldown-protected memory compaction and gentle
// non-hard working-set trims (SetProcessWorkingSetSize(-1, -1)) on natural lifecycle transitions.
//
// Deliberately avoids QUOTA_LIMITS_HARDWS_MAX_ENABLE hard working-set caps: Flash 19's conservative
// MMgc collector sweeps its entire ~200-240MB heap during 10x/40x fast-forward, so a 176MB hard cap
// triggers thousands of soft page faults/sec (~4x higher background CPU). Event-driven non-hard trims
// keep cold assets (Loading.swf, unloaded hall/shop/dungeon bitmaps) in OS Standby RAM (<=1,080MB
// across 4 accounts) with zero page-fault CPU thrashing.
type workerMemoryTrimmer struct {
	mu              sync.Mutex
	settled         bool
	inBattle        bool
	foreground      bool
	bgCapture       bool
	pendingDue      time.Time
	pendingFull     bool
	pendingAllowFg  bool
	bootFollowupDue time.Time
	lastLightTrimAt time.Time
	lastFullTrimAt  time.Time
	running         atomic.Bool

	execFn func(fullWorkingSet bool)
}

func newWorkerMemoryTrimmer() *workerMemoryTrimmer {
	return &workerMemoryTrimmer{
		execFn: performWorkerMemoryTrim,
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
	// Only run full working-set trim on boot settle when hidden; foreground gets light Go/heap compaction
	// so active UI pages never fault back in right after login.
	t.scheduleLocked(now.Add(memTrimBootDelay), !t.foreground && !t.bgCapture, false)
	t.bootFollowupDue = now.Add(memTrimBootFollowupDelay)
}

func (t *workerMemoryTrimmer) OnReload() {
	t.mu.Lock()
	t.settled = false
	t.pendingDue = time.Time{}
	t.pendingFull = false
	t.pendingAllowFg = false
	t.bootFollowupDue = time.Time{}
	t.mu.Unlock()
}

func (t *workerMemoryTrimmer) OnBattleState(now time.Time, inBattle bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	wasBattle := t.inBattle
	t.inBattle = inBattle
	if wasBattle && !inBattle && t.settled {
		// Leaving a dungeon/battle leaves 100-200MB of cold map/monster bitmaps in Flash;
		// reclaim cleanly even while foreground.
		t.scheduleLocked(now.Add(memTrimPostBattleDelay), true, true)
	}
}

func (t *workerMemoryTrimmer) OnStageCompacted(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.settled || t.foreground || t.bgCapture {
		return
	}
	// Right after parking hidden stage at 1000x600 and disabling WM_PAINT, reclaim the cold
	// full-size backbuffer and sprite bitmaps cleanly.
	t.scheduleLocked(now.Add(memTrimBackgroundDelay), !t.inBattle, false)
}

func (t *workerMemoryTrimmer) OnPresentation(now time.Time, foreground, bgCapture, settled bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	wasHidden := !t.foreground && !t.bgCapture
	nowHidden := !foreground && !bgCapture
	t.foreground = foreground
	t.bgCapture = bgCapture

	if foreground && wasHidden && !t.pendingAllowFg {
		// Keep foreground-allowed trims (post-battle), cancel queued background-only trims.
		t.pendingDue = time.Time{}
		t.pendingFull = false
	}

	if settled && !t.settled {
		t.settled = true
		t.scheduleLocked(now.Add(memTrimBootDelay), nowHidden, false)
		t.bootFollowupDue = now.Add(memTrimBootFollowupDelay)
	}

	if foreground {
		return
	}
	if nowHidden && !wasHidden && t.settled {
		t.scheduleLocked(now.Add(memTrimBackgroundDelay), !t.inBattle, false)
	}
}

func (t *workerMemoryTrimmer) evaluateLocked(now time.Time) workerMemoryTrimAction {
	if !t.settled {
		return memTrimNone
	}
	// Schedule the second post-boot pass once hall/initial SWFs have finished loading.
	// Foreground sessions run light Go/heap compaction only (never evicting active 4K UI pages);
	// hidden sessions reclaim cold startup assets cleanly once.
	hidden := !t.foreground && !t.bgCapture
	if !t.bootFollowupDue.IsZero() && !now.Before(t.bootFollowupDue) {
		t.bootFollowupDue = time.Time{}
		if !t.inBattle {
			t.scheduleLocked(now, hidden, false)
		}
	}
	// Periodic gentle maintenance for idle zero-paint hidden background sessions:
	// ALWAYS use light Go/heap compaction only (zero SetProcessWorkingSetSize(-1,-1) flushes),
	// so MMgc active pages never suffer periodic 90s page-fault stalls.
	lastMaint := t.lastFullTrimAt
	if t.lastLightTrimAt.After(lastMaint) {
		lastMaint = t.lastLightTrimAt
	}
	if hidden && !t.inBattle && t.pendingDue.IsZero() && !lastMaint.IsZero() && now.Sub(lastMaint) >= memTrimIdleHiddenInterval {
		t.scheduleLocked(now, false, false)
	}

	if t.pendingDue.IsZero() || now.Before(t.pendingDue) {
		return memTrimNone
	}
	wantFull := t.pendingFull && !t.inBattle && (!t.foreground || t.pendingAllowFg)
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

func (t *workerMemoryTrimmer) Tick(now time.Time) {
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
	//    list without imposing a hard WS quota ceiling.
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
