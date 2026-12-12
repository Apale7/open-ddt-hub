//go:build windows

package flashhost

import (
	"sync"
	"time"
)

const cadenceHistorySeconds = 60

// UICadenceSample summarizes one second of opt-in Flash UI telemetry.
// Paint gaps are between outermost BeginPaint calls on the same window.
type UICadenceSample struct {
	StartMs       int64     `json:"start_ms"`
	Paints        uint32    `json:"paints,omitempty"`
	PaintGaps     [8]uint32 `json:"paint_gaps"` // <17, <25, <34, <42, <50, <65, <100, >=100ms
	PaintGapUs    int64     `json:"paint_gap_us,omitempty"`
	PaintGapEndMs int64     `json:"paint_gap_end_ms,omitempty"`
	Ticks         uint32    `json:"ticks,omitempty"`
	URLCallbacks  uint32    `json:"url_callbacks,omitempty"`
	LastURLEndMs  int64     `json:"last_url_end_ms,omitempty"`
	Clicks        uint32    `json:"clicks,omitempty"`
	FirstClickMs  int64     `json:"first_click_ms,omitempty"`
	Dispatch16Ms  uint32    `json:"dispatch_16ms,omitempty"`
	Dispatch33Ms  uint32    `json:"dispatch_33ms,omitempty"`
	DispatchUs    int64     `json:"dispatch_us,omitempty"`
	DispatchEndMs int64     `json:"dispatch_end_ms,omitempty"`
	DispatchMsg   uint32    `json:"dispatch_msg,omitempty"`
	Speed         float64   `json:"speed,omitempty"` // Effective speed at the last paint in this second.
}

var paintGapBounds = [...]time.Duration{
	17 * time.Millisecond, 25 * time.Millisecond, 34 * time.Millisecond,
	42 * time.Millisecond, 50 * time.Millisecond, 65 * time.Millisecond, 100 * time.Millisecond,
}

type uiCadenceHistory struct {
	mu          sync.Mutex
	samples     [cadenceHistorySeconds]UICadenceSample
	lastPaint   time.Time
	paintWindow uintptr
}

var gUICadence uiCadenceHistory

func (h *uiCadenceHistory) sampleAt(now time.Time) *UICadenceSample {
	sec := now.Unix()
	startMs := sec * 1000
	sample := &h.samples[sec%cadenceHistorySeconds]
	if sample.StartMs != startMs {
		*sample = UICadenceSample{StartMs: startMs}
	}
	return sample
}

func (h *uiCadenceHistory) paint(now time.Time, hwnd uintptr, speed float64) {
	h.mu.Lock()
	sample := h.sampleAt(now)
	sample.Paints++
	sample.Speed = speed
	gap := now.Sub(h.lastPaint)
	// A different window or a second without painting can mean visibility or scene changed.
	if hwnd == h.paintWindow && gap > 0 && gap < time.Second {
		bucket := 0
		for _, bound := range paintGapBounds {
			if gap < bound {
				break
			}
			bucket++
		}
		sample.PaintGaps[bucket]++
		if us := gap.Microseconds(); us > sample.PaintGapUs {
			sample.PaintGapUs, sample.PaintGapEndMs = us, now.UnixMilli()
		}
	}
	h.lastPaint, h.paintWindow = now, hwnd
	h.mu.Unlock()
}

func (h *uiCadenceHistory) dispatch(now time.Time, msg uint32, duration time.Duration) {
	if duration < 16*time.Millisecond && msg != 0x0401 && msg != 0x0465 && msg != 0x0202 {
		return
	}
	h.mu.Lock()
	sample := h.sampleAt(now)
	switch msg {
	case 0x0401:
		sample.Ticks++
	case 0x0465:
		sample.URLCallbacks++
		sample.LastURLEndMs = now.UnixMilli()
	case 0x0202:
		if sample.Clicks == 0 {
			sample.FirstClickMs = now.Add(-duration).UnixMilli()
		}
		sample.Clicks++
	}
	if duration >= 16*time.Millisecond {
		sample.Dispatch16Ms++
		if us := duration.Microseconds(); us > sample.DispatchUs {
			sample.DispatchUs, sample.DispatchMsg = us, msg
			sample.DispatchEndMs = now.UnixMilli()
		}
	}
	if duration >= 33*time.Millisecond {
		sample.Dispatch33Ms++
	}
	h.mu.Unlock()
}

func (h *uiCadenceHistory) reset() {
	h.mu.Lock()
	clear(h.samples[:])
	h.lastPaint = time.Time{}
	h.paintWindow = 0
	h.mu.Unlock()
}

func (h *uiCadenceHistory) read(now time.Time) []UICadenceSample {
	h.mu.Lock()
	samples := h.samples
	h.mu.Unlock()
	var out []UICadenceSample
	last := now.Unix()
	for sec := last - cadenceHistorySeconds + 1; sec <= last; sec++ {
		sample := samples[sec%cadenceHistorySeconds]
		if sample.StartMs == sec*1000 {
			if out == nil {
				out = make([]UICadenceSample, 0, cadenceHistorySeconds)
			}
			out = append(out, sample)
		}
	}
	return out
}

// ReadUICadence returns the recent one-second samples in timestamp order.
func ReadUICadence(now time.Time) []UICadenceSample {
	return gUICadence.read(now)
}
