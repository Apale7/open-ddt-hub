//go:build windows

package flashhost

import (
	"errors"
	"fmt"
	"image"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"ddt-hub/internal/diaglog"
)

const (
	DefaultDesignWidth  = 1000
	DefaultDesignHeight = 600

	ScaleModeShowAll  = 0
	ScaleModeNoBorder = 1
	ScaleModeExactFit = 2
	ScaleModeNoScale  = 3
)

// ScalePreset defines the supported logical-DPI window tiers (all strictly 5:3 for the game stage).
type ScalePreset string

const (
	PresetStandard  ScalePreset = "standard"  // 1000x600 logical DIP (1.0x), zero black bars
	PresetMedium    ScalePreset = "medium"    // 1250x750 logical DIP (1.25x), zero black bars
	PresetLarge     ScalePreset = "large"     // 1500x900 logical DIP (1.5x, clamped to work area at exact 5:3), zero black bars
	PresetMaximized ScalePreset = "maximized" // Full work-area height, centered strict 5:3 stage (side wings reserved for shell)
)

// PresetLogicalSize returns the logical DIP (at 96 DPI) width and height for a windowed preset.
func PresetLogicalSize(p ScalePreset) (w, h int, ok bool) {
	switch p {
	case PresetStandard:
		return 1000, 600, true
	case PresetMedium:
		return 1250, 750, true
	case PresetLarge:
		return 1500, 900, true
	default:
		return 0, 0, false
	}
}

type EventType int

const (
	EventReadyState  EventType = 1
	EventProgress    EventType = 2
	EventFSCommand   EventType = 3
	EventFlashCall   EventType = 4
	EventClosed      EventType = 5
	EventNavigateURL EventType = 6
)

type Event struct {
	Type EventType
	Arg1 string
	Arg2 string
}

type Config struct {
	OCXPath           string
	Title             string
	Movie             string
	FlashVars         string
	BaseURL           string
	WMode             string
	Scale             string
	Quality           string      // Flash Quality2: "Low" | "Medium" | "High" | "Best" (default "Best")
	FontEnhance       *bool       // Nil or true = enhance device fonts + AA; false = native SimSun
	InitialSpeed         float64     // Initial timeline/timer speed multiplier (0 defaults to 1.0x)
	InitialPerfTelemetry bool        // Opt-in in-process performance telemetry (default false)
	InitialBgSync        bool        // Keep full 25fps while initially hidden (prevents startup background 3fps throttle)
	BGColor           string
	Width             int
	Height            int
	X                 int
	Y                 int
	ParentHWND        uintptr     // Optional parent HWND; if non-zero, creates a WS_CHILD window for GUI shell embedding
	OwnerHWND         uintptr     // Optional owner HWND for borderless WS_POPUP (Owned top-level window, zero cross-process SetParent deadlock)
	StartHidden       bool        // Create offscreen/popup window initially hidden until positioned
	Preset            ScalePreset // Optional logical-DPI preset (standard/medium/large/maximized); implies ProportionalScale
	DesignWidth       int         // Native stage width (defaults to 1000)
	DesignHeight      int         // Native stage height (defaults to 600)
	ProportionalScale bool        // Enforce strict 5:3 stage + two-phase StageReferance self-healing ScaleGuard
	StageRefLocked    bool        // True when DDT_Loading.swf StageReferance is patched to stay locked at 1000x600 (skips 150ms cloak/shrink heal)
	BorderlessPopup   bool        // Create borderless WS_POPUP (hidden from taskbar/Alt-Tab) for DirectNative Owned presentation without downgrading WMode
	Offscreen         bool        // Create borderless offscreen 1000x600 source window (forces WMode="Window" for GDI PrintWindow capture)
	InitialMuted      bool        // Mute process audio before loading the movie
	RegFreeStrict     bool
	OnEvent           func(h *Host, ev Event)
}

// Win32 DLLs & procs
var (
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")
	modUser32   = syscall.NewLazyDLL("user32.dll")
	modGdi32    = syscall.NewLazyDLL("gdi32.dll")
	modOle32    = syscall.NewLazyDLL("ole32.dll")
	modOleAut32 = syscall.NewLazyDLL("oleaut32.dll")
	modWinMM    = syscall.NewLazyDLL("winmm.dll")
	modWinINet  = syscall.NewLazyDLL("wininet.dll")
	modPsapi    = syscall.NewLazyDLL("psapi.dll")
	modAdvapi32 = syscall.NewLazyDLL("advapi32.dll")

	procGetModuleHandleW    = modKernel32.NewProc("GetModuleHandleW")
	procGetModuleFileNameW  = modKernel32.NewProc("GetModuleFileNameW")
	procLoadLibraryW        = modKernel32.NewProc("LoadLibraryW")
	procFreeLibrary         = modKernel32.NewProc("FreeLibrary")
	procGetProcAddress      = modKernel32.NewProc("GetProcAddress")
	procGetCurrentProcess   = modKernel32.NewProc("GetCurrentProcess")
	procGetCurrentProcessId = modKernel32.NewProc("GetCurrentProcessId")
	procGetCurrentThreadId  = modKernel32.NewProc("GetCurrentThreadId")
	procGetProcessHeap      = modKernel32.NewProc("GetProcessHeap")
	procHeapAlloc           = modKernel32.NewProc("HeapAlloc")
	procHeapFree            = modKernel32.NewProc("HeapFree")

	procRegisterClassExW   = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW    = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow      = modUser32.NewProc("DestroyWindow")
	procIsWindow           = modUser32.NewProc("IsWindow")
	procShowWindow         = modUser32.NewProc("ShowWindow")
	procUpdateWindow       = modUser32.NewProc("UpdateWindow")
	procDefWindowProcW     = modUser32.NewProc("DefWindowProcW")
	procCallWindowProcW    = modUser32.NewProc("CallWindowProcW")
	procGetMessageW        = modUser32.NewProc("GetMessageW")
	procPeekMessageW       = modUser32.NewProc("PeekMessageW")
	procGetQueueStatus     = modUser32.NewProc("GetQueueStatus")
	procTranslateMessage   = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW   = modUser32.NewProc("DispatchMessageW")
	procPostQuitMessage    = modUser32.NewProc("PostQuitMessage")
	procSendMessageW       = modUser32.NewProc("SendMessageW")
	procPostMessageW       = modUser32.NewProc("PostMessageW")
	procGetClientRect      = modUser32.NewProc("GetClientRect")
	procAdjustWindowRectEx = modUser32.NewProc("AdjustWindowRectEx")
	procSetWindowPos                  = modUser32.NewProc("SetWindowPos")
	procGetWindowLongW                = modUser32.NewProc("GetWindowLongW")
	procLoadCursorW                   = modUser32.NewProc("LoadCursorW")
	procGetDC                         = modUser32.NewProc("GetDC")
	procReleaseDC                     = modUser32.NewProc("ReleaseDC")
	procPrintWindow                   = modUser32.NewProc("PrintWindow")
	procSetTimer                      = modUser32.NewProc("SetTimer")
	procKillTimer                     = modUser32.NewProc("KillTimer")
	procInvalidateRect                = modUser32.NewProc("InvalidateRect")
	procGetWindow                     = modUser32.NewProc("GetWindow")
	procMonitorFromWindow             = modUser32.NewProc("MonitorFromWindow")
	procMonitorFromPoint              = modUser32.NewProc("MonitorFromPoint")
	procGetMonitorInfoW               = modUser32.NewProc("GetMonitorInfoW")
	procGetDpiForWindow               = modUser32.NewProc("GetDpiForWindow")
	procGetDpiForSystem               = modUser32.NewProc("GetDpiForSystem")
	procAdjustWindowRectExForDpi      = modUser32.NewProc("AdjustWindowRectExForDpi")
	procIsZoomed                      = modUser32.NewProc("IsZoomed")
	procSetProcessDpiAwarenessContext = modUser32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = modUser32.NewProc("SetProcessDPIAware")

	procGetStockObject     = modGdi32.NewProc("GetStockObject")
	procCreateCompatibleDC = modGdi32.NewProc("CreateCompatibleDC")
	procDeleteDC           = modGdi32.NewProc("DeleteDC")
	procCreateDIBSection   = modGdi32.NewProc("CreateDIBSection")
	procSelectObject       = modGdi32.NewProc("SelectObject")
	procDeleteObject       = modGdi32.NewProc("DeleteObject")
	procBitBlt             = modGdi32.NewProc("BitBlt")

	procOleInitialize        = modOle32.NewProc("OleInitialize")
	procOleUninitialize      = modOle32.NewProc("OleUninitialize")
	procOleSetContainedObj   = modOle32.NewProc("OleSetContainedObject")
	procCoCreateInstance     = modOle32.NewProc("CoCreateInstance")
	procSysAllocStringLen    = modOleAut32.NewProc("SysAllocStringLen")
	procSysFreeString        = modOleAut32.NewProc("SysFreeString")
	procSysStringLen         = modOleAut32.NewProc("SysStringLen")
	procVariantInit          = modOleAut32.NewProc("VariantInit")
	procWaveOutSetVolume     = modWinMM.NewProc("waveOutSetVolume")
	procInternetSetCookieW   = modWinINet.NewProc("InternetSetCookieW")
	procInternetSetOptionW   = modWinINet.NewProc("InternetSetOptionW")
	procInternetQueryOptionW = modWinINet.NewProc("InternetQueryOptionW")
	procEnumProcessModules   = modPsapi.NewProc("EnumProcessModules")
	procRegCreateKeyExW      = modAdvapi32.NewProc("RegCreateKeyExW")
	procRegOverridePredefKey = modAdvapi32.NewProc("RegOverridePredefKey")
	procRegCloseKey          = modAdvapi32.NewProc("RegCloseKey")
	procRegDeleteKeyW        = modAdvapi32.NewProc("RegDeleteKeyW")
)

