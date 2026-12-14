package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	maxPostMigrationRecordBytes = 64 << 10 // 64 KiB safety limit
	replacedTargetBackupPrefix  = ".ddthub-pre-migrate-bak-"
)

// PostMigrationRecordPath returns the path to the post-migration state file inside dataDir.
func PostMigrationRecordPath(dataDir string) string {
	dir := cleanAbsPath(dataDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, PostMigrationFileName)
}

// WritePostMigrationRecord atomically persists rec to <dataDir>/post_migration.json.
func WritePostMigrationRecord(dataDir string, rec PostMigrationRecord) error {
	path := PostMigrationRecordPath(dataDir)
	if path == "" {
		return errors.New("数据目录路径无效")
	}
	if rec.Version <= 0 {
		rec.Version = 1
	}
	rec.FromDir = cleanAbsPath(rec.FromDir)
	if strings.TrimSpace(rec.OriginalFromDir) != "" {
		rec.OriginalFromDir = cleanAbsPath(rec.OriginalFromDir)
	}
	rec.ToDir = cleanAbsPath(rec.ToDir)
	if strings.TrimSpace(rec.ReplacedTargetBackup) != "" {
		rec.ReplacedTargetBackup = cleanAbsPath(rec.ReplacedTargetBackup)
	}
	if rec.FromDir == "" || rec.ToDir == "" {
		return errors.New("迁移记录路径不完整")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := fmt.Sprintf("%s.tmp.%d.%s", path, os.Getpid(), randomHexString(4))
	if err := writeSyncedFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := atomicReplaceFile(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ReadPostMigrationRecord reads and validates <dataDir>/post_migration.json if present.
func ReadPostMigrationRecord(dataDir string) (PostMigrationRecord, bool) {
	path := PostMigrationRecordPath(dataDir)
	if path == "" {
		return PostMigrationRecord{}, false
	}
	info, err := os.Lstat(path)
	if err != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 || isReparsePointPath(path) {
		return PostMigrationRecord{}, false
	}
	if info.Size() <= 0 || info.Size() > maxPostMigrationRecordBytes {
		return PostMigrationRecord{}, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return PostMigrationRecord{}, false
	}
	var rec PostMigrationRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return PostMigrationRecord{}, false
	}
	rec.FromDir = cleanAbsPath(rec.FromDir)
	rec.ToDir = cleanAbsPath(rec.ToDir)
	if strings.TrimSpace(rec.OriginalFromDir) != "" {
		rec.OriginalFromDir = cleanAbsPath(rec.OriginalFromDir)
	}
	if strings.TrimSpace(rec.ReplacedTargetBackup) != "" {
		rec.ReplacedTargetBackup = cleanAbsPath(rec.ReplacedTargetBackup)
	}
	if rec.FromDir == "" || !filepath.IsAbs(rec.FromDir) || rec.ToDir == "" || !filepath.IsAbs(rec.ToDir) {
		return PostMigrationRecord{}, false
	}
	return rec, true
}

// RemovePostMigrationRecord deletes <dataDir>/post_migration.json if it exists.
func RemovePostMigrationRecord(dataDir string) error {
	path := PostMigrationRecordPath(dataDir)
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// SetPostMigrationBannerDismissed updates the banner_dismissed flag while preserving the cleanup record.
func SetPostMigrationBannerDismissed(dataDir string, dismissed bool) error {
	rec, ok := ReadPostMigrationRecord(dataDir)
	if !ok {
		return nil
	}
	if rec.BannerDismissed == dismissed {
		return nil
	}
	rec.BannerDismissed = dismissed
	return WritePostMigrationRecord(dataDir, rec)
}

// InspectPostMigration validates <activeDataDir>/post_migration.json against live disk state
// and returns the current post-migration guidance status (or nil if none/obsolete).
func InspectPostMigration(activeDataDir string) *PostMigrationStatus {
	return inspectPostMigrationWithRoots(activeDataDir, DefaultStandardDataDir())
}

func inspectPostMigrationWithRoots(activeDataDir, standardDir string) *PostMigrationStatus {
	activeDataDir = cleanAbsPath(activeDataDir)
	standardDir = cleanAbsPath(standardDir)
	if activeDataDir == "" {
		return nil
	}
	rec, ok := ReadPostMigrationRecord(activeDataDir)
	if !ok {
		return nil
	}

	physActive, errA := resolvePhysicalPath(activeDataDir)
	if errA != nil {
		physActive = activeDataDir
	}
	physTo, errT := resolvePhysicalPath(rec.ToDir)
	if errT != nil {
		physTo = rec.ToDir
	}
	if !samePath(physActive, physTo) {
		_ = RemovePostMigrationRecord(activeDataDir)
		return nil
	}

	fromDir := cleanAbsPath(rec.FromDir)
	if physFrom, errF := resolvePhysicalPath(fromDir); errF == nil {
		if samePath(physFrom, physActive) || isSubPath(physFrom, physActive) || isSubPath(physActive, physFrom) {
			_ = RemovePostMigrationRecord(activeDataDir)
			return nil
		}
	} else if samePath(fromDir, activeDataDir) || isSubPath(fromDir, activeDataDir) || isSubPath(activeDataDir, fromDir) {
		_ = RemovePostMigrationRecord(activeDataDir)
		return nil
	}

	switch rec.Action {
	case DataDirActionUseExisting:
		return &PostMigrationStatus{
			Kind:            PostMigrationKindSwitchedExisting,
			MigratedAt:      rec.MigratedAt,
			FromDir:         fromDir,
			OriginalFromDir: rec.OriginalFromDir,
			ToDir:           activeDataDir,
			FromWasPortable: rec.FromWasPortable,
			CanCleanup:      false,
			BannerDismissed: rec.BannerDismissed,
		}
	case DataDirActionMigrate:
		fromHoldsPointer := dirHoldsPointer(fromDir, standardDir)
		fromBytes, fromHasAny := inspectManagedResidue(fromDir)

		var backupDir string
		var backupBytes int64
		var backupHasAny bool
		if rec.ReplacedTargetBackup != "" {
			if _, ok := isSafeReplacedBackupDir(activeDataDir, rec.ReplacedTargetBackup); ok {
				backupDir = cleanAbsPath(rec.ReplacedTargetBackup)
				backupBytes, backupHasAny = inspectManagedResidue(backupDir)
			}
		}

		if !fromHasAny && !backupHasAny {
			if !rec.KeepOld && rec.CleanedOld {
				return &PostMigrationStatus{
					Kind:             PostMigrationKindMigratedClean,
					MigratedAt:       rec.MigratedAt,
					FromDir:          fromDir,
					OriginalFromDir:  rec.OriginalFromDir,
					ToDir:            activeDataDir,
					FromWasPortable:  rec.FromWasPortable,
					FromHoldsPointer: fromHoldsPointer,
					CanCleanup:       false,
					BannerDismissed:  rec.BannerDismissed,
				}
			}
			// The user already cleaned old data manually; retire the stale record silently.
			_ = RemovePostMigrationRecord(activeDataDir)
			return nil
		}

		kind := PostMigrationKindCleanupBackup
		if !rec.KeepOld {
			kind = PostMigrationKindCleanupPartial
		}
		return &PostMigrationStatus{
			Kind:                kind,
			MigratedAt:          rec.MigratedAt,
			FromDir:             fromDir,
			OriginalFromDir:     rec.OriginalFromDir,
			ToDir:               activeDataDir,
			FromWasPortable:     rec.FromWasPortable,
			FromHoldsPointer:    fromHoldsPointer,
			CanCleanup:          true,
			ReclaimableBytes:    fromBytes + backupBytes,
			HasReplacedBackup:   backupHasAny,
			ReplacedBackupDir:   backupDir,
			ReplacedBackupBytes: backupBytes,
			BannerDismissed:     rec.BannerDismissed,
		}
	default:
		_ = RemovePostMigrationRecord(activeDataDir)
		return nil
	}
}

// CleanupOldDataDir safely removes only DDT Hub-managed residual files from the previous data
// directory recorded in <activeDataDir>/post_migration.json, strictly preserving data_dir.json,
// non-app user files, and any modified old store.json.
func CleanupOldDataDir(activeDataDir string) (OldDataDirCleanupResult, error) {
	return cleanupOldDataDirWithRoots(activeDataDir, DefaultStandardDataDir())
}

func cleanupOldDataDirWithRoots(activeDataDir, standardDir string) (OldDataDirCleanupResult, error) {
	var res OldDataDirCleanupResult
	if IsDataDirMigrationInProgress() {
		return res, errors.New("当前正在执行数据目录迁移，请稍后再清理旧目录")
	}

	activeDataDir = cleanAbsPath(activeDataDir)
	standardDir = cleanAbsPath(standardDir)
	if activeDataDir == "" {
		return res, errors.New("当前数据目录无效")
	}

	rec, ok := ReadPostMigrationRecord(activeDataDir)
	if !ok {
		return res, errors.New("未找到待清理的迁移记录，可能已清理或已取消提醒")
	}
	if rec.Action != DataDirActionMigrate {
		return res, errors.New("切换已有目录模式不支持自动删除原目录数据")
	}

	physActive, errA := resolvePhysicalPath(activeDataDir)
	if errA != nil {
		return res, fmt.Errorf("无法解析当前数据目录路径: %w", errA)
	}
	physTo, errT := resolvePhysicalPath(rec.ToDir)
	if errT != nil || !samePath(physActive, physTo) {
		_ = RemovePostMigrationRecord(activeDataDir)
		return res, errors.New("当前数据目录与迁移记录不一致，已中止清理以保护数据")
	}

	activeStorePath := filepath.Join(activeDataDir, "store.json")
	if _, _, valErr := ValidateStoreFile(activeStorePath); valErr != nil {
		return res, fmt.Errorf("当前目录账号配置文件异常，已中止清理旧目录以保护数据: %w", valErr)
	}

	fromDir := cleanAbsPath(rec.FromDir)
	res.FromDir = fromDir

	var releaseFrom func()
	fromExists := false
	var physFrom string
	var fromHoldsPointer bool

	if info, stErr := os.Lstat(fromDir); stErr == nil {
		fromExists = true
		if isReparsePointPath(fromDir) || info.Mode()&os.ModeSymlink != 0 || hasReparseComponentUnder("", fromDir) {
			return res, errors.New("旧目录包含符号链接或目录联接，为防止误删已中止自动清理")
		}
		if !info.IsDir() {
			return res, errors.New("旧数据目录路径不是文件夹，无法清理")
		}
		if isDriveRoot(fromDir) || isProtectedSystemPath(fromDir) {
			return res, errors.New("旧目录位于磁盘根目录或受保护的系统目录，已拒绝自动清理")
		}
		var errF error
		physFrom, errF = resolvePhysicalPath(fromDir)
		if errF != nil {
			return res, fmt.Errorf("无法解析旧数据目录真实路径: %w", errF)
		}
		if samePath(physFrom, physActive) || isSubPath(physFrom, physActive) || isSubPath(physActive, physFrom) {
			_ = RemovePostMigrationRecord(activeDataDir)
			return res, errors.New("旧目录与当前正在使用的数据目录存在路径重叠，已中止清理以保护数据")
		}

		// Acquire per-dir single-instance mutex so we never delete files used by another running instance.
		var acquired bool
		var lockErr error
		releaseFrom, acquired, lockErr = AcquireMigrationMutex(MutexNameForDataDir(fromDir), 1000)
		if lockErr != nil || !acquired {
			return res, errors.New("旧数据目录正被另一个 DDT Hub 实例占用，请先关闭后再清理")
		}
		defer releaseFrom()

		fromHoldsPointer = dirHoldsPointer(fromDir, standardDir)

		// Pre-flight check on old store.json BEFORE touching any file:
		// if the user edited old store.json after migration, abort cleanly with zero deletions.
		oldStorePath := filepath.Join(fromDir, "store.json")
		if stInfo, sErr := os.Lstat(oldStorePath); sErr == nil {
			if stInfo.IsDir() || stInfo.Mode()&os.ModeSymlink != 0 || isReparsePointPath(oldStorePath) {
				return res, errors.New("旧目录中的 store.json 路径类型异常，已中止清理")
			}
			if rec.SourceStoreSHA256 != "" {
				curSHA, hErr := computeFileSHA256(oldStorePath)
				if hErr != nil {
					return res, fmt.Errorf("无法校验旧目录 store.json: %w", hErr)
				}
				if !strings.EqualFold(curSHA, rec.SourceStoreSHA256) {
					res.SourceStoreModified = true
					return res, errors.New("检测到旧目录中的账号配置 store.json 在迁移后曾被修改，为避免丢失数据已中止自动清理")
				}
			}
		}
	} else if !os.IsNotExist(stErr) {
		return res, fmt.Errorf("无法访问旧数据目录: %w", stErr)
	}

	if fromExists {
		cleanManagedEntriesInDir(fromDir, physFrom, activeStorePath, rec.SourceStoreSHA256, &res)

		if fromHoldsPointer {
			res.PointerPreserved = hasPointerFile(fromDir)
		} else {
			if ents, rdErr := os.ReadDir(fromDir); rdErr == nil && len(ents) == 0 {
				if os.Remove(fromDir) == nil {
					res.RemovedEmptyRoot = true
				}
			}
		}
	}

	// Also clean preserved pre-overwrite target backup directory (if any).
	if rec.ReplacedTargetBackup != "" {
		if physBak, ok := isSafeReplacedBackupDir(activeDataDir, rec.ReplacedTargetBackup); ok {
			bakDir := cleanAbsPath(rec.ReplacedTargetBackup)
			var bakRes OldDataDirCleanupResult
			cleanManagedEntriesInDir(bakDir, physBak, activeStorePath, "", &bakRes)
			res.RemovedFiles += bakRes.RemovedFiles
			res.FreedBytes += bakRes.FreedBytes
			for _, item := range bakRes.RemainingItems {
				res.RemainingItems = append(res.RemainingItems, filepath.Base(bakDir)+"/"+item)
			}
			if ents, rdErr := os.ReadDir(bakDir); rdErr == nil && len(ents) == 0 {
				if os.Remove(bakDir) == nil {
					res.CleanedReplacedBackup = true
				}
			} else if _, stErr := os.Stat(bakDir); os.IsNotExist(stErr) {
				res.CleanedReplacedBackup = true
			}
		}
	}

	// Re-measure actual managed residue after cleanup.
	fromRemBytes, fromStillHas := inspectManagedResidue(fromDir)
	var bakRemBytes int64
	var bakStillHas bool
	if rec.ReplacedTargetBackup != "" {
		if _, ok := isSafeReplacedBackupDir(activeDataDir, rec.ReplacedTargetBackup); ok {
			bakRemBytes, bakStillHas = inspectManagedResidue(rec.ReplacedTargetBackup)
		}
	}

	res.RemainingBytes = fromRemBytes + bakRemBytes
	res.AllCleaned = len(res.RemainingItems) == 0 && !fromStillHas && !bakStillHas

	if res.AllCleaned {
		_ = RemovePostMigrationRecord(activeDataDir)
	} else {
		rec.KeepOld = false
		rec.CleanedOld = false
		_ = WritePostMigrationRecord(activeDataDir, rec)
	}
	return res, nil
}

// cleanManagedEntriesInDir deletes only classifyManagedTopEntry-approved files & subtrees under root.
// data_dir.json and any non-app user files (managedNone) are never touched; store.json is deleted LAST.
func cleanManagedEntriesInDir(
	root, physRoot, activeStorePath, expectedOldStoreSHA string,
	res *OldDataDirCleanupResult,
) {
	entries, err := os.ReadDir(root)
	if err != nil {
		res.RemainingItems = append(res.RemainingItems, filepath.Base(root))
		return
	}

	var deferredStoreName string
	for _, ent := range entries {
		name := ent.Name()
		kind := classifyManagedTopEntry(name)
		if kind == managedNone {
			continue
		}
		if kind == managedVolatile && !ent.IsDir() {
			continue
		}
		fullPath := filepath.Join(root, name)
		if isReparsePointPath(fullPath) || ent.Type()&os.ModeSymlink != 0 {
			res.RemainingItems = append(res.RemainingItems, name)
			continue
		}
		if strings.EqualFold(name, "store.json") && !ent.IsDir() {
			deferredStoreName = name
			continue
		}
		if !ent.IsDir() {
			if !isSafePathUnderPhysicalRoot(root, physRoot, name) {
				res.RemainingItems = append(res.RemainingItems, name)
				continue
			}
			info, stErr := os.Lstat(fullPath)
			if stErr != nil {
				continue
			}
			if removeFileBestEffort(fullPath, info.Mode()) != nil {
				res.RemainingItems = append(res.RemainingItems, name)
				continue
			}
			res.RemovedFiles++
			res.FreedBytes += info.Size()
			continue
		}
		safeRemoveManagedDirTree(root, physRoot, name, res)
	}

	if deferredStoreName != "" {
		oldStorePath := filepath.Join(root, deferredStoreName)
		if _, _, activeErr := ValidateStoreFile(activeStorePath); activeErr != nil {
			res.RemainingItems = append(res.RemainingItems, deferredStoreName)
			return
		}
		if !isSafePathUnderPhysicalRoot(root, physRoot, deferredStoreName) {
			res.RemainingItems = append(res.RemainingItems, deferredStoreName)
			return
		}
		info, stErr := os.Lstat(oldStorePath)
		if stErr != nil || info.IsDir() || info.Mode()&os.ModeSymlink != 0 || isReparsePointPath(oldStorePath) {
			res.RemainingItems = append(res.RemainingItems, deferredStoreName)
			return
		}
		if expectedOldStoreSHA != "" {
			curSHA, hErr := computeFileSHA256(oldStorePath)
			if hErr != nil || !strings.EqualFold(curSHA, expectedOldStoreSHA) {
				res.SourceStoreModified = true
				res.RemainingItems = append(res.RemainingItems, deferredStoreName)
				return
			}
		}
		if removeFileBestEffort(oldStorePath, info.Mode()) != nil {
			res.RemainingItems = append(res.RemainingItems, deferredStoreName)
			return
		}
		res.RemovedFiles++
		res.FreedBytes += info.Size()
	}
}

func safeRemoveManagedDirTree(root, physRoot, topDirName string, res *OldDataDirCleanupResult) {
	topPath := filepath.Join(root, topDirName)
	var relFiles []string
	var relDirs []string
	hadFailure := false

	_ = filepath.WalkDir(topPath, func(path string, d os.DirEntry, wErr error) error {
		if wErr != nil {
			hadFailure = true
			return nil
		}
		rel, rErr := filepath.Rel(root, path)
		if rErr != nil || rel == "." || rel == "" {
			hadFailure = true
			return nil
		}
		if isReparsePointPath(path) || d.Type()&os.ModeSymlink != 0 {
			hadFailure = true
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			relDirs = append(relDirs, rel)
			return nil
		}
		relFiles = append(relFiles, rel)
		return nil
	})

	for _, rel := range relFiles {
		if !isSafePathUnderPhysicalRoot(root, physRoot, rel) {
			hadFailure = true
			continue
		}
		p := filepath.Join(root, rel)
		info, stErr := os.Lstat(p)
		if stErr != nil {
			if !os.IsNotExist(stErr) {
				hadFailure = true
			}
			continue
		}
		if info.IsDir() || info.Mode()&os.ModeSymlink != 0 || isReparsePointPath(p) {
			hadFailure = true
			continue
		}
		if removeFileBestEffort(p, info.Mode()) != nil {
			hadFailure = true
			continue
		}
		res.RemovedFiles++
		res.FreedBytes += info.Size()
	}

	sort.Slice(relDirs, func(i, j int) bool {
		return len(relDirs[i]) > len(relDirs[j])
	})
	for _, relDir := range relDirs {
		if !isSafePathUnderPhysicalRoot(root, physRoot, relDir) {
			hadFailure = true
			continue
		}
		p := filepath.Join(root, relDir)
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			hadFailure = true
		}
	}

	if hadFailure {
		res.RemainingItems = append(res.RemainingItems, topDirName)
	}
}

func removeFileBestEffort(path string, mode os.FileMode) error {
	err := os.Remove(path)
	if err == nil || os.IsNotExist(err) {
		return nil
	}
	if mode&0o200 == 0 {
		_ = os.Chmod(path, 0o600)
		err = os.Remove(path)
		if err == nil || os.IsNotExist(err) {
			return nil
		}
	}
	return err
}

func inspectManagedResidue(dir string) (bytes int64, hasAny bool) {
	dir = cleanAbsPath(dir)
	if dir == "" {
		return 0, false
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || isReparsePointPath(dir) {
		return 0, false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, false
	}
	for _, ent := range entries {
		name := ent.Name()
		kind := classifyManagedTopEntry(name)
		if kind == managedNone {
			continue
		}
		if kind == managedVolatile && !ent.IsDir() {
			continue
		}
		p := filepath.Join(dir, name)
		if isReparsePointPath(p) || ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		hasAny = true
		if !ent.IsDir() {
			if fi, fiErr := ent.Info(); fiErr == nil {
				bytes += fi.Size()
			}
			continue
		}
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
			if !d.IsDir() {
				if fi, fiErr := d.Info(); fiErr == nil {
					bytes += fi.Size()
				}
			}
			return nil
		})
	}
	return bytes, hasAny
}

func isSafeReplacedBackupDir(activeDataDir, backupDir string) (string, bool) {
	backupDir = cleanAbsPath(backupDir)
	activeDataDir = cleanAbsPath(activeDataDir)
	if backupDir == "" || activeDataDir == "" {
		return "", false
	}
	base := strings.ToLower(filepath.Base(backupDir))
	if !strings.HasPrefix(base, replacedTargetBackupPrefix) {
		return "", false
	}
	if !samePath(filepath.Dir(backupDir), filepath.Dir(activeDataDir)) {
		return "", false
	}
	info, err := os.Lstat(backupDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || isReparsePointPath(backupDir) || hasReparseComponentUnder("", backupDir) {
		return "", false
	}
	physBak, errB := resolvePhysicalPath(backupDir)
	physAct, errA := resolvePhysicalPath(activeDataDir)
	if errB != nil || errA != nil {
		return "", false
	}
	if samePath(physBak, physAct) || isSubPath(physBak, physAct) || isSubPath(physAct, physBak) {
		return "", false
	}
	return physBak, true
}

func hasPointerFile(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(dir, DataDirPointerFileName))
	return err == nil && !info.IsDir()
}

func dirHoldsPointer(dir, standardDir string) bool {
	if hasPointerFile(dir) {
		return true
	}
	if standardDir == "" || dir == "" {
		return false
	}
	if samePath(dir, standardDir) {
		return true
	}
	if p1, err1 := resolvePhysicalPath(dir); err1 == nil {
		if p2, err2 := resolvePhysicalPath(standardDir); err2 == nil {
			return samePath(p1, p2)
		}
	}
	return false
}
