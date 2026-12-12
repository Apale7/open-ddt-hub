package protocol

import (
	"strings"
	"sync"
	"time"
)

type AssetIncidentTotals struct {
	Requests, Slow, Misses, Errors uint32
	MaxMs                          int64
}

type assetIncidentHistory struct {
	mu         sync.Mutex
	onSlow     func(time.Time)
	lastSignal time.Time
	buckets    [60]struct {
		sec int64
		AssetIncidentTotals
	}
}

func isCharacterAssetPath(pathLower string) bool {
	_, subpath, _ := strings.Cut(pathLower, "/image/")
	category, _, _ := strings.Cut(subpath, "/")
	switch category {
	case "equip", "arm", "character", "avatar", "role", "player":
		return true
	}
	return false
}

func (h *assetIncidentHistory) add(end, start time.Time, cache string, status int) {
	sec, elapsed := end.Unix(), end.Sub(start)
	h.mu.Lock()
	bucket := &h.buckets[sec%int64(len(h.buckets))]
	if bucket.sec != sec {
		bucket.sec, bucket.AssetIncidentTotals = sec, AssetIncidentTotals{}
	}
	bucket.Requests++
	if elapsed >= 80*time.Millisecond {
		bucket.Slow++
	}
	if cache == "MISS" || cache == "BYPASS" {
		bucket.Misses++
	}
	if status < 200 || status >= 400 {
		bucket.Errors++
	}
	bucket.MaxMs = max(bucket.MaxMs, elapsed.Milliseconds())
	// Never wait on the shell while a request is returning to Flash.
	if h.onSlow != nil && (elapsed >= 500*time.Millisecond || bucket.Slow >= 5) && end.Sub(h.lastSignal) >= 30*time.Second {
		h.lastSignal = end
		go h.onSlow(end)
	}
	h.mu.Unlock()
}

func (c *SharedAssetCache) SetSlowAssetHandler(fn func(time.Time)) {
	if c == nil {
		return
	}
	c.incidentAssets.mu.Lock()
	c.incidentAssets.onSlow = fn
	c.incidentAssets.mu.Unlock()
}

// SetAssetIncidentTiming controls the bounded, path-free cache counters used by incident reports.
func (c *SharedAssetCache) SetAssetIncidentTiming(enabled bool) {
	if c != nil && c.incidentTiming.Swap(enabled) != enabled && !enabled {
		c.incidentAssets.mu.Lock()
		clear(c.incidentAssets.buckets[:])
		c.incidentAssets.lastSignal = time.Time{}
		c.incidentAssets.mu.Unlock()
	}
}

// AssetIncidentTimings summarizes requests completed in the specified seconds across the shared cache.
func (c *SharedAssetCache) AssetIncidentTimings(from, to time.Time) AssetIncidentTotals {
	var result AssetIncidentTotals
	if c == nil || !c.incidentTiming.Load() {
		return result
	}
	first, last := from.Unix(), to.Unix()
	h := &c.incidentAssets
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, bucket := range h.buckets {
		if bucket.sec >= first && bucket.sec <= last {
			result.Requests += bucket.Requests
			result.Slow += bucket.Slow
			result.Misses += bucket.Misses
			result.Errors += bucket.Errors
			result.MaxMs = max(result.MaxMs, bucket.MaxMs)
		}
	}
	return result
}
