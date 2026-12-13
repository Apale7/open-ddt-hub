//go:build windows

package shell

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"ddt-hub/internal/webview2/edge"

	"ddt-hub/internal/account"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/protocol"
	"ddt-hub/internal/theme"
	"ddt-hub/internal/worker"
)

var (
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	modUser32   = syscall.NewLazyDLL("user32.dll")
	modGdi32    = syscall.NewLazyDLL("gdi32.dll")
	modOle32    = syscall.NewLazyDLL("ole32.dll")

	procGetModuleHandleW         = modKernel32.NewProc("GetModuleHandleW")
	procRegisterClassExW         = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW          = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow            = modUser32.NewProc("DestroyWindow")
	procShowWindow               = modUser32.NewProc("ShowWindow")
	procUpdateWindow             = modUser32.NewProc("UpdateWindow")
	procDefWindowProcW           = modUser32.NewProc("DefWindowProcW")
	procGetMessageW              = modUser32.NewProc("GetMessageW")
	procTranslateMessage         = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW         = modUser32.NewProc("DispatchMessageW")
	procPostQuitMessage          = modUser32.NewProc("PostQuitMessage")
	procSendMessageW             = modUser32.NewProc("SendMessageW")
	procPostMessageW             = modUser32.NewProc("PostMessageW")
	procGetClientRect            = modUser32.NewProc("GetClientRect")
	procGetWindowRect            = modUser32.NewProc("GetWindowRect")
	procClientToScreen           = modUser32.NewProc("ClientToScreen")
	procScreenToClient           = modUser32.NewProc("ScreenToClient")
	procAdjustWindowRectEx       = modUser32.NewProc("AdjustWindowRectEx")
	procAdjustWindowRectExForDpi = modUser32.NewProc("AdjustWindowRectExForDpi")
	procSetWindowPos             = modUser32.NewProc("SetWindowPos")
	procBeginDeferWindowPos      = modUser32.NewProc("BeginDeferWindowPos")
	procDeferWindowPos           = modUser32.NewProc("DeferWindowPos")
	procEndDeferWindowPos        = modUser32.NewProc("EndDeferWindowPos")
	procGetWindowLongW           = modUser32.NewProc("GetWindowLongW")
	procLoadCursorW              = modUser32.NewProc("LoadCursorW")
	procSetCursor                = modUser32.NewProc("SetCursor")
	procMonitorFromWindow        = modUser32.NewProc("MonitorFromWindow")
	procMonitorFromPoint         = modUser32.NewProc("MonitorFromPoint")
	procGetMonitorInfoW          = modUser32.NewProc("GetMonitorInfoW")
	procGetDpiForWindow          = modUser32.NewProc("GetDpiForWindow")
	procGetDpiForSystem          = modUser32.NewProc("GetDpiForSystem")
	procIsZoomed                 = modUser32.NewProc("IsZoomed")
	procIsIconic                 = modUser32.NewProc("IsIconic")
	procSetCapture               = modUser32.NewProc("SetCapture")
	procReleaseCapture           = modUser32.NewProc("ReleaseCapture")
	procSetFocus                 = modUser32.NewProc("SetFocus")
	procGetWindowShell           = modUser32.NewProc("GetWindow")
	procGetForegroundWindow      = modUser32.NewProc("GetForegroundWindow")
	procAllowSetForegroundWindow = modUser32.NewProc("AllowSetForegroundWindow")
	procGetKeyState              = modUser32.NewProc("GetKeyState")
	procGetAsyncKeyState         = modUser32.NewProc("GetAsyncKeyState")
	procMapVirtualKeyW           = modUser32.NewProc("MapVirtualKeyW")
	procTrackMouseEvent          = modUser32.NewProc("TrackMouseEvent")
	procInvalidateRect           = modUser32.NewProc("InvalidateRect")
	procBeginPaint               = modUser32.NewProc("BeginPaint")
	procEndPaint                 = modUser32.NewProc("EndPaint")
	procFillRect                 = modUser32.NewProc("FillRect")
	procDrawTextW                = modUser32.NewProc("DrawTextW")
	procSetWindowTextW           = modUser32.NewProc("SetWindowTextW")
	procGetDC                    = modUser32.NewProc("GetDC")
	procReleaseDC                = modUser32.NewProc("ReleaseDC")

	procCreateSolidBrush         = modGdi32.NewProc("CreateSolidBrush")
	procDeleteObject             = modGdi32.NewProc("DeleteObject")
	procCreateCompatibleDC       = modGdi32.NewProc("CreateCompatibleDC")
	procDeleteDC                 = modGdi32.NewProc("DeleteDC")
	procCreateCompatibleBitmap   = modGdi32.NewProc("CreateCompatibleBitmap")
	procCreateDIBSection         = modGdi32.NewProc("CreateDIBSection")
	procSelectObject             = modGdi32.NewProc("SelectObject")
	procBitBlt                   = modGdi32.NewProc("BitBlt")
	procSetBkMode                = modGdi32.NewProc("SetBkMode")
	procSetTextColor             = modGdi32.NewProc("SetTextColor")
	procCreateFontW              = modGdi32.NewProc("CreateFontW")
	procOleInitialize            = modOle32.NewProc("OleInitialize")
	procOleUninitialize          = modOle32.NewProc("OleUninitialize")

	modDwmapi              = syscall.NewLazyDLL("dwmapi.dll")
	procDwmSetWindowAttrib = modDwmapi.NewProc("DwmSetWindowAttribute")
)

const (
	wsOverlappedWindow = 0x00CF0000
	wsChild            = 0x40000000
	wsVisible          = 0x10000000
	wsClipChildren     = 0x02000000
	wsClipSiblings     = 0x04000000
	cwUseDefault       = 0x80000000
	csHRedraw          = 0x0002
	csVRedraw          = 0x0001
	csDblClks          = 0x0008

	swHide             = 0
	swShow             = 5
	swMaximize         = 3
	swRestore          = 9
	srcCopy            = 0x00CC0020
	transparentBk      = 1
	cleartypeQuality   = 5
	dtCenter           = 0x00000001
	dtVCenter          = 0x00000004
	dtWordBreak        = 0x00000010
	dtSingleLine       = 0x00000020
	dtCalcRect         = 0x00000400
	dtNoPrefix         = 0x00000800
	dtEditControl      = 0x00002000
	dtEndEllipsis      = 0x00008000
	swpNoZOrder        = 0x0004
	swpNoActivate      = 0x0010
	swpNoMove          = 0x0002
	swpNoCopyBits      = 0x0100
	gwlStyle           = ^uintptr(15)
	gwlExStyle         = ^uintptr(19)
	monitorDefaultPrim = 1
	monitorDefaultNear = 2
	gwOwnerShell       = 4

	// Keep shell discovery / explicit taskbar activation, but never accept
	// automatic foreground handoff when another window is minimized or closed.
	wsExPassiveAppWindow = wsExAppWindowLC | wsExNoActivateShell
	wmMouseActivate      = 0x0021
	maNoActivate         = 3

	idcArrow  = 32512
	idcSizeWE = 32644
	htClient  = 1
	tmeLeave  = 0x00000002
	vkShift   = 0x10
	vkControl = 0x11
	vkMenu    = 0x12

	mkLButton = 0x0001
	mkRButton = 0x0002
	mkMButton = 0x0010

	wmDestroy       = 0x0002
	wmMove          = 0x0003
	wmSize          = 0x0005
	wmActivate      = 0x0006
	wmSetFocus      = 0x0007
	wmKillFocus     = 0x0008
	wmPaint         = 0x000F
	wmClose         = 0x0010
	wmEraseBkgnd    = 0x0014
	wmSetCursor     = 0x0020
	wmGetMinMaxInfo = 0x0024
	wmKeyDown       = 0x0100
	wmKeyUp         = 0x0101
	wmChar          = 0x0102
	wmSysKeyDown    = 0x0104
	wmSysKeyUp      = 0x0105
	wmUniChar       = 0x0109
	wmSysCommand    = 0x0112
	scMinimize      = 0xF020
	scKeyMenu       = 0xF100
	wmMouseMove     = 0x0200
	wmLButtonDown   = 0x0201
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonDown   = 0x0204
	wmRButtonUp     = 0x0205
	wmMButtonDown   = 0x0207
	wmMButtonUp     = 0x0208
	wmMouseWheel    = 0x020A
	wmEnterSizeMove = 0x0231
	wmExitSizeMove  = 0x0232
	wmImeChar       = 0x0286
	wmMouseLeave    = 0x02A3
	wmDpiChanged    = 0x02E0
	wmApp           = 0x8000
	wmShellRunUI  = wmApp + 301
	wmShellRender = wmApp + 302

	sashDIPWidth       = 5
	collapsedRailDIP   = 54
	minSidebarDIP      = 175
	maxSidebarDIP      = 380
	snapCollapseDIP    = 112
	minOuterClientWDIP = 1059 // 54px rail + 5px sash + 1000px game stage
	minOuterClientHDIP = 600
)

type rect struct {
	Left, Top, Right, Bottom int32
}

type point struct {
	X, Y int32
}

type msg struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
}

type minMaxInfo struct {
	PtReserved     point
	PtMaxSize      point
	PtMaxPosition  point
	PtMinTrackSize point
	PtMaxTrackSize point
}

