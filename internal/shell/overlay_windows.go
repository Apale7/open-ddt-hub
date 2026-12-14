//go:build windows

package shell

import (
	"log"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/theme"
)

var (
	procUpdateLayeredWindow   = modUser32.NewProc("UpdateLayeredWindow")
	procSetWindowLongPtrShell = modUser32.NewProc("SetWindowLongPtrW")
	procGetWindowLongPtrShell = modUser32.NewProc("GetWindowLongPtrW")
	procCreatePen             = modGdi32.NewProc("CreatePen")

	overlayCBOnce    sync.Once
	overlayWndProcCB uintptr
)

const (
	wsPopupShell        = 0x80000000
	wsExTransparent     = 0x00000020
	wsExToolWindowShell = 0x00000080
	wsExLayered         = 0x00080000
	wsExNoActivateShell = 0x08000000

	ulwAlpha              = 0x00000002
	acSrcOver             = 0x00
	acSrcAlpha            = 0x01
	gwlpHwndParentShell   = ^uintptr(7) // -8: sets/clears Owner HWND on WS_POPUP
	swpNoSizeShell        = 0x0001
	swpShowWindowShell    = 0x0040
	swpHideWindowShell    = 0x0080
	swpNoOwnerZOrderShell = 0x0200

	biRGB        = 0
	dibRGBColors = 0

	rulerDIPHeight = 28
)

type bitmapInfoHeader struct {
	BiSize          uint32
	BiWidth         int32
	BiHeight        int32
	BiPlanes        uint16
	BiBitCount      uint16
	BiCompression   uint32
	BiSizeImage     uint32
	BiXPelsPerMeter int32
	BiYPelsPerMeter int32
	BiClrUsed       uint32
	BiClrImportant  uint32
}

type bitmapInfo struct {
	BmiHeader bitmapInfoHeader
	BmiColors [1]uint32
}

type sizeWin struct {
	CX, CY int32
}

type blendFunction struct {
	BlendOp             byte
	BlendFlags          byte
	SourceConstantAlpha byte
	AlphaFormat         byte
}

type overlayRenderKey struct {
	w               int32
	h               int32
	dpi             uint32
	guidesEnabled   bool
	heightEnabled   bool
	heightDivisions int
	colorHex        string
	opacity         int
	showLabels      bool
}

// GuidesRenderOptions configures horizontal distance and vertical height-difference guide lines.
type GuidesRenderOptions struct {
	GuidesEnabled       bool
	HeightGuidesEnabled bool
	HeightDivisions     int // 3 | 4 | 5 | 6
	ColorHex            string
	OpacityPct          int
	ShowLabels          bool
}

// StageTickX returns the exact pixel X offset inside [0, stageWidth) for the i-th tenth (i in 0..10)
// of the rendered 5:3 Flash stage. Both the bottom 0-10 GDI ruler and the 9 vertical dashed lines
// call this exact function so tick marks and dashed lines align with 0px discrepancy at any scale.
func StageTickX(stageWidth, i int) int {
	if stageWidth <= 0 || i <= 0 {
		return 0
	}
	if i >= 10 {
		return stageWidth - 1
	}
	return (i*stageWidth + 5) / 10
}

// StageTickY returns the exact pixel Y offset inside [0, stageHeight) for the i-th division (i in 0..divisions)
// of the rendered 5:3 Flash stage, where divisions is one of 3, 4, 5, or 6.
func StageTickY(stageHeight, i, divisions int) int {
	if stageHeight <= 0 || i <= 0 || divisions <= 0 {
		return 0
	}
	if i >= divisions {
		return stageHeight - 1
	}
	return (i*stageHeight + divisions/2) / divisions
}

