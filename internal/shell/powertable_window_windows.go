//go:build windows

package shell

import (
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"ddt-hub/internal/webview2/edge"

	"ddt-hub/internal/account"
)

const (
	swShowNoActivate = 4

	hwndTopMost   = ^uintptr(0) // HWND_TOPMOST (-1)
	hwndNoTopMost = ^uintptr(1) // HWND_NOTOPMOST (-2)

	powerFloatMinWDIP = 380
	powerFloatMinHDIP = 200

	powerFloatSplitWDIP = 540
	powerFloatSplitHDIP = 345
	powerFloatWideWDIP  = 880
	powerFloatWideHDIP  = 240
)

var (
	powerWindowCBOnce   sync.Once
	powerDockWndProcCB  uintptr
	powerFloatWndProcCB uintptr
	gPowerDockWindows   sync.Map // dockHWND -> *Window
	gPowerFloatWindows  sync.Map // floatHWND -> *Window
)

// PowerTableDockHeightDIP computes the logical DIP height needed for the docked bottom power table
// when active in non-launchpad session mode. Returns 0 when disabled or in floating mode.
func PowerTableDockHeightDIP(prefs account.Preferences) int {
	if !prefs.PowerTableEnabled || prefs.PowerTableMode == "float" {
		return 0
	}
	n := len(prefs.PowerTableMethods)
	if n <= 0 {
		return 66 // 1px border + 28px toolbar + 37px empty state
	}
	// 1px border + 28px toolbar + 24px thead + n*23px rows + 2px breathing room
	h := 55 + n*23
	if h > 276 {
		h = 276
	}
	return h
}

func computeBottomExtraDIP(prefs account.Preferences) int {
	extra := 0
	if prefs.RulerEnabled {
		extra += rulerDIPHeight
	}
	extra += PowerTableDockHeightDIP(prefs)
	return extra
}

func ensurePowerWindowClasses() {
	powerWindowCBOnce.Do(func() {
		powerDockWndProcCB = syscall.NewCallback(powerDockWndProc)
		powerFloatWndProcCB = syscall.NewCallback(powerFloatWndProc)

		hInst, _, _ := procGetModuleHandleW.Call(0)
		curArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
		bgLight, _, _ := procCreateSolidBrush.Call(0x00FAF9F8)
		hIconBig, hIconSm := loadEmbeddedAppIcons(getDPI(0))

		clsDock, _ := syscall.UTF16PtrFromString("DDTHubPowerDockHost")
		wcDock := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			Style:         csHRedraw | csVRedraw,
			LpfnWndProc:   powerDockWndProcCB,
			HInstance:     hInst,
			HCursor:       curArrow,
			HbrBackground: bgLight,
			LpszClassName: clsDock,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcDock)))

		clsFloat, _ := syscall.UTF16PtrFromString("DDTHubPowerFloatWindow")
		wcFloat := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			Style:         csHRedraw | csVRedraw,
			LpfnWndProc:   powerFloatWndProcCB,
			HInstance:     hInst,
			HIcon:         hIconBig,
			HCursor:       curArrow,
			HbrBackground: bgLight,
			LpszClassName: clsFloat,
			HIconSm:       hIconSm,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcFloat)))
	})
}

func buildPowerTableURL(baseURL, mode string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		sep := "?"
		if strings.Contains(baseURL, "?") {
			sep = "&"
		}
		return baseURL + sep + "view=powertable&mode=" + url.QueryEscape(mode)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	q := u.Query()
	q.Set("view", "powertable")
	q.Set("mode", mode)
	u.RawQuery = q.Encode()
	return u.String()
}

