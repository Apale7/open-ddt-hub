//go:build windows

package shell

import (
	"testing"

	"ddt-hub/internal/account"
)

func TestConstrainSizingRectNoMarginProducesZeroWhitespace(t *testing.T) {
	work := rect{0, 0, 1920, 1040}
	m := mainWindowFrameMetrics{
		ncLeft:        7,
		ncTop:         0,
		ncRight:       7,
		ncBottom:      7,
		topInsetPx:    26,
		sideAndSashPx: 249, // 244 sidebar + 5 sash
		bottomExtraPx: 28,  // ruler enabled
		minGameW:      1000,
		minGameH:      600,
	}
	cur := computeLockedRectForK(rect{100, 80, 1500, 900}, work, m, 250) // 1250x750 game

	edges := []uintptr{
		wmszLeft, wmszRight, wmszTop, wmszBottom,
		wmszTopLeft, wmszTopRight, wmszBottomLeft, wmszBottomRight,
	}
	for _, edge := range edges {
		prop := cur
		switch edge {
		case wmszLeft:
			prop.Left -= 137
		case wmszRight:
			prop.Right += 143
		case wmszTop:
			prop.Top -= 77
		case wmszBottom:
			prop.Bottom += 83
		case wmszTopLeft:
			prop.Left -= 91
			prop.Top -= 33
		case wmszTopRight:
			prop.Right += 60
			prop.Top -= 115
		case wmszBottomLeft:
			prop.Left -= 111
			prop.Bottom += 40
		case wmszBottomRight:
			prop.Right += 129
			prop.Bottom += 95
		}
		got := constrainSizingRectNoMargin(prop, cur, work, edge, m)
		clientW := int(got.Right-got.Left) - m.ncLeft - m.ncRight
		clientH := int(got.Bottom-got.Top) - m.ncTop - m.ncBottom
		stageW := clientW - m.sideAndSashPx
		stageH := clientH - m.topInsetPx
		gameRC, _, hasRuler := ComputeStageAndRulerInWorkspace(stageW, stageH, 96, true)
		if !hasRuler {
			t.Fatalf("edge %d: expected ruler", edge)
		}
		if gameRC.Left != 0 || gameRC.Right != int32(stageW) || gameRC.Top != 0 || int(gameRC.Bottom)+28 != stageH {
			t.Fatalf("edge %d: whitespace left around stage! stage=%dx%d gameRC=%+v", edge, stageW, stageH, gameRC)
		}
		gw, gh := int(gameRC.Right-gameRC.Left), int(gameRC.Bottom-gameRC.Top)
		if gw*3 != gh*5 || gw < m.minGameW || gh < m.minGameH {
			t.Fatalf("edge %d: invalid 5:3 stage %dx%d", edge, gw, gh)
		}
	}
}

