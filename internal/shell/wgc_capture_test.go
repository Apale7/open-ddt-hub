//go:build windows

package shell

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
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

func TestLiveCanvasCloseDuringPolling(t *testing.T) {
	m := newBaselineManager(t)
	h := m.liveCanvas
	stats := liveCanvasPerfStats{PresentCount: 17, WGCFrameCount: 20, PresentFPS: 25}
	// Exercise host startup, a Manager writer and performance polling together.
	// The test executable uses a real mapping but does not launch a GPU process.
	var wg sync.WaitGroup
	stop := make(chan struct{})
	defer wg.Wait()
	defer close(stop)
	for _, poll := range []func(){
		func() { m.PerfSnapshot() },
		func() { m.SetReportURL("") },
		func() { h.Info() },
	} {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					poll()
					runtime.Gosched()
				}
			}
		})
	}
	for range 32 {
		if err := h.EnsureRunning("canvas.test.exe", nil, m.applyLiveCanvasStateToChannel); err != nil {
			t.Fatal(err)
		}
		ch := h.Channel()
		ch.WritePerfStats(stats)
		if got := ch.ReadPerfStats(); got != stats {
			t.Fatalf("live stats = %+v", got)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			ch.WakeCanvas()
			ch.CompatCapture()
			ch.WritePerfStats(stats)
			ch.IsShutdownRequested()
			ch.ReadPerfStats()
		}()
		h.Stop()
		<-done
		ch.RequestShutdown()
		ch.WritePerfStats(stats)
		if !ch.IsShutdownRequested() || ch.IsCanvasReady() || ch.CompatCapture() || ch.ReadPerfStats() != (liveCanvasPerfStats{}) {
			t.Fatal("closed canvas still exposes mapped state")
		}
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

func TestShouldPreStripWGCWindowStyles(t *testing.T) {
	for _, tc := range []struct {
		build uint32
		want  bool
	}{
		{0, true},
		{18362, true}, // Win10 1903
		{19041, true}, // Win10 2004
		{19043, true}, // Win10 21H1
		{19045, true}, // Win10 22H2
		{22000, false}, // Win11 21H2
		{26100, false}, // Win11 24H2
	} {
		if got := shouldPreStripWGCWindowStyles(tc.build); got != tc.want {
			t.Fatalf("shouldPreStripWGCWindowStyles(%d) = %v, want %v", tc.build, got, tc.want)
		}
	}
}

func TestWGCGuardLayoutAndUncaughtCXXRecovery(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("amd64-specific VCH guard test")
	}
	// Verify Go struct offsets match wgc_guard_windows_amd64.s hard-coded displacements.
	var s wgcGuardState
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"savedCtx", unsafe.Offsetof(s.savedCtx), 0},
		{"activeTID", unsafe.Offsetof(s.activeTID), 1232},
		{"rtlCaptureCtx", unsafe.Offsetof(s.rtlCaptureCtx), 1240},
		{"rtlRestoreCtx", unsafe.Offsetof(s.rtlRestoreCtx), 1248},
		{"caughtCode", unsafe.Offsetof(s.caughtCode), 1256},
		{"caughtParam0", unsafe.Offsetof(s.caughtParam0), 1264},
		{"caughtParam1", unsafe.Offsetof(s.caughtParam1), 1272},
		{"vchHits", unsafe.Offsetof(s.vchHits), 1280},
		{"callFn", unsafe.Offsetof(s.callFn), 1288},
		{"callArg0", unsafe.Offsetof(s.callArg0), 1296},
		{"callArg1", unsafe.Offsetof(s.callArg1), 1304},
		{"callArg2", unsafe.Offsetof(s.callArg2), 1312},
		{"callArg3", unsafe.Offsetof(s.callArg3), 1320},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Fatalf("wgcGuardState.%s offset = %d, want %d", c.name, c.got, c.want)
		}
	}

	procRaiseException := modKernel32.NewProc("RaiseException")
	if err := procRaiseException.Find(); err != nil {
		t.Fatalf("RaiseException unavailable: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		// 1. Repeated uncaught MSVC C++ exception (0xE06D7363, EXCEPTION_NONCONTINUABLE) must recover cleanly.
		hitsBefore := wgcGuardVCHHits()
		args := [4]uintptr{0x19930520, 0xCAFEBABE, 0x1234, 0x5678}
		const iters = 20
		for i := 0; i < iters; i++ {
			hr, caught, p0, p1 := wgcGuardedCall4Raw(
				procRaiseException.Addr(),
				wgcMSVCExceptionCode,
				1, // EXCEPTION_NONCONTINUABLE
				4,
				uintptr(unsafe.Pointer(&args[0])),
			)
			if !caught || uint32(hr) != eInvalidArgHR || p0 != 0x19930520 || p1 != 0xCAFEBABE {
				done <- fmt.Errorf("iter %d: hr=0x%08X caught=%v p0=0x%X p1=0x%X", i, uint32(hr), caught, p0, p1)
				return
			}
		}
		if delta := wgcGuardVCHHits() - hitsBefore; delta != iters {
			done <- fmt.Errorf("expected vchHits delta=%d, got %d", iters, delta)
			return
		}

		// 2. Caught C++ exception inside GraphicsCapture.dll (CreateForWindow(0)) must NOT trigger VCH.
		if ProbeWGCCapabilities().Supported {
			eng, err := newWGCEngineOnMTA()
			if err != nil {
				done <- fmt.Errorf("newWGCEngineOnMTA: %w", err)
				return
			}
			defer eng.Close()
			beforeCaught := wgcGuardVCHHits()
			var item uintptr
			hr, caught, _, _ := wgcComCallGuarded4(
				eng.itemInterop,
				3,
				0,
				uintptr(unsafe.Pointer(&iidIGraphicsCaptureItem)),
				uintptr(unsafe.Pointer(&item)),
			)
			if uint32(hr) != eInvalidArgHR || item != 0 {
				done <- fmt.Errorf("CreateForWindow(0): hr=0x%08X item=0x%X", uint32(hr), item)
				return
			}
			// On Windows 11 / patched Win10, GraphicsCapture.dll catches its own throw so VCH stays untouched.
			if getWindowsBuildNumber() >= 22000 && (caught || wgcGuardVCHHits() != beforeCaught) {
				done <- fmt.Errorf("VCH unexpectedly triggered on Win11 caught CreateForWindow(0): caught=%v delta=%d",
					caught, wgcGuardVCHHits()-beforeCaught)
				return
			}
		}

		// 3. Standard Go nil-pointer panic must continue to be handled by Go runtime & recover().
		var rec any
		func() {
			defer func() { rec = recover() }()
			var p *int
			*p = 1
		}()
		if rec == nil {
			done <- fmt.Errorf("expected Go nil-pointer panic to recover")
			return
		}
		done <- nil
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestIsHWNDUsableForWGCRejectsChildAndCloaked(t *testing.T) {
	topHW, cleanupTop := createSolidTestWindow(t, "UsableTop", wsPopupShell|wsVisible, wsExToolWindowShell|wsExNoActivateShell, 0, 120, 120, 200, 140, 0x00224466)
	defer cleanupTop()

	if !isHWNDUsableForWGC(topHW) {
		t.Fatalf("expected visible uncloaked top-level window 0x%X to be usable for WGC", topHW)
	}

	// Child window (WS_CHILD) must be rejected.
	clsStatic, _ := syscall.UTF16PtrFromString("STATIC")
	childHW, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(clsStatic)), 0, wsChildWGC|wsVisible, 10, 10, 100, 80, topHW, 0, 0, 0)
	if childHW == 0 {
		t.Fatalf("failed to create child test window")
	}
	defer procDestroyWindow.Call(childHW)
	if isHWNDUsableForWGC(childHW) {
		t.Fatalf("expected WS_CHILD window 0x%X to be rejected by isHWNDUsableForWGC", childHW)
	}

	// DWM-cloaked top-level window must be rejected until uncloaked.
	const dwmwaCloak = 13
	if procDwmSetWindowAttrib.Find() == nil && procDwmGetWindowAttributeWGC.Find() == nil {
		var cloakOn uint32 = 1
		hr, _, _ := procDwmSetWindowAttrib.Call(topHW, dwmwaCloak, uintptr(unsafe.Pointer(&cloakOn)), unsafe.Sizeof(cloakOn))
		if wgcHRSucceeded(hr) && isWindowCloakedForWGC(topHW) {
			if isHWNDUsableForWGC(topHW) {
				t.Fatalf("expected DWM-cloaked window 0x%X to be rejected by isHWNDUsableForWGC", topHW)
			}
			var cloakOff uint32
			procDwmSetWindowAttrib.Call(topHW, dwmwaCloak, uintptr(unsafe.Pointer(&cloakOff)), unsafe.Sizeof(cloakOff))
			if !isHWNDUsableForWGC(topHW) {
				t.Fatalf("expected uncloaked window 0x%X to become usable again", topHW)
			}
		}
	}
}