// syncPowerDockOnUI lazily creates the child WebView2 for the bottom dock OUTSIDE WM_SIZE
// (because cr.Embed spins a nested GetMessageW loop), ensuring WS_VISIBLE + cr.Show() are set.
func (w *Window) syncPowerDockOnUI() {
	if w.mainHWND == 0 || w.mgr == nil || w.closingMain || w.powerDockCreating {
		return
	}
	w.layoutMu.RLock()
	dx, dy, dw, dh := w.dockX, w.dockY, w.dockW, w.dockH
	launchpad := w.launchpadMode
	w.layoutMu.RUnlock()

	if launchpad || dh <= 0 {
		w.hidePowerDockOnUI()
		return
	}
	if w.powerDockHWND != 0 {
		targetW := max(100, dw)
		targetH := max(40, dh)
		vis, _, _ := procIsWindowVisible.Call(w.powerDockHWND)
		alreadyVis := vis != 0
		if !w.prevDockVisible || !alreadyVis || w.prevDockX != dx || w.prevDockY != dy || w.prevDockW != targetW || w.prevDockH != targetH {
			dockFlags := uintptr(swpNoZOrder | swpNoActivate)
			if !alreadyVis {
				dockFlags |= swpShowWindowShell
			}
			procSetWindowPos.Call(w.powerDockHWND, 0, uintptr(dx), uintptr(dy), uintptr(targetW), uintptr(targetH), dockFlags)
			w.prevDockX, w.prevDockY, w.prevDockW, w.prevDockH = dx, dy, targetW, targetH
			w.prevDockVisible = true
			if w.powerDockCr != nil {
				if !alreadyVis {
					_ = w.powerDockCr.Show()
				}
				w.powerDockCr.Resize()
			}
		}
		return
	}

	ensurePowerWindowClasses()
	w.powerDockCreating = true
	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsDock, _ := syscall.UTF16PtrFromString("DDTHubPowerDockHost")
	// MUST include wsVisible BEFORE cr.Embed(hwnd) so WebView2 initializes Controller.IsVisible = TRUE!
	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsDock)),
		0,
		uintptr(wsChild|wsVisible|wsClipChildren|wsClipSiblings),
		uintptr(dx),
		uintptr(dy),
		uintptr(max(100, dw)),
		uintptr(max(40, dh)),
		w.mainHWND,
		0,
		hInst,
		0,
	)
	if hwnd == 0 {
		w.powerDockCreating = false
		return
	}
	gPowerDockWindows.Store(hwnd, w)
	procShowWindow.Call(hwnd, swShow)
	procUpdateWindow.Call(hwnd)

	cr := edge.NewChromium()
	cr.DataPath = w.shellWebViewDir()
	_ = os.MkdirAll(cr.DataPath, 0o755)
	cr.AcceleratorKeyCallback = nil
	ok := cr.Embed(hwnd)
	w.powerDockCreating = false

	if !ok || w.closingMain {
		if ok {
			wv2CloseController(cr.GetController())
		}
		procDestroyWindow.Call(hwnd)
		gPowerDockWindows.Delete(hwnd)
		return
	}
	if settings, err := cr.GetSettings(); err == nil && settings != nil {
		_ = settings.PutAreDefaultContextMenusEnabled(w.debugUI)
		_ = settings.PutAreDevToolsEnabled(w.debugUI)
		_ = settings.PutIsStatusBarEnabled(false)
		_ = settings.PutIsZoomControlEnabled(false)
	}
	w.powerDockHWND = hwnd
	w.powerDockCr = cr
	w.prevDockX, w.prevDockY, w.prevDockW, w.prevDockH = dx, dy, max(100, dw), max(40, dh)
	w.prevDockVisible = true
	w.accelReleases = append(w.accelReleases, wv2AddAcceleratorKeyPressed(cr.GetController(), func(vk uint) bool {
		return w.handleAppAcceleratorKey(vk)
	}))
	w.applyWebView2ThemeBgOnUI(cr)
	_ = cr.Show()
	cr.Resize()
	w.injectUIAuthCookieOnUI(cr)
	cr.Navigate(buildPowerTableURL(w.uiURL, "dock"))

	// Re-sync geometry in case window or mode changed while cr.Embed pumped messages
	w.layoutChildrenOnUI()
}

