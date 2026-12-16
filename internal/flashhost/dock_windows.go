//go:build windows

package flashhost

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const (
	// WmShellSwitchSession is posted to the main shell OwnerHWND when user presses Ctrl+1..9 inside a DirectNative Flash window.
	WmShellSwitchSession = wmApp + 310
	// WmShellHotkey is posted to the main shell OwnerHWND when a configured app shortcut (e.g. toggle guides/speed) is pressed inside Flash.
	WmShellHotkey = wmApp + 311
	// WmShellCycleSession is posted to the main shell OwnerHWND on browser tab-cycle shortcuts (Ctrl+Tab / Ctrl+Shift+Tab / Ctrl+PgUp / Ctrl+PgDn).
	WmShellCycleSession = wmApp + 312
	// WmShellWorkerPresented is posted to the main shell OwnerHWND right after ApplyDirectNativeRect finishes
	// synchronous redraw and uncloaks the incoming foreground worker window (wParam = host HWND), letting
	// main shell hide outgoing workers seamlessly after DWM commits the newly revealed frame.
	WmShellWorkerPresented  = wmApp + 313
	WmShellWorkerActivated  = wmApp + 314
	WmShellProxyFrameReady  = wmApp + 315
	// WmHostSyncLayout wakes the worker UI thread immediately when the main shell moves/resizes or hot-switches quality/speed.
	WmHostSyncLayout = wmApp + 105
	// WmHostActivateFocus asks a visible foreground worker to claim OS foreground and UI-activate/focus its Flash child HWND.
	WmHostActivateFocus = wmApp + 106
	// WmHostYieldForeground asks the currently foreground sibling worker to directly hand OS foreground to targetHWND (lParam) of targetPID (wParam).
	WmHostYieldForeground = wmApp + 107

	hwndTop               = 0
	gwlpHwndParent        = ^uintptr(7) // -8: sets/clears Owner HWND on a top-level WS_POPUP window
	swpFrameChanged       = 0x0020
	swpNoCopyBits         = 0x0100
	swpNoOwnerZOrder      = 0x0200
	wsExTopMost           = 0x00000008
	gwHwndNext            = 2
	gwHwndPrev            = 3
	gwOwner               = 4
	rdwInvalidate         = 0x0001
	rdwAllChildren        = 0x0080
	rdwUpdatenow          = 0x0100
	vkShiftFH             = 0x10
	vkControlFH           = 0x11
	vkMenuFH              = 0x12
	wmKeyDownFH           = 0x0100
	wmSysKeyDownFH        = 0x0104
	wmSysCommandFH        = 0x0112
	scKeyMenuFH           = 0xF100
	asfwAnyFH             = 0xFFFFFFFF
	smXVirtualScreenFH    = 76
	smYVirtualScreenFH    = 77
	dwmwaCloakFH          = 13
	dwmwaCloakedFH        = 14
	settingsWindowClassFH = "DDTHubSettingsWindow"
)

var (
	modDwmapiFH                    = syscall.NewLazyDLL("dwmapi.dll")
	procDwmSetWindowAttrFH         = modDwmapiFH.NewProc("DwmSetWindowAttribute")
	procDwmGetWindowAttrFH         = modDwmapiFH.NewProc("DwmGetWindowAttribute")
	procSetWindowLongPtrW          = modUser32.NewProc("SetWindowLongPtrW")
	procGetWindowLongPtrW          = modUser32.NewProc("GetWindowLongPtrW")
	procSetForegroundWindowFH      = modUser32.NewProc("SetForegroundWindow")
	procGetForegroundWindowFH      = modUser32.NewProc("GetForegroundWindow")
	procAllowSetForegroundWindowFH = modUser32.NewProc("AllowSetForegroundWindow")
	procSetFocusFH                 = modUser32.NewProc("SetFocus")
	procGetFocusFH                 = modUser32.NewProc("GetFocus")
	procIsChildFH                  = modUser32.NewProc("IsChild")
	procGetKeyStateFH              = modUser32.NewProc("GetKeyState")
	procGetAsyncKeyStateFH         = modUser32.NewProc("GetAsyncKeyState")
	procIsWindowVisibleFH          = modUser32.NewProc("IsWindowVisible")
	procIsIconicFH                 = modUser32.NewProc("IsIconic")
	procGetWindowRectFH            = modUser32.NewProc("GetWindowRect")
	procGetSystemMetricsFH         = modUser32.NewProc("GetSystemMetrics")
	procGetClassNameW              = modUser32.NewProc("GetClassNameW")
	procRedrawWindow               = modUser32.NewProc("RedrawWindow")
	procTimeBeginPeriod            = modWinMM.NewProc("timeBeginPeriod")
	procTimeEndPeriod              = modWinMM.NewProc("timeEndPeriod")

	preloadOCXMu sync.Mutex
	preloadedOCX = make(map[string]struct{})
)

// PreloadOCX asynchronously maps the Flash OCX PE image into the current worker process
// via LoadLibraryW so its disk read, relocation, and DllMain overlap with network login.
// Safe to call concurrently before flashhost.Start(); Start()'s LoadLibraryW then hits the
// already-loaded module handle in <1ms.
func PreloadOCX(ocxPath string) {
	ocxPath = strings.TrimSpace(ocxPath)
	if ocxPath == "" {
		return
	}
	absOCX, err := filepath.Abs(ocxPath)
	if err != nil {
		return
	}
	key := strings.ToLower(absOCX)
	preloadOCXMu.Lock()
	if _, done := preloadedOCX[key]; done {
		preloadOCXMu.Unlock()
		return
	}
	preloadedOCX[key] = struct{}{}
	preloadOCXMu.Unlock()

	if p, err := syscall.UTF16PtrFromString(absOCX); err == nil {
		_, _, _ = procLoadLibraryW.Call(uintptr(unsafe.Pointer(p)))
	}
}

func isVKDownFH(vk uintptr) bool {
	ks, _, _ := procGetKeyStateFH.Call(vk)
	if (int16(ks) & ^int16(0x7FFF)) != 0 {
		return true
	}
	aks, _, _ := procGetAsyncKeyStateFH.Call(vk)
	return (int16(aks) & ^int16(0x7FFF)) != 0
}

// SetHighResTimer toggles 1ms Windows multimedia timer resolution for this process.
// Flash 19's 25fps (40ms) frame scheduler drifts to 46.875ms (~21fps) under Windows' default
// 15.625ms tick; enabling 1ms precision while foreground keeps 40ms frame pacing rock-steady.
func SetHighResTimer(enable bool) bool {
	if enable {
		r, _, _ := procTimeBeginPeriod.Call(1)
		return r == 0
	}
	r, _, _ := procTimeEndPeriod.Call(1)
	return r == 0
}

// GetWMode returns the active Flash ActiveX WMode ("Window" | "Direct" | "GPU" | "Opaque" | "Transparent").
func (h *Host) GetWMode() (string, error) {
	var s string
	var hr uintptr
	ok := h.runOnUI(func() {
		if h.flash == 0 {
			hr = ePointer
			return
		}
		s, hr = h.getBSTRProp(40) // IShockwaveFlash::get_WMode
	})
	if !ok {
		return "", errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return "", fmt.Errorf("get_WMode failed: 0x%08X", uint32(hr))
	}
	return s, nil
}