type monitorInfo struct {
	CbSize    uint32
	RcMonitor rect
	RcWork    rect
	DwFlags   uint32
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type trackMouseEvent struct {
	CbSize      uint32
	DwFlags     uint32
	HwndTrack   uintptr
	DwHoverTime uint32
}

type paintStruct struct {
	Hdc        uintptr
	FErase     int32
	RcPaint    rect
	FRestore   int32
	FIncUpdate int32
	RgbRes     [32]byte
}

var (
	shellCBOnce   sync.Once
	mainWndProcCB uintptr
	sideWndProcCB uintptr
	sashWndProcCB uintptr

	gWindows        sync.Map // hwnd -> *Window
	gSideContainers sync.Map // sideHWND -> *Window
	gSashes         sync.Map // hwnd -> *Window
	gRunID   atomic.Uintptr
	gRunFns  sync.Map // id -> func()
)

// Window is the native Win32 top-level host window embedding:
// [Left WS_CHILD WebView2 Sidebar] | [Native 5px Draggable Sash] | [Right Light #FAFAFA 5:3 Stage Backdrop].
// Active multi-account workers present directly as zero-overhead Owned Flash 19 windows over the exact 5:3 stage rect.
// Dragging the internal sash NEVER mutates the outer window boundaries.
type Window struct {
	frames                 map[string]*gameWindow
	taskbar                *gameTaskbar
	taskbarFailed          bool
	restartingFrames       sync.Map // account ID -> *frameRestart, only during worker replacement
	framesPending          atomic.Bool
	hasFrames              atomic.Bool
	trayHintShown          bool
	frameSyncing           bool
	mgr          *Manager
	uiURL        string
	debugUI      bool
	mainHWND     uintptr
	sideHWND     uintptr
	sashHWND     uintptr
	chromium     *edge.Chromium
	webViewDir   string
	startup      StartupOptions
	settingsHWND           uintptr
	settingsCr             *edge.Chromium
	closeConfirmHWND       uintptr
	closeConfirmCr         *edge.Chromium
	closeConfirmAccelRel   func()
	accelReleases          []func()
	trayIcon               uintptr
	trayAdded              bool
	forceClosing           bool
	powerDockHWND          uintptr
	powerDockCr            *edge.Chromium
	powerDockCreating      bool
	powerFloatHWND         uintptr
	powerFloatCr           *edge.Chromium
	powerFloatCreating     bool
	labyrinthFloatHWND     uintptr
	labyrinthFloatCr       *edge.Chromium
	labyrinthFloatCreating bool
	chatBubbleHWND         uintptr
	chatBubbleCr           *edge.Chromium
	chatBubbleCreating     bool
	chatBubbleVisible      bool
	chatBubblePassthrough  bool
	lastChatBubbleSide     string
	lastFloatLayout        string
	browserViews           map[string]*channelBrowserView
	activeBrowserSessionID string
	rechargeWindows        map[string]*rechargeWindow
	closingMain            bool

	sidebarDIP         int
	lastExpandedDIP    int
	collapsed          bool
	launchpadMode      bool
	lastRulerEnabled   bool
	lastBottomExtraDIP int

	// Layered click-through 9-guides overlay state (UI thread only)
	overlayHWND    uintptr
	overlayVisible bool
	lastOverlayKey overlayRenderKey
	lastOverlayX         int32
	lastOverlayY         int32
	streamerWindowFields
	playmodWindowFields

	// Outer border resize throttling state (UI thread only)
	inSizeMove        bool
	lastSizeSync      time.Time
	focusGen          uint64
	holdReleaseGen    uint64
	transferringFocus bool

	// Native sash drag state (UI thread only)
	sashHovered    bool
	sashDragging   bool
	dragStartX     int32
	dragStartDIP   int
	lastSashSync   time.Time
	hasLaidOut     bool
	prevSidePx     int
	prevStageX     int
	prevStageW     int
	prevStageH     int
	prevCollapsed  bool
	sidebarSeq     atomic.Uint64
	sidebarSaveMu  sync.Mutex
	nativeTheme    theme.NativeTheme
	brushApp       uintptr
	brushIdle      uintptr
	brushHot       uintptr
	brushCanvas    uintptr
	layoutMu     sync.RWMutex
	stageX       int
	stageW       int
	stageH       int
	dockX        int
	dockY        int
	dockW        int
	dockH        int
}

type StartupOptions struct {
	Ready func()
	Safe  bool
}

func RunAppWindow(mgr *Manager, uiURL string, debugUI bool, startup StartupOptions) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	flashhost.EnablePerMonitorDPIv2()
	procOleInitialize.Call(0)
	defer procOleUninitialize.Call()

	shellCBOnce.Do(func() {
		mainWndProcCB = syscall.NewCallback(mainWndProc)
		sideWndProcCB = syscall.NewCallback(sideContainerWndProc)
		sashWndProcCB = syscall.NewCallback(sashWndProc)
	})

	prefs := mgr.Store().Preferences()
	initTheme := theme.DefaultLightNative()
	if mgr.Theme() != nil {
		initTheme = mgr.Theme().State().Native
	}
	w := &Window{
		startup:            startup,
		mgr:                mgr,
		uiURL:              uiURL,
		debugUI:            debugUI,
		sidebarDIP:         prefs.SidebarWidth,
		lastExpandedDIP:    prefs.SidebarWidth,
		collapsed:          prefs.SidebarCollapsed,
		lastRulerEnabled:   prefs.RulerEnabled,
		lastBottomExtraDIP: computeBottomExtraDIP(prefs),
		nativeTheme:        initTheme,
	}
	if w.sidebarDIP < minSidebarDIP {
		w.sidebarDIP = 244
		w.lastExpandedDIP = 244
	}

	w.brushApp, _, _ = procCreateSolidBrush.Call(parseHexColorBGR(nativeAppBgHex(initTheme), 0x00F3F3F3))
	w.brushIdle, _, _ = procCreateSolidBrush.Call(parseHexColorBGR(initTheme.SashColor, 0x00DCDCDC))
	w.brushHot, _, _ = procCreateSolidBrush.Call(parseHexColorBGR(initTheme.SashHotColor, 0x00B86600))
	w.brushCanvas, _, _ = procCreateSolidBrush.Call(parseHexColorBGR(initTheme.StageBgColor, 0x00FAFAFA))
	defer func() {
		if w.brushApp != 0 {
			procDeleteObject.Call(w.brushApp)
		}
		if w.brushIdle != 0 {
			procDeleteObject.Call(w.brushIdle)
		}
		if w.brushHot != 0 {
			procDeleteObject.Call(w.brushHot)
		}
		if w.brushCanvas != 0 {
			procDeleteObject.Call(w.brushCanvas)
		}
	}()

	if err := w.createWindowsOnUI(prefs); err != nil {
		return err
	}
	if w.closingMain || w.chromium == nil {
		return nil
	}
	mgr.SetHooks(w)

	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}

	mgr.SetHooks(nil)
	return nil
}

func (w *Window) createWindowsOnUI(prefs account.Preferences) error {
	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsMain, _ := syscall.UTF16PtrFromString("DDTHubMainWindow")
	clsSide, _ := syscall.UTF16PtrFromString("DDTHubSidebarHost")
	clsSash, _ := syscall.UTF16PtrFromString("DDTHubVerticalSash")
	curArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
	curSizeWE, _, _ := procLoadCursorW.Call(0, idcSizeWE)
	bgLight, _, _ := procCreateSolidBrush.Call(0x00F3F3F3)
	dpi := getDPI(0)
	hIconBig, hIconSm := loadEmbeddedAppIcons(dpi)

	wcMain := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		Style:         csHRedraw | csVRedraw,
		LpfnWndProc:   mainWndProcCB,
		HInstance:     hInst,
		HIcon:         hIconBig,
		HCursor:       curArrow,
		HbrBackground: bgLight,
		LpszClassName: clsMain,
		HIconSm:       hIconSm,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcMain)))

	wcSide := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		Style:         0,
		LpfnWndProc:   sideWndProcCB,
		HInstance:     hInst,
		HCursor:       curArrow,
		HbrBackground: w.brushApp,
		LpszClassName: clsSide,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcSide)))

	wcSash := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		Style:         csHRedraw | csVRedraw | csDblClks,
		LpfnWndProc:   sashWndProcCB,
		HInstance:     hInst,
		HCursor:       curSizeWE,
		HbrBackground: w.brushIdle,
		LpszClassName: clsSash,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wcSash)))

	initW := scaleDIP(prefs.WindowWidth, dpi)
	initH := scaleDIP(prefs.WindowHeight, dpi)
	style := uintptr(wsOverlappedWindow | wsClipChildren | wsClipSiblings)
	maxCW, maxCH := maxClientArea(0, style, 0, dpi)
	if maxCW > 0 && initW > maxCW {
		initW = maxCW
	}
	if maxCH > 0 && initH > maxCH {
		initH = maxCH
	}

	rc := rect{Right: int32(initW), Bottom: int32(initH)}
	adjustRectForDPI(&rc, style, 0, dpi)
	titlePtr, _ := syscall.UTF16PtrFromString("DDT Hub")

	mainHWND, _, lastErr := procCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(clsMain)), uintptr(unsafe.Pointer(titlePtr)), style,
		cwUseDefault, cwUseDefault, uintptr(rc.Right-rc.Left), uintptr(rc.Bottom-rc.Top),
		0, 0, hInst, 0,
	)
	if mainHWND == 0 {
		return fmt.Errorf("CreateWindowExW(main) failed: %v", lastErr)
	}
	w.mainHWND = mainHWND
	gWindows.Store(mainHWND, w)
	applyWindowDarkTitlebar(mainHWND, w.nativeTheme.DarkTitlebar)

	initLaunchpad := w.shouldUseLaunchpad()
	w.launchpadMode = initLaunchpad
	initSideW := scaleDIP(w.sidebarDIP, dpi)
	if w.collapsed {
		initSideW = scaleDIP(collapsedRailDIP, dpi)
	}
	if initSideW < 36 {
		initSideW = 36
	}
	if initLaunchpad {
		initSideW = initW
	}

	// 1. Left WS_CHILD WebView2 host container (spans full client area when in 0-session launchpad mode)
	sideHWND, _, errSide := procCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(clsSide)), 0, uintptr(wsChild|wsVisible|wsClipChildren|wsClipSiblings),
		0, 0, uintptr(initSideW), uintptr(initH), mainHWND, 0, hInst, 0,
	)
	if sideHWND == 0 {
		return fmt.Errorf("CreateWindowExW(sidebar) failed: %v", errSide)
	}
	w.sideHWND = sideHWND
	gSideContainers.Store(sideHWND, w)

	// 2. Native 5px draggable splitter sash (hidden while in 0-session launchpad mode)
	sashStyle := uintptr(wsChild | wsClipSiblings)
	if !initLaunchpad {
		sashStyle |= wsVisible
	}
	initSashPx := max(4, scaleDIP(sashDIPWidth, dpi))
	sashHWND, _, errSash := procCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(clsSash)), 0, sashStyle,
		uintptr(initSideW), 0, uintptr(initSashPx), uintptr(initH), mainHWND, 0, hInst, 0,
	)
	if sashHWND == 0 {
		return fmt.Errorf("CreateWindowExW(sash) failed: %v", errSash)
	}
	w.sashHWND = sashHWND
	gSashes.Store(sashHWND, w)

	showCmd := uintptr(swShow)
	if prefs.WindowMaximized {
		showCmd = swMaximize
	}
	procShowWindow.Call(mainHWND, showCmd)
	procUpdateWindow.Call(mainHWND)
	initTaskbarCreatedMsg()
	w.ensureTrayIconOnUI()

	// 4. Embed WebView2 inside left sidebar container (trim unused background browser services when unset)
	if strings.TrimSpace(os.Getenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS")) == "" {
		_ = os.Setenv("WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "--disable-background-networking --disable-features=msSmartScreenProtection,Translate")
	}
	cr, err := w.startMainWebView(sideHWND)
	if err != nil {
		if w.closingMain || err == edge.ErrQuit {
			return nil
		}
		if w.startup.Ready == nil {
			showNativeErrorBox("主界面启动失败，已自动尝试备用环境。账号和配置已保留。\n\n" + err.Error())
		}
		return err
	}
	w.chromium = cr
	w.accelReleases = append(w.accelReleases, wv2AddAcceleratorKeyPressed(cr.GetController(), func(vk uint) bool {
		if isModKeyDown(vkControl) && !isModKeyDown(vkMenu) && !isModKeyDown(vkShift) && vk == 'F' {
			if w.chromium != nil {
				w.chromium.Eval("window.dispatchEvent(new CustomEvent('ddt:focus-search'))")
			}
			return true
		}
		return w.handleAppAcceleratorKey(vk)
	}))
	w.applyWebView2ThemeBgOnUI(cr)
	if settings, err := cr.GetSettings(); err == nil && settings != nil {
		_ = settings.PutAreDefaultContextMenusEnabled(w.debugUI)
		_ = settings.PutAreDevToolsEnabled(w.debugUI)
		_ = settings.PutIsStatusBarEnabled(false)
		_ = settings.PutIsZoomControlEnabled(false)
	}

	w.layoutChildrenOnUI()
	cr.Navigate(w.uiURL)
	w.syncAnchorOnUI()
	return nil
}

