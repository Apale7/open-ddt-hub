package runtime

import (
	"os"
	"path/filepath"
	"testing"
)

func writeValidTestStore(t *testing.T, dir, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "store.json")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPostMigrationKeepOldAndSafeCleanupPreservesPointerAndUserFiles(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "app")
	stdDir := filepath.Join(base, "appdata", "ddt-hub")
	customDir := filepath.Join(base, "d_drive", "ddt-hub")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeValidTestStore(t, stdDir, `{"version":4,"groups":[],"accounts":[{"id":"a1"}],"preferences":{}}`)
	if err := os.MkdirAll(filepath.Join(stdDir, "themes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stdDir, "themes", "dark.css"), []byte("body{color:#fff}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stdDir, "webview2", "EBWebView", "Crashpad"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stdDir, "webview2", "EBWebView", "Crashpad", "report.dmp"), []byte("crash-dump-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stdDir, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stdDir, "logs", "app.log"), []byte("log-line"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Non-app user file that MUST NEVER be deleted.
	userNotePath := filepath.Join(stdDir, "my-notes.txt")
	if err := os.WriteFile(userNotePath, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}

	ptrPath := filepath.Join(stdDir, DataDirPointerFileName)
	_, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     stdDir,
		ToDir:       customDir,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		KeepOld:     true,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: ptrPath,
	}, nil)
	if err != nil {
		t.Fatalf("ExecuteDataDirMigration failed: %v", err)
	}

	st := inspectPostMigrationWithRoots(customDir, stdDir)
	if st == nil {
		t.Fatalf("expected non-nil PostMigrationStatus after KeepOld migration")
	}
	if st.Kind != PostMigrationKindCleanupBackup || !st.CanCleanup || !st.FromHoldsPointer {
		t.Fatalf("unexpected PostMigrationStatus: %+v", st)
	}
	if st.ReclaimableBytes <= 0 {
		t.Fatalf("expected positive ReclaimableBytes, got %d", st.ReclaimableBytes)
	}
	if st.BannerDismissed {
		t.Fatalf("expected BannerDismissed=false initially")
	}

	// Dismissing main banner persists across reloads while keeping cleanup available.
	if err := SetPostMigrationBannerDismissed(customDir, true); err != nil {
		t.Fatalf("SetPostMigrationBannerDismissed failed: %v", err)
	}
	stAfterBanner := inspectPostMigrationWithRoots(customDir, stdDir)
	if stAfterBanner == nil || !stAfterBanner.BannerDismissed || !stAfterBanner.CanCleanup {
		t.Fatalf("expected banner dismissed but cleanup still available, got %+v", stAfterBanner)
	}

	// Execute safe cleanup of old directory.
	res, err := cleanupOldDataDirWithRoots(customDir, stdDir)
	if err != nil {
		t.Fatalf("cleanupOldDataDirWithRoots failed: %v", err)
	}
	if !res.AllCleaned || !res.PointerPreserved || res.RemovedEmptyRoot || res.RemovedFiles == 0 || res.FreedBytes <= 0 {
		t.Fatalf("unexpected cleanup result: %+v", res)
	}

	// Pointer file MUST remain intact and still point to customDir.
	ptr, ok := ReadDataDirPointer(ptrPath)
	if !ok || !samePath(ptr.DataDir, customDir) {
		t.Fatalf("data_dir.json must be preserved and point to %s, got ok=%v ptr=%+v", customDir, ok, ptr)
	}
	// Non-app user file MUST remain intact.
	if raw, rErr := os.ReadFile(userNotePath); rErr != nil || string(raw) != "keep me" {
		t.Fatalf("user file was unexpectedly touched: err=%v content=%q", rErr, string(raw))
	}
	// Managed entries in old dir MUST be gone.
	for _, rel := range []string{"store.json", "themes", "webview2", "logs"} {
		if _, statErr := os.Stat(filepath.Join(stdDir, rel)); !os.IsNotExist(statErr) {
			t.Fatalf("expected managed entry %s to be deleted from old dir, statErr=%v", rel, statErr)
		}
	}
	// New dir store.json MUST remain intact, and post_migration.json MUST be removed.
	if _, _, valErr := ValidateStoreFile(filepath.Join(customDir, "store.json")); valErr != nil {
		t.Fatalf("active store.json invalid after cleanup: %v", valErr)
	}
	if _, ok := ReadPostMigrationRecord(customDir); ok {
		t.Fatalf("expected post_migration.json to be removed after full cleanup")
	}
	if next := inspectPostMigrationWithRoots(customDir, stdDir); next != nil {
		t.Fatalf("expected nil status after full cleanup, got %+v", next)
	}
}

