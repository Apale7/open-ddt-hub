//go:build windows

package shell

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/flashhost"
)

var (
	procBrowserParent    = modUser32.NewProc("GetParent")
	procBrowserSetParent = modUser32.NewProc("SetParent")
)

// Owned only by the shell UI thread. Worker geometry crosses the existing
// shared-memory boundary. The optional power table is painted inside the frame.
type gameWindow struct {
	frame    *detachedFrame
	view     SessionView
	power    gamePowerDock
	powerOn  bool
	rulerOn  bool
	noMargin bool
	retired  bool
	lastHost uintptr
}

// The manager marks a replacement before removing its session. Only the
// shell UI thread reads or writes the HWND-derived fields.
type frameRestart struct {
	oldID                              string
	placement                          account.Placement
	powerOn, rulerOn, noMargin, pinned bool
}

func (w *Window) restoreRestartedFrame(g *gameWindow) bool {
	raw, ok := w.restartingFrames.LoadAndDelete(g.view.AccountID)
	if !ok {
		return false
	}
	saved := raw.(*frameRestart)
	if saved.oldID == g.view.ID || saved.placement.AccountID == "" {
		return false
	}
	f := g.frame
	g.powerOn = saved.powerOn
	g.rulerOn = saved.rulerOn
	g.noMargin = saved.noMargin
	f.rulerOn = saved.rulerOn
	f.noMargin = saved.noMargin
	f.setPinned(saved.pinned)
	mi, ok := detachedMonitorInfo(w.mainHWND)
	if !ok {
		return true
	}
	pos := restorePlacement(f.hwnd, saved.placement, mi)
	f.placing = true
	procSetWindowPos.Call(f.hwnd, 0, uintptr(pos.Left), uintptr(pos.Top), uintptr(pos.Right-pos.Left), uintptr(pos.Bottom-pos.Top), swpNoZOrder|swpNoActivate)
	f.placing = false
	return true
}

// The guides are per-window. The optional match overlays instead follow the
// selected session, including when the main workbench is hidden.
func (w *Window) focusedStage(main StageLayoutInfo) StageLayoutInfo {
	if len(w.frames) != 0 {
		id, _ := w.mgr.ActiveSessionSummary()
		if g := w.frames[id]; g != nil {
			return g.frame.stage()
		}
	}
	if w.launchpadMode {
		return StageLayoutInfo{}
	}
	return main
}

func (w *Window) syncFocusedOverlaysOnUI(main StageLayoutInfo) {
	l := w.focusedStage(main)
	if l.MainHWND == 0 {
		w.hidePlaymodOverlayOnUI()
		w.hidePVPOverlayOnUI()
		return
	}
	w.syncPlaymodOverlayOnUI(l)
	w.syncPVPOverlayOnUI(l)
}

func (w *Window) sessionViews() []SessionView {
	m := w.mgr
	m.mu.RLock()
	defer m.mu.RUnlock()
	views := make([]SessionView, len(m.sessions))
	for i, ms := range m.sessions {
		views[i] = ms.view
	}
	return views
}

func (w *Window) createFrame(v SessionView, p account.Preferences) (*gameWindow, error) {
	if g := w.frames[v.ID]; g != nil {
		return g, nil
	}
	initialRuler := p.RulerEnabled
	initialNoMargin := p.LockStageAspect
	f, err := newDetachedFrameWithRuler(w, v.ID, initialRuler)
	if err != nil {
		return nil, err
	}
	grp := w.taskbarGroupForSession(v)
	f.applyTaskbarGroup(grp.id, grp.number, false)
	if w.frames == nil {
		w.frames = make(map[string]*gameWindow)
	}
	g := &gameWindow{
		frame:    f,
		view:     v,
		powerOn:  p.DetachedPowerInherit && p.PowerTableEnabled,
		rulerOn:  initialRuler,
		noMargin: initialNoMargin,
	}
	restored := w.restoreRestartedFrame(g)
	f.rulerOn = g.rulerOn
	f.noMargin = g.noMargin
	keepK := f.currentStageK()
	w.frames[v.ID] = g
	w.hasFrames.Store(true)
	p.PowerTableEnabled = g.powerOn
	p.RulerEnabled = g.rulerOn
	p.LockStageAspect = g.noMargin
	dockChanged := g.syncPowerDock(p)
	f.update(v, p)
	if f.showNoMargin() {
		if !restored && dockChanged {
			f.snapToNoMargin(keepK)
		} else {
			f.snapToNoMargin(0)
		}
	}
	return g, nil
}

