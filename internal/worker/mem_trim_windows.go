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
	memTrimPostRoomDelay      = 6 * time.Second
	memTrimBackgroundDelay    = 3 * time.Second
	memTrimIdleHiddenInterval = 90 * time.Second
	memTrimFullCooldown       = 60 * time.Second
	memTrimLightCooldown      = 20 * time.Second
	memTrimMaxHeapsToCompact  = 64

	// Only flush a hidden idle worker's OS working set when free host RAM drops below 2 GiB.
	// On 16GB+ hosts with ample free RAM, SetProcessWorkingSetSize(-1,-1) does not reduce committed
	// PrivateUsage while causing 10,000+/s soft page-fault storms and 50-240ms Flash UI stalls.
	memTrimWSAvailThresholdMB uint64 = 2048
)

type memoryStatusExMem struct {
	DwLength                uint32
	DwMemoryLoad            uint32
	UllTotalPhys            uint64
	UllAvailPhys            uint64
	UllTotalPageFile        uint64
	UllAvailPageFile        uint64
	UllTotalVirtual         uint64
	UllAvailVirtual         uint64
	UllAvailExtendedVirtual uint64
}

var (
	modKernel32Mem              = syscall.NewLazyDLL("kernel32.dll")
	procGetCurrentProcessMem    = modKernel32Mem.NewProc("GetCurrentProcess")
	procGetProcessHeapsMem      = modKernel32Mem.NewProc("GetProcessHeaps")
	procHeapCompactMem          = modKernel32Mem.NewProc("HeapCompact")
	procSetProcessWorkingSetMem = modKernel32Mem.NewProc("SetProcessWorkingSetSize")
	procGlobalMemoryStatusExMem = modKernel32Mem.NewProc("GlobalMemoryStatusEx")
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
	memTrimGoOnly // Go runtime FreeOSMemory only (zero Win32 heap lock contention & zero page faults)
	memTrimLight  // Go FreeOSMemory + native HeapCompact (hidden non-battle workers)
	memTrimFull   // Light + SetProcessWorkingSetSize(-1,-1) (ONLY hidden, outside room/battle, under low host RAM)
)

// workerMemoryTrimmer schedules non-intrusive, cooldown-protected memory maintenance on natural
// lifecycle transitions while strictly protecting foreground sessions and active/in-room dungeon
// runs from working-set page-fault storms and native heap-lock stalls.
type workerMemoryTrimmer struct {
	mu              sync.Mutex
	settled         bool
	inRoom          bool
	inBattle        bool
	foreground      bool
	bgCapture       bool
	pendingDue      time.Time
	pendingFull     bool
	bootFollowupDue time.Time
	lastLightTrimAt time.Time
	lastFullTrimAt  time.Time
	running         atomic.Bool

	availPhysMBFn func() uint64
	execActionFn  func(action workerMemoryTrimAction)
}

func newWorkerMemoryTrimmer() *workerMemoryTrimmer {
	return &workerMemoryTrimmer{
		availPhysMBFn: hostAvailablePhysMB,
		execActionFn:  performWorkerMemoryTrimAction,
	}
}

func (t *workerMemoryTrimmer) scheduleLocked(due time.Time, full bool) {
	if t.pendingDue.IsZero() || due.Before(t.pendingDue) {
		t.pendingDue = due
	}
	if full {
		t.pendingFull = true
	}
}

func (t *workerMemoryTrimmer) OnSettled(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.settled {
		return
	}
	t.settled = true
	// Only consider full working-set trim on boot settle when hidden & outside room/battle;
	// foreground gets non-blocking Go-only release so active UI pages never fault back in.
	t.scheduleLocked(now.Add(memTrimBootDelay), !t.foreground && !t.bgCapture && !t.inRoom && !t.inBattle)
	t.bootFollowupDue = now.Add(memTrimBootFollowupDelay)
}

func (t *workerMemoryTrimmer) OnReload() {
	t.mu.Lock()
	t.settled = false
	t.pendingDue = time.Time{}
	t.pendingFull = false
	t.bootFollowupDue = time.Time{}
	t.mu.Unlock()
}

// OnRoomBattleState updates live room & battle membership so multi-stage dungeon transitions
// (inRoom=true, inBattle: true -> false between stages) never flush hot working-set pages.
func (t *workerMemoryTrimmer) OnRoomBattleState(now time.Time, inRoom, inBattle bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	wasRoom := t.inRoom
	wasBattle := t.inBattle
	t.inRoom = inRoom
	t.inBattle = inBattle
	if !t.settled {
		return
	}
	hidden := !t.foreground && !t.bgCapture
	if wasRoom && !inRoom && !inBattle {
		// Genuinely exited dungeon/room back to main hall: reclaim cold dungeon assets on hidden workers
		// (only evicting working set when host free RAM is actually low).
		t.scheduleLocked(now.Add(memTrimPostRoomDelay), hidden)
		return
	}
	if wasBattle && !inBattle {
		if inRoom {
			// Still inside a room (between multi-stage dungeon rounds or rematching): NEVER flush working set.
			if hidden {
				t.scheduleLocked(now.Add(memTrimPostBattleDelay), false)
			}
			return
		}
		t.scheduleLocked(now.Add(memTrimPostBattleDelay), hidden)
	}
}