func TestPostMigrationCleanupAbortsWhenOldStoreModified(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "app")
	stdDir := filepath.Join(base, "appdata", "ddt-hub")
	customDir := filepath.Join(base, "d_drive", "ddt-hub")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}

	oldStore := writeValidTestStore(t, stdDir, `{"version":4,"groups":[],"accounts":[{"id":"orig"}],"preferences":{}}`)
	if err := os.MkdirAll(filepath.Join(stdDir, "themes"), 0o755); err != nil {
		t.Fatal(err)
	}
	themeFile := filepath.Join(stdDir, "themes", "custom.css")
	if err := os.WriteFile(themeFile, []byte("/* keep */"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     stdDir,
		ToDir:       customDir,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		KeepOld:     true,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: filepath.Join(stdDir, DataDirPointerFileName),
	}, nil)
	if err != nil {
		t.Fatalf("migration failed: %v", err)
	}

	// Simulate user editing the old store.json after migration.
	if err := os.WriteFile(oldStore, []byte(`{"version":4,"groups":[],"accounts":[{"id":"edited-later"}],"preferences":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	res, cleanErr := cleanupOldDataDirWithRoots(customDir, stdDir)
	if cleanErr == nil {
		t.Fatalf("expected cleanup to abort when old store.json was modified")
	}
	if !res.SourceStoreModified {
		t.Fatalf("expected SourceStoreModified=true, got %+v", res)
	}
	// Zero files should have been deleted.
	if _, err := os.Stat(oldStore); err != nil {
		t.Fatalf("old store.json must remain intact: %v", err)
	}
	if _, err := os.Stat(themeFile); err != nil {
		t.Fatalf("old theme file must remain intact on pre-flight abort: %v", err)
	}
}

func TestPostMigrationLeavePortableRemovesEmptyLeavingDir(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "app")
	portableDir := filepath.Join(exeDir, PortableDirName)
	stdDir := filepath.Join(base, "appdata", "ddt-hub")
	customDir := filepath.Join(base, "e_drive", "ddt-hub")
	if err := os.MkdirAll(stdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeValidTestStore(t, portableDir, `{"version":4,"groups":[],"accounts":[{"id":"p1"}],"preferences":{}}`)

	_, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     portableDir,
		ToDir:       customDir,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		KeepOld:     true,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: filepath.Join(stdDir, DataDirPointerFileName),
	}, nil)
	if err != nil {
		t.Fatalf("migration from portable failed: %v", err)
	}

	st := inspectPostMigrationWithRoots(customDir, stdDir)
	if st == nil || !st.CanCleanup || !st.FromWasPortable || st.FromHoldsPointer {
		t.Fatalf("unexpected status after leaving portable: %+v", st)
	}
	if samePath(st.FromDir, portableDir) {
		t.Fatalf("expected FromDir to point to renamed leaving backup, got %s", st.FromDir)
	}

	res, err := cleanupOldDataDirWithRoots(customDir, stdDir)
	if err != nil {
		t.Fatalf("cleanup leaving portable failed: %v", err)
	}
	if !res.AllCleaned || !res.RemovedEmptyRoot {
		t.Fatalf("expected leaving dir to be removed cleanly, got %+v", res)
	}
	if _, statErr := os.Stat(st.FromDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected leaving directory %s to be deleted, statErr=%v", st.FromDir, statErr)
	}
}

func TestPostMigrationOverwriteCleansReplacedTargetBackup(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "app")
	stdDir := filepath.Join(base, "appdata", "ddt-hub")
	targetDir := filepath.Join(base, "d_drive", "ddt-hub")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeValidTestStore(t, stdDir, `{"version":4,"groups":[],"accounts":[{"id":"new"}],"preferences":{}}`)
	targetStore := writeValidTestStore(t, targetDir, `{"version":4,"groups":[],"accounts":[{"id":"old-target"}],"preferences":{}}`)
	_, targetSHA, err := ValidateStoreFile(targetStore)
	if err != nil {
		t.Fatal(err)
	}

	migRes, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:                stdDir,
		ToDir:                  targetDir,
		TargetMode:             DataDirModeCustom,
		Action:                 DataDirActionMigrate,
		KeepOld:                true,
		ExpectedExistingSHA256: targetSHA,
		AllowOverwriteExisting: true,
		ExeDir:                 exeDir,
		StandardDir:            stdDir,
		PointerPath:            filepath.Join(stdDir, DataDirPointerFileName),
	}, nil)
	if err != nil {
		t.Fatalf("overwrite migration failed: %v", err)
	}
	if migRes.ReplacedTargetBackupDir == "" {
		t.Fatalf("expected ReplacedTargetBackupDir to be recorded")
	}

	st := inspectPostMigrationWithRoots(targetDir, stdDir)
	if st == nil || !st.CanCleanup || !st.HasReplacedBackup || !samePath(st.ReplacedBackupDir, migRes.ReplacedTargetBackupDir) {
		t.Fatalf("expected HasReplacedBackup in status, got %+v", st)
	}

	cleanRes, err := cleanupOldDataDirWithRoots(targetDir, stdDir)
	if err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if !cleanRes.AllCleaned || !cleanRes.CleanedReplacedBackup {
		t.Fatalf("expected replaced target backup to be cleaned, got %+v", cleanRes)
	}
	if _, statErr := os.Stat(migRes.ReplacedTargetBackupDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected replaced backup dir %s to be deleted", migRes.ReplacedTargetBackupDir)
	}
}

func TestPostMigrationUseExistingBlocksCleanup(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "app")
	stdDir := filepath.Join(base, "appdata", "ddt-hub")
	targetDir := filepath.Join(base, "d_drive", "ddt-hub")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	oldStore := writeValidTestStore(t, stdDir, `{"version":4,"groups":[],"accounts":[{"id":"old"}],"preferences":{}}`)
	targetStore := writeValidTestStore(t, targetDir, `{"version":4,"groups":[],"accounts":[{"id":"existing"}],"preferences":{}}`)
	_, targetSHA, err := ValidateStoreFile(targetStore)
	if err != nil {
		t.Fatal(err)
	}

	_, err = ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:                stdDir,
		ToDir:                  targetDir,
		TargetMode:             DataDirModeCustom,
		Action:                 DataDirActionUseExisting,
		ExpectedExistingSHA256: targetSHA,
		ExeDir:                 exeDir,
		StandardDir:            stdDir,
		PointerPath:            filepath.Join(stdDir, DataDirPointerFileName),
	}, nil)
	if err != nil {
		t.Fatalf("use_existing switch failed: %v", err)
	}

	st := inspectPostMigrationWithRoots(targetDir, stdDir)
	if st == nil || st.Kind != PostMigrationKindSwitchedExisting || st.CanCleanup {
		t.Fatalf("expected switched_existing non-cleanable status, got %+v", st)
	}

	if _, cleanErr := cleanupOldDataDirWithRoots(targetDir, stdDir); cleanErr == nil {
		t.Fatalf("expected CleanupOldDataDir to reject use_existing action")
	}
	if _, statErr := os.Stat(oldStore); statErr != nil {
		t.Fatalf("old store.json must not be deleted in use_existing mode: %v", statErr)
	}
}

func TestPostMigrationCleanMigrationAndAutoRetireAndSecondMigration(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "app")
	stdDir := filepath.Join(base, "appdata", "ddt-hub")
	dirB := filepath.Join(base, "drive_b", "ddt-hub")
	dirC := filepath.Join(base, "drive_c", "ddt-hub")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeValidTestStore(t, stdDir, `{"version":4,"groups":[],"accounts":[{"id":"a1"}],"preferences":{}}`)
	ptrPath := filepath.Join(stdDir, DataDirPointerFileName)

	// 1. KeepOld=false clean migration yields one-time migrated_clean notice.
	res1, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     stdDir,
		ToDir:       dirB,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		KeepOld:     false,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: ptrPath,
	}, nil)
	if err != nil || !res1.CleanedOld {
		t.Fatalf("clean migration failed: res=%+v err=%v", res1, err)
	}
	st1 := inspectPostMigrationWithRoots(dirB, stdDir)
	if st1 == nil || st1.Kind != PostMigrationKindMigratedClean || st1.CanCleanup {
		t.Fatalf("expected migrated_clean one-time status, got %+v", st1)
	}

	// 2. Second migration (B -> C with KeepOld=true) writes fresh record pointing to B, NOT A.
	_, err = ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     dirB,
		ToDir:       dirC,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		KeepOld:     true,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: ptrPath,
	}, nil)
	if err != nil {
		t.Fatalf("second migration failed: %v", err)
	}
	st2 := inspectPostMigrationWithRoots(dirC, stdDir)
	if st2 == nil || st2.Kind != PostMigrationKindCleanupBackup || !samePath(st2.FromDir, dirB) {
		t.Fatalf("expected second migration record pointing to dirB, got %+v", st2)
	}

	// 3. If old managed files are already removed externally, InspectPostMigration retires record silently.
	if err := os.Remove(filepath.Join(dirB, "store.json")); err != nil {
		t.Fatal(err)
	}
	if err := RemovePostMigrationRecord(dirB); err != nil {
		t.Fatal(err)
	}
	if st3 := inspectPostMigrationWithRoots(dirC, stdDir); st3 != nil {
		t.Fatalf("expected stale record to auto-retire when old dir has no managed entries, got %+v", st3)
	}
	if _, ok := ReadPostMigrationRecord(dirC); ok {
		t.Fatalf("expected post_migration.json to be deleted after auto-retire")
	}
}
