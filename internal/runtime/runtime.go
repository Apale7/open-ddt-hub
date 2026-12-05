package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	ExpectedOCXFileName = "Flash64_19_0_0_162.ocx"
	ExpectedOCXSHA256   = "fe228f6e53ea364a3a225104c4ff8831b23370f1b95cdb9e4023d87ae2d64aab"
	PortableDirName     = "ddthub-data"
)

// Status describes discovered local runtime binaries & active storage mode.
type Status struct {
	OCXReady     bool   `json:"ocx_ready"`
	OCXPath      string `json:"ocx_path,omitempty"`
	DataDir      string `json:"data_dir"`
	Portable     bool   `json:"portable"`
	BundledOCX   bool   `json:"bundled_ocx"`
	OCXExpectDir string `json:"ocx_expect_dir"`
}

func executableDir() string {
	if exe, err := os.Executable(); err == nil && exe != "" {
		if abs, err := filepath.Abs(filepath.Dir(exe)); err == nil {
			return abs
		}
		return filepath.Dir(exe)
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return "."
}

// DetectPortableRoot checks whether exeDir opts into Portable Mode via:
//   - an existing `ddthub-data` subdirectory, OR
//   - a `.portable` or `ddthub.portable` marker file next to the executable.
func DetectPortableRoot(exeDir string) (portableDir string, ok bool) {
	if strings.TrimSpace(exeDir) == "" {
		return "", false
	}
	pDir := filepath.Join(exeDir, PortableDirName)
	if info, err := os.Stat(pDir); err == nil && info.IsDir() {
		return pDir, true
	}
	for _, marker := range []string{".portable", "ddthub.portable"} {
		if _, err := os.Stat(filepath.Join(exeDir, marker)); err == nil {
			return pDir, true
		}
	}
	return "", false
}

// ResolveDataDir returns the active root data directory and whether Portable Mode is active.
func ResolveDataDir() (dataDir string, portable bool) {
	exeDir := executableDir()
	if pDir, ok := DetectPortableRoot(exeDir); ok {
		return pDir, true
	}
	if appData, err := os.UserConfigDir(); err == nil && strings.TrimSpace(appData) != "" {
		return filepath.Join(appData, "ddt-hub"), false
	}
	return filepath.Join(exeDir, PortableDirName), true
}

func DefaultDataDir() string {
	dir, _ := ResolveDataDir()
	return dir
}

func IsPortableMode() bool {
	_, portable := ResolveDataDir()
	return portable
}

// MutexNameForDataDir derives a deterministic per-DataDir single-instance Win32 mutex name
// so separate portable installations do not collide, while duplicate launches on the same
// data directory reliably activate the existing window.
func MutexNameForDataDir(dataDir string) string {
	clean := strings.TrimSpace(dataDir)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	norm := strings.ToLower(filepath.Clean(clean))
	sum := sha256.Sum256([]byte(norm))
	return "Local\\DDTHubMainShellMutex_" + hex.EncodeToString(sum[:6])
}

func candidateRoots(dataDir string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(p string) {
		if p == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		key := strings.ToLower(abs)
		if !seen[key] {
			seen[key] = true
			out = append(out, abs)
		}
	}

	// Prefer the active DataDir first (works cleanly for both %AppData% and Portable Mode)
	add(dataDir)
	exeDir := executableDir()
	add(exeDir)
	add(filepath.Dir(exeDir)) // Local dev fallback when running bin\ddthub.exe
	if cwd, err := os.Getwd(); err == nil {
		add(cwd)
	}
	return out
}

func isValidOCXFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() < 10*1024*1024 {
		return false
	}
	return true
}

func verifyFileSHA256(path, wantHexLower string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, wantHexLower) {
		return fmt.Errorf("SHA-256 校验不匹配: got %s, want %s", got, wantHexLower)
	}
	return nil
}

// Inspect checks availability of the local 64-bit Flash OCX binary.
func Inspect() Status {
	dataDir, portable := ResolveDataDir()
	roots := candidateRoots(dataDir)
	st := Status{
		DataDir:      dataDir,
		Portable:     portable,
		BundledOCX:   hasBundledOCX(),
		OCXExpectDir: filepath.Join(dataDir, "runtime", "flash"),
	}

	for _, root := range roots {
		p := filepath.Join(root, "runtime", "flash", ExpectedOCXFileName)
		if isValidOCXFile(p) {
			st.OCXReady = true
			st.OCXPath = p
			break
		}
	}

	return st
}

// EnsureRuntime inspects local OCX availability and refreshes active runtime status.
func EnsureRuntime() Status {
	st := Inspect()
	if st.OCXReady {
		return st
	}
	return ensureBundledRuntime(st)
}

// ImportOCX copies a user-selected Flash64_19_0_0_162.ocx into <DataDir>\runtime\flash.
func ImportOCX(srcPath string) (string, error) {
	info, err := os.Stat(srcPath)
	if err != nil {
		return "", fmt.Errorf("无法读取文件: %w", err)
	}
	if info.IsDir() || info.Size() < 10*1024*1024 {
		return "", fmt.Errorf("所选文件不是有效的 64 位 Flash OCX")
	}
	dstDir := filepath.Join(DefaultDataDir(), "runtime", "flash")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return "", err
	}
	dstPath := filepath.Join(dstDir, ExpectedOCXFileName)
	if strings.EqualFold(filepath.Clean(srcPath), filepath.Clean(dstPath)) {
		return dstPath, nil
	}
	tmpPath := fmt.Sprintf("%s.import.%d", dstPath, os.Getpid())
	in, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer in.Close()
	out, err := os.Create(tmpPath)
	if err != nil {
		return "", err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(tmpPath)
		return "", closeErr
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(dstPath)
		if err2 := os.Rename(tmpPath, dstPath); err2 != nil {
			_ = os.Remove(tmpPath)
			return "", err2
		}
	}
	return dstPath, nil
}
