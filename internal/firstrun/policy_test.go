package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	appruntime "ddt-hub/internal/runtime"
)

func TestShouldRunSetup(t *testing.T) {
	t.Run("brand new environment triggers setup", func(t *testing.T) {
		exeDir := t.TempDir()
		stdDir := filepath.Join(t.TempDir(), "ddt-hub")
		if !ShouldRunSetup(SetupCheckInput{ExeDir: exeDir, StandardDir: stdDir}) {
			t.Fatal("expected ShouldRunSetup=true for clean environment")
		}
	})

	t.Run("skip flags and env vars disable setup", func(t *testing.T) {
		exeDir := t.TempDir()
		stdDir := filepath.Join(t.TempDir(), "ddt-hub")
		if ShouldRunSetup(SetupCheckInput{SkipFlag: true, ExeDir: exeDir, StandardDir: stdDir}) {
			t.Fatal("SkipFlag should skip setup")
		}
		if ShouldRunSetup(SetupCheckInput{EnvDataDir: `D:\Custom`, ExeDir: exeDir, StandardDir: stdDir}) {
			t.Fatal("DDTHUB_DATA_DIR should skip setup")
		}
		if ShouldRunSetup(SetupCheckInput{EnvSkipSetup: "1", ExeDir: exeDir, StandardDir: stdDir}) {
			t.Fatal("DDTHUB_SKIP_SETUP=1 should skip setup")
		}
	})

	t.Run("portable directory or markers skip setup", func(t *testing.T) {
		for _, marker := range []string{"ddthub-data", ".portable", "ddthub.portable"} {
			exeDir := t.TempDir()
			stdDir := filepath.Join(t.TempDir(), "ddt-hub")
			p := filepath.Join(exeDir, marker)
			if marker == "ddthub-data" {
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.WriteFile(p, nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if ShouldRunSetup(SetupCheckInput{ExeDir: exeDir, StandardDir: stdDir}) {
				t.Fatalf("portable marker %q should skip setup", marker)
			}
		}
	})

	t.Run("existing standard store or data_dir pointer skips setup", func(t *testing.T) {
		for _, fname := range []string{"store.json", appruntime.DataDirPointerFileName} {
			exeDir := t.TempDir()
			stdDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(stdDir, fname), []byte("{corrupt-or-valid"), 0o644); err != nil {
				t.Fatal(err)
			}
			if ShouldRunSetup(SetupCheckInput{ExeDir: exeDir, StandardDir: stdDir}) {
				t.Fatalf("existing %q in standardDir should skip setup", fname)
			}
		}
	})
}

func TestChooseInstallDir(t *testing.T) {
	const gib = uint64(1 << 30)
	const mib = uint64(1 << 20)

	t.Run("prefers D when D has at least 1 GiB even if E is larger", func(t *testing.T) {
		got := ChooseInstallDir([]DriveCandidate{
			{Root: `C:\`, Letter: "C", FreeBytes: 80 * gib, IsSystem: true, Writable: true},
			{Root: `D:\`, Letter: "D", FreeBytes: 20 * gib, IsSystem: false, Writable: true},
			{Root: `E:\`, Letter: "E", FreeBytes: 500 * gib, IsSystem: false, Writable: true},
		}, `C:\Users\Alice\AppData\Local`, "DDTHub")
		if got.OnlySysDrive {
			t.Fatal("expected OnlySysDrive=false")
		}
		if !strings.EqualFold(got.TargetDir, `D:\DDTHub`) {
			t.Fatalf("got %q, want D:\\DDTHub", got.TargetDir)
		}
	})

	t.Run("picks largest writable non-system drive when D is tight", func(t *testing.T) {
		got := ChooseInstallDir([]DriveCandidate{
			{Root: `C:\`, Letter: "C", FreeBytes: 100 * gib, IsSystem: true, Writable: true},
			{Root: `D:\`, Letter: "D", FreeBytes: 400 * mib, IsSystem: false, Writable: true},
			{Root: `E:\`, Letter: "E", FreeBytes: 50 * gib, IsSystem: false, Writable: true},
			{Root: `F:\`, Letter: "F", FreeBytes: 900 * gib, IsSystem: false, Writable: false},
		}, `C:\Users\Alice\AppData\Local`, "OpenDDTHub")
		if got.OnlySysDrive {
			t.Fatal("expected OnlySysDrive=false")
		}
		if !strings.EqualFold(got.TargetDir, `E:\OpenDDTHub`) {
			t.Fatalf("got %q, want E:\\OpenDDTHub", got.TargetDir)
		}
	})

	t.Run("falls back to LocalAppData on single-C machines", func(t *testing.T) {
		got := ChooseInstallDir([]DriveCandidate{
			{Root: `C:\`, Letter: "C", FreeBytes: 120 * gib, IsSystem: true, Writable: true},
		}, `C:\Users\Alice\AppData\Local`, "DDTHub")
		if !got.OnlySysDrive {
			t.Fatal("expected OnlySysDrive=true")
		}
		want := filepath.Join(`C:\Users\Alice\AppData\Local`, "DDTHub")
		if !strings.EqualFold(got.TargetDir, want) {
			t.Fatalf("got %q, want %q", got.TargetDir, want)
		}
	})

	t.Run("skips non-system drives below 200 MiB floor", func(t *testing.T) {
		got := ChooseInstallDir([]DriveCandidate{
			{Root: `C:\`, Letter: "C", FreeBytes: 60 * gib, IsSystem: true, Writable: true},
			{Root: `D:\`, Letter: "D", FreeBytes: 150 * mib, IsSystem: false, Writable: true},
		}, `C:\Users\Alice\AppData\Local`, "DDTHub")
		if !got.OnlySysDrive {
			t.Fatal("expected OnlySysDrive=true when D: < 200 MiB")
		}
	})
}

func TestIsMessyLaunchDir(t *testing.T) {
	base := t.TempDir()
	known := KnownUserDirs{
		Desktop:   filepath.Join(base, "Desktop"),
		Downloads: filepath.Join(base, "Downloads"),
		Temp:      filepath.Join(base, "Temp"),
	}
	cases := []struct {
		dir      string
		want     bool
		contains string
	}{
		{known.Desktop, true, "桌面"},
		{filepath.Join(known.Downloads, "sub"), true, "下载"},
		{known.Temp, true, "临时"},
		{filepath.Join(base, "WeChat Files", "wxid_1", "FileStorage", "File"), true, "聊天"},
		{filepath.Join(base, "xwechat_files", "user"), true, "聊天"},
		{filepath.Join(base, "Tencent Files", "12345", "FileRecv"), true, "聊天"},
		{filepath.Join(base, "Games", "DDTHub"), false, ""},
	}
	for _, tc := range cases {
		got, label := IsMessyLaunchDir(tc.dir, known)
		if got != tc.want {
			t.Errorf("IsMessyLaunchDir(%q) = (%v, %q), want %v", tc.dir, got, label, tc.want)
		}
		if tc.contains != "" && !strings.Contains(label, tc.contains) {
			t.Errorf("IsMessyLaunchDir(%q) label=%q, want substring %q", tc.dir, label, tc.contains)
		}
	}
}

func TestNormalizeInstallTarget(t *testing.T) {
	t.Run("non-existent and empty directories kept directly", func(t *testing.T) {
		root := t.TempDir()
		nonExist := filepath.Join(root, "NewFolder")
		got, appended, err := NormalizeInstallTarget(nonExist, "DDTHub", "DDTHub.exe")
		if err != nil || appended || !appruntime.SamePath(got, nonExist) {
			t.Fatalf("non-existent: got=(%q,%v,%v)", got, appended, err)
		}

		empty := filepath.Join(root, "Empty")
		if err := os.MkdirAll(empty, 0o755); err != nil {
			t.Fatal(err)
		}
		got, appended, err = NormalizeInstallTarget(empty, "DDTHub", "DDTHub.exe")
		if err != nil || appended || !appruntime.SamePath(got, empty) {
			t.Fatalf("empty: got=(%q,%v,%v)", got, appended, err)
		}
	})

	t.Run("non-empty general directory auto-appends installDirName", func(t *testing.T) {
		games := filepath.Join(t.TempDir(), "Games")
		if err := os.MkdirAll(games, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(games, "other.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		got, appended, err := NormalizeInstallTarget(games, "OpenDDTHub", "OpenDDTHub.exe")
		want := filepath.Join(games, "OpenDDTHub")
		if err != nil || !appended || !appruntime.SamePath(got, want) {
			t.Fatalf("got=(%q,%v,%v), want=(%q,true,nil)", got, appended, err, want)
		}
	})

	t.Run("existing install directory does not double-nest", func(t *testing.T) {
		existing := filepath.Join(t.TempDir(), "DDTHub")
		if err := os.MkdirAll(filepath.Join(existing, PortableSubdirName), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(existing, PortableSubdirName, "store.json"), []byte(`{"version":4,"groups":[],"accounts":[]}`), 0o644); err != nil {
			t.Fatal(err)
		}
		got, appended, err := NormalizeInstallTarget(existing, "DDTHub", "DDTHub.exe")
		if err != nil || appended || !appruntime.SamePath(got, existing) {
			t.Fatalf("got=(%q,%v,%v), want=(%q,false,nil)", got, appended, err, existing)
		}
	})

	t.Run("non-empty dir with unrelated files rejected", func(t *testing.T) {
		bad := filepath.Join(t.TempDir(), "DDTHub")
		if err := os.MkdirAll(bad, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bad, "unrelated.doc"), []byte("hi"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := NormalizeInstallTarget(bad, "DDTHub", "DDTHub.exe"); err == nil {
			t.Fatal("expected error for non-empty dir containing unrelated files")
		}
	})
}

func TestInspectTargetReadOnlyExistingStoreAndExistingExe(t *testing.T) {
	base := t.TempDir()
	downloads := filepath.Join(base, "Downloads")
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatal(err)
	}
	selfExe := filepath.Join(downloads, "DDTHub (1).exe")
	if err := os.WriteFile(selfExe, []byte("exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	known := KnownUserDirs{Downloads: downloads}
	cfg := DefaultConfig()

	// 1. Brand-new target dir: InspectTarget MUST NOT create any directory on disk.
	freshTarget := filepath.Join(base, "FreshInstall", "DDTHub")
	insp := InspectTarget(ModeInstallHere, selfExe, freshTarget, cfg, known)
	if insp.Error != "" {
		t.Fatalf("unexpected error: %s", insp.Error)
	}
	if insp.InPlace || insp.HasExistingExe || !insp.Portable {
		t.Fatalf("expected InPlace=false HasExistingExe=false Portable=true; got %+v", insp)
	}
	if _, err := os.Stat(freshTarget); !os.IsNotExist(err) {
		t.Fatalf("InspectTarget must be strictly read-only, but created %s", freshTarget)
	}

	// 2. Existing valid store & existing executable in target dir.
	existingDir := filepath.Join(base, "ExistingDDTHub")
	if err := os.MkdirAll(filepath.Join(existingDir, PortableSubdirName), 0o755); err != nil {
		t.Fatal(err)
	}
	validStore := `{"version":4,"groups":[{"id":"g1"}],"accounts":[{"id":"a1"},{"id":"a2"}],"preferences":{}}`
	if err := os.WriteFile(filepath.Join(existingDir, PortableSubdirName, "store.json"), []byte(validStore), 0o644); err != nil {
		t.Fatal(err)
	}
	canonExe := filepath.Join(existingDir, "DDTHub.exe")
	if err := os.WriteFile(canonExe, []byte("installed-exe"), 0o644); err != nil {
		t.Fatal(err)
	}

	insp2 := InspectTarget(ModeInstallHere, selfExe, existingDir, cfg, known)
	if insp2.Error != "" {
		t.Fatalf("unexpected error on existing valid store: %s", insp2.Error)
	}
	if !insp2.HasExistingStore || insp2.ExistingAccounts != 2 || insp2.ExistingGroups != 1 || !insp2.HasExistingExe {
		t.Fatalf("expected HasExistingStore=true accounts=2 groups=1 HasExistingExe=true, got %+v", insp2)
	}

	// 3. ModeDataOnly portable in Downloads triggers non-blocking messy dir warning.
	insp3 := InspectTarget(ModeDataOnly, selfExe, filepath.Join(downloads, PortableSubdirName), cfg, known)
	if insp3.Error != "" {
		t.Fatalf("unexpected error: %s", insp3.Error)
	}
	if !insp3.Portable || insp3.MessyDirWarning == "" {
		t.Fatalf("expected Portable=true and non-empty MessyDirWarning, got %+v", insp3)
	}

	// 4. In-place detection requires BOTH same dir AND canonical filename.
	insp4 := InspectTarget(ModeInstallHere, canonExe, existingDir, cfg, known)
	if !insp4.InPlace || insp4.HasExistingExe {
		t.Fatalf("expected InPlace=true HasExistingExe=false for canonical exe in target dir, got %+v", insp4)
	}
	renamedExe := filepath.Join(existingDir, "DDTHub (1).exe")
	if err := os.WriteFile(renamedExe, []byte("exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	insp5 := InspectTarget(ModeInstallHere, renamedExe, existingDir, cfg, known)
	if insp5.InPlace || !insp5.HasExistingExe {
		t.Fatalf("expected InPlace=false HasExistingExe=true when filename is non-canonical, got %+v", insp5)
	}
}
