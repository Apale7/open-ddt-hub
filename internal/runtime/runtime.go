package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

var (
	pinnedDataDirMu       sync.RWMutex
	pinnedDataDir         string
	pinnedDataDirPortable bool
)

// SetActiveDataDir pins the startup-resolved data directory for the lifetime of this process
// (and exports DDTHUB_DATA_DIR to worker/live-canvas child processes) so runtime, store, logs,
// and child workers never diverge by re-reading data_dir.json independently.
func SetActiveDataDir(dir string, portable bool) {
	clean := cleanAbsPath(dir)
	pinnedDataDirMu.Lock()
	pinnedDataDir = clean
	pinnedDataDirPortable = portable
	pinnedDataDirMu.Unlock()
	if clean != "" {
		_ = os.Setenv("DDTHUB_DATA_DIR", clean)
		if portable {
			_ = os.Setenv("DDTHUB_DATA_DIR_PORTABLE", "1")
		} else {
			_ = os.Setenv("DDTHUB_DATA_DIR_PORTABLE", "0")
		}
	}
}

const (
	ExpectedOCXFileName = "Flash64_19_0_0_162.ocx"
	ExpectedOCXSHA256   = "fe228f6e53ea364a3a225104c4ff8831b23370f1b95cdb9e4023d87ae2d64aab"
	PortableDirName     = "ddthub-data"
)

// OCXCandidate describes a discovered 64-bit Flash ActiveX runtime binary (local or system).
type OCXCandidate struct {
	ID      string `json:"id"`
	Source  string `json:"source"` // "builtin" | "imported" | "system"
	Label   string `json:"label"`
	Path    string `json:"path"`
	Version string `json:"version,omitempty"`
}