func (w *Window) hidePowerDockOnUI() {
	w.prevDockVisible = false
	if w.powerDockHWND == 0 {
		return
	}
	if w.powerDockCr != nil {
		_ = w.powerDockCr.Hide()
	}
	if vis, _, _ := procIsWindowVisible.Call(w.powerDockHWND); vis != 0 {
		procSetWindowPos.Call(
			w.powerDockHWND, 0, 0, 0, 0, 0,
			swpNoMove|swpNoSizeShell|swpNoZOrder|swpNoActivate|swpHideWindowShell,
		)
	}
}

func (w *Window) syncPowerFloatOnUI() {
	if w.mainHWND == 0 || w.mgr == nil || w.closingMain || w.powerFloatCreating {
		return
	}
	prefs := w.mgr.EffectivePreferencesForActive()
	iconic, _, _ := procIsIconic.Call(w.mainHWND)
	wantVisible := prefs.PowerTableEnabled && prefs.PowerTableMode == "float" && iconic == 0

	if !wantVisible {
		if w.powerFloatHWND != 0 {
			if w.powerFloatCr != nil {
				_ = w.powerFloatCr.Hide()
			}
			if vis, _, _ := procIsWindowVisible.Call(w.powerFloatHWND); vis != 0 {
				procShowWindow.Call(w.powerFloatHWND, swHide)
			}
		}
		return
	}

	ensurePowerWindowClasses()
	dpi := getDPI(w.mainHWND)
	style := uintptr((wsOverlappedWindow &^ wsMinimizeBox &^ wsMaximizeBox) | wsClipChildren | wsClipSiblings)

	if w.powerFloatHWND == 0 {
		w.powerFloatCreating = true
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsFloat, _ := syscall.UTF16PtrFromString("DDTHubPowerFloatWindow")
		titlePtr, _ := syscall.UTF16PtrFromString("力度表 - DDT Hub")

		defWDIP, defHDIP := defaultFloatSizeDIP(prefs.PowerTableFloatLayout, len(prefs.PowerTableMethods))
		if prefs.PowerTableFloatW >= powerFloatMinWDIP && prefs.PowerTableFloatH >= powerFloatMinHDIP {
			defWDIP = prefs.PowerTableFloatW
			defHDIP = prefs.PowerTableFloatH
		}
		rc := rect{
			Right:  int32(scaleDIP(defWDIP, dpi)),
			Bottom: int32(scaleDIP(defHDIP, dpi)),
		}
		adjustRectForDPI(&rc, style, 0, dpi)
		winW := int(rc.Right - rc.Left)
		winH := int(rc.Bottom - rc.Top)

		var winX, winY int
		if prefs.PowerTableFloatHasPos {
			winX, winY = clampRectToNearestWorkArea(prefs.PowerTableFloatX, prefs.PowerTableFloatY, winW, winH, w.mainHWND)
		} else {
			winX, winY = w.computeInitialFloatPos(winW, winH)
		}

		hwnd, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(clsFloat)),
			uintptr(unsafe.Pointer(titlePtr)),
			style,
			uintptr(int32(winX)),
			uintptr(int32(winY)),
			uintptr(winW),
			uintptr(winH),
			w.mainHWND,
			0,
			hInst,
			0,
		)
		if hwnd == 0 {
			w.powerFloatCreating = false
			return
		}
		w.lastFloatLayout = prefs.PowerTableFloatLayout
		gPowerFloatWindows.Store(hwnd, w)
		applyWindowDarkTitlebar(hwnd, w.nativeTheme.DarkTitlebar)

		// MUST show hwnd BEFORE cr.Embed(hwnd) so WebView2 initializes Controller.IsVisible = TRUE!
		procShowWindow.Call(hwnd, swShowNoActivate)
		procUpdateWindow.Call(hwnd)

		cr := edge.NewChromium()
		cr.DataPath = w.shellWebViewDir()
		_ = os.MkdirAll(cr.DataPath, 0o755)
		cr.AcceleratorKeyCallback = nil
		ok := cr.Embed(hwnd)
		w.powerFloatCreating = false

		if !ok || w.closingMain {
			if ok {
				wv2CloseController(cr.GetController())
			}
			procDestroyWindow.Call(hwnd)
			gPowerFloatWindows.Delete(hwnd)
			return
		}
		if settings, err := cr.GetSettings(); err == nil && settings != nil {
			_ = settings.PutAreDefaultContextMenusEnabled(w.debugUI)
			_ = settings.PutAreDevToolsEnabled(w.debugUI)
			_ = settings.PutIsStatusBarEnabled(false)
			_ = settings.PutIsZoomControlEnabled(false)
		}
		w.powerFloatHWND = hwnd
		w.powerFloatCr = cr
		w.accelReleases = append(w.accelReleases, wv2AddAcceleratorKeyPressed(cr.GetController(), func(vk uint) bool {
			return w.handleAppAcceleratorKey(vk)
		}))
		w.applyWebView2ThemeBgOnUI(cr)
		_ = cr.Show()
		cr.Resize()
		w.injectUIAuthCookieOnUI(cr)
		cr.Navigate(buildPowerTableURL(w.uiURL, "float"))

		// Re-check latest preferences in case user switched mode while Embed pumped messages
		latest := w.mgr.Store().Preferences()
		latestIconic, _, _ := procIsIconic.Call(w.mainHWND)
		if !latest.PowerTableEnabled || latest.PowerTableMode != "float" || latestIconic != 0 {
			_ = cr.Hide()
			procShowWindow.Call(hwnd, swHide)
			return
		}
		w.applyPowerFloatZOrderOnUI(latest.PowerTableFloatTopmost)
		return
	}

	// If layout mode flipped between "split" and "wide", auto-adjust window dimensions smoothly
	if w.lastFloatLayout != "" && w.lastFloatLayout != prefs.PowerTableFloatLayout {
		w.lastFloatLayout = prefs.PowerTableFloatLayout
		floatDPI := getDPI(w.powerFloatHWND)
		wantWDIP, wantHDIP := defaultFloatSizeDIP(prefs.PowerTableFloatLayout, len(prefs.PowerTableMethods))
		rc := rect{
			Right:  int32(scaleDIP(wantWDIP, floatDPI)),
			Bottom: int32(scaleDIP(wantHDIP, floatDPI)),
		}
		curStyle, _, _ := procGetWindowLongW.Call(w.powerFloatHWND, gwlStyle)
		curExStyle, _, _ := procGetWindowLongW.Call(w.powerFloatHWND, gwlExStyle)
		adjustRectForDPI(&rc, curStyle, curExStyle, floatDPI)
		newW := int(rc.Right - rc.Left)
		newH := int(rc.Bottom - rc.Top)

		var curWinRC rect
		procGetWindowRect.Call(w.powerFloatHWND, uintptr(unsafe.Pointer(&curWinRC)))
		nx, ny := clampRectToNearestWorkArea(int(curWinRC.Left), int(curWinRC.Top), newW, newH, w.powerFloatHWND)
		procSetWindowPos.Call(
			w.powerFloatHWND, 0,
			uintptr(int32(nx)), uintptr(int32(ny)), uintptr(newW), uintptr(newH),
			swpNoZOrder|swpNoActivate,
		)
	} else {
		w.lastFloatLayout = prefs.PowerTableFloatLayout
	}

	if vis, _, _ := procIsWindowVisible.Call(w.powerFloatHWND); vis == 0 {
		procShowWindow.Call(w.powerFloatHWND, swShowNoActivate)
	}
	w.applyPowerFloatZOrderOnUI(prefs.PowerTableFloatTopmost)
	if w.powerFloatCr != nil {
		_ = w.powerFloatCr.Show()
		w.powerFloatCr.Resize()
	}
}

