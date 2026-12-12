//go:build windows

package shell

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"ddt-hub/internal/diaglog"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/version"

	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows/registry"
)

const (
	diagLogMaxEntries = 30
	diagLogMaxRunes   = 220
)

var (
	diagCaptureOnce sync.Once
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

// InstallDiagLogCapture ensures Go's standard logger is tee'd into the persistent sanitized diagnostic log
// and in-memory ring buffer without being short-circuited by invalid Windows GUI stderr handles.
func InstallDiagLogCapture() {
	diagCaptureOnce.Do(func() {
		diaglog.InitMain(diaglog.DataDir())
	})
}

func recordDiagEvent(format string, args ...any) {
	diaglog.RecordEvent(format, args...)
}

func sanitizeDiagText(s string) string {
	return diaglog.SanitizeLine(s, diagLogMaxRunes)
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
	OSBuild     string
	Screen      string
	DPI         int
	Monitors    int
	LogicalCPUs int
	TotalRAMMB  uint64
	AvailRAMMB  uint64
}

type memoryStatusEx struct {
	DwLength                uint32
	DwMemoryLoad            uint32
	UllTotalPhys            uint64
	UllAvailPhys            uint64
	UllTotalPageFile        uint64
	UllAvailPageFile        uint64
	UllTotalVirtual         uint64
	UllAvailVirtual         uint64
	UllAvailExtendedVirtual uint64
}

var procGlobalMemoryStatusExDiag = modKernel32.NewProc("GlobalMemoryStatusEx")

func collectHostMemoryMB() (totalMB, availMB uint64) {
	if procGlobalMemoryStatusExDiag.Find() != nil {
		return 0, 0
	}
	var ms memoryStatusEx
	ms.DwLength = uint32(unsafe.Sizeof(ms))
	if r, _, _ := procGlobalMemoryStatusExDiag.Call(uintptr(unsafe.Pointer(&ms))); r != 0 {
		return ms.UllTotalPhys / (1024 * 1024), ms.UllAvailPhys / (1024 * 1024)
	}
	return 0, 0
}

func collectDiagEnvInfo() diagEnvInfo {
	var env diagEnvInfo
	env.LogicalCPUs = runtime.NumCPU()
	env.TotalRAMMB, env.AvailRAMMB = collectHostMemoryMB()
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
	fmt.Fprintf(&b, "版本: %s | 模式: %s | 安装ID: %s | 时间: %s\n",
		version.DisplayWithChannel(), modeText, installShort, time.Now().Format("2006-01-02 15:04:05"))
	ramText := "-"
	if env.TotalRAMMB > 0 {
		ramText = fmt.Sprintf("%d/%dMB可用", env.AvailRAMMB, env.TotalRAMMB)
	}
	fmt.Fprintf(&b, "系统: %s (%s/%s, %d逻辑核, 内存%s) | 屏幕: %s | DPI: %d (%d%%) | 显示器: %d台\n",
		osDesc, runtime.GOOS, runtime.GOARCH, env.LogicalCPUs, ramText, screenText, env.DPI, dpiPct, monCount)
	fmt.Fprintf(&b, "组件: WebView2 %s | Flash OCX: %s(%s, %s) | 数据目录: %s\n",
		wvVer, ocxState, ocxSrc, ocxPath, dataDir)
	if len(st.Runtime.Candidates) > 0 {
		candParts := make([]string, 0, len(st.Runtime.Candidates))
		for _, c := range st.Runtime.Candidates {
			candParts = append(candParts, fmt.Sprintf("%s(v%s)", c.Source, c.Version))
		}
		selDesc := sanitizeDiagText(st.Runtime.SelectedOCX)
		if selDesc != "" && !strings.EqualFold(selDesc, "auto") {
			selDesc = "手动(" + selDesc + ")"
		}
		fmt.Fprintf(&b, "候选OCX(%d): %s | 配置选择: %s | 内置包: %s\n",
			len(st.Runtime.Candidates), strings.Join(candParts, ", "),
			selDesc, boolCN(st.Runtime.BundledOCX))
	}
	liveBackend := st.LiveCapture.Backend
	if liveBackend == "" {
		liveBackend = "-"
	}
	livePerfDesc := ""
	if m.liveCanvas != nil {
		if lcp := m.liveCanvas.PerfStats(); lcp.PresentCount > 0 {
			livePerfDesc = fmt.Sprintf(", 渲染=%.1ffps(合成=%d, 合并=%d, avg=%dus, max=%dus)",
				lcp.PresentFPS, lcp.PresentCount, lcp.CoalescedCount, lcp.AvgPresentUs, lcp.MaxPresentUs)
		}
	}
	accelMode := p.LoadingAccelMode
	if accelMode == "" {
		accelMode = "fast"
	}
	fmt.Fprintf(&b, "窗口: preset=%s (%dx%d, 最大化=%s) | 侧栏: %s | 画质: %s | 下次登录档位: %s | 后台同步: %s | 后台保活: %s | 直播采集: %s(画布=%s/%dx%d, 管线=gpu_zero_copy, 后端=%s, 兼容BitBlt=%s, 光标=%s, WGC=%s/无黄框=%s%s) | 字体增强: %s\n",
		p.WindowPreset, p.WindowWidth, p.WindowHeight, boolCN(p.WindowMaximized), sidebarState, p.FlashQuality, accelMode, p.BackgroundSyncMode, boolCN(p.BackgroundCapture),
		boolCN(p.LiveCaptureEnabled), boolCN(st.LiveCapture.CanvasReady), st.LiveCapture.CanvasWidth, st.LiveCapture.CanvasHeight, liveBackend, boolCN(st.LiveCapture.CompatMode), boolCN(p.LiveCaptureCursor), boolCN(st.LiveCapture.Supported), boolCN(st.LiveCapture.Borderless), livePerfDesc, boolCN(p.FontEnhance))
	fmt.Fprintf(&b, "辅助: 变速=%s | 标尺=%s | 辅助线=%s | 高度线=%s | 力度表=%s | 静音=%s/跟随=%s/出手=%s\n",
		speedDesc, boolCN(p.RulerEnabled), boolCN(p.GuidesEnabled), heightGuideDesc, powerTableDesc,
		boolCN(p.GlobalMute), boolCN(p.AudioFollow), boolCN(p.TurnAlertEnabled))
	if m.assetCache != nil && cacheInUseOrSelected(st.Sessions, accelMode) {
		acs := m.assetCache.Stats()
		pfDesc := ""
		if acs.PrefetchRequests > 0 {
			pfDesc = fmt.Sprintf(" | 预取=%d(跳过=%d 拉取=%d 晋升=%d 截断=%d %.2fMB)",
				acs.PrefetchRequests, acs.PrefetchSkippedFresh, acs.PrefetchFetched,
				acs.PrefetchPromoted, acs.PrefetchBudgetAborts, float64(acs.PrefetchBytesRead)/(1024*1024))
		}
		fmt.Fprintf(&b, "资源缓存: 启用 | 命中(内存=%d 磁盘=%d SWR=%d/%d 304=%d 合并=%d 未命中=%d) | 节省=%.2fMB | 内存=%d项/%.1fMB | 磁盘=%d项/%.1fMB%s\n",
			acs.MemHits, acs.DiskHits, acs.StaleHits, acs.SWRRevalidations, acs.Revalidated304, acs.Coalesced, acs.Misses,
			float64(acs.SavedBytes)/(1024*1024),
			acs.MemEntries, float64(acs.MemBytes)/(1024*1024),
			acs.DiskEntries, float64(acs.DiskBytes)/(1024*1024), pfDesc)
	}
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
			if s.LoadingAccelMode != "" {
				line += " accel=" + s.LoadingAccelMode
			}
			if s.Error != "" {
				line += fmt.Sprintf(" err=%q", sanitizeDiagText(s.Error))
			}
			b.WriteString(line + "\n")
		}
	}

	if p.PerfTelemetryEnabled {
		perf := m.PerfSnapshot()
		hasPerf := false
		for _, se := range perf.Sessions {
			if se.Perf != nil {
				hasPerf = true
				break
			}
		}
		if hasPerf {
			fmt.Fprintf(&b, "性能采集快照(实时, 逻辑核=%d | 汇总: Worker总CPU=%.2f%% | 总WS=%.0fMB | 总私有=%.0fMB):\n",
				perf.LogicalCPUs, perf.TotalWorkerCPUPct, perf.TotalWorkerWSMB, perf.TotalWorkerPrivMB)
			for _, se := range perf.Sessions {
				act := ""
				if se.Active {
					act = "*"
				}
				if se.Perf == nil {
					fmt.Fprintf(&b, "  #%d%s [%s] (等待首个5秒采样)\n", se.Index, act, se.ServerKey)
					continue
				}
				fmt.Fprintf(&b, "  #%d%s [pid=%d %s] %s\n", se.Index, act, se.Perf.PID, se.ServerKey, se.Perf.FormatLogLine())
			}
		} else {
			b.WriteString("性能采集快照(实时): 已开启，等待首个5秒采样\n")
		}
		if perf.Shell != nil {
			sh := perf.Shell
			fmt.Fprintf(&b, "  主进程[pid=%d]: cpu=%.2f%%(u=%.1f/k=%.1f ms/s) ws=%.1fMB priv=%.1fMB heap=%.1fMB gor=%d gc=%d(last=%.2fms max=%.2fms) sse=%d客/%.1f/s rep=%.1f/s chat=%.1f/s\n",
				sh.PID, sh.CPUPct, sh.CPUUserMsPerSec, sh.CPUKernMsPerSec,
				sh.WorkingSetMB, sh.PrivateMB, sh.HeapAllocMB, sh.NumGoroutine,
				sh.NumGC, sh.LastGCPauseMs, sh.MaxGCPauseMs,
				sh.SSEClients, sh.SSEBroadcastsPerS, sh.WorkerReportsPerS, sh.ChatAlertsPerS)
		}
		if perf.AssetCacheTrace != nil {
			tr := perf.AssetCacheTrace
			fmt.Fprintf(&b, "  资源缓存并发: inFlight=%d(peak=%d) diskQ=%d(peak=%d, %.1fMB) diskW=%d(err=%d drop=%d avg=%.2fms max=%.2fms) slow=%d\n",
				tr.InFlight, tr.PeakInFlight, tr.DiskQueueLen, tr.PeakDiskQueueLen, float64(tr.PeakDiskQueueBytes)/(1024*1024),
				tr.DiskWritesTotal, tr.DiskWriteErrors, tr.DiskWriteDropped, tr.DiskWriteAvgMs, tr.DiskWriteMaxMs, len(tr.SlowRequests))
		}
	}

	logs := diaglog.SnapshotRing()
	if len(logs) > 0 {
		start := 0
		if len(logs) > 25 {
			start = len(logs) - 25
		}
		recent := logs[start:]
		fmt.Fprintf(&b, "近期日志(最近%d条，已脱敏):\n", len(recent))
		for _, entry := range recent {
			b.WriteString("  " + entry + "\n")
		}
	}

	return strings.TrimRight(b.String(), "\n")
}

