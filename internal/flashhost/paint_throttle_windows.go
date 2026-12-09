//go:build windows

package flashhost

import (
	"errors"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// In-process Flash WMode="Window" render decoupler (artifact-free high-speed paint coalescer +
// zero-paint hidden background + BeginPaint/EndPaint telemetry):
//
// When Flash runs in WMode="Window", ActionScript timeline stepping (AVM2 ENTER_FRAME, timers,
// network, dungeon synchronization) is decoupled from visual rasterization (InvalidateRect +
// UpdateWindow / RedrawWindow -> WM_PAINT -> CPU vector rasterizer -> BitBlt):
//   1. Hidden background sessions (SW_HIDE, non-capturable): skip InvalidateRect/UpdateWindow/RedrawWindow
//      completely -> 0 WM_PAINT, 0 BitBlt, 0 rasterizer wakeups, while AVM2 runs at 100% speed.
//   2. Normal/slowdown speeds (<= 1.2x): 100% direct synchronous pass-through with 0.0ms latency.
//   3. Speedup visible sessions (> 1.2x): accumulate the exact union of every skipped dirty RECT in
//      user-space, pass all rects of a paintable frame through together, and anchor lastPaintNs at
//      frame start (UpdateWindow) so real-world high-tick SWFs (e.g. 75Hz*2 = 150Hz at 2x) coalesce
//      cleanly to ~50-60Hz (1.3x..2.4x), ~45Hz (2.5x..7.9x), or ~30Hz (>=8x) without dropping multi-rect frames.

const (
	paintThrottleRateThreshold       = 1.2
	paintThrottleMidRateThreshold    = 2.4
	paintThrottleFastRateThreshold   = 8.0
	paintThrottleSmoothIntervalNs    = int64(16_500_000) // ~50-60 Hz visual refresh at 1.3x..2.4x (prevents 150Hz GDI raster storms at 2x)
	paintThrottleMidIntervalNs       = int64(22_000_000) // ~45 Hz visual refresh at 2.5x..7.9x
	paintThrottleFastIntervalNs      = int64(33_000_000) // ~30 Hz visual refresh at >=8x (smoother than native 25fps)
	paintThrottleBgCaptureIntervalNs = int64(33_000_000) // ~30 Hz visual refresh cap for background-parked capturable windows
	paintFlushTimerIntervalMs        = 36                // event-driven trailing-edge flush timer (>33ms so 1 tick flushes cleanly)
)

func paintThrottleIntervalForRate(rate float64) int64 {
	if rate <= paintThrottleRateThreshold {
		return 0
	}
	if rate >= paintThrottleFastRateThreshold {
		return paintThrottleFastIntervalNs
	}
	if rate > paintThrottleMidRateThreshold {
		return paintThrottleMidIntervalNs
	}
	return paintThrottleSmoothIntervalNs
}

func paintThrottleIntervalForWindow(hwnd uintptr, rate float64) int64 {
	itv := paintThrottleIntervalForRate(rate)
	if hwnd != 0 && isBgCapturePaintCappedWindow(hwnd) {
		if itv == 0 || itv < paintThrottleBgCaptureIntervalNs {
			return paintThrottleBgCaptureIntervalNs
		}
	}
	return itv
}

type paintThrottleState struct {
	mu           sync.Mutex
	hasPending   bool
	pendingHWND  uintptr
	pendingFull  bool
	pendingErase bool
	pendingRect  rect
	lastPaintNs  int64
}

var (
	paintInstallOnce     sync.Once
	gPaintHiddenCnt      atomic.Int32
	gBgCapturePaintCapCnt atomic.Int32
	gPaintHasPending     atomic.Bool

	// Single-host fast-path cache for --worker processes: zero syscalls / zero map lookups
	// on every InvalidateRect/UpdateWindow/RedrawWindow call while hidden or parked in background.
	gFastPaintHiddenHost      atomic.Pointer[Host]
	gFastPaintHiddenRootHWND  atomic.Uintptr
	gFastPaintHiddenChildHWND atomic.Uintptr
	gFastBgCapHost            atomic.Pointer[Host]
	gFastBgCapRootHWND        atomic.Uintptr
	gFastBgCapChildHWND       atomic.Uintptr

	gPaintState paintThrottleState

	origPaintInvalidateRect uintptr
	origPaintUpdateWindow   uintptr
	origPaintRedrawWindow   uintptr
	origPaintBeginPaint     uintptr
	origPaintEndPaint       uintptr
	cbPaintInvalidateRect   uintptr
	cbPaintUpdateWindow     uintptr
	cbPaintRedrawWindow     uintptr
	cbPaintBeginPaint       uintptr
	cbPaintEndPaint         uintptr

	// STA UI-thread paint duration tracker (BeginPaint -> EndPaint).
	gPaintActiveDepth atomic.Int32
	gPaintStartNs     atomic.Int64

	procPaintInvalidateRect = modUser32.NewProc("InvalidateRect")
	procPaintUpdateWindow   = modUser32.NewProc("UpdateWindow")
	procPaintBeginPaint     = modUser32.NewProc("BeginPaint")
	procPaintEndPaint       = modUser32.NewProc("EndPaint")
)

// SetPaintHidden controls whether hidden-window paint suppression is active for this Host.
// Scoped per-Host so multi-host processes (e.g. tests) never suppress visible sibling hosts,
// while single-host --worker processes hit an O(1) atomic fast path.
func (h *Host) SetPaintHidden(hidden bool) {
	if h == nil {
		return
	}
	prev := h.paintHidden.Swap(hidden)
	if prev == hidden {
		return
	}
	if hidden {
		if gPaintHiddenCnt.Add(1) == 1 {
			if hw := h.hwndAtomic.Load(); hw != 0 {
				gFastPaintHiddenHost.Store(h)
				gFastPaintHiddenRootHWND.Store(hw)
				gFastPaintHiddenChildHWND.Store(0)
			}
		} else {
			gFastPaintHiddenHost.Store(nil)
			gFastPaintHiddenRootHWND.Store(0)
			gFastPaintHiddenChildHWND.Store(0)
		}
		if gPaintHasPending.Load() {
			gPaintState.mu.Lock()
			if gPaintState.hasPending && (gPaintState.pendingHWND == 0 || hostForFlashWindow(gPaintState.pendingHWND) == h) {
				gPaintState.hasPending = false
				gPaintState.pendingFull = false
				gPaintState.pendingErase = false
				gPaintState.pendingHWND = 0
				gPaintHasPending.Store(false)
			}
			gPaintState.mu.Unlock()
		}
	} else {
		gPaintHiddenCnt.Add(-1)
		if gFastPaintHiddenHost.Load() == h {
			gFastPaintHiddenHost.Store(nil)
			gFastPaintHiddenRootHWND.Store(0)
			gFastPaintHiddenChildHWND.Store(0)
		}
		// Ensure the very first frame after switching back to foreground paints immediately.
		gPaintState.mu.Lock()
		gPaintState.lastPaintNs = 0
		gPaintState.mu.Unlock()
	}
}

func isPaintHiddenWindow(hwnd uintptr) bool {
	if hwnd == 0 || gPaintHiddenCnt.Load() <= 0 {
		return false
	}
	if fh := gFastPaintHiddenHost.Load(); fh != nil {
		if gTotalHostCount.Load() == 1 || hwnd == gFastPaintHiddenChildHWND.Load() || hwnd == gFastPaintHiddenRootHWND.Load() {
			return fh.paintHidden.Load()
		}
	}
	h := hostForFlashWindow(hwnd)
	if h == nil || !h.paintHidden.Load() {
		return false
	}
	if gFastPaintHiddenHost.Load() == h && gFastPaintHiddenRootHWND.Load() != 0 && hwnd != gFastPaintHiddenRootHWND.Load() {
		gFastPaintHiddenChildHWND.Store(hwnd)
	}
	return true
}

// SetBackgroundCapturePaintCap caps software GDI paint frequency to ~30Hz on background-parked
// capturable windows (WS_VISIBLE behind main shell or off-screen), keeping 1.0x (25fps) untouched
// while preventing 1.5x-2.4x background-captured accounts from burning CPU on 50-60fps rasterization.
// Foreground windows always clear this flag so <=2.4x retains 0.0ms direct pass-through.
func (h *Host) SetBackgroundCapturePaintCap(capped bool) {
	if h == nil {
		return
	}
	prev := h.bgCapturePaintCap.Swap(capped)
	if prev == capped {
		return
	}
	if capped {
		if gBgCapturePaintCapCnt.Add(1) == 1 {
			if hw := h.hwndAtomic.Load(); hw != 0 {
				gFastBgCapHost.Store(h)
				gFastBgCapRootHWND.Store(hw)
				gFastBgCapChildHWND.Store(0)
			}
		} else {
			gFastBgCapHost.Store(nil)
			gFastBgCapRootHWND.Store(0)
			gFastBgCapChildHWND.Store(0)
		}
	} else {
		gBgCapturePaintCapCnt.Add(-1)
		if gFastBgCapHost.Load() == h {
			gFastBgCapHost.Store(nil)
			gFastBgCapRootHWND.Store(0)
			gFastBgCapChildHWND.Store(0)
		}
		gPaintState.mu.Lock()
		gPaintState.lastPaintNs = 0
		gPaintState.mu.Unlock()
	}
}

func isBgCapturePaintCappedWindow(hwnd uintptr) bool {
	if hwnd == 0 || gBgCapturePaintCapCnt.Load() <= 0 {
		return false
	}
	if fh := gFastBgCapHost.Load(); fh != nil {
		if gTotalHostCount.Load() == 1 || hwnd == gFastBgCapChildHWND.Load() || hwnd == gFastBgCapRootHWND.Load() {
			return fh.bgCapturePaintCap.Load()
		}
	}
	h := hostForFlashWindow(hwnd)
	if h == nil || !h.bgCapturePaintCap.Load() {
		return false
	}
	if gFastBgCapHost.Load() == h && gFastBgCapRootHWND.Load() != 0 && hwnd != gFastBgCapRootHWND.Load() {
		gFastBgCapChildHWND.Store(hwnd)
	}
	return true
}

func callOrigInvalidateRect(hwnd, lpRect, bErase uintptr) uintptr {
	if origPaintInvalidateRect != 0 {
		r, _, _ := syscall.SyscallN(origPaintInvalidateRect, hwnd, lpRect, bErase)
		return r
	}
	if procPaintInvalidateRect.Find() == nil {
		r, _, _ := syscall.SyscallN(procPaintInvalidateRect.Addr(), hwnd, lpRect, bErase)
		return r
	}
	return 0
}

func callOrigUpdateWindow(hwnd uintptr) uintptr {
	if origPaintUpdateWindow != 0 {
		r, _, _ := syscall.SyscallN(origPaintUpdateWindow, hwnd)
		return r
	}
	if procPaintUpdateWindow.Find() == nil {
		r, _, _ := syscall.SyscallN(procPaintUpdateWindow.Addr(), hwnd)
		return r
	}
	return 0
}

func unionRect(a, b rect) rect {
	out := a
	if b.Left < out.Left {
		out.Left = b.Left
	}
	if b.Top < out.Top {
		out.Top = b.Top
	}
	if b.Right > out.Right {
		out.Right = b.Right
	}
	if b.Bottom > out.Bottom {
		out.Bottom = b.Bottom
	}
	return out
}

func flushPendingPaintLocked(nowNs int64) (hwnd uintptr, hasRect bool, rc rect, erase uintptr, flushed bool) {
	if !gPaintState.hasPending || gPaintState.pendingHWND == 0 {
		gPaintHasPending.Store(false)
		return 0, false, rect{}, 0, false
	}
	hwnd = gPaintState.pendingHWND
	hasRect = !gPaintState.pendingFull
	rc = gPaintState.pendingRect
	if gPaintState.pendingErase {
		erase = 1
	}
	gPaintState.hasPending = false
	gPaintState.pendingFull = false
	gPaintState.pendingErase = false
	gPaintState.pendingHWND = 0
	gPaintState.lastPaintNs = nowNs
	gPaintHasPending.Store(false)
	return hwnd, hasRect, rc, erase, true
}

// FlushPendingPaintOnUI flushes any deferred dirty rectangle accumulated during high-speed
// 60Hz paint throttling so the final frame of an animation never remains unpainted.
func FlushPendingPaintOnUI() {
	if !gPaintHasPending.Load() {
		return
	}
	now := time.Now().UnixNano()
	rate := currentEffRateAtomic()
	gPaintState.mu.Lock()
	if !gPaintState.hasPending {
		gPaintState.mu.Unlock()
		return
	}
	itv := paintThrottleIntervalForWindow(gPaintState.pendingHWND, rate)
	if itv > 0 && now-gPaintState.lastPaintNs < itv {
		gPaintState.mu.Unlock()
		return
	}
	hwnd, hasRect, rc, erase, flushed := flushPendingPaintLocked(now)
	gPaintState.mu.Unlock()

	if !flushed || hwnd == 0 || isPaintHiddenWindow(hwnd) {
		return
	}
	if isW, _, _ := procIsWindow.Call(hwnd); isW == 0 {
		return
	}
	var rectPtr uintptr
	if hasRect {
		rectPtr = uintptr(unsafe.Pointer(&rc))
	}
	callOrigInvalidateRect(hwnd, rectPtr, erase)
	callOrigUpdateWindow(hwnd)
}

func hookedPaintInvalidateRect(hwnd, lpRect, bErase uintptr) uintptr {
	perfOn := gPerfTelemetryEnabled.Load()
	if perfOn {
		gPerfInvalTotal.Add(1)
	}
	if isPaintHiddenWindow(hwnd) {
		if perfOn {
			gPerfInvalHidden.Add(1)
		}
		return 1
	}
	itv := paintThrottleIntervalForWindow(hwnd, currentEffRateAtomic())
	if itv == 0 || hwnd == 0 {
		// Flush any previously accumulated rect if speed just dropped back to <=1.2x.
		if gPaintHasPending.Load() {
			gPaintState.mu.Lock()
			var prevHWND uintptr
			var prevHasRect bool
			var prevRC rect
			var prevErase uintptr
			var hasPrev bool
			if gPaintState.hasPending {
				prevHWND, prevHasRect, prevRC, prevErase, hasPrev = flushPendingPaintLocked(time.Now().UnixNano())
			}
			gPaintState.mu.Unlock()
			if hasPrev && prevHWND != 0 && !isPaintHiddenWindow(prevHWND) {
				var pPtr uintptr
				if prevHasRect {
					pPtr = uintptr(unsafe.Pointer(&prevRC))
				}
				callOrigInvalidateRect(prevHWND, pPtr, prevErase)
			}
		}
		return callOrigInvalidateRect(hwnd, lpRect, bErase)
	}

	now := time.Now().UnixNano()
	var incoming rect
	hasIncoming := lpRect != 0
	if hasIncoming {
		incoming = *(*rect)(nativePtr(lpRect))
	}

	gPaintState.mu.Lock()
	if now-gPaintState.lastPaintNs < itv {
		if !gPaintState.hasPending || gPaintState.pendingHWND != hwnd {
			gPaintState.hasPending = true
			gPaintState.pendingHWND = hwnd
			gPaintState.pendingFull = !hasIncoming
			gPaintState.pendingRect = incoming
			gPaintState.pendingErase = bErase != 0
		} else {
			if !hasIncoming {
				gPaintState.pendingFull = true
			} else if !gPaintState.pendingFull {
				gPaintState.pendingRect = unionRect(gPaintState.pendingRect, incoming)
			}
			if bErase != 0 {
				gPaintState.pendingErase = true
			}
		}
		gPaintHasPending.Store(true)
		gPaintState.mu.Unlock()
		if perfOn {
			gPerfInvalThrottled.Add(1)
		}
		armHostPaintFlushTimer(hwnd)
		return 1
	}

	// Paint window is open (>= itv since last actual paint): merge any accumulated skipped rects
	// with incoming rect and pass through WITHOUT advancing lastPaintNs yet so multi-rect frames
	// (InvalidateRect #1 + #2 + UpdateWindow) emit ALL rects before UpdateWindow/EndPaint commits!
	outFull := !hasIncoming
	outRect := incoming
	outErase := bErase
	if gPaintState.hasPending && gPaintState.pendingHWND == hwnd {
		if gPaintState.pendingFull {
			outFull = true
		} else if !outFull {
			outRect = unionRect(gPaintState.pendingRect, outRect)
		}
		if gPaintState.pendingErase {
			outErase = 1
		}
	}
	gPaintState.hasPending = false
	gPaintState.pendingFull = false
	gPaintState.pendingErase = false
	gPaintState.pendingHWND = 0
	gPaintHasPending.Store(false)
	gPaintState.mu.Unlock()

	var outPtr uintptr
	if !outFull {
		outPtr = uintptr(unsafe.Pointer(&outRect))
	}
	return callOrigInvalidateRect(hwnd, outPtr, outErase)
}

func hookedPaintUpdateWindow(hwnd uintptr) uintptr {
	perfOn := gPerfTelemetryEnabled.Load()
	if perfOn {
		gPerfUpdateTotal.Add(1)
	}
	if isPaintHiddenWindow(hwnd) {
		if perfOn {
			gPerfUpdateHidden.Add(1)
		}
		return 1
	}
	if itv := paintThrottleIntervalForWindow(hwnd, currentEffRateAtomic()); itv > 0 && hwnd != 0 {
		now := time.Now().UnixNano()
		gPaintState.mu.Lock()
		if now-gPaintState.lastPaintNs < itv {
			gPaintState.mu.Unlock()
			if perfOn {
				gPerfUpdateThrottled.Add(1)
			}
			return 1
		}
		var pHWND uintptr
		var hasRect bool
		var rc rect
		var erase uintptr
		var flushed bool
		if gPaintState.hasPending {
			pHWND, hasRect, rc, erase, flushed = flushPendingPaintLocked(now)
		} else {
			gPaintState.lastPaintNs = now
		}
		gPaintState.mu.Unlock()
		if flushed && pHWND != 0 && !isPaintHiddenWindow(pHWND) {
			var pPtr uintptr
			if hasRect {
				pPtr = uintptr(unsafe.Pointer(&rc))
			}
			callOrigInvalidateRect(pHWND, pPtr, erase)
		}
		return callOrigUpdateWindow(hwnd)
	}
	return callOrigUpdateWindow(hwnd)
}

func hookedPaintBeginPaint(hwnd, lpPaint uintptr) uintptr {
	if gPerfTelemetryEnabled.Load() {
		gPerfPaintCount.Add(1)
		if gPaintActiveDepth.Add(1) == 1 {
			gPaintStartNs.Store(time.Now().UnixNano())
		}
	}
	if origPaintBeginPaint != 0 {
		r, _, _ := syscall.SyscallN(origPaintBeginPaint, hwnd, lpPaint)
		return r
	}
	if procPaintBeginPaint.Find() == nil {
		r, _, _ := syscall.SyscallN(procPaintBeginPaint.Addr(), hwnd, lpPaint)
		return r
	}
	return 0
}

func hookedPaintEndPaint(hwnd, lpPaint uintptr) uintptr {
	var r uintptr
	if origPaintEndPaint != 0 {
		r, _, _ = syscall.SyscallN(origPaintEndPaint, hwnd, lpPaint)
	} else if procPaintEndPaint.Find() == nil {
		r, _, _ = syscall.SyscallN(procPaintEndPaint.Addr(), hwnd, lpPaint)
	}
	perfOn := gPerfTelemetryEnabled.Load()
	itv := paintThrottleIntervalForWindow(hwnd, currentEffRateAtomic())
	if !perfOn && itv <= 0 {
		return r
	}
	now := time.Now().UnixNano()
	if perfOn || gPaintActiveDepth.Load() > 0 {
		if d := gPaintActiveDepth.Add(-1); d == 0 {
			if st := gPaintStartNs.Swap(0); st > 0 && perfOn {
				recordPaintDurationPerf(now - st)
			}
		} else if d < 0 {
			gPaintActiveDepth.Store(0)
			gPaintStartNs.Store(0)
		}
	}
	// Keep lastPaintNs anchored to UpdateWindow frame-start for fast frames (avoiding interval+paintDur
	// drift), while still advancing lastPaintNs on async WM_PAINT (no UpdateWindow) or when a single
	// heavy frame exceeded the interval (automatic backpressure).
	if itv > 0 {
		gPaintState.mu.Lock()
		if now-gPaintState.lastPaintNs >= itv {
			gPaintState.lastPaintNs = now
		}
		gPaintState.mu.Unlock()
	}
	return r
}

func armHostPaintFlushTimer(flashHWND uintptr) {
	if flashHWND == 0 {
		return
	}
	var h *Host
	if gTotalHostCount.Load() == 1 {
		h = gSingleActiveHost.Load()
	}
	if h == nil {
		h = hostForFlashWindow(flashHWND)
	}
	if h == nil || h.paintHidden.Load() {
		return
	}
	hostHWND := h.hwndAtomic.Load()
	if hostHWND == 0 {
		return
	}
	if h.paintFlushTimerArmed.CompareAndSwap(false, true) {
		procSetTimer.Call(hostHWND, timerIDPaintFlush, paintFlushTimerIntervalMs, 0)
	}
}

func hookedPaintRedrawWindow(hwnd, lprcUpdate, hrgnUpdate, flags uintptr) uintptr {
	if isPaintHiddenWindow(hwnd) {
		return 1
	}
	if origPaintRedrawWindow != 0 {
		r, _, _ := syscall.SyscallN(origPaintRedrawWindow, hwnd, lprcUpdate, hrgnUpdate, flags)
		return r
	}
	if procRedrawWindow.Find() == nil {
		r, _, _ := syscall.SyscallN(procRedrawWindow.Addr(), hwnd, lprcUpdate, hrgnUpdate, flags)
		return r
	}
	return 0
}

// InstallFlashPaintIATHook patches USER32!InvalidateRect, UpdateWindow, RedrawWindow,
// BeginPaint, and EndPaint in Flash OCX's IAT to enable zero-paint hidden background sync,
// artifact-free high-speed paint coalescing, and non-intrusive paint duration telemetry.
func InstallFlashPaintIATHook(ocxModuleHandle uintptr) (int, error) {
	if ocxModuleHandle == 0 {
		return 0, errors.New("nil OCX module handle")
	}
	paintInstallOnce.Do(func() {
		cbPaintInvalidateRect = syscall.NewCallback(hookedPaintInvalidateRect)
		cbPaintUpdateWindow = syscall.NewCallback(hookedPaintUpdateWindow)
		cbPaintRedrawWindow = syscall.NewCallback(hookedPaintRedrawWindow)
		cbPaintBeginPaint = syscall.NewCallback(hookedPaintBeginPaint)
		cbPaintEndPaint = syscall.NewCallback(hookedPaintEndPaint)
	})
	return patchModuleIAT(ocxModuleHandle, "USER32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"InvalidateRect": {hook: cbPaintInvalidateRect, orig: &origPaintInvalidateRect},
		"UpdateWindow":   {hook: cbPaintUpdateWindow, orig: &origPaintUpdateWindow},
		"RedrawWindow":   {hook: cbPaintRedrawWindow, orig: &origPaintRedrawWindow},
		"BeginPaint":     {hook: cbPaintBeginPaint, orig: &origPaintBeginPaint},
		"EndPaint":       {hook: cbPaintEndPaint, orig: &origPaintEndPaint},
	})
}

// RestoreFlashPaintIATHook reverts the USER32 paint IAT entries patched on ocxModuleHandle.
func RestoreFlashPaintIATHook(ocxModuleHandle uintptr) int {
	if ocxModuleHandle == 0 {
		return 0
	}
	return restoreModuleIAT(ocxModuleHandle, "USER32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"InvalidateRect": {hook: cbPaintInvalidateRect, orig: &origPaintInvalidateRect},
		"UpdateWindow":   {hook: cbPaintUpdateWindow, orig: &origPaintUpdateWindow},
		"RedrawWindow":   {hook: cbPaintRedrawWindow, orig: &origPaintRedrawWindow},
		"BeginPaint":     {hook: cbPaintBeginPaint, orig: &origPaintBeginPaint},
		"EndPaint":       {hook: cbPaintEndPaint, orig: &origPaintEndPaint},
	})
}