func (w *Window) applyPowerFloatZOrderOnUI(topmost bool) {
	if w.powerFloatHWND == 0 || w.closingMain {
		return
	}
	zInsert := hwndNoTopMost
	if topmost {
		zInsert = hwndTopMost
	}
	procSetWindowPos.Call(
		w.powerFloatHWND, zInsert,
		0, 0, 0, 0,
		swpNoMove|swpNoSizeShell|swpNoActivate,
	)
	if !topmost {
		procSetWindowPos.Call(
			w.powerFloatHWND, 0, // HWND_TOP
			0, 0, 0, 0,
			swpNoMove|swpNoSizeShell|swpNoActivate,
		)
	}
}

func (w *Window) keepPowerFloatAboveStageOnUI() {
	if w.powerFloatHWND == 0 || w.closingMain {
		return
	}
	if vis, _, _ := procIsWindowVisible.Call(w.powerFloatHWND); vis == 0 {
		return
	}
	prefs := w.mgr.Store().Preferences()
	if prefs.PowerTableFloatTopmost {
		procSetWindowPos.Call(w.powerFloatHWND, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)
	} else {
		procSetWindowPos.Call(w.powerFloatHWND, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)
	}
}

func defaultFloatSizeDIP(layout string, methodCount int) (wDIP, hDIP int) {
	if methodCount < 1 {
		methodCount = 4
	}
	if layout == "wide" {
		h := 65 + methodCount*23
		if h < 185 {
			h = 185
		}
		if h > 340 {
			h = 340
		}
		return powerFloatWideWDIP, h
	}
	h := 118 + methodCount*46
	if h < 240 {
		h = 240
	}
	if h > 460 {
		h = 460
	}
	return powerFloatSplitWDIP, h
}

