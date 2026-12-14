//go:build windows

package shell

import (
	"path/filepath"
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
				if seen["ruler"] != (dip >= 500) {
					t.Fatalf("ruler button visibility mismatch at %d @%d: %v", dip, dpi, seen["ruler"])
				}
				if seen["nomargin"] != (dip >= 620) {
					t.Fatalf("nomargin button visibility mismatch at %d @%d: %v", dip, dpi, seen["nomargin"])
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

func TestDetachedFrameRulerAndDockAlignmentAcrossDPI(t *testing.T) {
	for _, dpi := range []uint32{96, 120, 144, 168, 192, 240} {
		edge, bar := scaleDIP(detachedEdgeDIP, dpi), scaleDIP(detachedCaptionDIP, dpi)
		rH := detachedRulerPx(dpi, true)
		for _, dockDIP := range []int{0, 112} {
			for _, rulerOn := range []bool{false, true} {
				// 1. Preset sizing must yield zero white margins around 5:3 game + ruler + dock.
				work := rect{0, 0, int32(scaleDIP(1920, dpi)), int32(scaleDIP(1032, dpi))}
				w, h := detachedPresetSizeWithRuler(work, dpi, 1000, dockDIP, rulerOn)
				dockRC := detachedDockRect(w, h, dpi, dockDIP)
				gameRC, rulerRC, hasRuler := detachedStageAndRulerRect(w, h, dpi, dockDIP, rulerOn)
				if hasRuler != rulerOn {
					t.Fatalf("preset @%d dock=%d ruler=%v: hasRuler=%v", dpi, dockDIP, rulerOn, hasRuler)
				}
				gw, gh := int(gameRC.Right-gameRC.Left), int(gameRC.Bottom-gameRC.Top)
				if gw <= 0 || gw*3 != gh*5 {
					t.Fatalf("preset @%d dock=%d ruler=%v: not 5:3 (%dx%d)", dpi, dockDIP, rulerOn, gw, gh)
				}
				if int(gameRC.Left) != edge || int(gameRC.Right) != w-edge || int(gameRC.Top) != bar {
					t.Fatalf("preset @%d dock=%d ruler=%v: unexpected margin game=%+v in %dx%d", dpi, dockDIP, rulerOn, gameRC, w, h)
				}
				if rulerOn {
					if rulerRC.Left != gameRC.Left || rulerRC.Right != gameRC.Right || rulerRC.Top != gameRC.Bottom || int(rulerRC.Bottom-rulerRC.Top) != rH {
						t.Fatalf("preset @%d dock=%d: ruler misaligned game=%+v ruler=%+v", dpi, dockDIP, gameRC, rulerRC)
					}
					if dockDIP > 0 {
						if rulerRC.Bottom != dockRC.Top {
							t.Fatalf("preset @%d dock=%d: gap/overlap ruler=%+v dock=%+v", dpi, dockDIP, rulerRC, dockRC)
						}
					} else if int(rulerRC.Bottom) != h-edge {
						t.Fatalf("preset @%d no-dock: ruler bottom=%d want %d", dpi, rulerRC.Bottom, h-edge)
					}
				} else if dockDIP > 0 && gameRC.Bottom != dockRC.Top {
					t.Fatalf("preset @%d dock-only: game bottom=%d want %d", dpi, gameRC.Bottom, dockRC.Top)
				}

				// 2. Arbitrary free-resize & maximized ultrawide/tall frames: centered 5:3 + strictly width-matched ruler.
				for _, sz := range [][2]int{{1920, 1080}, {2560, 1080}, {900, 1200}, {640, 480}, {320, 216}} {
					fw, fh := scaleDIP(sz[0], dpi), scaleDIP(sz[1], dpi)
					d := detachedDockRect(fw, fh, dpi, dockDIP)
					g, r, ok := detachedStageAndRulerRect(fw, fh, dpi, dockDIP, rulerOn)
					if ok != rulerOn {
						t.Fatalf("free %v @%d dock=%d ruler=%v: hasRuler=%v", sz, dpi, dockDIP, rulerOn, ok)
					}
					fgw, fgh := int(g.Right-g.Left), int(g.Bottom-g.Top)
					if fgw <= 0 || fgw*3 != fgh*5 {
						t.Fatalf("free %v @%d: not 5:3 (%dx%d)", sz, dpi, fgw, fgh)
					}
					if ok {
						if r.Left != g.Left || r.Right != g.Right || r.Top != g.Bottom {
							t.Fatalf("free %v @%d: ruler misaligned game=%+v ruler=%+v", sz, dpi, g, r)
						}
						limit := int32(fh - edge)
						if dockDIP > 0 {
							limit = d.Top
						}
						if r.Bottom > limit {
							t.Fatalf("free %v @%d: ruler overflowed bottom limit %d: %+v", sz, dpi, limit, r)
						}
					}
				}
			}

			// 3. Toggling ruler ON/OFF smoothly adjusts outer height while preserving exact 5:3 stage & work-area bounds.
			work := rect{0, 0, int32(scaleDIP(1920, dpi)), int32(scaleDIP(1032, dpi))}
			w0, h0 := detachedPresetSizeWithRuler(work, dpi, 1000, dockDIP, false)
			cur := rect{100, 80, int32(100 + w0), int32(80 + h0)}
			grown := detachedRectAfterRulerToggle(cur, work, dpi, dockDIP, false, true)
			if int(grown.Bottom-grown.Top) != h0+rH {
				t.Fatalf("toggle ON @%d dock=%d: height=%d want %d", dpi, dockDIP, grown.Bottom-grown.Top, h0+rH)
			}
			gBefore, _, _ := detachedStageAndRulerRect(w0, h0, dpi, dockDIP, false)
			gAfter, rAfter, hasAfter := detachedStageAndRulerRect(int(grown.Right-grown.Left), int(grown.Bottom-grown.Top), dpi, dockDIP, true)
			if !hasAfter || gAfter != gBefore || rAfter.Left != gAfter.Left || rAfter.Right != gAfter.Right {
				t.Fatalf("toggle ON @%d dock=%d squeezed stage: before=%+v after=%+v ruler=%+v", dpi, dockDIP, gBefore, gAfter, rAfter)
			}
			shrunk := detachedRectAfterRulerToggle(grown, work, dpi, dockDIP, true, false)
			if shrunk != cur {
				t.Fatalf("toggle OFF @%d dock=%d did not restore bounds: got %+v want %+v", dpi, dockDIP, shrunk, cur)
			}

			// Near bottom edge of work area: growing slides Top up instead of clipping off bottom.
			nearBot := rect{100, work.Bottom - int32(h0), int32(100 + w0), work.Bottom}
			clamped := detachedRectAfterRulerToggle(nearBot, work, dpi, dockDIP, false, true)
			if clamped.Bottom > work.Bottom || clamped.Top < work.Top {
				t.Fatalf("toggle ON near bottom escaped work area @%d: %+v vs %+v", dpi, clamped, work)
			}
		}
	}
}

func TestDetachedRulerIndependentToggleRestartAndThemePaint(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	st, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Main window ruler OFF initially -> detached frames inherit OFF.
	p := st.Preferences()
	m := &Manager{store: st}
	v1 := SessionView{ID: "s1", AccountID: "a1", Stage: "online", Detached: true}
	v2 := SessionView{ID: "s2", AccountID: "a2", Stage: "online", Detached: true}
	m.sessions = []*managedSession{{view: v1}, {view: v2}}
	w := &Window{mgr: m, nativeTheme: theme.DefaultLightNative()}
	defer w.destroyFramesOnUI()

	g1, err := w.createFrame(v1, p)
	if err != nil {
		t.Fatal(err)
	}
	g2, err := w.createFrame(v2, p)
	if err != nil {
		t.Fatal(err)
	}
	if g1.rulerOn || g2.rulerOn || g1.frame.showRuler() || g2.frame.showRuler() {
		t.Fatal("detached frames should start with ruler off when main ruler is off")
	}

	// Toggle ruler ON for frame 1 only; frame 2 and global preferences remain unaffected.
	beforeStage1 := g1.frame.stage()
	w.detachedActionOnUI(v1.ID, "ruler")
	if !g1.rulerOn || !g1.frame.rulerOn || !g1.frame.title.ruler || !g1.frame.showRuler() {
		t.Fatal("frame 1 ruler did not activate")
	}
	if g2.rulerOn || g2.frame.showRuler() {
		t.Fatal("toggling frame 1 ruler leaked to frame 2")
	}
	if st.Preferences().RulerEnabled {
		t.Fatal("toggling detached ruler mutated global preferences")
	}
	afterStage1 := g1.frame.stage()
	if afterStage1.StageW != beforeStage1.StageW || afterStage1.StageH != beforeStage1.StageH {
		t.Fatalf("ruler toggle should preserve 5:3 stage size via height adaptation: before=%+v after=%+v", beforeStage1, afterStage1)
	}
	r1 := g1.frame.rulerRect()
	if r1.Right-r1.Left != afterStage1.StageW || r1.Bottom-r1.Top < 18 {
		t.Fatalf("invalid frame 1 ruler rect: %+v for stage %+v", r1, afterStage1)
	}

	// Changing global RulerEnabled + reconcileFramesOnUI must NOT overwrite open frames' independent state.
	if _, err := st.UpdatePreferences(func(pr *account.Preferences) { pr.RulerEnabled = true }); err != nil {
		t.Fatal(err)
	}
	w.reconcileFramesOnUI()
	if !g1.rulerOn || g2.rulerOn {
		t.Fatalf("reconcile overwrote per-window ruler state: g1=%v g2=%v", g1.rulerOn, g2.rulerOn)
	}

	// Newly popped-out frame 3 inherits main window's RulerEnabled=true.
	v3 := SessionView{ID: "s3", AccountID: "a3", Stage: "online", Detached: true}
	m.sessions = append(m.sessions, &managedSession{view: v3})
	g3, err := w.createFrame(v3, st.Preferences())
	if err != nil {
		t.Fatal(err)
	}
	if !g3.rulerOn || !g3.frame.showRuler() {
		t.Fatal("new detached frame did not inherit main ruler_enabled=true")
	}

	// Restart preserves per-window rulerOn (and powerOn) even when global preference differs.
	if _, err := st.UpdatePreferences(func(pr *account.Preferences) { pr.RulerEnabled = false }); err != nil {
		t.Fatal(err)
	}
	w.detachedActionOnUI(v1.ID, "power")
	w.restartingFrames.Store(v1.AccountID, &frameRestart{oldID: v1.ID})
	w.retireFrame(g1)
	v1Next := v1
	v1Next.ID = "s1-next"
	g1Next, err := w.createFrame(v1Next, st.Preferences())
	if err != nil {
		t.Fatal(err)
	}
	if !g1Next.rulerOn || !g1Next.frame.showRuler() || !g1Next.powerOn {
		t.Fatalf("restart lost frame ruler/power state: ruler=%v power=%v", g1Next.rulerOn, g1Next.powerOn)
	}

	// Render the native ruler offscreen under both Light and Dark NativeTheme palettes.
	for name, pal := range map[string]theme.NativeTheme{
		"light": theme.DefaultLightNative(),
		"dark":  theme.DefaultDarkNative(),
	} {
		g1Next.frame.title.palette = pal
		r := g1Next.frame.rulerRect()
		rw, rh := int(r.Right-r.Left), int(r.Bottom-r.Top)
		dc, _, _ := procGetDC.Call(0)
		mem, _, _ := procCreateCompatibleDC.Call(dc)
		hbmp, pix := makeTopDownDIB32(mem, rw, rh)
		if hbmp == 0 {
			procDeleteDC.Call(mem)
			procReleaseDC.Call(0, dc)
			t.Fatalf("%s: failed to allocate ruler DIB", name)
		}
		old, _, _ := procSelectObject.Call(mem, hbmp)
		g1Next.frame.paintRulerAt(mem, rect{0, 0, int32(rw), int32(rh)}, getDPI(g1Next.frame.hwnd))
		modGdi32.NewProc("GdiFlush").Call()

		// Verify the ruler contains distinct foreground tick/digit pixels against its theme background
		// BEFORE deleting the DIB section backing pix.
		bgBGR := parseHexColorBGR(pal.RulerBgColor, 0xFFFFFF)
		bgR, bgG, bgB := byte(bgBGR&0xFF), byte((bgBGR>>8)&0xFF), byte((bgBGR>>16)&0xFF)
		nonBg := 0
		for i := 0; i+3 < len(pix); i += 4 {
			if absInt(int(pix[i])-int(bgB))+absInt(int(pix[i+1])-int(bgG))+absInt(int(pix[i+2])-int(bgR)) > 45 {
				nonBg++
			}
		}
		procSelectObject.Call(mem, old)
		procDeleteObject.Call(hbmp)
		procDeleteDC.Call(mem)
		procReleaseDC.Call(0, dc)
		if nonBg < 100 {
			t.Fatalf("%s ruler rendered too few tick/text pixels: %d", name, nonBg)
		}
	}
}

func assertDetachedZeroMargin(t *testing.T, label string, w, h int, dpi uint32, dockDIP int, rulerOn bool) (stageW, stageH int) {
	t.Helper()
	edge, bar := scaleDIP(detachedEdgeDIP, dpi), scaleDIP(detachedCaptionDIP, dpi)
	rH := detachedRulerPx(dpi, rulerOn)
	dockRC := detachedDockRect(w, h, dpi, dockDIP)
	gameRC, rulerRC, hasRuler := detachedStageAndRulerRect(w, h, dpi, dockDIP, rulerOn)
	if hasRuler != rulerOn {
		t.Fatalf("%s: hasRuler=%v want %v", label, hasRuler, rulerOn)
	}
	gw, gh := int(gameRC.Right-gameRC.Left), int(gameRC.Bottom-gameRC.Top)
	if gw <= 0 || gw*3 != gh*5 {
		t.Fatalf("%s: stage %dx%d is not 5:3", label, gw, gh)
	}
	if int(gameRC.Left) != edge || int(gameRC.Right) != w-edge || int(gameRC.Top) != bar {
		t.Fatalf("%s: horizontal/top whitespace detected: game=%+v in %dx%d (edge=%d bar=%d)", label, gameRC, w, h, edge, bar)
	}
	bottomLimit := h - edge
	if dockDIP > 0 {
		if int(dockRC.Left) != edge || int(dockRC.Right) != w-edge || int(dockRC.Bottom) != h-edge {
			t.Fatalf("%s: dock edges misaligned: dock=%+v in %dx%d", label, dockRC, w, h)
		}
		bottomLimit = int(dockRC.Top)
	}
	if rulerOn {
		if rulerRC.Left != gameRC.Left || rulerRC.Right != gameRC.Right || rulerRC.Top != gameRC.Bottom || int(rulerRC.Bottom-rulerRC.Top) != rH {
			t.Fatalf("%s: ruler misaligned: game=%+v ruler=%+v wantH=%d", label, gameRC, rulerRC, rH)
		}
		if int(rulerRC.Bottom) != bottomLimit {
			t.Fatalf("%s: vertical whitespace below ruler: ruler.Bottom=%d want %d (dock=%+v h=%d)", label, rulerRC.Bottom, bottomLimit, dockRC, h)
		}
	} else if int(gameRC.Bottom) != bottomLimit {
		t.Fatalf("%s: vertical whitespace below stage: game.Bottom=%d want %d (dock=%+v h=%d)", label, gameRC.Bottom, bottomLimit, dockRC, h)
	}
	return gw, gh
}

func TestDetachedFrameNoMarginGeometryAndSizingAllEdgesAcrossDPI(t *testing.T) {
	edges := []uintptr{
		wmszLeft, wmszRight, wmszTop, wmszBottom,
		wmszTopLeft, wmszTopRight, wmszBottomLeft, wmszBottomRight,
	}
	for _, dpi := range []uint32{96, 120, 144, 168, 192, 240} {
		work := rect{0, 0, int32(scaleDIP(1920, dpi)), int32(scaleDIP(1032, dpi))}
		for _, dockDIP := range []int{0, 112, 276} {
			for _, rulerOn := range []bool{false, true} {
				m := makeDetachedFrameMetrics(dpi, dockDIP, rulerOn)
				minK, maxK := m.kBounds(work)
				if minK < 1 || maxK < minK {
					t.Fatalf("dpi=%d dock=%d ruler=%v: invalid kBounds [%d,%d]", dpi, dockDIP, rulerOn, minK, maxK)
				}
				// Verify exact 0px whitespace across minimum (including 1/3 dock cap!), mid, and maximum k.
				for _, k := range []int{minK, minK + 1, (minK + maxK) / 2, maxK - 1, maxK} {
					if k < minK || k > maxK {
						continue
					}
					w, h := m.sizeForK(k)
					gw, _ := assertDetachedZeroMargin(t, "sizeForK", w, h, dpi, dockDIP, rulerOn)
					if gw != 5*k {
						t.Fatalf("dpi=%d dock=%d ruler=%v k=%d: stageW=%d want %d", dpi, dockDIP, rulerOn, k, gw, 5*k)
					}
				}

				startK := min(maxK, max(minK, scaleDIP(1000, dpi)/5))
				sw, sh := m.sizeForK(startK)
				cur := rect{120, 90, int32(120 + sw), int32(90 + sh)}

				for _, edge := range edges {
					for _, delta := range [][2]int32{{-260, -190}, {-73, 41}, {137, -55}, {310, 220}, {4000, 3000}, {-4000, -3000}} {
						prop := cur
						switch edge {
						case wmszLeft:
							prop.Left += delta[0]
						case wmszRight:
							prop.Right += delta[0]
						case wmszTop:
							prop.Top += delta[1]
						case wmszBottom:
							prop.Bottom += delta[1]
						case wmszTopLeft:
							prop.Left += delta[0]
							prop.Top += delta[1]
						case wmszTopRight:
							prop.Right += delta[0]
							prop.Top += delta[1]
						case wmszBottomLeft:
							prop.Left += delta[0]
							prop.Bottom += delta[1]
						case wmszBottomRight:
							prop.Right += delta[0]
							prop.Bottom += delta[1]
						}
						got := constrainDetachedSizingRectNoMargin(prop, cur, work, edge, dpi, dockDIP, rulerOn)
						if got.Left < work.Left || got.Top < work.Top || got.Right > work.Right || got.Bottom > work.Bottom {
							t.Fatalf("dpi=%d edge=%d delta=%v escaped work area: got=%+v work=%+v", dpi, edge, delta, got, work)
						}
						assertDetachedZeroMargin(t, "WM_SIZING", int(got.Right-got.Left), int(got.Bottom-got.Top), dpi, dockDIP, rulerOn)
					}
				}
			}
		}
	}
}

func TestDetachedNoMarginInheritanceIndependentToggleRulerPowerAndRestart(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	st, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	// 1. Main window LockStageAspect=false initially -> detached frames inherit false (free resize).
	if _, err := st.UpdatePreferences(func(pr *account.Preferences) {
		pr.LockStageAspect = false
		pr.RulerEnabled = false
		pr.PowerTableEnabled = false
		pr.DetachedPowerInherit = true
	}); err != nil {
		t.Fatal(err)
	}
	m := &Manager{store: st}
	v1 := SessionView{ID: "nm-s1", AccountID: "nm-a1", Stage: "online", Detached: true}
	v2 := SessionView{ID: "nm-s2", AccountID: "nm-a2", Stage: "online", Detached: true}
	m.sessions = []*managedSession{{view: v1}, {view: v2}}
	w := &Window{mgr: m, nativeTheme: theme.DefaultLightNative()}
	defer w.destroyFramesOnUI()

	g1, err := w.createFrame(v1, st.Preferences())
	if err != nil {
		t.Fatal(err)
	}
	g2, err := w.createFrame(v2, st.Preferences())
	if err != nil {
		t.Fatal(err)
	}
	if g1.noMargin || g1.frame.noMargin || g1.frame.title.noMargin || g1.frame.showNoMargin() {
		t.Fatal("g1 should inherit LockStageAspect=false initially")
	}
	if g2.noMargin || g2.frame.showNoMargin() {
		t.Fatal("g2 should inherit LockStageAspect=false initially")
	}

	// Distort g1 to an arbitrary non-5:3 outer size while in free mode -> allowed with whitespace.
	dpi := getDPI(g1.frame.hwnd)
	procSetWindowPos.Call(g1.frame.hwnd, 0, 100, 80, uintptr(scaleDIP(920, dpi)), uintptr(scaleDIP(740, dpi)), swpNoZOrder|swpNoActivate)
	var freeRC rect
	procGetWindowRect.Call(g1.frame.hwnd, uintptr(unsafe.Pointer(&freeRC)))
	if int(freeRC.Right-freeRC.Left) != scaleDIP(920, dpi) || int(freeRC.Bottom-freeRC.Top) != scaleDIP(740, dpi) {
		t.Fatalf("free mode unexpectedly snapped window: %+v", freeRC)
	}

	// 2. Toggle nomargin ON for g1 only -> snaps immediately to 0px margin without mutating global prefs or g2.
	w.detachedActionOnUI(v1.ID, "nomargin")
	if !g1.noMargin || !g1.frame.noMargin || !g1.frame.title.noMargin || !g1.frame.showNoMargin() {
		t.Fatal("g1 nomargin did not activate")
	}
	if g2.noMargin || g2.frame.showNoMargin() {
		t.Fatal("toggling g1 nomargin leaked to sibling g2")
	}
	if st.Preferences().LockStageAspect {
		t.Fatal("toggling per-window detached nomargin mutated global LockStageAspect preference")
	}
	var snappedRC rect
	procGetWindowRect.Call(g1.frame.hwnd, uintptr(unsafe.Pointer(&snappedRC)))
	stageW0, stageH0 := assertDetachedZeroMargin(t, "after nomargin ON", int(snappedRC.Right-snappedRC.Left), int(snappedRC.Bottom-snappedRC.Top), dpi, g1.frame.dockDIP, g1.frame.showRuler())

	// 3. Toggling ruler and power dock while nomargin is ON preserves exact 5:3 stage size and 0px margins.
	w.detachedActionOnUI(v1.ID, "ruler")
	var afterRuler rect
	procGetWindowRect.Call(g1.frame.hwnd, uintptr(unsafe.Pointer(&afterRuler)))
	rw, rh := assertDetachedZeroMargin(t, "nomargin+ruler", int(afterRuler.Right-afterRuler.Left), int(afterRuler.Bottom-afterRuler.Top), dpi, g1.frame.dockDIP, g1.frame.showRuler())
	if rw != stageW0 || rh != stageH0 {
		t.Fatalf("ruler toggle changed locked stage size: got %dx%d want %dx%d", rw, rh, stageW0, stageH0)
	}

	w.detachedActionOnUI(v1.ID, "power")
	var afterPower rect
	procGetWindowRect.Call(g1.frame.hwnd, uintptr(unsafe.Pointer(&afterPower)))
	pw, ph := assertDetachedZeroMargin(t, "nomargin+ruler+power", int(afterPower.Right-afterPower.Left), int(afterPower.Bottom-afterPower.Top), dpi, g1.frame.dockDIP, g1.frame.showRuler())
	if pw != stageW0 || ph != stageH0 {
		t.Fatalf("power toggle changed locked stage size: got %dx%d want %dx%d", pw, ph, stageW0, stageH0)
	}

	// External SetWindowPos to an arbitrary non-5:3 size auto-snaps back to 0px margin via WM_SIZE.
	procSetWindowPos.Call(g1.frame.hwnd, 0, 100, 80, uintptr(scaleDIP(890, dpi)), uintptr(scaleDIP(780, dpi)), swpNoZOrder|swpNoActivate)
	var afterExt rect
	procGetWindowRect.Call(g1.frame.hwnd, uintptr(unsafe.Pointer(&afterExt)))
	assertDetachedZeroMargin(t, "external SetWindowPos auto-snap", int(afterExt.Right-afterExt.Left), int(afterExt.Bottom-afterExt.Top), dpi, g1.frame.dockDIP, g1.frame.showRuler())

	// WM_SIZING message on live HWND constrains proposed rect in-place and returns TRUE (1).
	prop := rect{100, 80, int32(100 + scaleDIP(777, dpi)), int32(80 + scaleDIP(666, dpi))}
	ret, _, _ := procSendMessageW.Call(g1.frame.hwnd, wmSizing, wmszBottomRight, uintptr(unsafe.Pointer(&prop)))
	if ret != 1 {
		t.Fatalf("WM_SIZING returned %d, want 1", ret)
	}
	assertDetachedZeroMargin(t, "live WM_SIZING", int(prop.Right-prop.Left), int(prop.Bottom-prop.Top), dpi, g1.frame.dockDIP, g1.frame.showRuler())

	// 4. Enable global LockStageAspect=true (+ PowerTableEnabled=true):
	//    - reconcileFramesOnUI must NOT overwrite open g2's independent noMargin=false;
	//    - newly created g3 MUST inherit noMargin=true and preserve 1000 DIP stage width with 0px margin even with inherited power dock!
	if _, err := st.UpdatePreferences(func(pr *account.Preferences) {
		pr.LockStageAspect = true
		pr.PowerTableEnabled = true
		pr.DetachedPowerInherit = true
	}); err != nil {
		t.Fatal(err)
	}
	w.reconcileFramesOnUI()
	if !g1.noMargin || g2.noMargin {
		t.Fatalf("reconcile overwrote per-window noMargin state: g1=%v g2=%v", g1.noMargin, g2.noMargin)
	}

	v3 := SessionView{ID: "nm-s3", AccountID: "nm-a3", Stage: "online", Detached: true}
	m.sessions = append(m.sessions, &managedSession{view: v3})
	g3, err := w.createFrame(v3, st.Preferences())
	if err != nil {
		t.Fatal(err)
	}
	if !g3.noMargin || !g3.frame.showNoMargin() || !g3.powerOn {
		t.Fatalf("g3 did not inherit LockStageAspect=true and powerOn=true: noMargin=%v powerOn=%v", g3.noMargin, g3.powerOn)
	}
	var g3RC rect
	procGetWindowRect.Call(g3.frame.hwnd, uintptr(unsafe.Pointer(&g3RC)))
	g3StageW, _ := assertDetachedZeroMargin(t, "inherited nomargin+power pop-out", int(g3RC.Right-g3RC.Left), int(g3RC.Bottom-g3RC.Top), dpi, g3.frame.dockDIP, g3.frame.showRuler())
	mi, ok := detachedMonitorInfo(g3.frame.hwnd)
	if ok && int(mi.RcWork.Right-mi.RcWork.Left) >= scaleDIP(1200, dpi) && int(mi.RcWork.Bottom-mi.RcWork.Top) >= scaleDIP(800, dpi) {
		if g3StageW != scaleDIP(1000, dpi) {
			t.Fatalf("inherited power dock squeezed initial 1000 DIP stage: got %d want %d", g3StageW, scaleDIP(1000, dpi))
		}
	}

	// 5. Worker restart preserves per-window noMargin even when global LockStageAspect differs.
	if _, err := st.UpdatePreferences(func(pr *account.Preferences) { pr.LockStageAspect = false }); err != nil {
		t.Fatal(err)
	}
	w.restartingFrames.Store(v1.AccountID, &frameRestart{oldID: v1.ID})
	w.retireFrame(g1)
	v1Next := v1
	v1Next.ID = "nm-s1-next"
	g1Next, err := w.createFrame(v1Next, st.Preferences())
	if err != nil {
		t.Fatal(err)
	}
	if !g1Next.noMargin || !g1Next.frame.showNoMargin() || !g1Next.rulerOn || !g1Next.powerOn {
		t.Fatalf("restart lost per-window noMargin/ruler/power state: noMargin=%v ruler=%v power=%v", g1Next.noMargin, g1Next.rulerOn, g1Next.powerOn)
	}
}
