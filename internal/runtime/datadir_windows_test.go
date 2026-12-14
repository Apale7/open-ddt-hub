//go:build windows

package runtime

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// P0-02 & P2-01 regression: instantiate real Windows FileOpenDialog COM object, configure FOS_PICKFOLDERS,
// read back GetOptions via typed vtable, and release cleanly without showing UI.
func TestWindowsCOMFileOpenDialogVtableAndOptions(t *testing.T) {
	dialog, cleanup, err := openAndConfigureFileDialogCOM("Test Folder Picker", t.TempDir())
	if err != nil {
		t.Fatalf("openAndConfigureFileDialogCOM failed: %v", err)
	}
	defer cleanup()

	var opts uint32
	hr, _, _ := syscall.SyscallN(dialog.vtbl.GetOptions, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&opts)))
	if int32(hr) < 0 {
		t.Fatalf("IFileDialog::GetOptions failed: 0x%08x", uint32(hr))
	}
	wantMask := uint32(fosPickFoldersDD | fosForceFSysDD | fosPathMustExistDD | fosNoChangeDirDD)
	if opts&wantMask != wantMask {
		t.Fatalf("expected options mask 0x%x to be set, got 0x%x", wantMask, opts)
	}
}

// P0-01 regression: real NTFS Junction pointing dst -> std/cache/old MUST be blocked by both
// InspectDataDirChange and ExecuteDataDirMigration, preserving store.json in full.
func TestWindowsNTFSJunctionBypassBlocked(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "std")
	nestedTarget := filepath.Join(stdDir, "cache", "old")
	junctionDst := filepath.Join(base, "dst")
	for _, d := range []string{exeDir, nestedTarget} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	storeBody := `{"version":4,"accounts":[{"id":"precious"}]}`
	if err := os.WriteFile(filepath.Join(stdDir, "store.json"), []byte(storeBody), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("cmd", "/c", "mklink", "/J", junctionDst, nestedTarget)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
	}

	ins := inspectDataDirChangeWithRoots(stdDir, junctionDst, DataDirModeCustom, exeDir, stdDir)
	if ins.CanMigrate || ins.Error == "" {
		t.Fatalf("InspectDataDirChange MUST reject NTFS Junction target, got %+v", ins)
	}

	_, err := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     stdDir,
		ToDir:       junctionDst,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		KeepOld:     false,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: filepath.Join(stdDir, DataDirPointerFileName),
	}, nil)
	if err == nil {
		t.Fatalf("ExecuteDataDirMigration MUST reject NTFS Junction target")
	}
	got, readErr := os.ReadFile(filepath.Join(stdDir, "store.json"))
	if readErr != nil || string(got) != storeBody {
		t.Fatalf("source store.json was damaged or deleted: err=%v got=%q", readErr, string(got))
	}
}

// P0-04 regression: locked .portable marker file prevents leaving portable mode; migration must
// fail cleanly, keep source store.json intact, and roll back state.
func TestWindowsLockedPortableMarkerFailsSafely(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	portableDir := filepath.Join(exeDir, PortableDirName)
	stdDir := filepath.Join(base, "std")
	dstDir := filepath.Join(base, "dst")
	for _, d := range []string{portableDir, stdDir, dstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	markerPath := filepath.Join(exeDir, ".portable")
	if err := os.WriteFile(markerPath, []byte("locked"), 0o644); err != nil {
		t.Fatal(err)
	}
	storeBody := `{"version":4,"accounts":[{"id":"portable-acc"}]}`
	if err := os.WriteFile(filepath.Join(portableDir, "store.json"), []byte(storeBody), 0o600); err != nil {
		t.Fatal(err)
	}

	// Open .portable with zero share flags so os.Remove cannot delete it on Windows.
	mPtr, err := windows.UTF16PtrFromString(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(mPtr, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("CreateFile lock failed: %v", err)
	}
	defer windows.CloseHandle(h)

	_, migErr := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     portableDir,
		ToDir:       dstDir,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		KeepOld:     false,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: filepath.Join(stdDir, DataDirPointerFileName),
	}, nil)
	if migErr == nil {
		t.Fatalf("expected migration leaving portable mode to fail when .portable is locked")
	}
	// Source portable store.json MUST still be completely intact!
	got, readErr := os.ReadFile(filepath.Join(portableDir, "store.json"))
	if readErr != nil || string(got) != storeBody {
		t.Fatalf("portable store.json was lost after locked marker failure: err=%v got=%q", readErr, string(got))
	}
	// Startup resolution must still land on portableDir (never split-brain!).
	resolved := resolveDataDirDetail(exeDir, stdDir)
	if resolved.Mode != DataDirModePortable || !samePath(resolved.DataDir, portableDir) {
		t.Fatalf("expected rolled-back resolution to portableDir, got %+v", resolved)
	}
}

