//go:build windows

package shell

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/theme"
	"ddt-hub/internal/worker"
	"golang.org/x/sys/windows"
)

// S_OK from RegisterTab does not guarantee that Explorer grouped this HWND.
// Read back the shell property from each window, including the OCX process.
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
		t.Fatalf("window %x does not share the button's AppUserModelID", hwnd)
	}
}

func TestTaskbarPlansExclusiveOwnership(t *testing.T) {
	views := []SessionView{
		{ID: "A", AccountID: "a", TeamID: "second", Detached: true, Active: true},
		{ID: "B", AccountID: "b", TeamID: "first", Detached: true},
		{ID: "C", AccountID: "c", TeamID: "second", Detached: true},
		{ID: "D", AccountID: "d", Detached: true},
		{ID: "E", AccountID: "e", TeamID: "first"},
	}
	frames := map[string]*gameWindow{}
	for i, v := range views {
		frames[v.ID] = &gameWindow{frame: &detachedFrame{hwnd: uintptr(i + 1)}}
	}
	frames["A"].previewHost = 123
	teams := []account.Team{{ID: "first", Name: "一队", AccountIDs: []string{"a", "b", "d", "e"}}, {ID: "second", Name: "二队", AccountIDs: []string{"c", "a"}}}
	plans := taskPlans(views, frames, teams)
	if len(plans) != 3 || len(plans["first"].tabs) != 1 || plans["first"].tabs[0].session != "B" || plans[""].tabs[0].session != "D" {
		t.Fatal(plans)
	}
	second := plans["second"]
	if second.number != 2 || len(second.tabs) != 2 || second.tabs[0].source != 3 || second.tabs[1].source != 123 || second.active != 123 {
		t.Fatal(second)
	}
	views[0].TeamID = "first"
	views[2].Detached = false
	plans = taskPlans(views, frames, teams)
	if plans["second"] != nil || plans["first"].tabs[0].source != 123 || len(plans["first"].tabs) != 2 {
		t.Fatal("owner migration failed")
	}
	if taskbarIdentity("first") == taskbarIdentity("second") || taskbarIdentity("first") == taskbarIdentity("") {
		t.Fatal("duplicate button identity")
	}
}

