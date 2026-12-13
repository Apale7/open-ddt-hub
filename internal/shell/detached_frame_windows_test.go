//go:build windows

package shell

import (
	"runtime"
	"syscall"
	"testing"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/theme"
)

func TestDetachedChannelLoginFollowsFrameWithoutRecreation(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cls, _ := syscall.UTF16PtrFromString("STATIC")
	newControl := func(parent, style uintptr) uintptr {
		h, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), 0, style, 0, 0, 800, 600, parent, 0, 0, 0)
		if h == 0 {
			t.Fatal(err)
		}
		return h
	}
	main := newControl(0, wsOverlappedWindow)
	defer procDestroyWindow.Call(main)
	child := newControl(main, wsChild)
	m := &Manager{activeSessionID: "login"}
	v := SessionView{ID: "login", Stage: "browser_login", Detached: true}
	m.sessions = []*managedSession{{view: v}}
	w := &Window{mainHWND: main, mgr: m, launchpadMode: true, nativeTheme: theme.DefaultLightNative(), stageX: 220, stageW: 580, stageH: 600}
	bv := &channelBrowserView{sessionID: v.ID, hostHWND: child}
	w.browserViews = map[string]*channelBrowserView{v.ID: bv}
	g, err := w.createFrame(v, account.Preferences{HomeLayout: "launchpad"})
	if err != nil {
		t.Fatal(err)
	}
	defer g.frame.destroy()
	w.syncChannelBrowserVisibilityOnUI()
	if parent, _, _ := procBrowserParent.Call(child); parent != g.frame.hwnd || w.activeBrowserSessionID != "" {
		t.Fatal("detached sign-in control was left on the manager")
	}
	w.launchpadMode = false
	m.sessions[0].view.Detached = false
	w.retireFrame(g)
	w.syncChannelBrowserVisibilityOnUI()
	if parent, _, _ := procBrowserParent.Call(child); parent != main || w.activeBrowserSessionID != v.ID || bv.hostHWND != child {
		t.Fatal("the original login control did not survive docking")
	}
}

func TestDetachedFrameStageGeometry(t *testing.T) {
	for _, dpi := range []uint32{96, 120, 144, 168, 192, 240} {
		caption, edge := scaleDIP(24, dpi), scaleDIP(2, dpi)
		for _, size := range [][2]int{{320, 216}, {1004, 626}, {770, 540}, {492, 700}, {1511, 645}} {
			w, h := scaleDIP(size[0], dpi), scaleDIP(size[1], dpi)
			g := detachedGameRect(w, h, dpi)
			if g.Left < int32(edge) || g.Right > int32(w-edge) || g.Top < int32(caption) || g.Bottom > int32(h-edge) {
				t.Fatalf("%v @ %d: caption or edge overlap: %+v", size, dpi, g)
			}
			gw, gh := int(g.Right-g.Left), int(g.Bottom-g.Top)
			if gw == 0 || gw*3 != gh*5 || (w-2*edge-gw >= 5 && h-caption-edge-gh >= 3) {
				t.Fatalf("%v @ %d: not a maximal 5:3 rect: %+v", size, dpi, g)
			}
		}
	}
	if g := detachedGameRect(1004, 626, 96); g != (rect{2, 24, 1002, 624}) {
		t.Fatal(g)
	}
}

func TestDetachedFrameMaxClientOnlyClipsOverhang(t *testing.T) {
	work := rect{-1920, 36, 0, 1040}
	for _, tc := range []struct{ in, want rect }{
		{work, work},
		{rect{-1928, 28, 8, 1048}, work},
		{rect{-1900, 36, 8, 1040}, rect{-1900, 36, 0, 1040}},
		{rect{-1900, 48, -15, 1000}, rect{-1900, 48, -15, 1000}},
		{rect{0, 0, 1280, 1024}, rect{0, 0, 1280, 1024}},
	} {
		got := detachedMaxClient(tc.in, work)
		if got != tc.want || detachedMaxClient(got, work) != got {
			t.Fatalf("clipping %+v against %+v returned %+v, want %+v", tc.in, work, got, tc.want)
		}
	}
}

