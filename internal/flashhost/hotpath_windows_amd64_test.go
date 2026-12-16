//go:build windows && amd64

package flashhost

import (
	"math"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestHotpathAsmLayout(t *testing.T) {
	var s hotpathAsmState
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"seq", unsafe.Offsetof(s.seq), 0},
		{"adjusted", unsafe.Offsetof(s.adjusted), 8},
		{"perfOn", unsafe.Offsetof(s.perfOn), 16},
		{"origQPC", unsafe.Offsetof(s.origQPC), 24},
		{"origTGT", unsafe.Offsetof(s.origTGT), 32},
		{"origGTC", unsafe.Offsetof(s.origGTC), 40},
		{"origGTC64", unsafe.Offsetof(s.origGTC64), 48},
		{"goCbQPC", unsafe.Offsetof(s.goCbQPC), 56},
		{"goCbTGT", unsafe.Offsetof(s.goCbTGT), 64},
		{"goCbGTC", unsafe.Offsetof(s.goCbGTC), 72},
		{"goCbGTC64", unsafe.Offsetof(s.goCbGTC64), 80},
		{"baseQPC", unsafe.Offsetof(s.baseQPC), 88},
		{"virtQPCInt", unsafe.Offsetof(s.virtQPCInt), 96},
		{"virtQPC", unsafe.Offsetof(s.virtQPC), 104},
		{"rate", unsafe.Offsetof(s.rate), 112},
		{"rateIsOne", unsafe.Offsetof(s.rateIsOne), 120},
		{"virtTGT", unsafe.Offsetof(s.virtTGT), 128},
		{"virtGTC", unsafe.Offsetof(s.virtGTC), 136},
		{"virtGTC64", unsafe.Offsetof(s.virtGTC64), 144},
		{"msPerQPCScaled", unsafe.Offsetof(s.msPerQPCScaled), 152},
		{"fastChildHWND", unsafe.Offsetof(s.fastChildHWND), 160},
		{"fastChildOrig", unsafe.Offsetof(s.fastChildOrig), 168},
		{"callWindowProcAddr", unsafe.Offsetof(s.callWindowProcAddr), 176},
		{"goCbChildWndProc", unsafe.Offsetof(s.goCbChildWndProc), 184},
		{"addrQPC", unsafe.Offsetof(s.addrQPC), 192},
		{"addrTGT", unsafe.Offsetof(s.addrTGT), 200},
		{"addrGTC", unsafe.Offsetof(s.addrGTC), 208},
		{"addrGTC64", unsafe.Offsetof(s.addrGTC64), 216},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Fatalf("hotpathAsmState.%s offset = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestHotpathClockAsmThunksConsistency(t *testing.T) {
	goQPC := syscall.NewCallback(hookedSpeedQPC)
	goGTC := syscall.NewCallback(hookedSpeedGetTickCount)
	goGTC64 := syscall.NewCallback(hookedSpeedGetTickCount64)
	goTGT := syscall.NewCallback(hookedSpeedTimeGetTime)
	qpcPC, tgtPC, gtcPC, gtc64PC := speedClockCallbacks(goQPC, goTGT, goGTC, goGTC64)

	// Ensure clean perf-off state for pure asm execution, then restore afterwards.
	SetPerfTelemetryEnabled(false)
	defer SetSpeedMultiplier(1.0)

	callQPC := func(pc uintptr) (int64, uintptr) {
		var val int64
		r, _, _ := syscall.SyscallN(pc, uintptr(unsafe.Pointer(&val)))
		return val, r
	}

	// 1. Null pointer guard
	if r, _, _ := syscall.SyscallN(qpcPC, 0); r != 0 {
		t.Fatalf("expected QPC(nil) = 0, got %d", r)
	}

	// 2. Current state (1.0x pass-through or 1.0x adjusted)
	v1, r1 := callQPC(qpcPC)
	if r1 == 0 || v1 <= 0 {
		t.Fatalf("QPC asm failed at 1.0x: r=%d v=%d", r1, v1)
	}
	tgt1, _, _ := syscall.SyscallN(tgtPC)
	gtc1, _, _ := syscall.SyscallN(gtcPC)
	gtc64_1, _, _ := syscall.SyscallN(gtc64PC)
	if tgt1 == 0 && gtc1 == 0 && gtc64_1 == 0 {
		t.Fatalf("expected non-zero system tick clocks")
	}

	// 3. Speedup 4.0x: asm clock must advance ~4x wall-clock time without Go callback overhead.
	SetSpeedMultiplier(4.0)
	qStart, okStart := callQPC(qpcPC)
	tgtStart, _, _ := syscall.SyscallN(tgtPC)
	gtcStart, _, _ := syscall.SyscallN(gtcPC)
	gtc64Start, _, _ := syscall.SyscallN(gtc64PC)
	if okStart == 0 {
		t.Fatal("QPC asm returned 0 at 4.0x")
	}
	time.Sleep(40 * time.Millisecond)
	qEnd, okEnd := callQPC(qpcPC)
	tgtEnd, _, _ := syscall.SyscallN(tgtPC)
	gtcEnd, _, _ := syscall.SyscallN(gtcPC)
	gtc64End, _, _ := syscall.SyscallN(gtc64PC)
	if okEnd == 0 {
		t.Fatal("QPC asm returned 0 after sleep")
	}

	dtQPCMs := float64(qEnd-qStart) * gMsPerQPC
	if dtQPCMs < 110 || dtQPCMs > 400 {
		t.Fatalf("expected ~160ms virtual QPC delta at 4x over 40ms, got %.2fms", dtQPCMs)
	}
	dtTGT := uint32(tgtEnd) - uint32(tgtStart)
	dtGTC := uint32(gtcEnd) - uint32(gtcStart)
	dtGTC64 := uint64(gtc64End) - uint64(gtc64Start)
	if math.Abs(float64(dtTGT)-dtQPCMs) > 5.0 {
		t.Fatalf("TGT delta (%d) diverged from QPC delta (%.2f)", dtTGT, dtQPCMs)
	}
	if math.Abs(float64(dtGTC)-dtQPCMs) > 5.0 || math.Abs(float64(dtGTC64)-dtQPCMs) > 5.0 {
		t.Fatalf("GTC/GTC64 deltas (%d/%d) diverged from QPC delta (%.2f)", dtGTC, dtGTC64, dtQPCMs)
	}

	// 4. Restore to 1.0x: integer fast path must stay strictly monotonic against Go reference.
	SetSpeedMultiplier(1.0)
	asmAfter, _ := callQPC(qpcPC)
	var goAfter int64
	hookedSpeedQPC(uintptr(unsafe.Pointer(&goAfter)))
	if goAfter < asmAfter {
		t.Fatalf("clock went backwards between asm (%d) and go (%d)", asmAfter, goAfter)
	}

	// 5. Enabling perf telemetry routes through Go callback and increments atomic counters.
	SetPerfTelemetryEnabled(true)
	defer SetPerfTelemetryEnabled(false)
	beforeCnt := gPerfQPC.Load()
	_, _ = callQPC(qpcPC)
	if gPerfQPC.Load() <= beforeCnt {
		t.Fatalf("expected perf telemetry counter to increment via Go fallback")
	}
}

func TestHotpathFlashChildWndProcThunk(t *testing.T) {
	if procCallWindowProcW.Find() != nil || procDefWindowProcW.Find() != nil {
		t.Skip("CallWindowProcW/DefWindowProcW unavailable")
	}
	goCB := syscall.NewCallback(flashChildWndProc)
	thunkPC := flashChildWndProcCallback(goCB, procCallWindowProcW.Addr())

	const fakeHWND uintptr = 0x11223344
	storeFlashChildOrig(fakeHWND, procDefWindowProcW.Addr())
	defer deleteFlashChildOrig(fakeHWND)

	// Right-click & context menu messages must return 0 directly in asm.
	for _, m := range []uintptr{wmRButtonDown, wmRButtonUp, wmRButtonDblClk, wmContextMenu} {
		r, _, _ := syscall.SyscallN(thunkPC, fakeHWND, m, 0, 0)
		if r != 0 {
			t.Fatalf("msg 0x%X returned %d, want 0", m, r)
		}
	}

	// WM_NCHITTEST on fake HWND forwards to DefWindowProcW (returns HTNOWHERE/HTERROR/0 cleanly without crashing).
	_, _, _ = syscall.SyscallN(thunkPC, fakeHWND, 0x0084, 0, 0)

	// WM_NCDESTROY routes through Go fallback and removes fakeHWND from fast cache & sync.Map.
	_, _, _ = syscall.SyscallN(thunkPC, fakeHWND, wmNcDestroy, 0, 0)
	if _, ok := loadFlashChildOrig(fakeHWND); ok {
		t.Fatalf("expected WM_NCDESTROY to clean up fakeHWND from gFlashChildOrig")
	}
}

func TestFlashFocusObserverPreservesForwarding(t *testing.T) {
	const child = uintptr(0x11224488)
	h := &Host{hwnd: child}
	h.focusLog.writing = true // exercise the full pipe case without actually writing
	gHwndHost.Store(child, h)
	defer gHwndHost.Delete(child)
	var got [4]uintptr
	var calls int
	orig := syscall.NewCallback(func(hwnd, msg, wp, lp uintptr) uintptr {
		got = [4]uintptr{hwnd, msg, wp, lp}
		calls++
		return 0x5151
	})
	thunk := flashChildWndProcCallback(syscall.NewCallback(flashChildWndProc), procCallWindowProcW.Addr())
	storeFlashChildOrig(child, orig)
	defer deleteFlashChildOrig(child)
	for _, fast := range []bool{true, false} {
		if !fast {
			clearHotpathFastChild(child)
		}
		for _, msg := range []uintptr{wmSetFocus, wmKillFocus} {
			calls = 0
			r, _, _ := syscall.SyscallN(thunk, child, msg, 0x1234, 0x5678)
			if r != 0x5151 || calls != 1 || got != [4]uintptr{child, msg, 0x1234, 0x5678} {
				t.Fatalf("fast=%v forwarding returned %x, calls=%d args=%x", fast, r, calls, got)
			}
			if (msg == wmSetFocus && h.focusLog.childState != "focus") || (msg == wmKillFocus && h.focusLog.childState != "blur") {
				t.Fatalf("fast=%v message %d not observed", fast, msg)
			}
		}
	}
}

func BenchmarkSpeedQPCAsmThunk1x(b *testing.B) {
	goQPC := syscall.NewCallback(hookedSpeedQPC)
	goGTC := syscall.NewCallback(hookedSpeedGetTickCount)
	goGTC64 := syscall.NewCallback(hookedSpeedGetTickCount64)
	goTGT := syscall.NewCallback(hookedSpeedTimeGetTime)
	qpcPC, _, _, _ := speedClockCallbacks(goQPC, goTGT, goGTC, goGTC64)
	SetPerfTelemetryEnabled(false)
	var cnt int64
	lp := uintptr(unsafe.Pointer(&cnt))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		syscall.SyscallN(qpcPC, lp)
	}
}

func BenchmarkSpeedQPCAsmThunk4x(b *testing.B) {
	goQPC := syscall.NewCallback(hookedSpeedQPC)
	goGTC := syscall.NewCallback(hookedSpeedGetTickCount)
	goGTC64 := syscall.NewCallback(hookedSpeedGetTickCount64)
	goTGT := syscall.NewCallback(hookedSpeedTimeGetTime)
	qpcPC, _, _, _ := speedClockCallbacks(goQPC, goTGT, goGTC, goGTC64)
	SetPerfTelemetryEnabled(false)
	SetSpeedMultiplier(4.0)
	defer SetSpeedMultiplier(1.0)
	var cnt int64
	lp := uintptr(unsafe.Pointer(&cnt))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		syscall.SyscallN(qpcPC, lp)
	}
}

func BenchmarkSpeedQPCGoCallback4x(b *testing.B) {
	goQPC := syscall.NewCallback(hookedSpeedQPC)
	SetPerfTelemetryEnabled(false)
	SetSpeedMultiplier(4.0)
	defer SetSpeedMultiplier(1.0)
	var cnt int64
	lp := uintptr(unsafe.Pointer(&cnt))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		syscall.SyscallN(goQPC, lp)
	}
}