func (w *Window) computeInitialFloatPos(winW, winH int) (x, y int) {
	var mainRC rect
	procGetWindowRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&mainRC)))
	x = int(mainRC.Right) - winW - 24
	y = int(mainRC.Bottom) - winH - 36
	return clampRectToNearestWorkArea(x, y, winW, winH, w.mainHWND)
}

func clampRectToNearestWorkArea(x, y, winW, winH int, fallbackHWND uintptr) (int, int) {
	ptPacked := uintptr(uint32(uint16(int16(x+winW/2)))) | (uintptr(uint32(uint16(int16(y+winH/2)))) << 16)
	hMon, _, _ := procMonitorFromPoint.Call(ptPacked, monitorDefaultNear)
	if hMon == 0 && fallbackHWND != 0 {
		hMon, _, _ = procMonitorFromWindow.Call(fallbackHWND, monitorDefaultNear)
	}
	if hMon != 0 {
		var mi monitorInfo
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		if ok, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); ok != 0 {
			if winW > int(mi.RcWork.Right-mi.RcWork.Left) {
				winW = int(mi.RcWork.Right - mi.RcWork.Left)
			}
			if winH > int(mi.RcWork.Bottom-mi.RcWork.Top) {
				winH = int(mi.RcWork.Bottom - mi.RcWork.Top)
			}
			if x+winW > int(mi.RcWork.Right) {
				x = int(mi.RcWork.Right) - winW
			}
			if y+winH > int(mi.RcWork.Bottom) {
				y = int(mi.RcWork.Bottom) - winH
			}
			if x < int(mi.RcWork.Left) {
				x = int(mi.RcWork.Left)
			}
			if y < int(mi.RcWork.Top) {
				y = int(mi.RcWork.Top)
			}
		}
	}
	return x, y
}

func (w *Window) persistPowerFloatBoundsOnUI() {
	if w.powerFloatHWND == 0 || w.mgr == nil || w.closingMain {
		return
	}
	iconic, _, _ := procIsIconic.Call(w.powerFloatHWND)
	if iconic != 0 {
		return
	}
	var winRC, cliRC rect
	procGetWindowRect.Call(w.powerFloatHWND, uintptr(unsafe.Pointer(&winRC)))
	procGetClientRect.Call(w.powerFloatHWND, uintptr(unsafe.Pointer(&cliRC)))
	dpi := getDPI(w.powerFloatHWND)
	wDIP := unscaleDIP(int(cliRC.Right-cliRC.Left), dpi)
	hDIP := unscaleDIP(int(cliRC.Bottom-cliRC.Top), dpi)
	fx := int(winRC.Left)
	fy := int(winRC.Top)

	go func() {
		_, _ = w.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
			p.PowerTableFloatHasPos = true
			p.PowerTableFloatX = fx
			p.PowerTableFloatY = fy
			if wDIP >= powerFloatMinWDIP && hDIP >= powerFloatMinHDIP {
				p.PowerTableFloatW = wDIP
				p.PowerTableFloatH = hDIP
			}
		})
	}()
}

func powerDockWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	var w *Window
	if raw, ok := gPowerDockWindows.Load(hwnd); ok {
		w = raw.(*Window)
	}

	switch m {
	case wmEraseBkgnd:
		if w != nil {
			if handled := w.eraseThemeContainerOnUI(hwnd, wParam, w.powerDockCr != nil); handled != 0 {
				return handled
			}
		}
	case wmPaint:
		if w != nil {
			w.paintThemeContainerOnUI(hwnd)
			return 0
		}
	case wmSize:
		if w != nil && w.powerDockCr != nil {
			w.powerDockCr.Resize()
		}
		return 0
	case wmDestroy:
		gPowerDockWindows.Delete(hwnd)
		if w != nil && w.powerDockHWND == hwnd {
			w.powerDockHWND = 0
			w.powerDockCr = nil
		}
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}

func powerFloatWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	var w *Window
	if raw, ok := gPowerFloatWindows.Load(hwnd); ok {
		w = raw.(*Window)
	}

	switch m {
	case wmGetMinMaxInfo:
		if lParam != 0 {
			mmi := (*minMaxInfo)(*(*unsafe.Pointer)(unsafe.Pointer(&lParam)))
			dpi := getDPI(hwnd)
			style, _, _ := procGetWindowLongW.Call(hwnd, gwlStyle)
			exStyle, _, _ := procGetWindowLongW.Call(hwnd, gwlExStyle)
			rc := rect{
				Right:  int32(scaleDIP(powerFloatMinWDIP, dpi)),
				Bottom: int32(scaleDIP(powerFloatMinHDIP, dpi)),
			}
			adjustRectForDPI(&rc, style, exStyle, dpi)
			mmi.PtMinTrackSize.X = rc.Right - rc.Left
			mmi.PtMinTrackSize.Y = rc.Bottom - rc.Top
			return 0
		}

	case wmEraseBkgnd:
		if w != nil {
			if handled := w.eraseThemeContainerOnUI(hwnd, wParam, w.powerFloatCr != nil); handled != 0 {
				return handled
			}
		}

	case wmPaint:
		if w != nil {
			w.paintThemeContainerOnUI(hwnd)
			return 0
		}

	case wmSize:
		if w != nil && w.powerFloatCr != nil {
			w.powerFloatCr.Resize()
		}
		return 0

	case wmMove:
		if w != nil && w.powerFloatCr != nil {
			_ = w.powerFloatCr.NotifyParentWindowPositionChanged()
		}
		return 0

	case wmExitSizeMove:
		if w != nil {
			w.persistPowerFloatBoundsOnUI()
		}
		return 0

	case wmDpiChanged:
		if w != nil && w.powerFloatCr != nil {
			w.powerFloatCr.Resize()
		}
		return 0

	case wmClose:
		if w != nil && !w.closingMain {
			w.persistPowerFloatBoundsOnUI()
			fg, _, _ := procGetForegroundWindow.Call()
			w.hideOwnedWindowOnUI(hwnd, w.powerFloatCr, fg)
			if w.mgr != nil {
				go func() {
					_, err := w.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
						p.PowerTableEnabled = false
					})
					if err == nil {
						w.mgr.BroadcastState()
					}
				}()
			}
			return 0
		}
		procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		gPowerFloatWindows.Delete(hwnd)
		if w != nil && w.powerFloatHWND == hwnd {
			w.powerFloatHWND = 0
			w.powerFloatCr = nil
		}
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}
