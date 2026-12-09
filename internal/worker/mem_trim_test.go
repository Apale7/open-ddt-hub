//go:build windows

package worker

import (
	"testing"
	"time"
)

func TestWorkerMemoryTrimmerLifecycleUnderLowRAM(t *testing.T) {
	tr := newWorkerMemoryTrimmer()
	tr.availPhysMBFn = func() uint64 { return 1024 } // constrained 1GB free RAM
	tr.execActionFn = func(workerMemoryTrimAction) {}
	base := time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC)

	// 1. Settling while hidden outside room/battle under low RAM triggers full working-set trim once.
	tr.OnSettled(base)
	if got := tr.evaluateLocked(base.Add(memTrimBootDelay - time.Second)); got != memTrimNone {
		t.Fatalf("expected no trim before boot delay, got %v", got)
	}
	if got := tr.evaluateLocked(base.Add(memTrimBootDelay)); got != memTrimFull {
		t.Fatalf("expected initial post-boot full trim while hidden under low RAM, got %v", got)
	}
	// Follow-up at 35s is within 60s full cooldown -> downgrades cleanly to light compaction.
	followupAt := base.Add(memTrimBootFollowupDelay)
	if got := tr.evaluateLocked(followupAt); got != memTrimLight {
		t.Fatalf("expected post-boot follow-up to respect full cooldown and run light trim, got %v", got)
	}

	// 2. Entering battle and moving to background must NEVER trim mid-battle.
	t1 := followupAt.Add(2 * time.Minute)
	tr.OnRoomBattleState(t1, true, true)
	tr.OnPresentation(t1, true, false, true)
	tr.OnPresentation(t1.Add(time.Second), false, false, true)
	if got := tr.evaluateLocked(t1.Add(time.Second + memTrimBackgroundDelay)); got != memTrimNone {
		t.Fatalf("expected no trim mid-battle, got %v", got)
	}

	// 3. Multi-stage dungeon transition (inRoom=true, inBattle: true -> false) must NEVER flush working set
	//    on either foreground or hidden workers!
	t2 := t1.Add(2 * time.Minute)
	tr.OnPresentation(t2, true, false, true)
	tr.OnRoomBattleState(t2, true, false)
	if got := tr.evaluateLocked(t2.Add(memTrimPostBattleDelay)); got != memTrimNone {
		t.Fatalf("expected foreground in-room stage transition not to schedule trim, got %v", got)
	}

	tr.OnRoomBattleState(t2.Add(time.Minute), true, true)
	tr.OnPresentation(t2.Add(time.Minute), false, false, true)
	tStageEnd := t2.Add(2 * time.Minute)
	tr.OnRoomBattleState(tStageEnd, true, false)
	if got := tr.evaluateLocked(tStageEnd.Add(memTrimPostBattleDelay)); got != memTrimLight {
		t.Fatalf("expected hidden in-room stage transition to run light-only (never full WS flush), got %v", got)
	}

	// 4. Genuinely leaving room back to main hall while hidden under low RAM reclaims cold assets once.
	tLeave := tStageEnd.Add(2 * time.Minute)
	tr.OnRoomBattleState(tLeave, false, false)
	if got := tr.evaluateLocked(tLeave.Add(memTrimPostRoomDelay - time.Second)); got != memTrimNone {
		t.Fatalf("expected no post-room trim early, got %v", got)
	}
	if got := tr.evaluateLocked(tLeave.Add(memTrimPostRoomDelay)); got != memTrimFull {
		t.Fatalf("expected full trim after leaving room while hidden under low RAM, got %v", got)
	}

	// 5. Cooldown blocks back-to-back trims right after a full trim.
	t3 := tLeave.Add(memTrimPostRoomDelay + 5*time.Second)
	tr.OnPresentation(t3, true, false, true)
	tr.OnPresentation(t3.Add(time.Second), false, false, true)
	if got := tr.evaluateLocked(t3.Add(time.Second + memTrimBackgroundDelay)); got != memTrimNone {
		t.Fatalf("expected cooldown to suppress rapid re-trim, got %v", got)
	}

	// 6. Periodic idle hidden maintenance stays light-only (no 90s WS page-fault flush).
	t4 := tLeave.Add(memTrimPostRoomDelay + memTrimIdleHiddenInterval)
	if got := tr.evaluateLocked(t4); got != memTrimLight {
		t.Fatalf("expected periodic idle hidden light trim after interval, got %v", got)
	}
}

func TestWorkerMemoryTrimmerAmpleRAMAndForegroundNeverEvictWS(t *testing.T) {
	tr := newWorkerMemoryTrimmer()
	tr.availPhysMBFn = func() uint64 { return 7550 } // 7.5GB free RAM (abundant)
	tr.execActionFn = func(workerMemoryTrimAction) {}

	base := time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC)

	// Foreground settle & follow-up only release Go spans (never HeapCompact / never WS eviction).
	tr.OnPresentation(base, true, false, true)
	if got := tr.evaluateLocked(base.Add(memTrimBootDelay)); got != memTrimGoOnly {
		t.Fatalf("expected Go-only trim for foreground boot settle, got %v", got)
	}
	tFollow := base.Add(memTrimBootFollowupDelay)
	if got := tr.evaluateLocked(tFollow); got != memTrimGoOnly {
		t.Fatalf("expected Go-only trim for foreground boot follow-up, got %v", got)
	}

	// Even leaving a battle/room on foreground NEVER evicts WS or locks CRT heaps.
	tBattle := tFollow.Add(time.Minute)
	tr.OnRoomBattleState(tBattle, true, true)
	tr.OnRoomBattleState(tBattle.Add(30*time.Second), false, false)
	if got := tr.evaluateLocked(tBattle.Add(30*time.Second + memTrimPostRoomDelay)); got != memTrimGoOnly {
		t.Fatalf("expected Go-only trim on foreground room exit, got %v", got)
	}

	// Hidden stage compaction and room exit under ample RAM (>=2GB free) stay light-only (0 WS flushes).
	tHide := tBattle.Add(2 * time.Minute)
	tr.OnPresentation(tHide, false, false, true)
	tr.OnStageCompacted(tHide)
	if got := tr.evaluateLocked(tHide.Add(memTrimBackgroundDelay)); got != memTrimLight {
		t.Fatalf("expected light-only trim on hidden compact under ample RAM, got %v", got)
	}

	tMaint := tHide.Add(memTrimBackgroundDelay + memTrimIdleHiddenInterval)
	if got := tr.evaluateLocked(tMaint); got != memTrimLight {
		t.Fatalf("expected light periodic hidden maintenance trim, got %v", got)
	}
}