func (w *Window) reconcileFramesOnUI() {
	if w.frameSyncing || w.closingMain || w.mgr == nil {
		return
	}
	w.frameSyncing = true
	defer func() { w.frameSyncing = false }()
	views := w.sessionViews()
	if len(views) == 0 && len(w.frames) == 0 {
		w.taskbarState = detachedTaskbarState{}
		return
	}
	p := w.mgr.Store().Preferences()
	keep := make(map[string]bool, len(w.frames))
	// Removal and re-launch can arrive in the same UI turn. Capture the old
	// frame before creating its replacement even when no empty state was seen.
	for _, v := range views {
		if v.Detached {
			keep[v.ID] = true
		}
	}
	for id, g := range w.frames {
		if !keep[id] {
			w.retireFrame(g)
		}
	}
	for _, v := range views {
		if !v.Detached {
			continue
		}
		g := w.frames[v.ID]
		if g == nil {
			var err error
			g, err = w.createFrame(v, p)
			if err != nil {
				log.Printf("[shell] %v", err)
				continue
			}
			g.frame.show(false)
		}
		changed := g.view.Stage != v.Stage || g.view.InBattle != v.InBattle
		wasBrowser := g.frame.title.browser
		g.view = v
		local := p
		local.PowerTableEnabled = g.powerOn
		local.RulerEnabled = g.rulerOn
		local.LockStageAspect = g.noMargin
		g.frame.rulerOn = g.rulerOn
		g.frame.noMargin = g.noMargin
		keepK := g.frame.currentStageK()
		g.frame.update(v, local)
		dockChanged := g.syncPowerDock(local)
		snapped := false
		if g.frame.showNoMargin() {
			if dockChanged {
				snapped = g.frame.snapToNoMargin(keepK)
			} else if wasBrowser && !g.frame.title.browser {
				snapped = g.frame.snapToNoMargin(0)
			}
		}
		if dockChanged || snapped {
			g.frame.invalidateIconicPreview()
		}
		if dockChanged || snapped || changed || g.lastHost == 0 || v.InBattle {
			w.syncFrameStage(g)
		}
	}
	w.syncDetachedTaskbarGroups(views)
}

func (w *Window) syncFrameStage(g *gameWindow) {
	if g == nil || g.retired || w.closingMain {
		return
	}
	l := g.frame.stage()
	id := g.view.ID
	moved := w.mgr.setDetachedStage(id, l)
	if bv := w.browserViews[id]; bv != nil && !bv.destroyed && bv.hostHWND != 0 {
		w.layoutDetachedBrowser(g, bv)
	}
	if !g.frame.inSizeMove || g.lastHost == 0 {
		g.lastHost = w.mgr.SessionHostHWND(id)
		g.frame.syncIconicPreview(g.view, g.lastHost)
	}
	if g.frame.guides.hwnd != 0 || (g.lastHost != 0 && g.view.Stage == "online" && g.view.InBattle) {
		g.frame.syncGuides(g.view, w.mgr.Store().Preferences(), g.lastHost, l)
	}
	if moved && g.view.Active {
		w.syncPlaymodOverlayOnUI(l)
		w.syncPVPOverlayOnUI(l)
		if !g.frame.inSizeMove {
			w.mgr.pushLiveCanvasMetadata()
		}
	}
}

func (w *Window) layoutDetachedBrowser(g *gameWindow, bv *channelBrowserView) {
	if bv.destroyed || bv.hostHWND == 0 || g.retired {
		return
	}
	parent := g.frame.hwnd
	if current, _, _ := procBrowserParent.Call(bv.hostHWND); current != parent {
		procBrowserSetParent.Call(bv.hostHWND, parent)
	}
	var rc rect
	procGetClientRect.Call(parent, uintptr(unsafe.Pointer(&rc)))
	dock := g.frame.dockRect()
	rc.Bottom -= dock.Bottom - dock.Top
	bar := scaleDIP(detachedCaptionDIP, getDPI(parent))
	edge := scaleDIP(detachedEdgeDIP, getDPI(parent))
	procSetWindowPos.Call(bv.hostHWND, 0, uintptr(edge), uintptr(bar), uintptr(max(1, int(rc.Right)-2*edge)), uintptr(max(1, int(rc.Bottom)-bar-edge)), swpNoActivate|swpNoZOrder|swpShowWindowShell)
	if bv.cr != nil {
		_ = bv.cr.Show()
		bv.cr.Resize()
		_ = bv.cr.NotifyParentWindowPositionChanged()
	}
}

