//go:build windows

package shell

import (
	"errors"
	"fmt"
	"log"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"ddt-hub/internal/diaglog"
)

var (
	modCombase = syscall.NewLazyDLL("combase.dll")
	modD3D11   = syscall.NewLazyDLL("d3d11.dll")
	modNtdll   = syscall.NewLazyDLL("ntdll.dll")

	procRoInitialize                         = modCombase.NewProc("RoInitialize")
	procRoUninitialize                       = modCombase.NewProc("RoUninitialize")
	procRoGetActivationFactory               = modCombase.NewProc("RoGetActivationFactory")
	procWindowsCreateString                  = modCombase.NewProc("WindowsCreateString")
	procWindowsDeleteString                  = modCombase.NewProc("WindowsDeleteString")
	procD3D11CreateDevice                    = modD3D11.NewProc("D3D11CreateDevice")
	procCreateDirect3D11DeviceFromDXGIDevice = modD3D11.NewProc("CreateDirect3D11DeviceFromDXGIDevice")
	procRtlGetVersion                        = modNtdll.NewProc("RtlGetVersion")
	procIsWindowWGC                          = modUser32.NewProc("IsWindow")
	procDwmGetWindowAttributeWGC             = modDwmapi.NewProc("DwmGetWindowAttribute")
	procGetProcessHeapWGC                    = modKernel32.NewProc("GetProcessHeap")
	procHeapAllocWGC                         = modKernel32.NewProc("HeapAlloc")
	procHeapFreeWGC                          = modKernel32.NewProc("HeapFree")
)

type comGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	// Standard COM / DXGI / D3D11 / WinRT IIDs verified against Windows SDK 10.0.26100.0 headers.
	iidIUnknownWGC                        = comGUID{0x00000000, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIAgileObjectWGC                    = comGUID{0x94EA2B94, 0xE9CC, 0x49E0, [8]byte{0xC0, 0xFF, 0xEE, 0x64, 0xCA, 0x8F, 0x5B, 0x90}}
	iidIDXGIDevice                        = comGUID{0x54EC77FA, 0x1377, 0x44E6, [8]byte{0x8C, 0x32, 0x88, 0xFD, 0x5F, 0x44, 0xC8, 0x4C}}
	iidIDXGIDevice1                       = comGUID{0x77DB970F, 0x6276, 0x48BA, [8]byte{0xBA, 0x28, 0x07, 0x01, 0x43, 0xB4, 0x39, 0x2C}}
	iidID3D10Multithread                  = comGUID{0x9B7E4E00, 0x342C, 0x4106, [8]byte{0xA1, 0x9F, 0x4F, 0x27, 0x04, 0xF6, 0x89, 0xF0}}
	iidID3D11Texture2D                    = comGUID{0x6F15AAF2, 0xD208, 0x4E89, [8]byte{0x9A, 0xB4, 0x48, 0x95, 0x35, 0xD3, 0x4F, 0x9C}}
	iidIDirect3DDevice                    = comGUID{0xA37624AB, 0x8D5F, 0x4650, [8]byte{0x9D, 0x3E, 0x9E, 0xAE, 0x3D, 0x9B, 0xC6, 0x70}}
	iidIDirect3DDxgiInterfaceAccess       = comGUID{0xA9B3D012, 0x3DF2, 0x4EE3, [8]byte{0xB8, 0xD1, 0x86, 0x95, 0xF4, 0x57, 0xD3, 0xC1}}
	iidIClosable                          = comGUID{0x30D5A829, 0x7FA4, 0x4026, [8]byte{0x83, 0xBB, 0xD7, 0x5B, 0xAE, 0x4E, 0xA9, 0x9E}}
	iidIGraphicsCaptureItemInterop        = comGUID{0x3628E81B, 0x3CAC, 0x4C60, [8]byte{0xB7, 0xF4, 0x23, 0xCE, 0x0E, 0x0C, 0x33, 0x56}}
	iidIGraphicsCaptureItem               = comGUID{0x79C3F95B, 0x31F7, 0x4EC2, [8]byte{0xA4, 0x64, 0x63, 0x2E, 0xF5, 0xD3, 0x07, 0x60}}
	iidIDirect3D11CaptureFramePoolStat2   = comGUID{0x589B103F, 0x6BBC, 0x5DF5, [8]byte{0xA9, 0x91, 0x02, 0xE2, 0x8B, 0x3B, 0x66, 0xD5}}
	iidIGraphicsCaptureSessionStatics     = comGUID{0x2224A540, 0x5974, 0x49AA, [8]byte{0xB2, 0x32, 0x08, 0x82, 0x53, 0x6F, 0x4C, 0xB5}}
	iidIGraphicsCaptureSession2           = comGUID{0x2C39AE40, 0x7D2E, 0x5044, [8]byte{0x80, 0x4E, 0x8B, 0x67, 0x99, 0xD4, 0xCF, 0x9E}}
	iidIGraphicsCaptureSession3           = comGUID{0xF2CDD966, 0x22AE, 0x5EA1, [8]byte{0x95, 0x96, 0x3A, 0x28, 0x93, 0x44, 0xC3, 0xBE}}
	// ITypedEventHandler<Windows.Graphics.Capture.Direct3D11CaptureFramePool*, IInspectable*>
	iidWGCFrameArrivedHandler = comGUID{0x51A947F7, 0x79CF, 0x5A3E, [8]byte{0xA3, 0xA5, 0x12, 0x89, 0xCF, 0xA6, 0xDF, 0xE8}}
)

const (
	roInitMultithreaded = 1
	rpcEChangedModeHR   = 0x80010106
	eInvalidArgHR       = 0x80070057
	ePointerHR          = 0x80004003
	eNoInterfaceHR      = 0x80004002
	heapZeroMemoryWGC   = 0x00000008
	wsChildWGC          = 0x40000000
	gaRootWGC           = 2
	dwmwaCloakedWGC     = 14

	d3dDriverTypeHardware   = 1
	d3dDriverTypeWarp       = 5
	d3d11CreateDevBGRA      = 0x20
	d3d11SDKVersion         = 7
	d3dFeatureLevel110      = 0xB000
	d3dFeatureLevel101      = 0xA100
	d3dFeatureLevel100      = 0xA000
	dxgiFormatB8G8R8A8Unorm = 87
	wgcFramePoolBuffers     = 2
	wgcMaxCaptureDim        = 8192

	wgcIdleHealthCheckInterval = 500 * time.Millisecond
	wgcFallbackPollInterval    = 33 * time.Millisecond // Used ONLY if OS rejects add_FrameArrived
	wgcTargetRetryInitial      = 250 * time.Millisecond
	wgcTargetRetryMax          = 4 * time.Second
	wgcMaxHardwareInitRetries  = 3
	wgcStartHintThreshold      = 3

	liveCaptureModeWGCHW int32 = 0 // Pure GPU hardware WGC + D3D11 SwapChain zero-readback pipeline

	liveCaptureBackendNone  int32 = 0
	liveCaptureBackendWGCHW int32 = 1

	liveCaptureHardwareUnsupportedHint = "当前显卡驱动或系统不支持硬件加速直播画布，请关闭画布并改用抖音伴侣/OBS「区域采集」（零开销，同样支持视角与隐藏辅助线）"
	liveCaptureTargetStartHint         = "目标窗口暂无法建立硬件采集（持续重试中）；若一直无画面请关闭画布改用抖音伴侣/OBS「区域采集」（零开销）"
)

func liveCaptureModeName(mode int32) string {
	return "wgc_hw"
}

func liveCaptureBackendName(b int32) string {
	switch b {
	case liveCaptureBackendWGCHW:
		return "wgc_hw"
	default:
		return ""
	}
}

type sizeInt32 struct {
	Width  int32
	Height int32
}

type dxgiSampleDesc struct {
	Count   uint32
	Quality uint32
}

type d3d11Texture2DDesc struct {
	Width          uint32
	Height         uint32
	MipLevels      uint32
	ArraySize      uint32
	Format         uint32
	SampleDesc     dxgiSampleDesc
	Usage          uint32
	BindFlags      uint32
	CPUAccessFlags uint32
	MiscFlags      uint32
}

type osVersionInfoExW struct {
	OSVersionInfoSize uint32
	MajorVersion      uint32
	MinorVersion      uint32
	BuildNumber       uint32
	PlatformId        uint32
	CSDVersion        [128]uint16
	ServicePackMajor  uint16
	ServicePackMinor  uint16
	SuiteMask         uint16
	ProductType       byte
	Reserved          byte
}

// WGCCapabilities reports Windows Graphics Capture support on the current OS build.
type WGCCapabilities struct {
	Supported  bool
	Borderless bool
	Build      uint32
}

var (
	wgcCapsOnce   sync.Once
	wgcCapsCached WGCCapabilities
)

func wgcNativePtr(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}

