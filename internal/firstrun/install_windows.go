//go:build windows

package firstrun

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	appruntime "ddt-hub/internal/runtime"
)

// ExecuteInstall performs the selected first-run initialization (ModeInstallHere or ModeDataOnly).
func ExecuteInstall(req InstallRequest) (InstallResult, error) {
	cfg := req.Config.normalized()
	selfExe := appruntime.CleanAbsPath(req.SelfExe)
	if selfExe == "" {
		if exe, err := os.Executable(); err == nil {
			selfExe = appruntime.CleanAbsPath(exe)
		}
	}
	if selfExe == "" {
		return InstallResult{}, errors.New("无法定位当前程序路径")
	}

	known := DetectKnownUserDirs()
	if req.KnownDirsOverride != nil {
		known = *req.KnownDirsOverride
	}
	stdDir := appruntime.CleanAbsPath(req.StandardDirOverride)
	if stdDir == "" {
		stdDir = appruntime.DefaultStandardDataDir()
	}

	insp := InspectTarget(req.Mode, selfExe, req.TargetDir, cfg, known)
	if insp.Error != "" {
		return InstallResult{}, errors.New(insp.Error)
	}

	switch req.Mode {
	case ModeDataOnly:
		if err := appruntime.CheckMigrationTargetWritable(insp.DataDir); err != nil {
			return InstallResult{}, fmt.Errorf("目标数据目录不可写：%w", err)
		}
		if err := os.MkdirAll(insp.DataDir, 0o755); err != nil {
			return InstallResult{}, fmt.Errorf("创建数据目录失败：%w", err)
		}
		// Defer writing data_dir.json until account.OpenStore succeeds so an early startup
		// abort (e.g. cancelled WebView2 bootstrap) never leaves a dangling pointer to an empty dir.
		deferPointer := !insp.Portable && !appruntime.SamePath(insp.DataDir, stdDir)
		return InstallResult{
			Mode:               ModeDataOnly,
			ActiveDataDir:      insp.DataDir,
			Portable:           insp.Portable,
			DeferPointerCommit: deferPointer,
			TargetDir:          insp.TargetDir,
			TargetExe:          selfExe,
		}, nil

	case ModeInstallHere:
		// Guard against touching an active installation sharing the target data directory.
		releaseTarget, acquired, lockErr := appruntime.AcquireMigrationMutex(appruntime.MutexNameForDataDir(insp.DataDir), 0)
		if lockErr != nil {
			return InstallResult{}, fmt.Errorf("检查目标实例锁失败：%w", lockErr)
		}
		if !acquired {
			return InstallResult{}, errors.New("目标文件夹中的程序正在运行，请先关闭后再操作")
		}
		defer releaseTarget()

		if err := appruntime.CheckMigrationTargetWritable(insp.TargetDir); err != nil {
			return InstallResult{}, fmt.Errorf("目标文件夹不可写：%w", err)
		}

		// Track newly created directories so partial failure leaves zero junk behind.
		_, targetDirExistedErr := os.Stat(insp.TargetDir)
		targetDirExisted := targetDirExistedErr == nil
		_, dataDirExistedErr := os.Stat(insp.DataDir)
		dataDirExisted := dataDirExistedErr == nil

		cleanupOnFail := func() {
			if !dataDirExisted {
				_ = os.Remove(insp.DataDir) // Only removes if empty
			}
			if !targetDirExisted {
				_ = os.Remove(insp.TargetDir) // Only removes if empty
			}
		}

		if err := os.MkdirAll(insp.TargetDir, 0o755); err != nil {
			return InstallResult{}, fmt.Errorf("创建目标文件夹失败：%w", err)
		}
		if err := os.MkdirAll(insp.DataDir, 0o755); err != nil {
			cleanupOnFail()
			return InstallResult{}, fmt.Errorf("创建便携数据目录失败：%w", err)
		}

		if insp.InPlace {
			lnkErrs := createRequestedShortcuts(insp.TargetExe, insp.TargetDir, cfg, known, req.CreateDesktopLnk, req.CreateStartMenuLnk)
			releaseTarget()
			return InstallResult{
				Mode:            ModeInstallHere,
				ActiveDataDir:   insp.DataDir,
				Portable:        true,
				TargetDir:       insp.TargetDir,
				TargetExe:       insp.TargetExe,
				LaunchedNewProc: false,
				ShortcutErrors:  lnkErrs,
			}, nil
		}

		reused, err := copyExecutableVerified(selfExe, insp.TargetExe, req.ExistingExeAction)
		if err != nil {
			cleanupOnFail()
			return InstallResult{}, err
		}

		lnkErrs := createRequestedShortcuts(insp.TargetExe, insp.TargetDir, cfg, known, req.CreateDesktopLnk, req.CreateStartMenuLnk)

		// Release target mutex BEFORE spawning the installed binary so it acquires its own single-instance lock.
		releaseTarget()

		if !req.SkipLaunch {
			if err := launchInstalledExecutable(insp.TargetExe, insp.TargetDir, reused && req.ExistingExeAction == ExistingExeLaunchOnly); err != nil {
				return InstallResult{}, fmt.Errorf("程序已安放至 %s，但自动启动失败：%w", insp.TargetDir, err)
			}
		}

		return InstallResult{
			Mode:              ModeInstallHere,
			ActiveDataDir:     insp.DataDir,
			Portable:          true,
			TargetDir:         insp.TargetDir,
			TargetExe:         insp.TargetExe,
			LaunchedNewProc:   true,
			ReusedExistingExe: reused,
			ShortcutErrors:    lnkErrs,
		}, nil

	default:
		return InstallResult{}, errors.New("未知的初始化模式")
	}
}