func (w *Window) layoutChildrenOnUI() {
	// ShowWindow and the nested WebView2 pump can dispatch WM_SIZE before
	// the main view has selected a working profile. Defer auxiliary views.
	if w.chromium == nil {
		return
	}
	if w.mainHWND == 0 {
		return
	}
	var rc rect
	procGetClientRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&rc)))
	cw := int(rc.Right - rc.Left)
	ch := int(rc.Bottom - rc.Top)
	if cw <= 0 || ch <= 0 {
		return
	}
	dpi := getDPI(w.mainHWND)
	sashPx := max(4, scaleDIP(sashDIPWidth, dpi))
	var sidePx int
	if w.collapsed {
		sidePx = scaleDIP(collapsedRailDIP, dpi)
	} else {
		sidePx = scaleDIP(w.sidebarDIP, dpi)
		maxSidePx := cw - scaleDIP(480, dpi)
		if maxSidePx > scaleDIP(minSidebarDIP, dpi) && sidePx > maxSidePx {
			sidePx = maxSidePx
		}
	}
	if sidePx < 36 {
		sidePx = 36
	}
	stageX := sidePx + sashPx
	stageW := cw - stageX
	if stageW < 100 {
		stageW = 100
	}
	wantLaunchpad := w.shouldUseLaunchpad()
	modeChanged := wantLaunchpad != w.launchpadMode
	w.launchpadMode = wantLaunchpad

	dockPx := 0
	if !wantLaunchpad && w.mgr != nil {
		prefs := w.mgr.EffectivePreferencesForActive()
		dockDIP := PowerTableDockHeightDIP(prefs)
		if dockDIP > 0 {
			dockPx = scaleDIP(dockDIP, dpi)
			maxDockPx := max(0, ch-scaleDIP(360, dpi))
			if dockPx > maxDockPx {
				dockPx = maxDockPx
			}
		}
	}
	stageH := max(60, ch-dockPx)

	prevSidePx := w.prevSidePx
	prevStageX := w.prevStageX
	prevStageW := w.prevStageW
	prevStageH := w.prevStageH
	prevCollapsed := w.prevCollapsed
	hadLayout := w.hasLaidOut

	w.layoutMu.Lock()
	w.stageX = stageX
	w.stageW = stageW
	w.stageH = stageH
	w.dockX = stageX
	w.dockY = stageH
	w.dockW = stageW
	w.dockH = dockPx
	w.layoutMu.Unlock()

	w.hasLaidOut = true
	w.prevSidePx = sidePx
	w.prevStageX = stageX
	w.prevStageW = stageW
	w.prevStageH = stageH
	w.prevCollapsed = w.collapsed

	collapsedChanged := hadLayout && prevCollapsed != w.collapsed
	geomChanged := !hadLayout || prevSidePx != sidePx || prevStageX != stageX || prevStageW != stageW || prevStageH != stageH
	discreteJump := modeChanged || collapsedChanged || (!w.inSizeMove && !w.sashDragging && geomChanged)

	// Push collapsed state directly to Vue BEFORE resizing WebView2 so the rail/sidebar DOM
	// flips on the same UI turn instead of racing with the async HTTP SSE broadcast.
	if !wantLaunchpad && collapsedChanged && w.chromium != nil {
		if w.collapsed {
			w.chromium.Eval("window.__ddtSyncSidebarCollapsed && window.__ddtSyncSidebarCollapsed(true)")
		} else {
			w.chromium.Eval("window.__ddtSyncSidebarCollapsed && window.__ddtSyncSidebarCollapsed(false)")
		}
	}

	var copyFlag uintptr
	if discreteJump {
		copyFlag = swpNoCopyBits
	}

	if wantLaunchpad {
		if w.sashDragging {
			w.sashDragging = false
			procReleaseCapture.Call()
		}
		w.sashHovered = false
		w.hidePowerDockOnUI()
		hdwp, _, _ := procBeginDeferWindowPos.Call(2)
		if w.sashHWND != 0 {
			if vis, _, _ := procIsWindowVisible.Call(w.sashHWND); vis != 0 {
				sashHideFlags := uintptr(swpNoMove | swpNoSizeShell | swpNoZOrder | swpNoActivate | swpHideWindowShell)
				if hdwp != 0 {
					hdwp, _, _ = procDeferWindowPos.Call(hdwp, w.sashHWND, 0, 0, 0, 0, 0, sashHideFlags)
				} else {
					procSetWindowPos.Call(w.sashHWND, 0, 0, 0, 0, 0, sashHideFlags)
				}
			}
		}
		if w.sideHWND != 0 {
			sideFlags := uintptr(swpNoZOrder|swpNoActivate) | copyFlag
			if hdwp != 0 {
				hdwp, _, _ = procDeferWindowPos.Call(hdwp, w.sideHWND, 0, 0, 0, uintptr(cw), uintptr(ch), sideFlags)
			} else {
				procSetWindowPos.Call(w.sideHWND, 0, 0, 0, uintptr(cw), uintptr(ch), sideFlags)
			}
		}
		if hdwp != 0 {
			procEndDeferWindowPos.Call(hdwp)
		}
		if w.chromium != nil {
			w.chromium.Resize()
		}
		w.syncChannelBrowserVisibilityOnUI()
		w.hideOverlayOnUI()
		w.hidePVPOverlayOnUI()
		w.syncPowerFloatOnUI()
		w.syncLabyrinthFloatOnUI()
		w.syncPVPFloatOnUI()
		w.syncMapPickerFloatOnUI()
		return
	}

	var activeBV *channelBrowserView
	if len(w.browserViews) > 0 && w.activeBrowserSessionID != "" {
		if bv := w.browserViews[w.activeBrowserSessionID]; bv != nil && !bv.destroyed && bv.hostHWND != 0 {
			activeBV = bv
		}
	}

	// Atomically reposition sideHWND, sashHWND, powerDockHWND, and active channelBrowser in one
	// Win32 DeferWindowPos transaction so intermediate frames never show detached sash or exposed gaps.
	hdwp, _, _ := procBeginDeferWindowPos.Call(4)
	if w.sideHWND != 0 {
		sideFlags := uintptr(swpNoZOrder|swpNoActivate) | copyFlag
		if hdwp != 0 {
			hdwp, _, _ = procDeferWindowPos.Call(hdwp, w.sideHWND, 0, 0, 0, uintptr(sidePx), uintptr(ch), sideFlags)
		} else {
			procSetWindowPos.Call(w.sideHWND, 0, 0, 0, uintptr(sidePx), uintptr(ch), sideFlags)
		}
	}
	sashWasHidden := false
	if w.sashHWND != 0 {
		sashFlags := uintptr(swpNoZOrder|swpNoActivate) | copyFlag
		if vis, _, _ := procIsWindowVisible.Call(w.sashHWND); vis == 0 {
			sashFlags |= swpShowWindowShell
			sashWasHidden = true
		}
		if hdwp != 0 {
			hdwp, _, _ = procDeferWindowPos.Call(hdwp, w.sashHWND, 0, uintptr(sidePx), 0, uintptr(sashPx), uintptr(ch), sashFlags)
		} else {
			procSetWindowPos.Call(w.sashHWND, 0, uintptr(sidePx), 0, uintptr(sashPx), uintptr(ch), sashFlags)
		}
	}
	dockUpdated := false
	if dockPx > 0 && w.powerDockHWND != 0 {
		dockFlags := uintptr(swpNoZOrder|swpNoActivate) | copyFlag
		if vis, _, _ := procIsWindowVisible.Call(w.powerDockHWND); vis == 0 {
			dockFlags |= swpShowWindowShell
		}
		if hdwp != 0 {
			hdwp, _, _ = procDeferWindowPos.Call(hdwp, w.powerDockHWND, 0, uintptr(stageX), uintptr(stageH), uintptr(stageW), uintptr(dockPx), dockFlags)
		} else {
			procSetWindowPos.Call(w.powerDockHWND, 0, uintptr(stageX), uintptr(stageH), uintptr(stageW), uintptr(dockPx), dockFlags)
		}
		dockUpdated = true
	}
	if activeBV != nil && stageW > 0 && stageH > 0 {
		bvFlags := uintptr(swpNoZOrder|swpNoActivate|swpShowWindowShell) | copyFlag
		if hdwp != 0 {
			hdwp, _, _ = procDeferWindowPos.Call(hdwp, activeBV.hostHWND, 0, uintptr(stageX), 0, uintptr(stageW), uintptr(stageH), bvFlags)
		} else {
			procSetWindowPos.Call(activeBV.hostHWND, 0, uintptr(stageX), 0, uintptr(stageW), uintptr(stageH), bvFlags)
		}
	}
	if hdwp != 0 {
		procEndDeferWindowPos.Call(hdwp)
	}

	if w.sashHWND != 0 && (sashWasHidden || modeChanged || prevSidePx != sidePx) {
		procInvalidateRect.Call(w.sashHWND, 0, 0)
	}
	if w.chromium != nil {
		w.chromium.Resize()
	}
	if dockPx > 0 {
		if dockUpdated {
			if w.powerDockCr != nil {
				_ = w.powerDockCr.Show()
				w.powerDockCr.Resize()
			}
		} else if !w.powerDockCreating {
			w.runOnUI(func() {
				w.syncPowerDockOnUI()
			})
		}
	} else {
		w.hidePowerDockOnUI()
	}
	if activeBV != nil {
		if activeBV.cr != nil {
			activeBV.cr.Resize()
		}
	} else if len(w.browserViews) > 0 {
		w.syncChannelBrowserVisibilityOnUI()
	}

	// Always invalidate full right-hand client height (0..ch) so transitioning stageX/stageH never leaves stale pixels,
	// and synchronously commit WM_PAINT on discrete jumps (e.g. Ctrl+B collapse/expand) before waking workers!
	stageRC := rect{Left: int32(stageX), Top: 0, Right: int32(cw), Bottom: int32(ch)}
	procInvalidateRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&stageRC)), 0)
	if discreteJump {
		procUpdateWindow.Call(w.mainHWND)
		if w.sashHWND != 0 {
			procUpdateWindow.Call(w.sashHWND)
		}
	}
}

func (w *Window) shouldUseLaunchpad() bool {
	if w.mgr == nil {
		return true
	}
	return w.mgr.Store().Preferences().HomeLayout == "launchpad"
}

func (w *Window) syncSessionLayoutModeOnUI() bool {
	if w.mainHWND == 0 {
		return false
	}
	wantLaunchpad := w.shouldUseLaunchpad()
	if wantLaunchpad != w.launchpadMode {
		if !wantLaunchpad && w.mgr != nil {
			prefs := w.mgr.Store().Preferences()
			if computeBottomExtraDIP(prefs) > 0 {
				if zoomed, _, _ := procIsZoomed.Call(w.mainHWND); zoomed == 0 {
					switch prefs.WindowPreset {
					case "compact", "standard", "medium", "large":
						w.applyWindowPresetOnUI(prefs.WindowPreset)
						return true
					}
				}
			}
		}
		w.layoutChildrenOnUI()
		return true
	}
	return false
}

func (w *Window) computeStageLayoutOnUI() StageLayoutInfo {
	if w.mainHWND == 0 {
		return StageLayoutInfo{}
	}
	w.layoutMu.RLock()
	stageX, stageW, stageH := w.stageX, w.stageW, w.stageH
	w.layoutMu.RUnlock()

	iconic, _, _ := procIsIconic.Call(w.mainHWND)
	visible, _, _ := procIsWindowVisible.Call(w.mainHWND)
	var wr rect
	procGetWindowRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&wr)))
	pt := point{X: int32(stageX), Y: 0}
	procClientToScreen.Call(w.mainHWND, uintptr(unsafe.Pointer(&pt)))

	dpi := getDPI(w.mainHWND)
	rulerOn := false
	if w.mgr != nil {
		rulerOn = w.mgr.EffectivePreferencesForActive().RulerEnabled
	}
	gameRC, _, _ := ComputeStageAndRulerInWorkspace(stageW, stageH, dpi, rulerOn)
	return StageLayoutInfo{
		MainHWND:    w.mainHWND,
		HostVisible: iconic == 0 && visible != 0,
		MainLeft:    wr.Left,
		MainTop:     wr.Top,
		MainRight:   wr.Right,
		MainBottom:  wr.Bottom,
		StageX:      pt.X + gameRC.Left,
		StageY:      pt.Y + gameRC.Top,
		StageW:      gameRC.Right - gameRC.Left,
		StageH:      gameRC.Bottom - gameRC.Top,
	}
}

func (w *Window) syncAnchorOnUI() {
	// ShowWindow and the nested WebView2 pump can dispatch WM_SIZE before
	// the main view has selected a working profile. Defer auxiliary views.
	if w.chromium == nil {
		return
	}
	if w.mainHWND == 0 || w.mgr == nil {
		return
	}
	if w.launchpadMode {
		w.mgr.SyncLiveCanvasLayout(w.computeStageLayoutOnUI())
		w.hideOverlayOnUI()
		w.syncFocusedOverlaysOnUI(StageLayoutInfo{})
		w.syncPowerFloatOnUI()
		w.syncLabyrinthFloatOnUI()
		w.syncPVPFloatOnUI()
		w.syncMapPickerFloatOnUI()
		w.syncChatBubbleWindowOnUI()
		w.keepSettingsAboveStageOnUI()
		w.keepRechargeWindowsAboveStageOnUI()
		w.keepPowerFloatAboveStageOnUI()
		w.keepLabyrinthFloatAboveStageOnUI()
		w.keepPVPFloatAboveStageOnUI()
		w.keepMapPickerFloatAboveStageOnUI()
		return
	}
	lay := w.computeStageLayoutOnUI()
	w.mgr.SyncStageLayout(lay)
	w.syncOverlayOnUI(lay)
	w.syncFocusedOverlaysOnUI(lay)
	w.syncPowerDockOnUI()
	w.syncPowerFloatOnUI()
	w.syncLabyrinthFloatOnUI()
	w.syncPVPFloatOnUI()
	w.syncMapPickerFloatOnUI()
	w.syncChatBubbleWindowOnUI()
	w.keepSettingsAboveStageOnUI()
	w.keepRechargeWindowsAboveStageOnUI()
	w.keepPowerFloatAboveStageOnUI()
	w.keepLabyrinthFloatAboveStageOnUI()
	w.keepPVPFloatAboveStageOnUI()
	w.keepMapPickerFloatAboveStageOnUI()
}

