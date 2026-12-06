package diaglog

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

const (
	defaultRingMaxEntries = 80
	defaultLineMaxRunes   = 400
	maxRollingFileBytes   = 512 * 1024
	AppLogName            = "app.log"
	WorkerLogName         = "worker.log"
	CrashLogName          = "crash.log"
)

var (
	initMainOnce sync.Once
	globalMu     sync.RWMutex
	globalDir    string

	globalRing   = newRingBuffer(defaultRingMaxEntries)
	appFileLog   = &rollingFileLogger{}
	workerLog    = &rollingFileLogger{}
)

type ringBuffer struct {
	mu      sync.Mutex
	max     int
	entries []string
	partial strings.Builder
}

func newRingBuffer(max int) *ringBuffer {
	if max <= 0 {
		max = defaultRingMaxEntries
	}
	return &ringBuffer{max: max}
}

func (b *ringBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, ch := range string(p) {
		if ch == '\n' {
			b.pushLocked(b.partial.String())
			b.partial.Reset()
			continue
		}
		if ch != '\r' {
			b.partial.WriteRune(ch)
		}
	}
	return len(p), nil
}

func (b *ringBuffer) RecordLine(line string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pushLocked(line)
}

func (b *ringBuffer) pushLocked(raw string) {
	clean := SanitizeLine(raw, defaultLineMaxRunes)
	if clean == "" {
		return
	}
	if len(b.entries) >= b.max {
		copy(b.entries, b.entries[1:])
		b.entries[len(b.entries)-1] = clean
		return
	}
	b.entries = append(b.entries, clean)
}

func (b *ringBuffer) Snapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.entries))
	copy(out, b.entries)
	return out
}

type rollingFileLogger struct {
	mu       sync.Mutex
	path     string
	maxBytes int64
	partial  strings.Builder
}

func (r *rollingFileLogger) Configure(path string, maxBytes int64) {
	if maxBytes <= 0 {
		maxBytes = maxRollingFileBytes
	}
	r.mu.Lock()
	r.path = path
	r.maxBytes = maxBytes
	r.mu.Unlock()
}

func (r *rollingFileLogger) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ch := range string(p) {
		if ch == '\n' {
			r.appendLocked(r.partial.String())
			r.partial.Reset()
			continue
		}
		if ch != '\r' {
			r.partial.WriteRune(ch)
		}
	}
	return len(p), nil
}

func (r *rollingFileLogger) AppendLine(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.appendLocked(line)
}

func (r *rollingFileLogger) appendLocked(raw string) {
	if r.path == "" {
		return
	}
	clean := SanitizeLine(raw, 1024)
	if clean == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o755); err != nil {
		return
	}
	if r.maxBytes > 0 {
		if st, err := os.Stat(r.path); err == nil && st.Size() >= r.maxBytes {
			bak := r.path + ".1"
			_ = os.Remove(bak)
			_ = os.Rename(r.path, bak)
		}
	}
	f, err := os.OpenFile(r.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(clean + "\n")
	_ = f.Close()
}

// bestEffortFanout writes to every target independently so an invalid Windows GUI stderr handle
// never short-circuits in-memory or file logging (unlike io.MultiWriter).
type bestEffortFanout struct {
	writers []io.Writer
}

func (f *bestEffortFanout) Write(p []byte) (int, error) {
	for _, w := range f.writers {
		if w != nil {
			_, _ = w.Write(p)
		}
	}
	return len(p), nil
}

// LogDir returns the persistent diagnostic log directory under dataDir.
func LogDir(dataDir string) string {
	d := strings.TrimSpace(dataDir)
	if d == "" {
		return ""
	}
	return filepath.Join(d, "logs")
}

// DataDir returns the currently configured diagnostic data directory (if initialized).
func DataDir() string {
	globalMu.RLock()
	defer globalMu.RUnlock()
	return globalDir
}

// InitMain configures persistent rolling file logs (app.log, worker.log), Go crash output (crash.log),
// native SEH crash fallback, and best-effort standard logger capture for the main shell process.
func InitMain(dataDir string) {
	initMainOnce.Do(func() {
		ConfigureLogDir(dataDir)
		prev := log.Writer()
		if prev == nil {
			prev = os.Stderr
		}
		log.SetOutput(&bestEffortFanout{
			writers: []io.Writer{globalRing, appFileLog, prev},
		})
		if strings.TrimSpace(dataDir) != "" {
			installCrashFile(dataDir, "main")
		}
	})
}

// ConfigureLogDir updates the on-disk log destination directory (also useful in tests).
func ConfigureLogDir(dataDir string) {
	d := strings.TrimSpace(dataDir)
	globalMu.Lock()
	globalDir = d
	globalMu.Unlock()
	if d == "" {
		appFileLog.Configure("", maxRollingFileBytes)
		workerLog.Configure("", maxRollingFileBytes)
		return
	}
	dir := LogDir(d)
	_ = os.MkdirAll(dir, 0o755)
	appFileLog.Configure(filepath.Join(dir, AppLogName), maxRollingFileBytes)
	workerLog.Configure(filepath.Join(dir, WorkerLogName), maxRollingFileBytes)
}