const (
	sOK                   = 0x00000000
	sFalse                = 0x00000001
	eNotImpl              = 0x80004001
	eNoInterface          = 0x80004002
	ePointer              = 0x80004003
	inplaceENoToolSpace   = 0x800401A1
	rpcEChangedMode       = 0x80010106
	clsctxAll             = 0x17
	oleiverbUIActivate    = ^uintptr(3) // -4 (OLEIVERB_UIACTIVATE)
	oleiverbInPlaceActive = ^uintptr(4) // -5 (OLEIVERB_INPLACEACTIVATE)
	olecloseNoSave        = 1

	wsOverlappedWindow = 0x00CF0000
	wsPopup            = 0x80000000
	wsThickFrame       = 0x00040000
	wsChild            = 0x40000000
	wsVisible          = 0x10000000
	wsClipChildren     = 0x02000000
	wsClipSiblings     = 0x04000000
	wsExToolWindow     = 0x00000080
	wsExNoActivate     = 0x08000000
	cwUseDefault       = 0x80000000
	csHRedraw          = 0x0002
	csVRedraw          = 0x0001
	csDblClks          = 0x0008
	swHide             = 0
	swMaximize         = 3
	swShowNoActivate   = 4
	swShow             = 5
	swRestore          = 9
	hwndBottom         = 1
	blackBrush         = 4
	idcArrow           = 32512
	gwlStyle           = ^uintptr(15) // -16
	gwlExStyle         = ^uintptr(19) // -20
	gwlpWndProc        = ^uintptr(3)  // -4
	swpNoSize          = 0x0001
	swpNoMove          = 0x0002
	swpNoZOrder        = 0x0004
	swpNoActivate      = 0x0010
	swpShowWindow      = 0x0040
	swpHideWindow      = 0x0080
	swpAsyncWindowPos  = 0x4000
	pwClientOnly       = 0x00000001
	pwRenderFull       = 0x00000002
	srcCopy            = 0x00CC0020
	dibRGBColors       = 0
	biRGB              = 0
	vtBSTR             = 8
	gwChild            = 5
	monitorDefaultPrim = 1
	monitorDefaultNear = 2

	wmDestroy     = 0x0002
	wmSize        = 0x0005
	wmActivate    = 0x0006
	wmSetFocus    = 0x0007
	wmClose       = 0x0010
	wmQuitFH      = 0x0012
	wmEraseBkgnd  = 0x0014
	wmContextMenu   = 0x007B
	wmNcDestroy     = 0x0082
	wmTimer         = 0x0113
	wmMouseMove     = 0x0200
	wmLButtonDown   = 0x0201
	wmLButtonUp     = 0x0202
	wmRButtonDown   = 0x0204
	wmRButtonUp     = 0x0205
	wmRButtonDblClk = 0x0206
	wmKeyFirstFH    = 0x0100
	wmKeyLastFH     = 0x0109
	wmMouseFirstFH  = 0x0200
	wmMouseLastFH   = 0x020E
	pmRemoveFH          = 0x0001
	qsInputPriority     = 0x0001 | 0x0002 | 0x0004 | 0x0080 // QS_KEY | QS_MOUSEMOVE | QS_MOUSEBUTTON | QS_HOTKEY
	qsInputPriorityMask = qsInputPriority | (qsInputPriority << 16)
	wmDpiChanged        = 0x02E0
	mkLButton     = 0x0001
	wmApp           = 0x8000
	wmDDTRunUI      = wmApp + 101
	wmDDTClose      = wmApp + 102
	wmDDTCheckScale = wmApp + 103
	wmDDTPaintDue   = wmApp + 104

	timerIDScaleGuard           = 1
	timerIDScaleHeal            = 2
	timerIDPaintFlush           = 4
	scaleGuardFastIntervalMs    = 16  // Sub-frame (~60Hz) guard during boot/reload so NoScale is caught within <=1 frame
	scaleGuardSteadyIntervalMs  = 50  // Pre-settle guard (~1 Flash frame at 25fps, <1us vtable check)
	scaleGuardSettledIntervalMs = 500 // Relaxed 2Hz guard once game SWF has settled online (0 BSTR allocs)
	scaleGuardHiddenIntervalMs  = 150 // Relaxed guard while hidden during boot at native 1000x600
	scaleHealBaseTickMs         = 45  // ~1.125 Flash frames at 25fps per idle STA message-loop tick
	scaleHealMaxTickMs          = 180 // Cap per-tick wait under heavy <0.25x slowdown
	scaleHealMinTicks           = 4   // Require >=4 distinct post-stall message-pump turns at 1000x600
	scaleHealMinDuration        = 150 * time.Millisecond
	scaleGuardBootWindow        = 45 * time.Second
	scaleGuardPostHealWindow    = 15 * time.Second
	scaleGuardPostSettleWindow  = 2 * time.Second
	dpiContextPerMonitorV2     = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4

	hkeyClassesRoot = ^uintptr(0x7FFFFFFF) // (HKEY)(ULONG_PTR)(LONG)0x80000000
	hkeyCurrentUser = ^uintptr(0x7FFFFFFE) // (HKEY)(ULONG_PTR)(LONG)0x80000001
	regOptVolatile  = 0x00000001
	keyAllAccess    = 0xF003F
)

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	iidIUnknown              = guid{0x00000000, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIClassFactory         = guid{0x00000001, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIDispatch             = guid{0x00020400, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIOleObject            = guid{0x00000112, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIOleInPlaceObject     = guid{0x00000113, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIOleWindow            = guid{0x00000114, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIOleInPlaceUIWindow   = guid{0x00000115, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIOleInPlaceFrame      = guid{0x00000116, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIOleClientSite        = guid{0x00000118, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIOleInPlaceSite       = guid{0x00000119, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIPersistStreamInit    = guid{0x7FD52380, 0x4E07, 0x101B, [8]byte{0xAE, 0x2D, 0x08, 0x00, 0x2B, 0x2E, 0xC7, 0x13}}
	iidIConnectionPointCont  = guid{0xB196B284, 0xBAB4, 0x101A, [8]byte{0xB6, 0x9C, 0x00, 0xAA, 0x00, 0x34, 0x1D, 0x07}}
	clsidShockwaveFlash      = guid{0xD27CDB6E, 0xAE6D, 0x11CF, [8]byte{0x96, 0xB8, 0x44, 0x45, 0x53, 0x54, 0x00, 0x00}}
	iidIShockwaveFlash       = guid{0xD27CDB6C, 0xAE6D, 0x11CF, [8]byte{0x96, 0xB8, 0x44, 0x45, 0x53, 0x54, 0x00, 0x00}}
	diidShockwaveFlashEvents = guid{0xD27CDB6D, 0xAE6D, 0x11CF, [8]byte{0x96, 0xB8, 0x44, 0x45, 0x53, 0x54, 0x00, 0x00}}
	clsidMMDeviceEnumerator  = guid{0xBCDE0395, 0xE52F, 0x467C, [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator   = guid{0xA95664D2, 0x9614, 0x4F35, [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioSessionManager2 = guid{0x77AA99A0, 0x1BD6, 0x484F, [8]byte{0x8B, 0xC7, 0x2C, 0x65, 0x4C, 0x9A, 0x9B, 0x6F}}
	iidIAudioSessionControl2 = guid{0xBFB7FF88, 0x7239, 0x4FC9, [8]byte{0x8F, 0xA2, 0x07, 0xC9, 0x50, 0xBE, 0x9C, 0x6D}}
	iidISimpleAudioVolume    = guid{0x87CE5498, 0x68D6, 0x44E5, [8]byte{0x92, 0x15, 0x6D, 0xA4, 0x7E, 0xF8, 0x83, 0xD8}}
)

type rect struct {
	Left, Top, Right, Bottom int32
}

type point struct {
	X, Y int32
}

type monitorInfo struct {
	CbSize    uint32
	RcMonitor rect
	RcWork    rect
	DwFlags   uint32
}

type msgStruct struct {
	HWnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      point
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

type oleInPlaceFrameInfo struct {
	Cb            uint32
	FMDIApp       int32
	HwndFrame     uintptr
	HAccel        uintptr
	CAccelEntries uint32
}

type dispParams struct {
	Rgvarg            uintptr
	RgdispidNamedArgs uintptr
	CArgs             uint32
	CNamedArgs        uint32
}

// 64-bit Windows VARIANT is 24 bytes: vt(2) + r1(2) + r2(2) + r3(2) + val(8) + pad(8)
type variant64 struct {
	VT   uint16
	Res1 uint16
	Res2 uint16
	Res3 uint16
	Val  uintptr
	Pad  uintptr
}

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

// Unmanaged COM site layout allocated on Win32 process heap (never moved by Go GC).
// Sub-interface offsets:
//
//	0:  IOleClientSite*
//	8:  IOleInPlaceSite*
//	16: IOleInPlaceFrame*
//	24: IDispatch* (_IShockwaveFlashEvents)
type comSiteNative struct {
	vtClientSite   uintptr
	vtInPlaceSite  uintptr
	vtInPlaceFrame uintptr
	vtDispatch     uintptr
	refCount       int32
	pad            int32
	hwndHost       uintptr
	activeObj      uintptr
	hostID         uintptr
}

type vtblClientSite struct {
	QueryInterface         uintptr
	AddRef                 uintptr
	Release                uintptr
	SaveObject             uintptr
	GetMoniker             uintptr
	GetContainer           uintptr
	ShowObject             uintptr
	OnShowWindow           uintptr
	RequestNewObjectLayout uintptr
}

type vtblInPlaceSite struct {
	QueryInterface       uintptr
	AddRef               uintptr
	Release              uintptr
	GetWindow            uintptr
	ContextSensitiveHelp uintptr
	CanInPlaceActivate   uintptr
	OnInPlaceActivate    uintptr
	OnUIActivate         uintptr
	GetWindowContext     uintptr
	Scroll               uintptr
	OnUIDeactivate       uintptr
	OnInPlaceDeactivate  uintptr
	DiscardUndoState     uintptr
	DeactivateAndUndo    uintptr
	OnPosRectChange      uintptr
}

type vtblInPlaceFrame struct {
	QueryInterface       uintptr
	AddRef               uintptr
	Release              uintptr
	GetWindow            uintptr
	ContextSensitiveHelp uintptr
	GetBorder            uintptr
	RequestBorderSpace   uintptr
	SetBorderSpace       uintptr
	SetActiveObject      uintptr
	InsertMenus          uintptr
	SetMenu              uintptr
	RemoveMenus          uintptr
	SetStatusText        uintptr
	EnableModeless       uintptr
	TranslateAccelerator uintptr
}

type vtblDispatch struct {
	QueryInterface   uintptr
	AddRef           uintptr
	Release          uintptr
	GetTypeInfoCount uintptr
	GetTypeInfo      uintptr
	GetIDsOfNames    uintptr
	Invoke           uintptr
}

var (
	initOnce        sync.Once
	gVtClientSite   vtblClientSite
	gVtInPlaceSite  vtblInPlaceSite
	gVtInPlaceFrame vtblInPlaceFrame
	gVtDispatch     vtblDispatch
	gWndProcCB      uintptr
	gFlashChildCB       uintptr
	gFlashChildOnce     sync.Once
	gFlashChildOrig     sync.Map // childHWND -> original WndProc uintptr
	gFastFlashChild     atomic.Pointer[flashChildEntry]
	gCallWindowProcAddr atomic.Uintptr

	gHostSeq          atomic.Uintptr
	gSingleActiveHost atomic.Pointer[Host]
	gHosts            sync.Map // hostID (uintptr) -> *Host
	gHwndHost sync.Map // hwnd (uintptr) -> *Host
	gUICallID atomic.Uintptr
	gUICalls  sync.Map // callID (uintptr) -> func()
	gOcxRefMu sync.Mutex
	gOcxRefs  = make(map[uintptr]int)
)

func ocxAddRef(hOcx uintptr) {
	if hOcx == 0 {
		return
	}
	gOcxRefMu.Lock()
	gOcxRefs[hOcx]++
	gOcxRefMu.Unlock()
}

func ocxReleaseIsLast(hOcx uintptr) bool {
	if hOcx == 0 {
		return false
	}
	gOcxRefMu.Lock()
	defer gOcxRefMu.Unlock()
	if n := gOcxRefs[hOcx]; n <= 1 {
		delete(gOcxRefs, hOcx)
		return true
	} else {
		gOcxRefs[hOcx] = n - 1
		return false
	}
}

// nativePtr converts an unmanaged Win32/COM address received via syscall or callback into unsafe.Pointer.
// Only ever use with unmanaged OS/COM heap or stack pointers (never Go heap pointers).
func nativePtr(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}

//go:uintptrescapes
func comCall1(obj uintptr, slot int, arg1 uintptr) uintptr {
	if obj == 0 {
		return ePointer
	}
	vtbl := *(*uintptr)(nativePtr(obj))
	if vtbl == 0 {
		return ePointer
	}
	fn := *(*uintptr)(unsafe.Add(nativePtr(vtbl), uintptr(slot)*unsafe.Sizeof(uintptr(0))))
	if fn == 0 {
		return ePointer
	}
	r, _, _ := syscall.SyscallN(fn, obj, arg1)
	return r
}

//go:uintptrescapes
func comCall(obj uintptr, slot int, args ...uintptr) uintptr {
	if obj == 0 {
		return ePointer
	}
	vtbl := *(*uintptr)(nativePtr(obj))
	if vtbl == 0 {
		return ePointer
	}
	fn := *(*uintptr)(unsafe.Add(nativePtr(vtbl), uintptr(slot)*unsafe.Sizeof(uintptr(0))))
	if fn == 0 {
		return ePointer
	}
	var all [12]uintptr
	n := len(args) + 1
	if n <= len(all) {
		all[0] = obj
		copy(all[1:], args)
		r, _, _ := syscall.SyscallN(fn, all[:n]...)
		return r
	}
	dyn := make([]uintptr, 0, n)
	dyn = append(dyn, obj)
	dyn = append(dyn, args...)
	r, _, _ := syscall.SyscallN(fn, dyn...)
	return r
}

func comAddRef(obj uintptr) uintptr {
	if obj == 0 {
		return 0
	}
	return comCall(obj, 1)
}

func comRelease(obj uintptr) uintptr {
	if obj == 0 {
		return 0
	}
	return comCall(obj, 2)
}

func hrSucceeded(hr uintptr) bool {
	return int32(hr) >= 0
}

func toBSTR(s string) uintptr {
	u16, _ := syscall.UTF16FromString(s)
	n := len(u16) - 1
	if n == 0 {
		r, _, _ := procSysAllocStringLen.Call(0, 0)
		return r
	}
	r, _, _ := procSysAllocStringLen.Call(uintptr(unsafe.Pointer(&u16[0])), uintptr(n))
	return r
}

func freeBSTR(b uintptr) {
	if b != 0 {
		procSysFreeString.Call(b)
	}
}

func fromBSTR(b uintptr) string {
	if b == 0 {
		return ""
	}
	n, _, _ := procSysStringLen.Call(b)
	if n == 0 {
		return ""
	}
	u16 := unsafe.Slice((*uint16)(nativePtr(b)), int(n))
	return syscall.UTF16ToString(u16)
}

func guidEqual(a, b *guid) bool {
	return *a == *b
}

func siteFromOffset(thisPtr uintptr, offset uintptr) *comSiteNative {
	return (*comSiteNative)(nativePtr(thisPtr - offset))
}

func siteQI(site *comSiteNative, riidPtr uintptr, ppvPtr uintptr) uintptr {
	if ppvPtr == 0 {
		return ePointer
	}
	ppv := (*uintptr)(nativePtr(ppvPtr))
	*ppv = 0
	if riidPtr == 0 {
		return ePointer
	}
	riid := (*guid)(nativePtr(riidPtr))
	base := uintptr(unsafe.Pointer(site))
	switch {
	case guidEqual(riid, &iidIUnknown), guidEqual(riid, &iidIOleClientSite):
		*ppv = base + 0
	case guidEqual(riid, &iidIOleWindow), guidEqual(riid, &iidIOleInPlaceSite):
		*ppv = base + 8
	case guidEqual(riid, &iidIOleInPlaceUIWindow), guidEqual(riid, &iidIOleInPlaceFrame):
		*ppv = base + 16
	case guidEqual(riid, &iidIDispatch), guidEqual(riid, &diidShockwaveFlashEvents):
		*ppv = base + 24
	default:
		return eNoInterface
	}
	atomic.AddInt32(&site.refCount, 1)
	return sOK
}

func siteAddRef(site *comSiteNative) uintptr {
	return uintptr(atomic.AddInt32(&site.refCount, 1))
}

func siteRelease(site *comSiteNative) uintptr {
	r := atomic.AddInt32(&site.refCount, -1)
	if r == 0 {
		if site.activeObj != 0 {
			comRelease(site.activeObj)
			site.activeObj = 0
		}
		heap, _, _ := procGetProcessHeap.Call()
		procHeapFree.Call(heap, 0, uintptr(unsafe.Pointer(site)))
	}
	return uintptr(r)
}

func initCOMVTables() {
	initOnce.Do(func() {
		retOK := syscall.NewCallback(func(this uintptr) uintptr { return sOK })
		retOK1 := syscall.NewCallback(func(this, a1 uintptr) uintptr { return sOK })
		retOK3 := syscall.NewCallback(func(this, a1, a2, a3 uintptr) uintptr { return sOK })
		retNotImpl1 := syscall.NewCallback(func(this, a1 uintptr) uintptr { return eNotImpl })
		retNotImpl2 := syscall.NewCallback(func(this, a1, a2 uintptr) uintptr { return eNotImpl })
		retNotImpl3 := syscall.NewCallback(func(this, a1, a2, a3 uintptr) uintptr { return eNotImpl })
		retNotImpl5 := syscall.NewCallback(func(this, a1, a2, a3, a4, a5 uintptr) uintptr { return eNotImpl })
		retFalse2 := syscall.NewCallback(func(this, a1, a2 uintptr) uintptr { return sFalse })

		// Offset 0: IOleClientSite
		gVtClientSite = vtblClientSite{
			QueryInterface: syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
				return siteQI(siteFromOffset(this, 0), riid, ppv)
			}),
			AddRef:     syscall.NewCallback(func(this uintptr) uintptr { return siteAddRef(siteFromOffset(this, 0)) }),
			Release:    syscall.NewCallback(func(this uintptr) uintptr { return siteRelease(siteFromOffset(this, 0)) }),
			SaveObject: retOK,
			GetMoniker: retNotImpl3,
			GetContainer: syscall.NewCallback(func(this, ppCont uintptr) uintptr {
				if ppCont != 0 {
					*(*uintptr)(nativePtr(ppCont)) = 0
				}
				return eNoInterface
			}),
			ShowObject:             retOK,
			OnShowWindow:           retOK1,
			RequestNewObjectLayout: syscall.NewCallback(func(this uintptr) uintptr { return eNotImpl }),
		}

		// Offset 8: IOleInPlaceSite
		gVtInPlaceSite = vtblInPlaceSite{
			QueryInterface: syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
				return siteQI(siteFromOffset(this, 8), riid, ppv)
			}),
			AddRef:  syscall.NewCallback(func(this uintptr) uintptr { return siteAddRef(siteFromOffset(this, 8)) }),
			Release: syscall.NewCallback(func(this uintptr) uintptr { return siteRelease(siteFromOffset(this, 8)) }),
			GetWindow: syscall.NewCallback(func(this, phwnd uintptr) uintptr {
				if phwnd == 0 {
					return ePointer
				}
				site := siteFromOffset(this, 8)
				*(*uintptr)(nativePtr(phwnd)) = site.hwndHost
				return sOK
			}),
			ContextSensitiveHelp: retNotImpl1,
			CanInPlaceActivate:   retOK,
			OnInPlaceActivate:    retOK,
			OnUIActivate:         retOK,
			GetWindowContext: syscall.NewCallback(func(this, ppFrame, ppDoc, lprcPos, lprcClip, lpFrameInfo uintptr) uintptr {
				site := siteFromOffset(this, 8)
				if ppFrame != 0 {
					*(*uintptr)(nativePtr(ppFrame)) = uintptr(unsafe.Pointer(site)) + 16
					atomic.AddInt32(&site.refCount, 1)
				}
				if ppDoc != 0 {
					*(*uintptr)(nativePtr(ppDoc)) = 0
				}
				var rc rect
				procGetClientRect.Call(site.hwndHost, uintptr(unsafe.Pointer(&rc)))
				if v, ok := gHosts.Load(site.hostID); ok {
					if h := v.(*Host); h != nil {
						if h.scaleHealing {
							rc = rect{Left: 0, Top: 0, Right: int32(h.designW), Bottom: int32(h.designH)}
						} else if h.proportionalScale && h.hasObjRect {
							rc = h.lastObjRect
						}
					}
				}
				if lprcPos != 0 {
					*(*rect)(nativePtr(lprcPos)) = rc
				}
				if lprcClip != 0 {
					*(*rect)(nativePtr(lprcClip)) = rc
				}
				if lpFrameInfo != 0 {
					fi := (*oleInPlaceFrameInfo)(nativePtr(lpFrameInfo))
					fi.Cb = uint32(unsafe.Sizeof(*fi))
					fi.FMDIApp = 0
					fi.HwndFrame = site.hwndHost
					fi.HAccel = 0
					fi.CAccelEntries = 0
				}
				return sOK
			}),
			Scroll:              retNotImpl1,
			OnUIDeactivate:      retOK1,
			OnInPlaceDeactivate: retOK,
			DiscardUndoState:    retOK,
			DeactivateAndUndo:   retOK,
			OnPosRectChange:     retOK1,
		}

		// Offset 16: IOleInPlaceFrame
		gVtInPlaceFrame = vtblInPlaceFrame{
			QueryInterface: syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
				return siteQI(siteFromOffset(this, 16), riid, ppv)
			}),
			AddRef:  syscall.NewCallback(func(this uintptr) uintptr { return siteAddRef(siteFromOffset(this, 16)) }),
			Release: syscall.NewCallback(func(this uintptr) uintptr { return siteRelease(siteFromOffset(this, 16)) }),
			GetWindow: syscall.NewCallback(func(this, phwnd uintptr) uintptr {
				if phwnd == 0 {
					return ePointer
				}
				site := siteFromOffset(this, 16)
				*(*uintptr)(nativePtr(phwnd)) = site.hwndHost
				return sOK
			}),
			ContextSensitiveHelp: retNotImpl1,
			GetBorder: syscall.NewCallback(func(this, lpRect uintptr) uintptr {
				if lpRect == 0 {
					return ePointer
				}
				site := siteFromOffset(this, 16)
				procGetClientRect.Call(site.hwndHost, lpRect)
				return sOK
			}),
			RequestBorderSpace: syscall.NewCallback(func(this, pbw uintptr) uintptr { return inplaceENoToolSpace }),
			SetBorderSpace:     retOK1,
			SetActiveObject: syscall.NewCallback(func(this, pActive, pszObjName uintptr) uintptr {
				site := siteFromOffset(this, 16)
				if site.activeObj != 0 {
					comRelease(site.activeObj)
					site.activeObj = 0
				}
				if pActive != 0 {
					site.activeObj = pActive
					comAddRef(pActive)
				}
				return sOK
			}),
			InsertMenus:          retNotImpl2,
			SetMenu:              retOK3,
			RemoveMenus:          retNotImpl1,
			SetStatusText:        retOK1,
			EnableModeless:       retOK1,
			TranslateAccelerator: retFalse2,
		}

		// Offset 24: IDispatch (_IShockwaveFlashEvents)
		gVtDispatch = vtblDispatch{
			QueryInterface: syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
				return siteQI(siteFromOffset(this, 24), riid, ppv)
			}),
			AddRef:  syscall.NewCallback(func(this uintptr) uintptr { return siteAddRef(siteFromOffset(this, 24)) }),
			Release: syscall.NewCallback(func(this uintptr) uintptr { return siteRelease(siteFromOffset(this, 24)) }),
			GetTypeInfoCount: syscall.NewCallback(func(this, pctinfo uintptr) uintptr {
				if pctinfo != 0 {
					*(*uint32)(nativePtr(pctinfo)) = 0
				}
				return sOK
			}),
			GetTypeInfo:   retNotImpl3,
			GetIDsOfNames: retNotImpl5,
			Invoke: syscall.NewCallback(func(this, dispID, riid, lcid, wFlags, pDispParams, pVarResult, pExcepInfo, puArgErr uintptr) uintptr {
				site := siteFromOffset(this, 24)
				if v, ok := gHosts.Load(site.hostID); ok {
					h := v.(*Host)
					if pDispParams != 0 {
						dp := (*dispParams)(nativePtr(pDispParams))
						did := int32(dispID)
						if dp.CArgs > 0 && dp.Rgvarg != 0 {
							args := unsafe.Slice((*variant64)(nativePtr(dp.Rgvarg)), int(dp.CArgs))
							switch did {
							case -609: // OnReadyStateChange(long newState)
								state := int32(args[0].Val)
								if state >= 3 && h.proportionalScale {
									h.checkScaleGuardOnUI()
									h.scheduleScaleCheckAsync()
								}
								if h.onEvent != nil {
									h.onEvent(h, Event{Type: EventReadyState, Arg1: fmt.Sprintf("%d", state)})
								}
							case 1958: // OnProgress(long percentDone)
								h.scheduleScaleCheckAsync()
								if h.onEvent != nil {
									h.onEvent(h, Event{Type: EventProgress, Arg1: fmt.Sprintf("%d", int32(args[0].Val))})
								}
							case 150: // FSCommand(BSTR command, BSTR args)
								h.scheduleScaleCheckAsync()
								if h.onEvent != nil && dp.CArgs >= 2 {
									cmd := ""
									arg := ""
									if args[1].VT == vtBSTR {
										cmd = fromBSTR(args[1].Val)
									}
									if args[0].VT == vtBSTR {
										arg = fromBSTR(args[0].Val)
									}
									h.onEvent(h, Event{Type: EventFSCommand, Arg1: cmd, Arg2: arg})
								}
							case 197: // FlashCall(BSTR request)
								h.scheduleScaleCheckAsync()
								if h.onEvent != nil {
									req := ""
									if args[0].VT == vtBSTR {
										req = fromBSTR(args[0].Val)
									}
									h.onEvent(h, Event{Type: EventFlashCall, Arg1: req})
								}
							}
						}
					}
				}
				if pVarResult != 0 {
					procVariantInit.Call(pVarResult)
				}
				return sOK
			}),
		}

		gWndProcCB = syscall.NewCallback(flashHostWndProc)
	})
}

// EnablePerMonitorDPIv2 enables Per-Monitor DPI Awareness v2 on the current process
// so Windows DWM does not blur-stretch the Flash canvas or WebView2 workbench on HiDPI displays.
// Call once early during process startup before creating any windows.
func EnablePerMonitorDPIv2() bool {
	if procSetProcessDpiAwarenessContext.Find() == nil {
		r, _, _ := procSetProcessDpiAwarenessContext.Call(dpiContextPerMonitorV2)
		if r != 0 {
			return true
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		r, _, _ := procSetProcessDPIAware.Call()
		return r != 0
	}
	return false
}

func gcdInt(a, b int) int {
	if a < 0 {
		a = -a
	}
	if b < 0 {
		b = -b
	}
	for b != 0 {
		a, b = b, a%b
	}
	if a == 0 {
		return 1
	}
	return a
}

// FitExactAspect returns the largest pixel-exact (w, h) <= (availW, availH) that strictly satisfies
// w*designH == h*designW (for 1000x600 -> exact multiples of 5x3), guaranteeing ZERO black bars.
func FitExactAspect(availW, availH, designW, designH int) (w, h int) {
	if availW <= 0 || availH <= 0 {
		return 0, 0
	}
	if designW <= 0 || designH <= 0 {
		return availW, availH
	}
	g := gcdInt(designW, designH)
	rw := designW / g // 5 for 1000x600
	rh := designH / g // 3 for 1000x600
	kw := availW / rw
	kh := availH / rh
	k := kw
	if kh < k {
		k = kh
	}
	if k < 1 {
		k = 1
	}
	return k * rw, k * rh
}

// ComputeProportionalRect computes the largest pixel-exact centered rectangle inside (clientW x clientH)
// that strictly preserves designW:designH aspect ratio (5:3 for 1000x600).
func ComputeProportionalRect(clientW, clientH, designW, designH int) (left, top, right, bottom int) {
	stageW, stageH := FitExactAspect(clientW, clientH, designW, designH)
	if stageW <= 0 || stageH <= 0 {
		return 0, 0, 0, 0
	}
	left = (clientW - stageW) / 2
	top = (clientH - stageH) / 2
	return left, top, left + stageW, top + stageH
}

func getMonitorWorkArea(hwnd uintptr) (rect, bool) {
	var hMon uintptr
	if hwnd != 0 {
		hMon, _, _ = procMonitorFromWindow.Call(hwnd, monitorDefaultNear)
	}
	if hMon == 0 {
		// Primary monitor at (0,0)
		hMon, _, _ = procMonitorFromPoint.Call(0, monitorDefaultPrim)
	}
	if hMon == 0 {
		return rect{}, false
	}
	var mi monitorInfo
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	ok, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
	if ok == 0 {
		return rect{}, false
	}
	return mi.RcWork, true
}

func getWindowDPI(hwnd uintptr) uint32 {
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

func adjustRectForDPI(rc *rect, style, exStyle uintptr, dpi uint32) {
	if dpi >= 48 && procAdjustWindowRectExForDpi.Find() == nil {
		procAdjustWindowRectExForDpi.Call(uintptr(unsafe.Pointer(rc)), style, 0, exStyle, uintptr(dpi))
		return
	}
	procAdjustWindowRectEx.Call(uintptr(unsafe.Pointer(rc)), style, 0, exStyle)
}

func nonClientChromeSizeForDPI(style, exStyle uintptr, dpi uint32) (ncW, ncH int32) {
	var rc rect
	adjustRectForDPI(&rc, style, exStyle, dpi)
	return rc.Right - rc.Left, rc.Bottom - rc.Top
}

// ComputePresetPhysicalSize converts a logical-DPI ScalePreset (standard/medium/large) into exact 5:3 physical pixels
// for a given monitor DPI and available client work-area bounds (maxCW, maxCH), ensuring zero black bars.
func ComputePresetPhysicalSize(preset ScalePreset, dpi uint32, maxCW, maxCH, designW, designH int) (w, h int) {
	lw, lh, ok := PresetLogicalSize(preset)
	if !ok {
		lw, lh = designW, designH
	}
	if dpi < 48 {
		dpi = 96
	}
	rawW := int(math.Round(float64(lw) * float64(dpi) / 96.0))
	rawH := int(math.Round(float64(lh) * float64(dpi) / 96.0))
	w, h = FitExactAspect(rawW, rawH, designW, designH)
	if maxCW > 0 && maxCH > 0 {
		fitW, fitH := FitExactAspect(maxCW, maxCH, designW, designH)
		if w > fitW || h > fitH {
			w, h = fitW, fitH
		}
	}
	return w, h
}

func clampClientToWorkArea(hwnd, style, exStyle uintptr, reqW, reqH, designW, designH int, dpi uint32) (w, h int) {
	if reqW <= 0 {
		reqW = designW
	}
	if reqH <= 0 {
		reqH = designH
	}
	w, h = FitExactAspect(reqW, reqH, designW, designH)
	if work, ok := getMonitorWorkArea(hwnd); ok {
		ncW, ncH := nonClientChromeSizeForDPI(style, exStyle, dpi)
		maxCW := int(work.Right-work.Left) - int(ncW)
		maxCH := int(work.Bottom-work.Top) - int(ncH)
		if maxCW > 0 && maxCH > 0 {
			fitW, fitH := FitExactAspect(maxCW, maxCH, designW, designH)
			if w > fitW || h > fitH {
				w, h = fitW, fitH
			}
		}
	}
	return w, h
}

type Host struct {
	id           uintptr
	hwnd         uintptr
	hwndAtomic   atomic.Uintptr
	parent       uintptr
	ownerHWND    uintptr
	focusLog     focusTrace
	ocxMu        sync.Mutex
	hOcx         uintptr
	uiThreadID   atomic.Uint32
	oleObj       uintptr
	inPlace      uintptr
	flash        uintptr
	connPt       uintptr
	cookie       uint32
	site         *comSiteNative
	onEvent         func(h *Host, ev Event)
	onSyncLayout    func()
	inSyncLayout    bool
	syncLayoutDirty bool
	closed          chan struct{}

	designW              int
	designH              int
	preset               ScalePreset
	proportionalScale    bool
	stageRefLocked       atomic.Bool
	borderlessPopup      bool
	offscreen            bool
	hiddenOwned          bool
	parkedBackground     bool
	resizedWhileHidden   bool
	dwmCloaked           bool
	scaleHealCloaked     bool
	interactiveCloaked   bool
	interactiveCloakAtom atomic.Bool
	scaleGuardActive     bool
	scaleGuardIntervalMs uint32
	guardFastUntil       time.Time
	scaleHealing         bool
	scaleHealTicks       int
	scaleHealStartedAt   time.Time
	hiddenScaleTick      uint32
	salignCleared             bool
	prePaintScaleGuarding     bool
	prePaintClearSAlignPending bool
	hasObjRect                 bool
	lastObjRect                rect
	lastStageRect              rect
	cachedChildHWND            uintptr
	subclassedChildHWND        uintptr
	stageMu                    sync.RWMutex
	scaleCheckPosted     atomic.Bool
	trimFastGuardPending atomic.Bool
	paintFlushTimerArmed atomic.Bool
	paintWake            paintWake
	hiddenWait           hiddenFrameWait
	movieSettled         atomic.Bool
	bgSync               atomic.Bool
	paintHidden          atomic.Bool
	bgCapturePaintCap    atomic.Bool
	scaleHealingAtomic   atomic.Bool
	lastScaleModeAtomic  atomic.Int32
	hotkeyGuides          atomic.Uint32
	hotkeySpeed           atomic.Uint32
	hotkeyPrevTab         atomic.Uint32
	hotkeyNextTab         atomic.Uint32
	hotkeyPowerTable      atomic.Uint32
	hotkeySpeedPresetMask atomic.Uint32
	inputFilter           *inputFilterEngine

	// Persistent zero-allocation BGRA capture surface for real-time GPU upscaling
	capDC   uintptr
	capBmp  uintptr
	capOld  uintptr
	capBits uintptr
	capW    int
	capH    int

	oleInit           bool
	quitPosted        bool
	regOverrideActive bool
	hVolatileKey      uintptr
}

func (h *Host) scheduleScaleCheckAsync() {
	if h != nil && h.proportionalScale {
		h.postScaleCheck()
	}
}

// Worker requests may arrive before the first foreground layout enables
// proportional scaling. Only the UI thread may inspect that layout state.
func (h *Host) postScaleCheck() {
	hwnd := h.hwndAtomic.Load()
	if hwnd == 0 {
		return
	}
	if h.scaleCheckPosted.CompareAndSwap(false, true) {
		r, _, _ := procPostMessageW.Call(hwnd, wmDDTCheckScale, 0, 0)
		if r == 0 {
			h.scaleCheckPosted.Store(false)
		}
	}
}

func (h *Host) extendFastScaleGuardOnUI(d time.Duration) {
	until := time.Now().Add(d)
	if until.After(h.guardFastUntil) {
		h.guardFastUntil = until
	}
}

func (h *Host) desiredScaleGuardIntervalMsOnUI() uint32 {
	if h.scaleHealing {
		if h.hiddenOwned {
			return scaleGuardHiddenIntervalMs
		}
		return scaleGuardFastIntervalMs
	}
	settled := h.movieSettled.Load()
	if h.hiddenOwned {
		if settled && h.paintHidden.Load() {
			// Settled zero-paint hidden background worker needs 0Hz ScaleGuard timer wakeups;
			// foreground/parked restoration always runs checkScaleGuardOnUI synchronously first.
			return 0
		}
		return scaleGuardHiddenIntervalMs
	}
	if time.Now().Before(h.guardFastUntil) {
		return scaleGuardFastIntervalMs
	}
	if settled {
		return scaleGuardSettledIntervalMs
	}
	return scaleGuardSteadyIntervalMs
}

func (h *Host) syncScaleGuardTimerOnUI() {
	if !h.proportionalScale || h.hwnd == 0 {
		if h.scaleGuardActive && h.hwnd != 0 {
			procKillTimer.Call(h.hwnd, timerIDScaleGuard)
		}
		h.scaleGuardActive = false
		h.scaleGuardIntervalMs = 0
		return
	}
	want := h.desiredScaleGuardIntervalMsOnUI()
	if want == 0 {
		if h.scaleGuardActive {
			procKillTimer.Call(h.hwnd, timerIDScaleGuard)
			h.scaleGuardActive = false
			h.scaleGuardIntervalMs = 0
		}
		return
	}
	if !h.scaleGuardActive || h.scaleGuardIntervalMs != want {
		procSetTimer.Call(h.hwnd, timerIDScaleGuard, uintptr(want), 0)
		h.scaleGuardActive = true
		h.scaleGuardIntervalMs = want
	}
}

func (h *Host) onPaintFlushTimerOnUI() {
	FlushPendingPaintOnUI()
	if !gPaintHasPending.Load() {
		h.paintFlushTimerArmed.Store(false)
		if h.hwnd != 0 {
			procKillTimer.Call(h.hwnd, timerIDPaintFlush)
		}
	}
}

func (h *Host) hasNonDesignObjRectOnUI() bool {
	if h.hasObjRect {
		return int(h.lastObjRect.Right-h.lastObjRect.Left) != h.designW ||
			int(h.lastObjRect.Bottom-h.lastObjRect.Top) != h.designH
	}
	if h.hwnd == 0 {
		return false
	}
	var rc rect
	procGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&rc)))
	return int(rc.Right-rc.Left) != h.designW || int(rc.Bottom-rc.Top) != h.designH
}

func (h *Host) computeScaleHealTimingOnUI() (tickMs uint32, minDur time.Duration) {
	tick := float64(scaleHealBaseTickMs)
	minDur = scaleHealMinDuration
	_, effRate := CurrentSpeedMultiplier()
	if effRate > 0 && effRate < 1.0 {
		clamped := effRate
		if clamped < 0.25 {
			clamped = 0.25
		}
		tick = math.Ceil(float64(scaleHealBaseTickMs) / clamped)
		if tick > scaleHealMaxTickMs {
			tick = scaleHealMaxTickMs
		}
		minDur = time.Duration(math.Ceil(float64(scaleHealMinDuration) / clamped))
	}
	return uint32(tick), minDur
}

func (h *Host) startScaleHealOnUI() {
	if h.hwnd == 0 || h.inPlace == 0 {
		return
	}
	// Cloak visible DirectNative popups BEFORE shrinking ObjectRects to 1000x600 so the 150ms
	// StageReferance NoScale reset never flashes a miniature 1000x600 top-left box on screen.
	if h.borderlessPopup && isWindowVisible(h.hwnd) && !h.hiddenOwned && !h.parkedBackground {
		h.setCloakedOnUI(true)
		h.scaleHealCloaked = true
	}
	h.scaleHealing = true
	h.scaleHealingAtomic.Store(true)
	h.scaleHealTicks = 0
	h.scaleHealStartedAt = time.Now()
	h.salignCleared = false
	h.extendFastScaleGuardOnUI(scaleGuardPostHealWindow)
	h.syncScaleGuardTimerOnUI()

	designRC := rect{Left: 0, Top: 0, Right: int32(h.designW), Bottom: int32(h.designH)}
	h.lastObjRect = designRC
	h.hasObjRect = true
	h.stageMu.Lock()
	h.lastStageRect = designRC
	h.stageMu.Unlock()
	comCall(h.inPlace, 7, uintptr(unsafe.Pointer(&designRC)), uintptr(unsafe.Pointer(&designRC)))

	tickMs, _ := h.computeScaleHealTimingOnUI()
	procSetTimer.Call(h.hwnd, timerIDScaleHeal, uintptr(tickMs), 0)
}

func (h *Host) stepScaleHealOnUI() {
	if !h.scaleHealing {
		if h.hwnd != 0 {
			procKillTimer.Call(h.hwnd, timerIDScaleHeal)
		}
		if h.scaleHealCloaked {
			h.scaleHealCloaked = false
			if !h.interactiveCloaked {
				h.setCloakedOnUI(false)
			}
		}
		return
	}
	if !h.proportionalScale || h.flash == 0 || h.hwnd == 0 {
		h.finishScaleHealOnUI()
		return
	}
	// Pause tick countdown while hidden as a background session so Direct surfaces that throttle
	// hidden frames still run real 1000x600 RESIZE/EXIT_FRAME ticks before expanding to ShowAll.
	if h.hiddenOwned {
		return
	}
	if h.inPlace != 0 && h.hasNonDesignObjRectOnUI() {
		designRC := rect{Left: 0, Top: 0, Right: int32(h.designW), Bottom: int32(h.designH)}
		h.lastObjRect = designRC
		h.hasObjRect = true
		comCall(h.inPlace, 7, uintptr(unsafe.Pointer(&designRC)), uintptr(unsafe.Pointer(&designRC)))
	}
	h.scaleHealTicks++
	_, minDur := h.computeScaleHealTimingOnUI()
	elapsed := time.Since(h.scaleHealStartedAt)
	if (h.scaleHealTicks >= scaleHealMinTicks && elapsed >= minDur) || elapsed >= 2*time.Second {
		h.finishScaleHealOnUI()
	}
}

func (h *Host) resizeFlashToClient() {
	h.resizeFlashToClientWithOpts(false)
}

func (h *Host) resizeFlashToClientWithOpts(forceSetRects bool) {
	if h.hwnd == 0 || h.inPlace == 0 || h.scaleHealing {
		return
	}
	h.installFlashRightClickBlockOnUI()
	var rc rect
	procGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&rc)))
	stageRC := rc
	if h.proportionalScale {
		l, t, r, b := ComputeProportionalRect(int(rc.Right-rc.Left), int(rc.Bottom-rc.Top), h.designW, h.designH)
		stageRC = rect{Left: int32(l), Top: int32(t), Right: int32(r), Bottom: int32(b)}
	}
	// Never expose a non-1000x600 ObjectRects to Flash while ScaleMode != ShowAll:
	//   - If Flash was in NoScale at 1000x600 (e.g. booted hidden in background), flip to ShowAll FIRST.
	//   - If Flash flipped to NoScale while ObjectRects was already != 1000x600, run Phase 1 heal first.
	scaleFixed := false
	if h.proportionalScale && h.flash != 0 {
		mode, hr := h.getScaleModeOnUI()
		if hrSucceeded(hr) && mode == ScaleModeNoScale {
			if h.hasNonDesignObjRectOnUI() && !h.stageRefLocked.Load() {
				h.startScaleHealOnUI()
				return
			}
			comCall(h.flash, 14, uintptr(ScaleModeShowAll)) // put_ScaleMode(0 = ShowAll)
			h.putBSTRProp(49, "ShowAll")                    // put_Scale("ShowAll")
			h.putBSTRProp(43, "")                           // put_SAlign("") — always clear because AS Stage.align="TL" is invisible to get_SAlign
			h.salignCleared = true
			scaleFixed = true
		} else {
			if hrSucceeded(hr) && mode != ScaleModeShowAll {
				comCall(h.flash, 14, uintptr(ScaleModeShowAll))
				h.putBSTRProp(49, "ShowAll")
				h.putBSTRProp(43, "")
				h.salignCleared = true
				scaleFixed = true
			} else if !h.salignCleared || !h.movieSettled.Load() {
				if salign, _ := h.getBSTRProp(42); salign != "" {
					h.putBSTRProp(43, "")
					scaleFixed = true
				}
				h.salignCleared = true
			}
		}
	}
	rectChanged := !h.hasObjRect || stageRC != h.lastObjRect
	h.lastObjRect = stageRC
	h.hasObjRect = true
	h.stageMu.Lock()
	h.lastStageRect = stageRC
	h.stageMu.Unlock()
	if rectChanged || scaleFixed || forceSetRects {
		comCall(h.inPlace, 7, uintptr(unsafe.Pointer(&stageRC)), uintptr(unsafe.Pointer(&stageRC))) // SetObjectRects
	}
	if h.proportionalScale && stageRC != rc && rectChanged {
		procInvalidateRect.Call(h.hwnd, 0, 1)
	}
}

func (h *Host) getBSTRProp(slot int) (string, uintptr) {
	if h.flash == 0 {
		return "", ePointer
	}
	var b uintptr
	hr := comCall(h.flash, slot, uintptr(unsafe.Pointer(&b)))
	if !hrSucceeded(hr) {
		return "", hr
	}
	defer freeBSTR(b)
	return fromBSTR(b), hr
}

func (h *Host) getScaleModeOnUI() (int32, uintptr) {
	if h.flash == 0 {
		return -1, ePointer
	}
	var mode int32
	hr := comCall1(h.flash, 13, uintptr(unsafe.Pointer(&mode))) // get_ScaleMode
	if hrSucceeded(hr) {
		h.lastScaleModeAtomic.Store(mode)
	}
	return mode, hr
}

// SetStageRefLocked updates whether DDT_Loading.swf's StageReferance is patched to stay
// locked at DesignWidth x DesignHeight (allowing in-place 0.1ms ShowAll restore without 150ms cloak).
func (h *Host) SetStageRefLocked(locked bool) {
	if h == nil {
		return
	}
	h.stageRefLocked.Store(locked)
}

// checkScaleGuardOnUI guards proportional ShowAll scaling and runs a stall-proof two-phase self-healing reset
// whenever the SWF (Loading.swf / 2.png / StageReferance) switches back to NoScale while ObjectRects != 1000x600:
//   Phase 1: Set ObjectRects to exact DesignWidth x DesignHeight (1000x600) while still in NoScale across
//            >=4 distinct idle message-pump ticks (and speed-adjusted minimum duration) so Event.RESIZE &
//            EXIT_FRAME reliably reset StageReferance.stageWidth/stageHeight back to 1000x600 even across XML stalls.
//   Phase 2: Switch to ShowAll + clear SAlign("") + expand ObjectRects to full strict 5:3 client rect.
func (h *Host) checkScaleGuardOnUI() {
	if h.trimFastGuardPending.Swap(false) {
		capUntil := time.Now().Add(scaleGuardPostSettleWindow)
		if h.guardFastUntil.After(capUntil) && !h.scaleHealing {
			h.guardFastUntil = capUntil
		}
		if h.hiddenOwned && !isWindowVisible(h.hwnd) && !h.parkedBackground && h.movieSettled.Load() {
			h.SetPaintHidden(true)
		}
	}
	FlushPendingPaintOnUI()
	if h.proportionalScale {
		h.syncScaleGuardTimerOnUI()
	}
	if !h.proportionalScale || h.flash == 0 || h.scaleHealing {
		return
	}
	mode, hr := h.getScaleModeOnUI()
	if hrSucceeded(hr) && mode == ScaleModeNoScale && h.inPlace != 0 && h.hwnd != 0 {
		h.salignCleared = false
		if h.hasNonDesignObjRectOnUI() && !h.stageRefLocked.Load() {
			h.startScaleHealOnUI()
			return
		}
	}

	changed := false
	if hrSucceeded(hr) && mode != ScaleModeShowAll {
		comCall(h.flash, 14, uintptr(ScaleModeShowAll)) // put_ScaleMode(0 = ShowAll)
		h.putBSTRProp(49, "ShowAll")                    // put_Scale("ShowAll")
		h.putBSTRProp(43, "")                           // always reset AS Stage.align ("TL" -> "")
		h.salignCleared = true
		changed = true
	} else if !h.salignCleared || !h.movieSettled.Load() {
		if salign, _ := h.getBSTRProp(42); salign != "" { // get_SAlign
			h.putBSTRProp(43, "") // put_SAlign("")
			changed = true
		}
		h.salignCleared = true
	}
	if changed {
		needResize := !h.hasObjRect
		if !needResize && h.hwnd != 0 {
			var rc rect
			procGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&rc)))
			l, t, r, b := ComputeProportionalRect(int(rc.Right-rc.Left), int(rc.Bottom-rc.Top), h.designW, h.designH)
			stageRC := rect{Left: int32(l), Top: int32(t), Right: int32(r), Bottom: int32(b)}
			needResize = stageRC != h.lastObjRect
		}
		if needResize {
			h.resizeFlashToClient()
		}
	}
}