func (m *Manager) activeLogDataDir() string {
	if m != nil && m.store != nil {
		if p := strings.TrimSpace(m.store.Path()); p != "" {
			return filepath.Dir(p)
		}
	}
	if d := diaglog.DataDir(); d != "" {
		return d
	}
	return m.RuntimeStatus().DataDir
}

// BuildErrorLogReport builds a full privacy-sanitized troubleshooting report combining environment info,
// persistent app.log, worker.log breadcrumbs/stderr, native/Go crash.log, and Windows Application crash events.
func (m *Manager) BuildErrorLogReport() string {
	var b strings.Builder
	b.WriteString(m.BuildDiagnosticsText())
	b.WriteString("\n\n")

	st := m.State()
	b.WriteString("================ Flash OCX 候选详情 ================\n")
	if len(st.Runtime.Candidates) == 0 {
		b.WriteString("(无可用候选 OCX)\n")
	} else {
		for i, c := range st.Runtime.Candidates {
			fmt.Fprintf(&b, "  #%d source=%s ver=%s label=%s path=%s\n",
				i+1, c.Source, c.Version, sanitizeDiagText(c.Label), sanitizeDiagText(c.Path))
		}
	}

	dataDir := m.activeLogDataDir()
	fmt.Fprintf(&b, "日志目录: %s\n\n", sanitizeDiagText(diaglog.LogDir(dataDir)))

	writeSection := func(title, body string) {
		fmt.Fprintf(&b, "================ %s ================\n", title)
		if strings.TrimSpace(body) == "" {
			b.WriteString("(暂无记录)\n\n")
			return
		}
		b.WriteString(strings.TrimRight(body, "\n"))
		b.WriteString("\n\n")
	}

	perf := m.PerfSnapshot()
	if perf.Shell != nil {
		sh := perf.Shell
		var sb strings.Builder
		fmt.Fprintf(&sb, "PID=%d | CPU=%.2f%% (user=%.1f ms/s, kern=%.1f ms/s) | WS=%.1fMB | Private=%.1fMB\n",
			sh.PID, sh.CPUPct, sh.CPUUserMsPerSec, sh.CPUKernMsPerSec, sh.WorkingSetMB, sh.PrivateMB)
		fmt.Fprintf(&sb, "Go运行时: HeapAlloc=%.1fMB | Goroutines=%d | NumGC=%d | LastGC=%.2fms | MaxGC=%.2fms\n",
			sh.HeapAllocMB, sh.NumGoroutine, sh.NumGC, sh.LastGCPauseMs, sh.MaxGCPauseMs)
		fmt.Fprintf(&sb, "多开调度吞吐: SSE客户端=%d | SSE广播=%d次 (%.1f/s) | Worker上报=%d次 (%.1f/s) | 聊天提醒=%d次 (%.1f/s)\n",
			sh.SSEClients, sh.SSEBroadcastsTotal, sh.SSEBroadcastsPerS,
			sh.WorkerReportsTotal, sh.WorkerReportsPerS, sh.ChatAlertsTotal, sh.ChatAlertsPerS)
		writeSection("主进程运行时与多开调度快照 (Shell Runtime)", sb.String())
	}
	if perf.AssetCacheTrace != nil {
		tr := perf.AssetCacheTrace
		var ab strings.Builder
		fmt.Fprintf(&ab, "追踪状态: %s | 并发InFlight=%d (峰值=%d) | 异步落盘队列=%d (峰值=%d, 峰值字节=%.2fMB) | 落盘写入=%d次 (失败=%d, 丢弃=%d, avg=%.2fms, max=%.2fms)\n",
			boolCN(tr.TraceEnabled), tr.InFlight, tr.PeakInFlight, tr.DiskQueueLen, tr.PeakDiskQueueLen, float64(tr.PeakDiskQueueBytes)/(1024*1024),
			tr.DiskWritesTotal, tr.DiskWriteErrors, tr.DiskWriteDropped, tr.DiskWriteAvgMs, tr.DiskWriteMaxMs)
		if len(tr.ByStatus) > 0 {
			ab.WriteString("按缓存命中状态耗时分布:\n")
			preferred := []string{"HIT_MEM", "HIT_DISK", "HIT_STALE", "REVAL_304", "COALESCED", "MISS", "BYPASS", "ERROR"}
			seen := make(map[string]bool, len(tr.ByStatus))
			order := make([]string, 0, len(tr.ByStatus))
			for _, k := range preferred {
				if _, ok := tr.ByStatus[k]; ok {
					order = append(order, k)
					seen[k] = true
				}
			}
			var rest []string
			for k := range tr.ByStatus {
				if !seen[k] {
					rest = append(rest, k)
				}
			}
			sort.Strings(rest)
			order = append(order, rest...)
			for _, k := range order {
				bk := tr.ByStatus[k]
				fmt.Fprintf(&ab, "  %-11s cnt=%-5d avg=%6.2fms max=%7.2fms | <1ms:%d <10ms:%d <50ms:%d <200ms:%d >=200ms:%d\n",
					k, bk.Count, bk.AvgMs, bk.MaxMs, bk.LT1Ms, bk.LT10Ms, bk.LT50Ms, bk.LT200Ms, bk.GE200Ms)
			}
		}
		if len(tr.SlowRequests) > 0 {
			start := 0
			if len(tr.SlowRequests) > 40 {
				start = len(tr.SlowRequests) - 40
			}
			slow := tr.SlowRequests[start:]
			fmt.Fprintf(&ab, "慢/异常资源请求明细 (>=40ms或非200, 最近%d条):\n", len(slow))
			for _, ev := range slow {
				ts := time.UnixMilli(ev.TimestampMs).Format("15:04:05.000")
				fmt.Fprintf(&ab, "  %s | %-6s | %-11s | HTTP %-3d | total=%6.1fms (dns=%.1f conn=%.1f ttfb=%.1f disk=%.1f) | %6.1fKB | if=%d | %s\n",
					ts, ev.Kind, ev.CacheStatus, ev.StatusCode, ev.TotalMs, ev.DNSMs, ev.ConnMs, ev.TTFBMs, ev.DiskMs,
					float64(ev.Bytes)/1024.0, ev.InFlight, sanitizeDiagText(ev.Path))
			}
		} else if len(tr.RecentRequests) > 0 {
			start := 0
			if len(tr.RecentRequests) > 15 {
				start = len(tr.RecentRequests) - 15
			}
			recent := tr.RecentRequests[start:]
			fmt.Fprintf(&ab, "近期资源请求样本 (无>=40ms慢请求, 最近%d条):\n", len(recent))
			for _, ev := range recent {
				ts := time.UnixMilli(ev.TimestampMs).Format("15:04:05.000")
				fmt.Fprintf(&ab, "  %s | %-6s | %-11s | HTTP %-3d | total=%6.1fms (dns=%.1f conn=%.1f ttfb=%.1f disk=%.1f) | %6.1fKB | if=%d | %s\n",
					ts, ev.Kind, ev.CacheStatus, ev.StatusCode, ev.TotalMs, ev.DNSMs, ev.ConnMs, ev.TTFBMs, ev.DiskMs,
					float64(ev.Bytes)/1024.0, ev.InFlight, sanitizeDiagText(ev.Path))
			}
		}
		if len(tr.CharacterRequests) > 0 {
			fmt.Fprintf(&ab, "人物与装备素材请求（共享缓存可见，最近 %d 条，含快速命中）\n", len(tr.CharacterRequests))
			for _, ev := range tr.CharacterRequests {
				start := time.UnixMilli(ev.StartedMs).Format("15:04:05.000")
				end := time.UnixMilli(ev.TimestampMs).Format("15:04:05.000")
				fmt.Fprintf(&ab, "  %s–%s | %-11s | HTTP %-3d | total=%.2fms ttfb=%.2fms disk=%.2fms | %.1fKB | if=%d | %s\n",
					start, end, ev.CacheStatus, ev.StatusCode, ev.TotalMs, ev.TTFBMs, ev.DiskMs, float64(ev.Bytes)/1024, ev.InFlight, sanitizeDiagText(ev.Path))
			}
		}
		writeSection("共享资源缓存耗时分布与慢请求明细 (AssetCache Trace)", ab.String())
	}

	var wb strings.Builder
	for _, se := range perf.Sessions {
		if se.Perf == nil {
			continue
		}
		sp := se.Perf
		act := ""
		if se.Active {
			act = " *激活"
		}
		fmt.Fprintf(&wb, "会话 #%d [pid=%d %s/%s stage=%s mode=%s inRoom=%v inBattle=%v%s]\n",
			se.Index, sp.PID, se.Channel, se.ServerKey, se.Stage, sp.PresentMode, se.InRoom, se.InBattle, act)
		if sp.Waterfall != nil {
			wf := sp.Waterfall
			fmt.Fprintf(&wb, "  登录瀑布(ms): direct=%d bridge=%d flash=%d config=%d boost=%d loginAshx=%d tcpConn=%d tcpKey=%d profile=%d\n",
				wf.DirectLoginMs, wf.BridgeStartMs, wf.FlashReadyMs, wf.ConfigXMLMs, wf.LoadBoostOnMs,
				wf.LoginAshxMs, wf.TCPConnectedMs, wf.TCPKeyReadyMs, wf.ProfileReadyMs)
		}
		if len(sp.TopThreads) > 0 {
			parts := make([]string, 0, len(sp.TopThreads))
			for _, th := range sp.TopThreads {
				parts = append(parts, fmt.Sprintf("%s#%d(u=%.1f/k=%.1f ms/s)", th.Label, th.TID, th.UserMsPerS, th.KernMsPerS))
			}
			fmt.Fprintf(&wb, "  热点线程: %s\n", strings.Join(parts, " | "))
		}
		if len(sp.RecentStalls) > 0 {
			fmt.Fprintf(&wb, "  UI卡顿明细 (>=50ms, 最近%d条):\n", len(sp.RecentStalls))
			for _, ev := range sp.RecentStalls {
				ts := time.UnixMilli(ev.TimestampMs).Format("15:04:05.000")
				nonPaint := ev.DurMs - ev.PaintMs
				if nonPaint < 0 {
					nonPaint = 0
				}
				fmt.Fprintf(&wb, "    %s | %-18s(0x%04X) | total=%6.1fms | paint=%6.1fms | nonPaint=%6.1fms\n",
					ts, ev.MsgName, ev.Msg, ev.DurMs, ev.PaintMs, nonPaint)
			}
		} else {
			wb.WriteString("  UI卡顿明细 (>=50ms): 暂无记录\n")
		}
		if len(sp.UICadence) > 0 {
			wb.WriteString("  Flash UI 逐秒采样（最近 60 秒内的活动时段，BeginPaint 间隔单位 ms，分桶 <17/<25/<34/<42/<50/<65/<100/≥100，间隔达 1 秒重新计时）\n")
			for _, sample := range sp.UICadence {
				fmt.Fprintf(&wb, "    %s | paints=%d gap=%v", time.UnixMilli(sample.StartMs).Format("15:04:05"), sample.Paints, sample.PaintGaps)
				if sample.PaintGapUs > 0 {
					fmt.Fprintf(&wb, " max=%.1fms(end=%s)", float64(sample.PaintGapUs)/1000, time.UnixMilli(sample.PaintGapEndMs).Format("15:04:05.000"))
				}
				fmt.Fprintf(&wb, " | tick=%d urlmon=%d", sample.Ticks, sample.URLCallbacks)
				if sample.URLCallbacks > 0 {
					fmt.Fprintf(&wb, " lastEnd=%s", time.UnixMilli(sample.LastURLEndMs).Format("15:04:05.000"))
				}
				fmt.Fprintf(&wb, " | ui≥16ms=%d ui≥33ms=%d", sample.Dispatch16Ms, sample.Dispatch33Ms)
				if sample.DispatchUs > 0 {
					fmt.Fprintf(&wb, " max=%.1fms(%s end=%s)", float64(sample.DispatchUs)/1000, flashhost.DecodeWin32MsgName(sample.DispatchMsg), time.UnixMilli(sample.DispatchEndMs).Format("15:04:05.000"))
				}
				if sample.Clicks > 0 {
					fmt.Fprintf(&wb, " | clicks=%d first=%s", sample.Clicks, time.UnixMilli(sample.FirstClickMs).Format("15:04:05.000"))
				}
				if sample.Paints > 0 {
					fmt.Fprintf(&wb, " | spd=%.2gx", sample.Speed)
				}
				wb.WriteByte('\n')
			}
		}
		if pack := sp.IconPack; pack != nil {
			fmt.Fprintf(&wb, "  图标包请求 %s | %s | headers=%.2fms total=%.2fms | %d 张 / %.1fKB\n",
				time.UnixMilli(pack.StartedMs).Format("15:04:05.000"), sanitizeDiagText(pack.Result), pack.HeadersMs, pack.TotalMs, pack.Icons, float64(pack.Bytes)/1024)
		}
		if len(sp.BridgeSlowReqs) > 0 {
			fmt.Fprintf(&wb, "  本地桥接慢请求 (>=40ms, 最近%d条):\n", len(sp.BridgeSlowReqs))
			for _, br := range sp.BridgeSlowReqs {
				ts := time.UnixMilli(br.TimestampMs).Format("15:04:05.000")
				tag := br.Cache
				if br.Turbo != "" {
					if tag != "" {
						tag += "+" + br.Turbo
					} else {
						tag = br.Turbo
					}
				}
				if tag == "" {
					tag = "proxy"
				}
				fmt.Fprintf(&wb, "    %s | %-10s | HTTP %-3d | %6.1fms | %6.1fKB | %s\n",
					ts, tag, br.Status, br.DurMs, float64(br.Bytes)/1024.0, sanitizeDiagText(br.Path))
			}
		}
		if sp.TCPLastErr != "" {
			fmt.Fprintf(&wb, "  TCP异常: %s\n", sanitizeDiagText(sp.TCPLastErr))
		}
		if len(sp.RecentTCP) > 0 {
			fmt.Fprintf(&wb, "  近期TCP包明细 (最近%d条, conn=%v):\n", len(sp.RecentTCP), sp.TCPConnected)
			for _, te := range sp.RecentTCP {
				ts := time.UnixMilli(te.TimestampMs).Format("15:04:05.000")
				fmt.Fprintf(&wb, "    %s | %s | code=0x%04X(%3d) | %5dB | chk=%v\n",
					ts, te.Dir, te.Code, te.Code, te.Size, te.ChecksumOK)
			}
		}
	}
	if wb.Len() > 0 || perf.Enabled {
		writeSection("各会话登录瀑布、线程热点、UI卡顿与桥接慢请求明细 (Worker Deep Perf)", wb.String())
	}

	writeSection("子进程运行与异常输出 (worker.log)", diaglog.ReadLogTail(dataDir, diaglog.WorkerLogName, 64*1024))
	writeSection("崩溃与异常堆栈 (crash.log)", diaglog.ReadLogTail(dataDir, diaglog.CrashLogName, 48*1024))
	writeSection("主进程运行日志 (app.log)", diaglog.ReadLogTail(dataDir, diaglog.AppLogName, 48*1024))

	winEvents := diaglog.QueryRecentWindowsCrashEvents(10)
	if len(winEvents) > 0 {
		writeSection("Windows 应用程序崩溃事件 (EventID 1000/1001)", strings.Join(winEvents, "\n"))
	} else {
		writeSection("Windows 应用程序崩溃事件 (EventID 1000/1001)", "(未检索到与本程序或 Flash 相关的系统崩溃记录)")
	}

	return strings.TrimRight(b.String(), "\n") + "\n"
}

