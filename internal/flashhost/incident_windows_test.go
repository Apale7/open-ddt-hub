//go:build windows

package flashhost

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestIncidentCountersLeaveClockTelemetryDisabled(t *testing.T) {
	SetPerfTelemetryEnabled(false)
	SetIncidentCapture(true)
	t.Cleanup(func() { SetIncidentCapture(false) })
	recordIncidentPaint(1)
	recordIncidentPaint(1 + int64(100*time.Millisecond))
	recordIncidentDispatch(0x0202, 202*time.Millisecond)
	recordIncidentDispatch(0x0465, 30*time.Millisecond)
	counters := DrainIncidentCounters()
	if counters.Paints != 2 || counters.LongGaps != 1 || counters.MaxPaintUs < 100_000 || counters.MaxUIUs != 202_000 || counters.MaxUIMsg != 0x0202 {
		t.Fatalf("unexpected counters: %+v", counters)
	}
	if DrainIncidentCounters() != (IncidentCounters{}) || IsPerfTelemetryEnabled() {
		t.Fatal("drain left old samples or enabled full telemetry")
	}
}

func TestIncidentCapturesDeferredPaintDispatch(t *testing.T) {
	if !incidentDispatchObserved(wmDDTPaintDue) || DecodeWin32MsgName(wmDDTPaintDue) != "PAINT_DUE" {
		t.Fatal("manual speedup paint dispatch must be observable")
	}
	SetIncidentCapture(true)
	t.Cleanup(func() { SetIncidentCapture(false) })
	recordIncidentDispatch(wmDDTPaintDue, 105*time.Millisecond)
	got := DrainIncidentCounters()
	if got.MaxUIMsg != wmDDTPaintDue || got.MaxUIUs != 105000 || got.Paints != 0 {
		t.Fatalf("a deadline wake is a UI dispatch, not an extra paint: %+v", got)
	}
}

func BenchmarkPerfIncidentPaint(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		recordIncidentPaint(time.Since(incidentClock).Nanoseconds())
	}
}

func TestIncidentCaptureLiveFlashAtOneAndHalfSpeed(t *testing.T) {
	ocx := locateTestFlashOCX()
	if ocx == "" {
		t.Skip("Flash OCX not present")
	}
	movie := filepath.Join(t.TempDir(), "incident-capture.swf")
	if err := os.WriteFile(movie, buildAnimatedDirtyVectorSWF(25), 0o600); err != nil {
		t.Fatal(err)
	}
	SetPerfTelemetryEnabled(false)
	SetHighResTimer(true)
	t.Cleanup(func() {
		SetIncidentCapture(false)
		SetSpeedMultiplier(1)
		SetHighResTimer(false)
	})
	stats := make(chan int, 1)
	host, err := Start(Config{
		OCXPath: ocx, Title: "Incident sampling A/B", Movie: movie, WMode: "Window", Scale: "ShowAll",
		Quality: "High", InitialSpeed: 1.5, Width: 1000, Height: 600, BorderlessPopup: true, InitialMuted: true,
		OnEvent: func(_ *Host, ev Event) {
			if ev.Type == EventFSCommand && ev.Arg1 == "stat" {
				frame, _, _ := strings.Cut(ev.Arg2, "|")
				if count, err := strconv.Atoi(frame); err == nil {
					select {
					case stats <- count:
					default:
					}
				}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { host.Close(); host.Wait() }()
	host.ApplyDirectNativeRect(0, 100, 100, 1000, 600, false)
	time.Sleep(300 * time.Millisecond)
	read := func() int {
		t.Helper()
		_ = host.ClickStage(200, 150)
		select {
		case count := <-stats:
			return count
		case <-time.After(2 * time.Second):
			t.Fatal("could not read animation counter")
			return 0
		}
	}
	measure := func(enabled bool) float64 {
		SetIncidentCapture(enabled)
		first := read()
		start := time.Now()
		time.Sleep(time.Second)
		last := read()
		return float64(last-first) / time.Since(start).Seconds()
	}
	before := measure(false)
	on := measure(true)
	counts := DrainIncidentCounters()
	after := measure(false)
	t.Logf("SWF timeline fps at 1.5x: off %.1f, on %.1f, off %.1f; sampled paints=%d", before, on, after, counts.Paints)
	if base := (before + after) / 2; base < 25 || on < base*0.85 || counts.Paints < 20 || IsPerfTelemetryEnabled() {
		t.Fatalf("unexpected animation or paint cadence with lightweight sampling")
	}
}

func TestIncidentIntervalBuckets(t *testing.T) {
	SetIncidentCapture(true)
	defer SetIncidentCapture(false)
	stamp := int64(1)
	recordIncidentPaint(stamp)
	for _, ms := range []int64{25, 26, 39, 40, 64, 65, 1000} {
		stamp += ms * int64(time.Millisecond)
		recordIncidentPaint(stamp)
	}
	if v := DrainIncidentCounters(); v.Paints != 8 || v.Fast != 1 || v.Slow != 3 || v.LongGaps != 1 || v.MaxPaintUs != 65000 {
		t.Fatalf("buckets: %+v", v)
	}
}
