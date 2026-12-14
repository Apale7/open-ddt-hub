//go:build windows

package shell

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/theme"
)

const (
	mainCaptionDIP        = 26
	mainTopResizeDIP      = 4
	mainTopBtnResizeDIP   = 2
	mainCornerResizeDIP   = 10
	mainSysBtnWidthDIP    = 36
	mainSysBtnCompactDIP  = 30
	mainTopBorderAlphaFix = 1

	wmNCCalcSizeMain     = 0x0083
	wmNCHitTestMain      = 0x0084
	wmNCActivateMain     = 0x0086
	wmNCMouseMoveMain    = 0x00A0
	wmNCLButtonDownMain  = 0x00A1
	wmNCRButtonUpMain    = 0x00A5
	wmCaptureChangedMain = 0x0215
	wmNCMouseLeaveMain   = 0x02A2

	htCaptionMain   = 2
	htMaxButtonMain = 9
	htTopMain       = 12
	htTopLeftMain   = 13
	htTopRightMain  = 14

	smCXFrameMain        = 32
	smCYFrameMain        = 33
	smCXPaddedBorderMain = 92

	dwmwaWindowCornerPrefMain = 33
	dwmwcpRoundMain           = 2
	swpFrameChangedMain       = 0x0020
	sizeRestoredMain          = 0
	sizeMinimizedMain         = 1
	sizeMaximizedMain         = 2
)

var (
	procGetSystemMetricsMain       = modUser32.NewProc("GetSystemMetrics")
	procGetSystemMetricsForDpiMain = modUser32.NewProc("GetSystemMetricsForDpi")
	procDrawIconExMain             = modUser32.NewProc("DrawIconEx")
	procIsWindowMain               = modUser32.NewProc("IsWindow")
)

type mainTitleButton struct {
	id     string
	label  string
	x      int
	width  int
	symbol bool
	menu   bool
	on     bool
	right  bool
}

func getSystemMetricForDPI(index int, dpi uint32) int {
	if dpi >= 48 && procGetSystemMetricsForDpiMain.Find() == nil {
		v, _, _ := procGetSystemMetricsForDpiMain.Call(uintptr(index), uintptr(dpi))
		return int(int32(v))
	}
	v, _, _ := procGetSystemMetricsMain.Call(uintptr(index))
	return int(int32(v))
}

func mainFrameBorderMetrics(dpi uint32) (frameX, frameY int) {
	pad := getSystemMetricForDPI(smCXPaddedBorderMain, dpi)
	fx := getSystemMetricForDPI(smCXFrameMain, dpi) + pad
	fy := getSystemMetricForDPI(smCYFrameMain, dpi) + pad
	if fx < 4 {
		fx = scaleDIP(7, dpi)
	}
	if fy < 4 {
		fy = scaleDIP(7, dpi)
	}
	return fx, fy
}

// mainNonClientInsets returns the retained native Win32 frame insets for the main window.
// When windowed, left/right/bottom keep native invisible resize borders, DWM shadow, and Win11 rounded corners,
// while top is 0 so the standard OS titlebar is fully replaced by our compact custom menu bar.
// When maximized, all 4 insets are 0 and client bounds clamp exactly to the monitor work area.
func mainNonClientInsets(_ uintptr, dpi uint32, zoomed bool) (ncLeft, ncTop, ncRight, ncBottom int) {
	if zoomed {
		return 0, 0, 0, 0
	}
	fx, fy := mainFrameBorderMetrics(dpi)
	return fx, 0, fx, fy
}

func mainTopInsetPx(dpi uint32) int {
	return scaleDIP(mainCaptionDIP, dpi)
}

func adjustMainWindowRectForDPI(rc *rect, dpi uint32, zoomed bool) {
	ncL, ncT, ncR, ncB := mainNonClientInsets(0, dpi, zoomed)
	rc.Left -= int32(ncL)
	rc.Top -= int32(ncT)
	rc.Right += int32(ncR)
	rc.Bottom += int32(ncB)
}

