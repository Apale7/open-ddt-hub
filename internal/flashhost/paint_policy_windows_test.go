//go:build windows

package flashhost

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"ddt-hub/internal/loading"
)

func TestForegroundPaintByLoadingMode(t *testing.T) {
	defer SetManualPaintPacing(false)
	prev := foregroundDirectPaintBits.Load()
	defer foregroundDirectPaintBits.Store(prev)
	for _, mode := range []string{loading.Standard, loading.Fast, loading.Turbo} {
		SetForegroundDirectPaintThrough(loading.For(mode).DirectPaintThrough)
		for _, rate := range []float64{0.5, 1, 1.2, 1.3, 1.5, 2, 2.4, 2.5, 16, 40} {
			SetManualPaintPacing(false)
			throttled := rate > 2.4 || (mode == loading.Turbo && rate > 1.2)
			if got := paintThrottleIntervalForWindow(0, rate); (got != 0) != throttled {
				t.Fatalf("%s %.1fx: unexpected interval %d", mode, rate, got)
			}
			SetManualPaintPacing(true)
			want := int64(0)
			if rate > 1 {
				want = int64(time.Second / 60)
			}
			if got := paintThrottleIntervalForWindow(0, rate); got != want {
				t.Fatalf("%s %.1fx: manual interval %d, want %d", mode, rate, got, want)
			}
		}
	}
}

