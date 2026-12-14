package firstrun

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	appruntime "ddt-hub/internal/runtime"
)

// Mode identifies how the user chose to initialize the application on first launch.
type Mode string

const (
	// ModeInstallHere copies/places the executable and its portable ddthub-data folder
	// together into a user-selected directory (typically on a non-system drive).
	ModeInstallHere Mode = "install"
	// ModeDataOnly leaves the current executable in place and configures only the data directory.
	ModeDataOnly Mode = "data"
)

// ExistingExeAction controls how ModeInstallHere handles a target directory that already
// contains a differently-hashed executable with the same canonical filename.
type ExistingExeAction int

const (
	// ExistingExeReject refuses silent overwrite and returns ErrTargetExeDiffers.
	ExistingExeReject ExistingExeAction = iota
	// ExistingExeLaunchOnly keeps the existing target executable untouched and launches it.
	ExistingExeLaunchOnly
	// ExistingExeOverwrite replaces the existing target executable after explicit user confirmation.
	ExistingExeOverwrite
)

// ErrTargetExeDiffers is returned when the destination already has an executable with a
// different SHA-256 and the caller has not explicitly chosen ExistingExeLaunchOnly or ExistingExeOverwrite.
var ErrTargetExeDiffers = errors.New("目标目录已存在不同版本的程序文件")

const (
	MinRequiredFreeBytes uint64 = 200 << 20 // 200 MiB hard floor
	RecommendedFreeBytes uint64 = 500 << 20 // 500 MiB soft recommendation
	PreferredDDriveBytes uint64 = 1 << 30   // 1 GiB threshold for preferring D:

	DefaultInstallDirName = "DDTHub"
	PortableSubdirName    = appruntime.PortableDirName
	FromSetupFlag         = "--from-setup"
)

// Config parameterizes edition-specific naming for the first-run setup flow.
type Config struct {
	AppName        string // Window header display name, e.g. "DDT Hub" or "Open DDT Hub"
	ExeFileName    string // Canonical target executable filename, e.g. "DDTHub.exe" or "OpenDDTHub.exe"
	ShortcutName   string // Base name for .lnk shortcuts
	Description    string // Shortcut tooltip description
	InstallDirName string // Default folder name, e.g. "DDTHub" or "OpenDDTHub"
	SkipSetup      bool   // True when CLI flags disable first-run setup
}

// DefaultConfig returns a neutral fallback configuration when fields are omitted.
func DefaultConfig() Config {
	return Config{
		AppName:        "DDT Hub",
		ExeFileName:    "DDTHub.exe",
		ShortcutName:   "DDT Hub",
		Description:    "DDT Hub 弹弹堂经典服工作台",
		InstallDirName: DefaultInstallDirName,
	}
}

func (c Config) normalized() Config {
	out := c
	def := DefaultConfig()
	if strings.TrimSpace(out.AppName) == "" {
		out.AppName = def.AppName
	}
	if strings.TrimSpace(out.ExeFileName) == "" {
		out.ExeFileName = def.ExeFileName
	}
	if strings.TrimSpace(out.ShortcutName) == "" {
		out.ShortcutName = def.ShortcutName
	}
	if strings.TrimSpace(out.Description) == "" {
		out.Description = out.AppName
	}
	if strings.TrimSpace(out.InstallDirName) == "" {
		out.InstallDirName = def.InstallDirName
	}
	return out
}

// SetupCheckInput captures all signals used to decide whether first-run setup should appear.
type SetupCheckInput struct {
	SkipFlag     bool
	EnvDataDir   string
	EnvSkipSetup string
	ExeDir       string
	StandardDir  string
}

