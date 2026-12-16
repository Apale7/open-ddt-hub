//go:build windows

package shell

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	appruntime "ddt-hub/internal/runtime"
	"ddt-hub/internal/webview2/edge"
)

var (
	modComdlg32          = syscall.NewLazyDLL("comdlg32.dll")
	procGetOpenFileNameW = modComdlg32.NewProc("GetOpenFileNameW")
	procGetSaveFileNameW = modComdlg32.NewProc("GetSaveFileNameW")
	procIsWindowVisible  = modUser32.NewProc("IsWindowVisible")
	procGetAncestor      = modUser32.NewProc("GetAncestor")
	procBringWindowToTop = modUser32.NewProc("BringWindowToTop")
	procSetForegroundWin = modUser32.NewProc("SetForegroundWindow")

	settingsCBOnce    sync.Once
	settingsWndProcCB uintptr
	gSettingsWindows  sync.Map // settingsHWND -> *Window
)

const (
	wsMaximizeBox = 0x00010000
	wsMinimizeBox = 0x00020000

	settingsDefaultWDIP = 780
	settingsDefaultHDIP = 560
	settingsMinWDIP     = 640
	settingsMinHDIP     = 460

	ofnOverwritePrompt = 0x00000002
	ofnPathMustExist   = 0x00000800
	ofnFileMustExist   = 0x00001000
	ofnNoChangeDir     = 0x00000008
	vkEscape           = 0x1B
)

// openFileNameW matches the exact 152-byte 64-bit Win32 OPENFILENAMEW layout.
type openFileNameW struct {
	LStructSize       uint32
	HwndOwner         uintptr
	HInstance         uintptr
	LpstrFilter       *uint16
	LpstrCustomFilter *uint16
	NMaxCustFilter    uint32
	NFilterIndex      uint32
	LpstrFile         *uint16
	NMaxFile          uint32
	LpstrFileTitle    *uint16
	NMaxFileTitle     uint32
	LpstrInitialDir   *uint16
	LpstrTitle        *uint16
	Flags             uint32
	NFileOffset       uint16
	NFileExtension    uint16
	LpstrDefExt       *uint16
	LCustData         uintptr
	LpfnHook          uintptr
	LpTemplateName    *uint16
	PvReserved        uintptr
	DwReserved        uint32
	FlagsEx           uint32
}