// NormalizeFlashQuality maps user-facing quality identifiers to Flash ActiveX Quality2 BSTR values.
// Unspecified or unrecognized values default to "High" (4x4 vector AA + static bitmap smoothing)
// to avoid accidentally engaging "Best"'s costly per-frame animated bitmap resampling.
func NormalizeFlashQuality(q string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "low":
		return "Low"
	case "medium", "med":
		return "Medium"
	case "best":
		return "Best"
	default:
		return "High"
	}
}

// SetQuality2 hot-switches Flash 19's native Stage.quality ("Low" | "Medium" | "High" | "Best")
// live without reloading or disconnecting the game.
// Note: Flash 19 ActiveX's put_Quality2("High") has a known quirk where it fails to clear
// CorePlayer's internal best-quality flag after "Best" was set; pairing it with
// IShockwaveFlash::SetVariable("_quality", UPPER) ensures clean bidirectional switching across all 4 tiers.
func (h *Host) SetQuality2(quality string) error {
	q := NormalizeFlashQuality(quality)
	upper := strings.ToUpper(q)
	var hr uintptr
	ok := h.runOnUI(func() {
		if h.flash == 0 {
			hr = ePointer
			return
		}
		hr = h.putBSTRProp(57, q) // IShockwaveFlash::put_Quality2
		bn := toBSTR("_quality")
		bv := toBSTR(upper)
		comCall(h.flash, 65, bn, bv) // IShockwaveFlash::SetVariable("_quality", "LOW"|"MEDIUM"|"HIGH"|"BEST")
		freeBSTR(bn)
		freeBSTR(bv)
	})
	if !ok {
		return errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return fmt.Errorf("put_Quality2(%s) failed: 0x%08X", q, uint32(hr))
	}
	return nil
}

// GetQuality2 returns the current Flash 19 stage quality ("Low" | "Medium" | "High" | "Best").
// Prefers GetVariable("_quality") because ActiveX get_Quality2() maps internal "BEST" to "High".
func (h *Host) GetQuality2() (string, error) {
	var s string
	var hr uintptr
	ok := h.runOnUI(func() {
		if h.flash == 0 {
			hr = ePointer
			return
		}
		bn := toBSTR("_quality")
		var bv uintptr
		vhr := comCall(h.flash, 66, bn, uintptr(unsafe.Pointer(&bv))) // IShockwaveFlash::GetVariable
		freeBSTR(bn)
		if hrSucceeded(vhr) && bv != 0 {
			raw := strings.TrimSpace(fromBSTR(bv))
			freeBSTR(bv)
			if raw != "" {
				s = NormalizeFlashQuality(raw)
				hr = sOK
				return
			}
		} else if bv != 0 {
			freeBSTR(bv)
		}
		s, hr = h.getBSTRProp(56) // fallback: IShockwaveFlash::get_Quality2
	})
	if !ok {
		return "", errors.New("host closed")
	}
	if !hrSucceeded(hr) {
		return "", fmt.Errorf("get_Quality2 failed: 0x%08X", uint32(hr))
	}
	return s, nil
}

func isWindowVisible(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	r, _, _ := procIsWindowVisibleFH.Call(hwnd)
	return r != 0
}

// setWindowCloaked sets DWMWA_CLOAK on a top-level Win32 popup so DWM omits it from desktop
// composition while still allowing Win32 WS_VISIBLE + synchronous WM_PAINT / BitBlt updates.
func setWindowCloaked(hwnd uintptr, cloaked bool) bool {
	if hwnd == 0 || procDwmSetWindowAttrFH.Find() != nil {
		return false
	}
	var val int32
	if cloaked {
		val = 1
	}
	hr, _, _ := procDwmSetWindowAttrFH.Call(hwnd, dwmwaCloakFH, uintptr(unsafe.Pointer(&val)), unsafe.Sizeof(val))
	return hr == 0
}

func isWindowCloaked(hwnd uintptr) bool {
	if hwnd == 0 || procDwmGetWindowAttrFH.Find() != nil {
		return false
	}
	var val int32
	hr, _, _ := procDwmGetWindowAttrFH.Call(hwnd, dwmwaCloakedFH, uintptr(unsafe.Pointer(&val)), unsafe.Sizeof(val))
	return hr == 0 && val != 0
}

func (h *Host) setCloakedOnUI(cloaked bool) {
	if h == nil || h.hwnd == 0 {
		if h != nil {
			h.dwmCloaked = false
		}
		return
	}
	if !cloaked && !h.dwmCloaked {
		return
	}
	if cloaked && h.dwmCloaked {
		return
	}
	if setWindowCloaked(h.hwnd, cloaked) {
		h.dwmCloaked = cloaked
	} else if !cloaked {
		h.dwmCloaked = false
	}
}

func (h *Host) syncRedrawVisibleOnUI() {
	if h == nil || h.hwnd == 0 || !isWindowVisible(h.hwnd) {
		return
	}
	if child := h.flashChildHWNDOnUI(); child != 0 {
		var rcHost, rcChild rect
		procGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&rcHost)))
		procGetClientRect.Call(child, uintptr(unsafe.Pointer(&rcChild)))
		// On a strict 5:3 stage the Flash ActiveX child covers 100% of h.hwnd; paint child ONCE
		// directly instead of triggering two full-resolution software rasterizations (RDW_ALLCHILDREN + child).
		if rcChild.Right-rcChild.Left >= rcHost.Right-rcHost.Left && rcChild.Bottom-rcChild.Top >= rcHost.Bottom-rcHost.Top {
			procRedrawWindow.Call(child, 0, 0, rdwInvalidate|rdwUpdatenow)
			ClearPendingPaintForWindowOnUI(child)
			return
		}
	}
	procRedrawWindow.Call(h.hwnd, 0, 0, rdwInvalidate|rdwAllChildren|rdwUpdatenow)
	ClearPendingPaintForWindowOnUI(h.hwnd)
}

func (h *Host) bounceShowAllOnUI() {
	if h == nil || h.flash == 0 || h.scaleHealing {
		return
	}
	comCall(h.flash, 14, uintptr(ScaleModeExactFit))
	comCall(h.flash, 14, uintptr(ScaleModeShowAll))
	h.putBSTRProp(49, "ShowAll")
	h.putBSTRProp(43, "")
	h.salignCleared = true
	h.resizeFlashToClientWithOpts(true)
}

func isWindowIconic(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	r, _, _ := procIsIconicFH.Call(hwnd)
	return r != 0
}

// computeOffscreenParkPos returns virtual-desktop coordinates strictly outside all monitors
// (while staying away from Windows' -32000 iconic sentinel) for pseudo-minimized capture windows.
func computeOffscreenParkPos(w, h int) (int, int) {
	vx, _, _ := procGetSystemMetricsFH.Call(smXVirtualScreenFH)
	vy, _, _ := procGetSystemMetricsFH.Call(smYVirtualScreenFH)
	virtX := int(int32(vx))
	virtY := int(int32(vy))
	offX := virtX - w - 200
	if offX > -16000 {
		offX = -16000
	}
	offY := virtY - h - 200
	if offY > -16000 {
		offY = -16000
	}
	return offX, offY
}

func isWindowTopMost(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	ex, _, _ := procGetWindowLongW.Call(hwnd, gwlExStyle)
	return (ex & wsExTopMost) != 0
}