// ComputeStageAndRulerInWorkspace computes the exact 5:3 Flash stage rectangle and optional bottom
// 0-10 distance ruler rectangle inside the right-hand workspace (availW x availH).
// Game aspect ratio is strictly preserved at 5:3 (zero distortion).
func ComputeStageAndRulerInWorkspace(availW, availH int, dpi uint32, rulerEnabled bool) (gameRC rect, rulerRC rect, hasRuler bool) {
	if availW <= 0 || availH <= 0 {
		return rect{}, rect{}, false
	}
	if !rulerEnabled {
		gw, gh := fitExact5x3(availW, availH)
		l := (availW - gw) / 2
		t := (availH - gh) / 2
		return rect{
			Left:   int32(l),
			Top:    int32(t),
			Right:  int32(l + gw),
			Bottom: int32(t + gh),
		}, rect{}, false
	}

	rH := scaleDIP(rulerDIPHeight, dpi)
	if rH < 18 {
		rH = 18
	}
	stageAvailH := availH - rH
	if stageAvailH < 60 {
		stageAvailH = max(3, availH-rH)
		if stageAvailH <= 0 {
			stageAvailH = availH
			rH = 0
		}
	}
	gw, gh := fitExact5x3(availW, stageAvailH)
	totalH := gh + rH
	l := (availW - gw) / 2
	t := (availH - totalH) / 2
	if t < 0 {
		t = 0
	}
	gameRC = rect{
		Left:   int32(l),
		Top:    int32(t),
		Right:  int32(l + gw),
		Bottom: int32(t + gh),
	}
	if rH > 0 && gw > 0 {
		rulerRC = rect{
			Left:   int32(l),
			Top:    int32(t + gh),
			Right:  int32(l + gw),
			Bottom: int32(t + gh + rH),
		}
		hasRuler = true
	}
	return gameRC, rulerRC, hasRuler
}

func fitExact5x3(availW, availH int) (int, int) {
	if availW <= 0 || availH <= 0 {
		return 0, 0
	}
	k := min(availW/5, availH/3)
	if k < 1 {
		k = 1
	}
	return k * 5, k * 3
}

func blendBGR(c1, c2 uintptr, weight2Pct int) uintptr {
	r1, g1, b1 := c1&0xFF, (c1>>8)&0xFF, (c1>>16)&0xFF
	r2, g2, b2 := c2&0xFF, (c2>>8)&0xFF, (c2>>16)&0xFF
	w2 := uintptr(max(0, min(100, weight2Pct)))
	w1 := 100 - w2
	r := (r1*w1 + r2*w2 + 50) / 100
	g := (g1*w1 + g2*w2 + 50) / 100
	b := (b1*w1 + b2*w2 + 50) / 100
	return (b << 16) | (g << 8) | r
}

func fillSolidRect(memDC, brush uintptr, left, top, right, bottom int) {
	if brush == 0 || right <= left || bottom <= top {
		return
	}
	rc := rect{
		Left:   int32(left),
		Top:    int32(top),
		Right:  int32(right),
		Bottom: int32(bottom),
	}
	procFillRect.Call(memDC, uintptr(unsafe.Pointer(&rc)), brush)
}

func drawRulerTickBar(memDC, brush uintptr, cx, minX, maxX, topY, height, width int) {
	if brush == 0 || height <= 0 || width <= 0 || maxX <= minX {
		return
	}
	if width > maxX-minX {
		width = maxX - minX
	}
	l := cx - width/2
	if l < minX {
		l = minX
	}
	r := l + width
	if r > maxX {
		r = maxX
		l = r - width
	}
	fillSolidRect(memDC, brush, l, topY, r, topY+height)
}