func ensureSettingsClassRegistered() {
	settingsCBOnce.Do(func() {
		settingsWndProcCB = syscall.NewCallback(settingsWndProc)
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("DDTHubSettingsWindow")
		curArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
		bgLight, _, _ := procCreateSolidBrush.Call(0x00F3F3F3)
		hIconBig, hIconSm := loadEmbeddedAppIcons(getDPI(0))
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			Style:         csHRedraw | csVRedraw,
			LpfnWndProc:   settingsWndProcCB,
			HInstance:     hInst,
			HIcon:         hIconBig,
			HCursor:       curArrow,
			HbrBackground: bgLight,
			LpszClassName: clsName,
			HIconSm:       hIconSm,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func buildSettingsURL(baseURL, tab string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		sep := "?"
		if strings.Contains(baseURL, "?") {
			sep = "&"
		}
		out := baseURL + sep + "view=settings"
		if tab != "" {
			out += "&tab=" + url.QueryEscape(tab)
		}
		return out
	}
	if u.Path == "" {
		u.Path = "/"
	}
	q := u.Query()
	q.Set("view", "settings")
	if tab != "" {
		q.Set("tab", tab)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (w *Window) OpenSettingsWindow(tab string) {
	w.runOnUI(func() {
		w.openSettingsOnUI(strings.TrimSpace(tab))
	})
}

func (w *Window) openSettingsOnUI(tab string) {
	if w.mainHWND == 0 || w.closingMain {
		return
	}
	ensureSettingsClassRegistered()

	// Ensure owner mainHWND is non-iconic and directly behind Settings (never wedged below external apps).
	if iconic, _, _ := procIsIconic.Call(w.mainHWND); iconic != 0 {
		procShowWindow.Call(w.mainHWND, swRestore)
	}
	procSetWindowPos.Call(w.mainHWND, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)

	if w.settingsHWND != 0 {
		vis, _, _ := procIsWindowVisible.Call(w.settingsHWND)
		if vis == 0 {
			w.centerSettingsOverMainOnUI()
			procShowWindow.Call(w.settingsHWND, swShow)
		}
		if w.settingsCr != nil {
			_ = w.settingsCr.Show()
		}
		procBringWindowToTop.Call(w.settingsHWND)
		procSetForegroundWin.Call(w.settingsHWND)
		if w.settingsCr != nil {
			w.settingsCr.Resize()
			w.settingsCr.Focus()
			if tab != "" {
				w.settingsCr.Eval(fmt.Sprintf("window.__ddtSelectSettingsTab && window.__ddtSelectSettingsTab(%q)", tab))
			}
		}
		return
	}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsName, _ := syscall.UTF16PtrFromString("DDTHubSettingsWindow")
	titlePtr, _ := syscall.UTF16PtrFromString("设置 - DDT Hub")

	dpi := getDPI(w.mainHWND)
	style := uintptr((wsOverlappedWindow &^ wsMinimizeBox &^ wsMaximizeBox) | wsClipChildren | wsClipSiblings)
	rc := rect{
		Right:  int32(scaleDIP(settingsDefaultWDIP, dpi)),
		Bottom: int32(scaleDIP(settingsDefaultHDIP, dpi)),
	}
	adjustRectForDPI(&rc, style, 0, dpi)
	winW := int(rc.Right - rc.Left)
	winH := int(rc.Bottom - rc.Top)
	winX, winY := w.computeCenteredOverMain(winW, winH)

	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsName)),
		uintptr(unsafe.Pointer(titlePtr)),
		style,
		uintptr(int32(winX)),
		uintptr(int32(winY)),
		uintptr(winW),
		uintptr(winH),
		w.mainHWND, // Owned top-level window: floats cleanly above mainHWND & DirectNative Flash
		0,
		hInst,
		0,
	)
	if hwnd == 0 {
		return
	}
	w.settingsHWND = hwnd
	gSettingsWindows.Store(hwnd, w)
	applyWindowDarkTitlebar(hwnd, w.nativeTheme.DarkTitlebar)

	procShowWindow.Call(hwnd, swShow)
	procUpdateWindow.Call(hwnd)
	procSetForegroundWin.Call(hwnd)

	cr := edge.NewChromium()
	cr.DataPath = w.shellWebViewDir()
	cr.SetPermission(edge.CoreWebView2PermissionKindClipboardRead, edge.CoreWebView2PermissionStateAllow)
	_ = os.MkdirAll(cr.DataPath, 0o755)
	// Do not intercept app hotkeys in Settings window so interactive hotkey recording (e.g. Alt+S / Alt+G)
	// always reaches the Settings Vue keydown handler unimpeded.
	cr.AcceleratorKeyCallback = nil
	if !cr.Embed(hwnd) {
		procDestroyWindow.Call(hwnd)
		gSettingsWindows.Delete(hwnd)
		w.settingsHWND = 0
		return
	}
	w.settingsCr = cr
	w.applyWebView2ThemeBgOnUI(cr)
	if settings, err := cr.GetSettings(); err == nil && settings != nil {
		_ = settings.PutAreDefaultContextMenusEnabled(w.debugUI)
		_ = settings.PutAreDevToolsEnabled(w.debugUI)
		_ = settings.PutIsStatusBarEnabled(false)
		_ = settings.PutIsZoomControlEnabled(false)
	}
	cr.Resize()
	w.injectUIAuthCookieOnUI(cr)
	cr.Navigate(buildSettingsURL(w.uiURL, tab))
}

func (w *Window) computeCenteredOverMain(winW, winH int) (x, y int) {
	var mainRC rect
	procGetWindowRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&mainRC)))
	mx := int(mainRC.Left)
	my := int(mainRC.Top)
	mw := int(mainRC.Right - mainRC.Left)
	mh := int(mainRC.Bottom - mainRC.Top)
	x = mx + (mw-winW)/2
	y = my + (mh-winH)/2

	if hMon, _, _ := procMonitorFromWindow.Call(w.mainHWND, monitorDefaultNear); hMon != 0 {
		var mi monitorInfo
		mi.CbSize = uint32(unsafe.Sizeof(mi))
		if ok, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); ok != 0 {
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

func (w *Window) centerSettingsOverMainOnUI() {
	if w.settingsHWND == 0 || w.mainHWND == 0 {
		return
	}
	var rc rect
	procGetWindowRect.Call(w.settingsHWND, uintptr(unsafe.Pointer(&rc)))
	winW := int(rc.Right - rc.Left)
	winH := int(rc.Bottom - rc.Top)
	x, y := w.computeCenteredOverMain(winW, winH)
	procSetWindowPos.Call(w.settingsHWND, 0, uintptr(int32(x)), uintptr(int32(y)), 0, 0, swpNoZOrder|swpNoActivate|0x0001) // 0x0001 = SWP_NOSIZE
}

func (w *Window) isSettingsVisibleOnUI() bool {
	if w.settingsHWND == 0 || w.closingMain {
		return false
	}
	vis, _, _ := procIsWindowVisible.Call(w.settingsHWND)
	return vis != 0
}

// keepSettingsAboveStageOnUI ensures that whenever the Owned secondary settings window is open,
// showing/updating the 9-guides overlay or Flash stage never pulls the game window above Settings.
func (w *Window) keepSettingsAboveStageOnUI() {
	if !w.isSettingsVisibleOnUI() {
		return
	}
	procSetWindowPos.Call(w.settingsHWND, 0, 0, 0, 0, 0, swpNoMove|0x0001|swpNoActivate) // HWND_TOP, SWP_NOSIZE
}

func isRelatedShellWindow(ownedHWND, mainHWND, target uintptr) bool {
	if target == 0 {
		return false
	}
	const gaRootOwner = 3
	if rootOwner, _, _ := procGetAncestor.Call(target, gaRootOwner); rootOwner != 0 {
		if (mainHWND != 0 && rootOwner == mainHWND) || (ownedHWND != 0 && rootOwner == ownedHWND) {
			return true
		}
	}
	owner, _, _ := procGetWindowShell.Call(target, gwOwnerShell)
	return (ownedHWND != 0 && owner == ownedHWND) || (mainHWND != 0 && owner == mainHWND)
}

// restoreMainBeforeHidingOwnedOnUI ensures mainHWND is restored, raised above any external
// windows that slipped between it and ownedHWND, and given OS foreground BEFORE hiding ownedHWND.
func (w *Window) restoreMainBeforeHidingOwnedOnUI(ownedHWND, fg uintptr) bool {
	if w == nil || w.mainHWND == 0 || w.closingMain {
		return false
	}
	if fg != 0 && fg != ownedHWND && fg != w.mainHWND && !isRelatedShellWindow(ownedHWND, w.mainHWND, fg) {
		return false
	}
	if iconic, _, _ := procIsIconic.Call(w.mainHWND); iconic != 0 {
		procShowWindow.Call(w.mainHWND, swRestore)
	}
	w.transferringFocus = true
	procSetWindowPos.Call(w.mainHWND, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)
	procAllowSetForegroundWindow.Call(^uintptr(0))
	procSetForegroundWin.Call(w.mainHWND)
	return true
}

// Explicitly returning to the main stage may change the audio/hotkey
// destination. Background WM_PAINT or delayed focus retries must not do so.
func (w *Window) focusMainStageOnUI() bool {
	if w.mgr == nil || w.launchpadMode || w.closingMain {
		return false
	}
	id := w.mgr.DockedSessionID()
	if id == "" {
		return false
	}
	w.mgr.observeWindowFocus(id)
	if bv := w.browserViews[id]; bv != nil && !bv.destroyed && bv.cr != nil {
		bv.cr.Focus()
		return true
	}
	if ch := w.mgr.ActiveFrameChannel(); ch != nil && w.mgr.DockedSessionID() == id {
		w.transferFocusToWorkerOnUI(ch)
		return true
	}
	return false
}

func (w *Window) finishReclaimMainFocusAfterOwnedHideOnUI() {
	if w == nil || w.mainHWND == 0 || w.closingMain {
		return
	}
	w.syncAnchorOnUI()
	if w.focusMainStageOnUI() {
		return
	}
	if w.chromium != nil {
		w.chromium.Focus()
	}
}

func (w *Window) hideOwnedWindowOnUI(ownedHWND uintptr, cr *edge.Chromium, fg uintptr) {
	if w == nil || ownedHWND == 0 {
		return
	}
	reclaimed := w.restoreMainBeforeHidingOwnedOnUI(ownedHWND, fg)
	if cr != nil {
		_ = cr.Hide()
	}
	procSetWindowPos.Call(
		ownedHWND,
		0, 0, 0, 0, 0,
		swpNoMove|swpNoSizeShell|swpNoZOrder|swpNoActivate|swpHideWindowShell,
	)
	w.transferringFocus = false
	if reclaimed {
		w.finishReclaimMainFocusAfterOwnedHideOnUI()
	}
}

func (w *Window) hideSettingsOnUI() {
	if w == nil || w.settingsHWND == 0 {
		return
	}
	fg, _, _ := procGetForegroundWindow.Call()
	w.hideOwnedWindowOnUI(w.settingsHWND, w.settingsCr, fg)
}

func settingsWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	var w *Window
	if raw, ok := gSettingsWindows.Load(hwnd); ok {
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
				Right:  int32(scaleDIP(settingsMinWDIP, dpi)),
				Bottom: int32(scaleDIP(settingsMinHDIP, dpi)),
			}
			adjustRectForDPI(&rc, style, exStyle, dpi)
			mmi.PtMinTrackSize.X = rc.Right - rc.Left
			mmi.PtMinTrackSize.Y = rc.Bottom - rc.Top
			return 0
		}

	case wmEraseBkgnd:
		if w != nil {
			if handled := w.eraseThemeContainerOnUI(hwnd, wParam, w.settingsCr != nil); handled != 0 {
				return handled
			}
		}

	case wmPaint:
		if w != nil {
			w.paintThemeContainerOnUI(hwnd)
			return 0
		}

	case wmSize:
		if w != nil && w.settingsCr != nil {
			w.settingsCr.Resize()
		}
		return 0

	case wmMove:
		if w != nil && w.settingsCr != nil {
			_ = w.settingsCr.NotifyParentWindowPositionChanged()
		}
		return 0

	case wmDpiChanged:
		if w != nil && w.settingsCr != nil {
			w.settingsCr.Resize()
		}
		return 0

	case wmClose:
		if w != nil && !w.closingMain {
			// Keep warm WebView2 instance hidden so subsequent ⚙ opens in <2ms,
			// while safely handing Z-order & OS foreground back to mainHWND first.
			w.hideSettingsOnUI()
			return 0
		}
		procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		gSettingsWindows.Delete(hwnd)
		if w != nil && w.settingsHWND == hwnd {
			w.settingsHWND = 0
			w.settingsCr = nil
		}
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}