//go:uintptrescapes
func wgcComCall(obj uintptr, slot int, args ...uintptr) uintptr {
	if obj == 0 {
		return ePointerHR
	}
	vtbl := *(*uintptr)(wgcNativePtr(obj))
	if vtbl == 0 {
		return ePointerHR
	}
	fn := *(*uintptr)(unsafe.Add(wgcNativePtr(vtbl), uintptr(slot)*unsafe.Sizeof(uintptr(0))))
	if fn == 0 {
		return ePointerHR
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

func wgcVtblFn(obj uintptr, slot int) uintptr {
	if obj == 0 {
		return 0
	}
	vtbl := *(*uintptr)(wgcNativePtr(obj))
	if vtbl == 0 {
		return 0
	}
	return *(*uintptr)(unsafe.Add(wgcNativePtr(vtbl), uintptr(slot)*unsafe.Sizeof(uintptr(0))))
}

// Fixed-arity zero-allocation COM call helpers for hot-path D3D11 per-frame calls.
func wgcComCall1(obj uintptr, slot int, a0 uintptr) uintptr {
	fn := wgcVtblFn(obj, slot)
	if fn == 0 {
		return ePointerHR
	}
	r, _, _ := syscall.SyscallN(fn, obj, a0)
	return r
}

func wgcComCall2(obj uintptr, slot int, a0, a1 uintptr) uintptr {
	fn := wgcVtblFn(obj, slot)
	if fn == 0 {
		return ePointerHR
	}
	r, _, _ := syscall.SyscallN(fn, obj, a0, a1)
	return r
}

func wgcComCall3(obj uintptr, slot int, a0, a1, a2 uintptr) uintptr {
	fn := wgcVtblFn(obj, slot)
	if fn == 0 {
		return ePointerHR
	}
	r, _, _ := syscall.SyscallN(fn, obj, a0, a1, a2)
	return r
}

func wgcComCall6(obj uintptr, slot int, a0, a1, a2, a3, a4, a5 uintptr) uintptr {
	fn := wgcVtblFn(obj, slot)
	if fn == 0 {
		return ePointerHR
	}
	r, _, _ := syscall.SyscallN(fn, obj, a0, a1, a2, a3, a4, a5)
	return r
}

func wgcHRSucceeded(hr uintptr) bool {
	return int32(hr) >= 0
}

func wgcRelease(obj uintptr) {
	if obj != 0 {
		wgcComCall(obj, 2) // IUnknown::Release
	}
}

func wgcCloseAndRelease(obj uintptr) {
	if obj == 0 {
		return
	}
	var closable uintptr
	hr := wgcComCall(obj, 0, uintptr(unsafe.Pointer(&iidIClosable)), uintptr(unsafe.Pointer(&closable)))
	if wgcHRSucceeded(hr) && closable != 0 {
		wgcComCall(closable, 6) // IClosable::Close
		wgcRelease(closable)
	}
	wgcRelease(obj)
}

func wgcCreateHString(s string) (uintptr, error) {
	if procWindowsCreateString.Find() != nil {
		return 0, errors.New("combase.dll WindowsCreateString unavailable")
	}
	u16, err := syscall.UTF16FromString(s)
	if err != nil {
		return 0, err
	}
	var hs uintptr
	n := uint32(len(u16) - 1)
	hr, _, _ := procWindowsCreateString.Call(uintptr(unsafe.Pointer(&u16[0])), uintptr(n), uintptr(unsafe.Pointer(&hs)))
	if !wgcHRSucceeded(hr) || hs == 0 {
		return 0, fmt.Errorf("WindowsCreateString(%s) failed: 0x%08X", s, uint32(hr))
	}
	return hs, nil
}

func wgcDeleteHString(hs uintptr) {
	if hs != 0 && procWindowsDeleteString.Find() == nil {
		procWindowsDeleteString.Call(hs)
	}
}

func wgcGetActivationFactory(className string, iid *comGUID) (uintptr, error) {
	if procRoGetActivationFactory.Find() != nil {
		return 0, errors.New("combase.dll RoGetActivationFactory unavailable")
	}
	hs, err := wgcCreateHString(className)
	if err != nil {
		return 0, err
	}
	defer wgcDeleteHString(hs)

	var factory uintptr
	hr, _, _ := procRoGetActivationFactory.Call(hs, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&factory)))
	if !wgcHRSucceeded(hr) || factory == 0 {
		return 0, fmt.Errorf("RoGetActivationFactory(%s) failed: 0x%08X", className, uint32(hr))
	}
	return factory, nil
}

func packSizeInt32(w, h int32) uintptr {
	return uintptr(uint64(uint32(w)) | (uint64(uint32(h)) << 32))
}

func getWindowsBuildNumber() uint32 {
	if procRtlGetVersion.Find() != nil {
		return 0
	}
	var vi osVersionInfoExW
	vi.OSVersionInfoSize = uint32(unsafe.Sizeof(vi))
	r, _, _ := procRtlGetVersion.Call(uintptr(unsafe.Pointer(&vi)))
	if r != 0 {
		return 0
	}
	return vi.BuildNumber
}

// ProbeWGCCapabilities detects whether the host Windows OS supports Windows Graphics Capture
// and borderless capture (IsBorderRequired=false, Windows 10 21H1 Build 19043+ / Windows 11).
func ProbeWGCCapabilities() WGCCapabilities {
	wgcCapsOnce.Do(func() {
		caps := WGCCapabilities{
			Build: getWindowsBuildNumber(),
		}
		if procRoInitialize.Find() != nil || procRoGetActivationFactory.Find() != nil ||
			procD3D11CreateDevice.Find() != nil || procCreateDirect3D11DeviceFromDXGIDevice.Find() != nil {
			wgcCapsCached = caps
			return
		}
		done := make(chan WGCCapabilities, 1)
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			res := caps
			hr, _, _ := procRoInitialize.Call(roInitMultithreaded)
			roInit := wgcHRSucceeded(hr)
			if roInit {
				defer procRoUninitialize.Call()
			}
			if !roInit && uint32(hr) != rpcEChangedModeHR {
				done <- res
				return
			}
			sessStatics, err := wgcGetActivationFactory("Windows.Graphics.Capture.GraphicsCaptureSession", &iidIGraphicsCaptureSessionStatics)
			if err != nil {
				done <- res
				return
			}
			var supported byte
			hrSup := wgcComCall(sessStatics, 6, uintptr(unsafe.Pointer(&supported))) // IGraphicsCaptureSessionStatics::IsSupported
			wgcRelease(sessStatics)
			if !wgcHRSucceeded(hrSup) || supported == 0 {
				done <- res
				return
			}
			poolStatics, err := wgcGetActivationFactory("Windows.Graphics.Capture.Direct3D11CaptureFramePool", &iidIDirect3D11CaptureFramePoolStat2)
			if err != nil {
				done <- res
				return
			}
			wgcRelease(poolStatics)
			res.Supported = true
			res.Borderless = res.Build >= 19043
			done <- res
		}()
		wgcCapsCached = <-done
	})
	return wgcCapsCached
}

// --- WinRT ITypedEventHandler<Direct3D11CaptureFramePool*, IInspectable*> COM Bridge ---

type wgcFrameArrivedVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	Invoke         uintptr
}

type wgcFrameArrivedNative struct {
	vtbl     uintptr
	refCount int32
	_        int32
	id       uintptr
}

var (
	gWGCFrameVtblOnce sync.Once
	gWGCFrameVtbl     wgcFrameArrivedVtbl
	gWGCFrameIDSeq    atomic.Uintptr
	gWGCFrameHandlers sync.Map // uintptr -> chan struct{}
)

func initWGCFrameArrivedVtbl() {
	gWGCFrameVtblOnce.Do(func() {
		gWGCFrameVtbl = wgcFrameArrivedVtbl{
			QueryInterface: syscall.NewCallback(wgcFrameArrivedQI),
			AddRef:         syscall.NewCallback(wgcFrameArrivedAddRef),
			Release:        syscall.NewCallback(wgcFrameArrivedRelease),
			Invoke:         syscall.NewCallback(wgcFrameArrivedInvoke),
		}
	})
}

func wgcFrameArrivedQI(this, riid, ppv uintptr) uintptr {
	if ppv == 0 {
		return ePointerHR
	}
	*(*uintptr)(wgcNativePtr(ppv)) = 0
	if this == 0 || riid == 0 {
		return eInvalidArgHR
	}
	g := *(*comGUID)(wgcNativePtr(riid))
	if g == iidIUnknownWGC || g == iidIAgileObjectWGC || g == iidWGCFrameArrivedHandler {
		*(*uintptr)(wgcNativePtr(ppv)) = this
		wgcFrameArrivedAddRef(this)
		return 0
	}
	return eNoInterfaceHR
}

func wgcFrameArrivedAddRef(this uintptr) uintptr {
	if this == 0 {
		return 0
	}
	obj := (*wgcFrameArrivedNative)(wgcNativePtr(this))
	return uintptr(atomic.AddInt32(&obj.refCount, 1))
}

func wgcFrameArrivedRelease(this uintptr) uintptr {
	if this == 0 {
		return 0
	}
	obj := (*wgcFrameArrivedNative)(wgcNativePtr(this))
	n := atomic.AddInt32(&obj.refCount, -1)
	if n <= 0 {
		gWGCFrameHandlers.Delete(obj.id)
		if heap, _, _ := procGetProcessHeapWGC.Call(); heap != 0 {
			procHeapFreeWGC.Call(heap, 0, this)
		}
		return 0
	}
	return uintptr(n)
}

