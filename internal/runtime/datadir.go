package runtime

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	storeValidatorMu      sync.RWMutex
	storeContentValidator func(raw []byte) error
)

// RegisterStoreValidator allows internal/account to register its real read-only storeFile decoder
// without introducing a package import cycle.
func RegisterStoreValidator(fn func(raw []byte) error) {
	storeValidatorMu.Lock()
	storeContentValidator = fn
	storeValidatorMu.Unlock()
}

func currentStoreValidator() func(raw []byte) error {
	storeValidatorMu.RLock()
	fn := storeContentValidator
	storeValidatorMu.RUnlock()
	return fn
}

const (
	DataDirPointerFileName = "data_dir.json"
	PostMigrationFileName  = "post_migration.json"
	DefaultAppDirName      = "ddt-hub"

	DataDirModeStandard = "standard"
	DataDirModeCustom   = "custom"
	DataDirModePortable = "portable"

	DataDirActionMigrate     = "migrate"
	DataDirActionUseExisting = "use_existing"

	PostMigrationKindCleanupBackup    = "cleanup_backup"
	PostMigrationKindCleanupPartial   = "cleanup_partial"
	PostMigrationKindMigratedClean    = "migrated_clean"
	PostMigrationKindSwitchedExisting = "switched_existing"

	PointerStateAbsent     = "absent"
	PointerStateValid      = "valid"
	PointerStateInvalid    = "invalid"
	PointerStateUnreadable = "unreadable"

	maxStoreValidationBytes = 64 << 20 // 64 MiB safety limit
	maxSupportedStoreVer    = 4
)