// P1-05 regression: all 8 drag directions across 100%/125%/150%/200% DPI from arbitrary non-zero
// window anchors (including the exact Left=400, Top=200 case) must NEVER overflow the monitor work area.
func TestConstrainSizingRectAll8EdgesAllDPIsNeverOverflowWorkArea(t *testing.T) {
	dpis := []uint32{96, 120, 144, 192}
	edges := []uintptr{
		wmszLeft, wmszRight, wmszTop, wmszBottom,
		wmszTopLeft, wmszTopRight, wmszBottomLeft, wmszBottomRight,
	}
	works := []rect{
		{0, 0, 1920, 1040},
		{0, 0, 2560, 1400},
		{0, 0, 3840, 2100},
	}

	for _, dpi := range dpis {
		for _, work := range works {
			ncL, ncT, ncR, ncB := mainNonClientInsets(0, dpi, false)
			prefs := account.Preferences{RulerEnabled: true}
			m := mainWindowFrameMetrics{
				ncLeft:        ncL,
				ncTop:         ncT,
				ncRight:       ncR,
				ncBottom:      ncB,
				topInsetPx:    mainTopInsetPx(dpi),
				sideAndSashPx: mainSidebarPx(244, false, dpi) + mainSashPx(dpi),
				bottomExtraPx: mainBottomExtraPx(prefs, int(work.Bottom-work.Top)-mainTopInsetPx(dpi), dpi),
				minGameW:      scaleDIP(1000, dpi),
				minGameH:      scaleDIP(600, dpi),
			}
			minLeft, minTop, maxRight, maxBottom, _, _ := m.workBounds(work)
			minK, maxK := m.kBounds(work)
			startK := min(maxK, max(minK, scaleDIP(1000, dpi)/5))

			anchors := [][2]int32{
				{0, 0},
				{400, 200},
				{int32(max(0, int(work.Right)-m.fixedWidth()-5*startK-40)), 180},
			}
			for _, a := range anchors {
				cur := computeLockedRectForK(rect{a[0], a[1], a[0] + 100, a[1] + 100}, work, m, startK)
				for _, edge := range edges {
					// Aggressively drag outward by 500px in every direction.
					prop := cur
					switch edge {
					case wmszLeft:
						prop.Left -= 500
					case wmszRight:
						prop.Right += 500
					case wmszTop:
						prop.Top -= 500
					case wmszBottom:
						prop.Bottom += 500
					case wmszTopLeft:
						prop.Left -= 500
						prop.Top -= 500
					case wmszTopRight:
						prop.Right += 500
						prop.Top -= 500
					case wmszBottomLeft:
						prop.Left -= 500
						prop.Bottom += 500
					case wmszBottomRight:
						// Exact P1-05 repro: drag downward by 200px while keeping right unchanged.
						prop.Bottom += 500
					}
					got := constrainSizingRectNoMargin(prop, cur, work, edge, m)
					if int(got.Left) < minLeft || int(got.Right) > maxRight || int(got.Top) < minTop || int(got.Bottom) > maxBottom {
						t.Fatalf("dpi=%d work=%+v edge=%d cur=%+v -> overflowed work bounds [%d..%d, %d..%d]: got=%+v",
							dpi, work, edge, cur, minLeft, maxRight, minTop, maxBottom, got)
					}
					clientW := int(got.Right-got.Left) - m.ncLeft - m.ncRight
					clientH := int(got.Bottom-got.Top) - m.ncTop - m.ncBottom
					stageW := clientW - m.sideAndSashPx
					stageH := clientH - m.topInsetPx
					gameRC, _, _ := ComputeStageAndRulerInWorkspace(stageW, stageH, dpi, true)
					if gameRC.Left != 0 || int(gameRC.Right) != stageW || gameRC.Top != 0 || int(gameRC.Bottom)+mainRulerPx(prefs, dpi) != stageH {
						t.Fatalf("dpi=%d edge=%d left whitespace: stage=%dx%d gameRC=%+v", dpi, edge, stageW, stageH, gameRC)
					}
				}
			}
		}
	}
}