func createRequestedShortcuts(targetExe, targetDir string, cfg Config, known KnownUserDirs, desktop, startMenu bool) []string {
	var errs []string
	lnkFile := cfg.ShortcutName + ".lnk"
	if desktop {
		if strings.TrimSpace(known.Desktop) == "" {
			errs = append(errs, "未能定位桌面目录，已跳过桌面快捷方式")
		} else if err := CreateShortcut(ShortcutSpec{
			LinkPath:    filepath.Join(known.Desktop, lnkFile),
			TargetPath:  targetExe,
			WorkingDir:  targetDir,
			Description: cfg.Description,
			IconPath:    targetExe,
			IconIndex:   0,
		}); err != nil {
			errs = append(errs, fmt.Sprintf("创建桌面快捷方式失败：%v", err))
		}
	}
	if startMenu {
		if strings.TrimSpace(known.Programs) == "" {
			errs = append(errs, "未能定位开始菜单目录，已跳过开始菜单快捷方式")
		} else if err := CreateShortcut(ShortcutSpec{
			LinkPath:    filepath.Join(known.Programs, lnkFile),
			TargetPath:  targetExe,
			WorkingDir:  targetDir,
			Description: cfg.Description,
			IconPath:    targetExe,
			IconIndex:   0,
		}); err != nil {
			errs = append(errs, fmt.Sprintf("创建开始菜单快捷方式失败：%v", err))
		}
	}
	return errs
}

func fileSHA256Hex(path string) (string, error) {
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

func copyExecutableVerified(src, dst string, action ExistingExeAction) (reused bool, err error) {
	srcHash, err := fileSHA256Hex(src)
	if err != nil {
		return false, fmt.Errorf("读取当前程序失败：%w", err)
	}
	if dstHash, dstErr := fileSHA256Hex(dst); dstErr == nil {
		if strings.EqualFold(dstHash, srcHash) {
			return true, nil
		}
		switch action {
		case ExistingExeLaunchOnly:
			return true, nil
		case ExistingExeOverwrite:
			// Explicitly confirmed by caller; proceed to atomic replacement below.
		default:
			return false, fmt.Errorf("%w: %s", ErrTargetExeDiffers, dst)
		}
	} else if !os.IsNotExist(dstErr) {
		return false, fmt.Errorf("无法读取目标程序文件：%w", dstErr)
	}

	in, err := os.Open(src)
	if err != nil {
		return false, fmt.Errorf("打开当前程序失败：%w", err)
	}
	defer in.Close()

	tmp := fmt.Sprintf("%s.setup.%d.tmp", dst, os.Getpid())
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return false, fmt.Errorf("写入目标程序临时文件失败：%w", err)
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(out, h), in)
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("复制程序文件失败：%w", copyErr)
	}
	if syncErr != nil {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("刷新程序文件到磁盘失败：%w", syncErr)
	}
	if closeErr != nil {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("关闭程序临时文件失败：%w", closeErr)
	}

	gotHash := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(gotHash, srcHash) {
		_ = os.Remove(tmp)
		return false, errors.New("程序文件完整性校验失败（SHA-256 不一致）")
	}

	if err := appruntime.AtomicReplaceFile(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("写入目标程序失败（请确认目标程序未在运行且未被拦截）：%w", err)
	}
	return false, nil
}

func installedCommand(targetExe, targetDir string, launchExisting bool) *exec.Cmd {
	// Older copies reject flags added by this wizard.
	cmd := exec.Command(targetExe)
	if !launchExisting {
		cmd.Args = append(cmd.Args, FromSetupFlag)
	}
	cmd.Dir = targetDir
	// Strip any inherited data-dir env overrides so the launched copy resolves its own portable folder.
	rawEnv := os.Environ()
	cleanEnv := make([]string, 0, len(rawEnv))
	for _, kv := range rawEnv {
		up := strings.ToUpper(kv)
		if strings.HasPrefix(up, "DDTHUB_DATA_DIR=") || strings.HasPrefix(up, "DDTHUB_DATA_DIR_PORTABLE=") {
			continue
		}
		cleanEnv = append(cleanEnv, kv)
	}
	cmd.Env = cleanEnv
	return cmd
}

func launchInstalledExecutable(targetExe, targetDir string, launchExisting bool) error {
	cmd := installedCommand(targetExe, targetDir, launchExisting)
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}
