//go:build windows

package shell

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"

	"ddt-hub/internal/account"
)

const (
	labyrinthFloatMinWDIP = 420
	labyrinthFloatMinHDIP = 340

	labyrinthFloatDefWDIP = 530
	labyrinthFloatDefHDIP = 580
)

var (
	labyrinthWindowCBOnce  sync.Once
	labyrinthFloatWndProcC uintptr
	gLabyrinthFloatWindows sync.Map // floatHWND -> *Window
)

func ensureLabyrinthWindowClass() {
	labyrinthWindowCBOnce.Do(func() {
		labyrinthFloatWndProcC = syscall.NewCallback(labyrinthFloatWndProc)

		hInst, _, _ := procGetModuleHandleW.Call(0)
		curArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
		bgLight, _, _ := procCreateSolidBrush.Call(0x00FAF9F8)
		hIconBig, hIconSm := loadEmbeddedAppIcons(getDPI(0))

		clsFloat, _ := syscall.UTF16PtrFromString("DDTHubLabyrinthFloatWindow")
		wcFloat := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			Style:         csHRedraw | csVRedraw,
			LpfnWndProc:   labyrinthFloatWndProcC,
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

func buildLabyrinthURL(baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		sep := "?"
		if strings.Contains(baseURL, "?") {
			sep = "&"
		}
		return baseURL + sep + "view=labyrinth"
	}
	if u.Path == "" {
		u.Path = "/"
	}
	q := u.Query()
	q.Set("view", "labyrinth")
	u.RawQuery = q.Encode()
	return u.String()
}

func (w *Window) syncLabyrinthFloatOnUI() {
	if w.mainHWND == 0 || w.mgr == nil || w.closingMain || w.labyrinthFloatCreating {
		return
	}
	prefs := w.mgr.Store().Preferences()
	iconic, _, _ := procIsIconic.Call(w.mainHWND)
	wantVisible := prefs.LabyrinthEnabled && iconic == 0

	if !wantVisible {
		if w.labyrinthFloatHWND != 0 {
			if w.labyrinthFloatCr != nil {
				_ = w.labyrinthFloatCr.Hide()
			}
			if vis, _, _ := procIsWindowVisible.Call(w.labyrinthFloatHWND); vis != 0 {
				procShowWindow.Call(w.labyrinthFloatHWND, swHide)
			}
		}
		return
	}

	ensureLabyrinthWindowClass()
	dpi := getDPI(w.mainHWND)
	style := uintptr((wsOverlappedWindow &^ wsMinimizeBox &^ wsMaximizeBox) | wsClipChildren | wsClipSiblings)

	if w.labyrinthFloatHWND == 0 {
		w.labyrinthFloatCreating = true
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsFloat, _ := syscall.UTF16PtrFromString("DDTHubLabyrinthFloatWindow")
		titlePtr, _ := syscall.UTF16PtrFromString("秘境助手 - DDT Hub")

		defWDIP, defHDIP := labyrinthFloatDefWDIP, labyrinthFloatDefHDIP
		if prefs.LabyrinthFloatW >= labyrinthFloatMinWDIP && prefs.LabyrinthFloatH >= labyrinthFloatMinHDIP {
			defWDIP = prefs.LabyrinthFloatW
			defHDIP = prefs.LabyrinthFloatH
		}
		rc := rect{
			Right:  int32(scaleDIP(defWDIP, dpi)),
			Bottom: int32(scaleDIP(defHDIP, dpi)),
		}
		adjustRectForDPI(&rc, style, 0, dpi)
		winW := int(rc.Right - rc.Left)
		winH := int(rc.Bottom - rc.Top)

		var winX, winY int
		if prefs.LabyrinthFloatHasPos {
			winX, winY = clampRectToNearestWorkArea(prefs.LabyrinthFloatX, prefs.LabyrinthFloatY, winW, winH, w.mainHWND)
		} else {
			winX, winY = w.computeInitialLabyrinthPos(winW, winH)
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
			w.labyrinthFloatCreating = false
			return
		}
		gLabyrinthFloatWindows.Store(hwnd, w)
		applyWindowDarkTitlebar(hwnd, w.nativeTheme.DarkTitlebar)

		// MUST show hwnd BEFORE cr.Embed(hwnd) so WebView2 initializes Controller.IsVisible = TRUE.
		procShowWindow.Call(hwnd, swShowNoActivate)
		procUpdateWindow.Call(hwnd)

		cr := edge.NewChromium()
		cr.DataPath = filepath.Join(filepath.Dir(w.mgr.Store().Path()), "webview2")
		_ = os.MkdirAll(cr.DataPath, 0o755)
		cr.AcceleratorKeyCallback = nil
		ok := cr.Embed(hwnd)
		w.labyrinthFloatCreating = false

		if !ok || w.closingMain {
			if ok {
				wv2CloseController(cr.GetController())
			}
			procDestroyWindow.Call(hwnd)
			gLabyrinthFloatWindows.Delete(hwnd)
			return
		}
		if settings, err := cr.GetSettings(); err == nil && settings != nil {
			_ = settings.PutAreDefaultContextMenusEnabled(w.debugUI)
			_ = settings.PutAreDevToolsEnabled(w.debugUI)
			_ = settings.PutIsStatusBarEnabled(false)
			_ = settings.PutIsZoomControlEnabled(false)
		}
		w.labyrinthFloatHWND = hwnd
		w.labyrinthFloatCr = cr
		w.accelReleases = append(w.accelReleases, wv2AddAcceleratorKeyPressed(cr.GetController(), func(vk uint) bool {
			return w.handleAppAcceleratorKey(vk)
		}))
		w.applyWebView2ThemeBgOnUI(cr)
		_ = cr.Show()
		cr.Resize()
		cr.Navigate(buildLabyrinthURL(w.uiURL))

		latest := w.mgr.Store().Preferences()
		latestIconic, _, _ := procIsIconic.Call(w.mainHWND)
		if !latest.LabyrinthEnabled || latestIconic != 0 {
			_ = cr.Hide()
			procShowWindow.Call(hwnd, swHide)
			return
		}
		w.applyLabyrinthFloatZOrderOnUI(latest.LabyrinthFloatTopmost)
		return
	}

	if vis, _, _ := procIsWindowVisible.Call(w.labyrinthFloatHWND); vis == 0 {
		procShowWindow.Call(w.labyrinthFloatHWND, swShowNoActivate)
	}
	w.applyLabyrinthFloatZOrderOnUI(prefs.LabyrinthFloatTopmost)
	if w.labyrinthFloatCr != nil {
		_ = w.labyrinthFloatCr.Show()
		w.labyrinthFloatCr.Resize()
	}
}

func (w *Window) applyLabyrinthFloatZOrderOnUI(topmost bool) {
	if w.labyrinthFloatHWND == 0 || w.closingMain {
		return
	}
	zInsert := hwndNoTopMost
	if topmost {
		zInsert = hwndTopMost
	}
	procSetWindowPos.Call(
		w.labyrinthFloatHWND, zInsert,
		0, 0, 0, 0,
		swpNoMove|swpNoSizeShell|swpNoActivate,
	)
	if !topmost {
		procSetWindowPos.Call(
			w.labyrinthFloatHWND, 0, // HWND_TOP
			0, 0, 0, 0,
			swpNoMove|swpNoSizeShell|swpNoActivate,
		)
	}
}

func (w *Window) keepLabyrinthFloatAboveStageOnUI() {
	if w.labyrinthFloatHWND == 0 || w.closingMain {
		return
	}
	if vis, _, _ := procIsWindowVisible.Call(w.labyrinthFloatHWND); vis == 0 {
		return
	}
	prefs := w.mgr.Store().Preferences()
	if prefs.LabyrinthFloatTopmost {
		procSetWindowPos.Call(w.labyrinthFloatHWND, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)
	} else {
		procSetWindowPos.Call(w.labyrinthFloatHWND, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)
	}
}

func (w *Window) computeInitialLabyrinthPos(winW, winH int) (x, y int) {
	var mainRC rect
	procGetWindowRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&mainRC)))
	// Try placing directly to the right of mainHWND; clamp falls back cleanly inside monitor work area.
	x = int(mainRC.Right) + 12
	y = int(mainRC.Top) + 28
	return clampRectToNearestWorkArea(x, y, winW, winH, w.mainHWND)
}

