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
	procPrintWindowWGC                       = modUser32.NewProc("PrintWindow")
)

type comGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	// Standard DXGI / D3D11 / WinRT IIDs verified against Windows SDK 10.0.26100.0 headers.
	iidIDXGIDevice                        = comGUID{0x54EC77FA, 0x1377, 0x44E6, [8]byte{0x8C, 0x32, 0x88, 0xFD, 0x5F, 0x44, 0xC8, 0x4C}}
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
)

const (
	roInitMultithreaded = 1
	rpcEChangedModeHR   = 0x80010106
	eInvalidArgHR       = 0x80070057

	d3dDriverTypeHardware    = 1
	d3dDriverTypeWarp        = 5
	d3d11CreateDevBGRA       = 0x20
	d3d11SDKVersion          = 7
	d3dFeatureLevel110       = 0xB000
	d3dFeatureLevel101       = 0xA100
	d3dFeatureLevel100       = 0xA000
	dxgiFormatB8G8R8A8Unorm  = 87
	d3d11UsageStaging        = 3
	d3d11CPUAccessRead       = 0x20000
	d3d11MapRead             = 1
	wgcFramePoolBuffers        = 2
	wgcCapturePollInterval     = 33 * time.Millisecond // ~30Hz for backdrop-only / GDI fallback
	wgcCapturePollHighInterval = 16 * time.Millisecond // ~60Hz for smooth Browser Source mouse cursor & frames
	wgcTargetRetryInterval     = 200 * time.Millisecond
	wgcMaxCaptureDim           = 8192
	wgcMaxConsecutiveFailures  = 3

	pwClientOnly        = 0x00000001
	pwRenderFullContent = 0x00000002

	liveCaptureModeWGCHW   int32 = 0 // WGC + D3D11 Hardware (auto-fallback to WARP/GDI on failure)
	liveCaptureModeWGCWARP int32 = 1 // WGC + D3D11 WARP software device (bypasses faulty GPU drivers/hooks)
	liveCaptureModeGDI     int32 = 2 // Pure Win32 PrintWindow(PW_RENDERFULLCONTENT) / BitBlt (zero D3D11/WinRT)

	liveCaptureBackendNone    int32 = 0
	liveCaptureBackendWGCHW   int32 = 1
	liveCaptureBackendWGCWARP int32 = 2
	liveCaptureBackendGDI     int32 = 3
)

func liveCaptureModeName(mode int32) string {
	switch mode {
	case liveCaptureModeWGCWARP:
		return "wgc_warp"
	case liveCaptureModeGDI:
		return "gdi"
	default:
		return "wgc_hw"
	}
}

func liveCaptureBackendName(b int32) string {
	switch b {
	case liveCaptureBackendWGCHW:
		return "wgc_hw"
	case liveCaptureBackendWGCWARP:
		return "wgc_warp"
	case liveCaptureBackendGDI:
		return "gdi"
	default:
		return ""
	}
}

