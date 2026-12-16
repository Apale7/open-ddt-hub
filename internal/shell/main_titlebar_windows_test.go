//go:build windows

package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/theme"
)

func destroyTestMainWindow(hwnd uintptr) {
	procDestroyWindow.Call(hwnd)
	// mainWndProc posts WM_QUIT on destroy. Consume it before a WebView2
	// test reuses this thread and mistakes it for a shutdown request.
	const wmQuit = 0x0012
	var m msg
	modUser32.NewProc("PeekMessageW").Call(uintptr(unsafe.Pointer(&m)), 0, wmQuit, wmQuit, 1)
}

func TestMainNonClientInsetsWindowedAndMaximized(t *testing.T) {
	for _, dpi := range []uint32{96, 120, 144, 192, 240} {
		l, top, r, b := mainNonClientInsets(0, dpi, false)
		if top != 0 {
			t.Fatalf("dpi=%d windowed top inset must be 0 to replace OS titlebar, got %d", dpi, top)
		}
		if l <= 0 || l != r || b <= 0 {
			t.Fatalf("dpi=%d expected symmetric positive left/right/bottom native resize insets, got l=%d r=%d b=%d", dpi, l, r, b)
		}
		zl, zt, zr, zb := mainNonClientInsets(0, dpi, true)
		if zl != 0 || zt != 0 || zr != 0 || zb != 0 {
			t.Fatalf("dpi=%d maximized insets must all be 0, got %d,%d,%d,%d", dpi, zl, zt, zr, zb)
		}
	}
}

func TestMainTitlebarButtonLayoutAndNoOverlap(t *testing.T) {
	for _, launchpad := range []bool{false, true} {
		w := &Window{launchpadMode: launchpad, nativeTheme: theme.DefaultLightNative()}
		for _, dpi := range []uint32{96, 120, 144, 192, 240} {
			for _, dipW := range []int{340, 360, 379, 440, 580, 700, 1059, 1498} {
				pxW := scaleDIP(dipW, dpi)
				buttons, dragL, dragR := w.mainTitlebarButtons(pxW, dpi, false)
				if dragR-dragL < scaleDIP(60, dpi) {
					t.Fatalf("launchpad=%v dip=%d @%d: insufficient caption drag space (%d..%d)", launchpad, dipW, dpi, dragL, dragR)
				}
				seen := make(map[string]bool, len(buttons))
				for i, b := range buttons {
					if seen[b.id] {
						t.Fatalf("duplicate button id %q", b.id)
					}
					seen[b.id] = true
					if b.x < 0 || b.x+b.width > pxW || b.width <= 0 {
						t.Fatalf("button %+v out of bounds [0,%d)", b, pxW)
					}
					for j := i + 1; j < len(buttons); j++ {
						o := buttons[j]
						if b.x < o.x+o.width && o.x < b.x+b.width {
							t.Fatalf("overlap between %+v and %+v at dip=%d @%d", b, o, dipW, dpi)
						}
					}
				}
				for _, required := range []string{"appicon", "menu:workbench", "menu:window", "menu:tools", "minimize", "maximize", "close"} {
					if !seen[required] {
						t.Fatalf("missing required titlebar button %q at dip=%d @%d", required, dipW, dpi)
					}
				}
				if dipW >= 700 {
					wantAgg := !launchpad
					if seen["nomargin"] != wantAgg || seen["sidebar"] != wantAgg {
						t.Fatalf("launchpad=%v dip=%d: expected nomargin/sidebar=%v, got %v/%v", launchpad, dipW, wantAgg, seen["nomargin"], seen["sidebar"])
					}
				}
			}
		}
	}
}