func (h *Host) finishScaleHealOnUI() {
	if h.hwnd != 0 {
		procKillTimer.Call(h.hwnd, timerIDScaleHeal)
	}
	h.scaleHealing = false
	defer h.scaleHealingAtomic.Store(false)
	h.scaleHealTicks = 0
	wasCloaked := h.scaleHealCloaked
	h.scaleHealCloaked = false
	if !h.proportionalScale || h.flash == 0 {
		if wasCloaked && !h.interactiveCloaked {
			h.setCloakedOnUI(false)
		}
		return
	}
	h.bounceShowAllOnUI()
	if wasCloaked && !h.interactiveCloaked {
		h.syncRedrawVisibleOnUI()
		h.setCloakedOnUI(false)
	}
}

func (h *Host) putBSTRProp(slot int, val string) uintptr {
	b := toBSTR(val)
	defer freeBSTR(b)
	return comCall(h.flash, slot, b)
}

func (h *Host) runOnUI(fn func()) bool {
	hwnd := h.hwndAtomic.Load()
	if hwnd == 0 {
		hwnd = h.hwnd
	}
	if hwnd == 0 {
		return false
	}
	if uiTID := h.uiThreadID.Load(); uiTID != 0 {
		if curTID, _, _ := procGetCurrentThreadId.Call(); uint32(curTID) == uiTID {
			fn()
			return true
		}
	}
	id := gUICallID.Add(1)
	gUICalls.Store(id, fn)
	defer gUICalls.Delete(id)
	r, _, _ := procSendMessageW.Call(hwnd, wmDDTRunUI, id, 0)
	return r == 1
}