func nextFallbackCaptureMode(cur int32) (int32, bool) {
	switch cur {
	case liveCaptureModeWGCHW:
		return liveCaptureModeWGCWARP, true
	case liveCaptureModeWGCWARP:
		return liveCaptureModeGDI, true
	default:
		return liveCaptureModeGDI, false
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

type d3d11MappedSubresource struct {
	PData      uintptr
	RowPitch   uint32
	DepthPitch uint32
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
		return 0x80004003 // E_POINTER
	}
	vtbl := *(*uintptr)(wgcNativePtr(obj))
	if vtbl == 0 {
		return 0x80004003 // E_POINTER
	}
	fn := *(*uintptr)(unsafe.Add(wgcNativePtr(vtbl), uintptr(slot)*unsafe.Sizeof(uintptr(0))))
	if fn == 0 {
		return 0x80004003 // E_POINTER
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
			// Verify GraphicsCaptureSession.IsSupported() and CreateFreeThreaded factory availability.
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

// liveFrameStore holds the latest top-down 32bpp BGRA frame captured by WGC.
// Writers swap buffers under a short mutex lock; UI readers paint directly without allocating.
type liveFrameStore struct {
	mu              sync.RWMutex
	pixels          []byte
	scratch         []byte
	width           int
	height          int
	seq             uint64
	targetSessionID string
}

func (s *liveFrameStore) Publish(w, h int, targetSessionID string, fill func(dst []byte) bool) uint64 {
	if s == nil || w <= 0 || h <= 0 || w > wgcMaxCaptureDim || h > wgcMaxCaptureDim {
		return 0
	}
	need := w * h * 4
	if cap(s.scratch) < need {
		s.scratch = make([]byte, need)
	}
	buf := s.scratch[:need]
	if !fill(buf) {
		return 0
	}
	s.mu.Lock()
	old := s.pixels
	s.pixels = buf
	s.scratch = old
	s.width = w
	s.height = h
	s.targetSessionID = targetSessionID
	s.seq++
	seq := s.seq
	s.mu.Unlock()
	return seq
}

func (s *liveFrameStore) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.width = 0
	s.height = 0
	s.targetSessionID = ""
	s.seq++
	s.mu.Unlock()
}

func (s *liveFrameStore) ReadFrame(fn func(pixels []byte, w, h int, seq uint64, targetSessionID string)) bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.width <= 0 || s.height <= 0 || len(s.pixels) < s.width*s.height*4 {
		return false
	}
	fn(s.pixels[:s.width*s.height*4], s.width, s.height, s.seq, s.targetSessionID)
	return true
}

// wgcEngine manages the D3D11 device + WinRT Graphics Capture session strictly on one locked MTA OS thread.
type wgcEngine struct {
	roInit          bool
	usedWarp        bool
	everStarted     bool
	d3dDevice       uintptr
	d3dCtx          uintptr
	winrtD3DDevice  uintptr
	itemInterop     uintptr
	poolStatics2    uintptr
	targetHWND      uintptr
	item            uintptr
	pool            uintptr
	session         uintptr
	session2        uintptr
	poolW           int32
	poolH           int32
	stagingTex      uintptr
	stagingW        uint32
	stagingH        uint32
	borderless      bool
	cursorEnabled   bool
}

func newWGCEngineOnMTA() (*wgcEngine, error) {
	return newWGCEngineOnMTAWithDriver(false)
}

func newWGCEngineOnMTAWithDriver(preferWarp bool) (*wgcEngine, error) {
	if procRoInitialize.Find() != nil || procD3D11CreateDevice.Find() != nil || procCreateDirect3D11DeviceFromDXGIDevice.Find() != nil {
		return nil, errors.New("当前系统不支持 Windows Graphics Capture（需 Windows 10 1903 及以上）")
	}
	e := &wgcEngine{}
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
	var drivers []uintptr
	if preferWarp {
		drivers = []uintptr{d3dDriverTypeWarp}
	} else {
		drivers = []uintptr{d3dDriverTypeHardware, d3dDriverTypeWarp}
	}
	var lastHR uintptr
	for _, drv := range drivers {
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
		lastHR = hr
		if wgcHRSucceeded(hr) && dev != 0 && ctx != 0 {
			e.usedWarp = (drv == d3dDriverTypeWarp)
			break
		}
		wgcRelease(ctx)
		wgcRelease(dev)
		dev, ctx = 0, 0
	}
	if dev == 0 || ctx == 0 {
		return fmt.Errorf("D3D11CreateDevice failed: 0x%08X", uint32(lastHR))
	}
	e.d3dDevice = dev
	e.d3dCtx = ctx

	// Enable D3D11 multithread protection: CreateFreeThreaded accesses the D3D11 device/context from
	// an internal WinRT worker thread concurrently with our polling thread (critical on Win10 2004 / WDDM 2.7).
	diaglog.SetBreadcrumb("wgc:d3d11_multithread")
	var mt uintptr
	if wgcHRSucceeded(wgcComCall(e.d3dDevice, 0, uintptr(unsafe.Pointer(&iidID3D10Multithread)), uintptr(unsafe.Pointer(&mt)))) && mt != 0 {
		wgcComCall(mt, 5, 1) // ID3D10Multithread::SetMultithreadProtected(TRUE)
		wgcRelease(mt)
	}

	diaglog.SetBreadcrumb("wgc:dxgi_interop")
	var dxgiDev uintptr
	hr := wgcComCall(e.d3dDevice, 0, uintptr(unsafe.Pointer(&iidIDXGIDevice)), uintptr(unsafe.Pointer(&dxgiDev)))
	if !wgcHRSucceeded(hr) || dxgiDev == 0 {
		return fmt.Errorf("QI(IDXGIDevice) failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(dxgiDev)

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

func (e *wgcEngine) StopTarget() {
	if e.session2 != 0 {
		wgcRelease(e.session2)
		e.session2 = 0
	}
	if e.session != 0 {
		wgcCloseAndRelease(e.session)
		e.session = 0
	}
	if e.pool != 0 {
		wgcCloseAndRelease(e.pool)
		e.pool = 0
	}
	if e.item != 0 {
		wgcRelease(e.item)
		e.item = 0
	}
	e.targetHWND = 0
	e.poolW = 0
	e.poolH = 0
	e.cursorEnabled = false
}

func (e *wgcEngine) releaseStaging() {
	if e.stagingTex != 0 {
		wgcRelease(e.stagingTex)
		e.stagingTex = 0
	}
	e.stagingW = 0
	e.stagingH = 0
}

func (e *wgcEngine) Close() {
	e.StopTarget()
	e.releaseStaging()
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
			// Give GraphicsCapture.dll internal background threads a brief window to finish
			// unwinding before tearing down COM/WinRT on older Windows 10 (19041) builds.
			time.Sleep(20 * time.Millisecond)
		}
		procRoUninitialize.Call()
		e.roInit = false
	}
}

func (e *wgcEngine) createItemForWindow(hwnd uintptr) (uintptr, uintptr) {
	var item uintptr
	hr := wgcComCall(
		e.itemInterop,
		3, // IGraphicsCaptureItemInterop::CreateForWindow
		hwnd,
		uintptr(unsafe.Pointer(&iidIGraphicsCaptureItem)),
		uintptr(unsafe.Pointer(&item)),
	)
	if wgcHRSucceeded(hr) && item != 0 {
		return item, hr
	}
	if uint32(hr) != eInvalidArgHR {
		return 0, hr
	}

	// Older Windows 10 builds reject WS_EX_TOOLWINDOW (and occasionally owned popups) inside CreateForWindow
	// with E_INVALIDARG (0x80070057). Validation occurs only at CreateForWindow invocation time, so temporarily
	// stripping the flag for that single call and restoring immediately keeps taskbar & Z-order untouched.
	origEx, _, _ := procGetWindowLongPtrShell.Call(hwnd, gwlExStyle)
	origOwner, _, _ := procGetWindowLongPtrShell.Call(hwnd, gwlpHwndParentShell)
	hadTool := (origEx & wsExToolWindowShell) != 0
	if !hadTool && origOwner == 0 {
		return 0, hr
	}

	clearedTool := false
	clearedOwner := false
	defer func() {
		if clearedOwner {
			procSetWindowLongPtrShell.Call(hwnd, gwlpHwndParentShell, origOwner)
		}
		if clearedTool {
			procSetWindowLongPtrShell.Call(hwnd, gwlExStyle, origEx)
		}
	}()

	if hadTool {
		procSetWindowLongPtrShell.Call(hwnd, gwlExStyle, origEx&^wsExToolWindowShell)
		clearedTool = true
		hr = wgcComCall(
			e.itemInterop,
			3,
			hwnd,
			uintptr(unsafe.Pointer(&iidIGraphicsCaptureItem)),
			uintptr(unsafe.Pointer(&item)),
		)
		if wgcHRSucceeded(hr) && item != 0 {
			return item, hr
		}
	}
	if origOwner != 0 && uint32(hr) == eInvalidArgHR {
		procSetWindowLongPtrShell.Call(hwnd, gwlpHwndParentShell, 0)
		clearedOwner = true
		hr = wgcComCall(
			e.itemInterop,
			3,
			hwnd,
			uintptr(unsafe.Pointer(&iidIGraphicsCaptureItem)),
			uintptr(unsafe.Pointer(&item)),
		)
		if wgcHRSucceeded(hr) && item != 0 {
			return item, hr
		}
	}
	return 0, hr
}

func (e *wgcEngine) SetCursorEnabled(want bool) {
	if e == nil || e.session2 == 0 || e.cursorEnabled == want {
		return
	}
	var flag uintptr
	if want {
		flag = 1
	}
	if wgcHRSucceeded(wgcComCall(e.session2, 7, flag)) {
		e.cursorEnabled = want
	}
}

func (e *wgcEngine) startWithItem(hwnd, item uintptr, wantCursor bool) error {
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

	diaglog.SetBreadcrumb("wgc:create_session")
	var sess uintptr
	hr = wgcComCall(pool, 10, item, uintptr(unsafe.Pointer(&sess))) // IDirect3D11CaptureFramePool::CreateCaptureSession
	if !wgcHRSucceeded(hr) || sess == 0 {
		wgcCloseAndRelease(pool)
		wgcRelease(item)
		return fmt.Errorf("CreateCaptureSession failed: 0x%08X", uint32(hr))
	}

	// Always keep WGC's built-in cursor disabled; cursor compositing is handled deterministically
	// in --live-canvas via GetCursorInfo + DrawIconEx (with vector fallback), avoiding both missing
	// cursors on WS_EX_TOOLWINDOW ActiveX windows and double-cursor ghosting on mainHWND backdrop.
	diaglog.SetBreadcrumb("wgc:session_opts")
	var sess2 uintptr
	if wgcHRSucceeded(wgcComCall(sess, 0, uintptr(unsafe.Pointer(&iidIGraphicsCaptureSession2)), uintptr(unsafe.Pointer(&sess2)))) && sess2 != 0 {
		wgcComCall(sess2, 7, 0) // put_IsCursorCaptureEnabled(false)
		wgcRelease(sess2)
	}

	// Suppress the OS yellow capture border on Windows 10 21H1+ (Build 19043+) / Windows 11.
	// Skip QI(IGraphicsCaptureSession3) completely on older Win10 builds (e.g. 2004 Build 19041).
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
	e.everStarted = true
	diaglog.SetBreadcrumb("wgc:running")
	return nil
}

func (e *wgcEngine) StartTarget(hwnd uintptr, wantCursor bool) error {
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
	return e.startWithItem(hwnd, item, wantCursor)
}

func (e *wgcEngine) startMonitorForTest(hMon uintptr) error {
	e.StopTarget()
	if hMon == 0 {
		return errors.New("empty monitor handle")
	}
	var item uintptr
	hr := wgcComCall(
		e.itemInterop,
		4, // IGraphicsCaptureItemInterop::CreateForMonitor
		hMon,
		uintptr(unsafe.Pointer(&iidIGraphicsCaptureItem)),
		uintptr(unsafe.Pointer(&item)),
	)
	if !wgcHRSucceeded(hr) || item == 0 {
		return fmt.Errorf("CreateForMonitor(0x%X) failed: 0x%08X", hMon, uint32(hr))
	}
	return e.startWithItem(hMon, item, true)
}

func (e *wgcEngine) ensureStaging(w, h uint32) error {
	if e.stagingTex != 0 && e.stagingW == w && e.stagingH == h {
		return nil
	}
	e.releaseStaging()
	desc := d3d11Texture2DDesc{
		Width:          w,
		Height:         h,
		MipLevels:      1,
		ArraySize:      1,
		Format:         dxgiFormatB8G8R8A8Unorm,
		SampleDesc:     dxgiSampleDesc{Count: 1, Quality: 0},
		Usage:          d3d11UsageStaging,
		BindFlags:      0,
		CPUAccessFlags: d3d11CPUAccessRead,
		MiscFlags:      0,
	}
	var tex uintptr
	hr := wgcComCall(
		e.d3dDevice,
		5, // ID3D11Device::CreateTexture2D
		uintptr(unsafe.Pointer(&desc)),
		0,
		uintptr(unsafe.Pointer(&tex)),
	)
	if !wgcHRSucceeded(hr) || tex == 0 {
		return fmt.Errorf("CreateTexture2D(staging %dx%d) failed: 0x%08X", w, h, uint32(hr))
	}
	e.stagingTex = tex
	e.stagingW = w
	e.stagingH = h
	return nil
}

// PollLatest drains queued frames from the pool and copies only the newest frame into store.
// Returns (gotFrame, err). A non-nil err indicates the capture session or device needs recovery.
func (e *wgcEngine) PollLatest(store *liveFrameStore, targetSessionID string) (bool, error) {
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

	// If window size changed, recreate pool right after grabbing this frame so subsequent frames match.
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

	if err := e.ensureStaging(texDesc.Width, texDesc.Height); err != nil {
		return false, err
	}

	wgcComCall(e.d3dCtx, 47, e.stagingTex, srcTex) // ID3D11DeviceContext::CopyResource

	var mapped d3d11MappedSubresource
	hr = wgcComCall(
		e.d3dCtx,
		14, // ID3D11DeviceContext::Map
		e.stagingTex,
		0,
		d3d11MapRead,
		0,
		uintptr(unsafe.Pointer(&mapped)),
	)
	if !wgcHRSucceeded(hr) || mapped.PData == 0 {
		return false, fmt.Errorf("ID3D11DeviceContext::Map failed: 0x%08X", uint32(hr))
	}

	copyW := int(contentSz.Width)
	copyH := int(contentSz.Height)
	if copyW > int(texDesc.Width) {
		copyW = int(texDesc.Width)
	}
	if copyH > int(texDesc.Height) {
		copyH = int(texDesc.Height)
	}
	rowBytes := copyW * 4
	pitch := int(mapped.RowPitch)

	published := false
	if copyW > 0 && copyH > 0 && pitch >= rowBytes {
		seq := store.Publish(copyW, copyH, targetSessionID, func(dst []byte) bool {
			srcBase := wgcNativePtr(mapped.PData)
			if pitch == rowBytes {
				src := unsafe.Slice((*byte)(srcBase), rowBytes*copyH)
				copy(dst, src)
				return true
			}
			for y := 0; y < copyH; y++ {
				rowPtr := unsafe.Add(srcBase, uintptr(y*pitch))
				srcRow := unsafe.Slice((*byte)(rowPtr), rowBytes)
				copy(dst[y*rowBytes:(y+1)*rowBytes], srcRow)
			}
			return true
		})
		published = seq != 0
	}
	wgcComCall(e.d3dCtx, 15, e.stagingTex, 0) // ID3D11DeviceContext::Unmap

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
		} else {
			return published, fmt.Errorf("pool.Recreate(%dx%d) failed: 0x%08X", contentSz.Width, contentSz.Height, uint32(hrRec))
		}
	}
	return published, nil
}

