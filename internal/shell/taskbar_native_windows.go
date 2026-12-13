//go:build windows

package shell

import (
	"crypto/sha256"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

var (
	taskbarList3IID      = comGUID{0xea1afb91, 0x9e28, 0x4b86, [8]byte{0x90, 0xe9, 0x9e, 0x9f, 0x8a, 0x5e, 0xef, 0xaf}}
	taskbarStoreIID      = comGUID{0x886d8eeb, 0x8cf2, 0x4446, [8]byte{0x8d, 0x02, 0xcd, 0xba, 0x1d, 0xbd, 0xcf, 0x99}}
	taskbarAppModel      = comGUID{0x9f4c2855, 0x9f79, 0x4b39, [8]byte{0xa8, 0xd0, 0xe1, 0xd4, 0x2d, 0xe1, 0xd5, 0xf3}}
	taskbarGetStore      = modShell32.NewProc("SHGetPropertyStoreForWindow")
	taskbarDestroyIcon   = modUser32.NewProc("DestroyIcon")
	taskbarTopWindow     = modUser32.NewProc("GetTopWindow")
	taskbarProxies       sync.Map // HWND -> *taskGroup, used by the window procedure only
	taskbarClassOnce     sync.Once
	taskbarClassOK       bool
	taskbarButtonCreated uintptr
)

const (
	taskbarClass      = "DDTHubGameGroup"
	taskbarTimer      = 1
	taskbarReadyTimer = 2
	taskbarRegister   = 11 // ITaskbarList3
	taskbarUnregister = 12
	taskbarOrder      = 13
	taskbarActive     = 14
)

func taskbarIdentity(id string) string {
	if id == "" {
		return "DDTHub.Game.Default"
	}
	return fmt.Sprintf("DDTHub.Game.G%x", sha256.Sum256([]byte(id)))
}

// Set an explicit per-window AppUserModelID before showing the proxy. The
// workbench retains its existing shortcut identity. Never pin transient teams.
func setTaskbarIdentity(hwnd uintptr, id string, clear bool) bool {
	if taskbarGetStore.Find() != nil {
		return false
	}
	var store uintptr
	hr, _, _ := taskbarGetStore.Call(hwnd, uintptr(unsafe.Pointer(&taskbarStoreIID)), uintptr(unsafe.Pointer(&store)))
	if !wgcHRSucceeded(hr) || store == 0 {
		return false
	}
	defer wgcRelease(store)
	type propertyKey struct {
		fmtid comGUID
		pid   uint32
	}
	type variant struct {
		vt          uint16
		_           [3]uint16
		data, extra uintptr
	}
	set := func(pid uint32, v variant) bool {
		key := propertyKey{taskbarAppModel, pid}
		return wgcHRSucceeded(wgcComCall(store, 6, uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&v))))
	}
	if clear {
		set(5, variant{})
		set(9, variant{})
		return true
	}
	text, _ := syscall.UTF16PtrFromString(taskbarIdentity(id))
	set(9, variant{vt: 11, data: 0xffff}) // PreventPinning must precede ID
	ok := set(5, variant{vt: 31, data: uintptr(unsafe.Pointer(text))})
	runtime.KeepAlive(text)
	return ok
}

func newGameTaskbar(w *Window) *gameTaskbar {
	if procCoCreateInstanceLC.Find() != nil {
		return nil
	}
	instance, _, _ := procGetModuleHandleW.Call(0)
	class, _ := syscall.UTF16PtrFromString(taskbarClass)
	taskbarClassOnce.Do(func() {
		name, _ := syscall.UTF16PtrFromString("TaskbarButtonCreated")
		taskbarButtonCreated, _, _ = procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(name)))

		wc := wndClassExW{CbSize: uint32(unsafe.Sizeof(wndClassExW{})), LpfnWndProc: syscall.NewCallback(taskGroupProc), HInstance: instance, LpszClassName: class}
		atom, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		taskbarClassOK = atom != 0
	})
	if !taskbarClassOK {
		return nil
	}
	var list uintptr
	hr, _, _ := procCoCreateInstanceLC.Call(uintptr(unsafe.Pointer(&clsidTaskbarList)), 0, clsCtxInprocServerLC, uintptr(unsafe.Pointer(&taskbarList3IID)), uintptr(unsafe.Pointer(&list)))
	if !wgcHRSucceeded(hr) || list == 0 {
		return nil
	}
	if !wgcHRSucceeded(wgcComCall(list, 3)) {
		wgcRelease(list)
		return nil
	}
	return &gameTaskbar{owner: w, list: list, groups: make(map[string]*taskGroup)}
}

