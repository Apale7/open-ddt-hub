//go:build windows

package worker

import (
	"testing"
	"time"
)

func TestBgSyncPolicyOffModeLoadingGuardAndSleep(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	p := newBgSyncPolicy(t0)

	// Active while initial SWF/XML loading is in progress
	if !p.ShouldSync(t0.Add(5*time.Second), BackgroundSyncOff) {
		t.Fatalf("expected off mode to keep loading guard active at +5s")
	}
	if !p.ShouldSync(t0.Add(44*time.Second), BackgroundSyncOff) {
		t.Fatalf("expected off mode to keep loading guard active before 45s cap")
	}
	// Safety cap prevents stuck login from burning CPU forever
	if p.ShouldSync(t0.Add(46*time.Second), BackgroundSyncOff) {
		t.Fatalf("expected loading guard to expire after 45s hard cap when never settled")
	}

	// Fresh boot: settle at +6s -> stays active for +12s grace (until +18s), then sleeps
	p.ResetLoading(t0)
	if !p.IsLoadingGuardActive(t0.Add(5 * time.Second)) {
		t.Fatalf("expected IsLoadingGuardActive=true before settle")
	}
	p.MarkLoadSettled(t0.Add(6 * time.Second))
	if !p.IsLoadingGuardActive(t0.Add(17 * time.Second)) {
		t.Fatalf("expected IsLoadingGuardActive=true during 12s post-login grace")
	}
	if p.IsLoadingGuardActive(t0.Add(19 * time.Second)) {
		t.Fatalf("expected IsLoadingGuardActive=false after 12s post-login grace")
	}
	if !p.ShouldSync(t0.Add(17*time.Second), BackgroundSyncOff) {
		t.Fatalf("expected off mode to stay active during 12s post-login grace")
	}
	if p.ShouldSync(t0.Add(19*time.Second), BackgroundSyncOff) {
		t.Fatalf("expected off mode to drop to idle sleep once post-login grace finishes")
	}

	// Even entering a room/battle does NOT override explicit "off" mode
	p.UpdateRoom(t0.Add(20*time.Second), true, true)
	if p.ShouldSync(t0.Add(21*time.Second), BackgroundSyncOff) {
		t.Fatalf("expected off mode not to sync during room/battle after loading finishes")
	}
}

func TestBgSyncPolicySmartAndAlwaysModes(t *testing.T) {
	t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	p := newBgSyncPolicy(t0)
	p.MarkLoadSettled(t0.Add(5 * time.Second))

	// Idle in main hall after grace -> smart mode sleeps, always mode stays synced
	tIdle := t0.Add(25 * time.Second)
	if p.ShouldSync(tIdle, BackgroundSyncSmart) {
		t.Fatalf("expected smart mode to sleep while idle in main hall")
	}
	if !p.ShouldSync(tIdle, BackgroundSyncAlways) {
		t.Fatalf("expected always mode to stay synced while idle in main hall")
	}

	// Enter room -> smart mode immediately activates
	p.UpdateRoom(tIdle.Add(time.Second), true, false)
	if !p.ShouldSync(tIdle.Add(2*time.Second), BackgroundSyncSmart) {
		t.Fatalf("expected smart mode active while InRoom=true")
	}

	// Enter battle -> stays active
	p.UpdateRoom(tIdle.Add(10*time.Second), true, true)
	if !p.ShouldSync(tIdle.Add(120*time.Second), BackgroundSyncSmart) {
		t.Fatalf("expected smart mode active throughout long battle")
	}

	// Leave room & battle -> stays active for 8s post-battle grace, then sleeps
	tLeave := tIdle.Add(130 * time.Second)
	p.UpdateRoom(tLeave, false, false)
	if !p.ShouldSync(tLeave.Add(5*time.Second), BackgroundSyncSmart) {
		t.Fatalf("expected smart mode to keep 8s grace after leaving room/battle")
	}
	if p.ShouldSync(tLeave.Add(9*time.Second), BackgroundSyncSmart) {
		t.Fatalf("expected smart mode to return to sleep after 8s post-battle grace")
	}

	// Non-TCP FlashCall fallback cue activates smart mode temporarily
	tCue := tLeave.Add(15 * time.Second)
	p.NoteBattleActivity(tCue)
	if !p.ShouldSync(tCue.Add(10*time.Second), BackgroundSyncSmart) {
		t.Fatalf("expected smart mode active after fallback battle cue")
	}
	if p.ShouldSync(tCue.Add(21*time.Second), BackgroundSyncSmart) {
		t.Fatalf("expected fallback battle cue grace to expire after 20s")
	}
}

func TestManualSpeedBattleSync(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	p := newBgSyncPolicy(t0)
	p.skipLoadingGuard = true // standard, including immediately after a reload
	assert := func(now time.Time, mode int32, speed uint32, enabled, want bool) {
		t.Helper()
		if got := p.shouldSyncWorker(now, mode, speed, enabled); got != want {
			t.Fatalf("t=%s mode=%d speed=%d enabled=%v sync=%v want %v", now.Sub(t0), mode, speed, enabled, got, want)
		}
	}
	assert(t0, BackgroundSyncOff, 200, true, false) // idle hall
	for _, flags := range [][2]bool{{true, false}, {true, true}, {false, true}} {
		p.UpdateRoom(t0, flags[0], flags[1])
		for _, rate := range []uint32{1, 50, 99, 100, 110, 150, 200, 240, 250, 280, 300, 1000, 25600} {
			assert(t0, BackgroundSyncOff, rate, true, rate > 100)
			assert(t0, BackgroundSyncOff, rate, false, false)
			assert(t0, BackgroundSyncSmart, rate, false, true)
			assert(t0, BackgroundSyncAlways, rate, false, true)
		}
	}
	p.UpdateRoom(t0, false, false)
	assert(t0.Add(7*time.Second), BackgroundSyncOff, 300, true, true)
	assert(t0.Add(7*time.Second), BackgroundSyncOff, 100, true, false)
	assert(t0.Add(8*time.Second), BackgroundSyncOff, 300, true, false)
	p.NoteBattleActivity(t0.Add(9 * time.Second))
	assert(t0.Add(10*time.Second), BackgroundSyncOff, 150, true, true)
	assert(t0.Add(10*time.Second), BackgroundSyncOff, 150, false, false)
	assert(t0.Add(30*time.Second), BackgroundSyncOff, 150, true, false)
	p.UpdateRoom(t0, true, true)
	p.NoteBattleActivity(t0)
	p.ResetLoading(t0.Add(time.Second))
	assert(t0.Add(2*time.Second), BackgroundSyncOff, 200, true, false)
	assert(t0.Add(2*time.Second), BackgroundSyncSmart, 100, true, false)
	assert(t0.Add(2*time.Second), BackgroundSyncAlways, 100, false, true)
}