// gdiWindowCapturer captures a visible Win32 window directly into a reusable 32bpp top-down BGRA DIB
// via PrintWindow(PW_CLIENTONLY|PW_RENDERFULLCONTENT) (with BitBlt fallback), requiring zero D3D11 or WinRT.
type gdiWindowCapturer struct {
	memDC  uintptr
	dib    uintptr
	oldBmp uintptr
	bits   unsafe.Pointer
	w      int
	h      int
}

func (g *gdiWindowCapturer) Close() {
	if g == nil {
		return
	}
	if g.memDC != 0 {
		if g.oldBmp != 0 {
			procSelectObject.Call(g.memDC, g.oldBmp)
		}
		if g.dib != 0 {
			procDeleteObject.Call(g.dib)
		}
		procDeleteDC.Call(g.memDC)
	} else if g.dib != 0 {
		procDeleteObject.Call(g.dib)
	}
	g.memDC = 0
	g.dib = 0
	g.oldBmp = 0
	g.bits = nil
	g.w = 0
	g.h = 0
}

func (g *gdiWindowCapturer) ensureSurface(w, h int) bool {
	if w <= 0 || h <= 0 || w > wgcMaxCaptureDim || h > wgcMaxCaptureDim {
		return false
	}
	if g.memDC != 0 && g.dib != 0 && g.bits != nil && g.w == w && g.h == h {
		return true
	}
	g.Close()
	hdcScreen, _, _ := procGetDC.Call(0)
	memDC, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	if hdcScreen != 0 {
		procReleaseDC.Call(0, hdcScreen)
	}
	if memDC == 0 {
		return false
	}
	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = int32(w)
	bmi.BmiHeader.BiHeight = -int32(h) // top-down 32bpp BGRA
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB
	var bits unsafe.Pointer
	dib, _, _ := procCreateDIBSection.Call(
		memDC,
		uintptr(unsafe.Pointer(&bmi)),
		dibRGBColors,
		uintptr(unsafe.Pointer(&bits)),
		0,
		0,
	)
	if dib == 0 || bits == nil {
		procDeleteDC.Call(memDC)
		return false
	}
	oldBmp, _, _ := procSelectObject.Call(memDC, dib)
	g.memDC = memDC
	g.dib = dib
	g.oldBmp = oldBmp
	g.bits = bits
	g.w = w
	g.h = h
	return true
}