// Status describes discovered local & system Flash ActiveX binaries and active selection state.
type Status struct {
	OCXReady      bool           `json:"ocx_ready"`
	OCXPath       string         `json:"ocx_path,omitempty"`
	OCXSource     string         `json:"ocx_source,omitempty"`
	OCXVersion    string         `json:"ocx_version,omitempty"`
	SelectedOCX   string         `json:"selected_ocx"`
	Candidates    []OCXCandidate `json:"candidates"`
	HasSystemOCX    bool           `json:"has_system_ocx"`
	HasBuiltinOCX   bool           `json:"has_builtin_ocx"`
	DataDir         string         `json:"data_dir"`
	DataDirMode     string         `json:"data_dir_mode,omitempty"` // "standard" | "custom" | "portable"
	DataDirCustom   bool           `json:"data_dir_custom,omitempty"`
	DefaultDataDir  string         `json:"default_data_dir,omitempty"`
	PortableDataDir string         `json:"portable_data_dir,omitempty"`
	Portable        bool           `json:"portable"`
	BundledOCX      bool           `json:"bundled_ocx"`
	OCXExpectDir    string         `json:"ocx_expect_dir"`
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

// ActiveDataDirDetail returns the DataDirResolution pinned for this running process (via
// SetActiveDataDir or DDTHUB_DATA_DIR), falling back to ResolveDataDirDetail() only if unpinned.
// Use this for Runtime status display and OCX scanning so runtime never diverges from the store.
func ActiveDataDirDetail() DataDirResolution {
	res := ResolveDataDirDetail()
	activeDir, activePort := ResolveDataDir()
	if activeDir == "" || samePath(activeDir, res.DataDir) {
		return res
	}
	res.DataDir = activeDir
	res.Portable = activePort
	switch {
	case activePort || samePath(activeDir, res.PortableDir):
		res.Mode = DataDirModePortable
		res.Portable = true
		res.Custom = false
		res.CustomTarget = ""
	case samePath(activeDir, res.DefaultDir):
		res.Mode = DataDirModeStandard
		res.Portable = false
		res.Custom = false
		res.CustomTarget = ""
	default:
		res.Mode = DataDirModeCustom
		res.Portable = false
		res.Custom = true
		res.CustomTarget = activeDir
	}
	return res
}

// ResolveDataDir returns the active root data directory and whether Portable Mode is active.
func ResolveDataDir() (dataDir string, portable bool) {
	pinnedDataDirMu.RLock()
	pDir, pPort := pinnedDataDir, pinnedDataDirPortable
	pinnedDataDirMu.RUnlock()
	if pDir != "" {
		return pDir, pPort
	}
	if envDir := strings.TrimSpace(os.Getenv("DDTHUB_DATA_DIR")); envDir != "" {
		return cleanAbsPath(envDir), os.Getenv("DDTHUB_DATA_DIR_PORTABLE") == "1"
	}
	res := ResolveDataDirDetail()
	return res.DataDir, res.Portable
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
// from the resolved physical directory path so NTFS Junctions / symlinks pointing to the same
// physical directory share the exact same lock.
func MutexNameForDataDir(dataDir string) string {
	clean := strings.TrimSpace(dataDir)
	if phys, err := resolvePhysicalPath(clean); err == nil && phys != "" {
		clean = phys
	} else if abs, err := filepath.Abs(clean); err == nil {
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

// Inspect checks availability of local and system 64-bit Flash ActiveX runtimes using automatic priority.
func Inspect() Status {
	return InspectWithPreference("")
}

// InspectWithPreference scans local and system 64-bit Flash ActiveX runtimes and resolves selectedOCX.
// Explicit user selections are always honored when present; in automatic mode ("auto" / ""),
// managed-builtin editions exclusively select the built-in 19.0.0.162 runtime rather than silently
// falling back to system Flash, whereas non-managed editions prefer local imports then system Flash.
func InspectWithPreference(selectedOCX string) Status {
	res := ActiveDataDirDetail()
	roots := candidateRoots(res.DataDir)
	st := inspectWithPolicy(res.DataDir, res.Portable, roots, hasBundledOCX(), managedBuiltinRuntime(), discoverSystemOCXCandidates(), selectedOCX)
	st.DataDirMode = res.Mode
	st.DataDirCustom = res.Custom
	st.DefaultDataDir = res.DefaultDir
	st.PortableDataDir = res.PortableDir
	return st
}

func inspectWithOptions(
	dataDir string,
	portable bool,
	roots []string,
	bundled bool,
	sysCandidates []OCXCandidate,
	selectedOCX string,
) Status {
	return inspectWithPolicy(dataDir, portable, roots, bundled, false, sysCandidates, selectedOCX)
}

func inspectWithPolicy(
	dataDir string,
	portable bool,
	roots []string,
	bundled bool,
	managedBuiltin bool,
	sysCandidates []OCXCandidate,
	selectedOCX string,
) Status {
	st := Status{
		SelectedOCX:  "auto",
		Candidates:   make([]OCXCandidate, 0, 4),
		DataDir:      dataDir,
		Portable:     portable,
		BundledOCX:   bundled,
		OCXExpectDir: filepath.Join(dataDir, "runtime", "flash"),
	}

	seen := make(map[string]bool)
	localCandidates := discoverLocalOCXCandidates(roots, bundled || managedBuiltin, seen, ValidateOCXFile)
	for _, c := range localCandidates {
		if isBuiltinOCXCandidate(c) {
			st.HasBuiltinOCX = true
		}
		st.Candidates = append(st.Candidates, c)
	}
	for _, sc := range sysCandidates {
		norm := filepath.Clean(sc.Path)
		key := strings.ToLower(norm)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		sc.Path = norm
		if sc.ID == "" {
			sc.ID = "system:" + key
		}
		sc.Source = "system"
		st.HasSystemOCX = true
		st.Candidates = append(st.Candidates, sc)
	}

	sel := strings.TrimSpace(selectedOCX)
	if sel != "" && !strings.EqualFold(sel, "auto") {
		selNorm := strings.ToLower(filepath.Clean(sel))
		for _, c := range st.Candidates {
			if strings.ToLower(filepath.Clean(c.Path)) == selNorm {
				st.OCXReady = true
				st.OCXPath = c.Path
				st.OCXSource = c.Source
				st.OCXVersion = c.Version
				st.SelectedOCX = c.Path
				return st
			}
		}
	}

	if managedBuiltin {
		for _, c := range st.Candidates {
			if isBuiltinOCXCandidate(c) {
				st.OCXReady = true
				st.OCXPath = c.Path
				st.OCXSource = c.Source
				st.OCXVersion = c.Version
				return st
			}
		}
		return st
	}

	if len(st.Candidates) > 0 {
		top := st.Candidates[0]
		st.OCXReady = true
		st.OCXPath = top.Path
		st.OCXSource = top.Source
		st.OCXVersion = top.Version
	}
	return st
}

func isBuiltinOCXCandidate(c OCXCandidate) bool {
	return c.Source == "builtin" || strings.EqualFold(filepath.Base(c.Path), ExpectedOCXFileName)
}

func discoverLocalOCXCandidates(roots []string, bundled bool, seen map[string]bool, validator func(string) error) []OCXCandidate {
	type localItem struct {
		path      string
		ver       string
		isExpect  bool
		isDefault bool
	}
	var items []localItem
	for _, root := range roots {
		flashDir := filepath.Join(root, "runtime", "flash")
		entries, err := os.ReadDir(flashDir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(strings.ToLower(ent.Name()), ".ocx") {
				continue
			}
			p := filepath.Clean(filepath.Join(flashDir, ent.Name()))
			key := strings.ToLower(p)
			if seen[key] {
				continue
			}
			if validator != nil && validator(p) != nil {
				continue
			}
			seen[key] = true
			isExpectName := strings.EqualFold(ent.Name(), ExpectedOCXFileName)
			isExpectedHash := isExpectName && verifyFileSHA256(p, ExpectedOCXSHA256) == nil
			ver := readOCXVersion(p)
			if ver == "" && isExpectedHash {
				ver = "19.0.0.162"
			}
			items = append(items, localItem{
				path:      p,
				ver:       ver,
				isExpect:  isExpectedHash,
				isDefault: isExpectName,
			})
		}
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].isExpect != items[j].isExpect {
			return items[i].isExpect
		}
		if items[i].isDefault != items[j].isDefault {
			return items[i].isDefault
		}
		if c := compareVersionQuad(items[i].ver, items[j].ver); c != 0 {
			return c > 0
		}
		return strings.ToLower(items[i].path) < strings.ToLower(items[j].path)
	})

	out := make([]OCXCandidate, 0, len(items))
	for _, it := range items {
		source := "imported"
		verLabel := it.ver
		if verLabel == "" {
			verLabel = filepath.Base(it.path)
		} else {
			verLabel = "Flash " + verLabel
		}
		var label string
		switch {
		case bundled && it.isExpect:
			source = "builtin"
			label = fmt.Sprintf("内置纯净版（%s）", verLabel)
		case it.isExpect:
			label = fmt.Sprintf("推荐独立版（%s）", verLabel)
		default:
			label = fmt.Sprintf("本地导入版（%s · %s）", verLabel, filepath.Base(it.path))
		}
		out = append(out, OCXCandidate{
			ID:      source + ":" + strings.ToLower(it.path),
			Source:  source,
			Label:   label,
			Path:    it.path,
			Version: it.ver,
		})
	}
	return out
}

// EnsureRuntime inspects local and system OCX availability using automatic priority.
func EnsureRuntime() Status {
	return EnsureRuntimeWithPreference("")
}

// EnsureRuntimeWithPreference ensures any bundled runtime is extracted, then scans and resolves selectedOCX.
func EnsureRuntimeWithPreference(selectedOCX string) Status {
	dataDir, _ := ResolveDataDir()
	ensureBundledRuntimeToDir(dataDir)
	return InspectWithPreference(selectedOCX)
}

// ImportOCX validates a user-selected 64-bit Flash ActiveX binary and copies it into <DataDir>\runtime\flash.
func ImportOCX(srcPath string) (string, error) {
	if err := ValidateOCXFile(srcPath); err != nil {
		return "", err
	}
	dstDir := filepath.Join(DefaultDataDir(), "runtime", "flash")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return "", err
	}

	baseName := strings.TrimSpace(filepath.Base(srcPath))
	if !strings.HasSuffix(strings.ToLower(baseName), ".ocx") {
		baseName = ExpectedOCXFileName
	}
	if fileSHA, err := computeFileSHA256(srcPath); err == nil && strings.EqualFold(fileSHA, ExpectedOCXSHA256) {
		baseName = ExpectedOCXFileName
	}
	dstPath := filepath.Join(dstDir, baseName)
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

func computeFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
