package account

import (
	"errors"
	"slices"
	"strings"
)

// Team is an ordered set of account references independent of server groups.
// The same account can appear in multiple teams with distinct saved positions.
type Team struct {
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	AccountIDs []string    `json:"account_ids"`
	Collapsed  bool        `json:"collapsed"`
	Layout     string      `json:"layout,omitempty"`
	Placements []Placement `json:"placements,omitempty"`
}

// X/Y and W/H use work-area-relative logical pixels. The monitor origin is
// in physical desktop pixels, including negative coordinates on other screens.
type Placement struct {
	AccountID string `json:"account_id"`
	MonitorX  int    `json:"monitor_x"`
	MonitorY  int    `json:"monitor_y"`
	X         int    `json:"x"`
	Y         int    `json:"y"`
	W         int    `json:"w"`
	H         int    `json:"h"`
	Z         int    `json:"z"`
}

// TeamEdit is shared by the Windows and macOS account catalogs. Only save
// accepts membership changes. Collapsing a group cannot replace its contents.
type TeamEdit struct {
	Action     string   `json:"action"`
	ID         string   `json:"id"`
	IDs        []string `json:"ids"`
	Name       string   `json:"name"`
	AccountIDs []string `json:"account_ids"`
	Collapsed  *bool    `json:"collapsed"`
}

func (s *Store) ApplyTeamEdit(req TeamEdit) (*Team, error) {
	switch req.Action {
	case "save":
		t, err := s.SaveTeam(req.ID, req.Name, req.AccountIDs)
		if err != nil {
			return nil, err
		}
		return &t, nil
	case "delete":
		return nil, s.DeleteTeam(req.ID)
	case "reorder":
		return nil, s.ReorderTeams(req.IDs)
	case "collapse", "collapse_all":
		if req.Collapsed == nil || (req.Action == "collapse" && req.ID == "") {
			return nil, errors.New("缺少分组或折叠状态")
		}
		if req.Action == "collapse_all" {
			req.ID = ""
		}
		return nil, s.SetTeamCollapsed(req.ID, *req.Collapsed)
	default:
		return nil, errors.New("未知分组操作")
	}
}

func (t Team) clone() Team {
	t.AccountIDs = append([]string{}, t.AccountIDs...)
	t.Placements = slices.Clone(t.Placements)
	return t
}

func cloneTeams(teams []Team) []Team {
	out := make([]Team, len(teams))
	for i, t := range teams {
		out[i] = t.clone()
	}
	return out
}

func (s *Store) Teams() []Team {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneTeams(s.data.Teams)
}

func accountSet(accounts []AccountRecord) map[string]bool {
	known := make(map[string]bool, len(accounts))
	for _, a := range accounts {
		known[a.ID] = true
	}
	return known
}

// pruneTeamMembers repairs the membership and its saved coordinates together.
func pruneTeamMembers(teams []Team, accounts []AccountRecord) bool {
	if len(teams) == 0 {
		return false
	}
	known := accountSet(accounts)
	changed := false
	for i := range teams {
		t := &teams[i]
		prevCount, prevPositions := len(t.AccountIDs), len(t.Placements)
		members := make(map[string]bool, prevCount)
		t.AccountIDs = slices.DeleteFunc(t.AccountIDs, func(id string) bool {
			if !known[id] || members[id] {
				return true
			}
			members[id] = true
			return false
		})
		t.Placements = slices.DeleteFunc(t.Placements, func(p Placement) bool {
			return !members[p.AccountID]
		})
		changed = changed || prevCount != len(t.AccountIDs) || prevPositions != len(t.Placements)
	}
	return changed
}

var errTeamMissing = errors.New("分组不存在")

func (s *Store) teamIndexLocked(id string) int {
	return slices.IndexFunc(s.data.Teams, func(t Team) bool { return t.ID == id })
}

// Edits build a new outer slice and replace only the affected nested slices.
// Failed writes leave both the visible catalog and its revision unchanged.
func (s *Store) commitTeamsLocked(next []Team) error {
	prev := s.data.Teams
	s.data.Teams = next
	if err := s.saveLocked(); err != nil {
		s.data.Teams = prev
		return err
	}
	s.catalogRev++
	return nil
}