func maxMainClientArea(hwnd uintptr, dpi uint32) (int, int) {
	var hMon uintptr
	if hwnd != 0 {
		hMon, _, _ = procMonitorFromWindow.Call(hwnd, monitorDefaultNear)
	}
	if hMon == 0 {
		hMon, _, _ = procMonitorFromPoint.Call(0, monitorDefaultPrim)
	}
	if hMon == 0 {
		return 0, 0
	}
	var mi monitorInfo
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	if ok, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); ok == 0 {
		return 0, 0
	}
	return int(mi.RcWork.Right - mi.RcWork.Left), int(mi.RcWork.Bottom - mi.RcWork.Top)
}

func applyMainWindowCorners(hwnd uintptr) {
	if hwnd == 0 || procDwmSetWindowAttrib.Find() != nil {
		return
	}
	pref := uint32(dwmwcpRoundMain)
	_, _, _ = procDwmSetWindowAttrib.Call(hwnd, dwmwaWindowCornerPrefMain, uintptr(unsafe.Pointer(&pref)), unsafe.Sizeof(pref))
}

func (w *Window) mainTitlebarButtons(width int, dpi uint32, zoomed bool) (buttons []mainTitleButton, dragLeft, dragRight int) {
	out := make([]mainTitleButton, 0, 12)
	widthDIP := unscaleDIP(width, dpi)

	// Left side: compact app icon + native dropdown menu strip.
	lx := scaleDIP(4, dpi)
	addLeft := func(id, label string, wDIP int, menu bool) {
		px := scaleDIP(wDIP, dpi)
		out = append(out, mainTitleButton{
			id:    id,
			label: label,
			x:     lx,
			width: px,
			menu:  menu,
		})
		lx += px
	}
	addLeft("appicon", "", 24, false)
	addLeft("menu:workbench", "工作台", 48, true)
	if widthDIP >= 340 {
		addLeft("menu:window", "窗口", 38, true)
		addLeft("menu:tools", "工具", 38, true)
	}
	dragLeft = lx + scaleDIP(8, dpi)

	// Right side: standard window caption buttons + compact high-frequency quick toggles.
	rx := width
	addRight := func(id, label string, wDIP int, symbol, on bool) {
		px := scaleDIP(wDIP, dpi)
		rx -= px
		out = append(out, mainTitleButton{
			id:     id,
			label:  label,
			x:      rx,
			width:  px,
			symbol: symbol,
			on:     on,
			right:  true,
		})
	}

	sysW := mainSysBtnWidthDIP
	if widthDIP < 560 {
		sysW = mainSysBtnCompactDIP
	}
	addRight("close", "\uE8BB", sysW, true, false)
	if zoomed {
		addRight("maximize", "\uE923", sysW, true, false)
	} else {
		addRight("maximize", "\uE922", sysW, true, false)
	}
	addRight("minimize", "\uE921", sysW, true, false)
	rx -= scaleDIP(4, dpi)

	var prefs account.Preferences
	if w != nil && w.mgr != nil {
		prefs = w.mgr.Store().Preferences()
	}

	if widthDIP >= 580 {
		addRight("settings", "\uE713", 28, true, false)
		muteGlyph := "\uE767"
		if prefs.GlobalMute {
			muteGlyph = "\uE74F"
		}
		addRight("mute", muteGlyph, 28, true, prefs.GlobalMute)
		addRight("pin", "\uE718", 28, true, w != nil && w.mainPinned)
	}
	if widthDIP >= 700 && w != nil && !w.launchpadMode {
		addRight("nomargin", "无白边", 48, false, prefs.LockStageAspect)
		addRight("sidebar", "\uE8A0", 28, true, w.collapsed)
	}

	dragRight = rx - scaleDIP(8, dpi)
	return out, dragLeft, dragRight
}

func (w *Window) mainTitleButtonAt(x, y int) string {
	if w == nil || w.mainHWND == 0 {
		return ""
	}
	dpi := getDPI(w.mainHWND)
	bar := mainTopInsetPx(dpi)
	if y < 0 || y >= bar {
		return ""
	}
	var rc rect
	procGetClientRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&rc)))
	zoomed, _, _ := procIsZoomed.Call(w.mainHWND)
	buttons, _, _ := w.mainTitlebarButtons(int(rc.Right-rc.Left), dpi, zoomed != 0)
	for _, b := range buttons {
		if x >= b.x && x < b.x+b.width {
			return b.id
		}
	}
	return ""
}