// ExportErrorLog opens a native Windows Save File Dialog and writes the complete sanitized error log report.
func (m *Manager) ExportErrorLog() (savedPath string, size int, cancelled bool, err error) {
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks == nil {
		return "", 0, false, errors.New("主窗口尚未初始化")
	}
	defaultName := fmt.Sprintf("DDTHub-error-log-%s.txt", time.Now().Format("20060102-150405"))
	dstPath, err := hooks.SaveErrorLogFile(defaultName)
	if err != nil {
		return "", 0, false, err
	}
	if strings.TrimSpace(dstPath) == "" {
		return "", 0, true, nil
	}
	if !strings.HasSuffix(strings.ToLower(dstPath), ".txt") && !strings.HasSuffix(strings.ToLower(dstPath), ".log") {
		dstPath += ".txt"
	}

	report := m.BuildErrorLogReport()
	crlf := strings.ReplaceAll(strings.ReplaceAll(report, "\r\n", "\n"), "\n", "\r\n")
	if err := os.WriteFile(dstPath, []byte(crlf), 0o644); err != nil {
		return "", 0, false, fmt.Errorf("写入日志文件失败: %w", err)
	}
	recordDiagEvent("[diag] exported error log (%d bytes)", len(crlf))
	return dstPath, len(crlf), false, nil
}