// P1-08 regression: 100%/125%/150%/200% DPI with odd sidebar DIP (245) + ruler + dock MUST yield 0x0 whitespace.
func TestPresetAndLayoutRoundingZeroWhitespaceAcrossDPIs(t *testing.T) {
	work := rect{0, 0, 3840, 2100}
	prefs := account.Preferences{RulerEnabled: true, PowerTableEnabled: true, PowerTableMode: "dock"}
	for _, dpi := range []uint32{96, 120, 144, 192} {
		ncL, ncT, ncR, ncB := mainNonClientInsets(0, dpi, false)
		topPx := mainTopInsetPx(dpi)
		sidePx := mainSidebarPx(245, false, dpi)
		sashPx := mainSashPx(dpi)
		workBodyH := int(work.Bottom-work.Top) - topPx
		dockPx := mainEffectiveDockPx(prefs, workBodyH, dpi)
		rulerPx := mainRulerPx(prefs, dpi)

		m := mainWindowFrameMetrics{
			ncLeft:        ncL,
			ncTop:         ncT,
			ncRight:       ncR,
			ncBottom:      ncB,
			topInsetPx:    topPx,
			sideAndSashPx: sidePx + sashPx,
			bottomExtraPx: rulerPx + dockPx,
			minGameW:      scaleDIP(1000, dpi),
			minGameH:      scaleDIP(600, dpi),
		}
		wantK := min(scaleDIP(1000, dpi)/5, scaleDIP(600, dpi)/3)
		outer := computeLockedRectForK(rect{100, 100, 200, 200}, work, m, wantK)

		// Simulate exact layoutChildrenOnUI pixel computation.
		cw := int(outer.Right-outer.Left) - ncL - ncR
		ch := int(outer.Bottom-outer.Top) - ncT - ncB
		bodyH := ch - topPx
		actualDockPx := mainEffectiveDockPx(prefs, bodyH, dpi)
		stageW := cw - (sidePx + sashPx)
		stageH := bodyH - actualDockPx
		gameRC, _, hasRuler := ComputeStageAndRulerInWorkspace(stageW, stageH, dpi, true)
		if !hasRuler {
			t.Fatalf("dpi=%d expected ruler", dpi)
		}
		if gameRC.Left != 0 || int(gameRC.Right) != stageW || gameRC.Top != 0 || int(gameRC.Bottom)+rulerPx != stageH {
			t.Fatalf("dpi=%d rounding whitespace! stage=%dx%d gameRC=%+v rulerPx=%d dockPx=%d/%d",
				dpi, stageW, stageH, gameRC, rulerPx, dockPx, actualDockPx)
		}
	}
}

// P1-06 regression: dragging sash at right screen edge with constant mouse screen X must be
// strictly idempotent (zero cumulative positive feedback drift, zero work-area overflow).
func TestSashDragRightEdgeIdempotentNoPositiveFeedback(t *testing.T) {
	work := rect{0, 0, 1920, 1040}
	const dpi uint32 = 96
	ncL, ncT, ncR, ncB := mainNonClientInsets(0, dpi, false)
	base := mainWindowFrameMetrics{
		ncLeft:        ncL,
		ncTop:         ncT,
		ncRight:       ncR,
		ncBottom:      ncB,
		topInsetPx:    mainTopInsetPx(dpi),
		sideAndSashPx: mainSidebarPx(244, false, dpi) + mainSashPx(dpi),
		bottomExtraPx: 0,
		minGameW:      1000,
		minGameH:      600,
	}
	// Place window flush against the right edge of the 1920x1040 work area with k=250 (1250x750 game).
	start := computeLockedRectForK(rect{600, 100, 600, 100}, work, base, 250)
	if int(start.Right) != int(work.Right)+ncR {
		t.Fatalf("expected start window flush right, got %+v", start)
	}
	dragStartX := start.Left + int32(ncL) + int32(mainSidebarPx(244, false, dpi))
	mouseX := dragStartX + 10 // user drags right 10px and holds pointer still

	first := computeSashDragNoMargin(mouseX, dragStartX, 244, 244, start, work, 250, dpi, base)
	if int(first.winRect.Right) > int(work.Right)+ncR {
		t.Fatalf("sash drag overflowed right edge: %+v", first.winRect)
	}
	if first.sidebarDIP != 254 {
		t.Fatalf("expected sidebarDIP=254 on +10px drag, got %d", first.sidebarDIP)
	}
	for i := 0; i < 20; i++ {
		again := computeSashDragNoMargin(mouseX, dragStartX, 244, first.lastExpandedDIP, start, work, 250, dpi, base)
		if again != first {
			t.Fatalf("iteration %d drifted! first=%+v again=%+v", i, first, again)
		}
	}
}

