//go:build windows

package shell

import (
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	modPsapiShell                 = syscall.NewLazyDLL("psapi.dll")
	procGetProcessMemoryInfoShell = modPsapiShell.NewProc("GetProcessMemoryInfo")
	procGetProcessTimesShell      = modKernel32.NewProc("GetProcessTimes")
	procGetCurrentProcessShell    = modKernel32.NewProc("GetCurrentProcess")
)

type shellProcessMemoryCountersEx struct {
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

// ShellRuntimePerf exposes main-shell CPU, memory, Go GC/goroutine health, and multi-account
// IPC/SSE fan-out throughput for diagnosing post-login multi-account combat bottlenecks.
type ShellRuntimePerf struct {
	PID                uint32  `json:"pid"`
	CPUPct             float64 `json:"cpu_pct"`
	CPUUserMsPerSec    float64 `json:"cpu_user_ms_s"`
	CPUKernMsPerSec    float64 `json:"cpu_kern_ms_s"`
	WorkingSetMB       float64 `json:"ws_mb"`
	PrivateMB          float64 `json:"private_mb"`
	HeapAllocMB        float64 `json:"heap_alloc_mb"`
	NumGoroutine       int     `json:"goroutines"`
	NumGC              uint32  `json:"num_gc"`
	LastGCPauseMs      float64 `json:"last_gc_pause_ms"`
	MaxGCPauseMs       float64 `json:"max_gc_pause_ms"`
	SSEClients         int     `json:"sse_clients"`
	SSEBroadcastsTotal uint64  `json:"sse_broadcasts_total"`
	SSEBroadcastsPerS  float64 `json:"sse_broadcasts_s"`
	WorkerReportsTotal uint64  `json:"worker_reports_total"`
	WorkerReportsPerS  float64 `json:"worker_reports_s"`
	ChatAlertsTotal    uint64  `json:"chat_alerts_total"`
	ChatAlertsPerS     float64 `json:"chat_alerts_s"`
}

type shellPerfTracker struct {
	sseTotal    atomic.Uint64
	reportTotal atomic.Uint64
	chatTotal   atomic.Uint64

	mu           sync.Mutex
	initialized  bool
	prevTime     time.Time
	prevUserNs   int64
	prevKernNs   int64
	prevSSE      uint64
	prevReports  uint64
	prevChats    uint64
	baseSSE      uint64
	baseReports  uint64
	baseChats    uint64
	baseNumGC    uint32
	maxGCPauseMs float64
}

func (t *shellPerfTracker) IncSSEBroadcast() {
	if t != nil {
		t.sseTotal.Add(1)
	}
}

func (t *shellPerfTracker) IncWorkerReport() {
	if t != nil {
		t.reportTotal.Add(1)
	}
}

func (t *shellPerfTracker) IncChatAlert() {
	if t != nil {
		t.chatTotal.Add(1)
	}
}

func readShellProcessTimesNs() (userNs, kernNs int64) {
	if procGetCurrentProcessShell.Find() != nil || procGetProcessTimesShell.Find() != nil {
		return 0, 0
	}
	h, _, _ := procGetCurrentProcessShell.Call()
	if h == 0 {
		return 0, 0
	}
	var cr, ex, kt, ut syscall.Filetime
	if r, _, _ := procGetProcessTimesShell.Call(
		h,
		uintptr(unsafe.Pointer(&cr)),
		uintptr(unsafe.Pointer(&ex)),
		uintptr(unsafe.Pointer(&kt)),
		uintptr(unsafe.Pointer(&ut)),
	); r != 0 {
		return ut.Nanoseconds(), kt.Nanoseconds()
	}
	return 0, 0
}

func readShellMemoryInfo() (wsBytes, privBytes uint64) {
	if procGetCurrentProcessShell.Find() != nil || procGetProcessMemoryInfoShell.Find() != nil {
		return 0, 0
	}
	h, _, _ := procGetCurrentProcessShell.Call()
	if h == 0 {
		return 0, 0
	}
	var pmc shellProcessMemoryCountersEx
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	if r, _, _ := procGetProcessMemoryInfoShell.Call(h, uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB)); r != 0 {
		return uint64(pmc.WorkingSetSize), uint64(pmc.PrivateUsage)
	}
	return 0, 0
}

func (t *shellPerfTracker) InitBaseline() {
	if t == nil {
		return
	}
	uNs, kNs := readShellProcessTimesNs()
	sse := t.sseTotal.Load()
	rep := t.reportTotal.Load()
	chat := t.chatTotal.Load()
	t.mu.Lock()
	t.initialized = true
	t.prevTime = time.Now()
	t.prevUserNs = uNs
	t.prevKernNs = kNs
	t.prevSSE = sse
	t.prevReports = rep
	t.prevChats = chat
	t.mu.Unlock()
}

