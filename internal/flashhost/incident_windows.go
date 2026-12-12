//go:build windows

package flashhost

import (
	"sync/atomic"
	"time"
)

// These counters are independent of opt-in diagnostic tracing. The Flash thread
// only updates atomics. A worker drains them about once per second.
var incidentCapture struct {
	enabled    atomic.Bool
	lastPaint  atomic.Int64
	paintGaps  atomic.Uint64 // four 16-bit lanes, drained every ~1s together
	maxPaintUs atomic.Int64
	maxUI      atomic.Int64 // duration in microseconds in the high bits, message in the low bits
}

var incidentClock = time.Now()

type IncidentCounters struct {
	Paints, LongGaps, Fast, Slow uint32
	MaxPaintUs                   int64
	MaxUIUs                      int64
	MaxUIMsg                     uint32
}

func SetIncidentCapture(enabled bool) {
	if incidentCapture.enabled.Swap(enabled) != enabled {
		incidentCapture.lastPaint.Store(0)
		_ = DrainIncidentCounters()
	}
}

func recordIncidentPaint(stamp int64) {
	last := incidentCapture.lastPaint.Swap(stamp)
	delta := time.Duration(stamp - last)
	count := uint64(1)
	if last > 0 && delta > 0 && delta < time.Second {
		// Count short and slow intervals in the same atomic operation as paints.
		if delta <= 25*time.Millisecond {
			count |= 1 << 32
		} else if delta >= 40*time.Millisecond {
			count |= 1 << 48
			if delta >= 65*time.Millisecond {
				count |= 1 << 16
			}
		}
		atomicMaxInt64(&incidentCapture.maxPaintUs, delta.Microseconds())
	}
	incidentCapture.paintGaps.Add(count)
}

func incidentDispatchObserved(msg uint32) bool {
	switch msg {
	// A coalesced foreground paint can run in the deadline wake instead
	// of the Flash tick that requested it.
	case 0x0401, 0x0465, 0x0202, 0x0373, 0x000F, wmDDTPaintDue:
		return true
	}
	return false
}

func recordIncidentDispatch(msg uint32, elapsed time.Duration) {
	if elapsed >= 16*time.Millisecond && incidentCapture.enabled.Load() {
		atomicMaxInt64(&incidentCapture.maxUI, (elapsed.Microseconds()<<16)|int64(msg&0xffff))
	}
}

func DrainIncidentCounters() IncidentCounters {
	paint := incidentCapture.paintGaps.Swap(0)
	ui := incidentCapture.maxUI.Swap(0)
	return IncidentCounters{
		Paints:     uint32(paint & 0xffff),
		LongGaps:   uint32(paint >> 16 & 0xffff),
		Fast:       uint32(paint >> 32 & 0xffff),
		Slow:       uint32(paint >> 48),
		MaxPaintUs: incidentCapture.maxPaintUs.Swap(0),
		MaxUIUs:    ui >> 16,
		MaxUIMsg:   uint32(ui & 0xffff),
	}
}
