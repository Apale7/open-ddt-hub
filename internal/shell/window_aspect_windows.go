//go:build windows

package shell

import (
	"unsafe"

	"ddt-hub/internal/account"
)

const (
	wmSizing = 0x0214

	wmszLeft        = 1
	wmszRight       = 2
	wmszTop         = 3
	wmszTopLeft     = 4
	wmszTopRight    = 5
	wmszBottom      = 6
	wmszBottomLeft  = 7
	wmszBottomRight = 8
)

// Single-source per-component physical pixel helpers shared across layoutChildrenOnUI,
// applyWindowPresetOnUI, WM_GETMINMAXINFO, WM_SIZING, and OnVisualPrefsChanged so rounding
// never diverges by 1-4px at 125%/150% DPI.
func mainSidebarPx(sideDIP int, collapsed bool, dpi uint32) int {
	if collapsed {
		sideDIP = collapsedRailDIP
	}
	px := scaleDIP(sideDIP, dpi)
	if px < 36 {
		px = 36
	}
	return px
}

func mainSashPx(dpi uint32) int {
	return max(4, scaleDIP(sashDIPWidth, dpi))
}

func mainRulerPx(prefs account.Preferences, dpi uint32) int {
	if !prefs.RulerEnabled {
		return 0
	}
	rH := scaleDIP(rulerDIPHeight, dpi)
	if rH < 18 {
		rH = 18
	}
	return rH
}

func mainEffectiveDockPx(prefs account.Preferences, availBodyH int, dpi uint32) int {
	dockDIP := PowerTableDockHeightDIP(prefs)
	if dockDIP <= 0 {
		return 0
	}
	dockPx := scaleDIP(dockDIP, dpi)
	if availBodyH > 0 {
		reservePx := scaleDIP(minMainGameStageHDIP, dpi) + mainRulerPx(prefs, dpi)
		maxDockPx := max(0, availBodyH-reservePx)
		if dockPx > maxDockPx {
			dockPx = maxDockPx
		}
	}
	return dockPx
}

func mainBottomExtraPx(prefs account.Preferences, availBodyH int, dpi uint32) int {
	return mainRulerPx(prefs, dpi) + mainEffectiveDockPx(prefs, availBodyH, dpi)
}

// mainLayoutDockPx computes the docked power-table height consistently for both geometry
// prediction and actual child layout. When noMarginWindowed is true, dockPx uses the monitor
// work-area cap (floored only so stage keeps >= 60px + ruler), avoiding vertical whitespace gaps
// on narrow/portrait high-DPI screens where width limits stage height below 240 DIP.
func mainLayoutDockPx(prefs account.Preferences, bodyH, workBodyH int, dpi uint32, noMarginWindowed bool) int {
	if noMarginWindowed {
		dockPx := mainEffectiveDockPx(prefs, workBodyH, dpi)
		rulerPx := mainRulerPx(prefs, dpi)
		if bodyH > 0 {
			maxAllowed := max(0, bodyH-rulerPx-60)
			if dockPx > maxAllowed {
				dockPx = maxAllowed
			}
		}
		return dockPx
	}
	return mainEffectiveDockPx(prefs, bodyH, dpi)
}

// mainWindowFrameMetrics captures all fixed pixel insets around the 5:3 Flash game stage
// inside the aggregated main window so exact zero-margin bounds satisfy:
//
//	winW = ncLeft + ncRight + sideAndSashPx + 5*k
//	winH = ncTop + ncBottom + topInsetPx + bottomExtraPx + 3*k
type mainWindowFrameMetrics struct {
	ncLeft        int
	ncTop         int
	ncRight       int
	ncBottom      int
	topInsetPx    int
	sideAndSashPx int
	bottomExtraPx int
	minGameW      int
	minGameH      int
	launchpad     bool
	collapsed     bool
}

func (m mainWindowFrameMetrics) fixedWidth() int {
	return m.ncLeft + m.ncRight + m.sideAndSashPx
}

func (m mainWindowFrameMetrics) fixedHeight() int {
	return m.ncTop + m.ncBottom + m.topInsetPx + m.bottomExtraPx
}

func (m mainWindowFrameMetrics) workBounds(work rect) (minLeft, minTop, maxRight, maxBottom, maxWinW, maxWinH int) {
	if work.Right <= work.Left || work.Bottom <= work.Top {
		return -1 << 20, -1 << 20, 1 << 20, 1 << 20, 1 << 20, 1 << 20
	}
	minLeft = int(work.Left) - m.ncLeft
	minTop = int(work.Top) - m.ncTop
	maxRight = int(work.Right) + m.ncRight
	maxBottom = int(work.Bottom) + m.ncBottom
	maxWinW = maxRight - minLeft
	maxWinH = maxBottom - minTop
	return
}

