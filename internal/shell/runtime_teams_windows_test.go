//go:build windows

package shell

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"ddt-hub/internal/account"
)

func TestRuntimeTeamsTransferAndCatalogEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.json")
	data := `{"version":4,"default_groups_seeded":true,"seeded_channels":["7road_classic"],"groups":[{"id":"s1","channel":"7road_classic","server_key":"classic_4"}],"accounts":[{"id":"a","group_id":"s1","username":"alpha"},{"id":"b","group_id":"s1","username":"bravo"},{"id":"c","group_id":"s1","username":"charlie"}]}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	store, err := account.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	team1, err := store.SaveTeam("", "一队", []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	team2, err := store.SaveTeam("", "二队", []string{"a", "c"})
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	a := &managedSession{view: SessionView{ID: "sidA", AccountID: "a", Stage: "online", TeamID: team1.ID, Detached: true, SpeedEnabled: true, SpeedMultiplier: 4}, manualMuted: true}
	b := &managedSession{view: SessionView{ID: "sidB", AccountID: "b", Stage: "online", TeamID: team1.ID, Detached: true}}
	c := &managedSession{view: SessionView{ID: "sidC", AccountID: "c", Stage: "online", TeamID: "", Detached: true}}
	mgr.sessions = []*managedSession{a, b, c}
	before := mgr.stateRev.Load()
	srv := &Server{mgr: mgr}
	payload := `{"account_ids":["a","c"],"team_id":"` + team2.ID + `","focus_first":false}`
	rec := httptest.NewRecorder()
	srv.handleLaunchBatch(rec, httptest.NewRequest(http.MethodPost, "/api/launch-batch", strings.NewReader(payload)))
	var result BatchLaunchResult
	err = json.Unmarshal(rec.Body.Bytes(), &result)
	if rec.Code != http.StatusOK || err != nil || result.Transferred != 2 || result.Skipped != 2 || result.Started != 0 {
		t.Fatalf("transfer=%+v err=%v", result, err)
	}
	if a.view.ID != "sidA" || a.view.TeamID != team2.ID || !a.manualMuted || !a.view.SpeedEnabled || a.view.SpeedMultiplier != 4 || b.view.TeamID != team1.ID || c.view.TeamID != team2.ID {
		t.Fatalf("sessions changed unexpectedly: %+v %+v %+v", a, b, c)
	}
	if mgr.stateRev.Load() <= before {
		t.Fatal("ownership change was not broadcast")
	}
	// A late result from a single-account online check can race a transfer.
	if v, err := mgr.launchFromSection("a", false, team1.ID); err != nil || v.TeamID != team2.ID {
		t.Fatal("single-account activation reclaimed a shared account")
	}
	if _, err := mgr.launchFromSection("c", false, team1.ID); err == nil {
		t.Fatal("single-account launch accepted a foreign member")
	}

	result, err = mgr.LaunchAccountsBatchForTeam([]string{"a", "b"}, false, team1.ID)
	if err != nil || result.Transferred != 1 || a.view.TeamID != team1.ID {
		t.Fatalf("transfer back=%+v err=%v", result, err)
	}
	if _, err := mgr.LaunchAccountsBatchForTeam([]string{"a", "c"}, false, team1.ID); err == nil || a.view.TeamID != team1.ID {
		t.Fatal("non-member was not rejected atomically")
	}
	if _, err := mgr.LaunchAccountsBatchForTeam([]string{"a"}, false, "missing"); err == nil {
		t.Fatal("missing team accepted")
	}
	if _, err := mgr.LaunchAccountsBatchForTeam([]string{"a"}, false, ""); err != nil || a.view.TeamID != team1.ID {
		t.Fatal("ungrouped launch changed running ownership")
	}

	// Concurrent group launches must leave exactly one stable runtime owner.
	var wg sync.WaitGroup
	for _, teamID := range []string{team1.ID, team2.ID} {
		wg.Add(1)
		go func(teamID string) {
			defer wg.Done()
			for i := 0; i < 8; i++ {
				if _, err := mgr.LaunchAccountsBatchForTeam([]string{"a"}, false, teamID); err != nil {
					t.Errorf("concurrent launch: %v", err)
				}
			}
		}(teamID)
	}
	wg.Wait()
	if a.view.TeamID != team1.ID && a.view.TeamID != team2.ID {
		t.Fatalf("invalid concurrent owner %q", a.view.TeamID)
	}
	if _, err := mgr.LaunchAccountsBatchForTeam([]string{"a"}, false, team1.ID); err != nil {
		t.Fatal(err)
	}

	views := filterTeamWindows([]SessionView{a.view, b.view, c.view}, team1.ID)
	if len(views) != 2 || views[0].AccountID != "a" || views[1].AccountID != "b" {
		t.Fatalf("group window selection=%+v", views)
	}

	post := func(body string) int {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/teams", strings.NewReader(body))
		srv.handleTeams(rec, req)
		return rec.Code
	}
	body, _ := json.Marshal(account.TeamEdit{Action: "save", ID: team1.ID, Name: "一队", AccountIDs: []string{"b"}})
	if code := post(string(body)); code != 200 {
		t.Fatalf("save status=%d", code)
	}
	if a.view.TeamID != "" || b.view.TeamID != team1.ID || c.view.TeamID != team2.ID {
		t.Fatal("membership edit did not clear just removed session")
	}
	if code := post(`{"action":"delete","id":"` + team2.ID + `"}`); code != 200 || c.view.TeamID != "" {
		t.Fatalf("delete code=%d team=%s", code, c.view.TeamID)
	}
}