func isModKeyDown(vk uintptr) bool {
	ks, _, _ := procGetKeyState.Call(vk)
	if (int16(ks) & ^int16(0x7FFF)) != 0 {
		return true
	}
	aks, _, _ := procGetAsyncKeyState.Call(vk)
	return (int16(aks) & ^int16(0x7FFF)) != 0
}

func (w *Window) prepareShortcutFocusHandoffOnUI() {
	if w.mainHWND == 0 || w.closingMain {
		return
	}
	fg, _, _ := procGetForegroundWindow.Call()
	isAuxFloat := (w.powerFloatHWND != 0 && fg == w.powerFloatHWND) || (w.labyrinthFloatHWND != 0 && fg == w.labyrinthFloatHWND) || w.isStreamerAuxFloatHWND(fg)
	if fg == w.mainHWND || isAuxFloat {
		w.transferringFocus = true
		if isAuxFloat {
			procSetForegroundWin.Call(w.mainHWND)
		}
		procSetFocus.Call(w.mainHWND)
		w.transferringFocus = false
	}
	if w.chromium != nil {
		w.chromium.Eval("document.activeElement && document.activeElement.blur && document.activeElement.blur()")
	}
}

func (w *Window) handleAppAcceleratorKey(vk uint) bool {
	if w.mgr == nil {
		return false
	}
	ctrlDown := isModKeyDown(vkControl)
	altDown := isModKeyDown(vkMenu)
	shiftDown := isModKeyDown(vkShift)

	// Emergency theme recovery hotkey (works even if WebView2 CSS makes UI unreadable)
	if ctrlDown && altDown && shiftDown && vk == 'R' {
		go w.mgr.EmergencyResetTheme()
		return true
	}
	// Emergency playmod reset hotkey (un-blockable kill switch: Ctrl+Shift+F12 or Ctrl+Alt+Shift+Backspace)
	if (ctrlDown && shiftDown && !altDown && vk == 0x7B) || (ctrlDown && altDown && shiftDown && vk == 0x08) {
		go w.mgr.EmergencyResetAllPlaymod()
		return true
	}

	hasSess := w.mgr.SessionCount() > 0
	if hasSess && ctrlDown && !altDown && !shiftDown && vk >= '1' && vk <= '9' {
		idx := int(vk-'1') + 1
		w.prepareShortcutFocusHandoffOnUI()
		go w.mgr.ActivateSessionByIndex(idx)
		return true
	}
	if hasSess {
		if delta, ok := flashhost.IsBuiltinCycleSessionKey(uint32(vk), ctrlDown, altDown, shiftDown); ok {
			w.prepareShortcutFocusHandoffOnUI()
			go w.mgr.ActivateRelativeSession(delta)
			return true
		}
	}
	prefs := w.mgr.Store().Preferences()
	_, speedPacked, _ := flashhost.NormalizeHotkey(prefs.HotkeyToggleSpeed)
	if flashhost.MatchPackedHotkey(speedPacked, uint32(vk), ctrlDown, altDown, shiftDown) {
		go w.mgr.ToggleSpeedHotkey()
		return true
	}
	_, guidesPacked, _ := flashhost.NormalizeHotkey(prefs.HotkeyToggleGuides)
	if flashhost.MatchPackedHotkey(guidesPacked, uint32(vk), ctrlDown, altDown, shiftDown) {
		go w.mgr.ToggleGuidesHotkey()
		return true
	}
	_, powerPacked, _ := flashhost.NormalizeHotkey(prefs.HotkeyTogglePowerTable)
	if flashhost.MatchPackedHotkey(powerPacked, uint32(vk), ctrlDown, altDown, shiftDown) {
		go w.mgr.TogglePowerTableHotkey()
		return true
	}
	if hasSess {
		_, prevPacked, _ := flashhost.NormalizeHotkey(prefs.HotkeyPrevSession)
		if flashhost.MatchPackedHotkey(prevPacked, uint32(vk), ctrlDown, altDown, shiftDown) {
			w.prepareShortcutFocusHandoffOnUI()
			go w.mgr.ActivateRelativeSession(-1)
			return true
		}
		_, nextPacked, _ := flashhost.NormalizeHotkey(prefs.HotkeyNextSession)
		if flashhost.MatchPackedHotkey(nextPacked, uint32(vk), ctrlDown, altDown, shiftDown) {
			w.prepareShortcutFocusHandoffOnUI()
			go w.mgr.ActivateRelativeSession(1)
			return true
		}
	}
	bindings := packHotkeyBindings(prefs)
	if slot, ok := flashhost.MatchSpeedPresetHotkey(bindings.SpeedPresetMask, uint32(vk), ctrlDown, altDown, shiftDown); ok {
		go w.mgr.ToggleSpeedPresetByIndex(slot)
		return true
	}
	if action, ok := flashhost.MatchBuiltinBrowserHotkey(uint32(vk), ctrlDown, altDown, shiftDown); ok {
		return w.dispatchBuiltinBrowserHotkey(action, hasSess)
	}
	return false
}

func (w *Window) dispatchBuiltinBrowserHotkey(action uintptr, hasSess bool) bool {
	if w.mgr == nil {
		return false
	}
	switch action {
	case flashhost.HotkeyActionCloseActiveSession:
		if !hasSess {
			return false
		}
		w.prepareShortcutFocusHandoffOnUI()
		go w.mgr.CloseActiveSession()
		return true
	case flashhost.HotkeyActionReloadActiveSession:
		if !hasSess {
			return false
		}
		go func() { _ = w.mgr.ReloadSession("") }()
		return true
	case flashhost.HotkeyActionRestartActiveSession:
		if !hasSess {
			return false
		}
		go func() { _ = w.mgr.RestartSession("") }()
		return true
	case flashhost.HotkeyActionReopenClosedSession:
		if !w.mgr.HasRecentlyClosedAccount() {
			return false
		}
		w.prepareShortcutFocusHandoffOnUI()
		go w.mgr.ReopenLastClosedSession()
		return true
	case flashhost.HotkeyActionToggleMuteActiveSession:
		if !hasSess {
			return false
		}
		go w.mgr.ToggleMuteActiveSession()
		return true
	case flashhost.HotkeyActionToggleSidebar:
		if w.launchpadMode {
			return false
		}
		w.toggleSidebarCollapsedOnUI()
		return true
	}
	return false
}

func (w *Window) toggleSidebarCollapsedOnUI() {
	if w == nil || w.mainHWND == 0 || w.closingMain || w.launchpadMode {
		return
	}
	w.collapsed = !w.collapsed
	if !w.collapsed && w.sidebarDIP < minSidebarDIP {
		w.sidebarDIP = w.lastExpandedDIP
	}
	w.layoutChildrenOnUI()
	w.syncAnchorOnUI()
	w.persistSidebarLayoutAsync(w.lastExpandedDIP, w.collapsed)
}

func (w *Window) persistSidebarLayoutAsync(widthDIP int, collapsed bool) {
	if w == nil || w.mgr == nil {
		return
	}
	seq := w.sidebarSeq.Add(1)
	go func() {
		w.sidebarSaveMu.Lock()
		defer w.sidebarSaveMu.Unlock()
		if w.sidebarSeq.Load() != seq {
			return
		}
		_, _ = w.mgr.SetSidebarLayout(widthDIP, collapsed, false)
	}()
}

func (w *Window) runOnUI(fn func()) {
	if w.mainHWND == 0 {
		return
	}
	id := gRunID.Add(1)
	gRunFns.Store(id, fn)
	procPostMessageW.Call(w.mainHWND, wmShellRunUI, id, 0)
}

// --- ShellHooks implementation ---

func (w *Window) OnActiveChannelChanged(ch *worker.FrameChannel, activeView *SessionView, focusStage bool) {
	w.runOnUI(func() {
		if w.closingMain || w.mgr == nil {
			return
		}
		w.reconcileFramesOnUI()
		if activeView != nil && activeView.Detached {
			if f := w.frames[activeView.ID]; f != nil && focusStage {
				f.frame.show(true)
				w.syncFrameStage(f)
			}
			focusStage = false
			if main, ok := w.mgr.sessionViewByID(w.mgr.DockedSessionID()); ok {
				activeView = &main
			} else {
				activeView = nil
			}
		}
		title := "DDT Hub"
		if activeView != nil {
			lbl := activeView.Remark
			if lbl == "" {
				lbl = activeView.Username
			}
			title = fmt.Sprintf("DDT Hub - %s [%s]", lbl, activeView.ServerShort)
		}
		if p, err := syscall.UTF16PtrFromString(title); err == nil {
			procSetWindowTextW.Call(w.mainHWND, uintptr(unsafe.Pointer(p)))
		}
		if !w.syncSessionLayoutModeOnUI() && !w.launchpadMode {
			procInvalidateRect.Call(w.mainHWND, 0, 0)
		}
		w.syncChannelBrowserVisibilityOnUI()
		w.syncAnchorOnUI()
		if focusStage && !w.launchpadMode && ch != nil && (activeView == nil || activeView.Stage != "browser_login") {
			w.transferFocusToWorkerOnUI(ch)
		} else {
			w.mgr.WakeInactiveWorkers()
		}
	})
}

func (w *Window) canTransferFocusToStageOnUI(targetHostHWND uintptr) bool {
	if w.mainHWND == 0 || w.closingMain || w.launchpadMode {
		return false
	}
	if iconic, _, _ := procIsIconic.Call(w.mainHWND); iconic != 0 {
		return false
	}
	fg, _, _ := procGetForegroundWindow.Call()
	if w.isSettingsVisibleOnUI() && fg == w.settingsHWND {
		return false
	}
	if w.isRechargeWindowForegroundOnUI(fg) {
		return false
	}
	if fg == 0 || fg == w.mainHWND || (targetHostHWND != 0 && fg == targetHostHWND) {
		return true
	}
	if w.powerFloatHWND != 0 && fg == w.powerFloatHWND {
		return true
	}
	if w.labyrinthFloatHWND != 0 && fg == w.labyrinthFloatHWND {
		return true
	}
	if w.chatBubbleHWND != 0 && fg == w.chatBubbleHWND {
		return true
	}
	if w.isStreamerAuxFloatHWND(fg) {
		return true
	}
	if w.mgr != nil && w.mgr.HasWorkerHostHWND(fg) {
		return true
	}
	fgOwner, _, _ := procGetWindowShell.Call(fg, gwOwnerShell)
	return fgOwner == w.mainHWND && fg != w.settingsHWND && !w.isRechargeWindowHWNDOnUI(fg)
}

func isWorkerWindowActivable(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
		return false
	}
	// Never treat a DWM-cloaked worker window (still running synchronous RedrawWindow before reveal)
	// as visible/ready, or outgoing workers will hide before the incoming window is composited!
	if isWindowCloakedForWGC(hwnd) {
		return false
	}
	ex, _, _ := procGetWindowLongW.Call(hwnd, gwlExStyle)
	return (ex & 0x08000000) == 0 // ignore parked WS_EX_NOACTIVATE capturable background windows
}

const seamlessHideReleaseDelay = 20 * time.Millisecond // >= 1 full 60Hz DWM compositor frame after uncloak

func (w *Window) scheduleReleaseInactiveWorkersOnUI(gen uint64, delay time.Duration) {
	if w.mainHWND == 0 || w.closingMain || w.mgr == nil || w.focusGen != gen {
		return
	}
	if w.holdReleaseGen == gen {
		return
	}
	w.holdReleaseGen = gen
	if delay <= 0 {
		w.mgr.WakeInactiveWorkers()
		return
	}
	time.AfterFunc(delay, func() {
		w.runOnUI(func() {
			if w.closingMain || w.focusGen != gen || w.mgr == nil {
				return
			}
			w.mgr.WakeInactiveWorkers()
		})
	})
}

