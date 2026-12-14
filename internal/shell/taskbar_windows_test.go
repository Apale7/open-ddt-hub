//go:build windows

package shell

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/theme"
	"golang.org/x/sys/windows"
)

func checkTaskbarIdentity(t *testing.T, hwnd uintptr, id string) {
	t.Helper()
	var store uintptr
	hr, _, _ := taskbarGetStore.Call(hwnd, uintptr(unsafe.Pointer(&taskbarStoreIID)), uintptr(unsafe.Pointer(&store)))
	if !wgcHRSucceeded(hr) || store == 0 {
		t.Fatalf("property store hwnd=%x hr=%x", hwnd, hr)
	}
	defer wgcRelease(store)
	key := struct {
		fmtid comGUID
		pid   uint32
	}{taskbarAppModel, 5}
	var v struct {
		vt    uint16
		_     [3]uint16
		text  *uint16
		extra uintptr
	}
	hr = wgcComCall(store, 5, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&v)))
	if !wgcHRSucceeded(hr) {
		t.Fatalf("GetValue hwnd=%x hr=%x", hwnd, hr)
	}
	defer modOle32.NewProc("PropVariantClear").Call(uintptr(unsafe.Pointer(&v)))
	if v.vt != 31 || v.text == nil || windows.UTF16PtrToString(v.text) != taskbarIdentity(id) {
		t.Fatalf("window %x AppUserModelID mismatch: got vt=%d, want %q", hwnd, v.vt, taskbarIdentity(id))
	}
}

func TestFrameTaskbarGroupsExclusiveOwnership(t *testing.T) {
	views := []SessionView{
		{ID: "A", AccountID: "a", TeamID: "second", Detached: true, Active: true},
		{ID: "B", AccountID: "b", TeamID: "first", Detached: true},
		{ID: "C", AccountID: "c", TeamID: "second", Detached: true},
		{ID: "D", AccountID: "d", Detached: true},
		{ID: "E", AccountID: "e", TeamID: "first"},
	}
	teams := []account.Team{
		{ID: "first", Name: "一队", AccountIDs: []string{"a", "b", "d", "e"}},
		{ID: "second", Name: "二队", AccountIDs: []string{"c", "a"}},
	}
	groups := frameTaskbarGroups(views, teams)
	if len(groups) != 4 {
		t.Fatalf("expected 4 detached groups, got %+v", groups)
	}
	if groups["A"] != (frameTaskbarGroup{id: "second", number: 2}) ||
		groups["B"] != (frameTaskbarGroup{id: "first", number: 1}) ||
		groups["C"] != (frameTaskbarGroup{id: "second", number: 2}) ||
		groups["D"] != (frameTaskbarGroup{id: "", number: 0}) {
		t.Fatalf("unexpected group assignment: %+v", groups)
	}
	if _, docked := groups["E"]; docked {
		t.Fatal("docked session should not receive a detached taskbar group")
	}

	views[0].TeamID = "first"
	views[2].Detached = false
	groups = frameTaskbarGroups(views, teams)
	if len(groups) != 3 || groups["A"] != (frameTaskbarGroup{id: "first", number: 1}) {
		t.Fatalf("team transfer failed: %+v", groups)
	}
	if taskbarIdentity("first") == taskbarIdentity("second") || taskbarIdentity("first") == taskbarIdentity("") {
		t.Fatal("duplicate taskbar identity")
	}
}

func TestDetachedFrameAltTabEligibleAndNativeGrouping(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	procOleInitialize.Call(0)
	defer procOleUninitialize.Call()

	path := filepath.Join(t.TempDir(), "store.json")
	if err := os.WriteFile(path, []byte(`{"version":4,"default_groups_seeded":true,"seeded_channels":["7road_classic"],"groups":[{"id":"s1","channel":"7road_classic","server_key":"classic_4"}],"accounts":[{"id":"a","group_id":"s1","username":"alpha"},{"id":"b","group_id":"s1","username":"bravo"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := account.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.SaveTeam("", "一队", []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.SaveTeam("", "二队", []string{"a"})
	if err != nil {
		t.Fatal(err)
	}

	m := &Manager{store: store}
	w := &Window{mgr: m, nativeTheme: theme.DefaultLightNative()}
	defer func() {
		w.closingMain = true
		w.destroyFramesOnUI()
	}()

	for _, id := range []string{"a", "b"} {
		v := SessionView{ID: id, AccountID: id, Remark: "角色" + id, TeamID: first.ID, Detached: true, Stage: "online"}
		m.sessions = append(m.sessions, &managedSession{view: v})
		g, e := w.createFrame(v, store.Preferences())
		if e != nil {
			t.Fatal(e)
		}
		ex, _, _ := procGetWindowLongW.Call(g.frame.hwnd, gwlExStyle)
		if ex&wsExToolWindowShell != 0 {
			t.Fatalf("detached frame %s must not set WS_EX_TOOLWINDOW (blocks Alt+Tab): ex=%#x", id, ex)
		}
		if ex&wsExNoActivateShell != 0 {
			t.Fatalf("detached frame %s must not set WS_EX_NOACTIVATE: ex=%#x", id, ex)
		}
		if owner, _, _ := procGetWindowShell.Call(g.frame.hwnd, gwOwnerShell); owner != 0 {
			t.Fatalf("detached frame %s must be an unowned top-level window for Alt+Tab: owner=%#x", id, owner)
		}
		checkTaskbarIdentity(t, g.frame.hwnd, first.ID)
		if g.frame.taskbarNumber != 1 || g.frame.taskbarIcons[0] == 0 || g.frame.taskbarIcons[1] == 0 {
			t.Fatalf("expected team #1 icons assigned before first show: num=%d icons=%v", g.frame.taskbarNumber, g.frame.taskbarIcons)
		}
	}

	// Move account "a" to team #2, then ungrouped, then back to team #1.
	m.sessions[0].view.TeamID = second.ID
	w.reconcileFramesOnUI()
	checkTaskbarIdentity(t, w.frames["a"].frame.hwnd, second.ID)
	checkTaskbarIdentity(t, w.frames["b"].frame.hwnd, first.ID)
	if w.frames["a"].frame.taskbarNumber != 2 || w.frames["b"].frame.taskbarNumber != 1 {
		t.Fatalf("unexpected badge numbers after team transfer: a=%d b=%d", w.frames["a"].frame.taskbarNumber, w.frames["b"].frame.taskbarNumber)
	}

	w.refreshDetachedTaskbarOnUI()
	checkTaskbarIdentity(t, w.frames["a"].frame.hwnd, second.ID)

	m.sessions[0].view.TeamID = ""
	w.reconcileFramesOnUI()
	checkTaskbarIdentity(t, w.frames["a"].frame.hwnd, "")
	if w.frames["a"].frame.taskbarNumber != 0 {
		t.Fatalf("expected ungrouped badge number 0, got %d", w.frames["a"].frame.taskbarNumber)
	}

	m.sessions[0].view.TeamID = first.ID
	w.reconcileFramesOnUI()
	checkTaskbarIdentity(t, w.frames["a"].frame.hwnd, first.ID)
	if w.frames["a"].frame.taskbarNumber != 1 {
		t.Fatalf("expected team #1 badge number after moving back, got %d", w.frames["a"].frame.taskbarNumber)
	}
}
