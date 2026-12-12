//go:build windows

package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ddt-hub/internal/account"
	"ddt-hub/internal/loading"
	"ddt-hub/internal/protocol"
	"ddt-hub/internal/worker"
)

func newBaselineManager(t *testing.T) *Manager {
	t.Helper()
	t.Setenv("DDTHUB_DISABLE_ASSET_CACHE", "")
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.UpdatePreferences(func(p *account.Preferences) {
		p.LoadingAccelMode = loading.Standard
		p.SpeedScope = "active"
		p.AudioFollow = false
		p.GlobalMute = false
	}); err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(store)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

func TestBaselineCacheAndMixedModeDiagnostics(t *testing.T) {
	m := newBaselineManager(t)
	srv, err := StartServer(m, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	cacheDir := filepath.Join(filepath.Dir(m.store.Path()), "cache")
	assertIdle := func(name string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(cacheDir, name)); !os.IsNotExist(err) {
			t.Fatalf("unexpected cache activity at %s: %v", name, err)
		}
	}
	m.mu.Lock()
	m.sessions = []*managedSession{{view: SessionView{ID: "base", LoadingAccelMode: loading.Standard, Stage: "online"}}}
	m.activeSessionID = "base"
	m.mu.Unlock()
	if m.workerCacheURL(loading.Standard) != "" || m.PerfSnapshot().AssetCache != nil ||
		strings.Contains(m.BuildDiagnosticsText(), "资源缓存: 启用") {
		t.Fatal("baseline should not expose an active asset cache")
	}
	assertIdle("game_assets")
	assertIdle(".sol_gc_v1")
	if _, err := m.SetLoadingAccelMode(loading.Fast); err != nil {
		t.Fatal(err)
	}
	if got := m.State().Sessions[0].LoadingAccelMode; got != loading.Standard {
		t.Fatalf("changing preferences altered active worker: %s", got)
	}
	assertIdle("game_assets")
	if !strings.HasPrefix(m.workerCacheURL(loading.Fast), srv.URL()+"/asset-cache/") || m.workerCacheURL(loading.Standard) != "" {
		t.Fatal("mode-specific cache routing failed")
	}
	assertIdle(".sol_gc_v1")
	m.mu.Lock()
	m.sessions = append(m.sessions, &managedSession{view: SessionView{ID: "accelerated", LoadingAccelMode: loading.Fast, Stage: "online"}})
	m.mu.Unlock()
	if _, err := m.SetLoadingAccelMode(loading.Standard); err != nil {
		t.Fatal(err)
	}
	perf, diag := m.PerfSnapshot(), m.BuildDiagnosticsText()
	if perf.AssetCache == nil || len(perf.Sessions) != 2 || perf.Sessions[1].LoadingAccelMode != loading.Fast ||
		!strings.Contains(diag, "下次登录档位: standard") || !strings.Contains(diag, "accel=fast") || !strings.Contains(diag, "accel=standard") {
		t.Fatal("selected mode masked the running workers' modes")
	}
}

func TestBootGateUsesRealLoginSignals(t *testing.T) {
	m := newBaselineManager(t)
	m.mu.Lock()
	m.sessions = []*managedSession{
		{view: SessionView{ID: "base", LoadingAccelMode: loading.Standard}},
		{view: SessionView{ID: "fast", LoadingAccelMode: loading.Fast}},
		{view: SessionView{ID: "turbo", LoadingAccelMode: loading.Turbo}},
	}
	m.mu.Unlock()
	report := func(rep worker.WorkerReport, want int64) {
		t.Helper()
		m.HandleWorkerReport(rep)
		if got := m.assetCache.BootCriticalCount(); got != want {
			t.Fatalf("after %s %s: got %d critical sessions, want %d", rep.SessionID, rep.Stage, got, want)
		}
	}
	report(worker.WorkerReport{SessionID: "base", Stage: "loading"}, 0)
	report(worker.WorkerReport{SessionID: "fast", Stage: "logging_in"}, 1)
	report(worker.WorkerReport{SessionID: "fast", Stage: "loading"}, 1)
	report(worker.WorkerReport{SessionID: "fast", Stage: "online"}, 1)
	report(worker.WorkerReport{SessionID: "turbo", Stage: "loading", MovieProxyPrefix: "/m/test/"}, 2)
	report(worker.WorkerReport{SessionID: "fast", Stage: "online", TCPKeyReady: true}, 1)
	report(worker.WorkerReport{SessionID: "turbo", Stage: "online", RoleID: "7"}, 0)
	report(worker.WorkerReport{SessionID: "turbo", Stage: "loading"}, 1)
	if m.sessions[2].movieProxyPrefix != "" {
		t.Fatal("reload retained the previous movie proxy")
	}
	report(worker.WorkerReport{SessionID: "turbo", Stage: "error"}, 0)
}

func TestReloadChangesWorkerOnlyWhenNeeded(t *testing.T) {
	m := newBaselineManager(t)
	// The synthetic direct session is backed by a browser-login account so
	// the fresh launch ends locally at browser_login without a real process.
	grp, err := m.store.CreateGroupWithChannel("reload", protocol.ChannelQQGameClassic, protocol.QQGameClassicServerKey)
	if err != nil {
		t.Fatal(err)
	}
	acc, err := m.store.CreateAccountWithChannel(grp.ID, protocol.ChannelQQGameClassic, "", "1001", "", "")
	if err != nil {
		t.Fatal(err)
	}
	fc, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHub_TestLoading_%d", os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	observer, err := worker.OpenFrameChannel(fc.Name())
	if err != nil {
		fc.Close()
		t.Fatal(err)
	}
	defer observer.Close()
	m.mu.Lock()
	m.rtStatus.OCXReady, m.rtStatus.OCXPath = true, "dummy_flash.ocx"
	m.activeSessionID = "other"
	m.sessions = []*managedSession{
		{view: SessionView{ID: "other", Stage: "online", LoadingAccelMode: loading.Standard}},
		{view: SessionView{ID: "old", AccountID: acc.ID, Channel: protocol.Channel7RoadClassic, Stage: "online", LoadingAccelMode: loading.Standard},
			shm: fc, manualMuted: true, speedEnabled: true, speedTarget: 1.5},
	}
	m.mu.Unlock()
	before := observer.ReloadSeq()
	// Browser-only builds require a new login even in the same mode.
	if ch, _ := protocol.ResolveChannel(protocol.Channel7RoadClassic); ch.AuthMode != protocol.AuthModeBrowserLogin {
		if err := m.ReloadSession("old"); err != nil || observer.ReloadSeq() != before+1 {
			t.Fatalf("same-mode movie reload failed: %v", err)
		}
		before++
	}
	if _, err := m.SetLoadingAccelMode(loading.Fast); err != nil {
		t.Fatal(err)
	}
	if observer.ReloadSeq() != before || observer.ShutdownRequested() {
		t.Fatal("preference change interrupted a running session")
	}
	if err := m.ReloadSession("old"); err != nil {
		t.Fatal(err)
	}
	state := m.State()
	if state.ActiveSessionID != "other" || len(state.Sessions) != 2 {
		t.Fatal("refresh changed foreground account or session count")
	}
	for _, s := range state.Sessions {
		if s.AccountID == acc.ID && s.ID != "old" && s.Stage == "browser_login" &&
			s.Muted && s.SpeedEnabled && s.EffectiveSpeed == 1.5 {
			return
		}
	}
	t.Fatal("expected a fresh login preserving mute and per-account speed")
}
