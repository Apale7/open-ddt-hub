//go:build windows

package shell

import (
	"bytes"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ddt-hub/internal/account"
	"ddt-hub/internal/protocol"
	"ddt-hub/internal/worker"
	"ddt-hub/web"
)

func TestFormatRechargeWindowTitle(t *testing.T) {
	cases := []struct {
		req  RechargeWindowRequest
		want string
	}{
		{
			req:  RechargeWindowRequest{ServerShort: "经典4区", RoleNick: "测试角色"},
			want: "游戏充值 - [经典4区] 测试角色 - DDT Hub",
		},
		{
			req:  RechargeWindowRequest{ServerName: "经典版4区", Username: "player01"},
			want: "游戏充值 - [经典版4区] player01 - DDT Hub",
		},
		{
			req:  RechargeWindowRequest{RoleNick: "测试角色"},
			want: "游戏充值 - 测试角色 - DDT Hub",
		},
		{
			req:  RechargeWindowRequest{},
			want: "游戏充值 - DDT Hub",
		},
	}
	for _, tc := range cases {
		if got := formatRechargeWindowTitle(tc.req); got != tc.want {
			t.Fatalf("formatRechargeWindowTitle(%+v) = %q, want %q", tc.req, got, tc.want)
		}
	}
}

func TestBuildSevenRoadRechargeInitScript(t *testing.T) {
	req := RechargeWindowRequest{
		Username:      "demo_user",
		RoleID:        "123456",
		RoleNick:      "弹弹测试号",
		ServerShort:   "经典4区",
		TargetURL:     protocol.SevenRoadPayURL,
		DefaultAmount: 20,
		ServerCandidates: protocol.SevenRoadPayServerCandidates("classic_4"),
	}
	script := buildSevenRoadRechargeInitScript(req)
	if script == "" {
		t.Fatalf("expected non-empty recharge init script")
	}

	mustContain := []string{
		`"gameName":"弹弹堂"`,
		`"gameId":"26"`,
		`"gamePayTo":"100"`,
		`"defaultAmount":20`,
		`"roleId":"123456"`,
		`"roleNick":"弹弹测试号"`,
		`"name":"官网经典版4区"`,
		`"sid":"11141"`,
		`window.focusserver(`,
		`window.getserver(`,
		`window.on_pay_type_change`,
		`window.ylsu(`,
		`open_external`,
		`__ddthub_pay_bar`,
	}
	for _, needle := range mustContain {
		if !strings.Contains(script, needle) {
			t.Fatalf("expected init script to contain %q", needle)
		}
	}

	// Safety invariant: script must NEVER auto-click submit or submit #form1.
	forbidden := []string{
		`form1').submit`,
		`form1").submit`,
		`tjButton').click`,
		`tjButton").click`,
		`tjtccon()`,
	}
	for _, bad := range forbidden {
		if strings.Contains(script, bad) {
			t.Fatalf("init script must never auto-submit payment; found %q", bad)
		}
	}
}

func TestWorkerNavigateEndpointAuthAndSevenRoadRechargeRouting(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	const testAccID = "acc-7road-1"

	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	hooks := &countingHooks{
		rechargeCh: make(chan RechargeWindowRequest, 2),
	}
	mgr.SetHooks(hooks)

	mgr.mu.Lock()
	mgr.sessions = append(mgr.sessions, &managedSession{
		view: SessionView{
			ID:          "sess-7road-1",
			AccountID:   testAccID,
			Channel:     protocol.Channel7RoadClassic,
			Username:    "demo_acc_01",
			ServerKey:   "classic_4",
			ServerName:  "经典版4区",
			ServerShort: "经典4区",
			Stage:       "online",
			RoleNick:    "测试角色A",
		},
		roleID: "98765",
	})
	mgr.mu.Unlock()

	uiFS, err := web.DistFS()
	if err != nil {
		t.Fatalf("DistFS: %v", err)
	}
	srv, err := StartServer(mgr, uiFS)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()

	payload := worker.WorkerNavigateEvent{
		SessionID:  "sess-7road-1",
		AccountID:  testAccID,
		URL:        "http://www.wan.com/pay",
		Source:     "flash_iat",
		IsRecharge: true,
	}
	body, _ := json.Marshal(payload)

	// 1. Without token -> 401 Unauthorized.
	respUnauth, err := http.Post(srv.URL()+"/internal/worker/navigate", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST unauth: %v", err)
	}
	_ = respUnauth.Body.Close()
	if respUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", respUnauth.StatusCode)
	}

	// 2. With valid X-DDTHub-Token -> 204 and OpenRechargeWindow invoked with normalized URL + 20 CNY + server candidates.
	req, err := http.NewRequest(http.MethodPost, srv.URL()+"/internal/worker/navigate", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-DDTHub-Token", mgr.AuthToken())

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST navigate: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for valid navigate event, got %d", resp.StatusCode)
	}

	select {
	case got := <-hooks.rechargeCh:
		if got.TargetURL != protocol.SevenRoadPayURL {
			t.Fatalf("TargetURL = %q, want %q", got.TargetURL, protocol.SevenRoadPayURL)
		}
		if got.DefaultAmount != 20 {
			t.Fatalf("DefaultAmount = %d, want 20", got.DefaultAmount)
		}
		if got.RoleNick != "测试角色A" || got.RoleID != "98765" {
			t.Fatalf("role = (%q, %q), want (测试角色A, 98765)", got.RoleNick, got.RoleID)
		}
		if got.AccountID != testAccID || !strings.Contains(got.ProfileDir, "channel_profiles") {
			t.Fatalf("unexpected account/profileDir: acc=%q dir=%q", got.AccountID, got.ProfileDir)
		}
		if got.Username != "demo_acc_01" {
			t.Fatalf("Username = %q, want demo_acc_01", got.Username)
		}
		if len(got.ServerCandidates) != 1 || got.ServerCandidates[0].SID != "11141" {
			t.Fatalf("unexpected ServerCandidates: %+v", got.ServerCandidates)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for OpenRechargeWindow hook")
	}
}

func TestWorkerNavigateNonRechargeDoesNotOpenRechargeWindow(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	hooks := &countingHooks{
		rechargeCh: make(chan RechargeWindowRequest, 1),
	}
	mgr.SetHooks(hooks)

	mgr.mu.Lock()
	mgr.sessions = append(mgr.sessions, &managedSession{
		view: SessionView{
			ID:        "sess-4399-1",
			AccountID: "acc-4399-1",
			Channel:   protocol.Channel4399Classic,
			ServerKey: "4399_s1",
			Stage:     "online",
		},
	})
	mgr.mu.Unlock()

	// Invalid scheme must be ignored safely without opening anything.
	mgr.HandleWorkerNavigate(worker.WorkerNavigateEvent{
		SessionID:  "sess-4399-1",
		URL:        "javascript:alert(1)",
		IsRecharge: true,
	})

	select {
	case got := <-hooks.rechargeCh:
		t.Fatalf("unexpected OpenRechargeWindow for invalid scheme: %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
}
