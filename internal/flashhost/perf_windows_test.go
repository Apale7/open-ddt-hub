//go:build windows

package flashhost

import (
	"math"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestPerfTelemetryStallRingAndTickJitter(t *testing.T) {
	SetPerfTelemetryEnabled(true)
	defer SetPerfTelemetryEnabled(false)
	ResetPerfPeaksAndEvents()
	_ = ReadPerfCounters(true)

	if got := DecodeWin32MsgName(0x0401); got != "FLASH_TICK" {
		t.Fatalf("unexpected DecodeWin32MsgName(0x0401): %q", got)
	}
	if got := DecodeWin32MsgName(0x0465); got != "URLMON_HTTP" {
		t.Fatalf("unexpected DecodeWin32MsgName(0x0465): %q", got)
	}
	if got := DecodeWin32MsgName(0x000F); got != "WM_PAINT" {
		t.Fatalf("unexpected DecodeWin32MsgName(0x000F): %q", got)
	}

	// Simulate two 0x0401 ticks separated by 80ms (> 65ms frame-drop threshold),
	// with the second dispatch taking 120ms (90ms paint + 30ms non-paint).
	recordUIDispatchPerf(0x0401, 5_000_000, 0)
	time.Sleep(80 * time.Millisecond)
	recordUIDispatchPerf(0x0401, 120_000_000, 90_000_000)

	ctr := ReadPerfCounters(true)
	if ctr.MsgFlashTick < 2 {
		t.Fatalf("expected MsgFlashTick >= 2, got %d", ctr.MsgFlashTick)
	}
	if ctr.TickDropCount < 1 {
		t.Fatalf("expected TickDropCount >= 1 after 80ms tick gap, got %d", ctr.TickDropCount)
	}
	if ctr.TickGapMaxNs < 65_000_000 {
		t.Fatalf("expected TickGapMaxNs >= 65ms, got %dns", ctr.TickGapMaxNs)
	}

	stalls := ReadUIStallEvents()
	if len(stalls) != 1 {
		t.Fatalf("expected 1 recorded UIStallEvent, got %d (%+v)", len(stalls), stalls)
	}
	ev := stalls[0]
	if ev.Msg != 0x0401 || ev.MsgName != "FLASH_TICK" || ev.DurMs < 119 || ev.PaintMs < 89 {
		t.Fatalf("unexpected UIStallEvent: %+v", ev)
	}

	ResetPerfPeaksAndEvents()
	if after := ReadUIStallEvents(); len(after) != 0 {
		t.Fatalf("expected ResetPerfPeaksAndEvents to clear stall ring, got %d", len(after))
	}
}

func TestPerfTelemetrySolPathHelpers(t *testing.T) {
	u16 := func(s string) uintptr {
		p, err := syscall.UTF16PtrFromString(s)
		if err != nil {
			t.Fatalf("UTF16PtrFromString(%q): %v", s, err)
		}
		return uintptr(unsafe.Pointer(p))
	}

	if hasSolSuffixW(0) {
		t.Fatalf("expected nil pointer not to match .sol")
	}
	if hasSolSuffixW(u16(`C:\a.swf`)) {
		t.Fatalf("expected .swf not to match .sol")
	}
	if !hasSolSuffixW(u16(`C:\Users\alice\AppData\Roaming\Macromedia\Flash Player\#SharedObjects\ABCD1234\h5.7road.com\settings.SOL`)) {
		t.Fatalf("expected uppercase .SOL to match")
	}

	dom := extractSolDomain(`C:\Users\alice\AppData\Roaming\Macromedia\Flash Player\#SharedObjects\ABCD1234\classic.7road.com\ddt\data.sol`)
	if dom != "classic.7road.com" {
		t.Fatalf("expected sanitized host classic.7road.com, got %q", dom)
	}
	if got := extractSolDomain(`C:\Temp\other.sol`); got != "" {
		t.Fatalf("expected non-SharedObjects path to return empty domain, got %q", got)
	}
}

func TestPerfTelemetrySwtDueForensics(t *testing.T) {
	SetPerfTelemetryEnabled(true)
	defer SetPerfTelemetryEnabled(false)
	ResetPerfPeaksAndEvents()
	base := ReadPerfCounters(true)

	recordSwtDuePerf(-150_000) // -15ms relative
	recordSwtDuePerf(-420_000) // -42ms relative (new peak)
	recordSwtDuePerf(0)        // absolute
	recordSwtDuePerf(999_999)  // absolute
	c1 := ReadPerfCounters(true)
	if c1.SwtMaxDue100ns != 420_000 {
		t.Fatalf("expected SwtMaxDue100ns=420000, got %d", c1.SwtMaxDue100ns)
	}
	if c1.SwtAbsCount-base.SwtAbsCount != 2 {
		t.Fatalf("expected +2 SwtAbsCount, got %d", c1.SwtAbsCount-base.SwtAbsCount)
	}

	// Subsequent reset snapshot must clear peak back to 0.
	c2 := ReadPerfCounters(true)
	if c2.SwtMaxDue100ns != 0 {
		t.Fatalf("expected reset SwtMaxDue100ns=0, got %d", c2.SwtMaxDue100ns)
	}

	// Guard math.MinInt64 negation overflow cleanly.
	recordSwtDuePerf(math.MinInt64)
	c3 := ReadPerfCounters(true)
	if c3.SwtMaxDue100ns != math.MaxInt64 {
		t.Fatalf("expected math.MinInt64 clamped to MaxInt64, got %d", c3.SwtMaxDue100ns)
	}
}
