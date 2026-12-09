//go:build windows

package worker

import (
	"os"
	"strings"
	"testing"

	"ddt-hub/internal/flashhost"
)

func TestCountProcessThreadsZeroPageFaultPollution(t *testing.T) {
	pid := uint32(os.Getpid())
	fastCnt, ok := countCurrentProcessThreadsFast()
	if !ok || fastCnt < 1 {
		t.Fatalf("expected countCurrentProcessThreadsFast to succeed with >=1 thread, got cnt=%d ok=%v", fastCnt, ok)
	}
	var buf []byte
	fbCnt := countProcessThreadsFallback(pid, &buf)
	if fbCnt < 1 {
		t.Fatalf("expected countProcessThreadsFallback >= 1, got %d", fbCnt)
	}
	diff := fastCnt - fbCnt
	if diff < 0 {
		diff = -diff
	}
	if diff > 4 {
		t.Fatalf("thread count mismatch: NtGetNextThread=%d vs NtQuerySystemInformation=%d", fastCnt, fbCnt)
	}

	// Warm once, then run 10 consecutive thread counts and confirm near-zero page faults
	// (CreateToolhelp32Snapshot used to cause ~8,200 faults per call = ~82,000 for 10 calls!).
	_, _, pf0 := readWorkerMemoryInfo()
	for i := 0; i < 10; i++ {
		if n := countProcessThreads(pid, &buf); n < 1 {
			t.Fatalf("iter %d: unexpected thread count %d", i, n)
		}
	}
	_, _, pf1 := readWorkerMemoryInfo()
	dPF := pf1 - pf0
	t.Logf("10x countProcessThreads: threads=%d, total pageFaultDelta=%d", fastCnt, dPF)
	if dPF > 256 {
		t.Fatalf("countProcessThreads caused excessive page faults: delta=%d (expected < 256)", dPF)
	}
}

func TestPerfFormatLogLineResetsStaleStallMsg(t *testing.T) {
	snapNoStall := WorkerPerfSnapshot{
		PresentMode:   "fg",
		Quality:       "High",
		SpeedUI:       2.0,
		UIStalls:      0,
		UILastStallMs: 182,
	}
	if line := snapNoStall.FormatLogLine(); strings.Contains(line, "stallMsg=") {
		t.Fatalf("expected FormatLogLine to omit stale stallMsg when UIStalls==0, got: %s", line)
	}

	snapStall := snapNoStall
	snapStall.UIStalls = 2
	snapStall.UILastStallMsg = 0x401
	if line := snapStall.FormatLogLine(); !strings.Contains(line, "stallMsg=0x401(182ms)") {
		t.Fatalf("expected FormatLogLine to include active stallMsg when UIStalls>0, got: %s", line)
	}

	// Also confirm ReadPerfCounters(true) resets peak stall fields.
	flashhost.SetPerfTelemetryEnabled(true)
	defer flashhost.SetPerfTelemetryEnabled(false)
	_ = flashhost.ReadPerfCounters(true)
	s2 := flashhost.ReadPerfCounters(true)
	if s2.UILastStallMsg != 0 || s2.UILastStallMs != 0 {
		t.Fatalf("expected ReadPerfCounters(true) to reset stall msg/ms, got msg=0x%X ms=%d", s2.UILastStallMsg, s2.UILastStallMs)
	}
}
