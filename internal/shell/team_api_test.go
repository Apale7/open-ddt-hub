//go:build windows

package shell

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"ddt-hub/internal/account"
)

func TestTeamMutationAPICatalogAndNoLogin(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)
	post := func(path, body string, want int, dest any) {
		t.Helper()
		resp, err := cli.Post(srv.URL()+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s returned %d, expected %d", path, resp.StatusCode, want)
		}
		if dest != nil {
			if err := json.NewDecoder(resp.Body).Decode(dest); err != nil {
				t.Fatal(err)
			}
		}
	}
	before := mgr.State()
	var team account.Team
	post("/api/teams", `{"action":"save","name":"跨区卖货","account_ids":[]}`, 200, &team)
	if team.ID == "" || team.AccountIDs == nil {
		t.Fatalf("bad create response: %+v", team)
	}
	post("/api/teams", `{"action":"collapse","id":"`+team.ID+`","collapsed":true}`, 200, nil)
	post("/api/teams", `{"action":"collapse","collapsed":false}`, 400, nil)
	post("/api/teams", `{"action":"save","name":"invalid","account_ids":["gone"]}`, 400, nil)
	post("/api/preferences", `{"account_view_mode":"teams","detached_power_inherit":true}`, 200, nil)
	st := mgr.State()
	if st.CatalogRev <= before.CatalogRev || len(st.Teams) != 1 || !st.Teams[0].Collapsed || st.Teams[0].ID != team.ID || st.Preferences.AccountViewMode != "teams" || !st.Preferences.DetachedPowerInherit || len(st.Sessions) != 0 {
		t.Fatal("team API did not update catalog and preferences independently of login")
	}
	b := &StateBroadcast{mgr: mgr, lite: mgr.StateLite()}
	if !bytes.Contains(b.FullSSEFrame(), []byte(team.ID)) || bytes.Contains(b.LiteSSEFrame(), []byte(team.ID)) {
		t.Fatal("team members belong in the full catalog only")
	}
	post("/api/teams", `{"action":"delete","id":"`+team.ID+`"}`, 200, nil)
	if got := mgr.State().Teams; got == nil || len(got) != 0 {
		t.Fatalf("expected a non-nil empty list, got %#v", got)
	}
}
