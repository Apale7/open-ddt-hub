//go:build windows

package shell

import "unsafe"

// detachedFrameMetrics captures the fixed physical-pixel chrome around a 5:3 game stage
// inside a detached game window (custom 24 DIP caption bar, 2 DIP left/right/bottom edges,
// optional bottom 0-10 distance ruler, and optional native bottom power-table dock).
//
// Because detachedDockRect caps dock height at min(dockPx, totalH/3), setting:
//
//	base(k) = barPx + edgePx + rulerPx + 3*k
//	dockH(k) = min(dockReqPx, base(k)/2)
//	winW(k) = 2*edgePx + 5*k
//	winH(k) = base(k) + dockH(k)
//
// satisfies floor(winH(k)/3) == base(k)/2 whenever dockReqPx > base(k)/2, guaranteeing
// 0px horizontal and 0px vertical whitespace for EVERY integer k >= 1 across all DPIs.
type detachedFrameMetrics struct {
	edgePx    int
	barPx     int
	rulerPx   int
	dockReqPx int
	minWinW   int
	minWinH   int
	hasRuler  bool
}

func makeDetachedFrameMetrics(dpi uint32, dockDIP int, rulerOn bool) detachedFrameMetrics {
	return detachedFrameMetrics{
		edgePx:    scaleDIP(detachedEdgeDIP, dpi),
		barPx:     scaleDIP(detachedCaptionDIP, dpi),
		rulerPx:   detachedRulerPx(dpi, rulerOn),
		dockReqPx: scaleDIP(max(0, dockDIP), dpi),
		minWinW:   scaleDIP(detachedMinWidthDIP, dpi),
		minWinH:   scaleDIP(detachedMinHeightDIP, dpi),
		hasRuler:  rulerOn,
	}
}

func (m detachedFrameMetrics) sizeForK(k int) (winW, winH int) {
	if k < 1 {
		k = 1
	}
	base := m.barPx + m.edgePx + m.rulerPx + 3*k
	dockH := min(m.dockReqPx, base/2)
	return 2*m.edgePx + 5*k, base + dockH
}