// Compare only the foreground presentation policy. Use the same OCX, clock
// resolution and synthetic animation throughout, without opening a game or
// stealing focus. BeginPaint is a host-side counter, not displayed FPS.
func TestLoadingModeLiveFlashPaint(t *testing.T) {
	ocxPath := locateTestFlashOCX()
	if ocxPath == "" {
		t.Skip("no local Flash OCX")
	}
	prev := foregroundDirectPaintBits.Load()
	defer foregroundDirectPaintBits.Store(prev)
	defer SetSpeedMultiplier(1)
	defer SetManualPaintPacing(false)
	if !SetHighResTimer(true) {
		t.Skip("timer resolution unavailable")
	}
	defer SetHighResTimer(false)
	if !SetProcessPowerThrottlingDisabled(true) {
		t.Skip("process scheduling unavailable")
	}
	defer SetProcessPowerThrottlingDisabled(false)
	path := filepath.Join(t.TempDir(), "paint.swf")
	animation := buildAnimatedDirtyVectorSWF(75)
	if err := os.WriteFile(path, animation, 0600); err != nil {
		t.Fatal(err)
	}
	stats := make(chan string, 2)
	host, err := Start(Config{
		OCXPath: ocxPath, Movie: path, WMode: "Window", Scale: "ShowAll", Quality: "High",
		Width: 1000, Height: 600, BorderlessPopup: true, StartHidden: true,
		// Simulate visibility for the off-screen OCX without enabling the
		// separate background-capture paint cap.
		InitialSpeed: 1, InitialPerfTelemetry: true, InitialBgSync: true,
		OnEvent: func(_ *Host, e Event) {
			if e.Type == EventFSCommand && e.Arg1 == "stat" {
				select {
				case stats <- e.Arg2:
				default:
				}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		host.SetBackgroundSyncActive(false)
		host.Close()
		host.Wait()
		SetPerfTelemetryEnabled(false)
	}()
	host.ApplyDirectNativeRect(0, -20000, -20000, 1000, 600, false)
	read := func() (int, int, time.Time) {
		t.Helper()
		if err := host.ClickStage(200, 150); err != nil {
			t.Fatal(err)
		}
		select {
		case raw := <-stats:
			f, clock, ok := strings.Cut(raw, "|")
			count, e1 := strconv.Atoi(f)
			ms, e2 := strconv.Atoi(clock)
			if !ok || e1 != nil || e2 != nil {
				t.Fatalf("invalid local animation response %q", raw)
			}
			return count, ms, time.Now()
		case <-time.After(2 * time.Second):
			t.Fatal("local animation did not respond")
			return 0, 0, time.Time{}
		}
	}
	for _, rate := range []float64{1, 1.5, 2, 2.5, 3} {
		for _, mode := range []string{loading.Standard, loading.Turbo, loading.Fast} {
			p := loading.For(mode)
			SetForegroundDirectPaintThrough(p.DirectPaintThrough)
			if p.LoadBoost {
				SetManualPaintPacing(false)
				host.SetSpeedMultiplier(16)
				time.Sleep(80 * time.Millisecond)
			}
			SetManualPaintPacing(rate > 1)
			host.SetSpeedMultiplier(rate)
			time.Sleep(250 * time.Millisecond)
			f0, t0, start := read()
			a := ReadPerfCounters(true)
			time.Sleep(900 * time.Millisecond)
			f1, t1, end := read()
			b := ReadPerfCounters(true)
			dt := end.Sub(start).Seconds()
			updates, skipped := b.UpdateTotal-a.UpdateTotal, b.UpdateThrottled-a.UpdateThrottled
			frames, clock, paints := float64(f1-f0)/dt, float64(t1-t0)/dt/1000, float64(b.PaintCount-a.PaintCount)/dt
			t.Logf("%s %.1fx frames/s=%.1f clock=%.2f BeginPaint/s=%.1f UpdateWindow coalesced=%d/%d",
				mode, rate, frames, clock, paints, skipped, updates)
			if updates == 0 || b.PaintCount == a.PaintCount || b.UpdateHidden != a.UpdateHidden {
				t.Fatal("foreground paint path was not exercised")
			}
			if rate == 1 && (skipped != 0 || b.InvalThrottled != a.InvalThrottled) {
				t.Fatalf("unexpected coalescing in %s at %.1fx", mode, rate)
			}
			if clock < rate*0.9 || clock > rate*1.1 || frames < 54*rate {
				t.Fatalf("animation or clock fell behind in %s at %.1fx", mode, rate)
			}
			if rate > 1 && (paints < 51 || paints > 68 || skipped == 0) {
				t.Fatalf("unexpected manual paint pacing in %s at %.1fx", mode, rate)
			}
		}
	}

	// Enter sleep at 1x, then request manual acceleration while the native
	// hidden-frame wait still has at least 300 ms to run. Measure the timer
	// transition separately from the steady-state throughput above.
	SetManualPaintPacing(false)
	host.SetSpeedMultiplier(1)
	host.SetMovieSettled(true)
	host.SetBackgroundSyncActive(false)
	host.HideOwned()
	checkHiddenManualWake(t, host)
}

func TestInitiallyHiddenLoginSuppressesPaint(t *testing.T) {
	ocxPath := locateTestFlashOCX()
	if ocxPath == "" {
		t.Skip("no local Flash OCX")
	}
	path := filepath.Join(t.TempDir(), "hidden.swf")
	if err := os.WriteFile(path, buildAnimatedDirtyVectorSWF(75), 0600); err != nil {
		t.Fatal(err)
	}
	defer SetSpeedMultiplier(1)
	defer SetManualPaintPacing(false)
	defer SetPerfTelemetryEnabled(false)
	host, err := Start(Config{
		OCXPath: ocxPath, Movie: path, WMode: "Window", Scale: "ShowAll", Quality: "High",
		Width: 1000, Height: 600, BorderlessPopup: true, StartHidden: true,
		InitialSpeed: 1, InitialPerfTelemetry: true, InitialBgSync: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		host.Close()
		host.Wait()
	}()
	// A batch-launched background worker never calls ApplyDirectNativeRect or HideOwned.
	if host.paintHidden.Load() {
		t.Fatal("suppressed paint during login")
	}
	host.SetMovieSettled(true)
	deadline := time.Now().Add(2 * time.Second)
	start := ReadPerfCounters(false)
	for {
		now := ReadPerfCounters(false)
		if host.paintHidden.Load() && now.UpdateHidden > start.UpdateHidden {
			t.Logf("first hidden update suppressed after %d Flash messages", now.MsgFlashTick-start.MsgFlashTick)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("hidden=%t, updates=%d, suppressed=%d", host.paintHidden.Load(),
				now.UpdateTotal-start.UpdateTotal, now.UpdateHidden-start.UpdateHidden)
		}
		time.Sleep(5 * time.Millisecond)
	}
	host.SetBackgroundSyncActive(false)
	checkHiddenManualWake(t, host)
	host.ApplyDirectNativeRect(0, -20000, -20000, 1000, 600, false)
	if host.paintHidden.Load() {
		t.Fatal("first foreground presentation still suppresses paint")
	}
}

func checkHiddenManualWake(t *testing.T, host *Host) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		w := &host.hiddenWait
		w.mu.Lock()
		asleep := w.owned != 0 && time.Until(w.deadline) >= 300*time.Millisecond
		w.mu.Unlock()
		if asleep {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Flash 19 did not enter its hidden frame wait")
		}
		time.Sleep(5 * time.Millisecond)
	}
	a := ReadPerfCounters(false)
	start := time.Now()
	SetManualPaintPacing(true)
	host.SetSpeedMultiplier(2)
	host.SetBackgroundSyncActive(true)
	for {
		b := ReadPerfCounters(false)
		if b.PaintCount != a.PaintCount {
			t.Fatal("background wake performed a paint")
		}
		if b.MsgFlashTick >= a.MsgFlashTick+3 {
			t.Logf("hidden 1x to 2x: three ticks in %s", time.Since(start))
			break
		}
		if time.Since(start) > 200*time.Millisecond {
			t.Fatal("manual acceleration left the background timeline asleep")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestFallbackPassesEveryLowSpeedPaintToFlash(t *testing.T) {
	initPaintCallbacks()
	oldInv, oldUpd := origPaintInvalidateRect, origPaintUpdateWindow
	prev := foregroundDirectPaintBits.Load()
	defer func() {
		origPaintInvalidateRect, origPaintUpdateWindow = oldInv, oldUpd
		foregroundDirectPaintBits.Store(prev)
		SetSpeedMultiplier(1)
		gPaintState.mu.Lock()
		gPaintState.lastPaintNs = 0
		gPaintState.hasPending = false
		gPaintState.pendingHWND = 0
		gPaintHasPending.Store(false)
		gPaintState.mu.Unlock()
	}()
	var invalidations, updates atomic.Int32
	origPaintInvalidateRect = syscall.NewCallback(func(hwnd, rc, erase uintptr) uintptr {
		invalidations.Add(1)
		return 1
	})
	origPaintUpdateWindow = syscall.NewCallback(func(hwnd uintptr) uintptr {
		updates.Add(1)
		return 1
	})
	SetForegroundDirectPaintThrough(loading.For(loading.Fast).DirectPaintThrough)
	for _, speed := range []float64{1.3, 1.5, 2, 2.4} {
		SetSpeedMultiplier(speed)
		gPaintState.mu.Lock()
		gPaintState.lastPaintNs = paintNowNs()
		gPaintState.hasPending = false
		gPaintHasPending.Store(false)
		gPaintState.mu.Unlock()
		for i := 0; i < 100; i++ {
			hookedPaintInvalidateRect(0x1234, 0, 0)
			syscall.SyscallN(cbPaintUpdateWindow, 0x1234)
		}
		if invalidations.Swap(0) != 100 || updates.Swap(0) != 100 || gPaintHasPending.Load() {
			t.Fatalf("coalesced a foreground frame at %.1fx", speed)
		}
	}
}

func TestManualPaintSchedule(t *testing.T) {
	const frame = manualPaintIntervalNs
	const origin = int64(time.Second)
	p := paintThrottleState{}
	if due := p.waitUntil(1, frame); due != 0 {
		t.Fatal("first frame must paint immediately")
	}
	p.commit(origin, frame)
	for n := int64(1); n <= 120; n++ {
		deadline := origin + n*frame
		if got := p.waitUntil(deadline-1, frame); got != deadline || p.waitUntil(deadline, frame) != 0 {
			t.Fatalf("frame %d due=%d, want %d", n, got, deadline)
		}
		// A few ms of UI scheduling jitter must not accumulate across frames.
		p.commit(deadline+int64(3*time.Millisecond), frame)
	}
	late := origin + 127*frame
	p.commit(late, frame)
	if p.waitUntil(late+1, frame) != late+frame {
		t.Fatal("tried to catch up missed frames after a stall")
	}
	if p.waitUntil(late+1, 0) != 0 {
		t.Fatal("old deadline blocked a return to native paint")
	}
	for _, fps := range []int64{25, 38, 50, 60} {
		p.lastPaintNs = 0
		for i := int64(0); i < 120; i++ {
			now := origin + i*int64(time.Second)/fps
			if p.waitUntil(now, frame) != 0 {
				t.Fatalf("blocked a natural %d fps frame", fps)
			}
			p.commit(now, frame)
		}
	}
}

func TestManualPaintCaptureAndWakeLifetime(t *testing.T) {
	SetManualPaintPacing(true)
	defer SetManualPaintPacing(false)
	h := &Host{}
	const hw = uintptr(0x1234)
	h.hwndAtomic.Store(hw)
	gHwndHost.Store(hw, h)
	defer gHwndHost.Delete(hw)
	defer h.paintWake.close()
	defer h.SetBackgroundCapturePaintCap(false)
	for _, rate := range []float64{1, 1.5, 3, 10} {
		h.SetBackgroundCapturePaintCap(true)
		if got := paintThrottleIntervalForWindow(hw, rate); got != paintThrottleBgCaptureIntervalNs {
			t.Fatalf("capture at %.1fx: %d", rate, got)
		}
		h.SetBackgroundCapturePaintCap(false)
		if got := paintThrottleIntervalForWindow(hw, rate); got != paintThrottleIntervalForRate(rate) {
			t.Fatalf("foreground after capture at %.1fx: %d", rate, got)
		}
	}
	due := paintNowNs() + int64(time.Hour)
	h.paintHidden.Store(true)
	h.armPaintWake(due)
	if h.paintWake.armed {
		t.Fatal("hidden worker armed a draw")
	}
	h.paintHidden.Store(false)
	h.armPaintWake(due)
	timer := h.paintWake.timer
	h.armPaintWake(due + 1)
	if !h.paintWake.armed || timer == nil || timer != h.paintWake.timer {
		t.Fatal("wake must be coalesced")
	}
	h.paintWake.close()
	h.armPaintWake(due)
	h.onPaintWakeOnUI()
	if h.paintWake.armed || h.paintWake.timer != nil {
		t.Fatal("wake survived host close")
	}
}
