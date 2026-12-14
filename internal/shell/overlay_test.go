//go:build windows

package shell

import (
	"runtime"
	"testing"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/theme"
)

func assertGuidesAligned(t *testing.T, g *guideOverlay, lay StageLayoutInfo) {
	t.Helper()
	want := rect{lay.StageX, lay.StageY, lay.StageX + lay.StageW, lay.StageY + lay.StageH}
	var got rect
	ok, _, _ := procGetWindowRect.Call(g.hwnd, uintptr(unsafe.Pointer(&got)))
	vis, _, _ := procIsWindowVisible.Call(g.hwnd)
	if ok == 0 || vis == 0 || got != want {
		t.Fatalf("guides visible=%v bounds=%+v, want %+v", vis, got, want)
	}
}

// Simulate a popup that has drifted despite the cache matching the stage.
func displaceGuides(t *testing.T, g *guideOverlay, lay StageLayoutInfo) {
	t.Helper()
	assertGuidesAligned(t, g, lay)
	ok, _, err := procSetWindowPos.Call(g.hwnd, 0, uintptr(lay.StageX+37), uintptr(lay.StageY+19),
		0, 0, swpNoSizeShell|swpNoZOrder|swpNoActivate)
	if ok == 0 {
		t.Fatal(err)
	}
}

func TestGuideOverlayRecovery(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	host := createGuidesWindow(0)
	if host == 0 {
		t.Fatal("create test host")
	}
	defer procDestroyWindow.Call(host)
	p := &account.Preferences{GuidesEnabled: true, GuidesOpacity: 70}
	lay := StageLayoutInfo{MainHWND: host, StageX: -12000, StageY: -12000, StageW: 500, StageH: 300}
	var g guideOverlay
	defer g.destroy()
	g.sync(host, lay, p, nil)
	old := g.hwnd
	lay.StageX += 80
	g.sync(host, lay, p, nil)
	displaceGuides(t, &g, lay)
	g.checkBounds()
	g.sync(host, lay, p, nil)
	assertGuidesAligned(t, &g, lay)
	if g.hwnd != old {
		t.Fatal("position correction unnecessarily recreated guides")
	}

	// Remove the layered style to force a real UpdateLayeredWindow failure.
	ex, _, _ := procGetWindowLongPtrShell.Call(old, gwlExStyle)
	procSetWindowLongPtrShell.Call(old, gwlExStyle, ex&^wsExLayered)
	lay.StageW, lay.StageH = 600, 360
	g.sync(host, lay, p, nil)
	assertGuidesAligned(t, &g, lay)
	if alive, _, _ := procDetachedIsWindow.Call(old); alive != 0 {
		t.Fatal("broken popup survived redraw failure")
	}

	// A destroyed popup must not advance the cached coordinates.
	procDestroyWindow.Call(g.hwnd)
	lay.StageY += 60
	if g.move(lay, p) || g.y == lay.StageY {
		t.Fatal("failed move was cached as successful")
	}
	g.sync(host, lay, p, nil)
	assertGuidesAligned(t, &g, lay)
	g.hide()
	if vis, _, _ := procIsWindowVisible.Call(g.hwnd); vis != 0 || g.visible {
		t.Fatal("guides still visible after hide")
	}
	g.sync(host, lay, p, nil)
	assertGuidesAligned(t, &g, lay)
}