func (g *gdiWindowCapturer) Capture(hwnd uintptr, store *liveFrameStore, targetSessionID string) (bool, error) {
	if !isHWNDUsableForWGC(hwnd) {
		return false, nil
	}
	var rc rect
	if ok, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc))); ok == 0 {
		return false, nil
	}
	w := int(rc.Right - rc.Left)
	h := int(rc.Bottom - rc.Top)
	if w <= 8 || h <= 8 || w > wgcMaxCaptureDim || h > wgcMaxCaptureDim {
		return false, nil
	}
	if !g.ensureSurface(w, h) {
		return false, fmt.Errorf("GDI CreateDIBSection(%dx%d) failed", w, h)
	}

	ok := false
	if procPrintWindowWGC.Find() == nil {
		if r, _, _ := procPrintWindowWGC.Call(hwnd, g.memDC, uintptr(pwClientOnly|pwRenderFullContent)); r != 0 {
			ok = true
		} else if r, _, _ := procPrintWindowWGC.Call(hwnd, g.memDC, uintptr(pwRenderFullContent)); r != 0 {
			ok = true
		}
	}
	if !ok {
		srcDC, _, _ := procGetDC.Call(hwnd)
		if srcDC != 0 {
			if r, _, _ := procBitBlt.Call(g.memDC, 0, 0, uintptr(w), uintptr(h), srcDC, 0, 0, srcCopy); r != 0 {
				ok = true
			}
			procReleaseDC.Call(hwnd, srcDC)
		}
	}
	if !ok {
		return false, fmt.Errorf("GDI PrintWindow/BitBlt(0x%X) failed", hwnd)
	}

	need := w * h * 4
	src := unsafe.Slice((*byte)(g.bits), need)
	seq := store.Publish(w, h, targetSessionID, func(dst []byte) bool {
		copy(dst, src)
		return true
	})
	return seq != 0, nil
}