func (h *Host) applyPresetOnUI(preset ScalePreset, dpi uint32) {
	if h.hwnd == 0 {
		return
	}
	h.preset = preset
	if preset == PresetMaximized {
		if h.parent == 0 {
			procShowWindow.Call(h.hwnd, swMaximize)
		}
		h.checkScaleGuardOnUI()
		h.resizeFlashToClient()
		return
	}
	if h.parent != 0 {
		h.checkScaleGuardOnUI()
		h.resizeFlashToClient()
		return
	}
	if zoomed, _, _ := procIsZoomed.Call(h.hwnd); zoomed != 0 {
		procShowWindow.Call(h.hwnd, swRestore)
	}
	if dpi < 48 {
		dpi = getWindowDPI(h.hwnd)
	}
	style, _, _ := procGetWindowLongW.Call(h.hwnd, gwlStyle)
	exStyle, _, _ := procGetWindowLongW.Call(h.hwnd, gwlExStyle)
	maxCW, maxCH := 0, 0
	if work, ok := getMonitorWorkArea(h.hwnd); ok {
		ncW, ncH := nonClientChromeSizeForDPI(style, exStyle, dpi)
		maxCW = int(work.Right-work.Left) - int(ncW)
		maxCH = int(work.Bottom-work.Top) - int(ncH)
	}
	w, ht := ComputePresetPhysicalSize(preset, dpi, maxCW, maxCH, h.designW, h.designH)
	rc := rect{Right: int32(w), Bottom: int32(ht)}
	adjustRectForDPI(&rc, style, exStyle, dpi)
	procSetWindowPos.Call(h.hwnd, 0, 0, 0, uintptr(rc.Right-rc.Left), uintptr(rc.Bottom-rc.Top),
		swpNoMove|swpNoZOrder|swpNoActivate)
	h.checkScaleGuardOnUI()
	h.resizeFlashToClient()
}

func flashHostWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	var h *Host
	if v, ok := gHwndHost.Load(hwnd); ok {
		h = v.(*Host)
	}

	switch msg {
	case wmDpiChanged:
		if h != nil && h.parent == 0 && h.preset != "" && h.preset != PresetMaximized {
			newDPI := uint32(wParam & 0xFFFF)
			if zoomed, _, _ := procIsZoomed.Call(hwnd); zoomed == 0 {
				h.applyPresetOnUI(h.preset, newDPI)
				return 0
			}
		}

	case wmEraseBkgnd:
		if h != nil && h.borderlessPopup && h.hasObjRect && !h.scaleHealing {
			return 1
		}

	case wmSize:
		if h != nil {
			if h.proportionalScale {
				h.checkScaleGuardOnUI()
			}
			h.resizeFlashToClient()
		}
		return 0

	case wmActivate:
		r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
		if h != nil {
			if (wParam & 0xFFFF) != 0 {
				if !h.hiddenOwned && !h.parkedBackground && !h.offscreen {
					if h.ownerHWND != 0 {
						procPostMessageW.Call(h.ownerHWND, WmShellWorkerActivated, h.hwnd, 0)
					}
					h.uiActivateAndFocusChildOnUI()
				}
			} else {
				h.onWindowDeactivatedOnUI()
			}
			h.traceFocusOnUI(wmActivate, wParam&0xffff != 0, lParam)
		}
		return r

	case wmSetFocus:
		if h != nil && !h.hiddenOwned && !h.parkedBackground && !h.offscreen {
			h.uiActivateAndFocusChildOnUI()
			return 0
		}

	case wmSysCommandFH:
		if (wParam & 0xFFF0) == scKeyMenuFH {
			return 0
		}

	case wmTimer:
		if h != nil {
			switch wParam {
			case timerIDScaleGuard:
				h.checkScaleGuardOnUI()
				return 0
			case timerIDScaleHeal:
				h.stepScaleHealOnUI()
				return 0
			case timerIDInputHold:
				h.tickInputHoldTimerOnUI()
				return 0
			case timerIDPaintFlush:
				h.onPaintFlushTimerOnUI()
				return 0
			}
		}

	case wmDDTPaintDue:
		if h != nil {
			h.onPaintWakeOnUI()
		}
		return 0

	case wmDDTCheckScale:
		if h != nil {
			h.scaleCheckPosted.Store(false)
			h.checkScaleGuardOnUI()
		}
		return 0

	case wmDDTRunUI:
		if v, ok := gUICalls.LoadAndDelete(wParam); ok {
			v.(func())()
			return 1
		}
		return 0

	case WmHostSyncLayout:
		if h != nil {
			// Note: Win32 PeekMessageW always retrieves WM_QUIT regardless of filter range; re-post if seen.
			var dup msgStruct
			for {
				r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&dup)), hwnd, WmHostSyncLayout, WmHostSyncLayout, pmRemoveFH)
				if r == 0 {
					break
				}
				if dup.Message == wmQuitFH {
					procPostQuitMessage.Call(dup.WParam)
					break
				}
			}
			// Guard against COM/ActiveX re-entrant message pumping inside onSyncLayout: if a nested pump
			// dequeues a newer WmHostSyncLayout mid-call, mark dirty and replay cleanly after the outer pass
			// finishes so stale outer stack coordinates can never overwrite newer inner geometry!
			if h.inSyncLayout {
				h.syncLayoutDirty = true
				return 0
			}
			h.inSyncLayout = true
			for {
				h.syncLayoutDirty = false
				if h.onSyncLayout != nil {
					h.onSyncLayout()
				}
				if !h.syncLayoutDirty || h.quitPosted || h.hwnd == 0 {
					break
				}
			}
			h.inSyncLayout = false
		}
		return 0

	case WmHostActivateFocus:
		if h != nil {
			h.noteFocusRequestOnUI("activate", 0, 0)
			h.activateForegroundAndFocusOnUI()
		}
		return 0

	case WmHostYieldForeground:
		if h != nil {
			h.yieldForegroundOnUI(uint32(wParam), lParam)
		}
		return 0

	case wmDDTClose:
		// Hide the host window immediately before exiting the message loop so ActiveX
		// InPlaceDeactivate / IOleObject::Close never exposes an empty black frame on screen.
		procShowWindow.Call(hwnd, swHide)
		if h == nil || !h.quitPosted {
			if h != nil {
				h.quitPosted = true
			}
			procPostQuitMessage.Call(0)
		}
		return 0

	case wmContextMenu, wmRButtonDown, wmRButtonUp, wmRButtonDblClk:
		return 0

	case wmClose:
		if h != nil && h.ownerHWND != 0 {
			procPostMessageW.Call(h.ownerHWND, wmClose, 0, 0)
			return 0
		}
		procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		if h != nil {
			h.paintWake.close()
			h.hiddenWait.close()
			if h.scaleGuardActive {
				procKillTimer.Call(hwnd, timerIDScaleGuard)
				h.scaleGuardActive = false
				h.scaleGuardIntervalMs = 0
			}
			if h.scaleHealing {
				procKillTimer.Call(hwnd, timerIDScaleHeal)
				h.scaleHealing = false
				h.scaleHealingAtomic.Store(false)
				h.scaleHealTicks = 0
			}
			if h.paintFlushTimerArmed.Swap(false) {
				procKillTimer.Call(hwnd, timerIDPaintFlush)
			}
			if h.onEvent != nil {
				h.onEvent(h, Event{Type: EventClosed})
			}
		}
		if h == nil || !h.quitPosted {
			if h != nil {
				h.quitPosted = true
			}
			procPostQuitMessage.Call(0)
		}
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}