// P1-07 regression: toggling 28px ruler with saved lastStageK=250 must expand outer height and
// preserve 1250x750 game resolution instead of shrinking to 1200x720.
func TestRulerTogglePreservesPriorStageK(t *testing.T) {
	work := rect{0, 0, 1920, 1040}
	noRuler := mainWindowFrameMetrics{
		ncLeft: 7, ncTop: 0, ncRight: 7, ncBottom: 7,
		topInsetPx: 26, sideAndSashPx: 249, bottomExtraPx: 0,
		minGameW: 1000, minGameH: 600,
	}
	withRuler := noRuler
	withRuler.bottomExtraPx = 28

	before := computeLockedRectForK(rect{100, 80, 100, 80}, work, noRuler, 250)
	// Simulate Window.lastStageK = 250 captured BEFORE RulerEnabled flipped.
	w := &Window{mainHWND: 1, lastStageK: 250}
	keepK := w.currentStageKOnUI()
	if keepK != 250 {
		t.Fatalf("expected captured lastStageK=250, got %d", keepK)
	}
	after := computeLockedRectForK(before, work, withRuler, keepK)
	if int(after.Right-after.Left) != int(before.Right-before.Left) {
		t.Fatalf("toggling ruler changed width! before=%+v after=%+v", before, after)
	}
	if int(after.Bottom-after.Top)-int(before.Bottom-before.Top) != 28 {
		t.Fatalf("expected outer height to grow by +28px, before=%+v after=%+v", before, after)
	}
}

// P1-11 regression: WM_GETMINMAXINFO min track size must match kBounds and never exceed monitor
// work area on 1920x1080 @ 200% DPI (while also accounting for docked power table).
func TestMinTrackSizeMatchesKBoundsOnHighDPISmallScreen(t *testing.T) {
	work := rect{0, 0, 1920, 1040}
	const dpi uint32 = 192
	ncL, ncT, ncR, ncB := mainNonClientInsets(0, dpi, false)
	prefs := account.Preferences{RulerEnabled: true, PowerTableEnabled: true, PowerTableMode: "dock"}
	workBodyH := int(work.Bottom-work.Top) - mainTopInsetPx(dpi)
	m := mainWindowFrameMetrics{
		ncLeft:        ncL,
		ncTop:         ncT,
		ncRight:       ncR,
		ncBottom:      ncB,
		topInsetPx:    mainTopInsetPx(dpi),
		sideAndSashPx: mainSidebarPx(244, false, dpi) + mainSashPx(dpi),
		bottomExtraPx: mainBottomExtraPx(prefs, workBodyH, dpi),
		minGameW:      scaleDIP(1000, dpi),
		minGameH:      scaleDIP(600, dpi),
	}
	_, _, _, _, maxWinW, maxWinH := m.workBounds(work)
	minW, minH := computeMainMinTrackSize(dpi, work, true, m, prefs)
	if minW > maxWinW || minH > maxWinH {
		t.Fatalf("minTrackSize (%dx%d) exceeded work bounds (%dx%d) at 200%% DPI!", minW, minH, maxWinW, maxWinH)
	}
	minK, _ := m.kBounds(work)
	if minW != m.fixedWidth()+5*minK || minH != m.fixedHeight()+3*minK {
		t.Fatalf("minTrackSize (%dx%d) disagrees with kBounds minK=%d (%dx%d)",
			minW, minH, minK, m.fixedWidth()+5*minK, m.fixedHeight()+3*minK)
	}
}

