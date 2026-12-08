//go:build windows

package worker

import (
	"sync"
	"time"
)

const (
	// Default startup/reload full-rate loading guard windows (active in ALL modes including "off").
	bgLoadHardCap      = 45 * time.Second
	bgLoadSettledGrace = 12 * time.Second
	bgLoadMaxTotal     = 60 * time.Second

	// Smart-sync grace windows after leaving a room/battle or receiving a FlashCall battle fallback cue.
	bgSmartLeaveGrace    = 8 * time.Second
	bgSmartFallbackGrace = 20 * time.Second
)

// bgSyncPolicy decides whether a hidden/background Flash worker should keep full 25fps scheduling
// (bypassing Flash 19's invisible-window 2..4fps throttle and Windows EcoQoS) according to:
//   - Built-in loading guard (always on across all modes during boot/reload + 12s main-hall settle)
//   - "off":    only the built-in loading guard
//   - "smart":  loading guard + InRoom + InBattle (+ 8s post-room/battle settle grace)
//   - "always": always keep full 25fps while in background
type bgSyncPolicy struct {
	mu                 sync.Mutex
	loadStartedAt      time.Time
	loadSettled        bool
	loadGraceUntil     time.Time
	inRoom             bool
	inBattle           bool
	activityGraceUntil time.Time
}

func newBgSyncPolicy(now time.Time) *bgSyncPolicy {
	return &bgSyncPolicy{
		loadStartedAt: now,
	}
}

// ResetLoading restarts the built-in startup/reload full-rate loading guard.
func (p *bgSyncPolicy) ResetLoading(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loadStartedAt = now
	p.loadSettled = false
	p.loadGraceUntil = time.Time{}
}

// MarkLoadSettled signals that core login/profile/TCP handshake completed and starts (or extends)
// the short post-login grace window so main-hall UI and initial popups finish at full 25fps.
func (p *bgSyncPolicy) MarkLoadSettled(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loadSettled = true
	until := now.Add(bgLoadSettledGrace)
	if !p.loadStartedAt.IsZero() {
		capTime := p.loadStartedAt.Add(bgLoadMaxTotal)
		if until.After(capTime) {
			until = capTime
		}
	}
	if until.After(p.loadGraceUntil) {
		p.loadGraceUntil = until
	}
}

// UpdateRoom updates live passive room/battle state from RoomTracker.
func (p *bgSyncPolicy) UpdateRoom(now time.Time, inRoom, inBattle bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	wasActive := p.inRoom || p.inBattle
	nowActive := inRoom || inBattle
	p.inRoom = inRoom
	p.inBattle = inBattle
	if wasActive && !nowActive {
		grace := now.Add(bgSmartLeaveGrace)
		if grace.After(p.activityGraceUntil) {
			p.activityGraceUntil = grace
		}
	}
}

// NoteBattleActivity extends smart-sync activity grace when a non-TCP fallback battle cue arrives.
func (p *bgSyncPolicy) NoteBattleActivity(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	grace := now.Add(bgSmartFallbackGrace)
	if grace.After(p.activityGraceUntil) {
		p.activityGraceUntil = grace
	}
}

// ShouldSync reports whether a background worker should run with anti-throttle 25fps sync at `now`.
func (p *bgSyncPolicy) ShouldSync(now time.Time, mode int32) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if mode == BackgroundSyncAlways {
		return true
	}

	// Built-in loading guard applies to ALL modes ("off" and "smart").
	if p.isLoadingGuardActiveLocked(now) {
		return true
	}

	if mode == BackgroundSyncSmart {
		if p.inRoom || p.inBattle {
			return true
		}
		if !p.activityGraceUntil.IsZero() && now.Before(p.activityGraceUntil) {
			return true
		}
	}

	return false
}

// IsLoadingGuardActive reports whether startup/reload full-rate loading (or its post-login grace window)
// is still active, during which hidden stages delay post-login zero-paint compaction.
func (p *bgSyncPolicy) IsLoadingGuardActive(now time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.isLoadingGuardActiveLocked(now)
}

func (p *bgSyncPolicy) isLoadingGuardActiveLocked(now time.Time) bool {
	if p.loadStartedAt.IsZero() {
		return false
	}
	if !p.loadSettled {
		return now.Sub(p.loadStartedAt) < bgLoadHardCap
	}
	return !p.loadGraceUntil.IsZero() && now.Before(p.loadGraceUntil)
}
