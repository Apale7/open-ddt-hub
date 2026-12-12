//go:build windows

package flashhost

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

// Process-wide opt-in atomic performance counters (default OFF = zero sampling overhead).
// When enabled via SetPerfTelemetryEnabled(true), Flash IAT hooks and the STA UI message loop
// record lightweight counters and bounded diagnostic histories.
var (
	gPerfTelemetryEnabled atomic.Bool

	gPerfQPC              atomic.Uint64
	gPerfTimeCalls        atomic.Uint64
	gPerfSwtCalls         atomic.Uint64 // SetWaitableTimerEx + SetWaitableTimer calls
	gPerfSwtOneShot       atomic.Uint64 // lPeriod == 0 (timeline/frame scheduler)
	gPerfSwtPeriodic      atomic.Uint64 // lPeriod > 0 (AudioThread/AudioInterface)
	gPerfSwtFail          atomic.Uint64 // SetWaitableTimer/Ex calls returning 0
	gPerfSwtAbsCount      atomic.Uint64 // SetWaitableTimer/Ex calls with non-negative (absolute) due time
	gPerfSwtMaxDue100ns   atomic.Int64  // Peak abs(relative due time) in 100ns units passed to kernel
	gPerfSetTimerCalls    atomic.Uint64
	gPerfInvalTotal       atomic.Uint64
	gPerfInvalThrottled   atomic.Uint64
	gPerfInvalHidden      atomic.Uint64
	gPerfUpdateTotal      atomic.Uint64
	gPerfUpdateThrottled  atomic.Uint64
	gPerfUpdateHidden     atomic.Uint64
	gPerfPaintCount       atomic.Uint64
	gPerfPaintTotalNs     atomic.Uint64
	gPerfPaintMaxNs       atomic.Int64
	gPerfUIMsgCount       atomic.Uint64
	gPerfMsgFlashTick     atomic.Uint64 // 0x0401 (Flash frame tick)
	gPerfMsgUrlMon        atomic.Uint64 // 0x0465 (UrlMon HTTP loader completion)
	gPerfMsgPaint         atomic.Uint64 // 0x000F (WM_PAINT)
	gPerfMsgTimer         atomic.Uint64 // 0x0113 (WM_TIMER)
	gPerfMsgInput         atomic.Uint64 // WM_KEY* / WM_MOUSE*
	gPerfMsgAudio         atomic.Uint64 // 0x0373 / MM_WOM_*
	gPerfFileOpensTotal   atomic.Uint64 // CreateFileW calls from Flash OCX
	gPerfSolReadOpens     atomic.Uint64 // Read-only .sol opens
	gPerfSolWriteOpens    atomic.Uint64 // Write/create .sol opens
	gPerfLastSolDomain    atomic.Value  // string (sanitized host under #SharedObjects)
	gPerfUIDispatchMaxNs  atomic.Int64
	gPerfUIStallCount     atomic.Uint64 // Single UI message dispatches >= 50ms
	gPerfUILastStallMsg   atomic.Uint32 // Win32 MSG.Message ID of the most recent >=50ms stall
	gPerfUILastStallMs    atomic.Int64  // Duration (ms) of the most recent >=50ms stall
	gPerfInputPriorityHit atomic.Uint64
	gPerfTickLastNs       atomic.Int64  // UnixNano of previous 0x0401 Flash tick
	gPerfTickGapMaxNs     atomic.Int64  // Peak interval between consecutive 0x0401 ticks
	gPerfTickDropCount    atomic.Uint64 // Count of tick gaps >= 65ms

	gPerfStallMu   sync.Mutex
	gPerfStallRing []UIStallEvent
)

const (
	uiDispatchStallThresholdNs = int64(50_000_000) // 50ms single-message stall threshold
	tickFrameDropThresholdNs   = int64(65_000_000) // 65ms inter-tick gap (~1.6x of 40ms 25fps frame)
	tickFrameGapIgnoreNs       = int64(5_000_000_000)
	maxUIStallRingEntries      = 48
)

// UIStallEvent captures a single >=50ms UI message dispatch on Flash's STA thread,
// breaking down total dispatch duration vs GDI BeginPaint/EndPaint time spent inside it.
type UIStallEvent struct {
	TimestampMs int64   `json:"ts_ms"`
	Msg         uint32  `json:"msg"`
	MsgName     string  `json:"msg_name"`
	DurMs       float64 `json:"dur_ms"`
	PaintMs     float64 `json:"paint_ms"`
}

