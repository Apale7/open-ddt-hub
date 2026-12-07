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

	liveCanvasHeaderSize  = 1024
	liveCanvasMaxW        = 1500
	liveCanvasMaxH        = 900
	liveCanvasSlotBytes   = liveCanvasMaxW * liveCanvasMaxH * 4
	liveCanvasOverlaySize = 32768
	liveCanvasTotalSize   = liveCanvasHeaderSize + liveCanvasSlotBytes*2 + liveCanvasOverlaySize

	liveCanvasPageRW      = 0x04
	liveCanvasMapAllAcc   = 0x000F001F
	liveCanvasInvalidH    = ^uintptr(0)
	halftoneStretchMode   = 4
	cursorShowingFlag     = 0x00000001
	diNormalFlag          = 0x0003
	smCxCursorMetric      = 13
	smCyCursorMetric      = 14
	smXVirtualScreenLC    = 76
	smYVirtualScreenLC    = 77
	wsCaptionLC           = 0x00C00000
	wsSysMenuLC           = 0x00080000
	wsExAppWindowLC       = 0x00040000
	hwndBottomLC          = uintptr(1)
	wmTimerLC             = 0x0113
	wmPrintClientLC       = 0x0318
	wmLiveCanvasWake      = wmApp + 310
	wmLiveCanvasShutdown  = wmApp + 311
	liveCanvasTimerID     = 1
	liveCanvasTimerMS     = 16 // 60Hz lightweight cursor + frame freshness check
	synchronizeAccessLC   = 0x00100000
	infiniteWaitLC        = 0xFFFFFFFF
	coInitApartmentLC     = 0x2
	clsCtxInprocServerLC  = 0x1
	psSolidLC             = 0
)

