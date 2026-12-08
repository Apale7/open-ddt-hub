//go:build windows

package worker

import (
	"testing"
	"time"
)

func TestWorkerMemoryTrimmerLifecycleAndCooldowns(t *testing.T) {
	tr := newWorkerMemoryTrimmer()
	base := time.Date(2026, 12, 7, 22, 0, 0, 0, time.UTC)

	// 1. Settling schedules initial post-boot full trim + follow-up trim once hall SWFs settle.
	tr.OnSettled(base)
	if got := tr.evaluateLocked(base.Add(memTrimBootDelay - time.Second)); got != memTrimNone {
		t.Fatalf("expected no trim before boot delay, got %v", got)
	}
	if got := tr.evaluateLocked(base.Add(memTrimBootDelay)); got != memTrimFull {
		t.Fatalf("expected initial post-boot full trim, got %v", got)
	}
	// Boot follow-up runs right at memTrimBootFollowupDelay (must clear memTrimFullCooldown).
	followupAt := base.Add(memTrimBootFollowupDelay)
	if got := tr.evaluateLocked(followupAt); got != memTrimFull {
		t.Fatalf("expected post-boot follow-up full trim, got %v", got)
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

	// 5. Idle hidden background sessions periodically maintain a lean working set when not in battle.
	t4 := t2.Add(memTrimPostBattleDelay + memTrimIdleHiddenInterval)
	if got := tr.evaluateLocked(t4); got != memTrimFull {
		t.Fatalf("expected periodic idle hidden trim after interval, got %v", got)
	}
}

func TestWorkerMemoryTrimmerAdaptiveBgCapAndInstantForegroundRelease(t *testing.T) {
	tr := newWorkerMemoryTrimmer()
	var lastCap uintptr
	var releases int
	var fakeFaults uint32
	tr.execFn = func(bool) {}
	tr.setCapFn = func(maxBytes uintptr) bool {
		lastCap = maxBytes
		return true
	}
	tr.releaseCapFn = func() bool {
		releases++
		lastCap = 0
		return true
	}
	tr.readFaultsFn = func() (uint32, bool) {
		return fakeFaults, true
	}

	base := time.Date(2026, 12, 7, 23, 0, 0, 0, time.UTC)
	tr.OnSettled(base)
	tr.OnPresentation(base, false, false, true)

	// Before memTrimBootCapDelay, cap must NOT activate (loading grace).
	tr.syncBgWorkingSetCap(base.Add(memTrimBootCapDelay - time.Second))
	if lastCap != 0 {
		t.Fatalf("expected no cap during boot grace, got %d", lastCap)
	}

	// After memTrimBootCapDelay while hidden, normal cap activates cleanly.
	tCap := base.Add(memTrimBootCapDelay)
	tr.syncBgWorkingSetCap(tCap)
	if lastCap != bgWSNormalMaxBytes {
		t.Fatalf("expected bgWSNormalMaxBytes (%d), got %d", bgWSNormalMaxBytes, lastCap)
	}

	// Entering battle widens cap automatically to bgWSBattleMaxBytes.
	tBattle := tCap.Add(time.Second)
	tr.OnBattleState(tBattle, true)
	tr.syncBgWorkingSetCap(tBattle)
	if lastCap != bgWSBattleMaxBytes {
		t.Fatalf("expected bgWSBattleMaxBytes (%d), got %d", bgWSBattleMaxBytes, lastCap)
	}

	// Thrash guard: baseline sample then high fault spike (>4000/s) steps cap up by +32MB!
	fakeFaults = 1000
	tr.syncBgWorkingSetCap(tBattle.Add(bgWSFaultCheckInterval))
	fakeFaults = 15000 // +14000 in 2s = 7000/s > 4000/s
	tr.syncBgWorkingSetCap(tBattle.Add(2 * bgWSFaultCheckInterval))
	wantStepped := bgWSBattleMaxBytes + bgWSAdaptiveStepBytes
	if lastCap != wantStepped {
		t.Fatalf("expected thrash guard step-up to %d, got %d", wantStepped, lastCap)
	}

	// Switching to foreground releases cap SYNCHRONOUSLY inside OnPresentation!
	tr.OnPresentation(tBattle.Add(3*bgWSFaultCheckInterval), true, false, true)
	if lastCap != 0 || releases == 0 {
		t.Fatalf("expected immediate foreground cap release, lastCap=%d releases=%d", lastCap, releases)
	}
}
