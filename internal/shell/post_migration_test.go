package shell

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ddt-hub/internal/account"
	appruntime "ddt-hub/internal/runtime"
)

func TestPostMigrationNoticeBannerSettingsAndCleanupHTTP(t *testing.T) {
	base := t.TempDir()
	oldDir := filepath.Join(base, "old_dir")
	newDir := filepath.Join(base, "new_dir")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}

	oldStorePath := filepath.Join(oldDir, "store.json")
	if err := os.WriteFile(oldStorePath, []byte(`{"version":4,"groups":[],"accounts":[{"id":"a1"}],"preferences":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, oldSHA, err := appruntime.ValidateStoreFile(oldStorePath)
	if err != nil {
		t.Fatalf("validate old store: %v", err)
	}
	ptrPath := filepath.Join(oldDir, appruntime.DataDirPointerFileName)
	if err := appruntime.WriteDataDirPointer(ptrPath, newDir); err != nil {
		t.Fatal(err)
	}
	userFile := filepath.Join(oldDir, "keep-me.txt")
	if err := os.WriteFile(userFile, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	st, err := account.OpenStore(filepath.Join(newDir, "store.json"))
	if err != nil {
		t.Fatalf("open new store: %v", err)
	}
	if err := appruntime.WritePostMigrationRecord(newDir, appruntime.PostMigrationRecord{
		Version:           1,
		MigratedAt:        "2026-12-14T10:00:00Z",
		Action:            appruntime.DataDirActionMigrate,
		TargetMode:        appruntime.DataDirModeCustom,
		FromDir:           oldDir,
		OriginalFromDir:   oldDir,
		ToDir:             newDir,
		KeepOld:           true,
		CleanedOld:        false,
		SourceStoreSHA256: oldSHA,
	}); err != nil {
		t.Fatal(err)
	}

	mgr, err := NewManager(st)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	defer mgr.Close()
	mgr.LoadPostMigrationNotice()

	full := mgr.State()
	if full.PostMigrationNotice == nil || !full.PostMigrationNotice.CanCleanup || full.PostMigrationNotice.BannerDismissed {
		t.Fatalf("unexpected initial PostMigrationNotice: %+v", full.PostMigrationNotice)
	}
	if !full.PostMigrationNotice.FromHoldsPointer {
		t.Fatalf("expected FromHoldsPointer=true when oldDir holds data_dir.json")
	}
	lite := mgr.StateLite()
	frame := string((&StateBroadcast{mgr: mgr, lite: lite}).LiteSSEFrame())
	if !strings.Contains(frame, `"post_migration_notice"`) {
		t.Fatalf("expected LiteSSEFrame to contain post_migration_notice, got %s", frame)
	}

	srv := &Server{mgr: mgr}

	// 1. Dismissing "banner" hides banner only while keeping Settings cleanup entry persisted.
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodPost, "/api/runtime/datadir/dismiss-migration-notice", bytes.NewBufferString(`{"scope":"banner"}`))
	srv.handleDismissMigrationNotice(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("dismiss banner status=%d body=%s", rec1.Code, rec1.Body.String())
	}
	mid := mgr.State()
	if mid.PostMigrationNotice == nil || !mid.PostMigrationNotice.BannerDismissed || !mid.PostMigrationNotice.CanCleanup {
		t.Fatalf("expected banner dismissed but settings cleanup kept, got %+v", mid.PostMigrationNotice)
	}

	// Reloading simulates an app restart: banner must stay hidden while settings cleanup remains.
	mgr.LoadPostMigrationNotice()
	reloaded := mgr.State()
	if reloaded.PostMigrationNotice == nil || !reloaded.PostMigrationNotice.BannerDismissed || !reloaded.PostMigrationNotice.CanCleanup {
		t.Fatalf("expected persisted banner_dismissed across reload, got %+v", reloaded.PostMigrationNotice)
	}

	// 2. Trigger one-click safe cleanup via HTTP.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/api/runtime/datadir/cleanup-old", nil)
	srv.handleCleanupOldDataDir(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("cleanup-old status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var cleanRes appruntime.OldDataDirCleanupResult
	if err := json.Unmarshal(rec2.Body.Bytes(), &cleanRes); err != nil {
		t.Fatalf("decode cleanup result: %v", err)
	}
	if !cleanRes.AllCleaned || !cleanRes.PointerPreserved {
		t.Fatalf("unexpected cleanup result: %+v", cleanRes)
	}
	if after := mgr.State(); after.PostMigrationNotice != nil {
		t.Fatalf("expected PostMigrationNotice cleared after full cleanup, got %+v", after.PostMigrationNotice)
	}
	if _, err := os.Stat(ptrPath); err != nil {
		t.Fatalf("data_dir.json must still exist: %v", err)
	}
	if _, err := os.Stat(userFile); err != nil {
		t.Fatalf("user file must still exist: %v", err)
	}
	if _, err := os.Stat(oldStorePath); !os.IsNotExist(err) {
		t.Fatalf("old store.json must be removed, err=%v", err)
	}
}

func TestPostMigrationNoticeDismissAllAndOneTimeConsume(t *testing.T) {
	base := t.TempDir()
	oldDir := filepath.Join(base, "old_dir")
	newDir := filepath.Join(base, "new_dir")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(oldDir, "store.json"), []byte(`{"version":4,"groups":[],"accounts":[],"preferences":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := account.OpenStore(filepath.Join(newDir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	mgr, err := NewManager(st)
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	srv := &Server{mgr: mgr}

	// Case A: Dismiss scope="all" removes record permanently without deleting old files.
	if err := appruntime.WritePostMigrationRecord(newDir, appruntime.PostMigrationRecord{
		Version:    1,
		Action:     appruntime.DataDirActionMigrate,
		TargetMode: appruntime.DataDirModeCustom,
		FromDir:    oldDir,
		ToDir:      newDir,
		KeepOld:    true,
	}); err != nil {
		t.Fatal(err)
	}
	mgr.LoadPostMigrationNotice()
	if mgr.State().PostMigrationNotice == nil {
		t.Fatalf("expected cleanup notice loaded")
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/runtime/datadir/dismiss-migration-notice", bytes.NewBufferString(`{"scope":"all"}`))
	srv.handleDismissMigrationNotice(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss all status=%d body=%s", rec.Code, rec.Body.String())
	}
	if mgr.State().PostMigrationNotice != nil {
		t.Fatalf("expected notice cleared after scope=all")
	}
	if _, ok := appruntime.ReadPostMigrationRecord(newDir); ok {
		t.Fatalf("expected post_migration.json deleted after scope=all")
	}
	if _, err := os.Stat(filepath.Join(oldDir, "store.json")); err != nil {
		t.Fatalf("scope=all must keep old files intact: %v", err)
	}

	// Case B: One-time switched_existing notice is consumed from disk on startup load.
	if err := appruntime.WritePostMigrationRecord(newDir, appruntime.PostMigrationRecord{
		Version:    1,
		Action:     appruntime.DataDirActionUseExisting,
		TargetMode: appruntime.DataDirModeCustom,
		FromDir:    oldDir,
		ToDir:      newDir,
		KeepOld:    true,
	}); err != nil {
		t.Fatal(err)
	}
	mgr.LoadPostMigrationNotice()
	got := mgr.State().PostMigrationNotice
	if got == nil || got.Kind != appruntime.PostMigrationKindSwitchedExisting || got.CanCleanup {
		t.Fatalf("expected one-time switched_existing notice, got %+v", got)
	}
	if _, ok := appruntime.ReadPostMigrationRecord(newDir); ok {
		t.Fatalf("expected one-time notice to be consumed from disk on LoadPostMigrationNotice")
	}
}
