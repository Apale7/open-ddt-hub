//go:build windows

package firstrun

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	appruntime "ddt-hub/internal/runtime"
	"golang.org/x/sys/windows"
)

const (
	firstRunMutexName = "Local\\DDTHubFirstRunSetupMutex"
	wizardClassName   = "DDTHubFirstRunSetupWindow"

	wizardClientWDIP = 560
	wizardClientHDIP = 448

	ctrlIDRadioInstall     = 101
	ctrlIDEditInstall      = 102
	ctrlIDBtnBrowseInstall = 103
	ctrlIDLblInstallStatus = 104
	ctrlIDChkDesktop       = 105
	ctrlIDChkStartMenu     = 106

	ctrlIDRadioData     = 201
	ctrlIDEditData      = 202
	ctrlIDBtnBrowseData = 203
	ctrlIDLblDataStatus = 204

	ctrlIDLblFooter = 301
	ctrlIDBtnStart  = 1 // IDOK (Enter key via IsDialogMessageW)
	ctrlIDBtnCancel = 2 // IDCANCEL (Esc key via IsDialogMessageW)

	wmSetupDone = 0x8000 + 41 // WM_APP + 41

	wsOverlapped    = 0x00000000
	wsCaption       = 0x00C00000
	wsSysMenu       = 0x00080000
	wsMinimizeBox   = 0x00020000
	wsClipChildren  = 0x02000000
	wsClipSiblings  = 0x04000000
	wsChild         = 0x40000000
	wsVisible       = 0x10000000
	wsTabStop       = 0x00010000
	wsGroup         = 0x00020000
	wsBorder        = 0x00800000
	wsExClientEdge  = 0x00000200
	wsExControlPrnt = 0x00010000

	bsPushButton    = 0x00000000
	bsDefPushButton = 0x00000001
	bsAutoCheckBox  = 0x00000003
	bsRadioButton   = 0x00000004
	esAutoHScroll   = 0x00000080
	ssLeft          = 0x00000000
	ssNoPrefix      = 0x00000080

	bmGetCheck = 0x00F0
	bmSetCheck = 0x00F1
	bstChecked = 1

	enChange  = 0x0300
	bnClicked = 0

	wmDestroy     = 0x0002
	wmPaint       = 0x000F
	wmClose       = 0x0010
	wmEraseBkgnd  = 0x0014
	wmSetFont     = 0x0030
	wmSetIcon     = 0x0080
	wmCommand     = 0x0111
	wmCtlColorBtn = 0x0135
	wmCtlColorStat = 0x0138
	wmDpiChanged  = 0x02E0

	swpNoZOrder   = 0x0004
	swpNoActivate = 0x0010

	swShow    = 5
	swRestore = 9
	imageIcon = 1
	lrDefClr  = 0x0000
	lrShared  = 0x8000

	idcArrow = 32512
	diNormal = 0x0003

	dtLeft        = 0x00000000
	dtSingleLine  = 0x00000020
	dtNoPrefix    = 0x00000800
	dtEndEllipsis = 0x00008000

	cleartypeQual = 5
	transparentBG = 1
	opaqueBG      = 2

	mbOK          = 0x00000000
	mbYesNoCancel = 0x00000003
	mbIconError   = 0x00000010
	mbIconWarning = 0x00000030
	idYes         = 6
	idNo          = 7

	dpiContextPerMonitorV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4
)

// GDI COLORREF is 0x00BBGGRR.
const (
	colBodyBg     = 0x00F8F6F5 // #F5F6F8
	colCardBg     = 0x00FFFFFF
	colDivider    = 0x00EBE7E5 // #E5E7EB
	colCardBorder = 0x00DBD5D1 // #D1D5DB
	colAccent     = 0x00EB6325 // #2563EB
	colTextMain   = 0x00271811 // #111827
	colTextSub    = 0x0063554B // #4B5563
	colTextMuted  = 0x0080726B // #6B7280
	colTextGreen  = 0x00699605 // #059669
	colTextWarn   = 0x000953B4 // #B45309
	colTextError  = 0x002626DC // #DC2626
)

