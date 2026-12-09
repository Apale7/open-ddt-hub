//go:build windows

package worker

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"ddt-hub/internal/flashhost"

	"golang.org/x/sys/windows"
)

const (
	perfSampleInterval           = 5 * time.Second
	perfLogEveryNSamples         = 2 // log every 10s while enabled, immediately on transition/anomaly
	perfUIProbeTimeoutMs         = 500
	perfUIProbeAlertMs           = 30.0
	perfCPUAlertPct              = 4.0
	smtoAbortIfHung              = 0x0002
	wmNullPerf                   = 0x0000
	ntStatusSuccessPerf          = 0x00000000
	ntStatusNoMoreEntriesPerf    = 0x8000001A
	threadQueryLimitedAccessPerf = 0x0800
	maxProcessThreadsGuardPerf   = 4096
)

var (
	modPsapiPerf                 = syscall.NewLazyDLL("psapi.dll")
	modUser32Perf                = syscall.NewLazyDLL("user32.dll")
	modNtdllPerf                 = syscall.NewLazyDLL("ntdll.dll")
	procGetProcessMemoryInfoPerf = modPsapiPerf.NewProc("GetProcessMemoryInfo")
	procGetProcessTimesPerf      = modKernel32W.NewProc("GetProcessTimes")
	procGetProcessHandleCntPerf  = modKernel32W.NewProc("GetProcessHandleCount")
	procGetCurrentProcessPerf    = modKernel32W.NewProc("GetCurrentProcess")
	procNtGetNextThreadPerf      = modNtdllPerf.NewProc("NtGetNextThread")
	procSendMessageTimeoutWPerf  = modUser32Perf.NewProc("SendMessageTimeoutW")
)

type processMemoryCountersEx struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
	PrivateUsage               uintptr
}

// WorkerPerfSnapshot is a compact, privacy-free runtime performance sample collected per worker process
// only when the user opts into performance diagnostics telemetry in Settings.
type WorkerPerfSnapshot struct {
	SessionID       string  `json:"session_id"`
	AccountID       string  `json:"account_id,omitempty"`
	PID             uint32  `json:"pid"`
	TimestampMs     int64   `json:"timestamp_ms"`
	SampleSec       float64 `json:"sample_sec"`
	LogicalCPUs     int     `json:"logical_cpus"`
	Foreground      bool    `json:"foreground"`
	PresentMode     string  `json:"present_mode"` // "fg" | "hidden" | "park_behind" | "park_off"
	Compacted       bool    `json:"compacted"`
	Visible         bool    `json:"visible"`
	PaintHidden     bool    `json:"paint_hidden"`
	BgSync          bool    `json:"bg_sync"`
	Settled         bool    `json:"settled"`
	ScaleHealing    bool    `json:"scale_healing"`
	ScaleMode       int32   `json:"scale_mode"`
	StageW          int32   `json:"stage_w"`
	StageH          int32   `json:"stage_h"`
	Quality         string  `json:"quality"`
	SpeedUI         float64 `json:"speed_ui"`
	SpeedEff        float64 `json:"speed_eff"`
	CPUPct          float64 `json:"cpu_pct"`
	CPUUserMsPerSec float64 `json:"cpu_user_ms_s"`
	CPUKernMsPerSec float64 `json:"cpu_kern_ms_s"`
	WorkingSetMB    float64 `json:"ws_mb"`
	PrivateMB       float64 `json:"private_mb"`
	PageFaultsPerS  float64 `json:"pf_s"`
	ThreadCount     int     `json:"threads"`
	HandleCount     uint32  `json:"handles"`
	QPCPerS         float64 `json:"qpc_s"`
	TimeCallsPerS   float64 `json:"time_s"`
	SwtPerS         float64 `json:"swt_s"`
	PaintPerS       float64 `json:"paint_s"`
	PaintAvgMs      float64 `json:"paint_avg_ms"`
	PaintMaxMs      float64 `json:"paint_max_ms"`
	InvalPerS       float64 `json:"inv_s"`
	InvalThrPerS    float64 `json:"inv_thr_s"`
	InvalHidPerS    float64 `json:"inv_hid_s"`
	UpdatePerS      float64 `json:"upd_s"`
	UpdateThrPerS   float64 `json:"upd_thr_s"`
	UIMsgPerS       float64 `json:"ui_msg_s"`
	UIDispatchMaxMs float64 `json:"ui_max_ms"`
	UIProbeMs       float64 `json:"ui_probe_ms"`
	UIProbeHung     bool    `json:"ui_probe_hung,omitempty"`
	UIStalls        uint64  `json:"ui_stalls"`
	UILastStallMsg  uint32  `json:"ui_stall_msg,omitempty"`
	UILastStallMs   int64   `json:"ui_stall_ms,omitempty"`
	InputPrioPerS   float64 `json:"in_prio_s"`
	SyncMaxMs       float64 `json:"sync_max_ms"`
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }

func bool01(b bool) int {
	if b {
		return 1
	}
	return 0
}

// FormatLogLine returns a single compact, privacy-free diagnostic line for worker.log & Diagnostics text.
func (s WorkerPerfSnapshot) FormatLogLine() string {
	role := strings.ToUpper(s.PresentMode)
	if role == "" {
		if s.Foreground {
			role = "FG"
		} else {
			role = "BG"
		}
	}
	probeStr := fmt.Sprintf("%.1fms", s.UIProbeMs)
	if s.UIProbeHung {
		probeStr = fmt.Sprintf("HUNG(%.0fms)", s.UIProbeMs)
	}
	extra := ""
	if s.UIStalls > 0 && s.UILastStallMs > 0 {
		extra = fmt.Sprintf(" stallMsg=0x%X(%dms)", s.UILastStallMsg, s.UILastStallMs)
	}
	if s.ScaleHealing {
		extra += " HEAL=1"
	}
	return fmt.Sprintf(
		"role=%s vis=%d ph=%d bg=%d cmp=%d stg=%dx%d sm=%d q=%s spd=%.2gx | cpu=%.2f%%(u=%.0f k=%.0f ms/s) ws=%.0fMB priv=%.0fMB pf=%.0f/s thr=%d hnd=%d | swt=%.1f bp=%.1f(avg=%.1fms max=%.1fms) inv=%.0f(thr=%.0f hid=%.0f) upd=%.0f(thr=%.0f) qpc=%.0f time=%.0f | ui[msg=%.0f/s maxDsp=%.1fms probe=%s stalls=%d syncMax=%.1fms]%s",
		role, bool01(s.Visible), bool01(s.PaintHidden), bool01(s.BgSync), bool01(s.Compacted),
		s.StageW, s.StageH, s.ScaleMode, s.Quality, s.SpeedUI,
		s.CPUPct, s.CPUUserMsPerSec, s.CPUKernMsPerSec,
		s.WorkingSetMB, s.PrivateMB, s.PageFaultsPerS, s.ThreadCount, s.HandleCount,
		s.SwtPerS, s.PaintPerS, s.PaintAvgMs, s.PaintMaxMs,
		s.InvalPerS, s.InvalThrPerS, s.InvalHidPerS, s.UpdatePerS, s.UpdateThrPerS,
		s.QPCPerS, s.TimeCallsPerS,
		s.UIMsgPerS, s.UIDispatchMaxMs, probeStr, s.UIStalls, s.SyncMaxMs, extra,
	)
}

func readWorkerProcessTimesNs() (userNs, kernelNs int64) {
	var cr, ex, kt, ut syscall.Filetime
	hProc, _, _ := procGetCurrentProcessPerf.Call()
	if hProc == 0 {
		return 0, 0
	}
	if r, _, _ := procGetProcessTimesPerf.Call(
		hProc,
		uintptr(unsafe.Pointer(&cr)),
		uintptr(unsafe.Pointer(&ex)),
		uintptr(unsafe.Pointer(&kt)),
		uintptr(unsafe.Pointer(&ut)),
	); r == 0 {
		return 0, 0
	}
	return ut.Nanoseconds(), kt.Nanoseconds()
}