func TestMainTitleHitTestBehavior(t *testing.T) {
	const dpi = 96
	const cw = 1280
	// Windowed mode: top strip supports resize edges & corners.
	if hit := mainTitleHitTestPure(2, 1, cw, dpi, false, "appicon"); hit != htTopLeftMain {
		t.Fatalf("top-left corner hit = %d, want %d", hit, htTopLeftMain)
	}
	if hit := mainTitleHitTestPure(cw-2, 1, cw, dpi, false, "close"); hit != htTopRightMain {
		t.Fatalf("top-right corner hit = %d, want %d", hit, htTopRightMain)
	}
	if hit := mainTitleHitTestPure(cw/2, 2, cw, dpi, false, ""); hit != htTopMain {
		t.Fatalf("top drag strip hit = %d, want %d", hit, htTopMain)
	}
	// Clicking inside button below the 2px top border hits client/maximize directly.
	if hit := mainTitleHitTestPure(cw-10, 3, cw, dpi, false, "close"); hit != htClient {
		t.Fatalf("close button below top resize band hit = %d, want htClient", hit)
	}
	if hit := mainTitleHitTestPure(cw-50, 12, cw, dpi, false, "maximize"); hit != htMaxButtonMain {
		t.Fatalf("maximize button must return HTMAXBUTTON for Win11 Snap, got %d", hit)
	}
	if hit := mainTitleHitTestPure(cw/2, 12, cw, dpi, false, ""); hit != htCaptionMain {
		t.Fatalf("middle caption area must return HTCAPTION, got %d", hit)
	}
	// Maximized mode: corner/top pixels must NOT return resize hits so Fitts's law works on Close!
	if hit := mainTitleHitTestPure(cw-1, 0, cw, dpi, true, "close"); hit != htClient {
		t.Fatalf("maximized top-right corner close hit = %d, want htClient", hit)
	}
	if hit := mainTitleHitTestPure(cw/2, 0, cw, dpi, true, ""); hit != htCaptionMain {
		t.Fatalf("maximized top center hit = %d, want HTCAPTION", hit)
	}
}

func TestMainTitlebarPaletteLightAndDark(t *testing.T) {
	lightBg, lightFg, _, _, _ := mainTitlebarPalette(theme.DefaultLightNative(), true)
	darkBg, darkFg, _, _, _ := mainTitlebarPalette(theme.DefaultDarkNative(), true)
	if lightBg == darkBg || lightFg == darkFg {
		t.Fatalf("expected distinct light and dark titlebar palettes")
	}
	_, inactiveFg, _, _, _ := mainTitlebarPalette(theme.DefaultLightNative(), false)
	if inactiveFg == lightFg {
		t.Fatalf("expected inactive window foreground to dim subtly")
	}
}

func TestMainTitleCenterTextOmitsAppPrefixAndHidesUsernameWhenRemarked(t *testing.T) {
	// 1. Idle list mode: empty center text (no redundant "DDT Hub" in custom caption).
	idle := &Window{launchpadMode: false}
	if p, s := idle.mainTitleCenterText(); p != "" || s != "" {
		t.Fatalf("idle title = (%q, %q), want empty", p, s)
	}

	// 2. Launchpad mode: shows concise status without "DDT Hub" prefix.
	lp := &Window{launchpadMode: true}
	if p, s := lp.mainTitleCenterText(); p != "网格模式" || s != "" {
		t.Fatalf("launchpad title = (%q, %q), want (\"网格模式\", \"\")", p, s)
	}

	// 3. Active session label priority: Remark -> RoleNick -> Username, never prefixing "DDT Hub".
	mgr := &Manager{
		activeSessionID: "s1",
		dockedSessionID: "s1",
		sessions: []*managedSession{{
			view: SessionView{
				ID:          "s1",
				Remark:      "大号备注",
				RoleNick:    "神射手",
				Username:    "secret_login_id",
				ServerShort: "5区",
			},
		}},
	}
	w := &Window{mgr: mgr}
	p, s := w.mainTitleCenterText()
	if p != "大号备注 [5区]" || s != "" {
		t.Fatalf("remarked title = (%q, %q), want (\"大号备注 [5区]\", \"\")", p, s)
	}

	// Clear remark -> falls back to RoleNick rather than raw Username.
	mgr.sessions[0].view.Remark = ""
	p, s = w.mainTitleCenterText()
	if p != "神射手 [5区]" || s != "" {
		t.Fatalf("role-nick title = (%q, %q), want (\"神射手 [5区]\", \"\")", p, s)
	}

	// Clear RoleNick too -> falls back to Username.
	mgr.sessions[0].view.RoleNick = ""
	p, s = w.mainTitleCenterText()
	if p != "secret_login_id [5区]" || s != "" {
		t.Fatalf("username fallback title = (%q, %q), want (\"secret_login_id [5区]\", \"\")", p, s)
	}
}

