//go:build windows

package worker

import (
	"slices"
	"time"

	"ddt-hub/internal/flashhost"
)

const (
	incidentHistorySeconds = 30
	incidentFollowup       = 10 * time.Second
	incidentCooldown       = 2 * time.Minute
)

// PerfIncident only carries bounded timings and fixed labels to the local shell.
type PerfIncident struct {
	Reason   string           `json:"reason"`
	AtMs     int64            `json:"at_ms"`
	Speed    uint32           `json:"speed_centi"`
	Quality  int32            `json:"quality"`
	Baseline uint32           `json:"baseline,omitempty"`
	Samples  []IncidentSample `json:"samples"`
}

type IncidentSample struct {
	AtMs       int64  `json:"at_ms"`
	SpanMs     uint16 `json:"span_ms"`
	Fast       uint32 `json:"fast"`
	Slow       uint32 `json:"slow"`
	Paints     uint32 `json:"paints"`
	LongGaps   uint32 `json:"long_gaps"`
	MaxPaintMs uint16 `json:"max_paint_ms"`
	MaxUIMs    uint16 `json:"max_ui_ms"`
	MaxUIMsg   uint16 `json:"max_ui_msg"`
}

type incidentCollector struct {
	active                bool
	readyAfter            time.Time
	lastSample            time.Time
	lastReport            time.Time
	lastMark              uint32
	speed                 uint32
	quality               int32
	longGapRun, jitterRun int
	lastWindow            time.Time
	sealed                bool
	next, length          int
	history               [incidentHistorySeconds]IncidentSample
	pending               *PerfIncident
}

func (c *incidentCollector) setActive(now time.Time, enabled, foreground bool, speed uint32, quality int32) {
	active := enabled && foreground
	if !enabled {
		c.pending = nil
		c.next, c.length = 0, 0
	}
	if active == c.active && (!active || (speed == c.speed && quality == c.quality)) {
		return
	}
	if active != c.active {
		flashhost.SetIncidentCapture(active)
	} else {
		flashhost.DrainIncidentCounters()
	}
	c.active, c.speed, c.quality = active, speed, quality
	c.readyAfter, c.lastSample = now.Add(2*time.Second), now
	c.longGapRun, c.jitterRun = 0, 0
	// Never append a second foreground/configuration interval to an old event.
	c.sealed = c.pending != nil
	if active {
		c.next, c.length = 0, 0
	}
}

func (c *incidentCollector) add(sample IncidentSample) {
	c.history[c.next] = sample
	c.next = (c.next + 1) % len(c.history)
	c.length = min(c.length+1, len(c.history))
}

func (c *incidentCollector) start(now time.Time, reason string) {
	incident := &PerfIncident{
		Reason: reason, AtMs: now.UnixMilli(), Speed: c.speed, Quality: c.quality,
		Samples: make([]IncidentSample, 0, incidentHistorySeconds+int(incidentFollowup/time.Second)),
	}
	for i := c.length; i > 0; i-- {
		sample := c.history[(c.next+len(c.history)-i)%len(c.history)]
		if now.UnixMilli()-sample.AtMs <= 35_000 {
			incident.Samples = append(incident.Samples, sample)
		}
	}
	c.pending = incident
	c.sealed = false
}