// isBehindInZOrder reports whether target sits strictly after (behind) reference in desktop Z-order.
func isBehindInZOrder(target, reference uintptr) bool {
	if target == 0 || reference == 0 || target == reference {
		return false
	}
	// O(1) fast path: an active foreground worker sits 1-2 HWNDs ABOVE ownerHWND (reference).
	// Scanning upward via GW_HWNDPREV avoids walking 1,000+ desktop windows downward to confirm false.
	cur := reference
	for i := 0; i < 32 && cur != 0; i++ {
		prev, _, _ := procGetWindow.Call(cur, gwHwndPrev)
		if prev == target {
			return false
		}
		if prev == 0 {
			break
		}
		cur = prev
	}
	cur = reference
	for i := 0; i < 4096 && cur != 0; i++ {
		next, _, _ := procGetWindow.Call(cur, gwHwndNext)
		if next == target {
			return true
		}
		cur = next
	}
	return false
}

// insertAfterAboveOwner finds the exact hwndInsertAfter needed to place self directly above owner
// (and above any outgoing sibling Flash host window during seamless tab handoffs) in the non-topmost
// Z-order band, without leaping over unrelated external apps, overlays, or an open Settings window.
func insertAfterAboveOwner(self, owner uintptr) uintptr {
	if owner == 0 {
		return hwndTop
	}
	cur := owner
	for i := 0; i < 64; i++ {
		prev, _, _ := procGetWindow.Call(cur, gwHwndPrev)
		if prev == 0 {
			return hwndTop
		}
		if prev == self || windowClassName(prev) == flashHostWindowClass {
			cur = prev
			continue
		}
		if isWindowTopMost(prev) {
			return hwndTop
		}
		return prev
	}
	return hwndTop
}

func windowClassName(hwnd uintptr) string {
	if hwnd == 0 {
		return ""
	}
	var buf [128]uint16
	n, _, _ := procGetClassNameW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func isChildWindow(parent, child uintptr) bool {
	if parent == 0 || child == 0 {
		return false
	}
	r, _, _ := procIsChildFH.Call(parent, child)
	return r != 0
}

// canSafelyActivateFocus returns true only when transferring OS foreground focus to this worker
// will not steal input from unrelated external apps or our own Settings dialog.
func canSafelyActivateFocus(self, owner uintptr) bool {
	fg, _, _ := procGetForegroundWindowFH.Call()
	if fg == 0 || fg == self || fg == owner {
		return true
	}
	if owner != 0 {
		fgOwner, _, _ := procGetWindow.Call(fg, gwOwner)
		if fgOwner == owner && windowClassName(fg) != settingsWindowClassFH {
			return true
		}
	}
	return false
}

func (h *Host) flashChildHWNDOnUI() uintptr {
	if h.cachedChildHWND != 0 {
		if ok, _, _ := procIsWindow.Call(h.cachedChildHWND); ok != 0 {
			return h.cachedChildHWND
		}
		h.cachedChildHWND = 0
		h.subclassedChildHWND = 0
	}
	var child uintptr
	if h.inPlace != 0 {
		comCall(h.inPlace, 3, uintptr(unsafe.Pointer(&child))) // IOleWindow::GetWindow
	}
	if child == 0 && h.hwnd != 0 {
		child, _, _ = procGetWindow.Call(h.hwnd, gwChild)
	}
	if child != 0 && child != h.hwnd {
		h.cachedChildHWND = child
	}
	return child
}

// uiActivateAndFocusChildOnUI performs OLE UI-activation (OLEIVERB_UIACTIVATE) if not yet UI-active,
// notifies IOleInPlaceActiveObject::OnFrameWindowActivate(TRUE), and directs Win32 keyboard focus
// onto the embedded MacromediaFlashPlayerActiveX child HWND so Flash 19 dispatches AS3 Event.ACTIVATE
// (clearing DDTank's dimmed inactive state) and accepts immediate keyboard input without a mouse click.
func (h *Host) uiActivateAndFocusChildOnUI() {
	if h == nil || h.hwnd == 0 || h.hiddenOwned || h.parkedBackground || h.offscreen {
		return
	}
	if h.oleObj != 0 && h.site != nil && h.site.activeObj == 0 {
		var rc rect
		if h.hasObjRect {
			rc = h.lastObjRect
		} else {
			procGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&rc)))
		}
		comCall(h.oleObj, 11, oleiverbUIActivate, 0, uintptr(unsafe.Pointer(h.site)), 0, h.hwnd, uintptr(unsafe.Pointer(&rc)))
		if !h.scaleHealing && h.proportionalScale {
			h.checkScaleGuardOnUI()
		}
	}
	if h.site != nil && h.site.activeObj != 0 {
		comCall(h.site.activeObj, 6, 1) // IOleInPlaceActiveObject::OnFrameWindowActivate(TRUE)
	}
	target := h.hwnd
	if child := h.flashChildHWNDOnUI(); child != 0 {
		target = child
	}
	if cur, _, _ := procGetFocusFH.Call(); cur != target {
		procSetFocusFH.Call(target)
	}
}

// onWindowDeactivatedOnUI runs when WM_ACTIVATE(WA_INACTIVE) arrives, ensuring this worker cleanly
// relinquishes thread focus (delivering WM_KILLFOCUS -> AS3 Event.DEACTIVATE) whenever another window
// (sibling worker, sidebar input, Settings dialog, or external app) becomes active.
func (h *Host) onWindowDeactivatedOnUI() {
	if h == nil || h.hwnd == 0 {
		return
	}
	if h.site != nil && h.site.activeObj != 0 {
		comCall(h.site.activeObj, 6, 0) // IOleInPlaceActiveObject::OnFrameWindowActivate(FALSE)
	}
	if cur, _, _ := procGetFocusFH.Call(); cur != 0 && (cur == h.hwnd || isChildWindow(h.hwnd, cur)) {
		procSetFocusFH.Call(0)
	}
}

// deactivateForBackgroundOnUI deterministically clears both Win32 focus and OLE UI-active state when
// a worker transitions to the hidden background pool, guaranteeing strict single-active-window mutual exclusion.
func (h *Host) deactivateForBackgroundOnUI() {
	if h == nil || h.hwnd == 0 {
		return
	}
	if cur, _, _ := procGetFocusFH.Call(); cur != 0 && (cur == h.hwnd || isChildWindow(h.hwnd, cur)) {
		procSetFocusFH.Call(0)
	}
	if h.site != nil && h.site.activeObj != 0 {
		comCall(h.site.activeObj, 6, 0) // IOleInPlaceActiveObject::OnFrameWindowActivate(FALSE)
	}
	if h.inPlace != 0 {
		comCall(h.inPlace, 6) // IOleInPlaceObject::UIDeactivate
	}
}

func (h *Host) activateForegroundAndFocusOnUI() bool {
	if h == nil || h.hwnd == 0 || h.hiddenOwned || h.parkedBackground || h.offscreen || !isWindowVisible(h.hwnd) {
		return false
	}
	if !canSafelyActivateFocus(h.hwnd, h.ownerHWND) {
		return false
	}
	fg, _, _ := procGetForegroundWindowFH.Call()
	if fg != h.hwnd {
		procSetForegroundWindowFH.Call(h.hwnd)
		fg, _, _ = procGetForegroundWindowFH.Call()
	}
	if fg != h.hwnd {
		return false
	}
	h.uiActivateAndFocusChildOnUI()
	return true
}

