package runtime

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDetectPortableRootAndMutexName(t *testing.T) {
	tmp := t.TempDir()
	if _, ok := DetectPortableRoot(tmp); ok {
		t.Fatalf("expected non-portable when marker and dir absent")
	}

	marker := filepath.Join(tmp, ".portable")
	if err := os.WriteFile(marker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	pDir, ok := DetectPortableRoot(tmp)
	if !ok || pDir != filepath.Join(tmp, PortableDirName) {
		t.Fatalf("unexpected portable detection with .portable: ok=%v pDir=%q", ok, pDir)
	}
	_ = os.Remove(marker)

	if err := os.MkdirAll(filepath.Join(tmp, PortableDirName), 0o755); err != nil {
		t.Fatal(err)
	}
	pDir2, ok2 := DetectPortableRoot(tmp)
	if !ok2 || pDir2 != filepath.Join(tmp, PortableDirName) {
		t.Fatalf("unexpected portable detection with ddthub-data dir: ok=%v pDir=%q", ok2, pDir2)
	}

	m1 := MutexNameForDataDir(`C:\Users\Test\AppData\Roaming\ddt-hub`)
	m2 := MutexNameForDataDir(`c:\users\test\appdata\roaming\ddt-hub\`)
	m3 := MutexNameForDataDir(`D:\Games\DDTHub\ddthub-data`)
	if m1 != m2 {
		t.Fatalf("mutex names for equivalent paths differed: %q vs %q", m1, m2)
	}
	if m1 == m3 {
		t.Fatalf("mutex names for distinct data dirs collided: %q", m1)
	}
}

func TestValidatePE64ActiveXChecksArchitectureAndCOMExport(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("PE64 system DLL check runs on Windows")
	}
	winDir := os.Getenv("SystemRoot")
	if winDir == "" {
		t.Skip("SystemRoot unset")
	}
	ole32 := filepath.Join(winDir, "System32", "ole32.dll")
	if err := validatePE64ActiveX(ole32, 64*1024); err != nil {
		t.Fatalf("expected 64-bit ole32.dll (exports DllGetClassObject) to pass: %v", err)
	}

	kernel32 := filepath.Join(winDir, "System32", "kernel32.dll")
	if err := validatePE64ActiveX(kernel32, 64*1024); err == nil {
		t.Fatalf("expected kernel32.dll without DllGetClassObject to be rejected")
	}

	wowOle32 := filepath.Join(winDir, "SysWOW64", "ole32.dll")
	if _, err := os.Stat(wowOle32); err == nil {
		if err := validatePE64ActiveX(wowOle32, 64*1024); err == nil || !strings.Contains(err.Error(), "32 位") {
			t.Fatalf("expected 32-bit SysWOW64 dll to be rejected with 32-bit error, got %v", err)
		}
	}

	bogus := filepath.Join(t.TempDir(), "Flash64_19_0_0_162.ocx")
	if err := os.WriteFile(bogus, make([]byte, 32), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ValidateOCXFile(bogus); err == nil {
		t.Fatalf("expected undersized bogus ocx file to be rejected")
	}
}

func TestRuntimeSelectionPriorityAndSystemFallback(t *testing.T) {
	tmp := t.TempDir()
	winDir := os.Getenv("SystemRoot")
	if runtime.GOOS != "windows" || winDir == "" {
		t.Skip("uses Windows SystemRoot")
	}
	sysCand := OCXCandidate{
		ID:      "system:flash34",
		Source:  "system",
		Label:   "系统级 Flash 34.0.0.323（系统默认）",
		Path:    filepath.Join(winDir, "System32", "ole32.dll"), // any valid path for resolution test
		Version: "34.0.0.323",
	}

	// 1. No local OCX + system candidate -> auto falls back to system ActiveX
	stOSS := inspectWithOptions(tmp, false, []string{tmp}, false, []OCXCandidate{sysCand}, "")
	if !stOSS.OCXReady || stOSS.OCXSource != "system" || !stOSS.HasSystemOCX {
		t.Fatalf("expected system fallback ready in auto mode, got %+v", stOSS)
	}
	if stOSS.SelectedOCX != "auto" || stOSS.OCXPath != sysCand.Path {
		t.Fatalf("expected SelectedOCX='auto' and OCXPath=%q, got %+v", sysCand.Path, stOSS)
	}

	// 2. Local candidate + system candidate -> auto prefers local first, explicit selection chooses system
	localDir := filepath.Join(tmp, "runtime", "flash")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localOCX := filepath.Join(localDir, ExpectedOCXFileName)
	// Reuse a genuine PE64 DLL exporting DllGetClassObject (>= 2MB check using shell32.dll) so ValidateOCXFile passes
	shell32 := filepath.Join(winDir, "System32", "shell32.dll")
	shellBytes, err := os.ReadFile(shell32)
	if err != nil {
		t.Skipf("unable to read shell32.dll: %v", err)
	}
	if err := os.WriteFile(localOCX, shellBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	stAuto := inspectWithOptions(tmp, false, []string{tmp}, true, []OCXCandidate{sysCand}, "")
	if !stAuto.OCXReady || stAuto.OCXPath != localOCX || !stAuto.HasSystemOCX || !stAuto.HasBuiltinOCX {
		t.Fatalf("expected auto to prioritize local OCX while keeping system candidate available, got %+v", stAuto)
	}
	if len(stAuto.Candidates) != 2 {
		t.Fatalf("expected 2 candidates (local + system), got %d", len(stAuto.Candidates))
	}

	stPickedSys := inspectWithOptions(tmp, false, []string{tmp}, true, []OCXCandidate{sysCand}, sysCand.Path)
	if !stPickedSys.OCXReady || stPickedSys.OCXSource != "system" || stPickedSys.OCXPath != sysCand.Path || stPickedSys.SelectedOCX != sysCand.Path {
		t.Fatalf("expected explicit system OCX selection to win, got %+v", stPickedSys)
	}

	// 3. Stale/missing explicit selection cleanly falls back to auto
	stMissingSel := inspectWithOptions(tmp, false, []string{tmp}, true, []OCXCandidate{sysCand}, `C:\nonexistent\Flash64_missing.ocx`)
	if !stMissingSel.OCXReady || stMissingSel.SelectedOCX != "auto" || stMissingSel.OCXPath != localOCX {
		t.Fatalf("expected stale explicit path to fall back to auto top candidate, got %+v", stMissingSel)
	}
}

func TestManagedBuiltinRuntimePolicy(t *testing.T) {
	tmp := t.TempDir()
	winDir := os.Getenv("SystemRoot")
	if runtime.GOOS != "windows" || winDir == "" {
		t.Skip("uses Windows SystemRoot")
	}
	sysCand := OCXCandidate{
		ID:      "system:flash34",
		Source:  "system",
		Label:   "系统级 Flash 34.0.0.384（系统默认）",
		Path:    filepath.Join(winDir, "System32", "ole32.dll"),
		Version: "34.0.0.384",
	}

	// 1. Pro/managed-builtin edition in auto mode must NOT silently fall back to system Flash 34 when builtin 19 is missing.
	stMissing := inspectWithPolicy(tmp, false, []string{tmp}, false, true, []OCXCandidate{sysCand}, "")
	if stMissing.OCXReady || stMissing.OCXPath != "" || stMissing.OCXSource != "" {
		t.Fatalf("expected auto mode in managed-builtin edition not to fall back to system Flash, got %+v", stMissing)
	}
	if !stMissing.HasSystemOCX || stMissing.HasBuiltinOCX || len(stMissing.Candidates) != 1 || stMissing.SelectedOCX != "auto" {
		t.Fatalf("expected system Flash listed as candidate while builtin missing, got %+v", stMissing)
	}

	// 2. Explicit manual user selection of system Flash 34 MUST still be honored.
	stManualSys := inspectWithPolicy(tmp, false, []string{tmp}, false, true, []OCXCandidate{sysCand}, sysCand.Path)
	if !stManualSys.OCXReady || stManualSys.OCXSource != "system" || stManualSys.OCXPath != sysCand.Path || stManualSys.SelectedOCX != sysCand.Path {
		t.Fatalf("expected explicit manual system Flash selection to be respected, got %+v", stManualSys)
	}

	// 3. Even when a custom local OCX exists, auto mode stays strict on builtin 19 while manual selection of custom OCX works.
	localDir := filepath.Join(tmp, "runtime", "flash")
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	shellBytes, err := os.ReadFile(filepath.Join(winDir, "System32", "shell32.dll"))
	if err != nil {
		t.Skipf("unable to read shell32.dll: %v", err)
	}
	customOCX := filepath.Join(localDir, "Flash64_32_0_0_465.ocx")
	if err := os.WriteFile(customOCX, shellBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	stAutoCustomOnly := inspectWithPolicy(tmp, false, []string{tmp}, false, true, []OCXCandidate{sysCand}, "")
	if stAutoCustomOnly.OCXReady {
		t.Fatalf("expected managed-builtin auto mode not to auto-pick non-builtin local OCX, got %+v", stAutoCustomOnly)
	}
	stManualCustom := inspectWithPolicy(tmp, false, []string{tmp}, false, true, []OCXCandidate{sysCand}, customOCX)
	if !stManualCustom.OCXReady || stManualCustom.OCXPath != customOCX || stManualCustom.SelectedOCX != customOCX {
		t.Fatalf("expected explicit manual custom local OCX selection to work, got %+v", stManualCustom)
	}

	// 4. Once builtin 19 is present (even on a post-update lite EXE with bundled=false), auto mode selects it cleanly.
	builtinOCX := filepath.Join(localDir, ExpectedOCXFileName)
	if err := os.WriteFile(builtinOCX, shellBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	stAutoReady := inspectWithPolicy(tmp, false, []string{tmp}, false, true, []OCXCandidate{sysCand}, "")
	if !stAutoReady.OCXReady || !stAutoReady.HasBuiltinOCX || stAutoReady.OCXPath != builtinOCX || stAutoReady.SelectedOCX != "auto" {
		t.Fatalf("expected auto mode to select builtin 19 once present, got %+v", stAutoReady)
	}

	// 5. With builtin 19 present, an explicit manual switch to system Flash 34 is still respected,
	//    while a stale/deleted manual path safely falls back to builtin 19.
	stManualWithBuiltin := inspectWithPolicy(tmp, false, []string{tmp}, false, true, []OCXCandidate{sysCand}, sysCand.Path)
	if !stManualWithBuiltin.OCXReady || stManualWithBuiltin.OCXSource != "system" || !stManualWithBuiltin.HasBuiltinOCX {
		t.Fatalf("expected manual system Flash override respected even when builtin 19 exists, got %+v", stManualWithBuiltin)
	}
	stStaleManual := inspectWithPolicy(tmp, false, []string{tmp}, false, true, []OCXCandidate{sysCand}, `C:\nonexistent\deleted.ocx`)
	if !stStaleManual.OCXReady || stStaleManual.OCXPath != builtinOCX || stStaleManual.SelectedOCX != "auto" {
		t.Fatalf("expected stale manual selection to fall back to builtin 19, got %+v", stStaleManual)
	}
}