func TestStageAndRulerStrictAspectAndAlignment(t *testing.T) {
	cases := []struct {
		name     string
		availW   int
		availH   int
		dpi      uint32
		rulerOn  bool
	}{
		{"compact_96dpi_ruler", 1000, 624, 96, true},
		{"medium_96dpi_ruler", 1250, 774, 96, true},
		{"maximized_1080p_ruler", 1860, 1010, 96, true},
		{"maximized_4k_200_ruler", 3400, 2040, 192, true},
		{"free_resize_odd_aspect", 1337, 845, 120, true},
		{"no_ruler_standard", 1250, 750, 96, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gameRC, rulerRC, hasRuler := ComputeStageAndRulerInWorkspace(tc.availW, tc.availH, tc.dpi, tc.rulerOn)
			gw := int(gameRC.Right - gameRC.Left)
			gh := int(gameRC.Bottom - gameRC.Top)
			if gw <= 0 || gh <= 0 {
				t.Fatalf("empty game rect: %+v", gameRC)
			}
			// Game stage must ALWAYS preserve exact 5:3!
			if gw*3 != gh*5 {
				t.Fatalf("game stage %dx%d broke 5:3 aspect ratio!", gw, gh)
			}
			if tc.rulerOn != hasRuler {
				t.Fatalf("hasRuler=%v, want %v", hasRuler, tc.rulerOn)
			}
			if hasRuler {
				if rulerRC.Left != gameRC.Left || rulerRC.Right != gameRC.Right {
					t.Fatalf("ruler horizontal bounds [%d, %d] do not match game stage [%d, %d]!",
						rulerRC.Left, rulerRC.Right, gameRC.Left, gameRC.Right)
				}
				if rulerRC.Top != gameRC.Bottom {
					t.Fatalf("ruler top %d not flush against game bottom %d", rulerRC.Top, gameRC.Bottom)
				}
				if int(rulerRC.Bottom) > tc.availH {
					t.Fatalf("ruler bottom %d overflowed workspace height %d", rulerRC.Bottom, tc.availH)
				}
				// Verify monotonic 0..10 tick distribution
				prev := -1
				for i := 0; i <= 10; i++ {
					tx := StageTickX(gw, i)
					if tx <= prev || tx >= gw {
						t.Fatalf("invalid tick %d at gw=%d: tx=%d prev=%d", i, gw, tx, prev)
					}
					prev = tx
				}
			}
		})
	}
}

func TestHotkeyValidationAndMatching(t *testing.T) {
	canon, packed, err := flashhost.NormalizeHotkey("alt+g")
	if err != nil || canon != "Alt+G" || packed == 0 {
		t.Fatalf("NormalizeHotkey(alt+g) failed: canon=%q packed=%d err=%v", canon, packed, err)
	}
	if !flashhost.MatchPackedHotkey(packed, 'G', false, true, false) {
		t.Fatalf("expected Alt+G to match")
	}
	if flashhost.MatchPackedHotkey(packed, 'G', true, true, false) {
		t.Fatalf("expected Ctrl+Alt+G NOT to match Alt+G")
	}

	// Function keys allowed standalone
	canonF, _, err := flashhost.NormalizeHotkey("f9")
	if err != nil || canonF != "F9" {
		t.Fatalf("expected F9 valid, got %q err=%v", canonF, err)
	}

	// Plain letters and reserved Ctrl+1..9 must be rejected
	if _, _, err := flashhost.NormalizeHotkey("G"); err == nil {
		t.Fatalf("expected bare letter G without modifier to be rejected")
	}
	if _, _, err := flashhost.NormalizeHotkey("Ctrl+2"); err == nil {
		t.Fatalf("expected reserved Ctrl+2 to be rejected")
	}
}