func (w *Window) persistLabyrinthFloatBoundsOnUI() {
	if w.labyrinthFloatHWND == 0 || w.mgr == nil || w.closingMain {
		return
	}
	iconic, _, _ := procIsIconic.Call(w.labyrinthFloatHWND)
	if iconic != 0 {
		return
	}
	var winRC, cliRC rect
	procGetWindowRect.Call(w.labyrinthFloatHWND, uintptr(unsafe.Pointer(&winRC)))
	procGetClientRect.Call(w.labyrinthFloatHWND, uintptr(unsafe.Pointer(&cliRC)))
	dpi := getDPI(w.labyrinthFloatHWND)
	wDIP := unscaleDIP(int(cliRC.Right-cliRC.Left), dpi)
	hDIP := unscaleDIP(int(cliRC.Bottom-cliRC.Top), dpi)
	fx := int(winRC.Left)
	fy := int(winRC.Top)

	go func() {
		_, _ = w.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
			p.LabyrinthFloatHasPos = true
			p.LabyrinthFloatX = fx
			p.LabyrinthFloatY = fy
			if wDIP >= labyrinthFloatMinWDIP && hDIP >= labyrinthFloatMinHDIP {
				p.LabyrinthFloatW = wDIP
				p.LabyrinthFloatH = hDIP
			}
		})
	}()
}

func labyrinthFloatWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	var w *Window
	if raw, ok := gLabyrinthFloatWindows.Load(hwnd); ok {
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
				Right:  int32(scaleDIP(labyrinthFloatMinWDIP, dpi)),
				Bottom: int32(scaleDIP(labyrinthFloatMinHDIP, dpi)),
			}
			adjustRectForDPI(&rc, style, exStyle, dpi)
			mmi.PtMinTrackSize.X = rc.Right - rc.Left
			mmi.PtMinTrackSize.Y = rc.Bottom - rc.Top
			return 0
		}

	case wmEraseBkgnd:
		if w != nil {
			if handled := w.eraseThemeContainerOnUI(hwnd, wParam, w.labyrinthFloatCr != nil); handled != 0 {
				return handled
			}
		}

	case wmPaint:
		if w != nil {
			w.paintThemeContainerOnUI(hwnd)
			return 0
		}

	case wmSize:
		if w != nil && w.labyrinthFloatCr != nil {
			w.labyrinthFloatCr.Resize()
		}
		return 0

	case wmMove:
		if w != nil && w.labyrinthFloatCr != nil {
			_ = w.labyrinthFloatCr.NotifyParentWindowPositionChanged()
		}
		return 0

	case wmExitSizeMove:
		if w != nil {
			w.persistLabyrinthFloatBoundsOnUI()
		}
		return 0

	case wmDpiChanged:
		if w != nil && w.labyrinthFloatCr != nil {
			w.labyrinthFloatCr.Resize()
		}
		return 0

	case wmClose:
		if w != nil && !w.closingMain {
			w.persistLabyrinthFloatBoundsOnUI()
			fg, _, _ := procGetForegroundWindow.Call()
			w.hideOwnedWindowOnUI(hwnd, w.labyrinthFloatCr, fg)
			if w.mgr != nil {
				go func() {
					_, err := w.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
						p.LabyrinthEnabled = false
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
		gLabyrinthFloatWindows.Delete(hwnd)
		if w != nil && w.labyrinthFloatHWND == hwnd {
			w.labyrinthFloatHWND = 0
			w.labyrinthFloatCr = nil
		}
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}