func TestDetachedFrameDockBoundsAndPreset(t *testing.T) {
	for _, dpi := range []uint32{96, 120, 144, 168, 192, 240} {
		edge, bar := scaleDIP(2, dpi), scaleDIP(24, dpi)
		for _, dip := range []int{0, 66, 193, 276, 510} {
			for _, screen := range [][2]int{{3840, 2160}, {1536, 816}, {1004, 628}, {640, 336}, {320, 216}, {320, 218}} {
				work := rect{0, 0, int32(scaleDIP(screen[0], dpi)), int32(scaleDIP(screen[1], dpi))}
				w, h := detachedPresetSize(work, dpi, 1000, dip)
				if w > int(work.Right) || h > int(work.Bottom) {
					t.Fatalf("preset did not fit: %dx%d in %+v", w, h, work)
				}
				d := detachedDockRect(w, h, dpi, dip)
				dh := int(d.Bottom - d.Top)
				if dh != min(scaleDIP(dip, dpi), h/3) {
					t.Fatalf("dock %v, requested %d @%d, height %d", d, dip, dpi, h)
				}
				if dip == 0 && d != (rect{}) {
					t.Fatal("hidden dock is nonempty")
				}
				if dip > 0 && (int(d.Left) != edge || int(d.Right) != w-edge || int(d.Bottom) != h-edge) {
					t.Fatalf("bad dock edges %+v", d)
				}
				g := detachedGameRect(w, h-dh, dpi)
				if int(g.Top) != bar || int(g.Bottom) != h-dh-edge || int(g.Left) != edge || int(g.Right) != w-edge {
					t.Fatalf("unexpected space in %dx%d @%d, game %+v dock %+v", w, h, dpi, g, d)
				}
				if screen[0] == 3840 && int(g.Right-g.Left) != scaleDIP(1000, dpi) {
					t.Fatalf("preset lost usable stage width @%d: %+v", dpi, g)
				}
			}
		}
	}
}

func TestDetachedFrameCaptionDensity(t *testing.T) {
	for _, grid := range []bool{false, true} {
		f := detachedFrame{title: detachedTitle{grid: grid}}
		for _, dpi := range []uint32{96, 120, 144, 192, 240} {
			for _, dip := range []int{320, 400, 435, 499, 500, 560, 800, 1004} {
				right := scaleDIP(dip, dpi)
				seen := map[string]bool{}
				for _, b := range f.buttons(right, dpi, false) {
					if b.x+b.width > right || b.width < scaleDIP(24, dpi) || seen[b.action] {
						t.Fatalf("%d @%d: invalid hit region %+v", dip, dpi, b)
					}
					seen[b.action] = true
					right = b.x
				}
				if right < scaleDIP(120, dpi) {
					t.Fatalf("insufficient drag strip at %d @%d", dip, dpi)
				}
				for _, id := range []string{"mute", "speed", "more", "minimize", "maximize", "close"} {
					if !seen[id] {
						t.Fatalf("%s omitted at %d @%d", id, dip, dpi)
					}
				}
				if seen["dock"] || seen["manager"] != (dip >= 560 && grid) {
					t.Fatalf("incorrect dock/manager for %v: %v", grid, seen)
				}
			}
		}
	}
}