func (w *Window) retireFrame(g *gameWindow) {
	if g.retired {
		return
	}
	if raw, ok := w.restartingFrames.Load(g.view.AccountID); ok {
		if saved := raw.(*frameRestart); saved.oldID == g.view.ID {
			saved.placement = capturePlacement(g)
			saved.pinned = g.frame.pinned
			saved.powerOn = g.powerOn
			saved.rulerOn = g.rulerOn
			saved.noMargin = g.noMargin
		}
	}
	g.retired = true
	id := g.view.ID
	delete(w.frames, id)
	w.hasFrames.Store(len(w.frames) != 0)
	if bv := w.browserViews[id]; bv != nil && bv.hostHWND != 0 && !bv.destroyed {
		procBrowserSetParent.Call(bv.hostHWND, w.mainHWND)
	}
	// A live worker changes its own owner asynchronously. Never destroy an
	// owner with a worker still attached, even if it just started rendering.
	procShowWindow.Call(g.frame.hwnd, swHide)
	w.releaseFrame(g, 0)
}

func (w *Window) releaseFrame(g *gameWindow, retry int) {
	host := w.mgr.SessionHostHWND(g.view.ID)
	if host == 0 {
		host = g.lastHost
	}
	if host != 0 {
		if owner, _, _ := procGetWindowShell.Call(host, gwOwnerShell); owner == g.frame.hwnd {
			if retry < 20 && !w.closingMain {
				time.AfterFunc(50*time.Millisecond, func() { w.runOnUI(func() { w.releaseFrame(g, retry+1) }) })
				return
			}
			g.frame.releaseHost(host)
		}
	}
	g.frame.destroy()
}

func (w *Window) destroyFramesOnUI() {
	w.taskbarState = detachedTaskbarState{}
	for _, g := range w.frames {
		w.retireFrame(g)
	}
}

func (w *Window) detachedActionOnUI(id, action string) {
	g := w.frames[id]
	if g == nil || g.retired || w.closingMain {
		return
	}
	switch action {
	case "layout":
		w.syncFrameStage(g)
	case "focus":
		if fg, _, _ := procGetForegroundWindow.Call(); fg == g.frame.hwnd {
			w.mgr.observeWindowFocus(id)
		}
	case "close":
		exitAccount := g.frame.title.grid
		// Never destroy the owner directly from inside its caption procedure.
		w.runOnUI(func() {
			if g.retired || w.closingMain {
				return
			}
			if exitAccount {
				go w.mgr.CloseSession(id)
			} else {
				_, _ = w.applyWindowActionOnUI(windowRequest{Action: "dock", AccountIDs: []string{g.view.AccountID}})
			}
		})
	case "manager":
		w.restoreFromTrayOnUI()
	case "guides":
		go w.mgr.ToggleGuidesHotkey()
	case "ruler":
		keepK := g.frame.currentStageK()
		wasShown := g.frame.showRuler()
		g.rulerOn = !g.rulerOn
		g.frame.rulerOn = g.rulerOn
		p := w.mgr.Store().Preferences()
		p.PowerTableEnabled = g.powerOn
		p.RulerEnabled = g.rulerOn
		p.LockStageAspect = g.noMargin
		g.frame.update(g.view, p)
		g.frame.adjustHeightForRuler(wasShown, g.frame.showRuler())
		if g.frame.showNoMargin() {
			g.frame.snapToNoMargin(keepK)
		}
		if g.frame.hwnd != 0 {
			procInvalidateRect.Call(g.frame.hwnd, 0, 0)
		}
		g.frame.invalidateIconicPreview()
		w.syncFrameStage(g)
	case "power":
		keepK := g.frame.currentStageK()
		g.powerOn = !g.powerOn
		p := w.mgr.Store().Preferences()
		p.PowerTableEnabled = g.powerOn
		p.RulerEnabled = g.rulerOn
		p.LockStageAspect = g.noMargin
		g.frame.update(g.view, p)
		g.syncPowerDock(p)
		if g.frame.showNoMargin() {
			g.frame.snapToNoMargin(keepK)
		}
		g.frame.invalidateIconicPreview()
		w.syncFrameStage(g)
	case "nomargin":
		g.noMargin = !g.noMargin
		g.frame.noMargin = g.noMargin
		p := w.mgr.Store().Preferences()
		p.PowerTableEnabled = g.powerOn
		p.RulerEnabled = g.rulerOn
		p.LockStageAspect = g.noMargin
		g.frame.update(g.view, p)
		if g.frame.showNoMargin() {
			g.frame.snapToNoMargin(0)
		}
		if g.frame.hwnd != 0 {
			procInvalidateRect.Call(g.frame.hwnd, 0, 0)
		}
		g.frame.invalidateIconicPreview()
		w.syncFrameStage(g)
	case "reload":
		go w.mgr.ReloadSession(id)
	case "mute":
		if v, ok := w.mgr.sessionViewByID(id); ok {
			go w.mgr.SetSessionMuted(id, !v.Muted)
		}
	case "speed":
		go w.mgr.toggleLocalSpeed(id, 0)
	case "scope":
		scope := "active"
		if w.mgr.Store().Preferences().SpeedScope == "active" {
			scope = "all"
		}
		go w.mgr.UpdateSpeedState(nil, nil, &scope)
	default:
		if value, ok := strings.CutPrefix(action, "speed:"); ok {
			if x, e := strconv.ParseFloat(value, 64); e == nil {
				go w.mgr.toggleLocalSpeed(id, x)
			}
		}
	}
}

