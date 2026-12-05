//go:build windows

package shell

import (
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"ddt-hub/internal/version"

	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows/registry"
)

const (
	diagLogMaxEntries = 30
	diagLogMaxRunes   = 220
)

var (
	reDiagUserPath = regexp.MustCompile(`(?i)[a-z]:\\users\\[^\\/\s"']+`)
	reDiagSecretKV = regexp.MustCompile(`(?i)\b(pwd|password|pass|key|ticket|token|secret|cookie|session_id|access_key|secret_key)=([^&\s"']+)`)

	diagCaptureOnce sync.Once
	globalDiagLog   = newDiagRingBuffer(diagLogMaxEntries)
)

type diagRingBuffer struct {
	mu      sync.Mutex
	max     int
	entries []string
	partial strings.Builder
}

func newDiagRingBuffer(max int) *diagRingBuffer {
	if max <= 0 {
		max = diagLogMaxEntries
	}
	return &diagRingBuffer{max: max}
}

// Write mirrors standard log output into the bounded in-memory ring buffer.
func (b *diagRingBuffer) Write(p []byte) (int, error) {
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

// Record appends a single event line (prefixing current local HH:MM:SS) into the ring buffer.
func (b *diagRingBuffer) Record(msg string) {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	ts := time.Now().Format("15:04:05")
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pushLocked(ts + " " + msg)
}

func (b *diagRingBuffer) pushLocked(raw string) {
	clean := sanitizeDiagText(raw)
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

func (b *diagRingBuffer) Snapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.entries))
	copy(out, b.entries)
	return out
}

// InstallDiagLogCapture tees Go's standard logger output into the in-memory sanitized diagnostic ring buffer.
func InstallDiagLogCapture() {
	diagCaptureOnce.Do(func() {
		prev := log.Writer()
		if prev == nil {
			prev = os.Stderr
		}
		log.SetOutput(io.MultiWriter(prev, globalDiagLog))
	})
}

func recordDiagEvent(format string, args ...any) {
	globalDiagLog.Record(fmt.Sprintf(format, args...))
}

func sanitizeDiagText(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		s = replaceCaseInsensitive(s, home, "%UserProfile%")
	}
	s = reDiagUserPath.ReplaceAllString(s, `%UserProfile%`)
	s = reDiagSecretKV.ReplaceAllString(s, `$1=***`)
	runes := []rune(s)
	if len(runes) > diagLogMaxRunes {
		s = string(runes[:diagLogMaxRunes-1]) + "…"
	}
	return s
}

func replaceCaseInsensitive(src, oldSub, newSub string) string {
	if oldSub == "" {
		return src
	}
	lowerSrc := strings.ToLower(src)
	lowerOld := strings.ToLower(oldSub)
	var b strings.Builder
	start := 0
	for {
		idx := strings.Index(lowerSrc[start:], lowerOld)
		if idx < 0 {
			b.WriteString(src[start:])
			break
		}
		b.WriteString(src[start : start+idx])
		b.WriteString(newSub)
		start += idx + len(oldSub)
	}
	return b.String()
}

func collectWindowsOSDesc(fallbackBuild string) string {
	product := "Windows"
	displayVer := ""
	build := strings.TrimSpace(fallbackBuild)

	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err == nil {
		if v, _, err := k.GetStringValue("ProductName"); err == nil && strings.TrimSpace(v) != "" {
			product = strings.TrimSpace(v)
		}
		if v, _, err := k.GetStringValue("DisplayVersion"); err == nil && strings.TrimSpace(v) != "" {
			displayVer = strings.TrimSpace(v)
		} else if v, _, err := k.GetStringValue("ReleaseId"); err == nil && strings.TrimSpace(v) != "" {
			displayVer = strings.TrimSpace(v)
		}
		if build == "" {
			if v, _, err := k.GetStringValue("CurrentBuildNumber"); err == nil {
				build = strings.TrimSpace(v)
			}
		}
		_ = k.Close()
	}

	if bn, err := strconv.Atoi(build); err == nil && bn >= 22000 {
		product = strings.Replace(product, "Windows 10", "Windows 11", 1)
	}
	var parts []string
	parts = append(parts, product)
	if displayVer != "" {
		parts = append(parts, displayVer)
	}
	if build != "" {
		parts = append(parts, "Build "+build)
	}
	return strings.Join(parts, " ")
}

func boolCN(v bool) string {
	if v {
		return "开"
	}
	return "关"
}

type diagEnvInfo struct {
	OSBuild  string
	Screen   string
	DPI      int
	Monitors int
}

func collectDiagEnvInfo() diagEnvInfo {
	var env diagEnvInfo
	const (
		smCXScreen  = 0
		smCYScreen  = 1
		smCMonitors = 80
	)
	procGSM := modUser32.NewProc("GetSystemMetrics")
	procDPI := modUser32.NewProc("GetDpiForSystem")
	w, _, _ := procGSM.Call(smCXScreen)
	h, _, _ := procGSM.Call(smCYScreen)
	if w > 0 && h > 0 {
		env.Screen = fmt.Sprintf("%dx%d", w, h)
	}
	mon, _, _ := procGSM.Call(smCMonitors)
	if mon > 0 {
		env.Monitors = int(mon)
	}
	dpi, _, _ := procDPI.Call()
	if dpi > 0 {
		env.DPI = int(dpi)
	}
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err == nil {
		if build, _, err := k.GetStringValue("CurrentBuildNumber"); err == nil {
			env.OSBuild = strings.TrimSpace(build)
		} else if build, _, err := k.GetStringValue("CurrentBuild"); err == nil {
			env.OSBuild = strings.TrimSpace(build)
		}
		_ = k.Close()
	}
	return env
}