func (m mainWindowFrameMetrics) kBounds(work rect) (minK, maxK int) {
	_, _, _, _, maxWinW, maxWinH := m.workBounds(work)
	availW := maxWinW - m.fixedWidth()
	availH := maxWinH - m.fixedHeight()
	maxK = min(availW/5, availH/3)
	if maxK < 1 {
		maxK = 1
	}
	minKW := (max(5, m.minGameW) + 4) / 5
	minKH := (max(3, m.minGameH) + 2) / 3
	minK = max(1, max(minKW, minKH))
	if minK > maxK {
		minK = maxK
	}
	return minK, maxK
}

// computeMainMinTrackSize returns outer window minimum tracking width and height for WM_GETMINMAXINFO
// using the exact same geometry model and work-area fallback rules as WM_SIZING / kBounds.
func computeMainMinTrackSize(dpi uint32, work rect, noMargin bool, m mainWindowFrameMetrics, prefs account.Preferences) (minTrackW, minTrackH int) {
	_, _, _, _, maxWinW, maxWinH := m.workBounds(work)
	if m.launchpad {
		minCW := scaleDIP(minLaunchpadClientWDIP, dpi)
		minCH := m.topInsetPx + scaleDIP(minLaunchpadBodyHDIP, dpi)
		minTrackW = minCW + m.ncLeft + m.ncRight
		minTrackH = minCH + m.ncTop + m.ncBottom
	} else if noMargin {
		minK, _ := m.kBounds(work)
		minTrackW = m.fixedWidth() + 5*minK
		minTrackH = m.fixedHeight() + 3*minK
	} else {
		workBodyH := 0
		if work.Bottom > work.Top {
			workBodyH = int(work.Bottom-work.Top) - m.topInsetPx
		}
		minSideDIP := minSidebarDIP
		if m.collapsed {
			minSideDIP = collapsedRailDIP
		}
		minCW := scaleDIP(minSideDIP+sashDIPWidth+minMainGameStageWDIP, dpi)
		minCH := m.topInsetPx + scaleDIP(minMainGameStageHDIP, dpi) + mainBottomExtraPx(prefs, workBodyH, dpi)
		minTrackW = minCW + m.ncLeft + m.ncRight
		minTrackH = minCH + m.ncTop + m.ncBottom
	}
	if work.Right > work.Left && work.Bottom > work.Top {
		if minTrackW > maxWinW {
			minTrackW = maxWinW
		}
		if minTrackH > maxWinH {
			minTrackH = maxWinH
		}
	}
	if minTrackW < 100 {
		minTrackW = 100
	}
	if minTrackH < 100 {
		minTrackH = 100
	}
	return minTrackW, minTrackH
}

func clampRectToWorkBounds(rc rect, work rect, m mainWindowFrameMetrics) rect {
	if work.Right <= work.Left || work.Bottom <= work.Top {
		return rc
	}
	minLeft, minTop, maxRight, maxBottom, _, _ := m.workBounds(work)
	winW := int(rc.Right - rc.Left)
	winH := int(rc.Bottom - rc.Top)
	left := int(rc.Left)
	top := int(rc.Top)
	if left+winW > maxRight {
		left = maxRight - winW
	}
	if left < minLeft {
		left = minLeft
	}
	if top+winH > maxBottom {
		top = maxBottom - winH
	}
	if top < minTop {
		top = minTop
	}
	return rect{
		Left:   int32(left),
		Top:    int32(top),
		Right:  int32(left + winW),
		Bottom: int32(top + winH),
	}
}