// SaveTeam creates a new team when id is empty. For an existing team, a nil
// accountIDs slice keeps its members while an explicit empty slice clears it.
func (s *Store) SaveTeam(id, name string, accountIDs []string) (Team, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.Clone(s.data.Teams)
	i := len(next)
	if id == "" {
		next = append(next, Team{ID: newID("team"), AccountIDs: []string{}})
	} else {
		i = s.teamIndexLocked(id)
		if i < 0 {
			return Team{}, errTeamMissing
		}
	}
	t := &next[i]
	t.Name = strings.TrimSpace(name)
	if t.Name == "" {
		return Team{}, errors.New("请输入分组名称")
	}
	if accountIDs != nil {
		known := accountSet(s.data.Accounts)
		members := make(map[string]bool, len(accountIDs))
		t.AccountIDs = make([]string, 0, len(accountIDs))
		for _, accountID := range accountIDs {
			if !known[accountID] {
				return Team{}, errors.New("所选账号已不存在，请刷新后重试")
			}
			if !members[accountID] {
				t.AccountIDs = append(t.AccountIDs, accountID)
				members[accountID] = true
			}
		}
		t.Placements = slices.DeleteFunc(slices.Clone(t.Placements), func(p Placement) bool {
			return !members[p.AccountID]
		})
	}
	if err := s.commitTeamsLocked(next); err != nil {
		return Team{}, err
	}
	return t.clone(), nil
}

func (s *Store) DeleteTeam(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.teamIndexLocked(id)
	if i < 0 {
		return errTeamMissing
	}
	next := slices.Delete(slices.Clone(s.data.Teams), i, i+1)
	if err := s.commitTeamsLocked(next); err != nil {
		return err
	}
	delete(s.unknown.teams, id)
	return nil
}

func (s *Store) ReorderTeams(ids []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(ids) == 0 {
		return errors.New("未提供分组排序列表")
	}
	remaining := make(map[string]Team, len(s.data.Teams))
	for _, t := range s.data.Teams {
		remaining[t.ID] = t
	}
	next := make([]Team, 0, len(s.data.Teams))
	for _, id := range ids {
		t, ok := remaining[id]
		if !ok {
			return errors.New("排序列表中存在重复或已删除的分组")
		}
		next = append(next, t)
		delete(remaining, id)
	}
	for _, t := range s.data.Teams {
		if _, ok := remaining[t.ID]; ok {
			next = append(next, t)
		}
	}
	return s.commitTeamsLocked(next)
}

// An empty id applies to every team. Server groups have independent state.
func (s *Store) SetTeamCollapsed(id string, collapsed bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != "" && s.teamIndexLocked(id) < 0 {
		return errTeamMissing
	}
	next := slices.Clone(s.data.Teams)
	changed := false
	for i := range next {
		if (id == "" || next[i].ID == id) && next[i].Collapsed != collapsed {
			next[i].Collapsed = collapsed
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.commitTeamsLocked(next)
}

// Passing nil placements changes the selected arrangement but preserves the
// saved custom positions so they remain usable after tiling.
func (s *Store) SaveTeamLayout(id, layout string, placements []Placement) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.teamIndexLocked(id)
	if i < 0 {
		return errTeamMissing
	}
	next := slices.Clone(s.data.Teams)
	t := &next[i]
	if placements != nil {
		available := make(map[string]bool, len(t.AccountIDs))
		for _, id := range t.AccountIDs {
			available[id] = true
		}
		for _, p := range placements {
			if !available[p.AccountID] || p.W <= 0 || p.H <= 0 {
				return errors.New("窗口布局与当前分组不匹配")
			}
			delete(available, p.AccountID)
		}
		t.Placements = slices.Clone(placements)
	}
	if t.Layout == layout && slices.Equal(t.Placements, s.data.Teams[i].Placements) {
		return nil
	}
	t.Layout = layout
	return s.commitTeamsLocked(next)
}
