//go:build windows

package shell

import (
	"encoding/json"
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
	chatBubbleCBOnce       sync.Once
	chatBubbleWndProcCB    uintptr
	gChatBubbleWindows     sync.Map // chatBubbleHWND -> *Window
	procDwmExtendFrame     = modDwmapi.NewProc("DwmExtendFrameIntoClientArea")
	procGetStockObjectCB   = modGdi32.NewProc("GetStockObject")
)

const (
	dwmwaNCRenderingPolicy    = 2
	dwmncrpDisabled           = 1
	dwmwaWindowCornerPref     = 33
	dwmwcpDoNotRound          = 1
	dwmwaBorderColor          = 34
	dwmwaColorNone            = 0xFFFFFFFE
	stockBlackBrush           = 4
	chatBubblePadXDIP         = 14
	chatBubblePadYDIP         = 10
	chatBubbleMinHeightDIP    = 58
	chatBubbleMaxHeightDIP    = 390
)

type dwmMargins struct {
	Left, Right, Top, Bottom int32
}

func ensureChatBubbleClassRegistered() {
	chatBubbleCBOnce.Do(func() {
		chatBubbleWndProcCB = syscall.NewCallback(chatBubbleWndProc)
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("DDTHubChatBubbleWindow")
		curArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
		blackBr, _, _ := procGetStockObjectCB.Call(stockBlackBrush)
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			Style:         csHRedraw | csVRedraw,
			LpfnWndProc:   chatBubbleWndProcCB,
			HInstance:     hInst,
			HCursor:       curArrow,
			HbrBackground: blackBr,
			LpszClassName: clsName,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func chatBubbleWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	const wmMouseActivate = 0x0021
	const maNoActivate = 3

	var w *Window
	if raw, ok := gChatBubbleWindows.Load(hwnd); ok {
		w = raw.(*Window)
	}

	switch m {
	case wmMouseActivate:
		return maNoActivate
	case wmEraseBkgnd:
		if wParam != 0 {
			var rc rect
			procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
			blackBr, _, _ := procGetStockObjectCB.Call(stockBlackBrush)
			if blackBr != 0 {
				procFillRect.Call(wParam, uintptr(unsafe.Pointer(&rc)), blackBr)
			}
		}
		return 1
	case wmSize:
		if w != nil && w.chatBubbleCr != nil {
			w.chatBubbleCr.Resize()
		}
		return 0
	case wmDestroy:
		gChatBubbleWindows.Delete(hwnd)
		if w != nil && w.chatBubbleHWND == hwnd {
			w.chatBubbleHWND = 0
			w.chatBubbleCr = nil
			w.chatBubbleVisible = false
		}
		return 0
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}

func buildChatBubbleURL(baseURL, side string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		sep := "?"
		if strings.Contains(baseURL, "?") {
			sep = "&"
		}
		return baseURL + sep + "view=chatbubble&side=" + url.QueryEscape(side)
	}
	if u.Path == "" {
		u.Path = "/"
	}
	q := u.Query()
	q.Set("view", "chatbubble")
	if side != "" {
		q.Set("side", side)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func configureTransparentBubbleChrome(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	if procDwmExtendFrame.Find() == nil {
		m := dwmMargins{Left: -1, Right: -1, Top: -1, Bottom: -1}
		procDwmExtendFrame.Call(hwnd, uintptr(unsafe.Pointer(&m)))
	}
	if procDwmSetWindowAttrib.Find() == nil {
		ncrp := uint32(dwmncrpDisabled)
		procDwmSetWindowAttrib.Call(hwnd, dwmwaNCRenderingPolicy, uintptr(unsafe.Pointer(&ncrp)), unsafe.Sizeof(ncrp))
		corner := uint32(dwmwcpDoNotRound)
		procDwmSetWindowAttrib.Call(hwnd, dwmwaWindowCornerPref, uintptr(unsafe.Pointer(&corner)), unsafe.Sizeof(corner))
		noBorder := uint32(dwmwaColorNone)
		procDwmSetWindowAttrib.Call(hwnd, dwmwaBorderColor, uintptr(unsafe.Pointer(&noBorder)), unsafe.Sizeof(noBorder))
	}
}

// OnChatBubbleUpdated refreshes the A+D adaptive floating chat bubble popup on the UI thread.
func (w *Window) OnChatBubbleUpdated() {
	w.runOnUI(func() {
		w.syncChatBubbleWindowOnUI()
	})
}

func (w *Window) hideChatBubbleOnUI() {
	if w.chatBubbleHWND == 0 {
		w.chatBubbleVisible = false
		return
	}
	if w.chatBubbleCr != nil {
		_ = w.chatBubbleCr.Hide()
	}
	if vis, _, _ := procIsWindowVisible.Call(w.chatBubbleHWND); vis != 0 {
		procSetWindowPos.Call(
			w.chatBubbleHWND,
			0, 0, 0, 0, 0,
			swpNoMove|swpNoSizeShell|swpNoZOrder|swpNoActivate|swpHideWindowShell,
		)
	}
	w.chatBubbleVisible = false
}

func (w *Window) destroyChatBubbleOnUI() {
	if w.chatBubbleCr != nil {
		wv2CloseController(w.chatBubbleCr.GetController())
		w.chatBubbleCr = nil
	}
	if w.chatBubbleHWND != 0 {
		procDestroyWindow.Call(w.chatBubbleHWND)
		w.chatBubbleHWND = 0
	}
	w.chatBubbleVisible = false
}

func estimateChatBubblesHeightDIP(snap ChatBubbleSnapshot) int {
	if len(snap.Items) == 0 {
		return 0
	}
	total := chatBubblePadYDIP * 2
	for i, it := range snap.Items {
		if i > 0 {
			total += 8
		}
		h := 82
		switch snap.Style {
		case "slim":
			if it.IsHoverPeek {
				h = 92
			} else {
				h = 40
			}
		case "fluent":
			h = 84
		default:
			h = 78
		}
		if snap.Collapsed && snap.Style != "slim" {
			h += 16
		}
		if it.IsHoverPeek && len(it.Messages) > 1 {
			extraLines := min(2, len(it.Messages)-1)
			h += 14 + extraLines*18
		}
		total += h
	}
	if total < chatBubbleMinHeightDIP {
		total = chatBubbleMinHeightDIP
	}
	if total > chatBubbleMaxHeightDIP {
		total = chatBubbleMaxHeightDIP
	}
	return total
}

// resolveChatBubblePlacementOnUI implements A + D adaptive placement:
// - When direction is "auto" (default) and desktop space to the left of mainHWND >= bubble width,
//   pops OUTWARD LEFT (Scheme D, 0% game occlusion);
// - When mainHWND is near the monitor's left edge / maximized (or user chose "right"),
//   flips seamlessly to OUTBOARD RIGHT (Scheme A, translucent over top-left safe area of stage).
func (w *Window) resolveChatBubblePlacementOnUI(snap ChatBubbleSnapshot) (side string, x, y, width, height int, ok bool) {
	if w.mainHWND == 0 || w.mgr == nil || len(snap.Items) == 0 {
		return "", 0, 0, 0, 0, false
	}
	iconic, _, _ := procIsIconic.Call(w.mainHWND)
	visible, _, _ := procIsWindowVisible.Call(w.mainHWND)
	if iconic != 0 || visible == 0 {
		return "", 0, 0, 0, 0, false
	}

	var mainRC, sideRC rect
	procGetWindowRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&mainRC)))
	if w.sideHWND != 0 {
		procGetWindowRect.Call(w.sideHWND, uintptr(unsafe.Pointer(&sideRC)))
	} else {
		sideRC = mainRC
	}

	var workRC rect
	hMon, _, _ := procMonitorFromWindow.Call(w.mainHWND, monitorDefaultNear)
	if hMon != 0 {
		mi := monitorInfo{CbSize: uint32(unsafe.Sizeof(monitorInfo{}))}
		if r, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi))); r != 0 {
			workRC = mi.RcWork
		}
	}
	if workRC.Right <= workRC.Left || workRC.Bottom <= workRC.Top {
		workRC = rect{Left: mainRC.Left - 400, Top: mainRC.Top - 100, Right: mainRC.Right + 400, Bottom: mainRC.Bottom + 200}
	}

	dpi := getDPI(w.mainHWND)
	popWDIP := snap.WidthDIP + chatBubblePadXDIP*2
	popHDIP := estimateChatBubblesHeightDIP(snap)
	popW := scaleDIP(popWDIP, dpi)
	popH := scaleDIP(popHDIP, dpi)

	prefs := w.mgr.Store().Preferences()
	dirPref := prefs.ChatAlertDirection
	leftAvail := int(mainRC.Left - workRC.Left)
	// Margin so caret sits snugly ~2px outside left window border in D mode
	caretOffsetPx := scaleDIP(chatBubblePadXDIP-6, dpi)

	switch dirPref {
	case "right":
		side = "right"
	case "left":
		side = "left"
	default: // "auto" (D -> A)
		if leftAvail >= popW-caretOffsetPx+scaleDIP(4, dpi) {
			side = "left"
		} else {
			side = "right"
		}
	}

	if side == "left" {
		x = int(mainRC.Left) - popW + caretOffsetPx
		if x < int(workRC.Left) {
			x = int(workRC.Left)
		}
	} else {
		if w.launchpadMode {
			x = int(mainRC.Left) + scaleDIP(24, dpi)
		} else {
			x = int(sideRC.Right) + scaleDIP(sashDIPWidth, dpi) - caretOffsetPx
		}
		if x+popW > int(workRC.Right) {
			x = int(workRC.Right) - popW
		}
		if x < int(workRC.Left) {
			x = int(workRC.Left)
		}
	}

	anchorTopDIP := snap.Items[0].AnchorTopDIP
	if w.launchpadMode {
		anchorTopDIP = 46
	}
	y = int(sideRC.Top) + scaleDIP(anchorTopDIP-chatBubblePadYDIP-3, dpi)
	minY := int(mainRC.Top) + scaleDIP(24, dpi)
	if y < minY {
		y = minY
	}
	maxY := int(workRC.Bottom) - popH
	if maxY < int(workRC.Top) {
		maxY = int(workRC.Top)
	}
	if y > maxY {
		y = maxY
	}
	return side, x, y, popW, popH, true
}

