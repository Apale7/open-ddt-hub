//go:build windows

package shell

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"ddt-hub/internal/diaglog"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/worker"
)

const (
	liveCanvasWindowClass = "DDTHubLiveCanvasWindow"
	liveCanvasWindowTitle = "直播画布"

	// Metadata-only shared memory layout (~65 KB total; zero cross-process pixel frame buffers).
	liveCanvasHeaderSize  = 1024
	liveCanvasOverlaySize = 32768
	liveCanvasPlaymodSize = 32768
	liveCanvasTotalSize   = liveCanvasHeaderSize + liveCanvasOverlaySize + liveCanvasPlaymodSize

	liveCanvasPageRW        = 0x04
	liveCanvasMapAllAcc     = 0x000F001F
	liveCanvasInvalidH      = ^uintptr(0)
	cursorShowingFlag       = 0x00000001
	diNormalFlag            = 0x0003
	smCxCursorMetric        = 13
	smCyCursorMetric        = 14
	smXVirtualScreenLC      = 76
	smYVirtualScreenLC      = 77
	wsCaptionLC             = 0x00C00000
	wsSysMenuLC             = 0x00080000
	wsExAppWindowLC         = 0x00040000
	hwndBottomLC            = uintptr(1)
	wmTimerLC               = 0x0113
	wmPrintClientLC         = 0x0318
	wmLiveCanvasWake        = wmApp + 310
	wmLiveCanvasShutdown    = wmApp + 311
	liveCanvasTimerID           = 1
	liveCanvasCursorTimerMS     = 33                     // ~30Hz cursor tracking while mouse is actively moving over stage (above native 25fps, halves DWM Present churn)
	liveCanvasCursorRestTimerMS = 64                     // ~15Hz relaxed check when cursor has been stationary >350ms
	liveCanvasCursorRestGrace   = 350 * time.Millisecond // grace window before stepping 33ms -> 64ms
	liveCanvasIdleTimerMS       = 250                    // 4Hz backup housekeeping when idle/cursor off (zero GPU draws)
	synchronizeAccessLC     = 0x00100000
	infiniteWaitLC          = 0xFFFFFFFF
	coInitApartmentLC       = 0x2
	clsCtxInprocServerLC    = 0x1
	psSolidLC               = 0

	liveCanvasMaxUnexpectedRetries = 2
)

var (
	procPolygon            = modGdi32.NewProc("Polygon")
	procGetCursorInfoLC    = modUser32.NewProc("GetCursorInfo")
	procGetCursorPosLC     = modUser32.NewProc("GetCursorPos")
	procGetIconInfoLC      = modUser32.NewProc("GetIconInfo")
	procDrawIconExLC       = modUser32.NewProc("DrawIconEx")
	procGetSystemMetricsLC = modUser32.NewProc("GetSystemMetrics")
	procSetTimerLC         = modUser32.NewProc("SetTimer")
	procKillTimerLC        = modUser32.NewProc("KillTimer")

	procCreateFileMappingLC = modKernel32.NewProc("CreateFileMappingW")
	procOpenFileMappingLC   = modKernel32.NewProc("OpenFileMappingW")
	procMapViewOfFileLC     = modKernel32.NewProc("MapViewOfFile")
	procUnmapViewOfFileLC   = modKernel32.NewProc("UnmapViewOfFile")
	procCloseHandleLC       = modKernel32.NewProc("CloseHandle")
	procOpenProcessLC       = modKernel32.NewProc("OpenProcess")
	procWaitForSingleObjLC  = modKernel32.NewProc("WaitForSingleObject")

	procCoInitializeExLC   = modOle32.NewProc("CoInitializeEx")
	procCoUninitializeLC   = modOle32.NewProc("CoUninitialize")
	procCoCreateInstanceLC = modOle32.NewProc("CoCreateInstance")

	clsidTaskbarList = comGUID{0x56FDF344, 0xFD6D, 0x11D0, [8]byte{0x95, 0x8A, 0x00, 0x60, 0x97, 0xC9, 0xA0, 0x90}}
	iidTaskbarList   = comGUID{0x56FDF342, 0xFD6D, 0x11D0, [8]byte{0x95, 0x8A, 0x00, 0x60, 0x97, 0xC9, 0xA0, 0x90}}
)

type cursorInfo struct {
	CbSize      uint32
	Flags       uint32
	HCursor     uintptr
	PtScreenPos point
}

type iconInfo struct {
	FIcon    int32
	XHotspot uint32
	YHotspot uint32
	HbmMask  uintptr
	HbmColor uintptr
}

// ParseLiveCaptureResolution maps preset key to fixed physical 5:3 canvas dimensions.
func ParseLiveCaptureResolution(preset string) (int, int) {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "1250x750":
		return 1250, 750
	case "1500x900":
		return 1500, 900
	default:
		return 1000, 600
	}
}

// drawFallbackVectorCursor draws a crisp white Windows arrow pointer with a 1px black outline
// with its exact tip at (tipX, tipY). Used whenever OS DrawIconEx is unavailable or fails.
func drawFallbackVectorCursor(memDC uintptr, tipX, tipY int, scale float64) {
	if memDC == 0 {
		return
	}
	if scale < 0.75 {
		scale = 0.75
	} else if scale > 2.0 {
		scale = 2.0
	}
	base := [7][2]float64{
		{0, 0},
		{0, 17.0},
		{4.2, 13.4},
		{7.2, 19.6},
		{9.6, 18.5},
		{6.7, 12.3},
		{12.2, 12.3},
	}
	var pts [7]point
	for i, p := range base {
		pts[i] = point{
			X: int32(tipX + int(p[0]*scale+0.5)),
			Y: int32(tipY + int(p[1]*scale+0.5)),
		}
	}
	hPen, _, _ := procCreatePen.Call(psSolidLC, 1, 0x00101010)
	hBrush, _, _ := procCreateSolidBrush.Call(0x00FFFFFF)
	if hPen != 0 && hBrush != 0 {
		oldPen, _, _ := procSelectObject.Call(memDC, hPen)
		oldBrush, _, _ := procSelectObject.Call(memDC, hBrush)
		procPolygon.Call(memDC, uintptr(unsafe.Pointer(&pts[0])), uintptr(len(pts)))
		procSelectObject.Call(memDC, oldBrush)
		procSelectObject.Call(memDC, oldPen)
	}
	if hPen != 0 {
		procDeleteObject.Call(hPen)
	}
	if hBrush != 0 {
		procDeleteObject.Call(hBrush)
	}
}

type cursorHotspot struct {
	x int
	y int
}

type liveCursorDrawer struct {
	hotspots map[uintptr]cursorHotspot
}

func newLiveCursorDrawer() *liveCursorDrawer {
	return &liveCursorDrawer{
		hotspots: make(map[uintptr]cursorHotspot, 16),
	}
}

func (d *liveCursorDrawer) hotspotFor(hCursor uintptr) (int, int) {
	if hCursor == 0 {
		return 0, 0
	}
	if hs, ok := d.hotspots[hCursor]; ok {
		return hs.x, hs.y
	}
	if len(d.hotspots) > 64 {
		clear(d.hotspots)
	}
	var ii iconInfo
	if ok, _, _ := procGetIconInfoLC.Call(hCursor, uintptr(unsafe.Pointer(&ii))); ok != 0 {
		if ii.HbmMask != 0 {
			procDeleteObject.Call(ii.HbmMask)
		}
		if ii.HbmColor != 0 {
			procDeleteObject.Call(ii.HbmColor)
		}
		hs := cursorHotspot{x: int(ii.XHotspot), y: int(ii.YHotspot)}
		d.hotspots[hCursor] = hs
		return hs.x, hs.y
	}
	return 0, 0
}