// paintBottomRulerGDI draws the 0..10 artillery screen-distance ruler into memDC (whose origin 0,0 is at stageX,0).
func paintBottomRulerGDI(memDC uintptr, rulerRC rect, dpi uint32, nt theme.NativeTheme) {
	rw := int(rulerRC.Right - rulerRC.Left)
	rh := int(rulerRC.Bottom - rulerRC.Top)
	if rw < 50 || rh < 12 {
		return
	}

	bgCol := parseHexColorBGR(nt.RulerBgColor, 0x00FFFFFF)
	borderCol := parseHexColorBGR(nt.RulerBorderColor, 0x008B7464)
	tickCol := parseHexColorBGR(nt.RulerTickColor, 0x00D84E1D)
	textCol := parseHexColorBGR(nt.RulerTextColor, 0x00160D09)
	centerCol := parseHexColorBGR(nt.RulerCenterColor, 0x002626DC)
	medCol := blendBGR(tickCol, textCol, 45)

	bgBrush, _, _ := procCreateSolidBrush.Call(bgCol)
	if bgBrush != 0 {
		procFillRect.Call(memDC, uintptr(unsafe.Pointer(&rulerRC)), bgBrush)
		procDeleteObject.Call(bgBrush)
	}

	borderBrush, _, _ := procCreateSolidBrush.Call(borderCol)
	minorBrush, _, _ := procCreateSolidBrush.Call(tickCol)
	medBrush, _, _ := procCreateSolidBrush.Call(medCol)
	majorBrush, _, _ := procCreateSolidBrush.Call(textCol)
	centerBrush, _, _ := procCreateSolidBrush.Call(centerCol)
	defer func() {
		for _, b := range []uintptr{borderBrush, minorBrush, medBrush, majorBrush, centerBrush} {
			if b != 0 {
				procDeleteObject.Call(b)
			}
		}
	}()

	x0 := int(rulerRC.Left)
	x1 := x0 + rw
	topY := int(rulerRC.Top)
	botY := int(rulerRC.Bottom)

	borderThick := max(1, scaleDIP(1, dpi))
	fillSolidRect(memDC, borderBrush, x0, topY, x1, topY+borderThick)
	fillSolidRect(memDC, borderBrush, x0, botY-borderThick, x1, botY)

	tickTop := topY + borderThick
	minorLen := max(4, scaleDIP(6, dpi))
	medLen := max(7, scaleDIP(10, dpi))
	majLen := max(9, scaleDIP(13, dpi))
	centerLen := max(10, scaleDIP(14, dpi))

	minorW := max(1, scaleDIP(1, dpi))
	medW := max(2, scaleDIP(2, dpi))
	majW := max(3, scaleDIP(3, dpi))
	centerW := max(4, scaleDIP(4, dpi))
	if rw >= 900 {
		minorW = max(2, scaleDIP(2, dpi))
		medW = max(3, scaleDIP(3, dpi))
		majW = max(4, scaleDIP(4, dpi))
		centerW = max(5, scaleDIP(5, dpi))
	}

	// 0.1 distance fine ticks (100 subdivisions across full screen when wide enough)
	if rw >= 600 && minorBrush != 0 {
		for k := 1; k < 100; k++ {
			if k%5 == 0 {
				continue
			}
			tx := x0 + (k*rw+50)/100
			drawRulerTickBar(memDC, minorBrush, tx, x0, x1, tickTop, minorLen, minorW)
		}
	}

	// 0.5 distance half ticks (j = 1, 3, ..., 19 out of 20)
	if medBrush != 0 {
		for j := 1; j < 20; j += 2 {
			tx := x0 + (j*rw+10)/20
			drawRulerTickBar(memDC, medBrush, tx, x0, x1, tickTop, medLen, medW)
		}
	}

	// 0..10 major ticks & crisp bold numbers
	fontFace, _ := syscall.UTF16PtrFromString("Segoe UI")
	fontH := -max(11, scaleDIP(12, dpi))
	hFontReg, _, _ := procCreateFontW.Call(
		uintptr(int32(fontH)), 0, 0, 0, 700, 0, 0, 0, 1, 0, 0, cleartypeQuality, 0, uintptr(unsafe.Pointer(fontFace)),
	)
	defer func() {
		if hFontReg != 0 {
			procDeleteObject.Call(hFontReg)
		}
	}()

	var oldFont uintptr
	if hFontReg != 0 {
		oldFont, _, _ = procSelectObject.Call(memDC, hFontReg)
		defer procSelectObject.Call(memDC, oldFont)
	}

	const dtLeft = 0x00000000
	const dtRight = 0x00000002

	for i := 0; i <= 10; i++ {
		tx := x0 + StageTickX(rw, i)
		brush := majorBrush
		txtColor := textCol
		tickW := majW
		tickLen := majLen
		if i == 5 {
			brush = centerBrush
			txtColor = centerCol
			tickW = centerW
			tickLen = centerLen
		}
		drawRulerTickBar(memDC, brush, tx, x0, x1, tickTop, tickLen, tickW)

		if hFontReg != 0 {
			procSetTextColor.Call(memDC, txtColor)
			lbl := strconv.Itoa(i)
			lPtr, _ := syscall.UTF16PtrFromString(lbl)
			lblTop := int32(tickTop + majLen - scaleDIP(2, dpi))
			lblBot := int32(botY - borderThick)
			var lRC rect
			flags := uintptr(dtVCenter | dtSingleLine | dtNoPrefix)
			switch i {
			case 0:
				pad := int32(scaleDIP(4, dpi))
				lRC = rect{Left: int32(x0) + pad, Top: lblTop, Right: int32(x0) + int32(scaleDIP(28, dpi)), Bottom: lblBot}
				flags |= dtLeft
			case 10:
				pad := int32(scaleDIP(4, dpi))
				lRC = rect{Left: int32(x0+rw) - int32(scaleDIP(32, dpi)), Top: lblTop, Right: int32(x0+rw) - pad, Bottom: lblBot}
				flags |= dtRight
			default:
				halfSpan := int32(scaleDIP(16, dpi))
				lRC = rect{Left: int32(tx) - halfSpan, Top: lblTop, Right: int32(tx) + halfSpan, Bottom: lblBot}
				flags |= dtCenter
			}
			procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(lPtr)), ^uintptr(0), uintptr(unsafe.Pointer(&lRC)), flags)
		}
	}
}