func mainTitleHitTestPure(x, y, clientW int, dpi uint32, zoomed bool, btnID string) uintptr {
	bar := mainTopInsetPx(dpi)
	if y < 0 || y >= bar {
		return htClient
	}
	if !zoomed {
		corner := scaleDIP(mainCornerResizeDIP, dpi)
		topBand := scaleDIP(mainTopResizeDIP, dpi)
		if btnID != "" {
			topBand = scaleDIP(mainTopBtnResizeDIP, dpi)
		}
		if y < topBand {
			if x < corner {
				return htTopLeftMain
			}
			if x >= clientW-corner {
				return htTopRightMain
			}
			return htTopMain
		}
	}
	switch btnID {
	case "":
		return htCaptionMain
	case "maximize":
		return htMaxButtonMain
	default:
		return htClient
	}
}

func (w *Window) mainHitTestOnUI(lParam uintptr) uintptr {
	if w == nil || w.mainHWND == 0 {
		return htClient
	}
	pt := point{X: int32(int16(lParam & 0xFFFF)), Y: int32(int16((lParam >> 16) & 0xFFFF))}
	procScreenToClient.Call(w.mainHWND, uintptr(unsafe.Pointer(&pt)))
	var rc rect
	procGetClientRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&rc)))
	cw := int(rc.Right - rc.Left)
	dpi := getDPI(w.mainHWND)
	bar := mainTopInsetPx(dpi)
	if int(pt.Y) < 0 || int(pt.Y) >= bar || int(pt.X) < 0 || int(pt.X) >= cw {
		return 0 // delegate to DefWindowProcW so native left/right/bottom borders work cleanly
	}
	zoomed, _, _ := procIsZoomed.Call(w.mainHWND)
	btnID := w.mainTitleButtonAt(int(pt.X), int(pt.Y))
	return mainTitleHitTestPure(int(pt.X), int(pt.Y), cw, dpi, zoomed != 0, btnID)
}

func (w *Window) redrawTitlebarOnUI() {
	if w == nil || w.mainHWND == 0 {
		return
	}
	var rc rect
	procGetClientRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&rc)))
	rc.Bottom = int32(mainTopInsetPx(getDPI(w.mainHWND)))
	procInvalidateRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&rc)), 0)
}

func (w *Window) hoverMainTitleButton(id string) {
	if id == w.titleHover {
		return
	}
	w.titleHover = id
	if id != "" {
		flags := uint32(tmeLeave)
		if id == "maximize" {
			flags |= 0x10 // TME_NONCLIENT
		}
		tme := trackMouseEvent{
			CbSize:    uint32(unsafe.Sizeof(trackMouseEvent{})),
			DwFlags:   flags,
			HwndTrack: w.mainHWND,
		}
		procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
	}
	w.redrawTitlebarOnUI()
}

func mainTitlebarPalette(nt theme.NativeTheme, active bool) (bg, fg, muted, accent, border uintptr) {
	stageBg := parseHexColorBGR(nt.StageBgColor, 0x00FAFAFA)
	sash := parseHexColorBGR(nt.SashColor, 0x00DCDCDC)
	accent = parseHexColorBGR(nt.SashHotColor, 0x00B86600)
	if nt.DarkTitlebar {
		bg = blendBGR(stageBg, sash, 28)
		fg = 0x00F3EDE6 // #E6EDF3
		muted = 0x00968376
		border = sash
	} else {
		bg = blendBGR(stageBg, sash, 45)
		fg = 0x001F1F1F
		muted = 0x00666666
		border = sash
	}
	if !active {
		fg = blendBGR(fg, bg, 32)
		muted = blendBGR(muted, bg, 38)
	}
	return
}