// P1-10 real Win32 window probe: verifies that WM_NCCALCSIZE(wParam==FALSE) applies left/right/bottom
// native resize insets immediately at CreateWindowExW time (before any resize), and that WM_NCHITTEST
// returns HTLEFT/HTRIGHT/HTBOTTOM immediately on frame 0 and matches post-SetWindowPos(+1px).
func TestRealMainWindowInitialNCCalcSizeAndBorderHitTest(t *testing.T) {
	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		shellCBOnce.Do(func() {
			mainWndProcCB = syscall.NewCallback(mainWndProc)
			sideWndProcCB = syscall.NewCallback(sideContainerWndProc)
			sashWndProcCB = syscall.NewCallback(sashWndProc)
		})

		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName := fmt.Sprintf("DDTHubMainProbe_%d", os.Getpid())
		clsPtr, _ := syscall.UTF16PtrFromString(clsName)
		titlePtr, _ := syscall.UTF16PtrFromString("Probe")
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   mainWndProcCB,
			HInstance:     hInst,
			LpszClassName: clsPtr,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		style := uintptr(wsOverlappedWindow | wsClipChildren | wsClipSiblings)
		// Create offscreen so no visual flash appears during tests.
		offX := int32(-20000)
		offY := int32(-20000)
		hwnd, _, lastErr := procCreateWindowExW.Call(
			0, uintptr(unsafe.Pointer(clsPtr)), uintptr(unsafe.Pointer(titlePtr)), style,
			uintptr(offX), uintptr(offY), 1400, 800,
			0, 0, hInst, 0,
		)
		if hwnd == 0 {
			errCh <- fmt.Errorf("CreateWindowExW failed: %v", lastErr)
			return
		}
		w := &Window{
			mainHWND:    hwnd,
			doneCh:      make(chan struct{}),
			nativeTheme: theme.DefaultLightNative(),
		}
		gWindows.Store(hwnd, w)
		defer func() {
			destroyTestMainWindow(hwnd)
			gWindows.Delete(hwnd)
		}()

		const (
			htLeft   = 10
			htRight  = 11
			htBottom = 15
		)
		packLParam := func(x, y int32) uintptr {
			return uintptr(uint16(int16(x))) | (uintptr(uint16(int16(y))) << 16)
		}

		dpi := getDPI(hwnd)
		ncL, _, ncR, ncB := mainNonClientInsets(hwnd, dpi, false)

		var wr1, cr1 rect
		procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr1)))
		procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr1)))
		initInsetW := int(wr1.Right-wr1.Left) - int(cr1.Right-cr1.Left)
		initInsetH := int(wr1.Bottom-wr1.Top) - int(cr1.Bottom-cr1.Top)
		if initInsetW != ncL+ncR || initInsetH != ncB {
			errCh <- fmt.Errorf("initial WM_NCCALCSIZE(FALSE) missing borders! got inset=%dx%d want=%dx%d (wr=%+v cr=%+v)",
				initInsetW, initInsetH, ncL+ncR, ncB, wr1, cr1)
			return
		}

		midY := (wr1.Top + wr1.Bottom) / 2
		midX := (wr1.Left + wr1.Right) / 2
		hitL, _, _ := procSendMessageW.Call(hwnd, wmNCHitTestMain, 0, packLParam(wr1.Left+1, midY))
		hitR, _, _ := procSendMessageW.Call(hwnd, wmNCHitTestMain, 0, packLParam(wr1.Right-2, midY))
		hitB, _, _ := procSendMessageW.Call(hwnd, wmNCHitTestMain, 0, packLParam(midX, wr1.Bottom-2))
		if hitL != htLeft || hitR != htRight || hitB != htBottom {
			errCh <- fmt.Errorf("initial border hit-test wrong! got L=%d R=%d B=%d want %d/%d/%d",
				hitL, hitR, hitB, htLeft, htRight, htBottom)
			return
		}

		// Grow by +1px via SetWindowPos (triggers WM_NCCALCSIZE(TRUE)) and verify identical insets.
		procSetWindowPos.Call(hwnd, 0, 0, 0, uintptr(wr1.Right-wr1.Left+1), uintptr(wr1.Bottom-wr1.Top), swpNoMove|swpNoZOrder|swpNoActivate)
		var wr2, cr2 rect
		procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr2)))
		procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&cr2)))
		afterInsetW := int(wr2.Right-wr2.Left) - int(cr2.Right-cr2.Left)
		afterInsetH := int(wr2.Bottom-wr2.Top) - int(cr2.Bottom-cr2.Top)
		if afterInsetW != initInsetW || afterInsetH != initInsetH {
			errCh <- fmt.Errorf("inset mismatch between WM_NCCALCSIZE(FALSE) (%dx%d) and TRUE (%dx%d)",
				initInsetW, initInsetH, afterInsetW, afterInsetH)
			return
		}
		errCh <- nil
	}()
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
}

