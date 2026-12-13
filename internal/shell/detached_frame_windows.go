//go:build windows

package shell

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/theme"
)

const (
	detachedCaptionDIP   = 24
	detachedEdgeDIP      = 2
	detachedMinWidthDIP  = 320
	detachedMinHeightDIP = 216
	detachedClassName    = "DDTHubDetachedFrame"
)

var (
	detachedClassOnce    sync.Once
	detachedClassErr     error
	detachedFramesByHWND sync.Map // HWND -> *detachedFrame. Only the shell UI thread mutates a frame.
	procDetachedIsWindow = modUser32.NewProc("IsWindow")
)

// The frame owns its own top-level HWND, never the main window's lifetime or
// visibility. The game remains in its original worker process above this HWND.
type detachedFrame struct {
	owner          *Window
	sessionID      string
	hwnd           uintptr
	title          detachedTitle
	hover, pressed string
	pinned         bool
	placing        bool // the caller will publish the final layout after cross-monitor placement
	dockDIP        int
	presets        []float64
	guideHWND      uintptr
	guideKey       overlayRenderKey
	guideX, guideY int32
}

// Avoid invalidating the title strip on unrelated account, chat and battle ticks.
type detachedTitle struct {
	name, server, speed, message                    string
	muted, accelerated, guides, power, grid, active bool
	palette                                         theme.NativeTheme
}

func newDetachedFrame(owner *Window, sessionID string) (*detachedFrame, error) {
	dpi := getDPI(owner.mainHWND)
	inst, _, _ := procGetModuleHandleW.Call(0)
	class, _ := syscall.UTF16PtrFromString(detachedClassName)
	detachedClassOnce.Do(func() {
		big, small := loadEmbeddedAppIcons(dpi)
		cursor, _, _ := procLoadCursorW.Call(0, idcArrow)
		wc := wndClassExW{
			CbSize: uint32(unsafe.Sizeof(wndClassExW{})), Style: csDblClks | csHRedraw | csVRedraw,
			LpfnWndProc: syscall.NewCallback(detachedFrameWndProc), HInstance: inst,
			HIcon: big, HIconSm: small, HCursor: cursor, LpszClassName: class,
		}
		if ok, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); ok == 0 {
			detachedClassErr = fmt.Errorf("注册独立窗口失败: %w", err)
		}
	})
	if detachedClassErr != nil {
		return nil, detachedClassErr
	}
	w, h := detachedDefaultSize(owner.mainHWND, dpi, 1000, 0)
	title, _ := syscall.UTF16PtrFromString("DDT Hub")
	var ex uintptr
	if owner.taskbar != nil {
		ex = wsExToolWindowShell
	}
	hwnd, _, err := procCreateWindowExW.Call(ex, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(title)),
		wsOverlappedWindow|wsClipChildren|wsClipSiblings, cwUseDefault, cwUseDefault, uintptr(w), uintptr(h), 0, 0, inst, 0)
	if hwnd == 0 {
		return nil, fmt.Errorf("创建独立窗口失败: %w", err)
	}
	f := &detachedFrame{owner: owner, sessionID: sessionID, hwnd: hwnd}
	detachedFramesByHWND.Store(hwnd, f)
	return f, nil
}

func detachedDefaultSize(hwnd uintptr, dpi uint32, targetWidth, dockDIP int) (int, int) {
	mi, _ := detachedMonitorInfo(hwnd)
	return detachedPresetSize(mi.RcWork, dpi, targetWidth, dockDIP)
}

func detachedPresetSize(work rect, dpi uint32, targetWidth, dockDIP int) (int, int) {
	edge, bar := scaleDIP(detachedEdgeDIP, dpi), scaleDIP(detachedCaptionDIP, dpi)
	dock := scaleDIP(max(0, dockDIP), dpi)
	w, h := scaleDIP(targetWidth, dpi), scaleDIP(targetWidth*3/5, dpi)
	if work.Right > work.Left && work.Bottom > work.Top {
		available := int(work.Bottom - work.Top)
		dock = min(dock, available/3)
		w = min(w, int(work.Right-work.Left)-edge*2)
		h = min(h, available-bar-edge-dock)
	}
	w, h = fitExact5x3(w, h)
	base := h + bar + edge
	// The dock consumes at most a third of the final height, i.e. half
	// the height of the game plus its frame.
	return w + edge*2, base + min(dock, base/2)
}