// yieldForegroundOnUI runs on the currently foreground worker's UI thread when switching away
// via shortcut, directly handing OS foreground to the newly shown targetHWND in 1 kernel hop.
func (h *Host) yieldForegroundOnUI(targetPID uint32, targetHWND uintptr) {
	if h == nil || h.hwnd == 0 {
		return
	}
	fg, _, _ := procGetForegroundWindowFH.Call()
	if fg != h.hwnd {
		return
	}
	h.noteFocusRequestOnUI("yield", targetHWND, targetPID)
	if targetPID != 0 {
		procAllowSetForegroundWindowFH.Call(uintptr(targetPID))
	} else {
		procAllowSetForegroundWindowFH.Call(asfwAnyFH)
	}
	if targetHWND != 0 && isWindowVisible(targetHWND) {
		procSetForegroundWindowFH.Call(targetHWND)
		procPostMessageW.Call(targetHWND, WmHostActivateFocus, 0, 0)
	}
}

// FocusedHWND returns the current Win32 focus HWND on this host's UI thread (0 if unfocused).
func (h *Host) FocusedHWND() uintptr {
	if h == nil {
		return 0
	}
	var focused uintptr
	h.runOnUI(func() {
		focused, _, _ = procGetFocusFH.Call()
	})
	return focused
}

// IsUIActive reports whether the embedded Flash ActiveX object currently holds OLE UI-active state.
func (h *Host) IsUIActive() bool {
	if h == nil {
		return false
	}
	var active bool
	h.runOnUI(func() {
		active = h.site != nil && h.site.activeObj != 0
	})
	return active
}

func (h *Host) setInteractiveCloakedOnUI(v bool) {
	if h == nil {
		return
	}
	h.interactiveCloaked = v
	h.interactiveCloakAtom.Store(v)
}

func getMonitorFullBounds(hwnd uintptr) (rect, bool) {
	var hMon uintptr
	if hwnd != 0 {
		hMon, _, _ = procMonitorFromWindow.Call(hwnd, monitorDefaultNear)
	}
	if hMon == 0 {
		hMon, _, _ = procMonitorFromPoint.Call(0, monitorDefaultPrim)
	}
	if hMon == 0 {
		return rect{}, false
	}
	var mi monitorInfo
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	ok, _, _ := procGetMonitorInfoW.Call(hMon, uintptr(unsafe.Pointer(&mi)))
	if ok == 0 {
		return rect{}, false
	}
	return mi.RcMonitor, true
}

func clampCloakedPosToMonitor(refHWND uintptr, x, y, w, h int) (int, int) {
	mon, ok := getMonitorFullBounds(refHWND)
	if !ok || mon.Right <= mon.Left || mon.Bottom <= mon.Top {
		return x, y
	}
	minX := int(mon.Left)
	minY := int(mon.Top)
	maxX := int(mon.Right) - w
	maxY := int(mon.Bottom) - h
	if maxX < minX {
		maxX = minX
	}
	if maxY < minY {
		maxY = minY
	}
	if x < minX {
		x = minX
	} else if x > maxX {
		x = maxX
	}
	if y < minY {
		y = minY
	} else if y > maxY {
		y = maxY
	}
	return x, y
}

// NeedsDirectNativeRepair checks (without COM or UI-thread hops) whether a supposed-visible
// DirectNative host window lost visibility, owner attachment, remained proxy-cloaked, or slipped behind ownerHWND.
func (h *Host) NeedsDirectNativeRepair(ownerHWND uintptr) bool {
	if h == nil || h.hwnd == 0 {
		return false
	}
	if h.interactiveCloakAtom.Load() {
		return true
	}
	if !isWindowVisible(h.hwnd) {
		return true
	}
	if ownerHWND != 0 {
		curOwner, _, _ := procGetWindow.Call(h.hwnd, gwOwner)
		if curOwner != ownerHWND {
			return true
		}
		if isBehindInZOrder(h.hwnd, ownerHWND) {
			return true
		}
	}
	return false
}

// ApplyInteractiveProxyRect keeps an active foreground worker DWM-cloaked and strictly inside
// monitor bounds while the outer shell smoothly composites its live GDI surface during an active
// move/resize drag. When sharpenResize is true (on a mid-drag pause), it synchronously rasterizes
// a crisp native vector frame at the paused dimensions while still cloaked and notifies ownerHWND.
func (h *Host) ApplyInteractiveProxyRect(ownerHWND uintptr, screenX, screenY, width, height int, sharpenResize bool, onResizeBegin, onResizeEnd func()) bool {
	if h == nil || h.hwnd == 0 {
		return false
	}
	var cloaked bool
	h.runOnUI(func() {
		if h.hwnd == 0 || !isWindowVisible(h.hwnd) || h.hiddenOwned || h.parkedBackground || h.offscreen || h.scaleHealing || h.scaleHealCloaked {
			if h.interactiveCloaked {
				h.setInteractiveCloakedOnUI(false)
				if !h.scaleHealCloaked {
					h.setCloakedOnUI(false)
				}
			}
			return
		}
		if ownerHWND != 0 {
			h.ownerHWND = ownerHWND
		}
		h.setCloakedOnUI(true)
		if !h.dwmCloaked {
			h.setInteractiveCloakedOnUI(false)
			return
		}
		h.setInteractiveCloakedOnUI(true)
		cloaked = true

		var curRC rect
		procGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&curRC)))
		curW := int(curRC.Right - curRC.Left)
		curH := int(curRC.Bottom - curRC.Top)
		targetW, targetH := curW, curH
		doResize := false
		if sharpenResize && width > 0 && height > 0 {
			reqW, reqH := width, height
			if mon, ok := getMonitorFullBounds(h.ownerHWND); ok {
				monW := int(mon.Right - mon.Left)
				monH := int(mon.Bottom - mon.Top)
				if monW > 0 && monH > 0 && (reqW > monW || reqH > monH) {
					if reqW > monW {
						reqW = monW
					}
					if reqH > monH {
						reqH = monH
					}
					reqW, reqH = FitExactAspect(reqW, reqH, h.designW, h.designH)
				}
			}
			if reqW > 0 && reqH > 0 && (reqW != curW || reqH != curH) {
				targetW, targetH = reqW, reqH
				doResize = true
			}
		}

		clampX, clampY := clampCloakedPosToMonitor(h.ownerHWND, screenX, screenY, targetW, targetH)
		var winRC rect
		procGetWindowRectFH.Call(h.hwnd, uintptr(unsafe.Pointer(&winRC)))

		if doResize {
			if onResizeBegin != nil {
				onResizeBegin()
			}
			procSetWindowPos.Call(
				h.hwnd,
				0,
				uintptr(int32(clampX)),
				uintptr(int32(clampY)),
				uintptr(targetW),
				uintptr(targetH),
				swpNoZOrder|swpNoActivate|swpNoOwnerZOrder,
			)
			wantObj := rect{Right: int32(targetW), Bottom: int32(targetH)}
			if !h.hasObjRect || h.lastObjRect != wantObj {
				h.checkScaleGuardOnUI()
				h.resizeFlashToClient()
			}
			if !h.scaleHealing {
				h.syncRedrawVisibleOnUI()
			}
			if onResizeEnd != nil {
				onResizeEnd()
			}
			if h.ownerHWND != 0 {
				procPostMessageW.Call(h.ownerHWND, WmShellProxyFrameReady, h.hwnd, 0)
			}
		} else if int(winRC.Left) != clampX || int(winRC.Top) != clampY {
			procSetWindowPos.Call(
				h.hwnd,
				0,
				uintptr(int32(clampX)),
				uintptr(int32(clampY)),
				0,
				0,
				swpNoSize|swpNoZOrder|swpNoActivate|swpNoOwnerZOrder,
			)
		}
	})
	return cloaked
}

