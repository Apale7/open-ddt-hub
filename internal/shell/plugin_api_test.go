//go:build windows

package shell

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/protocol"
	"ddt-hub/internal/version"
	"ddt-hub/internal/webview2/edge"
	"ddt-hub/internal/worker"
)

func readPluginDiscoveryForTest(t *testing.T, dataDir string) PluginAPIDiscovery {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dataDir, pluginAPIDiscoveryFilename))
	if err != nil {
		t.Fatalf("read %s: %v", pluginAPIDiscoveryFilename, err)
	}
	var disc PluginAPIDiscovery
	if err := json.Unmarshal(raw, &disc); err != nil {
		t.Fatalf("unmarshal %s: %v", pluginAPIDiscoveryFilename, err)
	}
	return disc
}

func doPluginAPIReq(t *testing.T, method, url, token string, extraHeaders map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("NewRequest(%s %s): %v", method, url, err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s failed: %v", method, url, err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, body
}

func collectJSONKeys(v any, out map[string]struct{}) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			out[k] = struct{}{}
			collectJSONKeys(val, out)
		}
	case []any:
		for _, elem := range x {
			collectJSONKeys(elem, out)
		}
	}
}

func TestPluginAPIDefaultOffAndLifecyclePersistence(t *testing.T) {
	dataDir := t.TempDir()
	storePath := filepath.Join(dataDir, "store.json")
	store, err := account.OpenStore(storePath)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	srv, err := StartServer(mgr, nil)
	if err != nil {
		mgr.Close()
		t.Fatalf("StartServer: %v", err)
	}
	cli := newShellAuthClient(srv)

	// 1. Default OFF: not running, no discovery file.
	discPath := filepath.Join(dataDir, pluginAPIDiscoveryFilename)
	if st := mgr.PluginAPIStatus(); st.Enabled || st.Running {
		t.Fatalf("expected plugin API disabled by default, got %+v", st)
	}
	if _, err := os.Stat(discPath); !os.IsNotExist(err) {
		t.Fatalf("expected no %s when disabled, stat err=%v", pluginAPIDiscoveryFilename, err)
	}

	// 2. Enable via workbench preferences API.
	prefResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"plugin_api_enabled":true}`))
	if err != nil || prefResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences plugin_api_enabled=true failed: err=%v resp=%v", err, prefResp)
	}
	_ = prefResp.Body.Close()

	st := mgr.PluginAPIStatus()
	if !st.Enabled || !st.Running || st.BaseURL == "" || st.APIVersion != "v1" {
		t.Fatalf("expected plugin API running after toggle, got %+v", st)
	}
	disc := readPluginDiscoveryForTest(t, dataDir)
	if disc.SchemaVersion != 1 || disc.APIVersion != "v1" || disc.Edition != version.PublicEdition() ||
		disc.AppName != version.PublicAppName() || disc.PID != os.Getpid() ||
		disc.BaseURL != st.BaseURL || disc.APIPrefix != "/api/v1" || len(disc.Token) < 32 {
		t.Fatalf("invalid discovery file: %+v", disc)
	}

	// Verify /api/state exposes status without leaking token.
	stateResp, err := cli.Get(srv.URL() + "/api/state")
	if err != nil || stateResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/state failed: err=%v resp=%v", err, stateResp)
	}
	stateRaw, _ := io.ReadAll(stateResp.Body)
	_ = stateResp.Body.Close()
	if strings.Contains(string(stateRaw), disc.Token) {
		t.Fatalf("/api/state leaked plugin API bearer token!")
	}

	// 3. Shutdown removes discovery file; restarting with same store restores enabled state.
	_ = srv.Close()
	mgr.Close()
	if _, err := os.Stat(discPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s removed on manager Close, stat err=%v", pluginAPIDiscoveryFilename, err)
	}

	store2, err := account.OpenStore(storePath)
	if err != nil {
		t.Fatalf("re-open store: %v", err)
	}
	mgr2, err := NewManager(store2)
	if err != nil {
		t.Fatalf("re-create Manager: %v", err)
	}
	defer mgr2.Close()

	if st2 := mgr2.PluginAPIStatus(); !st2.Enabled || !st2.Running {
		t.Fatalf("expected plugin API auto-started on restart, got %+v", st2)
	}
	disc2 := readPluginDiscoveryForTest(t, dataDir)
	if disc2.Token == disc.Token {
		t.Fatalf("expected fresh random token across restarts")
	}

	// 4. Disabling stops listener and removes discovery file cleanly.
	if _, err := mgr2.SetPluginAPIEnabled(false); err != nil {
		t.Fatalf("SetPluginAPIEnabled(false): %v", err)
	}
	if st3 := mgr2.PluginAPIStatus(); st3.Enabled || st3.Running {
		t.Fatalf("expected plugin API stopped after disable, got %+v", st3)
	}
	if _, err := os.Stat(discPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s removed after disable, stat err=%v", pluginAPIDiscoveryFilename, err)
	}
}

func TestPluginAPIDisableStillStopsOnSaveFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.json")
	store, err := account.OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{store: store}
	defer m.stopPluginAPI()
	if _, err := m.SetPluginAPIEnabled(true); err != nil {
		t.Fatal(err)
	}
	disc := readPluginDiscoveryForTest(t, filepath.Dir(path))
	// Block the preference write without affecting the discovery file.
	if err := os.Mkdir(path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetPluginAPIEnabled(false); err == nil {
		t.Fatal("missing persistence error")
	}
	if st := m.PluginAPIStatus(); st.Running || st.Enabled {
		t.Fatalf("disabled API still active: %+v", st)
	}
	if resp, err := http.Get(disc.BaseURL + "/api/v1/info"); err == nil {
		resp.Body.Close()
		t.Fatal("listener still accepts requests after disable")
	}
}

func TestPluginAPITokenRotationAndSecurityIsolation(t *testing.T) {
	dataDir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(dataDir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	if _, err := mgr.SetPluginAPIEnabled(true); err != nil {
		t.Fatalf("SetPluginAPIEnabled(true): %v", err)
	}
	disc1 := readPluginDiscoveryForTest(t, dataDir)

	// 1. Plugin API rejects missing token (401), invalid token (401), non-GET (405), Origin (403).
	resp, body := doPluginAPIReq(t, http.MethodGet, disc1.BaseURL+"/api/v1/info", "", nil)
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(string(body), `"code":"unauthorized"`) {
		t.Fatalf("expected 401 unauthorized without token, got %d %s", resp.StatusCode, body)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("plugin API must never emit CORS header")
	}
	if resp.Header.Get("X-DDTHub-API-Version") != "v1" || resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("missing version/cache headers: %v", resp.Header)
	}

	resp, _ = doPluginAPIReq(t, http.MethodGet, disc1.BaseURL+"/api/v1/info", "wrong-token", nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong token, got %d", resp.StatusCode)
	}

	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		resp, body = doPluginAPIReq(t, m, disc1.BaseURL+"/api/v1/info", disc1.Token, nil)
		if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodGet || !strings.Contains(string(body), `"method_not_allowed"`) {
			t.Fatalf("%s expected 405 method_not_allowed, got %d allow=%q body=%s", m, resp.StatusCode, resp.Header.Get("Allow"), body)
		}
	}

	resp, body = doPluginAPIReq(t, http.MethodGet, disc1.BaseURL+"/api/v1/info", disc1.Token, map[string]string{
		"Origin": "https://evil.example",
	})
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), `"forbidden_origin"`) || resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("expected 403 forbidden_origin without CORS, got %d %s", resp.StatusCode, body)
	}

	// 2. Credential isolation: shell UI token and worker token MUST NOT work on Plugin API,
	//    and Plugin API token MUST NOT work on shell /api/* or /internal/worker/*.
	for name, tok := range map[string]string{"ui_token": srv.UIAuthToken(), "worker_token": mgr.AuthToken()} {
		resp, _ = doPluginAPIReq(t, http.MethodGet, disc1.BaseURL+"/api/v1/info", tok, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s must be rejected by Plugin API, got %d", name, resp.StatusCode)
		}
	}

	for _, hdr := range []string{uiAuthHeaderName, "X-DDTHub-Token"} {
		req, _ := http.NewRequest(http.MethodGet, srv.URL()+"/api/state", nil)
		req.Header.Set(hdr, disc1.Token)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /api/state with %s: %v", hdr, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("plugin token via %s must be rejected by /api/state, got %d", hdr, r.StatusCode)
		}
	}

	workerReq, _ := http.NewRequest(http.MethodPost, srv.URL()+"/internal/worker/report", bytes.NewBufferString(`{}`))
	workerReq.Header.Set("X-DDTHub-Token", disc1.Token)
	workerResp, err := http.DefaultClient.Do(workerReq)
	if err != nil {
		t.Fatalf("POST /internal/worker/report with plugin token: %v", err)
	}
	_ = workerResp.Body.Close()
	if workerResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("plugin token must be rejected by /internal/worker/report, got %d", workerResp.StatusCode)
	}

	// 3. Workbench security hardening: unauth -> 401, cross-origin -> 403, Sec-Fetch-Site: cross-site -> 403,
	//    HttpOnly cookie auth -> 200, explicit --dev-ui origin -> exact CORS echo (never *).
	unauthState, err := http.Get(srv.URL() + "/api/state")
	if err != nil {
		t.Fatalf("unauth GET /api/state: %v", err)
	}
	_ = unauthState.Body.Close()
	if unauthState.StatusCode != http.StatusUnauthorized || unauthState.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("expected 401 and no CORS on unauth /api/state, got %d cors=%q", unauthState.StatusCode, unauthState.Header.Get("Access-Control-Allow-Origin"))
	}

	crossOriginReq, _ := http.NewRequest(http.MethodGet, srv.URL()+"/api/state", nil)
	crossOriginReq.Header.Set(uiAuthHeaderName, srv.UIAuthToken())
	crossOriginReq.Header.Set("Origin", "https://attacker.example")
	crossOriginResp, err := http.DefaultClient.Do(crossOriginReq)
	if err != nil {
		t.Fatalf("cross-origin GET /api/state: %v", err)
	}
	_ = crossOriginResp.Body.Close()
	if crossOriginResp.StatusCode != http.StatusForbidden || crossOriginResp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("expected 403 on cross-origin /api/state, got %d", crossOriginResp.StatusCode)
	}

	crossSiteReq, _ := http.NewRequest(http.MethodGet, srv.URL()+"/api/state", nil)
	crossSiteReq.Header.Set(uiAuthHeaderName, srv.UIAuthToken())
	crossSiteReq.Header.Set("Sec-Fetch-Site", "cross-site")
	crossSiteResp, err := http.DefaultClient.Do(crossSiteReq)
	if err != nil {
		t.Fatalf("cross-site GET /api/state: %v", err)
	}
	_ = crossSiteResp.Body.Close()
	if crossSiteResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on Sec-Fetch-Site: cross-site, got %d", crossSiteResp.StatusCode)
	}

	cookieCli := newShellCookieClient(srv)
	cookieResp, err := cookieCli.Get(srv.URL() + "/api/state")
	if err != nil {
		t.Fatalf("cookie GET /api/state: %v", err)
	}
	_ = cookieResp.Body.Close()
	if cookieResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with %s cookie, got %d", uiAuthCookieName, cookieResp.StatusCode)
	}

	srv.SetDevUIOrigin("http://127.0.0.1:5173")
	devReq, _ := http.NewRequest(http.MethodGet, srv.URL()+"/api/state", nil)
	devReq.Header.Set(uiAuthHeaderName, srv.UIAuthToken())
	devReq.Header.Set("Origin", "http://127.0.0.1:5173")
	devResp, err := http.DefaultClient.Do(devReq)
	if err != nil {
		t.Fatalf("dev-ui GET /api/state: %v", err)
	}
	_ = devResp.Body.Close()
	if devResp.StatusCode != http.StatusOK || devResp.Header.Get("Access-Control-Allow-Origin") != "http://127.0.0.1:5173" {
		t.Fatalf("expected exact loopback dev-ui origin echoed, got %d cors=%q", devResp.StatusCode, devResp.Header.Get("Access-Control-Allow-Origin"))
	}

	// 4. Token rotation revokes old token immediately and updates plugin_api.json.
	rotResp, err := cli.Post(srv.URL()+"/api/plugin-api/rotate-token", "application/json", nil)
	if err != nil || rotResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/plugin-api/rotate-token failed: err=%v resp=%v", err, rotResp)
	}
	_ = rotResp.Body.Close()

	disc2 := readPluginDiscoveryForTest(t, dataDir)
	if disc2.Token == "" || disc2.Token == disc1.Token {
		t.Fatalf("expected rotated token to change")
	}
	resp, _ = doPluginAPIReq(t, http.MethodGet, disc1.BaseURL+"/api/v1/info", disc1.Token, nil)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old token must fail with 401 after rotation, got %d", resp.StatusCode)
	}
	resp, _ = doPluginAPIReq(t, http.MethodGet, disc2.BaseURL+"/api/v1/info", disc2.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("new token must succeed after rotation, got %d", resp.StatusCode)
	}
}

func TestPluginAPISessionsFollowWindowFocusAndAccountOrder(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{store: store, activeSessionID: "A", sessions: []*managedSession{
		{view: SessionView{ID: "A", AccountID: "b", Stage: "online"}},
		{view: SessionView{ID: "B", AccountID: "a", Stage: "online", Detached: true}},
	}}
	s := &pluginAPIServer{mgr: m}
	check := func(active, first string) {
		t.Helper()
		w := httptest.NewRecorder()
		s.handleSessions(w, httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil))
		var got PluginAPISessionsResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.ActiveSessionID != active || len(got.Sessions) != 2 || got.Sessions[0].SessionID != first {
			t.Errorf("expected active=%s first=%s, got %s", active, first, w.Body)
		}
	}
	check("A", "A") // warm the response cache
	m.observeWindowFocus("B")
	check("B", "A")
	m.changeWindowOwners(map[string]StageLayoutInfo{"B": {}}, false, StageLayoutInfo{}, "A")
	check("A", "A")
	m.SyncSessionsToAccountOrder()
	check("A", "B")
}

func TestPluginAPIDataLifecycleReadinessAndWhitelist(t *testing.T) {
	dataDir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(dataDir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	if _, err := mgr.SetPluginAPIEnabled(true); err != nil {
		t.Fatalf("SetPluginAPIEnabled(true): %v", err)
	}
	disc := readPluginDiscoveryForTest(t, dataDir)

	// 1. Seed a connecting session that ALSO has pre-seeded store RoleNick/RoleGrade/RoleFightPower
	//    to verify public API v1 reads ONLY live session data (pending until Login.ashx arrives).
	mgr.mu.Lock()
	mgr.activeSessionID = "sess_pub_1"
	mgr.sessions = []*managedSession{
		{
			view: SessionView{
				ID:             "sess_pub_1",
				AccountID:      "acc_secret_id",
				Channel:        protocol.Channel7RoadClassic,
				Username:       "secret_login_user",
				Remark:         "内部备注",
				ServerKey:      "classic_4",
				ServerName:     "经典 4 区",
				ServerShort:    "4区",
				Stage:          "loading",
				Active:         true,
				RoleNick:       "旧缓存昵称",
				RoleGrade:      65,
				RoleFightPower: 99999,
			},
			roleID: "stale_role",
		},
		{
			view: SessionView{
				ID:        "sess_err_hidden",
				AccountID: "acc_err",
				Channel:   protocol.Channel7RoadClassic,
				ServerKey: "classic_4",
				Stage:     "error",
			},
		},
	}
	mgr.mu.Unlock()
	mgr.bumpPublicRev()

	// Connecting phase: error session hidden, connecting session all pending with null numeric fields.
	resp, rawSessions := doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/sessions", disc.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /sessions status=%d body=%s", resp.StatusCode, rawSessions)
	}
	var sResp PluginAPISessionsResponse
	if err := json.Unmarshal(rawSessions, &sResp); err != nil {
		t.Fatalf("unmarshal sessions: %v", err)
	}
	if sResp.SessionCount != 1 || len(sResp.Sessions) != 1 || sResp.ActiveSessionID != "sess_pub_1" {
		t.Fatalf("unexpected connecting sessions: %+v", sResp)
	}
	s0 := sResp.Sessions[0]
	if s0.Status != "connecting" || s0.RoleNick != "" || s0.Grade != nil || s0.FightPower != nil || s0.Room != nil ||
		s0.DataStatus.Profile != "pending" || s0.DataStatus.Room != "pending" || s0.DataStatus.Labyrinth != "pending" || s0.DataStatus.Mail != "pending" {
		t.Fatalf("pre-seeded cache leaked or wrong pending state: %+v", s0)
	}

	// Error session returns 404 session_not_found on subresources.
	resp, body := doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/sessions/sess_err_hidden/profile", disc.Token, nil)
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), `"session_not_found"`) {
		t.Fatalf("expected 404 session_not_found for error session, got %d %s", resp.StatusCode, body)
	}

	// 2. Deliver live Login.ashx profile (including real zeros: Gold=0, VIPLevel=0, WinCount=0),
	//    online + TCPKeyReady + PvE room + battle + mail + labyrinth (first without buff data, then with buff data).
	capturedAt := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID:   "sess_pub_1",
		Stage:       "online",
		TCPKeyReady: true,
		Profile: &protocol.PlayerProfileSummary{
			RoleID:        "10086",
			NickName:      "烈火小弹",
			Grade:         70,
			FightPower:    185000,
			GP:            9876543,
			VIPLevel:      0,
			Attack:        1200,
			Defence:       1100,
			Agility:       900,
			Luck:          850,
			HP:            24000,
			Gold:          0,
			Money:         520,
			GiftToken:     300,
			ConsortiaID:   88,
			ConsortiaName: "弹王公会",
			WinCount:      0,
			TotalCount:    12,
			CapturedAt:    capturedAt,
		},
		MailSummary: &protocol.MailSummaryState{
			HasData:         true,
			Total:           15,
			Unread:          3,
			WithAttachments: 2,
			HasNewNotify:    true,
			CapturedAt:      capturedAt,
		},
		Room: &protocol.RoomState{
			ChannelNo:      2,
			ChannelName:    "2线",
			InRoom:         true,
			InBattle:       true,
			RoomNo:         42,
			RoomType:       4,
			DungeonName:    "邪神部落",
			Difficulty:     "英雄",
			Started:        true,
			MyTurn:         true,
			TurnDuration:   10,
			TurnDeadlineMs: time.Now().Add(8 * time.Second).UnixMilli(),
		},
		Labyrinth: &protocol.LabyrinthState{
			HasData:     true,
			HasBuffData: false,
			InLabyrinth: true,
			CurFloor:    32,
			MaxFloor:    60,
			FightCount:  2,
			SuitCounts:  [3]int{4, 10, 6},
			PickedTotal: 20,
			UpdatedAtMs: capturedAt.UnixMilli(),
		},
	})

	// Check /sessions
	resp, rawSessions = doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/sessions", disc.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /sessions online status=%d", resp.StatusCode)
	}
	if err := json.Unmarshal(rawSessions, &sResp); err != nil {
		t.Fatalf("unmarshal online sessions: %v", err)
	}
	s0 = sResp.Sessions[0]
	if s0.Status != "in_battle" || s0.RoleID != "10086" || s0.RoleNick != "烈火小弹" ||
		s0.Grade == nil || *s0.Grade != 70 || s0.FightPower == nil || *s0.FightPower != 185000 ||
		s0.ChannelNo == nil || *s0.ChannelNo != 2 || s0.ChannelName != "2线" ||
		s0.Room == nil || s0.Room.RoomNo != 42 || s0.Room.Mode != "pve" || s0.Room.DungeonName != "邪神部落" || s0.Room.Difficulty != "英雄" || !s0.Room.Started ||
		s0.DataStatus.Profile != "ready" || s0.DataStatus.Room != "ready" || s0.DataStatus.Labyrinth != "ready" || s0.DataStatus.Mail != "ready" {
		t.Fatalf("unexpected online overview: %+v", s0)
	}

	// Check /profile preserves real zeros (gold=0, vip_level=0, wins=0) and mail counts.
	resp, rawProfile := doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/sessions/sess_pub_1/profile", disc.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /profile status=%d body=%s", resp.StatusCode, rawProfile)
	}
	var pResp PluginAPIProfileResponse
	if err := json.Unmarshal(rawProfile, &pResp); err != nil {
		t.Fatalf("unmarshal profile: %v", err)
	}
	if pResp.Status != "ready" || pResp.Source != "login_snapshot" || pResp.Profile == nil ||
		pResp.Profile.Assets.Gold != 0 || pResp.Profile.Assets.Money != 520 || pResp.Profile.VIPLevel != 0 ||
		pResp.Profile.CombatRecord.Wins != 0 || pResp.Profile.CombatRecord.Total != 12 ||
		pResp.MailSummary.Status != "ready" || *pResp.MailSummary.Total != 15 || *pResp.MailSummary.Unread != 3 || !pResp.MailSummary.HasNewNotify {
		t.Fatalf("unexpected profile response: %+v", pResp)
	}

	// Check /labyrinth when HasBuffData==false -> totals==null and active_suit_ids==[] (never null)
	resp, rawLabNoBuff := doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/sessions/sess_pub_1/labyrinth", disc.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /labyrinth (no buff) status=%d body=%s", resp.StatusCode, rawLabNoBuff)
	}
	if !strings.Contains(string(rawLabNoBuff), `"active_suit_ids":[]`) || !strings.Contains(string(rawLabNoBuff), `"totals":null`) {
		t.Fatalf("expected active_suit_ids:[] and totals:null when !has_buff_data, got: %s", rawLabNoBuff)
	}

	// Now update labyrinth with buff totals and active suits
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID: "sess_pub_1",
		Labyrinth: &protocol.LabyrinthState{
			HasData:        true,
			HasBuffData:    true,
			InLabyrinth:    true,
			CurFloor:       55,
			MaxFloor:       60,
			MyRank:         7,
			SuitCounts:     [3]int{10, 29, 15},
			PickedTotal:    54,
			RemainingPicks: 5,
			ActiveSuitIDs:  []int{1, 2},
			Totals:         protocol.LabyrinthTotals{AttackFlat: 450, CritRate: 25, VampirePermille: 80},
			OfferBuffIDs:   []int{11, 22, 33},
			Selecting:      true,
			UpdatedAtMs:    capturedAt.Add(time.Minute).UnixMilli(),
		},
	})
	resp, rawLabFull := doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/sessions/sess_pub_1/labyrinth", disc.Token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /labyrinth (full) status=%d", resp.StatusCode)
	}
	var lResp PluginAPILabyrinthResponse
	if err := json.Unmarshal(rawLabFull, &lResp); err != nil {
		t.Fatalf("unmarshal labyrinth: %v", err)
	}
	if lResp.Status != "ready" || lResp.Labyrinth == nil || !lResp.Labyrinth.HasBuffData ||
		lResp.Labyrinth.Totals == nil || lResp.Labyrinth.Totals.AttackFlat != 450 ||
		lResp.Labyrinth.MyRank == nil || *lResp.Labyrinth.MyRank != 7 ||
		len(lResp.Labyrinth.ActiveSuitIDs) != 2 {
		t.Fatalf("unexpected full labyrinth response: %+v", lResp)
	}

	// 3. Strict Contract Whitelist Guard across ALL 4 endpoints.
	_, rawInfo := doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/info", disc.Token, nil)
	allKeys := map[string]struct{}{}
	for name, raw := range map[string][]byte{
		"info":      rawInfo,
		"sessions":  rawSessions,
		"profile":   rawProfile,
		"labyrinth": rawLabFull,
	} {
		var parsed any
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("parse %s raw JSON: %v", name, err)
		}
		collectJSONKeys(parsed, allKeys)
		if strings.Contains(string(raw), "secret_login_user") || strings.Contains(string(raw), "acc_secret_id") {
			t.Fatalf("%s leaked private username or account_id: %s", name, raw)
		}
	}
	forbiddenKeys := []string{
		"username", "account_id", "password", "secondary_password", "cookie",
		"worker_pid", "host_hwnd", "child_hwnd", "stage_rect",
		"my_turn", "turn_countdown", "turn_deadline_ms",
		"selecting", "offer_buff_ids", "raw_attrs", "livings", "wind",
		"chat", "title", "sender", "mail_id", "self_hp", "self_dander",
	}
	for _, bad := range forbiddenKeys {
		if _, found := allKeys[bad]; found {
			t.Fatalf("FORBIDDEN internal field %q leaked into public Plugin API v1 JSON!", bad)
		}
	}

	// 4. Role switch within the same session invalidates old labyrinth, mail, and room.
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID: "sess_pub_1",
		Profile: &protocol.PlayerProfileSummary{
			RoleID:     "20099",
			NickName:   "切换小号",
			Grade:      40,
			FightPower: 50000,
			CapturedAt: capturedAt.Add(2 * time.Minute),
		},
	})
	resp, rawLabAfterSwitch := doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/sessions/sess_pub_1/labyrinth", disc.Token, nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(rawLabAfterSwitch), `"status":"pending"`) {
		t.Fatalf("expected labyrinth invalidated to pending after role switch, got %d %s", resp.StatusCode, rawLabAfterSwitch)
	}
	resp, rawProfAfterSwitch := doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/sessions/sess_pub_1/profile", disc.Token, nil)
	var pSwitch PluginAPIProfileResponse
	_ = json.Unmarshal(rawProfAfterSwitch, &pSwitch)
	if pSwitch.Profile == nil || pSwitch.Profile.RoleID != "20099" || pSwitch.MailSummary.Status != "pending" {
		t.Fatalf("expected new role profile and pending mail after role switch, got %+v", pSwitch)
	}

	// 5. TCP disconnect clears room readiness and marks status unknown.
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID:       "sess_pub_1",
		TCPDisconnected: true,
	})
	_, rawAfterDisc := doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/sessions", disc.Token, nil)
	var sDisc PluginAPISessionsResponse
	_ = json.Unmarshal(rawAfterDisc, &sDisc)
	if len(sDisc.Sessions) != 1 || sDisc.Sessions[0].Status != "unknown" || sDisc.Sessions[0].DataStatus.Room != "pending" || sDisc.Sessions[0].Room != nil {
		t.Fatalf("expected status=unknown and room=pending after TCP disconnect, got %+v", sDisc.Sessions)
	}

	// 6. Error / closed removes session from /sessions and returns 404 on subresources.
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID: "sess_pub_1",
		Stage:     "closed",
	})
	_, rawClosed := doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/sessions", disc.Token, nil)
	var sClosed PluginAPISessionsResponse
	_ = json.Unmarshal(rawClosed, &sClosed)
	if sClosed.SessionCount != 0 || len(sClosed.Sessions) != 0 {
		t.Fatalf("expected 0 live sessions after close, got %+v", sClosed)
	}
	resp, _ = doPluginAPIReq(t, http.MethodGet, disc.BaseURL+"/api/v1/sessions/sess_pub_1/profile", disc.Token, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on closed session profile, got %d", resp.StatusCode)
	}
}

func TestPluginAPIPollingTriggersZeroUpstreamGameRequests(t *testing.T) {
	var upstreamHits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		switch strings.ToLower(r.URL.Path) {
		case "/config.xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<?xml version="1.0"?><root><config><FLASHSITE value="http://127.0.0.1/flash/"/><REQUEST_PATH value="` + "http://" + r.Host + `/"/></config></root>`))
		case "/login.ashx":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<Result value="true" message="Success!"><Item ID="33445" UserName="secret_u" NickName="零请求测试" Grade="66" FightPower="142000" Gold="1000" Money="200" GiftToken="50" Attack="800" Defence="700" Agility="600" Luck="500" hp="18000" /></Result>`))
		case "/loadusermail.ashx":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<Result value="true"><Item ID="1" Title="秘密标题" Sender="GM" IsRead="false" Annex1="1001" /><Item ID="2" Title="已读" Sender="SYS" IsRead="true" /></Result>`))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer upstream.Close()

	bridge, err := protocol.StartClassicBridge(protocol.BridgeOptions{EnableTCPRelay: false, BindPolicyPort843: false})
	if err != nil {
		t.Fatalf("StartClassicBridge: %v", err)
	}
	defer bridge.Close()

	var evMu sync.Mutex
	var capturedProf *protocol.PlayerProfileSummary
	mailTracker := protocol.NewMailTracker()
	evCh, unsub := bridge.Subscribe()
	defer unsub()
	go func() {
		for ev := range evCh {
			if ev.Type == protocol.EventPlayerProfile {
				if p, ok := ev.Payload.(*protocol.PlayerProfile); ok && p != nil {
					s := p.Summary()
					evMu.Lock()
					capturedProf = s
					evMu.Unlock()
				}
			}
			mailTracker.HandleEvent(ev)
		}
	}()

	_, err = bridge.RewriteLaunchParams(&protocol.GameLaunchParams{
		MovieURL:  upstream.URL + "/Loading.swf?config=" + upstream.URL + "/config.xml",
		FlashVars: "",
		BaseURL:   upstream.URL + "/",
	})
	if err != nil {
		t.Fatalf("RewriteLaunchParams: %v", err)
	}

	// Simulate normal Flash client loading config.xml, Login.ashx & LoadUserMail.ashx through bridge.
	for _, p := range []string{"/config.xml", "/req/Login.ashx", "/req/LoadUserMail.ashx"} {
		r, err := http.Get(bridge.ListenURL() + p)
		if err != nil {
			t.Fatalf("bridge GET %s: %v", p, err)
		}
		_, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
	}

	deadline := time.Now().Add(3 * time.Second)
	var profCopy *protocol.PlayerProfileSummary
	var mailSnap protocol.MailSummaryState
	for time.Now().Before(deadline) {
		evMu.Lock()
		profCopy = capturedProf
		evMu.Unlock()
		mailSnap = mailTracker.State()
		if profCopy != nil && mailSnap.HasData {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if profCopy == nil {
		t.Fatalf("expected bridge to capture Login.ashx profile passively")
	}
	if !mailSnap.HasData || mailSnap.Total != 2 || mailSnap.Unread != 1 || mailSnap.WithAttachments != 1 {
		t.Fatalf("unexpected passive mail snapshot: %+v", mailSnap)
	}

	hitsBeforePolling := upstreamHits.Load()

	dataDir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(dataDir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()
	if _, err := mgr.SetPluginAPIEnabled(true); err != nil {
		t.Fatalf("SetPluginAPIEnabled: %v", err)
	}
	disc := readPluginDiscoveryForTest(t, dataDir)

	mgr.mu.Lock()
	mgr.activeSessionID = "sess_zero_req"
	mgr.sessions = []*managedSession{{
		view: SessionView{ID: "sess_zero_req", Channel: protocol.Channel7RoadClassic, ServerKey: "classic_4", Stage: "online", Active: true},
	}}
	mgr.mu.Unlock()
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID:   "sess_zero_req",
		Stage:       "online",
		TCPKeyReady: true,
		Profile:     profCopy,
		MailSummary: &mailSnap,
	})

	// Poll all Plugin API endpoints 50 times each -> upstream game server hits MUST stay unchanged (+0).
	for i := 0; i < 50; i++ {
		for _, path := range []string{
			"/api/v1/sessions",
			"/api/v1/sessions/sess_zero_req/profile",
			"/api/v1/sessions/sess_zero_req/labyrinth",
		} {
			resp, _ := doPluginAPIReq(t, http.MethodGet, disc.BaseURL+path, disc.Token, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("poll %s status=%d", path, resp.StatusCode)
			}
		}
	}
	if got := upstreamHits.Load(); got != hitsBeforePolling {
		t.Fatalf("external Plugin API polling triggered %d extra upstream game requests (want 0)", got-hitsBeforePolling)
	}
}