// constrainSizingRectNoMargin enforces exact 5*k x 3*k game stage geometry during WM_SIZING
// in aggregated sidebar mode, computing anchor-aware maximum k for all 8 drag directions
// so neither corners nor edges can overflow the visible monitor work area.
func constrainSizingRectNoMargin(proposed, current, work rect, edge uintptr, m mainWindowFrameMetrics) rect {
	minLeft, minTop, maxRight, maxBottom, maxWinW, maxWinH := m.workBounds(work)
	minK, globalMaxK := m.kBounds(work)
	fixedW := m.fixedWidth()
	fixedH := m.fixedHeight()

	anchorRight := edge == wmszLeft || edge == wmszTopLeft || edge == wmszBottomLeft
	anchorBottom := edge == wmszTop || edge == wmszTopLeft || edge == wmszTopRight

	// Compute the maximum k reachable from the fixed anchor edge/corner without leaving the work area.
	edgeMaxK := globalMaxK
	if work.Right > work.Left && work.Bottom > work.Top {
		availWinW := maxWinW
		availWinH := maxWinH
		switch edge {
		case wmszLeft:
			availWinW = int(current.Right) - minLeft
		case wmszRight:
			availWinW = maxRight - int(current.Left)
		case wmszTop:
			availWinH = int(current.Bottom) - minTop
		case wmszBottom:
			availWinH = maxBottom - int(current.Top)
		case wmszTopLeft:
			availWinW = int(current.Right) - minLeft
			availWinH = int(current.Bottom) - minTop
		case wmszTopRight:
			availWinW = maxRight - int(current.Left)
			availWinH = int(current.Bottom) - minTop
		case wmszBottomLeft:
			availWinW = int(current.Right) - minLeft
			availWinH = maxBottom - int(current.Top)
		case wmszBottomRight:
			availWinW = maxRight - int(current.Left)
			availWinH = maxBottom - int(current.Top)
		}
		anchorMaxK := min((availWinW-fixedW)/5, (availWinH-fixedH)/3)
		if anchorMaxK < edgeMaxK {
			edgeMaxK = anchorMaxK
		}
		if edgeMaxK < minK {
			edgeMaxK = minK
		}
	}

	propW := int(proposed.Right - proposed.Left)
	propH := int(proposed.Bottom - proposed.Top)
	propGameW := propW - fixedW
	propGameH := propH - fixedH

	kFromW := (propGameW + 2) / 5
	kFromH := (propGameH + 1) / 3

	var k int
	switch edge {
	case wmszLeft, wmszRight:
		k = kFromW
	case wmszTop, wmszBottom:
		k = kFromH
	default:
		// Corner resize: orthogonal projection of (propGameW, propGameH) onto the 5:3 ray (5k, 3k).
		// Depends only on proposed dimensions rather than previous constrained current dimensions,
		// ensuring idempotent convergence with zero axis flip-flop oscillation.
		k = (5*propGameW + 3*propGameH + 17) / 34
	}
	if k < minK {
		k = minK
	}
	if k > edgeMaxK {
		k = edgeMaxK
	}

	winW := fixedW + 5*k
	winH := fixedH + 3*k

	var left, right, top, bottom int
	if anchorRight {
		right = int(current.Right)
		left = right - winW
	} else {
		left = int(current.Left)
		right = left + winW
	}
	if anchorBottom {
		bottom = int(current.Bottom)
		top = bottom - winH
	} else {
		top = int(current.Top)
		bottom = top + winH
	}

	// Unified final boundary verification across all 8 drag directions (handles perpendicular edge
	// growth as well as windows that started partly outside the monitor work area).
	if work.Right > work.Left && work.Bottom > work.Top {
		if right > maxRight {
			shift := right - maxRight
			left -= shift
			right -= shift
		}
		if left < minLeft {
			left = minLeft
			right = left + winW
		}
		if bottom > maxBottom {
			shift := bottom - maxBottom
			top -= shift
			bottom -= shift
		}
		if top < minTop {
			top = minTop
			bottom = top + winH
		}
	}

	return rect{
		Left:   int32(left),
		Top:    int32(top),
		Right:  int32(right),
		Bottom: int32(bottom),
	}
}

// computeLockedRectForK produces an exact zero-margin outer window rect for the desired stage
// unit k (where game pixels = 5k x 3k). If wantK <= 0, k is inferred from the current stage's
// maximal 5:3 fit so enabling the mode snaps tightly without jumping to an unrelated size.
func computeLockedRectForK(current, work rect, m mainWindowFrameMetrics, wantK int) rect {
	minK, maxK := m.kBounds(work)
	fixedW := m.fixedWidth()
	fixedH := m.fixedHeight()

	k := wantK
	if k <= 0 {
		curGameW := int(current.Right-current.Left) - fixedW
		curGameH := int(current.Bottom-current.Top) - fixedH
		k = min(curGameW/5, curGameH/3)
	}
	if k < minK {
		k = minK
	}
	if k > maxK {
		k = maxK
	}

	winW := fixedW + 5*k
	winH := fixedH + 3*k

	return clampRectToWorkBounds(rect{
		Left:   current.Left,
		Top:    current.Top,
		Right:  current.Left + int32(winW),
		Bottom: current.Top + int32(winH),
	}, work, m)
}

