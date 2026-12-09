package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedAssetCacheImmutableAndCrossRestartDiskReuse(t *testing.T) {
	var hits atomic.Int64
	payload := bytes.Repeat([]byte("PNG_SWF_IMMUTABLE_PAYLOAD_"), 4096)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("ETag", `"u81"`)
		_, _ = w.Write(payload)
	}))
	defer up.Close()

	dir := t.TempDir()
	c1 := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              dir,
		AllowLoopbackForTest: true,
	})
	c1.RegisterOrigin(up.URL)

	u1 := up.URL + "/flash/ui/china/swf/2_v3_6_2_u81.png?rnd=0.111"
	b1, ct1, st1, cs1, err := c1.Fetch(context.Background(), AssetKindFlashSite, u1, "")
	if err != nil || st1 != 200 || cs1 != "MISS" || !bytes.Equal(b1, payload) || ct1 != "image/png" {
		t.Fatalf("first fetch unexpected: st=%d cs=%s ct=%s len=%d err=%v", st1, cs1, ct1, len(b1), err)
	}

	// Different ?rnd=, bare numeric ?0.002455..., ?rn=..., and immutable ?lv=852 must all hit RAM!
	for _, q := range []string{"?0.002455896232277155", "?rn=0.6003927", "?lv=852"} {
		uNext := up.URL + "/flash/ui/china/swf/2_v3_6_2_u81.png" + q
		bn, _, stn, csn, err := c1.Fetch(context.Background(), AssetKindFlashSite, uNext, "")
		if err != nil || stn != 200 || csn != "HIT_MEM" || !bytes.Equal(bn, payload) {
			t.Fatalf("fetch with %s expected HIT_MEM: st=%d cs=%s err=%v", q, stn, csn, err)
		}
	}
	// Non-immutable asset: ?lv=0.373854 (random float) must coalesce, while distinct integer ?lv=852 vs ?lv=853 must stay distinct!
	uB1, _ := url.Parse(up.URL + "/image/bomb/bullet/bullet121.swf?lv=0.3738545")
	uB2, _ := url.Parse(up.URL + "/image/bomb/bullet/bullet121.swf?lv=0.9912345")
	if canonicalAssetCacheKey(AssetKindFlashSite, uB1) != canonicalAssetCacheKey(AssetKindFlashSite, uB2) {
		t.Fatalf("expected random float ?lv=0.xxx to strip identically")
	}
	uV1, _ := url.Parse(up.URL + "/flash/foo.swf?lv=852")
	uV2, _ := url.Parse(up.URL + "/flash/foo.swf?lv=853")
	if canonicalAssetCacheKey(AssetKindFlashSite, uV1) == canonicalAssetCacheKey(AssetKindFlashSite, uV2) {
		t.Fatalf("expected distinct integer ?lv= version params on non-immutable files to stay distinct")
	}
	u2 := up.URL + "/flash/ui/china/swf/2_v3_6_2_u81.png?0.002455896232277155"
	if hits.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream hit, got %d", hits.Load())
	}

	// Verify EncodeProxyOrigin is compact, all-lowercase, MAX_PATH-safe, and immune to AS3 URL.toLowerCase()!
	enc := EncodeProxyOrigin("http://ddts-cdnres.aiykj.com")
	if enc != strings.ToLower(enc) || len(enc) > 32 {
		t.Fatalf("EncodeProxyOrigin must be compact & all-lowercase, got %q (len=%d)", enc, len(enc))
	}
	if dec, ok := DecodeProxyOrigin(strings.ToLower(enc)); !ok || dec != "http://ddts-cdnres.aiykj.com" {
		t.Fatalf("DecodeProxyOrigin failed after toLowerCase: ok=%v dec=%q", ok, dec)
	}
	// Backwards compatibility: legacy hex-encoded origins still decode cleanly.
	if dec, ok := DecodeProxyOrigin("687474703a2f2f646474732d63646e7265732e6169796b6a2e636f6d"); !ok || dec != "http://ddts-cdnres.aiykj.com" {
		t.Fatalf("legacy hex DecodeProxyOrigin failed: ok=%v dec=%q", ok, dec)
	}
	// Port origins round-trip compactly too (':' -> '_').
	encPort := EncodeProxyOrigin("http://127.0.0.1:54321")
	if dec, ok := DecodeProxyOrigin(encPort); !ok || dec != "http://127.0.0.1:54321" {
		t.Fatalf("port origin round-trip failed: enc=%q dec=%q ok=%v", encPort, dec, ok)
	}
	// Reject traversal/injection attempts in compact origin segment.
	for _, bad := range []string{"h-example.com/evil", "h-user@example.com", "h-..example.com", "h-example.com:80", "h-"} {
		if _, ok := DecodeProxyOrigin(bad); ok {
			t.Fatalf("expected invalid origin segment %q to be rejected", bad)
		}
	}

	// Flush async disk writes before simulating cold application restart
	c1.FlushDiskWrites()

	// Simulate cold application restart (fresh SharedAssetCache pointing to same DiskDir, 10 days later)
	c2 := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              dir,
		AllowLoopbackForTest: true,
	})
	// Capability token must persist stably across restarts for same DiskDir (preserving Flash .sol keys)!
	if c2.Token() != c1.Token() || len(c2.Token()) != 16 {
		t.Fatalf("expected stable 16-hex persistent token across restart, c1=%q c2=%q", c1.Token(), c2.Token())
	}
	c2.nowFn = func() time.Time { return time.Now().Add(10 * 24 * time.Hour) }
	c2.RegisterOrigin(up.URL)

	b3, _, st3, cs3, err := c2.Fetch(context.Background(), AssetKindFlashSite, u2, "")
	if err != nil || st3 != 200 || cs3 != "HIT_DISK" || !bytes.Equal(b3, payload) {
		t.Fatalf("cold restart immutable fetch expected HIT_DISK: st=%d cs=%s err=%v", st3, cs3, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("immutable asset should NEVER re-hit upstream after restart; got %d upstream hits", hits.Load())
	}

	// Clear must remove disk + memory entries
	removed, err := c2.Clear()
	if err != nil || removed != 1 {
		t.Fatalf("expected Clear to remove 1 disk entry, got removed=%d err=%v", removed, err)
	}
	if st := c2.Stats(); st.MemEntries != 0 || st.DiskEntries != 0 {
		t.Fatalf("expected empty cache after Clear, got %+v", st)
	}
}

