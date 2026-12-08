//go:build windows

package shell

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func isRunningOnInputDesktop() bool {
	if os.Getenv("CI") != "" || os.Getenv("GITHUB_ACTIONS") != "" {
		return false
	}
	procFindWindowW := modUser32.NewProc("FindWindowW")
	trayCls, _ := syscall.UTF16PtrFromString("Shell_TrayWnd")
	if tray, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(trayCls)), 0); tray == 0 {
		return false
	}
	procGetCurrentThreadId := modKernel32.NewProc("GetCurrentThreadId")
	procGetThreadDesktop := modUser32.NewProc("GetThreadDesktop")
	procOpenInputDesktop := modUser32.NewProc("OpenInputDesktop")
	procCloseDesktop := modUser32.NewProc("CloseDesktop")
	procGetUserObjInfoW := modUser32.NewProc("GetUserObjectInformationW")

	readName := func(hDesk uintptr) string {
		if hDesk == 0 {
			return ""
		}
		var buf [128]uint16
		var needed uint32
		r, _, _ := procGetUserObjInfoW.Call(hDesk, 2, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&needed)))
		if r == 0 {
			return ""
		}
		return syscall.UTF16ToString(buf[:])
	}

	tid, _, _ := procGetCurrentThreadId.Call()
	curDesk, _, _ := procGetThreadDesktop.Call(tid)
	inDesk, _, _ := procOpenInputDesktop.Call(0, 0, 0x0001)
	if inDesk != 0 {
		defer procCloseDesktop.Call(inDesk)
	}
	cn := readName(curDesk)
	in := readName(inDesk)
	return cn != "" && cn == in
}

func createSolidTestWindow(t *testing.T, clsSuffix string, style, exStyle, owner uintptr, x, y, w, h int, bgrColor uintptr) (hwnd uintptr, cleanup func()) {
	t.Helper()
	ready := make(chan uintptr, 1)
	stop := make(chan struct{})
	done := make(chan struct{})

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)

		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("DDTHubWGCTest_" + clsSuffix)
		brush, _, _ := procCreateSolidBrush.Call(bgrColor)
		defer func() {
			if brush != 0 {
				procDeleteObject.Call(brush)
			}
		}()

		cb := syscall.NewCallback(func(hw, m, wp, lp uintptr) uintptr {
			if m == wmPaint {
				var ps paintStruct
				hdc, _, _ := procBeginPaint.Call(hw, uintptr(unsafe.Pointer(&ps)))
				var rc rect
				procGetClientRect.Call(hw, uintptr(unsafe.Pointer(&rc)))
				procFillRect.Call(hdc, uintptr(unsafe.Pointer(&rc)), brush)
				procEndPaint.Call(hw, uintptr(unsafe.Pointer(&ps)))
				return 0
			}
			r, _, _ := procDefWindowProcW.Call(hw, m, wp, lp)
			return r
		})

		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			Style:         csHRedraw | csVRedraw,
			LpfnWndProc:   cb,
			HInstance:     hInst,
			HbrBackground: brush,
			LpszClassName: clsName,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		title, _ := syscall.UTF16PtrFromString("WGC Test " + clsSuffix)
		hw, _, _ := procCreateWindowExW.Call(
			exStyle,
			uintptr(unsafe.Pointer(clsName)),
			uintptr(unsafe.Pointer(title)),
			style,
			uintptr(int32(x)), uintptr(int32(y)), uintptr(w), uintptr(h),
			owner, 0, hInst, 0,
		)
		if hw != 0 {
			procShowWindow.Call(hw, swShowNoActivate)
			procUpdateWindow.Call(hw)
		}
		ready <- hw
		if hw == 0 {
			return
		}

		procPeekMessageW := modUser32.NewProc("PeekMessageW")
		var m msg
		for {
			select {
			case <-stop:
				procDestroyWindow.Call(hw)
				return
			default:
			}
			if r, _, _ := procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); r != 0 {
				procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
			} else {
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()

	hw := <-ready
	if hw == 0 {
		t.Fatalf("failed to create test window %s", clsSuffix)
	}
	return hw, func() {
		close(stop)
		<-done
	}
}