func TestCreateItemForWindowRestoresStylesAndOwner(t *testing.T) {
	if !ProbeWGCCapabilities().Supported {
		t.Skip("WGC not supported on this OS")
	}
	ownerHW, cleanupOwner := createSolidTestWindow(t, "RestoreOwner", wsOverlappedWindow|wsVisible, 0, 0, 80, 80, 240, 180, 0x00102030)
	defer cleanupOwner()

	targetEx := uintptr(wsExToolWindowShell | wsExNoActivateShell)
	targetHW, cleanupTarget := createSolidTestWindow(t, "RestoreTarget", wsPopupShell|wsVisible, targetEx, ownerHW, 100, 100, 200, 140, 0x00304050)
	defer cleanupTarget()

	origEx, _, _ := procGetWindowLongPtrShell.Call(targetHW, gwlExStyle)
	origOwner := getWindowOwnerForWGC(targetHW)
	if (origEx&wsExToolWindowShell) == 0 || (origEx&wsExNoActivateShell) == 0 || origOwner != ownerHW {
		t.Fatalf("unexpected initial target state: ex=0x%X owner=0x%X wantOwner=0x%X", origEx, origOwner, ownerHW)
	}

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

		// Exercise both Win10 2004 (Build 19041) pre-strip path and Win11 (Build 26100) direct path.
		for _, simBuild := range []uint32{19041, 26100} {
			item, hr := eng.createItemForWindowWithBuild(targetHW, simBuild)
			if item != 0 {
				wgcRelease(item)
			} else if isRunningOnInputDesktop() {
				done <- fmt.Errorf("createItemForWindowWithBuild(build=%d) failed: hr=0x%08X", simBuild, uint32(hr))
				return
			}
			afterEx, _, _ := procGetWindowLongPtrShell.Call(targetHW, gwlExStyle)
			afterOwner := getWindowOwnerForWGC(targetHW)
			if afterEx != origEx || afterOwner != origOwner {
				done <- fmt.Errorf("build=%d mutated styles/owner: got ex=0x%X owner=0x%X, want ex=0x%X owner=0x%X",
					simBuild, afterEx, afterOwner, origEx, origOwner)
				return
			}
		}
		done <- nil
	}()
	if err := <-done; err != nil {
		t.Fatalf("createItemForWindow test failed: %v", err)
	}

	afterEx, _, _ := procGetWindowLongPtrShell.Call(targetHW, gwlExStyle)
	afterOwner := getWindowOwnerForWGC(targetHW)
	if afterEx != origEx || afterOwner != origOwner {
		t.Fatalf("createItemForWindow mutated styles/owner: got ex=0x%X owner=0x%X, want ex=0x%X owner=0x%X",
			afterEx, afterOwner, origEx, origOwner)
	}
}

