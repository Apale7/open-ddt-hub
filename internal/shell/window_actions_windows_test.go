//go:build windows

package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/worker"
)

func TestWindowActionsTwoPresentationTargets(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.UpdatePreferences(func(p *account.Preferences) { p.AudioFollow = true; p.GlobalMute = false })
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{store: store, activeSessionID: "B"}
	for _, id := range []string{"A", "B", "C", "D"} {
		fc, e := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDT_WindowTest_%d_%d_%s", os.Getpid(), time.Now().UnixNano(), id))
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(fc.Close)
		m.sessions = append(m.sessions, &managedSession{shm: fc, view: SessionView{ID: id, AccountID: "acc" + id, Stage: "online"}, speedTarget: 3})
	}
	main := StageLayoutInfo{MainHWND: 100, HostVisible: true, StageX: 200, StageY: 100, StageW: 1000, StageH: 600}
	m.SyncStageLayout(main)
	m.syncActiveAndAudioLocked(false, true, false)
	popup := StageLayoutInfo{MainHWND: 200, HostVisible: true, StageX: 20, StageY: 40, StageW: 800, StageH: 480}
	second := popup
	second.MainHWND = 300
	second.StageX = 850
	m.changeWindowOwners(map[string]StageLayoutInfo{"B": popup, "D": second}, true, main, "")
	check := func(stage, focus string) {
		t.Helper()
		if id := m.DockedSessionID(); id != stage || m.activeSessionID != focus {
			t.Fatalf("stage %s focus %s, want %s %s", id, m.activeSessionID, stage, focus)
		}
		for _, ms := range m.sessions {
			if ms.shm.IsActive() != (ms.view.Detached || ms.view.ID == stage) {
				t.Fatalf("wrong presentation flag for %s", ms.view.ID)
			}
			if ms.shm.IsMuted() != (ms.view.ID != focus) {
				t.Fatalf("audio follow for %s", ms.view.ID)
			}
			if ms.shm.HoldVisible() {
				t.Fatalf("stale transition on %s", ms.view.ID)
			}
		}
	}
	check("C", "B")
	m.observeWindowFocus("D")
	check("C", "D")
	m.observeWindowFocus("A") // hidden main sibling cannot take focus
	check("C", "D")
	main.HostVisible = false
	m.SyncStageLayout(main)
	for _, v := range m.sessions {
		own, vis, x, y, width, height := v.shm.StageLayout()
		want := main
		switch v.view.ID {
		case "B":
			want = popup
		case "D":
			want = second
		}
		if own != want.MainHWND || vis != want.HostVisible || x != want.StageX || y != want.StageY || width != want.StageW || height != want.StageH {
			t.Fatalf("stage overwritten %s %v %v", v.view.ID, own, vis)
		}
	}
	// Before accepting the speed disclaimer, detached speed toggle stays blocked in headless mode.
	m.toggleLocalSpeed("D", 10)
	if m.sessions[3].shm.SpeedCenti() == 1000 {
		t.Fatal("local speed enabled before disclaimer acceptance")
	}
	if _, err := m.SetSpeedDisclaimerAccepted(true); err != nil {
		t.Fatal(err)
	}
	m.toggleLocalSpeed("D", 10)
	if m.sessions[3].shm.SpeedCenti() != 1000 || m.sessions[1].shm.SpeedCenti() == 1000 {
		t.Fatal("local speed escaped popup")
	}
	m.changeWindowOwners(map[string]StageLayoutInfo{"A": second, "C": popup}, true, main, "")
	check("", "D")
	if m.ActiveBackdropInfo().HasActive || m.ActiveFrameChannel() != nil {
		t.Fatal("all detached but still occupying stage")
	}
	main.HostVisible = true
	m.changeWindowOwners(map[string]StageLayoutInfo{"B": {}}, false, main, "B")
	check("B", "B")
	if m.ActiveFrameChannel() != m.sessions[1].shm {
		t.Fatal("dock did not reuse worker")
	}
	m.observeWindowFocus("D")
	check("B", "D")
	m.observeWindowFocus("B")
	check("B", "B")
	if h, vis, _, _, _, _ := m.sessions[1].shm.StageLayout(); h != main.MainHWND || !vis {
		t.Fatal("main layout not restored")
	}
}

func TestWindowActionsNeverLaunchAndRespectOrder(t *testing.T) {
	views := []SessionView{{AccountID: "b", Detached: true}, {AccountID: "a"}, {AccountID: "c", Detached: true}}
	ids := []string{"offline", "c", "b", "a", "b"}
	got := selectedWindows(views, ids, true)
	if len(got) != 2 || got[0].AccountID != "c" || got[1].AccountID != "b" {
		t.Fatal(got)
	}
	if len(selectedWindows(views, ids, false)) != 3 {
		t.Fatal("duplicate session or login")
	}
	if got := skippedAccounts(ids, len(got)); got != 2 {
		t.Fatalf("want one offline and one already docked, got %d", got)
	}
}