// liveCanvasHeader sits at offset 0 of the cross-process shared memory mapping (<= 1024 bytes).
// Carries ONLY control geometry, target HWND, status strings, and low-frequency overlay metadata.
type liveCanvasHeader struct {
	Shutdown          int32
	DarkTitlebar      int32
	MainHWND          uint64
	MainVisible       int32
	MainLeft          int32
	MainTop           int32
	MainRight         int32
	MainBottom        int32
	StageLeft         int32
	StageTop          int32
	StageRight        int32
	StageBottom       int32
	CanvasW           int32
	CanvasH           int32
	CursorEnabled     int32
	HasTarget         int32
	IsLocked          int32
	LayoutSeq         uint32
	CanvasHWND        uint64
	CanvasReady       int32
	StatusLen         int32
	StatusUTF8        [192]byte
	PVPOverlaySeq     uint64
	PVPOverlayLen     int32
	PlaymodOverlaySeq uint64
	PlaymodOverlayLen int32

	// Isolated capture target & supervisor control (written by main shell -> read by --live-canvas)
	TargetHWND        uint64
	CaptureMode       int32 // 0=wgc_hw (pure GPU zero-readback)
	TargetSeq         uint32
	TargetSessionLen  int32
	TargetSessionUTF8 [48]byte

	// Capture runtime status (written by --live-canvas -> read by main shell)
	CaptureRunning    int32
	CaptureBorderless int32
	CaptureBackend    int32 // 0=none, 1=wgc_hw
	CaptureStateSeq   uint32
	CaptureErrLen     int32
	CaptureErrUTF8    [256]byte

	// SwapChain presentation mode (written by main shell -> read by --live-canvas)
	CompatCapture int32 // 0=DXGI_SWAP_EFFECT_FLIP_DISCARD (default), 1=DXGI_SWAP_EFFECT_DISCARD (BufferCount=1)
	_padPerf      uint32

	// Lightweight GPU pacing telemetry (written by --live-canvas -> read by main shell diagnostics)
	PerfPresentCount   uint64
	PerfWGCFrameCount  uint64
	PerfCoalescedCount uint64
	PerfAvgPresentUs   uint32
	PerfMaxPresentUs   uint32
	PerfPresentFPSx10  uint32
}

// liveCanvasChannel wraps a lightweight (~65 KB) Windows shared-memory control & overlay metadata
// channel between the main shell and the isolated --live-canvas GPU subprocess.
// In the shell, hold mu through the last access to mapped memory. Atomic fields
// synchronize with the other process but do not prevent a local Close from unmapping them.
type liveCanvasChannel struct {
	name   string
	handle uintptr
	base   uintptr
	hdr    *liveCanvasHeader
	mu     sync.Mutex
	closed bool
}

func createLiveCanvasChannel(name string) (*liveCanvasChannel, error) {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	sizeHi := uint32(uint64(liveCanvasTotalSize) >> 32)
	sizeLo := uint32(uint64(liveCanvasTotalSize) & 0xFFFFFFFF)
	h, _, lastErr := procCreateFileMappingLC.Call(
		liveCanvasInvalidH,
		0,
		liveCanvasPageRW,
		uintptr(sizeHi),
		uintptr(sizeLo),
		uintptr(unsafe.Pointer(namePtr)),
	)
	if h == 0 {
		return nil, fmt.Errorf("CreateFileMappingW(%s): %w", name, lastErr)
	}
	base, _, lastErr := procMapViewOfFileLC.Call(h, liveCanvasMapAllAcc, 0, 0, uintptr(liveCanvasTotalSize))
	if base == 0 {
		procCloseHandleLC.Call(h)
		return nil, fmt.Errorf("MapViewOfFile(%s): %w", name, lastErr)
	}
	hdr := (*liveCanvasHeader)(wgcNativePtr(base))
	rawHdr := unsafe.Slice((*byte)(wgcNativePtr(base)), liveCanvasHeaderSize)
	clear(rawHdr)
	return &liveCanvasChannel{
		name:   name,
		handle: h,
		base:   base,
		hdr:    hdr,
	}, nil
}

func openLiveCanvasChannel(name string) (*liveCanvasChannel, error) {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, _, lastErr := procOpenFileMappingLC.Call(liveCanvasMapAllAcc, 0, uintptr(unsafe.Pointer(namePtr)))
	if h == 0 {
		return nil, fmt.Errorf("OpenFileMappingW(%s): %w", name, lastErr)
	}
	base, _, lastErr := procMapViewOfFileLC.Call(h, liveCanvasMapAllAcc, 0, 0, uintptr(liveCanvasTotalSize))
	if base == 0 {
		procCloseHandleLC.Call(h)
		return nil, fmt.Errorf("MapViewOfFile(%s): %w", name, lastErr)
	}
	hdr := (*liveCanvasHeader)(wgcNativePtr(base))
	return &liveCanvasChannel{
		name:   name,
		handle: h,
		base:   base,
		hdr:    hdr,
	}, nil
}

func (c *liveCanvasChannel) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	base, h := c.base, c.handle
	c.base, c.handle, c.hdr = 0, 0, nil
	c.mu.Unlock()
	if base != 0 {
		procUnmapViewOfFileLC.Call(base)
	}
	if h != 0 {
		procCloseHandleLC.Call(h)
	}
}

func (c *liveCanvasChannel) pvpOverlayBytes() []byte {
	off := uintptr(liveCanvasHeaderSize)
	return unsafe.Slice((*byte)(unsafe.Add(wgcNativePtr(c.base), off)), liveCanvasOverlaySize)
}

func (c *liveCanvasChannel) playmodOverlayBytes() []byte {
	off := uintptr(liveCanvasHeaderSize) + uintptr(liveCanvasOverlaySize)
	return unsafe.Slice((*byte)(unsafe.Add(wgcNativePtr(c.base), off)), liveCanvasPlaymodSize)
}

func (c *liveCanvasChannel) wakeLocked() {
	if c.hdr == nil {
		return
	}
	if hw := uintptr(atomic.LoadUint64(&c.hdr.CanvasHWND)); hw != 0 {
		procPostMessageW.Call(hw, wmLiveCanvasWake, 0, 0)
	}
}

func (c *liveCanvasChannel) RequestShutdown() {
	if c == nil {
		return
	}
	c.mu.Lock()
	hdr := c.hdr
	if hdr == nil {
		c.mu.Unlock()
		return
	}
	atomic.StoreInt32(&hdr.Shutdown, 1)
	hw := uintptr(atomic.LoadUint64(&hdr.CanvasHWND))
	c.mu.Unlock()
	if hw != 0 {
		procShowWindowAsyncShell.Call(hw, swHide)
		procPostMessageW.Call(hw, wmLiveCanvasShutdown, 0, 0)
	}
}

func (c *liveCanvasChannel) WakeCanvas() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.wakeLocked()
	c.mu.Unlock()
}

func (c *liveCanvasChannel) IsCanvasReady() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hdr != nil && atomic.LoadInt32(&c.hdr.CanvasReady) != 0
}

func (c *liveCanvasChannel) IsShutdownRequested() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hdr == nil || atomic.LoadInt32(&c.hdr.Shutdown) != 0
}