func TestPluginAPIPythonExampleDashboard(t *testing.T) {
	pythonExe, err := exec.LookPath("python")
	if err != nil {
		t.Skip("python not available on PATH")
	}
	scriptPath := filepath.Join("..", "..", "examples", "plugin-api-v1", "dashboard.py")
	if _, err := os.Stat(scriptPath); err != nil {
		t.Fatalf("missing Python example %s: %v", scriptPath, err)
	}

	dataDir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(dataDir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()
	if _, err := mgr.SetPluginAPIEnabled(true); err != nil {
		t.Fatalf("SetPluginAPIEnabled: %v", err)
	}

	now := time.Now().UTC()
	mgr.mu.Lock()
	mgr.activeSessionID = "sess_py_1"
	mgr.sessions = []*managedSession{
		{
			view: SessionView{
				ID:          "sess_py_1",
				Channel:     protocol.Channel7RoadClassic,
				ServerKey:   "classic_4",
				ServerName:  "经典 4 区",
				ServerShort: "4区",
				Stage:       "online",
				Active:      true,
			},
		},
		{
			view: SessionView{
				ID:          "sess_py_2",
				Channel:     protocol.Channel4399Classic,
				ServerKey:   "4399_s1",
				ServerName:  "4399 1-2服",
				ServerShort: "4399-1",
				Stage:       "loading",
			},
		},
	}
	mgr.mu.Unlock()
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID:   "sess_py_1",
		Stage:       "online",
		TCPKeyReady: true,
		Profile: &protocol.PlayerProfileSummary{
			RoleID:        "90001",
			NickName:      "示例弹王",
			Grade:         70,
			FightPower:    210500,
			Gold:          123456,
			Money:         888,
			GiftToken:     450,
			ConsortiaName: "光明顶",
			CapturedAt:    now,
		},
		MailSummary: &protocol.MailSummaryState{
			HasData:         true,
			Total:           10,
			Unread:          2,
			WithAttachments: 1,
			CapturedAt:      now,
		},
		Room: &protocol.RoomState{
			ChannelNo:   1,
			ChannelName: "1线",
			InRoom:      true,
			RoomNo:      18,
			RoomType:    4,
			DungeonName: "波谷王城",
			Difficulty:  "普通",
		},
		Labyrinth: &protocol.LabyrinthState{
			HasData:     true,
			HasBuffData: true,
			InLabyrinth: true,
			CurFloor:    45,
			MaxFloor:    60,
			SuitCounts:  [3]int{8, 20, 12},
			UpdatedAtMs: now.UnixMilli(),
		},
	})

	discPath := filepath.Join(dataDir, pluginAPIDiscoveryFilename)
	cmd := exec.Command(pythonExe, scriptPath, "--discovery", discPath, "--once")
	cmd.Env = append(os.Environ(), "PYTHONIOENCODING=utf-8")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python dashboard.py failed: %v\noutput:\n%s", err, string(out))
	}
	text := string(out)
	for _, want := range []string{"示例弹王", "4区", "战力:210500", "秘境: 当前45层 / 最高60层", "波谷王城", "邮件:10 (未读:2, 附件:1)", "等待角色资料", "连接中"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected dashboard output to contain %q, got:\n%s", want, text)
		}
	}
}