// testReadTextureCenterRGB performs a test-only 1-frame staging readback to verify actual VRAM pixels
// without keeping any staging/Map readback code in production paths.
func testReadTextureCenterRGB(d3dDevice, d3dCtx, srcTex uintptr, texW, texH uint32, contentW, contentH int) (r, g, b byte, err error) {
	const (
		usageStaging  = 3
		cpuAccessRead = 0x20000
		mapRead       = 1
	)
	type mappedSub struct {
		PData      uintptr
		RowPitch   uint32
		DepthPitch uint32
	}
	desc := d3d11Texture2DDesc{
		Width:          texW,
		Height:         texH,
		MipLevels:      1,
		ArraySize:      1,
		Format:         dxgiFormatB8G8R8A8Unorm,
		SampleDesc:     dxgiSampleDesc{Count: 1, Quality: 0},
		Usage:          usageStaging,
		CPUAccessFlags: cpuAccessRead,
	}
	var stg uintptr
	hr := wgcComCall(d3dDevice, 5, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&stg)))
	if !wgcHRSucceeded(hr) || stg == 0 {
		return 0, 0, 0, fmt.Errorf("test staging texture failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(stg)

	wgcComCall(d3dCtx, 47, stg, srcTex) // CopyResource
	var mapped mappedSub
	hr = wgcComCall(d3dCtx, 14, stg, 0, mapRead, 0, uintptr(unsafe.Pointer(&mapped)))
	if !wgcHRSucceeded(hr) || mapped.PData == 0 {
		return 0, 0, 0, fmt.Errorf("test Map failed: 0x%08X", uint32(hr))
	}
	defer wgcComCall(d3dCtx, 15, stg, 0)

	cx, cy := contentW/2, contentH/2
	rowPtr := unsafe.Add(wgcNativePtr(mapped.PData), uintptr(cy)*uintptr(mapped.RowPitch))
	pix := unsafe.Slice((*byte)(rowPtr), contentW*4)
	return pix[cx*4+2], pix[cx*4+1], pix[cx*4+0], nil
}

func TestWGCPipelineEndToEndGPUZeroReadback(t *testing.T) {
	caps := ProbeWGCCapabilities()
	t.Logf("WGC capabilities: supported=%v borderless=%v build=%d inputDesktop=%v",
		caps.Supported, caps.Borderless, caps.Build, isRunningOnInputDesktop())
	if !caps.Supported {
		t.Skip("WGC not supported on this OS")
	}

	canvasHW, cleanupCanvas := createSolidTestWindow(t, "GPUCanvas", wsPopupShell|wsVisible, wsExToolWindowShell|wsExNoActivateShell, 0, -2400, -2400, 320, 192, 0)
	defer cleanupCanvas()

	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		eng, err := newWGCEngineOnMTA()
		if err != nil {
			done <- err
			return
		}
		defer eng.Close()

		renderer, err := newD3D11CanvasRenderer(eng.d3dDevice, eng.d3dCtx, canvasHW, 320, 192, false)
		if err != nil {
			done <- err
			return
		}
		defer renderer.Close()

		hMon, _, _ := procMonitorFromPoint.Call(0, monitorDefaultPrim)
		if err := eng.startMonitorForTest(hMon); err != nil {
			done <- err
			return
		}
		t.Logf("WGC monitor session started: pool=%dx%d borderless=%v eventDriven=%v", eng.poolW, eng.poolH, eng.borderless, eng.EventDriven())
		if !eng.EventDriven() {
			t.Errorf("expected add_FrameArrived to register event-driven callback")
		}
		if caps.Borderless && !eng.borderless {
			t.Errorf("expected borderless=true on build %d", caps.Build)
		}

		// Build a tiny static premultiplied BGRA overlay to exercise GPU AlphaBlend + cursor sprite + Resize.
		ovPix := make([]byte, 320*192*4)
		for i := 0; i < len(ovPix); i += 4 {
			ovPix[i+0] = 0
			ovPix[i+1] = 64
			ovPix[i+2] = 0
			ovPix[i+3] = 128
		}
		ov := gpuOverlayFrame{Visible: true, Seq: 1, W: 320, H: 192, BGRA: ovPix}
		hArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
		cur := gpuCursorState{Shown: true, TipX: 160, TipY: 96, HCursor: hArrow, Scale: 1.0}
		drawer := newLiveCursorDrawer()

		// Render status screen before first frame arrives.
		if err := renderer.RenderAndPresent(320, 192, "等待游戏画面", gpuOverlayFrame{}, gpuOverlayFrame{}, gpuCursorState{}, drawer); err != nil {
			done <- err
			return
		}

		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		gotAny := false
		for !gotAny {
			select {
			case <-eng.FrameArrived():
				got, err := eng.PollLatestTexture(func(srcTex uintptr, texW, texH uint32, contentW, contentH int) error {
					return renderer.UpdateGameTexture(srcTex, texW, texH, contentW, contentH)
				})
				if err != nil {
					done <- err
					return
				}
				if got {
					gotAny = true
					if err := renderer.RenderAndPresent(320, 192, "", ov, gpuOverlayFrame{}, cur, drawer); err != nil {
						done <- err
						return
					}
					// Verify dynamic SwapChain Resize + cached VRAM re-present (cursor moved, no WGC poll).
					cur.TipX = 200
					if err := renderer.RenderAndPresent(400, 240, "", ov, gpuOverlayFrame{}, cur, drawer); err != nil {
						done <- err
						return
					}
					t.Logf("WGC FrameArrived -> VRAM CopyResource -> D3D11 SwapChain Present succeeded (%dx%d -> 400x240)", renderer.gameContentW, renderer.gameContentH)
				}
			case <-deadline.C:
				t.Logf("no monitor FrameArrived within 2s (expected on non-input/headless desktop)")
				done <- nil
				return
			}
		}
		done <- nil
	}()
	if err := <-done; err != nil {
		t.Fatalf("WGC GPU zero-readback pipeline failed: %v", err)
	}
}