// liveMirrorTarget describes the current desired capture target resolved by the controller.
type liveMirrorTarget struct {
	Enabled    bool
	WantCursor bool
	HighRate   bool
	Mode       int32
	SessionID  string
	Label      string
	HWND       uintptr
}

type liveMirrorRuntimeState struct {
	Running         bool
	Borderless      bool
	CursorActive    bool
	Backend         int32
	TargetSessionID string
	TargetLabel     string
	LastError       string
}

// liveMirrorController runs capture strictly on an isolated background MTA OS thread,
// supporting automatic WGC HW -> WGC WARP -> GDI PrintWindow fallback.
type liveMirrorController struct {
	store       *liveFrameStore
	resolveFn   func() liveMirrorTarget
	onFrame     func()
	onStateDiff func()

	mu         sync.RWMutex
	rt         liveMirrorRuntimeState
	started    bool
	nudgeCh    chan struct{}
	stopCh     chan struct{}
	doneCh     chan struct{}
	closedOnce sync.Once
	stopping   atomic.Bool
}

func newLiveMirrorController(store *liveFrameStore, resolveFn func() liveMirrorTarget, onFrame func(), onStateDiff func()) *liveMirrorController {
	return &liveMirrorController{
		store:       store,
		resolveFn:   resolveFn,
		onFrame:     onFrame,
		onStateDiff: onStateDiff,
		nudgeCh:     make(chan struct{}, 1),
		stopCh:      make(chan struct{}),
		doneCh:      make(chan struct{}),
	}
}

