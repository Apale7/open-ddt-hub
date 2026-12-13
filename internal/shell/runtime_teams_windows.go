//go:build windows

package shell

import (
	"errors"
	"slices"
)

// A single launch from a team inherits its button only when creating a
// session. An explicit team batch is required to transfer a running game.
func (m *Manager) launchFromSection(id string, focus bool, teamID string) (*SessionView, error) {
	if teamID == "" {
		return m.LaunchAccount(id, focus)
	}
	m.teamLaunchMu.Lock()
	defer m.teamLaunchMu.Unlock()
	for _, team := range m.store.Teams() {
		if team.ID == teamID && slices.Contains(team.AccountIDs, id) {
			return m.launchAccount(id, focus, nil, teamID, nil)
		}
	}
	return nil, errors.New("账号不属于指定分组")
}

// filterTeamWindows applies runtime ownership, not just saved catalog membership.
// Order is preserved so window layout keeps the team's requested order.
func filterTeamWindows(views []SessionView, teamID string) []SessionView {
	out := make([]SessionView, 0, len(views))
	for _, v := range views {
		if v.TeamID == teamID {
			out = append(out, v)
		}
	}
	return out
}

// pruneRuntimeTeamAssignments removes ownership after a team is deleted or a
// member is removed. Call with teamLaunchMu held after a successful catalog edit.
func (m *Manager) pruneRuntimeTeamAssignments() bool {
	members := make(map[string]map[string]bool)
	for _, t := range m.store.Teams() {
		ids := make(map[string]bool, len(t.AccountIDs))
		for _, id := range t.AccountIDs {
			ids[id] = true
		}
		members[t.ID] = ids
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	changed := false
	for _, ms := range m.sessions {
		if ms.view.TeamID != "" && !members[ms.view.TeamID][ms.view.AccountID] {
			ms.view.TeamID = ""
			changed = true
		}
	}
	return changed
}