func (c *liveCanvasChannel) SetCaptureTarget(targetHWND uintptr, sessionID string, mode int32) {
	if c == nil {
		return
	}
	c.mu.Lock()
	hdr := c.hdr
	if hdr == nil {
		c.mu.Unlock()
		return
	}
	sb := []byte(sessionID)
	if len(sb) > len(hdr.TargetSessionUTF8) {
		sb = sb[:len(hdr.TargetSessionUTF8)]
	}
	copy(hdr.TargetSessionUTF8[:], sb)
	atomic.StoreInt32(&hdr.TargetSessionLen, int32(len(sb)))
	atomic.StoreUint64(&hdr.TargetHWND, uint64(targetHWND))
	atomic.StoreInt32(&hdr.CaptureMode, mode)
	atomic.AddUint32(&hdr.TargetSeq, 1)
	hw := uintptr(atomic.LoadUint64(&hdr.CanvasHWND))
	c.mu.Unlock()

	if hw != 0 {
		procPostMessageW.Call(hw, wmLiveCanvasWake, 0, 0)
	}
}

func (c *liveCanvasChannel) SetCompatCapture(enabled bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	hdr := c.hdr
	if hdr == nil {
		c.mu.Unlock()
		return
	}
	var val int32
	if enabled {
		val = 1
	}
	prev := atomic.SwapInt32(&hdr.CompatCapture, val)
	if prev != val {
		atomic.AddUint32(&hdr.LayoutSeq, 1)
	}
	hw := uintptr(atomic.LoadUint64(&hdr.CanvasHWND))
	c.mu.Unlock()

	if prev != val && hw != 0 {
		procPostMessageW.Call(hw, wmLiveCanvasWake, 0, 0)
	}
}

func (c *liveCanvasChannel) CompatCapture() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hdr != nil && atomic.LoadInt32(&c.hdr.CompatCapture) != 0
}

func (c *liveCanvasChannel) ReadCaptureTarget() (hwnd uintptr, sessionID string, mode int32, enabled bool) {
	if c == nil {
		return 0, "", liveCaptureModeWGCHW, false
	}
	c.mu.Lock()
	hdr := c.hdr
	if hdr == nil || atomic.LoadInt32(&hdr.Shutdown) != 0 {
		c.mu.Unlock()
		return 0, "", liveCaptureModeWGCHW, false
	}
	hwnd = uintptr(atomic.LoadUint64(&hdr.TargetHWND))
	mode = atomic.LoadInt32(&hdr.CaptureMode)
	n := int(atomic.LoadInt32(&hdr.TargetSessionLen))
	if n > len(hdr.TargetSessionUTF8) {
		n = len(hdr.TargetSessionUTF8)
	}
	if n > 0 {
		sessionID = string(hdr.TargetSessionUTF8[:n])
	}
	c.mu.Unlock()
	return hwnd, sessionID, mode, true
}

func (c *liveCanvasChannel) SetCaptureStatus(running, borderless bool, backend int32, errText string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	hdr := c.hdr
	if hdr == nil {
		c.mu.Unlock()
		return
	}
	var run, bl int32
	if running {
		run = 1
	}
	if borderless {
		bl = 1
	}
	eb := []byte(errText)
	if len(eb) > len(hdr.CaptureErrUTF8) {
		eb = eb[:len(hdr.CaptureErrUTF8)]
	}
	copy(hdr.CaptureErrUTF8[:], eb)
	atomic.StoreInt32(&hdr.CaptureErrLen, int32(len(eb)))
	atomic.StoreInt32(&hdr.CaptureRunning, run)
	atomic.StoreInt32(&hdr.CaptureBorderless, bl)
	atomic.StoreInt32(&hdr.CaptureBackend, backend)
	atomic.AddUint32(&hdr.CaptureStateSeq, 1)
	c.mu.Unlock()
}

func (c *liveCanvasChannel) CaptureStatus() (running, borderless bool, backend int32, errText string, seq uint32) {
	if c == nil {
		return false, false, liveCaptureBackendNone, "", 0
	}
	c.mu.Lock()
	hdr := c.hdr
	if hdr == nil {
		c.mu.Unlock()
		return false, false, liveCaptureBackendNone, "", 0
	}
	seq = atomic.LoadUint32(&hdr.CaptureStateSeq)
	running = atomic.LoadInt32(&hdr.CaptureRunning) != 0
	borderless = atomic.LoadInt32(&hdr.CaptureBorderless) != 0
	backend = atomic.LoadInt32(&hdr.CaptureBackend)
	n := int(atomic.LoadInt32(&hdr.CaptureErrLen))
	if n > len(hdr.CaptureErrUTF8) {
		n = len(hdr.CaptureErrUTF8)
	}
	if n > 0 {
		errText = string(hdr.CaptureErrUTF8[:n])
	}
	c.mu.Unlock()
	return running, borderless, backend, errText, seq
}

func (c *liveCanvasChannel) SetLayoutAndOptions(
	mainHWND uintptr,
	mainVisible bool,
	mainL, mainT, mainR, mainB int32,
	stageL, stageT, stageR, stageB int32,
	canvasW, canvasH int,
	darkTitlebar bool,
	cursorEnabled bool,
	hasTarget bool,
	isLocked bool,
	statusText string,
) {
	if c == nil {
		return
	}
	c.mu.Lock()
	hdr := c.hdr
	if hdr == nil {
		c.mu.Unlock()
		return
	}
	if mainHWND != 0 {
		atomic.StoreUint64(&hdr.MainHWND, uint64(mainHWND))
	}
	var vis, dark, cur, ht, lk int32
	if mainVisible {
		vis = 1
	}
	if darkTitlebar {
		dark = 1
	}
	if cursorEnabled {
		cur = 1
	}
	if hasTarget {
		ht = 1
	}
	if isLocked {
		lk = 1
	}
	atomic.StoreInt32(&hdr.MainVisible, vis)
	if mainR > mainL && mainB > mainT {
		atomic.StoreInt32(&hdr.MainLeft, mainL)
		atomic.StoreInt32(&hdr.MainTop, mainT)
		atomic.StoreInt32(&hdr.MainRight, mainR)
		atomic.StoreInt32(&hdr.MainBottom, mainB)
	}
	atomic.StoreInt32(&hdr.StageLeft, stageL)
	atomic.StoreInt32(&hdr.StageTop, stageT)
	atomic.StoreInt32(&hdr.StageRight, stageR)
	atomic.StoreInt32(&hdr.StageBottom, stageB)
	if canvasW > 0 && canvasH > 0 {
		atomic.StoreInt32(&hdr.CanvasW, int32(canvasW))
		atomic.StoreInt32(&hdr.CanvasH, int32(canvasH))
	}
	atomic.StoreInt32(&hdr.DarkTitlebar, dark)
	atomic.StoreInt32(&hdr.CursorEnabled, cur)
	atomic.StoreInt32(&hdr.HasTarget, ht)
	atomic.StoreInt32(&hdr.IsLocked, lk)

	sb := []byte(statusText)
	if len(sb) > len(hdr.StatusUTF8) {
		sb = sb[:len(hdr.StatusUTF8)]
	}
	copy(hdr.StatusUTF8[:], sb)
	atomic.StoreInt32(&hdr.StatusLen, int32(len(sb)))
	atomic.AddUint32(&hdr.LayoutSeq, 1)
	hw := uintptr(atomic.LoadUint64(&hdr.CanvasHWND))
	c.mu.Unlock()

	if hw != 0 {
		procPostMessageW.Call(hw, wmLiveCanvasWake, 0, 0)
	}
}