// DecodeWin32MsgName returns a concise human-readable label for common Flash/Win32 UI messages.
func DecodeWin32MsgName(msg uint32) string {
	switch msg {
	case 0x000F:
		return "WM_PAINT"
	case 0x0113:
		return "WM_TIMER"
	case 0x0200:
		return "WM_MOUSEMOVE"
	case 0x0201:
		return "WM_LBUTTONDOWN"
	case 0x0202:
		return "WM_LBUTTONUP"
	case 0x0204:
		return "WM_RBUTTONDOWN"
	case 0x0205:
		return "WM_RBUTTONUP"
	case 0x0100:
		return "WM_KEYDOWN"
	case 0x0101:
		return "WM_KEYUP"
	case 0x0373:
		return "WM_SOCKET_NOTIFY"
	case 0x03BB, 0x03BC, 0x03BD:
		return "AUDIO_CB"
	case 0x0401:
		return "FLASH_TICK"
	case 0x0465:
		return "URLMON_HTTP"
	case wmDDTPaintDue:
		return "PAINT_DUE"
	case uint32(WmHostSyncLayout):
		return "SYNC_LAYOUT"
	case uint32(WmHostActivateFocus):
		return "ACTIVATE_FG"
	case uint32(WmHostYieldForeground):
		return "YIELD_FG"
	default:
		return fmt.Sprintf("0x%X", msg)
	}
}

// SetPerfTelemetryEnabled toggles in-process Flash/UI telemetry collection live (default false).
func SetPerfTelemetryEnabled(enabled bool) {
	syncHotpathPerfFlag(enabled)
	prev := gPerfTelemetryEnabled.Swap(enabled)
	if enabled && !prev {
		ResetPerfPeaksAndEvents()
	}
}

// ResetPerfPeaksAndEvents clears per-window peak gauges and the UI stall ring buffer.
func ResetPerfPeaksAndEvents() {
	gUICadence.reset()
	gPerfPaintMaxNs.Store(0)
	gPerfUIDispatchMaxNs.Store(0)
	gPerfUILastStallMsg.Store(0)
	gPerfUILastStallMs.Store(0)
	gPerfTickLastNs.Store(0)
	gPerfTickGapMaxNs.Store(0)
	gPerfSwtMaxDue100ns.Store(0)
	gPerfStallMu.Lock()
	gPerfStallRing = nil
	gPerfStallMu.Unlock()
}

// IsPerfTelemetryEnabled reports whether opt-in performance telemetry is active in this process.
func IsPerfTelemetryEnabled() bool {
	return gPerfTelemetryEnabled.Load()
}

func atomicMaxInt64(dst *atomic.Int64, val int64) {
	for {
		cur := dst.Load()
		if val <= cur {
			return
		}
		if dst.CompareAndSwap(cur, val) {
			return
		}
	}
}

func recordPaintDurationPerf(durNs int64) {
	if durNs < 0 {
		durNs = 0
	}
	gPerfPaintTotalNs.Add(uint64(durNs))
	atomicMaxInt64(&gPerfPaintMaxNs, durNs)
}

func recordSwtDuePerf(due100ns int64) {
	if due100ns >= 0 {
		gPerfSwtAbsCount.Add(1)
		return
	}
	mag := -due100ns
	if mag < 0 {
		// Handle math.MinInt64 safely without overflow
		mag = 1<<63 - 1
	}
	atomicMaxInt64(&gPerfSwtMaxDue100ns, mag)
}