func (w *Window) mainTitleCenterText() (primary, secondary string) {
	switch w.titleHover {
	case "sidebar":
		if w.collapsed {
			return "展开侧栏", "Ctrl+B"
		}
		return "收起侧栏", "Ctrl+B"
	case "nomargin":
		if w.mgr != nil && w.mgr.Store().Preferences().LockStageAspect {
			return "强制无白边：开", "点击关闭 5:3 锁定（独立窗默认继承）"
		}
		return "强制无白边：关", "开启后消除留白（独立窗默认继承）"
	case "pin":
		if w.mainPinned {
			return "取消窗口置顶", ""
		}
		return "主窗口置顶", ""
	case "mute":
		if w.mgr != nil && w.mgr.Store().Preferences().GlobalMute {
			return "全局静音：开", "点击恢复游戏与提示音"
		}
		return "全局静音：关", "点击一键静音全部账号"
	case "settings":
		return "打开设置", ""
	}

	if w.launchpadMode {
		n := 0
		if w.mgr != nil {
			n = w.mgr.SessionCount()
		}
		if n > 0 {
			return fmt.Sprintf("网格模式 · %d 个账号运行中", n), ""
		}
		return "网格模式", ""
	}

	if w.mgr != nil {
		info := w.mgr.ActiveBackdropInfo()
		if info.HasActive {
			if lbl := backdropDisplayLabel(info); lbl != "" {
				if info.ServerShort != "" {
					return fmt.Sprintf("%s [%s]", lbl, info.ServerShort), ""
				}
				return lbl, ""
			}
		}
	}
	return "", ""
}

func (w *Window) paintMainTitlebarOnUI(hdc uintptr, width int, dpi uint32) {
	bar := mainTopInsetPx(dpi)
	if hdc == 0 || width <= 0 || bar <= 0 {
		return
	}
	memDC, _, _ := procCreateCompatibleDC.Call(hdc)
	if memDC == 0 {
		return
	}
	defer procDeleteDC.Call(memDC)
	bmp, _, _ := procCreateCompatibleBitmap.Call(hdc, uintptr(width), uintptr(bar))
	if bmp == 0 {
		return
	}
	defer procDeleteObject.Call(bmp)
	oldBmp, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, oldBmp)

	bg, fg, muted, accent, border := mainTitlebarPalette(w.nativeTheme, w.mainActive)
	detachedFill(memDC, bg, 0, 0, width, bar)

	font := detachedFont("Microsoft YaHei UI", 12, dpi)
	if font != 0 {
		defer procDeleteObject.Call(font)
	}
	symbol := detachedFont("Segoe MDL2 Assets", 10, dpi)
	if symbol != 0 {
		defer procDeleteObject.Call(symbol)
	}

	zoomed, _, _ := procIsZoomed.Call(w.mainHWND)
	buttons, dragLeft, dragRight := w.mainTitlebarButtons(width, dpi, zoomed != 0)

	const lineFlags = dtVCenter | dtSingleLine | dtEndEllipsis
	for _, b := range buttons {
		if b.id == "appicon" {
			if w.smallIcon != 0 {
				iconPx := scaleDIP(16, dpi)
				ix := b.x + (b.width-iconPx)/2
				iy := (bar - iconPx) / 2
				procDrawIconExMain.Call(memDC, uintptr(ix), uintptr(iy), w.smallIcon, uintptr(iconPx), uintptr(iconPx), 0, 0, 0x0003 /* DI_NORMAL */)
			}
			continue
		}

		color := fg
		face := font
		if b.symbol && symbol != 0 {
			face = symbol
		}

		hovered := w.titleHover == b.id
		pressed := w.titlePressed == b.id
		if hovered || pressed || b.on {
			fill := blendBGR(bg, fg, 10)
			if b.on {
				fill = blendBGR(bg, accent, 16)
				color = accent
			}
			if pressed {
				fill = blendBGR(bg, fg, 22)
			}
			if b.id == "close" && (hovered || pressed) {
				fill = 0x003828CB // Windows red close hover (#CB2838 in BGR)
				color = 0x00FFFFFF
			}
			padY := 1
			if b.id == "close" || b.id == "maximize" || b.id == "minimize" {
				padY = 0
			}
			detachedFill(memDC, fill, b.x, padY, b.width, bar-padY-1)
		}
		detachedText(memDC, face, color, rect{int32(b.x), 0, int32(b.x + b.width), int32(bar - 1)}, b.label, lineFlags|dtCenter)
	}

	// Render centered / left-aligned title & context summary inside the draggable band.
	if dragRight > dragLeft+scaleDIP(40, dpi) {
		primary, secondary := w.mainTitleCenterText()
		text := primary
		if secondary != "" {
			text = primary + "  ·  " + secondary
		}
		textCol := muted
		if w.titleHover != "" && w.titleHover != "appicon" && !strings.HasPrefix(w.titleHover, "menu:") &&
			w.titleHover != "close" && w.titleHover != "maximize" && w.titleHover != "minimize" {
			textCol = fg
		}
		detachedText(memDC, font, textCol, rect{int32(dragLeft), 0, int32(dragRight), int32(bar - 1)}, text, lineFlags|dtCenter)
	}

	// Crisp 1px bottom hairline separating the top menu bar from sidebar & stage.
	detachedFill(memDC, border, 0, bar-1, width, 1)
	procBitBlt.Call(hdc, 0, 0, uintptr(width), uintptr(bar), memDC, 0, 0, srcCopy)
}