func setProcessAudioMuted(muted bool) int {
	// 1. WinMM per-process volume fallback
	vol := uintptr(0xFFFFFFFF)
	if muted {
		vol = 0
	}
	procWaveOutSetVolume.Call(0, vol)

	// 2. WASAPI per-process audio session mute
	var pEnum uintptr
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&pEnum)),
	)
	if !hrSucceeded(hr) || pEnum == 0 {
		return 0
	}
	defer comRelease(pEnum)

	var pDevice uintptr
	if !hrSucceeded(comCall(pEnum, 4, 0, 1, uintptr(unsafe.Pointer(&pDevice)))) || pDevice == 0 {
		return 0
	}
	defer comRelease(pDevice)

	var pMgr uintptr
	if !hrSucceeded(comCall(pDevice, 3, uintptr(unsafe.Pointer(&iidIAudioSessionManager2)), clsctxAll, 0, uintptr(unsafe.Pointer(&pMgr)))) || pMgr == 0 {
		return 0
	}
	defer comRelease(pMgr)

	var pSessEnum uintptr
	if !hrSucceeded(comCall(pMgr, 5, uintptr(unsafe.Pointer(&pSessEnum)))) || pSessEnum == 0 {
		return 0
	}
	defer comRelease(pSessEnum)

	var count int32
	comCall(pSessEnum, 3, uintptr(unsafe.Pointer(&count)))
	myPID, _, _ := procGetCurrentProcessId.Call()
	updated := 0
	muteFlag := uintptr(0)
	if muted {
		muteFlag = 1
	}

	for i := int32(0); i < count; i++ {
		var pCtrl uintptr
		if !hrSucceeded(comCall(pSessEnum, 4, uintptr(i), uintptr(unsafe.Pointer(&pCtrl)))) || pCtrl == 0 {
			continue
		}
		var pCtrl2 uintptr
		if hrSucceeded(comCall(pCtrl, 0, uintptr(unsafe.Pointer(&iidIAudioSessionControl2)), uintptr(unsafe.Pointer(&pCtrl2)))) && pCtrl2 != 0 {
			var pid uint32
			if hrSucceeded(comCall(pCtrl2, 14, uintptr(unsafe.Pointer(&pid)))) && uintptr(pid) == myPID {
				var pVol uintptr
				if hrSucceeded(comCall(pCtrl, 0, uintptr(unsafe.Pointer(&iidISimpleAudioVolume)), uintptr(unsafe.Pointer(&pVol)))) && pVol != 0 {
					if hrSucceeded(comCall(pVol, 5, muteFlag, 0)) {
						updated++
					}
					comRelease(pVol)
				}
			}
			comRelease(pCtrl2)
		}
		comRelease(pCtrl)
	}
	return updated
}

func captureWindowRGBA(hwnd uintptr) (*image.RGBA, error) {
	var rc rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	w := int(rc.Right - rc.Left)
	h := int(rc.Bottom - rc.Top)
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("invalid client size %dx%d", w, h)
	}

	hdcWin, _, _ := procGetDC.Call(hwnd)
	if hdcWin == 0 {
		return nil, errors.New("GetDC failed")
	}
	defer procReleaseDC.Call(hwnd, hdcWin)

	hdcMem, _, _ := procCreateCompatibleDC.Call(hdcWin)
	if hdcMem == 0 {
		return nil, errors.New("CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(hdcMem)

	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = int32(w)
	bmi.BmiHeader.BiHeight = -int32(h)
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB

	var pvBits uintptr
	hBmp, _, _ := procCreateDIBSection.Call(hdcWin, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&pvBits)), 0, 0)
	if hBmp == 0 || pvBits == 0 {
		if hBmp != 0 {
			procDeleteObject.Call(hBmp)
		}
		return nil, errors.New("CreateDIBSection failed")
	}
	defer procDeleteObject.Call(hBmp)

	hOld, _, _ := procSelectObject.Call(hdcMem, hBmp)
	defer procSelectObject.Call(hdcMem, hOld)

	ok, _, _ := procPrintWindow.Call(hwnd, hdcMem, pwClientOnly|pwRenderFull)
	if ok == 0 {
		ok, _, _ = procBitBlt.Call(hdcMem, 0, 0, uintptr(w), uintptr(h), hdcWin, 0, 0, srcCopy)
		if ok == 0 {
			return nil, errors.New("PrintWindow and BitBlt both failed")
		}
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	src := unsafe.Slice((*byte)(nativePtr(pvBits)), w*h*4)
	for i := 0; i < w*h; i++ {
		img.Pix[i*4+0] = src[i*4+2] // R
		img.Pix[i*4+1] = src[i*4+1] // G
		img.Pix[i*4+2] = src[i*4+0] // B
		img.Pix[i*4+3] = 255        // A
	}
	return img, nil
}

const (
	volatileProbeSubkey  = `Software\DDTHubRegFreeProbe`
	flashHostWindowClass = "DDTHubFlashHostWindow"
)

// Start launches a dedicated Win32 STA thread, loads the local Flash OCX completely Reg-Free,
// creates the native host window, and activates the ShockwaveFlash control.
func Start(cfg Config) (*Host, error) {
	initCOMVTables()

	absOCX, err := filepath.Abs(cfg.OCXPath)
	if err != nil {
		return nil, fmt.Errorf("resolve ocx path: %w", err)
	}
	if _, err := os.Stat(absOCX); err != nil {
		return nil, fmt.Errorf("ocx not found at %s: %w", absOCX, err)
	}

	designW := cfg.DesignWidth
	if designW <= 0 {
		designW = DefaultDesignWidth
	}
	designH := cfg.DesignHeight
	if designH <= 0 {
		designH = DefaultDesignHeight
	}

	borderless := cfg.Offscreen || cfg.BorderlessPopup
	proportional := (cfg.ProportionalScale || cfg.Preset != "") && !borderless
	preset := cfg.Preset
	if borderless {
		preset = ""
	}

	h := &Host{
		id:                gHostSeq.Add(1),
		parent:            cfg.ParentHWND,
		ownerHWND:         cfg.OwnerHWND,
		onEvent:           cfg.OnEvent,
		closed:            make(chan struct{}),
		designW:           designW,
		designH:           designH,
		preset:            preset,
		proportionalScale: proportional,
		borderlessPopup:   cfg.BorderlessPopup,
		offscreen:         cfg.Offscreen,
		hiddenOwned:       cfg.StartHidden && cfg.BorderlessPopup,
		inputFilter:       newInputFilterEngine(),
	}
	h.lastScaleModeAtomic.Store(-1)
	h.stageRefLocked.Store(cfg.StageRefLocked)
	gHosts.Store(h.id, h)
	if gTotalHostCount.Add(1) == 1 {
		gSingleActiveHost.Store(h)
	} else {
		gSingleActiveHost.Store(nil)
	}

	initDone := make(chan error, 1)

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		var registeredUITID uint32
		if tid, _, _ := procGetCurrentThreadId.Call(); tid != 0 {
			registeredUITID = uint32(tid)
			h.uiThreadID.Store(registeredUITID)
			registerHostUIThread(registeredUITID)
		}
		defer close(h.closed)
		defer func() {
			if registeredUITID != 0 {
				unregisterHostUIThread(registeredUITID)
			}
			gHosts.Delete(h.id)
			if gSingleActiveHost.Load() == h {
				gSingleActiveHost.Store(nil)
			}
			gTotalHostCount.Add(-1)
		}()
		defer h.cleanupOnUIThread()

		if err := h.initOnUIThread(absOCX, cfg); err != nil {
			h.cleanupOnUIThread()
			initDone <- err
			return
		}
		initDone <- nil

		// Resolve Win32 message-loop function addresses once so the hot STA loop uses zero-alloc syscall.SyscallN.
		var fnGetMsg, fnPeekMsg, fnGetQS, fnTransMsg, fnDispMsg uintptr
		if procGetMessageW.Find() == nil {
			fnGetMsg = procGetMessageW.Addr()
		}
		if procPeekMessageW.Find() == nil {
			fnPeekMsg = procPeekMessageW.Addr()
		}
		if procGetQueueStatus.Find() == nil {
			fnGetQS = procGetQueueStatus.Addr()
		}
		if procTranslateMessage.Find() == nil {
			fnTransMsg = procTranslateMessage.Addr()
		}
		if procDispatchMessageW.Find() == nil {
			fnDispMsg = procDispatchMessageW.Addr()
		}

		var m msgStruct
		for {
			// Input-priority dequeue during speedup (>1.2x, covering 1.5x/2x/5x+): Win32 GetMessage prioritizes
			// Posted messages (Flash frame ticks) ahead of hardware keyboard/mouse input (QS_INPUT). Pulling queued
			// keyboard/mouse messages first keeps clicks, aiming, and hotkeys 0ms-responsive under speedup.
			gotInput := false
			if currentEffRateAtomic() > paintThrottleRateThreshold && fnGetQS != 0 && fnPeekMsg != 0 {
				if qs, _, _ := syscall.SyscallN(fnGetQS, qsInputPriority); (qs & qsInputPriorityMask) != 0 {
					gUIInputPending.Store(true)
					if pr, _, _ := syscall.SyscallN(fnPeekMsg, uintptr(unsafe.Pointer(&m)), 0, wmKeyFirstFH, wmKeyLastFH, pmRemoveFH); pr != 0 {
						gotInput = true
						if gPerfTelemetryEnabled.Load() {
							gPerfInputPriorityHit.Add(1)
						}
					} else if pr, _, _ := syscall.SyscallN(fnPeekMsg, uintptr(unsafe.Pointer(&m)), 0, wmMouseFirstFH, wmMouseLastFH, pmRemoveFH); pr != 0 {
						gotInput = true
						if gPerfTelemetryEnabled.Load() {
							gPerfInputPriorityHit.Add(1)
						}
					}
					if !gotInput {
						gUIInputPending.Store(false)
					}
				} else if gUIInputPending.Load() {
					gUIInputPending.Store(false)
				}
			} else if gUIInputPending.Load() {
				gUIInputPending.Store(false)
			}
			// Prioritize and coalesce outer shell geometry sync (WmHostSyncLayout) ahead of queued 0x0401
			// Flash timer ticks during active window drag/resize so cloak/uncloak and geometry updates execute in 0ms.
			// Note: Win32 PeekMessageW always dequeues WM_QUIT regardless of filter min/max!
			if gotInput && m.Message == wmQuitFH {
				break
			}
			gotSyncLayout := false
			if !gotInput && fnPeekMsg != 0 && h.hwnd != 0 {
				if pr, _, _ := syscall.SyscallN(fnPeekMsg, uintptr(unsafe.Pointer(&m)), h.hwnd, WmHostSyncLayout, WmHostSyncLayout, pmRemoveFH); pr != 0 {
					if m.Message == wmQuitFH {
						break
					}
					var dup msgStruct
					quitSeen := false
					var quitCode uintptr
					for {
						r2, _, _ := syscall.SyscallN(fnPeekMsg, uintptr(unsafe.Pointer(&dup)), h.hwnd, WmHostSyncLayout, WmHostSyncLayout, pmRemoveFH)
						if r2 == 0 {
							break
						}
						if dup.Message == wmQuitFH {
							quitSeen = true
							quitCode = dup.WParam
							break
						}
					}
					if quitSeen {
						procPostQuitMessage.Call(quitCode)
					}
					gotSyncLayout = true
				}
			}
			if !gotInput && !gotSyncLayout {
				r, _, _ := syscall.SyscallN(fnGetMsg, uintptr(unsafe.Pointer(&m)), 0, 0, 0)
				if int32(r) <= 0 {
					break
				}
			}
			// Forward Ctrl+1..9 multi-account switch hotkeys and configured app shortcuts to main shell when DirectNative Flash has focus
			if (m.Message == wmKeyDownFH || m.Message == wmSysKeyDownFH) && h.ownerHWND != 0 {
				isRepeat := (m.LParam & (1 << 30)) != 0
				ctrlDown := isVKDownFH(vkControlFH)
				altDown := isVKDownFH(vkMenuFH)
				shiftDown := isVKDownFH(vkShiftFH)

				vk := uint32(m.WParam & 0xFFFF)
				if ctrlDown && !altDown && !shiftDown && m.WParam >= '1' && m.WParam <= '9' {
					if !isRepeat {
						idx := m.WParam - '1' + 1
						procAllowSetForegroundWindowFH.Call(asfwAnyFH)
						procPostMessageW.Call(h.ownerHWND, WmShellSwitchSession, idx, 0)
					}
					continue
				}
				if delta, ok := IsBuiltinCycleSessionKey(vk, ctrlDown, altDown, shiftDown); ok {
					if !isRepeat {
						dir := CycleSessionNext
						if delta < 0 {
							dir = CycleSessionPrev
						}
						procAllowSetForegroundWindowFH.Call(asfwAnyFH)
						procPostMessageW.Call(h.ownerHWND, WmShellCycleSession, dir, 0)
					}
					continue
				}
				if MatchPackedHotkey(h.hotkeySpeed.Load(), vk, ctrlDown, altDown, shiftDown) {
					if !isRepeat {
						procPostMessageW.Call(h.ownerHWND, WmShellHotkey, HotkeyActionToggleSpeed, 0)
					}
					continue
				}
				if MatchPackedHotkey(h.hotkeyGuides.Load(), vk, ctrlDown, altDown, shiftDown) {
					if !isRepeat {
						procPostMessageW.Call(h.ownerHWND, WmShellHotkey, HotkeyActionToggleGuides, 0)
					}
					continue
				}
				if MatchPackedHotkey(h.hotkeyPrevTab.Load(), vk, ctrlDown, altDown, shiftDown) {
					if !isRepeat {
						procAllowSetForegroundWindowFH.Call(asfwAnyFH)
						procPostMessageW.Call(h.ownerHWND, WmShellHotkey, HotkeyActionPrevSession, 0)
					}
					continue
				}
				if MatchPackedHotkey(h.hotkeyNextTab.Load(), vk, ctrlDown, altDown, shiftDown) {
					if !isRepeat {
						procAllowSetForegroundWindowFH.Call(asfwAnyFH)
						procPostMessageW.Call(h.ownerHWND, WmShellHotkey, HotkeyActionNextSession, 0)
					}
					continue
				}
				if MatchPackedHotkey(h.hotkeyPowerTable.Load(), vk, ctrlDown, altDown, shiftDown) {
					if !isRepeat {
						procPostMessageW.Call(h.ownerHWND, WmShellHotkey, HotkeyActionTogglePowerTable, 0)
					}
					continue
				}
				if slot, ok := MatchSpeedPresetHotkey(h.hotkeySpeedPresetMask.Load(), vk, ctrlDown, altDown, shiftDown); ok {
					if !isRepeat {
						procPostMessageW.Call(h.ownerHWND, WmShellHotkey, HotkeyActionSpeedPreset, uintptr(slot))
					}
					continue
				}
				if action, ok := MatchBuiltinBrowserHotkey(vk, ctrlDown, altDown, shiftDown); ok {
					if !isRepeat {
						procAllowSetForegroundWindowFH.Call(asfwAnyFH)
						procPostMessageW.Call(h.ownerHWND, WmShellHotkey, action, 0)
					}
					continue
				}
			}
			if h.filterMessageOnUI(&m) {
				continue
			}
			if gPerfTelemetryEnabled.Load() {
				tDisp := time.Now()
				paintBefore := gPerfPaintTotalNs.Load()
				if m.Message >= wmKeyFirstFH && m.Message <= wmKeyLastFH && h.site != nil && h.site.activeObj != 0 {
					if comCall1(h.site.activeObj, 5, uintptr(unsafe.Pointer(&m))) == sOK {
						paintDelta := int64(gPerfPaintTotalNs.Load() - paintBefore)
						elapsed := time.Since(tDisp)
						recordUIDispatchPerf(m.Message, elapsed.Nanoseconds(), paintDelta)
						if incidentCapture.enabled.Load() && incidentDispatchObserved(m.Message) {
							recordIncidentDispatch(m.Message, elapsed)
						}
						continue
					}
				}
				syscall.SyscallN(fnTransMsg, uintptr(unsafe.Pointer(&m)))
				syscall.SyscallN(fnDispMsg, uintptr(unsafe.Pointer(&m)))
				paintDelta := int64(gPerfPaintTotalNs.Load() - paintBefore)
				elapsed := time.Since(tDisp)
				recordUIDispatchPerf(m.Message, elapsed.Nanoseconds(), paintDelta)
				if incidentCapture.enabled.Load() && incidentDispatchObserved(m.Message) {
					recordIncidentDispatch(m.Message, elapsed)
				}
			} else {
				var tDisp time.Time
				if incidentCapture.enabled.Load() && incidentDispatchObserved(m.Message) {
					tDisp = time.Now()
				}
				if m.Message >= wmKeyFirstFH && m.Message <= wmKeyLastFH && h.site != nil && h.site.activeObj != 0 {
					if comCall1(h.site.activeObj, 5, uintptr(unsafe.Pointer(&m))) == sOK {
						if !tDisp.IsZero() {
							recordIncidentDispatch(m.Message, time.Since(tDisp))
						}
						continue
					}
				}
				syscall.SyscallN(fnTransMsg, uintptr(unsafe.Pointer(&m)))
				syscall.SyscallN(fnDispMsg, uintptr(unsafe.Pointer(&m)))
				if !tDisp.IsZero() {
					recordIncidentDispatch(m.Message, time.Since(tDisp))
				}
			}
			// During initial SWF boot/login or while hidden-owned (where ScaleGuard timer may be 0Hz when compacted),
			// catch Loading.swf / 2.png flipping Stage.scaleMode = "noScale" after Flash frame ticks (0x0401).
			// Once settled & hidden, sample every 8th 0x0401 tick to cut steady-state COM calls by 87.5%.
			if m.Message == 0x0401 && h.proportionalScale && !h.scaleHealing && h.flash != 0 && h.hwnd != 0 {
				if !h.movieSettled.Load() || (h.hiddenOwned && (h.hiddenScaleTick&7) == 0) {
					if mode, hr := h.getScaleModeOnUI(); hrSucceeded(hr) && mode != ScaleModeShowAll {
						h.checkScaleGuardOnUI()
					}
				}
				if h.hiddenOwned {
					h.hiddenScaleTick++
				}
			}
		}
	}()

	if err := <-initDone; err != nil {
		<-h.closed
		return nil, err
	}
	return h, nil
}

