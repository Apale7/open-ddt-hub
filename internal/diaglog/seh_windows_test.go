//go:build windows

package diaglog

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

func TestNativeDLLCrashWritesCrashLogAndGoRecoverUnaffected(t *testing.T) {
	if os.Getenv("DDTHUB_TEST_NATIVE_DLL_FAULT") == "1" {
		dir := os.Getenv("DDTHUB_TEST_CRASH_DIR")
		// Simulate -H=windowsgui Explorer launch where STD_ERROR_HANDLE is NULL (0).
		_, _, _ = procSetStdHandleDL.Call(stdErrorHandleDL, 0)
		InitMain(dir)
		SetBreadcrumb("test:go_recover_check")

		// 1. Verify recoverable Go nil-deref does NOT write anything to crash.log or break recover().
		recovered := false
		func() {
			defer func() {
				if r := recover(); r != nil {
					recovered = true
				}
			}()
			var p *int
			*p = 42
		}()
		if !recovered {
			os.Exit(99)
		}
		if got := ReadLogTail(dir, CrashLogName, 8192); got != "" {
			os.Exit(98)
		}

		// 2. Deliberately trigger an unhandled native ACCESS_VIOLATION inside ntdll.dll.
		SetBreadcrumb("test:native_dll_fault")
		modNtdll := syscall.NewLazyDLL("ntdll.dll")
		procRtlMoveMemory := modNtdll.NewProc("RtlMoveMemory")
		_, _, _ = procRtlMoveMemory.Call(0x10, 0x20, 16)
		os.Exit(97)
	}

	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestNativeDLLCrashWritesCrashLogAndGoRecoverUnaffected$")
	cmd.Env = append(os.Environ(),
		"DDTHUB_TEST_NATIVE_DLL_FAULT=1",
		"DDTHUB_TEST_CRASH_DIR="+dir,
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected child process to crash, but it exited 0; output=%s", string(out))
	}
	if exitErr, ok := err.(*exec.ExitError); ok {
		if code := exitErr.ExitCode(); code == 99 || code == 98 || code == 97 {
			t.Fatalf("child failed precondition with code %d; output=%s", code, string(out))
		}
	}

	crashText := ReadLogTail(dir, CrashLogName, 16384)
	t.Logf("captured crash.log:\n%s", crashText)
	for _, want := range []string{"0xc0000005", "TestNativeDLLCrashWritesCrashLogAndGoRecoverUnaffected", "PC="} {
		if !strings.Contains(strings.ToLower(crashText), strings.ToLower(want)) {
			t.Fatalf("expected crash.log to contain %q, got:\n%s", want, crashText)
		}
	}
}