// ShouldRunSetup reports whether this launch represents a brand-new installation with zero
// existing portable data, zero redirect pointer, and zero standard store.json.
// Existing users, portable copies, and explicitly configured invocations always skip setup.
func ShouldRunSetup(in SetupCheckInput) bool {
	if in.SkipFlag {
		return false
	}
	if strings.TrimSpace(in.EnvDataDir) != "" {
		return false
	}
	if strings.TrimSpace(in.EnvSkipSetup) == "1" {
		return false
	}
	if exeDir := strings.TrimSpace(in.ExeDir); exeDir != "" {
		if _, portable := appruntime.DetectPortableRoot(exeDir); portable {
			return false
		}
	}
	if stdDir := strings.TrimSpace(in.StandardDir); stdDir != "" {
		// Any existing pointer file (even if corrupt) belongs to EnsureDataDirReadyAtStartup.
		ptrPath := filepath.Join(stdDir, appruntime.DataDirPointerFileName)
		if _, err := os.Stat(ptrPath); err == nil || !os.IsNotExist(err) {
			return false
		}
		storePath := filepath.Join(stdDir, "store.json")
		if _, err := os.Stat(storePath); err == nil || !os.IsNotExist(err) {
			return false
		}
	}
	return true
}

// DriveCandidate describes a local fixed volume considered when picking a default install path.
type DriveCandidate struct {
	Root      string // e.g. "D:\\"
	Letter    string // e.g. "D"
	FreeBytes uint64
	IsSystem  bool
	Writable  bool
}

// InstallSuggestion holds the automatically recommended installation directory.
type InstallSuggestion struct {
	TargetDir    string
	OnlySysDrive bool
	FreeBytes    uint64
}

// ChooseInstallDir selects a sensible non-system drive (preferring D:\<dirName> when D: has >= 1 GiB)
// and falls back to <LocalAppData>\<dirName> on single-drive C: machines to avoid UAC/Program Files.
func ChooseInstallDir(drives []DriveCandidate, localAppData, installDirName string) InstallSuggestion {
	dirName := strings.TrimSpace(installDirName)
	if dirName == "" {
		dirName = DefaultInstallDirName
	}

	var nonSys []DriveCandidate
	var sysDrive *DriveCandidate
	for i := range drives {
		d := drives[i]
		d.Letter = strings.ToUpper(strings.TrimSpace(d.Letter))
		if d.Letter == "" && len(d.Root) > 0 {
			d.Letter = strings.ToUpper(d.Root[:1])
		}
		if d.IsSystem {
			cp := d
			sysDrive = &cp
			continue
		}
		if d.Writable && d.FreeBytes >= MinRequiredFreeBytes {
			nonSys = append(nonSys, d)
		}
	}

	if len(nonSys) > 0 {
		// Prefer D: when D: has >= 1 GiB free for predictable, intuitive defaults.
		for _, d := range nonSys {
			if d.Letter == "D" && d.FreeBytes >= PreferredDDriveBytes {
				return InstallSuggestion{
					TargetDir:    filepath.Join(d.Root, dirName),
					OnlySysDrive: false,
					FreeBytes:    d.FreeBytes,
				}
			}
		}

		sort.Slice(nonSys, func(i, j int) bool {
			if nonSys[i].FreeBytes != nonSys[j].FreeBytes {
				return nonSys[i].FreeBytes > nonSys[j].FreeBytes
			}
			return nonSys[i].Letter < nonSys[j].Letter
		})
		best := nonSys[0]
		return InstallSuggestion{
			TargetDir:    filepath.Join(best.Root, dirName),
			OnlySysDrive: false,
			FreeBytes:    best.FreeBytes,
		}
	}

	// Single-drive fallback: use LocalAppData\<dirName> (always writable without admin).
	var sysFree uint64
	if sysDrive != nil {
		sysFree = sysDrive.FreeBytes
	}
	if la := strings.TrimSpace(localAppData); la != "" {
		return InstallSuggestion{
			TargetDir:    filepath.Join(filepath.Clean(la), dirName),
			OnlySysDrive: true,
			FreeBytes:    sysFree,
		}
	}
	if sysDrive != nil && sysDrive.Root != "" {
		return InstallSuggestion{
			TargetDir:    filepath.Join(sysDrive.Root, dirName),
			OnlySysDrive: true,
			FreeBytes:    sysDrive.FreeBytes,
		}
	}
	return InstallSuggestion{
		TargetDir:    filepath.Join("C:\\", dirName),
		OnlySysDrive: true,
	}
}

// KnownUserDirs carries resolved Windows shell folders used for heuristics and shortcuts.
type KnownUserDirs struct {
	Desktop      string
	Downloads    string
	Programs     string // Per-user Start Menu Programs folder
	LocalAppData string
	Temp         string
}