func (h *Host) initOnUIThread(absOCX string, cfg Config) error {
	hr, _, _ := procOleInitialize.Call(0)
	if !hrSucceeded(hr) && uint32(hr) != rpcEChangedMode {
		return fmt.Errorf("OleInitialize failed: 0x%08X", uint32(hr))
	}
	h.oleInit = hrSucceeded(hr)

	if cfg.RegFreeStrict {
		subPtr, _ := syscall.UTF16PtrFromString(volatileProbeSubkey)
		var disp uint32
		rc, _, _ := procRegCreateKeyExW.Call(
			hkeyCurrentUser, uintptr(unsafe.Pointer(subPtr)), 0, 0,
			regOptVolatile, keyAllAccess, 0,
			uintptr(unsafe.Pointer(&h.hVolatileKey)), uintptr(unsafe.Pointer(&disp)),
		)
		if rc != 0 {
			return fmt.Errorf("RegCreateKeyExW volatile failed: %d", rc)
		}
		rc, _, _ = procRegOverridePredefKey.Call(hkeyClassesRoot, h.hVolatileKey)
		if rc != 0 {
			return fmt.Errorf("RegOverridePredefKey failed: %d", rc)
		}
		h.regOverrideActive = true
	}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsName, _ := syscall.UTF16PtrFromString(flashHostWindowClass)
	cursor, _, _ := procLoadCursorW.Call(0, idcArrow)
	brush, _, _ := procGetStockObject.Call(blackBrush)

	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		Style:         csHRedraw | csVRedraw | csDblClks,
		LpfnWndProc:   gWndProcCB,
		HInstance:     hInst,
		HCursor:       cursor,
		HbrBackground: brush,
		LpszClassName: clsName,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	w := cfg.Width
	if w <= 0 {
		w = h.designW
	}
	ht := cfg.Height
	if ht <= 0 {
		ht = h.designH
	}

	borderless := cfg.Offscreen || cfg.BorderlessPopup
	var exStyle, style uintptr
	var winX, winY, winW, winH uintptr
	showCmd := uintptr(swShow)
	if borderless {
		// Borderless WS_POPUP with optional OwnerHWND for zero-overhead DirectNative presentation
		exStyle = uintptr(wsExToolWindow | wsExNoActivate)
		style = uintptr(wsPopup | wsClipChildren | wsClipSiblings)
		if !cfg.StartHidden {
			style |= wsVisible
		}
		winX = 0
		winY = 0
		winW = uintptr(h.designW)
		winH = uintptr(h.designH)
		if cfg.StartHidden {
			showCmd = uintptr(swHide)
		} else {
			showCmd = uintptr(swShowNoActivate)
		}
	} else if cfg.ParentHWND != 0 {
		style = uintptr(wsChild | wsVisible | wsClipChildren | wsClipSiblings)
		if h.proportionalScale {
			w, ht = FitExactAspect(w, ht, h.designW, h.designH)
		}
		winX = uintptr(cfg.X)
		winY = uintptr(cfg.Y)
		winW = uintptr(w)
		winH = uintptr(ht)
	} else {
		if h.preset != "" {
			// Fixed preset tiers + Maximize button (no arbitrary edge-dragging that breaks 5:3)
			style = uintptr((wsOverlappedWindow &^ wsThickFrame) | wsClipChildren | wsClipSiblings)
		} else {
			style = uintptr(wsOverlappedWindow | wsClipChildren | wsClipSiblings)
		}
		dpi := getWindowDPI(0)
		if h.preset == PresetMaximized {
			// Restore size defaults to Large preset when user un-maximizes
			maxCW, maxCH := 0, 0
			if work, ok := getMonitorWorkArea(0); ok {
				ncW, ncH := nonClientChromeSizeForDPI(style, 0, dpi)
				maxCW = int(work.Right-work.Left) - int(ncW)
				maxCH = int(work.Bottom-work.Top) - int(ncH)
			}
			w, ht = ComputePresetPhysicalSize(PresetLarge, dpi, maxCW, maxCH, h.designW, h.designH)
			showCmd = uintptr(swMaximize)
		} else if h.preset != "" {
			maxCW, maxCH := 0, 0
			if work, ok := getMonitorWorkArea(0); ok {
				ncW, ncH := nonClientChromeSizeForDPI(style, 0, dpi)
				maxCW = int(work.Right-work.Left) - int(ncW)
				maxCH = int(work.Bottom-work.Top) - int(ncH)
			}
			w, ht = ComputePresetPhysicalSize(h.preset, dpi, maxCW, maxCH, h.designW, h.designH)
		} else if h.proportionalScale {
			w, ht = clampClientToWorkArea(0, style, 0, w, ht, h.designW, h.designH, dpi)
		}
		rc := rect{Right: int32(w), Bottom: int32(ht)}
		adjustRectForDPI(&rc, style, 0, dpi)
		winX = cwUseDefault
		winY = cwUseDefault
		winW = uintptr(rc.Right - rc.Left)
		winH = uintptr(rc.Bottom - rc.Top)
	}

	title := cfg.Title
	if title == "" {
		title = "DDT Hub Flash Host"
	}
	titlePtr, _ := syscall.UTF16PtrFromString(title)

	parentOrOwner := cfg.ParentHWND
	if parentOrOwner == 0 && borderless && cfg.OwnerHWND != 0 && !cfg.StartHidden {
		parentOrOwner = cfg.OwnerHWND
	}
	hwnd, _, lastErr := procCreateWindowExW.Call(
		exStyle, uintptr(unsafe.Pointer(clsName)), uintptr(unsafe.Pointer(titlePtr)), style,
		winX, winY, winW, winH,
		parentOrOwner, 0, hInst, 0,
	)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW failed: %v", lastErr)
	}
	h.hwnd = hwnd
	h.hwndAtomic.Store(hwnd)
	gHwndHost.Store(hwnd, h)

	// Load local Flash OCX directly via LoadLibraryW + DllGetClassObject (100% Reg-Free)
	diaglog.SetBreadcrumb("flash:load_library")
	log.Printf("[flashhost] LoadLibraryW(%s)", filepath.Base(absOCX))
	ocxPtr, _ := syscall.UTF16PtrFromString(absOCX)
	hOcx, _, lastErr := procLoadLibraryW.Call(uintptr(unsafe.Pointer(ocxPtr)))
	if hOcx == 0 {
		return fmt.Errorf("LoadLibraryW(%s) failed: %v", absOCX, lastErr)
	}
	h.ocxMu.Lock()
	h.hOcx = hOcx
	ocxAddRef(hOcx)
	h.ocxMu.Unlock()
	log.Printf("[flashhost] LoadLibraryW ok handle=0x%X", hOcx)
	// Install in-process Flash 19 timeline/timer speed controller IAT hooks (0ms overhead at 1.0x)
	initSpeed := 1.0
	if cfg.InitialSpeed > 0 {
		initSpeed = cfg.InitialSpeed
	}
	SetPerfTelemetryEnabled(cfg.InitialPerfTelemetry)
	SetSpeedMultiplier(initSpeed)
	diaglog.SetBreadcrumb("flash:iat_speed")
	if nSpd, errSpd := InstallFlashSpeedIATHook(hOcx); errSpd != nil {
		log.Printf("[flashhost] speed IAT hook warn (patched=%d): %v", nSpd, errSpd)
	} else {
		log.Printf("[flashhost] speed IAT hook ok (patched=%d)", nSpd)
	}
	diaglog.SetBreadcrumb("flash:iat_bgsync")
	if nBg, errBg := InstallFlashBgSyncIATHook(hOcx); errBg != nil {
		log.Printf("[flashhost] bgsync IAT hook warn (patched=%d): %v", nBg, errBg)
	} else {
		log.Printf("[flashhost] bgsync IAT hook ok (patched=%d)", nBg)
	}
	diaglog.SetBreadcrumb("flash:iat_paint")
	if nPnt, errPnt := InstallFlashPaintIATHook(hOcx); errPnt != nil {
		log.Printf("[flashhost] paint IAT hook warn (patched=%d): %v", nPnt, errPnt)
	} else {
		log.Printf("[flashhost] paint IAT hook ok (patched=%d)", nPnt)
	}
	diaglog.SetBreadcrumb("flash:iat_nav")
	if nNav, errNav := InstallFlashNavIATHook(hOcx); errNav != nil {
		log.Printf("[flashhost] nav IAT hook warn (patched=%d): %v", nNav, errNav)
	} else {
		log.Printf("[flashhost] nav IAT hook ok (patched=%d)", nNav)
	}
	if cfg.InitialBgSync {
		h.SetBackgroundSyncActive(true)
	}

	fontEnhance := true
	if cfg.FontEnhance != nil {
		fontEnhance = *cfg.FontEnhance
	}
	SetFontEnhanceEnabled(fontEnhance)
	if fontEnhance {
		// Resolve the enhanced family before Flash first measures device fonts.
		diaglog.SetBreadcrumb("flash:iat_font")
		if nFnt, errFnt := InstallFlashFontIATHook(hOcx); errFnt != nil {
			log.Printf("[flashhost] font IAT hook warn (patched=%d): %v", nFnt, errFnt)
		} else {
			log.Printf("[flashhost] font IAT hook ok (patched=%d)", nFnt)
		}
	}

	diaglog.SetBreadcrumb("flash:dll_get_class_object")
	procName := []byte("DllGetClassObject\x00")
	pfnGetClassObj, _, lastErr := procGetProcAddress.Call(hOcx, uintptr(unsafe.Pointer(&procName[0])))
	if pfnGetClassObj == 0 {
		return fmt.Errorf("GetProcAddress(DllGetClassObject) failed: %v", lastErr)
	}

	var pCF uintptr
	hr, _, _ = syscall.SyscallN(pfnGetClassObj,
		uintptr(unsafe.Pointer(&clsidShockwaveFlash)),
		uintptr(unsafe.Pointer(&iidIClassFactory)),
		uintptr(unsafe.Pointer(&pCF)),
	)
	if !hrSucceeded(hr) || pCF == 0 {
		return fmt.Errorf("DllGetClassObject(CLSID_ShockwaveFlash) failed: 0x%08X", uint32(hr))
	}

	diaglog.SetBreadcrumb("flash:create_instance")
	hr = comCall(pCF, 3, 0, uintptr(unsafe.Pointer(&iidIOleObject)), uintptr(unsafe.Pointer(&h.oleObj)))
	comRelease(pCF)
	if !hrSucceeded(hr) || h.oleObj == 0 {
		return fmt.Errorf("IClassFactory::CreateInstance(IID_IOleObject) failed: 0x%08X", uint32(hr))
	}

	heap, _, _ := procGetProcessHeap.Call()
	siteMem, _, _ := procHeapAlloc.Call(heap, 0x00000008, unsafe.Sizeof(comSiteNative{}))
	if siteMem == 0 {
		return errors.New("HeapAlloc for comSiteNative failed")
	}
	site := (*comSiteNative)(nativePtr(siteMem))
	site.vtClientSite = uintptr(unsafe.Pointer(&gVtClientSite))
	site.vtInPlaceSite = uintptr(unsafe.Pointer(&gVtInPlaceSite))
	site.vtInPlaceFrame = uintptr(unsafe.Pointer(&gVtInPlaceFrame))
	site.vtDispatch = uintptr(unsafe.Pointer(&gVtDispatch))
	site.refCount = 1
	site.hwndHost = hwnd
	site.hostID = h.id
	h.site = site

	diaglog.SetBreadcrumb("flash:set_client_site")
	hr = comCall(h.oleObj, 3, siteMem)
	if !hrSucceeded(hr) {
		return fmt.Errorf("IOleObject::SetClientSite failed: 0x%08X", uint32(hr))
	}

	diaglog.SetBreadcrumb("flash:persist_init")
	var pPersist uintptr
	if hrSucceeded(comCall(h.oleObj, 0, uintptr(unsafe.Pointer(&iidIPersistStreamInit)), uintptr(unsafe.Pointer(&pPersist)))) && pPersist != 0 {
		comCall(pPersist, 8)
		comRelease(pPersist)
	}

	diaglog.SetBreadcrumb("flash:qi_shockwave")
	hr = comCall(h.oleObj, 0, uintptr(unsafe.Pointer(&iidIShockwaveFlash)), uintptr(unsafe.Pointer(&h.flash)))
	if !hrSucceeded(hr) || h.flash == 0 {
		return fmt.Errorf("QueryInterface(IID_IShockwaveFlash) failed: 0x%08X", uint32(hr))
	}

	var pCPC uintptr
	if hrSucceeded(comCall(h.oleObj, 0, uintptr(unsafe.Pointer(&iidIConnectionPointCont)), uintptr(unsafe.Pointer(&pCPC)))) && pCPC != 0 {
		if hrSucceeded(comCall(pCPC, 4, uintptr(unsafe.Pointer(&diidShockwaveFlashEvents)), uintptr(unsafe.Pointer(&h.connPt)))) && h.connPt != 0 {
			comCall(h.connPt, 5, siteMem+24, uintptr(unsafe.Pointer(&h.cookie)))
		}
		comRelease(pCPC)
	}

	wmode := cfg.WMode
	if wmode == "" {
		wmode = "Window"
	}
	// Offscreen GDI capture requires WMode="Window" because PrintWindow cannot read Direct/GPU surfaces.
	// Foreground BorderlessPopup DirectNative windows preserve WMode="Direct" for hardware surface presentation!
	if cfg.Offscreen && !cfg.BorderlessPopup && (strings.EqualFold(wmode, "direct") || strings.EqualFold(wmode, "gpu")) {
		wmode = "Window"
	}
	scale := cfg.Scale
	if scale == "" {
		scale = "ShowAll"
	}
	bg := cfg.BGColor
	if bg == "" {
		bg = "000000"
	}
	quality := NormalizeFlashQuality(cfg.Quality)
	h.putBSTRProp(41, wmode)    // put_WMode
	h.putBSTRProp(79, "always") // put_AllowScriptAccess
	h.putBSTRProp(97, "all")    // put_AllowNetworking
	h.putBSTRProp(99, "true")   // put_AllowFullScreen
	h.putBSTRProp(57, quality)  // put_Quality2 ("Low" | "Medium" | "High" | "Best")
	h.putBSTRProp(49, scale)    // put_Scale
	h.putBSTRProp(55, bg)       // put_BGColor
	if cfg.BaseURL != "" {
		h.putBSTRProp(47, cfg.BaseURL) // put_Base
	}
	if cfg.FlashVars != "" {
		h.putBSTRProp(77, cfg.FlashVars) // put_FlashVars
	}

	procShowWindow.Call(hwnd, showCmd)
	if cfg.Offscreen {
		// Send behind all desktop windows until the foreground D3D11 viewer docks it directly behind itself.
		procSetWindowPos.Call(hwnd, hwndBottom, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
	}
	procUpdateWindow.Call(hwnd)
	procOleSetContainedObj.Call(h.oleObj, 1)

	diaglog.SetBreadcrumb("flash:ole_doverb")
	var rcClient rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rcClient)))
	hr = comCall(h.oleObj, 11, oleiverbInPlaceActive, 0, siteMem, 0, hwnd, uintptr(unsafe.Pointer(&rcClient)))
	if !hrSucceeded(hr) {
		return fmt.Errorf("IOleObject::DoVerb(OLEIVERB_INPLACEACTIVATE) failed: 0x%08X", uint32(hr))
	}
	h.lastObjRect = rcClient
	h.hasObjRect = true
	h.extendFastScaleGuardOnUI(scaleGuardBootWindow)

	comCall(h.oleObj, 0, uintptr(unsafe.Pointer(&iidIOleInPlaceObject)), uintptr(unsafe.Pointer(&h.inPlace)))
	h.installFlashRightClickBlockOnUI()
	h.resizeFlashToClientWithOpts(true)

	if cfg.InitialMuted {
		setProcessAudioMuted(true)
	}

	if cfg.Movie != "" {
		diaglog.SetBreadcrumb("flash:put_movie")
		hr = h.putBSTRProp(22, cfg.Movie) // put_Movie
		if !hrSucceeded(hr) {
			return fmt.Errorf("IShockwaveFlash::put_Movie failed: 0x%08X", uint32(hr))
		}
	}

	if h.proportionalScale {
		h.checkScaleGuardOnUI()
		h.syncScaleGuardTimerOnUI()
	}

	diaglog.SetBreadcrumb("flash:ready")
	log.Printf("[flashhost] ActiveX ready hwnd=0x%X wmode=%s quality=%s", hwnd, wmode, quality)
	return nil
}