func TestStageTickYAndHeightGuidesBitmapRendering(t *testing.T) {
	heights := []int{600, 750, 900, 845}
	for _, h := range heights {
		for _, divs := range []int{3, 4, 5, 6} {
			prev := -1
			for i := 0; i <= divs; i++ {
				ty := StageTickY(h, i, divs)
				if ty <= prev || ty >= h {
					t.Fatalf("invalid StageTickY(h=%d, i=%d, divs=%d)=%d (prev=%d)", h, i, divs, ty, prev)
				}
				prev = ty
			}
		}
	}

	// Exact 600px stage expectations (standard 1000x600 5:3 Flash stage)
	want600 := map[int][]int{
		3: {200, 400},
		4: {150, 300, 450},
		5: {120, 240, 360, 480},
		6: {100, 200, 300, 400, 500},
	}
	for divs, wants := range want600 {
		for idx, want := range wants {
			if got := StageTickY(600, idx+1, divs); got != want {
				t.Fatalf("StageTickY(600, %d, %d) = %d, want %d", idx+1, divs, got, want)
			}
		}
	}

	// Verify pixel rendering for each division mode (horizontal lines + left pills + intersections)
	const w, h = 1000, 600
	for _, divs := range []int{3, 4, 5, 6} {
		pix := make([]byte, w*h*4)
		paintGuidesBitmap(pix, w, h, 96, GuidesRenderOptions{
			GuidesEnabled:       true,
			HeightGuidesEnabled: true,
			HeightDivisions:     divs,
			ColorHex:            "#00E5FF",
			OpacityPct:          65,
			ShowLabels:          true,
		})

		wantAlpha := uint8((65 * 255) / 100)
		for i := 1; i < divs; i++ {
			ty := StageTickY(h, i, divs)
			// Verify foreground dashed line pixels exist along row ty (right of left pill area)
			lineHits := 0
			for x := 40; x < w; x++ {
				off := (ty*w + x) * 4
				if pix[off+3] == wantAlpha && pix[off+0] > 0 {
					lineHits++
				}
			}
			if lineHits < 300 {
				t.Fatalf("divs=%d line %d at y=%d rendered too few foreground pixels (%d)", divs, i, ty, lineHits)
			}
			// Verify left-side label pill sits near x=4..22 vertically centered on ty
			pillOff := (ty*w + 10) * 4
			if pix[pillOff+3] == 0 {
				t.Fatalf("divs=%d expected left label pill around (10,%d) to be non-transparent", divs, ty)
			}
		}

		// Verify line crossings with vertical lines preserve full foreground alpha (no halo overwrite)
		tx5 := StageTickX(w, 5)
		tyMid := StageTickY(h, 1, divs)
		crossOff := (tyMid*w + tx5) * 4
		if pix[crossOff+3] != wantAlpha {
			t.Fatalf("divs=%d crossing (%d,%d) alpha=%d, want %d (halo must not clobber foreground line)",
				divs, tx5, tyMid, pix[crossOff+3], wantAlpha)
		}
	}

	// Verify ShowLabels=false suppresses left pills and starts horizontal lines at x=0
	pixNoLbl := make([]byte, w*h*4)
	paintGuidesBitmap(pixNoLbl, w, h, 96, GuidesRenderOptions{
		GuidesEnabled:       false,
		HeightGuidesEnabled: true,
		HeightDivisions:     4,
		ColorHex:            "#FFD600",
		OpacityPct:          80,
		ShowLabels:          false,
	})
	wantAlpha80 := uint8((80 * 255) / 100)
	if off := (150*w + 0) * 4; pixNoLbl[off+3] != wantAlpha80 {
		t.Fatalf("expected horizontal dash line to start at x=0 when ShowLabels=false, got alpha=%d", pixNoLbl[off+3])
	}
	if off := (144*w + 8) * 4; pixNoLbl[off+3] != 0 {
		t.Fatalf("expected no label pill pixels when ShowLabels=false, got alpha=%d", pixNoLbl[off+3])
	}
}

func TestPowerTableDockHeightAndWorkspaceAspect(t *testing.T) {
	p := account.DefaultPreferences()
	if got := PowerTableDockHeightDIP(p); got != 0 {
		t.Fatalf("disabled power table should have 0 dock height, got %d", got)
	}

	p.PowerTableEnabled = true
	p.PowerTableMode = "float"
	if got := PowerTableDockHeightDIP(p); got != 0 {
		t.Fatalf("floating power table should have 0 dock height, got %d", got)
	}

	p.PowerTableMode = "dock"
	dockH := PowerTableDockHeightDIP(p)
	if dockH != 55+6*23 {
		t.Fatalf("expected 6-method dock height %d, got %d", 55+6*23, dockH)
	}

	p.RulerEnabled = true
	extra := computeBottomExtraDIP(p)
	if extra != rulerDIPHeight+dockH {
		t.Fatalf("expected combined bottom extra %d, got %d", rulerDIPHeight+dockH, extra)
	}

	// Verify 5:3 game stage remains strictly 1250x750 when medium preset expands by extraBottomDIP
	stageWorkspaceH := 750 + rulerDIPHeight
	gameRC, rulerRC, hasRuler := ComputeStageAndRulerInWorkspace(1250, stageWorkspaceH, 96, true)
	if !hasRuler || (gameRC.Right-gameRC.Left) != 1250 || (gameRC.Bottom-gameRC.Top) != 750 {
		t.Fatalf("expected exact 1250x750 game stage above ruler & dock, got game=%+v ruler=%+v", gameRC, rulerRC)
	}

	if u := buildPowerTableURL("http://127.0.0.1:54321", "float"); u != "http://127.0.0.1:54321/?mode=float&view=powertable" {
		t.Fatalf("unexpected power table URL: %q", u)
	}
}