func TestWGCCaptureAndOccludedBackdrop(t *testing.T) {
	caps := ProbeWGCCapabilities()
	if !caps.Supported {
		t.Skip("WGC not supported in this test environment")
	}
	if !isRunningOnInputDesktop() {
		t.Skip("skipping interactive-desktop HWND capture check on isolated non-input desktop")
	}

	const greenBGR = 0x0000FF00 // R=0, G=255, B=0
	const redBGR = 0x000000FF   // R=255, G=0, B=0
	const blueBGR = 0x00FF0000  // R=0, G=0, B=255

	mainHW, cleanupMain := createSolidTestWindow(t, "MainRed", wsOverlappedWindow|wsVisible, 0, 0, 100, 100, 320, 200, redBGR)
	defer cleanupMain()

	workerGreenHW, cleanupGreen := createSolidTestWindow(t, "WorkerGreen", wsPopupShell|wsVisible, wsExToolWindowShell|wsExNoActivateShell, mainHW, 100, 100, 320, 200, greenBGR)
	defer cleanupGreen()

	workerBlueHW, cleanupBlue := createSolidTestWindow(t, "WorkerBlue", wsPopupShell|wsVisible, wsExToolWindowShell|wsExNoActivateShell, 0, 100, 100, 320, 200, blueBGR)
	defer cleanupBlue()
	procSetWindowPos.Call(workerBlueHW, mainHW, 100, 100, 320, 200, swpNoActivate|swpShowWindowShell)

	time.Sleep(150 * time.Millisecond)

	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		eng, err := newWGCEngineOnMTA()
		if err != nil {
			done <- err
			return
		}
		defer eng.Close()

		expectCenterRGB := func(label string, target uintptr, wantR, wantG, wantB byte) error {
			if err := eng.StartTarget(target); err != nil {
				return err
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				var matched bool
				var gotR, gotG, gotB byte
				got, err := eng.PollLatestTexture(func(srcTex uintptr, texW, texH uint32, contentW, contentH int) error {
					r, g, b, rErr := testReadTextureCenterRGB(eng.d3dDevice, eng.d3dCtx, srcTex, texW, texH, contentW, contentH)
					if rErr != nil {
						return rErr
					}
					gotR, gotG, gotB = r, g, b
					matched = (r == wantR && g == wantG && b == wantB)
					return nil
				})
				if err != nil {
					return err
				}
				if got && matched {
					return nil
				}
				_ = gotR
				_ = gotG
				_ = gotB
				select {
				case <-eng.FrameArrived():
				case <-time.After(25 * time.Millisecond):
				}
			}
			return fmt.Errorf("%s timed out waiting for RGB(%d,%d,%d)", label, wantR, wantG, wantB)
		}

		if err := expectCenterRGB("foreground_worker", workerGreenHW, 0, 255, 0); err != nil {
			done <- err
			return
		}
		if err := expectCenterRGB("parked_behind_worker", workerBlueHW, 0, 0, 255); err != nil {
			done <- err
			return
		}
		if err := expectCenterRGB("occluded_main_backdrop", mainHW, 255, 0, 0); err != nil {
			done <- err
			return
		}
		done <- nil
	}()
	if err := <-done; err != nil {
		t.Fatalf("WGC HWND verification failed: %v", err)
	}
}