func detachedMonitorInfo(hwnd uintptr) (monitorInfo, bool) {
	monitor, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultNear)
	mi := monitorInfo{CbSize: uint32(unsafe.Sizeof(monitorInfo{}))}
	ok, _, _ := procGetMonitorInfoW.Call(monitor, uintptr(unsafe.Pointer(&mi)))
	return mi, ok != 0
}

func (f *detachedFrame) update(v SessionView, p account.Preferences) {
	name := strings.TrimSpace(v.Remark)
	if name == "" {
		name = v.RoleNick
	}
	if name == "" {
		name = v.Username
	}
	server := v.ServerShort
	if server == "" {
		server = v.ServerName
	}
	speed := v.EffectiveSpeed
	if speed <= 0 {
		speed = 1
	}
	t := detachedTitle{name: name, server: server, speed: strconv.FormatFloat(speed, 'f', -1, 64) + "×",
		muted: v.Muted, accelerated: speed != 1, guides: p.GuidesEnabled || p.HeightGuidesEnabled, power: p.PowerTableEnabled,
		grid: p.HomeLayout == "launchpad", active: v.Active, palette: f.owner.nativeTheme}
	switch v.Stage {
	case "error":
		t.message = "登录失败，可从更多菜单刷新"
		if v.Error != "" {
			t.message = v.Error
		}
	case "logging_in", "resolving", "loading":
		t.message = "正在加载游戏…"
	case "browser_login":
		t.message = "正在打开登录页…"
	}
	f.presets = p.SpeedPresets
	if f.title == t || f.hwnd == 0 {
		return
	}
	prev := f.title
	f.title = t
	if t.name != prev.name || t.server != prev.server {
		text, _ := syscall.UTF16PtrFromString(strings.TrimSpace(name+"  "+server) + " — DDT Hub")
		procSetWindowTextW.Call(f.hwnd, uintptr(unsafe.Pointer(text)))
		if g := f.owner.frames[f.sessionID]; g != nil && g.previewHost != 0 {
			procPostMessageW.Call(g.previewHost, flashhost.WmHostPreviewTitle, f.hwnd, 0)
		}
	}
	if prev.palette != t.palette || prev.message != t.message || prev.active != t.active {
		applyWindowDarkTitlebar(f.hwnd, t.palette.DarkTitlebar)
		procInvalidateRect.Call(f.hwnd, 0, 0)
	} else {
		f.redrawTitle()
	}
}

func (f *detachedFrame) show(activate bool) {
	if f.hwnd == 0 {
		return
	}
	iconic, _, _ := procIsIconic.Call(f.hwnd)
	visible, _, _ := procIsWindowVisible.Call(f.hwnd)
	if iconic != 0 || visible == 0 {
		cmd := uintptr(swShowNoActivate)
		if activate {
			cmd = swRestore
		}
		procShowWindow.Call(f.hwnd, cmd)
		if f.pinned {
			f.setPinned(true)
		}
	}
	if activate {
		procSetForegroundWindow.Call(f.hwnd)
	}
}

func (f *detachedFrame) releaseHost(host uintptr) {
	if host == 0 || f.hwnd == 0 {
		return
	}
	if owner, _, _ := procGetWindowLongPtrShell.Call(host, gwlpHwndParentShell); owner == f.hwnd {
		procSetWindowLongPtrShell.Call(host, gwlpHwndParentShell, 0)
	}
}

func (f *detachedFrame) destroy() {
	if f.hwnd == 0 {
		return
	}
	f.destroyGuides()
	hwnd := f.hwnd
	f.hwnd = 0
	detachedFramesByHWND.Delete(hwnd)
	procDestroyWindow.Call(hwnd)
}

func (f *detachedFrame) destroyGuides() {
	if f.guideHWND != 0 {
		procDestroyWindow.Call(f.guideHWND)
		f.guideHWND = 0
		f.guideKey = overlayRenderKey{}
	}
}