func (h *Host) releaseCaptureSurfaceOnUI() {
	if h.capDC != 0 {
		if h.capOld != 0 {
			procSelectObject.Call(h.capDC, h.capOld)
			h.capOld = 0
		}
		procDeleteDC.Call(h.capDC)
		h.capDC = 0
	}
	if h.capBmp != 0 {
		procDeleteObject.Call(h.capBmp)
		h.capBmp = 0
	}
	h.capBits = 0
	h.capW, h.capH = 0, 0
}

func (h *Host) cleanupOnUIThread() {
	h.quitPosted = true
	h.paintWake.close()
	h.hiddenWait.close()
	if h.hwnd != 0 {
		// Hide immediately before tearing down Flash ActiveX so the solid-black host HWND
		// never lingers on screen while COM/OCX unloads.
		procShowWindow.Call(h.hwnd, swHide)
	}
	h.scaleHealCloaked = false
	h.setInteractiveCloakedOnUI(false)
	h.setCloakedOnUI(false)
	h.SetPaintHidden(false)
	h.SetBackgroundCapturePaintCap(false)
	h.SetBackgroundSyncActive(false)
	h.releaseCaptureSurfaceOnUI()
	h.restoreFlashRightClickSubclassOnUI()
	if h.connPt != 0 {
		if h.cookie != 0 {
			comCall(h.connPt, 6, uintptr(h.cookie))
			h.cookie = 0
		}
		comRelease(h.connPt)
		h.connPt = 0
	}
	if h.inPlace != 0 {
		comCall(h.inPlace, 5)
		comRelease(h.inPlace)
		h.inPlace = 0
	}
	if h.flash != 0 {
		comRelease(h.flash)
		h.flash = 0
	}
	if h.oleObj != 0 {
		comCall(h.oleObj, 6, olecloseNoSave)
		comCall(h.oleObj, 3, 0)
		comRelease(h.oleObj)
		h.oleObj = 0
	}
	if h.site != nil {
		siteRelease(h.site)
		h.site = nil
	}
	if h.hwnd != 0 {
		hwnd := h.hwnd
		if isW, _, _ := procIsWindow.Call(hwnd); isW != 0 {
			procDestroyWindow.Call(hwnd)
		}
		gHwndHost.Delete(hwnd)
		h.hwnd = 0
		h.hwndAtomic.Store(0)
	}
	h.ocxMu.Lock()
	hOcx := h.hOcx
	if hOcx != 0 {
		if ocxReleaseIsLast(hOcx) {
			RestoreAllFlashIATHooks(hOcx)
		}
		h.hOcx = 0
	}
	h.ocxMu.Unlock()
	if hOcx != 0 {
		procFreeLibrary.Call(hOcx)
	}
	if h.regOverrideActive {
		procRegOverridePredefKey.Call(hkeyClassesRoot, 0)
		h.regOverrideActive = false
	}
	if h.hVolatileKey != 0 {
		procRegCloseKey.Call(h.hVolatileKey)
		h.hVolatileKey = 0
		subPtr, _ := syscall.UTF16PtrFromString(volatileProbeSubkey)
		procRegDeleteKeyW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(subPtr)))
	}
	if h.oleInit {
		procOleUninitialize.Call()
		h.oleInit = false
	}
}

func (h *Host) Wait() {
	<-h.closed
}

func (h *Host) Close() {
	if h == nil {
		return
	}
	if h.closed != nil {
		select {
		case <-h.closed:
			return
		default:
		}
	}
	if hwnd := h.hwndAtomic.Load(); hwnd != 0 {
		procPostMessageW.Call(hwnd, wmDDTClose, 0, 0)
	}
	if h.closed == nil {
		return
	}
	// Avoid deadlocking if Close() is called from the UI thread itself.
	if curTID, _, _ := procGetCurrentThreadId.Call(); curTID != 0 && uint32(curTID) == h.uiThreadID.Load() {
		return
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-h.closed:
		return
	case <-timer.C:
		// If Flash's UI thread hung past teardown timeout, still revert IAT hooks before
		// returning so ExitProcess/DllMain detach won't re-enter Go syscall callbacks.
		h.ocxMu.Lock()
		if h.hOcx != 0 {
			RestoreAllFlashIATHooks(h.hOcx)
		}
		h.ocxMu.Unlock()
	}
}

func (h *Host) LoadMovie(movie, flashVars, baseURL string) error {
	var hr uintptr
	ok := h.runOnUI(func() {
		if h.flash == 0 {
			hr = ePointer
			return
		}
		h.movieSettled.Store(false)
		h.trimFastGuardPending.Store(false)
		h.salignCleared = false
		h.focusLog.childState = ""
		h.noteFocusRequestOnUI("reload", 0, 0)
		h.cachedChildHWND = 0
		h.subclassedChildHWND = 0
		h.SetPaintHidden(false)
		if h.scaleHealing && h.hwnd != 0 {
			procKillTimer.Call(h.hwnd, timerIDScaleHeal)
			h.scaleHealing = false
			h.scaleHealingAtomic.Store(false)
			h.scaleHealTicks = 0
		}
		if h.scaleHealCloaked || h.interactiveCloaked {
			h.scaleHealCloaked = false
			h.setInteractiveCloakedOnUI(false)
			h.setCloakedOnUI(false)
		}
		if (h.hiddenOwned || h.parkedBackground) && h.hwnd != 0 {
			procSetWindowPos.Call(
				h.hwnd,
				0, 0, 0, uintptr(h.designW), uintptr(h.designH),
				swpNoMove|swpNoZOrder|swpNoActivate,
			)
			h.resizedWhileHidden = true
		}
		h.extendFastScaleGuardOnUI(scaleGuardBootWindow)
		if h.proportionalScale {
			comCall(h.flash, 14, uintptr(ScaleModeShowAll))
			h.putBSTRProp(49, "ShowAll")
			h.putBSTRProp(43, "")
			h.resizeFlashToClientWithOpts(true)
			h.syncScaleGuardTimerOnUI()
		} else if h.hiddenOwned || h.parkedBackground {
			h.resizeFlashToClientWithOpts(true)
		}
		if baseURL != "" {
			h.putBSTRProp(47, baseURL)
		}
		h.putBSTRProp(77, flashVars)
		hr = h.putBSTRProp(22, movie)
		if h.proportionalScale {
			h.scheduleScaleCheckAsync()
		}
	})
	if !ok {
		return errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return fmt.Errorf("load movie failed: 0x%08X", uint32(hr))
	}
	return nil
}

// UIThreadID returns the Win32 thread ID of Flash's STA UI message-loop thread (0 before ready).
func (h *Host) UIThreadID() uint32 {
	if h == nil {
		return 0
	}
	return h.uiThreadID.Load()
}

func (h *Host) HWND() uintptr {
	if h == nil {
		return 0
	}
	return h.hwndAtomic.Load()
}

// DockBehind tucks an offscreen 1000x600 Flash host window directly behind the opaque foreground viewer HWND
// at screen coordinates (screenX, screenY) without stealing focus, keeping DWM/Flash rendering at full FPS.
func (h *Host) DockBehind(insertAfterHWND uintptr, screenX, screenY int) {
	if h.hwnd == 0 {
		return
	}
	procSetWindowPos.Call(
		h.hwnd,
		insertAfterHWND,
		uintptr(int32(screenX)),
		uintptr(int32(screenY)),
		uintptr(h.designW),
		uintptr(h.designH),
		swpNoActivate|swpShowWindow|swpAsyncWindowPos,
	)
}

// HideOffscreen temporarily hides the offscreen Flash source window (e.g., when the foreground viewer is minimized)
// so it never appears uncovered on the desktop.
func (h *Host) HideOffscreen() {
	if h.hwnd == 0 {
		return
	}
	procSetWindowPos.Call(
		h.hwnd,
		0, 0, 0, 0, 0,
		swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpHideWindow|swpAsyncWindowPos,
	)
}

type flashChildEntry struct {
	hwnd uintptr
	orig uintptr
}

func storeFlashChildOrig(child, orig uintptr) {
	if child == 0 || orig == 0 {
		return
	}
	gFlashChildOrig.Store(child, orig)
	gFastFlashChild.Store(&flashChildEntry{hwnd: child, orig: orig})
	if gTotalHostCount.Load() <= 1 {
		setHotpathFastChild(child, orig)
	} else {
		clearHotpathFastChild(0)
	}
}

func loadFlashChildOrig(child uintptr) (uintptr, bool) {
	if child == 0 {
		return 0, false
	}
	if fast := gFastFlashChild.Load(); fast != nil && fast.hwnd == child {
		return fast.orig, true
	}
	if raw, ok := gFlashChildOrig.Load(child); ok {
		return raw.(uintptr), true
	}
	return 0, false
}

func deleteFlashChildOrig(child uintptr) (uintptr, bool) {
	if child == 0 {
		return 0, false
	}
	clearHotpathFastChild(child)
	if fast := gFastFlashChild.Load(); fast != nil && fast.hwnd == child {
		gFastFlashChild.CompareAndSwap(fast, nil)
	}
	if raw, ok := gFlashChildOrig.LoadAndDelete(child); ok {
		return raw.(uintptr), true
	}
	return 0, false
}

// installFlashRightClickBlockOnUI subclasses the embedded Flash ActiveX child window
// to suppress the native Adobe Flash Player right-click menu across the entire game canvas
// without affecting left clicks, dragging, keyboard shortcuts, or IME input.
func (h *Host) installFlashRightClickBlockOnUI() {
	if h == nil || h.hwnd == 0 {
		return
	}
	child := h.flashChildHWNDOnUI()
	if child == 0 || child == h.hwnd {
		return
	}
	if child == h.subclassedChildHWND {
		return
	}
	gFlashChildOnce.Do(func() {
		if procCallWindowProcW.Find() == nil {
			gCallWindowProcAddr.Store(procCallWindowProcW.Addr())
		}
		goCB := syscall.NewCallback(flashChildWndProc)
		gFlashChildCB = flashChildWndProcCallback(goCB, gCallWindowProcAddr.Load())
	})
	curProc, _, _ := procGetWindowLongPtrW.Call(child, gwlpWndProc)
	if curProc == 0 {
		return
	}
	if curProc == gFlashChildCB {
		h.subclassedChildHWND = child
		return
	}
	prev, _, _ := procSetWindowLongPtrW.Call(child, gwlpWndProc, gFlashChildCB)
	if prev != 0 && prev != gFlashChildCB {
		storeFlashChildOrig(child, prev)
		h.subclassedChildHWND = child
	}
}

func (h *Host) restoreFlashRightClickSubclassOnUI() {
	if h == nil || h.hwnd == 0 {
		return
	}
	h.subclassedChildHWND = 0
	child := h.flashChildHWNDOnUI()
	h.cachedChildHWND = 0
	if child == 0 || child == h.hwnd {
		return
	}
	if orig, ok := deleteFlashChildOrig(child); ok && orig != 0 {
		if isW, _, _ := procIsWindow.Call(child); isW != 0 {
			procSetWindowLongPtrW.Call(child, gwlpWndProc, orig)
		}
	}
}

func callFlashChildOrig(orig, hwnd, msg, wParam, lParam uintptr) uintptr {
	if fn := gCallWindowProcAddr.Load(); fn != 0 {
		r, _, _ := syscall.SyscallN(fn, orig, hwnd, msg, wParam, lParam)
		return r
	}
	r, _, _ := procCallWindowProcW.Call(orig, hwnd, msg, wParam, lParam)
	return r
}

func flashChildWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	switch msg {
	case wmSetFocus, wmKillFocus:
		traceFlashFocus(hwnd, msg, wParam)
	case wmRButtonDown, wmRButtonUp, wmRButtonDblClk, wmContextMenu:
		// Suppress Flash native context menu completely across the game stage.
		return 0
	case wmNcDestroy:
		if orig, ok := deleteFlashChildOrig(hwnd); ok {
			procSetWindowLongPtrW.Call(hwnd, gwlpWndProc, orig)
			return callFlashChildOrig(orig, hwnd, msg, wParam, lParam)
		}
	}
	if orig, ok := loadFlashChildOrig(hwnd); ok {
		return callFlashChildOrig(orig, hwnd, msg, wParam, lParam)
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return r
}

// FlashChildHWND returns the embedded Flash ActiveX child window handle (for forwarding mouse/keyboard/IME input).
func (h *Host) FlashChildHWND() uintptr {
	var child uintptr
	h.runOnUI(func() {
		if h.inPlace != 0 {
			comCall(h.inPlace, 3, uintptr(unsafe.Pointer(&child))) // IOleWindow::GetWindow
		}
		if child == 0 && h.hwnd != 0 {
			child, _, _ = procGetWindow.Call(h.hwnd, gwChild)
		}
		if child == 0 {
			child = h.hwnd
		}
	})
	return child
}

// CaptureBGRA captures the current Flash client area into a caller-provided 32-bit top-down BGRA buffer,
// reusing one persistent DIBSection on the UI thread for zero-allocation real-time GPU upscaling.
func (h *Host) CaptureBGRA(dst []byte) (w, ht int, err error) {
	ok := h.runOnUI(func() {
		if h.hwnd == 0 {
			err = errors.New("host closed")
			return
		}
		var rc rect
		procGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&rc)))
		w = int(rc.Right - rc.Left)
		ht = int(rc.Bottom - rc.Top)
		if w <= 0 || ht <= 0 {
			err = fmt.Errorf("invalid client size %dx%d", w, ht)
			return
		}
		need := w * ht * 4
		if len(dst) < need {
			err = fmt.Errorf("dst buffer too small: have %d need %d", len(dst), need)
			return
		}
		if h.capDC == 0 || h.capW != w || h.capH != ht {
			h.releaseCaptureSurfaceOnUI()
			hdcWin, _, _ := procGetDC.Call(h.hwnd)
			if hdcWin == 0 {
				err = errors.New("GetDC failed")
				return
			}
			hdcMem, _, _ := procCreateCompatibleDC.Call(hdcWin)
			if hdcMem == 0 {
				procReleaseDC.Call(h.hwnd, hdcWin)
				err = errors.New("CreateCompatibleDC failed")
				return
			}
			var bmi bitmapInfo
			bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
			bmi.BmiHeader.BiWidth = int32(w)
			bmi.BmiHeader.BiHeight = -int32(ht)
			bmi.BmiHeader.BiPlanes = 1
			bmi.BmiHeader.BiBitCount = 32
			bmi.BmiHeader.BiCompression = biRGB
			var pvBits uintptr
			hBmp, _, _ := procCreateDIBSection.Call(hdcWin, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&pvBits)), 0, 0)
			procReleaseDC.Call(h.hwnd, hdcWin)
			if hBmp == 0 || pvBits == 0 {
				if hBmp != 0 {
					procDeleteObject.Call(hBmp)
				}
				procDeleteDC.Call(hdcMem)
				err = errors.New("CreateDIBSection failed")
				return
			}
			hOld, _, _ := procSelectObject.Call(hdcMem, hBmp)
			h.capDC = hdcMem
			h.capBmp = hBmp
			h.capOld = hOld
			h.capBits = pvBits
			h.capW = w
			h.capH = ht
		}

		res, _, _ := procPrintWindow.Call(h.hwnd, h.capDC, pwClientOnly|pwRenderFull)
		if res == 0 {
			hdcWin, _, _ := procGetDC.Call(h.hwnd)
			if hdcWin != 0 {
				res, _, _ = procBitBlt.Call(h.capDC, 0, 0, uintptr(w), uintptr(ht), hdcWin, 0, 0, srcCopy)
				procReleaseDC.Call(h.hwnd, hdcWin)
			}
			if res == 0 {
				err = errors.New("PrintWindow and BitBlt failed")
				return
			}
		}
		src := unsafe.Slice((*byte)(nativePtr(h.capBits)), need)
		copy(dst[:need], src)
	})
	if !ok {
		return 0, 0, errors.New("host closed")
	}
	return w, ht, err
}