// ApplyDirectNativeRect presents this Flash host directly on screen as a borderless Owned popup
// over the main shell's exact 5:3 stage area. Native hardware keyboard/mouse/IME go directly
// to Flash 19 with 0.0ms forwarding latency and two-phase StageReferance self-healing.
func (h *Host) ApplyDirectNativeRect(ownerHWND uintptr, screenX, screenY, width, height int, activateFocus bool) {
	h.ApplyDirectNativeRectWithHooks(ownerHWND, screenX, screenY, width, height, activateFocus, nil, nil)
}

func (h *Host) ApplyDirectNativeRectWithHooks(ownerHWND uintptr, screenX, screenY, width, height int, activateFocus bool, onResizeBegin, onResizeEnd func()) {
	if h == nil || h.hwnd == 0 || width <= 0 || height <= 0 {
		return
	}
	h.runOnUI(func() {
		if h.hwnd == 0 {
			return
		}
		if ownerHWND != 0 {
			h.ownerHWND = ownerHWND
		}

		if activateFocus {
			h.noteFocusRequestOnUI("layout", 0, 0)
		}
		// Attach OwnerHWND dynamically so Windows keeps this popup cleanly above mainHWND (and below other apps)
		// without cross-process SetParent AttachThreadInput deadlock.
		ownerChanged := false
		if h.ownerHWND != 0 {
			curOwner, _, _ := procGetWindowLongPtrW.Call(h.hwnd, gwlpHwndParent)
			if curOwner != h.ownerHWND {
				procSetWindowLongPtrW.Call(h.hwnd, gwlpHwndParent, h.ownerHWND)
				ownerChanged = true
			}
		}

		// Clear WS_EX_NOACTIVATE so Flash 19 receives genuine OS keyboard focus & 100% responsive input
		exStyle, _, _ := procGetWindowLongW.Call(h.hwnd, gwlExStyle)
		wantEx := (exStyle | wsExToolWindow) &^ wsExNoActivate
		styleChanged := wantEx != exStyle
		if styleChanged {
			procSetWindowLongPtrW.Call(h.hwnd, gwlExStyle, wantEx)
		}

		wasHiddenOwned := h.hiddenOwned
		wasParkedBg := h.parkedBackground
		wasResizedHidden := h.resizedWhileHidden
		wasInteractiveCloaked := h.interactiveCloaked
		h.setInteractiveCloakedOnUI(false)
		h.hiddenOwned = false
		h.parkedBackground = false
		h.resizedWhileHidden = false

		modeChanged := !h.proportionalScale || h.offscreen
		if modeChanged {
			h.proportionalScale = true
			h.offscreen = false
		}
		if modeChanged || wasHiddenOwned || wasParkedBg || !h.scaleGuardActive {
			h.syncScaleGuardTimerOnUI()
		}

		wasVisible := isWindowVisible(h.hwnd)
		behindOwner := h.ownerHWND != 0 && isBehindInZOrder(h.hwnd, h.ownerHWND)

		var prevRC rect
		procGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&prevRC)))
		sizeChanged := int(prevRC.Right-prevRC.Left) != width || int(prevRC.Bottom-prevRC.Top) != height

		// Guard ScaleMode BEFORE SetWindowPos triggers WM_SIZE so a session that booted in NoScale
		// at 1000x600 switches cleanly to ShowAll before its HWND expands to (width x height).
		if sizeChanged || modeChanged || !wasVisible || wasHiddenOwned || wasParkedBg {
			h.checkScaleGuardOnUI()
		}

		// Pre-size AND bounce ExactFit->ShowAll while STILL hidden when transitioning from
		// hidden (1000x600 parked/boot) -> visible (width x height), so childHWND,
		// ObjectRects, and Flash's ShowAll transform reach final dimensions BEFORE SWP_SHOWWINDOW!
		bouncedBeforeShow := false
		if !wasVisible {
			if sizeChanged {
				procSetWindowPos.Call(
					h.hwnd,
					0,
					uintptr(int32(screenX)),
					uintptr(int32(screenY)),
					uintptr(width),
					uintptr(height),
					swpNoZOrder|swpNoActivate|swpNoOwnerZOrder,
				)
				h.checkScaleGuardOnUI()
				h.resizeFlashToClient()
			}
			if (sizeChanged || wasResizedHidden) && !h.scaleHealing && h.flash != 0 {
				h.bounceShowAllOnUI()
				bouncedBeforeShow = true
			}
		}

		// Cloak via DWMWA_CLOAK before exposing an invisible window with SWP_SHOWWINDOW:
		// Win32 treats the window as WS_VISIBLE so Flash synchronously rasterizes the complete
		// full-resolution, un-dimmed frame during RedrawWindow, while DWM withholds composition
		// until uncloak — eliminating any brief 1000x600 top-left flash.
		keepCloakedForHeal := false
		if !wasVisible || wasInteractiveCloaked {
			h.setCloakedOnUI(true)
			defer func() {
				if !keepCloakedForHeal {
					h.scaleHealCloaked = false
					h.setCloakedOnUI(false)
				}
			}()
		}

		resizingHooked := false
		if sizeChanged && onResizeBegin != nil {
			onResizeBegin()
			resizingHooked = true
			defer func() {
				if resizingHooked && onResizeEnd != nil {
					onResizeEnd()
				}
			}()
		}

		// Step A: ALWAYS show and place directly above ownerHWND with SWP_NOACTIVATE | SWP_NOOWNERZORDER first.
		// Calling SetWindowPos(HWND_TOP, SWP_SHOWWINDOW) without SWP_NOACTIVATE from a cross-process worker
		// triggers Windows' Foreground Lock when mainHWND/WebView2 holds focus, silently dropping h.hwnd
		// behind mainHWND (producing a #FAFAFA white screen until the user clicks).
		needZOrder := !wasVisible || ownerChanged || styleChanged || modeChanged || behindOwner
		flags := uintptr(swpShowWindow | swpNoActivate | swpNoOwnerZOrder)
		if sizeChanged && (!wasVisible || modeChanged || wasHiddenOwned || wasParkedBg) {
			flags |= swpNoCopyBits
		}
		insertAfter := uintptr(hwndTop)
		if needZOrder {
			insertAfter = insertAfterAboveOwner(h.hwnd, h.ownerHWND)
			if ownerChanged || styleChanged || modeChanged || !wasVisible {
				flags |= swpFrameChanged
			}
		} else {
			flags |= swpNoZOrder
		}

		procSetWindowPos.Call(
			h.hwnd,
			insertAfter,
			uintptr(int32(screenX)),
			uintptr(int32(screenY)),
			uintptr(width),
			uintptr(height),
			flags,
		)
		// Safety net: verify Z-order immediately when changing Z-order in case the sibling above ownerHWND vanished mid-call.
		if needZOrder && h.ownerHWND != 0 && isBehindInZOrder(h.hwnd, h.ownerHWND) {
			procSetWindowPos.Call(
				h.hwnd,
				hwndTop,
				0, 0, 0, 0,
				swpNoMove|swpNoSize|swpNoActivate|swpNoOwnerZOrder,
			)
		}

		wasPaintHidden := h.paintHidden.Load()
		// Re-enable full-rate foreground Flash painting ONLY AFTER h.hwnd has reached final (width x height) & ShowAll
		// (and while still DWM-cloaked on hidden->visible transitions).
		h.SetPaintHidden(false)
		h.SetBackgroundCapturePaintCap(false)

		if sizeChanged || modeChanged || !wasVisible || wasHiddenOwned || wasParkedBg {
			wantObj := rect{Right: int32(width), Bottom: int32(height)}
			wmSizeAlreadySynced := wasVisible && !modeChanged && !wasHiddenOwned && !wasParkedBg && h.hasObjRect && h.lastObjRect == wantObj
			if !wmSizeAlreadySynced {
				h.checkScaleGuardOnUI()
				h.resizeFlashToClient()
			}
			// Only bounce ExactFit -> ShowAll when dimensions changed from hidden/parked boot/resize
			// and not already bounced prior to show (or if pre-show bounce ran while paintHidden suppressed invalidation).
			if (!bouncedBeforeShow || wasPaintHidden) && ((sizeChanged && (!wasVisible || wasHiddenOwned || wasParkedBg)) || wasResizedHidden) && !h.scaleHealing && h.flash != 0 {
				h.bounceShowAllOnUI()
			}
		}

		// If ScaleHeal is currently running (1000x600 NoScale reset during login), keep the popup
		// DWM-cloaked until finishScaleHealOnUI() expands back to full size and paints the first frame.
		if h.scaleHealing && h.borderlessPopup {
			h.setCloakedOnUI(true)
			h.scaleHealCloaked = true
			keepCloakedForHeal = true
		}

		// Step B: Claim OS foreground & UI-activate Flash BEFORE synchronous RedrawWindow so:
		//   1) 1-hop foreground handoff from the previous worker completes in <1ms;
		//   2) AS3 Event.ACTIVATE removes DDTank's dim mask BEFORE the very first painted frame!
		focusedNow := false
		if activateFocus {
			focusedNow = h.activateForegroundAndFocusOnUI()
		}
		if (!wasVisible || sizeChanged || wasInteractiveCloaked) && !h.scaleHealing {
			h.syncRedrawVisibleOnUI()
		}
		if resizingHooked {
			resizingHooked = false
			if onResizeEnd != nil {
				onResizeEnd()
			}
		}
		if activateFocus && !focusedNow {
			h.activateForegroundAndFocusOnUI()
		} else if focusedNow {
			h.uiActivateAndFocusChildOnUI()
		}

		// Explicitly uncloak BEFORE signaling main shell so the incoming window is 100% visible,
		// freshly painted, and sitting directly above the outgoing window when handoff completes.
		if (!wasVisible || wasInteractiveCloaked) && !keepCloakedForHeal {
			h.scaleHealCloaked = false
			h.setCloakedOnUI(false)
		}
		if !keepCloakedForHeal && h.ownerHWND != 0 && (ownerChanged || !wasVisible || wasInteractiveCloaked || wasHiddenOwned || wasParkedBg) {
			procPostMessageW.Call(h.ownerHWND, WmShellWorkerPresented, h.hwnd, 0)
		}
	})
}

