//go:build windows

package flashhost

import (
	"errors"
	"math"
	"runtime"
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
//      completely. Background logic scheduling is controlled independently.
//   2. Manual acceleration: coalesce dirty regions on a ~60 Hz schedule, never
//      block an animation tick or manufacture frames when the source is slower.
//   3. Preserve the original paint policy during login or if the worker cannot
//      obtain the timer and power settings needed for manual pacing.

const (
	paintThrottleRateThreshold       = 1.2
	paintThrottleSpeedupIntervalNs   = int64(12_000_000) // Minimum interval above the direct-paint threshold.
	paintThrottleBgCaptureIntervalNs = int64(33_000_000) // ~30 Hz visual refresh cap for background-parked capturable windows
	paintFlushTimerIntervalMs        = 20                // event-driven trailing-edge flush timer (>12ms so foreground flushes in 1 tick; bg-cap flushes in <=2 ticks)
)

// One worker process hosts one account. Keep input prioritization independent
// of paint coalescing: users can still get priority input at 1.5x and 2x.
var foregroundDirectPaintBits atomic.Uint64

func SetForegroundDirectPaintThrough(rate float64) {
	foregroundDirectPaintBits.Store(math.Float64bits(rate))
}

func paintThrottleIntervalForRate(rate float64) int64 {
	if rate > 1 && manualPaintPacing.Load() {
		return manualPaintIntervalNs
	}
	if rate <= paintThrottleRateThreshold || rate <= math.Float64frombits(foregroundDirectPaintBits.Load()) {
		return 0
	}
	return paintThrottleSpeedupIntervalNs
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

	// Counter of pre-paint ScaleMode!=ShowAll flips intercepted before Flash rasterized a NoScale frame.
	gPrePaintScaleIntercepts atomic.Uint64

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
		h.hiddenWait.release(false)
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
// while ensuring background-captured accounts never exceed ~30Hz rasterization.
// Foreground windows always clear this flag and follow their worker's paint policy.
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

// callOrigInvalidateRectPtr passes a Go-managed *rect directly inside syscall.SyscallN
// (satisfying Go's unsafe.Pointer Rule 4 so stack growth cannot invalidate the pointer).
func callOrigInvalidateRectPtr(hwnd uintptr, rc *rect, bErase uintptr) uintptr {
	if rc == nil {
		return callOrigInvalidateRect(hwnd, 0, bErase)
	}
	if origPaintInvalidateRect != 0 {
		r, _, _ := syscall.SyscallN(origPaintInvalidateRect, hwnd, uintptr(unsafe.Pointer(rc)), bErase)
		runtime.KeepAlive(rc)
		return r
	}
	if procPaintInvalidateRect.Find() == nil {
		r, _, _ := syscall.SyscallN(procPaintInvalidateRect.Addr(), hwnd, uintptr(unsafe.Pointer(rc)), bErase)
		runtime.KeepAlive(rc)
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

func flushPendingPaintLocked(nowNs, interval int64) (hwnd uintptr, hasRect bool, rc rect, erase uintptr, flushed bool) {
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
	gPaintState.commit(nowNs, interval)
	gPaintHasPending.Store(false)
	return hwnd, hasRect, rc, erase, true
}

// ClearPendingPaintForWindowOnUI drops any deferred dirty rect queued for targetHWND (or its host)
// right after a synchronous full-window RedrawWindow(RDW_UPDATENOW) has already painted 100% of
// the viewport, avoiding a redundant duplicate full-screen trailing paint under >1x manual speed pacing.
func ClearPendingPaintForWindowOnUI(targetHWND uintptr) {
	if targetHWND == 0 {
		return
	}
	now := paintNowNs()
	itv := paintThrottleIntervalForWindow(targetHWND, currentEffRateAtomic())
	if !gPaintHasPending.Load() && itv == 0 {
		return
	}
	gPaintState.mu.Lock()
	if gPaintState.hasPending && (gPaintState.pendingHWND == 0 || gPaintState.pendingHWND == targetHWND) {
		gPaintState.hasPending = false
		gPaintState.pendingFull = false
		gPaintState.pendingErase = false
		gPaintState.pendingHWND = 0
		gPaintHasPending.Store(false)
	}
	if itv > 0 {
		gPaintState.lastPaintNs = now
	}
	gPaintState.mu.Unlock()
}

// FlushPendingPaintOnUI flushes any deferred dirty rectangle accumulated during speedup
// or background-capture paint throttling so the final frame of an animation never remains unpainted.
func FlushPendingPaintOnUI() {
	if !gPaintHasPending.Load() {
		return
	}
	now := paintNowNs()
	rate := currentEffRateAtomic()
	gPaintState.mu.Lock()
	if !gPaintState.hasPending {
		gPaintState.mu.Unlock()
		return
	}
	itv := paintThrottleIntervalForWindow(gPaintState.pendingHWND, rate)
	if due := gPaintState.waitUntil(now, itv); due != 0 {
		hwnd := gPaintState.pendingHWND
		gPaintState.mu.Unlock()
		armHostPaintFlushTimer(hwnd, itv, due)
		return
	}
	hwnd, hasRect, rc, erase, flushed := flushPendingPaintLocked(now, itv)
	gPaintState.mu.Unlock()

	if !flushed || hwnd == 0 || isPaintHiddenWindow(hwnd) {
		return
	}
	if isW, _, _ := procIsWindow.Call(hwnd); isW == 0 {
		return
	}
	if hasRect {
		callOrigInvalidateRectPtr(hwnd, &rc, erase)
	} else {
		callOrigInvalidateRect(hwnd, 0, erase)
	}
	callOrigUpdateWindow(hwnd)
}

// enforceShowAllBeforePaintOnUI runs inside Flash's InvalidateRect / UpdateWindow / RedrawWindow
// IAT hooks during initial SWF boot (!movieSettled) when StageReferance is locked at 1000x600.
// When 2_v3_6_2_u81.png flips stage.scaleMode = "noScale" inside DispatchMessageW(0x0401) and
// immediately calls InvalidateRect + UpdateWindow to paint synchronously, this restores ShowAll
// + SAlign("") BEFORE a single NoScale pixel is rasterized (eliminating the ~1s login blink).
func enforceShowAllBeforePaintOnUI(hwnd uintptr, isPaintCommit bool) {
	if hwnd == 0 {
		return
	}
	var h *Host
	if gTotalHostCount.Load() == 1 {
		h = gSingleActiveHost.Load()
	}
	if h == nil {
		h = hostForFlashWindow(hwnd)
	}
	if h == nil || !h.proportionalScale || !h.stageRefLocked.Load() || h.scaleHealing || h.movieSettled.Load() || h.flash == 0 || h.prePaintScaleGuarding {
		return
	}
	if uiTID := h.uiThreadID.Load(); uiTID != 0 {
		if tid, _, _ := procGetCurrentThreadId.Call(); uint32(tid) != uiTID {
			return
		}
	}
	h.prePaintScaleGuarding = true
	if mode, hr := h.getScaleModeOnUI(); hrSucceeded(hr) && mode != ScaleModeShowAll {
		comCall(h.flash, 14, uintptr(ScaleModeShowAll)) // put_ScaleMode(0 = ShowAll)
		h.putBSTRProp(43, "")                           // put_SAlign("")
		h.salignCleared = true
		h.prePaintClearSAlignPending = !isPaintCommit
		gPrePaintScaleIntercepts.Add(1)
	} else if isPaintCommit && h.prePaintClearSAlignPending {
		// Clear stage.align = "TL" if AS3 executed it right after stage.scaleMode = "noScale"
		// triggered InvalidateRect, right before UpdateWindow/RedrawWindow commits WM_PAINT.
		h.putBSTRProp(43, "")
		h.salignCleared = true
		h.prePaintClearSAlignPending = false
	}
	h.prePaintScaleGuarding = false
}

// PrePaintScaleInterceptCount returns how many pre-paint ScaleMode flips were intercepted before WM_PAINT.
func PrePaintScaleInterceptCount() uint64 {
	return gPrePaintScaleIntercepts.Load()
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
	enforceShowAllBeforePaintOnUI(hwnd, false)
	itv := paintThrottleIntervalForWindow(hwnd, currentEffRateAtomic())
	if itv == 0 || hwnd == 0 {
		// Flush any previously accumulated rect on the return to direct paint.
		if gPaintHasPending.Load() {
			gPaintState.mu.Lock()
			var prevHWND uintptr
			var prevHasRect bool
			var prevRC rect
			var prevErase uintptr
			var hasPrev bool
			if gPaintState.hasPending {
				prevHWND, prevHasRect, prevRC, prevErase, hasPrev = flushPendingPaintLocked(paintNowNs(), 0)
			}
			gPaintState.mu.Unlock()
			if hasPrev && prevHWND != 0 && !isPaintHiddenWindow(prevHWND) {
				if prevHasRect {
					callOrigInvalidateRectPtr(prevHWND, &prevRC, prevErase)
				} else {
					callOrigInvalidateRect(prevHWND, 0, prevErase)
				}
			}
		}
		return callOrigInvalidateRect(hwnd, lpRect, bErase)
	}

	now := paintNowNs()
	var incoming rect
	hasIncoming := lpRect != 0
	if hasIncoming {
		incoming = *(*rect)(nativePtr(lpRect))
	}

	gPaintState.mu.Lock()
	if due := gPaintState.waitUntil(now, itv); due != 0 {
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
		armHostPaintFlushTimer(hwnd, itv, due)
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

	if !outFull {
		return callOrigInvalidateRectPtr(hwnd, &outRect, outErase)
	}
	return callOrigInvalidateRect(hwnd, 0, outErase)
}

// suppressPaintUpdateWindow returns 1 for an already handled paint, 0 to forward.
// The Go callback must return before UpdateWindow can re-enter Flash on amd64.
func suppressPaintUpdateWindow(hwnd uintptr) uintptr {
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
	enforceShowAllBeforePaintOnUI(hwnd, true)
	if itv := paintThrottleIntervalForWindow(hwnd, currentEffRateAtomic()); itv > 0 && hwnd != 0 {
		now := paintNowNs()
		gPaintState.mu.Lock()
		if gPaintState.waitUntil(now, itv) != 0 {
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
			pHWND, hasRect, rc, erase, flushed = flushPendingPaintLocked(now, itv)
		} else {
			gPaintState.commit(now, itv)
		}
		gPaintState.mu.Unlock()
		if flushed && pHWND != 0 && !isPaintHiddenWindow(pHWND) {
			if hasRect {
				callOrigInvalidateRectPtr(pHWND, &rc, erase)
			} else {
				callOrigInvalidateRect(pHWND, 0, erase)
			}
		}
	}
	return 0
}

func hookedPaintBeginPaint(hwnd, lpPaint uintptr) uintptr {
	if incidentCapture.enabled.Load() {
		recordIncidentPaint(time.Since(incidentClock).Nanoseconds())
	}
	if gPerfTelemetryEnabled.Load() {
		gPerfPaintCount.Add(1)
		if gPaintActiveDepth.Add(1) == 1 {
			now := time.Now()
			gPaintStartNs.Store(now.UnixNano())
			gUICadence.paint(now, hwnd, currentEffRateAtomic())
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
	// Always balance an in-flight BeginPaint, even if telemetry was switched
	// off in the middle of that paint. Unmeasured direct frames need no clock.
	if perfOn || gPaintActiveDepth.Load() > 0 {
		now := time.Now().UnixNano()
		if d := gPaintActiveDepth.Add(-1); d == 0 {
			if st := gPaintStartNs.Swap(0); st > 0 && perfOn {
				recordPaintDurationPerf(now - st)
			}
		} else if d < 0 {
			gPaintActiveDepth.Store(0)
			gPaintStartNs.Store(0)
		}
	}
	// Capture and the fallback path also account for async paints here.
	// The manual frame schedule is committed once, at the start of the draw.
	if itv > 0 && itv != manualPaintIntervalNs {
		now := paintNowNs()
		gPaintState.mu.Lock()
		if now-gPaintState.lastPaintNs >= itv {
			gPaintState.lastPaintNs = now
		}
		gPaintState.mu.Unlock()
	}
	return r
}

func armHostPaintFlushTimer(flashHWND uintptr, interval, due int64) {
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
	if interval == manualPaintIntervalNs {
		h.armPaintWake(due)
		return
	}
	h.armPaintFlushTimer(hostHWND)
}

func (h *Host) armPaintFlushTimer(hostHWND uintptr) {
	if h.paintFlushTimerArmed.CompareAndSwap(false, true) {
		if ok, _, _ := procSetTimer.Call(hostHWND, timerIDPaintFlush, paintFlushTimerIntervalMs, 0); ok == 0 {
			h.paintFlushTimerArmed.Store(false)
		}
	}
}

func hookedPaintRedrawWindow(hwnd, lprcUpdate, hrgnUpdate, flags uintptr) uintptr {
	if isPaintHiddenWindow(hwnd) {
		return 1
	}
	enforceShowAllBeforePaintOnUI(hwnd, true)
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

func initPaintCallbacks() {
	paintInstallOnce.Do(func() {
		cbPaintInvalidateRect = syscall.NewCallback(hookedPaintInvalidateRect)
		cbPaintUpdateWindow = paintUpdateWindowCallback()
		cbPaintRedrawWindow = syscall.NewCallback(hookedPaintRedrawWindow)
		cbPaintBeginPaint = syscall.NewCallback(hookedPaintBeginPaint)
		cbPaintEndPaint = syscall.NewCallback(hookedPaintEndPaint)
	})
}

// InstallFlashPaintIATHook patches USER32!InvalidateRect, UpdateWindow, RedrawWindow,
// BeginPaint, and EndPaint in Flash OCX's IAT to enable zero-paint hidden background sync,
// artifact-free high-speed paint coalescing, and non-intrusive paint duration telemetry.
func InstallFlashPaintIATHook(ocxModuleHandle uintptr) (int, error) {
	if ocxModuleHandle == 0 {
		return 0, errors.New("nil OCX module handle")
	}
	initPaintCallbacks()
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