var (
	modUser32Wiz   = syscall.NewLazyDLL("user32.dll")
	modGdi32Wiz    = syscall.NewLazyDLL("gdi32.dll")
	modComctl32Wiz = syscall.NewLazyDLL("comctl32.dll")
	modDwmapiWiz   = syscall.NewLazyDLL("dwmapi.dll")

	procGetModuleHandleWiz     = modKernel32FR.NewProc("GetModuleHandleW")
	procInitCommonControlsEx   = modComctl32Wiz.NewProc("InitCommonControlsEx")
	procSetProcessDpiCtxWiz    = modUser32Wiz.NewProc("SetProcessDpiAwarenessContext")
	procGetDpiForSystemWiz     = modUser32Wiz.NewProc("GetDpiForSystem")
	procRegisterClassExWiz     = modUser32Wiz.NewProc("RegisterClassExW")
	procCreateWindowExWiz      = modUser32Wiz.NewProc("CreateWindowExW")
	procDestroyWindowWiz       = modUser32Wiz.NewProc("DestroyWindow")
	procShowWindowWiz          = modUser32Wiz.NewProc("ShowWindow")
	procUpdateWindowWiz        = modUser32Wiz.NewProc("UpdateWindow")
	procDefWindowProcWiz       = modUser32Wiz.NewProc("DefWindowProcW")
	procGetMessageWiz          = modUser32Wiz.NewProc("GetMessageW")
	procTranslateMessageWiz    = modUser32Wiz.NewProc("TranslateMessage")
	procDispatchMessageWiz     = modUser32Wiz.NewProc("DispatchMessageW")
	procIsDialogMessageWiz     = modUser32Wiz.NewProc("IsDialogMessageW")
	procPostQuitMessageWiz     = modUser32Wiz.NewProc("PostQuitMessage")
	procPostMessageWiz         = modUser32Wiz.NewProc("PostMessageW")
	procSendMessageWiz         = modUser32Wiz.NewProc("SendMessageW")
	procGetWindowTextLengthWiz = modUser32Wiz.NewProc("GetWindowTextLengthW")
	procGetWindowTextWiz       = modUser32Wiz.NewProc("GetWindowTextW")
	procSetWindowTextWiz       = modUser32Wiz.NewProc("SetWindowTextW")
	procEnableWindowWiz        = modUser32Wiz.NewProc("EnableWindow")
	procInvalidateRectWiz      = modUser32Wiz.NewProc("InvalidateRect")
	procSetWindowPosWiz        = modUser32Wiz.NewProc("SetWindowPos")
	procMoveWindowWiz          = modUser32Wiz.NewProc("MoveWindow")
	procBeginPaintWiz          = modUser32Wiz.NewProc("BeginPaint")
	procEndPaintWiz            = modUser32Wiz.NewProc("EndPaint")
	procFillRectWiz            = modUser32Wiz.NewProc("FillRect")
	procDrawTextWiz            = modUser32Wiz.NewProc("DrawTextW")
	procDrawIconExWiz          = modUser32Wiz.NewProc("DrawIconEx")
	procLoadCursorWiz          = modUser32Wiz.NewProc("LoadCursorW")
	procLoadImageWiz           = modUser32Wiz.NewProc("LoadImageW")
	procAdjustWindowRectExDpi  = modUser32Wiz.NewProc("AdjustWindowRectExForDpi")
	procAdjustWindowRectExWiz  = modUser32Wiz.NewProc("AdjustWindowRectEx")
	procSystemParametersInfoW  = modUser32Wiz.NewProc("SystemParametersInfoW")
	procFindWindowWiz          = modUser32Wiz.NewProc("FindWindowW")
	procIsIconicWiz            = modUser32Wiz.NewProc("IsIconic")
	procSetForegroundWinWiz    = modUser32Wiz.NewProc("SetForegroundWindow")
	procMessageBoxWiz          = modUser32Wiz.NewProc("MessageBoxW")
	procSetFocusWiz            = modUser32Wiz.NewProc("SetFocus")

	procCreateSolidBrushWiz = modGdi32Wiz.NewProc("CreateSolidBrush")
	procCreatePenWiz        = modGdi32Wiz.NewProc("CreatePen")
	procSelectObjectWiz     = modGdi32Wiz.NewProc("SelectObject")
	procDeleteObjectWiz     = modGdi32Wiz.NewProc("DeleteObject")
	procCreateFontWiz       = modGdi32Wiz.NewProc("CreateFontW")
	procSetBkModeWiz        = modGdi32Wiz.NewProc("SetBkMode")
	procSetBkColorWiz       = modGdi32Wiz.NewProc("SetBkColor")
	procSetTextColorWiz     = modGdi32Wiz.NewProc("SetTextColor")
	procRoundRectWiz        = modGdi32Wiz.NewProc("RoundRect")

	procDwmSetWindowAttrWiz = modDwmapiWiz.NewProc("DwmSetWindowAttribute")
)

type initCommonControlsExStruct struct {
	DwSize uint32
	DwICC  uint32
}

type wndClassExWiz struct {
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

type rectWiz struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type paintStructWiz struct {
	Hdc         uintptr
	FErase      int32
	RcPaint     rectWiz
	FRestore    int32
	FIncUpdate  int32
	RgbReserved [32]byte
}

type msgWiz struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      struct{ X, Y int32 }
}

type wizardState struct {
	cfg        Config
	selfExe    string
	known      KnownUserDirs
	suggestion InstallSuggestion

	hwnd    uintptr
	style   uintptr
	exStyle uintptr
	dpi     uint32

	hIconBig   uintptr
	hIconSmall uintptr
	hIconHdr   uintptr

	fontTitle   uintptr
	fontSub     uintptr
	fontSection uintptr
	fontBody    uintptr
	fontHint    uintptr

	brushWhite uintptr
	brushBody  uintptr

	radioInstall     uintptr
	editInstall      uintptr
	btnBrowseInstall uintptr
	lblInstallStatus uintptr
	chkDesktop       uintptr
	chkStartMenu     uintptr

	radioData     uintptr
	editData      uintptr
	btnBrowseData uintptr
	lblDataStatus uintptr

	lblFooter uintptr
	btnCancel uintptr
	btnStart  uintptr

	mode          Mode
	installStatus TargetInspection
	dataStatus    TargetInspection
	installCol    uint32
	dataCol       uint32
	updatingText  bool
	busy          bool

	mu           sync.Mutex
	lastReq      InstallRequest
	doneResult   InstallResult
	doneErr      error
	finalOutcome RunOutcome
}

var (
	wizardClassOnce sync.Once
	wizardWndProcCB uintptr
	activeWizardMu  sync.Mutex
	activeWizard    *wizardState
)

// MaybeRun checks whether this launch is a brand-new installation and, if so,
// displays the native Win32 first-run placement wizard before touching %AppData%.
func MaybeRun(cfg Config) RunResult {
	cfg = cfg.normalized()
	selfExe, err := os.Executable()
	if err != nil {
		return RunResult{Outcome: OutcomeSkipped}
	}
	selfExe = appruntime.CleanAbsPath(selfExe)
	stdDir := appruntime.DefaultStandardDataDir()

	if !ShouldRunSetup(SetupCheckInput{
		SkipFlag:     cfg.SkipSetup,
		EnvDataDir:   os.Getenv("DDTHUB_DATA_DIR"),
		EnvSkipSetup: os.Getenv("DDTHUB_SKIP_SETUP"),
		ExeDir:       filepath.Dir(selfExe),
		StandardDir:  stdDir,
	}) {
		return RunResult{Outcome: OutcomeSkipped}
	}

	// Guard against duplicate first-run wizard dialogs when the user double-clicks twice.
	releaseWizMutex, acquired, lockErr := appruntime.AcquireMigrationMutex(firstRunMutexName, 0)
	if lockErr == nil && !acquired {
		bringExistingWizardToFront()
		return RunResult{Outcome: OutcomeAlreadyOpen}
	}
	if releaseWizMutex != nil {
		defer releaseWizMutex()
	}

	return runWizardDialog(cfg, selfExe)
}

func bringExistingWizardToFront() {
	cls, err := windows.UTF16PtrFromString(wizardClassName)
	if err != nil {
		return
	}
	hwnd, _, _ := procFindWindowWiz.Call(uintptr(unsafe.Pointer(cls)), 0)
	if hwnd == 0 {
		return
	}
	if iconic, _, _ := procIsIconicWiz.Call(hwnd); iconic != 0 {
		procShowWindowWiz.Call(hwnd, swRestore)
	}
	procSetForegroundWinWiz.Call(hwnd)
}