func TestWindowActionsDockFocus(t *testing.T) {
	views := []SessionView{{ID: "first"}, {ID: "focused", Active: true}, {ID: "last"}}
	if got := preferredDockFocus(views); got != "focused" {
		t.Fatalf("dock should preserve the currently operated account, got %q", got)
	}
	if got := preferredDockFocus(views[2:]); got != "last" {
		t.Fatalf("fallback should use first selected account, got %q", got)
	}
}

func TestWindowActionsHiddenMinimizedPlacement(t *testing.T) {
	// Never show a test window or change the user's foreground app.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const wsMinimize = 0x20000000
	class, _ := syscall.UTF16PtrFromString("STATIC")
	hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(class)), 0,
		wsOverlappedWindow|wsMinimize, 125, 132, 496, 322, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatalf("hidden minimized window: %v", err)
	}
	defer procDestroyWindow.Call(hwnd)
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic == 0 {
		t.Fatal("expected minimized test frame")
	}
	g := &gameWindow{frame: &detachedFrame{hwnd: hwnd}, view: SessionView{AccountID: "account-a"}}
	pos := capturePlacement(g)
	dpi := getDPI(hwnd)
	if pos.AccountID != "account-a" || pos.W != unscaleDIP(496, dpi) || pos.H != unscaleDIP(322, dpi) || pos.X < -5000 || pos.Y < -5000 {
		t.Fatalf("did not capture a real restore position: %+v", pos)
	}
	if visible, _, _ := procIsWindowVisible.Call(hwnd); visible != 0 {
		t.Fatal("capture showed hidden frame")
	}
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic == 0 {
		t.Fatal("capture restored minimized frame")
	}
	g.frame.hwnd = 0
	if got := capturePlacement(g); got.AccountID != "" {
		t.Fatalf("unreadable frame yielded a placement: %+v", got)
	}
}

func TestWindowActionsSkipUnplacedOrUnreadableWithoutCreatingFrames(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	a, err := store.CreateAccount(store.Snapshot().Groups[0].ID, "fixture", "sample", "")
	if err != nil {
		t.Fatal(err)
	}
	team, err := store.SaveTeam("", "测试", []string{a.ID})
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{store: store, sessions: []*managedSession{{view: SessionView{ID: "test", AccountID: a.ID, Detached: true}}}}
	w := &Window{mgr: m}
	req := windowRequest{TeamID: team.ID, AccountIDs: team.AccountIDs, Action: "restore"}
	if n, err := w.applyWindowActionOnUI(req); n != 0 || err != nil || len(w.frames) != 0 {
		t.Fatalf("restore with no placement: n=%d err=%v", n, err)
	}
	saved := account.Placement{AccountID: a.ID, W: 800, H: 480, X: 90, Y: 92, Z: 1}
	if err := store.SaveTeamLayout(team.ID, "custom", []account.Placement{saved}); err != nil {
		t.Fatal(err)
	}
	req.Action = "save"
	for _, frames := range []map[string]*gameWindow{nil, {"test": {frame: &detachedFrame{}, view: m.sessions[0].view}}} {
		w.frames = frames
		if n, err := w.applyWindowActionOnUI(req); n != 0 || err != nil || store.Teams()[0].Placements[0] != saved {
			t.Fatalf("save lost slot: n=%d err=%v", n, err)
		}
	}
}

func TestWindowActionsWorkspaceOffsets(t *testing.T) {
	mi := monitorInfo{RcMonitor: rect{-1920, -150, 0, 930}, RcWork: rect{-1872, -118, 0, 930}}
	r := normalScreenRect(rect{-1918, -139, -918, 461}, mi)
	if r != (rect{-1870, -107, -870, 493}) {
		t.Fatalf("taskbar offset on left/top monitor: %+v", r)
	}
}

func TestWindowActionsCursorDropAndScale(t *testing.T) {
	area := rect{-3840, -720, 0, 1344}
	pt := point{-2680, -250}
	f := &detachedFrame{}
	size := sizeAtDPI(rect{125, 92, 1129, 718}, 96, 192)
	if size.Right != 2008 || size.Bottom != 1252 {
		t.Fatalf("unexpected scaled size: %+v", size)
	}
	got := cursorPlacement(f, area, size, 192, pt)
	if got.Right-got.Left != 2008 || got.Bottom-got.Top != 1252 || got.Top != pt.Y-24 {
		t.Fatalf("cursor drop size/y: %+v", got)
	}
	for _, b := range f.buttons(int(got.Right-got.Left), 192, false) {
		if int(pt.X-got.Left) >= b.x {
			t.Fatal("dropped on a title button")
		}
	}
	for _, p := range []point{{-3840, -720}, {-1, 1343}, {1, 1400}, {-4100, -1280}} {
		r := cursorPlacement(f, area, size, 192, p)
		if r.Left < area.Left || r.Top < area.Top || r.Right > area.Right || r.Bottom > area.Bottom {
			t.Fatalf("drop near monitor edge escaped work area: %+v, %+v", p, r)
		}
	}
}