// P2-04 regression: tryRunOnUI must clean up failed posts and reject calls after window closure.
func TestTryRunOnUIFailureAndDestroyCleanup(t *testing.T) {
	w := &Window{
		mainHWND: 0xDEAD, // invalid HWND -> PostMessageW fails
		doneCh:   make(chan struct{}),
	}
	if w.tryRunOnUI(func() {}) {
		t.Fatalf("expected tryRunOnUI on invalid HWND to return false")
	}
	leaked := 0
	w.pendingFns.Range(func(_, _ any) bool {
		leaked++
		return true
	})
	if leaked != 0 {
		t.Fatalf("expected 0 leaked callbacks after failed PostMessageW, got %d", leaked)
	}

	w.closed.Store(true)
	w.closeDone()
	select {
	case <-w.doneCh:
	default:
		t.Fatalf("expected doneCh to be closed after closeDone()")
	}
	if w.tryRunOnUI(func() {}) {
		t.Fatalf("expected tryRunOnUI after close to return false")
	}
}

// R2-P1-06 regression: external SetWindowPos on a non-maximized LockStageAspect window triggers
// WM_SIZE which posts a coalesced async snap callback eliminating leftover whitespace.
func TestRealMainWindowExternalWMSizeSchedulesNoMarginSnap(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdatePreferences(func(p *account.Preferences) {
		p.LockStageAspect = true
		p.HomeLayout = "sidebar"
		p.RulerEnabled = false
	}); err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		shellCBOnce.Do(func() {
			mainWndProcCB = syscall.NewCallback(mainWndProc)
			sideWndProcCB = syscall.NewCallback(sideContainerWndProc)
			sashWndProcCB = syscall.NewCallback(sashWndProc)
		})
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName := fmt.Sprintf("DDTHubExternalSizeProbe_%d", os.Getpid())
		clsPtr, _ := syscall.UTF16PtrFromString(clsName)
		titlePtr, _ := syscall.UTF16PtrFromString("SizeProbe")
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   mainWndProcCB,
			HInstance:     hInst,
			LpszClassName: clsPtr,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		style := uintptr(wsOverlappedWindow | wsClipChildren | wsClipSiblings)
		offX := int32(-20000)
		offY := int32(-20000)
		hwnd, _, lastErr := procCreateWindowExW.Call(
			0, uintptr(unsafe.Pointer(clsPtr)), uintptr(unsafe.Pointer(titlePtr)), style,
			uintptr(offX), uintptr(offY), 640, 420,
			0, 0, hInst, 0,
		)
		if hwnd == 0 {
			errCh <- fmt.Errorf("CreateWindowExW failed: %v", lastErr)
			return
		}
		w := &Window{
			mainHWND:    hwnd,
			mgr:         mgr,
			sidebarDIP:  244,
			doneCh:      make(chan struct{}),
			nativeTheme: theme.DefaultLightNative(),
		}
		gWindows.Store(hwnd, w)
		defer func() {
			destroyTestMainWindow(hwnd)
			gWindows.Delete(hwnd)
		}()

		// Keep both sizes within a small virtual desktop. Windows may clamp
		// two oversized requests to identical bounds and omit WM_SIZE.
		var before, after rect
		procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&before)))
		ok, _, resizeErr := procSetWindowPos.Call(hwnd, 0, 0, 0, 773, 521, swpNoMove|swpNoZOrder|swpNoActivate)
		procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&after)))
		if ok == 0 || before == after {
			errCh <- fmt.Errorf("external resize failed: before=%+v after=%+v err=%v", before, after, resizeErr)
			return
		}

		if !w.pendingNoMarginSnap.Load() {
			errCh <- fmt.Errorf("expected external WM_SIZE to schedule coalesced no-margin snap callback")
			return
		}
		// Pump the queued wmShellRunUI message to execute the coalesced snap.
		var msg struct {
			Hwnd    uintptr
			Message uint32
			WParam  uintptr
			LParam  uintptr
			Time    uint32
			Pt      point
		}
		procPeek := modUser32.NewProc("PeekMessageW")
		procDispatch := modUser32.NewProc("DispatchMessageW")
		for i := 0; i < 16; i++ {
			if n, _, _ := procPeek.Call(uintptr(unsafe.Pointer(&msg)), hwnd, 0, 0, 1); n == 0 {
				break
			}
			procDispatch.Call(uintptr(unsafe.Pointer(&msg)))
		}
		if w.needsNoMarginSnapOnUI() {
			errCh <- fmt.Errorf("window still deviated from exact 5:3 bounds after coalesced WM_SIZE snap")
			return
		}
		errCh <- nil
	}()
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
}