func readWorkerMemoryInfo() (wsBytes, privBytes uint64, pageFaults uint32) {
	if procGetProcessMemoryInfoPerf.Find() != nil {
		return 0, 0, 0
	}
	hProc, _, _ := procGetCurrentProcessPerf.Call()
	if hProc == 0 {
		return 0, 0, 0
	}
	var pmc processMemoryCountersEx
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	if r, _, _ := procGetProcessMemoryInfoPerf.Call(hProc, uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB)); r == 0 {
		return 0, 0, 0
	}
	return uint64(pmc.WorkingSetSize), uint64(pmc.PrivateUsage), pmc.PageFaultCount
}

func readWorkerHandleCount() uint32 {
	if procGetProcessHandleCntPerf.Find() != nil {
		return 0
	}
	hProc, _, _ := procGetCurrentProcessPerf.Call()
	if hProc == 0 {
		return 0
	}
	var cnt uint32
	if r, _, _ := procGetProcessHandleCntPerf.Call(hProc, uintptr(unsafe.Pointer(&cnt))); r == 0 {
		return 0
	}
	return cnt
}

// countCurrentProcessThreadsFast enumerates ONLY the current worker's threads via ntdll!NtGetNextThread.
// Unlike CreateToolhelp32Snapshot(TH32CS_SNAPTHREAD, 0) — which maps a multi-megabyte system-wide thread
// snapshot and injects ~1,650 artificial page faults/s into the worker's own PageFaultCount — this takes
// zero buffer memory, zero page faults, and zero system-wide lock walks.
func countCurrentProcessThreadsFast() (int, bool) {
	if procNtGetNextThreadPerf.Find() != nil {
		return 0, false
	}
	hProc, _, _ := procGetCurrentProcessPerf.Call()
	if hProc == 0 {
		return 0, false
	}
	var cur uintptr
	defer func() {
		if cur != 0 {
			procCloseHandle.Call(cur)
		}
	}()
	count := 0
	for count < maxProcessThreadsGuardPerf {
		var next uintptr
		status, _, _ := procNtGetNextThreadPerf.Call(
			hProc,
			cur,
			threadQueryLimitedAccessPerf,
			0,
			0,
			uintptr(unsafe.Pointer(&next)),
		)
		if cur != 0 {
			procCloseHandle.Call(cur)
			cur = 0
		}
		if uint32(status) == ntStatusNoMoreEntriesPerf {
			return count, true
		}
		if uint32(status) != ntStatusSuccessPerf || next == 0 {
			return 0, false
		}
		cur = next
		count++
	}
	return count, true
}

func countProcessThreadsFallback(pid uint32, buf *[]byte) int {
	if pid == 0 {
		return 0
	}
	if len(*buf) < 256*1024 {
		*buf = make([]byte, 512*1024)
	}
	for attempt := 0; attempt < 4; attempt++ {
		var retLen uint32
		err := windows.NtQuerySystemInformation(
			windows.SystemProcessInformation,
			unsafe.Pointer(&(*buf)[0]),
			uint32(len(*buf)),
			&retLen,
		)
		if err == windows.STATUS_INFO_LENGTH_MISMATCH {
			newSize := int(retLen) + 64*1024
			if newSize < len(*buf)*2 {
				newSize = len(*buf) * 2
			}
			if newSize > 32*1024*1024 {
				return 0
			}
			*buf = make([]byte, newSize)
			continue
		}
		if err != nil {
			return 0
		}
		off := uintptr(0)
		limit := uintptr(len(*buf))
		hdrSize := unsafe.Sizeof(windows.SYSTEM_PROCESS_INFORMATION{})
		for off+hdrSize <= limit {
			spi := (*windows.SYSTEM_PROCESS_INFORMATION)(unsafe.Pointer(&(*buf)[off]))
			if uint32(spi.UniqueProcessID) == pid {
				return int(spi.NumberOfThreads)
			}
			if spi.NextEntryOffset == 0 {
				break
			}
			off += uintptr(spi.NextEntryOffset)
		}
		return 0
	}
	return 0
}