// The child process runs the private OCX with a local movie, no credentials.
// Sharing handles through a real FrameChannel exercises the cross-process path.
func TestTaskbarNativeWorker(t *testing.T) {
	name := os.Getenv("DDTHUB_PREVIEW_CHANNEL")
	if name == "" {
		t.Skip("child only")
	}
	ch, err := worker.OpenFrameChannel(name)
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Close()
	owner, _, x, y, width, height := ch.StageLayout()
	ocx, _ := filepath.Abs(filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx"))
	movie := filepath.Join(t.TempDir(), "local.swf")
	data := []byte{'F', 'W', 'S', 10, 0, 0, 0, 0, 0x30, 0x0A, 0, 0xA0, 0, 1, 0, 24, 1, 0, 0x44, 0x11, 8, 0, 0, 0, 0x43, 2, 0x29, 0x61, 0x64, 0x40, 0, 0, 0}
	data[4] = byte(len(data))
	if err := os.WriteFile(movie, data, 0600); err != nil {
		t.Fatal(err)
	}
	h, err := flashhost.Start(flashhost.Config{OCXPath: ocx, Movie: movie, Title: "Taskbar test", WMode: "Direct", Scale: "ShowAll", Quality: "High", StartHidden: true, BorderlessPopup: true, OwnerHWND: owner, Width: 1000, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ch.SetWorkerHandles(uint32(os.Getpid()), h.HWND(), 0)
	h.ApplyDirectNativeRect(owner, int(x), int(y), int(width), int(height), false)
	visible := true
	for {
		next, show, _, _, _, _ := ch.StageLayout()
		if next == 0 {
			return
		}
		if show != visible {
			if show {
				h.ApplyDirectNativeRect(next, int(x), int(y), int(width), int(height), false)
			} else {
				h.HideOwned()
			}
			visible = show
		}
		time.Sleep(time.Millisecond * 15)
	}
}

func pumpTaskbar(t *testing.T, ready func() bool) {
	t.Helper()
	until := time.Now().Add(6 * time.Second)
	peek := modUser32.NewProc("PeekMessageW")
	for time.Now().Before(until) {
		var m msg
		for {
			if ok, _, _ := peek.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); ok == 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		if ready() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("taskbar condition timed out")
}

// Opt in because this test creates real taskbar buttons on the current desktop.
func TestTaskbarNativeMigration(t *testing.T) {
	if os.Getenv("DDTHUB_TEST_TASKBAR") != "1" {
		t.Skip("needs interactive Explorer and private OCX")
	}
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
	first, err := store.SaveTeam("", "任务栏测试一", []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.SaveTeam("", "任务栏测试二", []string{"a"})
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{store: store}
	w := &Window{mgr: m, nativeTheme: theme.DefaultLightNative()}
	var ch *worker.FrameChannel
	defer func() {
		w.closingMain = true
		w.destroyFramesOnUI()
		if ch != nil {
			ch.Close()
		}
	}()
	for _, id := range []string{"a", "b"} {
		v := SessionView{ID: id, AccountID: id, Remark: "预览测试" + id, TeamID: first.ID, Detached: true, Stage: "online"}
		ms := &managedSession{view: v}
		if id == "a" {
			ch, err = worker.CreateFrameChannel(fmt.Sprintf("Local\\DDT_Preview_%d_%d", os.Getpid(), time.Now().UnixNano()))
			if err != nil {
				t.Fatal(err)
			}
			ms.shm = ch
		}
		m.sessions = append(m.sessions, ms)
		g, e := w.createFrame(v, store.Preferences())
		if e != nil {
			t.Fatal(e)
		}
		x := int32(-12500)
		procSetWindowPos.Call(g.frame.hwnd, 0, uintptr(x), uintptr(x), 804, 506, swpNoActivate|swpNoZOrder)
		g.frame.show(false)
	}
	w.reconcileFramesOnUI()
	check := func(id string, n int) {
		t.Helper()
		pumpTaskbar(t, func() bool {
			if w.taskbar == nil {
				t.Fatal("native taskbar unavailable")
			}
			g := w.taskbar.groups[id]
			return g != nil && len(g.tabs) == n && g.ready
		})
		g := w.taskbar.groups[id]
		checkTaskbarIdentity(t, g.hwnd, id)
		for _, tab := range g.tabs {
			checkTaskbarIdentity(t, tab.frame, id)
			checkTaskbarIdentity(t, tab.source, id)
		}
	}
	check(first.ID, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTaskbarNativeWorker$")
	cmd.Env = append(os.Environ(), "DDTHUB_PREVIEW_CHANNEL="+ch.Name())
	cmd.Stderr, cmd.Stdout = os.Stderr, os.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ch.SetStageLayout(0, false, 0, 0, 0, 0)
		if err := cmd.Wait(); err != nil {
			t.Error(err)
		}
	}()
	pumpTaskbar(t, func() bool {
		w.reconcileFramesOnUI()
		host := ch.FlashHostHWND()
		if host == 0 || w.taskbar == nil || w.taskbar.groups[first.ID].tabs[0].source != host {
			return false
		}
		var text [128]uint16
		modUser32.NewProc("GetWindowTextW").Call(host, uintptr(unsafe.Pointer(&text[0])), 128)
		return strings.Contains(syscall.UTF16ToString(text[:]), "预览测试a")
	})
	host := ch.FlashHostHWND()
	check(first.ID, 2)
	g := w.taskbar.groups[first.ID]
	// Windows may send SC_MINIMIZE directly to an already active button.
	// A single command must minimize the actual group, not just its proxy.
	procSendMessageW.Call(g.hwnd, wmSysCommand, 0xf020, 0)
	for _, f := range w.frames {
		if mini, _, _ := procIsIconic.Call(f.frame.hwnd); mini == 0 {
			t.Fatal("one minimize command did not minimize every frame")
		}
	}
	pumpTaskbar(t, func() bool { owner, _, _ := procGetWindowShell.Call(host, gwOwnerShell); return owner == 0 })
	w.reconcileFramesOnUI()
	if g.tabs[0].source != host {
		t.Fatal("lost minimized preview")
	}
	for _, f := range w.frames {
		f.frame.show(false)
	}
	pumpTaskbar(t, func() bool {
		owner, _, _ := procGetWindowShell.Call(host, gwOwnerShell)
		return owner == w.frames["a"].frame.hwnd
	})
	m.sessions[0].view.TeamID = second.ID
	w.reconcileFramesOnUI()
	check(first.ID, 1)
	check(second.ID, 1)
	if w.taskbar.groups[second.ID].tabs[0].source != host || w.taskbar.groups[first.ID].tabs[0].session != "b" {
		t.Fatal("incorrect team transfer")
	}
	w.rebuildGameTaskbar()
	check(first.ID, 1)
	check(second.ID, 1)
	m.sessions[0].view.TeamID = ""
	w.reconcileFramesOnUI()
	check("", 1)
	if len(w.taskbar.groups) != 2 || w.taskbar.groups[""].tabs[0].source != host {
		t.Fatal("default button did not recover")
	}
	m.sessions[0].view.TeamID = first.ID
	w.reconcileFramesOnUI()
	check(first.ID, 2)
	if len(w.taskbar.groups) != 1 || w.taskbar.groups[first.ID].tabs[0].source != host {
		t.Fatal("stale proxy after moving back")
	}
}