func TestRealMainWindowCompactMinTrackAndModeExpandGuard(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.UpdatePreferences(func(p *account.Preferences) {
		p.LockStageAspect = false
		p.HomeLayout = "sidebar"
		p.RulerEnabled = false
	}); err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()

	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		shellCBOnce.Do(func() {
			mainWndProcCB = syscall.NewCallback(mainWndProc)
			sideWndProcCB = syscall.NewCallback(sideContainerWndProc)
			sashWndProcCB = syscall.NewCallback(sashWndProc)
		})
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName := fmt.Sprintf("DDTHubCompactMinProbe_%d", os.Getpid())
		clsPtr, _ := syscall.UTF16PtrFromString(clsName)
		titlePtr, _ := syscall.UTF16PtrFromString("CompactMinProbe")
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   mainWndProcCB,
			HInstance:     hInst,
			LpszClassName: clsPtr,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		style := uintptr(wsOverlappedWindow | wsClipChildren | wsClipSiblings)
		offX := int32(-20000)
		offY := int32(-20000)
		hwnd, _, lastErr := procCreateWindowExW.Call(
			0, uintptr(unsafe.Pointer(clsPtr)), uintptr(unsafe.Pointer(titlePtr)), style,
			uintptr(offX), uintptr(offY), 900, 600,
			0, 0, hInst, 0,
		)
		if hwnd == 0 {
			errCh <- fmt.Errorf("CreateWindowExW failed: %v", lastErr)
			return
		}
		w := &Window{
			mainHWND:        hwnd,
			mgr:             mgr,
			sidebarDIP:      244,
			lastExpandedDIP: 244,
			collapsed:       true,
			launchpadMode:   false,
			doneCh:          make(chan struct{}),
			nativeTheme:     theme.DefaultLightNative(),
		}
		gWindows.Store(hwnd, w)
		defer func() {
			destroyTestMainWindow(hwnd)
			gWindows.Delete(hwnd)
		}()

		dpi := getDPI(hwnd)
		var mmi minMaxInfo
		procSendMessageW.Call(hwnd, wmGetMinMaxInfo, 0, uintptr(unsafe.Pointer(&mmi)))
		ncL, ncT, ncR, ncB := mainNonClientInsets(hwnd, dpi, false)
		wantCollapsedW := scaleDIP(minOuterClientWDIP, dpi) + ncL + ncR
		wantCollapsedH := mainTopInsetPx(dpi) + scaleDIP(minOuterClientHDIP, dpi) + ncT + ncB
		if int(mmi.PtMinTrackSize.X) != wantCollapsedW || int(mmi.PtMinTrackSize.Y) != wantCollapsedH {
			errCh <- fmt.Errorf("collapsed WM_GETMINMAXINFO=%dx%d, want %dx%d",
				mmi.PtMinTrackSize.X, mmi.PtMinTrackSize.Y, wantCollapsedW, wantCollapsedH)
			return
		}

		// Shrink window all the way down to collapsed compact minimum, then expand sidebar:
		// ensureMinTrackBoundsOnUI must raise outer width to expanded minimum (>= 500 DIP client).
		procSetWindowPos.Call(hwnd, 0, 0, 0, uintptr(wantCollapsedW), uintptr(wantCollapsedH), swpNoMove|swpNoZOrder|swpNoActivate)
		w.collapsed = false
		if !w.ensureMinTrackBoundsOnUI() {
			errCh <- fmt.Errorf("expected ensureMinTrackBoundsOnUI to expand width after uncollapsing sidebar")
			return
		}
		var after rect
		procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&after)))
		wantExpandedW := scaleDIP(minSidebarDIP+sashDIPWidth+minMainGameStageWDIP, dpi) + ncL + ncR
		if int(after.Right-after.Left) < wantExpandedW {
			errCh <- fmt.Errorf("width after sidebar expand = %d, want >= %d", after.Right-after.Left, wantExpandedW)
			return
		}

		// Switch to launchpad mode and verify compact 360x320 body min track size + height guard.
		w.launchpadMode = true
		mmi = minMaxInfo{}
		procSendMessageW.Call(hwnd, wmGetMinMaxInfo, 0, uintptr(unsafe.Pointer(&mmi)))
		wantLPW := scaleDIP(minLaunchpadClientWDIP, dpi) + ncL + ncR
		wantLPH := mainTopInsetPx(dpi) + scaleDIP(minLaunchpadBodyHDIP, dpi) + ncT + ncB
		if int(mmi.PtMinTrackSize.X) != wantLPW || int(mmi.PtMinTrackSize.Y) != wantLPH {
			errCh <- fmt.Errorf("launchpad WM_GETMINMAXINFO=%dx%d, want %dx%d",
				mmi.PtMinTrackSize.X, mmi.PtMinTrackSize.Y, wantLPW, wantLPH)
			return
		}
		if !w.ensureMinTrackBoundsOnUI() {
			errCh <- fmt.Errorf("expected ensureMinTrackBoundsOnUI to raise height when switching from compact list to launchpad")
			return
		}
		procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&after)))
		if int(after.Bottom-after.Top) < wantLPH {
			errCh <- fmt.Errorf("height after launchpad switch = %d, want >= %d", after.Bottom-after.Top, wantLPH)
			return
		}
		errCh <- nil
	}()
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
}
