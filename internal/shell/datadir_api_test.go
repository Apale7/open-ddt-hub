//go:build windows

package shell

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"ddt-hub/internal/account"
	appruntime "ddt-hub/internal/runtime"
)

func TestDataDirInspectHTTPAndCLIStoreGuard(t *testing.T) {
	base := t.TempDir()
	curDir := filepath.Join(base, "cur")
	dstDir := filepath.Join(base, "dst")
	corruptDir := filepath.Join(base, "corrupt")
	for _, d := range []string{curDir, dstDir, corruptDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "store.json"), []byte(`{"unrelated":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := account.OpenStore(filepath.Join(curDir, "store.json"))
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

	postInspect := func(targetDir, mode string) appruntime.DataDirInspection {
		t.Helper()
		body, _ := json.Marshal(map[string]string{
			"target_dir":  targetDir,
			"target_mode": mode,
		})
		resp, err := cli.Post(srv.URL()+"/api/runtime/datadir/inspect", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("unexpected HTTP %d", resp.StatusCode)
		}
		var out appruntime.DataDirInspection
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	ins := postInspect(dstDir, appruntime.DataDirModeCustom)
	if !ins.CanMigrate || !ins.CanOverwriteMigrate || ins.Error != "" {
		t.Fatalf("expected valid target inspection, got %+v", ins)
	}

	// Unrelated store.json must mark ExistingValid=false and CanUseExisting=false (P1-02).
	insCorrupt := postInspect(corruptDir, appruntime.DataDirModeCustom)
	if !insCorrupt.HasExistingData || insCorrupt.ExistingValid || insCorrupt.CanUseExisting {
		t.Fatalf("expected corrupt target to block use_existing, got %+v", insCorrupt)
	}

	// Same directory must be rejected.
	insSame := postInspect(curDir, appruntime.DataDirModeCustom)
	if insSame.CanMigrate || insSame.Error == "" {
		t.Fatalf("expected same directory rejected, got %+v", insSame)
	}

	// Exit action mutual exclusion (P1-04): when updating/closing is active, migration must be rejected.
	if !mgr.TryBeginExitAction(ExitActionUpdating) {
		t.Fatalf("expected TryBeginExitAction(Updating) to succeed from idle")
	}
	if mgr.TryBeginExitAction(ExitActionMigrating) {
		t.Fatalf("expected TryBeginExitAction(Migrating) to fail while Updating is active")
	}
	mgr.CancelExitAction(ExitActionUpdating)
	if mgr.ExitAction() != ExitActionIdle {
		t.Fatalf("expected ExitActionIdle after cancel, got %d", mgr.ExitAction())
	}

	// When launched with --store CLI override, GUI migration must be blocked cleanly.
	mgr.SetCLIStoreOverride(filepath.Join(curDir, "store.json"))
	insOverride := postInspect(dstDir, appruntime.DataDirModeCustom)
	if insOverride.CanMigrate || insOverride.Error == "" {
		t.Fatalf("expected --store CLI override to block migration, got %+v", insOverride)
	}
}

// R2-P1-01 regression: ValidateStoreFile (wired via account.ValidateStoreBytes) must reject
// every malformed/incompatible payload that OpenStore would fail on or silently overwrite,
// while accepting real account.OpenStore output without mutating disk.
func TestValidateStoreFileMatchesRealAccountStore(t *testing.T) {
	dir := t.TempDir()

	// Real store created by account.OpenStore must pass read-only validation.
	realPath := filepath.Join(dir, "real_store.json")
	st, err := account.OpenStore(realPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = st
	if _, _, err := appruntime.ValidateStoreFile(realPath); err != nil {
		t.Fatalf("real account.OpenStore file failed ValidateStoreFile: %v", err)
	}

	// All 5 reviewer-reported payloads from R2-P1-01 must be rejected without mutating the file.
	badCases := []struct {
		name string
		body string
	}{
		{"bad_account_elem", `{"accounts":[1]}`},
		{"bad_pref_type", `{"preferences":{"window_width":"wide"}}`},
		{"null_accounts", `{"accounts":null}`},
		{"teams_unrelated", `{"teams":[],"unrelated":1}`},
		{"future_version", `{"version":99,"groups":[]}`},
		{"other_app_prefs", `{"preferences":{"editor":"not ddt"},"project":"something"}`},
		{"other_app_accounts", `{"accounts":[{"email":"other"}]}`},
		{"bare_groups", `{"groups":[]}`},
	}
	for _, tc := range badCases {
		p := filepath.Join(dir, tc.name+".json")
		if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := appruntime.ValidateStoreFile(p); err == nil {
			t.Fatalf("case %s (%q): expected ValidateStoreFile to reject", tc.name, tc.body)
		}
		after, err := os.ReadFile(p)
		if err != nil || string(after) != tc.body {
			t.Fatalf("case %s: file was modified during validation", tc.name)
		}
	}
}
