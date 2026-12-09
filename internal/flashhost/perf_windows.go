//go:build windows

package flashhost

import (
	"sync/atomic"
	"unsafe"
)

// Process-wide opt-in atomic performance counters (default OFF = zero sampling overhead).
// When enabled via SetPerfTelemetryEnabled(true), Flash IAT hooks and the STA UI message loop
// record lightweight atomic counters with zero mutexes and zero heap allocations.
var (
	gPerfTelemetryEnabled atomic.Bool

	gPerfQPC              atomic.Uint64
	gPerfTimeCalls        atomic.Uint64
	gPerfSwtCalls         atomic.Uint64 // SetWaitableTimerEx + SetWaitableTimer calls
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
	gPerfUIDispatchMaxNs  atomic.Int64
	gPerfUIStallCount     atomic.Uint64 // Single UI message dispatches >= 50ms
	gPerfUILastStallMsg   atomic.Uint32 // Win32 MSG.Message ID of the most recent >=50ms stall
	gPerfUILastStallMs    atomic.Int64  // Duration (ms) of the most recent >=50ms stall
	gPerfInputPriorityHit atomic.Uint64
)

const uiDispatchStallThresholdNs = int64(50_000_000) // 50ms single-message stall threshold

// SetPerfTelemetryEnabled toggles in-process Flash/UI telemetry collection live (default false).
func SetPerfTelemetryEnabled(enabled bool) {
	prev := gPerfTelemetryEnabled.Swap(enabled)
	if enabled && !prev {
		gPerfPaintMaxNs.Store(0)
		gPerfUIDispatchMaxNs.Store(0)
		gPerfUILastStallMsg.Store(0)
		gPerfUILastStallMs.Store(0)
	}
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

func recordUIDispatchPerf(msg uint32, durNs int64) {
	gPerfUIMsgCount.Add(1)
	if durNs <= 0 {
		return
	}
	atomicMaxInt64(&gPerfUIDispatchMaxNs, durNs)
	if durNs >= uiDispatchStallThresholdNs {
		gPerfUIStallCount.Add(1)
		gPerfUILastStallMsg.Store(msg)
		gPerfUILastStallMs.Store(durNs / 1_000_000)
	}
}

// PerfCounterSnapshot captures cumulative atomic hook/UI counters and resets per-window peaks when resetPeaks is true.
type PerfCounterSnapshot struct {
	QPC              uint64
	TimeCalls        uint64
	SwtCalls         uint64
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
	UIDispatchMaxNs  int64
	UIStallCount     uint64
	UILastStallMsg   uint32
	UILastStallMs    int64
	InputPriorityHit uint64
}

// ReadPerfCounters reads the current process-wide Flash/UI atomic telemetry counters.
// When resetPeaks is true, per-interval peak gauges (PaintMaxNs, UIDispatchMaxNs) are atomically reset.
func ReadPerfCounters(resetPeaks bool) PerfCounterSnapshot {
	snap := PerfCounterSnapshot{
		QPC:              gPerfQPC.Load(),
		TimeCalls:        gPerfTimeCalls.Load(),
		SwtCalls:         gPerfSwtCalls.Load(),
		InvalTotal:       gPerfInvalTotal.Load(),
		InvalThrottled:   gPerfInvalThrottled.Load(),
		InvalHidden:      gPerfInvalHidden.Load(),
		UpdateTotal:      gPerfUpdateTotal.Load(),
		UpdateThrottled:  gPerfUpdateThrottled.Load(),
		UpdateHidden:     gPerfUpdateHidden.Load(),
		PaintCount:       gPerfPaintCount.Load(),
		PaintTotalNs:     gPerfPaintTotalNs.Load(),
		UIMsgCount:       gPerfUIMsgCount.Load(),
		UIStallCount:     gPerfUIStallCount.Load(),
		UILastStallMsg:   gPerfUILastStallMsg.Load(),
		UILastStallMs:    gPerfUILastStallMs.Load(),
		InputPriorityHit: gPerfInputPriorityHit.Load(),
	}
	if resetPeaks {
		snap.PaintMaxNs = gPerfPaintMaxNs.Swap(0)
		snap.UIDispatchMaxNs = gPerfUIDispatchMaxNs.Swap(0)
		snap.UILastStallMsg = gPerfUILastStallMsg.Swap(0)
		snap.UILastStallMs = gPerfUILastStallMs.Swap(0)
	} else {
		snap.PaintMaxNs = gPerfPaintMaxNs.Load()
		snap.UIDispatchMaxNs = gPerfUIDispatchMaxNs.Load()
		snap.UILastStallMsg = gPerfUILastStallMsg.Load()
		snap.UILastStallMs = gPerfUILastStallMs.Load()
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
	SpeedUI      float64
	SpeedEff     float64
}

// PerfStateSnapshot reads live Host presentation, scale, and speed flags without blocking on the UI thread.
func (h *Host) PerfStateSnapshot() HostPerfState {
	uiMult, effMult := CurrentSpeedMultiplier()
	st := HostPerfState{
		SpeedUI:   uiMult,
		SpeedEff:  effMult,
		ScaleMode: -1,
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