func TestComputeLockedRectSidebarToggleKeepsGameResolutionAndStaysInWorkArea(t *testing.T) {
	work := rect{0, 0, 1920, 1040}
	expanded := mainWindowFrameMetrics{
		ncLeft: 7, ncTop: 0, ncRight: 7, ncBottom: 7,
		topInsetPx: 26, sideAndSashPx: 249, bottomExtraPx: 0,
		minGameW: 1000, minGameH: 600,
	}
	collapsed := expanded
	collapsed.sideAndSashPx = 59 // 54 rail + 5 sash

	// Start with exact 1250x750 game (k=250) near right edge of monitor.
	start := computeLockedRectForK(rect{300, 100, 300, 100}, work, expanded, 250)
	if int(start.Right-start.Left) != 7+7+249+1250 || int(start.Bottom-start.Top) != 7+26+750 {
		t.Fatalf("unexpected expanded rect: %+v", start)
	}

	// Collapse sidebar: game stays 1250x750, outer width shrinks by 190px, outer height unchanged!
	afterCollapse := computeLockedRectForK(start, work, collapsed, 250)
	if int(afterCollapse.Bottom-afterCollapse.Top) != int(start.Bottom-start.Top) {
		t.Fatalf("height changed on collapse: %+v -> %+v", start, afterCollapse)
	}
	if int(start.Right-start.Left)-int(afterCollapse.Right-afterCollapse.Left) != 190 {
		t.Fatalf("width delta != 190: %+v -> %+v", start, afterCollapse)
	}

	// Move collapsed window flush against right monitor edge, then expand: must shift left cleanly instead of overflowing!
	flushRight := rect{
		Left:   work.Right + int32(collapsed.ncRight) - (afterCollapse.Right - afterCollapse.Left),
		Top:    100,
		Right:  work.Right + int32(collapsed.ncRight),
		Bottom: 100 + (afterCollapse.Bottom - afterCollapse.Top),
	}
	afterExpand := computeLockedRectForK(flushRight, work, expanded, 250)
	if int(afterExpand.Right) > int(work.Right)+expanded.ncRight {
		t.Fatalf("expanded window overflowed right work edge: %+v", afterExpand)
	}
	if int(afterExpand.Left) >= int(flushRight.Left) {
		t.Fatalf("expected window to shift left to stay on-screen: %+v -> %+v", flushRight, afterExpand)
	}
	stageW := int(afterExpand.Right-afterExpand.Left) - expanded.ncLeft - expanded.ncRight - expanded.sideAndSashPx
	stageH := int(afterExpand.Bottom-afterExpand.Top) - expanded.ncBottom - expanded.topInsetPx
	if stageW != 1250 || stageH != 750 {
		t.Fatalf("stage size changed unexpectedly: %dx%d", stageW, stageH)
	}
}

func TestComputeLockedRectBottomDockClampsWidthWhenScreenHeightSaturated(t *testing.T) {
	// Laptop 1536x816 work area; start with tall game then enable 200px bottom power dock.
	work := rect{0, 0, 1536, 816}
	withoutDock := mainWindowFrameMetrics{
		ncLeft: 7, ncTop: 0, ncRight: 7, ncBottom: 7,
		topInsetPx: 26, sideAndSashPx: 249, bottomExtraPx: 0,
		minGameW: 1000, minGameH: 600,
	}
	withDock := withoutDock
	withDock.bottomExtraPx = 193

	big := computeLockedRectForK(rect{20, 10, 20, 10}, work, withoutDock, 250) // 1250x750
	shrunk := computeLockedRectForK(big, work, withDock, 250)

	clientW := int(shrunk.Right-shrunk.Left) - withDock.ncLeft - withDock.ncRight
	clientH := int(shrunk.Bottom-shrunk.Top) - withDock.ncTop - withDock.ncBottom
	if int(shrunk.Bottom) > int(work.Bottom)+withDock.ncBottom {
		t.Fatalf("overflowed monitor bottom: %+v", shrunk)
	}
	stageW := clientW - withDock.sideAndSashPx
	stageH := clientH - withDock.topInsetPx - withDock.bottomExtraPx
	gameRC, _, _ := ComputeStageAndRulerInWorkspace(stageW, stageH, 96, false)
	if gameRC.Left != 0 || gameRC.Top != 0 || int(gameRC.Right) != stageW || int(gameRC.Bottom) != stageH {
		t.Fatalf("left whitespace after height saturation! stage=%dx%d gameRC=%+v", stageW, stageH, gameRC)
	}
}

