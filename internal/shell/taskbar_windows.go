//go:build windows

package shell

import (
	"log"
	"slices"
	"sort"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/flashhost"
)

// All native state belongs to the shell STA. The taskbar never owns a game
// window. Explorer is only given existing HWNDs, never a captured bitmap.
type gameTaskbar struct {
	owner      *Window
	list       uintptr
	groups     map[string]*taskGroup
	catalogRev uint64
	last       []taskMembership
}

type taskMembership struct {
	session, team string
	source        uintptr
	active        bool
}
type taskTab struct {
	session       string
	frame, source uintptr
}

type taskGroup struct {
	bar            *gameTaskbar
	hwnd           uintptr
	id, title      string
	number         int
	icons          [2]uintptr
	ready          bool
	tabs           []taskTab
	active         uintptr
	minimizedOrder []string
}

type taskPlan struct {
	title  string
	number int
	tabs   []taskTab
	active uintptr
}

// Route by running ownership, never by the first catalog match. Preserve team
// slot order even when a shared account was already running in another team.
func taskPlans(views []SessionView, frames map[string]*gameWindow, teams []account.Team) map[string]*taskPlan {
	plans := make(map[string]*taskPlan)
	byAccount := make(map[string]SessionView, len(frames))
	for _, v := range views {
		if v.Detached && frames[v.ID] != nil {
			byAccount[v.AccountID] = v
		}
	}
	add := func(v SessionView, id, title string, n int) {
		g := frames[v.ID]
		source := g.previewHost
		if source == 0 {
			source = g.frame.hwnd
		}
		plan := plans[id]
		if plan == nil {
			plan = &taskPlan{title: title, number: n}
			plans[id] = plan
		}
		plan.tabs = append(plan.tabs, taskTab{v.ID, g.frame.hwnd, source})
		if v.Active {
			plan.active = source
		}
		delete(byAccount, v.AccountID)
	}
	for i, t := range teams {
		for _, key := range t.AccountIDs {
			if v, ok := byAccount[key]; ok && v.TeamID == t.ID {
				add(v, t.ID, t.Name, i+1)
			}
		}
	}
	for _, v := range views {
		if left, ok := byAccount[v.AccountID]; ok && left.ID == v.ID {
			add(v, "", "游戏窗口", 0)
		}
	}
	return plans
}

func (w *Window) syncGameTaskbar(views []SessionView) {
	b := w.taskbar
	if b == nil {
		return
	}
	if len(w.frames) == 0 {
		w.closeGameTaskbar()
		return
	}

	// Battle, chat and speed notifications share the state broadcast. Avoid
	// cloning the team catalog or entering Explorer when membership is stable.
	rev := w.mgr.Store().CatalogRev()
	changed := b.catalogRev != rev
	i := 0
	for _, v := range views {
		g := w.frames[v.ID]
		if !v.Detached || g == nil {
			continue
		}
		item := taskMembership{v.ID, v.TeamID, g.previewHost, v.Active}
		if i >= len(b.last) {
			b.last = append(b.last, item)
			changed = true
		} else if b.last[i] != item {
			b.last[i] = item
			changed = true
		}
		i++
	}
	if !changed && i == len(b.last) {
		return
	}
	b.last = b.last[:i]
	b.catalogRev = rev
	plans := taskPlans(views, w.frames, w.mgr.Store().Teams())
	// All departures precede arrivals. Registering the same HWND under two
	// different buttons, even briefly, can leave a stale tab in Explorer.
	for id, g := range b.groups {
		next := plans[id]
		for _, old := range g.tabs {
			if next == nil || !slices.Contains(next.tabs, old) {
				b.removeTab(old)
			}
		}
		if next == nil {
			g.destroy()
		}
	}
	for id, plan := range plans {
		g := b.groups[id]
		if g == nil {
			g = b.createGroup(id, plan.number, plan.title)
			if g == nil {
				w.fallbackTaskbar()
				return
			}
		}
		g.update(plan.title, plan.number)
		if !g.ready {
			continue
		}
		if !g.syncTabs(plan) {
			w.fallbackTaskbar()
			return
		}
	}
}