func (h *Host) StageRect() (left, top, right, bottom int) {
	h.stageMu.RLock()
	rc := h.lastStageRect
	h.stageMu.RUnlock()
	return int(rc.Left), int(rc.Top), int(rc.Right), int(rc.Bottom)
}

func (h *Host) GetScaleMode() (int, error) {
	var mode int32
	var hr uintptr
	ok := h.runOnUI(func() {
		mode, hr = h.getScaleModeOnUI()
	})
	if !ok {
		return -1, errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return -1, fmt.Errorf("get scale mode failed: 0x%08X", uint32(hr))
	}
	return int(mode), nil
}

func (h *Host) SetScaleMode(mode int) error {
	var hr uintptr
	ok := h.runOnUI(func() {
		if h.flash == 0 {
			hr = ePointer
			return
		}
		hr = comCall(h.flash, 14, uintptr(int32(mode)))
		h.resizeFlashToClientWithOpts(true)
	})
	if !ok {
		return errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return fmt.Errorf("set scale mode failed: 0x%08X", uint32(hr))
	}
	return nil
}

func (h *Host) GetScale() (string, error) {
	var s string
	var hr uintptr
	ok := h.runOnUI(func() {
		s, hr = h.getBSTRProp(48)
	})
	if !ok {
		return "", errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return "", fmt.Errorf("get scale failed: 0x%08X", uint32(hr))
	}
	return s, nil
}

func (h *Host) GetSAlign() (string, error) {
	var s string
	var hr uintptr
	ok := h.runOnUI(func() {
		s, hr = h.getBSTRProp(42)
	})
	if !ok {
		return "", errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return "", fmt.Errorf("get salign failed: 0x%08X", uint32(hr))
	}
	return s, nil
}

func (h *Host) SetSAlign(align string) error {
	var hr uintptr
	ok := h.runOnUI(func() {
		if h.flash == 0 {
			hr = ePointer
			return
		}
		hr = h.putBSTRProp(43, align)
		h.salignCleared = align == ""
		h.resizeFlashToClientWithOpts(true)
	})
	if !ok {
		return errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return fmt.Errorf("set salign failed: 0x%08X", uint32(hr))
	}
	return nil
}

// SetProportionalScale toggles strict 5:3 proportional scaling + two-phase ScaleGuard live at runtime.
func (h *Host) SetProportionalScale(enabled bool) error {
	ok := h.runOnUI(func() {
		h.proportionalScale = enabled
		h.salignCleared = false
		if enabled {
			h.extendFastScaleGuardOnUI(scaleGuardPostHealWindow)
			h.syncScaleGuardTimerOnUI()
			h.checkScaleGuardOnUI()
		} else {
			h.syncScaleGuardTimerOnUI()
			if h.scaleHealing && h.hwnd != 0 {
				procKillTimer.Call(h.hwnd, timerIDScaleHeal)
				h.scaleHealing = false
				h.scaleHealTicks = 0
			}
			if h.flash != 0 {
				comCall(h.flash, 14, uintptr(ScaleModeNoScale))
				h.putBSTRProp(49, "NoScale")
				h.putBSTRProp(43, "TL")
			}
		}
		h.resizeFlashToClientWithOpts(true)
	})
	if !ok {
		return errors.New("host closed")
	}
	return nil
}

// SetBounds repositions and resizes a WS_CHILD host window inside an external GUI shell.
// When ProportionalScale is enabled, width/height are snapped to exact 5:3 (zero black bars).
func (h *Host) SetBounds(x, y, width, height int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("invalid bounds %dx%d", width, height)
	}
	ok := h.runOnUI(func() {
		if h.hwnd == 0 {
			return
		}
		w, ht := width, height
		if h.proportionalScale {
			w, ht = FitExactAspect(w, ht, h.designW, h.designH)
		}
		procSetWindowPos.Call(h.hwnd, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(ht),
			swpNoZOrder|swpNoActivate)
		if h.proportionalScale {
			h.checkScaleGuardOnUI()
		}
		h.resizeFlashToClientWithOpts(true)
	})
	if !ok {
		return errors.New("host closed")
	}
	return nil
}

// SetPreset switches the host window cleanly to one of the 4 logical-DPI tiers:
// PresetStandard (1000x600 DIP), PresetMedium (1250x750 DIP), PresetLarge (1500x900 DIP), or PresetMaximized.
func (h *Host) SetPreset(preset ScalePreset) error {
	switch preset {
	case PresetStandard, PresetMedium, PresetLarge, PresetMaximized:
	default:
		return fmt.Errorf("unsupported scale preset %q", preset)
	}
	ok := h.runOnUI(func() {
		h.proportionalScale = true
		h.syncScaleGuardTimerOnUI()
		h.applyPresetOnUI(preset, 0)
	})
	if !ok {
		return errors.New("host closed")
	}
	return nil
}

// CurrentPreset returns the active ScalePreset (checking IsZoomed for native Maximize).
func (h *Host) CurrentPreset() ScalePreset {
	var p ScalePreset
	h.runOnUI(func() {
		if h.hwnd != 0 && h.parent == 0 {
			if zoomed, _, _ := procIsZoomed.Call(h.hwnd); zoomed != 0 {
				p = PresetMaximized
				return
			}
		}
		p = h.preset
	})
	return p
}

// SetZoom scales a standalone host window to factor * (DesignWidth x DesignHeight),
// clamped strictly to the monitor work area at exact 5:3 (zero black bars).
func (h *Host) SetZoom(factor float64) error {
	if factor < 0.5 || factor > 4.0 {
		return fmt.Errorf("zoom factor %.2f out of supported range [0.5, 4.0]", factor)
	}
	targetW := int(math.Round(float64(h.designW) * factor))
	targetH := int(math.Round(float64(h.designH) * factor))
	if err := h.SetProportionalScale(true); err != nil {
		return err
	}
	return h.ResizeClient(targetW, targetH)
}

// ClickStage sends a synthetic mouse click to the Flash child HWND at coordinates relative to the Flash viewport.
func (h *Host) ClickStage(stageClientX, stageClientY int) error {
	var clickErr error
	ok := h.runOnUI(func() {
		if h.hwnd == 0 {
			clickErr = errors.New("host closed")
			return
		}
		var flashHwnd uintptr
		if h.inPlace != 0 {
			comCall(h.inPlace, 3, uintptr(unsafe.Pointer(&flashHwnd))) // IOleWindow::GetWindow
		}
		if flashHwnd == 0 {
			flashHwnd, _, _ = procGetWindow.Call(h.hwnd, gwChild)
		}
		if flashHwnd == 0 {
			flashHwnd = h.hwnd
		}
		lParam := uintptr(uint32(uint16(int16(stageClientX))) | (uint32(uint16(int16(stageClientY))) << 16))
		procSendMessageW.Call(flashHwnd, wmMouseMove, 0, lParam)
		procSendMessageW.Call(flashHwnd, wmLButtonDown, mkLButton, lParam)
		procSendMessageW.Call(flashHwnd, wmLButtonUp, 0, lParam)
	})
	if !ok {
		return errors.New("host closed")
	}
	return clickErr
}

func (h *Host) SetScale(scale string) error {
	var hr uintptr
	ok := h.runOnUI(func() {
		if h.flash == 0 {
			hr = ePointer
			return
		}
		hr = h.putBSTRProp(49, scale)
		h.resizeFlashToClientWithOpts(true)
	})
	if !ok {
		return errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return fmt.Errorf("set scale failed: 0x%08X", uint32(hr))
	}
	return nil
}

func (h *Host) ResizeClient(width, height int) error {
	ok := h.runOnUI(func() {
		if h.hwnd == 0 {
			return
		}
		style, _, _ := procGetWindowLongW.Call(h.hwnd, gwlStyle)
		exStyle, _, _ := procGetWindowLongW.Call(h.hwnd, gwlExStyle)
		dpi := getWindowDPI(h.hwnd)
		w, ht := width, height
		if h.parent == 0 && h.proportionalScale {
			w, ht = clampClientToWorkArea(h.hwnd, style, exStyle, w, ht, h.designW, h.designH, dpi)
		}
		rc := rect{Right: int32(w), Bottom: int32(ht)}
		adjustRectForDPI(&rc, style, exStyle, dpi)
		procSetWindowPos.Call(h.hwnd, 0, 0, 0, uintptr(rc.Right-rc.Left), uintptr(rc.Bottom-rc.Top),
			swpNoMove|swpNoZOrder|swpNoActivate)
		if h.proportionalScale {
			h.checkScaleGuardOnUI()
		}
		h.resizeFlashToClientWithOpts(true)
	})
	if !ok {
		return errors.New("host closed")
	}
	return nil
}

func (h *Host) FlashVersion() (int, string, error) {
	var ver int32
	var hr uintptr
	ok := h.runOnUI(func() {
		if h.flash == 0 {
			hr = ePointer
			return
		}
		hr = comCall(h.flash, 39, uintptr(unsafe.Pointer(&ver)))
	})
	if !ok {
		return 0, "", errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return 0, "", fmt.Errorf("FlashVersion failed: 0x%08X", uint32(hr))
	}
	iv := int(ver)
	major := (iv >> 16) & 0xFFFF
	minor := iv & 0xFFFF
	return iv, fmt.Sprintf("%d.%d (0x%08X)", major, minor, uint32(iv)), nil
}

func (h *Host) ReadyState() int {
	st := int32(-1)
	h.runOnUI(func() {
		if h.flash != 0 {
			comCall(h.flash, 7, uintptr(unsafe.Pointer(&st)))
		}
	})
	return int(st)
}

func (h *Host) PercentLoaded() int {
	pct := int32(-1)
	h.runOnUI(func() {
		if h.flash != 0 {
			comCall(h.flash, 37, uintptr(unsafe.Pointer(&pct)))
		}
	})
	return int(pct)
}

func (h *Host) TotalFrames() int {
	tf := int32(-1)
	h.runOnUI(func() {
		if h.flash != 0 {
			comCall(h.flash, 8, uintptr(unsafe.Pointer(&tf)))
		}
	})
	return int(tf)
}

func (h *Host) CallFunction(reqXML string) (string, error) {
	var resp string
	var hr uintptr
	ok := h.runOnUI(func() {
		if h.flash == 0 {
			hr = ePointer
			return
		}
		bReq := toBSTR(reqXML)
		defer freeBSTR(bReq)
		var bResp uintptr
		hr = comCall(h.flash, 93, bReq, uintptr(unsafe.Pointer(&bResp)))
		if hrSucceeded(hr) && bResp != 0 {
			resp = fromBSTR(bResp)
		}
		freeBSTR(bResp)
	})
	if !ok {
		return "", errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return "", fmt.Errorf("CallFunction failed: 0x%08X", uint32(hr))
	}
	return resp, nil
}

func (h *Host) SetReturnValue(retXML string) error {
	var hr uintptr
	ok := h.runOnUI(func() {
		if h.flash == 0 {
			hr = ePointer
			return
		}
		hr = h.putBSTRProp(94, retXML)
	})
	if !ok {
		return errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return fmt.Errorf("SetReturnValue failed: 0x%08X", uint32(hr))
	}
	return nil
}

// SetMuted only touches this process's audio sessions. Enumerating devices can
// block on the audio driver, so use the caller's thread, never the Flash pump.
func (h *Host) SetMuted(muted bool) (int, error) {
	if h == nil || h.hwndAtomic.Load() == 0 {
		return 0, errors.New("host closed")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procOleInitialize.Call(0)
	if hrSucceeded(hr) {
		defer procOleUninitialize.Call()
	} else if uint32(hr) != rpcEChangedMode {
		return 0, fmt.Errorf("audio OleInitialize failed: 0x%08X", uint32(hr))
	}
	return setProcessAudioMuted(muted), nil
}

func (h *Host) CapturePNG(outPath string) (int, int, error) {
	var img *image.RGBA
	var capErr error
	ok := h.runOnUI(func() {
		if h.hwnd == 0 {
			capErr = errors.New("host closed")
			return
		}
		img, capErr = captureWindowRGBA(h.hwnd)
	})
	if !ok {
		return 0, 0, errors.New("host closed")
	}
	if capErr != nil {
		return 0, 0, capErr
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return 0, 0, err
	}
	f, err := os.Create(outPath)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		return 0, 0, err
	}
	b := img.Bounds()
	return b.Dx(), b.Dy(), nil
}

func (h *Host) LoadedOCXPath() string {
	if h.hOcx == 0 {
		return ""
	}
	var buf [1024]uint16
	n, _, _ := procGetModuleFileNameW.Call(h.hOcx, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func ListFlashModules() []string {
	var mods [1024]uintptr
	var cbNeeded uint32
	proc, _, _ := procGetCurrentProcess.Call()
	ok, _, _ := procEnumProcessModules.Call(proc, uintptr(unsafe.Pointer(&mods[0])), uintptr(unsafe.Sizeof(mods)), uintptr(unsafe.Pointer(&cbNeeded)))
	if ok == 0 {
		return nil
	}
	count := int(cbNeeded) / int(unsafe.Sizeof(uintptr(0)))
	if count > len(mods) {
		count = len(mods)
	}
	var out []string
	var buf [1024]uint16
	for i := 0; i < count; i++ {
		n, _, _ := procGetModuleFileNameW.Call(mods[i], uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if n == 0 {
			continue
		}
		p := syscall.UTF16ToString(buf[:n])
		low := strings.ToLower(p)
		if strings.Contains(low, "flash") || strings.Contains(low, "macromed") || strings.Contains(low, ".ocx") {
			out = append(out, p)
		}
	}
	return out
}

// SyncWinINetCookies imports semicolon-delimited session cookies ("k1=v1; k2=v2")
// into the current process's WinINet in-memory cookie jar for targetURL so Flash.ocx
// carries the same session cookies when loading SWFs, config.xml, or .ashx endpoints.
func SyncWinINetCookies(targetURL, rawCookieHeader string) int {
	targetURL = strings.TrimSpace(targetURL)
	rawCookieHeader = strings.TrimSpace(rawCookieHeader)
	if targetURL == "" || rawCookieHeader == "" {
		return 0
	}
	urlPtr, err := syscall.UTF16PtrFromString(targetURL)
	if err != nil {
		return 0
	}
	count := 0
	for _, seg := range strings.Split(rawCookieHeader, ";") {
		seg = strings.TrimSpace(seg)
		eq := strings.IndexByte(seg, '=')
		if eq <= 0 {
			continue
		}
		name := strings.TrimSpace(seg[:eq])
		val := strings.TrimSpace(seg[eq+1:])
		if name == "" || val == "" {
			continue
		}
		nPtr, err1 := syscall.UTF16PtrFromString(name)
		vPtr, err2 := syscall.UTF16PtrFromString(val)
		if err1 != nil || err2 != nil {
			continue
		}
		r, _, _ := procInternetSetCookieW.Call(
			uintptr(unsafe.Pointer(urlPtr)),
			uintptr(unsafe.Pointer(nPtr)),
			uintptr(unsafe.Pointer(vPtr)),
		)
		if r != 0 {
			count++
		}
	}
	return count
}

const (
	internetOptionMaxConnsPerServer   = 73
	internetOptionMaxConnsPer10Server = 74
	winINetMaxConnsTarget             = 16
)

var winINetConnsOnce sync.Once

// ConfigureProcessWinINetConcurrency raises Windows' legacy per-process WinINet HTTP/1.x
// connection-per-server limits (default 2/4) to 16 so concurrent localhost SWF/asset requests
// in Flash.ocx / urlmon never serialize on 2 sockets.
func ConfigureProcessWinINetConcurrency() (http11, http10 uint32) {
	winINetConnsOnce.Do(func() {
		val := uint32(winINetMaxConnsTarget)
		_, _, _ = procInternetSetOptionW.Call(0, internetOptionMaxConnsPerServer, uintptr(unsafe.Pointer(&val)), 4)
		_, _, _ = procInternetSetOptionW.Call(0, internetOptionMaxConnsPer10Server, uintptr(unsafe.Pointer(&val)), 4)
	})
	var sz uint32 = 4
	_, _, _ = procInternetQueryOptionW.Call(0, internetOptionMaxConnsPerServer, uintptr(unsafe.Pointer(&http11)), uintptr(unsafe.Pointer(&sz)))
	sz = 4
	_, _, _ = procInternetQueryOptionW.Call(0, internetOptionMaxConnsPer10Server, uintptr(unsafe.Pointer(&http10)), uintptr(unsafe.Pointer(&sz)))
	return http11, http10
}