// HideOwned hides the worker window cleanly on the UI thread, deterministically releases focus & OLE UI-active
// state so the game immediately enters its non-active background mode, parks its size at exact DesignWidth x DesignHeight
// (1000x600) so any background SWF/StageReferance transition natively sees 1000x600, and detaches OwnerHWND so
// hidden background sessions never interfere with foreground Z-order or focus.
func (h *Host) HideOwned() {
	if h == nil || h.hwnd == 0 {
		return
	}
	h.runOnUI(func() {
		if h.hwnd == 0 {
			return
		}
		if h.proportionalScale {
			h.checkScaleGuardOnUI()
		}
		h.noteFocusRequestOnUI("hide", 0, 0)
		// Never let hiding the active foreground popup drop OS GetForegroundWindow() to NULL (0):
		// if no sibling worker has claimed foreground yet (e.g. switching to a still-loading session or closing),
		// hand OS foreground cleanly back to ownerHWND (mainHWND) before hiding!
		if h.ownerHWND != 0 && isWindowVisible(h.ownerHWND) {
			if fg, _, _ := procGetForegroundWindowFH.Call(); fg == h.hwnd {
				procAllowSetForegroundWindowFH.Call(asfwAnyFH)
				procSetForegroundWindowFH.Call(h.ownerHWND)
			}
		}
		h.hiddenOwned = true
		h.parkedBackground = false
		h.hiddenScaleTick = 0
		// 1. Always hide at current dimensions FIRST (SWP_NOSIZE) before deactivating or changing styles/quality
		//    so DWM removes the outgoing window cleanly with zero intermediate dimmed or shrinking frames.
		procSetWindowPos.Call(
			h.hwnd,
			0, 0, 0, 0, 0,
			swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpHideWindow,
		)
		h.scaleHealCloaked = false
		h.setInteractiveCloakedOnUI(false)
		h.setCloakedOnUI(false)
		h.SetBackgroundCapturePaintCap(false)
		if h.movieSettled.Load() {
			h.SetPaintHidden(true)
		}
		h.deactivateForBackgroundOnUI()
		exStyle, _, _ := procGetWindowLongW.Call(h.hwnd, gwlExStyle)
		wantEx := exStyle | wsExToolWindow | wsExNoActivate
		if wantEx != exStyle {
			procSetWindowLongPtrW.Call(h.hwnd, gwlExStyle, wantEx)
		}
		// 2. Only park at 1000x600 while the movie is STILL booting (before StageReferance has initialized
		//    and entered the game, or after LoadMovie reload). Once settled online, preserve the exact
		//    stage resolution so switching back never flashes a stale 1000x600 WMode="Direct" surface at top-left!
		if !h.movieSettled.Load() {
			procSetWindowPos.Call(
				h.hwnd,
				0, 0, 0, uintptr(h.designW), uintptr(h.designH),
				swpNoMove|swpNoZOrder|swpNoActivate,
			)
			h.resizedWhileHidden = true
			if !h.scaleHealing {
				h.resizeFlashToClient()
			}
		}
		curOwner, _, _ := procGetWindowLongPtrW.Call(h.hwnd, gwlpHwndParent)
		if curOwner != 0 {
			procSetWindowLongPtrW.Call(h.hwnd, gwlpHwndParent, 0)
		}
		h.syncScaleGuardTimerOnUI()
	})
}