// PickOCXFile opens a native Windows Open File Dialog on the UI thread for selecting Flash64_19_0_0_162.ocx.
func (w *Window) PickOCXFile() (string, error) {
	return w.pickFileDialog(
		"选择本地 Flash 控件文件 (*.ocx)",
		[]string{"Flash ActiveX 控件 (*.ocx)", "*.ocx", "所有文件 (*.*)", "*.*"},
	)
}

// PickWallpaperFile opens a native Windows Open File Dialog for selecting a custom background image.
func (w *Window) PickWallpaperFile() (string, error) {
	return w.pickFileDialog(
		"选择自定义背景图片",
		[]string{"图片文件 (*.png;*.jpg;*.jpeg;*.webp;*.gif)", "*.png;*.jpg;*.jpeg;*.webp;*.gif", "所有文件 (*.*)", "*.*"},
	)
}

// PickThemeCSSFile opens a native Windows Open File Dialog for importing a single-file CSS theme.
func (w *Window) PickThemeCSSFile() (string, error) {
	return w.pickFileDialog(
		"选择主题样式文件 (*.css)",
		[]string{"CSS 样式文件 (*.css)", "*.css", "所有文件 (*.*)", "*.*"},
	)
}

// PickTangoConfigFile opens a native Windows Open File Dialog for selecting Tango browser's accouts2.dat.
func (w *Window) PickTangoConfigFile() (string, error) {
	return w.pickFileDialog(
		"选择糖果浏览器账号配置文件 (accouts2.dat)",
		[]string{"糖果配置文件 (*.dat)", "*.dat", "所有文件 (*.*)", "*.*"},
	)
}