func (w *Window) setMainPinnedOnUI(pinned bool) {
	if w == nil || w.mainHWND == 0 {
		return
	}
	level := uintptr(hwndTopMost)
	if !pinned {
		level = hwndNoTopMost
	}
	const wsExTopmostMain = 0x00000008
	procSetWindowPos.Call(w.mainHWND, level, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)
	ex, _, _ := procGetWindowLongW.Call(w.mainHWND, gwlExStyle)
	w.mainPinned = (ex & wsExTopmostMain) != 0
	w.redrawTitlebarOnUI()
}

func (w *Window) restoreMainGameFocusOnUI() {
	if w == nil || w.mainHWND == 0 || w.closingMain || w.launchpadMode || w.mgr == nil {
		return
	}
	if fg, _, _ := procGetForegroundWindow.Call(); fg != w.mainHWND {
		return
	}
	w.focusMainStageOnUI()
}

func (w *Window) dispatchMainTitleActionOnUI(id string) {
	if w == nil || w.mainHWND == 0 || w.closingMain {
		return
	}
	switch id {
	case "close":
		procPostMessageW.Call(w.mainHWND, wmClose, 0, 0)
		return
	case "minimize":
		procPostMessageW.Call(w.mainHWND, wmSysCommand, scMinimize, 0)
		return
	case "maximize":
		if z, _, _ := procIsZoomed.Call(w.mainHWND); z != 0 {
			procShowWindow.Call(w.mainHWND, swRestore)
		} else {
			procShowWindow.Call(w.mainHWND, swMaximize)
		}
		return
	case "settings":
		w.OpenSettingsWindow("")
		return
	case "appicon":
		w.showMainPopupMenuOnUI("menu:workbench")
		return
	case "menu:workbench", "menu:window", "menu:tools":
		w.showMainPopupMenuOnUI(id)
		return
	}

	defer w.restoreMainGameFocusOnUI()

	switch id {
	case "pin":
		w.setMainPinnedOnUI(!w.mainPinned)
	case "sidebar":
		if !w.launchpadMode {
			w.toggleSidebarCollapsedOnUI()
		}
	case "mute":
		if w.mgr != nil {
			cur := w.mgr.Store().Preferences().GlobalMute
			go w.mgr.SetGlobalMute(!cur)
		}
	case "nomargin":
		if w.mgr != nil {
			cur := w.mgr.Store().Preferences().LockStageAspect
			go func() {
				_, _ = w.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
					p.LockStageAspect = !cur
				})
				w.mgr.NotifyVisualPrefsChanged()
				w.mgr.BroadcastState()
			}()
		}
	}
}