func (m detachedFrameMetrics) kBounds(work rect) (minK, maxK int) {
	maxWinW := 1 << 20
	maxWinH := 1 << 20
	if work.Right > work.Left && work.Bottom > work.Top {
		maxWinW = int(work.Right - work.Left)
		maxWinH = int(work.Bottom - work.Top)
	}

	// Find maxK via exact O(log K) binary search over monotonic sizeForK.
	lo, hi := 1, max(1, maxWinW/5+1)
	maxK = 1
	for lo <= hi {
		mid := (lo + hi) / 2
		w, h := m.sizeForK(mid)
		if w <= maxWinW && h <= maxWinH {
			maxK = mid
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}

	// Minimum k must satisfy outer detachedMinWidthDIP x detachedMinHeightDIP
	// (and 3*k >= 60 when ruler is shown so ComputeStageAndRulerInWorkspace keeps full ruler height).
	minK = 1
	if m.hasRuler && minK < 20 {
		minK = 20
	}
	for minK < maxK {
		w, h := m.sizeForK(minK)
		if w >= m.minWinW && h >= m.minWinH {
			break
		}
		minK++
	}
	if minK > maxK {
		minK = maxK
	}
	return minK, maxK
}

func (m detachedFrameMetrics) nearestKForHeight(propH, minK, maxK int) int {
	lo, hi := minK, maxK
	best := minK
	bestDiff := 1 << 30
	for lo <= hi {
		mid := (lo + hi) / 2
		_, h := m.sizeForK(mid)
		diff := absInt(h - propH)
		if diff < bestDiff || (diff == bestDiff && mid > best) {
			bestDiff = diff
			best = mid
		}
		if h < propH {
			lo = mid + 1
		} else if h > propH {
			hi = mid - 1
		} else {
			return mid
		}
	}
	return best
}

func clampDetachedRectToWork(rc, work rect) rect {
	if work.Right <= work.Left || work.Bottom <= work.Top {
		return rc
	}
	winW := int(rc.Right - rc.Left)
	winH := int(rc.Bottom - rc.Top)
	left := int(rc.Left)
	top := int(rc.Top)
	if left+winW > int(work.Right) {
		left = int(work.Right) - winW
	}
	if left < int(work.Left) {
		left = int(work.Left)
	}
	if top+winH > int(work.Bottom) {
		top = int(work.Bottom) - winH
	}
	if top < int(work.Top) {
		top = int(work.Top)
	}
	return rect{
		Left:   int32(left),
		Top:    int32(top),
		Right:  int32(left + winW),
		Bottom: int32(top + winH),
	}
}

func computeDetachedLockedRectForK(current, work rect, dpi uint32, dockDIP int, rulerOn bool, wantK int) rect {
	m := makeDetachedFrameMetrics(dpi, dockDIP, rulerOn)
	minK, maxK := m.kBounds(work)
	k := wantK
	if k <= 0 {
		curW := int(current.Right - current.Left)
		curH := int(current.Bottom - current.Top)
		g, _, _ := detachedStageAndRulerRect(curW, curH, dpi, dockDIP, rulerOn)
		if gw := int(g.Right - g.Left); gw > 0 {
			k = gw / 5
		}
	}
	if k < minK {
		k = minK
	}
	if k > maxK {
		k = maxK
	}
	winW, winH := m.sizeForK(k)
	return clampDetachedRectToWork(rect{
		Left:   current.Left,
		Top:    current.Top,
		Right:  current.Left + int32(winW),
		Bottom: current.Top + int32(winH),
	}, work)
}

func constrainDetachedSizingRectNoMargin(proposed, current, work rect, edge uintptr, dpi uint32, dockDIP int, rulerOn bool) rect {
	m := makeDetachedFrameMetrics(dpi, dockDIP, rulerOn)
	minK, edgeMaxK := m.kBounds(work)

	anchorRight := edge == wmszLeft || edge == wmszTopLeft || edge == wmszBottomLeft
	anchorBottom := edge == wmszTop || edge == wmszTopLeft || edge == wmszTopRight

	if work.Right > work.Left && work.Bottom > work.Top {
		availW := int(work.Right - work.Left)
		availH := int(work.Bottom - work.Top)
		switch edge {
		case wmszLeft:
			availW = int(current.Right - work.Left)
		case wmszRight:
			availW = int(work.Right - current.Left)
		case wmszTop:
			availH = int(current.Bottom - work.Top)
		case wmszBottom:
			availH = int(work.Bottom - current.Top)
		case wmszTopLeft:
			availW = int(current.Right - work.Left)
			availH = int(current.Bottom - work.Top)
		case wmszTopRight:
			availW = int(work.Right - current.Left)
			availH = int(current.Bottom - work.Top)
		case wmszBottomLeft:
			availW = int(current.Right - work.Left)
			availH = int(work.Bottom - current.Top)
		case wmszBottomRight:
			availW = int(work.Right - current.Left)
			availH = int(work.Bottom - current.Top)
		}
		_, anchorMaxK := m.kBounds(rect{Left: 0, Top: 0, Right: int32(max(1, availW)), Bottom: int32(max(1, availH))})
		if anchorMaxK < edgeMaxK {
			edgeMaxK = anchorMaxK
		}
		if edgeMaxK < minK {
			edgeMaxK = minK
		}
	}

	propW := int(proposed.Right - proposed.Left)
	propH := int(proposed.Bottom - proposed.Top)
	kFromW := (propW - 2*m.edgePx + 2) / 5
	kFromH := m.nearestKForHeight(propH, minK, edgeMaxK)

	var k int
	switch edge {
	case wmszLeft, wmszRight:
		k = kFromW
	case wmszTop, wmszBottom:
		k = kFromH
	default:
		// Corner resize: orthogonal projection onto the 5:3 ray using proposed game dimensions.
		propGameW := propW - 2*m.edgePx
		estDockH := int(detachedDockRect(max(1, propW), max(1, propH), dpi, dockDIP).Bottom - detachedDockRect(max(1, propW), max(1, propH), dpi, dockDIP).Top)
		propGameH := propH - m.barPx - m.edgePx - m.rulerPx - estDockH
		k = (5*propGameW + 3*propGameH + 17) / 34
	}
	if k < minK {
		k = minK
	}
	if k > edgeMaxK {
		k = edgeMaxK
	}

	winW, winH := m.sizeForK(k)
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

	return clampDetachedRectToWork(rect{
		Left:   int32(left),
		Top:    int32(top),
		Right:  int32(right),
		Bottom: int32(bottom),
	}, work)
}

func (f *detachedFrame) showNoMargin() bool {
	return f != nil && f.noMargin && !f.title.browser
}

func (f *detachedFrame) currentStageK() int {
	if f == nil || f.hwnd == 0 {
		return 0
	}
	if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic == 0 {
		var rc rect
		if ok, _, _ := procGetClientRect.Call(f.hwnd, uintptr(unsafe.Pointer(&rc))); ok != 0 && rc.Right > 0 && rc.Bottom > 0 {
			g, _, _ := detachedStageAndRulerRect(int(rc.Right), int(rc.Bottom), getDPI(f.hwnd), f.dockDIP, f.showRuler())
			if gw := int(g.Right - g.Left); gw > 0 {
				k := gw / 5
				f.lastStageK = k
				return k
			}
		}
	}
	return f.lastStageK
}

func (f *detachedFrame) minTrackSize(dpi uint32, work rect) point {
	if f != nil && f.showNoMargin() {
		m := makeDetachedFrameMetrics(dpi, f.dockDIP, f.showRuler())
		minK, _ := m.kBounds(work)
		w, h := m.sizeForK(minK)
		return point{X: int32(w), Y: int32(h)}
	}
	return point{
		X: int32(scaleDIP(detachedMinWidthDIP, dpi)),
		Y: int32(scaleDIP(detachedMinHeightDIP, dpi)),
	}
}

func (f *detachedFrame) needsNoMarginSnap() bool {
	if !f.showNoMargin() || f.hwnd == 0 || f.snappingNoMargin {
		return false
	}
	if zoomed, _, _ := procIsZoomed.Call(f.hwnd); zoomed != 0 {
		return false
	}
	if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic != 0 {
		return false
	}
	var cur rect
	if ok, _, _ := procGetWindowRect.Call(f.hwnd, uintptr(unsafe.Pointer(&cur))); ok == 0 {
		return false
	}
	mi, _ := detachedMonitorInfo(f.hwnd)
	return computeDetachedLockedRectForK(cur, mi.RcWork, getDPI(f.hwnd), f.dockDIP, f.showRuler(), 0) != cur
}

func (f *detachedFrame) snapToNoMargin(wantK int) bool {
	if !f.showNoMargin() || f.hwnd == 0 || f.snappingNoMargin {
		return false
	}
	if zoomed, _, _ := procIsZoomed.Call(f.hwnd); zoomed != 0 {
		return false
	}
	if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic != 0 {
		return false
	}
	var cur rect
	if ok, _, _ := procGetWindowRect.Call(f.hwnd, uintptr(unsafe.Pointer(&cur))); ok == 0 {
		return false
	}
	mi, _ := detachedMonitorInfo(f.hwnd)
	next := computeDetachedLockedRectForK(cur, mi.RcWork, getDPI(f.hwnd), f.dockDIP, f.showRuler(), wantK)
	if next == cur {
		return false
	}
	f.snappingNoMargin = true
	defer func() { f.snappingNoMargin = false }()
	procSetWindowPos.Call(
		f.hwnd, 0,
		uintptr(next.Left), uintptr(next.Top),
		uintptr(next.Right-next.Left), uintptr(next.Bottom-next.Top),
		swpNoZOrder|swpNoActivate,
	)
	return true
}

func (f *detachedFrame) handleSizing(edge, lp uintptr) bool {
	if lp == 0 || !f.showNoMargin() || f.hwnd == 0 {
		return false
	}
	if zoomed, _, _ := procIsZoomed.Call(f.hwnd); zoomed != 0 {
		return false
	}
	proposed := (*rect)(*(*unsafe.Pointer)(unsafe.Pointer(&lp)))
	var cur rect
	procGetWindowRect.Call(f.hwnd, uintptr(unsafe.Pointer(&cur)))
	mi, _ := detachedMonitorInfo(f.hwnd)
	*proposed = constrainDetachedSizingRectNoMargin(*proposed, cur, mi.RcWork, edge, getDPI(f.hwnd), f.dockDIP, f.showRuler())
	return true
}
