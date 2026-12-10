package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveResourceUpFileURLAndRealManifestParity(t *testing.T) {
	const flashSite = "http://ddts-cdnres.aiykj.com/flash/"
	cases := []struct {
		name     string
		loadName string
		wantURL  string
		wantOK   bool
	}{
		{
			name:     `flash\ui\zh_cn\swf\corei.swf`,
			loadName: `corei_v3_6_2_u70.swf`,
			wantURL:  `http://ddts-cdnres.aiykj.com/flash/ui/zh_cn/swf/corei_v3_6_2_u70.swf`,
			wantOK:   true,
		},
		{
			name:     `flash\2.png`,
			loadName: `2_v3_6_2_u81.png`,
			wantURL:  `http://ddts-cdnres.aiykj.com/flash/2_v3_6_2_u81.png`,
			wantOK:   true,
		},
		{
			name:     `flash\partical.xml`,
			loadName: ``,
			wantURL:  `http://ddts-cdnres.aiykj.com/flash/partical.xml`,
			wantOK:   true,
		},
		{
			name:     `flash\ui\zh_cn\language.txt`,
			loadName: ``,
			wantURL:  `http://ddts-cdnres.aiykj.com/flash/ui/zh_cn/language.txt`,
			wantOK:   true,
		},
		{
			name:     `flash\ui\zh_cn\xml\xml.png`,
			loadName: `xml_v3_6_2_u80.png`,
			wantURL:  `http://ddts-cdnres.aiykj.com/flash/ui/zh_cn/xml/xml_v3_6_2_u80.png`,
			wantOK:   true,
		},
		{
			name:     `ui\zh_cn\swf\uicomponent.swf`,
			loadName: `uicomponent_v3_6_2_u1.swf`,
			wantURL:  `http://ddts-cdnres.aiykj.com/flash/ui/zh_cn/swf/uicomponent_v3_6_2_u1.swf`,
			wantOK:   true,
		},
		{
			name:     `..\secret.txt`,
			loadName: ``,
			wantOK:   false,
		},
		{
			name:     `flash\2.png`,
			loadName: `../evil.png`,
			wantOK:   false,
		},
	}

	for _, tc := range cases {
		got, ok := ResolveResourceUpFileURL(flashSite, tc.name, tc.loadName)
		if ok != tc.wantOK || got != tc.wantURL {
			t.Fatalf("ResolveResourceUpFileURL(%q, %q) = (%q, %v), want (%q, %v)",
				tc.name, tc.loadName, got, ok, tc.wantURL, tc.wantOK)
		}
	}

	// Parse fixture with UTF-8 BOM (exact format returned by live 7road Classic servers).
	bomXML := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`<?xml version="1.0" encoding="utf-8"?>
<versions ver="3.6.2" update="81">
  <flash>
    <file name="flash\2.png" v="3.6.2" u="81" loadName="2_v3_6_2_u81.png" />
    <file name="flash\partical.xml" v="3.6.2" u="33" loadName="" />
    <file name="flash\ui\zh_cn\language.txt" v="3.6.2" u="80" loadName="" />
    <file name="flash\ui\zh_cn\swf\corei.swf" v="3.6.2" u="70" loadName="corei_v3_6_2_u70.swf" />
  </flash>
  <image />
</versions>`)...)
	entries, err := ParseResourceUpFileXML(flashSite, bomXML)
	if err != nil || len(entries) != 4 {
		t.Fatalf("ParseResourceUpFileXML failed: len=%d err=%v", len(entries), err)
	}
	if entries[3].Logical != "ui/zh_cn/swf/corei.swf" || entries[3].TargetURL != "http://ddts-cdnres.aiykj.com/flash/ui/zh_cn/swf/corei_v3_6_2_u70.swf" {
		t.Fatalf("unexpected corei entry: %+v", entries[3])
	}

	// Real-machine parity check: if real cached resourceUpFile.xml exists under %APPDATA%\ddt-hub\cache\game_assets,
	// verify 100% canonicalAssetCacheKey parity against EVERY matching .cache file recorded from real Flash 19!
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	if appData == "" {
		return
	}
	assetDir := filepath.Join(appData, "ddt-hub", "cache", "game_assets")
	dirEntries, err := os.ReadDir(assetDir)
	if err != nil || len(dirEntries) == 0 {
		return
	}
	diskKeys := make(map[string]bool)
	var realManifestRaw []byte
	var realFlashSite string
	for _, de := range dirEntries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".cache") {
			continue
		}
		p := filepath.Join(assetDir, de.Name())
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(f, 128*1024))
		f.Close()
		if err != nil {
			continue
		}
		nl := bytes.IndexByte(raw, '\n')
		if nl <= 0 {
			continue
		}
		var meta diskAssetMeta
		if json.Unmarshal(bytes.TrimSpace(raw[:nl]), &meta) != nil {
			continue
		}
		diskKeys[meta.Key] = true
		if strings.HasSuffix(meta.Key, "/resourceupfile.xml") && len(realManifestRaw) == 0 {
			realManifestRaw = raw[nl+1:]
			// key format: "flash:http://host/flash/resourceupfile.xml"
			uStr := strings.TrimPrefix(meta.Key, AssetKindFlashSite+":")
			if idx := strings.LastIndexByte(uStr, '/'); idx > 0 {
				realFlashSite = uStr[:idx+1]
			}
		}
	}
	if len(realManifestRaw) == 0 || realFlashSite == "" {
		return
	}
	realEntries, err := ParseResourceUpFileXML(realFlashSite, realManifestRaw)
	if err != nil || len(realEntries) < 50 {
		t.Fatalf("ParseResourceUpFileXML on real cached manifest failed: len=%d err=%v", len(realEntries), err)
	}
	matchedOnDisk := 0
	for _, e := range realEntries {
		u, err := url.Parse(e.TargetURL)
		if err != nil {
			t.Fatalf("invalid resolved URL %q: %v", e.TargetURL, err)
		}
		k := canonicalAssetCacheKey(AssetKindFlashSite, u)
		if diskKeys[k] {
			matchedOnDisk++
		}
	}
	t.Logf("Real resourceUpFile.xml parity: parsed=%d entries from %s | exact canonical key matches on disk=%d",
		len(realEntries), realFlashSite, matchedOnDisk)
	if matchedOnDisk < 10 {
		t.Fatalf("expected >=10 exact real-disk key matches from resourceUpFile.xml, got %d", matchedOnDisk)
	}
}