func (w *Window) onWorkerPresentedOnUI(presentedHWND uintptr) {
	if w.mainHWND == 0 || w.closingMain || w.launchpadMode || w.mgr == nil || presentedHWND == 0 {
		return
	}
	ch := w.mgr.ActiveFrameChannel()
	if ch == nil || ch.FlashHostHWND() != presentedHWND {
		return
	}
	if isWindowCloakedForWGC(presentedHWND) {
		return
	}
	w.tryFocusWorkerOnceOnUI(ch)
	w.scheduleReleaseInactiveWorkersOnUI(w.focusGen, seamlessHideReleaseDelay)
}

func (w *Window) tryFocusWorkerOnceOnUI(ch *worker.FrameChannel) bool {
	if w.mainHWND == 0 || w.closingMain || w.launchpadMode || ch == nil || w.mgr == nil {
		return false
	}
	if w.mgr.ActiveFrameChannel() != ch {
		return false
	}
	hostHWND := ch.FlashHostHWND()
	if !w.canTransferFocusToStageOnUI(hostHWND) {
		return false
	}
	fg, _, _ := procGetForegroundWindow.Call()

	// Case 1: Target worker ALREADY owns OS foreground AND is visibly uncloaked!
	// Ensure child focus and release outgoing background workers after 1 DWM frame.
	if hostHWND != 0 && fg == hostHWND {
		if isWindowCloakedForWGC(hostHWND) {
			return false
		}
		procPostMessageW.Call(hostHWND, flashhost.WmHostActivateFocus, 0, 0)
		w.scheduleReleaseInactiveWorkersOnUI(w.focusGen, seamlessHideReleaseDelay)
		return true
	}

	// Case 2: Outgoing sibling Flash worker STILL holds OS foreground (in-game hotkey switch!).
	// Grant AllowSetForegroundWindow(targetPID) immediately even while target is still preparing/cloaked
	// so target claims foreground cleanly on its first ApplyDirectNativeRect pass, and only transfer
	// SetForegroundWindow directly once target is visible & uncloaked.
	isAuxFloat := (w.powerFloatHWND != 0 && fg == w.powerFloatHWND) || (w.labyrinthFloatHWND != 0 && fg == w.labyrinthFloatHWND) || w.isStreamerAuxFloatHWND(fg)
	if fg != 0 && fg != w.mainHWND && !isAuxFloat && w.mgr.HasWorkerHostHWND(fg) {
		ch.BumpFocus()
		wakeWorkerHost(ch)
		if isWorkerWindowActivable(hostHWND) {
			procPostMessageW.Call(fg, flashhost.WmHostYieldForeground, uintptr(ch.WorkerPID()), hostHWND)
		} else if pid := ch.WorkerPID(); pid != 0 {
			procPostMessageW.Call(fg, flashhost.WmHostYieldForeground, uintptr(pid), 0)
		}
		return false
	}

	// Case 3: Foreground is mainHWND (sidebar WebView2 click / shortcut) or aux float window or 0.
	// Reclaim Win32 focus onto mainHWND's UI thread first so gptiForeground belongs to this process,
	// then grant & activate the target Flash worker!
	if fg == w.mainHWND || isAuxFloat {
		w.transferringFocus = true
		if isAuxFloat {
			procSetForegroundWin.Call(w.mainHWND)
		}
		procSetFocus.Call(w.mainHWND)
		w.transferringFocus = false
	}
	if pid := ch.WorkerPID(); pid != 0 {
		allowForegroundForPID(pid)
	}
	ch.BumpFocus()
	wakeWorkerHost(ch)

	if !isWorkerWindowActivable(hostHWND) {
		return false
	}
	procSetForegroundWin.Call(hostHWND)
	procPostMessageW.Call(hostHWND, flashhost.WmHostActivateFocus, 0, 0)
	fgAfter, _, _ := procGetForegroundWindow.Call()
	if fgAfter == hostHWND {
		w.scheduleReleaseInactiveWorkersOnUI(w.focusGen, seamlessHideReleaseDelay)
		return true
	}
	return false
}

func (w *Window) transferFocusToWorkerOnUI(ch *worker.FrameChannel) {
	if w.mainHWND == 0 || w.closingMain || ch == nil {
		return
	}
	w.focusGen++
	gen := w.focusGen
	if w.tryFocusWorkerOnceOnUI(ch) {
		// Even after immediate success, keep one 30ms check in case async WebView2 pointerup tried to steal focus.
		time.AfterFunc(30*time.Millisecond, func() {
			w.runOnUI(func() {
				if w.closingMain || w.launchpadMode || w.focusGen != gen || w.mgr == nil || w.mgr.ActiveFrameChannel() != ch {
					return
				}
				w.tryFocusWorkerOnceOnUI(ch)
				w.scheduleReleaseInactiveWorkersOnUI(gen, 0)
			})
		})
		return
	}

	// Short UI-thread follow-ups complete 1-hop handoff if WmShellWorkerPresented hasn't arrived yet,
	// while preserving outgoing HoldVisible until the incoming window uncloaks (with a 220ms safety ceiling).
	delays := []time.Duration{20 * time.Millisecond, 65 * time.Millisecond, 220 * time.Millisecond}
	for i, delay := range delays {
		d := delay
		isLast := i == len(delays)-1
		time.AfterFunc(d, func() {
			w.runOnUI(func() {
				if w.closingMain || w.launchpadMode || w.focusGen != gen || w.mgr == nil {
					return
				}
				if w.mgr.ActiveFrameChannel() != ch {
					return
				}
				done := w.tryFocusWorkerOnceOnUI(ch)
				if done {
					w.scheduleReleaseInactiveWorkersOnUI(gen, seamlessHideReleaseDelay)
				} else if isLast {
					w.scheduleReleaseInactiveWorkersOnUI(gen, 0)
				}
			})
		})
	}
}

func (w *Window) OnSessionStateUpdated() {
	w.runOnUI(func() {
		if w.mainHWND != 0 {
			if !w.syncSessionLayoutModeOnUI() && !w.launchpadMode {
				var cliRC rect
				procGetClientRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&cliRC)))
				w.layoutMu.RLock()
				sx := w.stageX
				w.layoutMu.RUnlock()
				stageRC := rect{Left: int32(sx), Top: 0, Right: cliRC.Right, Bottom: cliRC.Bottom}
				procInvalidateRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&stageRC)), 0)
			}
			w.syncChannelBrowserVisibilityOnUI()
			w.syncAnchorOnUI()
		}
	})
}

func (w *Window) OnSidebarLayoutChanged(widthDIP int, collapsed bool) {
	w.runOnUI(func() {
		w.collapsed = collapsed
		if widthDIP >= minSidebarDIP && widthDIP <= maxSidebarDIP {
			w.sidebarDIP = widthDIP
			w.lastExpandedDIP = widthDIP
		}
		// Never alter outer window bounds when toggling/resizing sidebar!
		w.layoutChildrenOnUI()
		w.syncAnchorOnUI()
	})
}

func (w *Window) ApplyWindowPreset(preset string) {
	w.runOnUI(func() {
		w.applyWindowPresetOnUI(preset)
	})
}

func (w *Window) applyWindowPresetOnUI(preset string) {
	if w.mainHWND == 0 {
		return
	}
	if preset == "maximized" {
		procShowWindow.Call(w.mainHWND, swMaximize)
		w.layoutChildrenOnUI()
		w.syncAnchorOnUI()
		return
	}
	if zoomed, _, _ := procIsZoomed.Call(w.mainHWND); zoomed != 0 {
		procShowWindow.Call(w.mainHWND, swRestore)
	}
	dpi := getDPI(w.mainHWND)
	var gameW, gameH int
	switch preset {
	case "compact", "standard":
		gameW, gameH = 1000, 600
	case "large":
		gameW, gameH = 1500, 900
	default: // "medium"
		gameW, gameH = 1250, 750
	}
	sideDIP := w.sidebarDIP
	if w.collapsed {
		sideDIP = collapsedRailDIP
	}
	extraBottomDIP := 0
	if w.mgr != nil {
		extraBottomDIP = computeBottomExtraDIP(w.mgr.EffectivePreferencesForActive())
	}
	sideAndSashPx := scaleDIP(sideDIP+sashDIPWidth, dpi)
	extraBottomPx := scaleDIP(extraBottomDIP, dpi)
	wantStageW := scaleDIP(gameW, dpi)
	wantStageH := scaleDIP(gameH, dpi)

	style, _, _ := procGetWindowLongW.Call(w.mainHWND, gwlStyle)
	exStyle, _, _ := procGetWindowLongW.Call(w.mainHWND, gwlExStyle)
	maxCW, maxCH := maxClientArea(w.mainHWND, style, exStyle, dpi)
	if maxCW > 0 && maxCH > 0 {
		maxAvailW := maxCW - sideAndSashPx
		maxAvailH := maxCH - extraBottomPx
		if maxAvailW > 100 && maxAvailH > 60 {
			fitW, fitH := fitExact5x3(min(wantStageW, maxAvailW), min(wantStageH, maxAvailH))
			wantStageW, wantStageH = fitW, fitH
		}
	}
	reqW := sideAndSashPx + wantStageW
	reqH := wantStageH + extraBottomPx
	if maxCH > 0 && reqH > maxCH {
		reqH = maxCH
	}
	rc := rect{Right: int32(reqW), Bottom: int32(reqH)}
	adjustRectForDPI(&rc, style, exStyle, dpi)
	procSetWindowPos.Call(w.mainHWND, 0, 0, 0, uintptr(rc.Right-rc.Left), uintptr(rc.Bottom-rc.Top), swpNoMove|swpNoZOrder|swpNoActivate)
	w.layoutChildrenOnUI()
	w.syncAnchorOnUI()
}

func (w *Window) OnVisualPrefsChanged() {
	w.runOnUI(func() {
		if w.mainHWND == 0 || w.mgr == nil {
			return
		}
		w.reconcileFramesOnUI()
		prefs := w.mgr.EffectivePreferencesForActive()
		if w.overlayHWND != 0 {
			configureOverlayWindowAffinity(w.overlayHWND, prefs)
		}
		for _, g := range w.frames {
			if h := g.frame.guideHWND; h != 0 {
				configureOverlayWindowAffinity(h, prefs)
			}
		}
		nextExtraDIP := computeBottomExtraDIP(prefs)
		prevExtraDIP := w.lastBottomExtraDIP
		w.lastRulerEnabled = prefs.RulerEnabled
		w.lastBottomExtraDIP = nextExtraDIP

		// The workbench mode is independent of session count. Switch between
		// full-window launchpad and classic sidebar + empty stage layout.
		if w.syncSessionLayoutModeOnUI() {
			w.syncChannelBrowserVisibilityOnUI()
			w.syncAnchorOnUI()
			return
		}

		// When toggling bottom ruler or bottom power-table dock on a windowed preset,
		// expand/contract outer height so the 5:3 game stage maintains its exact resolution without shrinking!
		if nextExtraDIP != prevExtraDIP && !w.launchpadMode {
			if zoomed, _, _ := procIsZoomed.Call(w.mainHWND); zoomed == 0 {
				switch prefs.WindowPreset {
				case "compact", "standard", "medium", "large":
					w.applyWindowPresetOnUI(prefs.WindowPreset)
					return
				default:
					dpi := getDPI(w.mainHWND)
					var cliRC rect
					procGetClientRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&cliRC)))
					curCW := int(cliRC.Right - cliRC.Left)
					curCH := int(cliRC.Bottom - cliRC.Top)
					wantCH := curCH + scaleDIP(nextExtraDIP-prevExtraDIP, dpi)
					minCH := scaleDIP(minOuterClientHDIP, dpi)
					if prefs.RulerEnabled {
						minCH += scaleDIP(rulerDIPHeight, dpi)
					}
					style, _, _ := procGetWindowLongW.Call(w.mainHWND, gwlStyle)
					exStyle, _, _ := procGetWindowLongW.Call(w.mainHWND, gwlExStyle)
					_, maxCH := maxClientArea(w.mainHWND, style, exStyle, dpi)
					if wantCH < minCH {
						wantCH = minCH
					}
					if maxCH > 0 && wantCH > maxCH {
						wantCH = maxCH
					}
					rc := rect{Right: int32(curCW), Bottom: int32(wantCH)}
					adjustRectForDPI(&rc, style, exStyle, dpi)
					procSetWindowPos.Call(w.mainHWND, 0, 0, 0, uintptr(rc.Right-rc.Left), uintptr(rc.Bottom-rc.Top), swpNoMove|swpNoZOrder|swpNoActivate)
				}
			}
		}
		w.layoutChildrenOnUI()
		w.syncAnchorOnUI()
	})
}