// Optional native Windows WebView2 regression test verifying wv2InjectUIAuthCookie
// delivers the HttpOnly ddthub_ui_auth cookie automatically on fetch('/api/state').
func TestWorkbenchNativeCookieAuth(t *testing.T) {
	if os.Getenv("DDTHUB_TEST_WEBVIEW2") != "1" {
		t.Skip("requires installed WebView2 (set DDTHUB_TEST_WEBVIEW2=1)")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	procOleInitialize.Call(0)
	defer procOleUninitialize.Call()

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

	cls, _ := syscall.UTF16PtrFromString("STATIC")
	hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), 0, 0, 0, 0, 320, 240, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer procDestroyWindow.Call(hwnd)

	root, err := os.MkdirTemp("", "ddthub-wv2-cookie-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for i := 0; i < 40; i++ {
			if os.RemoveAll(root) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()

	w := Window{webViewDir: filepath.Join(root, "wv2"), mgr: mgr, uiURL: srv.URL()}
	cr, err := w.startMainWebView(hwnd)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.KeepAlive(cr)
	defer wv2CloseController(cr.GetController())

	// The docked power table and main view initialize against the same profile
	// before either finishes navigating. Neither may invalidate the other's cookie.
	dock, err := w.startMainWebView(hwnd)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.KeepAlive(dock)
	defer wv2CloseController(dock.GetController())
	w.injectUIAuthCookieOnUI(dock)
	dock.Navigate(buildPowerTableURL(srv.URL(), "dock"))

	if !wv2InjectUIAuthCookie(cr.GetController(), srv.URL(), srv.UIAuthToken()) {
		t.Fatalf("wv2InjectUIAuthCookie returned false")
	}

	got := ""
	cr.MessageCallback = func(text string) { got = text }
	// Navigate to the real shell server origin, then run fetch('/api/state') inside the page context.
	// Since uiFS is nil, "/" returns 404 on the real origin http://127.0.0.1:<port>, which still shares origin + HttpOnly cookie!
	cr.NavigationCompletedCallback = func(_ *edge.ICoreWebView2, _ *edge.ICoreWebView2NavigationCompletedEventArgs) {
		cr.Eval(`fetch('/api/state', {credentials:'same-origin'}).then(r => window.chrome.webview.postMessage('status:' + r.status)).catch(e => window.chrome.webview.postMessage('err:' + e))`)
	}
	cr.Navigate(srv.URL() + "/")

	timer := time.AfterFunc(12*time.Second, func() { procPostMessageW.Call(hwnd, wmApp+456, 0, 0) })
	defer timer.Stop()
	for got == "" {
		var m msg
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 || m.Message == wmApp+456 {
			t.Fatal("timed out waiting for WebView2 cookie fetch result")
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	if got != "status:200" {
		t.Fatalf("expected WebView2 fetch('/api/state') with injected HttpOnly cookie to return status:200, got %q", got)
	}
}

func seedBenchmarkPluginManager(b *testing.B, count int, enablePluginAPI bool) (*Manager, PluginAPIDiscovery) {
	b.Helper()
	dataDir := b.TempDir()
	store, err := account.OpenStore(filepath.Join(dataDir, "store.json"))
	if err != nil {
		b.Fatal(err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(mgr.Close)

	now := time.Now().UTC()
	mgr.mu.Lock()
	mgr.activeSessionID = "sess_bench_0"
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("sess_bench_%d", i)
		mgr.sessions = append(mgr.sessions, &managedSession{
			view: SessionView{
				ID:          id,
				Channel:     protocol.Channel7RoadClassic,
				ServerKey:   "classic_4",
				ServerName:  "经典 4 区",
				ServerShort: "4区",
				Stage:       "online",
				Active:      i == 0,
				TCPKeyReady: true,
				ChannelNo:   1,
				ChannelName: "1线",
				InRoom:      i%2 == 0,
				RoomNo:      10 + i,
				DungeonName: "邪神部落",
				Difficulty:  "英雄",
				Labyrinth: &protocol.LabyrinthState{
					HasData:     true,
					HasBuffData: true,
					InLabyrinth: true,
					CurFloor:    40 + i,
					MaxFloor:    60,
					SuitCounts:  [3]int{8, 18, 14},
					Totals:      protocol.LabyrinthTotals{AttackFlat: 300, CritRate: 20},
					UpdatedAtMs: now.UnixMilli(),
				},
			},
			room: protocol.RoomState{
				ChannelNo:   1,
				ChannelName: "1线",
				InRoom:      i%2 == 0,
				RoomNo:      10 + i,
				RoomType:    4,
				DungeonName: "邪神部落",
				Difficulty:  "英雄",
			},
			publicProfile: &protocol.PlayerProfileSummary{
				RoleID:        fmt.Sprintf("%d", 10000+i),
				NickName:      fmt.Sprintf("角色%d", i),
				Grade:         70,
				FightPower:    150000 + int64(i*1000),
				Gold:          50000,
				Money:         1000,
				GiftToken:     500,
				ConsortiaName: "基准测试公会",
				CapturedAt:    now,
			},
			mailSummary: &protocol.MailSummaryState{
				HasData:    true,
				Total:      12,
				Unread:     2,
				CapturedAt: now,
			},
			publicUpdatedAt: now,
		})
	}
	mgr.mu.Unlock()
	mgr.bumpPublicRev()

	var disc PluginAPIDiscovery
	if enablePluginAPI {
		if _, err := mgr.SetPluginAPIEnabled(true); err != nil {
			b.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(dataDir, pluginAPIDiscoveryFilename))
		if err != nil {
			b.Fatal(err)
		}
		if err := json.Unmarshal(raw, &disc); err != nil {
			b.Fatal(err)
		}
	}
	return mgr, disc
}

func BenchmarkPluginAPISessionsCacheHit(b *testing.B) {
	mgr, disc := seedBenchmarkPluginManager(b, 10, true)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	req.Header.Set("Authorization", "Bearer "+disc.Token)
	handler := mgr.pluginAPI.guard(mgr.pluginAPI.handleSessions)
	// Warm cache once
	w0 := httptest.NewRecorder()
	handler(w0, req)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("status=%d", w.Code)
		}
	}
}

func BenchmarkPluginAPISessionsCacheMiss(b *testing.B) {
	mgr, disc := seedBenchmarkPluginManager(b, 10, true)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions", nil)
	req.Header.Set("Authorization", "Bearer "+disc.Token)
	handler := mgr.pluginAPI.guard(mgr.pluginAPI.handleSessions)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		mgr.bumpPublicRev()
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("status=%d", w.Code)
		}
	}
}

