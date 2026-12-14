//go:build !windows

package runtime

import (
	"errors"
	"os"
	"path/filepath"
)

func atomicReplaceFile(tmp, dst string) error {
	return os.Rename(tmp, dst)
}

func isReparsePointPath(p string) bool {
	info, err := os.Lstat(p)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func hasReparseComponentUnder(_, candidate string) bool {
	return isReparsePointPath(candidate)
}

func resolvePhysicalPath(p string) (string, error) {
	clean := cleanAbsPath(p)
	if clean == "" {
		return "", errors.New("空路径")
	}
	if real, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(real), nil
	}
	return clean, nil
}

func diskFreeBytes(path string) (uint64, error) {
	return 0, errors.New("unsupported platform")
}

func isProtectedSystemPath(path string) bool {
	return false
}

func IsDataDirMigrationInProgress() bool {
	return false
}

func AcquireMigrationMutex(name string, waitMs uint32) (func(), bool, error) {
	return func() {}, true, nil
}

func ShowMigrationInProgressNotice() {}

func PickFolderNative(ownerHWND uintptr, title, initialDir string) (string, error) {
	return "", errors.New("当前系统不支持此目录选择对话框")
}

func EnsureDataDirReadyAtStartup() (string, bool) {
	return DefaultDataDir(), false
}

func SpawnDataDirMigrationHelper(opts DataDirMigrationOptions) error {
	return errors.New("当前系统不支持自动迁移重启")
}

func RunDataDirMigrationHelper(opts DataDirMigrationOptions) int {
	return 1
}