func (w *Window) showMainPopupMenuOnUI(menuID string) {
	if w == nil || w.mainHWND == 0 || w.closingMain || w.mgr == nil || w.popupMenuOpen {
		return
	}
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)
	w.popupMenuOpen = true
	defer func() { w.popupMenuOpen = false }()

	var keys []string
	const (
		mfCheckedMain  = 0x0008
		mfDisabledMain = 0x0002
		mfGrayedMain   = 0x0001
	)
	add := func(key, label string, checked, disabled bool) {
		flags := uintptr(mfString)
		if checked {
			flags |= mfCheckedMain
		}
		if disabled {
			flags |= mfDisabledMain | mfGrayedMain
		}
		str, _ := syscall.UTF16PtrFromString(label)
		keys = append(keys, key)
		procAppendMenuW.Call(menu, flags, uintptr(len(keys)), uintptr(unsafe.Pointer(str)))
	}
	sep := func() {
		procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	}

	prefs := w.mgr.Store().Preferences()
	// Snapshot target session ID BEFORE calling SetForegroundWindow/TrackPopupMenu so
	// reload/restart always targets the deterministic session active at menu open time.
	var targetSessionID string
	if !w.launchpadMode {
		targetSessionID = w.mgr.DockedSessionID()
		if targetSessionID == "" {
			targetSessionID = w.mgr.ActiveSessionID()
		}
	} else {
		targetSessionID = w.mgr.ActiveSessionID()
	}
	hasTargetSess := targetSessionID != ""

	switch menuID {
	case "menu:workbench":
		add("layout:sidebar", "列表 · 单窗口模式", prefs.HomeLayout != "launchpad", false)
		add("layout:launchpad", "网格 · 独立窗口模式", prefs.HomeLayout == "launchpad", false)
		sep()
		if !w.launchpadMode {
			lbl := "收起左侧栏\tCtrl+B"
			if w.collapsed {
				lbl = "展开左侧栏\tCtrl+B"
			}
			add("sidebar", lbl, false, false)
		}
		add("web:search", "搜索账号\tCtrl+F", false, false)
		add("web:add-account", "添加账号…", false, false)
		add("web:import", "批量导入账号…", false, false)
		sep()
		add("settings", "打开设置…", false, false)
		add("tray", "最小化到系统托盘", false, false)
		add("exit", "退出 DDT Hub", false, false)

	case "menu:window":
		zoomed, _, _ := procIsZoomed.Call(w.mainHWND)
		add("preset:compact", "1000 × 600（标准）", zoomed == 0 && (prefs.WindowPreset == "compact" || prefs.WindowPreset == "standard"), false)
		add("preset:medium", "1250 × 750（适中）", zoomed == 0 && prefs.WindowPreset == "medium", false)
		add("preset:large", "1500 × 900（大屏）", zoomed == 0 && prefs.WindowPreset == "large", false)
		add("preset:maximized", "最大化", zoomed != 0, false)
		sep()
		add("nomargin", "强制窗口无白边（独立窗口默认继承）", prefs.LockStageAspect, false)
		add("pin", "主窗口置顶", w.mainPinned, false)
		if len(w.frames) > 0 {
			sep()
			if !w.launchpadMode {
				add("frames:dock-all", "收回全部独立窗口", false, false)
			}
			add("frames:min-all", "最小化全部独立窗口", false, false)
		}

	case "menu:tools":
		add("toggle:ruler", "屏距标尺（0–10）", prefs.RulerEnabled, false)
		add("toggle:guides", "战斗辅助线", prefs.GuidesEnabled || prefs.HeightGuidesEnabled, false)
		add("toggle:power", "平地力度速查表", prefs.PowerTableEnabled, false)
		add("toggle:labyrinth", "秘境助手浮窗", prefs.LabyrinthEnabled, false)
		sep()
		add("mute", "全局静音", prefs.GlobalMute, false)
		add("toggle:audio-follow", "声音跟随当前账号", prefs.AudioFollow, false)
		sep()
		add("session:reload", "刷新当前游戏\tF5", false, !hasTargetSess)
		add("session:restart", "重启当前游戏进程", false, !hasTargetSess)
		add("open-datadir", "打开本地数据目录…", false, false)
	}

	// Anchor menu directly below the clicked top menu button (or at cursor on right-click).
	dpi := getDPI(w.mainHWND)
	bar := mainTopInsetPx(dpi)
	var pt point
	anchored := false
	if menuID != "" {
		var rc rect
		procGetClientRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&rc)))
		zoomed, _, _ := procIsZoomed.Call(w.mainHWND)
		buttons, _, _ := w.mainTitlebarButtons(int(rc.Right-rc.Left), dpi, zoomed != 0)
		for _, b := range buttons {
			if b.id == menuID {
				pt = point{X: int32(b.x), Y: int32(bar)}
				procClientToScreen.Call(w.mainHWND, uintptr(unsafe.Pointer(&pt)))
				anchored = true
				break
			}
		}
	}
	if !anchored {
		procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	}

	const returnCmdMain = 0x0100
	prevFG, _, _ := procGetForegroundWindow.Call()
	procSetForegroundWin.Call(w.mainHWND)
	cmdID, _, _ := procTrackPopupMenu.Call(menu, tpmRightBtn|returnCmdMain, uintptr(pt.X), uintptr(pt.Y), 0, w.mainHWND, 0)
	if w.mainHWND == 0 || w.closingMain {
		return
	}
	procPostMessageW.Call(w.mainHWND, wmNull, 0, 0)
	if cmdID == 0 || cmdID > uintptr(len(keys)) {
		w.restoreFocusAfterMenuCancelOnUI(prevFG)
		return
	}
	w.executeMainMenuChoiceOnUI(keys[cmdID-1], targetSessionID, prevFG)
}

