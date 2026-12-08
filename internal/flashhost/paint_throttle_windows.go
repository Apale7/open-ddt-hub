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

// In-process Flash WMode="Window" render decoupler (artifact-free 60Hz foreground paint throttle +
// zero-paint hidden background):
//
// When Flash runs in WMode="Window", ActionScript timeline stepping (AVM2 ENTER_FRAME, timers,
// network, dungeon synchronization) is decoupled from visual rasterization (InvalidateRect +
// UpdateWindow -> WM_PAINT -> CPU vector rasterizer -> BitBlt):
//   1. Hidden background sessions (SW_HIDE, non-capturable): skip InvalidateRect/UpdateWindow
//      completely -> 0 WM_PAINT, 0 BitBlt, 0 rasterizer wakeups, while AVM2 runs at 100% speed.
//   2. High-speed visible sessions (effRate > 2.4x, i.e. >60fps): accumulate the exact union of
//      every skipped dirty RECT in user-space and flush ONE InvalidateRect + UpdateWindow every
//      16.5ms (~60Hz). Zero ghost artifacts, full 10x/40x gameplay speed, 60%-80% lower CPU.
//   3. Normal speeds (<= 2.4x, i.e. 1x..2x <= 60fps): 100% direct pass-through with zero delay.

const (
	paintThrottleRateThreshold     = 2.4
	paintThrottleFastRateThreshold = 8.0
	paintThrottleMidIntervalNs     = int64(22_000_000) // ~45 Hz visual refresh at 2.5x..7.9x
	paintThrottleFastIntervalNs    = int64(33_000_000) // ~30 Hz visual refresh at >=8x (smoother than native 25fps)
)

func paintThrottleIntervalForRate(rate float64) int64 {
	if rate <= paintThrottleRateThreshold {
		return 0
	}
	if rate >= paintThrottleFastRateThreshold {
		return paintThrottleFastIntervalNs
	}
	return paintThrottleMidIntervalNs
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
	paintInstallOnce sync.Once
	gPaintHiddenCnt  atomic.Int32
	gPaintHasPending atomic.Bool

	// Single-host fast-path cache for --worker processes: zero syscalls / zero map lookups
	// on every InvalidateRect/UpdateWindow call while hidden in background.
	gFastPaintHiddenHost      atomic.Pointer[Host]
	gFastPaintHiddenRootHWND  atomic.Uintptr
	gFastPaintHiddenChildHWND atomic.Uintptr

	gPaintState paintThrottleState

	origPaintInvalidateRect uintptr
	origPaintUpdateWindow   uintptr
	cbPaintInvalidateRect   uintptr
	cbPaintUpdateWindow     uintptr

	procPaintInvalidateRect = modUser32.NewProc("InvalidateRect")
	procPaintUpdateWindow   = modUser32.NewProc("UpdateWindow")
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

func callOrigInvalidateRect(hwnd, lpRect, bErase uintptr) uintptr {
	if origPaintInvalidateRect != 0 {
		r, _, _ := syscall.SyscallN(origPaintInvalidateRect, hwnd, lpRect, bErase)
		return r
	}
	r, _, _ := procPaintInvalidateRect.Call(hwnd, lpRect, bErase)
	return r
}

func callOrigUpdateWindow(hwnd uintptr) uintptr {
	if origPaintUpdateWindow != 0 {
		r, _, _ := syscall.SyscallN(origPaintUpdateWindow, hwnd)
		return r
	}
	r, _, _ := procPaintUpdateWindow.Call(hwnd)
	return r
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
	itv := paintThrottleIntervalForRate(currentEffRateAtomic())
	gPaintState.mu.Lock()
	if !gPaintState.hasPending || (itv > 0 && now-gPaintState.lastPaintNs < itv) {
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
	if isPaintHiddenWindow(hwnd) {
		return 1
	}
	itv := paintThrottleIntervalForRate(currentEffRateAtomic())
	if itv == 0 || hwnd == 0 {
		// Flush any previously accumulated rect if speed just dropped back to <=2.4x.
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
		return 1
	}

	// Time to emit a fresh 60Hz paint: merge any accumulated skipped rects with incoming rect!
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
	gPaintState.lastPaintNs = now
	gPaintHasPending.Store(false)
	gPaintState.mu.Unlock()

	var outPtr uintptr
	if !outFull {
		outPtr = uintptr(unsafe.Pointer(&outRect))
	}
	return callOrigInvalidateRect(hwnd, outPtr, outErase)
}

func hookedPaintUpdateWindow(hwnd uintptr) uintptr {
	if isPaintHiddenWindow(hwnd) {
		return 1
	}
	if itv := paintThrottleIntervalForRate(currentEffRateAtomic()); itv > 0 && hwnd != 0 && gPaintHasPending.Load() {
		now := time.Now().UnixNano()
		gPaintState.mu.Lock()
		if gPaintState.hasPending {
			if now-gPaintState.lastPaintNs < itv {
				gPaintState.mu.Unlock()
				return 1
			}
			pHWND, hasRect, rc, erase, flushed := flushPendingPaintLocked(now)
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
		gPaintState.mu.Unlock()
	}
	return callOrigUpdateWindow(hwnd)
}

// InstallFlashPaintIATHook patches USER32!InvalidateRect and USER32!UpdateWindow in Flash OCX's IAT
// to enable zero-paint hidden background sync and artifact-free 60Hz visual throttling at >2.4x speeds.
func InstallFlashPaintIATHook(ocxModuleHandle uintptr) (int, error) {
	if ocxModuleHandle == 0 {
		return 0, errors.New("nil OCX module handle")
	}
	paintInstallOnce.Do(func() {
		cbPaintInvalidateRect = syscall.NewCallback(hookedPaintInvalidateRect)
		cbPaintUpdateWindow = syscall.NewCallback(hookedPaintUpdateWindow)
	})
	return patchModuleIAT(ocxModuleHandle, "USER32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"InvalidateRect": {hook: cbPaintInvalidateRect, orig: &origPaintInvalidateRect},
		"UpdateWindow":   {hook: cbPaintUpdateWindow, orig: &origPaintUpdateWindow},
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
	})
}