// IsMessyLaunchDir reports whether exeDir sits in Desktop, Downloads, Temp, or a messenger receive folder
// where creating a sibling ddthub-data directory is likely to clutter or risk accidental cleanup.
func IsMessyLaunchDir(exeDir string, known KnownUserDirs) (bool, string) {
	clean := appruntime.CleanAbsPath(exeDir)
	if clean == "" {
		return false, ""
	}
	checks := []struct {
		dir   string
		label string
	}{
		{known.Desktop, "桌面"},
		{known.Downloads, "下载文件夹"},
		{known.Temp, "系统临时文件夹"},
	}
	for _, c := range checks {
		root := appruntime.CleanAbsPath(c.dir)
		if root == "" {
			continue
		}
		if appruntime.SamePath(clean, root) || appruntime.IsSubPath(root, clean) {
			return true, c.label
		}
	}

	lowSlash := strings.ToLower(filepath.ToSlash(clean))
	for _, seg := range strings.Split(lowSlash, "/") {
		switch seg {
		case "wechat files", "xwechat_files", "tencent files", "wxwork":
			return true, "聊天软件文件目录"
		}
	}
	return false, ""
}

// looksLikeInstallDir reports whether dir already appears to be an installation folder for this app.
func looksLikeInstallDir(dir, exeFileName string) bool {
	if appruntime.HasStoreFile(filepath.Join(dir, PortableSubdirName)) {
		return true
	}
	probes := []string{PortableSubdirName, ".portable", "ddthub.portable"}
	if exe := strings.TrimSpace(exeFileName); exe != "" {
		probes = append(probes, exe)
	}
	for _, probe := range probes {
		if _, err := os.Stat(filepath.Join(dir, probe)); err == nil {
			return true
		}
	}
	return false
}

// NormalizeInstallTarget normalizes a user-chosen installation directory so that drive roots
// and non-empty general folders (like D:\Games) safely append \<installDirName> without double-nesting.
func NormalizeInstallTarget(rawSelected, installDirName, exeFileName string) (target string, autoAppended bool, err error) {
	dirName := strings.TrimSpace(installDirName)
	if dirName == "" {
		dirName = DefaultInstallDirName
	}
	raw := strings.TrimSpace(rawSelected)
	if raw == "" {
		return "", false, errors.New("请选择安放文件夹")
	}
	abs, absErr := filepath.Abs(raw)
	if absErr != nil {
		return "", false, fmt.Errorf("目标路径无效: %w", absErr)
	}
	abs = filepath.Clean(abs)

	validateAppendedChild := func(cand string) (string, bool, error) {
		if looksLikeInstallDir(cand, exeFileName) {
			return cand, true, nil
		}
		cInfo, cErr := os.Lstat(cand)
		if cErr != nil {
			if os.IsNotExist(cErr) {
				return cand, true, nil
			}
			return "", false, fmt.Errorf("无法访问目标子目录: %w", cErr)
		}
		if appruntime.IsReparsePointPath(cand) || cInfo.Mode()&os.ModeSymlink != 0 {
			return "", false, errors.New("目标子目录不支持符号链接或目录联接（NTFS Junction）")
		}
		if !cInfo.IsDir() {
			return "", false, fmt.Errorf("自动补齐的子路径已被同名文件占用：%s", cand)
		}
		cEnts, rdErr := os.ReadDir(cand)
		if rdErr != nil {
			return "", false, fmt.Errorf("无法读取目标子目录: %w", rdErr)
		}
		if len(cEnts) == 0 {
			return cand, true, nil
		}
		return "", false, fmt.Errorf("目标子目录 %s 已包含其他文件，请新建空白文件夹后再选择", cand)
	}

	if appruntime.IsDriveRoot(abs) {
		return validateAppendedChild(filepath.Join(abs, dirName))
	}
	if looksLikeInstallDir(abs, exeFileName) {
		if appruntime.IsReparsePointPath(abs) {
			return "", false, errors.New("目标目录不支持符号链接或目录联接（NTFS Junction）")
		}
		return abs, false, nil
	}

	info, statErr := os.Lstat(abs)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return abs, false, nil
		}
		return "", false, fmt.Errorf("无法访问目标路径: %w", statErr)
	}
	if appruntime.IsReparsePointPath(abs) || info.Mode()&os.ModeSymlink != 0 {
		return "", false, errors.New("目标目录不支持符号链接或目录联接（NTFS Junction）")
	}
	if !info.IsDir() {
		return "", false, errors.New("目标路径必须是文件夹，不能是文件")
	}
	entries, rdErr := os.ReadDir(abs)
	if rdErr != nil {
		return "", false, fmt.Errorf("无法读取目标目录: %w", rdErr)
	}
	if len(entries) == 0 {
		return abs, false, nil
	}
	if strings.EqualFold(filepath.Base(abs), dirName) {
		return "", false, errors.New("所选目录已包含其他文件，请新建空白文件夹或另选位置")
	}
	return validateAppendedChild(filepath.Join(abs, dirName))
}