func TestSharedAssetCacheSingleflightCoalescing(t *testing.T) {
	var hits atomic.Int64
	payload := []byte(`<Result value="true"><Item ID="1"/></Result>`)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		time.Sleep(60 * time.Millisecond)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write(payload)
	}))
	defer up.Close()

	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	defer c.FlushDiskWrites()
	c.RegisterOrigin(up.URL)

	const workers = 8
	var wg sync.WaitGroup
	wg.Add(workers)
	var coalescedCnt atomic.Int64
	for i := 0; i < workers; i++ {
		i := i
		go func() {
			defer wg.Done()
			reqURL := up.URL + "/TemplateAllList.xml?rnd=" + string(rune('a'+i))
			b, _, st, cs, err := c.Fetch(context.Background(), AssetKindRequestXML, reqURL, "")
			if err != nil || st != 200 || !bytes.Equal(b, payload) {
				t.Errorf("worker %d failed: st=%d cs=%s err=%v", i, st, cs, err)
				return
			}
			if cs == "COALESCED" {
				coalescedCnt.Add(1)
			}
		}()
	}
	wg.Wait()

	if hits.Load() != 1 {
		t.Fatalf("expected singleflight to collapse %d concurrent fetches into 1 upstream request, got %d", workers, hits.Load())
	}
	if coalescedCnt.Load() < workers-1 {
		t.Fatalf("expected %d coalesced waiters, got %d", workers-1, coalescedCnt.Load())
	}
}