// InitWorker configures Go crash output and native SEH/VCH crash fallback for a --worker subprocess.
func InitWorker(dataDir string) {
	initSubprocessCrash(dataDir, "worker")
}

// InitLiveCanvas configures Go crash output and native SEH/VCH crash fallback for a --live-canvas subprocess.
func InitLiveCanvas(dataDir string) {
	initSubprocessCrash(dataDir, "live-canvas")
}

func initSubprocessCrash(dataDir, role string) {
	d := strings.TrimSpace(dataDir)
	if d == "" {
		return
	}
	globalMu.Lock()
	globalDir = d
	globalMu.Unlock()
	installCrashFile(d, role)
}

func installCrashFile(dataDir, role string) {
	dir := LogDir(dataDir)
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	crashPath := filepath.Join(dir, CrashLogName)
	if st, err := os.Stat(crashPath); err == nil && st.Size() >= maxRollingFileBytes {
		bak := crashPath + ".1"
		_ = os.Remove(bak)
		_ = os.Rename(crashPath, bak)
	}
	if f, err := os.OpenFile(crashPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		_ = debug.SetCrashOutput(f, debug.CrashOptions{})
		_ = f.Close()
	}
	installNativeCrashFallback(crashPath, role)
}

// AppendCrashEntry writes a structured sanitized crash/panic record into <dataDir>/logs/crash.log.
func AppendCrashEntry(dataDir, role, title, body string) {
	d := strings.TrimSpace(dataDir)
	if d == "" {
		d = DataDir()
	}
	if d == "" {
		return
	}
	dir := LogDir(d)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	crashPath := filepath.Join(dir, CrashLogName)
	if st, err := os.Stat(crashPath); err == nil && st.Size() >= maxRollingFileBytes {
		bak := crashPath + ".1"
		_ = os.Remove(bak)
		_ = os.Rename(crashPath, bak)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "=== [%s] %s pid=%d breadcrumb=%s %s ===\n",
		time.Now().Format("2006-01-02 15:04:05.000"),
		role, os.Getpid(), CurrentBreadcrumb(), SanitizeLine(title, 200))
	if cleanBody := SanitizeMultiline(body, 32*1024); cleanBody != "" {
		b.WriteString(cleanBody)
		b.WriteByte('\n')
	}
	b.WriteString("=== END ===\n")

	f, err := os.OpenFile(crashPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(b.String())
	_ = f.Close()
}

// RecordEvent records a sanitized timestamped event to both the in-memory ring buffer and app.log.
func RecordEvent(format string, args ...any) {
	msg := strings.TrimSpace(fmt.Sprintf(format, args...))
	if msg == "" {
		return
	}
	now := time.Now()
	globalRing.RecordLine(now.Format("15:04:05") + " " + msg)
	appFileLog.AppendLine(now.Format("2006-01-02 15:04:05.000") + " " + msg)
}

// RecordWorkerLine appends a sanitized line captured from a worker subprocess into worker.log.
func RecordWorkerLine(sessID, srvKey string, pid int, rawLine string) {
	clean := SanitizeLine(rawLine, 800)
	if clean == "" {
		return
	}
	shortSess := sessID
	if len(shortSess) > 8 {
		shortSess = shortSess[:8]
	}
	ts := time.Now().Format("2006-01-02 15:04:05.000")
	entry := fmt.Sprintf("%s [w:%s srv=%s pid=%d] %s", ts, shortSess, srvKey, pid, clean)
	workerLog.AppendLine(entry)
}

// SnapshotRing returns a copy of the recent in-memory diagnostic ring buffer lines.
func SnapshotRing() []string {
	return globalRing.Snapshot()
}

// ReadLogTail reads up to maxBytes from the tail of <dataDir>/logs/<fileName> (falling back to .1 backup
// for additional recent context) and returns privacy-sanitized multiline text.
func ReadLogTail(dataDir, fileName string, maxBytes int) string {
	dir := LogDir(dataDir)
	if dir == "" || fileName == "" {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = 48 * 1024
	}
	curPath := filepath.Join(dir, fileName)
	bakPath := curPath + ".1"

	cur := readFileTailRaw(curPath, maxBytes)
	var combined string
	if len(cur) < maxBytes {
		if bak := readFileTailRaw(bakPath, maxBytes-len(cur)); len(bak) > 0 {
			combined = string(bak) + "\n" + string(cur)
		} else {
			combined = string(cur)
		}
	} else {
		combined = string(cur)
	}
	return SanitizeMultiline(combined, maxBytes)
}

func readFileTailRaw(path string, maxBytes int) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() || st.Size() <= 0 {
		return nil
	}
	size := st.Size()
	readLen := int64(maxBytes)
	if readLen <= 0 || readLen > size {
		readLen = size
	}
	if size > readLen {
		if _, err := f.Seek(size-readLen, io.SeekStart); err != nil {
			return nil
		}
	}
	buf := make([]byte, readLen)
	n, _ := io.ReadFull(f, buf)
	return buf[:n]
}
