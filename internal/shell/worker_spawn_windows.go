//go:build windows

package shell

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

const (
	errFileNotFound     syscall.Errno = 2
	errPathNotFound     syscall.Errno = 3
	errAccessDenied     syscall.Errno = 5
	errInvalidHandle    syscall.Errno = 6
	errFilenameExcdRng  syscall.Errno = 206
	errVirusInfected    syscall.Errno = 225
	errVirusDeleted     syscall.Errno = 226
	longPathFallbackLen               = 248
)

var (
	procGetFileType                = modKernel32.NewProc("GetFileType")
	procGetHandleInformation       = modKernel32.NewProc("GetHandleInformation")
	procQueryFullProcessImageNameW = modKernel32.NewProc("QueryFullProcessImageNameW")
	procGetShortPathNameW          = modKernel32.NewProc("GetShortPathNameW")
)

// isUsableStdHandle checks whether a Go standard *os.File wraps a real, duplicatable Win32 handle.
// GUI processes (-H=windowsgui) launched from third-party apps (e.g. QQ FileRecv) can inherit
// closed, bogus, or pseudo std handles that make DuplicateHandle inside syscall.StartProcess fail
// with ERROR_INVALID_HANDLE.
func isUsableStdHandle(f *os.File) bool {
	if f == nil {
		return false
	}
	h := f.Fd()
	if h == 0 || h == ^uintptr(0) {
		return false
	}
	var flags uint32
	if r, _, _ := procGetHandleInformation.Call(h, uintptr(unsafe.Pointer(&flags))); r == 0 {
		return false
	}
	ft, _, _ := procGetFileType.Call(h)
	return ft != 0
}

func isExistingRegularFile(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func queryCurrentProcessImagePath() string {
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return ""
	}
	buf := make([]uint16, 1024)
	sz := uint32(len(buf))
	r, _, _ := procQueryFullProcessImageNameW.Call(
		uintptr(h),
		0,
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&sz)),
	)
	if r == 0 || sz == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:sz])
}

func getShortPathName(longPath string) string {
	if longPath == "" {
		return ""
	}
	inPtr, err := syscall.UTF16PtrFromString(longPath)
	if err != nil {
		return ""
	}
	n, _, _ := procGetShortPathNameW.Call(uintptr(unsafe.Pointer(inPtr)), 0, 0)
	if n == 0 {
		return ""
	}
	buf := make([]uint16, n+1)
	written, _, _ := procGetShortPathNameW.Call(
		uintptr(unsafe.Pointer(inPtr)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
	)
	if written == 0 || written >= uintptr(len(buf)) {
		return ""
	}
	return syscall.UTF16ToString(buf[:written])
}

func resolveExecutablePath(cached string) (resolved string, changed bool, err error) {
	if isExistingRegularFile(cached) {
		return cached, false, nil
	}
	if live := queryCurrentProcessImagePath(); isExistingRegularFile(live) {
		return live, live != cached, nil
	}
	if exe, exeErr := os.Executable(); exeErr == nil && isExistingRegularFile(exe) {
		return exe, exe != cached, nil
	}
	candidate := cached
	if candidate == "" {
		candidate = queryCurrentProcessImagePath()
	}
	return "", false, fmt.Errorf("找不到主程序文件（可能已被移动、重命名或被安全软件隔离）：%s", filepath.Clean(candidate))
}

func (m *Manager) resolveWorkerExePath() (string, error) {
	m.mu.RLock()
	cached := m.exePath
	m.mu.RUnlock()

	resolved, changed, err := resolveExecutablePath(cached)
	if err != nil {
		return "", err
	}
	if changed {
		m.mu.Lock()
		m.exePath = resolved
		m.mu.Unlock()
	}
	return resolved, nil
}

func buildWorkerCommand(exePath, shmName, reportURL, authToken string, inheritStdIO bool) (*exec.Cmd, io.WriteCloser, error) {
	cmd := exec.Command(exePath,
		"--worker",
		"--shm", shmName,
		"--report", reportURL,
		"--token", authToken,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindowFlag}
	if inheritStdIO {
		if isUsableStdHandle(os.Stdout) {
			cmd.Stdout = os.Stdout
		}
		if isUsableStdHandle(os.Stderr) {
			cmd.Stderr = os.Stderr
		}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("创建 worker stdin 管道失败: %w", err)
	}
	return cmd, stdin, nil
}

func startWorkerCmd(exePath, shmName, reportURL, authToken string) (*exec.Cmd, io.WriteCloser, error) {
	cmd, stdin, err := buildWorkerCommand(exePath, shmName, reportURL, authToken, true)
	if err != nil {
		return nil, nil, err
	}
	startErr := cmd.Start()
	if startErr == nil {
		return cmd, stdin, nil
	}
	_ = stdin.Close()

	// Retry once without inherited stdout/stderr if std handle duplication failed.
	if (cmd.Stdout != nil || cmd.Stderr != nil) && errors.Is(startErr, errInvalidHandle) {
		if cmd2, stdin2, pipeErr := buildWorkerCommand(exePath, shmName, reportURL, authToken, false); pipeErr == nil {
			if err2 := cmd2.Start(); err2 == nil {
				return cmd2, stdin2, nil
			} else {
				_ = stdin2.Close()
				startErr = err2
			}
		}
	}

	// Retry with 8.3 short path when path exceeds legacy MAX_PATH.
	if len(exePath) >= longPathFallbackLen || errors.Is(startErr, errFilenameExcdRng) || errors.Is(startErr, errPathNotFound) {
		if shortExe := getShortPathName(exePath); shortExe != "" && shortExe != exePath {
			if cmd3, stdin3, pipeErr := buildWorkerCommand(shortExe, shmName, reportURL, authToken, false); pipeErr == nil {
				if err3 := cmd3.Start(); err3 == nil {
					return cmd3, stdin3, nil
				} else {
					_ = stdin3.Close()
					startErr = err3
				}
			}
		}
	}

	return nil, nil, formatWorkerStartError(startErr)
}

func formatWorkerStartError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, errVirusInfected), errors.Is(err, errVirusDeleted):
		return fmt.Errorf("启动账号子进程失败（被安全软件拦截或隔离，请将本程序加入信任区或移出 QQ 接收目录后重试）: %w", err)
	case errors.Is(err, errAccessDenied), errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("启动账号子进程失败（访问被拒绝，可能被安全软件或系统权限拦截）: %w", err)
	case errors.Is(err, errFileNotFound), errors.Is(err, errPathNotFound), errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("启动账号子进程失败（找不到程序文件，可能已被移动或安全软件隔离）: %w", err)
	case errors.Is(err, errInvalidHandle):
		return fmt.Errorf("启动账号子进程失败（系统标准输出句柄无效）: %w", err)
	default:
		return fmt.Errorf("启动账号子进程失败: %w", err)
	}
}