func (c *liveCanvasChannel) SetCursorAndTargetState(cursorEnabled, hasTarget, isLocked bool, statusText string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	hdr := c.hdr
	if hdr == nil {
		c.mu.Unlock()
		return
	}
	var cur, ht, lk int32
	if cursorEnabled {
		cur = 1
	}
	if hasTarget {
		ht = 1
	}
	if isLocked {
		lk = 1
	}
	atomic.StoreInt32(&hdr.CursorEnabled, cur)
	atomic.StoreInt32(&hdr.HasTarget, ht)
	atomic.StoreInt32(&hdr.IsLocked, lk)
	sb := []byte(statusText)
	if len(sb) > len(hdr.StatusUTF8) {
		sb = sb[:len(hdr.StatusUTF8)]
	}
	copy(hdr.StatusUTF8[:], sb)
	atomic.StoreInt32(&hdr.StatusLen, int32(len(sb)))
	atomic.AddUint32(&hdr.LayoutSeq, 1)
	hw := uintptr(atomic.LoadUint64(&hdr.CanvasHWND))
	c.mu.Unlock()

	if hw != 0 {
		procPostMessageW.Call(hw, wmLiveCanvasWake, 0, 0)
	}
}

func hideFromTaskbarViaITaskbarList(hwnd uintptr) {
	if hwnd == 0 || procCoCreateInstanceLC.Find() != nil {
		return
	}
	var tbl uintptr
	hr, _, _ := procCoCreateInstanceLC.Call(
		uintptr(unsafe.Pointer(&clsidTaskbarList)),
		0,
		clsCtxInprocServerLC,
		uintptr(unsafe.Pointer(&iidTaskbarList)),
		uintptr(unsafe.Pointer(&tbl)),
	)
	if !wgcHRSucceeded(hr) || tbl == 0 {
		return
	}
	defer wgcRelease(tbl)
	if wgcHRSucceeded(wgcComCall(tbl, 3)) {
		wgcComCall(tbl, 5, hwnd)
	}
}

type liveCanvasApp struct {
	ch      *liveCanvasChannel
	hwnd    uintptr
	gpuCtrl *liveGPUCanvasController

	curCanvasW int
	curCanvasH int
	curOuterW  int
	curOuterH  int
	curDark    bool
	lastPosX   int32
	lastPosY   int32
	lastBehind uintptr
	hasPos     bool

	curTimerMS     uint32
	lastLayoutSeq  uint32
	lastTargetSeq  uint32
	lastCurShown   bool
	lastCurX       int
	lastCurY       int
	lastCurHandle  uintptr
	lastCurMoveAt  time.Time
	lastStatusText string
	lastCompat     bool
	pvp            liveCanvasPVPState
	playmod        liveCanvasPlaymodState

	// Shared render state snapshot (written on UI thread, read on D3D11/WGC render thread).
	renderMu       sync.RWMutex
	renderState    liveCanvasRenderSnapshot
	gpuActive      atomic.Bool
	gpuUnavailable atomic.Bool
	gpuErrMu       sync.RWMutex
	gpuErrText     string
}

var gLiveCanvasApp *liveCanvasApp