type sashDragNoMarginResult struct {
	sidebarDIP      int
	lastExpandedDIP int
	collapsed       bool
	winRect         rect
	stageK          int
}

// computeSashDragNoMargin computes the target sidebar state and zero-margin outer window rect
// purely from the initial drag snapshot (dragStartX, dragStartDIP, dragStartWinRect, dragStartK).
// Because dragStartX is never mutated, repeated pointer updates at the right screen edge are
// strictly idempotent with zero positive-feedback drift.
func computeSashDragNoMargin(
	curScreenX, dragStartX int32,
	dragStartDIP, prevLastExpandedDIP int,
	dragStartWinRect, work rect,
	dragStartK int,
	dpi uint32,
	base mainWindowFrameMetrics,
) sashDragNoMarginResult {
	deltaDIP := unscaleDIP(int(curScreenX-dragStartX), dpi)
	rawDIP := dragStartDIP + deltaDIP

	collapsed := false
	sideDIP := prevLastExpandedDIP
	if sideDIP < minSidebarDIP {
		sideDIP = 244
	}
	lastExpanded := sideDIP
	if rawDIP < snapCollapseDIP {
		collapsed = true
	} else {
		clamped := rawDIP
		if clamped < minSidebarDIP {
			clamped = minSidebarDIP
		} else if clamped > maxSidebarDIP {
			clamped = maxSidebarDIP
		}
		sideDIP = clamped
		lastExpanded = clamped
	}

	sashPx := mainSashPx(dpi)
	m := base
	m.sideAndSashPx = mainSidebarPx(sideDIP, collapsed, dpi) + sashPx

	minLeft, _, maxRight, _, _, _ := m.workBounds(work)
	minK, maxK := m.kBounds(work)

	k := dragStartK
	if k <= 0 {
		curGameW := int(dragStartWinRect.Right-dragStartWinRect.Left) - base.fixedWidth()
		curGameH := int(dragStartWinRect.Bottom-dragStartWinRect.Top) - base.fixedHeight()
		k = min(curGameW/5, curGameH/3)
	}
	if k < minK {
		k = minK
	}
	if k > maxK {
		k = maxK
	}

	left := int(dragStartWinRect.Left)
	top := int(dragStartWinRect.Top)

	if work.Right > work.Left && work.Bottom > work.Top {
		if left < minLeft {
			left = minLeft
		}
		availWinW := maxRight - left
		needWinW := m.fixedWidth() + 5*k
		if needWinW > availWinW {
			// Window has reached the right monitor boundary. Keep Left pinned so the sash stays
			// locked under the cursor: first reduce stage k down toward minK, then cap sidebar width.
			maxKAtRight := (availWinW - m.fixedWidth()) / 5
			if maxKAtRight >= minK {
				k = min(k, maxKAtRight)
			} else {
				k = minK
				if !collapsed {
					maxSidePx := availWinW - (m.ncLeft + m.ncRight + sashPx + 5*minK)
					if maxSidePx <= mainSidebarPx(minSidebarDIP, false, dpi) {
						sideDIP = minSidebarDIP
					} else {
						cappedDIP := unscaleDIP(maxSidePx, dpi)
						if cappedDIP < minSidebarDIP {
							cappedDIP = minSidebarDIP
						}
						if cappedDIP > maxSidebarDIP {
							cappedDIP = maxSidebarDIP
						}
						for cappedDIP > minSidebarDIP && mainSidebarPx(cappedDIP, false, dpi) > maxSidePx {
							cappedDIP--
						}
						sideDIP = cappedDIP
					}
					lastExpanded = sideDIP
					m.sideAndSashPx = mainSidebarPx(sideDIP, false, dpi) + sashPx
				}
			}
		}
	}

	winW := m.fixedWidth() + 5*k
	winH := m.fixedHeight() + 3*k
	finalRC := clampRectToWorkBounds(rect{
		Left:   int32(left),
		Top:    int32(top),
		Right:  int32(left + winW),
		Bottom: int32(top + winH),
	}, work, m)

	return sashDragNoMarginResult{
		sidebarDIP:      sideDIP,
		lastExpandedDIP: lastExpanded,
		collapsed:       collapsed,
		winRect:         finalRC,
		stageK:          k,
	}
}