func runWizardDialog(cfg Config, selfExe string) RunResult {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if procSetProcessDpiCtxWiz.Find() == nil {
		procSetProcessDpiCtxWiz.Call(dpiContextPerMonitorV2)
	}
	icc := initCommonControlsExStruct{
		DwSize: uint32(unsafe.Sizeof(initCommonControlsExStruct{})),
		DwICC:  0x000040FF, // ICC_STANDARD_CLASSES | ICC_WIN95_CLASSES
	}
	procInitCommonControlsEx.Call(uintptr(unsafe.Pointer(&icc)))

	dpi := querySystemDPI()
	known := DetectKnownUserDirs()
	drives := EnumerateFixedDrives()
	sugg := ChooseInstallDir(drives, known.LocalAppData, cfg.InstallDirName)

	style := uintptr(wsOverlapped | wsCaption | wsSysMenu | wsMinimizeBox | wsClipChildren | wsClipSiblings)
	exStyle := uintptr(wsExControlPrnt)

	st := &wizardState{
		cfg:          cfg,
		selfExe:      selfExe,
		known:        known,
		suggestion:   sugg,
		style:        style,
		exStyle:      exStyle,
		dpi:          dpi,
		mode:         ModeInstallHere,
		finalOutcome: OutcomeCancelled,
	}
	st.initGDI()
	defer st.cleanupGDI()

	hInst, _, _ := procGetModuleHandleWiz.Call(0)
	registerWizardClass(hInst, st.hIconBig, st.hIconSmall)

	activeWizardMu.Lock()
	activeWizard = st
	activeWizardMu.Unlock()
	defer func() {
		activeWizardMu.Lock()
		if activeWizard == st {
			activeWizard = nil
		}
		activeWizardMu.Unlock()
	}()

	winW, winH := st.windowOuterSize(dpi)
	winX, winY := centerInWorkArea(winW, winH)

	clsPtr, _ := windows.UTF16PtrFromString(wizardClassName)
	titlePtr, _ := windows.UTF16PtrFromString("首次运行设置 - " + cfg.AppName)

	hwnd, _, _ := procCreateWindowExWiz.Call(
		exStyle,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		style,
		uintptr(winX), uintptr(winY),
		uintptr(winW), uintptr(winH),
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		// Graceful fallback if Win32 window creation ever fails: skip wizard rather than crashing.
		return RunResult{Outcome: OutcomeSkipped}
	}
	st.hwnd = hwnd

	// Ensure Win11 light titlebar frame.
	if procDwmSetWindowAttrWiz.Find() == nil {
		var light int32 = 0
		procDwmSetWindowAttrWiz.Call(hwnd, 20, uintptr(unsafe.Pointer(&light)), unsafe.Sizeof(light))
	}
	st.applyWindowIcons()

	st.createControls(hInst)
	st.layoutControls()
	st.refreshInstallValidation()
	st.refreshDataValidation()
	st.syncModeControls()

	procShowWindowWiz.Call(hwnd, swShow)
	procUpdateWindowWiz.Call(hwnd)
	procSetForegroundWinWiz.Call(hwnd)
	procSetFocusWiz.Call(st.btnStart)

	var m msgWiz
	for {
		ret, _, _ := procGetMessageWiz.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		// Let Escape cancel and Enter confirm cleanly via IsDialogMessageW.
		if isDlg, _, _ := procIsDialogMessageWiz.Call(hwnd, uintptr(unsafe.Pointer(&m))); isDlg != 0 {
			continue
		}
		procTranslateMessageWiz.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageWiz.Call(uintptr(unsafe.Pointer(&m)))
	}

	st.mu.Lock()
	outcome := st.finalOutcome
	res := st.doneResult
	st.mu.Unlock()

	return RunResult{
		Outcome:            outcome,
		ActiveDataDir:      res.ActiveDataDir,
		Portable:           res.Portable,
		DeferPointerCommit: res.DeferPointerCommit,
	}
}