func recordUIDispatchPerf(msg uint32, durNs, paintDurNs int64) {
	now := time.Now()
	gUICadence.dispatch(now, msg, time.Duration(durNs))
	gPerfUIMsgCount.Add(1)
	switch {
	case msg == 0x0401:
		gPerfMsgFlashTick.Add(1)
		nowNs := now.UnixNano()
		if prev := gPerfTickLastNs.Swap(nowNs); prev > 0 {
			gap := nowNs - prev
			if gap > 0 && gap < tickFrameGapIgnoreNs {
				atomicMaxInt64(&gPerfTickGapMaxNs, gap)
				if gap >= tickFrameDropThresholdNs {
					gPerfTickDropCount.Add(1)
				}
			}
		}
	case msg == 0x0465:
		gPerfMsgUrlMon.Add(1)
	case msg == 0x000F:
		gPerfMsgPaint.Add(1)
	case msg == 0x0113:
		gPerfMsgTimer.Add(1)
	case (msg >= 0x0100 && msg <= 0x0109) || (msg >= 0x0200 && msg <= 0x020E):
		gPerfMsgInput.Add(1)
	case msg == 0x0373 || (msg >= 0x03BB && msg <= 0x03BD):
		gPerfMsgAudio.Add(1)
	}
	if durNs <= 0 {
		return
	}
	atomicMaxInt64(&gPerfUIDispatchMaxNs, durNs)
	if durNs >= uiDispatchStallThresholdNs {
		gPerfUIStallCount.Add(1)
		gPerfUILastStallMsg.Store(msg)
		gPerfUILastStallMs.Store(durNs / 1_000_000)
		if paintDurNs < 0 {
			paintDurNs = 0
		}
		if paintDurNs > durNs {
			paintDurNs = durNs
		}
		ev := UIStallEvent{
			TimestampMs: now.UnixMilli(),
			Msg:         msg,
			MsgName:     DecodeWin32MsgName(msg),
			DurMs:       float64(durNs/100_000) / 10.0,
			PaintMs:     float64(paintDurNs/100_000) / 10.0,
		}
		gPerfStallMu.Lock()
		if len(gPerfStallRing) >= maxUIStallRingEntries {
			copy(gPerfStallRing, gPerfStallRing[1:])
			gPerfStallRing[len(gPerfStallRing)-1] = ev
		} else {
			gPerfStallRing = append(gPerfStallRing, ev)
		}
		gPerfStallMu.Unlock()
	}
}

// ReadUIStallEvents returns a copy of the most recent >=50ms UI dispatch stalls (up to 48).
func ReadUIStallEvents() []UIStallEvent {
	gPerfStallMu.Lock()
	defer gPerfStallMu.Unlock()
	if len(gPerfStallRing) == 0 {
		return nil
	}
	out := make([]UIStallEvent, len(gPerfStallRing))
	copy(out, gPerfStallRing)
	return out
}

// PerfCounterSnapshot captures cumulative atomic hook/UI counters and resets per-window peaks when resetPeaks is true.
type PerfCounterSnapshot struct {
	QPC              uint64
	TimeCalls        uint64
	SwtCalls         uint64
	SwtOneShot       uint64
	SwtPeriodic      uint64
	SwtFail          uint64
	SwtAbsCount      uint64
	SwtMaxDue100ns   int64
	SetTimerCalls    uint64
	ActiveWinTimers  int
	MinWinTimerMs    uint32
	InvalTotal       uint64
	InvalThrottled   uint64
	InvalHidden      uint64
	UpdateTotal      uint64
	UpdateThrottled  uint64
	UpdateHidden     uint64
	PaintCount       uint64
	PaintTotalNs     uint64
	PaintMaxNs       int64
	UIMsgCount       uint64
	MsgFlashTick     uint64
	MsgUrlMon        uint64
	MsgPaint         uint64
	MsgTimer         uint64
	MsgInput         uint64
	MsgAudio         uint64
	FileOpensTotal   uint64
	SolReadOpens     uint64
	SolWriteOpens    uint64
	LastSolDomain    string
	UIDispatchMaxNs  int64
	UIStallCount     uint64
	UILastStallMsg   uint32
	UILastStallMs    int64
	InputPriorityHit uint64
	TickGapMaxNs     int64
	TickDropCount    uint64
}

