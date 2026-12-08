//go:build windows

package worker

import (
	"testing"
	"time"
)

func TestWorkerMemoryTrimmerLifecycleAndCooldowns(t *testing.T) {
	tr := newWorkerMemoryTrimmer()
	base := time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC)

	// 1. Settling while hidden schedules initial post-boot full trim + follow-up trim once hall SWFs settle;
	// foreground settling only uses light compaction so active UI pages never fault back in.
	tr.OnSettled(base)
	if got := tr.evaluateLocked(base.Add(memTrimBootDelay - time.Second)); got != memTrimNone {
		t.Fatalf("expected no trim before boot delay, got %v", got)
	}
	if got := tr.evaluateLocked(base.Add(memTrimBootDelay)); got != memTrimFull {
		t.Fatalf("expected initial post-boot full trim while hidden, got %v", got)
	}
	// Boot follow-up runs right at memTrimBootFollowupDelay (must clear memTrimFullCooldown).
	followupAt := base.Add(memTrimBootFollowupDelay)
	if got := tr.evaluateLocked(followupAt); got != memTrimFull {
		t.Fatalf("expected post-boot follow-up full trim while hidden, got %v", got)
	}

	// 2. Entering battle and moving to background must NEVER trigger full working-set trim mid-battle.
	t1 := followupAt.Add(2 * time.Minute)
	tr.OnBattleState(t1, true)
	tr.OnPresentation(t1, true, false, true)
	tr.OnPresentation(t1.Add(time.Second), false, false, true)
	if got := tr.evaluateLocked(t1.Add(time.Second + memTrimBackgroundDelay)); got != memTrimLight {
		t.Fatalf("expected light compaction only during active battle in background, got %v", got)
	}

	// 3. Leaving battle schedules a full trim even while foreground (reclaiming dungeon asset spike).
	t2 := t1.Add(2 * time.Minute)
	tr.OnPresentation(t2, true, false, true)
	tr.OnBattleState(t2, false)
	if got := tr.evaluateLocked(t2.Add(memTrimPostBattleDelay - time.Second)); got != memTrimNone {
		t.Fatalf("expected no post-battle trim early, got %v", got)
	}
	if got := tr.evaluateLocked(t2.Add(memTrimPostBattleDelay)); got != memTrimFull {
		t.Fatalf("expected full trim after leaving battle (even in foreground), got %v", got)
	}

	// 4. Cooldown blocks back-to-back trims right after a full trim.
	t3 := t2.Add(memTrimPostBattleDelay + 5*time.Second)
	tr.OnPresentation(t3, true, false, true)
	tr.OnPresentation(t3.Add(time.Second), false, false, true)
	if got := tr.evaluateLocked(t3.Add(time.Second + memTrimBackgroundDelay)); got != memTrimNone {
		t.Fatalf("expected cooldown to suppress rapid re-trim, got %v", got)
	}

	// 5. Idle hidden background sessions periodically run light compaction only (no 90s WS page-fault flush).
	t4 := t2.Add(memTrimPostBattleDelay + memTrimIdleHiddenInterval)
	if got := tr.evaluateLocked(t4); got != memTrimLight {
		t.Fatalf("expected periodic idle hidden light trim after interval, got %v", got)
	}
}

func TestWorkerMemoryTrimmerForegroundAndPeriodicAvoidPageFaultFlush(t *testing.T) {
	tr := newWorkerMemoryTrimmer()
	tr.execFn = func(bool) {}

	base := time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC)
	// Foreground settle & follow-up must NEVER evict active UI working-set pages.
	tr.OnPresentation(base, true, false, true)
	if got := tr.evaluateLocked(base.Add(memTrimBootDelay)); got != memTrimLight {
		t.Fatalf("expected light trim only for foreground boot settle, got %v", got)
	}
	tFollow := base.Add(memTrimBootFollowupDelay)
	if got := tr.evaluateLocked(tFollow); got != memTrimLight {
		t.Fatalf("expected light trim only for foreground boot follow-up, got %v", got)
	}

	// Transitioning to hidden + 80x48 stage compaction reclaims cold full-size assets cleanly once.
	tHide := tFollow.Add(time.Minute)
	tr.OnPresentation(tHide, false, false, true)
	tr.OnStageCompacted(tHide)
	if got := tr.evaluateLocked(tHide.Add(memTrimBackgroundDelay)); got != memTrimFull {
		t.Fatalf("expected full trim once after 1000x600 OnStageCompacted, got %v", got)
	}

	// Periodic hidden maintenance stays light-only (zero 90s WS eviction stalls at both 1x and 40x).
	tMaint := tHide.Add(memTrimBackgroundDelay + memTrimIdleHiddenInterval)
	if got := tr.evaluateLocked(tMaint); got != memTrimLight {
		t.Fatalf("expected light periodic hidden maintenance trim, got %v", got)
	}
}