func (f *detachedFrame) syncGuides(v SessionView, p account.Preferences, host uintptr) {
	if f.guideHWND != 0 {
		// A worker reload may already have destroyed its owned overlay.
		if ok, _, _ := procDetachedIsWindow.Call(f.guideHWND); ok == 0 {
			f.guideHWND = 0
			f.guideKey = overlayRenderKey{}
		}
	}
	if f.hwnd == 0 || host == 0 || v.Stage != "online" || !v.InBattle || (!p.GuidesEnabled && !p.HeightGuidesEnabled) {
		f.destroyGuides()
		return
	}
	lay := f.stage()
	if !lay.HostVisible {
		if f.guideHWND != 0 {
			procShowWindow.Call(f.guideHWND, swHide)
		}
		return
	}
	if f.guideHWND == 0 {
		f.guideHWND = createGuidesWindow(host)
		if f.guideHWND == 0 {
			return
		}
		configureOverlayWindowAffinity(f.guideHWND, p)
	}
	moveGuidesSurface(f.guideHWND, host, lay, p, &f.guideKey, &f.guideX, &f.guideY)
	if vis, _, _ := procIsWindowVisible.Call(f.guideHWND); vis == 0 && f.guideKey.w > 0 {
		procSetWindowPos.Call(f.guideHWND, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoZOrder|swpShowWindowShell|swpNoActivate)
	}
}

func detachedGameRect(w, h int, dpi uint32) rect {
	edge, bar := scaleDIP(detachedEdgeDIP, dpi), scaleDIP(detachedCaptionDIP, dpi)
	g, _, _ := ComputeStageAndRulerInWorkspace(w-2*edge, h-bar-edge, dpi, false)
	g.Left += int32(edge)
	g.Right += int32(edge)
	g.Top += int32(bar)
	g.Bottom += int32(bar)
	return g
}

func detachedDockRect(w, h int, dpi uint32, dockDIP int) rect {
	edge := scaleDIP(detachedEdgeDIP, dpi)
	height := min(scaleDIP(dockDIP, dpi), h/3, h-edge-scaleDIP(detachedCaptionDIP, dpi)-3)
	if height <= 0 || w <= 2*edge {
		return rect{}
	}
	return rect{int32(edge), int32(h - edge - height), int32(w - edge), int32(h - edge)}
}

func (f *detachedFrame) dockRect() rect {
	if f.hwnd == 0 || f.dockDIP <= 0 {
		return rect{}
	}
	var rc rect
	procGetClientRect.Call(f.hwnd, uintptr(unsafe.Pointer(&rc)))
	return detachedDockRect(int(rc.Right), int(rc.Bottom), getDPI(f.hwnd), f.dockDIP)
}

func (f *detachedFrame) stage() StageLayoutInfo {
	lay := StageLayoutInfo{MainHWND: f.hwnd}
	var rc rect
	if f.hwnd == 0 {
		return lay
	}
	procGetWindowRect.Call(f.hwnd, uintptr(unsafe.Pointer(&rc)))
	lay.MainLeft, lay.MainTop, lay.MainRight, lay.MainBottom = rc.Left, rc.Top, rc.Right, rc.Bottom
	if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic != 0 {
		return lay
	}
	visible, _, _ := procIsWindowVisible.Call(f.hwnd)
	procGetClientRect.Call(f.hwnd, uintptr(unsafe.Pointer(&rc)))
	dpi := getDPI(f.hwnd)
	dock := detachedDockRect(int(rc.Right), int(rc.Bottom), dpi, f.dockDIP)
	g := detachedGameRect(int(rc.Right), int(rc.Bottom-(dock.Bottom-dock.Top)), dpi)
	pt := point{X: g.Left, Y: g.Top}
	procClientToScreen.Call(f.hwnd, uintptr(unsafe.Pointer(&pt)))
	lay.StageX, lay.StageY = pt.X, pt.Y
	lay.StageW, lay.StageH = g.Right-g.Left, g.Bottom-g.Top
	lay.HostVisible = visible != 0 && lay.StageW > 0 && lay.StageH > 0
	return lay
}

// Every button shares its physical bounds between painting and hit testing.
// The remaining caption (including account name) is always draggable.
type detachedButton struct {
	action, label string
	x, width      int
	symbol, on    bool
}

func (f *detachedFrame) buttons(width int, dpi uint32, zoomed bool) []detachedButton {
	out := make([]detachedButton, 0, 11)
	n := unscaleDIP(width, dpi)
	x := width - scaleDIP(detachedEdgeDIP, dpi)
	add := func(action, label string, w int, symbol, on bool) {
		px := scaleDIP(w, dpi)
		x -= px
		out = append(out, detachedButton{action, label, x, px, symbol, on})
	}
	sys := 32
	if n < 500 {
		sys = 26
	}
	add("close", "\uE8BB", sys, true, false)
	if zoomed {
		add("maximize", "\uE923", sys, true, false)
	} else {
		add("maximize", "\uE922", sys, true, false)
	}
	add("minimize", "\uE921", sys, true, false)
	x -= scaleDIP(4, dpi)
	add("more", "\uE712", 26, true, false)
	if n >= 560 && f.title.grid {
		add("manager", "管理", 40, false, false)
	}
	if n >= 435 {
		add("pin", "\uE718", 26, true, f.pinned)
	}
	if n >= 500 {
		add("power", "力度表", 46, false, f.title.power)
		add("guides", "辅助线", 46, false, f.title.guides)
	}
	add("speed", f.title.speed, 53, false, f.title.accelerated)
	mute := "\uE767"
	if f.title.muted {
		mute = "\uE74F"
	}
	add("mute", mute, 28, true, f.title.muted)
	return out
}