// ReadPerfCounters reads the current process-wide Flash/UI atomic telemetry counters.
// When resetPeaks is true, per-interval peak gauges (PaintMaxNs, UIDispatchMaxNs) are atomically reset.
func ReadPerfCounters(resetPeaks bool) PerfCounterSnapshot {
	activeTmr, minTmrMs := activeWinTimerSummary()
	lastSolDom, _ := gPerfLastSolDomain.Load().(string)
	snap := PerfCounterSnapshot{
		QPC:              gPerfQPC.Load(),
		TimeCalls:        gPerfTimeCalls.Load(),
		SwtCalls:         gPerfSwtCalls.Load(),
		SwtOneShot:       gPerfSwtOneShot.Load(),
		SwtPeriodic:      gPerfSwtPeriodic.Load(),
		SwtFail:          gPerfSwtFail.Load(),
		SwtAbsCount:      gPerfSwtAbsCount.Load(),
		SetTimerCalls:    gPerfSetTimerCalls.Load(),
		ActiveWinTimers:  activeTmr,
		MinWinTimerMs:    minTmrMs,
		InvalTotal:       gPerfInvalTotal.Load(),
		InvalThrottled:   gPerfInvalThrottled.Load(),
		InvalHidden:      gPerfInvalHidden.Load(),
		UpdateTotal:      gPerfUpdateTotal.Load(),
		UpdateThrottled:  gPerfUpdateThrottled.Load(),
		UpdateHidden:     gPerfUpdateHidden.Load(),
		PaintCount:       gPerfPaintCount.Load(),
		PaintTotalNs:     gPerfPaintTotalNs.Load(),
		UIMsgCount:       gPerfUIMsgCount.Load(),
		MsgFlashTick:     gPerfMsgFlashTick.Load(),
		MsgUrlMon:        gPerfMsgUrlMon.Load(),
		MsgPaint:         gPerfMsgPaint.Load(),
		MsgTimer:         gPerfMsgTimer.Load(),
		MsgInput:         gPerfMsgInput.Load(),
		MsgAudio:         gPerfMsgAudio.Load(),
		FileOpensTotal:   gPerfFileOpensTotal.Load(),
		SolReadOpens:     gPerfSolReadOpens.Load(),
		SolWriteOpens:    gPerfSolWriteOpens.Load(),
		LastSolDomain:    lastSolDom,
		UIStallCount:     gPerfUIStallCount.Load(),
		UILastStallMsg:   gPerfUILastStallMsg.Load(),
		UILastStallMs:    gPerfUILastStallMs.Load(),
		InputPriorityHit: gPerfInputPriorityHit.Load(),
		TickDropCount:    gPerfTickDropCount.Load(),
	}
	if resetPeaks {
		snap.PaintMaxNs = gPerfPaintMaxNs.Swap(0)
		snap.UIDispatchMaxNs = gPerfUIDispatchMaxNs.Swap(0)
		snap.UILastStallMsg = gPerfUILastStallMsg.Swap(0)
		snap.UILastStallMs = gPerfUILastStallMs.Swap(0)
		snap.TickGapMaxNs = gPerfTickGapMaxNs.Swap(0)
		snap.SwtMaxDue100ns = gPerfSwtMaxDue100ns.Swap(0)
	} else {
		snap.PaintMaxNs = gPerfPaintMaxNs.Load()
		snap.UIDispatchMaxNs = gPerfUIDispatchMaxNs.Load()
		snap.UILastStallMsg = gPerfUILastStallMsg.Load()
		snap.UILastStallMs = gPerfUILastStallMs.Load()
		snap.TickGapMaxNs = gPerfTickGapMaxNs.Load()
		snap.SwtMaxDue100ns = gPerfSwtMaxDue100ns.Load()
	}
	return snap
}

// HostPerfState is a 100% non-blocking snapshot of a Host's live presentation/scaling/speed state.
// Never sends messages to the UI thread, so it remains safe even if Flash's UI thread is stalled.
type HostPerfState struct {
	StageW       int32
	StageH       int32
	Visible      bool
	PaintHidden  bool
	BgSync       bool
	Settled      bool
	ScaleHealing bool
	ScaleMode    int32
	SpeedUI       float64
	SpeedEff      float64
	SpeedAdjusted bool
	PaintPending  bool
}

// PerfStateSnapshot reads live Host presentation, scale, and speed flags without blocking on the UI thread.
func (h *Host) PerfStateSnapshot() HostPerfState {
	uiMult, effMult := CurrentSpeedMultiplier()
	st := HostPerfState{
		SpeedUI:       uiMult,
		SpeedEff:      effMult,
		SpeedAdjusted: gSpeedAdjusted.Load(),
		PaintPending:  gPaintHasPending.Load(),
		ScaleMode:     -1,
	}
	if h == nil {
		return st
	}
	st.PaintHidden = h.paintHidden.Load()
	st.BgSync = h.bgSync.Load()
	st.Settled = h.movieSettled.Load()
	st.ScaleHealing = h.scaleHealingAtomic.Load()
	st.ScaleMode = h.lastScaleModeAtomic.Load()
	if hwnd := h.hwndAtomic.Load(); hwnd != 0 {
		st.Visible = isWindowVisible(hwnd)
		var rc rect
		if ok, _, _ := procGetClientRect.Call(hwnd, uintptr(unsafe.Pointer(&rc))); ok != 0 {
			st.StageW = rc.Right - rc.Left
			st.StageH = rc.Bottom - rc.Top
		}
	}
	return st
}