// TargetInspection is a read-only preview of a candidate setup selection.
// It never creates directories or writes probe files on disk.
type TargetInspection struct {
	Mode             Mode
	SelectedDir      string
	TargetDir        string // Install mode: app directory; DataOnly mode: data directory
	DataDir          string // Final active data directory
	TargetExe        string // Final executable path
	AutoAppended     bool
	InPlace          bool // Install mode where target dir == current exe dir & filename matches
	HasExistingExe   bool // Install mode where target already has a file at TargetExe (and !InPlace)
	Portable         bool
	FreeBytes        uint64
	LowSpaceWarn     bool
	HasExistingStore bool
	ExistingAccounts int
	ExistingGroups   int
	MessyDirWarning  string
	Error            string
}

// InspectTarget performs read-only validation of the user's selected mode and path.
func InspectTarget(mode Mode, selfExe, rawSelected string, cfg Config, known KnownUserDirs) TargetInspection {
	cfg = cfg.normalized()
	selfExe = appruntime.CleanAbsPath(selfExe)
	exeDir := filepath.Dir(selfExe)
	portableDir := filepath.Join(exeDir, PortableSubdirName)

	out := TargetInspection{
		Mode:        mode,
		SelectedDir: strings.TrimSpace(rawSelected),
	}

	var checkRoot string
	switch mode {
	case ModeInstallHere:
		targetDir, appended, err := NormalizeInstallTarget(rawSelected, cfg.InstallDirName, cfg.ExeFileName)
		if err != nil {
			out.Error = err.Error()
			return out
		}
		out.TargetDir = targetDir
		out.AutoAppended = appended
		out.DataDir = filepath.Join(targetDir, PortableSubdirName)
		out.TargetExe = filepath.Join(targetDir, cfg.ExeFileName)
		out.Portable = true
		checkRoot = targetDir

		if selfExe != "" {
			physSelfDir, err1 := appruntime.ResolvePhysicalPath(exeDir)
			physTargetDir, err2 := appruntime.ResolvePhysicalPath(targetDir)
			if err1 != nil {
				physSelfDir = exeDir
			}
			if err2 != nil {
				physTargetDir = targetDir
			}
			if appruntime.SamePath(physSelfDir, physTargetDir) && strings.EqualFold(filepath.Base(selfExe), cfg.ExeFileName) {
				out.InPlace = true
			}
		}
		if !out.InPlace {
			if info, err := os.Stat(out.TargetExe); err == nil && info.Mode().IsRegular() {
				out.HasExistingExe = true
			}
		}

	case ModeDataOnly:
		raw := strings.TrimSpace(rawSelected)
		if raw == "" {
			raw = portableDir
		}
		abs, absErr := filepath.Abs(raw)
		if absErr != nil {
			out.Error = fmt.Sprintf("数据目录路径无效：%v", absErr)
			return out
		}
		abs = filepath.Clean(abs)
		out.TargetExe = selfExe

		// Picking either <exeDir> or <exeDir>\ddthub-data activates sibling portable mode cleanly.
		if exeDir != "" && (appruntime.SamePath(abs, portableDir) || appruntime.SamePath(abs, exeDir)) {
			out.TargetDir = portableDir
			out.DataDir = portableDir
			out.Portable = true
			out.AutoAppended = appruntime.SamePath(abs, exeDir)
			if messy, label := IsMessyLaunchDir(exeDir, known); messy {
				out.MessyDirWarning = fmt.Sprintf("当前程序位于%s，直接在此运行会生成数据文件夹，建议优先使用“安放到指定文件夹”", label)
			}
		} else {
			target, appended, normErr := appruntime.NormalizeCustomDataDirTarget(abs)
			if normErr != nil {
				out.Error = normErr.Error()
				return out
			}
			if exeDir != "" && (appruntime.SamePath(target, portableDir) || appruntime.IsSubPath(portableDir, target)) {
				out.TargetDir = portableDir
				out.DataDir = portableDir
				out.Portable = true
			} else {
				out.TargetDir = target
				out.DataDir = target
				out.AutoAppended = appended
				out.Portable = false
			}
		}
		checkRoot = out.DataDir

	default:
		out.Error = "未知的启动模式"
		return out
	}

	if appruntime.IsProtectedSystemPath(checkRoot) {
		if mode == ModeInstallHere {
			out.Error = "不能安放到受保护的 Windows 系统目录（如 Program Files / Windows），请另选目录"
		} else {
			out.Error = "不能将数据目录放在受保护的 Windows 系统目录中，请另选目录"
		}
		return out
	}
	if appruntime.HasReparseComponent(checkRoot) || appruntime.HasReparseComponent(out.DataDir) {
		out.Error = "目标路径包含符号链接或目录联接（NTFS Junction），请另选真实文件夹"
		return out
	}

	free, freeErr := appruntime.DiskFreeBytes(checkRoot)
	if freeErr != nil {
		out.Error = fmt.Sprintf("无法访问目标磁盘或上级目录：%v", freeErr)
		return out
	}
	out.FreeBytes = free
	if free < MinRequiredFreeBytes {
		out.Error = fmt.Sprintf("目标磁盘可用空间不足（至少需要 %s，当前剩余 %s）",
			appruntime.FormatHumanBytes(int64(MinRequiredFreeBytes)),
			appruntime.FormatHumanBytes(int64(free)),
		)
		return out
	}
	if free < RecommendedFreeBytes {
		out.LowSpaceWarn = true
	}

	if appruntime.HasStoreFile(out.DataDir) {
		summary, _, valErr := appruntime.ValidateStoreFile(filepath.Join(out.DataDir, "store.json"))
		if valErr != nil {
			out.Error = fmt.Sprintf("所选目录中的既有账号配置 store.json 损坏或无效：%v", valErr)
			return out
		}
		out.HasExistingStore = true
		out.ExistingAccounts = summary.AccountCount
		out.ExistingGroups = summary.GroupCount
	}
	return out
}

