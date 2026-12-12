package protocol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultPrefetchMaxBytes    = 16 << 20 // 16 MiB streaming byte budget per wave
	defaultPrefetchMaxPerHost  = 2        // conservative 1-2 per host (RFC v2 §3.4.3)
	defaultPrefetchTimeout     = 15 * time.Second
	defaultPrefetchNeg404TTL   = 10 * time.Minute
	defaultPrefetchWaveWindow  = 30 * time.Second
	bootCriticalTimeout        = time.Minute
)

// ResourceUpFileEntry represents one parsed <file> entry from resourceUpFile.xml.
type ResourceUpFileEntry struct {
	Name      string // original name attribute, e.g. `flash\ui\zh_cn\swf\corei.swf`
	LoadName  string // optional versioned filename, e.g. `corei_v3_6_2_u70.swf` (empty when unversioned)
	Version   string
	Update    string
	Logical   string // normalized relative path without leading flash/ prefix, e.g. `ui/zh_cn/swf/corei.swf`
	TargetURL string // exact canonical upstream URL matching Flash's actual HTTP request
}

// ResolveResourceUpFileURL resolves a single resourceUpFile.xml <file name="..." loadName="..." />
// entry against FLASHSITE into the exact upstream URL that Flash 19 will request.
//
// Rules verified against real Classic DDTank resourceUpFile.xml (148 entries):
//  1. Normalize backslashes `\` to `/` and collapse duplicate slashes.
//  2. Strip any leading path segment that overlaps the trailing segment of flashSite (e.g. `flash/`).
//  3. Split directory & basename; if loadName is non-empty, replace basename with loadName,
//     otherwise keep the original basename (e.g. `partical.xml`, `language.txt`).
//  4. Join cleanly onto flashSite while rejecting traversal (`..`) or malformed paths.
func ResolveResourceUpFileURL(flashSite, entryName, loadName string) (string, bool) {
	base := strings.TrimSpace(flashSite)
	if base == "" {
		return "", false
	}
	bu, err := url.Parse(base)
	if err != nil || bu.Host == "" || (bu.Scheme != "http" && bu.Scheme != "https") {
		return "", false
	}
	basePath := collapseSlashes(bu.Path)
	if !strings.HasPrefix(basePath, "/") {
		basePath = "/" + basePath
	}
	if !strings.HasSuffix(basePath, "/") {
		basePath += "/"
	}

	rel := strings.TrimSpace(strings.ReplaceAll(entryName, "\\", "/"))
	rel = strings.TrimLeft(collapseSlashes(rel), "/")
	if rel == "" || strings.Contains(rel, "..") {
		return "", false
	}

	// Strip overlapping tail segment of FLASHSITE (e.g. FLASHSITE ends in `/flash/` and entry starts with `flash/`).
	trimmedBase := strings.Trim(basePath, "/")
	if trimmedBase != "" {
		lastSeg := trimmedBase
		if idx := strings.LastIndexByte(trimmedBase, '/'); idx >= 0 {
			lastSeg = trimmedBase[idx+1:]
		}
		if lastSeg != "" && len(rel) > len(lastSeg) &&
			strings.EqualFold(rel[:len(lastSeg)], lastSeg) && rel[len(lastSeg)] == '/' {
			rel = rel[len(lastSeg)+1:]
		}
	}
	if rel == "" || strings.Contains(rel, "..") {
		return "", false
	}

	dir := path.Dir(rel)
	origBase := path.Base(rel)
	if origBase == "" || origBase == "." || origBase == "/" {
		return "", false
	}
	targetName := strings.TrimSpace(loadName)
	if targetName == "" {
		targetName = origBase
	}
	if strings.ContainsAny(targetName, `/\`) || strings.Contains(targetName, "..") {
		return "", false
	}

	var finalRel string
	if dir == "." || dir == "/" || dir == "" {
		finalRel = targetName
	} else {
		finalRel = strings.Trim(dir, "/") + "/" + targetName
	}

	resolved := &url.URL{
		Scheme: bu.Scheme,
		Host:   bu.Host,
		Path:   basePath + finalRel,
	}
	return resolved.String(), true
}

func normalizeResourceLogicalRel(flashSite, entryName string) string {
	rel := strings.TrimSpace(strings.ReplaceAll(entryName, "\\", "/"))
	rel = strings.TrimLeft(collapseSlashes(rel), "/")
	if bu, err := url.Parse(strings.TrimSpace(flashSite)); err == nil {
		trimmedBase := strings.Trim(collapseSlashes(bu.Path), "/")
		if trimmedBase != "" {
			lastSeg := trimmedBase
			if idx := strings.LastIndexByte(trimmedBase, '/'); idx >= 0 {
				lastSeg = trimmedBase[idx+1:]
			}
			if lastSeg != "" && len(rel) > len(lastSeg) &&
				strings.EqualFold(rel[:len(lastSeg)], lastSeg) && rel[len(lastSeg)] == '/' {
				rel = rel[len(lastSeg)+1:]
			}
		}
	}
	return strings.ToLower(rel)
}

// ParseResourceUpFileXML decodes (plain or zlib, with optional UTF-8 BOM) resourceUpFile.xml
// and resolves every <file> entry under <flash> against flashSite.
func ParseResourceUpFileXML(flashSite string, raw []byte) ([]ResourceUpFileEntry, error) {
	xmlBytes, _, err := DecodeDDTXML(raw)
	if err != nil {
		return nil, err
	}
	xmlBytes = bytes.TrimPrefix(xmlBytes, []byte{0xEF, 0xBB, 0xBF})

	dec := xml.NewDecoder(bytes.NewReader(xmlBytes))
	dec.Strict = false
	var out []ResourceUpFileEntry
	inFlash := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			low := strings.ToLower(t.Name.Local)
			if low == "flash" {
				inFlash = true
				continue
			}
			if low == "file" && inFlash {
				name := xmlAttrValue(t.Attr, "name")
				loadName := xmlAttrValue(t.Attr, "loadName")
				if targetURL, ok := ResolveResourceUpFileURL(flashSite, name, loadName); ok {
					out = append(out, ResourceUpFileEntry{
						Name:      name,
						LoadName:  loadName,
						Version:   xmlAttrValue(t.Attr, "v"),
						Update:    xmlAttrValue(t.Attr, "u"),
						Logical:   normalizeResourceLogicalRel(flashSite, name),
						TargetURL: targetURL,
					})
				}
			}
		case xml.EndElement:
			if strings.EqualFold(t.Name.Local, "flash") {
				inFlash = false
			}
		}
	}
	return out, nil
}

// PrefetchOptions controls a single conservative background prefetch wave in SharedAssetCache.
type PrefetchOptions struct {
	SessionID        string `json:"session_id,omitempty"`
	LoginXMLOnly     bool   `json:"login_xml_only,omitempty"`
	ConfigURL        string `json:"config_url"`
	MovieURL         string `json:"movie_url,omitempty"`
	Referer          string `json:"referer,omitempty"`
	EnableFlashSite  bool   `json:"enable_flash_site"`
	EnableRequestXML bool   `json:"enable_request_xml"`
	MaxBytes         int64  `json:"max_bytes,omitempty"`
	MaxPerHost       int    `json:"max_per_host,omitempty"`
	TimeoutMs        int    `json:"timeout_ms,omitempty"`
	DisableBootGate  bool   `json:"disable_boot_gate,omitempty"`
	SkipCooldown     bool   `json:"skip_cooldown,omitempty"`
}

// PrefetchWaveSummary reports exact outcomes of a completed prefetch wave for diagnostics & benchmarks.
type PrefetchWaveSummary struct {
	Started      bool
	SkippedFresh int
	Fetched      int
	Coalesced    int
	BudgetAborts int
	Errors       int
	BytesRead    int64
	DurationMs   int64
}

// Core P1 FLASHSITE logical paths observed on real Flash 19 1/13..13/13 boots (looked up via resourceUpFile.xml).
var prefetchP1FlashLogical = []string{
	"2.png",
	"ui/zh_cn/xml/xml.png",
	"ui/zh_cn/language.txt",
	"ui/zh_cn/swf/expression.swf",
	"ui/zh_cn/swf/roadcomponent.swf",
	"ui/zh_cn/swf/coreiconandtip.swf",
	"ui/zh_cn/swf/corescalebitmap.swf",
	"ui/zh_cn/swf/corei.swf",
	"ui/zh_cn/swf/coreii.swf",
	"ui/zh_cn/swf/uicomponent.swf",
	"1.png",
	"3.png",
}

// Unversioned static P1 FLASHSITE files verified on real Flash 19 boots.
var prefetchP1FlashDirect = []string{
	"characterDefine.xml",
	"ui/zh_cn/levelreward.xml",
	"ui/zh_cn/zhancode.txt",
}

// Secondary P2 FLASHSITE logical paths (gated behind boot-critical stage & foreground yield).
var prefetchP2FlashLogical = []string{
	"audio.swf",
	"shape.swf",
	"partical.xml",
	"ui/zh_cn/swf/chat.swf",
	"ui/zh_cn/zhancode2.txt",
}

// Core P1 REQUEST_PATH static XMLs (raw bytes ONLY — AMF3 compilation remains strictly in-worker).
var prefetchP1RequestXMLs = []string{
	"TemplateAllList.xml",
	"ShopItemList.xml",
	"QuestList.xml",
	"BallList.xml",
}

// Secondary P2 REQUEST_PATH static XMLs (fetched only after core boot / when foreground idle).
var prefetchP2RequestXMLs = []string{
	"LoadBoxTemp.xml",
	"ShopGoodsShowList.xml",
	"DailyAwardList.xml",
	"ConsortiaLevelList.xml",
	"LoadMapsItems.xml",
	"LoadAllMaps.xml",
	"ActiveList.xml",
	"MapServerList.xml",
	"ItemStrengthenList.xml",
	"ItemStrengthenGoodsInfo.xml",
	"ItemFusionList.xml",
	"NpcInfoList.xml",
	"DropItemList.xml",
	"ItemBoxInfoList.xml",
	"WarriorFamSkillList.xml",
	"PetSkillElementInfo.xml",
	"PetSkillInfo.xml",
	"PetSkillTemplateInfo.xml",
	"PetTemplateInfo.xml",
	"SuitTemplateInfoList.xml",
	"SuitPartEquipInfoList.xml",
	"TotemInfo.xml",
	"TotemHonorTemplate.xml",
}

// SetSessionBootCritical records whether a worker session is currently in its login/TCP critical phase.
// While any session is boot-critical, P2 background prefetch yields to avoid competing with Login.ashx / TCP.
func (c *SharedAssetCache) SetSessionBootCritical(sessionID string, critical bool) {
	if c == nil {
		return
	}
	id := strings.TrimSpace(sessionID)
	if id == "" {
		return
	}
	c.bootMu.Lock()
	if critical {
		c.bootSessions[id] = c.nowFn().Add(bootCriticalTimeout)
	} else {
		delete(c.bootSessions, id)
	}
	c.bootMu.Unlock()
}

// BootCriticalCount returns the number of sessions currently in their login/TCP boot phase.
func (c *SharedAssetCache) BootCriticalCount() int64 {
	if c == nil {
		return 0
	}
	// A character creation screen or a failed login can stay open without
	// producing any further reports. Avoid a permanent gate on other accounts.
	now := c.nowFn()
	c.bootMu.Lock()
	defer c.bootMu.Unlock()
	for id, until := range c.bootSessions {
		if !now.Before(until) {
			delete(c.bootSessions, id)
		}
	}
	return int64(len(c.bootSessions))
}

func (c *SharedAssetCache) recordPrefetchNeg404(key string) {
	c.prefetchMu.Lock()
	c.prefetchNeg404[key] = c.nowFn().Add(defaultPrefetchNeg404TTL)
	c.prefetchMu.Unlock()
}

func (c *SharedAssetCache) isPrefetchNeg404(key string, now time.Time) bool {
	c.prefetchMu.Lock()
	exp, ok := c.prefetchNeg404[key]
	if ok && !now.Before(exp) {
		delete(c.prefetchNeg404, key)
		ok = false
	}
	c.prefetchMu.Unlock()
	return ok
}

// HasFresh reports whether a cacheable asset is already fresh in RAM or on disk (metadata-only check,
// avoiding full-body disk reads) without touching the network or altering foreground hit counters.
func (c *SharedAssetCache) HasFresh(kind, upstreamURL string) bool {
	if c == nil {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(upstreamURL))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	pathLower := strings.ToLower(u.Path)
	key := canonicalAssetCacheKey(kind, u)
	ttl, immutable := assetPolicy(kind, pathLower, u.Query())
	now := c.nowFn()

	if ent, ok := c.getMem(key); ok {
		if ent.Immutable || immutable || now.Sub(ent.CheckedAt) < ttl {
			return true
		}
		return false
	}

	if c.diskDir == "" {
		return false
	}
	epoch := c.cacheEpoch.Load()
	c.diskWriteMu.Lock()
	pending, hasPending := c.diskWriteMap[key]
	c.diskWriteMu.Unlock()
	if hasPending && pending.entry != nil && pending.epoch == epoch {
		return pending.entry.Immutable || immutable || now.Sub(pending.entry.CheckedAt) < ttl
	}

	// Read ONLY the first metadata line from disk (a few hundred bytes, never allocating multi-MB bodies).
	f, err := os.Open(c.diskPathForKey(key))
	if err != nil {
		return false
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 2048)
	metaLine, err := br.ReadBytes('\n')
	if err != nil || len(metaLine) == 0 {
		return false
	}
	var meta diskAssetMeta
	if err := json.Unmarshal(bytes.TrimSpace(metaLine), &meta); err != nil {
		return false
	}
	if meta.Key != key || meta.Size <= 0 || int64(meta.Size) > c.maxEntryBytes {
		return false
	}
	return meta.Immutable || immutable || now.Sub(time.Unix(meta.CheckedAtUnix, 0)) < ttl
}

// PrefetchOne fetches a single strictly-cacheable asset in background prefetch mode.
// Unlike Fetch:
//   - NEVER falls through to fetchDirectPassthrough on non-cacheable targets.
//   - Honors the 10-minute prefetch-only 404 negative cache.
//   - Enforces streaming remainingBytes budget & maxEntryBytes abort unless promoted by a foreground Flash caller.
//   - Keeps foreground hit/miss counters completely separate from background prefetch telemetry.
func (c *SharedAssetCache) PrefetchOne(
	ctx context.Context,
	kind, upstreamURL, referer string,
	budget *atomic.Int64,
	needBody bool,
) (body []byte, status string, err error) {
	if c == nil {
		return nil, "DISABLED", errors.New("nil asset cache")
	}
	c.prefetchRequests.Add(1)

	u, parseErr := url.Parse(strings.TrimSpace(upstreamURL))
	if parseErr != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, "INVALID", errors.New("invalid prefetch URL")
	}
	if !c.isOriginAllowed(upstreamURL) {
		return nil, "FORBIDDEN", errors.New("prefetch origin not registered")
	}
	if !c.allowLoopbackForTest {
		if ip := net.ParseIP(u.Hostname()); ip != nil && isBlockedIP(ip) {
			return nil, "FORBIDDEN", errors.New("non-public prefetch IP blocked")
		}
	}

	pathLower := strings.ToLower(u.Path)
	cacheable := false
	switch kind {
	case AssetKindConfig:
		cacheable = !hasSensitiveQueryParam(u.Query())
	case AssetKindRequestXML:
		cacheable = IsCacheableRequestXML(u.Path, u.Query())
	case AssetKindFlashSite:
		cacheable = IsCacheableFlashAsset(u.Path, u.Query())
	}
	if !cacheable {
		// Background prefetch strictly rejects non-cacheable URLs (never falls back to passthrough).
		return nil, "REJECTED", errors.New("target not cacheable for background prefetch")
	}

	pubReferer := sanitizePublicReferer(referer)
	key := canonicalAssetCacheKey(kind, u)
	ttl, immutable := assetPolicy(kind, pathLower, u.Query())
	now := c.nowFn()

	if c.isPrefetchNeg404(key, now) {
		c.prefetchNeg404Hits.Add(1)
		return nil, "NEG_404", nil
	}

	if ent, ok := c.getMem(key); ok {
		if ent.Immutable || immutable || now.Sub(ent.CheckedAt) < ttl {
			c.prefetchSkippedFresh.Add(1)
			if needBody {
				return ent.Body, "FRESH_MEM", nil
			}
			return nil, "FRESH_MEM", nil
		}
	}
	if !needBody && c.HasFresh(kind, upstreamURL) {
		c.prefetchSkippedFresh.Add(1)
		return nil, "FRESH_DISK", nil
	}
	if budget != nil && budget.Load() <= 0 {
		c.prefetchBudgetAborts.Add(1)
		return nil, "BUDGET_EXHAUSTED", errPrefetchBudgetExceeded
	}

	// Join or initiate a ref-counted shared flight.
	c.sfMu.Lock()
	startEpoch := c.cacheEpoch.Load()
	if existing, ok := c.sfCalls[key]; ok {
		existing.bgWaiters.Add(1)
		c.sfMu.Unlock()
		select {
		case <-existing.done:
			c.releaseFlightWaiter(key, existing, false)
		case <-ctx.Done():
			c.releaseFlightWaiter(key, existing, false)
			return nil, "CANCELLED", ctx.Err()
		}
		if existing.err != nil {
			return nil, "ERROR", existing.err
		}
		if existing.entry != nil && needBody {
			return existing.entry.Body, "COALESCED", nil
		}
		return nil, "COALESCED", nil
	}

	call := &sfAssetCall{
		done:        make(chan struct{}),
		epoch:       startEpoch,
		bgInitiated: true,
	}
	call.bgWaiters.Store(1)
	flightCtx, flightCancel := context.WithTimeout(context.Background(), 20*time.Second)
	call.attachCancel(flightCancel)
	c.sfCalls[key] = call
	c.sfMu.Unlock()

	go func() {
		defer flightCancel()
		ent, hitKind, passStatus, passHdrs, passBody, fetchErr := c.resolveMissOrRevalidate(
			flightCtx, startEpoch, kind, pathLower, key, upstreamURL, pubReferer, ttl, 0, immutable,
			call, budget, true, nil,
		)
		call.entry = ent
		call.hit = hitKind
		call.passStatus = passStatus
		call.passHeaders = passHdrs
		call.passBody = passBody
		call.err = fetchErr
		close(call.done)

		c.sfMu.Lock()
		if c.sfCalls[key] == call {
			delete(c.sfCalls, key)
		}
		c.sfMu.Unlock()
	}()

	select {
	case <-call.done:
		c.releaseFlightWaiter(key, call, false)
	case <-ctx.Done():
		c.releaseFlightWaiter(key, call, false)
		return nil, "CANCELLED", ctx.Err()
	}

	if call.err != nil {
		if errors.Is(call.err, errPrefetchBudgetExceeded) || errors.Is(call.err, errPrefetchOversize) {
			return nil, "BUDGET_ABORT", call.err
		}
		return nil, "ERROR", call.err
	}
	if call.passStatus != 0 {
		return nil, "PASS_SKIPPED", nil
	}
	if call.entry != nil && needBody {
		return call.entry.Body, call.hit, nil
	}
	return nil, call.hit, nil
}

// StartPrefetchWave launches an asynchronous, deduplicated conservative prefetch wave in the background.
// Returns true if a new wave was scheduled, or false if skipped (e.g. invalid input or active cooldown).
func (c *SharedAssetCache) StartPrefetchWave(opts PrefetchOptions) bool {
	return c.startPrefetchWave(context.Background(), opts, false)
}

// A login-only HTTP request stays attached to the worker. Closing it on login,
// reload or shutdown also releases the wave's outstanding singleflight waiters.
func (c *SharedAssetCache) startPrefetchWave(parent context.Context, opts PrefetchOptions, wait bool) bool {
	if c == nil || parent.Err() != nil {
		return false
	}
	cfgURL := strings.TrimSpace(opts.ConfigURL)
	if cfgURL == "" {
		return false
	}
	u, err := url.Parse(cfgURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	// Never prefetch HTTPS FLASHSITE (stays on real HTTPS host in Flash).
	if strings.EqualFold(u.Scheme, "https") {
		opts.EnableFlashSite = false
	}

	dedupKey := strings.ToLower(cfgURL) + "|" + boolTag(opts.EnableFlashSite) + "|" + boolTag(opts.EnableRequestXML) + "|" + boolTag(opts.LoginXMLOnly)
	if !opts.SkipCooldown {
		now := c.nowFn()
		c.prefetchMu.Lock()
		if until, ok := c.prefetchWaveSeen[dedupKey]; ok && now.Before(until) {
			c.prefetchMu.Unlock()
			return false
		}
		c.prefetchWaveSeen[dedupKey] = now.Add(defaultPrefetchWaveWindow)
		c.prefetchMu.Unlock()
	}

	timeout := defaultPrefetchTimeout
	if opts.TimeoutMs > 0 {
		timeout = time.Duration(opts.TimeoutMs) * time.Millisecond
		if timeout > 30*time.Second {
			timeout = 30 * time.Second
		}
	}
	waveID := c.prefetchWaveSeq.Add(1)
	waveCtx, waveCancel := context.WithTimeout(parent, timeout)
	c.prefetchMu.Lock()
	c.prefetchCancels[waveID] = waveCancel
	c.prefetchMu.Unlock()

	c.bgWG.Add(1)
	run := func() {
		defer c.bgWG.Done()
		defer func() {
			waveCancel()
			c.prefetchMu.Lock()
			delete(c.prefetchCancels, waveID)
			c.prefetchMu.Unlock()
		}()
		_ = c.RunPrefetchWave(waveCtx, opts)
	}
	if wait {
		run()
	} else {
		go run()
	}
	return true
}

func boolTag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// RunPrefetchWave executes a conservative, dependency-driven prefetch wave synchronously
// under ctx, honoring streaming byte budgets, per-host concurrency caps, shared bgSem,
// foreground yielding, and boot-critical gating.
func (c *SharedAssetCache) RunPrefetchWave(ctx context.Context, opts PrefetchOptions) PrefetchWaveSummary {
	t0 := time.Now()
	var sum PrefetchWaveSummary
	if c == nil || ctx.Err() != nil {
		return sum
	}
	if opts.LoginXMLOnly {
		opts.EnableFlashSite = false
	}
	cfgURL := strings.TrimSpace(opts.ConfigURL)
	cu, err := url.Parse(cfgURL)
	if err != nil || cu.Host == "" || (cu.Scheme != "http" && cu.Scheme != "https") {
		return sum
	}
	if !c.isOriginAllowed(cfgURL) {
		// Only accept origins explicitly registered by an authorized shell/bridge session.
		return sum
	}
	sum.Started = true

	maxBytes := opts.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultPrefetchMaxBytes
	}
	maxPerHost := opts.MaxPerHost
	if maxPerHost <= 0 {
		maxPerHost = defaultPrefetchMaxPerHost
	}
	if maxPerHost > defaultBgConcurrencyLimit {
		maxPerHost = defaultBgConcurrencyLimit
	}
	pubRef := sanitizePublicReferer(opts.Referer)
	waveEpoch := c.cacheEpoch.Load()

	var remaining atomic.Int64
	remaining.Store(maxBytes)

	bytesBefore := c.prefetchBytesRead.Load()
	defer func() {
		if after := c.prefetchBytesRead.Load(); after >= bytesBefore {
			sum.BytesRead = int64(after - bytesBefore)
		}
		sum.DurationMs = time.Since(t0).Milliseconds()
	}()

	// Stage P0: Always read config.xml bytes (RAM/disk hit takes <1ms) to resolve downstream endpoints.
	cfgRaw, cfgSt, cfgErr := c.PrefetchOne(ctx, AssetKindConfig, cfgURL, pubRef, &remaining, true)
	recordOutcome := func(st string, err error) {
		switch st {
		case "FRESH_MEM", "FRESH_DISK", "HIT_MEM", "HIT_DISK":
			sum.SkippedFresh++
		case "MISS", "REVAL_304":
			sum.Fetched++
		case "COALESCED":
			sum.Coalesced++
		case "BUDGET_ABORT", "BUDGET_EXHAUSTED":
			sum.BudgetAborts++
		default:
			if err != nil {
				sum.Errors++
			}
		}
	}
	recordOutcome(cfgSt, cfgErr)
	if cfgErr != nil || len(cfgRaw) == 0 || ctx.Err() != nil || c.cacheEpoch.Load() != waveEpoch {
		return sum
	}
	cfg, parseErr := ParseServerConfigXML(cfgURL, cfgRaw)
	if parseErr != nil || cfg == nil {
		sum.Errors++
		return sum
	}

	type prefetchTarget struct {
		kind string
		url  string
	}
	var p1Targets, p2Targets []prefetchTarget
	seenURL := make(map[string]struct{})
	addTarget := func(dst *[]prefetchTarget, kind, rawURL string) {
		if rawURL == "" {
			return
		}
		low := strings.ToLower(rawURL)
		if _, dup := seenURL[low]; dup {
			return
		}
		seenURL[low] = struct{}{}
		*dst = append(*dst, prefetchTarget{kind: kind, url: rawURL})
	}

	// P0 Movie loaders (HTTP only, when FLASHSITE unified cache is active).
	movieURL := strings.TrimSpace(opts.MovieURL)
	if opts.EnableFlashSite && movieURL != "" {
		if mu, mErr := url.Parse(movieURL); mErr == nil && strings.EqualFold(mu.Scheme, "http") && mu.Host != "" {
			if c.isOriginAllowed(movieURL) {
				dir := path.Dir(mu.Path)
				if !strings.HasSuffix(dir, "/") {
					dir += "/"
				}
				base := "http://" + mu.Host + dir
				addTarget(&p1Targets, AssetKindFlashSite, base+"DDT_Loading.swf")
				addTarget(&p1Targets, AssetKindFlashSite, base+"Loading.swf")
			}
		}
	}

	// P0 -> P1/P2 FLASHSITE manifest (resourceUpFile.xml) discovery (HTTP only).
	if opts.EnableFlashSite && strings.HasPrefix(strings.ToLower(cfg.FlashSite), "http://") {
		c.RegisterOrigin(cfg.FlashSite)
		upName := strings.TrimSpace(cfg.ResourceUpFileName)
		if upName == "" {
			upName = "resourceUpFile"
		}
		if !strings.HasSuffix(strings.ToLower(upName), ".xml") {
			upName += ".xml"
		}
		upURL := ensureTrailingSlash(cfg.FlashSite) + upName
		upRaw, upSt, upErr := c.PrefetchOne(ctx, AssetKindFlashSite, upURL, pubRef, &remaining, true)
		recordOutcome(upSt, upErr)
		if upErr == nil && len(upRaw) > 0 && ctx.Err() == nil && c.cacheEpoch.Load() == waveEpoch {
			entries, _ := ParseResourceUpFileXML(cfg.FlashSite, upRaw)
			byLogical := make(map[string]string, len(entries))
			for _, e := range entries {
				if e.Logical != "" && e.TargetURL != "" {
					byLogical[e.Logical] = e.TargetURL
				}
			}
			for _, logical := range prefetchP1FlashLogical {
				if target, ok := byLogical[logical]; ok {
					addTarget(&p1Targets, AssetKindFlashSite, target)
				}
			}
			for _, direct := range prefetchP1FlashDirect {
				addTarget(&p1Targets, AssetKindFlashSite, ensureTrailingSlash(cfg.FlashSite)+direct)
			}
			for _, logical := range prefetchP2FlashLogical {
				if target, ok := byLogical[logical]; ok {
					addTarget(&p2Targets, AssetKindFlashSite, target)
				}
			}
		}
	}

	// P1/P2 REQUEST_PATH raw static XMLs (HTTP/HTTPS, zero AMF3 precompile in Main Shell).
	if opts.EnableRequestXML && cfg.RequestPath != "" {
		c.RegisterOrigin(cfg.RequestPath)
		reqBase := ensureTrailingSlash(cfg.RequestPath)
		for _, ep := range prefetchP1RequestXMLs {
			addTarget(&p1Targets, AssetKindRequestXML, reqBase+ep)
		}
		if !opts.LoginXMLOnly {
			for _, ep := range prefetchP2RequestXMLs {
				addTarget(&p2Targets, AssetKindRequestXML, reqBase+ep)
			}
		}
	}

	// Host-scoped semaphores keep per-host background concurrency strictly bounded (1–2).
	var hostMu sync.Mutex
	hostSems := make(map[string]chan struct{})
	getHostSem := func(rawURL string, capLimit int) chan struct{} {
		u, err := url.Parse(rawURL)
		h := ""
		if err == nil {
			h = strings.ToLower(u.Host)
		}
		hostMu.Lock()
		sem, ok := hostSems[h]
		if !ok {
			sem = make(chan struct{}, capLimit)
			hostSems[h] = sem
		}
		hostMu.Unlock()
		return sem
	}

	var sumMu sync.Mutex
	runBatch := func(targets []prefetchTarget, isP2 bool) {
		if len(targets) == 0 || ctx.Err() != nil || remaining.Load() <= 0 {
			return
		}
		var wg sync.WaitGroup
	targetLoop:
		for _, t := range targets {
			if ctx.Err() != nil || remaining.Load() <= 0 || c.cacheEpoch.Load() != waveEpoch {
				break
			}
			// Fast leaf skip BEFORE taking any background concurrency slot (zero network/RAM overhead on warm cache).
			if c.HasFresh(t.kind, t.url) {
				c.prefetchRequests.Add(1)
				c.prefetchSkippedFresh.Add(1)
				sumMu.Lock()
				sum.SkippedFresh++
				sumMu.Unlock()
				continue
			}

			// Foreground-aware yielding & boot-critical throttling for P2 items.
			if isP2 && !opts.DisableBootGate {
				for c.fgInFlight.Load() > 0 {
					select {
					case <-ctx.Done():
						break targetLoop
					case <-time.After(25 * time.Millisecond):
					}
				}
			}

			perHostCap := maxPerHost
			if isP2 && !opts.DisableBootGate && c.BootCriticalCount() > 0 {
				perHostCap = 1
			}
			hSem := getHostSem(t.url, maxPerHost)

			// Acquire shared bgSem + per-host slot respecting ctx cancellation.
			select {
			case c.bgSem <- struct{}{}:
			case <-ctx.Done():
				break targetLoop
			}
			// If throttled to 1 during boot-critical P2, wait until host concurrency drops to 0.
			if perHostCap == 1 && maxPerHost > 1 {
				for len(hSem) >= 1 {
					select {
					case <-ctx.Done():
						<-c.bgSem
						break targetLoop
					case <-time.After(15 * time.Millisecond):
					}
				}
			}
			select {
			case hSem <- struct{}{}:
			case <-ctx.Done():
				<-c.bgSem
				break targetLoop
			}

			wg.Add(1)
			go func(target prefetchTarget, hostSlot chan struct{}) {
				defer wg.Done()
				defer func() {
					<-hostSlot
					<-c.bgSem
				}()
				if ctx.Err() != nil || remaining.Load() <= 0 || c.cacheEpoch.Load() != waveEpoch {
					return
				}
				_, st, err := c.PrefetchOne(ctx, target.kind, target.url, pubRef, &remaining, false)
				sumMu.Lock()
				recordOutcome(st, err)
				sumMu.Unlock()
			}(t, hSem)
		}
		wg.Wait()
	}

	runBatch(p1Targets, false)
	runBatch(p2Targets, true)
	return sum
}