func renderRulerDIBForTest(t *testing.T, rw, rh int, dpi uint32, nt theme.NativeTheme) []byte {
	t.Helper()
	hdcScreen, _, _ := procGetDC.Call(0)
	if hdcScreen == 0 {
		t.Fatalf("GetDC(0) failed")
	}
	defer procReleaseDC.Call(0, hdcScreen)

	hdcMem, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	if hdcMem == 0 {
		t.Fatalf("CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(hdcMem)

	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = int32(rw)
	bmi.BmiHeader.BiHeight = -int32(rh)
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB

	var pvBits uintptr
	hBmp, _, _ := procCreateDIBSection.Call(hdcScreen, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&pvBits)), 0, 0)
	if hBmp == 0 || pvBits == 0 {
		t.Fatalf("CreateDIBSection failed")
	}
	defer procDeleteObject.Call(hBmp)

	oldBmp, _, _ := procSelectObject.Call(hdcMem, hBmp)
	defer procSelectObject.Call(hdcMem, oldBmp)

	rulerRC := rect{Left: 0, Top: 0, Right: int32(rw), Bottom: int32(rh)}
	paintBottomRulerGDI(hdcMem, rulerRC, dpi, nt)

	src := unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&pvBits))), rw*rh*4)
	out := make([]byte, len(src))
	copy(out, src)
	return out
}

func countContiguousTickWidth(pix []byte, rw, y, centerX int, bgBGR uintptr) int {
	isBG := func(x int) bool {
		off := (y*rw + x) * 4
		b := uintptr(pix[off+0])
		g := uintptr(pix[off+1])
		r := uintptr(pix[off+2])
		bgr := (b << 16) | (g << 8) | r
		return bgr == bgBGR
	}
	if isBG(centerX) {
		return 0
	}
	l := centerX
	for l > 0 && !isBG(l-1) {
		l--
	}
	r := centerX
	for r+1 < rw && !isBG(r+1) {
		r++
	}
	return r - l + 1
}

func TestBottomRulerDistinctThemesAndTickThickness(t *testing.T) {
	light := theme.DefaultLightNative()
	dark := theme.DefaultDarkNative()
	if light.RulerBgColor == dark.RulerBgColor ||
		light.RulerTickColor == dark.RulerTickColor ||
		light.RulerTextColor == dark.RulerTextColor ||
		light.RulerCenterColor == dark.RulerCenterColor {
		t.Fatalf("expected distinct light and dark ruler palettes, light=%+v dark=%+v", light, dark)
	}

	const rw = 1250
	const dpi = 96
	rh := scaleDIP(rulerDIPHeight, dpi)
	for _, tc := range []struct {
		name string
		nt   theme.NativeTheme
	}{
		{"light", light},
		{"dark", dark},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pix := renderRulerDIBForTest(t, rw, rh, dpi, tc.nt)
			bgBGR := parseHexColorBGR(tc.nt.RulerBgColor, 0)

			// Check tick widths at y = 3 (inside top border=1 + minorLen=6)
			minorX := (1*rw + 50) / 100
			medX := (1*rw + 10) / 20
			majX := StageTickX(rw, 1)
			centerX := StageTickX(rw, 5)

			minorW := countContiguousTickWidth(pix, rw, 3, minorX, bgBGR)
			medW := countContiguousTickWidth(pix, rw, 3, medX, bgBGR)
			majW := countContiguousTickWidth(pix, rw, 3, majX, bgBGR)
			centerW := countContiguousTickWidth(pix, rw, 3, centerX, bgBGR)

			if minorW < 2 || medW < 3 || majW < 4 || centerW < 5 {
				t.Fatalf("%s tick widths too thin: minor=%d med=%d maj=%d center=%d", tc.name, minorW, medW, majW, centerW)
			}

			// Verify center tick uses exact center color
			off := (3*rw + centerX) * 4
			gotCenterBGR := (uintptr(pix[off+0]) << 16) | (uintptr(pix[off+1]) << 8) | uintptr(pix[off+2])
			wantCenterBGR := parseHexColorBGR(tc.nt.RulerCenterColor, 0)
			if gotCenterBGR != wantCenterBGR {
				t.Fatalf("%s center tick color=%#06x, want %#06x", tc.name, gotCenterBGR, wantCenterBGR)
			}
		})
	}
}
