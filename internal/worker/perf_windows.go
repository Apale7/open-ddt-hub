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
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/protocol"

	"golang.org/x/sys/windows"
)

const (
	perfSampleInterval             = 5 * time.Second
	perfLogEveryNSamples           = 2 // log every 10s while enabled, immediately on transition/anomaly
	perfUIProbeTimeoutMs           = 500
	perfUIProbeAlertMs             = 30.0
	perfCPUAlertPct                = 4.0
	smtoAbortIfHung                = 0x0002
	wmNullPerf                     = 0x0000
	ntStatusSuccessPerf            = 0x00000000
	ntStatusNoMoreEntriesPerf      = 0x8000001A
	threadQueryLimitedAccessPerf   = 0x0800
	maxProcessThreadsGuardPerf     = 4096
	grGDIObjectsPerf               = 0
	grUserObjectsPerf              = 1
	threadQuerySetWin32StartAddr   = 9
	getModuleHandleFromAddressFlag = 0x00000004 | 0x00000002 // FROM_ADDRESS | UNCHANGED_REFCOUNT
)

var (
	modPsapiPerf                  = syscall.NewLazyDLL("psapi.dll")
	modUser32Perf                 = syscall.NewLazyDLL("user32.dll")
	modNtdllPerf                  = syscall.NewLazyDLL("ntdll.dll")
	procGetProcessMemoryInfoPerf  = modPsapiPerf.NewProc("GetProcessMemoryInfo")
	procGetProcessTimesPerf       = modKernel32W.NewProc("GetProcessTimes")
	procGetProcessHandleCntPerf   = modKernel32W.NewProc("GetProcessHandleCount")
	procGetProcessIoCountersPerf  = modKernel32W.NewProc("GetProcessIoCounters")
	procGetCurrentProcessPerf     = modKernel32W.NewProc("GetCurrentProcess")
	procGetThreadTimesPerf        = modKernel32W.NewProc("GetThreadTimes")
	procGetThreadIdPerf           = modKernel32W.NewProc("GetThreadId")
	procGetModuleHandleExWPerf    = modKernel32W.NewProc("GetModuleHandleExW")
	procGetModuleFileNameWPerf    = modKernel32W.NewProc("GetModuleFileNameW")
	procNtGetNextThreadPerf       = modNtdllPerf.NewProc("NtGetNextThread")
	procNtQueryInfoThreadPerf     = modNtdllPerf.NewProc("NtQueryInformationThread")
	procGetGuiResourcesPerf       = modUser32Perf.NewProc("GetGuiResources")
	procSendMessageTimeoutWPerf   = modUser32Perf.NewProc("SendMessageTimeoutW")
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

type ioCountersWin struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

// WorkerThreadHotspot identifies one top CPU-consuming thread inside a worker process.
type WorkerThreadHotspot struct {
	TID        uint32  `json:"tid"`
	Label      string  `json:"label"`
	UserMsPerS float64 `json:"u_ms_s"`
	KernMsPerS float64 `json:"k_ms_s"`
}

// WorkerLoginWaterfall records exact millisecond offsets from worker boot to each login milestone.
type WorkerLoginWaterfall struct {
	DirectLoginMs  int64 `json:"direct_login_ms,omitempty"`
	BridgeStartMs  int64 `json:"bridge_start_ms,omitempty"`
	FlashReadyMs   int64 `json:"flash_ready_ms,omitempty"`
	ConfigXMLMs    int64 `json:"config_xml_ms,omitempty"`
	LoadBoostOnMs  int64 `json:"boost_on_ms,omitempty"`
	LoginAshxMs    int64 `json:"login_ashx_ms,omitempty"`
	TCPConnectedMs int64 `json:"tcp_conn_ms,omitempty"`
	TCPKeyReadyMs  int64 `json:"tcp_key_ms,omitempty"`
	ProfileReadyMs int64 `json:"profile_ms,omitempty"`
}

// WorkerPerfSnapshot is a compact, privacy-free runtime performance sample collected per worker process
// only when the user opts into performance diagnostics telemetry in Settings.
type WorkerPerfSnapshot struct {
	SessionID         string                   `json:"session_id"`
	AccountID         string                   `json:"account_id,omitempty"`
	PID               uint32                   `json:"pid"`
	TimestampMs       int64                    `json:"timestamp_ms"`
	SampleSec         float64                  `json:"sample_sec"`
	LogicalCPUs       int                      `json:"logical_cpus"`
	Foreground        bool                     `json:"foreground"`
	PresentMode       string                   `json:"present_mode"` // "fg" | "hidden" | "park_behind" | "park_off"
	Compacted         bool                     `json:"compacted"`
	Visible           bool                     `json:"visible"`
	PaintHidden       bool                     `json:"paint_hidden"`
	BgSync            bool                     `json:"bg_sync"`
	Settled           bool                     `json:"settled"`
	ScaleHealing      bool                     `json:"scale_healing"`
	ScaleMode         int32                    `json:"scale_mode"`
	StageW            int32                    `json:"stage_w"`
	StageH            int32                    `json:"stage_h"`
	Quality           string                   `json:"quality"`
	SpeedUI           float64                  `json:"speed_ui"`
	SpeedEff          float64                  `json:"speed_eff"`
	SpeedAdjusted     bool                     `json:"speed_adj,omitempty"`
	PaintPending      bool                     `json:"paint_pend,omitempty"`
	CPUPct            float64                  `json:"cpu_pct"`
	CPUUserMsPerSec   float64                  `json:"cpu_user_ms_s"`
	CPUKernMsPerSec   float64                  `json:"cpu_kern_ms_s"`
	UIThrUserMsPerSec float64                  `json:"ui_thr_u_ms_s,omitempty"`
	UIThrKernMsPerSec float64                  `json:"ui_thr_k_ms_s,omitempty"`
	TopThreads        []WorkerThreadHotspot    `json:"top_threads,omitempty"`
	WorkingSetMB      float64                  `json:"ws_mb"`
	PrivateMB         float64                  `json:"private_mb"`
	PrivDeltaMB       float64                  `json:"priv_delta_mb,omitempty"`
	PageFaultsPerS    float64                  `json:"pf_s"`
	ThreadCount       int                      `json:"threads"`
	HandleCount       uint32                   `json:"handles"`
	GDIObjects        uint32                   `json:"gdi_objs,omitempty"`
	UserObjects       uint32                   `json:"user_objs,omitempty"`
	IOReadOpsPerS     float64                  `json:"io_r_ops_s,omitempty"`
	IOWriteOpsPerS    float64                  `json:"io_w_ops_s,omitempty"`
	IOReadKBPerS      float64                  `json:"io_r_kb_s,omitempty"`
	IOWriteKBPerS     float64                  `json:"io_w_kb_s,omitempty"`
	QPCPerS           float64                  `json:"qpc_s"`
	TimeCallsPerS     float64                  `json:"time_s"`
	SwtPerS           float64                  `json:"swt_s"`
	SwtOneShotPerS    float64                  `json:"swt_1s_s,omitempty"`
	SwtPeriodicPerS   float64                  `json:"swt_per_s,omitempty"`
	SwtFailCount      uint64                   `json:"swt_fail,omitempty"`
	SwtAbsCount       uint64                   `json:"swt_abs,omitempty"`
	SwtMaxDueMs       float64                  `json:"swt_max_due_ms,omitempty"`
	SetTimerPerS      float64                  `json:"set_tmr_s,omitempty"`
	ActiveWinTimers   int                      `json:"win_tmr_cnt,omitempty"`
	MinWinTimerMs     uint32                   `json:"win_tmr_min_ms,omitempty"`
	PaintPerS         float64                  `json:"paint_s"`
	PaintAvgMs        float64                  `json:"paint_avg_ms"`
	PaintMaxMs        float64                  `json:"paint_max_ms"`
	InvalPerS         float64                  `json:"inv_s"`
	InvalThrPerS      float64                  `json:"inv_thr_s"`
	InvalHidPerS      float64                  `json:"inv_hid_s"`
	UpdatePerS        float64                  `json:"upd_s"`
	UpdateThrPerS     float64                  `json:"upd_thr_s"`
	UIMsgPerS         float64                  `json:"ui_msg_s"`
	MsgFlashTickPerS  float64                  `json:"msg_tick_s,omitempty"`
	MsgUrlMonPerS     float64                  `json:"msg_url_s,omitempty"`
	MsgPaintPerS      float64                  `json:"msg_paint_s,omitempty"`
	MsgTimerPerS      float64                  `json:"msg_tmr_s,omitempty"`
	MsgInputPerS      float64                  `json:"msg_in_s,omitempty"`
	MsgAudioPerS      float64                  `json:"msg_aud_s,omitempty"`
	TickGapMaxMs      float64                  `json:"tick_gap_max_ms,omitempty"`
	TickDropPerS      float64                  `json:"tick_drop_s,omitempty"`
	UIDispatchMaxMs   float64                  `json:"ui_max_ms"`
	UIProbeMs         float64                  `json:"ui_probe_ms"`
	UIProbeHung       bool                     `json:"ui_probe_hung,omitempty"`
	UIStalls          uint64                   `json:"ui_stalls"`
	UILastStallMsg    uint32                   `json:"ui_stall_msg,omitempty"`
	UILastStallMs     int64                    `json:"ui_stall_ms,omitempty"`
	InputPrioPerS     float64                  `json:"in_prio_s"`
	SyncMaxMs         float64                  `json:"sync_max_ms"`
	FileOpensPerS     float64                  `json:"file_open_s,omitempty"`
	SolReadPerS       float64                  `json:"sol_r_s,omitempty"`
	SolWritePerS      float64                  `json:"sol_w_s,omitempty"`
	LastSolDomain     string                   `json:"sol_dom,omitempty"`
	BridgeReqPerS     float64                  `json:"br_req_s,omitempty"`
	BridgeInFlight    int64                    `json:"br_if,omitempty"`
	BridgeReqMaxMs    float64                  `json:"br_max_ms,omitempty"`
	TCPRxPktPerS      float64                  `json:"tcp_rx_p_s,omitempty"`
	TCPTxPktPerS      float64                  `json:"tcp_tx_p_s,omitempty"`
	TCPRxKBPerS       float64                  `json:"tcp_rx_kb_s,omitempty"`
	TCPTxKBPerS       float64                  `json:"tcp_tx_kb_s,omitempty"`
	TCPConnected      bool                     `json:"tcp_conn,omitempty"`
	TCPLastErr        string                   `json:"tcp_last_err,omitempty"`
	ReportPostPerS    float64                  `json:"rep_post_s,omitempty"`
	ReportPostMaxMs   float64                  `json:"rep_max_ms,omitempty"`
	RecentStalls      []flashhost.UIStallEvent `json:"recent_stalls,omitempty"`
	UICadence         []flashhost.UICadenceSample    `json:"ui_cadence,omitempty"`
	BridgeSlowReqs    []protocol.BridgeSlowReq `json:"bridge_slow_reqs,omitempty"`
	IconPack          *protocol.BridgeIconPackSample `json:"icon_pack,omitempty"`
	RecentTCP         []protocol.BridgeTCPEvent `json:"recent_tcp,omitempty"`
	Waterfall         *WorkerLoginWaterfall    `json:"waterfall,omitempty"`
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
	var extra strings.Builder
	if s.UIStalls > 0 && s.UILastStallMs > 0 {
		fmt.Fprintf(&extra, " stallMsg=0x%X(%dms)", s.UILastStallMsg, s.UILastStallMs)
	}
	if s.TickGapMaxMs > 0 || s.MsgFlashTickPerS > 0 {
		fmt.Fprintf(&extra, " | tick[msg=%.1f/s gaps>=65ms=%.1f/s gapMax=%.1fms]", s.MsgFlashTickPerS, s.TickDropPerS, s.TickGapMaxMs)
	}
	if s.SwtOneShotPerS > 0 || s.SwtPeriodicPerS > 0 || s.ActiveWinTimers > 0 || s.SwtFailCount > 0 || s.SwtMaxDueMs > 0 {
		fmt.Fprintf(&extra, " tmr[1s=%.0f per=%.0f win=%d(min=%dms)", s.SwtOneShotPerS, s.SwtPeriodicPerS, s.ActiveWinTimers, s.MinWinTimerMs)
		if s.SwtMaxDueMs > 0 {
			fmt.Fprintf(&extra, " maxDue=%.1fms", s.SwtMaxDueMs)
		}
		if s.SwtAbsCount > 0 {
			fmt.Fprintf(&extra, " abs=%d", s.SwtAbsCount)
		}
		if s.SwtFailCount > 0 {
			fmt.Fprintf(&extra, " fail=%d", s.SwtFailCount)
		}
		extra.WriteByte(']')
	}
	if s.IOReadOpsPerS > 0 || s.IOWriteOpsPerS > 0 || s.GDIObjects > 0 || s.UserObjects > 0 {
		fmt.Fprintf(&extra, " io[r=%.1f/s(%.0fKB) w=%.1f/s(%.0fKB)] gui[g=%d u=%d]",
			s.IOReadOpsPerS, s.IOReadKBPerS, s.IOWriteOpsPerS, s.IOWriteKBPerS, s.GDIObjects, s.UserObjects)
	}
	if s.SolReadPerS > 0 || s.SolWritePerS > 0 || s.LastSolDomain != "" {
		dom := s.LastSolDomain
		if dom == "" {
			dom = "-"
		}
		fmt.Fprintf(&extra, " sol[r=%.1f w=%.1f dom=%s]", s.SolReadPerS, s.SolWritePerS, dom)
	}
	if s.BridgeReqPerS > 0 || s.TCPRxPktPerS > 0 || s.TCPTxPktPerS > 0 || s.ReportPostPerS > 0 {
		fmt.Fprintf(&extra, " net[req=%.1f/s(if=%d max=%.1fms) tcp=%.0f/%.0fp/s(%.1fKB/s) rep=%.1f/s(%.1fms)]",
			s.BridgeReqPerS, s.BridgeInFlight, s.BridgeReqMaxMs,
			s.TCPRxPktPerS, s.TCPTxPktPerS, s.TCPRxKBPerS+s.TCPTxKBPerS,
			s.ReportPostPerS, s.ReportPostMaxMs)
	}
	if len(s.TopThreads) > 0 {
		parts := make([]string, 0, len(s.TopThreads))
		for _, th := range s.TopThreads {
			parts = append(parts, fmt.Sprintf("%s:%.0fu/%.0fk", th.Label, th.UserMsPerS, th.KernMsPerS))
		}
		fmt.Fprintf(&extra, " topThr[%s]", strings.Join(parts, ", "))
	}
	if s.ScaleHealing {
		extra.WriteString(" HEAL=1")
	}
	if s.SpeedAdjusted {
		extra.WriteString(" adj=1")
	}
	if s.PaintPending {
		extra.WriteString(" pend=1")
	}
	if s.TCPLastErr != "" {
		fmt.Fprintf(&extra, " tcpErr=%q", s.TCPLastErr)
	}
	privDeltaStr := ""
	if math.Abs(s.PrivDeltaMB) >= 1.0 {
		privDeltaStr = fmt.Sprintf("(%+.0f)", s.PrivDeltaMB)
	}
	return fmt.Sprintf(
		"role=%s vis=%d ph=%d bg=%d cmp=%d stg=%dx%d sm=%d q=%s spd=%.2gx | cpu=%.2f%%(u=%.0f k=%.0f ms/s) ws=%.0fMB priv=%.0fMB%s pf=%.0f/s thr=%d hnd=%d | swt=%.1f bp=%.1f(avg=%.1fms max=%.1fms) inv=%.0f(thr=%.0f hid=%.0f) upd=%.0f(thr=%.0f) qpc=%.0f time=%.0f | ui[msg=%.0f/s maxDsp=%.1fms probe=%s stalls=%d syncMax=%.1fms]%s",
		role, bool01(s.Visible), bool01(s.PaintHidden), bool01(s.BgSync), bool01(s.Compacted),
		s.StageW, s.StageH, s.ScaleMode, s.Quality, s.SpeedUI,
		s.CPUPct, s.CPUUserMsPerSec, s.CPUKernMsPerSec,
		s.WorkingSetMB, s.PrivateMB, privDeltaStr, s.PageFaultsPerS, s.ThreadCount, s.HandleCount,
		s.SwtPerS, s.PaintPerS, s.PaintAvgMs, s.PaintMaxMs,
		s.InvalPerS, s.InvalThrPerS, s.InvalHidPerS, s.UpdatePerS, s.UpdateThrPerS,
		s.QPCPerS, s.TimeCallsPerS,
		s.UIMsgPerS, s.UIDispatchMaxMs, probeStr, s.UIStalls, s.SyncMaxMs, extra.String(),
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

func readWorkerIOCounters() (ioCountersWin, bool) {
	if procGetProcessIoCountersPerf.Find() != nil {
		return ioCountersWin{}, false
	}
	hProc, _, _ := procGetCurrentProcessPerf.Call()
	if hProc == 0 {
		return ioCountersWin{}, false
	}
	var io ioCountersWin
	if r, _, _ := procGetProcessIoCountersPerf.Call(hProc, uintptr(unsafe.Pointer(&io))); r == 0 {
		return ioCountersWin{}, false
	}
	return io, true
}

func readWorkerGuiResources() (gdi, user uint32) {
	if procGetGuiResourcesPerf.Find() != nil {
		return 0, 0
	}
	hProc, _, _ := procGetCurrentProcessPerf.Call()
	if hProc == 0 {
		return 0, 0
	}
	rG, _, _ := procGetGuiResourcesPerf.Call(hProc, grGDIObjectsPerf)
	rU, _, _ := procGetGuiResourcesPerf.Call(hProc, grUserObjectsPerf)
	return uint32(rG), uint32(rU)
}

type threadCPUSample struct {
	userNs    int64
	kernNs    int64
	startAddr uintptr
}

func resolveStartAddrLabel(addr uintptr, cache map[uintptr]string) string {
	if addr == 0 {
		return "unknown"
	}
	if lbl, ok := cache[addr]; ok {
		return lbl
	}
	lbl := fmt.Sprintf("0x%X", addr)
	if procGetModuleHandleExWPerf.Find() == nil && procGetModuleFileNameWPerf.Find() == nil {
		var hMod uintptr
		if r, _, _ := procGetModuleHandleExWPerf.Call(getModuleHandleFromAddressFlag, addr, uintptr(unsafe.Pointer(&hMod))); r != 0 && hMod != 0 {
			var buf [260]uint16
			if n, _, _ := procGetModuleFileNameWPerf.Call(hMod, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); n > 0 {
				name := filepath.Base(syscall.UTF16ToString(buf[:n]))
				low := strings.ToLower(name)
				switch {
				case strings.HasPrefix(low, "flash64") || strings.HasPrefix(low, "npswf"):
					name = "Flash"
				case strings.HasPrefix(low, "ddthub"):
					name = "Go"
				}
				lbl = fmt.Sprintf("%s+0x%X", name, addr-hMod)
			}
		}
	}
	if len(cache) >= 512 {
		clear(cache)
	}
	cache[addr] = lbl
	return lbl
}

// sampleWorkerThreadsFast enumerates ONLY the current worker's threads via zero-fault NtGetNextThread
// and collects per-thread CPU times & start module attribution in one pass.
func sampleWorkerThreadsFast(
	prev map[uint32]threadCPUSample,
	addrCache map[uintptr]string,
	uiTID uint32,
	dt float64,
) (count int, cur map[uint32]threadCPUSample, uiUserMsS, uiKernMsS float64, top []WorkerThreadHotspot, ok bool) {
	if procNtGetNextThreadPerf.Find() != nil {
		return 0, nil, 0, 0, nil, false
	}
	hProc, _, _ := procGetCurrentProcessPerf.Call()
	if hProc == 0 {
		return 0, nil, 0, 0, nil, false
	}
	hasThreadTimes := procGetThreadTimesPerf.Find() == nil && procGetThreadIdPerf.Find() == nil
	hasQueryStart := procNtQueryInfoThreadPerf.Find() == nil

	cur = make(map[uint32]threadCPUSample, len(prev)+8)
	var curHandle uintptr
	defer func() {
		if curHandle != 0 {
			procCloseHandle.Call(curHandle)
		}
	}()

	var candidates []WorkerThreadHotspot
	for count < maxProcessThreadsGuardPerf {
		var next uintptr
		status, _, _ := procNtGetNextThreadPerf.Call(
			hProc,
			curHandle,
			threadQueryLimitedAccessPerf,
			0,
			0,
			uintptr(unsafe.Pointer(&next)),
		)
		if curHandle != 0 {
			procCloseHandle.Call(curHandle)
			curHandle = 0
		}
		if uint32(status) == ntStatusNoMoreEntriesPerf {
			ok = true
			break
		}
		if uint32(status) != ntStatusSuccessPerf || next == 0 {
			return 0, nil, 0, 0, nil, false
		}
		curHandle = next
		count++

		if hasThreadTimes {
			tidRaw, _, _ := procGetThreadIdPerf.Call(curHandle)
			tid := uint32(tidRaw)
			if tid == 0 {
				continue
			}
			var cr, ex, kt, ut syscall.Filetime
			if r, _, _ := procGetThreadTimesPerf.Call(
				curHandle,
				uintptr(unsafe.Pointer(&cr)),
				uintptr(unsafe.Pointer(&ex)),
				uintptr(unsafe.Pointer(&kt)),
				uintptr(unsafe.Pointer(&ut)),
			); r != 0 {
				uNs := ut.Nanoseconds()
				kNs := kt.Nanoseconds()
				p, existed := prev[tid]
				startAddr := p.startAddr
				if !existed && hasQueryStart && tid != uiTID {
					var sa uintptr
					var retLen uint32
					if st, _, _ := procNtQueryInfoThreadPerf.Call(
						curHandle,
						threadQuerySetWin32StartAddr,
						uintptr(unsafe.Pointer(&sa)),
						unsafe.Sizeof(sa),
						uintptr(unsafe.Pointer(&retLen)),
					); uint32(st) == ntStatusSuccessPerf {
						startAddr = sa
					}
				}
				cur[tid] = threadCPUSample{userNs: uNs, kernNs: kNs, startAddr: startAddr}
				if existed && dt > 0 {
					du := float64(uNs-p.userNs) / 1e6 / dt
					dk := float64(kNs-p.kernNs) / 1e6 / dt
					if du < 0 {
						du = 0
					}
					if dk < 0 {
						dk = 0
					}
					if tid == uiTID {
						uiUserMsS = du
						uiKernMsS = dk
					}
					if du+dk >= 3.0 {
						lbl := ""
						if tid == uiTID {
							lbl = "UI"
						} else {
							lbl = resolveStartAddrLabel(startAddr, addrCache)
						}
						candidates = append(candidates, WorkerThreadHotspot{
							TID:        tid,
							Label:      lbl,
							UserMsPerS: round1(du),
							KernMsPerS: round1(dk),
						})
					}
				}
			}
		}
	}

	if len(candidates) > 0 {
		sort.Slice(candidates, func(i, j int) bool {
			return (candidates[i].UserMsPerS + candidates[i].KernMsPerS) > (candidates[j].UserMsPerS + candidates[j].KernMsPerS)
		})
		if len(candidates) > 3 {
			candidates = candidates[:3]
		}
		top = candidates
	}
	return count, cur, uiUserMsS, uiKernMsS, top, ok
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

type workerReportMetrics struct {
	postCount atomic.Uint64
	postMaxNs atomic.Int64
}

func (m *workerReportMetrics) record(durNs int64) {
	if m == nil {
		return
	}
	m.postCount.Add(1)
	for {
		cur := m.postMaxNs.Load()
		if durNs <= cur || m.postMaxNs.CompareAndSwap(cur, durNs) {
			return
		}
	}
}

type workerLoginWaterfallTracker struct {
	mu     sync.RWMutex
	bootAt time.Time
	wf     WorkerLoginWaterfall
}

func newWorkerLoginWaterfallTracker(bootAt time.Time) *workerLoginWaterfallTracker {
	return &workerLoginWaterfallTracker{bootAt: bootAt}
}

func (w *workerLoginWaterfallTracker) mark(field string, now time.Time) {
	if w == nil {
		return
	}
	ms := now.Sub(w.bootAt).Milliseconds()
	if ms < 1 {
		ms = 1
	}
	w.mu.Lock()
	switch field {
	case "direct_login":
		if w.wf.DirectLoginMs == 0 {
			w.wf.DirectLoginMs = ms
		}
	case "bridge":
		if w.wf.BridgeStartMs == 0 {
			w.wf.BridgeStartMs = ms
		}
	case "flash":
		if w.wf.FlashReadyMs == 0 {
			w.wf.FlashReadyMs = ms
		}
	case "config":
		if w.wf.ConfigXMLMs == 0 {
			w.wf.ConfigXMLMs = ms
		}
	case "boost_on":
		if w.wf.LoadBoostOnMs == 0 {
			w.wf.LoadBoostOnMs = ms
		}
	case "login_ashx":
		if w.wf.LoginAshxMs == 0 {
			w.wf.LoginAshxMs = ms
		}
	case "tcp_conn":
		if w.wf.TCPConnectedMs == 0 {
			w.wf.TCPConnectedMs = ms
		}
	case "tcp_key":
		if w.wf.TCPKeyReadyMs == 0 {
			w.wf.TCPKeyReadyMs = ms
		}
	case "profile":
		if w.wf.ProfileReadyMs == 0 {
			w.wf.ProfileReadyMs = ms
		}
	}
	w.mu.Unlock()
}

func (w *workerLoginWaterfallTracker) snapshot() *WorkerLoginWaterfall {
	if w == nil {
		return nil
	}
	w.mu.RLock()
	cp := w.wf
	w.mu.RUnlock()
	if cp == (WorkerLoginWaterfall{}) {
		return nil
	}
	return &cp
}

// workerPerfCollector runs an opt-in 5s sampling goroutine ONLY while enabled (default OFF).
// When disabled, it spawns zero goroutines, zero timers, and produces zero worker.log output.
type workerPerfCollector struct {
	sessionID     string
	accountID     string
	pid           uint32
	perfURL       string
	authToken     string
	httpClient    *http.Client
	host          *flashhost.Host
	bridge        *protocol.ClassicBridge
	reportMetrics *workerReportMetrics
	waterfall     *workerLoginWaterfallTracker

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
	bridge *protocol.ClassicBridge,
	reportMetrics *workerReportMetrics,
	waterfall *workerLoginWaterfallTracker,
) *workerPerfCollector {
	return &workerPerfCollector{
		sessionID:     sessionID,
		accountID:     accountID,
		pid:           uint32(os.Getpid()),
		perfURL:       deriveWorkerPerfURL(reportURL),
		authToken:     authToken,
		httpClient:    httpClient,
		host:          host,
		bridge:        bridge,
		reportMetrics: reportMetrics,
		waterfall:     waterfall,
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
	if c.bridge != nil {
		c.bridge.SetPerfTraceEnabled(enabled)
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

func (c *workerPerfCollector) Reset() {
	if c == nil {
		return
	}
	flashhost.ResetPerfPeaksAndEvents()
	if c.bridge != nil {
		c.bridge.ResetPerfTrace()
	}
	c.syncMaxNs.Store(0)
	if c.reportMetrics != nil {
		c.reportMetrics.postMaxNs.Store(0)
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
	_, prevPrivBytes, prevPF := readWorkerMemoryInfo()
	prevIO, hasPrevIO := readWorkerIOCounters()
	prevCtr := flashhost.ReadPerfCounters(true)
	prevBr := c.bridge.PerfStats(true)
	var prevRepCnt uint64
	if c.reportMetrics != nil {
		prevRepCnt = c.reportMetrics.postCount.Load()
		c.reportMetrics.postMaxNs.Store(0)
	}
	addrCache := make(map[uintptr]string, 64)
	_, prevThreads, _, _, _, _ := sampleWorkerThreadsFast(nil, addrCache, c.host.UIThreadID(), 0)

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
			curIO, hasCurIO := readWorkerIOCounters()
			gdiObjs, userObjs := readWorkerGuiResources()
			ctr := flashhost.ReadPerfCounters(true)
			br := c.bridge.PerfStats(true)
			hSt := c.host.PerfStateSnapshot()
			probeMs, probeHung := probeWindowUIThreadLatency(c.host.HWND())
			syncMaxNs := c.syncMaxNs.Swap(0)

			thrCnt, curThreads, uiThrU, uiThrK, topThrs, thrOK := sampleWorkerThreadsFast(prevThreads, addrCache, c.host.UIThreadID(), dt)
			if !thrOK {
				thrCnt = countProcessThreads(c.pid, &threadFallbackBuf)
			} else {
				prevThreads = curThreads
			}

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

			var ioROps, ioWOps, ioRKB, ioWKB float64
			if hasCurIO && hasPrevIO {
				if curIO.ReadOperationCount >= prevIO.ReadOperationCount {
					ioROps = float64(curIO.ReadOperationCount-prevIO.ReadOperationCount) / dt
				}
				if curIO.WriteOperationCount >= prevIO.WriteOperationCount {
					ioWOps = float64(curIO.WriteOperationCount-prevIO.WriteOperationCount) / dt
				}
				if curIO.ReadTransferCount >= prevIO.ReadTransferCount {
					ioRKB = float64(curIO.ReadTransferCount-prevIO.ReadTransferCount) / 1024.0 / dt
				}
				if curIO.WriteTransferCount >= prevIO.WriteTransferCount {
					ioWKB = float64(curIO.WriteTransferCount-prevIO.WriteTransferCount) / 1024.0 / dt
				}
			}

			var repPerS, repMaxMs float64
			if c.reportMetrics != nil {
				curRepCnt := c.reportMetrics.postCount.Load()
				if curRepCnt >= prevRepCnt {
					repPerS = float64(curRepCnt-prevRepCnt) / dt
				}
				prevRepCnt = curRepCnt
				repMaxMs = float64(c.reportMetrics.postMaxNs.Swap(0)) / 1e6
			}

			recentStalls := flashhost.ReadUIStallEvents()
			if len(recentStalls) > 16 {
				recentStalls = recentStalls[len(recentStalls)-16:]
			}
			brSlow := br.SlowReqs
			if len(brSlow) > 10 {
				brSlow = brSlow[len(brSlow)-10:]
			}

			privMB := float64(privBytes) / (1024 * 1024)
			privDeltaMB := (float64(privBytes) - float64(prevPrivBytes)) / (1024 * 1024)

			snap := WorkerPerfSnapshot{
				SessionID:         c.sessionID,
				AccountID:         c.accountID,
				PID:               c.pid,
				TimestampMs:       now.UnixMilli(),
				SampleSec:         round2(dt),
				LogicalCPUs:       logicalCPUs,
				Foreground:        wSt.foreground,
				PresentMode:       wSt.presentMode,
				Compacted:         wSt.compacted,
				Visible:           hSt.Visible,
				PaintHidden:       hSt.PaintHidden,
				BgSync:            hSt.BgSync,
				Settled:           hSt.Settled,
				ScaleHealing:      hSt.ScaleHealing,
				ScaleMode:         hSt.ScaleMode,
				StageW:            hSt.StageW,
				StageH:            hSt.StageH,
				Quality:           wSt.quality,
				SpeedUI:           hSt.SpeedUI,
				SpeedEff:          hSt.SpeedEff,
				SpeedAdjusted:     hSt.SpeedAdjusted,
				PaintPending:      hSt.PaintPending,
				CPUPct:            round2(cpuPct),
				CPUUserMsPerSec:   round1(userMsPerS),
				CPUKernMsPerSec:   round1(kernMsPerS),
				UIThrUserMsPerSec: round1(uiThrU),
				UIThrKernMsPerSec: round1(uiThrK),
				TopThreads:        topThrs,
				WorkingSetMB:      round1(float64(wsBytes) / (1024 * 1024)),
				PrivateMB:         round1(privMB),
				PrivDeltaMB:       round1(privDeltaMB),
				PageFaultsPerS:    round1(float64(dPF) / dt),
				ThreadCount:       thrCnt,
				HandleCount:       readWorkerHandleCount(),
				GDIObjects:        gdiObjs,
				UserObjects:       userObjs,
				IOReadOpsPerS:     round1(ioROps),
				IOWriteOpsPerS:    round1(ioWOps),
				IOReadKBPerS:      round1(ioRKB),
				IOWriteKBPerS:     round1(ioWKB),
				QPCPerS:           round1(float64(ctr.QPC-prevCtr.QPC) / dt),
				TimeCallsPerS:     round1(float64(ctr.TimeCalls-prevCtr.TimeCalls) / dt),
				SwtPerS:           round1(float64(ctr.SwtCalls-prevCtr.SwtCalls) / dt),
				SwtOneShotPerS:    round1(float64(ctr.SwtOneShot-prevCtr.SwtOneShot) / dt),
				SwtPeriodicPerS:   round1(float64(ctr.SwtPeriodic-prevCtr.SwtPeriodic) / dt),
				SwtFailCount:      ctr.SwtFail - prevCtr.SwtFail,
				SwtAbsCount:       ctr.SwtAbsCount - prevCtr.SwtAbsCount,
				SwtMaxDueMs:       round1(float64(ctr.SwtMaxDue100ns) / 10_000.0),
				SetTimerPerS:      round1(float64(ctr.SetTimerCalls-prevCtr.SetTimerCalls) / dt),
				ActiveWinTimers:   ctr.ActiveWinTimers,
				MinWinTimerMs:     ctr.MinWinTimerMs,
				PaintPerS:         round1(float64(dPaintCnt) / dt),
				PaintAvgMs:        round2(paintAvgMs),
				PaintMaxMs:        round2(float64(ctr.PaintMaxNs) / 1e6),
				InvalPerS:         round1(float64(ctr.InvalTotal-prevCtr.InvalTotal) / dt),
				InvalThrPerS:      round1(float64(ctr.InvalThrottled-prevCtr.InvalThrottled) / dt),
				InvalHidPerS:      round1(float64(ctr.InvalHidden-prevCtr.InvalHidden) / dt),
				UpdatePerS:        round1(float64(ctr.UpdateTotal-prevCtr.UpdateTotal) / dt),
				UpdateThrPerS:     round1(float64(ctr.UpdateThrottled-prevCtr.UpdateThrottled) / dt),
				UIMsgPerS:         round1(float64(ctr.UIMsgCount-prevCtr.UIMsgCount) / dt),
				MsgFlashTickPerS:  round1(float64(ctr.MsgFlashTick-prevCtr.MsgFlashTick) / dt),
				MsgUrlMonPerS:     round1(float64(ctr.MsgUrlMon-prevCtr.MsgUrlMon) / dt),
				MsgPaintPerS:      round1(float64(ctr.MsgPaint-prevCtr.MsgPaint) / dt),
				MsgTimerPerS:      round1(float64(ctr.MsgTimer-prevCtr.MsgTimer) / dt),
				MsgInputPerS:      round1(float64(ctr.MsgInput-prevCtr.MsgInput) / dt),
				MsgAudioPerS:      round1(float64(ctr.MsgAudio-prevCtr.MsgAudio) / dt),
				TickGapMaxMs:      round1(float64(ctr.TickGapMaxNs) / 1e6),
				TickDropPerS:      round1(float64(ctr.TickDropCount-prevCtr.TickDropCount) / dt),
				UIDispatchMaxMs:   round2(float64(ctr.UIDispatchMaxNs) / 1e6),
				UIProbeMs:         round2(probeMs),
				UIProbeHung:       probeHung,
				UIStalls:          dStalls,
				UILastStallMsg:    ctr.UILastStallMsg,
				UILastStallMs:     ctr.UILastStallMs,
				InputPrioPerS:     round1(float64(ctr.InputPriorityHit-prevCtr.InputPriorityHit) / dt),
				SyncMaxMs:         round2(float64(syncMaxNs) / 1e6),
				FileOpensPerS:     round1(float64(ctr.FileOpensTotal-prevCtr.FileOpensTotal) / dt),
				SolReadPerS:       round1(float64(ctr.SolReadOpens-prevCtr.SolReadOpens) / dt),
				SolWritePerS:      round1(float64(ctr.SolWriteOpens-prevCtr.SolWriteOpens) / dt),
				LastSolDomain:     ctr.LastSolDomain,
				BridgeReqPerS:     round1(float64(br.ReqCount-prevBr.ReqCount) / dt),
				BridgeInFlight:    br.ReqInFlight,
				BridgeReqMaxMs:    round1(float64(br.ReqMaxNs) / 1e6),
				TCPRxPktPerS:      round1(float64(br.TCPRxPackets-prevBr.TCPRxPackets) / dt),
				TCPTxPktPerS:      round1(float64(br.TCPTxPackets-prevBr.TCPTxPackets) / dt),
				TCPRxKBPerS:       round1(float64(br.TCPRxBytes-prevBr.TCPRxBytes) / 1024.0 / dt),
				TCPTxKBPerS:       round1(float64(br.TCPTxBytes-prevBr.TCPTxBytes) / 1024.0 / dt),
				TCPConnected:      br.TCPConnected,
				TCPLastErr:        br.TCPLastErr,
				ReportPostPerS:    round1(repPerS),
				ReportPostMaxMs:   round1(repMaxMs),
				RecentStalls:      recentStalls,
				UICadence:         flashhost.ReadUICadence(time.Now()),
				BridgeSlowReqs:    brSlow,
				IconPack:          br.IconPack,
				RecentTCP:         br.RecentTCP,
				Waterfall:         c.waterfall.snapshot(),
			}

			prevTime = now
			prevUserNs, prevKernNs = userNs, kernNs
			prevPrivBytes = privBytes
			prevPF = pf
			prevIO, hasPrevIO = curIO, hasCurIO
			prevCtr = ctr
			prevBr = br
			sampleIdx++

			c.pushPerf(snap)

			sig := fmt.Sprintf("%s|%v|%s|%.2f|%dx%d",
				snap.PresentMode, snap.Compacted, snap.Quality, snap.SpeedUI, snap.StageW, snap.StageH)
			anomaly := snap.UIStalls > 0 || snap.UIProbeHung || snap.UIProbeMs >= perfUIProbeAlertMs ||
				snap.CPUPct >= perfCPUAlertPct || snap.ScaleHealing || snap.TickDropPerS >= 0.5 || math.Abs(snap.PrivDeltaMB) >= 20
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