func TestSharedAssetCachePerHostIsolation(t *testing.T) {
	s1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<Result server="1000"/>`))
	}))
	defer s1.Close()
	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<Result server="2000"/>`))
	}))
	defer s2.Close()

	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	defer c.FlushDiskWrites()
	c.RegisterOrigin(s1.URL)
	c.RegisterOrigin(s2.URL)

	b1, _, _, _, err1 := c.Fetch(context.Background(), AssetKindRequestXML, s1.URL+"/TemplateAllList.xml", "")
	b2, _, _, _, err2 := c.Fetch(context.Background(), AssetKindRequestXML, s2.URL+"/TemplateAllList.xml", "")
	if err1 != nil || err2 != nil {
		t.Fatalf("fetch failed: err1=%v err2=%v", err1, err2)
	}
	if string(b1) != `<Result server="1000"/>` || string(b2) != `<Result server="2000"/>` {
		t.Fatalf("cross-server cache collision! s1=%q s2=%q", string(b1), string(b2))
	}
}

func TestSharedAssetCacheETag304AndInvalidation(t *testing.T) {
	var version atomic.Int32
	version.Store(1)
	var hits200, hits304 atomic.Int64

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := version.Load()
		etag := `"v1"`
		body := []byte("VERSION_1_DATA")
		if v == 2 {
			etag = `"v2"`
			body = []byte("VERSION_2_UPDATED_DATA")
		}
		if r.Header.Get("If-None-Match") == etag {
			hits304.Add(1)
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		hits200.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("ETag", etag)
		_, _ = w.Write(body)
	}))
	defer up.Close()

	now := time.Now()
	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	defer c.FlushDiskWrites()
	c.nowFn = func() time.Time { return now }
	c.RegisterOrigin(up.URL)

	// Loader SWF (DDT_Loading.swf) keeps a short 5-minute TTL so turbo mode picks up game hotfixes quickly!
	loaderTarget := up.URL + "/flash/DDT_Loading.swf?rnd=0.123"
	b1, _, _, cs1, err := c.Fetch(context.Background(), AssetKindFlashSite, loaderTarget, "")
	if err != nil || cs1 != "MISS" || string(b1) != "VERSION_1_DATA" {
		t.Fatalf("initial fetch: cs=%s body=%q err=%v", cs1, string(b1), err)
	}
	now = now.Add(6 * time.Minute)
	b2, _, _, cs2, err := c.Fetch(context.Background(), AssetKindFlashSite, loaderTarget, "")
	if err != nil || cs2 != "REVAL_304" || string(b2) != "VERSION_1_DATA" {
		t.Fatalf("expected REVAL_304 for DDT_Loading.swf past 5m, got cs=%s body=%q err=%v", cs2, string(b2), err)
	}
	if hits200.Load() != 1 || hits304.Load() != 1 {
		t.Fatalf("expected 200=1 304=1, got 200=%d 304=%d", hits200.Load(), hits304.Load())
	}

	// Server updates ETag to v2, advance past 5-minute loader TTL -> expect fresh 200!
	version.Store(2)
	now = now.Add(6 * time.Minute)
	b3, _, _, cs3, err := c.Fetch(context.Background(), AssetKindFlashSite, loaderTarget, "")
	if err != nil || cs3 != "MISS" || string(b3) != "VERSION_2_UPDATED_DATA" {
		t.Fatalf("expected updated v2 MISS, got cs=%s body=%q err=%v", cs3, string(b3), err)
	}

	// Unversioned static Flash asset (e.g. language.txt) stays fresh within 2h TTL and revalidates past 2h!
	staticTarget := up.URL + "/flash/ui/zh_cn/language.txt"
	if _, _, _, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, staticTarget, ""); err != nil || cs != "MISS" {
		t.Fatalf("initial language.txt fetch: cs=%s err=%v", cs, err)
	}
	now = now.Add(90 * time.Minute)
	if _, _, _, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, staticTarget, ""); err != nil || cs != "HIT_MEM" {
		t.Fatalf("expected language.txt HIT_MEM at +90m, got cs=%s err=%v", cs, err)
	}
	now = now.Add(45 * time.Minute)
	if _, _, _, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, staticTarget, ""); err != nil || cs != "REVAL_304" {
		t.Fatalf("expected language.txt REVAL_304 past +2h, got cs=%s err=%v", cs, err)
	}

	// Version-stamped ?lv=854 icon stays fresh for 24h (zero 304 storms across logins),
	// while bumping ?lv=855 immediately produces a distinct cache key!
	icon854 := up.URL + "/image/equip/f/head/face1/icon_1.png?lv=854"
	if _, _, _, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, icon854, ""); err != nil || cs != "MISS" {
		t.Fatalf("initial ?lv=854 fetch: cs=%s err=%v", cs, err)
	}
	now = now.Add(12 * time.Hour)
	if _, _, _, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, icon854, ""); err != nil || cs != "HIT_MEM" {
		t.Fatalf("expected ?lv=854 HIT_MEM at +12h, got cs=%s err=%v", cs, err)
	}
	icon855 := up.URL + "/image/equip/f/head/face1/icon_1.png?lv=855"
	if _, _, _, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, icon855, ""); err != nil || cs != "MISS" {
		t.Fatalf("expected ?lv=855 to miss immediately on version bump, got cs=%s err=%v", cs, err)
	}
	// Advance ?lv=854 past 24h -> revalidates via 304.
	now = now.Add(13 * time.Hour)
	if _, _, _, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, icon854, ""); err != nil || cs != "REVAL_304" {
		t.Fatalf("expected ?lv=854 REVAL_304 past +24h, got cs=%s err=%v", cs, err)
	}
}

