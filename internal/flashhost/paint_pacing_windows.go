//go:build windows

package flashhost

import (
	"sync"
	"sync/atomic"
	"time"
)

// Only the manual speed control opts in. Login acceleration, direct 1x output
// and background capture have their own policies. Never pace Flash's clock,
// ENTER_FRAME or the message pump to match the display.
const manualPaintIntervalNs = int64(time.Second / 60)

var (
	manualPaintPacing atomic.Bool
	paintEpoch        = time.Now()
)

func paintNowNs() int64 { return time.Since(paintEpoch).Nanoseconds() }

func SetManualPaintPacing(active bool) {
	if manualPaintPacing.Load() == active {
		return
	}
	gPaintState.mu.Lock()
	manualPaintPacing.Store(active)
	// Never make the first frame of a new policy wait for an old deadline.
	gPaintState.lastPaintNs = 0
	gPaintState.mu.Unlock()
}

// The caller holds the paint state lock. Remember the intended frame boundary
// when a delivery is slightly late. Starting every interval at the late wake
// would quantize 75 updates/s into ~38 paints/s. After a stall, drop the missed
// slots rather than scheduling a burst of catch-up paints.
func (p *paintThrottleState) commit(now, interval int64) {
	if interval == manualPaintIntervalNs && p.lastPaintNs != 0 {
		due := p.lastPaintNs + interval
		if late := now - due; late >= 0 && late <= interval*3/4 {
			now = due
		}
	}
	p.lastPaintNs = now
}

func (p *paintThrottleState) waitUntil(now, interval int64) int64 {
	if interval > 0 && p.lastPaintNs != 0 && now < p.lastPaintNs+interval {
		return p.lastPaintNs + interval
	}
	return 0
}

// One reusable, one-shot wake per host, only while a dirty region is pending.
// Keep it armed through PostMessage so a busy UI never accumulates wakeups.
// The timer callback never calls Flash, GDI or COM.
type paintWake struct {
	mu     sync.Mutex
	timer  *time.Timer
	armed  bool
	closed bool
}

func (h *Host) armPaintWake(due int64) {
	w := &h.paintWake
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.armed || h.paintHidden.Load() {
		return
	}
	w.armed = true
	delay := time.Duration(due - paintNowNs())
	if w.timer == nil {
		w.timer = time.AfterFunc(delay, h.postPaintWake)
	} else {
		w.timer.Reset(delay)
	}
}

func (h *Host) postPaintWake() {
	w := &h.paintWake
	w.mu.Lock()
	defer w.mu.Unlock()
	hwnd := h.hwndAtomic.Load()
	if !w.closed && hwnd != 0 && !h.paintHidden.Load() && gPaintHasPending.Load() {
		if ok, _, _ := procPostMessageW.Call(hwnd, wmDDTPaintDue, 0, 0); ok != 0 {
			return
		}
		// A full message queue must not strand the last dirty frame.
		h.armPaintFlushTimer(hwnd)
	}
	w.armed = false
}

func (h *Host) onPaintWakeOnUI() {
	w := &h.paintWake
	w.mu.Lock()
	flush := w.armed && !w.closed
	w.armed = false
	w.mu.Unlock()
	if flush && !h.paintHidden.Load() {
		// A normal UpdateWindow may already have presented this slot. Recheck
		// the live speed, window role and deadline under the paint lock.
		FlushPendingPaintOnUI()
	}
}

func (w *paintWake) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	w.armed = false
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
}