// RunLiveCanvas runs the isolated --live-canvas subprocess hosting the fixed-resolution,
// tucked-behind-mainHWND GPU capture window ("直播画布") for Douyin Live Companion & OBS Window Capture.
func RunLiveCanvas(shmName string, parentPID int, cliCompat bool) int {
	if strings.TrimSpace(shmName) == "" {
		return 1
	}
	// Cap Go scheduler Ps in this lightweight GPU helper subprocess so it never spawns 6-32
	// Go worker threads competing with Flash / DWM / live-streaming encoders on 4C-6C CPUs.
	if n := runtime.NumCPU(); n > 2 {
		runtime.GOMAXPROCS(2)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	flashhost.EnablePerMonitorDPIv2()
	if procCoInitializeExLC.Find() == nil {
		hr, _, _ := procCoInitializeExLC.Call(0, coInitApartmentLC)
		if wgcHRSucceeded(hr) {
			defer procCoUninitializeLC.Call()
		}
	}

	ch, err := openLiveCanvasChannel(shmName)
	if err != nil {
		log.Printf("[live-canvas] open shm %s failed: %v", shmName, err)
		return 1
	}
	defer ch.Close()

	if cliCompat {
		atomic.CompareAndSwapInt32(&ch.hdr.CompatCapture, 0, 1)
	}

	app := &liveCanvasApp{
		ch:         ch,
		lastCompat: atomic.LoadInt32(&ch.hdr.CompatCapture) != 0,
	}
	gLiveCanvasApp = app
	defer func() { gLiveCanvasApp = nil }()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	curArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
	bgBrush, _, _ := procCreateSolidBrush.Call(0x00141212)
	if bgBrush != 0 {
		defer procDeleteObject.Call(bgBrush)
	}
	hIconBig, hIconSm := loadEmbeddedAppIcons(getDPI(0))
	clsPtr, _ := syscall.UTF16PtrFromString(liveCanvasWindowClass)
	titlePtr, _ := syscall.UTF16PtrFromString(liveCanvasWindowTitle)
	wndProcCB := syscall.NewCallback(liveCanvasWndProc)

	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		Style:         csHRedraw | csVRedraw,
		LpfnWndProc:   wndProcCB,
		HInstance:     hInst,
		HIcon:         hIconBig,
		HCursor:       curArrow,
		HbrBackground: bgBrush,
		LpszClassName: clsPtr,
		HIconSm:       hIconSm,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	cw := int(atomic.LoadInt32(&ch.hdr.CanvasW))
	chPx := int(atomic.LoadInt32(&ch.hdr.CanvasH))
	if cw <= 0 || chPx <= 0 {
		cw, chPx = 1000, 600
	}
	style := uintptr(wsCaptionLC | wsSysMenuLC | wsClipChildren | wsClipSiblings)
	exStyle := uintptr(wsExPassiveAppWindow)
	dpi := getDPI(uintptr(atomic.LoadUint64(&ch.hdr.MainHWND)))
	rc := rect{Right: int32(cw), Bottom: int32(chPx)}
	adjustRectForDPI(&rc, style, exStyle, dpi)
	outerW := int(rc.Right - rc.Left)
	outerH := int(rc.Bottom - rc.Top)

	initX, initY, _ := app.computeTargetXY(outerW, outerH)

	hwnd, _, lastErr := procCreateWindowExW.Call(
		exStyle,
		uintptr(unsafe.Pointer(clsPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		style,
		uintptr(int32(initX)),
		uintptr(int32(initY)),
		uintptr(outerW),
		uintptr(outerH),
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		log.Printf("[live-canvas] CreateWindowExW failed: %v", lastErr)
		return 1
	}
	app.hwnd = hwnd
	app.curCanvasW = cw
	app.curCanvasH = chPx
	app.curOuterW = outerW
	app.curOuterH = outerH
	app.curDark = atomic.LoadInt32(&ch.hdr.DarkTitlebar) != 0
	applyWindowDarkTitlebar(hwnd, app.curDark)
	app.updateRenderSnapshotOnUI(false)

	procShowWindow.Call(hwnd, swShowNoActivate)
	app.syncPlacement(true)
	hideFromTaskbarViaITaskbarList(hwnd)
	procUpdateWindow.Call(hwnd)

	atomic.StoreUint64(&ch.hdr.CanvasHWND, uint64(hwnd))
	atomic.StoreInt32(&ch.hdr.CanvasReady, 1)
	defer func() {
		atomic.StoreInt32(&ch.hdr.CanvasReady, 0)
		atomic.StoreUint64(&ch.hdr.CanvasHWND, 0)
	}()

	if parentPID > 0 {
		go watchParentPID(parentPID, hwnd, ch)
	}

	// Pure GPU zero-readback WGC + D3D11 SwapChain controller on isolated MTA thread.
	gpuCtrl := newLiveGPUCanvasController(
		hwnd,
		func() liveMirrorTarget {
			targetHW, targetSID, _, ok := ch.ReadCaptureTarget()
			if !ok {
				return liveMirrorTarget{Enabled: false}
			}
			return liveMirrorTarget{
				Enabled:   true,
				SessionID: targetSID,
				HWND:      targetHW,
			}
		},
		func() liveCanvasRenderSnapshot {
			app.renderMu.RLock()
			snap := app.renderState
			app.renderMu.RUnlock()
			return snap
		},
		func(rt liveMirrorRuntimeState) {
			ch.SetCaptureStatus(rt.Running, rt.Borderless, rt.Backend, rt.LastError)
		},
		func(active bool, errText string) {
			app.gpuActive.Store(active)
			if errText != "" {
				app.gpuErrMu.Lock()
				app.gpuErrText = errText
				app.gpuErrMu.Unlock()
				app.gpuUnavailable.Store(true)
				if hwnd != 0 {
					procInvalidateRect.Call(hwnd, 0, 0)
				}
			} else if active {
				app.gpuUnavailable.Store(false)
			}
		},
	)
	app.gpuCtrl = gpuCtrl
	gpuCtrl.onPerf = func(st liveCanvasPerfStats) {
		ch.WritePerfStats(st)
	}
	gpuCtrl.Start()
	defer gpuCtrl.Stop()

	app.syncTimerCadenceOnUI()
	defer procKillTimerLC.Call(hwnd, liveCanvasTimerID)
	defer app.closePVPOverlay()
	defer app.closePlaymodOverlay()

	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	return 0
}

func watchParentPID(pid int, hwnd uintptr, ch *liveCanvasChannel) {
	hProc, _, _ := procOpenProcessLC.Call(synchronizeAccessLC, 0, uintptr(uint32(pid)))
	if hProc == 0 {
		return
	}
	defer procCloseHandleLC.Call(hProc)
	procWaitForSingleObjLC.Call(hProc, infiniteWaitLC)
	if ch != nil {
		ch.RequestShutdown()
	}
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmLiveCanvasShutdown, 0, 0)
	}
}

func (a *liveCanvasApp) syncTimerCadenceOnUI() {
	if a.hwnd == 0 || a.ch == nil || a.ch.hdr == nil {
		return
	}
	hdr := a.ch.hdr
	_, track := hdr.cursorStage()
	needFastCursor := !a.gpuUnavailable.Load() && track
	wantMS := uint32(liveCanvasIdleTimerMS)
	if needFastCursor {
		if !a.lastCurMoveAt.IsZero() && time.Since(a.lastCurMoveAt) < liveCanvasCursorRestGrace {
			wantMS = liveCanvasCursorTimerMS
		} else {
			wantMS = liveCanvasCursorRestTimerMS
		}
	}
	if wantMS != a.curTimerMS {
		a.curTimerMS = wantMS
		procSetTimerLC.Call(a.hwnd, liveCanvasTimerID, uintptr(wantMS), 0)
	}
}

// liveCanvasMainVisibleRect trims mainHWND's invisible Win10/11 DWM resize borders from
// rawMain (GetWindowRect) so coverage checks and centering never let the live canvas peek
// past the visible opaque edges of the main window.
func liveCanvasMainVisibleRect(mainHW uintptr, rawMain rect) rect {
	if mainHW == 0 || rawMain.Right <= rawMain.Left || rawMain.Bottom <= rawMain.Top {
		return rawMain
	}
	zoomed, _, _ := procIsZoomed.Call(mainHW)
	ncL, ncT, ncR, ncB := mainNonClientInsets(mainHW, getDPI(mainHW), zoomed != 0)
	return rect{
		Left:   rawMain.Left + int32(ncL),
		Top:    rawMain.Top + int32(ncT),
		Right:  rawMain.Right - int32(ncR),
		Bottom: rawMain.Bottom - int32(ncB),
	}
}

// computeLiveCanvasTarget decides whether the live-canvas window can tuck completely behind
// mainVisible without any edge peeking out; otherwise it parks offscreen on the virtual desktop
// using the exact same offscreen path used when the main window is minimized or in the tray.
func computeLiveCanvasTarget(
	mainVis bool,
	mainVisible rect,
	outerW, outerH int,
	virtX, virtY int32,
) (x, y int32, tuckedBehindMain bool) {
	if mainVis && outerW > 0 && outerH > 0 {
		mw := int(mainVisible.Right - mainVisible.Left)
		mh := int(mainVisible.Bottom - mainVisible.Top)
		if mw >= outerW && mh >= outerH {
			cx := mainVisible.Left + int32((mw-outerW)/2)
			cy := mainVisible.Top + int32((mh-outerH)/2)
			return cx, cy, true
		}
	}
	return int32(int(virtX) - outerW - 240), int32(int(virtY) - outerH - 240), false
}

func (a *liveCanvasApp) computeTargetXY(outerW, outerH int) (int32, int32, bool) {
	hdr := a.ch.hdr
	mainVis := atomic.LoadInt32(&hdr.MainVisible) != 0
	rawMain := rect{
		Left:   atomic.LoadInt32(&hdr.MainLeft),
		Top:    atomic.LoadInt32(&hdr.MainTop),
		Right:  atomic.LoadInt32(&hdr.MainRight),
		Bottom: atomic.LoadInt32(&hdr.MainBottom),
	}
	mainHW := uintptr(atomic.LoadUint64(&hdr.MainHWND))
	mainVisible := liveCanvasMainVisibleRect(mainHW, rawMain)
	vx, _, _ := procGetSystemMetricsLC.Call(smXVirtualScreenLC)
	vy, _, _ := procGetSystemMetricsLC.Call(smYVirtualScreenLC)
	return computeLiveCanvasTarget(mainVis, mainVisible, outerW, outerH, int32(vx), int32(vy))
}

func (a *liveCanvasApp) syncPlacement(force bool) bool {
	if a.hwnd == 0 || a.ch == nil || a.ch.hdr == nil {
		return false
	}
	hdr := a.ch.hdr
	wantDark := atomic.LoadInt32(&hdr.DarkTitlebar) != 0
	if force || wantDark != a.curDark {
		a.curDark = wantDark
		applyWindowDarkTitlebar(a.hwnd, wantDark)
	}

	wantW := int(atomic.LoadInt32(&hdr.CanvasW))
	wantH := int(atomic.LoadInt32(&hdr.CanvasH))
	if wantW <= 0 || wantH <= 0 {
		wantW, wantH = 1000, 600
	}
	resized := false
	if wantW != a.curCanvasW || wantH != a.curCanvasH {
		style, _, _ := procGetWindowLongW.Call(a.hwnd, gwlStyle)
		exStyle, _, _ := procGetWindowLongW.Call(a.hwnd, gwlExStyle)
		dpi := getDPI(a.hwnd)
		rc := rect{Right: int32(wantW), Bottom: int32(wantH)}
		adjustRectForDPI(&rc, style, exStyle, dpi)
		a.curCanvasW = wantW
		a.curCanvasH = wantH
		a.curOuterW = int(rc.Right - rc.Left)
		a.curOuterH = int(rc.Bottom - rc.Top)
		resized = true
	}

	tx, ty, tucked := a.computeTargetXY(a.curOuterW, a.curOuterH)
	mainHW := uintptr(atomic.LoadUint64(&hdr.MainHWND))
	insertAfter := hwndBottomLC
	if tucked && mainHW != 0 {
		insertAfter = mainHW
	}

	fg, _, _ := procGetForegroundWindow.Call()
	userInspecting := fg == a.hwnd && tucked

	needMove := force || resized || !a.hasPos || tx != a.lastPosX || ty != a.lastPosY || insertAfter != a.lastBehind
	if !needMove && !userInspecting && tucked && mainHW != 0 {
		if !isLiveCanvasBehindMain(a.hwnd, mainHW) {
			needMove = true
		}
	}
	if !needMove {
		return resized
	}

	flags := uintptr(swpNoActivate)
	if !resized {
		flags |= swpNoSizeShell
	}
	if userInspecting {
		flags |= swpNoZOrder | swpNoMove
	}
	procSetWindowPos.Call(
		a.hwnd,
		insertAfter,
		uintptr(tx),
		uintptr(ty),
		uintptr(a.curOuterW),
		uintptr(a.curOuterH),
		flags,
	)
	if !userInspecting {
		a.lastPosX = tx
		a.lastPosY = ty
		a.lastBehind = insertAfter
		a.hasPos = true
	}
	return resized
}

func isLiveCanvasBehindMain(canvasHW, mainHW uintptr) bool {
	if canvasHW == 0 || mainHW == 0 {
		return true
	}
	const gwHwndNext = 2
	cur := mainHW
	for i := 0; i < 64 && cur != 0; i++ {
		next, _, _ := procGetWindowShell.Call(cur, gwHwndNext)
		if next == canvasHW {
			return true
		}
		cur = next
	}
	return false
}

// MainVisible controls canvas placement only. A detached stage can remain
// visible and interactive while the workbench is minimized or in the tray.
func (hdr *liveCanvasHeader) cursorStage() (rect, bool) {
	if atomic.LoadInt32(&hdr.CursorEnabled) == 0 || atomic.LoadInt32(&hdr.HasTarget) == 0 {
		return rect{}, false
	}
	r := rect{
		Left: atomic.LoadInt32(&hdr.StageLeft), Top: atomic.LoadInt32(&hdr.StageTop),
		Right: atomic.LoadInt32(&hdr.StageRight), Bottom: atomic.LoadInt32(&hdr.StageBottom),
	}
	return r, r.Right-r.Left > 8 && r.Bottom-r.Top > 8
}

func (a *liveCanvasApp) sampleCursorState() gpuCursorState {
	stage, track := a.ch.hdr.cursorStage()
	if !track {
		return gpuCursorState{Scale: 1.0}
	}
	sl, st, sr, sb := int(stage.Left), int(stage.Top), int(stage.Right), int(stage.Bottom)
	sw, sh := sr-sl, sb-st

	var pt point
	var hCursor uintptr
	var ci cursorInfo
	ci.CbSize = uint32(unsafe.Sizeof(ci))
	if ok, _, _ := procGetCursorInfoLC.Call(uintptr(unsafe.Pointer(&ci))); ok != 0 {
		if (ci.Flags & cursorShowingFlag) == 0 {
			return gpuCursorState{Scale: 1.0}
		}
		pt = ci.PtScreenPos
		hCursor = ci.HCursor
	} else {
		if okPos, _, _ := procGetCursorPosLC.Call(uintptr(unsafe.Pointer(&pt))); okPos == 0 {
			return gpuCursorState{Scale: 1.0}
		}
	}

	px, py := int(pt.X), int(pt.Y)
	if px < sl || px >= sr || py < st || py >= sb {
		return gpuCursorState{Scale: 1.0}
	}

	cw, ch := a.curCanvasW, a.curCanvasH
	if cw <= 0 || ch <= 0 {
		return gpuCursorState{Scale: 1.0}
	}
	gw, gh := fitExact5x3(cw, ch)
	if gw <= 0 || gh <= 0 {
		return gpuCursorState{Scale: 1.0}
	}
	return gpuCursorState{
		Shown:   true,
		TipX:    int(int64(px-sl) * int64(gw) / int64(sw)),
		TipY:    int(int64(py-st) * int64(gh) / int64(sh)),
		HCursor: hCursor,
		Scale:   float64(gw) / float64(sw),
	}
}

func (a *liveCanvasApp) updateRenderSnapshotOnUI(requestRender bool) {
	a.updateRenderSnapshotWithCursorOnUI(a.sampleCursorState(), requestRender)
}

func (a *liveCanvasApp) updateRenderSnapshotWithCursorOnUI(cur gpuCursorState, requestRender bool) {
	cw, ch := a.curCanvasW, a.curCanvasH
	if cw <= 0 || ch <= 0 {
		cw, ch = 1000, 600
	}
	gw, gh := fitExact5x3(cw, ch)
	playmod := a.snapshotPlaymodOverlayBGRA(gw, gh)
	pvp := a.snapshotPVPOverlayBGRA(gw, gh)
	status := a.readStatusText()
	compat := a.ch != nil && a.ch.hdr != nil && atomic.LoadInt32(&a.ch.hdr.CompatCapture) != 0

	a.renderMu.Lock()
	a.renderState = liveCanvasRenderSnapshot{
		CanvasW:       cw,
		CanvasH:       ch,
		CompatCapture: compat,
		StatusText:    status,
		Cursor:        cur,
		Playmod:       playmod,
		PVP:           pvp,
	}
	a.renderMu.Unlock()

	if requestRender {
		if a.gpuActive.Load() && a.gpuCtrl != nil {
			a.gpuCtrl.RequestRender()
		} else if a.hwnd != 0 {
			procInvalidateRect.Call(a.hwnd, 0, 0)
		}
	}
}

func (a *liveCanvasApp) tick() {
	if a.hwnd == 0 || a.ch == nil || a.ch.hdr == nil {
		return
	}
	hdr := a.ch.hdr
	if atomic.LoadInt32(&hdr.Shutdown) != 0 {
		procDestroyWindow.Call(a.hwnd)
		return
	}

	needRender := false

	lSeq := atomic.LoadUint32(&hdr.LayoutSeq)
	if lSeq != a.lastLayoutSeq {
		a.lastLayoutSeq = lSeq
		if a.syncPlacement(false) {
			needRender = true
		}
		a.syncTimerCadenceOnUI()
	}

	if a.gpuCtrl != nil {
		if tSeq := atomic.LoadUint32(&hdr.TargetSeq); tSeq != a.lastTargetSeq {
			a.lastTargetSeq = tSeq
			a.gpuCtrl.NudgeTarget()
			a.syncTimerCadenceOnUI()
		}
	}

	if a.pollPVPOverlay() {
		needRender = true
	}
	if a.pollPlaymodOverlay() {
		needRender = true
	}

	cur := a.sampleCursorState()
	if cur.Shown != a.lastCurShown || (cur.Shown && (cur.TipX != a.lastCurX || cur.TipY != a.lastCurY || cur.HCursor != a.lastCurHandle)) {
		a.lastCurShown = cur.Shown
		a.lastCurX = cur.TipX
		a.lastCurY = cur.TipY
		a.lastCurHandle = cur.HCursor
		a.lastCurMoveAt = time.Now()
		a.syncTimerCadenceOnUI()
		needRender = true
	} else if a.curTimerMS == liveCanvasCursorTimerMS {
		a.syncTimerCadenceOnUI()
	}

	curStatus := a.readStatusText()
	if curStatus != a.lastStatusText {
		a.lastStatusText = curStatus
		needRender = true
	}

	curCompat := atomic.LoadInt32(&hdr.CompatCapture) != 0
	if curCompat != a.lastCompat {
		a.lastCompat = curCompat
		needRender = true
	}

	if needRender {
		a.updateRenderSnapshotWithCursorOnUI(cur, true)
	}
}

func (a *liveCanvasApp) readStatusText() string {
	hdr := a.ch.hdr
	n := int(atomic.LoadInt32(&hdr.StatusLen))
	if n <= 0 {
		return ""
	}
	if n > len(hdr.StatusUTF8) {
		n = len(hdr.StatusUTF8)
	}
	return string(hdr.StatusUTF8[:n])
}

func (a *liveCanvasApp) fallbackStatusText() string {
	a.gpuErrMu.RLock()
	errTxt := a.gpuErrText
	a.gpuErrMu.RUnlock()
	if errTxt != "" {
		return errTxt
	}
	return a.readStatusText()
}

func (a *liveCanvasApp) paintFallbackGDI(hdc uintptr) {
	if a.hwnd == 0 || hdc == 0 {
		return
	}
	var cr rect
	procGetClientRect.Call(a.hwnd, uintptr(unsafe.Pointer(&cr)))
	cw := int(cr.Right - cr.Left)
	ch := int(cr.Bottom - cr.Top)
	if cw <= 0 || ch <= 0 {
		return
	}
	paintCanvasStatusCardOnDC(hdc, cw, ch, getDPI(a.hwnd), a.fallbackStatusText())
}

func liveCanvasWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	a := gLiveCanvasApp
	switch m {
	case wmMouseActivate:
		return maNoActivate
	case wmEraseBkgnd:
		return 1

	case wmDpiChanged:
		return 0

	case wmTimerLC, wmLiveCanvasWake:
		if a != nil {
			a.tick()
		}
		return 0

	case wmLiveCanvasShutdown:
		procDestroyWindow.Call(hwnd)
		return 0

	case wmPaint:
		if a != nil {
			var ps paintStruct
			hdc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			if a.gpuActive.Load() {
				if a.gpuCtrl != nil {
					a.gpuCtrl.RequestRender()
				}
			} else {
				a.paintFallbackGDI(hdc)
			}
			procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			return 0
		}

	case wmPrintClientLC:
		if a != nil && wParam != 0 && !a.gpuActive.Load() {
			a.paintFallbackGDI(wParam)
			return 0
		}

	case wmClose:
		if a != nil && a.ch != nil && a.ch.hdr != nil && atomic.LoadInt32(&a.ch.hdr.Shutdown) == 0 {
			a.syncPlacement(true)
			return 0
		}
		procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		procPostQuitMessage.Call(0)
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}

type liveCanvasOutputCapture struct {
	mu       sync.Mutex
	lastLine string
	done     chan struct{}
}

func startLiveCanvasOutputCapture(pid int, outR *os.File) *liveCanvasOutputCapture {
	done := make(chan struct{})
	c := &liveCanvasOutputCapture{done: done}
	if outR == nil {
		close(done)
		return c
	}
	mirrorStderr := isUsableStdHandle(os.Stderr)
	go func() {
		defer close(done)
		defer outR.Close()
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 0, 16*1024), 256*1024)
		for sc.Scan() {
			raw := sc.Text()
			if mirrorStderr {
				_, _ = os.Stderr.WriteString(raw + "\n")
			}
			clean := diaglog.SanitizeLine(raw, 300)
			if clean == "" {
				continue
			}
			diaglog.RecordEvent("[live-canvas pid=%d] %s", pid, clean)
			c.mu.Lock()
			if c.lastLine == "" || strings.Contains(strings.ToLower(clean), "exception") ||
				strings.Contains(strings.ToLower(clean), "panic") ||
				strings.Contains(strings.ToLower(clean), "fatal") ||
				strings.Contains(strings.ToLower(clean), "failed") ||
				!strings.Contains(strings.ToLower(c.lastLine), "exception") {
				c.lastLine = clean
			}
			c.mu.Unlock()
		}
	}()
	return c
}