// ParkCapturableBackground keeps a background (or pseudo-minimized) Flash host window WS_VISIBLE
// so DWM/WGC external capture tools can continuously read live frames and send PostMessage input
// without popping separate windows onto the desktop.
//
// When dockBehindOwner is true and ownerHWND is visible and non-iconic, the window parks at the exact
// stage rect (screenX, screenY, width, height) tucked directly BEHIND ownerHWND (inside a real monitor
// for rock-steady WMode="Direct" GPU presentation, yet 100% visually covered by the opaque main shell).
// Otherwise (e.g. main shell minimized -> pseudo-minimize), it detaches Owner and parks strictly outside
// all monitors at HWND_BOTTOM while keeping WS_VISIBLE and full stage dimensions intact.
func (h *Host) ParkCapturableBackground(ownerHWND uintptr, dockBehindOwner bool, screenX, screenY, width, height int) {
	if h == nil || h.hwnd == 0 {
		return
	}
	h.runOnUI(func() {
		if h.hwnd == 0 {
			return
		}
		h.scaleHealCloaked = false
		h.setInteractiveCloakedOnUI(false)
		h.setCloakedOnUI(false)
		h.SetPaintHidden(false)
		h.SetBackgroundCapturePaintCap(true)
		h.noteFocusRequestOnUI("park", 0, 0)
		// Hand OS foreground cleanly back to mainHWND before stepping out of foreground so
		// GetForegroundWindow() never drops to NULL when switching to a loading session.
		if ownerHWND != 0 && isWindowVisible(ownerHWND) && !isWindowIconic(ownerHWND) {
			if fg, _, _ := procGetForegroundWindowFH.Call(); fg == h.hwnd {
				procAllowSetForegroundWindowFH.Call(asfwAnyFH)
				procSetForegroundWindowFH.Call(ownerHWND)
			}
		}

		wasHiddenOwned := h.hiddenOwned
		wasResizedHidden := h.resizedWhileHidden
		h.hiddenOwned = false
		h.parkedBackground = true
		h.resizedWhileHidden = false

		modeChanged := !h.proportionalScale || h.offscreen
		if modeChanged {
			h.proportionalScale = true
			h.offscreen = false
		}

		// Relinquish Win32 keyboard focus without tearing down OLE UI-activation so Flash remains
		// responsive to PostMessage mouse/keyboard automation (matching an unfocused browser window).
		h.onWindowDeactivatedOnUI()

		// Clear GW_OWNER BEFORE placing behind ownerHWND or HWND_BOTTOM: Windows forbids an owned
		// popup from sitting behind its owner and would auto-hide it when the owner minimizes.
		ownerChanged := false
		curOwner, _, _ := procGetWindowLongPtrW.Call(h.hwnd, gwlpHwndParent)
		if curOwner != 0 {
			procSetWindowLongPtrW.Call(h.hwnd, gwlpHwndParent, 0)
			ownerChanged = true
		}

		exStyle, _, _ := procGetWindowLongW.Call(h.hwnd, gwlExStyle)
		wantEx := exStyle | wsExToolWindow | wsExNoActivate
		styleChanged := wantEx != exStyle
		if styleChanged {
			procSetWindowLongPtrW.Call(h.hwnd, gwlExStyle, wantEx)
		}

		var prevRC rect
		procGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&prevRC)))
		prevW := int(prevRC.Right - prevRC.Left)
		prevH := int(prevRC.Bottom - prevRC.Top)

		wantW, wantH := width, height
		if !h.movieSettled.Load() {
			wantW, wantH = h.designW, h.designH
		} else if wantW <= 0 || wantH <= 0 {
			if prevW > 0 && prevH > 0 {
				wantW, wantH = prevW, prevH
			} else {
				wantW, wantH = h.designW, h.designH
			}
		}

		behindMain := dockBehindOwner && ownerHWND != 0 && isWindowVisible(ownerHWND) && !isWindowIconic(ownerHWND)
		var targetX, targetY int
		var insertAfter uintptr
		if behindMain {
			targetX, targetY = screenX, screenY
			insertAfter = ownerHWND
		} else {
			targetX, targetY = computeOffscreenParkPos(wantW, wantH)
			insertAfter = hwndBottom
		}

		wasVisible := isWindowVisible(h.hwnd)
		sizeChanged := prevW != wantW || prevH != wantH
		if sizeChanged || modeChanged || !wasVisible || wasHiddenOwned {
			h.checkScaleGuardOnUI()
		}

		if !wasVisible && sizeChanged {
			procSetWindowPos.Call(
				h.hwnd,
				0,
				uintptr(int32(targetX)),
				uintptr(int32(targetY)),
				uintptr(wantW),
				uintptr(wantH),
				swpNoZOrder|swpNoActivate|swpNoOwnerZOrder,
			)
			h.checkScaleGuardOnUI()
			h.resizeFlashToClient()
		}

		flags := uintptr(swpShowWindow | swpNoActivate | swpNoOwnerZOrder)
		if ownerChanged || styleChanged || modeChanged || !wasVisible {
			flags |= swpFrameChanged
		}
		procSetWindowPos.Call(
			h.hwnd,
			insertAfter,
			uintptr(int32(targetX)),
			uintptr(int32(targetY)),
			uintptr(wantW),
			uintptr(wantH),
			flags,
		)
		if behindMain && !isBehindInZOrder(h.hwnd, ownerHWND) {
			procSetWindowPos.Call(
				h.hwnd,
				ownerHWND,
				0, 0, 0, 0,
				swpNoMove|swpNoSize|swpNoActivate|swpNoOwnerZOrder,
			)
		}

		if sizeChanged || modeChanged || !wasVisible || wasHiddenOwned {
			h.checkScaleGuardOnUI()
			h.resizeFlashToClient()
			if ((sizeChanged && (!wasVisible || wasHiddenOwned)) || wasResizedHidden) && !h.scaleHealing && h.flash != 0 {
				comCall(h.flash, 14, uintptr(ScaleModeExactFit))
				comCall(h.flash, 14, uintptr(ScaleModeShowAll))
				h.putBSTRProp(49, "ShowAll")
				h.putBSTRProp(43, "")
				h.resizeFlashToClientWithOpts(true)
			}
		}
		if !wasVisible {
			procRedrawWindow.Call(h.hwnd, 0, 0, rdwInvalidate|rdwAllChildren|rdwUpdatenow)
		}
		h.syncScaleGuardTimerOnUI()
	})
}

// NeedsParkedBackgroundRepair checks (without COM or UI-thread hops) whether a capturable parked
// background host lost WS_VISIBLE, accidentally kept GW_OWNER, drifted in front of ownerHWND, or
// failed to move off-screen when the main shell minimized.
func (h *Host) NeedsParkedBackgroundRepair(ownerHWND uintptr, dockBehindOwner bool, screenX, screenY, width, height int) bool {
	if h == nil || h.hwnd == 0 {
		return false
	}
	if !isWindowVisible(h.hwnd) {
		return true
	}
	if curOwner, _, _ := procGetWindow.Call(h.hwnd, gwOwner); curOwner != 0 {
		return true
	}
	var wr rect
	procGetWindowRectFH.Call(h.hwnd, uintptr(unsafe.Pointer(&wr)))
	curW := int(wr.Right - wr.Left)
	curH := int(wr.Bottom - wr.Top)
	wantW, wantH := width, height
	if !h.movieSettled.Load() {
		wantW, wantH = h.designW, h.designH
	} else if wantW <= 0 || wantH <= 0 {
		wantW, wantH = curW, curH
	}
	if wantW > 0 && wantH > 0 && (curW != wantW || curH != wantH) {
		return true
	}
	behindMain := dockBehindOwner && ownerHWND != 0 && isWindowVisible(ownerHWND) && !isWindowIconic(ownerHWND)
	if behindMain {
		if int(wr.Left) != screenX || int(wr.Top) != screenY {
			return true
		}
		return !isBehindInZOrder(h.hwnd, ownerHWND)
	}
	vx, _, _ := procGetSystemMetricsFH.Call(smXVirtualScreenFH)
	vy, _, _ := procGetSystemMetricsFH.Call(smYVirtualScreenFH)
	return int(wr.Right) > int(int32(vx)) && int(wr.Bottom) > int(int32(vy))
}