func (f *detachedFrame) buttonAt(x, y int) string {
	dpi := getDPI(f.hwnd)
	if y < 0 || y >= scaleDIP(detachedCaptionDIP, dpi) {
		return ""
	}
	var r rect
	procGetClientRect.Call(f.hwnd, uintptr(unsafe.Pointer(&r)))
	for _, b := range f.buttons(int(r.Right), dpi, false) {
		if x >= b.x && x < b.x+b.width {
			return b.action
		}
	}
	return ""
}

func (f *detachedFrame) redrawTitle() {
	var rc rect
	procGetClientRect.Call(f.hwnd, uintptr(unsafe.Pointer(&rc)))
	rc.Bottom = int32(scaleDIP(detachedCaptionDIP, getDPI(f.hwnd)))
	procInvalidateRect.Call(f.hwnd, uintptr(unsafe.Pointer(&rc)), 0)
}

func detachedFont(face string, dip int, dpi uint32) uintptr {
	ptr, _ := syscall.UTF16PtrFromString(face)
	font, _, _ := procCreateFontW.Call(uintptr(-scaleDIP(dip, dpi)), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, cleartypeQuality, 0, uintptr(unsafe.Pointer(ptr)))
	return font
}

func detachedText(dc, font, color uintptr, r rect, text string, flags uintptr) {
	if r.Right <= r.Left || text == "" {
		return
	}
	t, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	old, _, _ := procSelectObject.Call(dc, font)
	procSetTextColor.Call(dc, color)
	procSetBkMode.Call(dc, transparentBk)
	procDrawTextW.Call(dc, uintptr(unsafe.Pointer(t)), ^uintptr(0), uintptr(unsafe.Pointer(&r)), flags|dtNoPrefix)
	procSelectObject.Call(dc, old)
}

func detachedFill(dc, color uintptr, x, y, w, h int) {
	brush, _, _ := procCreateSolidBrush.Call(color)
	fillSolidRect(dc, brush, x, y, x+w, y+h)
	procDeleteObject.Call(brush)
}

