package worker

import (
	"sync"
	"time"
)

const (
	// defaultLoadBoostMultiplier accelerates Classic DDTank's artificial Timer/ENTER_FRAME chunked
	// XML parsing loops (TemplateAllList/ShopItemList/QuestList) before TCP game login.
	// Empirical Flash 19 curve: 1x=10.85s, 4x=5.47s, 10x=4.66s, 20x=4.22s -> 16x captures ~94%
	// of the sleep reduction. Keep the login boost independent of the manual speed limit.
	defaultLoadBoostMultiplier  = 16.0
	defaultLoadBoostMaxDuration = 15 * time.Second
)

type loadBoostState uint8

const (
	loadBoostArmed loadBoostState = iota
	loadBoostActive
	loadBoostDone
)

// loadBoostPolicy manages temporary pre-login Flash clock acceleration during offline 1/13..13/13
// XML parsing. It activates only after existing-role startup loading begins (never on new-character
// creation screens), and immediately restores the user's configured speed BEFORE entering the game
// (on Login.ashx, TCP connect, manual user speed change, or a hard 15s safety ceiling).
type loadBoostPolicy struct {
	mu          sync.Mutex
	enabled     bool
	boostMult   float64
	maxDuration time.Duration
	state       loadBoostState
	activatedAt time.Time
}

func newLoadBoostPolicy(enabled bool) *loadBoostPolicy {
	return &loadBoostPolicy{
		enabled:     enabled,
		boostMult:   defaultLoadBoostMultiplier,
		maxDuration: defaultLoadBoostMaxDuration,
		state:       loadBoostArmed,
	}
}

// OnLoadHint activates temporary load acceleration when ClassicBridge observes existing-role
// loading (2nd config.xml or heavy chunked XML endpoints). Returns true iff boost newly activated.
func (p *loadBoostPolicy) OnLoadHint(now time.Time) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.enabled || p.state != loadBoostArmed {
		return false
	}
	p.state = loadBoostActive
	p.activatedAt = now
	return true
}

// OnLoginComplete permanently disarms load boost for the current session (until Reset on reload).
// Returns (wasActive, activeDuration).
func (p *loadBoostPolicy) OnLoginComplete(now time.Time) (bool, time.Duration) {
	if p == nil {
		return false, 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	wasActive := p.state == loadBoostActive
	var dur time.Duration
	if wasActive && !p.activatedAt.IsZero() && now.After(p.activatedAt) {
		dur = now.Sub(p.activatedAt)
	}
	p.state = loadBoostDone
	return wasActive, dur
}

// OnUserSpeedChanged yields immediately when the user manually adjusts speed mid-load.
func (p *loadBoostPolicy) OnUserSpeedChanged() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	wasActive := p.state == loadBoostActive
	p.state = loadBoostDone
	return wasActive
}

// Reset re-arms load boost on an explicit user movie reload.
func (p *loadBoostPolicy) Reset() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.enabled {
		p.state = loadBoostArmed
		p.activatedAt = time.Time{}
	}
}

// Active reports whether load boost is currently active, auto-expiring once maxDuration elapses.
func (p *loadBoostPolicy) Active(now time.Time) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.activeLocked(now)
}

func (p *loadBoostPolicy) activeLocked(now time.Time) bool {
	if !p.enabled || p.state != loadBoostActive {
		return false
	}
	if !p.activatedAt.IsZero() && now.Sub(p.activatedAt) >= p.maxDuration {
		p.state = loadBoostDone
		return false
	}
	return true
}

// EffectiveSpeed returns the speed multiplier that should currently be applied to Flash:
// max(userSpeed, boostMult) while active, or exact userSpeed otherwise.
func (p *loadBoostPolicy) EffectiveSpeed(now time.Time, userSpeed float64) (float64, bool) {
	if p == nil {
		return userSpeed, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.activeLocked(now) {
		return userSpeed, false
	}
	if userSpeed >= p.boostMult {
		return userSpeed, true
	}
	return p.boostMult, true
}
