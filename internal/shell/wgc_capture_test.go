//go:build windows

package shell

import (
	"fmt"
	"os"
	"runtime"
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

func TestWGCPipelineEndToEnd(t *testing.T) {
	caps := ProbeWGCCapabilities()
	t.Logf("WGC capabilities: supported=%v borderless=%v build=%d inputDesktop=%v",
		caps.Supported, caps.Borderless, caps.Build, isRunningOnInputDesktop())
	if !caps.Supported {
		t.Skip("WGC not supported on this OS")
	}

	// Verify full D3D11 + WinRT WGC pipeline (CreateFreeThreaded -> CreateCaptureSession ->
	// put_IsCursorCaptureEnabled(0) -> put_IsBorderRequired(0) -> StartCapture -> TryGetNextFrame ->
	// CopyResource -> Staging Map/Unmap -> liveFrameStore.Publish/ReadFrame -> Close).
	store := &liveFrameStore{}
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

		hMon, _, _ := procMonitorFromPoint.Call(0, monitorDefaultPrim)
		if err := eng.startMonitorForTest(hMon); err != nil {
			done <- err
			return
		}
		t.Logf("WGC monitor session started: pool=%dx%d borderless=%v", eng.poolW, eng.poolH, eng.borderless)
		if caps.Borderless && !eng.borderless {
			t.Errorf("expected borderless=true on build %d", caps.Build)
		}

		deadline := time.Now().Add(2 * time.Second)
		gotAny := false
		for time.Now().Before(deadline) {
			got, err := eng.PollLatest(store, "mon_test")
			if err != nil {
				done <- err
				return
			}
			if got {
				gotAny = true
				var fw, fh int
				var seq uint64
				var sid string
				ok := store.ReadFrame(func(pix []byte, w, h int, s uint64, target string) {
					fw, fh, seq, sid = w, h, s, target
				})
				if !ok || fw <= 0 || fh <= 0 || seq == 0 || sid != "mon_test" {
					t.Errorf("unexpected frame metadata: ok=%v %dx%d seq=%d sid=%q", ok, fw, fh, seq, sid)
				} else {
					t.Logf("WGC monitor frame captured successfully: %dx%d seq=%d", fw, fh, seq)
				}
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if !gotAny {
			t.Logf("no monitor frame delivered within 2s (expected if running on non-input/headless desktop)")
		}
		done <- nil
	}()
	if err := <-done; err != nil {
		t.Fatalf("WGC pipeline failed: %v", err)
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

	store := &liveFrameStore{}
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
			store.Clear()
			if err := eng.StartTarget(target, true); err != nil {
				return err
			}
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				got, err := eng.PollLatest(store, label)
				if err != nil {
					return err
				}
				if got {
					var gotR, gotG, gotB byte
					ok := store.ReadFrame(func(pix []byte, w, h int, _ uint64, _ string) {
						cx, cy := w/2, h/2
						off := (cy*w + cx) * 4
						gotB = pix[off+0]
						gotG = pix[off+1]
						gotR = pix[off+2]
					})
					if ok && gotR == wantR && gotG == wantG && gotB == wantB {
						return nil
					}
				}
				time.Sleep(25 * time.Millisecond)
			}
			return syscall.Errno(1460)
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

func TestLiveFrameStoreBufferSwap(t *testing.T) {
	store := &liveFrameStore{}
	if store.ReadFrame(func([]byte, int, int, uint64, string) {}) {
		t.Fatalf("expected empty store before Publish")
	}
	seq1 := store.Publish(4, 2, "sess_a", func(dst []byte) bool {
		for i := 0; i < len(dst); i += 4 {
			dst[i+0] = 0x10
			dst[i+1] = 0x20
			dst[i+2] = 0x30
			dst[i+3] = 0xFF
		}
		return true
	})
	if seq1 != 1 {
		t.Fatalf("expected seq=1, got %d", seq1)
	}
	var gotW, gotH int
	var gotSID string
	var gotR byte
	ok := store.ReadFrame(func(pix []byte, w, h int, seq uint64, sid string) {
		gotW, gotH, gotSID, gotR = w, h, sid, pix[2]
	})
	if !ok || gotW != 4 || gotH != 2 || gotSID != "sess_a" || gotR != 0x30 {
		t.Fatalf("unexpected ReadFrame result: ok=%v %dx%d sid=%q r=0x%X", ok, gotW, gotH, gotSID, gotR)
	}
	store.Clear()
	if store.ReadFrame(func([]byte, int, int, uint64, string) {}) {
		t.Fatalf("expected empty store after Clear")
	}
}

func TestLiveCanvasSharedMemoryAndCursorDraw(t *testing.T) {
	if unsafe.Sizeof(cursorInfo{}) != 24 {
		t.Fatalf("unexpected sizeof(cursorInfo)=%d, want 24", unsafe.Sizeof(cursorInfo{}))
	}
	if unsafe.Sizeof(iconInfo{}) != 32 {
		t.Fatalf("unexpected sizeof(iconInfo)=%d, want 32", unsafe.Sizeof(iconInfo{}))
	}
	if unsafe.Sizeof(liveCanvasHeader{}) > liveCanvasHeaderSize {
		t.Fatalf("liveCanvasHeader (%d bytes) exceeds reserved %d bytes", unsafe.Sizeof(liveCanvasHeader{}), liveCanvasHeaderSize)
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

	// 2. Publish 4x2 BGRA frame and verify reader sees exact pixels on ActiveSlot
	pix := make([]byte, 4*2*4)
	for i := 0; i < len(pix); i += 4 {
		pix[i+0] = 0x11
		pix[i+1] = 0x22
		pix[i+2] = 0x33
		pix[i+3] = 0xFF
	}
	writer.PublishBGRA(pix, 4, 2)
	slot := atomic.LoadUint32(&reader.hdr.ActiveSlot) & 1
	gotPix := reader.slotBytes(slot)
	if atomic.LoadInt32(&reader.hdr.FrameW) != 4 || atomic.LoadInt32(&reader.hdr.FrameH) != 2 ||
		gotPix[0] != 0x11 || gotPix[1] != 0x22 || gotPix[2] != 0x33 {
		t.Fatalf("unexpected frame in shared memory: %dx%d bgra=%02X%02X%02X",
			atomic.LoadInt32(&reader.hdr.FrameW), atomic.LoadInt32(&reader.hdr.FrameH),
			gotPix[0], gotPix[1], gotPix[2])
	}

	// 3. Oversized 4K frame (2000x1200) cleanly fits into 1500x900 keeping exact 5:3 ratio
	big := make([]byte, 2000*1200*4)
	big[0], big[1], big[2], big[3] = 0x44, 0x55, 0x66, 0xFF
	writer.PublishBGRA(big, 2000, 1200)
	if atomic.LoadInt32(&reader.hdr.FrameW) != 1500 || atomic.LoadInt32(&reader.hdr.FrameH) != 900 {
		t.Fatalf("expected 1500x900 capped frame, got %dx%d",
			atomic.LoadInt32(&reader.hdr.FrameW), atomic.LoadInt32(&reader.hdr.FrameH))
	}

	// 4. Verify liveCursorDrawer (both real IDC_ARROW via DrawIconEx and vector fallback) actually paints pixels onto a 32bpp DIB
	hdcScreen, _, _ := procGetDC.Call(0)
	defer procReleaseDC.Call(0, hdcScreen)
	memDC, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	if memDC == 0 {
		t.Fatalf("CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(memDC)

	const testW, testH = 64, 64
	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = testW
	bmi.BmiHeader.BiHeight = -testH
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB
	var bitsPtr uintptr
	dib, _, _ := procCreateDIBSection.Call(memDC, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&bitsPtr)), 0, 0)
	if dib == 0 || bitsPtr == 0 {
		t.Fatalf("CreateDIBSection failed")
	}
	defer procDeleteObject.Call(dib)
	oldBmp, _, _ := procSelectObject.Call(memDC, dib)
	defer procSelectObject.Call(memDC, oldBmp)

	buf := unsafe.Slice((*byte)(wgcNativePtr(bitsPtr)), testW*testH*4)
	countNonZero := func() int {
		n := 0
		for i := 0; i < len(buf); i += 4 {
			if buf[i] != 0 || buf[i+1] != 0 || buf[i+2] != 0 {
				n++
			}
		}
		return n
	}

	drawer := newLiveCursorDrawer()
	// 4a. Vector fallback (hCursor=0)
	clear(buf)
	drawer.Draw(memDC, 16, 16, 0, 1.0)
	if n := countNonZero(); n < 30 {
		t.Fatalf("expected vector fallback cursor to paint visible pixels, got %d pixels", n)
	}
	// 4b. Real system arrow cursor (IDC_ARROW)
	clear(buf)
	hArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
	drawer.Draw(memDC, 16, 16, hArrow, 1.0)
	if n := countNonZero(); n < 20 {
		t.Fatalf("expected DrawIconEx(IDC_ARROW) to paint visible pixels, got %d pixels", n)
	}

	// 5. Resolution preset parser
	if w, h := ParseLiveCaptureResolution("1250x750"); w != 1250 || h != 750 {
		t.Fatalf("ParseLiveCaptureResolution(1250x750) = %dx%d", w, h)
	}
	if w, h := ParseLiveCaptureResolution("unknown"); w != 1000 || h != 600 {
		t.Fatalf("ParseLiveCaptureResolution(unknown) = %dx%d", w, h)
	}
}

func TestGDIWindowCapturerFallback(t *testing.T) {
	const greenBGR = 0x0000FF00 // R=0, G=255, B=0
	hw, cleanup := createSolidTestWindow(t, "GDIFallback", wsPopupShell|wsVisible, wsExToolWindowShell|wsExNoActivateShell, 0, 80, 80, 240, 144, greenBGR)
	defer cleanup()
	time.Sleep(80 * time.Millisecond)

	var cap gdiWindowCapturer
	defer cap.Close()
	store := &liveFrameStore{}
	got, err := cap.Capture(hw, store, "sess_gdi")
	if err != nil || !got {
		t.Fatalf("gdiWindowCapturer.Capture failed: got=%v err=%v", got, err)
	}
	var fw, fh int
	var sid string
	var r, g, b byte
	ok := store.ReadFrame(func(pix []byte, w, h int, _ uint64, target string) {
		fw, fh, sid = w, h, target
		off := ((h/2)*w + (w / 2)) * 4
		b, g, r = pix[off+0], pix[off+1], pix[off+2]
	})
	if !ok || fw != 240 || fh != 144 || sid != "sess_gdi" || r != 0 || g != 255 || b != 0 {
		t.Fatalf("unexpected GDI captured frame: ok=%v %dx%d sid=%q rgb=(%d,%d,%d)", ok, fw, fh, sid, r, g, b)
	}
}

func TestLiveCanvasCaptureTargetStatusAndDowngradeLadder(t *testing.T) {
	shmName := fmt.Sprintf("Local\\DDTHubTestLiveCapIPC_%d", time.Now().UnixNano())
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

	// 1. Target HWND + mode + sessionID round-trip across SHM
	writer.SetCaptureTarget(0x12345, "sess_target_1", liveCaptureModeWGCWARP, true)
	gotHW, gotSID, gotMode, enabled := reader.ReadCaptureTarget()
	if !enabled || gotHW != 0x12345 || gotSID != "sess_target_1" || gotMode != liveCaptureModeWGCWARP {
		t.Fatalf("unexpected ReadCaptureTarget: enabled=%v hw=0x%X sid=%q mode=%d", enabled, gotHW, gotSID, gotMode)
	}

	// 2. Capture status + session-tagged frame round-trip across SHM
	reader.SetCaptureStatus(true, true, liveCaptureBackendGDI, "")
	run, bl, backend, errTxt, seq := writer.CaptureStatus()
	if !run || !bl || backend != liveCaptureBackendGDI || errTxt != "" || seq == 0 {
		t.Fatalf("unexpected CaptureStatus: run=%v bl=%v backend=%d err=%q seq=%d", run, bl, backend, errTxt, seq)
	}
	pix := make([]byte, 8*4*4)
	pix[0], pix[1], pix[2], pix[3] = 0xAA, 0xBB, 0xCC, 0xFF
	reader.PublishBGRAForSession(pix, 8, 4, "sess_target_1")
	var gotW, gotH int
	var gotFrameSID string
	var gotB, gotG, gotR byte
	ok := writer.ReadActiveFrame(func(p []byte, w, h int, _ uint64, sid string) {
		gotW, gotH, gotFrameSID = w, h, sid
		gotB, gotG, gotR = p[0], p[1], p[2]
	})
	if !ok || gotW != 8 || gotH != 4 || gotFrameSID != "sess_target_1" || gotB != 0xAA || gotG != 0xBB || gotR != 0xCC {
		t.Fatalf("unexpected ReadActiveFrame: ok=%v %dx%d sid=%q bgr=%02X%02X%02X", ok, gotW, gotH, gotFrameSID, gotB, gotG, gotR)
	}

	// 3. Supervisor crash downgrade ladder: wgc_hw -> wgc_warp -> gdi -> max 3 GDI retries -> stop
	host := newLiveCanvasHost(nil)
	host.wantRunning = true
	respawn, _, next := host.recordUnexpectedExitLocked(liveCaptureModeWGCHW, "exit code 2")
	if !respawn || next != liveCaptureModeWGCWARP {
		t.Fatalf("expected downgrade wgc_hw -> wgc_warp, got respawn=%v next=%d", respawn, next)
	}
	respawn, _, next = host.recordUnexpectedExitLocked(liveCaptureModeWGCWARP, "exit code 2")
	if !respawn || next != liveCaptureModeGDI {
		t.Fatalf("expected downgrade wgc_warp -> gdi, got respawn=%v next=%d", respawn, next)
	}
	for i := 1; i <= 3; i++ {
		respawn, _, next = host.recordUnexpectedExitLocked(liveCaptureModeGDI, "exit code 2")
		if !respawn || next != liveCaptureModeGDI {
			t.Fatalf("expected GDI retry %d, got respawn=%v next=%d", i, respawn, next)
		}
	}
	respawn, _, _ = host.recordUnexpectedExitLocked(liveCaptureModeGDI, "exit code 2")
	if respawn || host.lastErr == "" {
		t.Fatalf("expected GDI retries exhausted with error, got respawn=%v lastErr=%q", respawn, host.lastErr)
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