func (c *liveCanvasOutputCapture) Wait(timeout time.Duration) {
	if c == nil || c.done == nil {
		return
	}
	select {
	case <-c.done:
	case <-time.After(timeout):
	}
}

func (c *liveCanvasOutputCapture) LastLine() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastLine
}

func startLiveCanvasCmd(exePath, shmName string, compatCapture bool) (*exec.Cmd, *os.File, error) {
	tryStart := func(withPipe bool) (*exec.Cmd, *os.File, error) {
		args := []string{
			"--live-canvas",
			"--shm", shmName,
			"--parent-pid", strconv.Itoa(os.Getpid()),
		}
		if compatCapture {
			args = append(args, "--compat-capture")
		}
		cmd := exec.Command(exePath, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindowFlag}
		var outR, outW *os.File
		if withPipe {
			if r, w, pErr := os.Pipe(); pErr == nil {
				outR, outW = r, w
				cmd.Stdout = outW
				cmd.Stderr = outW
			}
		}
		err := cmd.Start()
		if outW != nil {
			_ = outW.Close()
		}
		if err != nil {
			if outR != nil {
				_ = outR.Close()
			}
			return nil, nil, err
		}
		return cmd, outR, nil
	}

	cmd, outR, err := tryStart(true)
	if err == nil {
		return cmd, outR, nil
	}
	if errors.Is(err, errInvalidHandle) {
		return tryStart(false)
	}
	return nil, nil, err
}

