package flashhost

import (
	"strings"
	"testing"
	"time"
)

func TestFocusTransitions(t *testing.T) {
	var h Host
	h.noteFocusRequestOnUI("yield", 123, 456)
	tr := &h.focusLog
	if tr.batch.n != 0 || !tr.next.IsZero() {
		t.Fatal("request without a transition must not start logging")
	}
	for _, step := range []struct {
		msg    uintptr
		active bool
		want   string
	}{
		{wmSetFocus, true, "focus"},
		{wmActivate, true, "active"},
		{wmSetFocus, true, ""},
		{wmKillFocus, false, "blur"},
		{wmActivate, true, ""},
		{wmActivate, false, "inactive"},
		{wmKillFocus, false, ""},
	} {
		if got := tr.transition(step.msg, step.active); got != step.want {
			t.Fatalf("message %d: got %q, want %q", step.msg, got, step.want)
		}
	}
}

func TestFocusLogBudget(t *testing.T) {
	var tr focusTrace
	now := time.Now()
	for i := 0; i < focusBurst; i++ {
		if !tr.admit(now) {
			t.Fatalf("rejected burst line %d", i)
		}
		tr.batch.n = 1
		if !tr.admit(now) {
			t.Fatal("merging must not cost another line")
		}
		tr.batch.n = 0
	}
	if tr.admit(now.Add(focusRefill-time.Nanosecond)) || !tr.admit(now.Add(focusRefill)) || tr.admit(now.Add(focusRefill)) {
		t.Fatal("expected exactly one new line after refill")
	}
	tr.batch.n = len(tr.batch.samples)
	if tr.admit(now.Add(time.Minute)) {
		t.Fatal("full batch must be bounded")
	}
	tr.batch.n = 0
	tr.writing = true
	if tr.admit(now.Add(time.Minute)) || tr.dropped != 4 {
		t.Fatalf("blocked output must not queue more writers, dropped=%d", tr.dropped)
	}
}

func TestFocusLogLine(t *testing.T) {
	now := time.Now()
	req := focusRequest{at: now.Add(-5 * time.Millisecond), name: "yield", target: 0xAB, pid: 321}
	b := focusBatch{host: 1, child: 2, owner: 3, ownerPID: 123, dropped: 2, n: 2}
	b.samples[0] = focusSample{at: now, event: "blur", fg: 0xAB, fgPID: 321, request: req}
	b.samples[1] = focusSample{at: now.Add(time.Millisecond), event: "inactive", peer: 0xAB, peerPID: 321, request: req}
	line := b.line()
	for _, field := range []string{"[focus] at=", "host=1 child=2 owner=3/123", "skipped=2", "req=yield(-5ms) target=AB/321", "+0ms:blur fg=AB/321 focus=0", "+1ms:inactive", "peer=AB/321"} {
		if strings.Count(line, field) != 1 {
			t.Fatalf("expected %q once in %s", field, line)
		}
	}
}

func BenchmarkFocusTrace(b *testing.B) {
	// Time the UI-thread work only. Keep an open batch to avoid timers and I/O.
	for _, mode := range []string{"duplicate", "limited", "sample"} {
		b.Run(mode, func(b *testing.B) {
			var h Host
			h.focusLog.childState = "blur"
			if mode == "limited" {
				h.focusLog.next = time.Now().Add(time.Hour)
			}
			peer, _, _ := procGetForegroundWindowFH.Call()
			b.ReportAllocs()
			for b.Loop() {
				if mode == "sample" {
					h.focusLog.batch.n = 1
				}
				if mode != "duplicate" {
					h.focusLog.childState = "focus"
				}
				h.traceFocusOnUI(wmKillFocus, false, peer)
			}
		})
	}
}
