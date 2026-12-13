//go:build windows

package shell

import (
	"testing"

	"ddt-hub/internal/account"
)

// Exercise the cross-process metadata contract entirely in memory. No HWNDs,
// capture sessions, native input or desktop changes are needed.
func TestCanvasPlacementIndependentOfDetachedTarget(t *testing.T) {
	main := StageLayoutInfo{MainHWND: 1, HostVisible: true, MainLeft: 40, MainTop: 80, MainRight: 1440, MainBottom: 880, StageX: 280, StageY: 100, StageW: 1000, StageH: 600}
	game := StageLayoutInfo{MainHWND: 2, HostVisible: true, MainLeft: -1800, MainTop: 50, MainRight: -796, MainBottom: 676, StageX: -1798, StageY: 74, StageW: 1000, StageH: 600}
	detached := &managedSession{view: SessionView{ID: "game", Detached: true}, detachedLayout: game}
	m := &Manager{sessions: []*managedSession{detached, {view: SessionView{ID: "docked"}}}, activeSessionID: "game", lastStageLayout: main}
	ch := &liveCanvasChannel{hdr: &liveCanvasHeader{}}
	prefs := account.Preferences{LiveCaptureEnabled: true, LiveCaptureCursor: true}
	check := func(visible, track bool, target StageLayoutInfo) {
		t.Helper()
		layout, width, height, dark, cursor, hasTarget, locked, status := m.buildLiveCanvasSnapshot(prefs)
		ch.SetLayoutAndOptions(layout.MainHWND, layout.HostVisible, layout.MainLeft, layout.MainTop, layout.MainRight, layout.MainBottom,
			layout.StageX, layout.StageY, layout.StageX+layout.StageW, layout.StageY+layout.StageH, width, height, dark, cursor, hasTarget, locked, status)
		h := ch.hdr
		if h.MainHWND != uint64(main.MainHWND) || (h.MainVisible != 0) != visible || h.MainLeft != main.MainLeft || h.MainTop != main.MainTop || h.MainRight != main.MainRight || h.MainBottom != main.MainBottom {
			t.Fatalf("canvas followed the wrong window: %+v", layout)
		}
		if !hasTarget || locked != (m.liveCaptureLockedSessionID != "") {
			t.Fatal("capture target changed while parking the canvas")
		}
		stage, on := h.cursorStage()
		if on != track || (track && stage != (rect{target.StageX, target.StageY, target.StageX + target.StageW, target.StageY + target.StageH})) {
			t.Fatalf("cursor stage=%+v enabled=%v, expected %+v enabled=%v", stage, on, target, track)
		}
	}
	check(true, true, game)
	m.lastStageLayout.HostVisible = false
	check(false, true, game)
	m.liveCaptureLockedSessionID = "game"
	check(false, true, game)
	m.activeSessionID = "docked"
	check(false, false, game)
	m.activeSessionID = "game"
	m.lastStageLayout.HostVisible = true
	detached.detachedLayout.HostVisible = false
	check(true, false, game)
	detached.detachedLayout = StageLayoutInfo{}
	check(true, false, game)
	m.liveCaptureLockedSessionID = ""
	m.activeSessionID = "docked"
	check(true, true, main)
	m.lastStageLayout.HostVisible = false
	check(false, false, main)
}

func TestPassiveHelpersRejectMouseActivation(t *testing.T) {
	if wsExPassiveAppWindow&wsExNoActivateShell == 0 || wsExPassiveAppWindow&wsExAppWindowLC == 0 {
		t.Fatal("helper windows need explicit shell discovery and no implicit activation")
	}
	if liveCanvasWndProc(0, wmMouseActivate, 0, 0) != maNoActivate {
		t.Fatal("canvas accepted mouse activation")
	}
	// Use a synthetic handle; WM_MOUSEACTIVATE must return without entering Win32.
	h := ^uintptr(0)
	taskbarProxies.Store(h, &taskGroup{bar: &gameTaskbar{owner: &Window{}}})
	defer taskbarProxies.Delete(h)
	if taskGroupProc(h, wmMouseActivate, 0, 0) != maNoActivate {
		t.Fatal("taskbar proxy accepted mouse activation")
	}
}