func TestSharedAssetCacheSecurityGuards(t *testing.T) {
	// 1. .ashx and credential queries must NEVER be cacheable
	if IsCacheableRequestXML("Login.ashx", nil) {
		t.Fatal("Login.ashx must never be cacheable")
	}
	if IsCacheableRequestXML("ServerList.ashx", nil) {
		t.Fatal("ServerList.ashx must never be cacheable")
	}
	if IsCacheableRequestXML("TemplateAllList.xml", url.Values{"selfid": {"100"}, "key": {"secret"}}) {
		t.Fatal("credentialed XML query must never be cacheable")
	}
	if !IsCacheableRequestXML("TemplateAllList.xml", url.Values{"rnd": {"0.456"}}) {
		t.Fatal("static XML with ?rnd= should be cacheable")
	}

	// 2. Production SSRF guard blocks loopback & private IPs
	cProd := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: false,
	})
	cProd.RegisterOrigin("http://127.0.0.1:8080")
	_, _, st, _, err := cProd.Fetch(context.Background(), AssetKindRequestXML, "http://127.0.0.1:8080/a.xml", "")
	if err == nil || st != http.StatusForbidden {
		t.Fatalf("expected SSRF block on 127.0.0.1, got st=%d err=%v", st, err)
	}

	// 3. HTTP Handler rejects bad token, missing internal auth, and unregistered origin
	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	srv := httptest.NewServer(c.Handler("/asset-cache", "internal-secret"))
	defer srv.Close()

	// Wrong capability token -> 403
	resp, err := http.Get(srv.URL + "/asset-cache/wrongtok/proxy/" + EncodeProxyOrigin("http://example.com") + "/a.swf")
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bad capability token, got resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// Valid capability token but unregistered origin -> 403
	resp, err = http.Get(srv.URL + "/asset-cache/" + c.Token() + "/proxy/" + EncodeProxyOrigin("http://unregistered.example.com") + "/a.swf")
	if err != nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for unregistered origin, got resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// /register without internal auth token -> 401
	regBody, _ := json.Marshal(map[string]any{"origins": []string{"http://example.com"}})
	resp, err = http.Post(srv.URL+"/asset-cache/"+c.Token()+"/register", "application/json", bytes.NewReader(regBody))
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /register, got resp=%v err=%v", resp, err)
	}
	resp.Body.Close()
}