func (f *detachedFrame) paint() {
	var ps paintStruct
	dc, _, _ := procBeginPaint.Call(f.hwnd, uintptr(unsafe.Pointer(&ps)))
	defer procEndPaint.Call(f.hwnd, uintptr(unsafe.Pointer(&ps)))
	var r rect
	procGetClientRect.Call(f.hwnd, uintptr(unsafe.Pointer(&r)))
	w, h := int(r.Right), int(r.Bottom)
	if dc == 0 || w <= 0 || h <= 0 {
		return
	}
	dpi := getDPI(f.hwnd)
	bar := scaleDIP(detachedCaptionDIP, dpi)
	t := f.title
	bg := parseHexColorBGR(t.palette.RulerBgColor, 0xFAFAFA)
	fg := parseHexColorBGR(t.palette.RulerTextColor, 0x252525)
	accent := parseHexColorBGR(t.palette.SashHotColor, 0xB86600)
	edge := parseHexColorBGR(t.palette.SashColor, 0xDCDCDC)
	if t.active {
		edge = accent
	}
	font := detachedFont("Microsoft YaHei UI", 12, dpi)
	defer procDeleteObject.Call(font)
	if ps.RcPaint.Bottom > int32(bar) {
		detachedFill(dc, parseHexColorBGR(t.palette.StageBgColor, bg), 0, bar, w, h-bar)
		detachedFill(dc, edge, 0, bar, 1, h-bar)
		detachedFill(dc, edge, w-1, bar, 1, h-bar)
		detachedFill(dc, edge, 0, h-1, w, 1)
		if t.message != "" {
			pad := int32(scaleDIP(16, dpi))
			bottom := r.Bottom
			if dock := detachedDockRect(w, h, dpi, f.dockDIP); dock.Top > 0 {
				bottom = dock.Top
			}
			detachedText(dc, font, fg, rect{pad, (bottom+int32(bar))/2 - pad, r.Right - pad, bottom - pad}, t.message, dtCenter|dtWordBreak|dtEndEllipsis)
		}
		if f.dockDIP > 0 {
			f.paintPowerDock(dc)
		}
	}
	if ps.RcPaint.Top >= int32(bar) {
		return
	}
	// Buffer only the caption, never a game-sized surface on hover or resize.
	mem, _, _ := procCreateCompatibleDC.Call(dc)
	if mem == 0 {
		return
	}
	defer procDeleteDC.Call(mem)
	bmp, _, _ := procCreateCompatibleBitmap.Call(dc, uintptr(w), uintptr(bar))
	if bmp == 0 {
		return
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(mem, bmp)
	defer procSelectObject.Call(mem, old)
	symbol := detachedFont("Segoe MDL2 Assets", 11, dpi)
	defer procDeleteObject.Call(symbol)
	detachedFill(mem, bg, 0, 0, w, bar)
	zoomed, _, _ := procIsZoomed.Call(f.hwnd)
	buttons := f.buttons(w, dpi, zoomed != 0)
	const line = dtVCenter | dtSingleLine | dtEndEllipsis
	for _, b := range buttons {
		color, face := fg, font
		if b.symbol {
			face = symbol
		}
		if f.hover == b.action || b.on {
			fill := blendBGR(bg, fg, 10)
			if b.on {
				fill = blendBGR(bg, accent, 15)
				color = accent
			}
			if f.pressed == b.action {
				fill = blendBGR(bg, fg, 23)
			}
			if b.action == "close" {
				fill = 0x3828CB
				color = 0xFFFFFF
			}
			detachedFill(mem, fill, b.x, 1, b.width, bar-2)
		}
		detachedText(mem, face, color, rect{int32(b.x), 0, int32(b.x + b.width), int32(bar)}, b.label, line|dtCenter)
	}
	// Keep the server suffix even with a long remark.
	left := scaleDIP(8, dpi)
	limit := buttons[len(buttons)-1].x - scaleDIP(8, dpi)
	server := t.server
	switch f.hover {
	case "close":
		server = "关闭并收回"
		if t.grid {
			server = "退出当前账号"
		}
	case "speed":
		server = "右键选择倍率"
	case "pin":
		server = "窗口置顶"
		if f.pinned {
			server = "取消置顶"
		}
	}
	if server != "" {
		span := min((limit-left)/2, scaleDIP(105, dpi))
		if server != t.server {
			span = min(limit-left-scaleDIP(36, dpi), scaleDIP(105, dpi))
		}
		nameRect := rect{Right: int32(w), Bottom: int32(bar)}
		if s, err := syscall.UTF16PtrFromString(t.name); err == nil {
			prev, _, _ := procSelectObject.Call(mem, font)
			procDrawTextW.Call(mem, uintptr(unsafe.Pointer(s)), ^uintptr(0), uintptr(unsafe.Pointer(&nameRect)), dtSingleLine|dtCalcRect|dtNoPrefix)
			procSelectObject.Call(mem, prev)
		}
		sep := min(limit-span, left+int(nameRect.Right)+scaleDIP(10, dpi))
		detachedText(mem, font, blendBGR(fg, bg, 24), rect{int32(sep), 0, int32(sep + span), int32(bar)}, server, line)
		limit = sep - scaleDIP(6, dpi)
	}
	detachedText(mem, font, fg, rect{int32(left), 0, int32(limit), int32(bar)}, t.name, line)
	detachedFill(mem, edge, 0, bar-1, w, 1)
	procBitBlt.Call(dc, 0, 0, uintptr(w), uintptr(bar), mem, 0, 0, srcCopy)
}

func (f *detachedFrame) setPinned(pinned bool) {
	if f.hwnd == 0 {
		return
	}
	// SetWindowPos can succeed without setting WS_EX_TOPMOST before the
	// first ShowWindow. Keep the requested state and apply it on reveal.
	if visible, _, _ := procIsWindowVisible.Call(f.hwnd); visible == 0 {
		f.pinned = pinned
		return
	}
	level := uintptr(hwndTopMost)
	if !pinned {
		level = hwndNoTopMost
	}
	const wsExTopmost = 8
	// SetWindowPos may succeed without moving an inactive window into the
	// topmost band. Always reflect the effective style on the caption.
	procSetWindowPos.Call(f.hwnd, level, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)
	style, _, _ := procGetWindowLongW.Call(f.hwnd, gwlExStyle)
	f.pinned = style&wsExTopmost != 0
	f.redrawTitle()
}

func (f *detachedFrame) action(id string) {
	if f.hwnd == 0 || f.owner.closingMain || (f.placing && id == "layout") {
		return
	}
	switch id {
	case "close", "manager", "reload", "minimize", "focus", "layout":
	default:
		defer f.restoreGameFocus()
	}
	switch id {
	case "more":
		f.menu(false)
	case "minimize":
		procShowWindow.Call(f.hwnd, 6) // SW_MINIMIZE
	case "maximize":
		if zoomed, _, _ := procIsZoomed.Call(f.hwnd); zoomed != 0 {
			procShowWindow.Call(f.hwnd, swRestore)
		} else {
			procShowWindow.Call(f.hwnd, swMaximize)
		}
	case "pin":
		f.setPinned(!f.pinned)
	case "speeds":
		f.menu(true)
	case "800", "1000", "1250", "1500":
		width, _ := strconv.Atoi(id)
		if z, _, _ := procIsZoomed.Call(f.hwnd); z != 0 {
			procShowWindow.Call(f.hwnd, swRestore)
		}
		w, h := detachedDefaultSize(f.hwnd, getDPI(f.hwnd), width, f.dockDIP)
		var r rect
		procGetWindowRect.Call(f.hwnd, uintptr(unsafe.Pointer(&r)))
		x, y := int(r.Left), int(r.Top)
		if mi, ok := detachedMonitorInfo(f.hwnd); ok {
			x = max(int(mi.RcWork.Left), min(x, int(mi.RcWork.Right)-w))
			y = max(int(mi.RcWork.Top), min(y, int(mi.RcWork.Bottom)-h))
		}
		procSetWindowPos.Call(f.hwnd, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpNoZOrder|swpNoActivate)
	default:
		f.owner.detachedActionOnUI(f.sessionID, id)
	}
}

// A clicked caption or a completed drag leaves the keyboard on our outer
// frame. Give it back only while that exact frame still owns the foreground.
func (f *detachedFrame) restoreGameFocus() {
	if f.hwnd == 0 || f.owner.closingMain || f.owner.mgr == nil || f.pressed != "" {
		return
	}
	if fg, _, _ := procGetForegroundWindow.Call(); fg != f.hwnd {
		return
	}
	if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic != 0 {
		return
	}
	host := f.owner.mgr.SessionHostHWND(f.sessionID)
	if !isWorkerWindowActivable(host) {
		return
	}
	if owner, _, _ := procGetWindowShell.Call(host, gwOwnerShell); owner != f.hwnd {
		return
	}
	procSetForegroundWindow.Call(host)
	procPostMessageW.Call(host, flashhost.WmHostActivateFocus, 0, 0)
}

func (f *detachedFrame) menu(speedOnly bool) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	var keys []string
	add := func(key, label string, checked bool) {
		flags := uintptr(mfString)
		if checked {
			flags |= 0x8
		} // MF_CHECKED
		str, _ := syscall.UTF16PtrFromString(label)
		keys = append(keys, key)
		procAppendMenuW.Call(menu, flags, uintptr(len(keys)), uintptr(unsafe.Pointer(str)))
	}
	sep := func() { procAppendMenuW.Call(menu, mfSeparator, 0, 0) }
	if speedOnly {
		add("speed", "本窗口变速", f.title.accelerated)
		add("scope", "快捷键跟随全局变速", f.owner.mgr.Store().Preferences().SpeedScope != "active")
		sep()
		for _, value := range append([]float64{1}, f.presets...) {
			label := strconv.FormatFloat(value, 'f', -1, 64)
			add("speed:"+label, label+"×", f.title.speed == label+"×")
		}
	} else {
		add("mute", "静音", f.title.muted)
		add("speeds", "变速倍率…", f.title.accelerated)
		add("guides", "辅助线（全局）", f.title.guides)
		add("power", "力度表（本窗口）", f.title.power)
		add("pin", "窗口置顶", f.pinned)
		sep()
		for _, w := range []int{800, 1000, 1250, 1500} {
			add(strconv.Itoa(w), fmt.Sprintf("%d × %d", w, w*3/5), false)
		}
		sep()
		add("reload", "刷新游戏", false)
		add("manager", "打开账号管理器", false)
	}
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	const returnCmd = 0x100
	procSetForegroundWindow.Call(f.hwnd)
	id, _, _ := procTrackPopupMenu.Call(menu, tpmRightBtn|returnCmd, uintptr(pt.X), uintptr(pt.Y), 0, f.hwnd, 0)
	if f.hwnd == 0 {
		return
	}
	procPostMessageW.Call(f.hwnd, wmNull, 0, 0)
	if id > 0 && id <= uintptr(len(keys)) {
		f.action(keys[id-1])
	}
}