func (w *Window) isNoMarginActiveOnUI() bool {
	if w == nil || w.mainHWND == 0 || w.launchpadMode || w.mgr == nil {
		return false
	}
	return w.mgr.Store().Preferences().LockStageAspect
}

func (w *Window) currentSideAndSashPxOnUI(dpi uint32) int {
	return mainSidebarPx(w.sidebarDIP, w.collapsed, dpi) + mainSashPx(dpi)
}

func (w *Window) currentWorkBodyHOnUI(dpi uint32) int {
	if w == nil || w.mainHWND == 0 {
		return 0
	}
	mi, ok := detachedMonitorInfo(w.mainHWND)
	if !ok || mi.RcWork.Bottom <= mi.RcWork.Top {
		return 0
	}
	return max(60, int(mi.RcWork.Bottom-mi.RcWork.Top)-mainTopInsetPx(dpi))
}

func (w *Window) currentBottomExtraPxOnUI(dpi uint32) int {
	if w.mgr == nil {
		return 0
	}
	prefs := w.mgr.EffectivePreferencesForActive()
	return mainBottomExtraPx(prefs, w.currentWorkBodyHOnUI(dpi), dpi)
}

func (w *Window) mainFrameMetricsOnUI() mainWindowFrameMetrics {
	dpi := getDPI(w.mainHWND)
	zoomed, _, _ := procIsZoomed.Call(w.mainHWND)
	ncL, ncT, ncR, ncB := mainNonClientInsets(w.mainHWND, dpi, zoomed != 0)
	return mainWindowFrameMetrics{
		ncLeft:        ncL,
		ncTop:         ncT,
		ncRight:       ncR,
		ncBottom:      ncB,
		topInsetPx:    mainTopInsetPx(dpi),
		sideAndSashPx: w.currentSideAndSashPxOnUI(dpi),
		bottomExtraPx: w.currentBottomExtraPxOnUI(dpi),
		minGameW:      scaleDIP(minMainGameStageWDIP, dpi),
		minGameH:      scaleDIP(minMainGameStageHDIP, dpi),
		launchpad:     w.launchpadMode,
		collapsed:     w.collapsed,
	}
}

func (w *Window) computeMinTrackSizeForWorkOnUI(dpi uint32, work rect) (int, int) {
	var prefs account.Preferences
	if w.mgr != nil {
		prefs = w.mgr.EffectivePreferencesForActive()
	}
	ncL, ncT, ncR, ncB := mainNonClientInsets(w.mainHWND, dpi, false)
	workBodyH := 0
	if work.Bottom > work.Top {
		workBodyH = max(60, int(work.Bottom-work.Top)-mainTopInsetPx(dpi))
	}
	m := mainWindowFrameMetrics{
		ncLeft:        ncL,
		ncTop:         ncT,
		ncRight:       ncR,
		ncBottom:      ncB,
		topInsetPx:    mainTopInsetPx(dpi),
		sideAndSashPx: w.currentSideAndSashPxOnUI(dpi),
		bottomExtraPx: mainBottomExtraPx(prefs, workBodyH, dpi),
		minGameW:      scaleDIP(minMainGameStageWDIP, dpi),
		minGameH:      scaleDIP(minMainGameStageHDIP, dpi),
		launchpad:     w.launchpadMode,
		collapsed:     w.collapsed,
	}
	return computeMainMinTrackSize(dpi, work, w.isNoMarginActiveOnUI(), m, prefs)
}

// ensureMinTrackBoundsOnUI expands a restored windowed main frame if a layout transition
// (e.g., expanding the sidebar or switching between launchpad and list mode) raises its
// strict minimum tracking size above the current outer bounds.
func (w *Window) ensureMinTrackBoundsOnUI() bool {
	if w == nil || w.mainHWND == 0 {
		return false
	}
	if zoomed, _, _ := procIsZoomed.Call(w.mainHWND); zoomed != 0 {
		return false
	}
	if iconic, _, _ := procIsIconic.Call(w.mainHWND); iconic != 0 {
		return false
	}
	dpi := getDPI(w.mainHWND)
	var work rect
	if mi, ok := detachedMonitorInfo(w.mainHWND); ok {
		work = mi.RcWork
	}
	minW, minH := w.computeMinTrackSizeForWorkOnUI(dpi, work)
	var cur rect
	procGetWindowRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&cur)))
	curW := int(cur.Right - cur.Left)
	curH := int(cur.Bottom - cur.Top)
	if curW >= minW && curH >= minH {
		return false
	}
	targetW := max(curW, minW)
	targetH := max(curH, minH)
	m := w.mainFrameMetricsOnUI()
	next := clampRectToWorkBounds(rect{
		Left:   cur.Left,
		Top:    cur.Top,
		Right:  cur.Left + int32(targetW),
		Bottom: cur.Top + int32(targetH),
	}, work, m)
	if next == cur {
		return false
	}
	procSetWindowPos.Call(
		w.mainHWND, 0,
		uintptr(next.Left), uintptr(next.Top),
		uintptr(next.Right-next.Left), uintptr(next.Bottom-next.Top),
		swpNoZOrder|swpNoActivate,
	)
	return true
}