func countProcessThreads(pid uint32, fallbackBuf *[]byte) int {
	if n, ok := countCurrentProcessThreadsFast(); ok {
		return n
	}
	return countProcessThreadsFallback(pid, fallbackBuf)
}

func probeWindowUIThreadLatency(hwnd uintptr) (ms float64, hung bool) {
	if hwnd == 0 || procSendMessageTimeoutWPerf.Find() != nil {
		return 0, false
	}
	var res uintptr
	t0 := time.Now()
	r, _, _ := procSendMessageTimeoutWPerf.Call(
		hwnd,
		wmNullPerf,
		0,
		0,
		smtoAbortIfHung,
		perfUIProbeTimeoutMs,
		uintptr(unsafe.Pointer(&res)),
	)
	elapsedMs := float64(time.Since(t0).Microseconds()) / 1000.0
	if r == 0 {
		return elapsedMs, true
	}
	return elapsedMs, false
}

func deriveWorkerPerfURL(reportURL string) string {
	reportURL = strings.TrimSpace(reportURL)
	if reportURL == "" {
		return ""
	}
	if strings.HasSuffix(reportURL, "/internal/worker/report") {
		return strings.TrimSuffix(reportURL, "/internal/worker/report") + "/internal/worker/perf"
	}
	if u, err := url.Parse(reportURL); err == nil && u.Host != "" {
		u.Path = "/internal/worker/perf"
		u.RawQuery = ""
		return u.String()
	}
	return ""
}

type workerPerfState struct {
	foreground  bool
	presentMode string
	compacted   bool
	quality     string
}

// workerPerfCollector runs an opt-in 5s sampling goroutine ONLY while enabled (default OFF).
// When disabled, it spawns zero goroutines, zero timers, and produces zero worker.log output.
type workerPerfCollector struct {
	sessionID  string
	accountID  string
	pid        uint32
	perfURL    string
	authToken  string
	httpClient *http.Client
	host       *flashhost.Host

	stateMu   sync.RWMutex
	state     workerPerfState
	syncMaxNs atomic.Int64

	ctrlMu  sync.Mutex
	closed  bool
	enabled atomic.Bool
	stopCh  chan struct{}
	doneCh  chan struct{}
}

func newWorkerPerfCollector(
	sessionID, accountID, reportURL, authToken string,
	httpClient *http.Client,
	host *flashhost.Host,
) *workerPerfCollector {
	return &workerPerfCollector{
		sessionID:  sessionID,
		accountID:  accountID,
		pid:        uint32(os.Getpid()),
		perfURL:    deriveWorkerPerfURL(reportURL),
		authToken:  authToken,
		httpClient: httpClient,
		host:       host,
		state: workerPerfState{
			presentMode: "hidden",
			quality:     "High",
		},
	}
}