func wgcFrameArrivedInvoke(this, sender, args uintptr) uintptr {
	if this == 0 {
		return 0
	}
	obj := (*wgcFrameArrivedNative)(wgcNativePtr(this))
	if v, ok := gWGCFrameHandlers.Load(obj.id); ok {
		ch := v.(chan struct{})
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	return 0
}

func newWGCFrameArrivedHandler(notifyCh chan struct{}) (ptr uintptr, id uintptr) {
	if notifyCh == nil {
		return 0, 0
	}
	initWGCFrameArrivedVtbl()
	heap, _, _ := procGetProcessHeapWGC.Call()
	if heap == 0 {
		return 0, 0
	}
	mem, _, _ := procHeapAllocWGC.Call(heap, heapZeroMemoryWGC, unsafe.Sizeof(wgcFrameArrivedNative{}))
	if mem == 0 {
		return 0, 0
	}
	id = gWGCFrameIDSeq.Add(1)
	gWGCFrameHandlers.Store(id, notifyCh)
	obj := (*wgcFrameArrivedNative)(wgcNativePtr(mem))
	obj.vtbl = uintptr(unsafe.Pointer(&gWGCFrameVtbl))
	obj.refCount = 1
	obj.id = id
	return mem, id
}

// --- Per-HWND Isolated Transient Retry State Machine (Zero Silent GDI Degradation) ---

// liveCaptureRetryPolicy isolates transient CreateForWindow / capture retries strictly per target HWND
// and never silently degrades to synchronous GDI PrintWindow. Genuine hardware D3D11/WGC init failures
// surface an explicit user-facing error recommending zero-overhead region capture instead.
type liveCaptureRetryPolicy struct {
	failedStartHWND uintptr
	startFailures   int
	pollFailures    int
	initFailures    int
	fatalHWError    bool
}

func boundedExpBackoff(attempt int, initial, ceiling time.Duration) time.Duration {
	if attempt <= 1 {
		return initial
	}
	d := initial
	for i := 1; i < attempt; i++ {
		d *= 2
		if d >= ceiling {
			return ceiling
		}
	}
	return d
}

func (p *liveCaptureRetryPolicy) Reset() {
	*p = liveCaptureRetryPolicy{}
}

func (p *liveCaptureRetryPolicy) FatalUnsupported() bool {
	return p.fatalHWError
}

func (p *liveCaptureRetryPolicy) SyncTarget(targetHWND uintptr) {
	if targetHWND == 0 || targetHWND != p.failedStartHWND {
		p.failedStartHWND = targetHWND
		p.startFailures = 0
	}
}

func (p *liveCaptureRetryPolicy) RecordInitSuccess() {
	p.initFailures = 0
	p.fatalHWError = false
}

func (p *liveCaptureRetryPolicy) RecordInitFailure() (attempt int, fatalUnsupported bool, retryAfter time.Duration) {
	p.initFailures++
	attempt = p.initFailures
	if p.initFailures >= wgcMaxHardwareInitRetries {
		p.fatalHWError = true
		return attempt, true, 0
	}
	return attempt, false, boundedExpBackoff(attempt, time.Second, wgcTargetRetryMax)
}

func (p *liveCaptureRetryPolicy) RecordStartSuccess(targetHWND uintptr) {
	p.failedStartHWND = targetHWND
	p.startFailures = 0
	p.pollFailures = 0
	p.initFailures = 0
	p.fatalHWError = false
}

func (p *liveCaptureRetryPolicy) RecordStartFailure(targetHWND uintptr, targetStillUsable bool) (attempt int, retryAfter time.Duration, showHint bool) {
	// Window hid/closed mid-switch: transient race, never count toward error hints.
	if targetHWND == 0 || !targetStillUsable {
		p.startFailures = 0
		return 0, wgcTargetRetryInitial, false
	}
	if targetHWND != p.failedStartHWND {
		p.failedStartHWND = targetHWND
		p.startFailures = 0
	}
	p.startFailures++
	attempt = p.startFailures
	retryAfter = boundedExpBackoff(attempt, wgcTargetRetryInitial, wgcTargetRetryMax)
	return attempt, retryAfter, attempt >= wgcStartHintThreshold
}

func (p *liveCaptureRetryPolicy) RecordPollSuccess() {
	p.pollFailures = 0
	p.initFailures = 0
}

func (p *liveCaptureRetryPolicy) RecordPollFailure() (attempt int, retryAfter time.Duration) {
	p.pollFailures++
	attempt = p.pollFailures
	return attempt, boundedExpBackoff(attempt, wgcTargetRetryInitial, wgcTargetRetryMax)
}

// --- Pure Hardware WGC Engine (Event-Driven FrameArrived + Direct VRAM Texture Access) ---

// wgcEngine manages the D3D11 device + WinRT Graphics Capture session strictly on one locked MTA OS thread.
type wgcEngine struct {
	roInit         bool
	usedWarp       bool
	everStarted    bool
	d3dDevice      uintptr
	d3dCtx         uintptr
	winrtD3DDevice uintptr
	itemInterop    uintptr
	poolStatics2   uintptr
	targetHWND     uintptr
	item           uintptr
	pool           uintptr
	session        uintptr
	poolW          int32
	poolH          int32
	borderless     bool

	frameArrivedCh chan struct{}
	frameHandler   uintptr
	frameHandlerID uintptr
	frameToken     int64
	hasFrameToken  bool
	eventDriven    bool
}

func newWGCEngineOnMTA() (*wgcEngine, error) {
	return newWGCEngineOnMTAWithDriver(false)
}

func newWGCEngineOnMTAWithDriver(preferWarp bool) (*wgcEngine, error) {
	if procRoInitialize.Find() != nil || procD3D11CreateDevice.Find() != nil || procCreateDirect3D11DeviceFromDXGIDevice.Find() != nil {
		return nil, errors.New("当前系统不支持 Windows Graphics Capture（需 Windows 10 1903 及以上）")
	}
	e := &wgcEngine{
		frameArrivedCh: make(chan struct{}, 1),
	}
	diaglog.SetBreadcrumb("wgc:ro_init")
	hr, _, _ := procRoInitialize.Call(roInitMultithreaded)
	if wgcHRSucceeded(hr) {
		e.roInit = true
	} else if uint32(hr) != rpcEChangedModeHR {
		return nil, fmt.Errorf("RoInitialize failed: 0x%08X", uint32(hr))
	}

	if err := e.initDeviceAndFactories(preferWarp); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

func (e *wgcEngine) initDeviceAndFactories(preferWarp bool) error {
	diaglog.SetBreadcrumb("wgc:d3d11_create")
	levels := [3]uint32{d3dFeatureLevel110, d3dFeatureLevel101, d3dFeatureLevel100}
	var gotLevel uint32
	var dev, ctx uintptr
	drv := uintptr(d3dDriverTypeHardware)
	if preferWarp {
		drv = d3dDriverTypeWarp
	}
	hr, _, _ := procD3D11CreateDevice.Call(
		0,
		drv,
		0,
		d3d11CreateDevBGRA,
		uintptr(unsafe.Pointer(&levels[0])),
		uintptr(len(levels)),
		d3d11SDKVersion,
		uintptr(unsafe.Pointer(&dev)),
		uintptr(unsafe.Pointer(&gotLevel)),
		uintptr(unsafe.Pointer(&ctx)),
	)
	if !wgcHRSucceeded(hr) || dev == 0 || ctx == 0 {
		wgcRelease(ctx)
		wgcRelease(dev)
		return fmt.Errorf("D3D11CreateDevice(hw=%v) failed: 0x%08X", !preferWarp, uint32(hr))
	}
	e.usedWarp = preferWarp
	e.d3dDevice = dev
	e.d3dCtx = ctx

	// Enable D3D11 multithread protection: CreateFreeThreaded accesses the D3D11 device/context from
	// an internal WinRT worker thread concurrently with our render thread.
	diaglog.SetBreadcrumb("wgc:d3d11_multithread")
	var mt uintptr
	if wgcHRSucceeded(wgcComCall(e.d3dDevice, 0, uintptr(unsafe.Pointer(&iidID3D10Multithread)), uintptr(unsafe.Pointer(&mt)))) && mt != 0 {
		wgcComCall(mt, 5, 1) // ID3D10Multithread::SetMultithreadProtected(TRUE)
		wgcRelease(mt)
	}

	diaglog.SetBreadcrumb("wgc:dxgi_interop")
	var dxgiDev uintptr
	hr = wgcComCall(e.d3dDevice, 0, uintptr(unsafe.Pointer(&iidIDXGIDevice)), uintptr(unsafe.Pointer(&dxgiDev)))
	if !wgcHRSucceeded(hr) || dxgiDev == 0 {
		return fmt.Errorf("QI(IDXGIDevice) failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(dxgiDev)

	// Cap DXGI maximum queued frame latency to 1 so live-canvas never backlogs multiple frames
	// ahead of DWM and external broadcast compositors (Douyin Live Companion / OBS) on mid-range GPUs.
	var dxgiDev1 uintptr
	if wgcHRSucceeded(wgcComCall(e.d3dDevice, 0, uintptr(unsafe.Pointer(&iidIDXGIDevice1)), uintptr(unsafe.Pointer(&dxgiDev1)))) && dxgiDev1 != 0 {
		wgcComCall1(dxgiDev1, 12, 1) // IDXGIDevice1::SetMaximumFrameLatency(1)
		wgcRelease(dxgiDev1)
	}

	var inspectableDev uintptr
	hr, _, _ = procCreateDirect3D11DeviceFromDXGIDevice.Call(dxgiDev, uintptr(unsafe.Pointer(&inspectableDev)))
	if !wgcHRSucceeded(hr) || inspectableDev == 0 {
		return fmt.Errorf("CreateDirect3D11DeviceFromDXGIDevice failed: 0x%08X", uint32(hr))
	}
	var d3dWinRT uintptr
	hr = wgcComCall(inspectableDev, 0, uintptr(unsafe.Pointer(&iidIDirect3DDevice)), uintptr(unsafe.Pointer(&d3dWinRT)))
	wgcRelease(inspectableDev)
	if !wgcHRSucceeded(hr) || d3dWinRT == 0 {
		return fmt.Errorf("QI(IDirect3DDevice) failed: 0x%08X", uint32(hr))
	}
	e.winrtD3DDevice = d3dWinRT

	diaglog.SetBreadcrumb("wgc:activation_factories")
	interop, err := wgcGetActivationFactory("Windows.Graphics.Capture.GraphicsCaptureItem", &iidIGraphicsCaptureItemInterop)
	if err != nil {
		return err
	}
	e.itemInterop = interop

	poolStat2, err := wgcGetActivationFactory("Windows.Graphics.Capture.Direct3D11CaptureFramePool", &iidIDirect3D11CaptureFramePoolStat2)
	if err != nil {
		return err
	}
	e.poolStatics2 = poolStat2
	return nil
}

func (e *wgcEngine) FrameArrived() <-chan struct{} {
	if e == nil {
		return nil
	}
	return e.frameArrivedCh
}

func (e *wgcEngine) EventDriven() bool {
	return e != nil && e.eventDriven
}

func (e *wgcEngine) StopTarget() {
	if e.session != 0 {
		wgcCloseAndRelease(e.session)
		e.session = 0
	}
	if e.pool != 0 {
		if e.hasFrameToken {
			wgcComCall(e.pool, 9, uintptr(e.frameToken)) // IDirect3D11CaptureFramePool::remove_FrameArrived
			e.hasFrameToken = false
			e.frameToken = 0
		}
		wgcCloseAndRelease(e.pool)
		e.pool = 0
	}
	if e.frameHandler != 0 {
		gWGCFrameHandlers.Delete(e.frameHandlerID)
		wgcRelease(e.frameHandler)
		e.frameHandler = 0
		e.frameHandlerID = 0
	}
	if e.item != 0 {
		wgcRelease(e.item)
		e.item = 0
	}
	e.targetHWND = 0
	e.poolW = 0
	e.poolH = 0
	e.eventDriven = false
	// Drain any stale FrameArrived signal from the previous target.
	select {
	case <-e.frameArrivedCh:
	default:
	}
}

func (e *wgcEngine) Close() {
	e.StopTarget()
	if e.poolStatics2 != 0 {
		wgcRelease(e.poolStatics2)
		e.poolStatics2 = 0
	}
	if e.itemInterop != 0 {
		wgcRelease(e.itemInterop)
		e.itemInterop = 0
	}
	if e.winrtD3DDevice != 0 {
		wgcCloseAndRelease(e.winrtD3DDevice)
		e.winrtD3DDevice = 0
	}
	if e.d3dCtx != 0 {
		wgcRelease(e.d3dCtx)
		e.d3dCtx = 0
	}
	if e.d3dDevice != 0 {
		wgcRelease(e.d3dDevice)
		e.d3dDevice = 0
	}
	if e.roInit {
		if e.everStarted {
			time.Sleep(20 * time.Millisecond)
		}
		procRoUninitialize.Call()
		e.roInit = false
	}
}

func shouldPreStripWGCWindowStyles(build uint32) bool {
	// Windows 10 (Builds 18362-19045, notably 1903/1909/2004 Build 19041) rejects WS_EX_TOOLWINDOW,
	// WS_EX_NOACTIVATE, and owned popups inside CreateForWindow — and Build 19041's GraphicsCapture.dll
	// throws an uncaught C++ winrt::hresult_error (0xE06D7363) across the COM ABI boundary on rejection.
	// Windows 11 (Build 22000+) natively accepts tool/owned popups without temporary style stripping.
	return build == 0 || build < 22000
}

func getWindowOwnerForWGC(hwnd uintptr) uintptr {
	if hwnd == 0 {
		return 0
	}
	if owner, _, _ := procGetWindowShell.Call(hwnd, gwOwnerShell); owner != 0 {
		return owner
	}
	style, _, _ := procGetWindowLongPtrShell.Call(hwnd, gwlStyle)
	if (style & wsChildWGC) == 0 {
		if owner, _, _ := procGetWindowLongPtrShell.Call(hwnd, gwlpHwndParentShell); owner != 0 {
			return owner
		}
	}
	return 0
}

func (e *wgcEngine) createItemForWindow(hwnd uintptr) (uintptr, uintptr) {
	return e.createItemForWindowWithBuild(hwnd, getWindowsBuildNumber())
}

func (e *wgcEngine) createItemForWindowWithBuild(hwnd uintptr, build uint32) (uintptr, uintptr) {
	if !isHWNDUsableForWGC(hwnd) {
		return 0, eInvalidArgHR
	}
	origEx, _, _ := procGetWindowLongPtrShell.Call(hwnd, gwlExStyle)
	origOwner := getWindowOwnerForWGC(hwnd)

	const stripExMask = uintptr(wsExToolWindowShell | wsExNoActivateShell)
	hasRestrictiveEx := (origEx & stripExMask) != 0
	hasOwner := origOwner != 0

	invokeCreate := func(phase string) (uintptr, uintptr, bool) {
		var item uintptr
		hr, caughtCXX, p0, _ := wgcComCallGuarded4(
			e.itemInterop,
			3, // IGraphicsCaptureItemInterop::CreateForWindow
			hwnd,
			uintptr(unsafe.Pointer(&iidIGraphicsCaptureItem)),
			uintptr(unsafe.Pointer(&item)),
		)
		if caughtCXX {
			log.Printf("[live-capture] WGC CreateForWindow(0x%X, phase=%s, build=%d, ex=0x%X, owner=0x%X) recovered from uncaught C++ exception 0xE06D7363 (p0=0x%X)",
				hwnd, phase, build, origEx, origOwner, p0)
			return 0, eInvalidArgHR, true
		}
		return item, hr, false
	}

	// Fast path on Windows 11 (Build 22000+) or unowned non-tool windows on Windows 10:
	// avoid cross-process SetWindowLongPtrW unless CreateForWindow rejects the raw styles.
	preStrip := shouldPreStripWGCWindowStyles(build) && (hasRestrictiveEx || hasOwner)
	var hr uintptr
	var caughtCXX bool
	if !preStrip {
		var item uintptr
		item, hr, caughtCXX = invokeCreate("direct")
		if wgcHRSucceeded(hr) && item != 0 {
			return item, hr
		}
		if !caughtCXX && uint32(hr) != eInvalidArgHR {
			return 0, hr
		}
	}

	// Windows 10 builds validate Alt+Tab / top-level eligibility at CreateForWindow invocation time,
	// rejecting WS_EX_TOOLWINDOW, WS_EX_NOACTIVATE, and owned popups. Strip all restrictive flags
	// atomically BEFORE invoking CreateForWindow and restore unconditionally in defer so taskbar
	// visibility and Z-order stay untouched.
	restoredOwner := false
	restoredEx := false
	defer func() {
		if restoredOwner {
			procSetWindowLongPtrShell.Call(hwnd, gwlpHwndParentShell, origOwner)
		}
		if restoredEx {
			procSetWindowLongPtrShell.Call(hwnd, gwlExStyle, origEx)
		}
	}()

	strippedEx := origEx &^ stripExMask
	if hasRestrictiveEx {
		procSetWindowLongPtrShell.Call(hwnd, gwlExStyle, strippedEx)
		restoredEx = true
	}
	if hasOwner {
		procSetWindowLongPtrShell.Call(hwnd, gwlpHwndParentShell, 0)
		restoredOwner = true
	}

	if restoredEx || restoredOwner {
		var item uintptr
		item, hr, caughtCXX = invokeCreate("stripped")
		if wgcHRSucceeded(hr) && item != 0 {
			return item, hr
		}
		if !caughtCXX && uint32(hr) != eInvalidArgHR {
			return 0, hr
		}
	}

	// Secondary fallback for older Windows 10 builds requiring WS_EX_APPWINDOW on frameless WS_POPUP windows.
	if (strippedEx & wsExAppWindowLC) == 0 {
		procSetWindowLongPtrShell.Call(hwnd, gwlExStyle, strippedEx|wsExAppWindowLC)
		restoredEx = true
		var item uintptr
		item, hr, _ = invokeCreate("appwindow")
		if wgcHRSucceeded(hr) && item != 0 {
			return item, hr
		}
	}
	return 0, hr
}

func (e *wgcEngine) startWithItem(hwnd, item uintptr) error {
	diaglog.SetBreadcrumb("wgc:get_size")
	var sz sizeInt32
	hr := wgcComCall(item, 7, uintptr(unsafe.Pointer(&sz))) // IGraphicsCaptureItem::get_Size
	if !wgcHRSucceeded(hr) || sz.Width <= 0 || sz.Height <= 0 {
		wgcRelease(item)
		return fmt.Errorf("item.get_Size failed: hr=0x%08X size=%dx%d", uint32(hr), sz.Width, sz.Height)
	}

	diaglog.SetBreadcrumb("wgc:create_pool")
	var pool uintptr
	hr = wgcComCall(
		e.poolStatics2,
		6, // IDirect3D11CaptureFramePoolStatics2::CreateFreeThreaded
		e.winrtD3DDevice,
		dxgiFormatB8G8R8A8Unorm,
		wgcFramePoolBuffers,
		packSizeInt32(sz.Width, sz.Height),
		uintptr(unsafe.Pointer(&pool)),
	)
	if !wgcHRSucceeded(hr) || pool == 0 {
		wgcRelease(item)
		return fmt.Errorf("CreateFreeThreaded(%dx%d) failed: 0x%08X", sz.Width, sz.Height, uint32(hr))
	}

	// Register FrameArrived callback before StartCapture so zero-poll event-driven rendering catches frame #1.
	var handlerPtr, handlerID uintptr
	var frameToken int64
	hasToken := false
	if hPtr, hID := newWGCFrameArrivedHandler(e.frameArrivedCh); hPtr != 0 {
		hrEvt := wgcComCall(pool, 8, hPtr, uintptr(unsafe.Pointer(&frameToken))) // IDirect3D11CaptureFramePool::add_FrameArrived
		if wgcHRSucceeded(hrEvt) {
			handlerPtr = hPtr
			handlerID = hID
			hasToken = true
		} else {
			gWGCFrameHandlers.Delete(hID)
			wgcRelease(hPtr)
			log.Printf("[live-capture] WGC add_FrameArrived warn hr=0x%08X (falling back to GPU-only poll)", uint32(hrEvt))
		}
	}

	diaglog.SetBreadcrumb("wgc:create_session")
	var sess uintptr
	hr = wgcComCall(pool, 10, item, uintptr(unsafe.Pointer(&sess))) // IDirect3D11CaptureFramePool::CreateCaptureSession
	if !wgcHRSucceeded(hr) || sess == 0 {
		if hasToken {
			wgcComCall(pool, 9, uintptr(frameToken))
		}
		if handlerPtr != 0 {
			gWGCFrameHandlers.Delete(handlerID)
			wgcRelease(handlerPtr)
		}
		wgcCloseAndRelease(pool)
		wgcRelease(item)
		return fmt.Errorf("CreateCaptureSession failed: 0x%08X", uint32(hr))
	}

	// Always keep WGC's built-in cursor disabled; cursor compositing is handled as a GPU sprite layer.
	diaglog.SetBreadcrumb("wgc:session_opts")
	var sess2 uintptr
	if wgcHRSucceeded(wgcComCall(sess, 0, uintptr(unsafe.Pointer(&iidIGraphicsCaptureSession2)), uintptr(unsafe.Pointer(&sess2)))) && sess2 != 0 {
		wgcComCall(sess2, 7, 0) // put_IsCursorCaptureEnabled(false)
		wgcRelease(sess2)
	}

	// Suppress the OS yellow capture border on Windows 10 21H1+ (Build 19043+) / Windows 11.
	e.borderless = false
	if getWindowsBuildNumber() >= 19043 {
		var sess3 uintptr
		if wgcHRSucceeded(wgcComCall(sess, 0, uintptr(unsafe.Pointer(&iidIGraphicsCaptureSession3)), uintptr(unsafe.Pointer(&sess3)))) && sess3 != 0 {
			hrBorder := wgcComCall(sess3, 7, 0) // put_IsBorderRequired(false)
			if wgcHRSucceeded(hrBorder) {
				e.borderless = true
			}
			wgcRelease(sess3)
		}
	}

	diaglog.SetBreadcrumb("wgc:start_capture")
	hr = wgcComCall(sess, 6) // IGraphicsCaptureSession::StartCapture
	if !wgcHRSucceeded(hr) {
		wgcCloseAndRelease(sess)
		if hasToken {
			wgcComCall(pool, 9, uintptr(frameToken))
		}
		if handlerPtr != 0 {
			gWGCFrameHandlers.Delete(handlerID)
			wgcRelease(handlerPtr)
		}
		wgcCloseAndRelease(pool)
		wgcRelease(item)
		return fmt.Errorf("StartCapture failed: 0x%08X", uint32(hr))
	}

	e.targetHWND = hwnd
	e.item = item
	e.pool = pool
	e.session = sess
	e.poolW = sz.Width
	e.poolH = sz.Height
	e.frameHandler = handlerPtr
	e.frameHandlerID = handlerID
	e.frameToken = frameToken
	e.hasFrameToken = hasToken
	e.eventDriven = hasToken
	e.everStarted = true
	diaglog.SetBreadcrumb("wgc:running")
	return nil
}

func (e *wgcEngine) StartTarget(hwnd uintptr) error {
	e.StopTarget()
	if hwnd == 0 {
		return errors.New("empty target HWND")
	}
	if ok, _, _ := procIsWindowWGC.Call(hwnd); ok == 0 {
		return fmt.Errorf("invalid target HWND 0x%X", hwnd)
	}
	diaglog.SetBreadcrumb("wgc:create_for_window")
	item, hr := e.createItemForWindow(hwnd)
	if !wgcHRSucceeded(hr) || item == 0 {
		return fmt.Errorf("CreateForWindow(0x%X) failed: 0x%08X", hwnd, uint32(hr))
	}
	return e.startWithItem(hwnd, item)
}

func (e *wgcEngine) startMonitorForTest(hMon uintptr) error {
	e.StopTarget()
	if hMon == 0 {
		return errors.New("empty monitor handle")
	}
	var item uintptr
	hr, _, _, _ := wgcComCallGuarded4(
		e.itemInterop,
		4, // IGraphicsCaptureItemInterop::CreateForMonitor
		hMon,
		uintptr(unsafe.Pointer(&iidIGraphicsCaptureItem)),
		uintptr(unsafe.Pointer(&item)),
	)
	if !wgcHRSucceeded(hr) || item == 0 {
		return fmt.Errorf("CreateForMonitor(0x%X) failed: 0x%08X", hMon, uint32(hr))
	}
	return e.startWithItem(hMon, item)
}

// PollLatestTexture drains queued WGC frames and delivers the newest GPU-resident ID3D11Texture2D
// directly to onTexture with ZERO CPU staging textures and ZERO GPU->CPU Map readbacks.
func (e *wgcEngine) PollLatestTexture(onTexture func(srcTex uintptr, texW, texH uint32, contentW, contentH int) error) (bool, error) {
	if e.pool == 0 {
		return false, errors.New("capture pool not started")
	}

	var latestFrame uintptr
	for i := 0; i < 8; i++ {
		var nextFrame uintptr
		hr := wgcComCall(e.pool, 7, uintptr(unsafe.Pointer(&nextFrame))) // TryGetNextFrame
		if !wgcHRSucceeded(hr) {
			if latestFrame != 0 {
				wgcCloseAndRelease(latestFrame)
			}
			return false, fmt.Errorf("TryGetNextFrame failed: 0x%08X", uint32(hr))
		}
		if nextFrame == 0 {
			break
		}
		if latestFrame != 0 {
			wgcCloseAndRelease(latestFrame)
		}
		latestFrame = nextFrame
	}
	if latestFrame == 0 {
		return false, nil
	}
	defer wgcCloseAndRelease(latestFrame)

	var contentSz sizeInt32
	hrSz := wgcComCall(latestFrame, 8, uintptr(unsafe.Pointer(&contentSz))) // get_ContentSize
	if !wgcHRSucceeded(hrSz) || contentSz.Width <= 0 || contentSz.Height <= 0 {
		return false, nil
	}
	needRecreate := contentSz.Width != e.poolW || contentSz.Height != e.poolH

	var surface uintptr
	hr := wgcComCall(latestFrame, 6, uintptr(unsafe.Pointer(&surface))) // get_Surface
	if !wgcHRSucceeded(hr) || surface == 0 {
		return false, fmt.Errorf("frame.get_Surface failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(surface)

	var access uintptr
	hr = wgcComCall(surface, 0, uintptr(unsafe.Pointer(&iidIDirect3DDxgiInterfaceAccess)), uintptr(unsafe.Pointer(&access)))
	if !wgcHRSucceeded(hr) || access == 0 {
		return false, fmt.Errorf("QI(IDirect3DDxgiInterfaceAccess) failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(access)

	var srcTex uintptr
	hr = wgcComCall(access, 3, uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(unsafe.Pointer(&srcTex))) // GetInterface
	if !wgcHRSucceeded(hr) || srcTex == 0 {
		return false, fmt.Errorf("GetInterface(ID3D11Texture2D) failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(srcTex)

	var texDesc d3d11Texture2DDesc
	wgcComCall(srcTex, 10, uintptr(unsafe.Pointer(&texDesc))) // ID3D11Texture2D::GetDesc
	if texDesc.Width == 0 || texDesc.Height == 0 || texDesc.Width > wgcMaxCaptureDim || texDesc.Height > wgcMaxCaptureDim {
		return false, nil
	}

	copyW := int(contentSz.Width)
	copyH := int(contentSz.Height)
	if copyW > int(texDesc.Width) {
		copyW = int(texDesc.Width)
	}
	if copyH > int(texDesc.Height) {
		copyH = int(texDesc.Height)
	}

	if onTexture != nil && copyW > 0 && copyH > 0 {
		if err := onTexture(srcTex, texDesc.Width, texDesc.Height, copyW, copyH); err != nil {
			return false, err
		}
	}

	if needRecreate && contentSz.Width > 0 && contentSz.Height > 0 {
		hrRec := wgcComCall(
			e.pool,
			6, // IDirect3D11CaptureFramePool::Recreate
			e.winrtD3DDevice,
			dxgiFormatB8G8R8A8Unorm,
			wgcFramePoolBuffers,
			packSizeInt32(contentSz.Width, contentSz.Height),
		)
		if wgcHRSucceeded(hrRec) {
			e.poolW = contentSz.Width
			e.poolH = contentSz.Height
		}
	}
	return true, nil
}

// --- Target / Runtime Types & Pure-GPU Event-Driven Controller ---

type liveMirrorTarget struct {
	Enabled   bool
	SessionID string
	Label     string
	HWND      uintptr
}

type liveMirrorRuntimeState struct {
	Running         bool
	Borderless      bool
	Backend         int32
	TargetSessionID string
	TargetLabel     string
	LastError       string
}

type liveCanvasRenderSnapshot struct {
	CanvasW       int
	CanvasH       int
	CompatCapture bool
	StatusText    string
	Cursor        gpuCursorState
	Playmod       gpuOverlayFrame
	PVP           gpuOverlayFrame
}

func isWindowCloakedForWGC(hwnd uintptr) bool {
	if hwnd == 0 || procDwmGetWindowAttributeWGC.Find() != nil {
		return false
	}
	var cloaked uint32
	hr, _, _ := procDwmGetWindowAttributeWGC.Call(hwnd, dwmwaCloakedWGC, uintptr(unsafe.Pointer(&cloaked)), unsafe.Sizeof(cloaked))
	return wgcHRSucceeded(hr) && cloaked != 0
}

func isHWNDUsableForWGC(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	if ok, _, _ := procIsWindowWGC.Call(hwnd); ok == 0 {
		return false
	}
	if vis, _, _ := procIsWindowVisible.Call(hwnd); vis == 0 {
		return false
	}
	if ic, _, _ := procIsIconic.Call(hwnd); ic != 0 {
		return false
	}
	style, _, _ := procGetWindowLongPtrShell.Call(hwnd, gwlStyle)
	if (style & wsChildWGC) != 0 {
		return false
	}
	if root, _, _ := procGetAncestor.Call(hwnd, gaRootWGC); root != 0 && root != hwnd {
		return false
	}
	if isWindowCloakedForWGC(hwnd) {
		return false
	}
	var rc rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	return (rc.Right-rc.Left) > 8 && (rc.Bottom-rc.Top) > 8
}

// liveGPUCanvasController runs WGC hardware capture + D3D11 SwapChain presentation strictly on one
// isolated MTA OS thread inside --live-canvas. Rendering is driven by WGC FrameArrived events and
// UI-side cursor/overlay/resize wakeups (zero rendering when static, zero CPU readback, zero GDI fallback).
const (
	liveCanvasFlipMinPresentInterval   = 16 * time.Millisecond  // ~60Hz max Present rate in Flip-model (smooth 60fps livestreaming on GPU zero-readback path)
	liveCanvasCompatMinPresentInterval = 33 * time.Millisecond  // ~30Hz max Present rate in Compat BitBlt DISCARD mode (above native 25fps, avoids DWM copy flood)
	wgcTargetSwitchDebounce            = 160 * time.Millisecond // Debounce rapid multi-account tab switches so pass-through accounts skip WGC session teardown/rebuild
	wgcTargetBecomingVisiblePoll       = 50 * time.Millisecond  // Fast re-check when a newly switched target HWND is still becoming visible
)

// liveTargetSwitchDebouncer coalesces rapid multi-account HWND switches (e.g. cycling 1->2->3->4
// during 4-account dungeon runs) so WGC only tears down and rebuilds its DWM capture session once
// the user settles on the final target for wgcTargetSwitchDebounce, while preserving 0ms startup
// for initial capture and immediate recovery for same-target retries or quick switch-backs.
type liveTargetSwitchDebouncer struct {
	debounce        time.Duration
	lastCommittedHW uintptr
	pendingHW       uintptr
	readyAt         time.Time
}

func newLiveTargetSwitchDebouncer(d time.Duration) liveTargetSwitchDebouncer {
	if d <= 0 {
		d = wgcTargetSwitchDebounce
	}
	return liveTargetSwitchDebouncer{debounce: d}
}

func (d *liveTargetSwitchDebouncer) Reset() {
	d.lastCommittedHW = 0
	d.pendingHW = 0
	d.readyAt = time.Time{}
}

func (d *liveTargetSwitchDebouncer) ClearPending() {
	d.pendingHW = 0
	d.readyAt = time.Time{}
}

func (d *liveTargetSwitchDebouncer) MarkCommitted(hwnd uintptr) {
	if hwnd != 0 {
		d.lastCommittedHW = hwnd
	}
	d.pendingHW = 0
	d.readyAt = time.Time{}
}

// NoteCandidate starts (or resets) the debounce window as soon as a different target HWND is
// announced, even if that HWND is still transitioning from SW_HIDE -> SW_SHOW.
func (d *liveTargetSwitchDebouncer) NoteCandidate(now time.Time, desiredHW uintptr) {
	if desiredHW == 0 {
		d.ClearPending()
		return
	}
	if d.lastCommittedHW == 0 || desiredHW == d.lastCommittedHW {
		d.ClearPending()
		return
	}
	if d.pendingHW != desiredHW {
		d.pendingHW = desiredHW
		d.readyAt = now.Add(d.debounce)
	}
}

// Evaluate decides whether WGC may immediately start capturing desiredHW at now, or returns the
// remaining debounce duration to wait before switching targets.
func (d *liveTargetSwitchDebouncer) Evaluate(now time.Time, activeHW, desiredHW uintptr) (allowStart bool, wait time.Duration) {
	if desiredHW == 0 {
		d.ClearPending()
		return false, 0
	}
	// Already capturing desiredHW: cancel any pending transient switch.
	if desiredHW == activeHW {
		d.MarkCommitted(desiredHW)
		return true, 0
	}
	// Initial capture startup (no prior committed target) or retrying/returning to the same target:
	// proceed immediately with 0ms debounce penalty.
	if d.lastCommittedHW == 0 || desiredHW == d.lastCommittedHW {
		d.ClearPending()
		return true, 0
	}
	if d.pendingHW != desiredHW {
		d.pendingHW = desiredHW
		d.readyAt = now.Add(d.debounce)
		return false, d.debounce
	}
	if now.Before(d.readyAt) {
		return false, d.readyAt.Sub(now)
	}
	d.ClearPending()
	return true, 0
}

// liveCanvasPerfStats reports lightweight live-canvas GPU presentation pacing metrics.
type liveCanvasPerfStats struct {
	PresentCount   uint64  `json:"present_count"`
	WGCFrameCount  uint64  `json:"wgc_frame_count"`
	CoalescedCount uint64  `json:"coalesced_count"`
	AvgPresentUs   uint32  `json:"avg_present_us"`
	MaxPresentUs   uint32  `json:"max_present_us"`
	PresentFPS     float64 `json:"present_fps"`
}

// livePresentPacer coalesces concurrent WGC frame arrivals and cursor/overlay redraws into
// a bounded SwapChain Present cadence so live-canvas never floods DWM or stalls on flip-queue backpressure.
type livePresentPacer struct {
	lastPresentAt  time.Time
	windowStart    time.Time
	windowPresents uint32
	presentFPSx10  uint32

	presentCount   uint64
	wgcFrameCount  uint64
	coalescedCount uint64
	presentUsTotal uint64
	presentUsMax   uint32
}

func livePresentMinInterval(compat bool) time.Duration {
	if compat {
		return liveCanvasCompatMinPresentInterval
	}
	return liveCanvasFlipMinPresentInterval
}

// ShouldPresentNow reports whether a Present may execute immediately at now, or returns the
// remaining wait duration before a trailing-edge coalesced Present should fire.
func (p *livePresentPacer) ShouldPresentNow(now time.Time, compat bool) (ready bool, wait time.Duration) {
	if p.lastPresentAt.IsZero() {
		return true, 0
	}
	minItv := livePresentMinInterval(compat)
	elapsed := now.Sub(p.lastPresentAt)
	if elapsed >= minItv {
		return true, 0
	}
	return false, minItv - elapsed
}

func (p *livePresentPacer) RecordWGCFrame() {
	p.wgcFrameCount++
}

func (p *livePresentPacer) RecordCoalesced() {
	p.coalescedCount++
}

func (p *livePresentPacer) RecordPresent(now time.Time, dur time.Duration) {
	p.lastPresentAt = now
	p.presentCount++
	us := uint64(dur.Microseconds())
	p.presentUsTotal += us
	if uint32(us) > p.presentUsMax {
		p.presentUsMax = uint32(us)
	}
	if p.windowStart.IsZero() {
		p.windowStart = now
		p.windowPresents = 1
		return
	}
	p.windowPresents++
	if elapsed := now.Sub(p.windowStart); elapsed >= time.Second {
		fpsX10 := uint32((float64(p.windowPresents)*10.0)/elapsed.Seconds() + 0.5)
		p.presentFPSx10 = fpsX10
		p.windowStart = now
		p.windowPresents = 0
	}
}

func (p *livePresentPacer) Snapshot() liveCanvasPerfStats {
	var avgUs uint32
	if p.presentCount > 0 {
		avgUs = uint32(p.presentUsTotal / p.presentCount)
	}
	return liveCanvasPerfStats{
		PresentCount:   p.presentCount,
		WGCFrameCount:  p.wgcFrameCount,
		CoalescedCount: p.coalescedCount,
		AvgPresentUs:   avgUs,
		MaxPresentUs:   p.presentUsMax,
		PresentFPS:     float64(p.presentFPSx10) / 10.0,
	}
}

type liveGPUCanvasController struct {
	hwnd             uintptr
	resolveTarget    func() liveMirrorTarget
	readRenderState  func() liveCanvasRenderSnapshot
	onStateDiff      func(liveMirrorRuntimeState)
	onGPUStateChange func(gpuActive bool, gpuErrText string)
	onPerf           func(liveCanvasPerfStats)

	mu         sync.RWMutex
	rt         liveMirrorRuntimeState
	started    bool
	nudgeCh    chan struct{}
	renderCh   chan struct{}
	stopCh     chan struct{}
	doneCh     chan struct{}
	closedOnce sync.Once
	stopping   atomic.Bool
}

func newLiveGPUCanvasController(
	hwnd uintptr,
	resolveTarget func() liveMirrorTarget,
	readRenderState func() liveCanvasRenderSnapshot,
	onStateDiff func(liveMirrorRuntimeState),
	onGPUStateChange func(gpuActive bool, gpuErrText string),
) *liveGPUCanvasController {
	return &liveGPUCanvasController{
		hwnd:             hwnd,
		resolveTarget:    resolveTarget,
		readRenderState:  readRenderState,
		onStateDiff:      onStateDiff,
		onGPUStateChange: onGPUStateChange,
		nudgeCh:          make(chan struct{}, 1),
		renderCh:         make(chan struct{}, 1),
		stopCh:           make(chan struct{}),
		doneCh:           make(chan struct{}),
	}
}

func (c *liveGPUCanvasController) Start() {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.mu.Unlock()
	go c.loop()
}

func (c *liveGPUCanvasController) NudgeTarget() {
	if c == nil || c.stopping.Load() {
		return
	}
	select {
	case c.nudgeCh <- struct{}{}:
	default:
	}
}

func (c *liveGPUCanvasController) RequestRender() {
	if c == nil || c.stopping.Load() {
		return
	}
	select {
	case c.renderCh <- struct{}{}:
	default:
	}
}

func (c *liveGPUCanvasController) Stop() {
	if c == nil {
		return
	}
	c.closedOnce.Do(func() {
		c.stopping.Store(true)
		close(c.stopCh)
	})
	c.mu.RLock()
	started := c.started
	c.mu.RUnlock()
	if started {
		<-c.doneCh
	}
}

func (c *liveGPUCanvasController) RuntimeState() liveMirrorRuntimeState {
	if c == nil {
		return liveMirrorRuntimeState{}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rt
}

func (c *liveGPUCanvasController) setRuntimeState(next liveMirrorRuntimeState) {
	c.mu.Lock()
	changed := c.rt != next
	c.rt = next
	c.mu.Unlock()
	if changed && c.onStateDiff != nil {
		c.onStateDiff(next)
	}
}

func (c *liveGPUCanvasController) loop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(c.doneCh)

	var eng *wgcEngine
	var renderer *d3d11CanvasRenderer
	drawer := newLiveCursorDrawer()
	var policy liveCaptureRetryPolicy
	var activeHWND uintptr
	var activeSessID string
	var lastErrText string
	var retryAfter time.Time
	var gpuReady bool
	var frameCh <-chan struct{}

	var timer *time.Timer
	var timerCh <-chan time.Time
	armTimer := func(d time.Duration) {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerCh = nil
		}
		if d > 0 {
			timer = time.NewTimer(d)
			timerCh = timer.C
		}
	}
	defer armTimer(0)

	var pacer livePresentPacer
	var pacePending bool
	var paceTimer *time.Timer
	var paceCh <-chan time.Time
	var lastPerfFlush time.Time
	armPaceTimer := func(d time.Duration) {
		if paceTimer != nil {
			if !paceTimer.Stop() {
				select {
				case <-paceTimer.C:
				default:
				}
			}
			paceTimer = nil
			paceCh = nil
		}
		if d > 0 {
			paceTimer = time.NewTimer(d)
			paceCh = paceTimer.C
		}
	}
	defer armPaceTimer(0)

	switchDebouncer := newLiveTargetSwitchDebouncer(wgcTargetSwitchDebounce)
	var debounceTimer *time.Timer
	var debounceCh <-chan time.Time
	armDebounceTimer := func(d time.Duration) {
		if debounceTimer != nil {
			if !debounceTimer.Stop() {
				select {
				case <-debounceTimer.C:
				default:
				}
			}
			debounceTimer = nil
			debounceCh = nil
		}
		if d > 0 {
			debounceTimer = time.NewTimer(d)
			debounceCh = debounceTimer.C
		}
	}
	defer armDebounceTimer(0)

	flushPerf := func(now time.Time) {
		if c.onPerf == nil {
			return
		}
		if !lastPerfFlush.IsZero() && now.Sub(lastPerfFlush) < 500*time.Millisecond {
			return
		}
		lastPerfFlush = now
		c.onPerf(pacer.Snapshot())
	}

	notifyGPU := func(active bool, errText string) {
		if active != gpuReady || errText != "" {
			gpuReady = active
			if c.onGPUStateChange != nil {
				c.onGPUStateChange(active, errText)
			}
		}
	}

	teardownGPU := func(clearFatal bool) {
		armDebounceTimer(0)
		if renderer != nil {
			renderer.Close()
			renderer = nil
		}
		if eng != nil {
			eng.Close()
			eng = nil
		}
		frameCh = nil
		activeHWND = 0
		activeSessID = ""
		if clearFatal {
			policy.Reset()
			switchDebouncer.Reset()
		}
		notifyGPU(false, "")
	}
	defer teardownGPU(true)

	ensureGPU := func() bool {
		if eng != nil && renderer != nil {
			return true
		}
		if policy.FatalUnsupported() {
			return false
		}
		snap := liveCanvasRenderSnapshot{CanvasW: 1000, CanvasH: 600}
		if c.readRenderState != nil {
			snap = c.readRenderState()
		}
		var err error
		if eng == nil {
			eng, err = newWGCEngineOnMTA()
			if err != nil {
				attempt, fatal, wait := policy.RecordInitFailure()
				log.Printf("[live-capture] hardware WGC init failed (attempt=%d fatal=%v): %v", attempt, fatal, err)
				if fatal {
					lastErrText = liveCaptureHardwareUnsupportedHint
					notifyGPU(false, lastErrText)
				} else {
					lastErrText = err.Error()
					retryAfter = time.Now().Add(wait)
					armTimer(wait)
				}
				return false
			}
		}
		if renderer == nil {
			renderer, err = newD3D11CanvasRenderer(eng.d3dDevice, eng.d3dCtx, c.hwnd, snap.CanvasW, snap.CanvasH, snap.CompatCapture)
			if err != nil {
				attempt, fatal, wait := policy.RecordInitFailure()
				log.Printf("[live-capture] D3D11 SwapChain init failed (attempt=%d fatal=%v): %v", attempt, fatal, err)
				eng.Close()
				eng = nil
				if fatal {
					lastErrText = liveCaptureHardwareUnsupportedHint
					notifyGPU(false, lastErrText)
				} else {
					lastErrText = err.Error()
					retryAfter = time.Now().Add(wait)
					armTimer(wait)
				}
				return false
			}
			log.Printf("[live-capture] D3D11 SwapChain ready (%dx%d compat=%v swapEffect=%d bufferCount=%d flags=0x%X)",
				renderer.swapW, renderer.swapH, renderer.compatCapture, renderer.swapEffect, renderer.bufferCount, renderer.swapFlags)
		}
		policy.RecordInitSuccess()
		frameCh = eng.FrameArrived()
		notifyGPU(true, "")
		return true
	}

	presentNow := func() {
		if renderer == nil {
			return
		}
		snap := liveCanvasRenderSnapshot{CanvasW: 1000, CanvasH: 600}
		if c.readRenderState != nil {
			snap = c.readRenderState()
		}
		status := snap.StatusText
		if lastErrText != "" && !renderer.hasGameFrame {
			status = lastErrText
		}
		if renderer.compatCapture != snap.CompatCapture {
			if err := renderer.ReconfigureCompat(snap.CanvasW, snap.CanvasH, snap.CompatCapture); err != nil {
				attempt, wait := policy.RecordPollFailure()
				log.Printf("[live-capture] D3D11 SwapChain compat switch failed (attempt=%d, rebuilding GPU pipeline): %v", attempt, err)
				lastErrText = err.Error()
				teardownGPU(false)
				retryAfter = time.Now().Add(wait)
				armTimer(wait)
				return
			}
			log.Printf("[live-capture] D3D11 SwapChain reconfigured (%dx%d compat=%v swapEffect=%d bufferCount=%d flags=0x%X)",
				renderer.swapW, renderer.swapH, renderer.compatCapture, renderer.swapEffect, renderer.bufferCount, renderer.swapFlags)
		}
		t0 := time.Now()
		if err := renderer.RenderAndPresent(snap.CanvasW, snap.CanvasH, status, snap.Playmod, snap.PVP, snap.Cursor, drawer); err != nil {
			attempt, wait := policy.RecordPollFailure()
			log.Printf("[live-capture] D3D11 Present failed (attempt=%d, rebuilding GPU pipeline): %v", attempt, err)
			lastErrText = err.Error()
			teardownGPU(false)
			retryAfter = time.Now().Add(wait)
			armTimer(wait)
			return
		}
		doneAt := time.Now()
		pacer.RecordPresent(doneAt, doneAt.Sub(t0))
		flushPerf(doneAt)
	}

	requestPacedPresent := func() {
		if renderer == nil {
			return
		}
		compat := renderer.compatCapture
		if c.readRenderState != nil {
			compat = c.readRenderState().CompatCapture
		}
		now := time.Now()
		if ready, wait := pacer.ShouldPresentNow(now, compat); ready {
			pacePending = false
			armPaceTimer(0)
			presentNow()
			return
		} else {
			pacer.RecordCoalesced()
			if !pacePending {
				pacePending = true
				armPaceTimer(wait)
			}
			flushPerf(now)
		}
	}

	syncTarget := func() {
		now := time.Now()
		target := liveMirrorTarget{}
		if c.resolveTarget != nil {
			target = c.resolveTarget()
		}
		if !target.Enabled {
			armTimer(0)
			if eng != nil || renderer != nil || activeHWND != 0 || lastErrText != "" {
				teardownGPU(true)
				lastErrText = ""
			}
			c.setRuntimeState(liveMirrorRuntimeState{})
			return
		}

		if policy.FatalUnsupported() {
			armTimer(0)
			c.setRuntimeState(liveMirrorRuntimeState{
				Running:         false,
				Borderless:      false,
				Backend:         liveCaptureBackendNone,
				TargetSessionID: target.SessionID,
				TargetLabel:     target.Label,
				LastError:       liveCaptureHardwareUnsupportedHint,
			})
			return
		}

		if !ensureGPU() {
			if policy.FatalUnsupported() {
				armTimer(0)
				c.setRuntimeState(liveMirrorRuntimeState{
					Running:         false,
					Backend:         liveCaptureBackendNone,
					TargetSessionID: target.SessionID,
					TargetLabel:     target.Label,
					LastError:       liveCaptureHardwareUnsupportedHint,
				})
			} else {
				c.setRuntimeState(liveMirrorRuntimeState{
					Running:         false,
					Backend:         liveCaptureBackendNone,
					TargetSessionID: target.SessionID,
					TargetLabel:     target.Label,
					LastError:       lastErrText,
				})
			}
			return
		}

		// Target window temporarily unavailable (no logged-in session, launching, switching, or minimized).
		if target.HWND == 0 || !isHWNDUsableForWGC(target.HWND) {
			policy.SyncTarget(0)
			if target.HWND != 0 {
				switchDebouncer.NoteCandidate(now, target.HWND)
			} else {
				switchDebouncer.ClearPending()
			}
			armDebounceTimer(0)
			if eng != nil && activeHWND != 0 {
				eng.StopTarget()
				activeHWND = 0
			}
			cleared := false
			if target.SessionID == "" && (activeSessID != "" || (renderer != nil && renderer.hasGameFrame)) {
				activeSessID = ""
				switchDebouncer.Reset()
				if renderer != nil {
					renderer.ClearGameFrame()
				}
				cleared = true
			}
			// Always show waiting status card once if no frame is currently displayed.
			if cleared || (renderer != nil && !renderer.hasGameFrame) {
				presentNow()
			}
			c.setRuntimeState(liveMirrorRuntimeState{
				Running:         false,
				Borderless:      eng != nil && eng.borderless,
				Backend:         liveCaptureBackendWGCHW,
				TargetSessionID: target.SessionID,
				TargetLabel:     target.Label,
				LastError:       lastErrText,
			})
			if target.HWND != 0 {
				// Target HWND exists but is mid-transition (e.g. SW_HIDE -> SW_SHOW); re-check promptly.
				armTimer(wgcTargetBecomingVisiblePoll)
			} else if target.SessionID != "" {
				// Waiting for a session's Flash HWND to finish appearing.
				armTimer(250 * time.Millisecond)
			} else {
				// Zero logged-in sessions: sleep completely idle until nudgeCh arrives!
				armTimer(0)
			}
			return
		}

		policy.SyncTarget(target.HWND)

		if activeHWND != target.HWND {
			allowStart, debounceWait := switchDebouncer.Evaluate(now, activeHWND, target.HWND)
			if !allowStart {
				// Keep the last rendered frame steady on the live canvas during the brief switch
				// debounce window; only release the previous WGC session if its HWND is already hidden.
				if eng != nil && activeHWND != 0 && !isHWNDUsableForWGC(activeHWND) {
					eng.StopTarget()
					activeHWND = 0
				}
				armDebounceTimer(debounceWait)
				return
			}
			armDebounceTimer(0)
			if now.Before(retryAfter) && activeHWND == 0 {
				armTimer(time.Until(retryAfter))
				return
			}
			switchDebouncer.MarkCommitted(target.HWND)
			if err := eng.StartTarget(target.HWND); err != nil {
				stillUsable := isHWNDUsableForWGC(target.HWND)
				attempt, wait, showHint := policy.RecordStartFailure(target.HWND, stillUsable)
				if stillUsable {
					log.Printf("[live-capture] WGC StartTarget(0x%X, attempt=%d) failed: %v", target.HWND, attempt, err)
				}
				if showHint {
					lastErrText = liveCaptureTargetStartHint
				} else if stillUsable {
					lastErrText = err.Error()
				}
				retryAfter = now.Add(wait)
				armTimer(wait)
				if renderer != nil && !renderer.hasGameFrame {
					presentNow()
				}
				c.setRuntimeState(liveMirrorRuntimeState{
					Running:         false,
					Borderless:      eng.borderless,
					Backend:         liveCaptureBackendWGCHW,
					TargetSessionID: target.SessionID,
					TargetLabel:     target.Label,
					LastError:       lastErrText,
				})
				return
			}
			policy.RecordStartSuccess(target.HWND)
			activeHWND = target.HWND
			activeSessID = target.SessionID
			lastErrText = ""
			log.Printf("[live-capture] WGC GPU zero-readback started hwnd=0x%X sess=%s borderless=%v eventDriven=%v",
				activeHWND, activeSessID, eng.borderless, eng.EventDriven())
			c.setRuntimeState(liveMirrorRuntimeState{
				Running:         true,
				Borderless:      eng.borderless,
				Backend:         liveCaptureBackendWGCHW,
				TargetSessionID: target.SessionID,
				TargetLabel:     target.Label,
			})
		} else {
			switchDebouncer.MarkCommitted(activeHWND)
			armDebounceTimer(0)
			if activeSessID != target.SessionID {
				activeSessID = target.SessionID
				c.setRuntimeState(liveMirrorRuntimeState{
					Running:         true,
					Borderless:      eng.borderless,
					Backend:         liveCaptureBackendWGCHW,
					TargetSessionID: target.SessionID,
					TargetLabel:     target.Label,
				})
			}
		}

		if eng.EventDriven() {
			armTimer(wgcIdleHealthCheckInterval)
		} else {
			armTimer(wgcFallbackPollInterval)
		}
	}

	handleIncomingFrame := func() {
		if eng == nil || renderer == nil || activeHWND == 0 {
			return
		}
		diaglog.SetBreadcrumb("wgc:gpu_frame")
		got, err := eng.PollLatestTexture(func(srcTex uintptr, texW, texH uint32, contentW, contentH int) error {
			return renderer.UpdateGameTexture(srcTex, texW, texH, contentW, contentH)
		})
		if err != nil {
			attempt, wait := policy.RecordPollFailure()
			log.Printf("[live-capture] WGC frame error (attempt=%d, rebuilding session): %v", attempt, err)
			lastErrText = err.Error()
			eng.StopTarget()
			activeHWND = 0
			retryAfter = time.Now().Add(wait)
			armTimer(wait)
			c.setRuntimeState(liveMirrorRuntimeState{
				Running:         false,
				Borderless:      eng.borderless,
				Backend:         liveCaptureBackendWGCHW,
				TargetSessionID: activeSessID,
				LastError:       lastErrText,
			})
			return
		}
		if got {
			pacer.RecordWGCFrame()
			policy.RecordPollSuccess()
			if lastErrText != "" {
				lastErrText = ""
			}
			requestPacedPresent()
		}
	}

	// Initial bring-up so the SwapChain presents the ready screen immediately without waiting.
	syncTarget()

	for {
		select {
		case <-c.stopCh:
			teardownGPU(true)
			c.setRuntimeState(liveMirrorRuntimeState{})
			return

		case <-frameCh:
			handleIncomingFrame()

		case <-c.renderCh:
			if renderer != nil {
				requestPacedPresent()
			} else if !policy.FatalUnsupported() {
				syncTarget()
			}

		case <-paceCh:
			paceTimer = nil
			paceCh = nil
			if pacePending && renderer != nil {
				pacePending = false
				presentNow()
			}

		case <-c.nudgeCh:
			syncTarget()

		case <-debounceCh:
			debounceTimer = nil
			debounceCh = nil
			syncTarget()

		case <-timerCh:
			if eng != nil && activeHWND != 0 {
				if !isHWNDUsableForWGC(activeHWND) {
					syncTarget()
					continue
				}
				if !eng.EventDriven() {
					handleIncomingFrame()
					armTimer(wgcFallbackPollInterval)
				} else {
					// Idle health tick: ZERO rendering when no FrameArrived arrived!
					armTimer(wgcIdleHealthCheckInterval)
				}
			} else {
				syncTarget()
			}
		}
	}
}
