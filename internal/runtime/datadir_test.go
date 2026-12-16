package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveDataDirPrecedence(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "app")
	stdDir := filepath.Join(base, "appdata", "ddt-hub")
	customDir := filepath.Join(base, "d_drive", "MyDDT")
	for _, d := range []string{exeDir, stdDir, customDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Default standard directory when neither portable nor pointer exists.
	r1 := resolveDataDirDetail(exeDir, stdDir)
	if r1.Mode != DataDirModeStandard || !samePath(r1.DataDir, stdDir) || r1.Custom || r1.Portable {
		t.Fatalf("expected standard mode, got %+v", r1)
	}

	// 2. Pointer file activates custom mode.
	ptrPath := filepath.Join(stdDir, DataDirPointerFileName)
	if err := WriteDataDirPointer(ptrPath, customDir); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(ptrPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() >= 1024 {
		t.Fatalf("pointer file unexpectedly large: %d bytes", info.Size())
	}
	r2 := resolveDataDirDetail(exeDir, stdDir)
	if r2.Mode != DataDirModeCustom || !samePath(r2.DataDir, customDir) || !r2.Custom || r2.Portable {
		t.Fatalf("expected custom mode pointing to %s, got %+v", customDir, r2)
	}

	// 3. Portable marker next to exe still overrides custom pointer.
	portableMarker := filepath.Join(exeDir, ".portable")
	if err := os.WriteFile(portableMarker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	r3 := resolveDataDirDetail(exeDir, stdDir)
	wantPortable := filepath.Join(exeDir, PortableDirName)
	if r3.Mode != DataDirModePortable || !samePath(r3.DataDir, wantPortable) || !r3.Portable || r3.Custom {
		t.Fatalf("expected portable mode to take precedence, got %+v", r3)
	}
}

func TestNormalizeCustomDataDirTarget(t *testing.T) {
	base := t.TempDir()

	// Empty folder keeps path directly.
	emptyDir := filepath.Join(base, "EmptyData")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	got, appended, err := NormalizeCustomDataDirTarget(emptyDir)
	if err != nil || appended || !samePath(got, emptyDir) {
		t.Fatalf("empty dir: got=%q appended=%v err=%v", got, appended, err)
	}

	// Non-empty unrelated folder appends "ddt-hub".
	busyDir := filepath.Join(base, "Games")
	if err := os.MkdirAll(busyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(busyDir, "other.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, appended, err = NormalizeCustomDataDirTarget(busyDir)
	want := filepath.Join(busyDir, DefaultAppDirName)
	if err != nil || !appended || !samePath(got, want) {
		t.Fatalf("non-empty dir: got=%q want=%q appended=%v err=%v", got, want, appended, err)
	}

	// Existing DDT Hub folder (contains store.json) is NOT double-nested.
	existingDir := filepath.Join(base, "OldBackup")
	if err := os.MkdirAll(existingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(existingDir, "store.json"), []byte(`{"version":4,"accounts":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	got, appended, err = NormalizeCustomDataDirTarget(existingDir)
	if err != nil || appended || !samePath(got, existingDir) {
		t.Fatalf("existing store dir: got=%q appended=%v err=%v", got, appended, err)
	}

	// Folder already named ddt-hub that is non-empty WITHOUT store.json MUST be rejected (R2-P0-01).
	namedDir := filepath.Join(base, "Sub", DefaultAppDirName)
	if err := os.MkdirAll(namedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(namedDir, "readme.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := NormalizeCustomDataDirTarget(namedDir); err == nil {
		t.Fatalf("expected non-empty ddt-hub without store.json to be rejected")
	}

	// Non-empty parent whose auto-appended ddt-hub child ALSO holds unrelated files without store.json MUST be rejected.
	if _, _, err := NormalizeCustomDataDirTarget(filepath.Join(base, "Sub")); err == nil {
		t.Fatalf("expected parent whose ddt-hub child holds unrelated non-store files to be rejected")
	}

	// Empty folder named ddt-hub IS accepted directly.
	emptyNamed := filepath.Join(base, "Clean", DefaultAppDirName)
	if err := os.MkdirAll(emptyNamed, 0o755); err != nil {
		t.Fatal(err)
	}
	got, appended, err = NormalizeCustomDataDirTarget(emptyNamed)
	if err != nil || appended || !samePath(got, emptyNamed) {
		t.Fatalf("empty ddt-hub: got=%q appended=%v err=%v", got, appended, err)
	}
}

func TestInspectDataDirChangeValidationAndStoreChecks(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "std")
	subDir := filepath.Join(stdDir, "nested")
	otherDir := filepath.Join(base, "other")
	corruptDir := filepath.Join(base, "corrupt")
	portableSub := filepath.Join(exeDir, PortableDirName, "sub")
	for _, d := range []string{exeDir, stdDir, subDir, otherDir, corruptDir, portableSub} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Same directory rejected.
	insSame := inspectDataDirChangeWithRoots(stdDir, stdDir, DataDirModeCustom, exeDir, stdDir)
	if insSame.CanMigrate || insSame.Error == "" {
		t.Fatalf("expected same dir rejected, got %+v", insSame)
	}

	// Nested child directory rejected.
	insNested := inspectDataDirChangeWithRoots(stdDir, subDir, DataDirModeCustom, exeDir, stdDir)
	if insNested.CanMigrate || !strings.Contains(insNested.Error, "父子") {
		t.Fatalf("expected nested dir rejected, got %+v", insNested)
	}

	// Custom directory inside exeDir/ddthub-data/ rejected (P0-04).
	insPortableSub := inspectDataDirChangeWithRoots(stdDir, portableSub, DataDirModeCustom, exeDir, stdDir)
	if insPortableSub.CanMigrate || insPortableSub.Error == "" {
		t.Fatalf("expected custom target inside portable dir rejected, got %+v", insPortableSub)
	}

	// Valid target with existing store.json detected with account/group counts and SHA256.
	storeJSON := `{"version":4,"groups":[{"id":"g1"},{"id":"g2"}],"accounts":[{"id":"a1"},{"id":"a2"},{"id":"a3"}],"teams":[{"id":"t1"}]}`
	if err := os.WriteFile(filepath.Join(otherDir, "store.json"), []byte(storeJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	insExist := inspectDataDirChangeWithRoots(stdDir, otherDir, DataDirModeCustom, exeDir, stdDir)
	if !insExist.CanMigrate || !insExist.HasExistingData || !insExist.ExistingValid || !insExist.CanUseExisting || insExist.ExistingSummary == nil {
		t.Fatalf("expected valid target with existing data, got %+v", insExist)
	}
	if insExist.ExistingStoreSHA256 == "" {
		t.Fatalf("expected non-empty ExistingStoreSHA256")
	}
	if insExist.ExistingSummary.AccountCount != 3 || insExist.ExistingSummary.GroupCount != 2 || insExist.ExistingSummary.TeamCount != 1 {
		t.Fatalf("unexpected existing summary: %+v", insExist.ExistingSummary)
	}

	// Corrupt/unrelated store.json must disable use_existing while allowing overwrite migration (P1-02).
	if err := os.WriteFile(filepath.Join(corruptDir, "store.json"), []byte(`{"unrelated":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	insCorrupt := inspectDataDirChangeWithRoots(stdDir, corruptDir, DataDirModeCustom, exeDir, stdDir)
	if !insCorrupt.HasExistingData || insCorrupt.ExistingValid || insCorrupt.CanUseExisting || insCorrupt.ExistingError == "" {
		t.Fatalf("expected unrelated store.json to disable use_existing, got %+v", insCorrupt)
	}
	if !insCorrupt.CanOverwriteMigrate {
		t.Fatalf("expected overwrite migrate to remain available for corrupt target, got %+v", insCorrupt)
	}
}

func TestValidateStoreFileRejectsCorruptAndUnrelatedWithoutMutation(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		body string
	}{
		{"truncated", "{"},
		{"null", "null"},
		{"unrelated", `{"unrelated":1}`},
		{"version_only", `{"version":1,"other":"app"}`},
		{"bad_accounts_type", `{"version":4,"accounts":"wrong"}`},
		{"bad_prefs_type", `{"version":4,"preferences":[1,2]}`},
	}
	for _, tc := range cases {
		p := filepath.Join(dir, tc.name+".json")
		if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ValidateStoreFile(p); err == nil {
			t.Fatalf("case %s (%q): expected validation failure", tc.name, tc.body)
		}
		after, err := os.ReadFile(p)
		if err != nil || string(after) != tc.body {
			t.Fatalf("case %s: ValidateStoreFile mutated input file!", tc.name)
		}
	}
}

func TestValidateExistingCustomDataDirDetectsMissingOrEmptyDir(t *testing.T) {
	base := t.TempDir()
	missing := filepath.Join(base, "renamed_away")
	if err := ValidateExistingCustomDataDir(missing); err == nil {
		t.Fatalf("expected missing custom dir to fail startup validation even when parent is writable")
	}

	emptyDir := filepath.Join(base, "empty_mount")
	if err := os.MkdirAll(emptyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := ValidateExistingCustomDataDir(emptyDir); err == nil {
		t.Fatalf("expected custom dir without store.json to fail startup validation")
	}

	if err := os.WriteFile(filepath.Join(emptyDir, "store.json"), []byte(`{"version":4,"accounts":[],"groups":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ValidateExistingCustomDataDir(emptyDir); err != nil {
		t.Fatalf("expected valid custom dir to pass startup validation, got: %v", err)
	}
}

func TestExecuteDataDirMigrationManifestCleanupAndPathRewrite(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "appdata", "ddt-hub")
	dstDir := filepath.Join(base, "d_drive", "ddt-hub")
	for _, d := range []string{
		exeDir,
		filepath.Join(stdDir, "runtime", "flash"),
		filepath.Join(stdDir, "themes"),
		filepath.Join(stdDir, "backups"),
		filepath.Join(stdDir, "cache"),
		filepath.Join(stdDir, "webview2", "EBWebView"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	oldOCX := filepath.Join(stdDir, "runtime", "flash", ExpectedOCXFileName)
	if err := os.WriteFile(oldOCX, []byte("fake-ocx-payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	storeDoc := map[string]any{
		"version": 4,
		"accounts": []map[string]any{
			{"id": "a1", "username": "hero", "enc_password": "secret"},
		},
		"preferences": map[string]any{
			"flash_ocx_path": oldOCX,
			"theme_id":       "dark",
			"unknown_keep":   42,
		},
		"custom_extra": "keep-me",
	}
	storeRaw, _ := json.MarshalIndent(storeDoc, "", "  ")
	if err := os.WriteFile(filepath.Join(stdDir, "store.json"), storeRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stdDir, "themes", "custom.css"), []byte(":root{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// P0-06: .lock file inside critical backups/ MUST be copied (not skipped!).
	if err := os.WriteFile(filepath.Join(stdDir, "backups", "personal.lock"), []byte("keep-backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	// P0-06: .lock file inside volatile cache/ is skipped during copy AND MUST NOT be deleted from old dir!
	skippedCacheLock := filepath.Join(stdDir, "cache", "ephemeral.lock")
	if err := os.WriteFile(skippedCacheLock, []byte("lock"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stdDir, "cache", "asset.dat"), []byte("asset"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stdDir, "webview2", "EBWebView", "prefs.dat"), []byte("wv2"), 0o644); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join("channel_profiles", "a1", "EBWebView", "Default")
	for _, file := range []string{"Network/Cookies", "Local Storage/leveldb/LOCK", "Cache/Cache_Data/item", "Local Storage/leveldb/000003.log"} {
		path := filepath.Join(stdDir, profile, file)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("profile"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Unrelated user file inside stdDir MUST survive cleanup!
	userNote := filepath.Join(stdDir, "my_personal_notes.txt")
	if err := os.WriteFile(userNote, []byte("do not delete"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Transient runtime discovery file plugin_api.json must NOT be copied to dstDir and stale copy cleaned from stdDir.
	if err := os.WriteFile(filepath.Join(stdDir, "plugin_api.json"), []byte(`{"url":"http://127.0.0.1:9999"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	ptrPath := filepath.Join(stdDir, DataDirPointerFileName)
	res, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     stdDir,
		ToDir:       dstDir,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: ptrPath,
	}, nil)
	if err != nil {
		t.Fatalf("ExecuteDataDirMigration failed: %v", err)
	}
	if !res.CleanedOld || !res.RewroteOCXPath {
		t.Fatalf("unexpected migration result: %+v", res)
	}

	for _, file := range []string{"Network/Cookies", "Local Storage/leveldb/000003.log"} {
		if data, err := os.ReadFile(filepath.Join(dstDir, profile, file)); err != nil || string(data) != "profile" {
			t.Fatalf("lost profile data %s: %v", file, err)
		}
	}
	for _, file := range []string{"Local Storage/leveldb/LOCK", "Cache/Cache_Data/item"} {
		if _, err := os.Stat(filepath.Join(dstDir, profile, file)); !os.IsNotExist(err) {
			t.Fatalf("copied transient %s", file)
		}
		if _, err := os.Stat(filepath.Join(stdDir, profile, file)); err != nil {
			t.Fatalf("removed uncopied file %s", file)
		}
	}
	if _, err := os.Stat(filepath.Join(dstDir, "plugin_api.json")); !os.IsNotExist(err) {
		t.Fatalf("copied transient plugin_api.json to dstDir")
	}
	if _, err := os.Stat(filepath.Join(stdDir, "plugin_api.json")); !os.IsNotExist(err) {
		t.Fatalf("stale transient plugin_api.json was not cleaned from stdDir")
	}
	// Verify pointer exists in stdDir, stays tiny (<1KB), and resolves to dstDir.
	resolved := resolveDataDirDetail(exeDir, stdDir)
	if resolved.Mode != DataDirModeCustom || !samePath(resolved.DataDir, dstDir) {
		t.Fatalf("resolved after migration = %+v, want %s", resolved, dstDir)
	}

	// Verify store.json migrated, unknown fields preserved, flash_ocx_path rewritten to dstDir.
	migratedRaw, err := os.ReadFile(filepath.Join(dstDir, "store.json"))
	if err != nil {
		t.Fatalf("migrated store.json missing: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(migratedRaw, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed["custom_extra"] != "keep-me" {
		t.Fatalf("lost top-level unknown field: %+v", parsed)
	}
	prefs := parsed["preferences"].(map[string]any)
	wantOCX := filepath.Join(dstDir, "runtime", "flash", ExpectedOCXFileName)
	if !samePath(prefs["flash_ocx_path"].(string), wantOCX) {
		t.Fatalf("flash_ocx_path = %q, want %q", prefs["flash_ocx_path"], wantOCX)
	}
	if prefs["unknown_keep"] != float64(42) {
		t.Fatalf("lost nested unknown preference field: %+v", prefs)
	}

	// Verify critical backups/personal.lock WAS copied!
	if _, err := os.Stat(filepath.Join(dstDir, "backups", "personal.lock")); err != nil {
		t.Fatalf("critical backups/personal.lock must be migrated: %v", err)
	}
	// Verify skipped volatile cache/ephemeral.lock was NOT copied AND was NOT deleted from old dir!
	if _, err := os.Stat(filepath.Join(dstDir, "cache", "ephemeral.lock")); !os.IsNotExist(err) {
		t.Fatalf("volatile cache/ephemeral.lock should be skipped")
	}
	if _, err := os.Stat(skippedCacheLock); err != nil {
		t.Fatalf("skipped file must NEVER be deleted from source dir: %v", err)
	}
	// Verify copied files were cleaned from old dir, while pointer & user note remain intact!
	for _, removed := range []string{"store.json", "runtime", "themes", "backups", "webview2"} {
		if _, err := os.Stat(filepath.Join(stdDir, removed)); !os.IsNotExist(err) {
			t.Fatalf("expected migrated entry %q to be cleaned", removed)
		}
	}
	if _, err := os.Stat(filepath.Join(stdDir, "cache", "asset.dat")); !os.IsNotExist(err) {
		t.Fatalf("expected migrated cache/asset.dat to be cleaned")
	}
	if _, err := os.Stat(ptrPath); err != nil {
		t.Fatalf("pointer file must remain in stdDir: %v", err)
	}
	if _, err := os.Stat(userNote); err != nil {
		t.Fatalf("unrelated user file must NOT be deleted: %v", err)
	}
}

func TestExecuteDataDirMigrationLeavingPortableMode(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	portableDir := filepath.Join(exeDir, PortableDirName)
	stdDir := filepath.Join(base, "appdata", "ddt-hub")
	dstDir := filepath.Join(base, "e_drive", "ddt-hub")
	for _, d := range []string{portableDir, stdDir, dstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(exeDir, ".portable"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(portableDir, "store.json"), []byte(`{"version":4,"accounts":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dstStore := `{"version":4,"accounts":[{"id":"existing"}]}`
	if err := os.WriteFile(filepath.Join(dstDir, "store.json"), []byte(dstStore), 0o600); err != nil {
		t.Fatal(err)
	}
	_, sha, err := ValidateStoreFile(filepath.Join(dstDir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}

	ptrPath := filepath.Join(stdDir, DataDirPointerFileName)
	_, err = ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:                portableDir,
		ToDir:                  dstDir,
		TargetMode:             DataDirModeCustom,
		Action:                 DataDirActionUseExisting,
		ExpectedExistingSHA256: sha,
		ExeDir:                 exeDir,
		StandardDir:            stdDir,
		PointerPath:            ptrPath,
	}, nil)
	if err != nil {
		t.Fatalf("use_existing from portable failed: %v", err)
	}
	resolved := resolveDataDirDetail(exeDir, stdDir)
	if resolved.Mode != DataDirModeCustom || !samePath(resolved.DataDir, dstDir) {
		t.Fatalf("expected custom mode at %s after leaving portable, got %+v", dstDir, resolved)
	}
	if _, err := os.Stat(filepath.Join(exeDir, ".portable")); !os.IsNotExist(err) {
		t.Fatalf("expected .portable marker removed")
	}
	if _, err := os.Stat(portableDir); !os.IsNotExist(err) {
		t.Fatalf("expected portable dir moved aside so DetectPortableRoot won't hijack startup")
	}
}

// P0-03 regression: failing halfway into portable mode must NOT pre-create ddthub-data or alter startup resolution.
func TestExecuteDataDirMigrationPortableFailureDoesNotActivatePortableDir(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "std")
	portableDir := filepath.Join(exeDir, PortableDirName)
	for _, d := range []string{exeDir, stdDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Put an invalid store.json in source so migration fails during staging validation BEFORE commit!
	if err := os.WriteFile(filepath.Join(stdDir, "store.json"), []byte(`{corrupt`), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     stdDir,
		ToDir:       portableDir,
		TargetMode:  DataDirModePortable,
		Action:      DataDirActionMigrate,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: filepath.Join(stdDir, DataDirPointerFileName),
	}, nil)
	if err == nil {
		t.Fatalf("expected migration of corrupt store to fail")
	}
	if _, statErr := os.Stat(portableDir); !os.IsNotExist(statErr) {
		t.Fatalf("portable dir %s MUST NOT be created on failed migration!", portableDir)
	}
	resolved := resolveDataDirDetail(exeDir, stdDir)
	if resolved.Mode != DataDirModeStandard || !samePath(resolved.DataDir, stdDir) {
		t.Fatalf("startup resolution hijacked after failed portable migration: %+v", resolved)
	}
}

// P0-05 regression: overwrite migration must be transactional, bind target SHA256, and preserve target on failure.
func TestExecuteDataDirMigrationOverwriteTransactionalAndTOCTOUGuard(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "std")
	dstDir := filepath.Join(base, "dst")
	for _, d := range []string{exeDir, filepath.Join(stdDir, "themes"), dstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	v4Store := `{"version":4,"accounts":[{"id":"v4"}]}`
	v3Store := `{"version":3,"accounts":[{"id":"v3"}]}`
	if err := os.WriteFile(filepath.Join(stdDir, "store.json"), []byte(v4Store), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stdDir, "themes", "dark.css"), []byte("body{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dstDir, "store.json"), []byte(v3Store), 0o600); err != nil {
		t.Fatal(err)
	}
	// Conflicting regular file named "themes" in target directory (exact Code Review P0-05 scenario).
	if err := os.WriteFile(filepath.Join(dstDir, "themes"), []byte("user-file"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, dstSHA, err := ValidateStoreFile(filepath.Join(dstDir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Without AllowOverwriteExisting, existing store.json in target MUST be rejected!
	if _, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     stdDir,
		ToDir:       dstDir,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: filepath.Join(stdDir, DataDirPointerFileName),
	}, nil); err == nil {
		t.Fatalf("expected overwrite without AllowOverwriteExisting to be rejected")
	}

	// 2. With mismatched ExpectedExistingSHA256, TOCTOU guard MUST reject and keep v3 intact!
	if _, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:                stdDir,
		ToDir:                  dstDir,
		TargetMode:             DataDirModeCustom,
		Action:                 DataDirActionMigrate,
		AllowOverwriteExisting: true,
		ExpectedExistingSHA256: "0000000000000000000000000000000000000000000000000000000000000000",
		ExeDir:                 exeDir,
		StandardDir:            stdDir,
		PointerPath:            filepath.Join(stdDir, DataDirPointerFileName),
	}, nil); err == nil {
		t.Fatalf("expected SHA mismatch TOCTOU guard to fail")
	}
	rawDst, _ := os.ReadFile(filepath.Join(dstDir, "store.json"))
	if string(rawDst) != v3Store {
		t.Fatalf("target store.json was modified on rejected overwrite: %s", string(rawDst))
	}

	// 3. With valid AllowOverwriteExisting + matching SHA, staging + swap cleanly replaces the conflicting "themes" file!
	if _, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:                stdDir,
		ToDir:                  dstDir,
		TargetMode:             DataDirModeCustom,
		Action:                 DataDirActionMigrate,
		AllowOverwriteExisting: true,
		ExpectedExistingSHA256: dstSHA,
		ExeDir:                 exeDir,
		StandardDir:            stdDir,
		PointerPath:            filepath.Join(stdDir, DataDirPointerFileName),
	}, nil); err != nil {
		t.Fatalf("expected transactional overwrite migration to succeed cleanly, got: %v", err)
	}
	if info, err := os.Stat(filepath.Join(dstDir, "themes", "dark.css")); err != nil || info.IsDir() {
		t.Fatalf("expected themes/dark.css after transactional replace, err=%v", err)
	}
}

// P0-05 regression: atomicReplaceFile must never delete dst when tmp is missing.
func TestAtomicReplaceFilePreservesDstWhenTmpMissing(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "data_dir.json")
	orig := `{"version":1,"data_dir":"D:\\Safe"}`
	if err := os.WriteFile(dst, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	missingTmp := filepath.Join(dir, "does_not_exist.tmp")
	if err := atomicReplaceFile(missingTmp, dst); err == nil {
		t.Fatalf("expected atomicReplaceFile to fail when tmp is missing")
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("dst was deleted by failed atomicReplaceFile: %v", err)
	}
	if string(got) != orig {
		t.Fatalf("dst content corrupted: got %q want %q", string(got), orig)
	}
}

// P0-07 regression: concurrent source store.json write during copy must abort migration and keep latest write intact.
func TestExecuteDataDirMigrationAbortsOnConcurrentSourceStoreEdit(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "std")
	dstDir := filepath.Join(base, "dst")
	for _, d := range []string{exeDir, filepath.Join(stdDir, "themes"), dstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	origStore := `{"version":4,"accounts":[{"id":"old"}]}`
	newStore := `{"version":4,"accounts":[{"id":"old"},{"id":"brand-new-concurrent"}]}`
	if err := os.WriteFile(filepath.Join(stdDir, "store.json"), []byte(origStore), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stdDir, "themes", "a.css"), []byte("a{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	mutated := false
	_, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     stdDir,
		ToDir:       dstDir,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: filepath.Join(stdDir, DataDirPointerFileName),
	}, func(done, total int, label string) {
		if !mutated && done >= 1 {
			mutated = true
			_ = os.WriteFile(filepath.Join(stdDir, "store.json"), []byte(newStore), 0o600)
		}
	})
	if err == nil {
		t.Fatalf("expected migration to abort when source store.json changed mid-flight")
	}
	gotSrc, readErr := os.ReadFile(filepath.Join(stdDir, "store.json"))
	if readErr != nil || string(gotSrc) != newStore {
		t.Fatalf("latest concurrent write was lost! err=%v content=%q", readErr, string(gotSrc))
	}
	if _, statErr := os.Stat(filepath.Join(dstDir, "store.json")); !os.IsNotExist(statErr) {
		t.Fatalf("stale snapshot should not be committed to dstDir on concurrent modification")
	}
}

// R2-P0-01 regression: even if ExecuteDataDirMigration is invoked directly on a non-empty target
// without store.json (or restoring standard dir with KeepOld=true), unrelated user files and
// unconfirmed existing backups MUST NEVER be deleted.
func TestExecuteDataDirMigrationPreservesTargetUnknownFilesAndStandardBackups(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "std")
	dstDir := filepath.Join(base, "target", "ddt-hub")
	for _, d := range []string{exeDir, stdDir, dstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(stdDir, "store.json"), []byte(`{"version":4,"accounts":[{"id":"a"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	userNote := filepath.Join(dstDir, "notes.txt")
	if err := os.WriteFile(userNote, []byte("precious user notes"), 0o644); err != nil {
		t.Fatal(err)
	}

	ptrPath := filepath.Join(stdDir, DataDirPointerFileName)
	if _, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     stdDir,
		ToDir:       dstDir,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		KeepOld:     true,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: ptrPath,
	}, nil); err != nil {
		t.Fatalf("migration into dir with notes.txt failed: %v", err)
	}
	gotNote, err := os.ReadFile(userNote)
	if err != nil || string(gotNote) != "precious user notes" {
		t.Fatalf("target user notes.txt was deleted or corrupted! err=%v got=%q", err, string(gotNote))
	}

	// Now test restoring back to standardDir when standardDir still contains backups/personal.lock and KeepOld=true.
	_ = os.Remove(filepath.Join(stdDir, "store.json"))
	if err := os.MkdirAll(filepath.Join(stdDir, "backups"), 0o755); err != nil {
		t.Fatal(err)
	}
	stdLock := filepath.Join(stdDir, "backups", "personal.lock")
	if err := os.WriteFile(stdLock, []byte("keep-std-backup"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     dstDir,
		ToDir:       stdDir,
		TargetMode:  DataDirModeStandard,
		Action:      DataDirActionMigrate,
		KeepOld:     true,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: ptrPath,
	}, nil); err != nil {
		t.Fatalf("restore to standardDir failed: %v", err)
	}
	if gotLock, err := os.ReadFile(stdLock); err != nil || string(gotLock) != "keep-std-backup" {
		t.Fatalf("standardDir backups/personal.lock was deleted on restore! err=%v got=%q", err, string(gotLock))
	}
}

// R2-P0-02 regression: missing source store.json MUST fail without touching target store.json or deleting store.json.tmp.
func TestExecuteDataDirMigrationRejectsMissingSourceStoreAndPreservesTmp(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "std")
	dstDir := filepath.Join(base, "dst")
	for _, d := range []string{exeDir, stdDir, dstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tmpStore := filepath.Join(stdDir, "store.json.tmp")
	if err := os.WriteFile(tmpStore, []byte(`{"version":4,"accounts":[{"id":"salvage"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	dstStoreBody := `{"version":4,"accounts":[{"id":"target-b"}]}`
	if err := os.WriteFile(filepath.Join(dstDir, "store.json"), []byte(dstStoreBody), 0o600); err != nil {
		t.Fatal(err)
	}
	_, dstSHA, err := ValidateStoreFile(filepath.Join(dstDir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}

	_, migErr := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:                stdDir,
		ToDir:                  dstDir,
		TargetMode:             DataDirModeCustom,
		Action:                 DataDirActionMigrate,
		KeepOld:                false,
		AllowOverwriteExisting: true,
		ExpectedExistingSHA256: dstSHA,
		ExeDir:                 exeDir,
		StandardDir:            stdDir,
		PointerPath:            filepath.Join(stdDir, DataDirPointerFileName),
	}, nil)
	if migErr == nil {
		t.Fatalf("expected migration without source store.json to fail")
	}
	if gotDst, rErr := os.ReadFile(filepath.Join(dstDir, "store.json")); rErr != nil || string(gotDst) != dstStoreBody {
		t.Fatalf("target store.json was wiped! err=%v got=%q", rErr, string(gotDst))
	}
	if _, sErr := os.Stat(tmpStore); sErr != nil {
		t.Fatalf("store.json.tmp was deleted! err=%v", sErr)
	}
}

// R2-P0-03 regression: target store added/modified mid-copy or missing AllowOverwriteExisting MUST abort before commit.
func TestExecuteDataDirMigrationRechecksTargetBeforeCommit(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "std")
	dstDir := filepath.Join(base, "dst")
	for _, d := range []string{exeDir, stdDir, dstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(stdDir, "store.json"), []byte(`{"version":4,"accounts":[{"id":"src"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Case A: target was empty at start, then a new store.json C appears right at "正在提交目标目录".
	storeC := `{"version":4,"accounts":[{"id":"brand-new-c"}]}`
	injected := false
	_, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     stdDir,
		ToDir:       dstDir,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: filepath.Join(stdDir, DataDirPointerFileName),
	}, func(done, total int, label string) {
		if !injected && label == "正在提交目标目录" {
			injected = true
			_ = os.WriteFile(filepath.Join(dstDir, "store.json"), []byte(storeC), 0o600)
		}
	})
	if err == nil {
		t.Fatalf("expected commit to abort when target store.json appeared mid-copy")
	}
	if got, rErr := os.ReadFile(filepath.Join(dstDir, "store.json")); rErr != nil || string(got) != storeC {
		t.Fatalf("newly appeared target store C was overwritten! err=%v got=%q", rErr, string(got))
	}

	// Case B: even with matching ExpectedExistingSHA256, AllowOverwriteExisting=false MUST be rejected.
	_, shaC, err := ValidateStoreFile(filepath.Join(dstDir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:                stdDir,
		ToDir:                  dstDir,
		TargetMode:             DataDirModeCustom,
		Action:                 DataDirActionMigrate,
		AllowOverwriteExisting: false,
		ExpectedExistingSHA256: shaC,
		ExeDir:                 exeDir,
		StandardDir:            stdDir,
		PointerPath:            filepath.Join(stdDir, DataDirPointerFileName),
	}, nil); err == nil {
		t.Fatalf("expected AllowOverwriteExisting=false to reject overwrite even when SHA matches")
	}
}

// R2-P0-06 regression: if target store.json vanishes right before cleanup, source store.json MUST NOT be deleted.
func TestExecuteDataDirMigrationSkipsCleanupIfTargetStoreDisappears(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "std")
	dstDir := filepath.Join(base, "dst")
	for _, d := range []string{exeDir, stdDir, dstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	srcBody := `{"version":4,"accounts":[{"id":"src"}]}`
	if err := os.WriteFile(filepath.Join(stdDir, "store.json"), []byte(srcBody), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     stdDir,
		ToDir:       dstDir,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		KeepOld:     false,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: filepath.Join(stdDir, DataDirPointerFileName),
	}, func(done, total int, label string) {
		if label == "正在安全清理旧目录" {
			_ = os.Remove(filepath.Join(dstDir, "store.json"))
		}
	})
	if err == nil {
		t.Fatalf("expected explicit error when target store disappeared before cleanup")
	}
	if res.CleanedOld {
		t.Fatalf("CleanedOld must be false when target store vanished before cleanup")
	}
	if got, rErr := os.ReadFile(filepath.Join(stdDir, "store.json")); rErr != nil || string(got) != srcBody {
		t.Fatalf("source store.json was deleted after target store vanished! err=%v", rErr)
	}
}

func TestValidateStoreFileReturnsSHAForEmptyFileAndActiveDataDirPinned(t *testing.T) {
	dir := t.TempDir()
	emptyStore := filepath.Join(dir, "store.json")
	if err := os.WriteFile(emptyStore, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, sha, err := ValidateStoreFile(emptyStore)
	if err == nil {
		t.Fatalf("expected 0-byte store.json to fail validation")
	}
	if sha == "" {
		t.Fatalf("expected non-empty SHA-256 even for 0-byte store.json")
	}

	pinned := filepath.Join(dir, "pinned-dir")
	if err := os.MkdirAll(pinned, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pinnedDataDirMu.Lock()
		pinnedDataDir = ""
		pinnedDataDirPortable = false
		pinnedDataDirMu.Unlock()
		_ = os.Unsetenv("DDTHUB_DATA_DIR")
		_ = os.Unsetenv("DDTHUB_DATA_DIR_PORTABLE")
	})
	SetActiveDataDir(pinned, false)
	got := ActiveDataDirDetail()
	if !samePath(got.DataDir, pinned) {
		t.Fatalf("ActiveDataDirDetail() = %q, want pinned %q", got.DataDir, pinned)
	}
}

// R2-P1-04 regression: corrupted data_dir.json must surface PointerStateInvalid instead of silently pretending absent.
func TestResolveDataDirCorruptPointerReportsInvalidState(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "std")
	for _, d := range []string{exeDir, stdDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(stdDir, DataDirPointerFileName), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := resolveDataDirDetail(exeDir, stdDir)
	if res.PointerState != PointerStateInvalid || res.PointerError == "" {
		t.Fatalf("expected PointerStateInvalid with error, got %+v", res)
	}
}