func TestLivePresentPacerCoalescingAndCompatCap(t *testing.T) {
	// Simulate 1 second of 50fps WGC frames + 60Hz cursor moves (110 raw triggers/sec).
	sim := func(compat bool) (presents, coalesced int) {
		var p livePresentPacer
		t0 := time.Unix(1700000000, 0)
		// Generate raw event timestamps across 1000ms at 1ms granularity.
		for ms := 0; ms < 1000; ms++ {
			now := t0.Add(time.Duration(ms) * time.Millisecond)
			if ms%20 == 0 { // 50 Hz game frames
				p.RecordWGCFrame()
				if ready, _ := p.ShouldPresentNow(now, compat); ready {
					p.RecordPresent(now, 200*time.Microsecond)
					presents++
				} else {
					p.RecordCoalesced()
					coalesced++
				}
			}
			if ms%16 == 0 { // 62.5 Hz cursor ticks
				if ready, _ := p.ShouldPresentNow(now, compat); ready {
					p.RecordPresent(now, 200*time.Microsecond)
					presents++
				} else {
					p.RecordCoalesced()
					coalesced++
				}
			}
		}
		return presents, coalesced
	}

	flipPresents, flipCoalesced := sim(false)
	compatPresents, compatCoalesced := sim(true)
	t.Logf("1s burst (50Hz game + 62.5Hz cursor = 113 raw events): flip=%d presents (%d coalesced), compat=%d presents (%d coalesced)",
		flipPresents, flipCoalesced, compatPresents, compatCoalesced)

	if flipPresents > 63 || flipPresents < 50 {
		t.Fatalf("expected flip paced presents in [50..63] (~60Hz), got %d", flipPresents)
	}
	if flipCoalesced < 45 {
		t.Fatalf("expected flip pacer to coalesce >=45 redundant events, got %d", flipCoalesced)
	}
	if compatPresents > 31 || compatPresents < 25 {
		t.Fatalf("expected compat paced presents in [25..31] (~30Hz), got %d", compatPresents)
	}
	if compatCoalesced < 75 {
		t.Fatalf("expected compat pacer to coalesce >=75 redundant events, got %d", compatCoalesced)
	}
}