func detachedResizeHit(x, y, w, h int, dpi uint32) uintptr {
	edge, corner := scaleDIP(detachedEdgeDIP, dpi), scaleDIP(9, dpi)
	left, right, top, bottom := x < edge, x >= w-edge, y < edge, y >= h-edge
	switch {
	case (left || top) && x < corner && y < corner:
		return 13 // HTTOPLEFT
	case (right || top) && x >= w-corner && y < corner:
		return 14
	case (left || bottom) && x < corner && y >= h-corner:
		return 16
	case (right || bottom) && x >= w-corner && y >= h-corner:
		return 17
	case left:
		return 10
	case right:
		return 11
	case top:
		return 12
	case bottom:
		return 15
	}
	return 0
}

const (
	detachedHTCaption   = 2
	detachedHTMaxButton = 9
)

func (f *detachedFrame) hitTest(lp uintptr) uintptr {
	p := point{int32(int16(lp)), int32(int16(lp >> 16))}
	procScreenToClient.Call(f.hwnd, uintptr(unsafe.Pointer(&p)))
	x, y, dpi := int(p.X), int(p.Y), getDPI(f.hwnd)
	if zoom, _, _ := procIsZoomed.Call(f.hwnd); zoom == 0 {
		var r rect
		procGetClientRect.Call(f.hwnd, uintptr(unsafe.Pointer(&r)))
		if hit := detachedResizeHit(x, y, int(r.Right), int(r.Bottom), dpi); hit != 0 {
			return hit
		}
	}
	if y < scaleDIP(detachedCaptionDIP, dpi) {
		switch f.buttonAt(x, y) {
		case "":
			return detachedHTCaption
		case "maximize":
			return detachedHTMaxButton // Windows 11 snap flyout
		}
	}
	return htClient
}