const (
	// Native 1:1 (1000x600) stage dimensions used for settled hidden background sessions.
	//
	// NEVER shrink a hidden Flash 19 ActiveX host below 1000x600 (e.g. 80x48 / 0.08x):
	// Flash scales GDI CreateFontIndirect lfHeight by (stagePixelW / 1000) and divides GDI glyph
	// metrics back by that ratio. At sub-1.0x micro sizes like 80x48, 12-16pt fonts hit GDI's 1px
	// floor (returning 2-3px glyph boxes -> 25-37.5px per char in stage coordinates), permanently
	// inflating background-measured TextFields by 2x-4.4x regardless of SimSun vs YaHei UI (causing
	// >3-char VIP nicknames to truncate with "..." and expand GradientText hitboxes over the
	// Transfer-Host button, and blowing up NPC ChatBall speech bubbles 4x+ across the screen).
	//
	// Zero-paint suppression (SetPaintHidden(true)) already drops background WM_PAINT/BitBlt to 0.0/s
	// at 1000x600 with identical CPU/RAM, while 1000x600 also caps 2K/4K backbuffers and keeps
	// StageReferance natively immune to any background NoScale transition.
	BgCompactWidth  = DefaultDesignWidth
	BgCompactHeight = DefaultDesignHeight
)

// CompactHiddenStage parks a settled, genuinely hidden (SW_HIDE) background Flash host at exact
// native 1000x600 (1.0x) with zero-paint suppression (SetPaintHidden(true)) and ScaleMode=ShowAll,
// so ActionScript logic, timers, GDI TextField layout, and StageReferance remain 100% exact while
// background WM_PAINT/BitBlt drops to 0.0/s and 2K/4K backbuffers stay capped at 1000x600.
func (h *Host) CompactHiddenStage() bool {
	if h == nil || h.hwnd == 0 {
		return false
	}
	compacted := false
	h.runOnUI(func() {
		if h.hwnd == 0 || !h.movieSettled.Load() || isWindowVisible(h.hwnd) || h.scaleHealing || h.parkedBackground {
			return
		}
		h.hiddenOwned = true
		h.hiddenScaleTick = 0
		if !h.proportionalScale || h.offscreen {
			h.proportionalScale = true
			h.offscreen = false
		}
		// Never resize unless Flash is confirmed in ShowAll mode.
		h.checkScaleGuardOnUI()
		if h.scaleHealing {
			return
		}
		mode, hr := h.getScaleModeOnUI()
		if !hrSucceeded(hr) || mode != ScaleModeShowAll {
			return
		}
		compactW, compactH := h.designW, h.designH
		if compactW <= 0 || compactH <= 0 {
			compactW, compactH = BgCompactWidth, BgCompactHeight
		}
		var prevRC rect
		procGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&prevRC)))
		if int(prevRC.Right-prevRC.Left) == compactW && int(prevRC.Bottom-prevRC.Top) == compactH {
			h.SetPaintHidden(true)
			h.syncScaleGuardTimerOnUI()
			compacted = true
			return
		}
		procSetWindowPos.Call(
			h.hwnd,
			0,
			0,
			0,
			uintptr(compactW),
			uintptr(compactH),
			swpNoMove|swpNoZOrder|swpNoActivate|swpNoOwnerZOrder,
		)
		h.resizedWhileHidden = true
		h.resizeFlashToClient()
		h.SetPaintHidden(true)
		h.syncScaleGuardTimerOnUI()
		compacted = true
	})
	return compacted
}

// PrepareHiddenStageSize pre-sizes a settled hidden background session to match the current stage
// dimensions while keeping it completely hidden, unfocused, and in ShowAll mode. This ensures even
// the very first switch to a background-launched account (or switching after resizing the main shell)
// already has its HWND, child HWND, and Direct3D swapchain at exact stage resolution.
func (h *Host) PrepareHiddenStageSize(screenX, screenY, width, height int) {
	if h == nil || h.hwnd == 0 || width <= 0 || height <= 0 {
		return
	}
	h.runOnUI(func() {
		if h.hwnd == 0 || !h.movieSettled.Load() || isWindowVisible(h.hwnd) || h.scaleHealing {
			return
		}
		h.hiddenOwned = true
		h.parkedBackground = false
		h.hiddenScaleTick = 0
		if !h.proportionalScale || h.offscreen {
			h.proportionalScale = true
			h.offscreen = false
		}
		var prevRC rect
		procGetClientRect.Call(h.hwnd, uintptr(unsafe.Pointer(&prevRC)))
		posAndSizeUnchanged := int(prevRC.Right-prevRC.Left) == width && int(prevRC.Bottom-prevRC.Top) == height
		// Flip to ShowAll BEFORE leaving 1000x600 so StageReferance never observes a non-1000x600 NoScale resize.
		h.checkScaleGuardOnUI()
		if h.scaleHealing {
			return
		}
		procSetWindowPos.Call(
			h.hwnd,
			0,
			uintptr(int32(screenX)),
			uintptr(int32(screenY)),
			uintptr(width),
			uintptr(height),
			swpNoZOrder|swpNoActivate|swpNoOwnerZOrder,
		)
		if !posAndSizeUnchanged {
			h.resizedWhileHidden = true
			h.checkScaleGuardOnUI()
			h.resizeFlashToClient()
		}
		h.syncScaleGuardTimerOnUI()
	})
}

// SetMovieSettled marks whether the loaded game SWF has completed startup StageReferance initialization
// (e.g. connected to game TCP / loaded PlayerProfile). Once true, HideOwned preserves current stage size
// so multi-account tab switches never shrink/re-expand the Direct3D swapchain, and ScaleGuard relaxes
// from 62.5Hz boot polling to event-driven / low-frequency steady guard (0Hz while hidden & zero-paint).
func (h *Host) SetMovieSettled(settled bool) {
	if h == nil {
		return
	}
	prev := h.movieSettled.Swap(settled)
	if settled && !prev {
		h.trimFastGuardPending.Store(true)
		// A worker launched in the background may never have been shown.
		h.postScaleCheck()
	}
}

// SetSyncLayoutHandler registers a callback fired on the UI thread when WmHostSyncLayout arrives.
func (h *Host) SetSyncLayoutHandler(fn func()) {
	if h == nil {
		return
	}
	h.onSyncLayout = fn
}

// SetHotkeys updates the packed shortcut bindings forwarded from DirectNative Flash to OwnerHWND.
func (h *Host) SetHotkeys(guidesPacked uint32) {
	if h == nil {
		return
	}
	h.hotkeyGuides.Store(guidesPacked)
}

// SetHotkeyBindings updates all packed app shortcut bindings forwarded from DirectNative Flash to OwnerHWND.
func (h *Host) SetHotkeyBindings(b HotkeyBindings) {
	if h == nil {
		return
	}
	h.hotkeyGuides.Store(b.ToggleGuides)
	h.hotkeySpeed.Store(b.ToggleSpeed)
	h.hotkeyPrevTab.Store(b.PrevSession)
	h.hotkeyNextTab.Store(b.NextSession)
	h.hotkeyPowerTable.Store(b.TogglePowerTable)
	h.hotkeySpeedPresetMask.Store(b.SpeedPresetMask)
}
