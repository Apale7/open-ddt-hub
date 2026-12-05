//go:build windows

package shell

import (
	"runtime"
	"sync"
	"syscall"
	"testing"
	"unsafe"
)

var (
	testDiagWinOnce sync.Once
	testDiagWinCls  *uint16
)

func zOrderAbove(upper, lower uintptr) bool {
	const gwHWNDNext = 2
	cur := upper
	for i := 0; i < 300 && cur != 0; i++ {
		next, _, _ := procGetWindowShell.Call(cur, gwHWNDNext)
		if next == lower {
			return true
		}
		cur = next
	}
	return false
}

func registerTestDiagWindowClass(t *testing.T) *uint16 {
	t.Helper()
	testDiagWinOnce.Do(func() {
		hInst, _, _ := procGetModuleHandleW.Call(0)
		cls, _ := syscall.UTF16PtrFromString("DDTHubTestOwnedWindow")
		cb := syscall.NewCallback(func(hwnd, m, wParam, lParam uintptr) uintptr {
			r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
			return r
		})
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   cb,
			HInstance:     hInst,
			LpszClassName: cls,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		testDiagWinCls = cls
	})
	return testDiagWinCls
}

func TestSettingsOwnedWindowHideSafety(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	cls := registerTestDiagWindowClass(t)
	hInst, _, _ := procGetModuleHandleW.Call(0)

	const wsExToolWindow = 0x00000080
	styleMain := uintptr(wsOverlappedWindow | wsClipChildren | wsClipSiblings)
	styleOwned := uintptr((wsOverlappedWindow &^ wsMinimizeBox &^ wsMaximizeBox) | wsClipChildren | wsClipSiblings)

	// Place synthetic HWNDs offscreen with SWP_NOACTIVATE so test runs silently without disturbing desktop focus.
	mainHWND, _, _ := procCreateWindowExW.Call(wsExToolWindow, uintptr(unsafe.Pointer(cls)), 0,
		styleMain, uintptr(^uintptr(19999)), uintptr(^uintptr(19999)), 200, 140, 0, 0, hInst, 0)
	otherHWND, _, _ := procCreateWindowExW.Call(wsExToolWindow, uintptr(unsafe.Pointer(cls)), 0,
		styleMain, uintptr(^uintptr(19999)), uintptr(^uintptr(19999)), 200, 140, 0, 0, hInst, 0)
	ownedHWND, _, _ := procCreateWindowExW.Call(wsExToolWindow, uintptr(unsafe.Pointer(cls)), 0,
		styleOwned, uintptr(^uintptr(19999)), uintptr(^uintptr(19999)), 160, 110, mainHWND, 0, hInst, 0)
	childHWND, _, _ := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), 0,
		uintptr(wsChild|wsVisible), 0, 0, 80, 40, ownedHWND, 0, hInst, 0)

	if mainHWND == 0 || otherHWND == 0 || ownedHWND == 0 || childHWND == 0 {
		t.Fatalf("CreateWindowExW failed: main=%#x other=%#x owned=%#x child=%#x", mainHWND, otherHWND, ownedHWND, childHWND)
	}
	t.Cleanup(func() {
		procDestroyWindow.Call(ownedHWND)
		procDestroyWindow.Call(otherHWND)
		procDestroyWindow.Call(mainHWND)
	})

	for _, hw := range []uintptr{mainHWND, otherHWND, ownedHWND} {
		procSetWindowPos.Call(hw, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoZOrder|swpNoActivate|swpShowWindowShell)
	}

	// Arrange Z-order with otherHWND wedged between ownedHWND and mainHWND:
	// ownedHWND -> otherHWND -> mainHWND (SetWindowPos places window AFTER hWndInsertAfter)
	const swpNoOwnerZOrder = 0x0200
	procSetWindowPos.Call(ownedHWND, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate|swpNoOwnerZOrder)
	procSetWindowPos.Call(otherHWND, ownedHWND, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate|swpNoOwnerZOrder)
	procSetWindowPos.Call(mainHWND, otherHWND, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate|swpNoOwnerZOrder)
	if !zOrderAbove(ownedHWND, otherHWND) || !zOrderAbove(otherHWND, mainHWND) {
		t.Fatalf("failed to arrange wedged Z-order test rig")
	}

	if !isRelatedShellWindow(ownedHWND, mainHWND, childHWND) {
		t.Fatalf("expected child HWND of owned window to be recognized as related shell window")
	}
	if isRelatedShellWindow(ownedHWND, mainHWND, otherHWND) {
		t.Fatalf("unrelated window must not be treated as owned shell window")
	}

	w := &Window{
		mainHWND:      mainHWND,
		settingsHWND:  ownedHWND,
		launchpadMode: true,
	}

	// 1. If unrelated third-party app owns foreground, hiding must NOT hijack Z-order above it.
	if w.restoreMainBeforeHidingOwnedOnUI(ownedHWND, otherHWND) {
		t.Fatalf("expected restoreMainBeforeHidingOwnedOnUI to skip when unrelated window holds foreground")
	}

	// 2. When ownedHWND (or its WebView2 child) holds foreground and otherHWND slipped between them,
	//    closing ownedHWND must pull mainHWND back above otherHWND and keep mainHWND visible & non-iconic.
	w.hideOwnedWindowOnUI(ownedHWND, nil, childHWND)

	if vis, _, _ := procIsWindowVisible.Call(ownedHWND); vis != 0 {
		t.Fatalf("expected ownedHWND to be hidden after hideOwnedWindowOnUI")
	}
	if iconic, _, _ := procIsIconic.Call(mainHWND); iconic != 0 {
		t.Fatalf("expected mainHWND to remain non-iconic")
	}
	if vis, _, _ := procIsWindowVisible.Call(mainHWND); vis == 0 {
		t.Fatalf("expected mainHWND to remain visible")
	}
	if !zOrderAbove(mainHWND, otherHWND) {
		t.Fatalf("expected mainHWND to be pulled ABOVE wedged otherHWND when ownedHWND closes")
	}
	if w.transferringFocus {
		t.Fatalf("expected transferringFocus to be cleared after hideOwnedWindowOnUI")
	}

	// 3. Even if mainHWND had become iconic while ownedHWND held active focus, closing restores mainHWND.
	const swShowMinNoActive = 7
	procShowWindow.Call(mainHWND, swShowMinNoActive)
	procSetWindowPos.Call(ownedHWND, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate|swpShowWindowShell)
	w.hideOwnedWindowOnUI(ownedHWND, nil, ownedHWND)
	if iconic, _, _ := procIsIconic.Call(mainHWND); iconic != 0 {
		t.Fatalf("expected iconic mainHWND to be restored when ownedHWND hides from active state")
	}
}