func TestWindowArrangementWithMixedDocks(t *testing.T) {
	for _, dpi := range []uint32{96, 120, 144, 168, 192} {
		area := rect{0, 0, int32(scaleDIP(1920, dpi)), int32(scaleDIP(1032, dpi))}
		for _, dock := range []int{72, 184, 300} {
			var prev []rect
			for i := 0; i < 4; i++ {
				d := 0
				if i%2 == 0 {
					d = dock
				}
				r := arrangeGameWithDock(area, rect{}, dpi, 4, i, false, dock, d)
				w, h := int(r.Right-r.Left), int(r.Bottom-r.Top)
				dockRect := detachedDockRect(w, h, dpi, d)
				gameW := w - 2*scaleDIP(detachedEdgeDIP, dpi)
				gameH := h - int(dockRect.Bottom-dockRect.Top) - scaleDIP(detachedCaptionDIP, dpi) - scaleDIP(detachedEdgeDIP, dpi)
				if gameW*3 != gameH*5 {
					t.Fatalf("dock %d @%d game area not 5:3: %d x %d", d, dpi, gameW, gameH)
				}
				for _, other := range prev {
					if r.Left < other.Right && r.Right > other.Left && r.Top < other.Bottom && r.Bottom > other.Top {
						t.Fatalf("mixed dock tiles overlap: %v / %v", r, other)
					}
				}
				prev = append(prev, r)
			}
		}
	}
}

func TestWindowArrangementAcrossDPI(t *testing.T) {
	for _, dpi := range []uint32{96, 120, 144, 168, 192} {
		w, h := int32(scaleDIP(1920, dpi)), int32(scaleDIP(1032, dpi))
		area := rect{-w, -52, 0, h - 52}
		current := rect{0, 0, int32(scaleDIP(670, dpi)), int32(scaleDIP(420, dpi))}
		expectedW, expectedH := detachedPresetSize(area, dpi, 1000, 0)
		var tiles []rect
		for i := 0; i < 4; i++ {
			c := arrangeGame(area, current, dpi, 4, i, true)
			if (i%2 == 0 && c.Left != area.Left) || (i%2 == 1 && c.Right != area.Right) || (i < 2 && c.Top != area.Top) || (i >= 2 && c.Bottom != area.Bottom) || int(c.Right-c.Left) != expectedW || int(c.Bottom-c.Top) != expectedH {
				t.Fatalf("corner %d @%d: %+v", i, dpi, c)
			}
			r := arrangeGame(area, current, dpi, 4, i, false)
			if r.Left < area.Left || r.Right > area.Right || r.Top < area.Top || r.Bottom > area.Bottom {
				t.Fatal(r)
			}
			for _, q := range tiles {
				if r.Left < q.Right && r.Right > q.Left && r.Top < q.Bottom && r.Bottom > q.Top {
					t.Fatalf("tiles overlap %v %v", r, q)
				}
			}
			tiles = append(tiles, r)
			game := detachedGameRect(int(r.Right-r.Left), int(r.Bottom-r.Top), dpi)
			if (game.Right-game.Left)*3 != (game.Bottom-game.Top)*5 {
				t.Fatal("ratio")
			}
		}
		saved := account.Placement{X: 9999, Y: -123, W: 1004, H: 626}
		restored := clampPlacement(area, saved, dpi)
		if restored.Right != area.Right || restored.Top != area.Top {
			t.Fatal("placement out of work area", restored)
		}
	}
}