// Handle the same account-specific actions when a caption has keyboard
// focus as when the Flash worker forwards its hotkeys.
func (w *Window) detachedAcceleratorOnUI(id string, vk uint) bool {
	if w.mgr == nil || w.frames[id] == nil || w.closingMain {
		return false
	}
	b := packHotkeyBindings(w.mgr.Store().Preferences())
	ctrl, alt, shift := isModKeyDown(vkControl), isModKeyDown(vkMenu), isModKeyDown(vkShift)
	key := uint32(vk)
	dispatch := func(action, arg uintptr) bool {
		w.detachedHotkeyOnUI(id, flashhost.WmShellHotkey, action, arg)
		return true
	}
	if flashhost.MatchPackedHotkey(b.TogglePowerTable, key, ctrl, alt, shift) {
		return dispatch(flashhost.HotkeyActionTogglePowerTable, 0)
	}
	if flashhost.MatchPackedHotkey(b.ToggleSpeed, key, ctrl, alt, shift) {
		return dispatch(flashhost.HotkeyActionToggleSpeed, 0)
	}
	if slot, ok := flashhost.MatchSpeedPresetHotkey(b.SpeedPresetMask, key, ctrl, alt, shift); ok {
		return dispatch(flashhost.HotkeyActionSpeedPreset, uintptr(slot))
	}
	if action, ok := flashhost.MatchBuiltinBrowserHotkey(key, ctrl, alt, shift); ok {
		return dispatch(action, 0)
	}
	return w.handleAppAcceleratorKey(vk)
}

func (w *Window) detachedHotkeyOnUI(id string, msg, wp, lp uintptr) {
	g := w.frames[id]
	if g == nil || g.retired || w.closingMain {
		return
	}
	if msg == flashhost.WmShellWorkerActivated {
		if fg, _, _ := procGetForegroundWindow.Call(); fg != 0 && fg == wp && fg == w.mgr.SessionHostHWND(id) {
			w.mgr.observeWindowFocus(id)
		}
		return
	}
	if msg == flashhost.WmShellHotkey {
		switch wp {
		case flashhost.HotkeyActionTogglePowerTable:
			w.detachedActionOnUI(id, "power")
			return
		case flashhost.HotkeyActionToggleMuteActiveSession:
			w.detachedActionOnUI(id, "mute")
			return
		case flashhost.HotkeyActionCloseActiveSession:
			w.detachedActionOnUI(id, "close")
			return
		case flashhost.HotkeyActionReloadActiveSession:
			go w.mgr.ReloadSession(id)
			return
		case flashhost.HotkeyActionRestartActiveSession:
			go w.mgr.RestartSession(id)
			return
		case flashhost.HotkeyActionToggleSpeed, flashhost.HotkeyActionSpeedPreset:
			if p := w.mgr.Store().Preferences(); p.SpeedScope == "active" {
				if wp == flashhost.HotkeyActionToggleSpeed {
					w.detachedActionOnUI(id, "speed")
				} else if p.SpeedPresetHotkeys && lp < uintptr(len(p.SpeedPresets)) {
					w.detachedActionOnUI(id, fmt.Sprintf("speed:%g", p.SpeedPresets[lp]))
				}
				return
			}
		}
	}
	procPostMessageW.Call(w.mainHWND, msg, wp, lp)
}
