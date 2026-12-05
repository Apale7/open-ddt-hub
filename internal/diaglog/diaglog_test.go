package diaglog

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitizeLineAndMultiline(t *testing.T) {
	raw := `2026-12-05 [worker] failed at C:\Users\Alice\AppData\Roaming\ddt-hub?pwd=MySecret123&token=abc999 "password":"topsecret" Cookie: sid=xyz`
	got := SanitizeLine(raw, 400)
	for _, forbidden := range []string{"Alice", "MySecret123", "abc999", "topsecret", "sid=xyz"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("SanitizeLine leaked %q in %q", forbidden, got)
		}
	}
	if !strings.Contains(got, "%UserProfile%") {
		t.Fatalf("expected %%UserProfile%% redaction in %q", got)
	}

	multi := "line1 pwd=secret1\n\nline2 C:\\Users\\Bob\\foo\n"
	gotMulti := SanitizeMultiline(multi, 1024)
	if strings.Contains(gotMulti, "secret1") || strings.Contains(gotMulti, "Bob") {
		t.Fatalf("SanitizeMultiline leaked secret: %q", gotMulti)
	}
	if !strings.Contains(gotMulti, "line1") || !strings.Contains(gotMulti, "line2") {
		t.Fatalf("SanitizeMultiline lost expected content: %q", gotMulti)
	}
}

func TestRollingLogAndTailRead(t *testing.T) {
	dir := t.TempDir()
	ConfigureLogDir(dir)
	defer ConfigureLogDir("")

	RecordEvent("[test] app boot with token=secretvalue")
	RecordWorkerLine("sess12345678", "5", 4321, "[worker] stage=load_library ocx=C:\\Users\\Demo\\Flash64.ocx")
	AppendCrashEntry(dir, "worker", "panic: boom", "goroutine 1:\nC:\\Users\\Demo\\main.go:10 pwd=12345")

	appTail := ReadLogTail(dir, AppLogName, 8192)
	if !strings.Contains(appTail, "[test] app boot") || strings.Contains(appTail, "secretvalue") {
		t.Fatalf("unexpected app.log tail: %q", appTail)
	}

	workerTail := ReadLogTail(dir, WorkerLogName, 8192)
	if !strings.Contains(workerTail, "srv=5 pid=4321") || strings.Contains(workerTail, "Demo") {
		t.Fatalf("unexpected worker.log tail: %q", workerTail)
	}

	crashTail := ReadLogTail(dir, CrashLogName, 8192)
	if !strings.Contains(crashTail, "panic: boom") || strings.Contains(crashTail, "12345") || strings.Contains(crashTail, "Demo") {
		t.Fatalf("unexpected crash.log tail: %q", crashTail)
	}

	if _, err := os.Stat(filepath.Join(dir, "logs", AppLogName)); err != nil {
		t.Fatalf("expected app.log on disk: %v", err)
	}
}

func TestBestEffortFanoutIgnoresBrokenWriter(t *testing.T) {
	var okBuf strings.Builder
	fanout := &bestEffortFanout{writers: []io.Writer{errWriter{}, &okBuf}}
	if _, err := fanout.Write([]byte("hello world\n")); err != nil {
		t.Fatalf("bestEffortFanout should not return error: %v", err)
	}
	if okBuf.String() != "hello world\n" {
		t.Fatalf("second writer did not receive bytes after first failed: %q", okBuf.String())
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestQueryRecentWindowsCrashEventsSmoke(t *testing.T) {
	// Must execute cleanly on Windows without panicking or leaking handles regardless of event count.
	_ = QueryRecentWindowsCrashEvents(4)
}