// P0-07 regression: waitForParentExitStrict must fail on timeout and succeed only on process exit.
func TestWindowsWaitForParentExitStrictTimeout(t *testing.T) {
	cmd := exec.Command("cmd", "/c", "ping -n 4 127.0.0.1 >nul")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()

	if err := waitForParentExitStrict(cmd.Process.Pid, 80); err == nil {
		t.Fatalf("expected waitForParentExitStrict to return timeout error for live process")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if err := waitForParentExitStrict(cmd.Process.Pid, 500); err != nil {
		t.Fatalf("expected waitForParentExitStrict to succeed for exited PID, got: %v", err)
	}
}

// P0-07 regression: cross-process migration mutex exclusivity & non-blocking probe.
func TestWindowsCrossProcessMigrationMutex(t *testing.T) {
	name := fmt.Sprintf("Local\\DDTHubTestMigMutex_%d", os.Getpid())
	rel1, ok1, err1 := AcquireMigrationMutex(name, 0)
	if err1 != nil || !ok1 || rel1 == nil {
		t.Fatalf("first acquire failed: ok=%v err=%v", ok1, err1)
	}
	defer rel1()

	if _, ok2, err2 := AcquireMigrationMutex(name, 0); err2 != nil || ok2 {
		t.Fatalf("second concurrent acquire must fail while held: ok=%v err=%v", ok2, err2)
	}
	rel1()

	rel3, ok3, err3 := AcquireMigrationMutex(name, 0)
	if err3 != nil || !ok3 || rel3 == nil {
		t.Fatalf("acquire after release failed: ok=%v err=%v", ok3, err3)
	}
	rel3()
}

// R2-P0-04 regression: rollback encountering a locked promoted file MUST return an error AND
// preserve the original backup directory intact on disk.
func TestWindowsPromoteRollbackFailurePreservesBackupDir(t *testing.T) {
	base := t.TempDir()
	toDir := filepath.Join(base, "std")
	stagingDir := filepath.Join(base, "staging")
	for _, d := range []string{toDir, stagingDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	oldBody := `{"version":4,"accounts":[{"id":"old"}]}`
	newBody := `{"version":4,"accounts":[{"id":"new"}]}`
	if err := os.WriteFile(filepath.Join(toDir, "store.json"), []byte(oldBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagingDir, "store.json"), []byte(newBody), 0o600); err != nil {
		t.Fatal(err)
	}

	rb, _, backupDir, err := promoteStagingToTarget(stagingDir, toDir, true, false)
	if err != nil {
		t.Fatalf("promoteStagingToTarget failed: %v", err)
	}
	if backupDir == "" {
		t.Fatalf("expected non-empty backupDir")
	}

	// Lock the promoted toDir/store.json with zero share flags so rollback cannot remove it.
	pPtr, err := windows.UTF16PtrFromString(filepath.Join(toDir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(pPtr, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("CreateFile lock failed: %v", err)
	}
	defer windows.CloseHandle(h)

	if rbErr := rb(); rbErr == nil {
		t.Fatalf("expected rollback to return an error when promoted file is locked")
	}
	// Original backup store.json MUST STILL EXIST in backupDir!
	gotBak, readErr := os.ReadFile(filepath.Join(backupDir, "store.json"))
	if readErr != nil || string(gotBak) != oldBody {
		t.Fatalf("original backup was deleted on failed rollback! err=%v got=%q", readErr, string(gotBak))
	}
}

// R2-P0-04 regression: rolling back portable marker removal must restore exact original marker content.
func TestWindowsRollbackPreservesPortableMarkerOriginalContent(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	portableDir := filepath.Join(exeDir, PortableDirName)
	stdDir := filepath.Join(base, "std")
	dstDir := filepath.Join(base, "dst")
	for _, d := range []string{portableDir, stdDir, dstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	marker1 := filepath.Join(exeDir, ".portable")
	marker2 := filepath.Join(exeDir, "ddthub.portable")
	origContent := "custom-portable-note=1\n"
	if err := os.WriteFile(marker1, []byte(origContent), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker2, []byte("locked"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(portableDir, "store.json"), []byte(`{"version":4,"accounts":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// Lock the second marker so removal fails after the first marker is deleted, forcing rollback.
	m2Ptr, _ := windows.UTF16PtrFromString(marker2)
	h, err := windows.CreateFile(m2Ptr, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("lock marker2 failed: %v", err)
	}
	defer windows.CloseHandle(h)

	_, migErr := ExecuteDataDirMigration(DataDirMigrationOptions{
		FromDir:     portableDir,
		ToDir:       dstDir,
		TargetMode:  DataDirModeCustom,
		Action:      DataDirActionMigrate,
		ExeDir:      exeDir,
		StandardDir: stdDir,
		PointerPath: filepath.Join(stdDir, DataDirPointerFileName),
	}, nil)
	if migErr == nil {
		t.Fatalf("expected migration to fail when ddthub.portable is locked")
	}
	got, rErr := os.ReadFile(marker1)
	if rErr != nil || string(got) != origContent {
		t.Fatalf("rollback lost original .portable content! err=%v got=%q want=%q", rErr, string(got), origContent)
	}
}

// R2-P0-05 & R2-P0-06 regression: swapping an intermediate directory to a Junction before cleanup
// MUST NOT delete files outside the source tree, and locked source files must report CleanedOld=false.
func TestWindowsCleanupIntermediateJunctionSwapAndLockedSource(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "exe")
	stdDir := filepath.Join(base, "std")
	dstDir := filepath.Join(base, "dst")
	outsideDir := filepath.Join(base, "outside")
	for _, d := range []string{exeDir, filepath.Join(stdDir, "themes"), dstDir, outsideDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(stdDir, "store.json"), []byte(`{"version":4,"accounts":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	themeFile := filepath.Join(stdDir, "themes", "custom.css")
	outsideFile := filepath.Join(outsideDir, "custom.css")
	if err := os.WriteFile(themeFile, []byte("body{color:red}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outsideFile, []byte("body{color:red}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Copy exact mtime to outsideFile to simulate worst-case size+mtime collision.
	if info, err := os.Stat(themeFile); err == nil {
		_ = os.Chtimes(outsideFile, info.ModTime(), info.ModTime())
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
			_ = os.RemoveAll(filepath.Join(stdDir, "themes"))
			_ = exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(stdDir, "themes"), outsideDir).Run()
		}
	})
	if err != nil {
		t.Fatalf("migration failed unexpectedly: %v", err)
	}
	if res.CleanedOld {
		t.Fatalf("CleanedOld must be false when junction-swapped file was skipped")
	}
	if _, sErr := os.Stat(outsideFile); sErr != nil {
		t.Fatalf("outside file was deleted through swapped intermediate junction! err=%v", sErr)
	}
}

// R2-P1-02 regression: MutexNameForDataDir must yield the exact same mutex name for a directory
// and an NTFS Junction alias pointing to that same physical directory.
func TestWindowsMutexNameResolvesJunctionToSameLock(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	aliasDir := filepath.Join(base, "alias")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", aliasDir, realDir).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J failed: %v (%s)", err, string(out))
	}
	m1 := MutexNameForDataDir(realDir)
	m2 := MutexNameForDataDir(aliasDir)
	if m1 != m2 {
		t.Fatalf("mutex names diverged for junction alias: real=%q alias=%q", m1, m2)
	}
}
