//go:build windows

package shell

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"ddt-hub/internal/diaglog"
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

func buildWorkerCommand(exePath, shmName, reportURL string, attachOutputPipe bool) (*exec.Cmd, io.WriteCloser, *os.File, *os.File, error) {
	cmd := exec.Command(exePath,
		"--worker",
		"--shm", shmName,
		"--report", reportURL,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindowFlag}

	var outR, outW *os.File
	if attachOutputPipe {
		if r, w, pErr := os.Pipe(); pErr == nil {
			outR, outW = r, w
			cmd.Stdout = outW
			cmd.Stderr = outW
		}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		if outR != nil {
			_ = outR.Close()
		}
		if outW != nil {
			_ = outW.Close()
		}
		return nil, nil, nil, nil, fmt.Errorf("创建 worker stdin 管道失败: %w", err)
	}
	return cmd, stdin, outR, outW, nil
}

func startWorkerCmd(exePath, shmName, reportURL string) (*exec.Cmd, io.WriteCloser, *os.File, error) {
	tryStart := func(targetExe string, withPipe bool) (*exec.Cmd, io.WriteCloser, *os.File, error) {
		cmd, stdin, outR, outW, err := buildWorkerCommand(targetExe, shmName, reportURL, withPipe)
		if err != nil {
			return nil, nil, nil, err
		}
		startErr := cmd.Start()
		if outW != nil {
			// Parent closes write end immediately after child inherits it so outR observes EOF on child exit.
			_ = outW.Close()
		}
		if startErr == nil {
			return cmd, stdin, outR, nil
		}
		_ = stdin.Close()
		if outR != nil {
			_ = outR.Close()
		}
		return nil, nil, nil, startErr
	}

	cmd, stdin, outR, startErr := tryStart(exePath, true)
	if startErr == nil {
		return cmd, stdin, outR, nil
	}

	// Retry once without output pipe if std handle duplication failed.
	if errors.Is(startErr, errInvalidHandle) {
		if cmd2, stdin2, outR2, err2 := tryStart(exePath, false); err2 == nil {
			return cmd2, stdin2, outR2, nil
		} else {
			startErr = err2
		}
	}

	// Retry with 8.3 short path when path exceeds legacy MAX_PATH.
	if len(exePath) >= longPathFallbackLen || errors.Is(startErr, errFilenameExcdRng) || errors.Is(startErr, errPathNotFound) {
		if shortExe := getShortPathName(exePath); shortExe != "" && shortExe != exePath {
			if cmd3, stdin3, outR3, err3 := tryStart(shortExe, true); err3 == nil {
				return cmd3, stdin3, outR3, nil
			} else if errors.Is(err3, errInvalidHandle) {
				if cmd4, stdin4, outR4, err4 := tryStart(shortExe, false); err4 == nil {
					return cmd4, stdin4, outR4, nil
				} else {
					startErr = err4
				}
			} else {
				startErr = err3
			}
		}
	}

	return nil, nil, nil, formatWorkerStartError(startErr)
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

const maxWorkerCaptureLines = 40

type workerOutputCapture struct {
	mu    sync.Mutex
	lines []string
	done  chan struct{}
}

func startWorkerOutputCapture(sessID, srvKey string, pid int, outR *os.File) *workerOutputCapture {
	done := make(chan struct{})
	c := &workerOutputCapture{done: done}
	if outR == nil {
		close(done)
		return c
	}
	mirrorStderr := isUsableStdHandle(os.Stderr)
	go func() {
		defer close(done)
		defer outR.Close()
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 0, 16*1024), 256*1024)
		for sc.Scan() {
			raw := sc.Text()
			if mirrorStderr {
				_, _ = os.Stderr.WriteString(raw + "\n")
			}
			diaglog.RecordWorkerLine(sessID, srvKey, pid, raw)
			// Routine focus transitions belong in worker.log, not the exit error summary.
			if strings.Contains(raw, "[focus] at=") {
				continue
			}
			clean := diaglog.SanitizeLine(raw, 220)
			if clean == "" {
				continue
			}
			c.mu.Lock()
			if len(c.lines) >= maxWorkerCaptureLines {
				copy(c.lines, c.lines[1:])
				c.lines[len(c.lines)-1] = clean
			} else {
				c.lines = append(c.lines, clean)
			}
			c.mu.Unlock()
		}
	}()
	return c
}

func (c *workerOutputCapture) Wait(timeout time.Duration) {
	if c == nil || c.done == nil {
		return
	}
	if timeout <= 0 {
		<-c.done
		return
	}
	select {
	case <-c.done:
	case <-time.After(timeout):
	}
}

func (c *workerOutputCapture) LastSummary() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.lines) == 0 {
		return ""
	}
	// Prefer a panic / exception headline if present near the tail; otherwise return the last 2 breadcrumbs.
	for i := len(c.lines) - 1; i >= 0; i-- {
		low := strings.ToLower(c.lines[i])
		if strings.Contains(low, "panic:") || strings.Contains(low, "fatal") || strings.Contains(low, "exception 0x") || strings.Contains(low, "runtime:") {
			return c.lines[i]
		}
	}
	if len(c.lines) >= 2 {
		return c.lines[len(c.lines)-2] + " -> " + c.lines[len(c.lines)-1]
	}
	return c.lines[len(c.lines)-1]
}

func formatWorkerExitError(err error) string {
	if err == nil {
		return "exit code 0"
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code := exitErr.ExitCode()
		u32 := uint32(code)
		if u32 >= 0x80000000 {
			return fmt.Sprintf("exit code 0x%08X (%d)", u32, int32(u32))
		}
		return fmt.Sprintf("exit code %d", code)
	}
	return err.Error()
}