// OnPVPHUDUpdated refreshes only the layered PVP HUD overlay on the UI thread without
// re-laying out WebView2 children or broadcasting SyncStageLayout to workers on every damage tick.
func (w *Window) OnPVPHUDUpdated() {
	w.runOnUI(func() {
		if w.mainHWND == 0 || w.closingMain || w.mgr == nil {
			return
		}
		w.syncPVPOverlayOnUI(w.focusedStage(w.StageScreenLayout()))
	})
}

func (w *Window) OnThemeChanged(st theme.State) {
	w.runOnUI(func() {
		w.applyNativeThemeOnUI(st.Native)
	})
}

func (w *Window) OnLiveCaptureFrame() {}

func (w *Window) OnLiveCaptureConfigChanged() {
	w.runOnUI(func() {
		if w.mainHWND == 0 || w.closingMain {
			return
		}
		if !w.launchpadMode {
			var cliRC rect
			procGetClientRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&cliRC)))
			w.layoutMu.RLock()
			sx := w.stageX
			w.layoutMu.RUnlock()
			stageRC := rect{Left: int32(sx), Top: 0, Right: cliRC.Right, Bottom: cliRC.Bottom}
			procInvalidateRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&stageRC)), 0)
		}
	})
}

func (w *Window) applyNativeThemeOnUI(nt theme.NativeTheme) {
	if w.mainHWND == 0 || w.closingMain {
		return
	}
	w.nativeTheme = nt
	w.reconcileFramesOnUI()

	if nb, _, _ := procCreateSolidBrush.Call(parseHexColorBGR(nativeAppBgHex(nt), 0x00F3F3F3)); nb != 0 {
		if w.brushApp != 0 {
			procDeleteObject.Call(w.brushApp)
		}
		w.brushApp = nb
	}
	if nb, _, _ := procCreateSolidBrush.Call(parseHexColorBGR(nt.SashColor, 0x00DCDCDC)); nb != 0 {
		if w.brushIdle != 0 {
			procDeleteObject.Call(w.brushIdle)
		}
		w.brushIdle = nb
	}
	if nb, _, _ := procCreateSolidBrush.Call(parseHexColorBGR(nt.SashHotColor, 0x00B86600)); nb != 0 {
		if w.brushHot != 0 {
			procDeleteObject.Call(w.brushHot)
		}
		w.brushHot = nb
	}
	if nb, _, _ := procCreateSolidBrush.Call(parseHexColorBGR(nt.StageBgColor, 0x00FAFAFA)); nb != 0 {
		if w.brushCanvas != 0 {
			procDeleteObject.Call(w.brushCanvas)
		}
		w.brushCanvas = nb
	}

	applyWindowDarkTitlebar(w.mainHWND, nt.DarkTitlebar)
	if w.settingsHWND != 0 {
		applyWindowDarkTitlebar(w.settingsHWND, nt.DarkTitlebar)
	}
	if w.closeConfirmHWND != 0 {
		applyWindowDarkTitlebar(w.closeConfirmHWND, nt.DarkTitlebar)
	}
	if w.powerFloatHWND != 0 {
		applyWindowDarkTitlebar(w.powerFloatHWND, nt.DarkTitlebar)
	}
	if w.labyrinthFloatHWND != 0 {
		applyWindowDarkTitlebar(w.labyrinthFloatHWND, nt.DarkTitlebar)
	}
	w.applyRechargeDarkTitlebarOnUI(nt.DarkTitlebar)
	w.applyStreamerDarkTitlebarOnUI(nt.DarkTitlebar)

	w.applyWebView2ThemeBgOnUI(w.chromium)
	w.applyWebView2ThemeBgOnUI(w.settingsCr)
	w.applyWebView2ThemeBgOnUI(w.closeConfirmCr)
	w.applyWebView2ThemeBgOnUI(w.powerDockCr)
	w.applyWebView2ThemeBgOnUI(w.powerFloatCr)
	w.applyWebView2ThemeBgOnUI(w.labyrinthFloatCr)
	w.syncChatBubbleWindowOnUI()

	if w.sashHWND != 0 {
		procInvalidateRect.Call(w.sashHWND, 0, 0)
	}
	if !w.launchpadMode {
		var cr rect
		procGetClientRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&cr)))
		w.layoutMu.RLock()
		sx := w.stageX
		w.layoutMu.RUnlock()
		stageRC := rect{Left: int32(sx), Top: 0, Right: cr.Right, Bottom: cr.Bottom}
		procInvalidateRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&stageRC)), 0)
	}
}

func (w *Window) StageScreenLayout() StageLayoutInfo {
	return w.computeStageLayoutOnUI()
}

func (w *Window) RequestCloseWindow() {
	w.runOnUI(func() {
		if w.mainHWND != 0 {
			w.forceClosing = true
			procPostMessageW.Call(w.mainHWND, wmClose, 0, 0)
		}
	})
}

// --- Window Procedures ---

func mainWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	var w *Window
	if raw, ok := gWindows.Load(hwnd); ok {
		w = raw.(*Window)
	}

	switch m {
	case wmGetMinMaxInfo:
		if lParam != 0 {
			mmi := (*minMaxInfo)(*(*unsafe.Pointer)(unsafe.Pointer(&lParam)))
			dpi := getDPI(hwnd)
			style, _, _ := procGetWindowLongW.Call(hwnd, gwlStyle)
			exStyle, _, _ := procGetWindowLongW.Call(hwnd, gwlExStyle)
			minHDIP := minOuterClientHDIP
			if w != nil && w.mgr != nil && w.mgr.EffectivePreferencesForActive().RulerEnabled {
				minHDIP += rulerDIPHeight
			}
			rc := rect{
				Right:  int32(scaleDIP(minOuterClientWDIP, dpi)),
				Bottom: int32(scaleDIP(minHDIP, dpi)),
			}
			adjustRectForDPI(&rc, style, exStyle, dpi)
			mmi.PtMinTrackSize.X = rc.Right - rc.Left
			mmi.PtMinTrackSize.Y = rc.Bottom - rc.Top
			return 0
		}

	case wmEraseBkgnd:
		return 1

	case wmPaint:
		if w != nil {
			w.paintLightBackdropOnUI()
			return 0
		}

	case wmEnterSizeMove:
		if w != nil {
			w.inSizeMove = true
		}
		return 0

	case wmExitSizeMove:
		if w != nil {
			w.inSizeMove = false
			w.layoutChildrenOnUI()
			w.syncAnchorOnUI()
			w.syncCustomWindowPresetAfterManualResize()
		}
		return 0

	case wmSize:
		if w != nil {
			w.layoutChildrenOnUI()
			if !w.inSizeMove || time.Since(w.lastSizeSync) >= 32*time.Millisecond {
				w.lastSizeSync = time.Now()
				w.syncAnchorOnUI()
			}
		}
		return 0

	case wmMove:
		if w != nil {
			if w.chromium != nil {
				_ = w.chromium.NotifyParentWindowPositionChanged()
			}
			if w.powerDockCr != nil {
				_ = w.powerDockCr.NotifyParentWindowPositionChanged()
			}
			w.notifyChannelBrowserMovedOnUI()
			w.syncAnchorOnUI()
		}
		return 0

	case wmActivate:
		if w != nil && !w.transferringFocus && (wParam&0xFFFF) != 0 {
			// When the main shell becomes active (click, Alt+Tab, Win+D restore), re-sync active worker geometry/Z-order without stealing focus.
			w.syncAnchorOnUI()
		}

	case wmLButtonDown:
		if w != nil && !w.launchpadMode && w.mgr != nil {
			clickX := int(int16(lParam & 0xFFFF))
			w.layoutMu.RLock()
			sx := w.stageX
			w.layoutMu.RUnlock()
			if clickX >= sx {
				w.focusMainStageOnUI()
			}
		}

	case wmDpiChanged:
		if w != nil {
			w.layoutChildrenOnUI()
			w.syncAnchorOnUI()
		}
		return 0

	case wmKeyDown, wmSysKeyDown:
		if w != nil && (lParam&(1<<30)) == 0 {
			if w.handleAppAcceleratorKey(uint(wParam)) {
				return 0
			}
		}

	case wmSysCommand:
		if (wParam & 0xFFF0) == scKeyMenu {
			return 0
		}
		if (wParam & 0xFFF0) == scMinimize && w != nil && w.mgr != nil {
			if w.mgr.HasAnyCapturableBackgroundSession() {
				// Park the canvas before the workbench stops covering it.
				lay := w.computeStageLayoutOnUI()
				lay.HostVisible = false
				if w.launchpadMode {
					w.mgr.SyncLiveCanvasLayout(lay)
				} else {
					w.mgr.SyncStageLayout(lay)
				}
			}
			if w.minimizeOverGameOnUI() {
				return 0
			}
		}

	case wmShellRunUI:
		if fn, ok := gRunFns.LoadAndDelete(wParam); ok {
			fn.(func())()
			return 1
		}
		return 0

	case flashhost.WmShellWorkerActivated:
		if w != nil && w.mgr != nil && len(w.frames) > 0 {
			id := w.mgr.DockedSessionID()
			if fg, _, _ := procGetForegroundWindow.Call(); fg == wParam && fg != 0 && fg == w.mgr.SessionHostHWND(id) {
				w.mgr.observeWindowFocus(id)
			}
		}
		return 0
	case flashhost.WmShellSwitchSession:
		if w != nil && w.mgr != nil {
			idx := int(wParam)
			go w.mgr.ActivateSessionByIndex(idx)
		}
		return 0

	case flashhost.WmShellCycleSession:
		if w != nil && w.mgr != nil {
			if wParam == flashhost.CycleSessionPrev {
				go w.mgr.ActivateRelativeSession(-1)
			} else {
				go w.mgr.ActivateRelativeSession(1)
			}
		}
		return 0

	case flashhost.WmShellWorkerPresented:
		if w != nil {
			w.onWorkerPresentedOnUI(wParam)
		}
		return 0

	case flashhost.WmShellHotkey:
		if w != nil && w.mgr != nil {
			switch wParam {
			case flashhost.HotkeyActionToggleGuides:
				go w.mgr.ToggleGuidesHotkey()
			case flashhost.HotkeyActionToggleSpeed:
				go w.mgr.ToggleSpeedHotkey()
			case flashhost.HotkeyActionPrevSession:
				go w.mgr.ActivateRelativeSession(-1)
			case flashhost.HotkeyActionNextSession:
				go w.mgr.ActivateRelativeSession(1)
			case flashhost.HotkeyActionTogglePowerTable:
				go w.mgr.TogglePowerTableHotkey()
			case flashhost.HotkeyActionSpeedPreset:
				go w.mgr.ToggleSpeedPresetByIndex(int(lParam))
			case flashhost.HotkeyActionPlaymodEmergencyReset:
				go w.mgr.EmergencyResetAllPlaymod()
			case flashhost.HotkeyActionCloseActiveSession,
				flashhost.HotkeyActionReloadActiveSession,
				flashhost.HotkeyActionRestartActiveSession,
				flashhost.HotkeyActionReopenClosedSession,
				flashhost.HotkeyActionToggleMuteActiveSession,
				flashhost.HotkeyActionToggleSidebar:
				w.dispatchBuiltinBrowserHotkey(wParam, w.mgr.SessionCount() > 0)
			}
		}
		return 0

	case wmTrayCallback:
		if w != nil {
			switch lParam {
			case wmLButtonUp, wmLButtonDblClk:
				w.restoreFromTrayOnUI()
			case wmRButtonUp:
				w.showTrayContextMenuOnUI()
			}
		}
		return 0

	case wmTrayRestore:
		if w != nil {
			w.restoreFromTrayOnUI()
		}
		return 0

	case wmCommand:
		if w != nil {
			switch wParam & 0xFFFF {
			case trayMenuRestoreID:
				w.restoreFromTrayOnUI()
				return 0
			case trayMenuExitID:
				w.forceClosing = true
				procPostMessageW.Call(hwnd, wmClose, 0, 0)
				return 0
			}
		}

	case wmClose:
		if w != nil {
			if !w.forceClosing && w.mgr != nil && w.chromium != nil {
				if w.launchpadMode && w.mgr.SessionCount() > 0 {
					w.minimizeToTrayOnUI()
					w.notifyManagerHiddenOnUI()
					return 0
				}
				switch account.NormalizeCloseAction(w.mgr.Store().Preferences().CloseAction) {
				case "tray":
					w.minimizeToTrayOnUI()
					return 0
				case "ask":
					w.openCloseConfirmOnUI()
					return 0
				}
			}
			w.closingMain = true
			w.persistWindowBoundsOnClose()
			// Hide all Flash worker stages, the tucked live-canvas, overlays, and mainHWND together
			// in the same frame BEFORE tearing down WebView2 and worker processes in the background.
			if w.mgr != nil {
				w.mgr.BeginShutdown()
			}
			if w.overlayHWND != 0 {
				procShowWindow.Call(w.overlayHWND, swHide)
			}
			procShowWindow.Call(hwnd, swHide)
			w.removeTrayIconOnUI()
			w.closeCloseConfirmOnUI()
			w.closeAllChannelBrowsersOnUI()
			w.destroyFramesOnUI()
			w.closeAllRechargeWindowsOnUI()
			if w.overlayHWND != 0 {
				procDestroyWindow.Call(w.overlayHWND)
				w.overlayHWND = 0
			}
			w.destroyPlaymodOverlayOnUI()
			if w.settingsHWND != 0 {
				procDestroyWindow.Call(w.settingsHWND)
				w.settingsHWND = 0
			}
			if w.powerFloatHWND != 0 {
				procDestroyWindow.Call(w.powerFloatHWND)
				w.powerFloatHWND = 0
			}
			if w.labyrinthFloatHWND != 0 {
				procDestroyWindow.Call(w.labyrinthFloatHWND)
				w.labyrinthFloatHWND = 0
			}
			if w.powerDockHWND != 0 {
				procDestroyWindow.Call(w.powerDockHWND)
				w.powerDockHWND = 0
			}
			w.destroyChatBubbleOnUI()
			w.destroyStreamerWindowsOnUI()
			for _, rel := range w.accelReleases {
				if rel != nil {
					rel()
				}
			}
			w.accelReleases = nil
		}
		procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		if w != nil {
			w.removeTrayIconOnUI()
		}
		gWindows.Delete(hwnd)
		procPostQuitMessage.Call(0)
		return 0
	}

	if w != nil && !w.closingMain && wmTaskbarCreatedMsg != 0 && m == uintptr(wmTaskbarCreatedMsg) {
		w.readdTrayIconOnUI()
		w.runOnUI(func() {
			if !w.closingMain {
				w.rebuildGameTaskbar()
			}
		})
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}