func TestLiveTargetSwitchDebouncer(t *testing.T) {
	const (
		hwndA uintptr = 0x1001
		hwndB uintptr = 0x1002
		hwndC uintptr = 0x1003
		hwndD uintptr = 0x1004
	)
	d := newLiveTargetSwitchDebouncer(160 * time.Millisecond)
	t0 := time.Unix(1700000000, 0)

	// 1. Initial capture startup must proceed immediately (0ms debounce).
	if allow, wait := d.Evaluate(t0, 0, hwndA); !allow || wait != 0 {
		t.Fatalf("initial startup should allow immediately, got allow=%v wait=%v", allow, wait)
	}
	d.MarkCommitted(hwndA)

	// 2. Rapid pass-through cycle A -> B -> C -> D within <160ms must skip B and C completely.
	t1 := t0.Add(1 * time.Second)
	if allow, wait := d.Evaluate(t1, hwndA, hwndB); allow || wait != 160*time.Millisecond {
		t.Fatalf("switch A->B should debounce 160ms, got allow=%v wait=%v", allow, wait)
	}
	// Still waiting on B after 60ms -> remaining 100ms (does not reset readyAt).
	if allow, wait := d.Evaluate(t1.Add(60*time.Millisecond), hwndA, hwndB); allow || wait != 100*time.Millisecond {
		t.Fatalf("switch A->B @ +60ms should wait 100ms, got allow=%v wait=%v", allow, wait)
	}
	// User quickly cycles to C at +80ms -> resets debounce window to full 160ms for C.
	if allow, wait := d.Evaluate(t1.Add(80*time.Millisecond), 0, hwndC); allow || wait != 160*time.Millisecond {
		t.Fatalf("switch B->C should reset debounce to 160ms, got allow=%v wait=%v", allow, wait)
	}
	// User cycles to D at +140ms while D is still becoming visible -> NoteCandidate starts timer for D.
	d.NoteCandidate(t1.Add(140*time.Millisecond), hwndD)
	// D becomes visible 40ms later (+180ms): only 120ms remain instead of restarting a full 160ms.
	if allow, wait := d.Evaluate(t1.Add(180*time.Millisecond), 0, hwndD); allow || wait != 120*time.Millisecond {
		t.Fatalf("switch ->D after NoteCandidate(40ms ago) should wait 120ms, got allow=%v wait=%v", allow, wait)
	}
	// Settled on D at +300ms (160ms after NoteCandidate) -> allowed!
	if allow, wait := d.Evaluate(t1.Add(300*time.Millisecond), 0, hwndD); !allow || wait != 0 {
		t.Fatalf("settled target D should allow, got allow=%v wait=%v", allow, wait)
	}
	d.MarkCommitted(hwndD)

	// 3. Same-target retry / recovery after temporary hide must proceed immediately (0ms).
	if allow, wait := d.Evaluate(t1.Add(400*time.Millisecond), 0, hwndD); !allow || wait != 0 {
		t.Fatalf("same-target retry on D should allow immediately, got allow=%v wait=%v", allow, wait)
	}

	// 4. Switching away to B and jumping back to D within <160ms cancels debounce with 0ms rebuild.
	if allow, _ := d.Evaluate(t1.Add(500*time.Millisecond), hwndD, hwndB); allow {
		t.Fatalf("switch D->B should debounce")
	}
	if allow, wait := d.Evaluate(t1.Add(550*time.Millisecond), hwndD, hwndD); !allow || wait != 0 {
		t.Fatalf("returning to active target D should allow immediately, got allow=%v wait=%v", allow, wait)
	}

	// 5. Reset (all sessions closed / live capture toggled off) restores 0ms first-capture startup.
	d.Reset()
	if allow, wait := d.Evaluate(t1.Add(600*time.Millisecond), 0, hwndB); !allow || wait != 0 {
		t.Fatalf("first capture after Reset should allow immediately, got allow=%v wait=%v", allow, wait)
	}
}