func TestDetachedFrameNativeGeometryAndOwnership(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	w := &Window{nativeTheme: theme.DefaultLightNative()}
	f, err := newDetachedFrame(w, "frame-test")
	if err != nil {
		t.Fatal(err)
	}
	defer f.destroy()
	f.update(SessionView{ID: "frame-test", Stage: "online"}, account.Preferences{HeightGuidesEnabled: true})
	if !f.title.guides {
		t.Fatal("height guides alone should highlight the guides button")
	}
	f.update(SessionView{ID: "frame-test", Remark: "大号", ServerShort: "经典4区", Stage: "online", EffectiveSpeed: 10, Muted: true}, account.Preferences{HomeLayout: "launchpad"})
	if !f.title.grid || !f.title.muted || f.title.speed != "10×" || f.title.guides {
		t.Fatal(f.title)
	}
	l := f.stage()
	if l.HostVisible || l.MainHWND != f.hwnd || l.StageW <= 0 || l.StageW*3 != l.StageH*5 {
		t.Fatalf("hidden layout %+v", l)
	}
	var c rect
	procGetClientRect.Call(f.hwnd, uintptr(unsafe.Pointer(&c)))
	if c.Right != l.MainRight-l.MainLeft || c.Bottom != l.MainBottom-l.MainTop {
		t.Fatalf("native frame left non-client insets: %+v %+v", l, c)
	}
	pointHit := func(x, y int) uintptr {
		p := point{int32(x), int32(y)}
		procClientToScreen.Call(f.hwnd, uintptr(unsafe.Pointer(&p)))
		return f.hitTest(uintptr(uint16(p.X)) | uintptr(uint16(p.Y))<<16)
	}
	if pointHit(1, 1) != 13 || pointHit(36, 12) != detachedHTCaption || pointHit(36, 100) != htClient {
		t.Fatal("native resize/drag/interaction hit test")
	}
	dpi := getDPI(f.hwnd)
	f.dockDIP = 193
	dock := f.dockRect()
	if dock != detachedDockRect(int(c.Right), int(c.Bottom), dpi, 193) {
		t.Fatalf("unexpected dock location %+v", dock)
	}
	if newStage := f.stage(); newStage.StageH >= l.StageH || newStage.StageY+newStage.StageH > l.MainTop+dock.Top || newStage.StageW*3 != newStage.StageH*5 {
		t.Fatalf("stage %+v intruded on dock %+v", newStage, dock)
	}
	f.dockDIP = 0
	if f.dockRect() != (rect{}) || f.stage() != l {
		t.Fatal("dock did not release its reserved area")
	}
	f.placing = true
	suggested := rect{41, 82, 500, 600}
	procSendMessageW.Call(f.hwnd, wmDpiChanged, 0, uintptr(unsafe.Pointer(&suggested)))
	f.placing = false
	if f.stage() != l {
		t.Fatal("intermediate DPI suggestion overrode explicit placement")
	}
	x, y := int32(-15000), int32(-15000)
	procSetWindowPos.Call(f.hwnd, 0, uintptr(x), uintptr(y), 0, 0, swpNoActivate|swpNoSizeShell|swpNoZOrder)
	f.setPinned(true)
	if !f.pinned {
		t.Fatal("pin preference not retained before first show")
	}
	f.show(false)
	checkPinned := func(pin bool) {
		t.Helper()
		style, _, _ := procGetWindowLongW.Call(f.hwnd, gwlExStyle)
		if (style&8 != 0) != f.pinned || (!pin && f.pinned) {
			t.Fatalf("expected pinned=%v state=%v style=%#x", pin, f.pinned, style)
		}
		if pin && !f.pinned {
			// Background test processes may be unable to elevate even with
			// SWP_NOACTIVATE. Compare to the direct native operation.
			procSetWindowPos.Call(f.hwnd, hwndTopMost, 0, 0, 0, 0, swpNoActivate|swpNoMove|swpNoSizeShell)
			if after, _, _ := procGetWindowLongW.Call(f.hwnd, gwlExStyle); after&8 != 0 {
				t.Fatal("native pin succeeded but frame did not")
			}
		}
	}
	checkPinned(true)
	for _, pin := range []bool{true, true, false, false} {
		f.setPinned(pin)
		checkPinned(pin)
	}
	for _, b := range f.buttons(int(c.Right), dpi, false) {
		x, y := b.x+b.width/2, scaleDIP(12, dpi)
		want := uintptr(htClient)
		if b.action == "maximize" {
			want = detachedHTMaxButton
		}
		if f.buttonAt(x, y) != b.action || pointHit(x, y) != want {
			t.Fatalf("button hit: %+v", b)
		}
	}
	// Simulate an owned top-level Flash popup without loading the game.
	host := createGuidesWindow(f.hwnd)
	if host == 0 {
		t.Fatal("create host")
	}
	defer procDestroyWindow.Call(host)
	if own, _, _ := procGetWindowShell.Call(host, gwOwnerShell); own != f.hwnd {
		t.Fatal("owner not assigned")
	}
	f.releaseHost(host)
	f.destroy()
	if ok, _, _ := procDetachedIsWindow.Call(host); ok == 0 {
		t.Fatal("releasing frame destroyed the owned game window")
	}
}
