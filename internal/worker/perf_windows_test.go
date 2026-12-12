//go:build windows

package worker

import (
	"os"
	"strings"
	"testing"
	"time"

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

func TestWorkerDeepPerfSamplersAndFormatLogLine(t *testing.T) {
	addrCache := make(map[uintptr]string)
	cnt, cur, _, _, _, ok := sampleWorkerThreadsFast(nil, addrCache, 0, 0)
	if !ok || cnt < 1 || len(cur) < 1 {
		t.Fatalf("expected sampleWorkerThreadsFast to enumerate current process threads, ok=%v cnt=%d map=%d", ok, cnt, len(cur))
	}
	if _, ioOK := readWorkerIOCounters(); !ioOK {
		t.Fatalf("expected readWorkerIOCounters to succeed on current process")
	}
	_, _ = readWorkerGuiResources()

	boot := time.Now().Add(-250 * time.Millisecond)
	wf := newWorkerLoginWaterfallTracker(boot)
	wf.mark("direct_login", boot.Add(40*time.Millisecond))
	wf.mark("direct_login", boot.Add(999*time.Millisecond)) // must preserve first timestamp
	wf.mark("tcp_key", boot.Add(180*time.Millisecond))
	snapWF := wf.snapshot()
	if snapWF == nil || snapWF.DirectLoginMs != 40 || snapWF.TCPKeyReadyMs != 180 {
		t.Fatalf("unexpected waterfall snapshot: %+v", snapWF)
	}

	snap := WorkerPerfSnapshot{
		PresentMode:     "fg",
		Quality:         "High",
		SpeedUI:         1.0,
		SpeedAdjusted:   true,
		PaintPending:    true,
		CPUPct:          3.5,
		WorkingSetMB:    300,
		PrivateMB:       250,
		PrivDeltaMB:     12.5,
		MsgFlashTickPerS: 24.8,
		TickDropPerS:    1.2,
		TickGapMaxMs:    92.4,
		SwtOneShotPerS:  25,
		SwtPeriodicPerS: 4,
		SwtMaxDueMs:     39.8,
		SwtAbsCount:     2,
		SwtFailCount:    1,
		ActiveWinTimers: 2,
		MinWinTimerMs:   40,
		IOReadKBPerS:    128.4,
		IOWriteKBPerS:   16.2,
		GDIObjects:      42,
		UserObjects:     19,
		SolReadPerS:     0.6,
		SolWritePerS:    0.2,
		LastSolDomain:   "classic.7road.com",
		BridgeReqPerS:   3.2,
		TCPRxPktPerS:    18.0,
		TCPTxPktPerS:    9.0,
		TCPLastErr:      "18:34:00.001 upstream->client: wsarecv reset",
		TopThreads: []WorkerThreadHotspot{
			{TID: 101, Label: "UI", UserMsPerS: 220, KernMsPerS: 40},
		},
	}
	line := snap.FormatLogLine()
	for _, want := range []string{
		"adj=1",
		"pend=1",
		"tick[msg=24.8/s gaps>=65ms=1.2/s gapMax=92.4ms]",
		"tmr[1s=25 per=4 win=2(min=40ms) maxDue=39.8ms abs=2 fail=1]",
		"io[r=",
		"gui[g=42 u=19]",
		"sol[r=0.6 w=0.2 dom=classic.7road.com]",
		`tcpErr="18:34:00.001 upstream->client: wsarecv reset"`,
		"topThr[UI:220u/40k]",
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("expected FormatLogLine to contain %q, got:\n%s", want, line)
		}
	}
}