// paintLightBackdropOnUI double-buffers the right-hand workspace in a clean light theme (#FAFAFA)
// matching the left sidebar whenever no game frame is currently visible.
func (w *Window) paintLightBackdropOnUI() {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(w.mainHWND, uintptr(unsafe.Pointer(&ps)))
	defer procEndPaint.Call(w.mainHWND, uintptr(unsafe.Pointer(&ps)))

	if w.launchpadMode {
		return
	}

	var cr rect
	procGetClientRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&cr)))
	cw := int(cr.Right - cr.Left)
	ch := int(cr.Bottom - cr.Top)
	if cw <= 0 || ch <= 0 {
		return
	}

	// Paint the FULL right-side client height (0..ch) so transitioning bottom dock height NEVER leaves stale ruler pixels!
	// (mainHWND has WS_CLIPCHILDREN, so any visible powerDockHWND child is automatically preserved without flicker.)
	w.layoutMu.RLock()
	rx := w.stageX
	paintH := w.stageH
	w.layoutMu.RUnlock()
	if paintH <= 0 || paintH > ch {
		paintH = ch
	}
	rw := cw - rx
	if rw <= 0 {
		return
	}

	memDC, _, _ := procCreateCompatibleDC.Call(hdc)
	if memDC == 0 {
		fillRC := rect{Left: int32(rx), Top: 0, Right: int32(cw), Bottom: int32(ch)}
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&fillRC)), w.brushCanvas)
		return
	}
	defer procDeleteDC.Call(memDC)

	bmp, _, _ := procCreateCompatibleBitmap.Call(hdc, uintptr(rw), uintptr(ch))
	if bmp == 0 {
		return
	}
	defer procDeleteObject.Call(bmp)
	oldBmp, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, oldBmp)

	localRC := rect{Left: 0, Top: 0, Right: int32(rw), Bottom: int32(ch)}
	procFillRect.Call(memDC, uintptr(unsafe.Pointer(&localRC)), w.brushCanvas)
	procSetBkMode.Call(memDC, transparentBk)

	// Determine concise status text for idle vs connecting/loading/error (zero-alloc query)
	var titleText, subText, hintText string
	mutedColor := parseHexColorBGR(w.nativeTheme.StageSubColor, 0x00A69E96)
	subColor := mutedColor
	info := w.mgr.ActiveBackdropInfo()

	if !info.HasActive {
		titleText = "DDT Hub"
		subText = ""
	} else {
		lbl := info.Remark
		if lbl == "" {
			lbl = info.Username
		}
		titleText = lbl
		switch info.Stage {
		case "browser_login":
			subText = "正在加载渠道登录 / 选服页..."
		case "logging_in":
			subText = "正在登录..."
		case "resolving":
			subText = "正在解析进服参数..."
		case "loading":
			subText = "正在加载游戏画面..."
		case "error":
			subText = info.Error
			if subText == "" {
				subText = "连接异常"
			}
			switch info.ErrorCode {
			case "edgeone_challenge":
				hintText = "非登录器故障，请关闭代理/加速器或切换网络后重试"
			case "server_http_error":
				hintText = "官方服务器异常（非登录器故障），请等待恢复后重试"
			case "login_timeout", "login_network_error":
				hintText = "网络或官网问题（非登录器故障），请检查网络后重试"
			case "launch_params_missing":
				hintText = "游戏服可能维护中，请稍后重试或点击左侧「导出日志」"
			default:
				switch protocol.ClassifyErrorOrigin(info.ErrorCode) {
				case "network":
					hintText = "网络或游戏服问题（非登录器故障），请检查网络后重试"
				case "auth":
					hintText = "请核对账号信息后点击左侧「重试」"
				default:
					hintText = "请点击左侧「重试」，反复出现可「导出日志」反馈"
				}
			}
			if w.nativeTheme.DarkTitlebar {
				subColor = 0x007171F8 // Soft coral red (BGR for #F87171) on dark backdrop
			} else {
				subColor = 0x002626DC // Soft crimson (BGR for #DC2626) on light backdrop
			}
		case "online":
			// Clean light backdrop without centered placeholder text once live game window is online
			titleText = ""
			subText = ""
		default:
			subText = "正在初始化画布..."
		}
	}

	dpi := getDPI(w.mainHWND)
	effPrefs := w.mgr.EffectivePreferencesForActive()
	showRuler := effPrefs.RulerEnabled && (!info.HasActive || info.Stage != "browser_login")
	gameRC, rulerRC, hasRuler := ComputeStageAndRulerInWorkspace(rw, paintH, dpi, showRuler)
	cy := int(gameRC.Top+gameRC.Bottom) / 2
	if cy <= 0 {
		cy = paintH / 2
	}
	fontFace, _ := syscall.UTF16PtrFromString("Microsoft YaHei UI")
	titleH := -scaleDIP(22, dpi)
	titleWeight := uintptr(300) // Light watermark weight when idle
	titleColor := parseHexColorBGR(w.nativeTheme.StageTitleColor, 0x00D0C9C2)
	if info.HasActive {
		titleH = -scaleDIP(16, dpi)
		titleWeight = 600
		if w.nativeTheme.DarkTitlebar {
			titleColor = 0x00F3EDE6 // Crisp light #E6EDF3 in BGR
		} else {
			titleColor = 0x003B3B3B
		}
	}

	// Keep centered message column comfortably bounded so long error text wraps cleanly without clipping.
	boxPadX := scaleDIP(28, dpi)
	availW := rw - boxPadX*2
	if availW < 120 {
		availW = max(60, rw-16)
	}
	boxW := min(availW, scaleDIP(540, dpi))
	boxLeft := (rw - boxW) / 2
	boxRight := boxLeft + boxW

	var hSubFont uintptr
	var subPtr *uint16
	subBlockH := 0
	const multiLineFlags = dtCenter | dtWordBreak | dtNoPrefix | dtEditControl
	if subText != "" {
		subH := -scaleDIP(13, dpi)
		hSubFont, _, _ = procCreateFontW.Call(
			uintptr(int32(subH)), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, cleartypeQuality, 0, uintptr(unsafe.Pointer(fontFace)),
		)
		if ptr, err := syscall.UTF16PtrFromString(subText); err == nil {
			subPtr = ptr
			if hSubFont != 0 {
				oldF, _, _ := procSelectObject.Call(memDC, hSubFont)
				calcRC := rect{Left: int32(boxLeft), Top: 0, Right: int32(boxRight), Bottom: 0}
				procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(subPtr)), ^uintptr(0), uintptr(unsafe.Pointer(&calcRC)), multiLineFlags|dtCalcRect)
				procSelectObject.Call(memDC, oldF)
				subBlockH = int(calcRC.Bottom - calcRC.Top)
			}
		}
		minSubH := scaleDIP(22, dpi)
		maxSubH := scaleDIP(132, dpi)
		if subBlockH < minSubH {
			subBlockH = minSubH
		}
		if subBlockH > maxSubH {
			subBlockH = maxSubH
		}
	}
	if hSubFont != 0 {
		defer procDeleteObject.Call(hSubFont)
	}

	var hHintFont uintptr
	var hintPtr *uint16
	hintBlockH := 0
	if hintText != "" {
		hintH := -scaleDIP(11, dpi)
		hHintFont, _, _ = procCreateFontW.Call(
			uintptr(int32(hintH)), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, cleartypeQuality, 0, uintptr(unsafe.Pointer(fontFace)),
		)
		if ptr, err := syscall.UTF16PtrFromString(hintText); err == nil {
			hintPtr = ptr
			if hHintFont != 0 {
				oldF, _, _ := procSelectObject.Call(memDC, hHintFont)
				calcRC := rect{Left: int32(boxLeft), Top: 0, Right: int32(boxRight), Bottom: 0}
				procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(hintPtr)), ^uintptr(0), uintptr(unsafe.Pointer(&calcRC)), multiLineFlags|dtCalcRect)
				procSelectObject.Call(memDC, oldF)
				hintBlockH = int(calcRC.Bottom - calcRC.Top)
			}
		}
		if hintBlockH < scaleDIP(18, dpi) {
			hintBlockH = scaleDIP(18, dpi)
		}
	}
	if hHintFont != 0 {
		defer procDeleteObject.Call(hHintFont)
	}

	titleBlockH := 0
	if titleText != "" {
		if info.HasActive {
			titleBlockH = scaleDIP(28, dpi)
		} else {
			titleBlockH = scaleDIP(36, dpi)
		}
	}
	gapTitleSub := 0
	if titleBlockH > 0 && subBlockH > 0 {
		gapTitleSub = scaleDIP(10, dpi)
	}
	gapSubHint := 0
	if subBlockH > 0 && hintBlockH > 0 {
		gapSubHint = scaleDIP(12, dpi)
	}
	totalH := titleBlockH + gapTitleSub + subBlockH + gapSubHint + hintBlockH
	curY := cy - totalH/2
	if curY < scaleDIP(16, dpi) {
		curY = scaleDIP(16, dpi)
	}

	if titleText != "" {
		hTitleFont, _, _ := procCreateFontW.Call(
			uintptr(int32(titleH)), 0, 0, 0, titleWeight, 0, 0, 0, 1, 0, 0, cleartypeQuality, 0, uintptr(unsafe.Pointer(fontFace)),
		)
		if hTitleFont != 0 {
			oldF, _, _ := procSelectObject.Call(memDC, hTitleFont)
			procSetTextColor.Call(memDC, titleColor)
			tRC := rect{Left: int32(boxLeft), Top: int32(curY), Right: int32(boxRight), Bottom: int32(curY + titleBlockH)}
			if tPtr, err := syscall.UTF16PtrFromString(titleText); err == nil {
				procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(tPtr)), ^uintptr(0), uintptr(unsafe.Pointer(&tRC)), dtCenter|dtVCenter|dtSingleLine|dtNoPrefix|dtEndEllipsis)
			}
			procSelectObject.Call(memDC, oldF)
			procDeleteObject.Call(hTitleFont)
		}
		curY += titleBlockH + gapTitleSub
	}

	if subPtr != nil && hSubFont != 0 {
		oldF, _, _ := procSelectObject.Call(memDC, hSubFont)
		procSetTextColor.Call(memDC, subColor)
		sRC := rect{Left: int32(boxLeft), Top: int32(curY), Right: int32(boxRight), Bottom: int32(curY + subBlockH)}
		procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(subPtr)), ^uintptr(0), uintptr(unsafe.Pointer(&sRC)), multiLineFlags)
		procSelectObject.Call(memDC, oldF)
		curY += subBlockH + gapSubHint
	}

	if hintPtr != nil && hHintFont != 0 {
		oldF, _, _ := procSelectObject.Call(memDC, hHintFont)
		procSetTextColor.Call(memDC, mutedColor)
		hRC := rect{Left: int32(boxLeft), Top: int32(curY), Right: int32(boxRight), Bottom: int32(curY + hintBlockH)}
		procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(hintPtr)), ^uintptr(0), uintptr(unsafe.Pointer(&hRC)), multiLineFlags)
		procSelectObject.Call(memDC, oldF)
	}

	if hasRuler {
		paintBottomRulerGDI(memDC, rulerRC, dpi, w.nativeTheme)
	}

	procBitBlt.Call(hdc, uintptr(rx), 0, uintptr(rw), uintptr(ch), memDC, 0, 0, srcCopy)
}

