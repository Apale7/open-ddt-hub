//go:build windows

package shell

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsUsableStdHandle(t *testing.T) {
	if isUsableStdHandle(nil) {
		t.Fatal("expected nil *os.File to be unusable")
	}
	if isUsableStdHandle(os.NewFile(0, "zero")) {
		t.Fatal("expected handle 0 to be unusable")
	}
	if isUsableStdHandle(os.NewFile(^uintptr(0), "invalid")) {
		t.Fatal("expected INVALID_HANDLE_VALUE to be unusable")
	}
	if isUsableStdHandle(os.NewFile(0x10004, "bogus")) {
		t.Fatal("expected bogus handle to be unusable")
	}

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open os.DevNull: %v", err)
	}
	defer devNull.Close()
	if !isUsableStdHandle(devNull) {
		t.Fatal("expected real DevNull file handle to be usable")
	}
}

func TestResolveExecutablePathRecoversMovedPath(t *testing.T) {
	live := queryCurrentProcessImagePath()
	if live == "" {
		t.Fatal("queryCurrentProcessImagePath returned empty string")
	}
	resolved, changed, err := resolveExecutablePath(live)
	if err != nil {
		t.Fatalf("resolveExecutablePath(live) failed: %v", err)
	}
	if changed || !strings.EqualFold(resolved, live) {
		t.Fatalf("expected unchanged %q, got %q (changed=%v)", live, resolved, changed)
	}

	stale := filepath.Join(t.TempDir(), "Tencent Files", "26620000", "missing.exe")
	resolved, changed, err = resolveExecutablePath(stale)
	if err != nil {
		t.Fatalf("resolveExecutablePath(stale) failed: %v", err)
	}
	if !changed || !strings.EqualFold(resolved, live) {
		t.Fatalf("expected recovery to %q (changed=true), got %q (changed=%v)", live, resolved, changed)
	}
}

func TestFormatWorkerStartError(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{errVirusInfected, "安全软件拦截"},
		{errAccessDenied, "访问被拒绝"},
		{errFileNotFound, "找不到程序文件"},
		{errInvalidHandle, "标准输出句柄无效"},
		{errors.New("other"), "启动账号子进程失败: other"},
	}
	for _, tc := range cases {
		got := formatWorkerStartError(tc.err).Error()
		if !strings.Contains(got, tc.want) {
			t.Errorf("formatWorkerStartError(%v) = %q, want substring %q", tc.err, got, tc.want)
		}
	}
}

func TestStartWorkerCmdSpaceAndChinesePath(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not in PATH")
	}
	tmp := t.TempDir()
	srcPath := filepath.Join(tmp, "worker_stub.go")
	src := `package main
import (
	"bufio"
	"fmt"
	"os"
	"strings"
)
func main() {
	for _, a := range os.Args[1:] {
		if a == "--worker" {
			fmt.Fprintln(os.Stderr, "[worker] stub boot ok")
			sc := bufio.NewScanner(os.Stdin)
			if sc.Scan() && strings.Contains(sc.Text(), "test_shm") {
				os.Exit(0)
			}
			os.Exit(2)
		}
	}
	os.Exit(3)
}
`
	if err := os.WriteFile(srcPath, []byte(src), 0o644); err != nil {
		t.Fatalf("write stub: %v", err)
	}

	targetDir := filepath.Join(tmp, "Tencent Files", "26620000", "中文目录 测试")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	exePath := filepath.Join(targetDir, "DDTHub 测试.exe")
	buildCmd := exec.Command("go", "build", "-ldflags", "-H=windowsgui", "-o", exePath, srcPath)
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build stub failed: %v\n%s", err, string(out))
	}

	cmd, stdin, outR, err := startWorkerCmd(exePath, "test_shm", "http://127.0.0.1:1/report")
	if err != nil {
		t.Fatalf("startWorkerCmd failed: %v", err)
	}
	for _, arg := range cmd.Args {
		if arg == "--token" {
			t.Fatalf("worker command line must not pass --token: %v", cmd.Args)
		}
	}
	cap := startWorkerOutputCapture("sess-test", "5", cmd.Process.Pid, outR)
	if _, err := stdin.Write([]byte("{\"shm\":\"test_shm\"}\n")); err != nil {
		t.Fatalf("stdin write failed: %v", err)
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("worker exited with error: %v", err)
	}
	cap.Wait(time.Second)
	if got := cap.LastSummary(); !strings.Contains(got, "[worker] stub boot ok") {
		t.Fatalf("expected captured GUI worker stderr line, got %q", got)
	}
}