// Explorer can return S_OK from RegisterTab and still display only the tiny
// proxy if the tab has a different AppUserModelID. Bind both the outer window
// and its cross-process popup before handing either HWND to Explorer.
func (tab taskTab) bind(id string) bool {
	if !setTaskbarIdentity(tab.frame, id, false) {
		return false
	}
	if tab.source != tab.frame && !setTaskbarIdentity(tab.source, id, false) {
		tab.unbind()
		return false
	}
	return true
}

func (tab taskTab) unbind() {
	if tab.source != tab.frame {
		setTaskbarIdentity(tab.source, "", true)
	}
	setTaskbarIdentity(tab.frame, "", true)
}

func (b *gameTaskbar) removeTab(tab taskTab) {
	wgcComCall(b.list, taskbarUnregister, tab.source)
	tab.unbind()
}

func (g *taskGroup) syncTabs(plan *taskPlan) bool {
	list := g.bar.list
	changed := !slices.Equal(plan.tabs, g.tabs)
	if changed {
		// Register in display order as well as setting the order explicitly.
		// Some Explorer versions show newly registered tabs in arrival order.
		for _, tab := range plan.tabs {
			if !slices.Contains(g.tabs, tab) {
				if !tab.bind(g.id) {
					return false
				}
				if !wgcHRSucceeded(wgcComCall(list, taskbarRegister, tab.source, g.hwnd)) {
					tab.unbind()
					return false
				}
				g.tabs = append(g.tabs, tab) // also cleaned up on partial failure
			}
			if !wgcHRSucceeded(wgcComCall(list, taskbarOrder, tab.source, 0)) {
				return false
			}
		}
		g.tabs = plan.tabs
	}
	active := plan.active
	if active == 0 {
		active = g.active
		if !slices.ContainsFunc(g.tabs, func(t taskTab) bool { return t.source == active }) {
			active = plan.tabs[0].source
		}
	}
	if changed || active != g.active {
		wgcComCall(list, taskbarActive, active, g.hwnd, 0)
		g.active = active
	}
	return true
}

func (w *Window) closeGameTaskbar() {
	b := w.taskbar
	if b == nil {
		return
	}
	w.taskbar = nil
	for _, g := range b.groups {
		for _, tab := range g.tabs {
			b.removeTab(tab)
		}
		g.destroy()
	}
	wgcRelease(b.list)
}

func (w *Window) fallbackTaskbar() {
	log.Print("[shell] taskbar grouping unavailable, restoring native window buttons")
	w.taskbarFailed = true
	w.closeGameTaskbar()
	for _, g := range w.frames {
		g.frame.useTaskbarGroup(false)
	}
}

func (w *Window) rebuildGameTaskbar() {
	w.closeGameTaskbar()
	w.taskbarFailed = false
	if len(w.frames) == 0 {
		return
	}
	w.taskbar = newGameTaskbar(w)
	for _, g := range w.frames {
		g.frame.useTaskbarGroup(w.taskbar != nil)
	}
	w.reconcileFramesOnUI()
}

func (f *detachedFrame) useTaskbarGroup(grouped bool) {
	ex, _, _ := procGetWindowLongPtrShell.Call(f.hwnd, gwlExStyle)
	if (ex&wsExToolWindowShell != 0) == grouped {
		return
	}
	// Windows only re-evaluates taskbar eligibility across hide/show.
	visible, _, _ := procIsWindowVisible.Call(f.hwnd)
	if visible != 0 {
		procShowWindow.Call(f.hwnd, swHide)
	}
	procSetWindowLongPtrShell.Call(f.hwnd, gwlExStyle, ex^wsExToolWindowShell)
	if visible != 0 {
		procShowWindow.Call(f.hwnd, 8)
	}
}

func (g *taskGroup) windows() []*gameWindow {
	w := g.bar.owner
	var list []*gameWindow
	for _, v := range w.sessionViews() {
		if f := w.frames[v.ID]; f != nil && v.Detached && v.TeamID == g.id && !f.retired {
			list = append(list, f)
		}
	}
	return list
}

