//go:build windows

package worker

import (
	"log"

	"ddt-hub/internal/flashhost"
)

// One owner for each process-wide request. Standard borrows both settings
// only for a manual speedup. Fast and turbo already keep them for the session.
// The worker serializes changes with the speed clock under speedMu.
type speedTiming struct {
	keep, requested, closed bool
	timerOn, powerOn        bool
	timer, power            func(bool) bool
}

func newSpeedTiming(keep bool) *speedTiming {
	return &speedTiming{
		keep:  keep,
		timer: flashhost.SetHighResTimer,
		power: flashhost.SetProcessPowerThrottlingDisabled,
	}
}

func (s *speedTiming) apply(userSpeed float64, loadBoost bool) {
	if s.closed {
		return
	}
	manual := userSpeed > 1 && !loadBoost
	want := s.keep || manual
	if want && !s.requested {
		s.requested = true
		if !s.timerOn {
			s.timerOn = s.timer(true)
		}
		if !s.powerOn {
			s.powerOn = s.power(true)
		}
		if !s.timerOn || !s.powerOn {
			log.Printf("[worker] manual paint pacing unavailable timer=%t power=%t", s.timerOn, s.powerOn)
		}
	}
	// At coarse timer resolution a display cap alone can *reduce* the
	// animation rate. Retain the pre-existing paint path on partial failure.
	flashhost.SetManualPaintPacing(manual && s.timerOn && s.powerOn)
	if !want && (s.requested || s.timerOn || s.powerOn) {
		s.release()
	}
}

func (s *speedTiming) release() {
	s.requested = false
	if s.timerOn && s.timer(false) {
		s.timerOn = false
	}
	if s.powerOn && s.power(false) {
		s.powerOn = false
	}
}

func (s *speedTiming) close() {
	s.closed = true
	flashhost.SetManualPaintPacing(false)
	s.release()
}