func (bar *gameTaskbar) createGroup(id string, number int, title string) *taskGroup {
	inst, _, _ := procGetModuleHandleW.Call(0)
	class, _ := syscall.UTF16PtrFromString(taskbarClass)
	// Keep the shell button live without a visible workspace or a parent
	// dependency on the workbench (which can be in the tray).
	x := int32(-32000)
	hwnd, _, _ := procCreateWindowExW.Call(wsExPassiveAppWindow, uintptr(unsafe.Pointer(class)), 0, wsPopupShell|0x20000|0x80000, uintptr(x), uintptr(x), 1, 1, 0, 0, inst, 0)
	if hwnd == 0 {
		return nil
	}
	g := &taskGroup{bar: bar, hwnd: hwnd, id: id, number: -1}
	if !setTaskbarIdentity(hwnd, id, false) {
		setTaskbarIdentity(hwnd, id, true)
		procDestroyWindow.Call(hwnd)
		return nil
	}
	bar.groups[id] = g
	taskbarProxies.Store(hwnd, g)
	g.update(title, number)
	// Older shells may omit TaskbarButtonCreated. One bounded retry, no
	// polling after registration or when the proxy has been destroyed.
	procSetTimerLC.Call(hwnd, taskbarReadyTimer, 1000, 0)
	procShowWindow.Call(hwnd, swShowNoActivate)
	return g
}

func (g *taskGroup) update(title string, number int) {
	if g.title != title {
		text, err := syscall.UTF16PtrFromString(title + " — DDT Hub")
		if err == nil {
			procSetWindowTextW.Call(g.hwnd, uintptr(unsafe.Pointer(text)))
		}
		g.title = title
	}
	if g.number == number {
		return
	}
	g.number = number
	dpi := getDPI(g.bar.owner.mainHWND)
	for slot, dip := range []int{16, 32} {
		if icon := newTaskbarGameIcon(number, scaleDIP(dip, dpi)); icon != 0 {
			procSendMessageW.Call(g.hwnd, 0x80, uintptr(slot), icon) // WM_SETICON
			if old := g.icons[slot]; old != 0 {
				taskbarDestroyIcon.Call(old)
			}
			g.icons[slot] = icon
		}
	}
}

func (g *taskGroup) destroy() {
	taskbarProxies.Delete(g.hwnd)
	delete(g.bar.groups, g.id)
	procKillTimerLC.Call(g.hwnd, taskbarTimer)
	procKillTimerLC.Call(g.hwnd, taskbarReadyTimer)
	setTaskbarIdentity(g.hwnd, g.id, true)
	procDestroyWindow.Call(g.hwnd)
	g.hwnd = 0
	for _, icon := range g.icons {
		if icon != 0 {
			taskbarDestroyIcon.Call(icon)
		}
	}
}

func taskGroupProc(hwnd, msg, wp, lp uintptr) uintptr {
	if raw, ok := taskbarProxies.Load(hwnd); ok {
		g := raw.(*taskGroup)
		w := g.bar.owner
		switch msg {
		case wmMouseActivate:
			return maNoActivate
		case wmActivate:
			if wp&0xffff != 0 && !w.closingMain {
				// A tab selection may briefly activate the proxy before focus reaches
				// the selected Worker. Only dispatch a group click if it stays here.
				procSetTimerLC.Call(hwnd, taskbarTimer, 100, 0)
			} else {
				procKillTimerLC.Call(hwnd, taskbarTimer)
			}
		case wmSysCommand:
			// If Windows still has the proxy in the foreground, a button click
			// arrives as SC_MINIMIZE instead of a new WM_ACTIVATE.
			if wp&0xfff0 == 0xf020 && !w.closingMain {
				procKillTimerLC.Call(hwnd, taskbarTimer)
				g.minimize()
				return 0
			}
		case wmTimerLC:
			if wp == taskbarReadyTimer {
				procKillTimerLC.Call(hwnd, taskbarReadyTimer)
				if !g.ready && !w.closingMain {
					g.ready = true
					g.bar.last = nil
					w.reconcileFramesOnUI()
				}
				return 0
			}
			if wp == taskbarTimer {
				procKillTimerLC.Call(hwnd, taskbarTimer)
				if fg, _, _ := procGetForegroundWindow.Call(); fg == hwnd && !w.closingMain {
					g.toggle()
				}
				return 0
			}
		case wmClose:
			// This is the whole proxy's taskbar close command. Individual thumbnail
			// closes go directly to the frame or its owned Worker.
			if !w.closingMain {
				g.minimize()
			}
			return 0
		case taskbarButtonCreated:
			if msg != 0 && !w.closingMain && !g.ready {
				procPostMessageW.Call(hwnd, wmTimerLC, taskbarReadyTimer, 0)
			}
		}
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wp, lp)
	return r
}