func (w *Window) syncCustomWindowPresetAfterManualResize() {
	if w.mainHWND == 0 || w.mgr == nil {
		return
	}
	zoomed, _, _ := procIsZoomed.Call(w.mainHWND)
	iconic, _, _ := procIsIconic.Call(w.mainHWND)
	if iconic != 0 {
		return
	}
	if zoomed != 0 {
		go w.mgr.MarkWindowPresetIfChanged("maximized")
		return
	}
	dpi := getDPI(w.mainHWND)
	prefs := w.mgr.EffectivePreferencesForActive()
	extraH := 0
	if prefs.RulerEnabled {
		extraH = rulerDIPHeight
	}
	w.layoutMu.RLock()
	sw, sh := w.stageW, w.stageH
	w.layoutMu.RUnlock()
	dipW := unscaleDIP(sw, dpi)
	dipH := unscaleDIP(sh, dpi) - extraH
	matched := "custom"
	switch {
	case absInt(dipW-1000) <= 6 && absInt(dipH-600) <= 6:
		matched = "compact"
	case absInt(dipW-1250) <= 6 && absInt(dipH-750) <= 6:
		matched = "medium"
	case absInt(dipW-1500) <= 6 && absInt(dipH-900) <= 6:
		matched = "large"
	}
	go w.mgr.MarkWindowPresetIfChanged(matched)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func (w *Window) persistWindowBoundsOnClose() {
	if w.mainHWND == 0 || w.mgr == nil {
		return
	}
	zoomed, _, _ := procIsZoomed.Call(w.mainHWND)
	iconic, _, _ := procIsIconic.Call(w.mainHWND)
	if iconic != 0 {
		return
	}
	var rc rect
	procGetClientRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&rc)))
	dpi := getDPI(w.mainHWND)
	dipW := unscaleDIP(int(rc.Right-rc.Left), dpi)
	dipH := unscaleDIP(int(rc.Bottom-rc.Top), dpi)
	_, _ = w.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
		p.WindowMaximized = zoomed != 0
		if zoomed == 0 && dipW >= minOuterClientWDIP && dipH >= minOuterClientHDIP {
			p.WindowWidth = dipW
			p.WindowHeight = dipH
		}
		p.SidebarWidth = w.lastExpandedDIP
		p.SidebarCollapsed = w.collapsed
	})
}

func nativeAppBgHex(nt theme.NativeTheme) string {
	stage := strings.TrimSpace(nt.StageBgColor)
	if nt.DarkTitlebar {
		if stage != "" {
			return stage
		}
		return "#0D1017"
	}
	if stage == "" || strings.EqualFold(stage, "#fafafa") {
		return "#F3F3F3"
	}
	return stage
}

func (w *Window) applyWebView2ThemeBgOnUI(cr *edge.Chromium) {
	if w == nil || cr == nil {
		return
	}
	w.applyWebView2BgHexOnUI(cr, nativeAppBgHex(w.nativeTheme))
}

func (w *Window) applyWebView2BgHexOnUI(cr *edge.Chromium, hexColor string) {
	if cr == nil {
		return
	}
	ctrl := cr.GetController()
	if ctrl == nil {
		return
	}
	r, g, b := parseHexRGB(hexColor)
	wv2SetDefaultBackgroundColor(ctrl, r, g, b)
}

func (w *Window) eraseThemeContainerOnUI(hwnd, hdc uintptr, hasWebView bool) uintptr {
	if hasWebView {
		return 1
	}
	if w != nil && w.brushApp != 0 && hdc != 0 {
		var rc rect
		procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), w.brushApp)
		return 1
	}
	return 0
}

func (w *Window) paintThemeContainerOnUI(hwnd uintptr) {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
	if hdc != 0 && w != nil && w.brushApp != 0 {
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&ps.RcPaint)), w.brushApp)
	}
	procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
}

func sideContainerWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	var w *Window
	if raw, ok := gSideContainers.Load(hwnd); ok {
		w = raw.(*Window)
	}
	switch m {
	case wmEraseBkgnd:
		if w != nil {
			if handled := w.eraseThemeContainerOnUI(hwnd, wParam, w.chromium != nil); handled != 0 {
				return handled
			}
		}
		return 1
	case wmPaint:
		if w != nil {
			w.paintThemeContainerOnUI(hwnd)
			return 0
		}
	case wmDestroy:
		gSideContainers.Delete(hwnd)
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}

// sashWndProc implements the buttery 60fps VS Code style vertical splitter between WebView2 and D3D11 stage.
// Outer window boundaries NEVER move while dragging this sash.
func sashWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	var w *Window
	if raw, ok := gSashes.Load(hwnd); ok {
		w = raw.(*Window)
	}

	switch m {
	case wmPaint:
		if w != nil {
			var ps paintStruct
			hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			var rc rect
			procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
			br := w.brushIdle
			if w.sashHovered || w.sashDragging {
				br = w.brushHot
			}
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), br)
			procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			return 0
		}

	case wmMouseMove:
		if w != nil {
			if !w.sashHovered {
				w.sashHovered = true
				tme := trackMouseEvent{
					CbSize:    uint32(unsafe.Sizeof(trackMouseEvent{})),
					DwFlags:   tmeLeave,
					HwndTrack: hwnd,
				}
				procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
				procInvalidateRect.Call(hwnd, 0, 0)
			}
			if w.sashDragging {
				pt := point{X: int32(int16(lParam & 0xFFFF)), Y: int32(int16((lParam >> 16) & 0xFFFF))}
				procClientToScreen.Call(hwnd, uintptr(unsafe.Pointer(&pt)))
				dpi := getDPI(w.mainHWND)
				deltaDIP := unscaleDIP(int(pt.X-w.dragStartX), dpi)
				rawDIP := w.dragStartDIP + deltaDIP

				prevCollapsed := w.collapsed
				if rawDIP < snapCollapseDIP {
					w.collapsed = true
				} else {
					w.collapsed = false
					clamped := rawDIP
					if clamped < minSidebarDIP {
						clamped = minSidebarDIP
					} else if clamped > maxSidebarDIP {
						clamped = maxSidebarDIP
					}
					w.sidebarDIP = clamped
					w.lastExpandedDIP = clamped
				}
				w.layoutChildrenOnUI()
				if prevCollapsed != w.collapsed || time.Since(w.lastSashSync) >= 16*time.Millisecond {
					w.lastSashSync = time.Now()
					w.syncAnchorOnUI()
				}
				if prevCollapsed != w.collapsed {
					// Immediately inform Vue to flip between 2x2 four-char rail and full explorer
					w.persistSidebarLayoutAsync(w.lastExpandedDIP, w.collapsed)
				}
			}
		}
		return 0

	case wmMouseLeave:
		if w != nil && !w.sashDragging {
			w.sashHovered = false
			procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0

	case wmLButtonDown:
		if w != nil {
			pt := point{X: int32(int16(lParam & 0xFFFF)), Y: int32(int16((lParam >> 16) & 0xFFFF))}
			procClientToScreen.Call(hwnd, uintptr(unsafe.Pointer(&pt)))
			w.sashDragging = true
			w.dragStartX = pt.X
			if w.collapsed {
				w.dragStartDIP = collapsedRailDIP
			} else {
				w.dragStartDIP = w.sidebarDIP
			}
			procSetCapture.Call(hwnd)
			procInvalidateRect.Call(hwnd, 0, 0)
		}
		return 0

	case wmLButtonUp:
		if w != nil && w.sashDragging {
			w.sashDragging = false
			procReleaseCapture.Call()
			procInvalidateRect.Call(hwnd, 0, 0)
			w.syncAnchorOnUI()
			w.persistSidebarLayoutAsync(w.lastExpandedDIP, w.collapsed)
		}
		return 0

	case wmLButtonDblClk:
		if w != nil {
			w.toggleSidebarCollapsedOnUI()
		}
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}

func allowForegroundForPID(pid uint32) {
	if pid == 0 {
		return
	}
	procAllowSetForegroundWindow.Call(uintptr(pid))
}

func getDPI(hwnd uintptr) uint32 {
	if hwnd != 0 && procGetDpiForWindow.Find() == nil {
		if d, _, _ := procGetDpiForWindow.Call(hwnd); d >= 48 {
			return uint32(d)
		}
	}
	if procGetDpiForSystem.Find() == nil {
		if d, _, _ := procGetDpiForSystem.Call(); d >= 48 {
			return uint32(d)
		}
	}
	return 96
}

func scaleDIP(dip int, dpi uint32) int {
	return (dip*int(dpi) + 48) / 96
}

func unscaleDIP(px int, dpi uint32) int {
	if dpi == 0 {
		dpi = 96
	}
	return (px*96 + int(dpi)/2) / int(dpi)
}

func adjustRectForDPI(rc *rect, style, exStyle uintptr, dpi uint32) {
	if dpi >= 48 && procAdjustWindowRectExForDpi.Find() == nil {
		procAdjustWindowRectExForDpi.Call(uintptr(unsafe.Pointer(rc)), style, 0, exStyle, uintptr(dpi))
		return
	}
	procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(rc)), style, 0, exStyle)
}

func maxClientArea(hwnd, style, exStyle uintptr, dpi uint32) (int, int) {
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
	var nc rect
	adjustRectForDPI(&nc, style, exStyle, dpi)
	return int(mi.RcWork.Right-mi.RcWork.Left) - int(nc.Right-nc.Left),
		int(mi.RcWork.Bottom-mi.RcWork.Top) - int(nc.Bottom-nc.Top)
}

func parseHexColorBGR(hex string, fallback uintptr) uintptr {
	s := strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(s) != 6 {
		return fallback
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return fallback
	}
	r := (v >> 16) & 0xFF
	g := (v >> 8) & 0xFF
	b := v & 0xFF
	return uintptr((b << 16) | (g << 8) | r)
}

func applyWindowDarkTitlebar(hwnd uintptr, dark bool) {
	if hwnd == 0 || procDwmSetWindowAttrib.Find() != nil {
		return
	}
	var val int32
	if dark {
		val = 1
	}
	const dwmwaUseImmersiveDarkMode = 20
	const dwmwaUseImmersiveDarkModePre20H1 = 19
	hr, _, _ := procDwmSetWindowAttrib.Call(hwnd, dwmwaUseImmersiveDarkMode, uintptr(unsafe.Pointer(&val)), unsafe.Sizeof(val))
	if hr != 0 {
		_, _, _ = procDwmSetWindowAttrib.Call(hwnd, dwmwaUseImmersiveDarkModePre20H1, uintptr(unsafe.Pointer(&val)), unsafe.Sizeof(val))
	}
}