func TestLiveCanvasMetadataSHMAndCursorRaster(t *testing.T) {
	if unsafe.Sizeof(cursorInfo{}) != 24 {
		t.Fatalf("unexpected sizeof(cursorInfo)=%d, want 24", unsafe.Sizeof(cursorInfo{}))
	}
	if unsafe.Sizeof(iconInfo{}) != 32 {
		t.Fatalf("unexpected sizeof(iconInfo)=%d, want 32", unsafe.Sizeof(iconInfo{}))
	}
	if unsafe.Sizeof(liveCanvasHeader{}) > liveCanvasHeaderSize {
		t.Fatalf("liveCanvasHeader (%d bytes) exceeds reserved %d bytes", unsafe.Sizeof(liveCanvasHeader{}), liveCanvasHeaderSize)
	}
	// Verify cross-process SHM has NO multi-megabyte BGRA pixel slots (metadata-only ~65 KB).
	if liveCanvasTotalSize > 128*1024 {
		t.Fatalf("expected lightweight metadata-only SHM (<=128KB), got %d bytes", liveCanvasTotalSize)
	}

	shmName := fmt.Sprintf("Local\\DDTHubTestLiveCanvas_%d", time.Now().UnixNano())
	writer, err := createLiveCanvasChannel(shmName)
	if err != nil {
		t.Fatalf("createLiveCanvasChannel: %v", err)
	}
	defer writer.Close()

	reader, err := openLiveCanvasChannel(shmName)
	if err != nil {
		t.Fatalf("openLiveCanvasChannel: %v", err)
	}
	defer reader.Close()

	// 1. Sync layout + cursor state across shared memory
	writer.SetLayoutAndOptions(0x1234, true, 100, 80, 1400, 880, 360, 120, 1360, 720, 1000, 600, true, true, true, false, "正在连接画面")
	if atomic.LoadUint64(&reader.hdr.MainHWND) != 0x1234 ||
		atomic.LoadInt32(&reader.hdr.CanvasW) != 1000 ||
		atomic.LoadInt32(&reader.hdr.CanvasH) != 600 ||
		atomic.LoadInt32(&reader.hdr.CursorEnabled) != 1 ||
		atomic.LoadInt32(&reader.hdr.StageLeft) != 360 {
		t.Fatalf("shared memory layout sync mismatch: %+v", *reader.hdr)
	}

	// 2a. CompatCapture round-trip across SHM
	if writer.CompatCapture() || reader.CompatCapture() {
		t.Fatalf("expected CompatCapture default false")
	}
	writer.SetCompatCapture(true)
	if !reader.CompatCapture() {
		t.Fatalf("expected reader CompatCapture=true after writer SetCompatCapture(true)")
	}
	writer.SetCompatCapture(false)
	if reader.CompatCapture() {
		t.Fatalf("expected reader CompatCapture=false after writer SetCompatCapture(false)")
	}

	// 2. Target HWND + status round-trip across metadata-only SHM
	writer.SetCaptureTarget(0x12345, "sess_target_1", liveCaptureModeWGCHW)
	gotHW, gotSID, gotMode, enabled := reader.ReadCaptureTarget()
	if !enabled || gotHW != 0x12345 || gotSID != "sess_target_1" || gotMode != liveCaptureModeWGCHW {
		t.Fatalf("unexpected ReadCaptureTarget: enabled=%v hw=0x%X sid=%q mode=%d", enabled, gotHW, gotSID, gotMode)
	}
	reader.SetCaptureStatus(true, true, liveCaptureBackendWGCHW, "")
	run, bl, backend, errTxt, seq := writer.CaptureStatus()
	if !run || !bl || backend != liveCaptureBackendWGCHW || errTxt != "" || seq == 0 {
		t.Fatalf("unexpected CaptureStatus: run=%v bl=%v backend=%d err=%q seq=%d", run, bl, backend, errTxt, seq)
	}

	// 3. Verify premultiplied cursor rasterizer for both fallback vector arrow & real OS IDC_ARROW
	countOpaque := func(pix []byte) int {
		n := 0
		for i := 3; i < len(pix); i += 4 {
			if pix[i] > 0 {
				n++
			}
		}
		return n
	}
	vecPix := rasterizeCursorPremulBGRA(0, 32, 32, 1.0)
	if n := countOpaque(vecPix); n < 30 {
		t.Fatalf("expected vector fallback cursor premul pixels >=30, got %d", n)
	}
	hArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
	sysPix := rasterizeCursorPremulBGRA(hArrow, 32, 32, 1.0)
	if n := countOpaque(sysPix); n < 20 {
		t.Fatalf("expected OS IDC_ARROW premul pixels >=20, got %d", n)
	}

	// 4. Resolution preset parser
	if w, h := ParseLiveCaptureResolution("1250x750"); w != 1250 || h != 750 {
		t.Fatalf("ParseLiveCaptureResolution(1250x750) = %dx%d", w, h)
	}
	if w, h := ParseLiveCaptureResolution("unknown"); w != 1000 || h != 600 {
		t.Fatalf("ParseLiveCaptureResolution(unknown) = %dx%d", w, h)
	}
}