// liveCanvasHost owns the lightweight metadata SHM channel and isolated --live-canvas subprocess
// lifecycle. Hardware WGC crashes are retried briefly without silently falling back to GDI PrintWindow;
// repeated hardware failures surface an explicit recommendation to use zero-overhead region capture.
type liveCanvasHost struct {
	mu           sync.Mutex
	seq          uint64
	ch           *liveCanvasChannel
	cmd          *exec.Cmd
	doneCh       chan struct{}
	wantRunning  bool
	crashRetries int
	lastExePath  string
	lastJob      *worker.ProcessJob
	lastInitFn   func(ch *liveCanvasChannel)
	lastErr      string
	onStateDiff  func()
}

func newLiveCanvasHost(onStateDiff func()) *liveCanvasHost {
	return &liveCanvasHost{onStateDiff: onStateDiff}
}

func (h *liveCanvasHost) DesiredMode() int32 {
	return liveCaptureModeWGCHW
}

// recordUnexpectedExitLocked updates retry policy after an unexpected --live-canvas exit.
// Never downgrades silently to GDI PrintWindow. Returns (shouldRespawn, backoff, nextMode).
func (h *liveCanvasHost) recordUnexpectedExitLocked(exitDesc string) (bool, time.Duration, int32) {
	if !h.wantRunning {
		return false, 0, liveCaptureModeWGCHW
	}
	h.crashRetries++
	if h.crashRetries <= liveCanvasMaxUnexpectedRetries {
		return true, time.Duration(h.crashRetries) * 500 * time.Millisecond, liveCaptureModeWGCHW
	}
	h.lastErr = fmt.Sprintf("硬件加速直播画布异常退出（%s）；建议关闭画布并改用抖音伴侣/OBS「区域采集」（零开销）", exitDesc)
	return false, 0, liveCaptureModeWGCHW
}

