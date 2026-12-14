//go:build windows

package firstrun

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	appruntime "ddt-hub/internal/runtime"
	"golang.org/x/sys/windows"
)

func samePhysicalPath(a, b string) bool {
	pa, err1 := appruntime.ResolvePhysicalPath(a)
	if err1 != nil {
		pa = a
	}
	pb, err2 := appruntime.ResolvePhysicalPath(b)
	if err2 != nil {
		pb = b
	}
	return appruntime.SamePath(pa, pb)
}

func readShortcutForTest(linkPath string) (ShortcutSpec, error) {
	const stgmRead = 0x00000000
	var out ShortcutSpec
	out.LinkPath = linkPath
	err := runOnSTAThread(func() error {
		var link *iShellLinkW
		hr, _, _ := procCoCreateInstanceFR.Call(
			uintptr(unsafe.Pointer(&clsidShellLink)),
			0,
			clsCtxInprocFR,
			uintptr(unsafe.Pointer(&iidIShellLinkW)),
			uintptr(unsafe.Pointer(&link)),
		)
		if int32(hr) < 0 || link == nil || link.vtbl == nil {
			return fmt.Errorf("create ShellLink failed (0x%08x)", uint32(hr))
		}
		defer syscall.SyscallN(link.vtbl.Release, uintptr(unsafe.Pointer(link)))

		var pf *iPersistFile
		hr, _, _ = syscall.SyscallN(
			link.vtbl.QueryInterface,
			uintptr(unsafe.Pointer(link)),
			uintptr(unsafe.Pointer(&iidIPersistFile)),
			uintptr(unsafe.Pointer(&pf)),
		)
		if int32(hr) < 0 || pf == nil || pf.vtbl == nil {
			return fmt.Errorf("query IPersistFile failed (0x%08x)", uint32(hr))
		}
		defer syscall.SyscallN(pf.vtbl.Release, uintptr(unsafe.Pointer(pf)))

		lPtr, err := windows.UTF16PtrFromString(linkPath)
		if err != nil {
			return err
		}
		hr, _, _ = syscall.SyscallN(pf.vtbl.Load, uintptr(unsafe.Pointer(pf)), uintptr(unsafe.Pointer(lPtr)), stgmRead)
		if int32(hr) < 0 {
			return fmt.Errorf("load shortcut failed (0x%08x)", uint32(hr))
		}

		buf := make([]uint16, 1024)
		if hr, _, _ = syscall.SyscallN(link.vtbl.GetPath, uintptr(unsafe.Pointer(link)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0, 0); int32(hr) >= 0 {
			out.TargetPath = windows.UTF16ToString(buf)
		}
		clear(buf)
		if hr, _, _ = syscall.SyscallN(link.vtbl.GetWorkingDirectory, uintptr(unsafe.Pointer(link)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); int32(hr) >= 0 {
			out.WorkingDir = windows.UTF16ToString(buf)
		}
		clear(buf)
		if hr, _, _ = syscall.SyscallN(link.vtbl.GetDescription, uintptr(unsafe.Pointer(link)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); int32(hr) >= 0 {
			out.Description = windows.UTF16ToString(buf)
		}
		clear(buf)
		var iconIdx int32
		if hr, _, _ = syscall.SyscallN(link.vtbl.GetIconLocation, uintptr(unsafe.Pointer(link)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&iconIdx))); int32(hr) >= 0 {
			out.IconPath = windows.UTF16ToString(buf)
			out.IconIndex = iconIdx
		}
		return nil
	})
	return out, err
}

func TestCreateAndReadShortcut(t *testing.T) {
	dir := t.TempDir()
	targetExe := filepath.Join(dir, "DDTHub.exe")
	if err := os.WriteFile(targetExe, []byte("MZ-dummy-exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	lnkPath := filepath.Join(dir, "shortcuts", "DDT Hub.lnk")

	want := ShortcutSpec{
		LinkPath:    lnkPath,
		TargetPath:  targetExe,
		WorkingDir:  dir,
		Description: "DDT Hub 弹弹堂经典服工作台",
		IconPath:    targetExe,
		IconIndex:   0,
	}
	if err := CreateShortcut(want); err != nil {
		t.Fatalf("CreateShortcut failed: %v", err)
	}

	got, err := readShortcutForTest(lnkPath)
	if err != nil {
		t.Fatalf("readShortcutForTest failed: %v", err)
	}
	if !samePhysicalPath(got.TargetPath, want.TargetPath) {
		t.Fatalf("TargetPath=%q, want %q", got.TargetPath, want.TargetPath)
	}
	if !samePhysicalPath(got.WorkingDir, want.WorkingDir) {
		t.Fatalf("WorkingDir=%q, want %q", got.WorkingDir, want.WorkingDir)
	}
	if got.Description != want.Description {
		t.Fatalf("Description=%q, want %q", got.Description, want.Description)
	}
	if !samePhysicalPath(got.IconPath, want.IconPath) || got.IconIndex != want.IconIndex {
		t.Fatalf("Icon=(%q, %d), want (%q, %d)", got.IconPath, got.IconIndex, want.IconPath, want.IconIndex)
	}
}

func TestExecuteInstallCrossDirAndOverwriteProtection(t *testing.T) {
	base := t.TempDir()
	downloads := filepath.Join(base, "Downloads")
	desktop := filepath.Join(base, "Desktop")
	programs := filepath.Join(base, "StartMenuPrograms")
	stdDir := filepath.Join(base, "Roaming", "ddt-hub")
	installDir := filepath.Join(base, "DDTHub")

	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatal(err)
	}
	v2Payload := bytes.Repeat([]byte("DDTHUB-EXE-V2-"), 4096)
	v2Src := filepath.Join(downloads, "DDTHub (1).exe")
	if err := os.WriteFile(v2Src, v2Payload, 0o755); err != nil {
		t.Fatal(err)
	}

	known := &KnownUserDirs{
		Desktop:   desktop,
		Downloads: downloads,
		Programs:  programs,
	}

	// 1. Fresh install places canonical DDTHub.exe, creates ddthub-data & shortcuts, and writes 0 bytes to stdDir.
	res, err := ExecuteInstall(InstallRequest{
		Mode:                ModeInstallHere,
		SelfExe:             v2Src,
		TargetDir:           installDir,
		CreateDesktopLnk:    true,
		CreateStartMenuLnk:  true,
		Config:              DefaultConfig(),
		KnownDirsOverride:   known,
		StandardDirOverride: stdDir,
		SkipLaunch:          true,
	})
	if err != nil {
		t.Fatalf("ExecuteInstall failed: %v", err)
	}
	if !res.LaunchedNewProc || !res.Portable || res.ReusedExistingExe {
		t.Fatalf("unexpected fresh install result: %+v", res)
	}
	if len(res.ShortcutErrors) != 0 {
		t.Fatalf("unexpected shortcut errors: %v", res.ShortcutErrors)
	}

	wantExe := filepath.Join(installDir, "DDTHub.exe")
	if got, err := os.ReadFile(wantExe); err != nil || !bytes.Equal(got, v2Payload) {
		t.Fatalf("installed exe content mismatch: err=%v", err)
	}
	if _, err := os.Stat(stdDir); !os.IsNotExist(err) {
		t.Fatalf("StandardDir must remain untouched (0 bytes), but exists: %s", stdDir)
	}
	for _, lnk := range []string{filepath.Join(desktop, "DDT Hub.lnk"), filepath.Join(programs, "DDT Hub.lnk")} {
		sc, rErr := readShortcutForTest(lnk)
		if rErr != nil || !samePhysicalPath(sc.TargetPath, wantExe) {
			t.Fatalf("shortcut %q mismatch: err=%v target=%q", lnk, rErr, sc.TargetPath)
		}
	}

	// Write user store.json inside portable data dir.
	storeRaw := []byte(`{"version":4,"groups":[{"id":"g1"}],"accounts":[{"id":"a1"}],"preferences":{}}`)
	storePath := filepath.Join(installDir, PortableSubdirName, "store.json")
	if err := os.WriteFile(storePath, storeRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	// 2. Re-running with an OLDER/DIFFERENT binary MUST refuse silent overwrite by default (P0-01).
	v1Payload := bytes.Repeat([]byte("DDTHUB-EXE-OLD-V1-"), 4096)
	v1Src := filepath.Join(downloads, "DDTHub-old.exe")
	if err := os.WriteFile(v1Src, v1Payload, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = ExecuteInstall(InstallRequest{
		Mode:                ModeInstallHere,
		SelfExe:             v1Src,
		TargetDir:           installDir,
		Config:              DefaultConfig(),
		KnownDirsOverride:   known,
		StandardDirOverride: stdDir,
		SkipLaunch:          true,
	})
	if !errors.Is(err, ErrTargetExeDiffers) {
		t.Fatalf("expected ErrTargetExeDiffers on silent overwrite attempt, got %v", err)
	}
	if got, _ := os.ReadFile(wantExe); !bytes.Equal(got, v2Payload) {
		t.Fatal("target exe was unexpectedly overwritten when ExistingExeReject was active")
	}

	// 3. ExistingExeLaunchOnly reuses the existing V2 binary without overwriting it.
	resReuse, err := ExecuteInstall(InstallRequest{
		Mode:                ModeInstallHere,
		SelfExe:             v1Src,
		TargetDir:           installDir,
		ExistingExeAction:   ExistingExeLaunchOnly,
		Config:              DefaultConfig(),
		KnownDirsOverride:   known,
		StandardDirOverride: stdDir,
		SkipLaunch:          true,
	})
	if err != nil {
		t.Fatalf("ExistingExeLaunchOnly failed: %v", err)
	}
	if !resReuse.ReusedExistingExe || !resReuse.LaunchedNewProc {
		t.Fatalf("expected ReusedExistingExe=true LaunchedNewProc=true, got %+v", resReuse)
	}
	if got, _ := os.ReadFile(wantExe); !bytes.Equal(got, v2Payload) {
		t.Fatal("ExistingExeLaunchOnly must preserve existing target exe")
	}

	// 4. ExistingExeOverwrite replaces the executable when explicitly confirmed while keeping store.json intact.
	resOver, err := ExecuteInstall(InstallRequest{
		Mode:                ModeInstallHere,
		SelfExe:             v1Src,
		TargetDir:           installDir,
		ExistingExeAction:   ExistingExeOverwrite,
		Config:              DefaultConfig(),
		KnownDirsOverride:   known,
		StandardDirOverride: stdDir,
		SkipLaunch:          true,
	})
	if err != nil {
		t.Fatalf("ExistingExeOverwrite failed: %v", err)
	}
	if resOver.ReusedExistingExe {
		t.Fatalf("expected ReusedExistingExe=false on overwrite, got %+v", resOver)
	}
	if got, _ := os.ReadFile(wantExe); !bytes.Equal(got, v1Payload) {
		t.Fatal("ExistingExeOverwrite did not update target exe")
	}
	if gotStore, err := os.ReadFile(storePath); err != nil || !bytes.Equal(gotStore, storeRaw) {
		t.Fatalf("store.json must remain untouched across overwrite: err=%v", err)
	}
}

func TestExecuteInstallOSSUsesDistinctOpenDDTHubNaming(t *testing.T) {
	base := t.TempDir()
	downloads := filepath.Join(base, "Downloads")
	desktop := filepath.Join(base, "Desktop")
	stdDir := filepath.Join(base, "Roaming", "ddt-hub")
	installDir := filepath.Join(base, "DDTHub")

	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-populate an existing DDTHub.exe in the same directory; OSS must install as OpenDDTHub.exe without touching it.
	existingOther := filepath.Join(installDir, "DDTHub.exe")
	otherBytes := []byte("EXISTING-OTHER-EDITION")
	if err := os.WriteFile(existingOther, otherBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(installDir, PortableSubdirName), 0o755); err != nil {
		t.Fatal(err)
	}

	ossSrc := filepath.Join(downloads, "OpenDDTHub.exe")
	ossBytes := bytes.Repeat([]byte("OPEN-DDTHUB-"), 1024)
	if err := os.WriteFile(ossSrc, ossBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	ossCfg := Config{
		AppName:        "Open DDT Hub",
		ExeFileName:    "OpenDDTHub.exe",
		ShortcutName:   "Open DDT Hub",
		Description:    "Open DDT Hub 弹弹堂经典服开源工作台",
		InstallDirName: "OpenDDTHub",
	}
	res, err := ExecuteInstall(InstallRequest{
		Mode:                ModeInstallHere,
		SelfExe:             ossSrc,
		TargetDir:           installDir,
		CreateDesktopLnk:    true,
		Config:              ossCfg,
		KnownDirsOverride:   &KnownUserDirs{Desktop: desktop},
		StandardDirOverride: stdDir,
		SkipLaunch:          true,
	})
	if err != nil {
		t.Fatalf("OSS install failed: %v", err)
	}
	if !samePhysicalPath(res.TargetExe, filepath.Join(installDir, "OpenDDTHub.exe")) {
		t.Fatalf("unexpected OSS TargetExe: %q", res.TargetExe)
	}
	if got, _ := os.ReadFile(existingOther); !bytes.Equal(got, otherBytes) {
		t.Fatal("OSS install must never overwrite DDTHub.exe")
	}
	if _, err := os.Stat(filepath.Join(desktop, "Open DDT Hub.lnk")); err != nil {
		t.Fatalf("expected Open DDT Hub desktop shortcut: %v", err)
	}
}

func TestExecuteInstallInPlaceAndMutexProtection(t *testing.T) {
	base := t.TempDir()
	installDir := filepath.Join(base, "DDTHub")
	desktop := filepath.Join(base, "Desktop")
	stdDir := filepath.Join(base, "Roaming", "ddt-hub")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exePath := filepath.Join(installDir, "DDTHub.exe")
	if err := os.WriteFile(exePath, []byte("in-place-exe"), 0o755); err != nil {
		t.Fatal(err)
	}

	known := &KnownUserDirs{Desktop: desktop}

	// 1. Holding the target data dir mutex blocks placement cleanly.
	dataDir := filepath.Join(installDir, PortableSubdirName)
	release, ok, err := appruntime.AcquireMigrationMutex(appruntime.MutexNameForDataDir(dataDir), 0)
	if err != nil || !ok {
		t.Fatalf("acquire test mutex failed: ok=%v err=%v", ok, err)
	}
	_, installErr := ExecuteInstall(InstallRequest{
		Mode:                ModeInstallHere,
		SelfExe:             exePath,
		TargetDir:           installDir,
		CreateDesktopLnk:    true,
		Config:              DefaultConfig(),
		KnownDirsOverride:   known,
		StandardDirOverride: stdDir,
		SkipLaunch:          true,
	})
	release()
	if installErr == nil || !strings.Contains(installErr.Error(), "正在运行") {
		t.Fatalf("expected running-instance error, got %v", installErr)
	}

	// 2. Once released, in-place activation succeeds with LaunchedNewProc=false.
	res, err := ExecuteInstall(InstallRequest{
		Mode:                ModeInstallHere,
		SelfExe:             exePath,
		TargetDir:           installDir,
		CreateDesktopLnk:    true,
		Config:              DefaultConfig(),
		KnownDirsOverride:   known,
		StandardDirOverride: stdDir,
		SkipLaunch:          true,
	})
	if err != nil {
		t.Fatalf("in-place ExecuteInstall failed: %v", err)
	}
	if res.LaunchedNewProc || !res.Portable {
		t.Fatalf("expected LaunchedNewProc=false Portable=true, got %+v", res)
	}
	if _, err := os.Stat(filepath.Join(desktop, "DDT Hub.lnk")); err != nil {
		t.Fatalf("expected desktop shortcut for in-place install: %v", err)
	}
	if _, err := os.Stat(stdDir); !os.IsNotExist(err) {
		t.Fatalf("expected zero writes to stdDir, got %s", stdDir)
	}
}

func TestExecuteInstallModeDataOnlyDefersPointerUntilStoreReady(t *testing.T) {
	base := t.TempDir()
	exeDir := filepath.Join(base, "App")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exePath := filepath.Join(exeDir, "DDTHub.exe")
	if err := os.WriteFile(exePath, []byte("exe"), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Sibling portable data dir writes zero files to StandardDir and needs no deferred pointer.
	stdDir1 := filepath.Join(base, "Std1", "ddt-hub")
	res1, err := ExecuteInstall(InstallRequest{
		Mode:                ModeDataOnly,
		SelfExe:             exePath,
		TargetDir:           filepath.Join(exeDir, PortableSubdirName),
		Config:              DefaultConfig(),
		StandardDirOverride: stdDir1,
		SkipLaunch:          true,
	})
	if err != nil {
		t.Fatalf("ModeDataOnly portable failed: %v", err)
	}
	if !res1.Portable || res1.LaunchedNewProc || res1.DeferPointerCommit {
		t.Fatalf("unexpected portable result: %+v", res1)
	}
	if _, err := os.Stat(stdDir1); !os.IsNotExist(err) {
		t.Fatalf("expected stdDir1 untouched, found %s", stdDir1)
	}

	// 2. Custom data dir defers data_dir.json commit until OpenStore creates store.json (P1-02).
	// Remove portable dir created by subcase 1 so exeDir simulates a clean non-portable launch.
	_ = os.RemoveAll(filepath.Join(exeDir, PortableSubdirName))
	stdDir2 := filepath.Join(base, "Std2", "ddt-hub")
	customDir := filepath.Join(base, "CustomData")
	res2, err := ExecuteInstall(InstallRequest{
		Mode:                ModeDataOnly,
		SelfExe:             exePath,
		TargetDir:           customDir,
		Config:              DefaultConfig(),
		StandardDirOverride: stdDir2,
		SkipLaunch:          true,
	})
	if err != nil {
		t.Fatalf("ModeDataOnly custom failed: %v", err)
	}
	if res2.Portable || !res2.DeferPointerCommit || !appruntime.SamePath(res2.ActiveDataDir, customDir) {
		t.Fatalf("expected Portable=false DeferPointerCommit=true ActiveDataDir=%q, got %+v", customDir, res2)
	}

	ptrPath := filepath.Join(stdDir2, appruntime.DataDirPointerFileName)
	if _, err := os.Stat(ptrPath); !os.IsNotExist(err) {
		t.Fatalf("data_dir.json must NOT be written before OpenStore succeeds: %s", ptrPath)
	}
	// If startup aborts before OpenStore (e.g. WebView2 install cancelled), next launch cleanly re-runs setup.
	if !ShouldRunSetup(SetupCheckInput{ExeDir: exeDir, StandardDir: stdDir2}) {
		t.Fatal("expected ShouldRunSetup=true when startup aborted before deferred pointer commit")
	}

	// Once store.json exists and deferred pointer is committed, cold-start validation succeeds and setup is skipped.
	if err := os.WriteFile(filepath.Join(customDir, "store.json"), []byte(`{"version":4,"groups":[],"accounts":[],"preferences":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appruntime.WriteDataDirPointer(ptrPath, res2.ActiveDataDir); err != nil {
		t.Fatalf("deferred pointer commit failed: %v", err)
	}
	if ShouldRunSetup(SetupCheckInput{ExeDir: exeDir, StandardDir: stdDir2}) {
		t.Fatal("expected ShouldRunSetup=false after deferred pointer commit")
	}
	if err := appruntime.ValidateExistingCustomDataDir(customDir); err != nil {
		t.Fatalf("ValidateExistingCustomDataDir should pass after store+pointer commit: %v", err)
	}
}

func TestInstalledCommandCompatibility(t *testing.T) {
	if cmd := installedCommand("existing.exe", ".", true); len(cmd.Args) != 1 {
		t.Fatalf("old program must launch without flags: %v", cmd.Args)
	}
	if cmd := installedCommand("new.exe", ".", false); len(cmd.Args) != 2 || cmd.Args[1] != FromSetupFlag {
		t.Fatalf("new installation lost setup flag: %v", cmd.Args)
	}
}