// PickDataDirFolder opens the modern Windows folder picker dialog on the UI thread.
func (w *Window) PickDataDirFolder(initialDir string) (string, error) {
	type res struct {
		path string
		err  error
	}
	ch := make(chan res, 1)
	if !w.tryRunOnUI(func() {
		owner := w.mainHWND
		if w.settingsHWND != 0 {
			if vis, _, _ := procIsWindowVisible.Call(w.settingsHWND); vis != 0 {
				owner = w.settingsHWND
			}
		}
		p, err := appruntime.PickFolderNative(owner, "选择 DDT Hub 数据存储目录", initialDir)
		if owner != 0 {
			if vis, _, _ := procIsWindowVisible.Call(owner); vis != 0 {
				procSetForegroundWin.Call(owner)
			}
		}
		ch <- res{path: p, err: err}
	}) {
		return "", errors.New("主窗口已关闭，无法打开目录选择器")
	}
	select {
	case out := <-ch:
		return out.path, out.err
	case <-w.doneCh:
		return "", errors.New("主窗口已关闭")
	}
}

// SaveErrorLogFile opens a native Windows Save File Dialog to export a privacy-sanitized diagnostic log file.
func (w *Window) SaveErrorLogFile(defaultName string) (string, error) {
	type res struct {
		path string
		err  error
	}
	ch := make(chan res, 1)
	if !w.tryRunOnUI(func() {
		owner := w.mainHWND
		if w.settingsHWND != 0 {
			if vis, _, _ := procIsWindowVisible.Call(w.settingsHWND); vis != 0 {
				owner = w.settingsHWND
			}
		}
		p, err := showSaveFileDialogOnUI(
			owner,
			"导出 DDT Hub 错误日志",
			defaultName,
			"txt",
			[]string{"文本日志 (*.txt)", "*.txt", "所有文件 (*.*)", "*.*"},
		)
		if owner != 0 {
			if vis, _, _ := procIsWindowVisible.Call(owner); vis != 0 {
				procSetForegroundWin.Call(owner)
			}
		}
		ch <- res{path: p, err: err}
	}) {
		return "", errors.New("主窗口已关闭，无法打开文件保存框")
	}
	select {
	case out := <-ch:
		return out.path, out.err
	case <-w.doneCh:
		return "", errors.New("主窗口已关闭")
	}
}