func (h *liveCanvasHost) EnsureRunning(exePath string, job *worker.ProcessJob, initFn func(ch *liveCanvasChannel)) error {
	h.mu.Lock()
	h.wantRunning = true
	h.lastExePath = exePath
	h.lastJob = job
	if initFn != nil {
		h.lastInitFn = initFn
	}
	if h.ch != nil {
		ch := h.ch
		h.mu.Unlock()
		if initFn != nil {
			initFn(ch)
		}
		return nil
	}

	h.seq++
	shmName := fmt.Sprintf("Local\\DDTHubLiveCanvas_%d_%d", os.Getpid(), h.seq)
	ch, err := createLiveCanvasChannel(shmName)
	if err != nil {
		h.lastErr = err.Error()
		h.mu.Unlock()
		return err
	}
	atomic.StoreInt32(&ch.hdr.CaptureMode, liveCaptureModeWGCHW)
	if initFn != nil {
		initFn(ch)
	}

	// Skip spawning a subprocess when running inside `go test` (`*.test.exe`), while keeping the real
	// shared-memory channel live for unit test verification.
	if strings.HasSuffix(strings.ToLower(exePath), ".test.exe") {
		h.ch = ch
		h.lastErr = ""
		h.mu.Unlock()
		return nil
	}

	compat := ch.CompatCapture()
	cmd, outR, err := startLiveCanvasCmd(exePath, shmName, compat)
	if err != nil {
		ch.Close()
		h.lastErr = fmt.Sprintf("启动直播画布进程失败: %v", err)
		h.mu.Unlock()
		return err
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	if job != nil && pid > 0 {
		_ = job.AssignPID(pid)
	}
	outCap := startLiveCanvasOutputCapture(pid, outR)
	diaglog.RecordEvent("[live-canvas] spawned pid=%d mode=wgc_hw pipeline=gpu_zero_copy compat=%v", pid, compat)

	doneCh := make(chan struct{})
	h.ch = ch
	h.cmd = cmd
	h.doneCh = doneCh
	h.lastErr = ""
	onDiff := h.onStateDiff
	h.mu.Unlock()

	go func(c *liveCanvasChannel, done chan struct{}) {
		lastReady := false
		var lastSeq uint32
		ticker := time.NewTicker(120 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				ready := c.IsCanvasReady()
				_, _, _, _, stSeq := c.CaptureStatus()
				if ready != lastReady || stSeq != lastSeq {
					lastReady = ready
					lastSeq = stSeq
					if onDiff != nil {
						onDiff()
					}
				}
			}
		}
	}(ch, doneCh)

	go func(proc *exec.Cmd, c *liveCanvasChannel, done chan struct{}, capOut *liveCanvasOutputCapture) {
		waitErr := proc.Wait()
		if capOut != nil {
			capOut.Wait(350 * time.Millisecond)
		}
		shutdownReq := c.IsShutdownRequested()
		close(done) // Stop can now close its mapping.
		var respawn bool
		var delay time.Duration
		var respawnExe string
		var respawnJob *worker.ProcessJob
		var respawnInit func(ch *liveCanvasChannel)

		h.mu.Lock()
		wasCurrent := (h.cmd == proc)
		if wasCurrent {
			h.cmd = nil
			h.doneCh = nil
			if h.ch == c {
				h.ch.Close()
				h.ch = nil
			}
			if !shutdownReq && h.wantRunning {
				exitDesc := formatWorkerExitError(waitErr)
				tail := ""
				if capOut != nil {
					tail = capOut.LastLine()
				}
				if tail != "" {
					diaglog.RecordEvent("[live-canvas] unexpected exit: %s | last=%s", exitDesc, tail)
				} else {
					diaglog.RecordEvent("[live-canvas] unexpected exit: %s", exitDesc)
				}
				respawn, delay, _ = h.recordUnexpectedExitLocked(exitDesc)
				if respawn {
					respawnExe = h.lastExePath
					respawnJob = h.lastJob
					respawnInit = h.lastInitFn
				}
			}
		}
		h.mu.Unlock()

		if onDiff != nil {
			onDiff()
		}
		if respawn && respawnExe != "" {
			time.AfterFunc(delay, func() {
				h.mu.Lock()
				stillWant := h.wantRunning && h.ch == nil
				h.mu.Unlock()
				if !stillWant {
					return
				}
				if err := h.EnsureRunning(respawnExe, respawnJob, respawnInit); err != nil {
					diaglog.RecordEvent("[live-canvas] auto-respawn failed: %v", err)
				}
				if onDiff != nil {
					onDiff()
				}
			})
		}
	}(cmd, ch, doneCh, outCap)

	return nil
}

func (h *liveCanvasHost) Stop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.wantRunning = false
	h.crashRetries = 0
	ch := h.ch
	cmd := h.cmd
	doneCh := h.doneCh
	h.ch = nil
	h.cmd = nil
	h.doneCh = nil
	h.lastErr = ""
	h.mu.Unlock()

	if ch != nil {
		ch.RequestShutdown()
	}
	if cmd != nil && doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(600 * time.Millisecond):
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			select {
			case <-doneCh:
			case <-time.After(400 * time.Millisecond):
			}
		}
	}
	if ch != nil {
		ch.Close()
	}
}

func (h *liveCanvasHost) Channel() *liveCanvasChannel {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	ch := h.ch
	h.mu.Unlock()
	return ch
}

type liveCanvasInfo struct {
	Active            bool
	Ready             bool
	CaptureRunning    bool
	CaptureBorderless bool
	CaptureBackend    int32
	LastError         string
}

func (h *liveCanvasHost) PerfStats() liveCanvasPerfStats {
	if h == nil {
		return liveCanvasPerfStats{}
	}
	ch := h.Channel()
	if ch == nil {
		return liveCanvasPerfStats{}
	}
	return ch.ReadPerfStats()
}

func (c *liveCanvasChannel) WritePerfStats(st liveCanvasPerfStats) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hdr == nil {
		return
	}
	atomic.StoreUint64(&c.hdr.PerfPresentCount, st.PresentCount)
	atomic.StoreUint64(&c.hdr.PerfWGCFrameCount, st.WGCFrameCount)
	atomic.StoreUint64(&c.hdr.PerfCoalescedCount, st.CoalescedCount)
	atomic.StoreUint32(&c.hdr.PerfAvgPresentUs, st.AvgPresentUs)
	atomic.StoreUint32(&c.hdr.PerfMaxPresentUs, st.MaxPresentUs)
	atomic.StoreUint32(&c.hdr.PerfPresentFPSx10, uint32(st.PresentFPS*10.0+0.5))
}

func (c *liveCanvasChannel) ReadPerfStats() liveCanvasPerfStats {
	if c == nil {
		return liveCanvasPerfStats{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hdr == nil {
		return liveCanvasPerfStats{}
	}
	return liveCanvasPerfStats{
		PresentCount:   atomic.LoadUint64(&c.hdr.PerfPresentCount),
		WGCFrameCount:  atomic.LoadUint64(&c.hdr.PerfWGCFrameCount),
		CoalescedCount: atomic.LoadUint64(&c.hdr.PerfCoalescedCount),
		AvgPresentUs:   atomic.LoadUint32(&c.hdr.PerfAvgPresentUs),
		MaxPresentUs:   atomic.LoadUint32(&c.hdr.PerfMaxPresentUs),
		PresentFPS:     float64(atomic.LoadUint32(&c.hdr.PerfPresentFPSx10)) / 10.0,
	}
}

func (h *liveCanvasHost) Info() liveCanvasInfo {
	if h == nil {
		return liveCanvasInfo{}
	}
	h.mu.Lock()
	ch := h.ch
	lastErr := h.lastErr
	h.mu.Unlock()
	if ch == nil {
		return liveCanvasInfo{LastError: lastErr}
	}
	run, bl, backend, capErr, _ := ch.CaptureStatus()
	if lastErr == "" {
		lastErr = capErr
	}
	return liveCanvasInfo{
		Active:            true,
		Ready:             ch.IsCanvasReady(),
		CaptureRunning:    run,
		CaptureBorderless: bl,
		CaptureBackend:    backend,
		LastError:         lastErr,
	}
}