func (w *Window) isOwnAppWindowOnUI(hwnd uintptr) bool {
	if w == nil || hwnd == 0 {
		return false
	}
	if hwnd == w.mainHWND || hwnd == w.settingsHWND || hwnd == w.powerFloatHWND || hwnd == w.labyrinthFloatHWND {
		return true
	}
	for _, g := range w.frames {
		if g != nil && (g.frame.hwnd == hwnd || (w.mgr != nil && w.mgr.SessionHostHWND(g.view.ID) == hwnd)) {
			return true
		}
	}
	if w.mgr != nil && hwnd == w.mgr.SessionHostHWND(w.mgr.DockedSessionID()) {
		return true
	}
	return false
}

func (w *Window) restoreFocusAfterMenuCancelOnUI(prevFG uintptr) {
	if w == nil || w.closingMain {
		return
	}
	// If the user dismissed the menu by switching away from our app (or focus is empty), NEVER steal focus back.
	curFG, _, _ := procGetForegroundWindow.Call()
	if curFG == 0 || !w.isOwnAppWindowOnUI(curFG) {
		return
	}
	if prevFG != 0 && prevFG != w.mainHWND && w.isOwnAppWindowOnUI(prevFG) {
		if valid, _, _ := procIsWindowMain.Call(prevFG); valid != 0 {
			if vis, _, _ := procIsWindowVisible.Call(prevFG); vis != 0 {
				procSetForegroundWin.Call(prevFG)
				return
			}
		}
	}
	w.restoreMainGameFocusOnUI()
}

