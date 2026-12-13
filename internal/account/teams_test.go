package account

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func teamFixture(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.json")
	// Same login name on different channels must remain separate members.
	raw := `{"version":4,"default_groups_seeded":true,"seeded_channels":["7road_classic","qqgame_classic","4399_classic"],
		"groups":[{"id":"s1","channel":"7road_classic","server_key":"classic_4","collapsed":true},{"id":"s2","channel":"qqgame_classic"}],
		"accounts":[{"id":"a","group_id":"s1","username":"sample"},{"id":"b","group_id":"s2","username":"sample"},{"id":"c","group_id":"s1","username":"sample2"}],
		"preferences":{"home_layout":"launchpad"} }`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestTeamMembershipPersistenceAndLayout(t *testing.T) {
	s := teamFixture(t)
	first := s.Snapshot()
	if len(first.Teams) != 0 || first.Teams == nil || first.Preferences.AccountViewMode != "all" {
		t.Fatalf("unexpected initial account catalog: %+v", first.Teams)
	}
	if runtime.GOOS != "darwin" && first.Preferences.HomeLayout != "sidebar" {
		t.Fatal("a legacy launchpad should migrate to single-stage behavior")
	}
	a, err := s.SaveTeam("", " 一队 ", []string{"a", "b", "a", "c"})
	if err != nil || a.Name != "一队" || !slices.Equal(a.AccountIDs, []string{"a", "b", "c"}) {
		t.Fatalf("cross-channel team: %+v %v", a, err)
	}
	b, err := s.SaveTeam("", "二队", []string{"b", "a"})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := s.SaveTeam("", "仓库", nil)
	if err != nil || empty.AccountIDs == nil || len(empty.AccountIDs) > 0 {
		t.Fatalf("empty team: %+v %v", empty, err)
	}
	if err := s.ReorderTeams([]string{b.ID, a.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTeamCollapsed("", true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTeamCollapsed(a.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdatePreferences(func(p *Preferences) {
		p.AccountViewMode = "teams"
		p.HomeLayout = "launchpad"
		p.DetachedPowerInherit = true
	}); err != nil {
		t.Fatal(err)
	}
	pos := []Placement{
		{AccountID: "a", MonitorX: -3840, MonitorY: 256, X: -45, Y: 120, W: 600, H: 384, Z: 2},
		{AccountID: "b", W: 625, H: 399, Z: 1},
	}
	wantPosition := pos[0]
	if err := s.SaveTeamLayout(a.ID, "custom", pos); err != nil {
		t.Fatal(err)
	}
	// Inputs, full catalog snapshots and direct reads must have no mutable
	// references into the store, even when more than one team shares an account.
	pos[0].X = 999
	a.AccountIDs[0] = "bad"
	s.Teams()[1].Placements[0].X = 1000
	s.Snapshot().Teams[1].AccountIDs[0] = "bad"
	if got := s.Teams()[1]; got.Placements[0].X != -45 || got.AccountIDs[0] != "a" {
		t.Fatalf("store mutated by caller: %+v", got)
	}
	if err := s.SaveTeamLayout(a.ID, "tile", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveTeam(a.ID, "新名称", []string{"c", "a"}); err != nil {
		t.Fatal(err)
	}
	if s.CatalogRev() == first.CatalogRev {
		t.Fatal("team edits must invalidate the full catalog")
	}
	reopened, err := OpenStore(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	snap := reopened.Snapshot()
	if !snap.Groups[0].Collapsed || snap.Groups[1].Collapsed || snap.Preferences.HomeLayout != "launchpad" || snap.Preferences.AccountViewMode != "teams" || !snap.Preferences.DetachedPowerInherit {
		t.Fatal("server collapse state, grid mode or team preferences did not survive reopening")
	}
	if len(snap.Teams) != 3 || snap.Teams[0].ID != b.ID || !snap.Teams[0].Collapsed || snap.Teams[2].ID != empty.ID {
		t.Fatalf("team order: %+v", snap.Teams)
	}
	got := snap.Teams[1]
	if got.ID != a.ID || got.Name != "新名称" || got.Collapsed || got.Layout != "tile" ||
		len(got.Placements) != 1 || got.Placements[0] != wantPosition || !slices.Equal(got.AccountIDs, []string{"c", "a"}) {
		t.Fatalf("edited team: %+v", got)
	}
	if err := reopened.DeleteTeam(b.ID); err != nil {
		t.Fatal(err)
	}
	if len(reopened.Snapshot().Accounts) != 3 || len(reopened.Teams()[0].AccountIDs) != 2 {
		t.Fatal("deleting a team must not delete accounts or remove membership from another team")
	}
}

func TestTeamsPruneStaleReferencesAndPreserveFutureFields(t *testing.T) {
	s := teamFixture(t)
	raw, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	data["teams"] = json.RawMessage(`[{"id":"t","name":"t","account_ids":["b","a","lost","a","c"],"placements":[{"account_id":"lost"},{"account_id":"b","w":900,"h":540}],"future_flag":true}]`)
	raw, err = json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(), raw, 0600); err != nil {
		t.Fatal(err)
	}
	s, err = OpenStore(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Teams()[0]; !slices.Equal(got.AccountIDs, []string{"b", "a", "c"}) || len(got.Placements) != 1 {
		t.Fatalf("upgrade repair failed: %+v", got)
	}
	if err := s.DeleteAccount("b"); err != nil {
		t.Fatal(err)
	}
	if got := s.Teams()[0]; !slices.Equal(got.AccountIDs, []string{"a", "c"}) || len(got.Placements) != 0 {
		t.Fatalf("delete account left stale team data: %+v", got)
	}
	if err := s.DeleteGroup("s1"); err != nil {
		t.Fatal(err)
	}
	if got := s.Teams()[0]; len(got.AccountIDs) != 0 {
		t.Fatalf("delete server left stale references: %+v", got)
	}
	raw, err = os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		Teams []struct {
			Future bool `json:"future_flag"`
		} `json:"teams"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil || len(saved.Teams) != 1 || !saved.Teams[0].Future {
		t.Fatalf("lost unknown team properties: %+v, %v", saved, err)
	}
}

func TestTeamMutationFailureIsAtomic(t *testing.T) {
	s := teamFixture(t)
	a, err := s.SaveTeam("", "组", []string{"b"})
	if err != nil {
		t.Fatal(err)
	}
	rev := s.CatalogRev()
	for _, edit := range []TeamEdit{
		{Action: "save", ID: a.ID, Name: "new", AccountIDs: []string{"missing"}},
		{Action: "save", ID: "missing", Name: "new"},
		{Action: "save", Name: "  "},
		{Action: "delete", ID: "missing"},
		{Action: "reorder", IDs: []string{a.ID, a.ID}},
		{Action: "collapse", ID: a.ID},
		{Action: "collapse_all"},
		{Action: "unknown"},
	} {
		if _, err := s.ApplyTeamEdit(edit); err == nil {
			t.Fatalf("unexpected edit accepted: %+v", edit)
		}
	}
	if err := s.SaveTeamLayout(a.ID, "custom", []Placement{{AccountID: "a", W: 120, H: 80}}); err == nil {
		t.Fatal("foreign placement accepted")
	}
	// A regular file cannot be the parent directory of a store.
	s.path = filepath.Join(s.path, "invalid")
	if _, err := s.SaveTeam(a.ID, "changed", []string{"a"}); err == nil {
		t.Fatal("expected persistence failure")
	}
	if err := s.DeleteTeam(a.ID); err == nil {
		t.Fatal("expected persistence failure")
	}
	if got := s.Teams(); len(got) != 1 || got[0].Name != "组" || !slices.Equal(got[0].AccountIDs, []string{"b"}) || s.CatalogRev() != rev {
		t.Fatalf("failed mutation altered team state: %+v", got)
	}
}