func (c *liveMirrorController) Start() {
	c.mu.Lock()
	if c.started {
		c.mu.Unlock()
		return
	}
	c.started = true
	c.mu.Unlock()
	go c.loop()
}

func (c *liveMirrorController) Nudge() {
	if c == nil || c.stopping.Load() {
		return
	}
	select {
	case c.nudgeCh <- struct{}{}:
	default:
	}
}

func (c *liveMirrorController) Stop() {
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

func (c *liveMirrorController) RuntimeState() liveMirrorRuntimeState {
	if c == nil {
		return liveMirrorRuntimeState{}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.rt
}

func (c *liveMirrorController) setRuntimeState(next liveMirrorRuntimeState) {
	c.mu.Lock()
	changed := c.rt != next
	c.rt = next
	c.mu.Unlock()
	if changed && c.onStateDiff != nil {
		c.onStateDiff()
	}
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
	var rc rect
	procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	return (rc.Right-rc.Left) > 8 && (rc.Bottom-rc.Top) > 8
}

func (c *liveMirrorController) loop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(c.doneCh)

	var eng *wgcEngine
	var gdiCap gdiWindowCapturer
	defer func() {
		if eng != nil {
			eng.Close()
		}
		gdiCap.Close()
	}()

	var activeHWND uintptr
	var activeSessID string
	var activeMode int32
	var modeInitialized bool
	var consecutiveWGCStarts int
	var consecutiveWGCPolls int
	var gdiLoggedHWND uintptr
	var lastErrText string
	var retryAfter time.Time
	var ticker *time.Ticker
	var tickCh <-chan time.Time
	var tickDur time.Duration

	setTickRate := func(d time.Duration) {
		if d == tickDur {
			return
		}
		if ticker != nil {
			ticker.Stop()
			ticker = nil
			tickCh = nil
		}
		tickDur = d
		if d > 0 {
			ticker = time.NewTicker(d)
			tickCh = ticker.C
		}
	}
	defer setTickRate(0)

	resetEngine := func(clearStore bool) {
		if eng != nil {
			eng.Close()
			eng = nil
		}
		gdiCap.Close()
		activeHWND = 0
		activeSessID = ""
		gdiLoggedHWND = 0
		if clearStore {
			c.store.Clear()
			if c.onFrame != nil {
				c.onFrame()
			}
		}
	}

	step := func() {
		target := liveMirrorTarget{}
		if c.resolveFn != nil {
			target = c.resolveFn()
		}
		if !target.Enabled {
			setTickRate(0) // Zero wakeups while disabled
			if eng != nil || activeHWND != 0 || lastErrText != "" || gdiCap.memDC != 0 {
				resetEngine(true)
				lastErrText = ""
			}
			c.setRuntimeState(liveMirrorRuntimeState{})
			return
		}

		if !modeInitialized || target.Mode > activeMode {
			if modeInitialized && target.Mode != activeMode {
				resetEngine(false)
			}
			activeMode = target.Mode
			modeInitialized = true
			consecutiveWGCStarts = 0
			consecutiveWGCPolls = 0
		}

		// Target window is temporarily unavailable (e.g. launching, switching, or minimized).
		if target.HWND == 0 || !isHWNDUsableForWGC(target.HWND) {
			setTickRate(250 * time.Millisecond)
			if eng != nil && activeHWND != 0 {
				eng.StopTarget()
				activeHWND = 0
			}
			gdiLoggedHWND = 0
			if target.SessionID == "" {
				if activeSessID != "" {
					activeSessID = ""
					c.store.Clear()
					if c.onFrame != nil {
						c.onFrame()
					}
				}
			}
			c.setRuntimeState(liveMirrorRuntimeState{
				Running:         false,
				Borderless:      activeMode == liveCaptureModeGDI || (eng != nil && eng.borderless),
				TargetSessionID: target.SessionID,
				TargetLabel:     target.Label,
				LastError:       lastErrText,
			})
			return
		}

		// Tier 2: Pure GDI PrintWindow(PW_RENDERFULLCONTENT) / BitBlt capture (zero D3D11/WinRT).
		if activeMode == liveCaptureModeGDI {
			if eng != nil {
				eng.Close()
				eng = nil
			}
			if target.HighRate {
				setTickRate(wgcCapturePollInterval)
			} else {
				setTickRate(wgcCapturePollInterval)
			}
			diaglog.SetBreadcrumb("gdi:capture")
			got, err := gdiCap.Capture(target.HWND, c.store, target.SessionID)
			if err != nil {
				lastErrText = err.Error()
				c.setRuntimeState(liveMirrorRuntimeState{
					Running:         false,
					Borderless:      true,
					Backend:         liveCaptureBackendGDI,
					TargetSessionID: target.SessionID,
					TargetLabel:     target.Label,
					LastError:       lastErrText,
				})
				return
			}
			if gdiLoggedHWND != target.HWND {
				gdiLoggedHWND = target.HWND
				log.Printf("[live-capture] GDI PrintWindow started hwnd=0x%X sess=%s", target.HWND, target.SessionID)
			}
			activeHWND = target.HWND
			activeSessID = target.SessionID
			lastErrText = ""
			c.setRuntimeState(liveMirrorRuntimeState{
				Running:         true,
				Borderless:      true,
				Backend:         liveCaptureBackendGDI,
				TargetSessionID: target.SessionID,
				TargetLabel:     target.Label,
			})
			if got && c.onFrame != nil {
				c.onFrame()
			}
			return
		}

		// Tier 0 / Tier 1: WGC Hardware or WARP capture.
		if eng == nil || activeHWND != target.HWND {
			setTickRate(250 * time.Millisecond)
			if time.Now().Before(retryAfter) && activeHWND == 0 {
				return
			}
			if eng == nil {
				preferWarp := activeMode == liveCaptureModeWGCWARP
				var err error
				eng, err = newWGCEngineOnMTAWithDriver(preferWarp)
				if err != nil {
					lastErrText = err.Error()
					log.Printf("[live-capture] WGC init failed (mode=%s): %v", liveCaptureModeName(activeMode), err)
					if nextMode, ok := nextFallbackCaptureMode(activeMode); ok {
						log.Printf("[live-capture] auto-downgrading capture mode %s -> %s", liveCaptureModeName(activeMode), liveCaptureModeName(nextMode))
						activeMode = nextMode
						consecutiveWGCStarts = 0
						retryAfter = time.Time{}
						c.Nudge()
						return
					}
					retryAfter = time.Now().Add(2 * time.Second)
					c.setRuntimeState(liveMirrorRuntimeState{
						Running:         false,
						TargetSessionID: target.SessionID,
						TargetLabel:     target.Label,
						LastError:       lastErrText,
					})
					return
				}
			}
			if err := eng.StartTarget(target.HWND, target.WantCursor); err != nil {
				lastErrText = err.Error()
				consecutiveWGCStarts++
				log.Printf("[live-capture] WGC StartTarget(0x%X, mode=%s, attempt=%d) failed: %v", target.HWND, liveCaptureModeName(activeMode), consecutiveWGCStarts, err)
				if consecutiveWGCStarts >= wgcMaxConsecutiveFailures {
					log.Printf("[live-capture] WGC StartTarget failed %d times, switching to GDI PrintWindow fallback", consecutiveWGCStarts)
					resetEngine(false)
					activeMode = liveCaptureModeGDI
					consecutiveWGCStarts = 0
					retryAfter = time.Time{}
					c.Nudge()
					return
				}
				retryAfter = time.Now().Add(wgcTargetRetryInterval)
				c.setRuntimeState(liveMirrorRuntimeState{
					Running:         false,
					Borderless:      eng.borderless,
					TargetSessionID: target.SessionID,
					TargetLabel:     target.Label,
					LastError:       lastErrText,
				})
				return
			}
			consecutiveWGCStarts = 0
			activeHWND = target.HWND
			activeSessID = target.SessionID
			lastErrText = ""
			backend := liveCaptureBackendWGCHW
			if eng.usedWarp {
				backend = liveCaptureBackendWGCWARP
			}
			log.Printf("[live-capture] WGC started backend=%s hwnd=0x%X sess=%s borderless=%v cursor=%v",
				liveCaptureBackendName(backend), activeHWND, activeSessID, eng.borderless, eng.cursorEnabled)
			c.setRuntimeState(liveMirrorRuntimeState{
				Running:         true,
				Borderless:      eng.borderless,
				CursorActive:    eng.cursorEnabled,
				Backend:         backend,
				TargetSessionID: target.SessionID,
				TargetLabel:     target.Label,
			})
		} else {
			prevCursor := eng.cursorEnabled
			eng.SetCursorEnabled(target.WantCursor)
			backend := liveCaptureBackendWGCHW
			if eng.usedWarp {
				backend = liveCaptureBackendWGCWARP
			}
			if activeSessID != target.SessionID || prevCursor != eng.cursorEnabled {
				activeSessID = target.SessionID
				c.setRuntimeState(liveMirrorRuntimeState{
					Running:         true,
					Borderless:      eng.borderless,
					CursorActive:    eng.cursorEnabled,
					Backend:         backend,
					TargetSessionID: target.SessionID,
					TargetLabel:     target.Label,
				})
			}
		}

		if target.HighRate {
			setTickRate(wgcCapturePollHighInterval)
		} else {
			setTickRate(wgcCapturePollInterval)
		}
		diaglog.SetBreadcrumb("wgc:poll")
		got, err := eng.PollLatest(c.store, target.SessionID)
		if err != nil {
			consecutiveWGCPolls++
			log.Printf("[live-capture] WGC poll error (mode=%s, attempt=%d, rebuilding): %v", liveCaptureModeName(activeMode), consecutiveWGCPolls, err)
			lastErrText = err.Error()
			resetEngine(false)
			if consecutiveWGCPolls >= wgcMaxConsecutiveFailures {
				if nextMode, ok := nextFallbackCaptureMode(activeMode); ok {
					log.Printf("[live-capture] WGC poll failed %d times in %s mode, auto-downgrading to %s",
						consecutiveWGCPolls, liveCaptureModeName(activeMode), liveCaptureModeName(nextMode))
					activeMode = nextMode
					consecutiveWGCStarts = 0
					consecutiveWGCPolls = 0
					retryAfter = time.Time{}
					c.Nudge()
					return
				}
			}
			setTickRate(250 * time.Millisecond)
			retryAfter = time.Now().Add(wgcTargetRetryInterval)
			c.setRuntimeState(liveMirrorRuntimeState{
				Running:         false,
				TargetSessionID: target.SessionID,
				TargetLabel:     target.Label,
				LastError:       lastErrText,
			})
			return
		}
		if got {
			consecutiveWGCPolls = 0
			if c.onFrame != nil {
				c.onFrame()
			}
		}
	}

	// Run initial check so persisted live_capture_enabled=true activates promptly on startup.
	step()

	for {
		select {
		case <-c.stopCh:
			resetEngine(true)
			c.setRuntimeState(liveMirrorRuntimeState{})
			return
		case <-c.nudgeCh:
			step()
		case <-tickCh:
			step()
		}
	}
}