// DataDirPointer is persisted in <DefaultStandardDataDir>/data_dir.json (~200 bytes)
// when the user relocates DDT Hub's data directory away from C:\%AppData%\ddt-hub.
type DataDirPointer struct {
	Version   int    `json:"version"`
	DataDir   string `json:"data_dir"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// DataDirResolution describes the active data directory and how it was resolved.
type DataDirResolution struct {
	DataDir      string `json:"data_dir"`
	Mode         string `json:"mode"` // "standard" | "custom" | "portable"
	Portable     bool   `json:"portable"`
	Custom       bool   `json:"custom"`
	DefaultDir   string `json:"default_dir"`
	PortableDir  string `json:"portable_dir"`
	PointerPath  string `json:"pointer_path"`
	PointerState string `json:"pointer_state,omitempty"`
	PointerError string `json:"pointer_error,omitempty"`
	CustomTarget string `json:"custom_target,omitempty"`
}

// ExistingStoreSummary summarizes a validated store.json found in a chosen target folder.
type ExistingStoreSummary struct {
	AccountCount int `json:"account_count"`
	GroupCount   int `json:"group_count"`
	TeamCount    int `json:"team_count"`
}

// DataDirInspection is returned to the GUI before executing a directory change / migration.
type DataDirInspection struct {
	CurrentDir          string                `json:"current_dir"`
	CurrentMode         string                `json:"current_mode"`
	SelectedDir         string                `json:"selected_dir"`
	TargetDir           string                `json:"target_dir"`
	TargetMode          string                `json:"target_mode"` // "custom" | "portable" | "standard"
	AutoAppended        bool                  `json:"auto_appended"`
	SameVolume          bool                  `json:"same_volume"`
	SourceBytes         int64                 `json:"source_bytes"`
	TargetFreeBytes     uint64                `json:"target_free_bytes"`
	HasExistingData     bool                  `json:"has_existing_data"`
	ExistingValid       bool                  `json:"existing_valid"`
	ExistingError       string                `json:"existing_error,omitempty"`
	ExistingStoreSHA256 string                `json:"existing_store_sha256,omitempty"`
	ExistingSummary     *ExistingStoreSummary `json:"existing_summary,omitempty"`
	CanMigrate          bool                  `json:"can_migrate"`
	CanOverwriteMigrate bool                  `json:"can_overwrite_migrate"`
	CanUseExisting      bool                  `json:"can_use_existing"`
	SpaceError          string                `json:"space_error,omitempty"`
	Error               string                `json:"error,omitempty"`
	ActiveSessionCount  int                   `json:"active_session_count,omitempty"`
}

// DataDirMigrationOptions configures the out-of-process `--migrate-data` bootstrapper
// as well as unit-testable in-process execution.
type DataDirMigrationOptions struct {
	FromDir                string
	ToDir                  string
	TargetMode             string // "custom" | "portable" | "standard"
	Action                 string // "migrate" | "use_existing"
	TargetExe              string
	WaitPID                int
	Relaunch               bool
	KeepOld                bool
	ExpectedExistingSHA256 string // binds target store.json identity confirmed by user; "" means expect no store.json unless AllowOverwriteExisting
	AllowOverwriteExisting bool
	ExeDir                 string // optional override for testing
	StandardDir            string // optional override for testing
	PointerPath            string // optional override for testing
}

// MigrationEntry tracks a single copied file for verified, manifest-scoped cleanup.
type MigrationEntry struct {
	RelPath         string
	TopName         string
	Size            int64
	ModTimeUnixNano int64
	SHA256          string
	Critical        bool
	Copied          bool
	Verified        bool
}

// DataDirMigrationResult reports migration metrics.
type DataDirMigrationResult struct {
	FromDir                 string
	ToDir                   string
	TargetMode              string
	Action                  string
	CopiedFiles             int
	CopiedBytes             int64
	SkippedVolatile         int
	CleanedOld              bool
	RewroteOCXPath          bool
	ReplacedTargetBackupDir string
}

// PostMigrationRecord is persisted inside <NewDataDir>/post_migration.json immediately after a
// migration/switch commits so the next normal boot can guide the user to safely clean up old data.
type PostMigrationRecord struct {
	Version              int    `json:"version"`
	MigratedAt           string `json:"migrated_at"`
	Action               string `json:"action"` // "migrate" | "use_existing"
	TargetMode           string `json:"target_mode"`
	FromDir              string `json:"from_dir"`
	OriginalFromDir      string `json:"original_from_dir,omitempty"`
	ToDir                string `json:"to_dir"`
	FromWasPortable      bool   `json:"from_was_portable,omitempty"`
	KeepOld              bool   `json:"keep_old,omitempty"`
	CleanedOld           bool   `json:"cleaned_old,omitempty"`
	SourceStoreSHA256    string `json:"source_store_sha256,omitempty"`
	ReplacedTargetBackup string `json:"replaced_target_backup,omitempty"`
	BannerDismissed      bool   `json:"banner_dismissed,omitempty"`
}

// PostMigrationStatus is the live, disk-verified view exposed to the GUI after normal startup.
type PostMigrationStatus struct {
	Kind                string `json:"kind"` // "cleanup_backup" | "cleanup_partial" | "migrated_clean" | "switched_existing"
	MigratedAt          string `json:"migrated_at,omitempty"`
	FromDir             string `json:"from_dir"`
	OriginalFromDir     string `json:"original_from_dir,omitempty"`
	ToDir               string `json:"to_dir"`
	FromWasPortable     bool   `json:"from_was_portable,omitempty"`
	FromHoldsPointer    bool   `json:"from_holds_pointer,omitempty"`
	CanCleanup          bool   `json:"can_cleanup"`
	ReclaimableBytes    int64  `json:"reclaimable_bytes"`
	HasReplacedBackup   bool   `json:"has_replaced_backup,omitempty"`
	ReplacedBackupDir   string `json:"replaced_backup_dir,omitempty"`
	ReplacedBackupBytes int64  `json:"replaced_backup_bytes,omitempty"`
	BannerDismissed     bool   `json:"banner_dismissed,omitempty"`
}

// OldDataDirCleanupResult reports the outcome of a post-startup safe cleanup of the previous data dir.
type OldDataDirCleanupResult struct {
	FromDir               string   `json:"from_dir"`
	RemovedFiles          int      `json:"removed_files"`
	FreedBytes            int64    `json:"freed_bytes"`
	RemovedEmptyRoot      bool     `json:"removed_empty_root,omitempty"`
	CleanedReplacedBackup bool     `json:"cleaned_replaced_backup,omitempty"`
	AllCleaned            bool     `json:"all_cleaned"`
	RemainingItems        []string `json:"remaining_items,omitempty"`
	RemainingBytes        int64    `json:"remaining_bytes,omitempty"`
	PointerPreserved      bool     `json:"pointer_preserved,omitempty"`
	SourceStoreModified   bool     `json:"source_store_modified,omitempty"`
}

// DefaultStandardDataDir returns the default OS user config directory (<AppData>\ddt-hub).
func DefaultStandardDataDir() string {
	if appData, err := os.UserConfigDir(); err == nil && strings.TrimSpace(appData) != "" {
		return filepath.Clean(filepath.Join(appData, DefaultAppDirName))
	}
	return filepath.Clean(filepath.Join(executableDir(), PortableDirName))
}

// DataDirPointerPath returns the canonical location of the tiny (~200 B) redirect pointer file.
func DataDirPointerPath() string {
	return filepath.Join(DefaultStandardDataDir(), DataDirPointerFileName)
}

// ResolveDataDirDetail resolves the active data root with precedence:
//  1. Portable mode next to the executable (ddthub-data/ or .portable / ddthub.portable)
//  2. Custom redirect pointer (<DefaultStandardDataDir>/data_dir.json)
//  3. Default standard directory (<DefaultStandardDataDir>)
func ResolveDataDirDetail() DataDirResolution {
	return resolveDataDirDetail(executableDir(), DefaultStandardDataDir())
}

func resolveDataDirDetail(exeDir, standardDir string) DataDirResolution {
	exeDir = cleanAbsPath(exeDir)
	standardDir = cleanAbsPath(standardDir)
	portableDir := filepath.Join(exeDir, PortableDirName)
	pointerPath := filepath.Join(standardDir, DataDirPointerFileName)

	res := DataDirResolution{
		DataDir:      standardDir,
		Mode:         DataDirModeStandard,
		DefaultDir:   standardDir,
		PortableDir:  portableDir,
		PointerPath:  pointerPath,
		PointerState: PointerStateAbsent,
	}

	if pDir, ok := DetectPortableRoot(exeDir); ok {
		res.DataDir = cleanAbsPath(pDir)
		res.Mode = DataDirModePortable
		res.Portable = true
		return res
	}

	ptr, pState, pErr := readDataDirPointerDetail(pointerPath)
	res.PointerState = pState
	if pErr != nil {
		res.PointerError = pErr.Error()
	}
	if pState == PointerStateValid {
		target := cleanAbsPath(ptr.DataDir)
		if target != "" && !samePath(target, standardDir) {
			res.DataDir = target
			res.Mode = DataDirModeCustom
			res.Custom = true
			res.CustomTarget = target
			return res
		}
	}

	if standardDir == "" {
		res.DataDir = portableDir
		res.Mode = DataDirModePortable
		res.Portable = true
	}
	return res
}

func readDataDirPointerDetail(pointerPath string) (DataDirPointer, string, error) {
	if strings.TrimSpace(pointerPath) == "" {
		return DataDirPointer{}, PointerStateAbsent, nil
	}
	raw, err := os.ReadFile(pointerPath)
	if err != nil {
		if os.IsNotExist(err) {
			return DataDirPointer{}, PointerStateAbsent, nil
		}
		return DataDirPointer{}, PointerStateUnreadable, err
	}
	if len(raw) == 0 || len(raw) > 16*1024 {
		return DataDirPointer{}, PointerStateInvalid, errors.New("定位文件大小异常或为空")
	}
	var ptr DataDirPointer
	if err := json.Unmarshal(raw, &ptr); err != nil {
		return DataDirPointer{}, PointerStateInvalid, fmt.Errorf("定位文件 JSON 损坏: %w", err)
	}
	dir := strings.TrimSpace(ptr.DataDir)
	if dir == "" || !filepath.IsAbs(dir) {
		return DataDirPointer{}, PointerStateInvalid, errors.New("定位文件中的 data_dir 不是有效绝对路径")
	}
	ptr.DataDir = filepath.Clean(dir)
	return ptr, PointerStateValid, nil
}

// ReadDataDirPointer parses the redirect pointer file if present and valid.
func ReadDataDirPointer(pointerPath string) (DataDirPointer, bool) {
	ptr, state, _ := readDataDirPointerDetail(pointerPath)
	return ptr, state == PointerStateValid
}

// WriteDataDirPointer atomically writes the tiny redirect pointer file (~200 bytes).
func WriteDataDirPointer(pointerPath, targetDir string) error {
	targetDir = cleanAbsPath(targetDir)
	if targetDir == "" || !filepath.IsAbs(targetDir) {
		return errors.New("目标数据目录必须为有效的绝对路径")
	}
	if err := os.MkdirAll(filepath.Dir(pointerPath), 0o755); err != nil {
		return fmt.Errorf("创建指针目录失败: %w", err)
	}
	payload := DataDirPointer{
		Version:   1,
		DataDir:   targetDir,
		UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := fmt.Sprintf("%s.tmp.%d.%s", pointerPath, os.Getpid(), randomHexString(4))
	if err := writeSyncedFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("写入目录指针临时文件失败: %w", err)
	}
	if err := atomicReplaceFile(tmp, pointerPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("提交目录指针失败: %w", err)
	}
	return nil
}

// RemoveDataDirPointer removes the redirect pointer file if present.
func RemoveDataDirPointer(pointerPath string) error {
	if strings.TrimSpace(pointerPath) == "" {
		return nil
	}
	if err := os.Remove(pointerPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// CheckMigrationTargetWritable verifies that dir can be created and written to for migration.
func CheckMigrationTargetWritable(dir string) error {
	dir = cleanAbsPath(dir)
	if dir == "" || !filepath.IsAbs(dir) {
		return errors.New("路径无效")
	}
	if info, err := os.Lstat(dir); err == nil {
		if isReparsePointPath(dir) || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("目标目录不支持符号链接或目录联接（NTFS Junction）")
		}
		if !info.IsDir() {
			return fmt.Errorf("目标路径不是文件夹: %s", dir)
		}
		return probeDirWritable(dir)
	}
	anc, err := nearestExistingDir(dir)
	if err != nil {
		return err
	}
	return probeDirWritable(anc)
}

// ValidateExistingCustomDataDir strictly verifies a redirected custom data directory at cold startup.
// Unlike CheckMigrationTargetWritable, a missing target directory is treated as lost/disconnected
// rather than silently allowing OpenStore to recreate an empty store.
func ValidateExistingCustomDataDir(dir string) error {
	dir = cleanAbsPath(dir)
	if dir == "" || !filepath.IsAbs(dir) {
		return errors.New("数据目录路径无效")
	}
	info, err := os.Stat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("自定义数据目录不存在（可能磁盘已移除或目录已改名）: %s", dir)
		}
		return fmt.Errorf("无法访问数据目录: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("数据目录路径不是文件夹: %s", dir)
	}
	if err := probeDirWritable(dir); err != nil {
		return fmt.Errorf("数据目录不可写: %w", err)
	}
	storeFile := filepath.Join(dir, "store.json")
	if _, statErr := os.Stat(storeFile); statErr != nil {
		if os.IsNotExist(statErr) {
			return fmt.Errorf("未在目录中找到账号配置文件 store.json（可能目录已被清空、移动或盘符已被其他磁盘占用）: %s", dir)
		}
		return fmt.Errorf("无法检查账号配置文件: %w", statErr)
	}
	if _, _, valErr := ValidateStoreFile(storeFile); valErr != nil {
		return fmt.Errorf("账号配置文件损坏或格式无效: %w", valErr)
	}
	return nil
}

// ValidateStoreFile performs a strict read-only validation of a DDT Hub store.json file
// without ever modifying, initializing, or migrating it on disk.
func ValidateStoreFile(path string) (ExistingStoreSummary, string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return ExistingStoreSummary{}, "", err
	}
	if info.IsDir() || !info.Mode().IsRegular() {
		return ExistingStoreSummary{}, "", errors.New("store.json 不是普通文件")
	}
	if info.Size() > maxStoreValidationBytes {
		return ExistingStoreSummary{}, "", errors.New("store.json 文件大小异常")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ExistingStoreSummary{}, "", err
	}
	sumBytes := sha256.Sum256(raw)
	digest := hex.EncodeToString(sumBytes[:])
	if len(raw) <= 2 {
		return ExistingStoreSummary{}, digest, errors.New("store.json 文件为空或内容不完整")
	}

	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return ExistingStoreSummary{}, digest, fmt.Errorf("JSON 格式损坏: %w", err)
	}
	if root == nil {
		return ExistingStoreSummary{}, digest, errors.New("JSON 顶层不能为空值")
	}

	recognized := false
	var summary ExistingStoreSummary

	vRaw, hasVer := root["version"]
	if !hasVer {
		return ExistingStoreSummary{}, digest, errors.New("缺少 DDT Hub 配置版本字段 (version)")
	}
	var ver int
	if err := json.Unmarshal(vRaw, &ver); err != nil || ver < 1 || ver > maxSupportedStoreVer {
		return ExistingStoreSummary{}, digest, fmt.Errorf("version 字段无效或超出支持范围 (1..%d)", maxSupportedStoreVer)
	}
	checkObjectSlice := func(field string, rawVal json.RawMessage) (int, error) {
		if strings.TrimSpace(string(rawVal)) == "null" {
			return 0, fmt.Errorf("%s 字段不能为 null", field)
		}
		var elems []map[string]json.RawMessage
		if err := json.Unmarshal(rawVal, &elems); err != nil || elems == nil {
			return 0, fmt.Errorf("%s 字段不是合法对象列表", field)
		}
		for _, el := range elems {
			if el == nil {
				return 0, fmt.Errorf("%s 字段包含空元素", field)
			}
		}
		return len(elems), nil
	}
	if gRaw, ok := root["groups"]; ok {
		n, gErr := checkObjectSlice("groups", gRaw)
		if gErr != nil {
			return ExistingStoreSummary{}, digest, gErr
		}
		summary.GroupCount = n
		recognized = true
	}
	if aRaw, ok := root["accounts"]; ok {
		n, aErr := checkObjectSlice("accounts", aRaw)
		if aErr != nil {
			return ExistingStoreSummary{}, digest, aErr
		}
		summary.AccountCount = n
		recognized = true
	}
	if tRaw, ok := root["teams"]; ok {
		n, tErr := checkObjectSlice("teams", tRaw)
		if tErr != nil {
			return ExistingStoreSummary{}, digest, tErr
		}
		summary.TeamCount = n
	}
	if cRaw, ok := root["credentials"]; ok {
		if _, cErr := checkObjectSlice("credentials", cRaw); cErr != nil {
			return ExistingStoreSummary{}, digest, cErr
		}
	}
	if pRaw, ok := root["preferences"]; ok {
		if strings.TrimSpace(string(pRaw)) == "null" {
			return ExistingStoreSummary{}, digest, errors.New("preferences 字段不能为 null")
		}
		var prefs map[string]json.RawMessage
		if err := json.Unmarshal(pRaw, &prefs); err != nil || prefs == nil {
			return ExistingStoreSummary{}, digest, errors.New("preferences 字段不是合法对象")
		}
		recognized = true
	}

	if !recognized {
		return ExistingStoreSummary{}, digest, errors.New("该 store.json 不是有效的 DDT Hub 账号配置文件")
	}
	if fn := currentStoreValidator(); fn != nil {
		if err := fn(raw); err != nil {
			return ExistingStoreSummary{}, digest, err
		}
	}
	return summary, digest, nil
}

// NormalizeCustomDataDirTarget prevents polluting drive roots or overwriting unrelated user files:
//   - If selectedDir already contains store.json, keep it directly.
//   - If selectedDir does not exist or is completely empty, keep it directly.
//   - If selectedDir is a drive root or a non-empty folder without store.json:
//   - If it is already named ddt-hub/ddthub-data, reject (avoid replacing unknown user files!).
//   - Otherwise append "ddt-hub", and verify that child subdir does not already hold unrelated non-store files.
func NormalizeCustomDataDirTarget(selectedDir string) (target string, autoAppended bool, err error) {
	raw := strings.TrimSpace(selectedDir)
	if raw == "" {
		return "", false, errors.New("请选择目标目录")
	}
	abs, absErr := filepath.Abs(raw)
	if absErr != nil {
		return "", false, fmt.Errorf("目标路径无效: %w", absErr)
	}
	abs = filepath.Clean(abs)

	validateAppendedChild := func(cand string) (string, bool, error) {
		if hasStoreFile(cand) {
			return cand, true, nil
		}
		cInfo, cErr := os.Lstat(cand)
		if cErr != nil {
			if os.IsNotExist(cErr) {
				return cand, true, nil
			}
			return "", false, fmt.Errorf("无法访问目标子目录: %w", cErr)
		}
		if isReparsePointPath(cand) || cInfo.Mode()&os.ModeSymlink != 0 {
			return "", false, errors.New("目标子目录不支持符号链接或目录联接（NTFS Junction）")
		}
		if !cInfo.IsDir() {
			return "", false, fmt.Errorf("自动追加的子路径已被同名文件占用：%s", cand)
		}
		cEnts, rdErr := os.ReadDir(cand)
		if rdErr != nil {
			return "", false, fmt.Errorf("无法读取目标子目录: %w", rdErr)
		}
		if len(cEnts) == 0 {
			return cand, true, nil
		}
		return "", false, fmt.Errorf("目标子目录 %s 已包含非本程序文件且缺少 store.json，请新建空白文件夹后再选择", cand)
	}

	if isDriveRoot(abs) {
		return validateAppendedChild(filepath.Join(abs, DefaultAppDirName))
	}
	if hasStoreFile(abs) {
		return abs, false, nil
	}
	info, statErr := os.Lstat(abs)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return abs, false, nil
		}
		return "", false, fmt.Errorf("无法访问目标路径: %w", statErr)
	}
	if isReparsePointPath(abs) || info.Mode()&os.ModeSymlink != 0 {
		return "", false, errors.New("目标目录不支持符号链接或目录联接（NTFS Junction）")
	}
	if !info.IsDir() {
		return "", false, errors.New("目标路径必须是文件夹，不能是文件")
	}
	entries, readErr := os.ReadDir(abs)
	if readErr != nil {
		return "", false, fmt.Errorf("无法读取目标目录: %w", readErr)
	}
	if len(entries) == 0 {
		return abs, false, nil
	}
	base := strings.ToLower(filepath.Base(abs))
	if base == DefaultAppDirName || base == PortableDirName {
		return "", false, errors.New("所选目录中已包含其他文件且未找到账号配置 store.json，为避免影响原有文件，请新建空白文件夹后重新选择")
	}
	return validateAppendedChild(filepath.Join(abs, DefaultAppDirName))
}

// InspectDataDirChange validates a requested data directory change and computes sizes & conflicts.
func InspectDataDirChange(currentDir, rawTarget, targetMode string) DataDirInspection {
	return inspectDataDirChangeWithRoots(currentDir, rawTarget, targetMode, executableDir(), DefaultStandardDataDir())
}

func inspectDataDirChangeWithRoots(currentDir, rawTarget, targetMode, exeDir, standardDir string) DataDirInspection {
	res := resolveDataDirDetail(exeDir, standardDir)
	if strings.TrimSpace(currentDir) == "" {
		currentDir = res.DataDir
	}
	currentDir = cleanAbsPath(currentDir)
	standardDir = cleanAbsPath(standardDir)
	portableDir := cleanAbsPath(filepath.Join(exeDir, PortableDirName))

	mode := strings.ToLower(strings.TrimSpace(targetMode))
	if mode == "" {
		mode = DataDirModeCustom
	}

	out := DataDirInspection{
		CurrentDir:  currentDir,
		CurrentMode: res.Mode,
		SelectedDir: strings.TrimSpace(rawTarget),
		TargetMode:  mode,
	}

	var target string
	var autoAppended bool
	switch mode {
	case DataDirModeStandard, "default":
		out.TargetMode = DataDirModeStandard
		target = standardDir
	case DataDirModePortable:
		out.TargetMode = DataDirModePortable
		target = portableDir
	case DataDirModeCustom:
		var err error
		target, autoAppended, err = NormalizeCustomDataDirTarget(rawTarget)
		if err != nil {
			out.Error = err.Error()
			return out
		}
		if samePath(target, standardDir) {
			out.TargetMode = DataDirModeStandard
		} else if samePath(target, portableDir) {
			out.TargetMode = DataDirModePortable
		}
	default:
		out.Error = "不支持的目录模式"
		return out
	}

	out.TargetDir = target
	out.AutoAppended = autoAppended

	if err := validatePhysicalDirectoryPair(currentDir, target, out.TargetMode, portableDir); err != nil {
		out.Error = err.Error()
		return out
	}
	if isProtectedSystemPath(target) {
		out.Error = "不能将数据目录放在受系统保护的 Windows 目录中，建议选择其他盘符或用户文件夹"
		return out
	}
	if err := CheckMigrationTargetWritable(target); err != nil {
		out.Error = fmt.Sprintf("目标目录不可写或无法访问：%v", err)
		return out
	}

	physCur, _ := resolvePhysicalPath(currentDir)
	physTgt, _ := resolvePhysicalPath(target)
	if physCur == "" {
		physCur = currentDir
	}
	if physTgt == "" {
		physTgt = target
	}
	out.SameVolume = isSameVolume(physCur, physTgt)
	out.SourceBytes = measureManagedDataDirBytes(currentDir)

	if hasStoreFile(target) {
		out.HasExistingData = true
		summary, digest, valErr := ValidateStoreFile(filepath.Join(target, "store.json"))
		out.ExistingStoreSHA256 = digest
		if valErr == nil {
			out.ExistingValid = true
			out.ExistingSummary = &summary
			out.CanUseExisting = true
		} else {
			out.ExistingValid = false
			out.ExistingError = valErr.Error()
		}
	}

	out.CanOverwriteMigrate = true
	if free, err := diskFreeBytes(target); err == nil {
		out.TargetFreeBytes = free
		needBytes := requiredFreeBytesForMigration(out.SourceBytes)
		if out.SourceBytes > 0 && free < needBytes {
			out.CanOverwriteMigrate = false
			out.SpaceError = fmt.Sprintf(
				"目标磁盘可用空间不足以完整迁移（需要约 %s，当前仅剩余 %s）",
				formatHumanBytes(int64(needBytes)),
				formatHumanBytes(int64(free)),
			)
		}
	}

	if !out.CanOverwriteMigrate && !out.CanUseExisting {
		out.Error = out.SpaceError
		return out
	}

	out.CanMigrate = true
	return out
}

func requiredFreeBytesForMigration(sourceBytes int64) uint64 {
	if sourceBytes <= 0 {
		return 0
	}
	return uint64(sourceBytes) + uint64(sourceBytes)/5 + 50*1024*1024
}

func validatePhysicalDirectoryPair(fromDir, toDir, targetMode, portableDir string) error {
	if isReparsePointPath(fromDir) {
		return errors.New("当前数据目录是符号链接或目录联接，为防止误删请先手动还原为真实文件夹")
	}
	if isReparsePointPath(toDir) {
		return errors.New("目标目录不支持符号链接或目录联接（NTFS Junction）")
	}
	physFrom, err := resolvePhysicalPath(fromDir)
	if err != nil {
		return fmt.Errorf("无法解析当前目录真实路径: %w", err)
	}
	physTo, err := resolvePhysicalPath(toDir)
	if err != nil {
		return fmt.Errorf("无法解析目标目录真实路径: %w", err)
	}
	if samePath(physFrom, physTo) {
		return errors.New("目标目录与当前数据目录实际指向同一位置，无需迁移")
	}
	if isSubPath(physFrom, physTo) || isSubPath(physTo, physFrom) {
		return errors.New("目标目录与当前数据目录在磁盘上存在父子包含关系，请另选独立文件夹")
	}
	if targetMode == DataDirModeCustom && strings.TrimSpace(portableDir) != "" {
		physPort, pErr := resolvePhysicalPath(portableDir)
		if pErr == nil && (samePath(physPort, physTo) || isSubPath(physPort, physTo)) {
			return errors.New("不能将自定义目录设置在程序同级便携目录（ddthub-data）内部")
		}
	}
	// Reject if target path has an existing reparse point component inside an existing managed subtree.
	if hasReparseComponentUnder(fromDir, toDir) {
		return errors.New("目标路径包含不受支持的目录联接或符号链接")
	}
	return nil
}

type managedEntryKind int

const (
	managedNone managedEntryKind = iota
	managedCritical
	managedVolatile
	managedTransientDeleteOnly
)

func classifyManagedTopEntry(name string) managedEntryKind {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" || low == DataDirPointerFileName || strings.HasPrefix(low, DataDirPointerFileName+".") {
		return managedNone
	}
	if low == PostMigrationFileName || strings.HasPrefix(low, PostMigrationFileName+".") ||
		low == "plugin_api.json" || strings.HasPrefix(low, "plugin_api.json.") {
		return managedTransientDeleteOnly
	}
	switch low {
	case "store.json", "store.json.bak", "themes", "backups", "runtime", "channel_profiles", ".vault.key":
		return managedCritical
	case "cache", "logs",
		"webview2", "webview2-recovery", "webview2-software",
		"webview2-safe", "webview2-safe-recovery", "webview2-safe-software":
		return managedVolatile
	}
	if k := extraProManagedEntryKind(low); k != managedNone {
		return k
	}
	if k := extraStreamerManagedEntryKind(low); k != managedNone {
		return k
	}
	return managedNone
}

// Channel profiles hold cookies and local storage. Only omit known browser
// locks and rebuildable cache directories, keeping all other files critical.
func skipMigrationEntry(topName, rel string, critical bool) bool {
	if !critical {
		return shouldSkipVolatileRel(topName, rel)
	}
	if !strings.EqualFold(topName, "channel_profiles") {
		return false
	}
	switch strings.ToLower(filepath.Base(rel)) {
	case "lock", "lockfile", "singletonlock", "singletonsocket", "singletoncookie",
		"crashpad", "cache", "code cache", "gpucache", "shadercache", "grshadercache":
		return strings.Contains(strings.ToLower(filepath.ToSlash(rel)), "/ebwebview/")
	}
	return false
}

// shouldSkipVolatileRel skips only transient lock/crashpad files inside volatile cache directories.
// Critical user/account directories (backups, themes, etc.) NEVER skip .lock or any regular files.
func shouldSkipVolatileRel(topName, relPath string) bool {
	topLow := strings.ToLower(topName)
	relSlashLow := strings.ToLower(filepath.ToSlash(relPath))
	base := strings.ToLower(filepath.Base(relPath))

	if strings.HasSuffix(base, ".lock") || base == "lockfile" ||
		base == "singletonlock" || base == "singletonsocket" || base == "singletoncookie" {
		return true
	}
	if extraProShouldSkipCopyRel(topLow, relSlashLow) {
		return true
	}
	if topLow == "webview2" || strings.HasPrefix(topLow, "webview2-") {
		if strings.Contains(relSlashLow, "/crashpad/") || strings.HasSuffix(relSlashLow, "/crashpad") {
			return true
		}
	}
	return false
}

// verifyTargetStorePrecondition enforces strict target store identity & overwrite authorization.
// Called BOTH at migration startup AND again immediately before committing staging -> toDir.
func verifyTargetStorePrecondition(toDir, action, expectedSHA string, allowOverwrite bool) error {
	targetHasStore := hasStoreFile(toDir)
	var targetDigest string
	var valErr error
	if targetHasStore {
		_, targetDigest, valErr = ValidateStoreFile(filepath.Join(toDir, "store.json"))
	}
	switch action {
	case DataDirActionUseExisting:
		if !targetHasStore {
			return errors.New("目标目录中未找到有效的 store.json，无法直接切换")
		}
		if valErr != nil {
			return fmt.Errorf("目标目录中的 store.json 无效，无法切换: %w", valErr)
		}
		if strings.TrimSpace(expectedSHA) != "" && !strings.EqualFold(expectedSHA, targetDigest) {
			return errors.New("目标目录中的配置在确认后发生了变化，已取消切换")
		}
		return nil
	case DataDirActionMigrate:
		if targetHasStore {
			if !allowOverwrite {
				return errors.New("目标目录中存在已有账号配置且未获得覆盖授权，为防止误覆盖已中止迁移")
			}
			if strings.TrimSpace(expectedSHA) == "" {
				return errors.New("目标目录中出现了新账号配置（确认时不存在），请重新检查后再迁移")
			}
			if !strings.EqualFold(expectedSHA, targetDigest) {
				return errors.New("目标目录中的已有配置在确认后发生了变化，为避免误覆盖已中止迁移")
			}
			return nil
		}
		if strings.TrimSpace(expectedSHA) != "" {
			return errors.New("目标目录中原先存在的配置已消失，请重新检查后再迁移")
		}
		return nil
	default:
		return fmt.Errorf("未知迁移操作: %s", action)
	}
}

// ExecuteDataDirMigration performs an atomic-ordered, staging-backed data directory migration or switch:
//  1. Verifies physical directory separation (blocking NTFS junctions / symlinks / nesting) and source store integrity.
//  2. Copies managed files into a sibling staging directory (never pre-activating ddthub-data or mutating toDir).
//  3. Verifies staged store.json SHA-256 & read-only schema, rewrites old-dir flash_ocx_path, and re-checks both source & target preconditions.
//  4. Commits staging -> toDir without ever touching unrelated user files in toDir (preserving backups on rollback failure).
//  5. Commits pointer/portable state in safe fallback order and verifies cold-start landing + final store SHA-256.
//  6. Surgically deletes ONLY manifest-verified copied files (re-checking ancestor physical paths & SHA-256) + empty dirs from old directory.
func ExecuteDataDirMigration(opts DataDirMigrationOptions, onProgress func(done, total int, label string)) (DataDirMigrationResult, error) {
	exeDir := opts.ExeDir
	if strings.TrimSpace(exeDir) == "" {
		if strings.TrimSpace(opts.TargetExe) != "" {
			exeDir = filepath.Dir(opts.TargetExe)
		} else {
			exeDir = executableDir()
		}
	}
	standardDir := opts.StandardDir
	if strings.TrimSpace(standardDir) == "" {
		standardDir = DefaultStandardDataDir()
	}
	pointerPath := opts.PointerPath
	if strings.TrimSpace(pointerPath) == "" {
		pointerPath = filepath.Join(standardDir, DataDirPointerFileName)
	}

	fromDir := cleanAbsPath(opts.FromDir)
	toDir := cleanAbsPath(opts.ToDir)
	exeDir = cleanAbsPath(exeDir)
	standardDir = cleanAbsPath(standardDir)
	portableDir := cleanAbsPath(filepath.Join(exeDir, PortableDirName))

	action := strings.ToLower(strings.TrimSpace(opts.Action))
	if action == "" {
		action = DataDirActionMigrate
	}
	targetMode := strings.ToLower(strings.TrimSpace(opts.TargetMode))
	if targetMode == "" {
		switch {
		case samePath(toDir, standardDir):
			targetMode = DataDirModeStandard
		case samePath(toDir, portableDir):
			targetMode = DataDirModePortable
		default:
			targetMode = DataDirModeCustom
		}
	}

	res := DataDirMigrationResult{
		FromDir:    fromDir,
		ToDir:      toDir,
		TargetMode: targetMode,
		Action:     action,
	}

	if fromDir == "" || toDir == "" {
		return res, errors.New("源目录或目标目录为空")
	}
	if err := validatePhysicalDirectoryPair(fromDir, toDir, targetMode, portableDir); err != nil {
		return res, err
	}
	if isProtectedSystemPath(toDir) {
		return res, errors.New("目标目录位于受保护的系统目录中")
	}
	if err := CheckMigrationTargetWritable(toDir); err != nil {
		return res, fmt.Errorf("目标目录不可写: %w", err)
	}

	report := func(done, total int, label string) {
		if onProgress != nil {
			onProgress(done, total, label)
		}
	}

	if err := verifyTargetStorePrecondition(toDir, action, opts.ExpectedExistingSHA256, opts.AllowOverwriteExisting); err != nil {
		return res, err
	}

	fromWasPortable := samePath(fromDir, portableDir)

	if action == DataDirActionUseExisting {
		_, targetExistingDigest, valErr := ValidateStoreFile(filepath.Join(toDir, "store.json"))
		if valErr != nil {
			return res, fmt.Errorf("目标目录中的 store.json 无效，无法切换: %w", valErr)
		}
		report(1, 2, "正在切换数据目录")
		modeRB, err := commitModeAndVerifyLanding(targetMode, fromWasPortable, fromDir, toDir, exeDir, standardDir, pointerPath, targetExistingDigest)
		if err != nil {
			return res, err
		}
		actualFrom := fromDir
		if modeRB.movedPortableDir != "" {
			actualFrom = modeRB.movedPortableDir
		}
		_ = WritePostMigrationRecord(toDir, PostMigrationRecord{
			Version:         1,
			MigratedAt:      time.Now().UTC().Format(time.RFC3339),
			Action:          DataDirActionUseExisting,
			TargetMode:      targetMode,
			FromDir:         actualFrom,
			OriginalFromDir: fromDir,
			ToDir:           toDir,
			FromWasPortable: fromWasPortable,
			KeepOld:         true,
			CleanedOld:      false,
		})
		report(2, 2, "切换完成")
		return res, nil
	}
	if action != DataDirActionMigrate {
		return res, fmt.Errorf("未知迁移操作: %s", action)
	}

	// Mandatory source store.json check (R2-P0-02): never allow an empty/missing source store to wipe a target.
	srcStorePath := filepath.Join(fromDir, "store.json")
	if !hasStoreFile(fromDir) {
		return res, errors.New("源目录中未找到账号配置文件 store.json，已取消迁移以保护现有数据")
	}
	_, srcStoreDigest, valErr := ValidateStoreFile(srcStorePath)
	if valErr != nil {
		return res, fmt.Errorf("源账号配置文件校验失败: %w", valErr)
	}

	// Check free disk space BEFORE copying (including overwrite migrations).
	srcBytes := measureManagedDataDirBytes(fromDir)
	if free, err := diskFreeBytes(toDir); err == nil {
		needBytes := requiredFreeBytesForMigration(srcBytes)
		if srcBytes > 0 && free < needBytes {
			return res, fmt.Errorf(
				"目标磁盘可用空间不足（需要约 %s，当前仅剩余 %s）",
				formatHumanBytes(int64(needBytes)),
				formatHumanBytes(int64(free)),
			)
		}
	}

	// Create sibling staging directory on the SAME volume as toDir so committing never pre-activates
	// Portable Mode (`ddthub-data`) or mutates an existing target before staging is verified.
	parentDir := filepath.Dir(toDir)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return res, fmt.Errorf("创建目标上级目录失败: %w", err)
	}
	stagingDir := filepath.Join(parentDir, fmt.Sprintf(".ddthub-migrating-%d-%s", os.Getpid(), randomHexString(6)))
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		return res, fmt.Errorf("创建迁移暂存目录失败: %w", err)
	}
	stagingActive := true
	defer func() {
		if stagingActive {
			_ = os.RemoveAll(stagingDir)
		}
	}()

	// Scan source managed entries and build an explicit file manifest.
	type scanItem struct {
		topName  string
		relPath  string // relative to fromDir
		srcPath  string
		dstPath  string // inside stagingDir
		critical bool
		isDir    bool
	}
	var scanItems []scanItem
	var copiedDirs []string
	var transientFiles []string

	topEntries, err := os.ReadDir(fromDir)
	if err != nil {
		return res, fmt.Errorf("读取源数据目录失败: %w", err)
	}
	for _, ent := range topEntries {
		name := ent.Name()
		kind := classifyManagedTopEntry(name)
		if kind == managedNone {
			continue
		}
		srcRoot := filepath.Join(fromDir, name)
		if isReparsePointPath(srcRoot) || ent.Type()&os.ModeSymlink != 0 {
			if kind == managedCritical {
				return res, fmt.Errorf("源目录包含不受支持的符号链接或目录联接: %s", name)
			}
			continue
		}
		if kind == managedTransientDeleteOnly {
			if !ent.IsDir() {
				transientFiles = append(transientFiles, name)
			}
			continue
		}
		critical := kind == managedCritical
		dstRoot := filepath.Join(stagingDir, name)
		if !ent.IsDir() {
			scanItems = append(scanItems, scanItem{
				topName:  name,
				relPath:  name,
				srcPath:  srcRoot,
				dstPath:  dstRoot,
				critical: critical,
			})
			continue
		}
		walkErr := filepath.WalkDir(srcRoot, func(path string, d os.DirEntry, wErr error) error {
			if wErr != nil {
				if critical {
					return wErr
				}
				return nil
			}
			if isReparsePointPath(path) || d.Type()&os.ModeSymlink != 0 {
				if critical {
					return fmt.Errorf("核心目录中存在不受支持的符号链接或目录联接: %s", path)
				}
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			subRel, rErr := filepath.Rel(srcRoot, path)
			if rErr != nil {
				return nil
			}
			if subRel != "." && skipMigrationEntry(name, subRel, critical) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			fullRel := name
			dst := dstRoot
			if subRel != "." {
				fullRel = filepath.Join(name, subRel)
				dst = filepath.Join(dstRoot, subRel)
			}
			scanItems = append(scanItems, scanItem{
				topName:  name,
				relPath:  fullRel,
				srcPath:  path,
				dstPath:  dst,
				critical: critical,
				isDir:    d.IsDir(),
			})
			return nil
		})
		if walkErr != nil {
			return res, fmt.Errorf("扫描源数据失败 (%s): %w", name, walkErr)
		}
	}

	// Copy critical items first, then volatile caches.
	ordered := make([]scanItem, 0, len(scanItems))
	for _, it := range scanItems {
		if it.critical {
			ordered = append(ordered, it)
		}
	}
	for _, it := range scanItems {
		if !it.critical {
			ordered = append(ordered, it)
		}
	}

	manifest := make([]MigrationEntry, 0, len(ordered))
	total := max(1, len(ordered))
	for i, it := range ordered {
		if i == 0 || i%16 == 0 || i == len(ordered)-1 {
			report(i, total, it.topName)
		}
		if it.isDir {
			if err := os.MkdirAll(it.dstPath, 0o755); err != nil {
				if it.critical {
					return res, fmt.Errorf("创建暂存子目录失败 (%s): %w", it.topName, err)
				}
				res.SkippedVolatile++
				continue
			}
			copiedDirs = append(copiedDirs, it.relPath)
			continue
		}
		srcInfo, stErr := os.Lstat(it.srcPath)
		if stErr != nil {
			if it.critical {
				return res, fmt.Errorf("读取核心文件属性失败 (%s): %w", it.relPath, stErr)
			}
			res.SkippedVolatile++
			continue
		}
		n, sha, copyErr := copyFileWithRetry(it.srcPath, it.dstPath, it.critical, it.critical)
		if copyErr != nil {
			if it.critical {
				return res, fmt.Errorf("复制核心文件失败 (%s): %w", it.relPath, copyErr)
			}
			res.SkippedVolatile++
			continue
		}
		entry := MigrationEntry{
			RelPath:         it.relPath,
			TopName:         it.topName,
			Size:            srcInfo.Size(),
			ModTimeUnixNano: srcInfo.ModTime().UnixNano(),
			SHA256:          sha,
			Critical:        it.critical,
			Copied:          true,
			Verified:        n == srcInfo.Size(),
		}
		if it.critical && !entry.Verified {
			return res, fmt.Errorf("核心文件复制长度校验不一致: %s", it.relPath)
		}
		manifest = append(manifest, entry)
		res.CopiedFiles++
		res.CopiedBytes += n
	}

	// Strictly validate staged store.json and rewrite any flash_ocx_path pointing inside fromDir.
	stagedStore := filepath.Join(stagingDir, "store.json")
	_, stagedDigest, stValErr := ValidateStoreFile(stagedStore)
	if stValErr != nil {
		return res, fmt.Errorf("暂存账号配置校验失败: %w", stValErr)
	}
	if !strings.EqualFold(stagedDigest, srcStoreDigest) {
		return res, errors.New("暂存账号配置摘要不匹配")
	}
	rewrote, rwErr := rewriteMigratedStorePaths(stagedStore, fromDir, toDir, stagingDir)
	if rwErr != nil {
		return res, fmt.Errorf("更新迁移后的配置文件失败: %w", rwErr)
	}
	_, expectedFinalStoreSHA, valErr2 := ValidateStoreFile(stagedStore)
	if valErr2 != nil {
		return res, fmt.Errorf("路径重写后账号配置校验失败: %w", valErr2)
	}
	res.RewroteOCXPath = rewrote

	report(total, total, "正在提交目标目录")

	// Final pre-commit verification AFTER staging and progress notification:
	//   1. Physical directory separation
	//   2. Target store precondition (blocks target edits/additions during long copy — R2-P0-03)
	//   3. Source store unchanged (blocks concurrent writes to source — R2-P0-06)
	//   4. Staged store unchanged (blocks tampering with staging — R2-P0-06)
	if err := validatePhysicalDirectoryPair(fromDir, toDir, targetMode, portableDir); err != nil {
		return res, err
	}
	if err := verifyTargetStorePrecondition(toDir, action, opts.ExpectedExistingSHA256, opts.AllowOverwriteExisting); err != nil {
		return res, err
	}
	if _, curSrcDigest, curErr := ValidateStoreFile(srcStorePath); curErr != nil || !strings.EqualFold(curSrcDigest, srcStoreDigest) {
		return res, errors.New("检测到原账号配置在迁移期间被修改，为避免覆盖最新更改已中止迁移")
	}
	if curStagedSHA, sErr := computeFileSHA256(stagedStore); sErr != nil || !strings.EqualFold(curStagedSHA, expectedFinalStoreSHA) {
		return res, errors.New("检测到暂存账号配置在提交前发生异常变化，已中止迁移")
	}

	// Promote stagingDir -> toDir without ever touching unrelated user files in toDir.
	promoteRB, cleanupTargetBackup, targetBackupDir, err := promoteStagingToTarget(stagingDir, toDir, opts.AllowOverwriteExisting, opts.KeepOld)
	if err != nil {
		return res, err
	}
	stagingActive = false // stagingDir has been moved or consumed into toDir

	// Commit pointer / portable markers and verify cold-start landing + exact final store SHA-256!
	modeRB, err := commitModeAndVerifyLanding(targetMode, fromWasPortable, fromDir, toDir, exeDir, standardDir, pointerPath, expectedFinalStoreSHA)
	if err != nil {
		if rbErr := promoteRB(); rbErr != nil {
			return res, fmt.Errorf("%w；且目标回滚未完全完成: %v", err, rbErr)
		}
		return res, err
	}

	// Target & pointer commit is verified.
	cleanupTargetBackup()
	var preservedTargetBackup string
	if targetBackupDir != "" {
		if info, stErr := os.Stat(targetBackupDir); stErr == nil && info.IsDir() {
			preservedTargetBackup = cleanAbsPath(targetBackupDir)
			res.ReplacedTargetBackupDir = preservedTargetBackup
		}
	}

	// Determine the directory holding old files (if leaving portable mode, fromDir was moved aside to modeRB.movedPortableDir).
	cleanupRoot := fromDir
	if modeRB.movedPortableDir != "" {
		cleanupRoot = modeRB.movedPortableDir
	}

	if !opts.KeepOld {
		report(99, 100, "正在安全清理旧目录")
		// Final pre-cleanup verification:
		//   1. cleanupRoot and toDir remain physically distinct & non-overlapping
		//   2. target store.json STILL exists with exact expectedFinalStoreSHA (fail if missing/corrupt!)
		//   3. source store.json STILL exists with exact srcStoreDigest
		physCleanup, err1 := resolvePhysicalPath(cleanupRoot)
		physFinalTo, err2 := resolvePhysicalPath(toDir)
		finalStorePath := filepath.Join(toDir, "store.json")
		if _, landedDigest, lErr := ValidateStoreFile(finalStorePath); lErr != nil || !strings.EqualFold(landedDigest, expectedFinalStoreSHA) {
			return res, errors.New("清理前复核发现目标账号库异常或缺失，已中止旧目录清理并完整保留原数据")
		}
		safeToClean := err1 == nil && err2 == nil && !samePath(physCleanup, physFinalTo) && !isSubPath(physCleanup, physFinalTo)
		if safeToClean {
			oldStore := filepath.Join(cleanupRoot, "store.json")
			if _, curDigest, curErr := ValidateStoreFile(oldStore); curErr != nil || !strings.EqualFold(curDigest, srcStoreDigest) {
				safeToClean = false
			}
		}
		if safeToClean {
			allCleaned := cleanManifestEntriesFromDir(cleanupRoot, physCleanup, toDir, expectedFinalStoreSHA, srcStoreDigest, manifest, copiedDirs, transientFiles)
			if modeRB.movedPortableDir != "" {
				// Remove the backup container folder ONLY if completely empty.
				_ = os.Remove(modeRB.movedPortableDir)
			}
			res.CleanedOld = allCleaned
		}
	}

	_ = WritePostMigrationRecord(toDir, PostMigrationRecord{
		Version:              1,
		MigratedAt:           time.Now().UTC().Format(time.RFC3339),
		Action:               DataDirActionMigrate,
		TargetMode:           targetMode,
		FromDir:              cleanupRoot,
		OriginalFromDir:      fromDir,
		ToDir:                toDir,
		FromWasPortable:      fromWasPortable,
		KeepOld:              opts.KeepOld,
		CleanedOld:           res.CleanedOld,
		SourceStoreSHA256:    srcStoreDigest,
		ReplacedTargetBackup: preservedTargetBackup,
	})

	report(100, 100, "迁移完成")
	return res, nil
}

type modeCommitState struct {
	movedPortableDir string
}

// commitModeAndVerifyLanding updates pointer / portable markers in safe fallback order,
// preserves original portable marker bytes for rollback, and verifies cold-start landing + store SHA-256.
func commitModeAndVerifyLanding(
	targetMode string,
	fromWasPortable bool,
	fromDir, toDir, exeDir, standardDir, pointerPath string,
	expectedTargetStoreSHA string,
) (modeCommitState, error) {
	var state modeCommitState

	prevPtr, prevPtrState, _ := readDataDirPointerDetail(pointerPath)
	hadPrevPtr := prevPtrState == PointerStateValid
	type savedMarker struct {
		path string
		data []byte
	}
	var removedMarkers []savedMarker
	var movedPortableFrom, movedPortableTo string

	rollback := func() error {
		var rbErrs []string
		if movedPortableFrom != "" && movedPortableTo != "" {
			if err := os.Rename(movedPortableTo, movedPortableFrom); err != nil {
				rbErrs = append(rbErrs, fmt.Sprintf("恢复便携目录失败 (%s): %v", movedPortableTo, err))
			}
		}
		for _, m := range removedMarkers {
			if err := os.WriteFile(m.path, m.data, 0o644); err != nil {
				rbErrs = append(rbErrs, fmt.Sprintf("恢复便携标记 %s 失败: %v", filepath.Base(m.path), err))
			}
		}
		if hadPrevPtr {
			if err := WriteDataDirPointer(pointerPath, prevPtr.DataDir); err != nil {
				rbErrs = append(rbErrs, fmt.Sprintf("恢复原目录指针失败: %v", err))
			}
		} else {
			if err := RemoveDataDirPointer(pointerPath); err != nil {
				rbErrs = append(rbErrs, fmt.Sprintf("移除新目录指针失败: %v", err))
			}
		}
		if len(rbErrs) > 0 {
			return errors.New(strings.Join(rbErrs, "; "))
		}
		return nil
	}

	failWithRollback := func(cause error) (modeCommitState, error) {
		if rbErr := rollback(); rbErr != nil {
			return modeCommitState{}, fmt.Errorf("%w；回滚也遇到错误: %v", cause, rbErr)
		}
		return modeCommitState{}, cause
	}

	removePortableMarkersStrict := func() error {
		for _, marker := range []string{".portable", "ddthub.portable"} {
			mp := filepath.Join(exeDir, marker)
			if info, err := os.Stat(mp); err == nil && !info.IsDir() {
				origData, readErr := os.ReadFile(mp)
				if readErr != nil {
					return fmt.Errorf("无法读取便携标记文件 %s（请关闭占用它的程序后重试）: %w", marker, readErr)
				}
				if rmErr := os.Remove(mp); rmErr != nil {
					return fmt.Errorf("无法移除便携标记文件 %s（请关闭占用它的程序后重试）: %w", marker, rmErr)
				}
				removedMarkers = append(removedMarkers, savedMarker{path: mp, data: origData})
			}
		}
		return nil
	}

	// Safe commit order:
	//  - Write/remove data_dir.json FIRST (while portable markers/dir still exist if leaving portable mode),
	//    so an abnormal process termination halfway still boots cleanly into either portableDir or toDir.
	//  - Then remove portable markers and move old ddthub-data aside.
	var ptrErr error
	switch targetMode {
	case DataDirModePortable:
		ptrErr = RemoveDataDirPointer(pointerPath)
	case DataDirModeStandard:
		ptrErr = RemoveDataDirPointer(pointerPath)
	case DataDirModeCustom:
		ptrErr = WriteDataDirPointer(pointerPath, toDir)
	default:
		ptrErr = fmt.Errorf("未知目录模式: %s", targetMode)
	}
	if ptrErr != nil {
		return failWithRollback(ptrErr)
	}

	if targetMode != DataDirModePortable {
		if err := removePortableMarkersStrict(); err != nil {
			return failWithRollback(err)
		}
		if fromWasPortable {
			if _, err := os.Stat(fromDir); err == nil {
				aside, rnErr := renameFolderAsideStrict(fromDir, "leaving")
				if rnErr != nil {
					return failWithRollback(fmt.Errorf("无法迁出旧便携目录 %s（请确认无其他程序占用）: %w", filepath.Base(fromDir), rnErr))
				}
				movedPortableFrom = fromDir
				movedPortableTo = aside
				state.movedPortableDir = aside
			}
		}
	}

	// Post-commit landing verification: prove cold startup resolves to the exact physical toDir
	// AND that its store.json matches the exact expected SHA-256 digest!
	resolved := resolveDataDirDetail(exeDir, standardDir)
	physResolved, err1 := resolvePhysicalPath(resolved.DataDir)
	physTo, err2 := resolvePhysicalPath(toDir)
	if err1 != nil || err2 != nil || !samePath(physResolved, physTo) {
		return failWithRollback(fmt.Errorf("目录提交校验失败：重启后解析为 %s，与目标 %s 不一致，已自动回滚", resolved.DataDir, toDir))
	}
	if expectedTargetStoreSHA != "" {
		_, landedDigest, valErr := ValidateStoreFile(filepath.Join(resolved.DataDir, "store.json"))
		if valErr != nil {
			return failWithRollback(fmt.Errorf("目标目录账号库最终校验失败，已自动回滚: %w", valErr))
		}
		if !strings.EqualFold(landedDigest, expectedTargetStoreSHA) {
			return failWithRollback(errors.New("目标目录账号库摘要与迁移结果不一致，已自动回滚"))
		}
	}
	return state, nil
}

// promoteStagingToTarget promotes stagingDir into toDir safely:
//   - If toDir does not exist or is completely empty: single atomic same-volume os.Rename.
//   - If toDir already exists and is non-empty (standard, portable, or custom): ALWAYS uses
//     entry-by-entry managed placement so unknown/unrelated user files in toDir are NEVER touched
//     or deleted.
//   - Rollback returns an error and NEVER deletes backupDir if any restoration step fails!
//   - cleanupBackup ONLY removes backupDir if it is empty OR (allowOverwriteExisting && !keepOld).
func promoteStagingToTarget(
	stagingDir, toDir string,
	allowOverwriteExisting, keepOld bool,
) (rollback func() error, cleanupBackup func(), backupDir string, err error) {
	noopRB := func() error { return nil }
	noopClean := func() {}

	info, statErr := os.Lstat(toDir)
	if statErr != nil && !os.IsNotExist(statErr) {
		return noopRB, noopClean, "", fmt.Errorf("检查目标目录失败: %w", statErr)
	}

	// Case 1: toDir does not exist yet -> single atomic rename!
	if os.IsNotExist(statErr) {
		if rnErr := os.Rename(stagingDir, toDir); rnErr != nil {
			return noopRB, noopClean, "", fmt.Errorf("提交目标目录失败: %w", rnErr)
		}
		return func() error {
			if rmErr := os.RemoveAll(toDir); rmErr != nil {
				return fmt.Errorf("清理未提交目标目录失败: %w", rmErr)
			}
			return nil
		}, noopClean, "", nil
	}

	if !info.IsDir() {
		return noopRB, noopClean, "", fmt.Errorf("目标路径已被同名文件占用: %s", toDir)
	}
	existingEntries, rdErr := os.ReadDir(toDir)
	if rdErr != nil {
		return noopRB, noopClean, "", fmt.Errorf("读取目标目录失败: %w", rdErr)
	}

	// Case 2: toDir exists and is completely empty -> remove empty shell & atomically rename stagingDir in!
	if len(existingEntries) == 0 {
		if rmErr := os.Remove(toDir); rmErr != nil {
			return noopRB, noopClean, "", fmt.Errorf("准备目标空目录失败: %w", rmErr)
		}
		if rnErr := os.Rename(stagingDir, toDir); rnErr != nil {
			_ = os.MkdirAll(toDir, 0o755)
			return noopRB, noopClean, "", fmt.Errorf("提交目标目录失败: %w", rnErr)
		}
		return func() error {
			if rmErr := os.RemoveAll(toDir); rmErr != nil {
				return fmt.Errorf("回滚空目标目录失败: %w", rmErr)
			}
			_ = os.MkdirAll(toDir, 0o755)
			return nil
		}, noopClean, "", nil
	}

	// Case 3: toDir exists and is NON-EMPTY -> entry-by-entry managed placement.
	// Unrelated user files (classifyManagedTopEntry == managedNone) are NEVER moved or deleted!
	stagedEntries, sRdErr := os.ReadDir(stagingDir)
	if sRdErr != nil {
		return noopRB, noopClean, "", fmt.Errorf("读取暂存目录失败: %w", sRdErr)
	}
	stagedSet := make(map[string]bool, len(stagedEntries))
	for _, se := range stagedEntries {
		stagedSet[strings.ToLower(se.Name())] = true
	}

	backupDir = filepath.Join(filepath.Dir(toDir), fmt.Sprintf(".ddthub-pre-migrate-bak-%d-%s", os.Getpid(), randomHexString(6)))
	if mkErr := os.MkdirAll(backupDir, 0o755); mkErr != nil {
		return noopRB, noopClean, "", fmt.Errorf("创建回滚备份目录失败: %w", mkErr)
	}

	var backedUp []string
	var placed []string

	restore := func() error {
		var errs []string
		for _, name := range placed {
			if rmErr := os.RemoveAll(filepath.Join(toDir, name)); rmErr != nil {
				errs = append(errs, fmt.Sprintf("移除新提交项 %s 失败: %v", name, rmErr))
			}
		}
		for _, name := range backedUp {
			if rnErr := os.Rename(filepath.Join(backupDir, name), filepath.Join(toDir, name)); rnErr != nil {
				errs = append(errs, fmt.Sprintf("恢复原备份项 %s 失败: %v", name, rnErr))
			}
		}
		if len(errs) > 0 {
			// CRITICAL (R2-P0-04): NEVER delete backupDir when restoration partially failed!
			return fmt.Errorf("部分回滚失败，原始备份已保留在 %s: %s", backupDir, strings.Join(errs, "; "))
		}
		// Only remove backupDir if completely empty.
		_ = os.Remove(backupDir)
		return nil
	}

	for _, ent := range existingEntries {
		name := ent.Name()
		kind := classifyManagedTopEntry(name)
		if kind == managedNone {
			// Never move or touch non-app user files or data_dir.json!
			continue
		}
		collidesWithStaged := stagedSet[strings.ToLower(name)]
		// Directory-only managed names (e.g. logs, cache, webview2) must not touch a user's plain file
		// unless it directly collides by name with a staged entry during confirmed overwrite.
		if kind == managedVolatile && !ent.IsDir() && !collidesWithStaged {
			continue
		}
		// If overwrite was explicitly confirmed, replace all existing managed entries cleanly so old
		// managed dirs don't mix with the new store; otherwise ONLY move entries colliding with staged items.
		if !allowOverwriteExisting && !collidesWithStaged {
			continue
		}
		if rnErr := os.Rename(filepath.Join(toDir, name), filepath.Join(backupDir, name)); rnErr != nil {
			rbErr := restore()
			if rbErr != nil {
				return noopRB, noopClean, backupDir, fmt.Errorf("备份目标已有项失败 (%s): %w；回滚异常: %v", name, rnErr, rbErr)
			}
			return noopRB, noopClean, "", fmt.Errorf("备份目标已有项失败 (%s): %w", name, rnErr)
		}
		backedUp = append(backedUp, name)
	}

	for _, ent := range stagedEntries {
		name := ent.Name()
		if rnErr := os.Rename(filepath.Join(stagingDir, name), filepath.Join(toDir, name)); rnErr != nil {
			rbErr := restore()
			if rbErr != nil {
				return noopRB, noopClean, backupDir, fmt.Errorf("提交迁移项失败 (%s): %w；回滚异常: %v", name, rnErr, rbErr)
			}
			return noopRB, noopClean, "", fmt.Errorf("提交迁移项失败 (%s): %w", name, rnErr)
		}
		placed = append(placed, name)
	}
	_ = os.RemoveAll(stagingDir)

	cleanupFn := func() {
		// Only remove backupDir if completely empty; non-empty replaced target backups are preserved
		// on disk as a safety net so overwriting never permanently destroys unexpected files inside them.
		if len(backedUp) == 0 {
			_ = os.Remove(backupDir)
		}
	}
	return restore, cleanupFn, backupDir, nil
}

func renameFolderAsideStrict(dir, tag string) (string, error) {
	base := fmt.Sprintf("%s.%s-%s", dir, tag, time.Now().Format("20060102-150405"))
	for i := 0; i <= 20; i++ {
		dst := base
		if i > 0 {
			dst = fmt.Sprintf("%s-%d", base, i)
		}
		if _, err := os.Stat(dst); os.IsNotExist(err) {
			// WebView2 can briefly keep a handle open after the parent exits.
			err := os.Rename(dir, dst)
			for attempt := 1; err != nil && attempt <= 4; attempt++ {
				time.Sleep(time.Duration(attempt) * 150 * time.Millisecond)
				err = os.Rename(dir, dst)
			}
			if err != nil {
				return "", err
			}
			return dst, nil
		}
	}
	return "", errors.New("无法生成唯一的备份目录名")
}

// isSafePathUnderPhysicalRoot verifies that NO component along root -> relPath is a symlink or
// NTFS reparse point, and that the file's parent directory physically resides under expectedPhysRoot.
func isSafePathUnderPhysicalRoot(root, expectedPhysRoot, relPath string) bool {
	if root == "" || expectedPhysRoot == "" || relPath == "" {
		return false
	}
	if isReparsePointPath(root) {
		return false
	}
	parts := strings.Split(filepath.ToSlash(filepath.Clean(relPath)), "/")
	cur := root
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || isReparsePointPath(cur) {
			return false
		}
	}
	physParent, err := resolvePhysicalPath(filepath.Dir(cur))
	if err != nil {
		return false
	}
	return samePath(physParent, expectedPhysRoot) || isSubPath(expectedPhysRoot, physParent)
}

// cleanManifestEntriesFromDir surgically removes ONLY files verified in the migration manifest:
//   - Re-verifies intermediate ancestors, physical root containment, size, mtime, and source SHA-256.
//   - For critical files, ALSO verifies the corresponding target copy still exists with matching SHA-256.
//   - Uses single-attempt os.Remove (no sleep-retry window): locked files are safely preserved.
//   - Removes store.json LAST after one final target & source SHA-256 verification.
//
// Returns true ONLY when every manifest entry was removed.
func cleanManifestEntriesFromDir(
	root, expectedPhysRoot, toDir, expectedFinalStoreSHA, srcStoreDigest string,
	manifest []MigrationEntry, copiedDirs []string, transientFiles []string,
) bool {
	allCleaned := true
	var storeEntry *MigrationEntry

	for i := range manifest {
		entry := manifest[i]
		if !entry.Copied || !entry.Verified {
			allCleaned = false
			continue
		}
		if strings.EqualFold(filepath.ToSlash(entry.RelPath), "store.json") {
			eCopy := entry
			storeEntry = &eCopy
			continue // Clean store.json LAST after all other entries.
		}
		if !isSafePathUnderPhysicalRoot(root, expectedPhysRoot, entry.RelPath) {
			allCleaned = false
			continue
		}
		p := filepath.Join(root, entry.RelPath)
		info, err := os.Lstat(p)
		if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 || isReparsePointPath(p) {
			allCleaned = false
			continue
		}
		if info.Size() != entry.Size || info.ModTime().UnixNano() != entry.ModTimeUnixNano {
			allCleaned = false
			continue // File changed after copy; preserve it!
		}
		if entry.SHA256 != "" {
			gotSHA, hErr := computeFileSHA256(p)
			if hErr != nil || !strings.EqualFold(gotSHA, entry.SHA256) {
				allCleaned = false
				continue
			}
		}
		if entry.Critical && entry.SHA256 != "" {
			dstSHA, dErr := computeFileSHA256(filepath.Join(toDir, entry.RelPath))
			if dErr != nil || !strings.EqualFold(dstSHA, entry.SHA256) {
				allCleaned = false
				continue
			}
		}
		if os.Remove(p) != nil {
			allCleaned = false
		}
	}

	// Clean source store.json LAST, right after a fresh check of both target and source digests.
	if storeEntry != nil {
		dstStoreSHA, dErr := computeFileSHA256(filepath.Join(toDir, "store.json"))
		srcOK := isSafePathUnderPhysicalRoot(root, expectedPhysRoot, storeEntry.RelPath)
		oldStorePath := filepath.Join(root, storeEntry.RelPath)
		if dErr != nil || !strings.EqualFold(dstStoreSHA, expectedFinalStoreSHA) || !srcOK {
			allCleaned = false
		} else {
			info, sErr := os.Lstat(oldStorePath)
			curSrcSHA, hErr := computeFileSHA256(oldStorePath)
			if sErr != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 || isReparsePointPath(oldStorePath) ||
				info.Size() != storeEntry.Size || info.ModTime().UnixNano() != storeEntry.ModTimeUnixNano ||
				hErr != nil || !strings.EqualFold(curSrcSHA, srcStoreDigest) {
				allCleaned = false
			} else if os.Remove(oldStorePath) != nil {
				allCleaned = false
			}
		}
	}

	for _, tf := range transientFiles {
		if !isSafePathUnderPhysicalRoot(root, expectedPhysRoot, tf) {
			continue
		}
		p := filepath.Join(root, tf)
		if info, err := os.Lstat(p); err == nil && !info.IsDir() && !isReparsePointPath(p) {
			_ = os.Remove(p)
		}
	}
	// Remove copied directories deepest-first; os.Remove only removes genuinely empty directories.
	sort.Slice(copiedDirs, func(i, j int) bool {
		return len(copiedDirs[i]) > len(copiedDirs[j])
	})
	for _, relDir := range copiedDirs {
		if !isSafePathUnderPhysicalRoot(root, expectedPhysRoot, relDir) {
			continue
		}
		_ = os.Remove(filepath.Join(root, relDir))
	}
	return allCleaned
}

func copyFileWithRetry(src, dst string, verifySHA bool, critical bool) (int64, string, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, "", err
	}
	attempts := 2
	if critical {
		attempts = 8
	}
	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 180 * time.Millisecond)
		}
		n, sha, err := copyFileAtomic(src, dst, verifySHA)
		if err == nil {
			return n, sha, nil
		}
		lastErr = err
	}
	return 0, "", lastErr
}

func copyFileAtomic(src, dst string, verifySHA bool) (int64, string, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, "", err
	}
	defer in.Close()

	info, err := in.Stat()
	if err != nil {
		return 0, "", err
	}

	tmp := fmt.Sprintf("%s.mig.%d.%s", dst, os.Getpid(), randomHexString(4))
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return 0, "", err
	}

	var srcHash string
	var written int64
	if verifySHA {
		h := sha256.New()
		written, err = io.Copy(io.MultiWriter(out, h), in)
		srcHash = hex.EncodeToString(h.Sum(nil))
	} else {
		written, err = io.Copy(out, in)
	}
	syncErr := out.Sync()
	closeErr := out.Close()
	if err != nil {
		_ = os.Remove(tmp)
		return 0, "", err
	}
	if syncErr != nil {
		_ = os.Remove(tmp)
		return 0, "", syncErr
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return 0, "", closeErr
	}

	if verifySHA {
		got, hErr := computeFileSHA256(tmp)
		if hErr != nil {
			_ = os.Remove(tmp)
			return 0, "", hErr
		}
		if !strings.EqualFold(srcHash, got) {
			_ = os.Remove(tmp)
			return 0, "", fmt.Errorf("文件校验失败: %s", filepath.Base(dst))
		}
	}

	if err := atomicReplaceFile(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return 0, "", err
	}
	return written, srcHash, nil
}

func writeSyncedFile(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	_, wErr := f.Write(data)
	sErr := f.Sync()
	cErr := f.Close()
	if wErr != nil {
		_ = os.Remove(path)
		return wErr
	}
	if sErr != nil {
		_ = os.Remove(path)
		return sErr
	}
	if cErr != nil {
		_ = os.Remove(path)
		return cErr
	}
	return nil
}

// rewriteMigratedStorePaths updates preferences.flash_ocx_path inside stagedStore when it pointed
// into oldDir, checking existence inside stagingDir while writing the final target path (newDir).
// Returns an error if stagedStore cannot be parsed or safely rewritten.
func rewriteMigratedStorePaths(stagedStore, oldDir, newDir, stagingDir string) (bool, error) {
	raw, err := os.ReadFile(stagedStore)
	if err != nil {
		return false, err
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		return false, fmt.Errorf("解析迁移后的 store.json 失败: %w", err)
	}
	if root == nil {
		return false, errors.New("迁移后的 store.json 内容为空")
	}
	prefsRaw, ok := root["preferences"]
	if !ok || len(prefsRaw) == 0 {
		return false, nil
	}
	var prefs map[string]json.RawMessage
	if err := json.Unmarshal(prefsRaw, &prefs); err != nil {
		return false, fmt.Errorf("解析 preferences 字段失败: %w", err)
	}
	ocxRaw, ok := prefs["flash_ocx_path"]
	if !ok || len(ocxRaw) == 0 {
		return false, nil
	}
	var ocxPath string
	if err := json.Unmarshal(ocxRaw, &ocxPath); err != nil {
		return false, fmt.Errorf("解析 flash_ocx_path 失败: %w", err)
	}
	ocxPath = strings.TrimSpace(ocxPath)
	if ocxPath == "" || strings.EqualFold(ocxPath, "auto") {
		return false, nil
	}
	rel, underOld := relativeIfUnder(oldDir, ocxPath)
	if !underOld {
		// Also test physical prefix in case oldDir was accessed via short path or alias.
		if physOld, err1 := resolvePhysicalPath(oldDir); err1 == nil {
			if physOCX, err2 := resolvePhysicalPath(ocxPath); err2 == nil {
				rel, underOld = relativeIfUnder(physOld, physOCX)
			}
		}
	}
	if !underOld {
		return false, nil
	}
	checkDir := stagingDir
	if strings.TrimSpace(checkDir) == "" {
		checkDir = newDir
	}
	nextVal := ""
	if info, statErr := os.Stat(filepath.Join(checkDir, rel)); statErr == nil && !info.IsDir() {
		nextVal = filepath.Join(newDir, rel)
	}
	encodedPath, err := json.Marshal(nextVal)
	if err != nil {
		return false, err
	}
	prefs["flash_ocx_path"] = encodedPath
	newPrefsRaw, err := json.Marshal(prefs)
	if err != nil {
		return false, err
	}
	root["preferences"] = newPrefsRaw
	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return false, err
	}
	tmp := fmt.Sprintf("%s.rw.%d.%s", stagedStore, os.Getpid(), randomHexString(4))
	if err := writeSyncedFile(tmp, out, 0o600); err != nil {
		return false, err
	}
	if err := atomicReplaceFile(tmp, stagedStore); err != nil {
		_ = os.Remove(tmp)
		return false, err
	}
	return true, nil
}

func measureManagedDataDirBytes(dir string) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, ent := range entries {
		kind := classifyManagedTopEntry(ent.Name())
		if kind != managedCritical && kind != managedVolatile {
			continue
		}
		p := filepath.Join(dir, ent.Name())
		if isReparsePointPath(p) || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		if !ent.IsDir() {
			if info, err := ent.Info(); err == nil {
				total += info.Size()
			}
			continue
		}
		critical := kind == managedCritical
		_ = filepath.WalkDir(p, func(path string, d os.DirEntry, wErr error) error {
			if wErr != nil {
				return nil
			}
			if isReparsePointPath(path) || d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			rel, rErr := filepath.Rel(p, path)
			if rErr == nil && rel != "." && skipMigrationEntry(ent.Name(), rel, critical) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.IsDir() {
				if info, err := d.Info(); err == nil {
					total += info.Size()
				}
			}
			return nil
		})
	}
	return total
}

func hasStoreFile(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, "store.json"))
	return err == nil && !info.IsDir()
}

func cleanAbsPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		return filepath.Clean(abs)
	}
	return filepath.Clean(p)
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return strings.EqualFold(cleanAbsPath(a), cleanAbsPath(b))
}

func isSubPath(parent, child string) bool {
	_, ok := relativeIfUnder(parent, child)
	return ok
}

func relativeIfUnder(parent, child string) (string, bool) {
	p := cleanAbsPath(parent)
	c := cleanAbsPath(child)
	if p == "" || c == "" || samePath(p, c) {
		return "", false
	}
	pLower := strings.ToLower(p)
	cLower := strings.ToLower(c)
	prefix := pLower
	if !strings.HasSuffix(prefix, string(os.PathSeparator)) {
		prefix += string(os.PathSeparator)
	}
	if !strings.HasPrefix(cLower, prefix) {
		return "", false
	}
	rel := c[len(prefix):]
	if rel == "" {
		return "", false
	}
	return rel, true
}

func isDriveRoot(p string) bool {
	clean := filepath.Clean(p)
	vol := filepath.VolumeName(clean)
	if vol != "" {
		return strings.EqualFold(clean, vol+string(os.PathSeparator)) || strings.EqualFold(clean, vol)
	}
	return clean == string(os.PathSeparator)
}

func isSameVolume(a, b string) bool {
	va := strings.ToLower(filepath.VolumeName(cleanAbsPath(a)))
	vb := strings.ToLower(filepath.VolumeName(cleanAbsPath(b)))
	return va != "" && va == vb
}

func nearestExistingDir(dir string) (string, error) {
	cur := cleanAbsPath(dir)
	for {
		info, err := os.Lstat(cur)
		if err == nil {
			if !info.IsDir() {
				return "", fmt.Errorf("上级路径不是文件夹: %s", cur)
			}
			return cur, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("目标磁盘或路径不存在: %s", dir)
		}
		cur = parent
	}
}

func probeDirWritable(dir string) error {
	probe := filepath.Join(dir, fmt.Sprintf(".ddthub_write_probe_%d_%s", os.Getpid(), randomHexString(4)))
	f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_ = f.Close()
	_ = os.Remove(probe)
	return nil
}

func randomHexString(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func formatHumanBytes(b int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case b >= gb:
		return fmt.Sprintf("%.2f GB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(mb))
	case b >= kb:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(kb))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

// Exported path/safety helpers shared with internal/firstrun so startup placement
// enforces the exact same physical path, reparse, system-folder, and atomic-write rules.

func CleanAbsPath(p string) string              { return cleanAbsPath(p) }
func SamePath(a, b string) bool                 { return samePath(a, b) }
func IsSubPath(parent, child string) bool       { return isSubPath(parent, child) }
func IsDriveRoot(p string) bool                 { return isDriveRoot(p) }
func HasStoreFile(dir string) bool              { return hasStoreFile(dir) }
func IsProtectedSystemPath(path string) bool    { return isProtectedSystemPath(path) }
func IsReparsePointPath(p string) bool          { return isReparsePointPath(p) }
func HasReparseComponent(candidate string) bool { return hasReparseComponentUnder("", candidate) }
func ResolvePhysicalPath(p string) (string, error) {
	return resolvePhysicalPath(p)
}
func DiskFreeBytes(path string) (uint64, error) { return diskFreeBytes(path) }
func FormatHumanBytes(b int64) string           { return formatHumanBytes(b) }
func AtomicReplaceFile(tmp, dst string) error   { return atomicReplaceFile(tmp, dst) }