func TestLiveCanvasTargetParksOffscreenWhenMainWindowCannotCover(t *testing.T) {
	const (
		outerW = 1006
		outerH = 635
		virtX  = int32(-1920)
		virtY  = int32(0)
	)
	wantOffX := int32(int(virtX) - outerW - 240)
	wantOffY := int32(int(virtY) - outerH - 240)

	// 1. Main visible bounds completely cover live canvas -> tuck centered behind main.
	bigMain := rect{Left: 100, Top: 50, Right: 100 + 1499, Bottom: 50 + 776}
	x, y, tucked := computeLiveCanvasTarget(true, bigMain, outerW, outerH, virtX, virtY)
	if !tucked {
		t.Fatalf("expected canvas to tuck behind larger main window")
	}
	if x < bigMain.Left || x+int32(outerW) > bigMain.Right || y < bigMain.Top || y+int32(outerH) > bigMain.Bottom {
		t.Fatalf("tucked canvas (%d,%d %dx%d) peeked outside mainVisible %+v", x, y, outerW, outerH, bigMain)
	}

	// 2. Exact boundary fit -> still tucks cleanly with zero overhang.
	exactMain := rect{Left: 200, Top: 120, Right: 200 + outerW, Bottom: 120 + outerH}
	ex, ey, exactTucked := computeLiveCanvasTarget(true, exactMain, outerW, outerH, virtX, virtY)
	if !exactTucked || ex != exactMain.Left || ey != exactMain.Top {
		t.Fatalf("exact fit got (%d,%d,tucked=%v), want (%d,%d,true)", ex, ey, exactTucked, exactMain.Left, exactMain.Top)
	}

	// 3. Any shrunk width or height (compact window, compact launchpad, or high-res canvas behind smaller main)
	//    must fall back to offscreen parking rather than peeking out around main.
	uncoveredCases := []struct {
		name string
		main rect
	}{
		{"compact_collapsed_list", rect{Left: 100, Top: 100, Right: 100 + 379, Bottom: 100 + 218}},
		{"compact_launchpad", rect{Left: 100, Top: 100, Right: 100 + 360, Bottom: 100 + 346}},
		{"narrower_by_1px", rect{Left: 100, Top: 100, Right: 100 + outerW - 1, Bottom: 100 + outerH + 80}},
		{"shorter_by_1px", rect{Left: 100, Top: 100, Right: 100 + outerW + 80, Bottom: 100 + outerH - 1}},
	}
	for _, tc := range uncoveredCases {
		ox, oy, isTucked := computeLiveCanvasTarget(true, tc.main, outerW, outerH, virtX, virtY)
		if isTucked || ox != wantOffX || oy != wantOffY {
			t.Fatalf("%s: got (%d,%d,tucked=%v), want offscreen (%d,%d,false)", tc.name, ox, oy, isTucked, wantOffX, wantOffY)
		}
	}

	// 4. Hidden/minimized main window -> parks offscreen even if cached rect is large.
	hx, hy, hiddenTucked := computeLiveCanvasTarget(false, bigMain, outerW, outerH, virtX, virtY)
	if hiddenTucked || hx != wantOffX || hy != wantOffY {
		t.Fatalf("hidden main got (%d,%d,tucked=%v), want offscreen (%d,%d,false)", hx, hy, hiddenTucked, wantOffX, wantOffY)
	}

	// 5. Real windowed HWND trims invisible DWM left/right/bottom resize borders.
	mainHW, cleanup := createSolidTestWindow(t, "LiveCanvasCoverProbe", wsOverlappedWindow, 0, 0, -20000, -20000, 1020, 640, 0x00101010)
	defer cleanup()
	raw := rect{Left: 100, Top: 80, Right: 1120, Bottom: 720}
	vis := liveCanvasMainVisibleRect(mainHW, raw)
	if vis.Left <= raw.Left || vis.Right >= raw.Right || vis.Bottom >= raw.Bottom || vis.Top != raw.Top {
		t.Fatalf("expected windowed mainVisible to trim left/right/bottom resize borders only: raw=%+v vis=%+v", raw, vis)
	}
}