func BenchmarkPluginAPIProfile(b *testing.B) {
	mgr, disc := seedBenchmarkPluginManager(b, 10, true)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/sess_bench_0/profile", nil)
	req.Header.Set("Authorization", "Bearer "+disc.Token)
	handler := mgr.pluginAPI.guard(mgr.pluginAPI.handleSessionSubresource)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("status=%d", w.Code)
		}
	}
}

func BenchmarkPluginAPILabyrinth(b *testing.B) {
	mgr, disc := seedBenchmarkPluginManager(b, 10, true)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/sess_bench_0/labyrinth", nil)
	req.Header.Set("Authorization", "Bearer "+disc.Token)
	handler := mgr.pluginAPI.guard(mgr.pluginAPI.handleSessionSubresource)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("status=%d", w.Code)
		}
	}
}

func BenchmarkManagerHandleWorkerReportPluginAPIOff(b *testing.B) {
	mgr, _ := seedBenchmarkPluginManager(b, 10, false)
	rep := worker.WorkerReport{
		SessionID: "sess_bench_0",
		Stage:     "online",
		Room: &protocol.RoomState{
			ChannelNo: 1, ChannelName: "1线", InRoom: true, RoomNo: 10, RoomType: 4, DungeonName: "邪神部落", Difficulty: "英雄",
		},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		mgr.HandleWorkerReport(rep)
	}
}

func BenchmarkManagerHandleWorkerReportPluginAPIOnIdle(b *testing.B) {
	mgr, _ := seedBenchmarkPluginManager(b, 10, true)
	rep := worker.WorkerReport{
		SessionID: "sess_bench_0",
		Stage:     "online",
		Room: &protocol.RoomState{
			ChannelNo: 1, ChannelName: "1线", InRoom: true, RoomNo: 10, RoomType: 4, DungeonName: "邪神部落", Difficulty: "英雄",
		},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		mgr.HandleWorkerReport(rep)
	}
}