// SetEnabled starts or stops periodic worker sampling live without restarting the session.
func (c *workerPerfCollector) SetEnabled(enabled bool) {
	if c == nil {
		return
	}
	c.ctrlMu.Lock()
	if c.closed {
		c.ctrlMu.Unlock()
		return
	}
	if enabled {
		if c.stopCh != nil {
			c.ctrlMu.Unlock()
			return
		}
		stopCh := make(chan struct{})
		doneCh := make(chan struct{})
		c.stopCh = stopCh
		c.doneCh = doneCh
		c.syncMaxNs.Store(0)
		c.enabled.Store(true)
		c.ctrlMu.Unlock()
		go c.run(stopCh, doneCh)
		return
	}
	stopCh := c.stopCh
	doneCh := c.doneCh
	c.stopCh = nil
	c.doneCh = nil
	c.enabled.Store(false)
	c.ctrlMu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (c *workerPerfCollector) UpdateState(foreground bool, presentMode string, compacted bool, quality string, syncDurNs int64) {
	if c == nil {
		return
	}
	c.stateMu.Lock()
	c.state.foreground = foreground
	c.state.presentMode = presentMode
	c.state.compacted = compacted
	c.state.quality = quality
	c.stateMu.Unlock()

	if syncDurNs > 0 && c.enabled.Load() {
		for {
			cur := c.syncMaxNs.Load()
			if syncDurNs <= cur || c.syncMaxNs.CompareAndSwap(cur, syncDurNs) {
				break
			}
		}
	}
}

func (c *workerPerfCollector) Close() {
	if c == nil {
		return
	}
	c.ctrlMu.Lock()
	c.closed = true
	stopCh := c.stopCh
	doneCh := c.doneCh
	c.stopCh = nil
	c.doneCh = nil
	c.enabled.Store(false)
	c.ctrlMu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if doneCh != nil {
		select {
		case <-doneCh:
		case <-time.After(300 * time.Millisecond):
		}
	}
}

func (c *workerPerfCollector) run(stopCh <-chan struct{}, doneCh chan<- struct{}) {
	defer close(doneCh)

	logicalCPUs := runtime.NumCPU()
	if logicalCPUs < 1 {
		logicalCPUs = 1
	}

	prevTime := time.Now()
	prevUserNs, prevKernNs := readWorkerProcessTimesNs()
	_, _, prevPF := readWorkerMemoryInfo()
	prevCtr := flashhost.ReadPerfCounters(true)

	var lastLogSig string
	var threadFallbackBuf []byte
	sampleIdx := 0

	ticker := time.NewTicker(perfSampleInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case now := <-ticker.C:
			dt := now.Sub(prevTime).Seconds()
			if dt < 0.2 {
				continue
			}

			userNs, kernNs := readWorkerProcessTimesNs()
			wsBytes, privBytes, pf := readWorkerMemoryInfo()
			ctr := flashhost.ReadPerfCounters(true)
			hSt := c.host.PerfStateSnapshot()
			probeMs, probeHung := probeWindowUIThreadLatency(c.host.HWND())
			syncMaxNs := c.syncMaxNs.Swap(0)

			c.stateMu.RLock()
			wSt := c.state
			c.stateMu.RUnlock()

			dUserMs := float64(userNs-prevUserNs) / 1e6
			dKernMs := float64(kernNs-prevKernNs) / 1e6
			if dUserMs < 0 {
				dUserMs = 0
			}
			if dKernMs < 0 {
				dKernMs = 0
			}
			userMsPerS := dUserMs / dt
			kernMsPerS := dKernMs / dt
			cpuPct := (userMsPerS + kernMsPerS) / (float64(logicalCPUs) * 10.0)

			var dPF uint32
			if pf >= prevPF {
				dPF = pf - prevPF
			}
			dPaintCnt := ctr.PaintCount - prevCtr.PaintCount
			dPaintNs := ctr.PaintTotalNs - prevCtr.PaintTotalNs
			paintAvgMs := 0.0
			if dPaintCnt > 0 {
				paintAvgMs = float64(dPaintNs) / float64(dPaintCnt) / 1e6
			}
			dStalls := ctr.UIStallCount - prevCtr.UIStallCount

			snap := WorkerPerfSnapshot{
				SessionID:       c.sessionID,
				AccountID:       c.accountID,
				PID:             c.pid,
				TimestampMs:     now.UnixMilli(),
				SampleSec:       round2(dt),
				LogicalCPUs:     logicalCPUs,
				Foreground:      wSt.foreground,
				PresentMode:     wSt.presentMode,
				Compacted:       wSt.compacted,
				Visible:         hSt.Visible,
				PaintHidden:     hSt.PaintHidden,
				BgSync:          hSt.BgSync,
				Settled:         hSt.Settled,
				ScaleHealing:    hSt.ScaleHealing,
				ScaleMode:       hSt.ScaleMode,
				StageW:          hSt.StageW,
				StageH:          hSt.StageH,
				Quality:         wSt.quality,
				SpeedUI:         hSt.SpeedUI,
				SpeedEff:        hSt.SpeedEff,
				CPUPct:          round2(cpuPct),
				CPUUserMsPerSec: round1(userMsPerS),
				CPUKernMsPerSec: round1(kernMsPerS),
				WorkingSetMB:    round1(float64(wsBytes) / (1024 * 1024)),
				PrivateMB:       round1(float64(privBytes) / (1024 * 1024)),
				PageFaultsPerS:  round1(float64(dPF) / dt),
				ThreadCount:     countProcessThreads(c.pid, &threadFallbackBuf),
				HandleCount:     readWorkerHandleCount(),
				QPCPerS:         round1(float64(ctr.QPC-prevCtr.QPC) / dt),
				TimeCallsPerS:   round1(float64(ctr.TimeCalls-prevCtr.TimeCalls) / dt),
				SwtPerS:         round1(float64(ctr.SwtCalls-prevCtr.SwtCalls) / dt),
				PaintPerS:       round1(float64(dPaintCnt) / dt),
				PaintAvgMs:      round2(paintAvgMs),
				PaintMaxMs:      round2(float64(ctr.PaintMaxNs) / 1e6),
				InvalPerS:       round1(float64(ctr.InvalTotal-prevCtr.InvalTotal) / dt),
				InvalThrPerS:    round1(float64(ctr.InvalThrottled-prevCtr.InvalThrottled) / dt),
				InvalHidPerS:    round1(float64(ctr.InvalHidden-prevCtr.InvalHidden) / dt),
				UpdatePerS:      round1(float64(ctr.UpdateTotal-prevCtr.UpdateTotal) / dt),
				UpdateThrPerS:   round1(float64(ctr.UpdateThrottled-prevCtr.UpdateThrottled) / dt),
				UIMsgPerS:       round1(float64(ctr.UIMsgCount-prevCtr.UIMsgCount) / dt),
				UIDispatchMaxMs: round2(float64(ctr.UIDispatchMaxNs) / 1e6),
				UIProbeMs:       round2(probeMs),
				UIProbeHung:     probeHung,
				UIStalls:        dStalls,
				UILastStallMsg:  ctr.UILastStallMsg,
				UILastStallMs:   ctr.UILastStallMs,
				InputPrioPerS:   round1(float64(ctr.InputPriorityHit-prevCtr.InputPriorityHit) / dt),
				SyncMaxMs:       round2(float64(syncMaxNs) / 1e6),
			}

			prevTime = now
			prevUserNs, prevKernNs = userNs, kernNs
			prevPF = pf
			prevCtr = ctr
			sampleIdx++

			c.pushPerf(snap)

			sig := fmt.Sprintf("%s|%v|%s|%.2f|%dx%d",
				snap.PresentMode, snap.Compacted, snap.Quality, snap.SpeedUI, snap.StageW, snap.StageH)
			anomaly := snap.UIStalls > 0 || snap.UIProbeHung || snap.UIProbeMs >= perfUIProbeAlertMs || snap.CPUPct >= perfCPUAlertPct || snap.ScaleHealing
			if sampleIdx%perfLogEveryNSamples == 0 || sig != lastLogSig || anomaly {
				lastLogSig = sig
				log.Printf("[perf] %s", snap.FormatLogLine())
			}
		}
	}
}

func (c *workerPerfCollector) pushPerf(snap WorkerPerfSnapshot) {
	if c.perfURL == "" || c.httpClient == nil {
		return
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, c.perfURL, bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if c.authToken != "" {
		req.Header.Set("X-DDTHub-Token", c.authToken)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return
	}
	if resp != nil {
		_ = resp.Body.Close()
	}
}
