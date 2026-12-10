//go:build windows

package shell

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"
)

var (
	closeConfirmCBOnce    sync.Once
	closeConfirmWndProcCB uintptr
	gCloseConfirmWindows  sync.Map // closeConfirmHWND -> *Window
)

const (
	wsThickFrame = 0x00040000

	closeConfirmDefaultWDIP = 390
	closeConfirmDefaultHDIP = 272
)

func ensureCloseConfirmClassRegistered() {
	closeConfirmCBOnce.Do(func() {
		closeConfirmWndProcCB = syscall.NewCallback(closeConfirmWndProc)
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("DDTHubCloseConfirmWindow")
		curArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
		bgLight, _, _ := procCreateSolidBrush.Call(0x00F3F3F3)
		hIconBig, hIconSm := loadEmbeddedAppIcons(getDPI(0))
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			Style:         csHRedraw | csVRedraw,
			LpfnWndProc:   closeConfirmWndProcCB,
			HInstance:     hInst,
			HIcon:         hIconBig,
			HCursor:       curArrow,
			HbrBackground: bgLight,
			LpszClassName: clsName,
			HIconSm:       hIconSm,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func buildCloseConfirmURL(baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		sep := "?"
		if strings.Contains(baseURL, "?") {
			sep = "&"
		}
		return baseURL + sep + "view=close-confirm"
	}
	if u.Path == "" {
		u.Path = "/"
	}
	q := u.Query()
	q.Set("view", "close-confirm")
	u.RawQuery = q.Encode()
	return u.String()
}

func (w *Window) openCloseConfirmOnUI() {
	if w == nil || w.mainHWND == 0 || w.closingMain {
		return
	}
	ensureCloseConfirmClassRegistered()

	if iconic, _, _ := procIsIconic.Call(w.mainHWND); iconic != 0 {
		procShowWindow.Call(w.mainHWND, swRestore)
	}

	if w.closeConfirmHWND != 0 {
		vis, _, _ := procIsWindowVisible.Call(w.closeConfirmHWND)
		if vis == 0 {
			procShowWindow.Call(w.closeConfirmHWND, swShow)
		}
		if w.closeConfirmCr != nil {
			_ = w.closeConfirmCr.Show()
		}
		procBringWindowToTop.Call(w.closeConfirmHWND)
		procSetForegroundWin.Call(w.closeConfirmHWND)
		if w.closeConfirmCr != nil {
			w.closeConfirmCr.Resize()
			w.closeConfirmCr.Focus()
		}
		return
	}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsName, _ := syscall.UTF16PtrFromString("DDTHubCloseConfirmWindow")
	titlePtr, _ := syscall.UTF16PtrFromString("关闭提示 - DDT Hub")

	dpi := getDPI(w.mainHWND)
	style := uintptr((wsOverlappedWindow &^ wsMinimizeBox &^ wsMaximizeBox &^ wsThickFrame) | wsClipChildren | wsClipSiblings)
	rc := rect{
		Right:  int32(scaleDIP(closeConfirmDefaultWDIP, dpi)),
		Bottom: int32(scaleDIP(closeConfirmDefaultHDIP, dpi)),
	}
	adjustRectForDPI(&rc, style, 0, dpi)
	winW := int(rc.Right - rc.Left)
	winH := int(rc.Bottom - rc.Top)
	winX, winY := w.computeCenteredOverMain(winW, winH)

	hwnd, _, _ := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsName)),
		uintptr(unsafe.Pointer(titlePtr)),
		style,
		uintptr(int32(winX)),
		uintptr(int32(winY)),
		uintptr(winW),
		uintptr(winH),
		w.mainHWND,
		0,
		hInst,
		0,
	)
	if hwnd == 0 {
		return
	}
	w.closeConfirmHWND = hwnd
	gCloseConfirmWindows.Store(hwnd, w)
	applyWindowDarkTitlebar(hwnd, w.nativeTheme.DarkTitlebar)

	procShowWindow.Call(hwnd, swShow)
	procUpdateWindow.Call(hwnd)
	procSetForegroundWin.Call(hwnd)

	cr := edge.NewChromium()
	cr.DataPath = filepath.Join(filepath.Dir(w.mgr.Store().Path()), "webview2")
	_ = os.MkdirAll(cr.DataPath, 0o755)
	cr.AcceleratorKeyCallback = nil
	if !cr.Embed(hwnd) {
		procDestroyWindow.Call(hwnd)
		gCloseConfirmWindows.Delete(hwnd)
		w.closeConfirmHWND = 0
		return
	}
	w.closeConfirmCr = cr
	w.closeConfirmAccelRel = wv2AddAcceleratorKeyPressed(cr.GetController(), func(key uint) bool {
		if key == vkEscape {
			w.closeCloseConfirmOnUI()
			return true
		}
		return false
	})
	w.applyWebView2ThemeBgOnUI(cr)
	if settings, err := cr.GetSettings(); err == nil && settings != nil {
		_ = settings.PutAreDefaultContextMenusEnabled(w.debugUI)
		_ = settings.PutAreDevToolsEnabled(w.debugUI)
		_ = settings.PutIsStatusBarEnabled(false)
		_ = settings.PutIsZoomControlEnabled(false)
	}
	cr.Resize()
	_ = cr.Show()
	cr.Navigate(buildCloseConfirmURL(w.uiURL))
	cr.Focus()
}

func (w *Window) closeCloseConfirmOnUI() {
	if w == nil || w.closeConfirmHWND == 0 {
		return
	}
	hwnd := w.closeConfirmHWND
	w.closeConfirmHWND = 0
	if w.closeConfirmCr != nil {
		wv2CloseController(w.closeConfirmCr.GetController())
		w.closeConfirmCr = nil
	}
	if w.closeConfirmAccelRel != nil {
		w.closeConfirmAccelRel()
		w.closeConfirmAccelRel = nil
	}
	gCloseConfirmWindows.Delete(hwnd)
	procDestroyWindow.Call(hwnd)
}

func closeConfirmWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	var w *Window
	if raw, ok := gCloseConfirmWindows.Load(hwnd); ok {
		w = raw.(*Window)
	}

	switch m {
	case wmEraseBkgnd:
		if w != nil {
			if handled := w.eraseThemeContainerOnUI(hwnd, wParam, w.closeConfirmCr != nil); handled != 0 {
				return handled
			}
		}

	case wmPaint:
		if w != nil {
			w.paintThemeContainerOnUI(hwnd)
			return 0
		}

	case wmSize:
		if w != nil && w.closeConfirmCr != nil {
			w.closeConfirmCr.Resize()
		}
		return 0

	case wmMove:
		if w != nil && w.closeConfirmCr != nil {
			_ = w.closeConfirmCr.NotifyParentWindowPositionChanged()
		}
		return 0

	case wmDpiChanged:
		if w != nil && w.closeConfirmCr != nil {
			w.closeConfirmCr.Resize()
		}
		return 0

	case wmKeyDown:
		if wParam == vkEscape && w != nil {
			w.closeCloseConfirmOnUI()
			return 0
		}

	case wmClose:
		if w != nil {
			w.closeCloseConfirmOnUI()
		} else {
			procDestroyWindow.Call(hwnd)
		}
		return 0

	case wmDestroy:
		if w != nil && w.closeConfirmHWND == hwnd {
			w.closeConfirmHWND = 0
			if w.closeConfirmCr != nil {
				wv2CloseController(w.closeConfirmCr.GetController())
				w.closeConfirmCr = nil
			}
		}
		gCloseConfirmWindows.Delete(hwnd)
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}