func TestClassicBridgeThreeTierCacheAndAllowlistTap(t *testing.T) {
	var cdnHits, reqHits atomic.Int64
	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cdnHits.Add(1)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("CDN_FILE:" + r.URL.Path))
	}))
	defer cdnSrv.Close()

	reqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqHits.Add(1)
		switch strings.ToLower(r.URL.Path) {
		case "/templatealllist.xml":
			_, _ = w.Write(EncodeDDTZlib([]byte(`<Result value="true"><Item TemplateID="10001" CategoryID="10" Name="加二" Property7="150" Unused1="x" Unused2="y"/></Result>`)))
		case "/shopitemlist.xml":
			_, _ = w.Write(EncodeDDTZlib([]byte(`<Result value="true"><Item ID="1" GoodsID="999"/></Result>`)))
		case "/warriorfamskilllist.xml":
			_, _ = w.Write(EncodeDDTZlib([]byte(`<Result value="true"><Item ID="1" Name="攻击祝福"/></Result>`)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer reqSrv.Close()

	cfgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0"?><root><config>` +
			`<FLASHSITE value="` + cdnSrv.URL + `/flash/"/>` +
			`<BACKUP_FLASHSITE value="` + cdnSrv.URL + `/flash/"/>` +
			`<SITE value="` + cdnSrv.URL + `/"/>` +
			`<REQUEST_PATH value="` + reqSrv.URL + `/"/>` +
			`<POLICY_FILES><file value="` + cdnSrv.URL + `/crossdomain.xml"/></POLICY_FILES>` +
			`</config></root>`))
	}))
	defer cfgSrv.Close()

	cache := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	defer cache.FlushDiskWrites()
	const authTok = "shell-auth-tok"
	shellMux := http.NewServeMux()
	shellMux.Handle("/asset-cache/", cache.Handler("/asset-cache", authTok))
	shellMux.HandleFunc("/crossdomain.xml", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(FlashCrossDomainPolicyXML))
	})
	shellSrv := httptest.NewServer(shellMux)
	defer shellSrv.Close()

	cacheBaseURL := shellSrv.URL + "/asset-cache/" + cache.Token()

	// Start 2 bridges sharing the same shell cache: Bridge 1 = Standard, Bridge 2 = Streamer
	b1, err := StartClassicBridge(BridgeOptions{
		SharedAssetCacheURL:      cacheBaseURL,
		SharedAssetCacheToken:    authTok,
		EnableFlashSiteCache:     true,
		EnableStreamerCatalogTap: false,
	})
	if err != nil {
		t.Fatalf("start bridge 1: %v", err)
	}
	defer b1.Close()

	b2, err := StartClassicBridge(BridgeOptions{
		SharedAssetCacheURL:      cacheBaseURL,
		SharedAssetCacheToken:    authTok,
		EnableFlashSiteCache:     true,
		EnableStreamerCatalogTap: true,
	})
	if err != nil {
		t.Fatalf("start bridge 2: %v", err)
	}
	defer b2.Close()

	evCh1, unsub1 := b1.Subscribe()
	defer unsub1()
	evCh2, unsub2 := b2.Subscribe()
	defer unsub2()

	var ev1, ev2 []StreamEvent
	var mu1, mu2 sync.Mutex
	go func() {
		for e := range evCh1 {
			mu1.Lock()
			ev1 = append(ev1, e)
			mu1.Unlock()
		}
	}()
	go func() {
		for e := range evCh2 {
			mu2.Lock()
			ev2 = append(ev2, e)
			mu2.Unlock()
		}
	}()

	launch := &GameLaunchParams{
		MovieURL: "http://s2000.ddt.7road.net/Loading.swf?config=" + cfgSrv.URL + "/config.xml",
	}
	_, _ = b1.RewriteLaunchParams(launch)
	_, _ = b2.RewriteLaunchParams(launch)

	// Fetch config.xml from b1 -> verify FLASHSITE & SITE rewritten, BACKUP_FLASHSITE preserved,
	// shell /crossdomain.xml injected, and ServerConfig still holds real upstream FlashSite!
	resp, err := http.Get(b1.ConfigURL())
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET config.xml failed: %v", err)
	}
	cfgXMLBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	cfgXML := string(cfgXMLBytes)

	if !strings.Contains(cfgXML, `<BACKUP_FLASHSITE value="`+cdnSrv.URL+`/flash/"/>`) {
		t.Fatalf("BACKUP_FLASHSITE must remain pointing to real CDN! got: %s", cfgXML)
	}
	if !strings.Contains(cfgXML, shellSrv.URL+"/crossdomain.xml") {
		t.Fatalf("shell crossdomain.xml must be injected into POLICY_FILES! got: %s", cfgXML)
	}
	parsedRewritten, err := ParseServerConfigXML(b1.ConfigURL(), cfgXMLBytes)
	if err != nil {
		t.Fatalf("parse rewritten config.xml: %v", err)
	}
	if !strings.HasPrefix(parsedRewritten.FlashSite, cacheBaseURL+"/proxy/") {
		t.Fatalf("expected rewritten FLASHSITE to point to shared cache proxy, got: %s", parsedRewritten.FlashSite)
	}
	if b1.Snapshot().ServerConfig == nil || b1.Snapshot().ServerConfig.FlashSite != cdnSrv.URL+"/flash/" {
		t.Fatalf("bridge Snapshot().ServerConfig.FlashSite must stay real CDN URL, got: %+v", b1.Snapshot().ServerConfig)
	}

	// Fetch rewritten FLASHSITE immutable asset TWICE (once per worker) -> only 1 upstream CDN hit!
	for i := 0; i < 2; i++ {
		r, err := http.Get(parsedRewritten.FlashSite + "ui/china/swf/2_v3_6_2_u81.png?rnd=" + string(rune('1'+i)))
		if err != nil || r.StatusCode != 200 {
			t.Fatalf("proxied FLASHSITE fetch %d failed: %v", i, err)
		}
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if string(body) != "CDN_FILE:/flash/ui/china/swf/2_v3_6_2_u81.png" {
			t.Fatalf("unexpected proxied body: %q", string(body))
		}
		if i == 1 && r.Header.Get("X-DDTHub-Cache") != "HIT_MEM" {
			t.Fatalf("expected HIT_MEM on 2nd worker FLASHSITE fetch, got %q", r.Header.Get("X-DDTHub-Cache"))
		}
	}
	if cdnHits.Load() != 1 {
		t.Fatalf("expected exactly 1 upstream CDN hit across 2 fetches, got %d", cdnHits.Load())
	}

	// Initialize b2 config.xml (served from shared cache too!) and fetch 3 XMLs on both bridges
	rCfg2, _ := http.Get(b2.ConfigURL())
	_, _ = io.ReadAll(rCfg2.Body)
	rCfg2.Body.Close()

	for _, b := range []*ClassicBridge{b1, b2} {
		for _, ep := range []string{"TemplateAllList.xml?rnd=1", "ShopItemList.xml?rnd=2", "WarriorFamSkillList.xml?rnd=3"} {
			r, err := http.Get(b.ListenURL() + "/req/" + ep)
			if err != nil || r.StatusCode != 200 {
				t.Fatalf("GET /req/%s failed: %v", ep, err)
			}
			_, _ = io.ReadAll(r.Body)
			r.Body.Close()
		}
	}
	// Across 2 bridges × 3 XMLs = 6 requests, upstream reqSrv should only see 3 hits!
	if reqHits.Load() != 3 {
		t.Fatalf("expected 3 upstream REQUEST_PATH hits across 2 workers (6 reqs), got %d", reqHits.Load())
	}

	// Wait briefly for async tap goroutine to emit allowlisted events
	time.Sleep(80 * time.Millisecond)

	// Bridge 1 (Standard): MUST receive WarriorFamSkillList, MUST skip ShopItemList & TemplateAllList!
	mu1.Lock()
	var b1GotWarrior, b1GotShop, b1GotTemplate bool
	for _, e := range ev1 {
		if e.Type == EventHTTPData {
			low := strings.ToLower(e.Endpoint)
			if strings.Contains(low, "warriorfamskilllist") {
				b1GotWarrior = true
			}
			if strings.Contains(low, "shopitemlist") {
				b1GotShop = true
			}
			if strings.Contains(low, "templatealllist") {
				b1GotTemplate = true
			}
		}
	}
	mu1.Unlock()
	if !b1GotWarrior || b1GotShop || b1GotTemplate {
		t.Fatalf("Standard allowlist mismatch: warrior=%v shop=%v template=%v", b1GotWarrior, b1GotShop, b1GotTemplate)
	}

	// Bridge 2 (Streamer): MUST receive WarriorFamSkillList + lightweight TemplateAllList (4 attrs only), skip ShopItemList!
	mu2.Lock()
	var b2GotWarrior, b2GotShop bool
	var b2Template *XMLRecordResult
	for _, e := range ev2 {
		if e.Type == EventHTTPData {
			low := strings.ToLower(e.Endpoint)
			if strings.Contains(low, "warriorfamskilllist") {
				b2GotWarrior = true
			}
			if strings.Contains(low, "shopitemlist") {
				b2GotShop = true
			}
			if strings.Contains(low, "templatealllist") {
				b2Template, _ = e.Payload.(*XMLRecordResult)
			}
		}
	}
	mu2.Unlock()
	if !b2GotWarrior || b2GotShop || b2Template == nil || len(b2Template.Items) != 1 {
		t.Fatalf("Streamer allowlist mismatch: warrior=%v shop=%v template=%+v", b2GotWarrior, b2GotShop, b2Template)
	}
	it := b2Template.Items[0]
	if it["TemplateID"] != "10001" || it["CategoryID"] != "10" || it["Name"] != "加二" || it["Property7"] != "150" {
		t.Fatalf("lightweight template parser lost required fields: %+v", it)
	}
	if _, hasUnused := it["Unused1"]; hasUnused {
		t.Fatalf("lightweight template parser should drop unused attributes: %+v", it)
	}

	// Verify HTTPS MovieURL (e.g. qqgame_classic) does NOT rewrite FLASHSITE!
	bHTTPS, err := StartClassicBridge(BridgeOptions{
		SharedAssetCacheURL:   cacheBaseURL,
		SharedAssetCacheToken: authTok,
		EnableFlashSiteCache:  true,
	})
	if err != nil {
		t.Fatalf("start https bridge: %v", err)
	}
	defer bHTTPS.Close()
	_, _ = bHTTPS.RewriteLaunchParams(&GameLaunchParams{
		MovieURL: "https://app1105673153.qqopenapp.com/Loading.swf?config=" + cfgSrv.URL + "/config.xml",
	})
	rH, err := http.Get(bHTTPS.ConfigURL())
	if err != nil || rH.StatusCode != 200 {
		t.Fatalf("GET https bridge config.xml: %v", err)
	}
	hBytes, _ := io.ReadAll(rH.Body)
	rH.Body.Close()
	if strings.Contains(string(hBytes), "/asset-cache/") {
		t.Fatalf("HTTPS MovieURL must NOT rewrite FLASHSITE to http://127.0.0.1! got: %s", string(hBytes))
	}
}