func (w *Window) syncChatBubbleWindowOnUI() {
	if w == nil || w.mainHWND == 0 || w.mgr == nil || w.closingMain || w.chatBubbleCreating {
		return
	}

	probeSnap := w.mgr.ChatBubbleState(w.lastChatBubbleSide)
	if !probeSnap.Enabled || len(probeSnap.Items) == 0 {
		w.hideChatBubbleOnUI()
		return
	}
	if w.launchpadMode && !probeSnap.Items[0].IsTest {
		w.hideChatBubbleOnUI()
		return
	}

	side, px, py, pw, ph, ok := w.resolveChatBubblePlacementOnUI(probeSnap)
	if !ok || pw <= 20 || ph <= 20 {
		w.hideChatBubbleOnUI()
		return
	}
	w.lastChatBubbleSide = side
	snap := w.mgr.ChatBubbleState(side)
	if len(snap.Items) == 0 {
		w.hideChatBubbleOnUI()
		return
	}

	wantPassthrough := snap.ClickMode == "passthrough"

	// Lazy-create transparent WebView2 popup window on first visible bubble.
	if w.chatBubbleHWND == 0 {
		ensureChatBubbleClassRegistered()
		w.chatBubbleCreating = true
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("DDTHubChatBubbleWindow")
		exStyle := uintptr(wsExToolWindowShell | wsExNoActivateShell)
		if wantPassthrough {
			exStyle |= wsExTransparent
		}
		owner := w.mgr.ActiveFlashHostHWND()
		if owner == 0 || w.launchpadMode {
			owner = w.mainHWND
		}
		hwnd, _, _ := procCreateWindowExW.Call(
			exStyle,
			uintptr(unsafe.Pointer(clsName)),
			0,
			uintptr(wsPopupShell|wsVisible|wsClipChildren|wsClipSiblings),
			uintptr(int32(px)),
			uintptr(int32(py)),
			uintptr(pw),
			uintptr(ph),
			owner,
			0,
			hInst,
			0,
		)
		if hwnd == 0 {
			w.chatBubbleCreating = false
			return
		}
		gChatBubbleWindows.Store(hwnd, w)
		configureTransparentBubbleChrome(hwnd)
		procShowWindow.Call(hwnd, swShowNoActivate)

		cr := edge.NewChromium()
		cr.DataPath = filepath.Join(filepath.Dir(w.mgr.Store().Path()), "webview2")
		_ = os.MkdirAll(cr.DataPath, 0o755)
		okEmbed := cr.Embed(hwnd)
		w.chatBubbleCreating = false
		if !okEmbed || w.closingMain {
			if okEmbed {
				wv2CloseController(cr.GetController())
			}
			procDestroyWindow.Call(hwnd)
			gChatBubbleWindows.Delete(hwnd)
			return
		}
		if settings, err := cr.GetSettings(); err == nil && settings != nil {
			_ = settings.PutAreDefaultContextMenusEnabled(w.debugUI)
			_ = settings.PutAreDevToolsEnabled(w.debugUI)
			_ = settings.PutIsStatusBarEnabled(false)
			_ = settings.PutIsZoomControlEnabled(false)
		}
		wv2SetDefaultBackgroundColorRGBA(cr.GetController(), 0, 0, 0, 0)
		w.chatBubbleHWND = hwnd
		w.chatBubbleCr = cr
		w.chatBubbleVisible = true
		w.chatBubblePassthrough = wantPassthrough
		_ = cr.Show()
		cr.Resize()
		cr.Navigate(buildChatBubbleURL(w.uiURL, side))
		// Re-sync once after nested message loop inside cr.Embed returns
		w.runOnUI(func() {
			w.syncChatBubbleWindowOnUI()
		})
		return
	}

	// Update WS_EX_TRANSPARENT dynamically if click-mode changed.
	if w.chatBubblePassthrough != wantPassthrough {
		curEx, _, _ := procGetWindowLongPtrShell.Call(w.chatBubbleHWND, gwlExStyle)
		if wantPassthrough {
			curEx |= wsExTransparent
		} else {
			curEx &^= wsExTransparent
		}
		procSetWindowLongPtrShell.Call(w.chatBubbleHWND, gwlExStyle, curEx)
		w.chatBubblePassthrough = wantPassthrough
	}

	// Chain Owner to active Flash window (or mainHWND) so clicking Flash NEVER buries the bubble,
	// while Alt+Tab to external apps naturally covers DDT Hub + Flash + bubbles together.
	wantOwner := w.mgr.ActiveFlashHostHWND()
	if wantOwner == 0 || w.launchpadMode {
		wantOwner = w.mainHWND
	}
	curOwner, _, _ := procGetWindowLongPtrShell.Call(w.chatBubbleHWND, gwlpHwndParentShell)
	if curOwner != wantOwner {
		procSetWindowLongPtrShell.Call(w.chatBubbleHWND, gwlpHwndParentShell, wantOwner)
	}

	insertAfter := uintptr(0) // HWND_TOP in owned band
	if w.isSettingsVisibleOnUI() && !snap.Items[0].IsTest {
		insertAfter = w.settingsHWND
	}
	flags := uintptr(swpNoActivate | swpShowWindowShell)
	procSetWindowPos.Call(
		w.chatBubbleHWND,
		insertAfter,
		uintptr(int32(px)),
		uintptr(int32(py)),
		uintptr(pw),
		uintptr(ph),
		flags,
	)
	w.chatBubbleVisible = true
	if w.chatBubbleCr != nil {
		_ = w.chatBubbleCr.Show()
		w.chatBubbleCr.Resize()
		if raw, err := json.Marshal(snap); err == nil {
			w.chatBubbleCr.Eval("window.__ddtSetChatBubbles && window.__ddtSetChatBubbles(" + string(raw) + ")")
		}
	}
}