func registerWizardClass(hInst, hIconBig, hIconSm uintptr) {
	wizardClassOnce.Do(func() {
		wizardWndProcCB = syscall.NewCallback(wizardWndProc)
		clsPtr, _ := windows.UTF16PtrFromString(wizardClassName)
		curArrow, _, _ := procLoadCursorWiz.Call(0, idcArrow)
		bgBrush, _, _ := procCreateSolidBrushWiz.Call(colBodyBg)
		wc := wndClassExWiz{
			CbSize:        uint32(unsafe.Sizeof(wndClassExWiz{})),
			Style:         0x0003, // CS_HREDRAW | CS_VREDRAW
			LpfnWndProc:   wizardWndProcCB,
			HInstance:     hInst,
			HIcon:         hIconBig,
			HCursor:       curArrow,
			HbrBackground: bgBrush,
			LpszClassName: clsPtr,
			HIconSm:       hIconSm,
		}
		procRegisterClassExWiz.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func querySystemDPI() uint32 {
	if procGetDpiForSystemWiz.Find() == nil {
		if d, _, _ := procGetDpiForSystemWiz.Call(); d >= 48 {
			return uint32(d)
		}
	}
	return 96
}

func centerInWorkArea(w, h int32) (int32, int32) {
	var wa rectWiz
	const spiGetWorkArea = 0x0030
	if ok, _, _ := procSystemParametersInfoW.Call(spiGetWorkArea, 0, uintptr(unsafe.Pointer(&wa)), 0); ok != 0 {
		x := wa.Left + (wa.Right-wa.Left-w)/2
		y := wa.Top + (wa.Bottom-wa.Top-h)/2
		if x < wa.Left {
			x = wa.Left
		}
		if y < wa.Top {
			y = wa.Top
		}
		return x, y
	}
	return 120, 120
}

func (st *wizardState) s(dip int) int32 {
	return int32(math.Round(float64(dip) * float64(st.dpi) / 96.0))
}

func (st *wizardState) windowOuterSize(dpi uint32) (int32, int32) {
	scale := func(dip int) int32 {
		return int32(math.Round(float64(dip) * float64(dpi) / 96.0))
	}
	rc := rectWiz{Right: scale(wizardClientWDIP), Bottom: scale(wizardClientHDIP)}
	if procAdjustWindowRectExDpi.Find() == nil {
		procAdjustWindowRectExDpi.Call(uintptr(unsafe.Pointer(&rc)), st.style, 0, st.exStyle, uintptr(dpi))
	} else {
		procAdjustWindowRectExWiz.Call(uintptr(unsafe.Pointer(&rc)), st.style, 0, st.exStyle)
	}
	return rc.Right - rc.Left, rc.Bottom - rc.Top
}

func (st *wizardState) createFont(pt float64, weight int32) uintptr {
	height := -int32(math.Round(pt * float64(st.dpi) / 72.0))
	face, _ := windows.UTF16PtrFromString("Microsoft YaHei UI")
	h, _, _ := procCreateFontWiz.Call(
		uintptr(height), 0, 0, 0,
		uintptr(weight), 0, 0, 0,
		1, // DEFAULT_CHARSET
		0, 0,
		cleartypeQual,
		0,
		uintptr(unsafe.Pointer(face)),
	)
	return h
}

func (st *wizardState) loadIconsForDPI() {
	hInst, _, _ := procGetModuleHandleWiz.Call(0)
	if hInst == 0 {
		return
	}
	bigPx := st.s(32)
	smPx := st.s(16)
	hdrPx := st.s(40)
	st.hIconBig, _, _ = procLoadImageWiz.Call(hInst, 1, imageIcon, uintptr(bigPx), uintptr(bigPx), lrDefClr|lrShared)
	st.hIconSmall, _, _ = procLoadImageWiz.Call(hInst, 1, imageIcon, uintptr(smPx), uintptr(smPx), lrDefClr|lrShared)
	st.hIconHdr, _, _ = procLoadImageWiz.Call(hInst, 1, imageIcon, uintptr(hdrPx), uintptr(hdrPx), lrDefClr|lrShared)
}

func (st *wizardState) applyWindowIcons() {
	if st.hwnd == 0 {
		return
	}
	if st.hIconBig != 0 {
		procSendMessageWiz.Call(st.hwnd, wmSetIcon, 1, st.hIconBig)
	}
	if st.hIconSmall != 0 {
		procSendMessageWiz.Call(st.hwnd, wmSetIcon, 0, st.hIconSmall)
	}
}

func (st *wizardState) rebuildFonts() (old []uintptr) {
	old = []uintptr{st.fontTitle, st.fontSub, st.fontSection, st.fontBody, st.fontHint}
	st.fontTitle = st.createFont(13.5, 600)
	st.fontSub = st.createFont(9.0, 400)
	st.fontSection = st.createFont(9.5, 600)
	st.fontBody = st.createFont(9.0, 400)
	st.fontHint = st.createFont(8.5, 400)
	return old
}

func (st *wizardState) initGDI() {
	st.loadIconsForDPI()
	st.rebuildFonts()
	st.brushWhite, _, _ = procCreateSolidBrushWiz.Call(colCardBg)
	st.brushBody, _, _ = procCreateSolidBrushWiz.Call(colBodyBg)
}

func (st *wizardState) cleanupGDI() {
	for _, h := range []uintptr{st.fontTitle, st.fontSub, st.fontSection, st.fontBody, st.fontHint, st.brushWhite, st.brushBody} {
		if h != 0 {
			procDeleteObjectWiz.Call(h)
		}
	}
}

func (st *wizardState) createCtrl(hInst uintptr, cls, text string, style, exStyle uintptr, id int) uintptr {
	cPtr, _ := windows.UTF16PtrFromString(cls)
	tPtr, _ := windows.UTF16PtrFromString(text)
	ctrl, _, _ := procCreateWindowExWiz.Call(
		exStyle,
		uintptr(unsafe.Pointer(cPtr)),
		uintptr(unsafe.Pointer(tPtr)),
		style,
		0, 0, 10, 10,
		st.hwnd, uintptr(id), hInst, 0,
	)
	return ctrl
}

func (st *wizardState) createControls(hInst uintptr) {
	installTitle := "推荐：安放到指定文件夹（程序与数据放一起，默认不占 C 盘）"
	if st.suggestion.OnlySysDrive {
		installTitle = "推荐：安放到指定文件夹（程序与数据放一起，免管理员权限）"
	}

	st.radioInstall = st.createCtrl(hInst, "BUTTON", installTitle, wsChild|wsVisible|wsTabStop|wsGroup|bsRadioButton, 0, ctrlIDRadioInstall)
	st.editInstall = st.createCtrl(hInst, "EDIT", st.suggestion.TargetDir, wsChild|wsVisible|wsTabStop|wsBorder|esAutoHScroll, wsExClientEdge, ctrlIDEditInstall)
	st.btnBrowseInstall = st.createCtrl(hInst, "BUTTON", "浏览…", wsChild|wsVisible|wsTabStop|bsPushButton, 0, ctrlIDBtnBrowseInstall)
	st.lblInstallStatus = st.createCtrl(hInst, "STATIC", "", wsChild|wsVisible|ssLeft|ssNoPrefix, 0, ctrlIDLblInstallStatus)
	st.chkDesktop = st.createCtrl(hInst, "BUTTON", "创建桌面快捷方式", wsChild|wsVisible|wsTabStop|bsAutoCheckBox, 0, ctrlIDChkDesktop)
	st.chkStartMenu = st.createCtrl(hInst, "BUTTON", "添加到开始菜单", wsChild|wsVisible|wsTabStop|bsAutoCheckBox, 0, ctrlIDChkStartMenu)
	procSendMessageWiz.Call(st.chkDesktop, bmSetCheck, bstChecked, 0)
	procSendMessageWiz.Call(st.chkStartMenu, bmSetCheck, bstChecked, 0)

	defaultDataDir := filepath.Join(filepath.Dir(st.selfExe), PortableSubdirName)
	st.radioData = st.createCtrl(hInst, "BUTTON", "仅选择数据目录（保持当前程序位置不动）", wsChild|wsVisible|wsTabStop|bsRadioButton, 0, ctrlIDRadioData)
	st.editData = st.createCtrl(hInst, "EDIT", defaultDataDir, wsChild|wsVisible|wsTabStop|wsBorder|esAutoHScroll, wsExClientEdge, ctrlIDEditData)
	st.btnBrowseData = st.createCtrl(hInst, "BUTTON", "浏览…", wsChild|wsVisible|wsTabStop|bsPushButton, 0, ctrlIDBtnBrowseData)
	st.lblDataStatus = st.createCtrl(hInst, "STATIC", "", wsChild|wsVisible|ssLeft|ssNoPrefix, 0, ctrlIDLblDataStatus)

	st.lblFooter = st.createCtrl(hInst, "STATIC", "首次运行约需 150 MB（含运行组件与界面缓存）", wsChild|wsVisible|ssLeft|ssNoPrefix, 0, ctrlIDLblFooter)
	st.btnCancel = st.createCtrl(hInst, "BUTTON", "取消", wsChild|wsVisible|wsTabStop|bsPushButton, 0, ctrlIDBtnCancel)
	st.btnStart = st.createCtrl(hInst, "BUTTON", "开始使用", wsChild|wsVisible|wsTabStop|bsDefPushButton, 0, ctrlIDBtnStart)
}

func (st *wizardState) placeCtrl(hwnd uintptr, x, y, w, h int, font uintptr) {
	if hwnd == 0 {
		return
	}
	if font != 0 {
		procSendMessageWiz.Call(hwnd, wmSetFont, font, 0)
	}
	procMoveWindowWiz.Call(hwnd, uintptr(st.s(x)), uintptr(st.s(y)), uintptr(st.s(w)), uintptr(st.s(h)), 1)
}

// layoutControls positions all child controls and updates their fonts for the current st.dpi.
// Shared between initial creation and WM_DPICHANGED transitions across monitors.
func (st *wizardState) layoutControls() {
	// Card 1: Install Here (y = 88..248)
	st.placeCtrl(st.radioInstall, 34, 102, 492, 22, st.fontSection)
	st.placeCtrl(st.editInstall, 52, 130, 390, 26, st.fontBody)
	st.placeCtrl(st.btnBrowseInstall, 450, 129, 76, 28, st.fontBody)
	st.placeCtrl(st.lblInstallStatus, 52, 162, 474, 34, st.fontHint)
	st.placeCtrl(st.chkDesktop, 52, 206, 175, 22, st.fontBody)
	st.placeCtrl(st.chkStartMenu, 240, 206, 175, 22, st.fontBody)

	// Card 2: Data Only (y = 260..378)
	st.placeCtrl(st.radioData, 34, 274, 492, 22, st.fontSection)
	st.placeCtrl(st.editData, 52, 302, 390, 26, st.fontBody)
	st.placeCtrl(st.btnBrowseData, 450, 301, 76, 28, st.fontBody)
	st.placeCtrl(st.lblDataStatus, 52, 334, 474, 36, st.fontHint)

	// Footer (y = 392..448)
	st.placeCtrl(st.lblFooter, 20, 412, 332, 22, st.fontHint)
	st.placeCtrl(st.btnCancel, 358, 405, 84, 30, st.fontBody)
	st.placeCtrl(st.btnStart, 450, 405, 92, 30, st.fontSection)
}

func (st *wizardState) handleDPIChanged(newDPI uint32, suggested *rectWiz) {
	if newDPI < 48 {
		newDPI = 96
	}
	st.dpi = newDPI
	st.loadIconsForDPI()
	st.applyWindowIcons()

	oldFonts := st.rebuildFonts()
	winW, winH := st.windowOuterSize(newDPI)
	x := int32(120)
	y := int32(120)
	if suggested != nil {
		x = suggested.Left
		y = suggested.Top
		if sw := suggested.Right - suggested.Left; sw > 0 {
			winW = sw
		}
		if sh := suggested.Bottom - suggested.Top; sh > 0 {
			winH = sh
		}
	}
	procSetWindowPosWiz.Call(
		st.hwnd, 0,
		uintptr(x), uintptr(y), uintptr(winW), uintptr(winH),
		swpNoZOrder|swpNoActivate,
	)
	st.layoutControls()
	for _, h := range oldFonts {
		if h != 0 {
			procDeleteObjectWiz.Call(h)
		}
	}
	procInvalidateRectWiz.Call(st.hwnd, 0, 1)
	procUpdateWindowWiz.Call(st.hwnd)
}

func getCtrlText(hwnd uintptr) string {
	n, _, _ := procGetWindowTextLengthWiz.Call(hwnd)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	procGetWindowTextWiz.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	return windows.UTF16ToString(buf)
}

func setCtrlText(hwnd uintptr, text string) {
	if ptr, err := windows.UTF16PtrFromString(text); err == nil {
		procSetWindowTextWiz.Call(hwnd, uintptr(unsafe.Pointer(ptr)))
	}
}

func boolToUintptr(b bool) uintptr {
	if b {
		return 1
	}
	return 0
}

func (st *wizardState) updateStartButtonEnabled() {
	if st.busy {
		procEnableWindowWiz.Call(st.btnStart, 0)
		return
	}
	var curErr string
	if st.mode == ModeInstallHere {
		curErr = st.installStatus.Error
	} else {
		curErr = st.dataStatus.Error
	}
	procEnableWindowWiz.Call(st.btnStart, boolToUintptr(curErr == ""))
}

func (st *wizardState) syncModeControls() {
	isInstall := st.mode == ModeInstallHere
	procSendMessageWiz.Call(st.radioInstall, bmSetCheck, boolToUintptr(isInstall), 0)
	procSendMessageWiz.Call(st.radioData, bmSetCheck, boolToUintptr(!isInstall), 0)

	enableInstall := isInstall && !st.busy
	enableData := !isInstall && !st.busy

	procEnableWindowWiz.Call(st.radioInstall, boolToUintptr(!st.busy))
	procEnableWindowWiz.Call(st.radioData, boolToUintptr(!st.busy))
	procEnableWindowWiz.Call(st.editInstall, boolToUintptr(enableInstall))
	procEnableWindowWiz.Call(st.btnBrowseInstall, boolToUintptr(enableInstall))
	procEnableWindowWiz.Call(st.chkDesktop, boolToUintptr(enableInstall))
	procEnableWindowWiz.Call(st.chkStartMenu, boolToUintptr(enableInstall))
	procEnableWindowWiz.Call(st.editData, boolToUintptr(enableData))
	procEnableWindowWiz.Call(st.btnBrowseData, boolToUintptr(enableData))
	procEnableWindowWiz.Call(st.btnCancel, boolToUintptr(!st.busy))

	st.updateStartButtonEnabled()
	procInvalidateRectWiz.Call(st.hwnd, 0, 1)
}

func (st *wizardState) refreshInstallValidation() {
	rawInstall := getCtrlText(st.editInstall)
	st.installStatus = InspectTarget(ModeInstallHere, st.selfExe, rawInstall, st.cfg, st.known)
	msg, col := formatInstallStatus(st.installStatus, st.suggestion)
	st.installCol = col
	setCtrlText(st.lblInstallStatus, msg)
	st.updateStartButtonEnabled()
	procInvalidateRectWiz.Call(st.lblInstallStatus, 0, 1)
}

func (st *wizardState) refreshDataValidation() {
	rawData := getCtrlText(st.editData)
	st.dataStatus = InspectTarget(ModeDataOnly, st.selfExe, rawData, st.cfg, st.known)
	msg, col := formatDataOnlyStatus(st.dataStatus)
	st.dataCol = col
	setCtrlText(st.lblDataStatus, msg)
	st.updateStartButtonEnabled()
	procInvalidateRectWiz.Call(st.lblDataStatus, 0, 1)
}

func shortenDisplayPath(p string, maxRunes int) string {
	r := []rune(strings.TrimSpace(p))
	if maxRunes < 12 || len(r) <= maxRunes {
		return string(r)
	}
	head := maxRunes/2 - 2
	tail := maxRunes - head - 3
	return string(r[:head]) + "..." + string(r[len(r)-tail:])
}

func formatInstallStatus(insp TargetInspection, sugg InstallSuggestion) (string, uint32) {
	if insp.Error != "" {
		return insp.Error, colTextError
	}
	freeStr := appruntime.FormatHumanBytes(int64(insp.FreeBytes))
	if insp.HasExistingExe {
		if insp.HasExistingStore {
			return fmt.Sprintf("检测到已有程序与账号配置（共 %d 个账号），启动时将确认复用或替换（可用 %s）", insp.ExistingAccounts, freeStr), colTextWarn
		}
		return fmt.Sprintf("目标目录已存在同名程序，点击开始使用后可选择直接启动或替换（可用 %s）", freeStr), colTextWarn
	}
	if insp.HasExistingStore {
		return fmt.Sprintf("检测到已有账号配置（共 %d 个账号），将保留并复用，不会覆盖数据（可用 %s）", insp.ExistingAccounts, freeStr), colTextGreen
	}
	if insp.InPlace {
		return fmt.Sprintf("将直接在当前文件夹启用便携数据目录 ddthub-data（不复制程序，可用 %s）", freeStr), colAccent
	}
	if insp.LowSpaceWarn {
		return fmt.Sprintf("将安放至 %s（剩余空间 %s，建议预留 500 MB 以上）", shortenDisplayPath(insp.TargetDir, 38), freeStr), colTextWarn
	}
	if sugg.OnlySysDrive && appruntime.SamePath(insp.TargetDir, sugg.TargetDir) {
		return fmt.Sprintf("当前仅检测到 C 盘，已默认选择免管理员权限目录（可用 %s，也可更改）", freeStr), colTextSub
	}
	return fmt.Sprintf("数据将保存在 %s（可用空间 %s）", shortenDisplayPath(insp.DataDir, 42), freeStr), colTextSub
}

func formatDataOnlyStatus(insp TargetInspection) (string, uint32) {
	if insp.Error != "" {
		return insp.Error, colTextError
	}
	freeStr := appruntime.FormatHumanBytes(int64(insp.FreeBytes))
	if insp.HasExistingStore {
		return fmt.Sprintf("检测到已有账号配置（共 %d 个账号），将直接接入复用（可用 %s）", insp.ExistingAccounts, freeStr), colTextGreen
	}
	if insp.MessyDirWarning != "" {
		return insp.MessyDirWarning, colTextWarn
	}
	if insp.Portable {
		return fmt.Sprintf("同级便携模式：数据保存在程序旁的 ddthub-data，不占用默认 AppData 目录（可用 %s）", freeStr), colTextSub
	}
	if insp.AutoAppended {
		return fmt.Sprintf("自定义目录：%s（默认 AppData 仅保存约 200B 定位文件，可用 %s）", shortenDisplayPath(insp.DataDir, 34), freeStr), colTextSub
	}
	return fmt.Sprintf("数据保存在所选目录，默认 AppData 仅保存约 200B 定位文件（可用 %s）", freeStr), colTextSub
}

func (st *wizardState) handleBrowse(forInstall bool) {
	if st.busy {
		return
	}
	var editHWND uintptr
	var title string
	if forInstall {
		editHWND = st.editInstall
		title = "选择 " + st.cfg.AppName + " 安放文件夹"
	} else {
		editHWND = st.editData
		title = "选择 " + st.cfg.AppName + " 数据目录"
	}
	cur := strings.TrimSpace(getCtrlText(editHWND))
	picked, err := appruntime.PickFolderNative(st.hwnd, title, cur)
	if err != nil {
		showWizardMsgBox(st.hwnd, st.cfg.AppName, fmt.Sprintf("打开文件夹选择器失败：%v", err), true)
		return
	}
	if strings.TrimSpace(picked) == "" {
		return
	}
	display := picked
	if forInstall {
		if norm, _, nErr := NormalizeInstallTarget(picked, st.cfg.InstallDirName, st.cfg.ExeFileName); nErr == nil {
			display = norm
		}
	} else {
		exeDir := filepath.Dir(st.selfExe)
		portableDir := filepath.Join(exeDir, PortableSubdirName)
		if appruntime.SamePath(picked, exeDir) || appruntime.SamePath(picked, portableDir) {
			display = portableDir
		} else if norm, _, nErr := appruntime.NormalizeCustomDataDirTarget(picked); nErr == nil {
			display = norm
		}
	}
	st.updatingText = true
	setCtrlText(editHWND, display)
	st.updatingText = false
	if forInstall {
		st.refreshInstallValidation()
	} else {
		st.refreshDataValidation()
	}
	st.syncModeControls()
}

func (st *wizardState) handleStart(action ExistingExeAction) {
	if st.busy {
		return
	}
	var rawPath string
	if st.mode == ModeInstallHere {
		st.refreshInstallValidation()
		if st.installStatus.Error != "" {
			showWizardMsgBox(st.hwnd, st.cfg.AppName, st.installStatus.Error, true)
			return
		}
		rawPath = getCtrlText(st.editInstall)
	} else {
		st.refreshDataValidation()
		if st.dataStatus.Error != "" {
			showWizardMsgBox(st.hwnd, st.cfg.AppName, st.dataStatus.Error, true)
			return
		}
		rawPath = getCtrlText(st.editData)
	}

	desktopLnk := false
	startMenuLnk := false
	if st.mode == ModeInstallHere {
		d, _, _ := procSendMessageWiz.Call(st.chkDesktop, bmGetCheck, 0, 0)
		s, _, _ := procSendMessageWiz.Call(st.chkStartMenu, bmGetCheck, 0, 0)
		desktopLnk = d == bstChecked
		startMenuLnk = s == bstChecked
	}

	req := InstallRequest{
		Mode:               st.mode,
		SelfExe:            st.selfExe,
		TargetDir:          rawPath,
		CreateDesktopLnk:   desktopLnk,
		CreateStartMenuLnk: startMenuLnk,
		ExistingExeAction:  action,
		Config:             st.cfg,
	}

	st.mu.Lock()
	st.lastReq = req
	st.mu.Unlock()

	st.busy = true
	setCtrlText(st.btnStart, "正在安放…")
	setCtrlText(st.lblFooter, "正在准备程序与数据目录，请稍候…")
	st.syncModeControls()

	hwnd := st.hwnd
	go func() {
		res, err := ExecuteInstall(req)
		st.mu.Lock()
		st.doneResult = res
		st.doneErr = err
		st.mu.Unlock()
		procPostMessageWiz.Call(hwnd, wmSetupDone, 0, 0)
	}()
}

func (st *wizardState) handleSetupDone() {
	st.mu.Lock()
	res := st.doneResult
	err := st.doneErr
	lastReq := st.lastReq
	st.mu.Unlock()

	st.busy = false
	if err != nil {
		setCtrlText(st.btnStart, "开始使用")
		setCtrlText(st.lblFooter, "首次运行约需 150 MB（含运行组件与界面缓存）")
		st.syncModeControls()

		if errors.Is(err, ErrTargetExeDiffers) && lastReq.ExistingExeAction == ExistingExeReject {
			targetExe := st.installStatus.TargetExe
			if targetExe == "" {
				targetExe = filepath.Join(lastReq.TargetDir, st.cfg.ExeFileName)
			}
			ans := showWizardYesNoCancel(
				st.hwnd,
				st.cfg.AppName+" — 目标目录已存在程序",
				fmt.Sprintf(
					"目标目录中已存在不同版本的程序文件：\n%s\n\n"+
						"为避免用旧版或其他版本误覆盖已安装的程序，请选择：\n"+
						"• 点击「是」：直接启动已有程序（推荐，不覆盖）\n"+
						"• 点击「否」：用当前程序替换目标程序（账号与数据会保留）\n"+
						"• 点击「取消」：返回重新选择目录",
					targetExe,
				),
			)
			switch ans {
			case idYes:
				st.handleStart(ExistingExeLaunchOnly)
			case idNo:
				st.handleStart(ExistingExeOverwrite)
			}
			return
		}

		showWizardMsgBox(st.hwnd, st.cfg.AppName+" — 初始化未完成", err.Error(), true)
		return
	}

	if len(res.ShortcutErrors) > 0 {
		showWizardMsgBox(
			st.hwnd,
			st.cfg.AppName+" — 提示",
			"程序已安放完成并即将启动，但快捷方式未能全部创建：\n\n• "+strings.Join(res.ShortcutErrors, "\n• "),
			false,
		)
	}

	st.mu.Lock()
	if res.LaunchedNewProc {
		st.finalOutcome = OutcomeLaunchedNewProc
	} else {
		st.finalOutcome = OutcomeContinue
	}
	st.mu.Unlock()
	procDestroyWindowWiz.Call(st.hwnd)
}

func (st *wizardState) paint(hdc uintptr) {
	w := st.s(wizardClientWDIP)
	h := st.s(wizardClientHDIP)

	// 1. Header strip (#FFFFFF) + bottom hairline (#E5E7EB)
	hdrRect := rectWiz{0, 0, w, st.s(74)}
	procFillRectWiz.Call(hdc, uintptr(unsafe.Pointer(&hdrRect)), st.brushWhite)

	divBrush, _, _ := procCreateSolidBrushWiz.Call(colDivider)
	defer procDeleteObjectWiz.Call(divBrush)
	hdrDiv := rectWiz{0, st.s(73), w, st.s(74)}
	procFillRectWiz.Call(hdc, uintptr(unsafe.Pointer(&hdrDiv)), divBrush)

	if st.hIconHdr != 0 {
		procDrawIconExWiz.Call(hdc, uintptr(st.s(20)), uintptr(st.s(17)), st.hIconHdr, uintptr(st.s(40)), uintptr(st.s(40)), 0, 0, diNormal)
	}
	procSetBkModeWiz.Call(hdc, transparentBG)

	oldFont, _, _ := procSelectObjectWiz.Call(hdc, st.fontTitle)
	procSetTextColorWiz.Call(hdc, colTextMain)
	titleRect := rectWiz{st.s(72), st.s(14), w - st.s(20), st.s(40)}
	if tPtr, err := windows.UTF16PtrFromString("欢迎使用 " + st.cfg.AppName); err == nil {
		procDrawTextWiz.Call(hdc, uintptr(unsafe.Pointer(tPtr)), ^uintptr(0), uintptr(unsafe.Pointer(&titleRect)), dtLeft|dtSingleLine|dtNoPrefix|dtEndEllipsis)
	}

	procSelectObjectWiz.Call(hdc, st.fontSub)
	procSetTextColorWiz.Call(hdc, colTextMuted)
	subRect := rectWiz{st.s(72), st.s(43), w - st.s(20), st.s(64)}
	if sPtr, err := windows.UTF16PtrFromString("首次运行 · 选择程序与数据的存放位置（绿色运行，不写注册表）"); err == nil {
		procDrawTextWiz.Call(hdc, uintptr(unsafe.Pointer(sPtr)), ^uintptr(0), uintptr(unsafe.Pointer(&subRect)), dtLeft|dtSingleLine|dtNoPrefix|dtEndEllipsis)
	}
	procSelectObjectWiz.Call(hdc, oldFont)

	// 2. Body background (#F5F6F8)
	bodyRect := rectWiz{0, st.s(74), w, st.s(392)}
	procFillRectWiz.Call(hdc, uintptr(unsafe.Pointer(&bodyRect)), st.brushBody)

	// 3. Two rounded card containers
	st.drawCard(hdc, 18, 88, 542, 248, st.mode == ModeInstallHere)
	st.drawCard(hdc, 18, 260, 542, 378, st.mode == ModeDataOnly)

	// 4. Footer strip (#FFFFFF) + top hairline
	ftrRect := rectWiz{0, st.s(392), w, h}
	procFillRectWiz.Call(hdc, uintptr(unsafe.Pointer(&ftrRect)), st.brushWhite)
	ftrDiv := rectWiz{0, st.s(392), w, st.s(393)}
	procFillRectWiz.Call(hdc, uintptr(unsafe.Pointer(&ftrDiv)), divBrush)
}

func (st *wizardState) drawCard(hdc uintptr, left, top, right, bottom int, selected bool) {
	borderCol := uint32(colCardBorder)
	penWidth := int32(1)
	if selected {
		borderCol = colAccent
		if st.dpi >= 144 {
			penWidth = 2
		}
	}
	pen, _, _ := procCreatePenWiz.Call(0, uintptr(penWidth), uintptr(borderCol))
	defer procDeleteObjectWiz.Call(pen)
	oldPen, _, _ := procSelectObjectWiz.Call(hdc, pen)
	oldBrush, _, _ := procSelectObjectWiz.Call(hdc, st.brushWhite)
	rad := st.s(8)
	procRoundRectWiz.Call(hdc, uintptr(st.s(left)), uintptr(st.s(top)), uintptr(st.s(right)), uintptr(st.s(bottom)), uintptr(rad), uintptr(rad))
	procSelectObjectWiz.Call(hdc, oldBrush)
	procSelectObjectWiz.Call(hdc, oldPen)
}

func showWizardMsgBox(owner uintptr, title, body string, isErr bool) {
	tPtr, _ := windows.UTF16PtrFromString(title)
	bPtr, _ := windows.UTF16PtrFromString(body)
	flags := uintptr(mbOK)
	if isErr {
		flags |= mbIconError
	} else {
		flags |= mbIconWarning
	}
	procMessageBoxWiz.Call(owner, uintptr(unsafe.Pointer(bPtr)), uintptr(unsafe.Pointer(tPtr)), flags)
}

func showWizardYesNoCancel(owner uintptr, title, body string) uintptr {
	tPtr, _ := windows.UTF16PtrFromString(title)
	bPtr, _ := windows.UTF16PtrFromString(body)
	ans, _, _ := procMessageBoxWiz.Call(owner, uintptr(unsafe.Pointer(bPtr)), uintptr(unsafe.Pointer(tPtr)), uintptr(mbYesNoCancel|mbIconWarning))
	return ans
}

func wizardWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	activeWizardMu.Lock()
	st := activeWizard
	activeWizardMu.Unlock()

	if st == nil || (st.hwnd != 0 && st.hwnd != hwnd) {
		r, _, _ := procDefWindowProcWiz.Call(hwnd, msg, wParam, lParam)
		return r
	}

	switch msg {
	case wmEraseBkgnd:
		return 1

	case wmDpiChanged:
		newDPI := uint32(wParam & 0xFFFF)
		var suggested *rectWiz
		if lParam != 0 {
			suggested = (*rectWiz)(unsafe.Pointer(lParam))
		}
		st.handleDPIChanged(newDPI, suggested)
		return 0

	case wmPaint:
		var ps paintStructWiz
		hdc, _, _ := procBeginPaintWiz.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		if hdc != 0 {
			st.paint(hdc)
			procEndPaintWiz.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
		}
		return 0

	case wmCtlColorStat, wmCtlColorBtn:
		hdc := wParam
		ctrl := lParam
		procSetBkModeWiz.Call(hdc, opaqueBG)
		procSetBkColorWiz.Call(hdc, colCardBg)
		switch ctrl {
		case st.lblInstallStatus:
			procSetTextColorWiz.Call(hdc, uintptr(st.installCol))
		case st.lblDataStatus:
			procSetTextColorWiz.Call(hdc, uintptr(st.dataCol))
		case st.lblFooter:
			procSetTextColorWiz.Call(hdc, colTextMuted)
		default:
			procSetTextColorWiz.Call(hdc, colTextMain)
		}
		return st.brushWhite

	case wmCommand:
		ctrlID := int(uint16(wParam & 0xFFFF))
		notify := int(uint16((wParam >> 16) & 0xFFFF))
		switch ctrlID {
		case ctrlIDRadioInstall:
			if notify == bnClicked && !st.busy {
				st.mode = ModeInstallHere
				st.refreshInstallValidation()
				st.syncModeControls()
			}
		case ctrlIDRadioData:
			if notify == bnClicked && !st.busy {
				st.mode = ModeDataOnly
				st.refreshDataValidation()
				st.syncModeControls()
			}
		case ctrlIDEditInstall:
			if notify == enChange && !st.updatingText {
				st.refreshInstallValidation()
			}
		case ctrlIDEditData:
			if notify == enChange && !st.updatingText {
				st.refreshDataValidation()
			}
		case ctrlIDBtnBrowseInstall:
			if notify == bnClicked {
				st.handleBrowse(true)
			}
		case ctrlIDBtnBrowseData:
			if notify == bnClicked {
				st.handleBrowse(false)
			}
		case ctrlIDBtnStart:
			if notify == bnClicked {
				st.handleStart(ExistingExeReject)
			}
		case ctrlIDBtnCancel:
			if notify == bnClicked && !st.busy {
				st.mu.Lock()
				st.finalOutcome = OutcomeCancelled
				st.mu.Unlock()
				procDestroyWindowWiz.Call(hwnd)
			}
		}
		return 0

	case wmSetupDone:
		st.handleSetupDone()
		return 0

	case wmClose:
		if st.busy {
			return 0
		}
		st.mu.Lock()
		st.finalOutcome = OutcomeCancelled
		st.mu.Unlock()
		procDestroyWindowWiz.Call(hwnd)
		return 0

	case wmDestroy:
		procPostQuitMessageWiz.Call(0)
		return 0
	}

	r, _, _ := procDefWindowProcWiz.Call(hwnd, msg, wParam, lParam)
	return r
}