// currentStageKOnUI returns the active 5:3 stage grid unit k captured from the last committed
// layout pass (using the ruler state that was actually laid out on screen, never the newly-saved
// preference before relayout).
func (w *Window) currentStageKOnUI() int {
	if w == nil || w.mainHWND == 0 {
		return 0
	}
	if w.lastStageK > 0 {
		return w.lastStageK
	}
	dpi := getDPI(w.mainHWND)
	w.layoutMu.RLock()
	sw, sh := w.stageW, w.stageH
	w.layoutMu.RUnlock()
	if sw <= 0 || sh <= 0 {
		return 0
	}
	gameRC, _, _ := ComputeStageAndRulerInWorkspace(sw, sh, dpi, w.lastRulerEnabled)
	gw := int(gameRC.Right - gameRC.Left)
	if gw <= 0 {
		return 0
	}
	return gw / 5
}

// needsNoMarginSnapOnUI reports whether the current windowed outer rect deviates from exact
// zero-margin 5:3 bounds (used to coalesce external WM_SIZE corrections without redundant SetWindowPos).
func (w *Window) needsNoMarginSnapOnUI() bool {
	if !w.isNoMarginActiveOnUI() {
		return false
	}
	if zoomed, _, _ := procIsZoomed.Call(w.mainHWND); zoomed != 0 {
		return false
	}
	if iconic, _, _ := procIsIconic.Call(w.mainHWND); iconic != 0 {
		return false
	}
	var cur rect
	procGetWindowRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&cur)))
	mi, _ := detachedMonitorInfo(w.mainHWND)
	m := w.mainFrameMetricsOnUI()
	return computeLockedRectForK(cur, mi.RcWork, m, 0) != cur
}

// snapWindowToNoMarginOnUI adjusts the outer main window rectangle to eliminate any left/right
// or top/bottom whitespace around the 5:3 stage. Reentrancy-guarded against recursive WM_SIZE.
func (w *Window) snapWindowToNoMarginOnUI(wantK int) int32 {
	if !w.isNoMarginActiveOnUI() || w.snappingNoMargin {
		return 0
	}
	if zoomed, _, _ := procIsZoomed.Call(w.mainHWND); zoomed != 0 {
		return 0
	}
	if iconic, _, _ := procIsIconic.Call(w.mainHWND); iconic != 0 {
		return 0
	}
	var cur rect
	procGetWindowRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&cur)))
	mi, _ := detachedMonitorInfo(w.mainHWND)
	m := w.mainFrameMetricsOnUI()
	next := computeLockedRectForK(cur, mi.RcWork, m, wantK)
	if next == cur {
		return 0
	}
	w.snappingNoMargin = true
	defer func() { w.snappingNoMargin = false }()
	procSetWindowPos.Call(
		w.mainHWND, 0,
		uintptr(next.Left), uintptr(next.Top),
		uintptr(next.Right-next.Left), uintptr(next.Bottom-next.Top),
		swpNoZOrder|swpNoActivate,
	)
	return next.Left - cur.Left
}

// handleMainSizingOnUI handles WM_SIZING when LockStageAspect is enabled in aggregated mode.
func (w *Window) handleMainSizingOnUI(edge, lParam uintptr) bool {
	if lParam == 0 || !w.isNoMarginActiveOnUI() {
		return false
	}
	if zoomed, _, _ := procIsZoomed.Call(w.mainHWND); zoomed != 0 {
		return false
	}
	proposed := (*rect)(*(*unsafe.Pointer)(unsafe.Pointer(&lParam)))
	var cur rect
	procGetWindowRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&cur)))
	mi, _ := detachedMonitorInfo(w.mainHWND)
	*proposed = constrainSizingRectNoMargin(*proposed, cur, mi.RcWork, edge, w.mainFrameMetricsOnUI())
	return true
}