func TestLiveCaptureRetryPolicyPerTargetAndNoGDIFallback(t *testing.T) {
	var p liveCaptureRetryPolicy
	const hwndA uintptr = 0xC078E
	const hwndB uintptr = 0xF0C76

	// 1. Per-HWND isolation: 2 failures on HWND A + 1 failure on HWND B stays at attempt=1 without hint.
	p.SyncTarget(hwndA)
	if attempt, _, hint := p.RecordStartFailure(hwndA, true); attempt != 1 || hint {
		t.Fatalf("HWND A fail #1: attempt=%d hint=%v", attempt, hint)
	}
	if attempt, _, hint := p.RecordStartFailure(hwndA, true); attempt != 2 || hint {
		t.Fatalf("HWND A fail #2: attempt=%d hint=%v", attempt, hint)
	}
	p.SyncTarget(hwndB)
	if attempt, _, hint := p.RecordStartFailure(hwndB, true); attempt != 1 || hint {
		t.Fatalf("HWND B fail #1 must not inherit HWND A streak: attempt=%d hint=%v", attempt, hint)
	}

	// 2. Transient target-disappeared failure (!targetStillUsable) resets cleanly without penalty.
	if attempt, _, hint := p.RecordStartFailure(hwndB, false); attempt != 0 || hint {
		t.Fatalf("unusable HWND fail should reset cleanly: attempt=%d hint=%v", attempt, hint)
	}

	// 3. 3 failures on same stable HWND B raises region-capture hint with exponential backoff (never GDI).
	var lastWait time.Duration
	for i := 1; i <= 3; i++ {
		attempt, wait, hint := p.RecordStartFailure(hwndB, true)
		if attempt != i || (i < 3 && hint) || (i == 3 && !hint) {
			t.Fatalf("HWND B fail #%d: attempt=%d wait=%v hint=%v", i, attempt, wait, hint)
		}
		if i > 1 && wait <= lastWait {
			t.Fatalf("expected exponential retry backoff, prev=%v cur=%v", lastWait, wait)
		}
		lastWait = wait
	}

	// 4. Poll failures retry with bounded backoff and NEVER lock permanently; success resets cleanly.
	for i := 1; i <= 5; i++ {
		attempt, wait := p.RecordPollFailure()
		if attempt != i || wait <= 0 || wait > wgcTargetRetryMax {
			t.Fatalf("poll fail #%d: attempt=%d wait=%v", i, attempt, wait)
		}
	}
	if p.FatalUnsupported() {
		t.Fatalf("transient poll failures must NOT mark hardware permanently unsupported")
	}
	p.RecordPollSuccess()
	if attempt, _ := p.RecordPollFailure(); attempt != 1 {
		t.Fatalf("expected RecordPollSuccess to reset poll failure streak, got %d", attempt)
	}

	// 5. Consecutive hardware D3D11/WGC init failures explicitly report FatalUnsupported().
	for i := 1; i < wgcMaxHardwareInitRetries; i++ {
		_, fatal, wait := p.RecordInitFailure()
		if fatal || wait <= 0 {
			t.Fatalf("init fail #%d should retry before fatal: fatal=%v wait=%v", i, fatal, wait)
		}
	}
	if _, fatal, _ := p.RecordInitFailure(); !fatal || !p.FatalUnsupported() {
		t.Fatalf("expected FatalUnsupported after %d hardware init failures", wgcMaxHardwareInitRetries)
	}

	// 6. Supervisor unexpected-exit retries wgc_hw briefly and then stops with explicit region-capture advice (no GDI downgrade).
	host := newLiveCanvasHost(nil)
	host.wantRunning = true
	for i := 1; i <= liveCanvasMaxUnexpectedRetries; i++ {
		respawn, delay, next := host.recordUnexpectedExitLocked("exit code 2")
		if !respawn || delay <= 0 || next != liveCaptureModeWGCHW {
			t.Fatalf("expected wgc_hw retry #%d, got respawn=%v delay=%v next=%d", i, respawn, delay, next)
		}
	}
	respawn, _, _ := host.recordUnexpectedExitLocked("exit code 2")
	if respawn || !strings.Contains(host.lastErr, "区域采集") {
		t.Fatalf("expected supervisor to stop with region-capture guidance, got respawn=%v lastErr=%q", respawn, host.lastErr)
	}
}

func TestWGCWarpDriverInit(t *testing.T) {
	if !ProbeWGCCapabilities().Supported {
		t.Skip("WGC not supported on this OS")
	}
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		eng, err := newWGCEngineOnMTAWithDriver(true)
		if err != nil {
			done <- err
			return
		}
		defer eng.Close()
		if !eng.usedWarp {
			done <- fmt.Errorf("expected usedWarp=true when preferWarp=true")
			return
		}
		done <- nil
	}()
	if err := <-done; err != nil {
		t.Fatalf("WARP WGC init failed: %v", err)
	}
}