// BuildDiagnosticsText constructs a privacy-sanitized, single-paste diagnostic summary
// suitable for sharing with support/developers when troubleshooting user bug reports.
func (m *Manager) BuildDiagnosticsText() string {
	st := m.State()
	env := collectDiagEnvInfo()
	osDesc := collectWindowsOSDesc(env.OSBuild)

	wvVer := "未检测到"
	if v, err := webviewloader.GetInstalledVersion(); err == nil && strings.TrimSpace(v) != "" {
		wvVer = strings.TrimSpace(v)
	}

	var b strings.Builder
	installShort := m.appendProDiagnostics(&b, st)

	modeText := "标准模式"
	if st.Runtime.Portable {
		modeText = "便携模式"
	}

	dpiPct := 100
	if env.DPI > 0 {
		dpiPct = (env.DPI*100 + 48) / 96
	}
	screenText := env.Screen
	if screenText == "" {
		screenText = "-"
	}
	monCount := env.Monitors
	if monCount <= 0 {
		monCount = 1
	}

	ocxState := "未就绪"
	if st.Runtime.OCXReady {
		ocxState = "已就绪"
	}
	ocxSrc := "外部"
	switch st.Runtime.OCXSource {
	case "builtin":
		ocxSrc = "内置"
	case "imported":
		ocxSrc = "本地导入"
	case "system":
		ocxSrc = "系统级"
	default:
		if st.Runtime.BundledOCX {
			ocxSrc = "内置"
		}
	}
	if st.Runtime.OCXVersion != "" {
		ocxSrc += " v" + st.Runtime.OCXVersion
	}
	ocxPath := sanitizeDiagText(st.Runtime.OCXPath)
	if ocxPath == "" {
		ocxPath = "期待目录=" + sanitizeDiagText(st.Runtime.OCXExpectDir)
	}
	dataDir := sanitizeDiagText(st.Runtime.DataDir)
	if dataDir == "" {
		dataDir = "-"
	}

	p := st.Preferences
	sidebarState := fmt.Sprintf("%dpx(%s)", p.SidebarWidth, func() string {
		if p.SidebarCollapsed {
			return "折叠"
		}
		return "展开"
	}())

	powerTableDesc := boolCN(p.PowerTableEnabled)
	if p.PowerTableEnabled {
		powerTableDesc = fmt.Sprintf("开(%s)", p.PowerTableMode)
	}
	heightGuideDesc := boolCN(p.HeightGuidesEnabled)
	if p.HeightGuidesEnabled {
		heightGuideDesc = fmt.Sprintf("开(%d等分)", p.HeightGuidesDivisions)
	}
	speedDesc := fmt.Sprintf("%s(%.2gx/%s)", boolCN(p.SpeedEnabled), p.SpeedMultiplier, p.SpeedScope)

	b.WriteString("[DDT Hub 诊断信息]\n")
	fmt.Fprintf(&b, "版本: v%s | 模式: %s | 安装ID: %s | 时间: %s\n",
		version.Current(), modeText, installShort, time.Now().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "系统: %s (%s/%s) | 屏幕: %s | DPI: %d (%d%%) | 显示器: %d台\n",
		osDesc, runtime.GOOS, runtime.GOARCH, screenText, env.DPI, dpiPct, monCount)
	fmt.Fprintf(&b, "组件: WebView2 %s | Flash OCX: %s(%s, %s) | 数据目录: %s\n",
		wvVer, ocxState, ocxSrc, ocxPath, dataDir)
	fmt.Fprintf(&b, "窗口: preset=%s (%dx%d, 最大化=%s) | 侧栏: %s | 画质: %s | 后台同步: %s | 字体增强: %s\n",
		p.WindowPreset, p.WindowWidth, p.WindowHeight, boolCN(p.WindowMaximized), sidebarState, p.FlashQuality, p.BackgroundSyncMode, boolCN(p.FontEnhance))
	fmt.Fprintf(&b, "辅助: 变速=%s | 标尺=%s | 辅助线=%s | 高度线=%s | 力度表=%s | 静音=%s/跟随=%s/出手=%s\n",
		speedDesc, boolCN(p.RulerEnabled), boolCN(p.GuidesEnabled), heightGuideDesc, powerTableDesc,
		boolCN(p.GlobalMute), boolCN(p.AudioFollow), boolCN(p.TurnAlertEnabled))
	m.appendProOverviewDiag(&b, st)

	if len(st.Sessions) > 0 {
		b.WriteString("会话状态(已脱敏):\n")
		for i, s := range st.Sessions {
			act := ""
			if s.Active {
				act = " *激活"
			}
			line := fmt.Sprintf("  #%d [%s/%s] stage=%s tcpKey=%v inRoom=%v inBattle=%v speed=%.2gx%s",
				i+1, s.Channel, s.ServerKey, s.Stage, s.TCPKeyReady, s.InRoom, s.InBattle, s.EffectiveSpeed, act)
			if s.Error != "" {
				line += fmt.Sprintf(" err=%q", sanitizeDiagText(s.Error))
			}
			b.WriteString(line + "\n")
		}
	}

	logs := globalDiagLog.Snapshot()
	if len(logs) > 0 {
		start := 0
		if len(logs) > 20 {
			start = len(logs) - 20
		}
		recent := logs[start:]
		fmt.Fprintf(&b, "近期日志(最近%d条，已脱敏):\n", len(recent))
		for _, entry := range recent {
			b.WriteString("  " + entry + "\n")
		}
	}

	return strings.TrimRight(b.String(), "\n")
}
