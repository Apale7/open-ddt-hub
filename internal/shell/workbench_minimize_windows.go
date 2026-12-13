//go:build windows

package shell

import (
	"syscall"
	"unsafe"
)

const swShowMinNoActivateShell = 7

var getMinimizeClassName = modUser32.NewProc("GetClassNameW")

// The taskbar can briefly own the foreground while dispatching SC_MINIMIZE.
// Do not take it back from an unrelated application or a foreground dialog.
func (w *Window) canYieldWorkbenchFocus(fg uintptr) bool {
	if fg == w.mainHWND {
		return true
	}
	if fg == 0 {
		return false
	}
	if owner, _, _ := procGetWindowShell.Call(fg, gwOwnerShell); owner == w.mainHWND && w.mgr.HasWorkerHostHWND(fg) {
		return true
	}
	var name [64]uint16
	getMinimizeClassName.Call(fg, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
	switch syscall.UTF16ToString(name[:]) {
	case "Shell_TrayWnd", "Shell_SecondaryTrayWnd":
		return true
	}
	return false
}

func visibleForHandoff(hwnd uintptr) bool {
	if visible, _, _ := procIsWindowVisible.Call(hwnd); visible == 0 {
		return false
	}
	if mini, _, _ := procIsIconic.Call(hwnd); mini != 0 {
		return false
	}
	return !isWindowCloakedForWGC(hwnd)
}

// Walk only as far as the first usable window below the workbench. A Flash
// popup belongs to its frame and can precede it in the desktop Z order.
func gameBehindWorkbench(main uintptr, frames map[string]*gameWindow, next func(uintptr) uintptr, visible func(uintptr) bool, style func(uintptr) uintptr) uintptr {
	byWindow := make(map[uintptr]uintptr, 2*len(frames))
	for _, g := range frames {
		if g.retired || g.frame.hwnd == 0 {
			continue
		}
		byWindow[g.frame.hwnd] = g.frame.hwnd
		if g.lastHost != 0 {
			byWindow[g.lastHost] = g.frame.hwnd
		}
	}
	h := main
	for steps := 0; steps < 8192; steps++ {
		h = next(h)
		if h == 0 || h == main {
			return 0
		}
		if !visible(h) {
			continue
		}
		ex := style(h)
		if ex&(wsExNoActivateShell|wsExTransparent) != 0 {
			continue
		}
		if frame := byWindow[h]; frame != 0 {
			if frame == h || visible(frame) {
				return frame
			}
			continue
		}
		// Ignore floating tool palettes but never jump over a regular app.
		if ex&wsExToolWindowShell == 0 || ex&wsExAppWindowLC != 0 {
			return 0
		}
	}
	return 0
}

// The game frames are tool windows, and the grouping proxy deliberately
// rejects implicit activation. Give the exposed frame focus while we still
// have the foreground, then minimize without asking Windows to pick again.
func (w *Window) minimizeOverGameOnUI() bool {
	if w.closingMain || w.taskbar == nil || len(w.frames) == 0 {
		return false
	}
	target := gameBehindWorkbench(w.mainHWND, w.frames,
		func(h uintptr) uintptr { n, _, _ := procGetWindowShell.Call(h, 2 /* GW_HWNDNEXT */); return n },
		visibleForHandoff,
		func(h uintptr) uintptr { ex, _, _ := procGetWindowLongW.Call(h, gwlExStyle); return ex })
	if target == 0 {
		return false
	}
	fg, _, _ := procGetForegroundWindow.Call()
	if !w.canYieldWorkbenchFocus(fg) {
		return false
	}
	if ok, _, _ := procSetForegroundWindow.Call(target); ok == 0 {
		return false
	}
	procShowWindow.Call(w.mainHWND, swShowMinNoActivateShell)
	return true
}