// InstallRequest describes the concrete parameters passed to ExecuteInstall.
type InstallRequest struct {
	Mode                Mode
	SelfExe             string
	TargetDir           string
	CreateDesktopLnk    bool
	CreateStartMenuLnk  bool
	ExistingExeAction   ExistingExeAction
	Config              Config
	KnownDirsOverride   *KnownUserDirs // Optional test override
	StandardDirOverride string         // Optional test override
	SkipLaunch          bool           // Optional test override
}

// InstallResult reports the completed outcome of ExecuteInstall.
type InstallResult struct {
	Mode               Mode
	ActiveDataDir      string
	Portable           bool
	DeferPointerCommit bool // True when ModeDataOnly chose a custom dir whose data_dir.json should be committed after OpenStore succeeds
	TargetDir          string
	TargetExe          string
	LaunchedNewProc    bool
	ReusedExistingExe  bool
	ShortcutErrors     []string
}

// RunOutcome summarizes what main() should do after MaybeRun returns.
type RunOutcome int

const (
	OutcomeSkipped         RunOutcome = iota // Not a first-run launch; continue normal startup
	OutcomeContinue                          // First-run completed in current process; continue with ActiveDataDir
	OutcomeLaunchedNewProc                   // Installed to another folder and spawned it; exit 0
	OutcomeCancelled                         // User cancelled setup; exit 0 with zero disk writes
	OutcomeAlreadyOpen                       // Another setup dialog is already visible; exit 0
)

// RunResult is returned by MaybeRun to cmd/ddthub/main.go.
type RunResult struct {
	Outcome            RunOutcome
	ActiveDataDir      string
	Portable           bool
	DeferPointerCommit bool
}