func (g *taskGroup) minimize() {
	list := g.windows()
	if len(list) == 0 {
		return
	}
	rank := frameRanks(list)
	sort.SliceStable(list, func(i, j int) bool { return rank[list[i].frame.hwnd] < rank[list[j].frame.hwnd] })
	g.minimizedOrder = nil
	for _, f := range list {
		g.minimizedOrder = append(g.minimizedOrder, f.view.ID)
		procShowWindow.Call(f.frame.hwnd, 7) // SW_SHOWMINNOACTIVE
	}
	procShowWindow.Call(g.hwnd, 6)
}

func (g *taskGroup) toggle() {
	list := g.windows()
	if len(list) == 0 {
		return
	}
	// Clicking the button may first activate Explorer, the workbench or an
	// overlay. The prior foreground HWND does not describe the group's state.
	if groupInFront(list) {
		g.minimize()
		return
	}
	rank := frameRanks(list)
	if len(g.minimizedOrder) > 0 {
		for i, id := range g.minimizedOrder {
			if f := g.bar.owner.frames[id]; f != nil {
				rank[f.frame.hwnd] = i
			}
		}
	}
	g.minimizedOrder = nil
	sort.SliceStable(list, func(i, j int) bool { return rank[list[i].frame.hwnd] < rank[list[j].frame.hwnd] })
	for i := len(list) - 1; i >= 0; i-- {
		f := list[i].frame
		f.show(false)
		procSetWindowPos.Call(f.hwnd, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)
	}
	list[0].frame.show(true)
}

// Only inspect Z order on a click. Overlap within the group is intentional.
// A partially covered or minimized group should be brought forward first.
func groupInFront(list []*gameWindow) bool {
	pending := make(map[uintptr]rect, len(list))
	owned := make(map[uintptr]bool)
	for _, g := range list {
		h := g.frame.hwnd
		if mini, _, _ := procIsIconic.Call(h); mini != 0 {
			return false
		}
		if vis, _, _ := procIsWindowVisible.Call(h); vis == 0 {
			return false
		}
		var r rect
		procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&r)))
		pending[h] = r
		owned[h], owned[g.lastHost], owned[g.frame.guideHWND] = true, true, true
	}
	hwnd, _, _ := taskbarTopWindow.Call(0)
	for steps := 0; hwnd != 0 && steps < 8192; steps++ {
		if owned[hwnd] {
			delete(pending, hwnd)
			if len(pending) == 0 {
				return true
			}
		} else if coversGroup(hwnd, pending) {
			return false
		}
		hwnd, _, _ = procGetWindowShell.Call(hwnd, 2)
	}
	return false
}

func coversGroup(h uintptr, pending map[uintptr]rect) bool {
	if v, _, _ := procIsWindowVisible.Call(h); v == 0 {
		return false
	}
	if m, _, _ := procIsIconic.Call(h); m != 0 {
		return false
	}
	ex, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
	if ex&wsExTransparent != 0 || ex&wsExNoActivateShell != 0 {
		return false
	}
	var r rect
	procGetWindowRect.Call(h, uintptr(unsafe.Pointer(&r)))
	for _, b := range pending {
		if min(b.Right, r.Right) > max(b.Left, r.Left) && min(b.Bottom, r.Bottom) > max(b.Top, r.Top) {
			var cloaked uint32
			if procDwmGetWindowAttributeWGC.Find() == nil {
				procDwmGetWindowAttributeWGC.Call(h, 14, uintptr(unsafe.Pointer(&cloaked)), 4)
			}
			return cloaked == 0
		}
	}
	return false
}

// A new game may be announced in shared memory before its HWND has actually
// moved to the detached frame. Never register a source owned by the workbench.
func (w *Window) syncPreviewHost(g *gameWindow) {
	host := g.lastHost
	// HideOwned clears GW_OWNER while parked. Keep the registered HWND and
	// its DWM snapshot across minimization.
	if host == g.previewHost {
		return
	}
	if host != 0 {
		if owner, _, _ := procGetWindowShell.Call(host, gwOwnerShell); owner != g.frame.hwnd {
			host = 0
		}
	}
	if host != g.previewHost {
		g.previewHost = host
		if !w.frameSyncing {
			w.mgr.queueDetachedRefresh()
		}
		if host != 0 {
			procPostMessageW.Call(host, flashhost.WmHostPreviewTitle, g.frame.hwnd, 0)
		}
	}
}