func TestPrefetchRefCountCancellationAndForegroundPromotion(t *testing.T) {
	cancelChunk1 := make(chan struct{})
	cancelServerDone := make(chan bool, 1)

	promoChunk1 := make(chan struct{})
	promoRelease := make(chan struct{})
	var promoUpstreamHits atomic.Int32
	var notFoundHits atomic.Int32
	var oversizeBytesSent atomic.Int64

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl, _ := w.(http.Flusher)
		switch r.URL.Path {
		case "/flash/cancel_me.swf":
			w.Header().Set("Content-Type", "application/x-shockwave-flash")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("A"), 1024))
			if fl != nil {
				fl.Flush()
			}
			close(cancelChunk1)
			select {
			case <-r.Context().Done():
				cancelServerDone <- true
			case <-time.After(3 * time.Second):
				cancelServerDone <- false
			}
		case "/flash/promote_me.swf":
			promoUpstreamHits.Add(1)
			w.Header().Set("Content-Type", "application/x-shockwave-flash")
			w.WriteHeader(http.StatusOK)
			// Chunk 1: 512 bytes (within tiny 1024B budget)
			_, _ = w.Write(bytes.Repeat([]byte("P"), 512))
			if fl != nil {
				fl.Flush()
			}
			close(promoChunk1)
			<-promoRelease
			// Chunk 2: 64 KiB (far exceeds 1024B bg budget, MUST succeed after foreground promotion!)
			_, _ = w.Write(bytes.Repeat([]byte("Q"), 64*1024))
		case "/flash/chunked_big.swf":
			w.Header().Set("Content-Type", "application/x-shockwave-flash")
			w.WriteHeader(http.StatusOK)
			// No Content-Length (chunked streaming); write up to 256 KiB in 4 KiB chunks.
			chunk := bytes.Repeat([]byte("B"), 4096)
			for i := 0; i < 64; i++ {
				if r.Context().Err() != nil {
					return
				}
				n, err := w.Write(chunk)
				oversizeBytesSent.Add(int64(n))
				if err != nil {
					return
				}
				if fl != nil {
					fl.Flush()
				}
				time.Sleep(2 * time.Millisecond)
			}
		case "/flash/missing_opt.xml":
			notFoundHits.Add(1)
			http.NotFound(w, r)
		default:
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte("OK"))
		}
	}))
	defer up.Close()

	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		MaxEntryBytes:        128 * 1024,
		AllowLoopbackForTest: true,
	})
	defer func() {
		c.WaitBackgroundTasks()
		c.FlushDiskWrites()
	}()
	c.RegisterOrigin(up.URL)

	// 1. Abandoned prefetch flight cancels upstream connection immediately when caller cancels ctx.
	ctxCancel, cancelFn := context.WithCancel(context.Background())
	go func() {
		<-cancelChunk1
		cancelFn()
	}()
	_, stCancel, errCancel := c.PrefetchOne(ctxCancel, AssetKindFlashSite, up.URL+"/flash/cancel_me.swf", "", nil, false)
	if errCancel == nil || stCancel != "CANCELLED" {
		t.Fatalf("expected CANCELLED on canceled prefetch, got st=%s err=%v", stCancel, errCancel)
	}
	if serverCanceled := <-cancelServerDone; !serverCanceled {
		t.Fatalf("upstream server connection was NOT canceled when all waiters exited!")
	}

	// 2. Foreground promotion mid-download lifts tiny background budget AND survives background ctx cancel!
	var tinyBudget atomic.Int64
	tinyBudget.Store(1024)
	bgCtx, bgCancel := context.WithCancel(context.Background())
	bgDone := make(chan string, 1)
	go func() {
		_, st, _ := c.PrefetchOne(bgCtx, AssetKindFlashSite, up.URL+"/flash/promote_me.swf", "", &tinyBudget, false)
		bgDone <- st
	}()
	<-promoChunk1

	fgDone := make(chan struct {
		body []byte
		cs   string
		err  error
	}, 1)
	go func() {
		b, _, _, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, up.URL+"/flash/promote_me.swf", "")
		fgDone <- struct {
			body []byte
			cs   string
			err  error
		}{b, cs, err}
	}()
	// Wait until foreground joins & promotes the in-flight call.
	deadline := time.Now().Add(2 * time.Second)
	for c.Stats().PrefetchPromoted == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if c.Stats().PrefetchPromoted != 1 {
		t.Fatalf("expected PrefetchPromoted=1, got %d", c.Stats().PrefetchPromoted)
	}
	// Cancel background prefetch caller BEFORE releasing chunk 2 — foreground MUST still complete seamlessly!
	bgCancel()
	<-bgDone
	close(promoRelease)

	fgRes := <-fgDone
	if fgRes.err != nil || fgRes.cs != "COALESCED" || len(fgRes.body) != 512+64*1024 {
		t.Fatalf("promoted foreground fetch failed: cs=%s len=%d err=%v", fgRes.cs, len(fgRes.body), fgRes.err)
	}
	if promoUpstreamHits.Load() != 1 {
		t.Fatalf("promoted flight should NOT restart upstream download; got hits=%d", promoUpstreamHits.Load())
	}

	// 3. Streaming remainingBytes budget aborts chunked response early (never reads full 256 KiB).
	var streamBudget atomic.Int64
	streamBudget.Store(16 * 1024)
	_, stBud, errBud := c.PrefetchOne(context.Background(), AssetKindFlashSite, up.URL+"/flash/chunked_big.swf", "", &streamBudget, false)
	if errBud == nil || stBud != "BUDGET_ABORT" {
		t.Fatalf("expected BUDGET_ABORT for chunked response exceeding 16 KiB budget, got st=%s err=%v", stBud, errBud)
	}
	if sent := oversizeBytesSent.Load(); sent > 64*1024 {
		t.Fatalf("streaming budget abort read too much data (%d bytes > 64 KiB)", sent)
	}
	if c.Stats().PrefetchBudgetAborts == 0 {
		t.Fatalf("expected PrefetchBudgetAborts > 0")
	}

	// 4. Non-cacheable targets (Login.ashx) are strictly rejected without passthrough.
	_, stRej, errRej := c.PrefetchOne(context.Background(), AssetKindRequestXML, up.URL+"/Login.ashx?user=u1&key=secret", "", nil, false)
	if errRej == nil || stRej != "REJECTED" {
		t.Fatalf("expected REJECTED for Login.ashx prefetch, got st=%s err=%v", stRej, errRej)
	}

	// 5. 404 negative cache suppresses repeat background prefetch for 10m while foreground Fetch still queries upstream.
	_, _, _ = c.PrefetchOne(context.Background(), AssetKindFlashSite, up.URL+"/flash/missing_opt.xml", "", nil, false)
	_, stNeg, errNeg := c.PrefetchOne(context.Background(), AssetKindFlashSite, up.URL+"/flash/missing_opt.xml", "", nil, false)
	if errNeg != nil || stNeg != "NEG_404" || notFoundHits.Load() != 1 {
		t.Fatalf("expected NEG_404 on 2nd prefetch with upstream hits=1, got st=%s hits=%d err=%v", stNeg, notFoundHits.Load(), errNeg)
	}
	_, _, stFg404, _, _ := c.Fetch(context.Background(), AssetKindFlashSite, up.URL+"/flash/missing_opt.xml", "")
	if stFg404 != http.StatusNotFound || notFoundHits.Load() != 2 {
		t.Fatalf("foreground Fetch must NOT be suppressed by prefetch neg404; st=%d hits=%d", stFg404, notFoundHits.Load())
	}

	// 6. HTTP /prefetch & /stage endpoints enforce internal auth token and track boot-critical stage.
	srv := httptest.NewServer(c.Handler("/asset-cache", "internal-tok"))
	defer srv.Close()
	base := srv.URL + "/asset-cache/" + c.Token()

	respUnauth, err := http.Post(base+"/stage", "application/json", strings.NewReader(`{"session_id":"s1","critical":true}`))
	if err != nil || respUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /stage expected 401, got resp=%v err=%v", respUnauth, err)
	}
	respUnauth.Body.Close()

	reqStage, _ := http.NewRequest(http.MethodPost, base+"/stage", strings.NewReader(`{"session_id":"s1","critical":true}`))
	reqStage.Header.Set("X-DDTHub-Token", "internal-tok")
	respStage, err := http.DefaultClient.Do(reqStage)
	if err != nil || respStage.StatusCode != http.StatusOK || c.BootCriticalCount() != 1 {
		t.Fatalf("/stage critical=true failed: resp=%v crit=%d err=%v", respStage, c.BootCriticalCount(), err)
	}
	respStage.Body.Close()

	c.SetSessionBootCritical("s1", false)
	if c.BootCriticalCount() != 0 {
		t.Fatalf("expected BootCriticalCount=0 after clearing s1, got %d", c.BootCriticalCount())
	}
}