// sample runs on the existing worker maintenance ticker, outside the Flash thread.
func (c *incidentCollector) sample(now time.Time, enabled bool, mark uint32) *PerfIncident {
	marked := mark != c.lastMark
	c.lastMark = mark
	if !enabled {
		c.pending = nil
		return nil
	}
	if span := now.Sub(c.lastSample); c.active && span >= time.Second {
		c.lastSample = now
		counts := flashhost.DrainIncidentCounters()
		sample := IncidentSample{
			AtMs: now.UnixMilli(), SpanMs: uint16(min(span.Milliseconds(), 65535)), Fast: counts.Fast, Slow: counts.Slow, Paints: counts.Paints, LongGaps: counts.LongGaps,
			MaxPaintMs: uint16(min(counts.MaxPaintUs/1000, 65535)),
			MaxUIMs:    uint16(min(counts.MaxUIUs/1000, 65535)), MaxUIMsg: uint16(counts.MaxUIMsg),
		}
		if span > 2*time.Second {
			// Sleep or a delayed maintenance tick invalidates consecutive windows.
			c.next, c.length, c.longGapRun, c.jitterRun = 0, 0, 0, 0
		} else if !now.Before(c.readyAfter) {
			c.add(sample)
			if c.pending != nil {
				if !c.sealed && len(c.pending.Samples) < cap(c.pending.Samples) {
					c.pending.Samples = append(c.pending.Samples, sample)
				}
			} else if now.Sub(c.lastReport) >= incidentCooldown {
				c.detect(now, sample)
			}
		}
	}
	if marked {
		if c.pending == nil {
			c.start(now, "manual")
		}
		c.pending.Reason = "manual"
	}
	if c.pending != nil && (marked || c.sealed || now.UnixMilli()-c.pending.AtMs >= incidentFollowup.Milliseconds()) {
		report := c.pending
		c.pending, c.lastReport, c.longGapRun, c.jitterRun = nil, now, 0, 0
		return report
	}
	return nil
}

func (c *incidentCollector) slowAsset(now, completed time.Time) {
	if !c.active || c.pending != nil || now.Sub(c.lastReport) < incidentCooldown ||
		completed.Before(c.readyAfter) || now.Sub(completed) > 2*time.Second || completed.After(now) {
		return
	}
	c.start(now, "asset_slow")
}

func (c *incidentCollector) detect(now time.Time, sample IncidentSample) {
	if sample.MaxUIMs >= 100 || (sample.MaxUIMsg == 0x0202 && sample.MaxUIMs >= 65) {
		c.start(now, "ui_stall")
		return
	}
	rate := sample.rate()
	if rate >= 15 && sample.LongGaps*1000 >= 3*sample.span() {
		c.longGapRun++
	} else {
		c.longGapRun = 0
	}
	if rate >= 15 && sample.Fast*5 >= sample.Paints && sample.Slow*5 >= sample.Paints {
		c.jitterRun++
	} else {
		c.jitterRun = 0
	}
	switch {
	case c.longGapRun >= 3:
		c.start(now, "paint_gaps")
	case c.jitterRun >= 3:
		c.start(now, "paint_jitter")
	default:
		if baseline := c.rateDrop(); baseline != 0 {
			c.start(now, "paint_drop")
			c.pending.Baseline = baseline
		}
	}
}

func (s IncidentSample) span() uint32 {
	if s.SpanMs == 0 {
		return 1000
	}
	return uint32(s.SpanMs)
}

func (s IncidentSample) rate() uint32 {
	return (s.Paints*1000 + s.span()/2) / s.span()
}

func (c *incidentCollector) recent(i int) IncidentSample {
	return c.history[(c.next+len(c.history)-1-i)%len(c.history)]
}

// Compare three consecutive active samples with the preceding eight. Require
// a stable reference and continuous drawing, even for a drop below 15/s.
func (c *incidentCollector) rateDrop() uint32 {
	if c.length < 11 {
		return 0
	}
	var rates [8]uint32
	for i := range rates {
		rates[i] = c.recent(i + 3).rate()
	}
	slices.Sort(rates[:])
	base := (rates[3] + rates[4]) / 2
	if base < 20 || rates[1]*10 < base*9 || rates[6]*10 > base*11 {
		return 0
	}
	for i := 0; i < 3; i++ {
		s := c.recent(i)
		if r := s.rate(); r < 8 || r*4 > base*3 || s.MaxPaintMs >= 250 {
			return 0
		}
	}
	return base
}

// A fixed schedule independent of detection avoids comparing only bad periods.
// The shell uploads totals only, never the individual samples of a routine window.
func (c *incidentCollector) window(now time.Time) *PerfIncident {
	if !c.active || c.length < len(c.history) || now.Sub(c.lastWindow) < 5*time.Minute {
		return nil
	}
	c.lastWindow = now
	return &PerfIncident{Reason: "window", AtMs: now.UnixMilli(), Speed: c.speed, Quality: c.quality,
		Samples: append([]IncidentSample(nil), c.history[:]...)}
}