// OnBattleState updates battle membership while preserving the current room state.
func (t *workerMemoryTrimmer) OnBattleState(now time.Time, inBattle bool) {
	t.mu.Lock()
	inRoom := t.inRoom
	t.mu.Unlock()
	t.OnRoomBattleState(now, inRoom, inBattle)
}

func (t *workerMemoryTrimmer) OnStageCompacted(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.settled || t.foreground || t.bgCapture {
		return
	}
	// Right after parking hidden stage at 1000x600 and disabling WM_PAINT, reclaim cold full-size
	// backbuffers cleanly (never evicting WS while in room/battle or when host RAM is abundant).
	t.scheduleLocked(now.Add(memTrimBackgroundDelay), !t.inRoom && !t.inBattle)
}

func (t *workerMemoryTrimmer) OnPresentation(now time.Time, foreground, bgCapture, settled bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	wasHidden := !t.foreground && !t.bgCapture
	nowHidden := !foreground && !bgCapture
	t.foreground = foreground
	t.bgCapture = bgCapture

	if foreground && wasHidden {
		// Cancel queued background-only trims immediately when promoted to foreground.
		t.pendingDue = time.Time{}
		t.pendingFull = false
	}

	if settled && !t.settled {
		t.settled = true
		t.scheduleLocked(now.Add(memTrimBootDelay), nowHidden && !t.inRoom && !t.inBattle)
		t.bootFollowupDue = now.Add(memTrimBootFollowupDelay)
	}

	if foreground {
		return
	}
	if nowHidden && !wasHidden && t.settled {
		t.scheduleLocked(now.Add(memTrimBackgroundDelay), !t.inRoom && !t.inBattle)
	}
}

func (t *workerMemoryTrimmer) isHostRAMConstrainedLocked() bool {
	if t.availPhysMBFn == nil {
		return false
	}
	availMB := t.availPhysMBFn()
	return availMB > 0 && availMB < memTrimWSAvailThresholdMB
}

func (t *workerMemoryTrimmer) evaluateLocked(now time.Time) workerMemoryTrimAction {
	if !t.settled {
		return memTrimNone
	}
	hidden := !t.foreground && !t.bgCapture
	if !t.bootFollowupDue.IsZero() && !now.Before(t.bootFollowupDue) {
		t.bootFollowupDue = time.Time{}
		if !t.inBattle {
			t.scheduleLocked(now, hidden && !t.inRoom)
		}
	}
	// Periodic gentle maintenance for idle zero-paint hidden background sessions:
	// ALWAYS use light compaction only (zero SetProcessWorkingSetSize(-1,-1) flushes).
	lastMaint := t.lastFullTrimAt
	if t.lastLightTrimAt.After(lastMaint) {
		lastMaint = t.lastLightTrimAt
	}
	if hidden && !t.inBattle && t.pendingDue.IsZero() && !lastMaint.IsZero() && now.Sub(lastMaint) >= memTrimIdleHiddenInterval {
		t.scheduleLocked(now, false)
	}

	if t.pendingDue.IsZero() || now.Before(t.pendingDue) {
		return memTrimNone
	}
	wantFull := t.pendingFull && hidden && !t.inRoom && !t.inBattle
	t.pendingDue = time.Time{}
	t.pendingFull = false

	// Foreground / active-battle workers NEVER flush OS working sets and NEVER lock Win32 CRT heaps
	// with HeapCompact; at most release unused Go runtime spans cleanly via debug.FreeOSMemory().
	if t.foreground || t.bgCapture || t.inBattle {
		if t.inBattle {
			return memTrimNone
		}
		if t.lastLightTrimAt.IsZero() || now.Sub(t.lastLightTrimAt) >= memTrimLightCooldown {
			t.lastLightTrimAt = now
			return memTrimGoOnly
		}
		return memTrimNone
	}

	if wantFull && t.isHostRAMConstrainedLocked() {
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
	fn := t.execActionFn
	t.mu.Unlock()

	if action == memTrimNone || fn == nil {
		return
	}
	if !t.running.CompareAndSwap(false, true) {
		return
	}
	go func(act workerMemoryTrimAction) {
		defer t.running.Store(false)
		fn(act)
	}(action)
}

func hostAvailablePhysMB() uint64 {
	if procGlobalMemoryStatusExMem.Find() != nil {
		return 0
	}
	var ms memoryStatusExMem
	ms.DwLength = uint32(unsafe.Sizeof(ms))
	if r, _, _ := procGlobalMemoryStatusExMem.Call(uintptr(unsafe.Pointer(&ms))); r != 0 {
		return ms.UllAvailPhys / (1024 * 1024)
	}
	return 0
}

func performWorkerMemoryTrimAction(action workerMemoryTrimAction) {
	switch action {
	case memTrimGoOnly:
		debug.FreeOSMemory()
	case memTrimLight:
		debug.FreeOSMemory()
		compactProcessHeaps()
	case memTrimFull:
		debug.FreeOSMemory()
		compactProcessHeaps()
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