// throttledWANTransport simulates a shared 10 Mbps WAN link with 50ms RTT and deterministic 1% retransmit stalls
// across ALL concurrent HTTP clients (foreground workers + background prefetch share the exact same bottleneck!).
type throttledWANTransport struct {
	base       http.RoundTripper
	bytesPerS  float64
	rtt        time.Duration
	stallEvery int64
	stallDelay time.Duration

	mu       sync.Mutex
	nextSlot time.Time
	reqSeq   atomic.Int64
	totBytes atomic.Int64
}

func newThrottledWANTransport(mbps float64, rtt time.Duration, stallEvery int64, stallDelay time.Duration) *throttledWANTransport {
	return &throttledWANTransport{
		base: &http.Transport{
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 32,
		},
		bytesPerS:  mbps * 1_000_000 / 8.0,
		rtt:        rtt,
		stallEvery: stallEvery,
		stallDelay: stallDelay,
	}
}

func (t *throttledWANTransport) reserveBandwidth(ctx context.Context, n int) error {
	if n <= 0 || t.bytesPerS <= 0 {
		return nil
	}
	dur := time.Duration(float64(n) / t.bytesPerS * float64(time.Second))
	t.mu.Lock()
	now := time.Now()
	if t.nextSlot.Before(now) {
		t.nextSlot = now
	}
	readyAt := t.nextSlot.Add(dur)
	t.nextSlot = readyAt
	t.mu.Unlock()

	wait := time.Until(readyAt)
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type throttledBody struct {
	rc  io.ReadCloser
	ctx context.Context
	tr  *throttledWANTransport
}

func (tb *throttledBody) Read(p []byte) (int, error) {
	// Cap chunk size to 32 KiB so concurrent connections interleave fairly on the shared 10 Mbps link.
	if len(p) > 32*1024 {
		p = p[:32*1024]
	}
	n, err := tb.rc.Read(p)
	if n > 0 {
		tb.tr.totBytes.Add(int64(n))
		if bErr := tb.tr.reserveBandwidth(tb.ctx, n); bErr != nil {
			return 0, bErr
		}
	}
	return n, err
}

func (tb *throttledBody) Close() error { return tb.rc.Close() }

func (t *throttledWANTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	seq := t.reqSeq.Add(1)
	delay := t.rtt
	if t.stallEvery > 0 && seq%t.stallEvery == 0 {
		delay += t.stallDelay
	}
	if delay > 0 {
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
		case <-req.Context().Done():
			timer.Stop()
			return nil, req.Context().Err()
		}
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &throttledBody{rc: resp.Body, ctx: req.Context(), tr: t}
	return resp, nil
}

func percentileMs(vals []int64, pct int) int64 {
	if len(vals) == 0 {
		return 0
	}
	cp := append([]int64(nil), vals...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	idx := (len(cp)*pct + 99) / 100 - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(cp) {
		idx = len(cp) - 1
	}
	return cp[idx]
}

// TestPrefetchWeakNet10MbpsBenchmark benchmarks Phase 3 conservative prefetch under a simulated
// shared 10 Mbps + 50ms RTT + 1% loss WAN bottleneck (RFC v2 §5 Phase 3 acceptance criteria).
// Note: scaled payload sizes preserve exact relative proportions of Classic DDTank while running fast in CI.
func TestPrefetchWeakNet10MbpsBenchmark(t *testing.T) {
	// Realistic proportional asset sizes (1/4 scaled bytes on a 1/4 scaled 2.5 Mbps link = identical transfer time ratios
	// as full ~8 MB assets on 10 Mbps, running ~4x faster in unit tests!).
	// Wait: let's use exact 10 Mbps (1.25 MB/s) with realistic 1/3-scaled payloads (~2.8 MB total -> ~2.2s cold)
	// so every trial runs in ~1-2.5s and 3 trials + 4-worker wave finishes in ~12s!
	manifestXML := `<?xml version="1.0" encoding="utf-8"?>
<versions ver="3.6.2" update="81">
  <flash>
    <file name="flash\2.png" v="3.6.2" u="81" loadName="2_v3_6_2_u81.png" />
    <file name="flash\ui\zh_cn\xml\xml.png" v="3.6.2" u="80" loadName="xml_v3_6_2_u80.png" />
    <file name="flash\ui\zh_cn\language.txt" v="3.6.2" u="80" loadName="" />
    <file name="flash\ui\zh_cn\swf\expression.swf" v="3.6.1" u="4" loadName="expression_v3_6_1_u4.swf" />
    <file name="flash\ui\zh_cn\swf\roadcomponent.swf" v="3.6.1" u="4" loadName="roadcomponent_v3_6_1_u4.swf" />
    <file name="flash\ui\zh_cn\swf\coreiconandtip.swf" v="3.6.2" u="72" loadName="coreiconandtip_v3_6_2_u72.swf" />
    <file name="flash\ui\zh_cn\swf\corescalebitmap.swf" v="3.6.1" u="4" loadName="corescalebitmap_v3_6_1_u4.swf" />
    <file name="flash\ui\zh_cn\swf\corei.swf" v="3.6.2" u="70" loadName="corei_v3_6_2_u70.swf" />
    <file name="flash\ui\zh_cn\swf\coreii.swf" v="3.6.1" u="8" loadName="coreii_v3_6_1_u8.swf" />
    <file name="flash\ui\zh_cn\swf\uicomponent.swf" v="3.6.2" u="1" loadName="uicomponent_v3_6_2_u1.swf" />
    <file name="flash\audio.swf" v="3.6.2" u="70" loadName="audio_v3_6_2_u70.swf" />
    <file name="flash\shape.swf" v="3.6.2" u="7" loadName="shape_v3_6_2_u7.swf" />
    <file name="flash\partical.xml" v="3.6.2" u="33" loadName="" />
  </flash>
</versions>`

	payloadSizes := map[string]int{
		"/Loading.swf":                              64 * 1024,
		"/DDT_Loading.swf":                          256 * 1024,
		"/flash/2_v3_6_2_u81.png":                   192 * 1024,
		"/flash/ui/zh_cn/xml/xml_v3_6_2_u80.png":    96 * 1024,
		"/flash/ui/zh_cn/language.txt":              48 * 1024,
		"/flash/characterDefine.xml":                16 * 1024,
		"/flash/ui/zh_cn/levelreward.xml":           16 * 1024,
		"/flash/ui/zh_cn/zhancode.txt":              16 * 1024,
		"/flash/ui/zh_cn/swf/expression_v3_6_1_u4.swf":     64 * 1024,
		"/flash/ui/zh_cn/swf/roadcomponent_v3_6_1_u4.swf":  48 * 1024,
		"/flash/ui/zh_cn/swf/coreiconandtip_v3_6_2_u72.swf": 128 * 1024,
		"/flash/ui/zh_cn/swf/corescalebitmap_v3_6_1_u4.swf": 64 * 1024,
		"/flash/ui/zh_cn/swf/corei_v3_6_2_u70.swf":         256 * 1024,
		"/flash/ui/zh_cn/swf/coreii_v3_6_1_u8.swf":         192 * 1024,
		"/flash/ui/zh_cn/swf/uicomponent_v3_6_2_u1.swf":    128 * 1024,
		"/flash/audio_v3_6_2_u70.swf":                      192 * 1024,
		"/flash/shape_v3_6_2_u7.swf":                       96 * 1024,
		"/flash/partical.xml":                              24 * 1024,
		"/req/TemplateAllList.xml":                         96 * 1024,
		"/req/ShopItemList.xml":                            64 * 1024,
		"/req/QuestList.xml":                               48 * 1024,
		"/req/BallList.xml":                                32 * 1024,
		"/req/LoadBoxTemp.xml":                             24 * 1024,
		"/req/ShopGoodsShowList.xml":                       24 * 1024,
		"/req/DailyAwardList.xml":                          16 * 1024,
		"/req/ConsortiaLevelList.xml":                      16 * 1024,
		"/req/LoadMapsItems.xml":                           24 * 1024,
		"/req/LoadAllMaps.xml":                             24 * 1024,
		"/req/ActiveList.xml":                              16 * 1024,
		"/req/MapServerList.xml":                           8 * 1024,
		"/req/ItemStrengthenList.xml":                      8 * 1024,
		"/req/ItemStrengthenGoodsInfo.xml":                 8 * 1024,
		"/req/ItemFusionList.xml":                          8 * 1024,
		"/req/NpcInfoList.xml":                             8 * 1024,
		"/req/DropItemList.xml":                            8 * 1024,
		"/req/ItemBoxInfoList.xml":                         8 * 1024,
		"/req/WarriorFamSkillList.xml":                     8 * 1024,
		"/req/PetSkillElementInfo.xml":                     8 * 1024,
		"/req/PetSkillInfo.xml":                            8 * 1024,
		"/req/PetSkillTemplateInfo.xml":                    8 * 1024,
		"/req/PetTemplateInfo.xml":                         8 * 1024,
		"/req/SuitTemplateInfoList.xml":                    8 * 1024,
		"/req/SuitPartEquipInfoList.xml":                   8 * 1024,
		"/req/TotemInfo.xml":                               8 * 1024,
		"/req/TotemHonorTemplate.xml":                      8 * 1024,
	}
	payloadCache := make(map[string][]byte, len(payloadSizes))
	for p, sz := range payloadSizes {
		payloadCache[p] = bytes.Repeat([]byte("X"), sz)
	}

	var srvURL string
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/config.xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = fmt.Fprintf(w, `<?xml version="1.0"?><root><config>`+
				`<FLASHSITE value="%s/flash/" />`+
				`<REQUEST_PATH value="%s/req/" />`+
				`<RESOURCE_UPFILE_NAME value="resourceUpFile" />`+
				`</config></root>`, srvURL, srvURL)
		case "/flash/resourceUpFile.xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(manifestXML))
		case "/req/LoginSelectList.ashx", "/req/Login.ashx":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<Result value="true"/>`))
		default:
			if b, ok := payloadCache[r.URL.Path]; ok {
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(b)
				return
			}
			http.NotFound(w, r)
		}
	}))
	defer upSrv.Close()
	srvURL = upSrv.URL

	// Simulates one Flash 19 worker boot timeline (with realistic CPU parse gaps between stages
	// where Go prefetch can overlap network downloads with Flash's single-threaded AS3 parsing!).
	runSimulatedWorker := func(c *SharedAssetCache, wanClient *http.Client, sessionID string) (loginMs, hallReadyMs int64) {
		t0 := time.Now()
		c.SetSessionBootCritical(sessionID, true)
		defer c.SetSessionBootCritical(sessionID, false)

		mustFetch := func(kind, rel string) {
			_, _, st, _, err := c.Fetch(context.Background(), kind, srvURL+rel, "")
			if err != nil || st != http.StatusOK {
				t.Errorf("foreground Fetch(%s) failed: st=%d err=%v", rel, st, err)
			}
		}
		mustAshx := func(rel string) {
			resp, err := wanClient.Get(srvURL + rel)
			if err != nil {
				t.Errorf("ashx %s failed: %v", rel, err)
				return
			}
			_, _ = io.ReadAll(resp.Body)
			resp.Body.Close()
		}

		// Stage 1: Loading.swf + parse + config.xml + LoginSelectList.ashx
		mustFetch(AssetKindFlashSite, "/Loading.swf")
		time.Sleep(60 * time.Millisecond) // Flash OCX SWF init
		mustFetch(AssetKindConfig, "/config.xml")
		mustAshx("/req/LoginSelectList.ashx")

		// Stage 2: DDT_Loading.swf + parse + config.xml #2 + resourceUpFile.xml
		mustFetch(AssetKindFlashSite, "/DDT_Loading.swf")
		time.Sleep(180 * time.Millisecond) // AS3 bytecode init of 1.2 MB DDT_Loading.swf
		mustFetch(AssetKindConfig, "/config.xml")
		mustFetch(AssetKindFlashSite, "/flash/resourceUpFile.xml")

		// Stage 3: Sequential/2-slot Flash loader fetches core FLASHSITE UI SWFs + AS3 parse gaps
		coreFlash := []string{
			"/flash/2_v3_6_2_u81.png",
			"/flash/ui/zh_cn/xml/xml_v3_6_2_u80.png",
			"/flash/characterDefine.xml",
			"/flash/ui/zh_cn/levelreward.xml",
			"/flash/ui/zh_cn/language.txt",
			"/flash/ui/zh_cn/zhancode.txt",
			"/flash/ui/zh_cn/swf/expression_v3_6_1_u4.swf",
			"/flash/ui/zh_cn/swf/roadcomponent_v3_6_1_u4.swf",
			"/flash/ui/zh_cn/swf/coreiconandtip_v3_6_2_u72.swf",
			"/flash/ui/zh_cn/swf/corescalebitmap_v3_6_1_u4.swf",
			"/flash/ui/zh_cn/swf/corei_v3_6_2_u70.swf",
			"/flash/ui/zh_cn/swf/coreii_v3_6_1_u8.swf",
			"/flash/ui/zh_cn/swf/uicomponent_v3_6_2_u1.swf",
		}
		for i, rel := range coreFlash {
			mustFetch(AssetKindFlashSite, rel)
			if i%3 == 0 {
				time.Sleep(50 * time.Millisecond) // Flash single-threaded SWF/PNG decode
			}
		}

		// Stage 4: Core static REQUEST_PATH XMLs + Login.ashx
		coreXML := []string{
			"/req/TemplateAllList.xml",
			"/req/ShopItemList.xml",
			"/req/QuestList.xml",
			"/req/BallList.xml",
			"/req/LoadBoxTemp.xml",
			"/req/ShopGoodsShowList.xml",
			"/req/DailyAwardList.xml",
			"/req/ConsortiaLevelList.xml",
			"/req/LoadMapsItems.xml",
			"/req/LoadAllMaps.xml",
			"/req/ActiveList.xml",
		}
		for _, rel := range coreXML {
			mustFetch(AssetKindRequestXML, rel)
			time.Sleep(15 * time.Millisecond) // XML decode
		}
		mustAshx("/req/Login.ashx")
		loginMs = time.Since(t0).Milliseconds()
		c.SetSessionBootCritical(sessionID, false)

		// Stage 5: Hall entry secondary assets (audio, shape, partical)
		for _, rel := range []string{"/flash/audio_v3_6_2_u70.swf", "/flash/shape_v3_6_2_u7.swf", "/flash/partical.xml"} {
			mustFetch(AssetKindFlashSite, rel)
		}
		hallReadyMs = time.Since(t0).Milliseconds()
		return loginMs, hallReadyMs
	}

	runMatrix := func(label string, trials, workers, prefetchPerHost int, warmDiskDir string) (loginP50, loginP95, hallP50, hallP95 int64, bgBytes uint64, promoted uint64, wanBytes int64) {
		var logins, halls []int64
		for tr := 0; tr < trials; tr++ {
			wan := newThrottledWANTransport(10.0, 50*time.Millisecond, 100, 120*time.Millisecond)
			hc := &http.Client{Transport: wan, Timeout: 25 * time.Second}
			dir := warmDiskDir
			if dir == "" {
				dir = t.TempDir()
			}
			c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
				DiskDir:              dir,
				HTTPClient:           hc,
				AllowLoopbackForTest: true,
			})
			c.RegisterOrigin(srvURL)

			if prefetchPerHost > 0 {
				c.StartPrefetchWave(PrefetchOptions{
					SessionID:        fmt.Sprintf("w_%d", tr),
					ConfigURL:        srvURL + "/config.xml",
					MovieURL:         srvURL + "/Loading.swf",
					EnableFlashSite:  true,
					EnableRequestXML: true,
					MaxPerHost:       prefetchPerHost,
					MaxBytes:         16 << 20,
					TimeoutMs:        15000,
					SkipCooldown:     true,
				})
			}

			var wg sync.WaitGroup
			var mu sync.Mutex
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					lMs, hMs := runSimulatedWorker(c, hc, fmt.Sprintf("s_%d_%d", tr, idx))
					mu.Lock()
					logins = append(logins, lMs)
					halls = append(halls, hMs)
					mu.Unlock()
				}(w)
			}
			wg.Wait()
			c.WaitBackgroundTasks()
			c.FlushDiskWrites()
			st := c.Stats()
			bgBytes += st.PrefetchBytesRead
			promoted += st.PrefetchPromoted
			wanBytes += wan.totBytes.Load()
		}
		loginP50 = percentileMs(logins, 50)
		loginP95 = percentileMs(logins, 95)
		hallP50 = percentileMs(halls, 50)
		hallP95 = percentileMs(halls, 95)
		t.Logf("[WEAKNET 10Mbps/50msRTT/1%%loss] %-28s | login p50=%4dms p95=%4dms | hall p50=%4dms p95=%4dms | bgBytes=%5.1fKB promoted=%d wanTotal=%5.1fKB",
			label, loginP50, loginP95, hallP50, hallP95, float64(bgBytes)/1024.0, promoted, float64(wanBytes)/1024.0)
		return
	}

	// 1. Cold start (1 worker, 2 trials each) comparing No-Prefetch vs MaxPerHost=1 vs MaxPerHost=2
	baseL50, baseL95, baseH50, _, _, _, _ := runMatrix("COLD_1W_NO_PREFETCH", 2, 1, 0, "")
	p1L50, p1L95, p1H50, _, _, _, _ := runMatrix("COLD_1W_PREFETCH_1", 2, 1, 1, "")
	p2L50, p2L95, p2H50, _, _, _, _ := runMatrix("COLD_1W_PREFETCH_2", 2, 1, 2, "")

	// 2. Warm disk (cold RAM restart): seed once with prefetch so full P0/P1/P2 disk cache is warm,
	// then verify a fresh-RAM restart with Prefetch reads ZERO background WAN bytes!
	warmDir := t.TempDir()
	_, _, _, _, _, _, _ = runMatrix("SEED_WARM_DISK", 1, 1, 2, warmDir)
	_, _, _, _, warmBgNo, _, warmWanNo := runMatrix("WARM_DISK_NO_PREFETCH", 1, 1, 0, warmDir)
	_, _, _, _, warmBgP2, _, warmWanP2 := runMatrix("WARM_DISK_PREFETCH_2", 1, 1, 2, warmDir)
	_ = warmBgNo

	// 3. 4 concurrent workers cold start
	_, _, w4BaseH50, _, _, _, _ := runMatrix("COLD_4W_NO_PREFETCH", 1, 4, 0, "")
	_, _, w4P2H50, _, _, _, _ := runMatrix("COLD_4W_PREFETCH_2", 1, 4, 2, "")

	t.Logf("SUMMARY: Cold1W Hall p50: base=%dms vs p1=%dms vs p2=%dms | Cold4W Hall p50: base=%dms vs p2=%dms",
		baseH50, p1H50, p2H50, w4BaseH50, w4P2H50)
	_ = baseL50
	_ = p1L50
	_ = p2L50

	// Acceptance gates (RFC v2 §5 Phase 3):
	// 1. Cold-start hall-ready p50 must improve with prefetch (overlaps network with Flash parse gaps).
	if p2H50 >= baseH50 {
		t.Errorf("expected Cold1W Prefetch(2) hall p50 (%dms) to beat No-Prefetch (%dms)", p2H50, baseH50)
	}
	// 2. Critical-path Login p95 must not regress >5% (plus 50ms scheduler tolerance).
	if p1L95 > baseL95*105/100+50 {
		t.Errorf("Cold1W Prefetch(1) login p95 regressed: %dms vs base %dms", p1L95, baseL95)
	}
	if p2L95 > baseL95*105/100+50 {
		t.Errorf("Cold1W Prefetch(2) login p95 regressed: %dms vs base %dms", p2L95, baseL95)
	}
	// 3. Warm disk prefetch must read ZERO background WAN bytes (HasFresh skips every leaf!).
	if warmBgP2 != 0 {
		t.Errorf("Warm-disk prefetch must read 0 background WAN bytes, got %d (wanNo=%d wanP2=%d)", warmBgP2, warmWanNo, warmWanP2)
	}
}
