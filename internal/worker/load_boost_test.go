package worker

import (
	"testing"
	"time"
)

func TestLoadBoostPolicyLifecycleAndGuards(t *testing.T) {
	t0 := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	p := newLoadBoostPolicy(true)

	// 1. Before load hint: armed but inactive -> exact user speed
	if spd, act := p.EffectiveSpeed(t0, 1.0); act || spd != 1.0 {
		t.Fatalf("expected inactive 1.0x before hint, got spd=%.2f act=%v", spd, act)
	}

	// 2. First hint activates boost; duplicate hints are idempotent
	if !p.OnLoadHint(t0) {
		t.Fatal("expected first OnLoadHint to activate")
	}
	if p.OnLoadHint(t0.Add(time.Second)) {
		t.Fatal("expected second OnLoadHint while active to return false")
	}
	if spd, act := p.EffectiveSpeed(t0.Add(2*time.Second), 1.0); !act || spd != defaultLoadBoostMultiplier {
		t.Fatalf("expected active %.1fx during XML load, got spd=%.2f act=%v", defaultLoadBoostMultiplier, spd, act)
	}
	// Never slow down a user who already configured higher speed
	if spd, act := p.EffectiveSpeed(t0.Add(2*time.Second), 25.0); !act || spd != 25.0 {
		t.Fatalf("expected higher user speed 25.0x preserved, got spd=%.2f act=%v", spd, act)
	}

	// 3. Login complete immediately restores exact user speed and permanently disarms until Reset
	wasAct, dur := p.OnLoginComplete(t0.Add(3500 * time.Millisecond))
	if !wasAct || dur != 3500*time.Millisecond {
		t.Fatalf("expected wasActive=true dur=3.5s, got wasAct=%v dur=%v", wasAct, dur)
	}
	if spd, act := p.EffectiveSpeed(t0.Add(4*time.Second), 1.0); act || spd != 1.0 {
		t.Fatalf("expected restored 1.0x after login, got spd=%.2f act=%v", spd, act)
	}
	if p.OnLoadHint(t0.Add(5 * time.Second)) {
		t.Fatal("must NEVER re-activate after OnLoginComplete without explicit Reset")
	}

	// 4. Reload cleanly re-arms
	p.Reset()
	if !p.OnLoadHint(t0.Add(10 * time.Second)) {
		t.Fatal("expected Reset to re-arm load boost")
	}

	// 5. Hard safety timeout auto-disarms after maxDuration
	if spd, act := p.EffectiveSpeed(t0.Add(10*time.Second+defaultLoadBoostMaxDuration), 1.0); act || spd != 1.0 {
		t.Fatalf("expected hard timeout expiry back to 1.0x, got spd=%.2f act=%v", spd, act)
	}
	if p.OnLoadHint(t0.Add(30 * time.Second)) {
		t.Fatal("must stay disarmed after hard timeout")
	}

	// 6. Manual user speed change mid-load yields immediately
	p.Reset()
	p.OnLoadHint(t0.Add(40 * time.Second))
	if !p.OnUserSpeedChanged() {
		t.Fatal("expected OnUserSpeedChanged to report wasActive=true")
	}
	if spd, act := p.EffectiveSpeed(t0.Add(41*time.Second), 2.5); act || spd != 2.5 {
		t.Fatalf("expected exact user speed 2.5x after manual change, got spd=%.2f act=%v", spd, act)
	}

	// 7. Disabled policy never activates
	pOff := newLoadBoostPolicy(false)
	if pOff.OnLoadHint(t0) {
		t.Fatal("disabled policy must never activate")
	}
	if spd, act := pOff.EffectiveSpeed(t0, 1.0); act || spd != 1.0 {
		t.Fatalf("disabled policy must stay 1.0x, got spd=%.2f act=%v", spd, act)
	}
}