// R2-P1-08 regression: corner WM_SIZING with fixed proposed rect fed back repeatedly must converge
// in 1 step with zero axis flip-flop oscillation across all 4 corners and 4 DPIs.
func TestConstrainSizingRectCornerIdempotentNoOscillation(t *testing.T) {
	work := rect{0, 0, 3840, 2100}
	corners := []uintptr{wmszTopLeft, wmszTopRight, wmszBottomLeft, wmszBottomRight}
	for _, dpi := range []uint32{96, 120, 144, 192} {
		ncL, ncT, ncR, ncB := mainNonClientInsets(0, dpi, false)
		m := mainWindowFrameMetrics{
			ncLeft: ncL, ncTop: ncT, ncRight: ncR, ncBottom: ncB,
			topInsetPx: mainTopInsetPx(dpi), sideAndSashPx: mainSidebarPx(244, false, dpi) + mainSashPx(dpi),
			minGameW: scaleDIP(1000, dpi), minGameH: scaleDIP(600, dpi),
		}
		start := computeLockedRectForK(rect{400, 200, 400, 200}, work, m, scaleDIP(1250, dpi)/5)
		for _, edge := range corners {
			prop := start
			switch edge {
			case wmszTopLeft:
				prop.Left -= 100
			case wmszTopRight:
				prop.Right += 100
			case wmszBottomLeft:
				prop.Left -= 100
			case wmszBottomRight:
				prop.Right += 100
			}
			r1 := constrainSizingRectNoMargin(prop, start, work, edge, m)
			r2 := constrainSizingRectNoMargin(prop, r1, work, edge, m)
			r3 := constrainSizingRectNoMargin(prop, r2, work, edge, m)
			if r1 != r2 || r2 != r3 {
				t.Fatalf("dpi=%d edge=%d corner resize oscillated! r1=%+v r2=%+v r3=%+v", dpi, edge, r1, r2, r3)
			}
		}
	}
}

// R2-P1-07 regression: narrow, small, and portrait 200% DPI screens with wide sidebar + multi-row
// docked power table must agree on predicted vs actual dockPx with 0px vertical whitespace.
func TestHighDPINarrowAndPortraitDockHeightZeroWhitespace(t *testing.T) {
	const dpi uint32 = 192
	ncL, ncT, ncR, ncB := mainNonClientInsets(0, dpi, false)
	topPx := mainTopInsetPx(dpi)
	prefs := account.Preferences{
		LockStageAspect:   true,
		PowerTableEnabled: true,
		PowerTableMode:    "dock",
		PowerTableMethods: []string{"m1", "m2", "m3", "m4", "m5", "m6", "m7", "m8", "m9", "m10"},
		SidebarWidth:      380,
		RulerEnabled:      false,
	}
	sideAndSash := mainSidebarPx(380, false, dpi) + mainSashPx(dpi)

	works := []rect{
		{0, 0, 1920, 1040},
		{0, 0, 1366, 728},
		{0, 0, 1280, 984},
		{0, 0, 1080, 1840},
	}
	for _, work := range works {
		workBodyH := int(work.Bottom-work.Top) - topPx
		predDock := mainEffectiveDockPx(prefs, workBodyH, dpi)
		m := mainWindowFrameMetrics{
			ncLeft: ncL, ncTop: ncT, ncRight: ncR, ncBottom: ncB,
			topInsetPx: topPx, sideAndSashPx: sideAndSash, bottomExtraPx: predDock,
			minGameW: scaleDIP(1000, dpi), minGameH: scaleDIP(600, dpi),
		}
		outer := computeLockedRectForK(rect{0, 0, 100, 100}, work, m, 0)
		cw := int(outer.Right-outer.Left) - ncL - ncR
		ch := int(outer.Bottom-outer.Top) - ncT - ncB
		bodyH := ch - topPx
		actualDock := mainLayoutDockPx(prefs, bodyH, workBodyH, dpi, true)
		if actualDock != predDock {
			t.Fatalf("work=%+v: dock mismatch pred=%d actual=%d (bodyH=%d)", work, predDock, actualDock, bodyH)
		}
		stageW := cw - sideAndSash
		stageH := bodyH - actualDock
		gameRC, _, _ := ComputeStageAndRulerInWorkspace(stageW, stageH, dpi, false)
		if gameRC.Left != 0 || int(gameRC.Right) != stageW || gameRC.Top != 0 || int(gameRC.Bottom) != stageH {
			t.Fatalf("work=%+v: leftover whitespace! stage=%dx%d gameRC=%+v", work, stageW, stageH, gameRC)
		}
	}
}

