//go:build windows

package worker

import (
	"testing"
	"time"
)

func TestPerfIncidentKeepsHistoryAndFollowup(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var c incidentCollector
	for i := 35; i > 0; i-- {
		sample := IncidentSample{AtMs: now.Add(-time.Duration(i) * time.Second).UnixMilli(), Paints: 44, MaxPaintMs: 33}
		c.add(sample)
		c.detect(now, sample)
	}
	if c.pending != nil || c.length != 30 {
		t.Fatalf("normal drawing triggered or history grew: %+v", c.pending)
	}
	blocked := IncidentSample{AtMs: now.UnixMilli(), Paints: 38, MaxUIMs: 202, MaxUIMsg: 0x0202}
	c.add(blocked)
	c.detect(now, blocked)
	if c.pending == nil || c.pending.Reason != "ui_stall" || c.pending.Samples[29] != blocked || c.pending.Samples[0].AtMs != now.Add(-29*time.Second).UnixMilli() {
		t.Fatalf("wrong incident history: %+v", c.pending)
	}
	if report := c.sample(now.Add(9*time.Second), true, 0); report != nil {
		t.Fatal("incident sent before follow-up window elapsed")
	}
	if report := c.sample(now.Add(10*time.Second), true, 0); report == nil || report.Reason != "ui_stall" || c.pending != nil {
		t.Fatalf("unexpected automatic report: %+v", report)
	}
	if report := c.sample(now.Add(11*time.Second), true, 1); report == nil || report.Reason != "manual" {
		t.Fatalf("expected manual report despite automatic cooldown: %+v", report)
	}
	c.start(now, "ui_stall")
	if report := c.sample(now.Add(11*time.Second), false, 2); report != nil || c.pending != nil {
		t.Fatalf("disabled collection retained a report: %+v", report)
	}
}

func TestPerfIncidentRequiresSustainedActivePaintGaps(t *testing.T) {
	var c incidentCollector
	now := time.Now()
	for range 4 {
		c.detect(now, IncidentSample{Paints: 6, LongGaps: 4})
	}
	if c.pending != nil {
		t.Fatal("sparse drawing triggered")
	}
	for range 2 {
		c.detect(now, IncidentSample{Paints: 30, LongGaps: 4})
	}
	if c.pending != nil {
		t.Fatal("temporary jitter triggered")
	}
	c.detect(now, IncidentSample{Paints: 30, LongGaps: 4})
	if c.pending == nil || c.pending.Reason != "paint_gaps" {
		t.Fatal("sustained gaps did not trigger")
	}
}

func TestIncidentSensitivityAndFalsePositives(t *testing.T) {
	now := time.Unix(1800000000, 0)
	for _, tc := range []struct {
		name   string
		sample IncidentSample
		want   string
	}{
		{"click", IncidentSample{MaxUIMs: 73, MaxUIMsg: 0x202}, "ui_stall"},
		{"short timer", IncidentSample{MaxUIMs: 73, MaxUIMsg: 0x401, Paints: 43}, ""},
		{"drop", IncidentSample{Paints: 30, MaxPaintMs: 35}, "paint_drop"},
		{"severe", IncidentSample{Paints: 10, LongGaps: 10, Slow: 10, MaxPaintMs: 100}, "paint_drop"},
		{"idle", IncidentSample{Paints: 3, LongGaps: 3, Slow: 3, MaxPaintMs: 420}, ""},
		{"uneven", IncidentSample{Paints: 35, Fast: 16, Slow: 8, MaxPaintMs: 50}, "paint_jitter"},
		{"normal longer tick", IncidentSample{Paints: 64, SpanMs: 1500}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c incidentCollector
			for range 8 {
				c.add(IncidentSample{Paints: 43, SpanMs: 1000})
			}
			for i := 0; i < 3; i++ {
				s := tc.sample
				c.add(s)
				c.detect(now, s)
				if c.pending != nil {
					if tc.want != "ui_stall" && i != 2 {
						t.Fatal("triggered early")
					}
					break
				}
			}
			got := ""
			if c.pending != nil {
				got = c.pending.Reason
			}
			if tc.want != got {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
			if got == "paint_drop" && c.pending.Baseline != 43 {
				t.Fatal("missing baseline")
			}
		})
	}
}

func TestIncidentWindowAndSessionBoundaries(t *testing.T) {
	now := time.Now()
	var c incidentCollector
	c.setActive(now, true, true, 150, 2)
	defer c.setActive(now, false, false, 100, 2)
	for range 30 {
		s := IncidentSample{Paints: 10, SpanMs: 1000, Slow: 10, LongGaps: 10}
		c.add(s)
		c.detect(now, s)
	}
	if c.pending != nil || c.window(now) == nil || c.window(now.Add(time.Minute)) != nil {
		t.Fatal("steady low cadence or window spacing")
	}
	c.slowAsset(now.Add(time.Second), now)
	if c.pending != nil {
		t.Fatal("startup triggered")
	}
	c.slowAsset(now.Add(5*time.Second), now.Add(4*time.Second))
	if c.pending == nil || c.pending.Reason != "asset_slow" {
		t.Fatal("slow assets missed")
	}
	c.setActive(now.Add(6*time.Second), true, true, 100, 2)
	r := c.sample(now.Add(6*time.Second), true, 0)
	if r == nil || r.Speed != 150 || c.length != 0 || c.window(now.Add(10*time.Minute)) != nil {
		t.Fatal("mixed speed windows")
	}
	c.setActive(now.Add(7*time.Second), true, false, 100, 2)
	c.slowAsset(now.Add(11*time.Second), now.Add(11*time.Second))
	if c.pending != nil {
		t.Fatal("background trigger")
	}
}

func BenchmarkIncidentDetection(b *testing.B) {
	var c incidentCollector
	now := time.Now()
	s := IncidentSample{Paints: 43, SpanMs: 1000}
	b.ReportAllocs()
	for b.Loop() {
		c.add(s)
		c.detect(now, s)
	}
}