func (t *shellPerfTracker) Reset() {
	if t == nil {
		return
	}
	uNs, kNs := readShellProcessTimesNs()
	sse := t.sseTotal.Load()
	rep := t.reportTotal.Load()
	chat := t.chatTotal.Load()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.mu.Lock()
	t.initialized = true
	t.prevTime = time.Now()
	t.prevUserNs = uNs
	t.prevKernNs = kNs
	t.prevSSE = sse
	t.prevReports = rep
	t.prevChats = chat
	t.baseSSE = sse
	t.baseReports = rep
	t.baseChats = chat
	t.baseNumGC = ms.NumGC
	t.maxGCPauseMs = 0
	t.mu.Unlock()
}

func roundShell1(v float64) float64 {
	return float64(int64(v*10+0.5)) / 10
}

func roundShell2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}

// Sample captures main-shell runtime CPU, RAM, Go GC pause, and IPC/SSE rates on demand.
// Callers only invoke this for /api/perf or diagnostic exports, keeping default-OFF overhead zero.
func (t *shellPerfTracker) Sample(sseClients int) *ShellRuntimePerf {
	if t == nil {
		return nil
	}
	now := time.Now()
	uNs, kNs := readShellProcessTimesNs()
	wsBytes, privBytes := readShellMemoryInfo()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	lastGCMs := 0.0
	if ms.NumGC > 0 {
		idx := (ms.NumGC + 255) % 256
		lastGCMs = float64(ms.PauseNs[idx]) / 1e6
	}

	sse := t.sseTotal.Load()
	rep := t.reportTotal.Load()
	chat := t.chatTotal.Load()

	logicalCPUs := runtime.NumCPU()
	if logicalCPUs < 1 {
		logicalCPUs = 1
	}

	t.mu.Lock()
	// Only scan GC pauses that occurred since baseNumGC so Reset() clears MaxGCPauseMs accurately.
	ringMaxGCMs := 0.0
	if ms.NumGC > t.baseNumGC {
		deltaGC := ms.NumGC - t.baseNumGC
		if deltaGC > 256 {
			deltaGC = 256
		}
		for i := uint32(0); i < deltaGC; i++ {
			idx := (ms.NumGC - 1 - i) % 256
			pMs := float64(ms.PauseNs[idx]) / 1e6
			if pMs > ringMaxGCMs {
				ringMaxGCMs = pMs
			}
		}
	}
	if !t.initialized {
		t.initialized = true
		t.prevTime = now
		t.prevUserNs = uNs
		t.prevKernNs = kNs
		t.prevSSE = sse
		t.prevReports = rep
		t.prevChats = chat
	}
	dt := now.Sub(t.prevTime).Seconds()
	var userMsS, kernMsS, cpuPct, ssePerS, repPerS, chatPerS float64
	if dt >= 0.2 {
		du := float64(uNs-t.prevUserNs) / 1e6
		dk := float64(kNs-t.prevKernNs) / 1e6
		if du < 0 {
			du = 0
		}
		if dk < 0 {
			dk = 0
		}
		userMsS = du / dt
		kernMsS = dk / dt
		cpuPct = (userMsS + kernMsS) / (float64(logicalCPUs) * 10.0)
		if sse >= t.prevSSE {
			ssePerS = float64(sse-t.prevSSE) / dt
		}
		if rep >= t.prevReports {
			repPerS = float64(rep-t.prevReports) / dt
		}
		if chat >= t.prevChats {
			chatPerS = float64(chat-t.prevChats) / dt
		}
		t.prevTime = now
		t.prevUserNs = uNs
		t.prevKernNs = kNs
		t.prevSSE = sse
		t.prevReports = rep
		t.prevChats = chat
	}
	if ringMaxGCMs > t.maxGCPauseMs {
		t.maxGCPauseMs = ringMaxGCMs
	}
	maxGCMs := t.maxGCPauseMs
	sseDisp := uint64(0)
	if sse >= t.baseSSE {
		sseDisp = sse - t.baseSSE
	}
	repDisp := uint64(0)
	if rep >= t.baseReports {
		repDisp = rep - t.baseReports
	}
	chatDisp := uint64(0)
	if chat >= t.baseChats {
		chatDisp = chat - t.baseChats
	}
	t.mu.Unlock()

	return &ShellRuntimePerf{
		PID:                uint32(os.Getpid()),
		CPUPct:             roundShell2(cpuPct),
		CPUUserMsPerSec:    roundShell1(userMsS),
		CPUKernMsPerSec:    roundShell1(kernMsS),
		WorkingSetMB:       roundShell1(float64(wsBytes) / (1024 * 1024)),
		PrivateMB:          roundShell1(float64(privBytes) / (1024 * 1024)),
		HeapAllocMB:        roundShell1(float64(ms.HeapAlloc) / (1024 * 1024)),
		NumGoroutine:       runtime.NumGoroutine(),
		NumGC:              ms.NumGC,
		LastGCPauseMs:      roundShell2(lastGCMs),
		MaxGCPauseMs:       roundShell2(maxGCMs),
		SSEClients:         sseClients,
		SSEBroadcastsTotal: sseDisp,
		SSEBroadcastsPerS:  roundShell1(ssePerS),
		WorkerReportsTotal: repDisp,
		WorkerReportsPerS:  roundShell1(repPerS),
		ChatAlertsTotal:    chatDisp,
		ChatAlertsPerS:     roundShell1(chatPerS),
	}
}