func (w *Window) pickFileDialog(title string, filters []string) (string, error) {
	type res struct {
		path string
		err  error
	}
	ch := make(chan res, 1)
	if !w.tryRunOnUI(func() {
		owner := w.mainHWND
		if w.settingsHWND != 0 {
			if vis, _, _ := procIsWindowVisible.Call(w.settingsHWND); vis != 0 {
				owner = w.settingsHWND
			}
		}
		p, err := showOpenFileDialogOnUI(owner, title, filters)
		if owner != 0 {
			if vis, _, _ := procIsWindowVisible.Call(owner); vis != 0 {
				procSetForegroundWin.Call(owner)
			}
		}
		ch <- res{path: p, err: err}
	}) {
		return "", errors.New("主窗口已关闭，无法打开文件选择框")
	}
	select {
	case out := <-ch:
		return out.path, out.err
	case <-w.doneCh:
		return "", errors.New("主窗口已关闭")
	}
}

func showOpenFileDialogOnUI(owner uintptr, title string, filters []string) (string, error) {
	filterUTF16 := encodeDoubleNullUTF16(filters)
	titlePtr, _ := syscall.UTF16PtrFromString(title)
	fileBuf := make([]uint16, 1024)

	ofn := openFileNameW{
		LStructSize:  uint32(unsafe.Sizeof(openFileNameW{})),
		HwndOwner:    owner,
		LpstrFilter:  &filterUTF16[0],
		NFilterIndex: 1,
		LpstrFile:    &fileBuf[0],
		NMaxFile:     uint32(len(fileBuf)),
		LpstrTitle:   titlePtr,
		Flags:        ofnFileMustExist | ofnPathMustExist | ofnNoChangeDir,
	}
	r, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return "", nil
	}
	return syscall.UTF16ToString(fileBuf), nil
}

func showSaveFileDialogOnUI(owner uintptr, title, defaultName, defExt string, filters []string) (string, error) {
	filterUTF16 := encodeDoubleNullUTF16(filters)
	titlePtr, _ := syscall.UTF16PtrFromString(title)
	var defExtPtr *uint16
	if defExt != "" {
		defExtPtr, _ = syscall.UTF16PtrFromString(defExt)
	}
	var initDirPtr *uint16
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		desktop := filepath.Join(home, "Desktop")
		if info, stErr := os.Stat(desktop); stErr == nil && info.IsDir() {
			initDirPtr, _ = syscall.UTF16PtrFromString(desktop)
		}
	}

	fileBuf := make([]uint16, 1024)
	if nameUTF16, err := syscall.UTF16FromString(defaultName); err == nil && len(nameUTF16) < len(fileBuf) {
		copy(fileBuf, nameUTF16)
	}

	ofn := openFileNameW{
		LStructSize:     uint32(unsafe.Sizeof(openFileNameW{})),
		HwndOwner:       owner,
		LpstrFilter:     &filterUTF16[0],
		NFilterIndex:    1,
		LpstrFile:       &fileBuf[0],
		NMaxFile:        uint32(len(fileBuf)),
		LpstrInitialDir: initDirPtr,
		LpstrTitle:      titlePtr,
		LpstrDefExt:     defExtPtr,
		Flags:           ofnOverwritePrompt | ofnPathMustExist | ofnNoChangeDir,
	}
	r, _, _ := procGetSaveFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		return "", nil
	}
	return syscall.UTF16ToString(fileBuf), nil
}

func encodeDoubleNullUTF16(parts []string) []uint16 {
	var out []uint16
	for _, p := range parts {
		u, _ := syscall.UTF16FromString(p)
		out = append(out, u...)
	}
	out = append(out, 0)
	return out
}