func (w *Window) executeMainMenuChoiceOnUI(choice, targetSessionID string, prevFG uintptr) {
	if w == nil || w.mgr == nil || w.closingMain {
		return
	}
	switch choice {
	case "layout:sidebar", "layout:launchpad":
		nextLayout := strings.TrimPrefix(choice, "layout:")
		if w.mgr.Store().Preferences().HomeLayout == nextLayout {
			if !w.launchpadMode {
				w.restoreMainGameFocusOnUI()
			}
			return
		}
		go func(next string) {
			if w.closed.Load() || w.mgr.ExitAction() != ExitActionIdle {
				return
			}
			_, _ = w.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
				p.HomeLayout = account.NormalizeHomeLayout(next)
			})
			w.mgr.changeHomeMode(next)
			w.mgr.NotifyVisualPrefsChanged()
			w.mgr.BroadcastState()
			w.runOnUI(func() {
				if w.closingMain {
					return
				}
				if next == "sidebar" {
					w.restoreMainGameFocusOnUI()
				} else if w.chromium != nil {
					w.chromium.Focus()
				}
			})
		}(nextLayout)
	case "sidebar":
		if !w.launchpadMode {
			w.toggleSidebarCollapsedOnUI()
			w.restoreMainGameFocusOnUI()
		}
	case "web:search":
		if w.chromium != nil {
			w.chromium.Focus()
			w.chromium.Eval("window.dispatchEvent(new CustomEvent('ddt:focus-search'))")
		}
	case "web:add-account":
		if w.chromium != nil {
			w.chromium.Focus()
			w.chromium.Eval("window.dispatchEvent(new CustomEvent('ddt:open-create-account'))")
		}
	case "web:import":
		if w.chromium != nil {
			w.chromium.Focus()
			w.chromium.Eval("window.dispatchEvent(new CustomEvent('ddt:open-batch-import'))")
		}
	case "settings":
		w.OpenSettingsWindow("")
	case "tray":
		w.minimizeToTrayOnUI()
	case "exit":
		w.forceClosing = true
		procPostMessageW.Call(w.mainHWND, wmClose, 0, 0)
	case "preset:compact", "preset:medium", "preset:large", "preset:maximized":
		preset := strings.TrimPrefix(choice, "preset:")
		go func(p string) {
			if w.closed.Load() {
				return
			}
			_ = w.mgr.ApplyWindowPreset(p)
		}(preset)
		w.restoreMainGameFocusOnUI()
	case "nomargin":
		w.dispatchMainTitleActionOnUI("nomargin")
	case "pin":
		w.dispatchMainTitleActionOnUI("pin")
	case "frames:dock-all":
		ids := make([]string, 0, len(w.frames))
		for _, g := range w.frames {
			if g != nil && !g.retired && g.view.AccountID != "" {
				ids = append(ids, g.view.AccountID)
			}
		}
		if len(ids) > 0 {
			_, _ = w.applyWindowActionOnUI(windowRequest{Action: "dock", AccountIDs: ids})
		}
		w.restoreMainGameFocusOnUI()
	case "frames:min-all":
		ids := make([]string, 0, len(w.frames))
		for _, g := range w.frames {
			if g != nil && !g.retired && g.view.AccountID != "" {
				ids = append(ids, g.view.AccountID)
			}
		}
		if len(ids) > 0 {
			_, _ = w.applyWindowActionOnUI(windowRequest{Action: "minimize", AccountIDs: ids})
		}
		w.restoreMainGameFocusOnUI()
	case "toggle:ruler":
		go func() {
			if w.closed.Load() {
				return
			}
			cur := w.mgr.Store().Preferences().RulerEnabled
			_, _ = w.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
				p.RulerEnabled = !cur
			})
			w.mgr.NotifyVisualPrefsChanged()
			w.mgr.BroadcastState()
		}()
		w.restoreMainGameFocusOnUI()
	case "toggle:guides":
		go func() {
			if !w.closed.Load() {
				w.mgr.ToggleGuidesHotkey()
			}
		}()
		w.restoreMainGameFocusOnUI()
	case "toggle:power":
		go func() {
			if !w.closed.Load() {
				w.mgr.TogglePowerTableHotkey()
			}
		}()
		w.restoreMainGameFocusOnUI()
	case "toggle:labyrinth":
		go func() {
			if w.closed.Load() {
				return
			}
			cur := w.mgr.Store().Preferences().LabyrinthEnabled
			_, _ = w.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
				p.LabyrinthEnabled = !cur
			})
			w.mgr.NotifyVisualPrefsChanged()
			w.mgr.BroadcastState()
		}()
		w.restoreMainGameFocusOnUI()
	case "mute":
		w.dispatchMainTitleActionOnUI("mute")
	case "toggle:audio-follow":
		cur := w.mgr.Store().Preferences().AudioFollow
		go func(next bool) {
			if !w.closed.Load() {
				w.mgr.SetAudioFollow(next)
			}
		}(!cur)
		w.restoreMainGameFocusOnUI()
	case "session:reload":
		if targetSessionID != "" {
			go func(sid string) {
				if !w.closed.Load() {
					_ = w.mgr.ReloadSession(sid)
				}
			}(targetSessionID)
		}
		w.restoreFocusAfterMenuCancelOnUI(prevFG)
	case "session:restart":
		if targetSessionID != "" {
			go func(sid string) {
				if !w.closed.Load() {
					_ = w.mgr.RestartSession(sid)
				}
			}(targetSessionID)
		}
		w.restoreFocusAfterMenuCancelOnUI(prevFG)
	case "open-datadir":
		go func() {
			if !w.closed.Load() {
				_ = w.mgr.OpenDataDir()
			}
		}()
	}
}
