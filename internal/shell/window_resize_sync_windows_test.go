//go:build windows

package shell

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/theme"
	"ddt-hub/internal/webview2/edge"
	"ddt-hub/internal/worker"
)

func TestMainWindowResizeMoveOrderAndMidDragZeroLag(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	flashhost.EnablePerMonitorDPIv2()
	shellCBOnce.Do(func() {
		mainWndProcCB = syscall.NewCallback(mainWndProc)
		sideWndProcCB = syscall.NewCallback(sideContainerWndProc)
		sashWndProcCB = syscall.NewCallback(sashWndProc)
	})

	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpdatePreferences(func(p *account.Preferences) {
		p.HomeLayout = "classic"
		p.LockStageAspect = false
		p.RulerEnabled = true
	})
	if err != nil {
		t.Fatal(err)
	}

	fc, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDT_MainResizeSync_%d_%d", os.Getpid(), time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer fc.Close()

	m := &Manager{
		store:           store,
		activeSessionID: "sess-1",
		dockedSessionID: "sess-1",
		sessions: []*managedSession{
			{
				shm:  fc,
				view: SessionView{ID: "sess-1", AccountID: "acc-1", Stage: "online", Active: true},
			},
		},
	}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsMain, _ := syscall.UTF16PtrFromString("DDTHubMainResizeTestWindow")
	clsSide, _ := syscall.UTF16PtrFromString("DDTHubSideResizeTestHost")
	clsSash, _ := syscall.UTF16PtrFromString("DDTHubSashResizeTest")
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wndClassExW{
		CbSize: uint32(unsafe.Sizeof(wndClassExW{})), Style: csHRedraw | csVRedraw,
		LpfnWndProc: mainWndProcCB, HInstance: hInst, LpszClassName: clsMain,
	})))
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wndClassExW{
		CbSize: uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc: sideWndProcCB, HInstance: hInst, LpszClassName: clsSide,
	})))
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wndClassExW{
		CbSize: uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc: sashWndProcCB, HInstance: hInst, LpszClassName: clsSash,
	})))

	w := &Window{
		mgr:             m,
		chromium:        &edge.Chromium{},
		doneCh:          make(chan struct{}),
		sidebarDIP:      240,
		lastExpandedDIP: 240,
		nativeTheme:     theme.DefaultLightNative(),
	}
	defer w.closeDone()

	mainHWND, _, errCreate := procCreateWindowExW.Call(
		uintptr(wsExToolWindowShell),
		uintptr(unsafe.Pointer(clsMain)),
		0,
		uintptr(wsOverlappedWindow|wsClipChildren|wsClipSiblings),
		120, 120, 1320, 760,
		0, 0, hInst, 0,
	)
	if mainHWND == 0 {
		t.Fatalf("CreateWindowExW(main) failed: %v", errCreate)
	}
	w.mainHWND = mainHWND
	gWindows.Store(mainHWND, w)
	defer func() {
		gWindows.Delete(mainHWND)
		procDestroyWindow.Call(mainHWND)
	}()

	sideHWND, _, _ := procCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(clsSide)), 0, uintptr(wsChild|wsVisible),
		0, 32, 240, 700, mainHWND, 0, hInst, 0,
	)
	sashHWND, _, _ := procCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(clsSash)), 0, uintptr(wsChild|wsVisible),
		240, 32, 5, 700, mainHWND, 0, hInst, 0,
	)
	w.sideHWND = sideHWND
	w.sashHWND = sashHWND
	gSideContainers.Store(sideHWND, w)
	gSashes.Store(sashHWND, w)
	defer func() {
		gSideContainers.Delete(sideHWND)
		gSashes.Delete(sashHWND)
	}()

	procShowWindow.Call(mainHWND, swShowNoActivate)
	w.layoutChildrenOnUI()
	w.syncAnchorOnUI()

	assertSHMMatchesMain := func(phase string) {
		t.Helper()
		want := w.computeStageLayoutOnUI()
		gotOwner, gotVis, sx, sy, sw, sh := fc.StageLayout()
		if gotOwner != want.MainHWND || gotVis != want.HostVisible ||
			sx != want.StageX || sy != want.StageY || sw != want.StageW || sh != want.StageH {
			t.Fatalf("[%s] SHM stage mismatch (lagged/stale!): got (owner=0x%X vis=%v %d,%d %dx%d), want (owner=0x%X vis=%v %d,%d %dx%d)",
				phase, gotOwner, gotVis, sx, sy, sw, sh,
				want.MainHWND, want.HostVisible, want.StageX, want.StageY, want.StageW, want.StageH)
		}
		if sw*3 != sh*5 {
			t.Fatalf("[%s] SHM stage not strict 5:3: %dx%d", phase, sw, sh)
		}
	}

	// 1. Free Mode & No-Margin Mode: simulate rapid Top-Left border drag (<1ms between steps, so WM_MOVE fires
	//    BEFORE WM_SIZE on every SetWindowPos) and pause mid-drag WITHOUT sending WM_EXITSIZEMOVE.
	for _, lockAspect := range []bool{false, true} {
		_, err = store.UpdatePreferences(func(p *account.Preferences) {
			p.LockStageAspect = lockAspect
		})
		if err != nil {
			t.Fatal(err)
		}
		modeName := "free"
		if lockAspect {
			modeName = "no_margin"
		}

		procSendMessageW.Call(mainHWND, wmEnterSizeMove, 0, 0)
		if !w.inSizeMove {
			t.Fatalf("[%s] expected inSizeMove=true after WM_ENTERSIZEMOVE", modeName)
		}

		// Perform 12 rapid Top-Left corner resize steps with 0ms sleep (well inside the old 32ms throttle window).
		for step := 1; step <= 12; step++ {
			left := 120 - step*5
			top := 120 - step*3
			winW := 1320 + step*15
			winH := 760 + step*9
			if lockAspect {
				cur := rect{Left: int32(left), Top: int32(top), Right: int32(left + winW), Bottom: int32(top + winH)}
				mi, _ := detachedMonitorInfo(mainHWND)
				locked := computeLockedRectForK(cur, mi.RcWork, w.mainFrameMetricsOnUI(), 0)
				left, top = int(locked.Left), int(locked.Top)
				winW, winH = int(locked.Right-locked.Left), int(locked.Bottom-locked.Top)
			}
			procSetWindowPos.Call(mainHWND, 0, uintptr(int32(left)), uintptr(int32(top)), uintptr(winW), uintptr(winH), swpNoZOrder|swpNoActivate)
			// Every single intermediate step (and the paused final step while still holding the mouse button!)
			// must publish exact 0px-aligned geometry with zero stale (new X/Y, old W/H) frames.
			assertSHMMatchesMain(fmt.Sprintf("%s_top_left_step_%d_mid_drag", modeName, step))
		}
		procSendMessageW.Call(mainHWND, wmExitSizeMove, 0, 0)
		assertSHMMatchesMain(modeName + "_after_exit_sizemove")

		// 2. Sidebar Sash Drag (sashWndProc): rapid sweep + mid-drag pause BEFORE WM_LBUTTONUP.
		procSendMessageW.Call(sashHWND, wmLButtonDown, mkLButton, 0)
		if !w.sashDragging {
			t.Fatalf("[%s] expected sashDragging=true after sash WM_LBUTTONDOWN", modeName)
		}
		for dx := 10; dx <= 80; dx += 10 {
			lp := uintptr(uint16(int16(dx)))
			procSendMessageW.Call(sashHWND, wmMouseMove, mkLButton, lp)
			assertSHMMatchesMain(fmt.Sprintf("%s_sash_drag_dx_%d_mid_drag", modeName, dx))
		}
		procSendMessageW.Call(sashHWND, wmLButtonUp, 0, 0)
		assertSHMMatchesMain(modeName + "_after_sash_release")
	}
}