func (f *detachedFrame) hoverButton(action string) {
	if action == f.hover {
		return
	}
	f.hover = action
	if action != "" {
		flags := uint32(tmeLeave)
		if action == "maximize" {
			flags |= 0x10
		} // TME_NONCLIENT
		t := trackMouseEvent{CbSize: uint32(unsafe.Sizeof(trackMouseEvent{})), DwFlags: flags, HwndTrack: f.hwnd}
		procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&t)))
	}
	f.redrawTitle()
}

// WM_GETMINMAXINFO already targets the work area. Only trim an actual
// overhang from Windows, never subtract another frame from a correct rect.
func detachedMaxClient(proposed, work rect) rect {
	r := rect{max(proposed.Left, work.Left), max(proposed.Top, work.Top), min(proposed.Right, work.Right), min(proposed.Bottom, work.Bottom)}
	if r.Left >= r.Right || r.Top >= r.Bottom {
		return proposed
	}
	return r
}

func detachedFrameWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	const (
		wmNCCalcSize     = 0x83
		wmNCHitTest      = 0x84
		wmNCActivate     = 0x86
		wmNCMouseMove    = 0xA0
		wmNCLButtonDown  = 0xA1
		wmNCRButtonUp    = 0xA5
		wmNCMouseLeave   = 0x2A2
		wmCaptureChanged = 0x215
	)
	// Keep the standard overlapped style for native sizing, task switcher,
	// keyboard system commands and snap, but own every client pixel.
	switch msg {
	case wmNCCalcSize:
		if wp != 0 && lp != 0 {
			if zoomed, _, _ := procIsZoomed.Call(hwnd); zoomed != 0 {
				if mi, ok := detachedMonitorInfo(hwnd); ok {
					// NCCALCSIZE_PARAMS starts with rgrc[0].
					rc := (*rect)(*(*unsafe.Pointer)(unsafe.Pointer(&lp)))
					*rc = detachedMaxClient(*rc, mi.RcWork)
				}
			}
		}
		return 0
	case wmNCActivate:
		lp = ^uintptr(0) // suppress the standard frame repaint
	case wmGetMinMaxInfo:
		if lp != 0 {
			mmi := (*minMaxInfo)(*(*unsafe.Pointer)(unsafe.Pointer(&lp)))
			dpi := getDPI(hwnd)
			mmi.PtMinTrackSize = point{int32(scaleDIP(detachedMinWidthDIP, dpi)), int32(scaleDIP(detachedMinHeightDIP, dpi))}
			if mi, ok := detachedMonitorInfo(hwnd); ok {
				mmi.PtMaxPosition = point{mi.RcWork.Left - mi.RcMonitor.Left, mi.RcWork.Top - mi.RcMonitor.Top}
				mmi.PtMaxSize = point{mi.RcWork.Right - mi.RcWork.Left, mi.RcWork.Bottom - mi.RcWork.Top}
			}
			return 0
		}
	case wmEraseBkgnd:
		return 1
	}
	if raw, ok := detachedFramesByHWND.Load(hwnd); ok {
		f := raw.(*detachedFrame)
		x, y := int(int16(lp)), int(int16(lp>>16))
		if f.dockDIP > 0 && f.powerDockMessage(msg, wp, lp) {
			return 0
		}
		switch msg {
		case wmPaint:
			f.paint()
			return 0
		case wmClose:
			f.action("close")
			return 0
		case wmNCHitTest:
			return f.hitTest(lp)
		case wmNCMouseMove:
			if wp == detachedHTMaxButton {
				f.hoverButton("maximize")
			} else {
				f.hoverButton("")
			}
		case wmNCLButtonDown, wmLButtonDown, wmLButtonDblClk:
			if msg == wmNCLButtonDown && wp != detachedHTMaxButton {
				break
			}
			if msg == wmNCLButtonDown {
				f.pressed = "maximize"
			} else {
				f.pressed = f.buttonAt(x, y)
			}
			if f.pressed != "" {
				procSetCapture.Call(hwnd)
				f.redrawTitle()
				return 0
			}
		case wmLButtonUp:
			action := f.pressed
			if action != "" {
				f.pressed = ""
				procReleaseCapture.Call()
				f.redrawTitle()
				if f.buttonAt(x, y) == action {
					f.action(action)
				}
				return 0
			}
		case wmCaptureChanged:
			if f.pressed != "" {
				f.pressed = ""
				f.redrawTitle()
			}
		case wmMouseMove:
			f.hoverButton(f.buttonAt(x, y))
		case wmMouseLeave, wmNCMouseLeave:
			if (msg == wmNCMouseLeave) == (f.hover == "maximize") {
				f.hoverButton("")
			}
		case wmRButtonUp:
			if y < scaleDIP(detachedCaptionDIP, getDPI(hwnd)) {
				f.menu(f.buttonAt(x, y) == "speed")
				return 0
			}
		case wmNCRButtonUp:
			if wp == detachedHTCaption {
				f.menu(false)
				return 0
			}
		case wmDpiChanged:
			if f.placing {
				return 0
			}
			if lp != 0 {
				r := (*rect)(*(*unsafe.Pointer)(unsafe.Pointer(&lp)))
				procSetWindowPos.Call(hwnd, 0, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), swpNoActivate|swpNoZOrder)
			}
			f.action("layout")
			return 0
		case wmMove, wmSize:
			f.action("layout")
		case wmExitSizeMove, flashhost.WmShellWorkerPresented:
			f.action("layout")
			f.restoreGameFocus()
		case flashhost.WmShellRestorePreview:
			if g := f.owner.frames[f.sessionID]; g != nil && g.previewHost == wp && wp != 0 && !f.owner.closingMain {
				f.show(true)
			}
			return 0
		case wmActivate:
			if wp&0xffff != 0 && wp>>16 == 0 {
				f.action("focus")
				// WA_CLICKACTIVE is handled after button release or move/size.
				if wp&0xffff == 1 {
					f.owner.runOnUI(f.restoreGameFocus)
				}
			}
		case wmKeyDown, wmSysKeyDown:
			if lp&(1<<30) == 0 && f.owner.mgr != nil && f.owner.detachedAcceleratorOnUI(f.sessionID, uint(wp)) {
				return 0
			}
		case flashhost.WmShellWorkerActivated, flashhost.WmShellSwitchSession, flashhost.WmShellCycleSession, flashhost.WmShellHotkey:
			if !f.owner.closingMain {
				f.owner.detachedHotkeyOnUI(f.sessionID, msg, wp, lp)
			}
			return 0
		case wmDestroy:
			detachedFramesByHWND.Delete(hwnd)
			f.hwnd = 0
		}
	}
	result, _, _ := procDefWindowProcW.Call(hwnd, msg, wp, lp)
	return result
}