var (
	procSetDIBitsToDevice  = modGdi32.NewProc("SetDIBitsToDevice")
	procStretchDIBits      = modGdi32.NewProc("StretchDIBits")
	procSetStretchBltMode  = modGdi32.NewProc("SetStretchBltMode")
	procSetBrushOrgEx      = modGdi32.NewProc("SetBrushOrgEx")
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

// paintLiveFrameGDI blits a top-down 32bpp BGRA frame into dstRC on memDC.
// Uses zero-scaling SetDIBitsToDevice on 1:1 exact matches and HALFTONE StretchDIBits otherwise.
func paintLiveFrameGDI(memDC uintptr, dstRC rect, pixels []byte, srcW, srcH int) bool {
	dstW := int(dstRC.Right - dstRC.Left)
	dstH := int(dstRC.Bottom - dstRC.Top)
	if memDC == 0 || dstW <= 0 || dstH <= 0 || srcW <= 0 || srcH <= 0 || len(pixels) < srcW*srcH*4 {
		return false
	}
	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = int32(srcW)
	bmi.BmiHeader.BiHeight = -int32(srcH) // top-down BGRA
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB

	pixPtr := uintptr(unsafe.Pointer(&pixels[0]))
	bmiPtr := uintptr(unsafe.Pointer(&bmi))
	if dstW == srcW && dstH == srcH {
		r, _, _ := procSetDIBitsToDevice.Call(
			memDC,
			uintptr(int32(dstRC.Left)),
			uintptr(int32(dstRC.Top)),
			uintptr(uint32(srcW)),
			uintptr(uint32(srcH)),
			0, 0,
			0,
			uintptr(uint32(srcH)),
			pixPtr,
			bmiPtr,
			dibRGBColors,
		)
		return r != 0
	}

	procSetStretchBltMode.Call(memDC, halftoneStretchMode)
	procSetBrushOrgEx.Call(memDC, 0, 0, 0)
	r, _, _ := procStretchDIBits.Call(
		memDC,
		uintptr(int32(dstRC.Left)),
		uintptr(int32(dstRC.Top)),
		uintptr(int32(dstW)),
		uintptr(int32(dstH)),
		0, 0,
		uintptr(int32(srcW)),
		uintptr(int32(srcH)),
		pixPtr,
		bmiPtr,
		dibRGBColors,
		srcCopy,
	)
	return r != 0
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
	// Classic Windows 11/10 arrow silhouette normalized around tip (0,0) at ~19px tall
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

// Draw composites either the real live OS cursor (arrow/hand/I-beam/custom skin) via DrawIconEx
// or falls back to a crisp vector Windows arrow pointer at the exact mapped game coordinate.
func (d *liveCursorDrawer) Draw(memDC uintptr, tipX, tipY int, hCursor uintptr, scale float64) {
	if memDC == 0 {
		return
	}
	if scale < 0.65 {
		scale = 0.65
	} else if scale > 2.0 {
		scale = 2.0
	}
	if hCursor != 0 {
		baseW, _, _ := procGetSystemMetricsLC.Call(smCxCursorMetric)
		baseH, _, _ := procGetSystemMetricsLC.Call(smCyCursorMetric)
		if baseW == 0 {
			baseW = 32
		}
		if baseH == 0 {
			baseH = 32
		}
		drawW := int(float64(baseW)*scale + 0.5)
		drawH := int(float64(baseH)*scale + 0.5)
		if drawW < 20 {
			drawW = 20
		} else if drawW > 56 {
			drawW = 56
		}
		if drawH < 20 {
			drawH = 20
		} else if drawH > 56 {
			drawH = 56
		}
		hotX, hotY := d.hotspotFor(hCursor)
		scaledHotX := int(float64(hotX)*float64(drawW)/float64(baseW) + 0.5)
		scaledHotY := int(float64(hotY)*float64(drawH)/float64(baseH) + 0.5)
		ok, _, _ := procDrawIconExLC.Call(
			memDC,
			uintptr(int32(tipX-scaledHotX)),
			uintptr(int32(tipY-scaledHotY)),
			hCursor,
			uintptr(int32(drawW)),
			uintptr(int32(drawH)),
			0,
			0,
			diNormalFlag,
		)
		if ok != 0 {
			return
		}
	}
	drawFallbackVectorCursor(memDC, tipX, tipY, scale)
}

// liveCanvasHeader sits at offset 0 of the cross-process shared memory mapping (<= 1024 bytes).
type liveCanvasHeader struct {
	Shutdown      int32
	DarkTitlebar  int32
	MainHWND      uint64
	MainVisible   int32
	MainLeft      int32
	MainTop       int32
	MainRight     int32
	MainBottom    int32
	StageLeft     int32
	StageTop      int32
	StageRight    int32
	StageBottom   int32
	CanvasW       int32
	CanvasH       int32
	CursorEnabled int32
	HasTarget     int32
	IsLocked      int32
	LayoutSeq     uint32
	ActiveSlot    uint32
	FrameW        int32
	FrameH        int32
	FrameSeq      uint64
	CanvasHWND    uint64
	CanvasReady   int32
	StatusLen     int32
	StatusUTF8    [192]byte
	PVPOverlaySeq uint64
	PVPOverlayLen int32

	// Isolated capture target & supervisor control (written by main shell -> read by --live-canvas)
	TargetHWND        uint64
	CaptureMode       int32 // 0=wgc_hw, 1=wgc_warp, 2=gdi
	BackdropWanted    int32
	TargetSeq         uint32
	TargetSessionLen  int32
	TargetSessionUTF8 [48]byte

	// Capture runtime status (written by --live-canvas -> read by main shell)
	CaptureRunning    int32
	CaptureBorderless int32
	CaptureBackend    int32 // 0=none, 1=wgc_hw, 2=wgc_warp, 3=gdi
	CaptureStateSeq   uint32
	CaptureErrLen     int32
	CaptureErrUTF8    [192]byte
	FrameSessionLen   int32
	FrameSessionUTF8  [48]byte
}

// liveCanvasChannel wraps a double-buffered Windows shared memory section transferring
// captured BGRA game frames and main-shell geometry to the isolated --live-canvas subprocess.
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
	// Zero header cleanly on creation.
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

func (c *liveCanvasChannel) slotBytes(slot uint32) []byte {
	off := uintptr(liveCanvasHeaderSize) + uintptr(slot&1)*uintptr(liveCanvasSlotBytes)
	return unsafe.Slice((*byte)(unsafe.Add(wgcNativePtr(c.base), off)), liveCanvasSlotBytes)
}

func (c *liveCanvasChannel) pvpOverlayBytes() []byte {
	off := uintptr(liveCanvasHeaderSize) + uintptr(liveCanvasSlotBytes*2)
	return unsafe.Slice((*byte)(unsafe.Add(wgcNativePtr(c.base), off)), liveCanvasOverlaySize)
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
	c.mu.Unlock()
	if hdr == nil {
		return
	}
	atomic.StoreInt32(&hdr.Shutdown, 1)
	if hw := uintptr(atomic.LoadUint64(&hdr.CanvasHWND)); hw != 0 {
		procPostMessageW.Call(hw, wmLiveCanvasShutdown, 0, 0)
	}
}

func (c *liveCanvasChannel) WakeCanvas() {
	if c == nil {
		return
	}
	c.mu.Lock()
	hdr := c.hdr
	c.mu.Unlock()
	if hdr == nil {
		return
	}
	if hw := uintptr(atomic.LoadUint64(&hdr.CanvasHWND)); hw != 0 {
		procPostMessageW.Call(hw, wmLiveCanvasWake, 0, 0)
	}
}

func (c *liveCanvasChannel) IsCanvasReady() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	hdr := c.hdr
	c.mu.Unlock()
	if hdr == nil {
		return false
	}
	return atomic.LoadInt32(&hdr.CanvasReady) != 0
}

func (c *liveCanvasChannel) IsShutdownRequested() bool {
	if c == nil {
		return true
	}
	c.mu.Lock()
	hdr := c.hdr
	c.mu.Unlock()
	if hdr == nil {
		return true
	}
	return atomic.LoadInt32(&hdr.Shutdown) != 0
}

func (c *liveCanvasChannel) SetCaptureTarget(targetHWND uintptr, sessionID string, mode int32, backdropWanted bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	hdr := c.hdr
	if hdr == nil {
		c.mu.Unlock()
		return
	}
	var bd int32
	if backdropWanted {
		bd = 1
	}
	sb := []byte(sessionID)
	if len(sb) > len(hdr.TargetSessionUTF8) {
		sb = sb[:len(hdr.TargetSessionUTF8)]
	}
	copy(hdr.TargetSessionUTF8[:], sb)
	atomic.StoreInt32(&hdr.TargetSessionLen, int32(len(sb)))
	atomic.StoreUint64(&hdr.TargetHWND, uint64(targetHWND))
	atomic.StoreInt32(&hdr.CaptureMode, mode)
	atomic.StoreInt32(&hdr.BackdropWanted, bd)
	atomic.AddUint32(&hdr.TargetSeq, 1)
	hw := uintptr(atomic.LoadUint64(&hdr.CanvasHWND))
	c.mu.Unlock()

	if hw != 0 {
		procPostMessageW.Call(hw, wmLiveCanvasWake, 0, 0)
	}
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

// ReadActiveFrame safely invokes fn with the currently active top-down BGRA frame in shared memory.
func (c *liveCanvasChannel) ReadActiveFrame(fn func(pixels []byte, fw, fh int, seq uint64, sessionID string)) bool {
	if c == nil || fn == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	hdr := c.hdr
	if hdr == nil || c.base == 0 {
		return false
	}
	fw := int(atomic.LoadInt32(&hdr.FrameW))
	fh := int(atomic.LoadInt32(&hdr.FrameH))
	if fw <= 0 || fh <= 0 || fw > liveCanvasMaxW || fh > liveCanvasMaxH {
		return false
	}
	slot := atomic.LoadUint32(&hdr.ActiveSlot) & 1
	seq := atomic.LoadUint64(&hdr.FrameSeq)
	var sid string
	if n := int(atomic.LoadInt32(&hdr.FrameSessionLen)); n > 0 {
		if n > len(hdr.FrameSessionUTF8) {
			n = len(hdr.FrameSessionUTF8)
		}
		sid = string(hdr.FrameSessionUTF8[:n])
	}
	pix := c.slotBytes(slot)
	need := fw * fh * 4
	if len(pix) < need {
		return false
	}
	fn(pix[:need], fw, fh, seq, sid)
	return true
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

// PublishBGRA writes a top-down 32bpp BGRA frame into the inactive shared-memory slot
// (downscaling cleanly if > 1500x900) and atomically swaps ActiveSlot + FrameSeq.
func (c *liveCanvasChannel) PublishBGRA(src []byte, srcW, srcH int) {
	c.PublishBGRAForSession(src, srcW, srcH, "")
}

// PublishBGRAForSession writes a top-down 32bpp BGRA frame tagged with sessionID into the inactive
// shared-memory slot, wakes the canvas window, and optionally notifies mainHWND when backdrop mirroring is enabled.
func (c *liveCanvasChannel) PublishBGRAForSession(src []byte, srcW, srcH int, sessionID string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	hdr := c.hdr
	if hdr == nil {
		c.mu.Unlock()
		return
	}
	if srcW <= 0 || srcH <= 0 || len(src) < srcW*srcH*4 {
		atomic.StoreInt32(&hdr.FrameW, 0)
		atomic.StoreInt32(&hdr.FrameH, 0)
		atomic.StoreInt32(&hdr.FrameSessionLen, 0)
		atomic.AddUint64(&hdr.FrameSeq, 1)
		hw := uintptr(atomic.LoadUint64(&hdr.CanvasHWND))
		var mainHW uintptr
		if atomic.LoadInt32(&hdr.BackdropWanted) != 0 {
			mainHW = uintptr(atomic.LoadUint64(&hdr.MainHWND))
		}
		c.mu.Unlock()
		if hw != 0 {
			procPostMessageW.Call(hw, wmLiveCanvasWake, 0, 0)
		}
		if mainHW != 0 {
			procPostMessageW.Call(mainHW, wmShellLiveFrame, 0, 0)
		}
		return
	}

	nextSlot := 1 - (atomic.LoadUint32(&hdr.ActiveSlot) & 1)
	dst := c.slotBytes(nextSlot)
	outW, outH := copyFitBGRA(dst, src, srcW, srcH, liveCanvasMaxW, liveCanvasMaxH)
	sb := []byte(sessionID)
	if len(sb) > len(hdr.FrameSessionUTF8) {
		sb = sb[:len(hdr.FrameSessionUTF8)]
	}
	copy(hdr.FrameSessionUTF8[:], sb)
	atomic.StoreInt32(&hdr.FrameSessionLen, int32(len(sb)))
	atomic.StoreInt32(&hdr.FrameW, int32(outW))
	atomic.StoreInt32(&hdr.FrameH, int32(outH))
	atomic.StoreUint32(&hdr.ActiveSlot, nextSlot)
	atomic.AddUint64(&hdr.FrameSeq, 1)
	hw := uintptr(atomic.LoadUint64(&hdr.CanvasHWND))
	var mainHW uintptr
	if atomic.LoadInt32(&hdr.BackdropWanted) != 0 {
		mainHW = uintptr(atomic.LoadUint64(&hdr.MainHWND))
	}
	c.mu.Unlock()

	if hw != 0 {
		procPostMessageW.Call(hw, wmLiveCanvasWake, 0, 0)
	}
	if mainHW != 0 {
		procPostMessageW.Call(mainHW, wmShellLiveFrame, 0, 0)
	}
}

// copyFitBGRA copies src (srcW x srcH BGRA) into dst, capping dimensions within maxW x maxH
// using fast integer nearest-neighbor scaling only when oversized (e.g. 4K displays).
func copyFitBGRA(dst, src []byte, srcW, srcH, maxW, maxH int) (int, int) {
	if srcW <= 0 || srcH <= 0 || len(src) < srcW*srcH*4 {
		return 0, 0
	}
	if srcW <= maxW && srcH <= maxH {
		need := srcW * srcH * 4
		if len(dst) < need {
			return 0, 0
		}
		copy(dst[:need], src[:need])
		return srcW, srcH
	}
	dstW, dstH := srcW, srcH
	if dstW > maxW {
		dstH = (dstH*maxW + dstW/2) / dstW
		dstW = maxW
	}
	if dstH > maxH {
		dstW = (dstW*maxH + dstH/2) / dstH
		dstH = maxH
	}
	if dstW < 1 {
		dstW = 1
	}
	if dstH < 1 {
		dstH = 1
	}
	need := dstW * dstH * 4
	if len(dst) < need {
		return 0, 0
	}
	srcStride := srcW * 4
	dstStride := dstW * 4
	for y := 0; y < dstH; y++ {
		sy := (y * srcH) / dstH
		sRow := src[sy*srcStride : (sy+1)*srcStride]
		dRow := dst[y*dstStride : (y+1)*dstStride]
		for x := 0; x < dstW; x++ {
			sx := (x * srcW) / dstW
			si := sx * 4
			di := x * 4
			dRow[di] = sRow[si]
			dRow[di+1] = sRow[si+1]
			dRow[di+2] = sRow[si+2]
			dRow[di+3] = sRow[si+3]
		}
	}
	return dstW, dstH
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
	// ITaskbarList::HrInit (vtable slot 3), ITaskbarList::DeleteTab (vtable slot 5)
	if wgcHRSucceeded(wgcComCall(tbl, 3)) {
		wgcComCall(tbl, 5, hwnd)
	}
}

type liveCanvasApp struct {
	ch      *liveCanvasChannel
	hwnd    uintptr
	cursor  *liveCursorDrawer
	capCtrl *liveMirrorController

	curCanvasW int
	curCanvasH int
	curOuterW  int
	curOuterH  int
	curDark    bool
	lastPosX   int32
	lastPosY   int32
	lastBehind uintptr
	hasPos     bool

	lastLayoutSeq  uint32
	lastTargetSeq  uint32
	lastFrameSeq   uint64
	lastCurShown   bool
	lastCurX       int
	lastCurY       int
	lastCurHandle  uintptr
	lastStageW     int
	lastStageH     int
	curShowNow     bool
	curTipX        int
	curTipY        int
	curHandleNow   uintptr
	curScaleNow    float64
	lastStatusText string
	pvp            liveCanvasPVPState
}

var gLiveCanvasApp *liveCanvasApp

// RunLiveCanvas runs the isolated --live-canvas subprocess hosting the fixed-resolution,
// tucked-behind-mainHWND capture window ("直播画布") for Douyin Live Companion & OBS Window Capture.
func RunLiveCanvas(shmName string, parentPID int) int {
	if strings.TrimSpace(shmName) == "" {
		return 1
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

	app := &liveCanvasApp{
		ch:     ch,
		cursor: newLiveCursorDrawer(),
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
	exStyle := uintptr(wsExAppWindowLC)
	dpi := getDPI(uintptr(atomic.LoadUint64(&ch.hdr.MainHWND)))
	rc := rect{Right: int32(cw), Bottom: int32(chPx)}
	adjustRectForDPI(&rc, style, exStyle, dpi)
	outerW := int(rc.Right - rc.Left)
	outerH := int(rc.Bottom - rc.Top)

	initX, initY := app.computeTargetXY(outerW, outerH)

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

	// Show non-activating, tuck cleanly behind mainHWND, and hide Taskbar button while preserving
	// all standard Win32 Window Capture attributes (WS_VISIBLE, !IsIconic, WS_EX_APPWINDOW, GW_OWNER=0).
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

	// Watch parent PID so the canvas subprocess exits immediately even if parent crashes abnormally.
	if parentPID > 0 {
		go watchParentPID(parentPID, hwnd, ch)
	}

	// Run WGC / WARP / GDI capture strictly inside this isolated --live-canvas subprocess so any
	// OS/driver-level graphics capture fault can never crash the main shell or running game sessions.
	localFrames := &liveFrameStore{}
	var capCtrl *liveMirrorController
	capCtrl = newLiveMirrorController(
		localFrames,
		func() liveMirrorTarget {
			targetHW, targetSID, mode, ok := ch.ReadCaptureTarget()
			if !ok {
				return liveMirrorTarget{Enabled: false}
			}
			return liveMirrorTarget{
				Enabled:   true,
				Mode:      mode,
				SessionID: targetSID,
				HWND:      targetHW,
			}
		},
		func() {
			wrote := localFrames.ReadFrame(func(pix []byte, fw, fh int, _ uint64, sid string) {
				ch.PublishBGRAForSession(pix, fw, fh, sid)
			})
			if !wrote {
				ch.PublishBGRAForSession(nil, 0, 0, "")
			}
		},
		func() {
			if capCtrl == nil {
				return
			}
			rt := capCtrl.RuntimeState()
			ch.SetCaptureStatus(rt.Running, rt.Borderless, rt.Backend, rt.LastError)
		},
	)
	app.capCtrl = capCtrl
	capCtrl.Start()
	defer capCtrl.Stop()

	procSetTimerLC.Call(hwnd, liveCanvasTimerID, liveCanvasTimerMS, 0)
	defer procKillTimerLC.Call(hwnd, liveCanvasTimerID)
	defer app.closePVPOverlay()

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

func (a *liveCanvasApp) computeTargetXY(outerW, outerH int) (int32, int32) {
	hdr := a.ch.hdr
	mainVis := atomic.LoadInt32(&hdr.MainVisible) != 0
	ml := atomic.LoadInt32(&hdr.MainLeft)
	mt := atomic.LoadInt32(&hdr.MainTop)
	mr := atomic.LoadInt32(&hdr.MainRight)
	mb := atomic.LoadInt32(&hdr.MainBottom)
	if mainVis && mr > ml && mb > mt {
		cx := ml + ((mr-ml)-int32(outerW))/2
		cy := mt + ((mb-mt)-int32(outerH))/2
		return cx, cy
	}
	// Main window minimized/hidden -> park strictly outside all virtual monitors (still WS_VISIBLE, non-iconic)
	vx, _, _ := procGetSystemMetricsLC.Call(smXVirtualScreenLC)
	vy, _, _ := procGetSystemMetricsLC.Call(smYVirtualScreenLC)
	return int32(int(int32(vx)) - outerW - 240), int32(int(int32(vy)) - outerH - 240)
}

func (a *liveCanvasApp) syncPlacement(force bool) {
	if a.hwnd == 0 || a.ch == nil || a.ch.hdr == nil {
		return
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

	tx, ty := a.computeTargetXY(a.curOuterW, a.curOuterH)
	mainVis := atomic.LoadInt32(&hdr.MainVisible) != 0
	mainHW := uintptr(atomic.LoadUint64(&hdr.MainHWND))
	insertAfter := hwndBottomLC
	if mainVis && mainHW != 0 {
		insertAfter = mainHW
	}

	// Never yank window behind mainHWND if user explicitly brought it to foreground via Alt+Tab.
	fg, _, _ := procGetForegroundWindow.Call()
	userInspecting := fg == a.hwnd && mainVis

	needMove := force || resized || !a.hasPos || tx != a.lastPosX || ty != a.lastPosY || insertAfter != a.lastBehind
	if !needMove && !userInspecting && mainVis && mainHW != 0 {
		// Verify we haven't drifted in front of mainHWND in Z-order.
		if !isLiveCanvasBehindMain(a.hwnd, mainHW) {
			needMove = true
		}
	}
	if !needMove {
		return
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
	if resized {
		procInvalidateRect.Call(a.hwnd, 0, 0)
	}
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

func (a *liveCanvasApp) sampleCursorState() (shown bool, tipX, tipY int, hCursor uintptr, scale float64) {
	hdr := a.ch.hdr
	if atomic.LoadInt32(&hdr.CursorEnabled) == 0 || atomic.LoadInt32(&hdr.MainVisible) == 0 {
		return false, 0, 0, 0, 1.0
	}
	sl := int(atomic.LoadInt32(&hdr.StageLeft))
	st := int(atomic.LoadInt32(&hdr.StageTop))
	sr := int(atomic.LoadInt32(&hdr.StageRight))
	sb := int(atomic.LoadInt32(&hdr.StageBottom))
	sw := sr - sl
	sh := sb - st
	if sw <= 8 || sh <= 8 {
		return false, 0, 0, 0, 1.0
	}

	var pt point
	var ci cursorInfo
	ci.CbSize = uint32(unsafe.Sizeof(ci))
	if ok, _, _ := procGetCursorInfoLC.Call(uintptr(unsafe.Pointer(&ci))); ok != 0 {
		// If OS explicitly reports cursor hidden (e.g. Flash Mouse.hide() drawing its own custom cursor),
		// skip drawing a duplicate OS cursor.
		if (ci.Flags & cursorShowingFlag) == 0 {
			return false, 0, 0, 0, 1.0
		}
		pt = ci.PtScreenPos
		hCursor = ci.HCursor
	} else {
		// Fallback to GetCursorPos + vector arrow if GetCursorInfo fails
		if okPos, _, _ := procGetCursorPosLC.Call(uintptr(unsafe.Pointer(&pt))); okPos == 0 {
			return false, 0, 0, 0, 1.0
		}
		hCursor = 0
	}

	px, py := int(pt.X), int(pt.Y)
	if px < sl || px >= sr || py < st || py >= sb {
		return false, 0, 0, 0, 1.0
	}

	cw, ch := a.curCanvasW, a.curCanvasH
	if cw <= 0 || ch <= 0 {
		return false, 0, 0, 0, 1.0
	}
	tipX = int(int64(px-sl) * int64(cw) / int64(sw))
	tipY = int(int64(py-st) * int64(ch) / int64(sh))
	scale = float64(cw) / float64(sw)
	return true, tipX, tipY, hCursor, scale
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

	lSeq := atomic.LoadUint32(&hdr.LayoutSeq)
	if lSeq != a.lastLayoutSeq {
		a.lastLayoutSeq = lSeq
		a.syncPlacement(false)
	}

	if a.capCtrl != nil {
		if tSeq := atomic.LoadUint32(&hdr.TargetSeq); tSeq != a.lastTargetSeq {
			a.lastTargetSeq = tSeq
			a.capCtrl.Nudge()
		}
	}

	needPaint := false
	fSeq := atomic.LoadUint64(&hdr.FrameSeq)
	if fSeq != a.lastFrameSeq {
		a.lastFrameSeq = fSeq
		needPaint = true
	}
	if a.pollPVPOverlay() {
		needPaint = true
	}

	shown, tx, ty, hCur, sc := a.sampleCursorState()
	a.curShowNow = shown
	a.curTipX = tx
	a.curTipY = ty
	a.curHandleNow = hCur
	a.curScaleNow = sc
	if shown != a.lastCurShown || (shown && (tx != a.lastCurX || ty != a.lastCurY || hCur != a.lastCurHandle)) {
		a.lastCurShown = shown
		a.lastCurX = tx
		a.lastCurY = ty
		a.lastCurHandle = hCur
		needPaint = true
	}

	curStatus := a.readStatusText()
	if curStatus != a.lastStatusText {
		a.lastStatusText = curStatus
		if atomic.LoadInt32(&hdr.FrameW) == 0 {
			needPaint = true
		}
	}

	if needPaint {
		procInvalidateRect.Call(a.hwnd, 0, 0)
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

func (a *liveCanvasApp) paintToDC(hdc uintptr) {
	if a.hwnd == 0 || hdc == 0 || a.ch == nil || a.ch.hdr == nil {
		return
	}
	var cr rect
	procGetClientRect.Call(a.hwnd, uintptr(unsafe.Pointer(&cr)))
	cw := int(cr.Right - cr.Left)
	ch := int(cr.Bottom - cr.Top)
	if cw <= 0 || ch <= 0 {
		return
	}

	memDC, _, _ := procCreateCompatibleDC.Call(hdc)
	if memDC == 0 {
		return
	}
	defer procDeleteDC.Call(memDC)
	bmp, _, _ := procCreateCompatibleBitmap.Call(hdc, uintptr(cw), uintptr(ch))
	if bmp == 0 {
		return
	}
	defer procDeleteObject.Call(bmp)
	oldBmp, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, oldBmp)

	bgBrush, _, _ := procCreateSolidBrush.Call(0x00141212)
	if bgBrush != 0 {
		procFillRect.Call(memDC, uintptr(unsafe.Pointer(&cr)), bgBrush)
		procDeleteObject.Call(bgBrush)
	}

	gw, gh := fitExact5x3(cw, ch)
	gl := (cw - gw) / 2
	gt := (ch - gh) / 2
	dstRC := rect{Left: int32(gl), Top: int32(gt), Right: int32(gl + gw), Bottom: int32(gt + gh)}

	painted := false
	a.ch.ReadActiveFrame(func(pix []byte, fw, fh int, _ uint64, _ string) {
		painted = paintLiveFrameGDI(memDC, dstRC, pix, fw, fh)
	})

	if painted {
		a.drawPVPOverlay(memDC, dstRC)
		if a.curShowNow {
			a.cursor.Draw(memDC, int(dstRC.Left)+a.curTipX, int(dstRC.Top)+a.curTipY, a.curHandleNow, a.curScaleNow)
		}
	} else {
		dpi := getDPI(a.hwnd)
		procSetBkMode.Call(memDC, transparentBk)
		fontFace, _ := syscall.UTF16PtrFromString("Microsoft YaHei UI")
		titleH := -scaleDIP(16, dpi)
		subH := -scaleDIP(12, dpi)

		title := "直播画布"
		sub := a.readStatusText()
		if sub == "" {
			sub = "等待游戏画面就绪 · 请在抖音直播伴侣或 OBS 中「窗口采集」此窗口"
		}

		if hFont, _, _ := procCreateFontW.Call(uintptr(int32(titleH)), 0, 0, 0, 600, 0, 0, 0, 1, 0, 0, cleartypeQuality, 0, uintptr(unsafe.Pointer(fontFace))); hFont != 0 {
			oldF, _, _ := procSelectObject.Call(memDC, hFont)
			procSetTextColor.Call(memDC, 0x00EAEAEA)
			tRC := rect{Left: 24, Top: int32(ch/2 - scaleDIP(26, dpi)), Right: int32(cw - 24), Bottom: int32(ch/2)}
			if p, err := syscall.UTF16PtrFromString(title); err == nil {
				procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(p)), ^uintptr(0), uintptr(unsafe.Pointer(&tRC)), dtCenter|dtVCenter|dtSingleLine|dtNoPrefix|dtEndEllipsis)
			}
			procSelectObject.Call(memDC, oldF)
			procDeleteObject.Call(hFont)
		}
		if hFont, _, _ := procCreateFontW.Call(uintptr(int32(subH)), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, cleartypeQuality, 0, uintptr(unsafe.Pointer(fontFace))); hFont != 0 {
			oldF, _, _ := procSelectObject.Call(memDC, hFont)
			procSetTextColor.Call(memDC, 0x00999999)
			sRC := rect{Left: 32, Top: int32(ch/2 + scaleDIP(6, dpi)), Right: int32(cw - 32), Bottom: int32(ch/2 + scaleDIP(56, dpi))}
			if p, err := syscall.UTF16PtrFromString(sub); err == nil {
				procDrawTextW.Call(memDC, uintptr(unsafe.Pointer(p)), ^uintptr(0), uintptr(unsafe.Pointer(&sRC)), dtCenter|dtWordBreak|dtNoPrefix)
			}
			procSelectObject.Call(memDC, oldF)
			procDeleteObject.Call(hFont)
		}
	}

	procBitBlt.Call(hdc, 0, 0, uintptr(cw), uintptr(ch), memDC, 0, 0, srcCopy)
}

func liveCanvasWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	a := gLiveCanvasApp
	switch m {
	case wmEraseBkgnd:
		return 1

	case wmDpiChanged:
		// Ignore OS DPI auto-resize so moving mainHWND across multi-DPI monitors never mutates capture resolution!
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
			a.paintToDC(hdc)
			procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			return 0
		}

	case wmPrintClientLC:
		if a != nil && wParam != 0 {
			a.paintToDC(wParam)
			return 0
		}

	case wmClose:
		if a != nil && a.ch != nil && a.ch.hdr != nil && atomic.LoadInt32(&a.ch.hdr.Shutdown) == 0 {
			// Prevent accidental mid-stream close: simply tuck back behind mainHWND.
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

func startLiveCanvasCmd(exePath, shmName string) (*exec.Cmd, *os.File, error) {
	tryStart := func(withPipe bool) (*exec.Cmd, *os.File, error) {
		cmd := exec.Command(exePath,
			"--live-canvas",
			"--shm", shmName,
			"--parent-pid", strconv.Itoa(os.Getpid()),
		)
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

// liveCanvasHost owns the shared-memory channel and isolated --live-canvas subprocess lifecycle,
// capturing its output and automatically downgrading capture backends (wgc_hw -> wgc_warp -> gdi) on crash.
type liveCanvasHost struct {
	mu          sync.Mutex
	seq         uint64
	ch          *liveCanvasChannel
	cmd         *exec.Cmd
	doneCh      chan struct{}
	wantRunning bool
	desiredMode atomic.Int32
	gdiCrashes  int
	lastExePath string
	lastJob     *worker.ProcessJob
	lastInitFn  func(ch *liveCanvasChannel)
	lastErr     string
	onStateDiff func()
}

func newLiveCanvasHost(onStateDiff func()) *liveCanvasHost {
	return &liveCanvasHost{onStateDiff: onStateDiff}
}

func (h *liveCanvasHost) DesiredMode() int32 {
	if h == nil {
		return liveCaptureModeWGCHW
	}
	return h.desiredMode.Load()
}

// RecordUnexpectedExitLocked updates capture mode/retry policy after an unexpected --live-canvas exit.
// Returns (shouldRespawn, backoff, nextMode).
func (h *liveCanvasHost) recordUnexpectedExitLocked(exitedMode int32, exitDesc string) (bool, time.Duration, int32) {
	curDesired := h.desiredMode.Load()
	if !h.wantRunning {
		return false, 0, curDesired
	}
	if nextMode, ok := nextFallbackCaptureMode(exitedMode); ok {
		if nextMode > curDesired {
			h.desiredMode.Store(nextMode)
			curDesired = nextMode
		}
		h.lastErr = ""
		return true, 150 * time.Millisecond, curDesired
	}
	h.gdiCrashes++
	if h.gdiCrashes <= 3 {
		return true, time.Duration(h.gdiCrashes) * time.Second, curDesired
	}
	h.lastErr = fmt.Sprintf("直播画布采集进程异常退出（%s）", exitDesc)
	return false, 0, curDesired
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
	launchMode := h.desiredMode.Load()
	atomic.StoreInt32(&ch.hdr.CaptureMode, launchMode)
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

	cmd, outR, err := startLiveCanvasCmd(exePath, shmName)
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
	diaglog.RecordEvent("[live-canvas] spawned pid=%d mode=%s", pid, liveCaptureModeName(launchMode))

	doneCh := make(chan struct{})
	h.ch = ch
	h.cmd = cmd
	h.doneCh = doneCh
	h.lastErr = ""
	onDiff := h.onStateDiff
	h.mu.Unlock()

	// Monitor canvas readiness and capture status updates from the isolated subprocess.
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

	go func(proc *exec.Cmd, c *liveCanvasChannel, done chan struct{}, capOut *liveCanvasOutputCapture, runMode int32) {
		waitErr := proc.Wait()
		if capOut != nil {
			capOut.Wait(350 * time.Millisecond)
		}
		close(done)

		shutdownReq := c.IsShutdownRequested()
		_, _, lastBackend, _, _ := c.CaptureStatus()
		effectiveMode := runMode
		switch lastBackend {
		case liveCaptureBackendWGCWARP:
			if effectiveMode < liveCaptureModeWGCWARP {
				effectiveMode = liveCaptureModeWGCWARP
			}
		case liveCaptureBackendGDI:
			effectiveMode = liveCaptureModeGDI
		}
		var respawn bool
		var delay time.Duration
		var nextMode int32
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
					diaglog.RecordEvent("[live-canvas] unexpected exit (mode=%s): %s | last=%s", liveCaptureModeName(effectiveMode), exitDesc, tail)
				} else {
					diaglog.RecordEvent("[live-canvas] unexpected exit (mode=%s): %s", liveCaptureModeName(effectiveMode), exitDesc)
				}
				respawn, delay, nextMode = h.recordUnexpectedExitLocked(effectiveMode, exitDesc)
				if respawn {
					respawnExe = h.lastExePath
					respawnJob = h.lastJob
					respawnInit = h.lastInitFn
					if nextMode != effectiveMode {
						diaglog.RecordEvent("[live-capture] isolated canvas crashed in %s mode, auto-downgrading to %s",
							liveCaptureModeName(effectiveMode), liveCaptureModeName(nextMode))
					}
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
					diaglog.RecordEvent("[live-canvas] auto-respawn (mode=%s) failed: %v", liveCaptureModeName(nextMode), err)
				}
				if onDiff != nil {
					onDiff()
				}
			})
		}
	}(cmd, ch, doneCh, outCap, launchMode)

	return nil
}

func (h *liveCanvasHost) Stop() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.wantRunning = false
	h.gdiCrashes = 0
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
