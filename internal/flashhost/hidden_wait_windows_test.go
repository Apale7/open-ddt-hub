//go:build windows

package flashhost

import (
	"syscall"
	"testing"
	"time"
)

func TestHiddenFrameWaitSignature(t *testing.T) {
	if !isHiddenFrameWait(-5_000_000, 0, 0, 0, 0, 250) {
		t.Fatal("missed Flash 19 idle timer")
	}
	for _, tc := range []struct {
		due                  int64
		period               int32
		completion, arg, ctx uintptr
		tolerance            uint32
	}{
		{-10_000_000, 0, 0, 0, 0, 500}, // maintenance
		{5_000_000, 0, 0, 0, 0, 250},   // absolute
		{-5_000_000, 30, 0, 0, 0, 250}, // periodic
		{-5_000_000, 0, 1, 0, 0, 250},
		{-5_000_000, 0, 0, 1, 0, 250},
		{-5_000_000, 0, 0, 0, 1, 250},
		{-5_000_000, 0, 0, 0, 0, 0},
	} {
		if isHiddenFrameWait(tc.due, tc.period, tc.completion, tc.arg, tc.ctx, tc.tolerance) {
			t.Fatalf("unexpected hidden wait: %+v", tc)
		}
	}
}

func TestHiddenFrameWaitOneShot(t *testing.T) {
	create := modKernel32.NewProc("CreateWaitableTimerW")
	for _, scenario := range []string{"manual", "native", "stale", "reused", "closed", "failed"} {
		t.Run(scenario, func(t *testing.T) {
			timer, _, err := create.Call(0, 0, 0)
			if timer == 0 {
				t.Fatal(err)
			}
			defer syscall.CloseHandle(syscall.Handle(timer))
			h := &Host{}
			defer h.hiddenWait.close()
			if h.beginHiddenWait(timer) != nil {
				t.Fatal("registered a loading or foreground timer")
			}
			h.movieSettled.Store(true)
			if h.beginHiddenWait(timer) != nil {
				t.Fatal("registered a foreground timer")
			}
			h.paintHidden.Store(true)
			h.bgSync.Store(true)
			if h.beginHiddenWait(timer) != nil {
				t.Fatal("registered a timer during full-rate sync")
			}
			h.bgSync.Store(false)
			w := h.beginHiddenWait(timer)
			if w == nil {
				t.Fatal("failed to register hidden wait")
			}
			w.finishRegistration(scenario != "failed", -5_000_000)
			if scenario != "failed" && (w.owned == 0 || uintptr(w.owned) == timer) {
				t.Fatal("must hold an independent reference")
			}
			switch scenario {
			case "stale":
				w.deadline = time.Now().Add(-time.Second)
			case "reused":
				w.forgetIfReused(timer)
			case "closed":
				w.close()
			}
			w.release(scenario != "native")
			if w.source.Load() != 0 || w.owned != 0 || !w.deadline.IsZero() {
				t.Fatal("held timer after release")
			}
			// The original timer in the test starts unset. Only a live, manual
			// wake should signal it. Closing the duplicate must leave it valid.
			timeout := uint32(15)
			want := uint32(syscall.WAIT_TIMEOUT)
			if scenario == "manual" {
				timeout, want = 500, syscall.WAIT_OBJECT_0
			}
			got, e := syscall.WaitForSingleObject(syscall.Handle(timer), timeout)
			if e != nil || got != want {
				t.Fatalf("wait status=%d want=%d err=%v", got, want, e)
			}
			w.release(true)
			if got, _ := syscall.WaitForSingleObject(syscall.Handle(timer), 10); got != syscall.WAIT_TIMEOUT {
				t.Fatal("double wake")
			}
		})
	}
}