func TestWindowActionsDetachActiveTransfersVisibleStageWithoutFocusSteal(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	cls, _ := syscall.UTF16PtrFromString("STATIC")
	offX, offY := int32(-15000), int32(-15000)
	mainHWND, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), 0,
		wsOverlappedWindow, uintptr(offX), uintptr(offY), 800, 600, 0, 0, 0, 0)
	if mainHWND == 0 {
		t.Fatalf("create test main window: %v", err)
	}
	defer procDestroyWindow.Call(mainHWND)
	procShowWindow.Call(mainHWND, swShowNoActivate)

	m := &Manager{store: store, activeSessionID: "A", dockedSessionID: "A"}
	for _, id := range []string{"A", "B"} {
		fc, e := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDT_DetachActiveTest_%d_%d_%s", os.Getpid(), time.Now().UnixNano(), id))
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(fc.Close)
		m.sessions = append(m.sessions, &managedSession{
			shm:  fc,
			view: SessionView{ID: id, AccountID: "acc-" + id, Stage: "online", Active: id == "A"},
		})
	}
	mainStage := StageLayoutInfo{MainHWND: mainHWND, HostVisible: true, StageX: 220, StageY: 60, StageW: 1000, StageH: 600}
	m.SyncStageLayout(mainStage)
	m.syncActiveAndAudioLocked(false, false, false)

	w := &Window{mainHWND: mainHWND, mgr: m, focusGen: 7}
	defer w.destroyFramesOnUI()

	// Move newly detached frame offscreen via drop so we never disturb the desktop.
	offPt := point{X: -15000, Y: -15000}
	n, err := w.applyWindowActionOnUI(windowRequest{
		Action:     "detach",
		AccountIDs: []string{"acc-A"},
		drop:       &offPt,
	})
	if err != nil || n != 1 {
		t.Fatalf("detach active failed: n=%d err=%v", n, err)
	}
	g := w.frames["A"]
	if g == nil || g.frame == nil || g.frame.hwnd == 0 {
		t.Fatal("detached frame for active session not created")
	}
	// Stale main-stage focus retry timers must be invalidated.
	if w.focusGen <= 7 {
		t.Fatalf("focusGen not bumped on detach: got %d", w.focusGen)
	}
	// Worker A must transition directly to the visible detached frame (never HostVisible=false).
	own, vis, _, _, sw, sh := m.sessions[0].shm.StageLayout()
	if own != g.frame.hwnd || !vis || sw <= 0 || sh <= 0 || sw*3 != sh*5 {
		t.Fatalf("detached worker stage invalid: own=%#x (want %#x) vis=%v size=%dx%d", own, g.frame.hwnd, vis, sw, sh)
	}
	// Active focus remains on the newly detached account while B fills the main stage.
	if m.activeSessionID != "A" || m.DockedSessionID() != "B" {
		t.Fatalf("active=%q docked=%q, want A / B", m.activeSessionID, m.DockedSessionID())
	}
	if ch := m.ActiveFrameChannel(); ch != nil {
		t.Fatalf("detached active session must not expose a docked ActiveFrameChannel: %v", ch)
	}
	if !m.sessions[1].shm.IsActive() {
		t.Fatal("remaining docked session B should be visible on main stage")
	}
	// Detached frame must sit strictly above mainHWND in desktop Z-order.
	ranks := frameRanks([]*gameWindow{g, {frame: &detachedFrame{hwnd: mainHWND}}})
	if ranks[g.frame.hwnd] >= ranks[mainHWND] {
		t.Fatalf("detached frame fell behind main window: frameRank=%d mainRank=%d", ranks[g.frame.hwnd], ranks[mainHWND])
	}
}

func TestWindowArrangementWithMixedDocksAndRuler(t *testing.T) {
	for _, dpi := range []uint32{96, 120, 144, 168, 192} {
		area := rect{0, 0, int32(scaleDIP(1920, dpi)), int32(scaleDIP(1032, dpi))}
		for _, dock := range []int{0, 112} {
			var prev []rect
			for i := 0; i < 4; i++ {
				rulerOn := i%2 == 0
				d := 0
				if i >= 2 {
					d = dock
				}
				r := arrangeGameWithDockAndRuler(area, rect{}, dpi, 4, i, false, dock, d, true, rulerOn)
				w, h := int(r.Right-r.Left), int(r.Bottom-r.Top)
				dockRC := detachedDockRect(w, h, dpi, d)
				gameRC, rulerRC, hasRuler := detachedStageAndRulerRect(w, h, dpi, d, rulerOn)
				if hasRuler != rulerOn {
					t.Fatalf("tile %d @%d hasRuler=%v want %v", i, dpi, hasRuler, rulerOn)
				}
				gw, gh := int(gameRC.Right-gameRC.Left), int(gameRC.Bottom-gameRC.Top)
				if gw <= 0 || gw*3 != gh*5 {
					t.Fatalf("tile %d @%d game not 5:3: %dx%d", i, dpi, gw, gh)
				}
				if hasRuler {
					if rulerRC.Left != gameRC.Left || rulerRC.Right != gameRC.Right || rulerRC.Top != gameRC.Bottom {
						t.Fatalf("tile %d @%d ruler misaligned: game=%+v ruler=%+v", i, dpi, gameRC, rulerRC)
					}
					if d > 0 && rulerRC.Bottom > dockRC.Top {
						t.Fatalf("tile %d @%d ruler overlaps dock: ruler=%+v dock=%+v", i, dpi, rulerRC, dockRC)
					}
				}
				for _, other := range prev {
					if r.Left < other.Right && r.Right > other.Left && r.Top < other.Bottom && r.Bottom > other.Top {
						t.Fatalf("mixed ruler/dock tiles overlap: %v / %v", r, other)
					}
				}
				prev = append(prev, r)
			}
		}
	}
}
