//go:build windows

package worker

import (
	"strings"
	"testing"

	"ddt-hub/internal/loading"
)

func TestSpeedTimingFollowsManualSpeedOnlyInStandard(t *testing.T) {
	for _, mode := range []string{loading.Standard, loading.Fast, loading.Turbo} {
		t.Run(mode, func(t *testing.T) {
			var calls strings.Builder
			toggle := func(name string) func(bool) bool {
				return func(on bool) bool {
					if on {
						calls.WriteString("+" + name)
					} else {
						calls.WriteString("-" + name)
					}
					return true
				}
			}
			s := newSpeedTiming(loading.For(mode).TuneWorker)
			s.timer, s.power = toggle("t"), toggle("p")
			defer s.close()
			for _, step := range []struct {
				speed float64
				boost bool
				on    bool
			}{
				{1, false, false}, {0.5, false, false}, {1, true, false},
				{1.5, false, true}, {2, false, true}, {3, false, true},
				{10, false, true}, {2, false, true}, {1, false, false},
				{1, false, false}, {3, false, true}, {0.01, false, false},
				{2.8, false, true},
			} {
				s.apply(step.speed, step.boost)
				want := mode != loading.Standard || step.on
				if s.timerOn != want || s.powerOn != want {
					t.Fatalf("speed=%g loading=%v timer=%v power=%v", step.speed, step.boost, s.timerOn, s.powerOn)
				}
			}
			s.close()
			s.apply(2, false) // late event after shutdown
			s.close()
			want := "+t+p-t-p"
			if mode == loading.Standard {
				want = strings.Repeat(want, 3)
			}
			if calls.String() != want {
				t.Fatalf("unbalanced or repeated scheduling calls: %s, want %s", calls.String(), want)
			}
		})
	}
}

func TestSpeedTimingPartialFailureAndReleaseRetry(t *testing.T) {
	for _, failTimer := range []bool{false, true} {
		var requests, releases, invalidRelease int
		denied := func(on bool) bool {
			if !on {
				invalidRelease++
			}
			return false
		}
		allowed := func(on bool) bool {
			if on {
				requests++
				return true
			}
			releases++
			return releases > 1
		}
		s := newSpeedTiming(false)
		s.timer, s.power = allowed, denied
		if failTimer {
			s.timer, s.power = denied, allowed
		}
		s.apply(2, false)
		s.apply(3, false)
		if s.timerOn == s.powerOn {
			t.Fatal("partial failure must not be treated as full timing support")
		}
		s.apply(1, false)
		s.apply(1, false)
		s.close()
		if invalidRelease != 0 || requests != 1 || releases != 2 || s.powerOn || s.timerOn {
			t.Fatalf("invalid release=%d requests=%d releases=%d", invalidRelease, requests, releases)
		}
	}
}