func TestMainMinTrackSizeCompactAcrossModesAndDPIs(t *testing.T) {
	work := rect{0, 0, 2560, 1400}
	for _, dpi := range []uint32{96, 120, 144, 192} {
		ncL, ncT, ncR, ncB := mainNonClientInsets(0, dpi, false)
		topPx := mainTopInsetPx(dpi)
		workBodyH := int(work.Bottom-work.Top) - topPx

		// 1. Launchpad (grid) mode: compact 360x320 body DIP regardless of ruler/power-dock settings.
		lpPrefs := account.Preferences{HomeLayout: "launchpad", RulerEnabled: true, PowerTableEnabled: true, PowerTableMode: "dock"}
		lpMetrics := mainWindowFrameMetrics{
			ncLeft: ncL, ncTop: ncT, ncRight: ncR, ncBottom: ncB,
			topInsetPx: topPx, launchpad: true,
		}
		lpW, lpH := computeMainMinTrackSize(dpi, work, false, lpMetrics, lpPrefs)
		wantLPW := scaleDIP(minLaunchpadClientWDIP, dpi) + ncL + ncR
		wantLPH := topPx + scaleDIP(minLaunchpadBodyHDIP, dpi) + ncT + ncB
		if lpW != wantLPW || lpH != wantLPH {
			t.Fatalf("dpi=%d launchpad minTrack=%dx%d, want %dx%d", dpi, lpW, lpH, wantLPW, wantLPH)
		}

		// 2. List mode (free resize): collapsed allows 54+5+320 = 379 DIP; expanded reserves 175+5+320 = 500 DIP.
		plainPrefs := account.Preferences{HomeLayout: "sidebar"}
		for _, collapsed := range []bool{true, false} {
			m := mainWindowFrameMetrics{
				ncLeft: ncL, ncTop: ncT, ncRight: ncR, ncBottom: ncB,
				topInsetPx: topPx,
				minGameW:   scaleDIP(minMainGameStageWDIP, dpi),
				minGameH:   scaleDIP(minMainGameStageHDIP, dpi),
				collapsed:  collapsed,
			}
			gotW, gotH := computeMainMinTrackSize(dpi, work, false, m, plainPrefs)
			wantSide := minSidebarDIP
			if collapsed {
				wantSide = collapsedRailDIP
			}
			wantW := scaleDIP(wantSide+sashDIPWidth+minMainGameStageWDIP, dpi) + ncL + ncR
			wantH := topPx + scaleDIP(minMainGameStageHDIP, dpi) + ncT + ncB
			if gotW != wantW || gotH != wantH {
				t.Fatalf("dpi=%d collapsed=%v free minTrack=%dx%d, want %dx%d", dpi, collapsed, gotW, gotH, wantW, wantH)
			}
		}

		// 3. List mode (LockStageAspect / no-margin): shrinks smoothly below 1000x600 all the way down to 320x192 DIP with 0px whitespace.
		for _, rulerOn := range []bool{false, true} {
			for _, dockOn := range []bool{false, true} {
				prefs := account.Preferences{
					HomeLayout:        "sidebar",
					LockStageAspect:   true,
					RulerEnabled:      rulerOn,
					PowerTableEnabled: dockOn,
					PowerTableMode:    "dock",
					PowerTableMethods: []string{"m1", "m2", "m3", "m4", "m5", "m6"},
				}
				sideAndSash := mainSidebarPx(244, true, dpi) + mainSashPx(dpi)
				bottomExtra := mainBottomExtraPx(prefs, workBodyH, dpi)
				m := mainWindowFrameMetrics{
					ncLeft: ncL, ncTop: ncT, ncRight: ncR, ncBottom: ncB,
					topInsetPx: topPx, sideAndSashPx: sideAndSash, bottomExtraPx: bottomExtra,
					minGameW: scaleDIP(minMainGameStageWDIP, dpi), minGameH: scaleDIP(minMainGameStageHDIP, dpi),
					collapsed: true,
				}
				start := computeLockedRectForK(rect{100, 100, 100, 100}, work, m, scaleDIP(1000, dpi)/5)
				// Aggressively drag bottom-right corner inward far below 320x192 DIP -> clamps cleanly to exact minK.
				tinyProp := rect{start.Left, start.Top, start.Left + 120, start.Top + 120}
				got := constrainSizingRectNoMargin(tinyProp, start, work, wmszBottomRight, m)
				minW, minH := computeMainMinTrackSize(dpi, work, true, m, prefs)
				if int(got.Right-got.Left) != minW || int(got.Bottom-got.Top) != minH {
					t.Fatalf("dpi=%d ruler=%v dock=%v: clamped size=%dx%d, want minTrack=%dx%d",
						dpi, rulerOn, dockOn, got.Right-got.Left, got.Bottom-got.Top, minW, minH)
				}
				cw := int(got.Right-got.Left) - ncL - ncR
				ch := int(got.Bottom-got.Top) - ncT - ncB
				bodyH := ch - topPx
				dockPx := mainLayoutDockPx(prefs, bodyH, workBodyH, dpi, true)
				// Also verify non-noMargin dock helper agrees at minimum height (no unexpected dock clipping).
				if nonLockedDock := mainEffectiveDockPx(prefs, bodyH, dpi); nonLockedDock != dockPx {
					t.Fatalf("dpi=%d ruler=%v dock=%v: dock mismatch at min height locked=%d free=%d (bodyH=%d)",
						dpi, rulerOn, dockOn, dockPx, nonLockedDock, bodyH)
				}
				stageW := cw - sideAndSash
				stageH := bodyH - dockPx
				gameRC, _, hasRuler := ComputeStageAndRulerInWorkspace(stageW, stageH, dpi, rulerOn)
				if hasRuler != rulerOn {
					t.Fatalf("dpi=%d ruler=%v dock=%v: hasRuler=%v", dpi, rulerOn, dockOn, hasRuler)
				}
				rulerPx := mainRulerPx(prefs, dpi)
				if gameRC.Left != 0 || int(gameRC.Right) != stageW || gameRC.Top != 0 || int(gameRC.Bottom)+rulerPx != stageH {
					t.Fatalf("dpi=%d ruler=%v dock=%v: whitespace at compact min! stage=%dx%d gameRC=%+v rulerPx=%d",
						dpi, rulerOn, dockOn, stageW, stageH, gameRC, rulerPx)
				}
				gw, gh := int(gameRC.Right-gameRC.Left), int(gameRC.Bottom-gameRC.Top)
				if gw*3 != gh*5 || gw < scaleDIP(minMainGameStageWDIP, dpi) || gw >= scaleDIP(1000, dpi) {
					t.Fatalf("dpi=%d ruler=%v dock=%v: unexpected compact stage %dx%d", dpi, rulerOn, dockOn, gw, gh)
				}
			}
		}
	}
}
