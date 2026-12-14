//go:build windows

package shell

import "ddt-hub/internal/account"

type frameTaskbarGroup struct {
	id     string
	number int
}

type taskbarMembership struct {
	session, team string
}

type detachedTaskbarState struct {
	catalogRev uint64
	last       []taskbarMembership
}

// frameTaskbarGroups assigns each detached session its Windows taskbar group
// identity and 1-based team badge number matching the account catalog order.
// Sessions not belonging to an active team share the default game group (0).
func frameTaskbarGroups(views []SessionView, teams []account.Team) map[string]frameTaskbarGroup {
	groups := make(map[string]frameTaskbarGroup, len(views))
	byAccount := make(map[string]SessionView, len(views))
	for _, v := range views {
		if v.Detached {
			byAccount[v.AccountID] = v
		}
	}
	for i, t := range teams {
		for _, key := range t.AccountIDs {
			if v, ok := byAccount[key]; ok && v.TeamID == t.ID {
				groups[v.ID] = frameTaskbarGroup{id: t.ID, number: i + 1}
				delete(byAccount, key)
			}
		}
	}
	for _, v := range views {
		if left, ok := byAccount[v.AccountID]; ok && left.ID == v.ID {
			groups[v.ID] = frameTaskbarGroup{id: "", number: 0}
		}
	}
	return groups
}

func (w *Window) taskbarGroupForSession(v SessionView) frameTaskbarGroup {
	if v.TeamID == "" || w.mgr == nil || w.mgr.Store() == nil {
		return frameTaskbarGroup{}
	}
	for i, t := range w.mgr.Store().Teams() {
		if t.ID != v.TeamID {
			continue
		}
		for _, key := range t.AccountIDs {
			if key == v.AccountID {
				return frameTaskbarGroup{id: t.ID, number: i + 1}
			}
		}
	}
	return frameTaskbarGroup{}
}

func (w *Window) syncDetachedTaskbarGroups(views []SessionView) {
	if len(w.frames) == 0 {
		w.taskbarState = detachedTaskbarState{}
		return
	}
	var rev uint64
	var teams []account.Team
	if w.mgr != nil && w.mgr.Store() != nil {
		rev = w.mgr.Store().CatalogRev()
	}
	changed := w.taskbarState.catalogRev != rev
	i := 0
	for _, v := range views {
		if !v.Detached || w.frames[v.ID] == nil {
			continue
		}
		item := taskbarMembership{session: v.ID, team: v.TeamID}
		if i >= len(w.taskbarState.last) {
			w.taskbarState.last = append(w.taskbarState.last, item)
			changed = true
		} else if w.taskbarState.last[i] != item {
			w.taskbarState.last[i] = item
			changed = true
		}
		i++
	}
	if !changed && i == len(w.taskbarState.last) {
		return
	}
	w.taskbarState.last = w.taskbarState.last[:i]
	w.taskbarState.catalogRev = rev
	if w.mgr != nil && w.mgr.Store() != nil {
		teams = w.mgr.Store().Teams()
	}
	groups := frameTaskbarGroups(views, teams)
	for id, g := range w.frames {
		if g == nil || g.retired {
			continue
		}
		grp := groups[id]
		g.frame.applyTaskbarGroup(grp.id, grp.number, false)
	}
}

func (w *Window) refreshDetachedTaskbarOnUI() {
	if w.closingMain || len(w.frames) == 0 {
		return
	}
	w.taskbarState = detachedTaskbarState{}
	views := w.sessionViews()
	var teams []account.Team
	if w.mgr != nil && w.mgr.Store() != nil {
		teams = w.mgr.Store().Teams()
		w.taskbarState.catalogRev = w.mgr.Store().CatalogRev()
	}
	groups := frameTaskbarGroups(views, teams)
	for _, v := range views {
		g := w.frames[v.ID]
		if !v.Detached || g == nil || g.retired {
			continue
		}
		w.taskbarState.last = append(w.taskbarState.last, taskbarMembership{session: v.ID, team: v.TeamID})
		grp := groups[v.ID]
		g.frame.applyTaskbarGroup(grp.id, grp.number, true)
		g.frame.invalidateIconicPreview()
	}
}