func TestDetachedFrameLiveOCXContinuousResizeWithRulerAndPower(t *testing.T) {
	// 1. Pure geometry invariant across 100%..200% DPI with all Ruler x PowerTable combinations.
	for _, dpi := range []uint32{96, 120, 144, 168, 192} {
		for _, rulerOn := range []bool{false, true} {
			for _, dockDIP := range []int{0, 112} {
				cw, ch := scaleDIP(1260, dpi), scaleDIP(860, dpi)
				gameRC, rulerRC, hasRuler := detachedStageAndRulerRect(cw, ch, dpi, dockDIP, rulerOn)
				gw, gh := int(gameRC.Right-gameRC.Left), int(gameRC.Bottom-gameRC.Top)
				if gw <= 0 || gh <= 0 || gw*3 != gh*5 {
					t.Fatalf("dpi=%d ruler=%v dock=%d: non-5:3 gameRC=%+v", dpi, rulerOn, dockDIP, gameRC)
				}
				if hasRuler != rulerOn {
					t.Fatalf("dpi=%d ruler=%v dock=%d: hasRuler=%v", dpi, rulerOn, dockDIP, hasRuler)
				}
				if hasRuler && (rulerRC.Top < gameRC.Bottom || rulerRC.Left != gameRC.Left || rulerRC.Right != gameRC.Right) {
					t.Fatalf("dpi=%d dock=%d: ruler misaligned with 5:3 game stage: game=%+v ruler=%+v", dpi, dockDIP, gameRC, rulerRC)
				}
				if dockDIP > 0 {
					dockRC := detachedDockRect(cw, ch, dpi, dockDIP)
					boundBottom := gameRC.Bottom
					if hasRuler {
						boundBottom = rulerRC.Bottom
					}
					if boundBottom > dockRC.Top {
						t.Fatalf("dpi=%d ruler=%v: stage/ruler overlapped power dock: bottom=%d dockTop=%d", dpi, rulerOn, boundBottom, dockRC.Top)
					}
				}
			}
		}
	}

	// 2. Live cross-process DetachedFrame <-> Shared Memory <-> Real Flash64_19_0_0_162.ocx DirectNative continuous resize.
	ocx, err := filepath.Abs(filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(ocx); err != nil {
		t.Skip("private Flash runtime not present")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	flashhost.EnablePerMonitorDPIv2()

	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Disable InteractiveProxy cloak in this pure DirectNative coordinate-tracking subtest (StageProxy
	// cloak + sharpen + uncloak handoff is dedicatedly tested in TestInteractiveStageProxyCloakCompositingAndZeroFlickerHandoff).
	_, _ = store.UpdatePreferences(func(p *account.Preferences) {
		p.BackgroundCapture = true
		p.LockStageAspect = false
	})

	shmName := fmt.Sprintf("Local\\DDT_DetachedResize_%d_%d", os.Getpid(), time.Now().UnixNano())
	fc, err := worker.CreateFrameChannel(shmName)
	if err != nil {
		t.Fatal(err)
	}
	defer fc.Close()

	const sessID = "det-resize-1"
	m := &Manager{
		store:           store,
		activeSessionID: sessID,
		sessions: []*managedSession{
			{
				shm:  fc,
				view: SessionView{ID: sessID, AccountID: "acc-det", Stage: "online", Detached: true, Active: true},
			},
		},
	}

	mainDummy, closeMain := createSolidTestWindow(t, "DetachedResizeDummyMain", wsPopupShell, wsExToolWindowShell, 0, -16000, -16000, 800, 500, 0)
	defer closeMain()

	w := &Window{
		mainHWND:    mainDummy,
		mgr:         m,
		nativeTheme: theme.DefaultLightNative(),
		frames:      make(map[string]*gameWindow),
	}
	gw, err := w.createFrame(m.sessions[0].view, store.Preferences())
	if err != nil {
		t.Fatal(err)
	}
	frame := gw.frame

	initXY := int32(-14000)
	procSetWindowPos.Call(frame.hwnd, 0, uintptr(initXY), uintptr(initXY), 1004, 626, swpNoActivate|swpNoZOrder)
	frame.show(false)
	w.syncFrameStage(gw)

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestStageProxyCrossProcessWorkerHelper$")
	cmd.Env = append(os.Environ(), "DDTHUB_STAGE_PROXY_OCX_CHANNEL="+shmName)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if hw := fc.FlashHostHWND(); hw != 0 {
			frame.releaseHost(hw)
		}
		frame.destroy()
		fc.RequestShutdown()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(1500 * time.Millisecond):
			_ = cmd.Process.Kill()
			<-done
		}
	}()

	pumpPreviewUntil(t, 5*time.Second, func() bool {
		hw := fc.FlashHostHWND()
		if hw == 0 {
			return false
		}
		vis, _, _ := procIsWindowVisible.Call(hw)
		return vis != 0 && !isWindowCloakedForWGC(hw)
	})
	hostHWND := fc.FlashHostHWND()

	waitZeroPxAlignment := func(label string) {
		t.Helper()
		want := frame.stage()
		var wr rect
		pumpPreviewUntil(t, 2*time.Second, func() bool {
			procGetWindowRect.Call(hostHWND, uintptr(unsafe.Pointer(&wr)))
			return wr.Left == want.StageX && wr.Top == want.StageY &&
				(wr.Right-wr.Left) == want.StageW && (wr.Bottom-wr.Top) == want.StageH
		})
		if (wr.Right-wr.Left)*3 != (wr.Bottom-wr.Top)*5 {
			t.Fatalf("[%s] live Flash OCX window not strict 5:3: %dx%d", label, wr.Right-wr.Left, wr.Bottom-wr.Top)
		}
	}

	waitZeroPxAlignment("initial")

	// Sweep continuous resize across Ruler On/Off & Power Table Dock On/Off, including Top-Left drags + mid-drag pauses.
	for _, cfg := range []struct {
		name    string
		rulerOn bool
		dockDIP int
	}{
		{"ruler_off_power_off", false, 0},
		{"ruler_on_power_off", true, 0},
		{"ruler_off_power_on", false, 112},
		{"ruler_on_power_on", true, 112},
	} {
		gw.rulerOn = cfg.rulerOn
		frame.rulerOn = cfg.rulerOn
		gw.powerOn = cfg.dockDIP > 0
		frame.dockDIP = cfg.dockDIP
		procSendMessageW.Call(frame.hwnd, wmEnterSizeMove, 0, 0)
		if !frame.inSizeMove {
			t.Fatalf("[%s] expected frame.inSizeMove=true", cfg.name)
		}
		for step := 1; step <= 15; step++ {
			x := int32(-14000 - step*4)
			y := int32(-14000 - step*2)
			wPx := 900 + step*25
			hPx := 620 + step*16
			procSetWindowPos.Call(frame.hwnd, 0, uintptr(x), uintptr(y), uintptr(wPx), uintptr(hPx), swpNoActivate|swpNoZOrder)
		}
		// Verify 0px convergence while STILL paused mid-drag (before WM_EXITSIZEMOVE)!
		waitZeroPxAlignment(cfg.name + "_mid_drag_pause")

		procSendMessageW.Call(frame.hwnd, wmExitSizeMove, 0, 0)
		if frame.inSizeMove {
			t.Fatalf("[%s] expected frame.inSizeMove=false after WM_EXITSIZEMOVE", cfg.name)
		}
		waitZeroPxAlignment(cfg.name + "_after_exit_sizemove")
	}
}

func TestStageProxyCrossProcessWorkerHelper(t *testing.T) {
	shmName := os.Getenv("DDTHUB_STAGE_PROXY_OCX_CHANNEL")
	if shmName == "" {
		t.Skip("child worker helper only")
	}
	flashhost.EnablePerMonitorDPIv2()
	_ = flashhost.SetHighResTimer(true)
	defer flashhost.SetHighResTimer(false)

	fc, err := worker.OpenFrameChannel(shmName)
	if err != nil {
		t.Fatal(err)
	}
	defer fc.Close()

	owner, _, x, y, width, height := fc.StageLayout()
	ocx, _ := filepath.Abs(filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx"))
	movie := filepath.Join(t.TempDir(), "green_stage.swf")
	// Minimal SWF10 with solid emerald green RGB=(0x22, 0xC5, 0x5E) -> GDI COLORREF 0x005EC522.
	data := []byte{
		'F', 'W', 'S', 10,
		0, 0, 0, 0,
		0x30, 0x0A, 0x00, 0xA0, 0x00, 0x01,
		0x00, 0x18,
		0x01, 0x00,
		0x44, 0x11, 0x08, 0x00, 0x00, 0x00,
		0x43, 0x02, 0x22, 0xC5, 0x5E,
		0x40, 0x00,
		0x00, 0x00,
	}
	data[4] = byte(len(data))
	if err := os.WriteFile(movie, data, 0o600); err != nil {
		t.Fatal(err)
	}

	host, err := flashhost.Start(flashhost.Config{
		OCXPath:         ocx,
		Movie:           "file:///" + filepath.ToSlash(movie),
		Title:           "StageProxy CrossProc Worker",
		WMode:           "Window",
		Scale:           "ShowAll",
		Quality:         "High",
		BGColor:         "22C55E",
		Width:           1000,
		Height:          600,
		DesignWidth:     1000,
		DesignHeight:    600,
		StartHidden:     true,
		BorderlessPopup: true,
		OwnerHWND:       owner,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()

	var lastSX, lastSY, lastSW, lastSH int32
	var lastOwner uintptr
	lastSharpen := fc.InteractiveSharpenSeq()
	lastProxy := false

	syncLayout := func() {
		if fc.ShutdownRequested() {
			return
		}
		curOwner, vis, sx, sy, sw, sh := fc.StageLayout()
		if !vis || sw <= 0 || sh <= 0 {
			return
		}
		if fc.InteractiveProxy() {
			curSharpen := fc.InteractiveSharpenSeq()
			wantSharpen := curSharpen != lastSharpen
			if !lastProxy || wantSharpen || sx != lastSX || sy != lastSY || curOwner != lastOwner {
				cloaked := host.ApplyInteractiveProxyRect(curOwner, int(sx), int(sy), int(sw), int(sh), wantSharpen, fc.BeginWorkerResize, fc.EndWorkerResize)
				fc.SetInteractiveCloaked(cloaked)
				if cloaked {
					lastProxy = true
					lastSharpen = curSharpen
					lastOwner = curOwner
					lastSX, lastSY = sx, sy
					if wantSharpen {
						lastSW, lastSH = sw, sh
					}
					return
				}
			} else {
				return
			}
		}
		wasProxy := lastProxy
		lastProxy = false
		lastSharpen = fc.InteractiveSharpenSeq()
		geomChanged := sx != lastSX || sy != lastSY || sw != lastSW || sh != lastSH || curOwner != lastOwner
		if wasProxy || geomChanged || host.NeedsDirectNativeRepair(curOwner) {
			host.ApplyDirectNativeRectWithHooks(curOwner, int(sx), int(sy), int(sw), int(sh), false, fc.BeginWorkerResize, fc.EndWorkerResize)
			fc.SetInteractiveCloaked(false)
			lastOwner = curOwner
			lastSX, lastSY, lastSW, lastSH = sx, sy, sw, sh
		}
	}

	host.SetSyncLayoutHandler(syncLayout)
	fc.SetWorkerHandles(uint32(os.Getpid()), host.HWND(), host.FlashChildHWND())
	if width > 0 && height > 0 {
		host.ApplyDirectNativeRectWithHooks(owner, int(x), int(y), int(width), int(height), false, fc.BeginWorkerResize, fc.EndWorkerResize)
		lastOwner = owner
		lastSX, lastSY, lastSW, lastSH = x, y, width, height
	}

	for !fc.ShutdownRequested() {
		time.Sleep(15 * time.Millisecond)
	}
}

// TestInteractiveStageProxyCloakCompositingAndZeroFlickerHandoff verifies cross-process DWM-cloaked
// in-shell live bilinear stage composition across mainHWND (border drag + sash drag) and detachedFrame:
//   1. Entering move/resize or sash drag DWM-cloaks the cross-process worker popup while painting 100%
//      of gameRC directly on the outer shell's GDI surface (zero #FAFAFA white border on expansion,
//      zero overflow outside borders on shrink, zero off-screen black clipping near monitor edges);
//   2. Mid-drag stationary pause (>=85ms) sharpens the cloaked worker surface to 1:1 native vector
//      resolution without uncloaking prematurely;
//   3. Releasing drag uncloaks the worker popup at exact 0px final alignment and completes WmShellWorkerPresented handoff.
func TestInteractiveStageProxyCloakCompositingAndZeroFlickerHandoff(t *testing.T) {
	ocx, err := filepath.Abs(filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ocx); err != nil {
		t.Skip("local Flash64_19_0_0_162.ocx not present")
	}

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

	shmName := fmt.Sprintf("Local\\DDT_StageProxyTest_%d_%d", os.Getpid(), time.Now().UnixNano())
	ch, err := worker.CreateFrameChannel(shmName)
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Close()

	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = store.UpdatePreferences(func(p *account.Preferences) {
		p.HomeLayout = "sidebar"
		p.RulerEnabled = true
		p.GuidesEnabled = true
		p.HeightGuidesEnabled = true
		p.PowerTableEnabled = false
		p.LockStageAspect = false
		p.LiveCaptureEnabled = false
		p.BackgroundCapture = false
	})

	m := &Manager{
		store: store,
		sessions: []*managedSession{
			{
				view: SessionView{
					ID:        "sess-proxy-1",
					AccountID: "acc-proxy-1",
					Stage:     "online",
					InBattle:  true,
					Active:    true,
				},
				shm: ch,
			},
		},
		activeSessionID: "sess-proxy-1",
		dockedSessionID: "sess-proxy-1",
	}
	ch.SetActive(true)

	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsMain, _ := syscall.UTF16PtrFromString("DDTHubMainWindow")
	clsSide, _ := syscall.UTF16PtrFromString("DDTHubSidebarHost")
	clsSash, _ := syscall.UTF16PtrFromString("DDTHubVerticalSash")
	curArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
	bgLight, _, _ := procCreateSolidBrush.Call(0x00F3F3F3)
	defer procDeleteObject.Call(bgLight)

	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wndClassExW{
		CbSize: uint32(unsafe.Sizeof(wndClassExW{})), Style: csHRedraw | csVRedraw | csDblClks,
		LpfnWndProc: mainWndProcCB, HInstance: hInst, HCursor: curArrow, HbrBackground: bgLight, LpszClassName: clsMain,
	})))
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wndClassExW{
		CbSize: uint32(unsafe.Sizeof(wndClassExW{})), LpfnWndProc: sideWndProcCB, HInstance: hInst, HCursor: curArrow, HbrBackground: bgLight, LpszClassName: clsSide,
	})))
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wndClassExW{
		CbSize: uint32(unsafe.Sizeof(wndClassExW{})), Style: csHRedraw | csVRedraw | csDblClks,
		LpfnWndProc: sashWndProcCB, HInstance: hInst, HCursor: curArrow, HbrBackground: bgLight, LpszClassName: clsSash,
	})))

	initTheme := theme.DefaultLightNative()
	w := &Window{
		mgr:             m,
		doneCh:          make(chan struct{}),
		sidebarDIP:      220,
		lastExpandedDIP: 220,
		nativeTheme:     initTheme,
		chromium:        &edge.Chromium{},
	}
	w.brushApp, _, _ = procCreateSolidBrush.Call(0x00F3F3F3)
	w.brushIdle, _, _ = procCreateSolidBrush.Call(0x00DCDCDC)
	w.brushHot, _, _ = procCreateSolidBrush.Call(0x00B86600)
	w.brushCanvas, _, _ = procCreateSolidBrush.Call(0x00FAFAFA)
	defer func() {
		procDeleteObject.Call(w.brushApp)
		procDeleteObject.Call(w.brushIdle)
		procDeleteObject.Call(w.brushHot)
		procDeleteObject.Call(w.brushCanvas)
	}()

	mainHWND, _, _ := procCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(clsMain)), 0,
		uintptr(wsOverlappedWindow|wsClipChildren|wsClipSiblings),
		80, 60, 1320, 740,
		0, 0, hInst, 0,
	)
	if mainHWND == 0 {
		t.Fatal("failed to create mainHWND")
	}
	w.mainHWND = mainHWND
	gWindows.Store(mainHWND, w)
	defer func() {
		w.stageProxy.release(mainHWND)
		gWindows.Delete(mainHWND)
		procDestroyWindow.Call(mainHWND)
	}()

	sideHWND, _, _ := procCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(clsSide)), 0, uintptr(wsChild|wsVisible|wsClipChildren|wsClipSiblings),
		0, 26, 220, 700, mainHWND, 0, hInst, 0,
	)
	w.sideHWND = sideHWND
	gSideContainers.Store(sideHWND, w)

	sashHWND, _, _ := procCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(clsSash)), 0, uintptr(wsChild|wsVisible|wsClipSiblings),
		220, 26, 5, 700, mainHWND, 0, hInst, 0,
	)
	w.sashHWND = sashHWND
	gSashes.Store(sashHWND, w)

	procShowWindow.Call(mainHWND, swShowNoActivate)
	w.layoutChildrenOnUI()
	w.syncAnchorOnUI()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestStageProxyCrossProcessWorkerHelper$")
	cmd.Env = append(os.Environ(), "DDTHUB_STAGE_PROXY_OCX_CHANNEL="+shmName)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ch.RequestShutdown()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(1500 * time.Millisecond):
			_ = cmd.Process.Kill()
			<-done
		}
	}()

	pumpPreviewUntil(t, 5*time.Second, func() bool {
		hw := ch.FlashHostHWND()
		if hw == 0 {
			return false
		}
		vis, _, _ := procIsWindowVisible.Call(hw)
		return vis != 0 && !isWindowCloakedForWGC(hw)
	})
	hostHWND := ch.FlashHostHWND()
	// Give Flash 150ms to commit its solid emerald green (0x22, 0xC5, 0x5E) initial frame.
	time.Sleep(150 * time.Millisecond)

	getPixel := modGdi32.NewProc("GetPixel")
	assertEmeraldGameCorners := func(label string, targetHWND uintptr, clientGameRC rect) {
		t.Helper()
		dc, _, _ := procGetDC.Call(targetHWND)
		if dc == 0 {
			t.Fatalf("[%s] GetDC failed", label)
		}
		defer procReleaseDC.Call(targetHWND, dc)
		pts := [][2]int32{
			{clientGameRC.Left + 3, clientGameRC.Top + 3},
			{clientGameRC.Right - 4, clientGameRC.Top + 3},
			{clientGameRC.Left + 3, clientGameRC.Bottom - 4},
			{clientGameRC.Right - 4, clientGameRC.Bottom - 4},
			{(clientGameRC.Left + clientGameRC.Right) / 2, (clientGameRC.Top + clientGameRC.Bottom) / 2},
		}
		for idx, pt := range pts {
			raw, _, _ := getPixel.Call(dc, uintptr(pt[0]), uintptr(pt[1]))
			c := uint32(raw)
			r := int(c & 0xFF)
			g := int((c >> 8) & 0xFF)
			b := int((c >> 16) & 0xFF)
			// Emerald green RGB(0x22=34, 0xC5=197, 0x5E=94), definitely NOT #FAFAFA (250,250,250) or black (0,0,0)!
			if g < 150 || r > 90 || b > 140 {
				t.Fatalf("[%s] corner %d at (%d,%d) exposed non-game pixel RGB=(%d,%d,%d) raw=0x%06X (expected live emerald Flash proxy, zero #FAFAFA margin!)",
					label, idx, pt[0], pt[1], r, g, b, c)
			}
		}
	}

	mainClientGameRect := func() rect {
		w.layoutMu.RLock()
		sx, sy, sw, sh := w.stageX, w.stageY, w.stageW, w.stageH
		w.layoutMu.RUnlock()
		gameRC, _, _ := ComputeStageAndRulerInWorkspace(sw, sh, getDPI(mainHWND), true)
		return rect{
			Left:   int32(sx) + gameRC.Left,
			Top:    int32(sy) + gameRC.Top,
			Right:  int32(sx) + gameRC.Right,
			Bottom: int32(sy) + gameRC.Bottom,
		}
	}

	// 1. Main window interactive outer-border resize (including off-left-edge position x=-120 to verify monitor clamping!):
	procSendMessageW.Call(mainHWND, wmEnterSizeMove, 0, 0)
	if !w.stageProxy.isActive() {
		t.Fatal("expected mainHWND stageProxy active on WM_ENTERSIZEMOVE")
	}
	pumpPreviewUntil(t, time.Second, func() bool {
		return ch.InteractiveCloaked() && isWindowCloakedForWGC(hostHWND)
	})

	for _, step := range []struct {
		x, y, winW, winH int32
	}{
		{80, 60, 1520, 880},
		{50, 40, 1680, 980},
		{-120, 50, 1180, 680},
		{90, 70, 1460, 840},
	} {
		procSetWindowPos.Call(mainHWND, 0, uintptr(step.x), uintptr(step.y), uintptr(step.winW), uintptr(step.winH), swpNoActivate|swpNoZOrder)
		if !isWindowCloakedForWGC(hostHWND) {
			t.Fatal("expected cross-process workerHWND to stay DWM-cloaked throughout interactive drag")
		}
		assertEmeraldGameCorners(fmt.Sprintf("main_drag_%dx%d", step.winW, step.winH), mainHWND, mainClientGameRect())
	}

	// 2. Mid-drag stationary pause (>=90ms) triggers background vector sharpen while staying cloaked!
	sharpenBefore := ch.InteractiveSharpenSeq()
	time.Sleep(95 * time.Millisecond)
	procSendMessageW.Call(mainHWND, wmTimerLC, stageProxyTimerID, 0)
	if ch.InteractiveSharpenSeq() <= sharpenBefore {
		t.Fatal("expected mid-drag pause timer to request background vector sharpen")
	}
	wantMid := w.computeStageLayoutOnUI()
	pumpPreviewUntil(t, 2*time.Second, func() bool {
		var rc rect
		procGetClientRect.Call(hostHWND, uintptr(unsafe.Pointer(&rc)))
		return rc.Right == wantMid.StageW && rc.Bottom == wantMid.StageH && isWindowCloakedForWGC(hostHWND)
	})

	// 3. Exit resize -> worker uncloaks at exact 0px final alignment and completes WmShellWorkerPresented handoff!
	displaceGuides(t, &w.guides, wantMid)
	procSendMessageW.Call(mainHWND, wmExitSizeMove, 0, 0)
	wantFinal := w.computeStageLayoutOnUI()
	assertGuidesAligned(t, &w.guides, wantFinal)
	pumpPreviewUntil(t, 2*time.Second, func() bool {
		var wr rect
		procGetWindowRect.Call(hostHWND, uintptr(unsafe.Pointer(&wr)))
		return !isWindowCloakedForWGC(hostHWND) &&
			!ch.InteractiveCloaked() &&
			!w.stageProxy.isActive() &&
			wr.Left == wantFinal.StageX && wr.Top == wantFinal.StageY &&
			(wr.Right-wr.Left) == wantFinal.StageW && (wr.Bottom-wr.Top) == wantFinal.StageH
	})

	// 4. Splitter sash drag also cloaks worker, composites emerald game pixels with 0px gap, and uncloaks on release!
	var sashScreen point
	procClientToScreen.Call(sashHWND, uintptr(unsafe.Pointer(&sashScreen)))
	procSendMessageW.Call(sashHWND, wmLButtonDown, 1, 0)
	pumpPreviewUntil(t, time.Second, func() bool {
		return w.stageProxy.isActive() && isWindowCloakedForWGC(hostHWND)
	})
	for _, dx := range []int32{45, -70, 25} {
		sashPt := point{X: sashScreen.X + dx, Y: sashScreen.Y + 10}
		procScreenToClient.Call(sashHWND, uintptr(unsafe.Pointer(&sashPt)))
		lp := uintptr(uint16(sashPt.X)) | (uintptr(uint16(sashPt.Y)) << 16)
		procSendMessageW.Call(sashHWND, wmMouseMove, 1, lp)
		assertEmeraldGameCorners(fmt.Sprintf("sash_drag_%d", dx), mainHWND, mainClientGameRect())
	}
	displaceGuides(t, &w.guides, w.computeStageLayoutOnUI())
	procSendMessageW.Call(sashHWND, wmLButtonUp, 0, 0)
	wantAfterSash := w.computeStageLayoutOnUI()
	assertGuidesAligned(t, &w.guides, wantAfterSash)
	pumpPreviewUntil(t, 2*time.Second, func() bool {
		var wr rect
		procGetWindowRect.Call(hostHWND, uintptr(unsafe.Pointer(&wr)))
		return !isWindowCloakedForWGC(hostHWND) &&
			!w.stageProxy.isActive() &&
			wr.Left == wantAfterSash.StageX && wr.Top == wantAfterSash.StageY &&
			(wr.Right-wr.Left) == wantAfterSash.StageW && (wr.Bottom-wr.Top) == wantAfterSash.StageH
	})

	// 5. Detached game window (with bottom 0-10 ruler + bottom power table dock ON) also cloaks worker,
	//    double-buffers body + live emerald proxy + ruler + power dock with 0px gap, and uncloaks on exit!
	m.sessions[0].view.Detached = true
	m.dockedSessionID = ""
	w.syncOverlayOnUI(w.computeStageLayoutOnUI())
	if vis, _, _ := procIsWindowVisible.Call(w.guides.hwnd); vis != 0 {
		t.Fatal("docked guides left behind on detach")
	}
	w.frames = make(map[string]*gameWindow)
	prefs := store.Preferences()
	prefs.RulerEnabled = true
	prefs.PowerTableEnabled = true
	prefs.DetachedPowerInherit = true
	gw, err := w.createFrame(m.sessions[0].view, prefs)
	if err != nil {
		t.Fatalf("createFrame: %v", err)
	}
	df := gw.frame
	defer func() {
		df.releaseHost(hostHWND)
		df.destroy()
	}()
	procSetWindowPos.Call(df.hwnd, 0, 120, 90, 1080, 790, swpNoActivate|swpNoZOrder)
	df.show(false)
	w.syncFrameStage(gw)
	wantDetInit := df.stage()
	pumpPreviewUntil(t, 2*time.Second, func() bool {
		var wr rect
		procGetWindowRect.Call(hostHWND, uintptr(unsafe.Pointer(&wr)))
		return !isWindowCloakedForWGC(hostHWND) &&
			wr.Left == wantDetInit.StageX && wr.Top == wantDetInit.StageY &&
			(wr.Right-wr.Left) == wantDetInit.StageW && (wr.Bottom-wr.Top) == wantDetInit.StageH
	})

	procSendMessageW.Call(df.hwnd, wmEnterSizeMove, 0, 0)
	if !df.stageProxy.isActive() {
		t.Fatal("expected detachedFrame stageProxy active on WM_ENTERSIZEMOVE")
	}
	pumpPreviewUntil(t, time.Second, func() bool {
		return ch.InteractiveCloaked() && isWindowCloakedForWGC(hostHWND)
	})
	for _, sz := range [][2]int32{{1320, 940}, {880, 660}, {1220, 880}} {
		procSetWindowPos.Call(df.hwnd, 0, 120, 90, uintptr(sz[0]), uintptr(sz[1]), swpNoActivate|swpNoZOrder)
		if !isWindowCloakedForWGC(hostHWND) {
			t.Fatal("expected cross-process workerHWND to remain cloaked during detachedFrame resize")
		}
		var crc rect
		procGetClientRect.Call(df.hwnd, uintptr(unsafe.Pointer(&crc)))
		detGameRC, _, _ := detachedStageAndRulerRect(int(crc.Right), int(crc.Bottom), getDPI(df.hwnd), df.dockDIP, df.showRuler())
		assertEmeraldGameCorners(fmt.Sprintf("detached_drag_%dx%d", sz[0], sz[1]), df.hwnd, detGameRC)
	}
	displaceGuides(t, &df.guides, df.stage())
	procSendMessageW.Call(df.hwnd, wmExitSizeMove, 0, 0)
	wantDetFinal := df.stage()
	assertGuidesAligned(t, &df.guides, wantDetFinal)
	pumpPreviewUntil(t, 2*time.Second, func() bool {
		var wr rect
		procGetWindowRect.Call(hostHWND, uintptr(unsafe.Pointer(&wr)))
		return !isWindowCloakedForWGC(hostHWND) &&
			!df.stageProxy.isActive() &&
			wr.Left == wantDetFinal.StageX && wr.Top == wantDetFinal.StageY &&
			(wr.Right-wr.Left) == wantDetFinal.StageW && (wr.Bottom-wr.Top) == wantDetFinal.StageH
	})
}

func TestInterruptedStageProxyAndChannelClose(t *testing.T) {
	ch, err := worker.CreateFrameChannel(fmt.Sprintf("ddthub_proxy_%d_%d", os.Getpid(), time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Close()
	ch.SetInteractiveProxy(true)
	c := stageProxyController{active: true, hasData: true, channel: ch, timerArmed: true}
	c.onTimerTick(0, false, 0, 0, nil)
	if ch.InteractiveProxy() || c.hasData || c.timerArmed || c.active || c.channel != nil {
		t.Fatal("interrupted drag left stale frame or worker hidden")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 10000; i++ {
			ch.SetInteractiveProxy(true)
			ch.FlashHostHWND()
			ch.MarkIncident()
		}
	}()
	ch.Close()
	<-done
	if ch.InteractiveProxy() || ch.IncidentMarkSeq() != 0 {
		t.Fatal("closed channel still active")
	}
}