func ensureOverlayClassRegistered() {
	overlayCBOnce.Do(func() {
		overlayWndProcCB = syscall.NewCallback(overlayWndProc)
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("DDTHubGuidesOverlay")
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   overlayWndProcCB,
			HInstance:     hInst,
			LpszClassName: clsName,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func overlayWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	const wmMouseActivate = 0x0021
	const maNoActivate = 3
	const wmNcHitTest = 0x0084
	const htTransparent = ^uintptr(0) // -1: HTTRANSPARENT

	switch m {
	case wmMouseActivate:
		return maNoActivate
	case wmNcHitTest:
		return htTransparent
	case wmEraseBkgnd:
		return 1
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}

// Each stage has one click-through popup, managed on the shell UI thread.
type guideOverlay struct {
	hwnd    uintptr
	key     overlayRenderKey
	x, y    int32
	visible bool
}

func (g *guideOverlay) destroy() bool {
	if g.hwnd != 0 {
		if ok, _, err := procDestroyWindow.Call(g.hwnd); ok == 0 {
			if alive, _, _ := procDetachedIsWindow.Call(g.hwnd); alive != 0 {
				log.Printf("[guides] destroy failed: %v", err)
				return false
			}
		}
	}
	*g = guideOverlay{}
	return true
}

// Only sample actual geometry at drag end. The immediately following layout
// sync can then repair drift even when its target coordinates haven't changed.
func (g *guideOverlay) checkBounds() {
	if g.hwnd == 0 || !g.visible {
		return
	}
	var r rect
	ok, _, _ := procGetWindowRect.Call(g.hwnd, uintptr(unsafe.Pointer(&r)))
	if ok == 0 || r.Right-r.Left != g.key.w || r.Bottom-r.Top != g.key.h {
		g.key = overlayRenderKey{}
	} else {
		g.x, g.y = r.Left, r.Top
	}
	vis, _, _ := procIsWindowVisible.Call(g.hwnd)
	g.visible = vis != 0
}

func createGuidesWindow(owner uintptr) uintptr {
	ensureOverlayClassRegistered()
	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsName, _ := syscall.UTF16PtrFromString("DDTHubGuidesOverlay")
	titlePtr, _ := syscall.UTF16PtrFromString("")
	exStyle := uintptr(wsExLayered | wsExTransparent | wsExNoActivateShell | wsExToolWindowShell)
	hwnd, _, _ := procCreateWindowExW.Call(
		exStyle,
		uintptr(unsafe.Pointer(clsName)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsPopupShell,
		0, 0, 10, 10,
		owner,
		0,
		hInst,
		0,
	)
	return hwnd
}

func (g *guideOverlay) hide() {
	if !g.visible {
		return
	}
	ok, _, err := procSetWindowPos.Call(g.hwnd, 0, 0, 0, 0, 0,
		swpNoMove|swpNoSizeShell|swpNoZOrder|swpNoActivate|swpHideWindowShell)
	if ok == 0 {
		log.Printf("[guides] hide failed: %v", err)
		g.destroy()
		return
	}
	g.visible = false
}

// syncOverlayOnUI aligns the click-through 9-dashed-lines layered window strictly above the foreground
// DirectNative Flash window (via dynamic Owner chain mainHWND <- flashHostHWND <- overlayHWND) and redraws
// the ARGB bitmap only when dimensions or guide preferences change.
func (w *Window) syncOverlayOnUI(lay StageLayoutInfo) {
	if w.mainHWND == 0 || w.closingMain {
		w.guides.hide()
		return
	}
	prefs := w.mgr.EffectivePreferencesForActive()
	if (!prefs.GuidesEnabled && !prefs.HeightGuidesEnabled) || !lay.HostVisible || lay.StageW <= 20 || lay.StageH <= 20 {
		w.guides.hide()
		return
	}

	// A detached game may own keyboard focus while another fight stays on
	// the main stage. Only the game actually shown here determines its guides.
	dockedID := w.mgr.DockedSessionID()
	v, ok := w.mgr.sessionViewByID(dockedID)
	flashHWND := w.mgr.SessionHostHWND(dockedID)
	if !ok || v.Detached || v.Stage != "online" || !v.InBattle || flashHWND == 0 {
		w.guides.hide()
		return
	}

	w.guides.sync(flashHWND, lay, &prefs, w)
	w.keepSettingsAboveStageOnUI()
	w.keepRechargeWindowsAboveStageOnUI()
	w.keepPowerFloatAboveStageOnUI()
}

// Reuse the popup on the normal path. If an existing one fails, make one
// fresh attempt with an empty cache, never a retry loop inside a drag.
func (g *guideOverlay) sync(host uintptr, lay StageLayoutInfo, prefs *account.Preferences, main *Window) {
	if g.hwnd != 0 {
		if alive, _, _ := procDetachedIsWindow.Call(g.hwnd); alive == 0 {
			*g = guideOverlay{}
		} else if g.apply(host, lay, prefs, main) {
			return
		} else if !g.destroy() {
			return
		}
	}
	g.hwnd = createGuidesWindow(host)
	if g.hwnd == 0 {
		return
	}
	configureOverlayWindowAffinity(g.hwnd, *prefs)
	if !g.apply(host, lay, prefs, main) {
		g.destroy()
	}
}

func (g *guideOverlay) apply(host uintptr, lay StageLayoutInfo, prefs *account.Preferences, main *Window) bool {
	// A docked popup can change owners on account switch.
	if owner, _, _ := procGetWindowLongPtrShell.Call(g.hwnd, gwlpHwndParentShell); owner != host {
		procSetWindowLongPtrShell.Call(g.hwnd, gwlpHwndParentShell, host)
		if current, _, _ := procGetWindowLongPtrShell.Call(g.hwnd, gwlpHwndParentShell); current != host {
			log.Print("[guides] owner change failed")
			return false
		}
	}
	if !g.move(lay, prefs) {
		return false
	}
	if main == nil {
		// Windows can hide an owned popup when its detached frame minimizes.
		vis, _, _ := procIsWindowVisible.Call(g.hwnd)
		g.visible = vis != 0
	}
	if g.visible {
		return true
	}
	flags := uintptr(swpNoMove | swpNoSizeShell | swpNoActivate | swpShowWindowShell)
	var after uintptr
	if main == nil {
		flags |= swpNoZOrder
	} else {
		flags |= swpNoOwnerZOrderShell
		if main.isSettingsVisibleOnUI() {
			after = main.settingsHWND
		} else if prev, _, _ := procGetWindowShell.Call(host, 3 /* GW_HWNDPREV */); prev != g.hwnd {
			after = prev
		}
	}
	ok, _, err := procSetWindowPos.Call(g.hwnd, after, 0, 0, 0, 0, flags)
	if ok == 0 {
		log.Printf("[guides] show failed: %v", err)
		return false
	}
	g.visible = true
	return true
}

func (g *guideOverlay) move(lay StageLayoutInfo, prefs *account.Preferences) bool {
	heightDivs := prefs.HeightGuidesDivisions
	if heightDivs < 3 || heightDivs > 6 {
		heightDivs = 3
	}
	dpi := getDPI(lay.MainHWND)
	key := overlayRenderKey{
		w:               lay.StageW,
		h:               lay.StageH,
		dpi:             dpi,
		guidesEnabled:   prefs.GuidesEnabled,
		heightEnabled:   prefs.HeightGuidesEnabled,
		heightDivisions: heightDivs,
		colorHex:        prefs.GuidesColor,
		opacity:         prefs.GuidesOpacity,
		showLabels:      prefs.GuidesShowLabels,
	}

	if key != g.key {
		opts := GuidesRenderOptions{
			GuidesEnabled:       prefs.GuidesEnabled,
			HeightGuidesEnabled: prefs.HeightGuidesEnabled,
			HeightDivisions:     heightDivs,
			ColorHex:            prefs.GuidesColor,
			OpacityPct:          prefs.GuidesOpacity,
			ShowLabels:          prefs.GuidesShowLabels,
		}
		if !renderGuidesLayeredWindow(g.hwnd, lay.StageX, lay.StageY, int(lay.StageW), int(lay.StageH), dpi, opts) {
			log.Printf("[guides] redraw failed: %dx%d", lay.StageW, lay.StageH)
			return false
		}
		g.key = key
	} else if lay.StageX != g.x || lay.StageY != g.y {
		ok, _, err := procSetWindowPos.Call(g.hwnd, 0, uintptr(lay.StageX), uintptr(lay.StageY),
			0, 0, swpNoSizeShell|swpNoZOrder|swpNoActivate)
		if ok == 0 {
			log.Printf("[guides] move failed: %v", err)
			return false
		}
	}
	g.x, g.y = lay.StageX, lay.StageY
	return true
}

func parseHexRGB(hexStr string) (r, g, b uint8) {
	s := strings.TrimPrefix(strings.TrimSpace(hexStr), "#")
	if len(s) == 6 {
		if v, err := strconv.ParseUint(s, 16, 32); err == nil {
			return uint8((v >> 16) & 0xFF), uint8((v >> 8) & 0xFF), uint8(v & 0xFF)
		}
	}
	return 0x00, 0xE5, 0xFF // fallback cyan #00E5FF
}

// 5x7 crisp bitmap glyphs for top labels '1'..'9' (zero GDI alpha corruption, crisp at any DPI scale)
var digitGlyphs5x7 = [10][7]uint8{
	{},
	{0x04, 0x0C, 0x04, 0x04, 0x04, 0x04, 0x0E}, // 1
	{0x0E, 0x11, 0x01, 0x02, 0x04, 0x08, 0x1F}, // 2
	{0x1F, 0x02, 0x04, 0x02, 0x01, 0x11, 0x0E}, // 3
	{0x02, 0x06, 0x0A, 0x12, 0x1F, 0x02, 0x02}, // 4
	{0x1F, 0x10, 0x1E, 0x01, 0x01, 0x11, 0x0E}, // 5
	{0x06, 0x08, 0x10, 0x1E, 0x11, 0x11, 0x0E}, // 6
	{0x1F, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08}, // 7
	{0x0E, 0x11, 0x11, 0x0E, 0x11, 0x11, 0x0E}, // 8
	{0x0E, 0x11, 0x11, 0x0F, 0x01, 0x02, 0x0C}, // 9
}

func paintGuidesBitmap(pix []byte, w, h int, dpi uint32, opts GuidesRenderOptions) {
	if w <= 0 || h <= 0 || len(pix) < w*h*4 {
		return
	}
	if !opts.GuidesEnabled && !opts.HeightGuidesEnabled {
		return
	}

	cr, cg, cb := parseHexRGB(opts.ColorHex)
	opacityPct := opts.OpacityPct
	if opacityPct < 15 {
		opacityPct = 15
	} else if opacityPct > 95 {
		opacityPct = 95
	}
	alpha := uint8((opacityPct * 255) / 100)
	pmB := uint8((int(cb) * int(alpha)) / 255)
	pmG := uint8((int(cg) * int(alpha)) / 255)
	pmR := uint8((int(cr) * int(alpha)) / 255)

	// Subtle dark halo alpha so light-colored dashed lines remain visible against bright snow/sky maps
	haloAlpha := uint8((int(alpha) * 38) / 100)

	lineThick := 1
	if dpi >= 168 {
		lineThick = 2
	}
	dashOn := max(4, scaleDIP(6, dpi))
	dashOff := max(3, scaleDIP(5, dpi))
	centerOn := max(6, scaleDIP(9, dpi))
	centerOff := max(3, scaleDIP(4, dpi))

	putPremul := func(px, py int, b, g, r, a uint8) {
		if px < 0 || px >= w || py < 0 || py >= h {
			return
		}
		off := (py*w + px) * 4
		pix[off+0] = b
		pix[off+1] = g
		pix[off+2] = r
		pix[off+3] = a
	}

	// Only write dark halo onto pixels softer than haloAlpha so crossings never darken foreground lines.
	putHalo := func(px, py int) {
		if px < 0 || px >= w || py < 0 || py >= h {
			return
		}
		off := (py*w + px) * 4
		if pix[off+3] < haloAlpha {
			pix[off+0] = 0
			pix[off+1] = 0
			pix[off+2] = 0
			pix[off+3] = haloAlpha
		}
	}

	glyphScale := max(1, scaleDIP(2, dpi))
	pillPadX := max(3, scaleDIP(4, dpi))
	pillPadY := max(2, scaleDIP(3, dpi))
	glyphW := 5 * glyphScale
	glyphH := 7 * glyphScale
	pillW := glyphW + pillPadX*2
	pillH := glyphH + pillPadY*2
	pillTop := max(2, scaleDIP(4, dpi))
	pillLeft := max(2, scaleDIP(4, dpi))
	labelGap := max(2, scaleDIP(2, dpi))

	lineStartY := 0
	if opts.GuidesEnabled && opts.ShowLabels && h > pillTop+pillH+12 {
		lineStartY = pillTop + pillH + labelGap
	}
	lineStartX := 0
	if opts.HeightGuidesEnabled && opts.ShowLabels && w > pillLeft+pillW+12 {
		lineStartX = pillLeft + pillW + labelGap
	}

	drawPill := func(pLeft, pTop, digit int) {
		if digit < 1 || digit >= len(digitGlyphs5x7) {
			return
		}
		bgA := uint8(min(220, int(alpha)+55))
		bgB := uint8((24 * int(bgA)) / 255)
		bgG := uint8((20 * int(bgA)) / 255)
		bgR := uint8((18 * int(bgA)) / 255)
		for py := 0; py < pillH; py++ {
			for px := 0; px < pillW; px++ {
				// 1px corner chamfer for clean pill feel
				if (px == 0 || px == pillW-1) && (py == 0 || py == pillH-1) {
					continue
				}
				putPremul(pLeft+px, pTop+py, bgB, bgG, bgR, bgA)
			}
		}
		fgA := uint8(min(255, int(alpha)+75))
		fgB := uint8((int(cb) * int(fgA)) / 255)
		fgG := uint8((int(cg) * int(fgA)) / 255)
		fgR := uint8((int(cr) * int(fgA)) / 255)
		rows := digitGlyphs5x7[digit]
		gx0 := pLeft + pillPadX
		gy0 := pTop + pillPadY
		for row := 0; row < 7; row++ {
			mask := rows[row]
			for col := 0; col < 5; col++ {
				if (mask & (1 << (4 - col))) == 0 {
					continue
				}
				for sy := 0; sy < glyphScale; sy++ {
					for sx := 0; sx < glyphScale; sx++ {
						putPremul(gx0+col*glyphScale+sx, gy0+row*glyphScale+sy, fgB, fgG, fgR, fgA)
					}
				}
			}
		}
	}

	// 1. Horizontal distance guides (9 vertical dashed lines dividing width into 10 parts)
	if opts.GuidesEnabled {
		for i := 1; i <= 9; i++ {
			tx := StageTickX(w, i)
			onLen, offLen := dashOn, dashOff
			if i == 5 {
				onLen, offLen = centerOn, centerOff
			}
			period := onLen + offLen

			for y := lineStartY; y < h; y++ {
				if ((y - lineStartY) % period) >= onLen {
					continue
				}
				putHalo(tx-1, y)
				putHalo(tx+lineThick, y)
				for dx := 0; dx < lineThick; dx++ {
					putPremul(tx+dx, y, pmB, pmG, pmR, alpha)
				}
			}
		}
	}

	// 2. Vertical height-difference guides (N-1 horizontal dashed lines dividing height into 3/4/5/6 parts)
	heightDivs := opts.HeightDivisions
	if heightDivs < 3 || heightDivs > 6 {
		heightDivs = 3
	}
	if opts.HeightGuidesEnabled {
		for i := 1; i < heightDivs; i++ {
			ty := StageTickY(h, i, heightDivs)
			onLen, offLen := dashOn, dashOff
			if heightDivs%2 == 0 && i*2 == heightDivs {
				onLen, offLen = centerOn, centerOff
			}
			period := onLen + offLen

			for x := lineStartX; x < w; x++ {
				if ((x - lineStartX) % period) >= onLen {
					continue
				}
				putHalo(x, ty-1)
				putHalo(x, ty+lineThick)
				for dy := 0; dy < lineThick; dy++ {
					putPremul(x, ty+dy, pmB, pmG, pmR, alpha)
				}
			}
		}
	}

	// 3. Draw numeric pills last so they always stay crisp above intersecting lines
	if opts.GuidesEnabled && opts.ShowLabels && lineStartY > 0 {
		for i := 1; i <= 9; i++ {
			tx := StageTickX(w, i)
			pLeft := max(0, min(w-pillW, tx-pillW/2))
			drawPill(pLeft, pillTop, i)
		}
	}
	if opts.HeightGuidesEnabled && opts.ShowLabels && lineStartX > 0 {
		for i := 1; i < heightDivs; i++ {
			ty := StageTickY(h, i, heightDivs)
			pTop := max(0, min(h-pillH, ty-pillH/2))
			drawPill(pillLeft, pTop, i)
		}
	}
}

func renderGuidesLayeredWindow(hwnd uintptr, screenX, screenY int32, w, h int, dpi uint32, opts GuidesRenderOptions) bool {
	if w <= 0 || h <= 0 {
		return false
	}
	hdcScreen, _, _ := procGetDC.Call(0)
	if hdcScreen == 0 {
		return false
	}
	defer procReleaseDC.Call(0, hdcScreen)

	hdcMem, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	if hdcMem == 0 {
		return false
	}
	defer procDeleteDC.Call(hdcMem)

	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = int32(w)
	bmi.BmiHeader.BiHeight = -int32(h) // top-down
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB

	var pvBits uintptr
	hBmp, _, _ := procCreateDIBSection.Call(hdcScreen, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&pvBits)), 0, 0)
	if hBmp == 0 || pvBits == 0 {
		if hBmp != 0 {
			procDeleteObject.Call(hBmp)
		}
		return false
	}
	defer procDeleteObject.Call(hBmp)

	oldBmp, _, _ := procSelectObject.Call(hdcMem, hBmp)
	defer procSelectObject.Call(hdcMem, oldBmp)

	pix := unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&pvBits))), w*h*4)
	// CreateDIBSection zeroes memory, so background is already 100% transparent (0,0,0,0)
	paintGuidesBitmap(pix, w, h, dpi, opts)

	ptDst := point{X: screenX, Y: screenY}
	sz := sizeWin{CX: int32(w), CY: int32(h)}
	ptSrc := point{X: 0, Y: 0}
	blend := blendFunction{
		BlendOp:             acSrcOver,
		BlendFlags:          0,
		SourceConstantAlpha: 255,
		AlphaFormat:         acSrcAlpha,
	}
	r, _, _ := procUpdateLayeredWindow.Call(
		hwnd,
		hdcScreen,
		uintptr(unsafe.Pointer(&ptDst)),
		uintptr(unsafe.Pointer(&sz)),
		hdcMem,
		uintptr(unsafe.Pointer(&ptSrc)),
		0,
		uintptr(unsafe.Pointer(&blend)),
		ulwAlpha,
	)
	return r != 0
}
