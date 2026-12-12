package protocol

import (
	"bytes"
	"context"
	"encoding/binary"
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
	// Advance ?lv=854 display image past 24h (within 7d SWR window) -> HIT_STALE immediately + background 304 refresh.
	now = now.Add(13 * time.Hour)
	if _, _, _, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, icon854, ""); err != nil || cs != "HIT_STALE" {
		t.Fatalf("expected ?lv=854 display image HIT_STALE at +25h, got cs=%s err=%v", cs, err)
	}
	c.WaitBackgroundTasks()
	if _, _, _, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, icon854, ""); err != nil || cs != "HIT_MEM" {
		t.Fatalf("expected ?lv=854 HIT_MEM immediately after background SWR 304, got cs=%s err=%v", cs, err)
	}
	// Advance past 24h + 7d SWR window -> must perform synchronous REVAL_304.
	now = now.Add(9 * 24 * time.Hour)
	if _, _, _, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, icon854, ""); err != nil || cs != "REVAL_304" {
		t.Fatalf("expected ?lv=854 sync REVAL_304 past 24h+7d SWR window, got cs=%s err=%v", cs, err)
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

func TestSharedAssetCacheTraceReportAndReset(t *testing.T) {
	payload := bytes.Repeat([]byte("SLOW_UPSTREAM_ASSET_"), 512)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(55 * time.Millisecond)
		w.Header().Set("Content-Type", "application/x-shockwave-flash")
		_, _ = w.Write(payload)
	}))
	defer up.Close()

	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	c.RegisterOrigin(up.URL)
	c.SetTraceEnabled(true)

	u := up.URL + "/image/bomb/bullet/bullet101.swf?rnd=0.98765&lv=1"
	_, _, st1, cs1, err := c.Fetch(context.Background(), AssetKindFlashSite, u, "")
	if err != nil || st1 != 200 || cs1 != "MISS" {
		t.Fatalf("first fetch failed: st=%d cs=%s err=%v", st1, cs1, err)
	}
	_, _, st2, cs2, err := c.Fetch(context.Background(), AssetKindFlashSite, u, "")
	if err != nil || st2 != 200 || cs2 != "HIT_MEM" {
		t.Fatalf("second fetch expected HIT_MEM: st=%d cs=%s err=%v", st2, cs2, err)
	}
	// Auth-bearing URL must bypass cache AND still strip sensitive query params in SlowRequests.
	uAuth := up.URL + "/image/bomb/bullet/bullet102.swf?token=secret123"
	_, _, stAuth, csAuth, err := c.Fetch(context.Background(), AssetKindFlashSite, uAuth, "")
	if err != nil || stAuth != 200 || csAuth != "BYPASS" {
		t.Fatalf("auth fetch expected BYPASS: st=%d cs=%s err=%v", stAuth, csAuth, err)
	}

	// Wait briefly for async disk persistence goroutine to finish.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if c.TraceReport().DiskWritesTotal >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	rep := c.TraceReport()
	if !rep.TraceEnabled {
		t.Fatalf("expected TraceEnabled=true")
	}
	if rep.PeakInFlight < 1 {
		t.Fatalf("expected PeakInFlight >= 1, got %d", rep.PeakInFlight)
	}
	if rep.DiskWritesTotal < 1 {
		t.Fatalf("expected DiskWritesTotal >= 1, got %d", rep.DiskWritesTotal)
	}
	if rep.ByStatus["MISS"].Count != 1 || rep.ByStatus["HIT_MEM"].Count != 1 || rep.ByStatus["BYPASS"].Count != 1 {
		t.Fatalf("unexpected ByStatus counts: %+v", rep.ByStatus)
	}
	if len(rep.SlowRequests) != 2 {
		t.Fatalf("expected 2 slow requests (>=40ms), got %d (%+v)", len(rep.SlowRequests), rep.SlowRequests)
	}
	for _, ev := range rep.SlowRequests {
		if strings.Contains(ev.Path, "secret123") || strings.Contains(ev.Path, "rnd=") {
			t.Fatalf("slow request path leaked query param: %q", ev.Path)
		}
	}

	// ResetTrace clears histograms & slow requests without evicting cached memory objects.
	c.ResetTrace()
	after := c.TraceReport()
	if len(after.ByStatus) != 0 || len(after.SlowRequests) != 0 || len(after.RecentRequests) != 0 {
		t.Fatalf("expected ResetTrace to clear histograms and traces, got %+v", after)
	}
	_, _, st3, cs3, err := c.Fetch(context.Background(), AssetKindFlashSite, u, "")
	if err != nil || st3 != 200 || cs3 != "HIT_MEM" {
		t.Fatalf("expected asset to stay cached in RAM after ResetTrace: st=%d cs=%s err=%v", st3, cs3, err)
	}
}

func TestSharedAssetCacheCharacterTraceKeepsQuickRequests(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("fixture"))
	}))
	defer up.Close()
	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{AllowLoopbackForTest: true})
	c.RegisterOrigin(up.URL)
	c.SetTraceEnabled(true)
	for _, path := range []string{"/image/equip/m/hair/hair1/show.png?lv=123", "/image/panel/background.png?lv=123", "/image/equip/m/hair/hair1/show.png?lv=123"} {
		if _, _, status, _, err := c.Fetch(context.Background(), AssetKindFlashSite, up.URL+path, ""); err != nil || status != 200 {
			t.Fatalf("fetch %s: status=%d err=%v", path, status, err)
		}
	}
	events := c.TraceReport().CharacterRequests
	if len(events) != 2 || events[0].CacheStatus != "MISS" || events[1].CacheStatus != "HIT_MEM" {
		t.Fatalf("unexpected character request timeline: %+v", events)
	}
	for _, ev := range events {
		if ev.StartedMs == 0 || ev.StartedMs > ev.TimestampMs || strings.Contains(ev.Path, "?") {
			t.Fatalf("expected ordered timestamps and a query-free path, got %+v", ev)
		}
	}
	c.ResetTrace()
	c.SetTraceEnabled(false)
	c.SetAssetIncidentTiming(true)
	_, _, _, _, _ = c.Fetch(context.Background(), AssetKindFlashSite, up.URL+"/image/arm/example/icon.png?lv=123", "")
	if after := c.TraceReport().CharacterRequests; len(after) != 0 {
		t.Fatalf("reset or opt-out left character samples: %+v", after)
	}
	now := time.Now()
	if totals := c.AssetIncidentTimings(now.Add(-time.Second), now); totals.Requests != 1 || totals.Misses != 1 {
		t.Fatalf("missing lightweight asset counters: %+v", totals)
	}
	c.SetAssetIncidentTiming(false)
	c.SetAssetIncidentTiming(true)
	if totals := c.AssetIncidentTimings(now.Add(-time.Second), now); totals.Requests != 0 {
		t.Fatalf("opt-out left lightweight asset counters: %+v", totals)
	}
}

func TestSharedAssetCacheClearEpochIsolationAndActiveSessions(t *testing.T) {
	var reqNum atomic.Int32
	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqNum.Add(1)
		w.Header().Set("Content-Type", "image/png")
		if r.URL.Path == "/image/slow.png" && n == 1 {
			close(slowStarted)
			<-releaseSlow
			_, _ = w.Write([]byte("STALE_PRE_CLEAR_BODY"))
			return
		}
		_, _ = w.Write([]byte("FRESH_POST_CLEAR_BODY"))
	}))
	defer up.Close()

	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	defer c.FlushDiskWrites()
	c.RegisterOrigin(up.URL)

	srv := httptest.NewServer(c.Handler("/asset-cache", "tok"))
	defer srv.Close()
	activeProxyBase := srv.URL + "/asset-cache/" + c.Token() + "/proxy/" + EncodeProxyOrigin(up.URL)

	// Start slow pre-Clear fetch (simulating an in-flight download before user clicks Clear).
	slowDone := make(chan []byte, 1)
	go func() {
		b, _, st, _, err := c.Fetch(context.Background(), AssetKindFlashSite, up.URL+"/image/slow.png", "")
		if err != nil || st != 200 {
			slowDone <- nil
			return
		}
		slowDone <- b
	}()
	<-slowStarted

	// Clear cache while slow request is in-flight!
	if _, err := c.Clear(); err != nil {
		t.Fatalf("Clear failed: %v", err)
	}

	// Online sessions using their existing capability token URL MUST continue receiving 200 (zero 403s)
	// AND must NOT coalesce onto the pre-Clear slow request!
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp, err := http.Get(activeProxyBase + "/image/slow.png")
			if err != nil {
				t.Errorf("online session %d request failed: %v", idx, err)
				return
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("online session %d got HTTP %d after Clear (must not break active token)", idx, resp.StatusCode)
				return
			}
			if string(body) != "FRESH_POST_CLEAR_BODY" {
				t.Errorf("online session %d got %q, want FRESH_POST_CLEAR_BODY", idx, string(body))
			}
		}(i)
	}
	wg.Wait()

	// Now let the pre-Clear slow request finish — it MUST NOT overwrite RAM or disk with STALE_PRE_CLEAR_BODY!
	close(releaseSlow)
	preBody := <-slowDone
	if string(preBody) != "STALE_PRE_CLEAR_BODY" {
		t.Fatalf("expected pre-Clear caller to still get its own response, got %q", string(preBody))
	}
	c.FlushDiskWrites()

	// Verify cache still holds FRESH_POST_CLEAR_BODY (both RAM and disk).
	got, _, st, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, up.URL+"/image/slow.png", "")
	if err != nil || st != 200 || cs != "HIT_MEM" || string(got) != "FRESH_POST_CLEAR_BODY" {
		t.Fatalf("stale pre-Clear response polluted RAM cache! st=%d cs=%s body=%q err=%v", st, cs, string(got), err)
	}

	// Verify O(1) Stats() tracks disk files accurately across restarts.
	st1 := c.Stats()
	if st1.DiskEntries != 1 || st1.DiskBytes <= 0 {
		t.Fatalf("expected DiskEntries=1 DiskBytes>0 in O(1) Stats, got %+v", st1)
	}
}

func TestSharedAssetCachePrivacyAndAdmissionGuards(t *testing.T) {
	var seenReferer atomic.Value
	unauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("UNAUTH_HOST"))
	}))
	defer unauthSrv.Close()

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenReferer.Store(r.Header.Get("Referer"))
		switch r.URL.Path {
		case "/flash/private.png":
			w.Header().Set("Cache-Control", "private, max-age=60")
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PRIVATE_IMG"))
		case "/flash/nostore.png":
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("NOSTORE_IMG"))
		case "/flash/varycookie.png":
			w.Header().Set("Vary", "Accept-Encoding, Cookie")
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("VARY_IMG"))
		case "/flash/html200.png":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Login Required</body></html>"))
		case "/flash/html200_wrongct.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("<html><body>WAF block</body></html>"))
		case "/flash/redir_unauth.png":
			http.Redirect(w, r, unauthSrv.URL+"/stolen.png", http.StatusFound)
		default:
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("OK_PNG_BYTES"))
		}
	}))
	defer up.Close()

	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	defer c.FlushDiskWrites()
	c.RegisterOrigin(up.URL)

	// 1. Referer query/path must be stripped to scheme://host/
	_, _, st, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, up.URL+"/flash/ok.png", "https://portal.example.com/game/play?ticket=SECRET_TOK&uid=42#frag")
	if err != nil || st != 200 || cs != "MISS" {
		t.Fatalf("ok.png fetch failed: st=%d cs=%s err=%v", st, cs, err)
	}
	gotRef, _ := seenReferer.Load().(string)
	if gotRef != "https://portal.example.com/" {
		t.Fatalf("expected sanitized origin-only Referer, got %q", gotRef)
	}

	// 2. Private, no-store, Vary: Cookie, and HTML-200 error pages must return PASS and never populate cache
	for _, p := range []string{"/flash/private.png", "/flash/nostore.png", "/flash/varycookie.png", "/flash/html200.png", "/flash/html200_wrongct.png"} {
		_, _, stP, csP, errP := c.Fetch(context.Background(), AssetKindFlashSite, up.URL+p, "")
		if errP != nil || stP != 200 || csP != "PASS" {
			t.Fatalf("%s expected PASS (non-shareable), got st=%d cs=%s err=%v", p, stP, csP, errP)
		}
	}
	c.FlushDiskWrites()
	if stStats := c.Stats(); stStats.MemEntries != 1 || stStats.DiskEntries != 1 {
		t.Fatalf("only ok.png should be cached; got MemEntries=%d DiskEntries=%d", stStats.MemEntries, stStats.DiskEntries)
	}

	// 3. Cross-origin redirect to unregistered origin must be blocked
	if _, _, _, _, errR := c.Fetch(context.Background(), AssetKindFlashSite, up.URL+"/flash/redir_unauth.png", ""); errR == nil {
		t.Fatalf("expected cross-origin redirect to unregistered origin to be blocked")
	}

	// 4. HTTPS -> HTTP downgrade redirect must be blocked
	httpsUp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, up.URL+"/flash/ok.png", http.StatusFound)
	}))
	defer httpsUp.Close()
	cTLS := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	cTLS.httpClient.Transport.(*http.Transport).TLSClientConfig = httpsUp.Client().Transport.(*http.Transport).TLSClientConfig
	cTLS.RegisterOrigin(httpsUp.URL)
	cTLS.RegisterOrigin(up.URL)
	if _, _, _, _, errD := cTLS.Fetch(context.Background(), AssetKindFlashSite, httpsUp.URL+"/flash/down.png", ""); errD == nil {
		t.Fatalf("expected HTTPS -> HTTP downgrade redirect to be blocked")
	}
}

func TestSharedAssetCacheConservativeSWRAndQueueCaps(t *testing.T) {
	var bodyVer atomic.Int32
	bodyVer.Store(1)
	var failMode atomic.Bool
	var upstreamHits atomic.Int64
	slowStarted := make(chan struct{})
	releaseSlow := make(chan struct{})
	var blockNextSWR atomic.Bool

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "oversized_icon.png") {
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(bytes.Repeat([]byte("P"), 140<<10))
			return
		}
		upstreamHits.Add(1)
		if blockNextSWR.CompareAndSwap(true, false) {
			close(slowStarted)
			<-releaseSlow
		}
		if failMode.Load() {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		v := bodyVer.Load()
		etag := `"v1"`
		payload := []byte("IMG_V1_BYTES")
		if v == 2 {
			etag = `"v2"`
			payload = []byte("IMG_V2_UPDATED_BYTES")
		}
		if r.Header.Get("If-None-Match") == etag {
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("ETag", etag)
		_, _ = w.Write(payload)
	}))
	defer up.Close()

	var nowMu sync.Mutex
	now := time.Now()
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	dir := t.TempDir()
	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              dir,
		AllowLoopbackForTest: true,
	})
	defer func() {
		c.WaitBackgroundTasks()
		c.FlushDiskWrites()
	}()
	c.nowFn = getNow
	c.RegisterOrigin(up.URL)

	// 1. Non-display assets (SWF under /image/ or /flash/, manifests, text) must NEVER use SWR.
	nonSWR := []string{
		up.URL + "/image/bomb/bullet/bullet121.swf?lv=854",
		up.URL + "/flash/ui/zh_cn/foo.swf?lv=854",
		up.URL + "/flash/partical.xml",
	}
	for _, u := range nonSWR {
		if _, _, st, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, u, ""); err != nil || st != 200 || cs != "MISS" {
			t.Fatalf("seed %s failed: st=%d cs=%s err=%v", u, st, cs, err)
		}
	}
	advance(25 * time.Hour)
	for _, u := range nonSWR {
		if _, _, st, cs, err := c.Fetch(context.Background(), AssetKindFlashSite, u, ""); err != nil || st != 200 || cs != "REVAL_304" {
			t.Fatalf("non-display asset %s must synchronously REVAL_304 (no SWR), got st=%d cs=%s err=%v", u, st, cs, err)
		}
	}

	// 2. Display image /image/.../*.png?lv=854 triggers HIT_STALE + background 200 update from RAM and cold disk.
	iconURL := up.URL + "/image/goods/10001/icon.png?lv=854"
	b1, _, _, cs1, err := c.Fetch(context.Background(), AssetKindFlashSite, iconURL, "")
	if err != nil || cs1 != "MISS" || string(b1) != "IMG_V1_BYTES" {
		t.Fatalf("seed icon failed: cs=%s body=%q err=%v", cs1, string(b1), err)
	}
	c.FlushDiskWrites()

	// Evict RAM only to test cold-disk SWR path!
	c.memMu.Lock()
	c.memList = c.memList.Init()
	clear(c.memMap)
	c.memBytes = 0
	c.memMu.Unlock()

	bodyVer.Store(2)
	advance(26 * time.Hour)
	b2, _, _, cs2, err := c.Fetch(context.Background(), AssetKindFlashSite, iconURL, "")
	if err != nil || cs2 != "HIT_STALE" || string(b2) != "IMG_V1_BYTES" {
		t.Fatalf("cold-disk display image inside 7d SWR window expected HIT_STALE with v1 bytes, got cs=%s body=%q err=%v", cs2, string(b2), err)
	}
	c.WaitBackgroundTasks()
	c.FlushDiskWrites()

	// Next read must serve updated v2 from RAM!
	b3, _, _, cs3, err := c.Fetch(context.Background(), AssetKindFlashSite, iconURL, "")
	if err != nil || cs3 != "HIT_MEM" || string(b3) != "IMG_V2_UPDATED_BYTES" {
		t.Fatalf("expected HIT_MEM with background-refreshed v2 body, got cs=%s body=%q err=%v", cs3, string(b3), err)
	}
	if st := c.Stats(); st.StaleHits < 1 || st.SWRRevalidations < 1 {
		t.Fatalf("expected StaleHits>=1 and SWRRevalidations>=1, got %+v", st)
	}

	// 3. Error backoff: 1m -> 5m -> 15m prevents hammering broken upstream on repeated stale reads.
	failMode.Store(true)
	advance(26 * time.Hour)
	hitsBefore := upstreamHits.Load()
	_, _, _, csErr1, _ := c.Fetch(context.Background(), AssetKindFlashSite, iconURL, "")
	if csErr1 != "HIT_STALE" {
		t.Fatalf("expected HIT_STALE on 1st failing SWR trigger, got %s", csErr1)
	}
	c.WaitBackgroundTasks()
	if upstreamHits.Load() != hitsBefore+1 {
		t.Fatalf("expected 1 failing SWR upstream attempt, got delta=%d", upstreamHits.Load()-hitsBefore)
	}
	// 30s later (< 1m backoff) -> HIT_STALE served without hitting upstream again!
	advance(30 * time.Second)
	_, _, _, _, _ = c.Fetch(context.Background(), AssetKindFlashSite, iconURL, "")
	c.WaitBackgroundTasks()
	if upstreamHits.Load() != hitsBefore+1 {
		t.Fatalf("SWR 1m backoff violated! upstream delta=%d", upstreamHits.Load()-hitsBefore)
	}
	// +1m (past 1m backoff) -> 2nd attempt fails, triggering 5m backoff.
	advance(1 * time.Minute)
	_, _, _, _, _ = c.Fetch(context.Background(), AssetKindFlashSite, iconURL, "")
	c.WaitBackgroundTasks()
	if upstreamHits.Load() != hitsBefore+2 {
		t.Fatalf("expected 2nd SWR retry after 1m backoff, delta=%d", upstreamHits.Load()-hitsBefore)
	}
	// +3m (< 5m backoff) -> still suppressed!
	advance(3 * time.Minute)
	_, _, _, _, _ = c.Fetch(context.Background(), AssetKindFlashSite, iconURL, "")
	c.WaitBackgroundTasks()
	if upstreamHits.Load() != hitsBefore+2 {
		t.Fatalf("SWR 5m backoff violated! delta=%d", upstreamHits.Load()-hitsBefore)
	}
	failMode.Store(false)

	// 4. SWR epoch isolation on Clear(): slow in-flight SWR must NEVER repopulate cache after Clear().
	advance(20 * time.Minute) // past backoff
	blockNextSWR.Store(true)
	_, _, _, csSlow, _ := c.Fetch(context.Background(), AssetKindFlashSite, iconURL, "")
	if csSlow != "HIT_STALE" {
		t.Fatalf("expected HIT_STALE to launch slow SWR, got %s", csSlow)
	}
	<-slowStarted
	if _, err := c.Clear(); err != nil {
		t.Fatalf("Clear during in-flight SWR failed: %v", err)
	}
	close(releaseSlow)
	c.WaitBackgroundTasks()
	c.FlushDiskWrites()
	if st := c.Stats(); st.MemEntries != 0 || st.DiskEntries != 0 {
		t.Fatalf("pre-Clear in-flight SWR polluted cache after Clear! stats=%+v", st)
	}

	// 5. /proxy/ HTTP Cache-Control policy: all proxied responses return no-store (verified faster
	// than immutable WinINet INetCache writes on fresh random ports and guarantees instant Clear()).
	srv := httptest.NewServer(c.Handler("/asset-cache", "tok"))
	defer srv.Close()
	proxyBase := srv.URL + "/asset-cache/" + c.Token() + "/proxy/" + EncodeProxyOrigin(up.URL)

	checkCC := func(relPath, wantCC string) {
		t.Helper()
		resp, err := http.Get(proxyBase + relPath)
		if err != nil {
			t.Fatalf("GET %s failed: %v", relPath, err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if got := resp.Header.Get("Cache-Control"); got != wantCC {
			t.Fatalf("Cache-Control for %s = %q, want %q", relPath, got, wantCC)
		}
	}
	checkCC("/flash/ui/zh_cn/swf/2_v3_6_2_u81.png", "no-store")
	checkCC("/flash/resourceUpFile.xml", "no-store")
	checkCC("/flash/DDT_Loading.swf", "no-store")
	checkCC("/flash/ui/zh_cn/language.txt", "no-store")
	checkCC("/image/goods/10001/icon.png", "no-store")
	checkCC("/image/goods/10001/oversized_icon.png?lv=854", "no-store")
	checkCC("/image/goods/10001/icon.png?lv=854", "no-store")
	checkCC("/image/equip/wing/wing026/wings.swf?lv=854", "no-store")

	// 6. Disk write queue byte/entry caps evict oldest pending items and expose DiskWriteDropped telemetry.
	cCap := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	cCap.maxPendingDiskWrites = 3
	cCap.maxPendingDiskWriteBytes = 2500
	// Pin diskWriteActive=true so drainDiskWrites doesn't consume while we verify queue caps deterministically.
	cCap.diskWriteMu.Lock()
	cCap.diskWriteActive = true
	cCap.diskWriteMu.Unlock()

	for i := 0; i < 4; i++ {
		cCap.enqueueDiskWrite(&assetCacheEntry{
			Key:  "k" + string(rune('0'+i)),
			Body: bytes.Repeat([]byte{'a'}, 1000),
		}, cCap.cacheEpoch.Load())
	}
	// 4 x 1000B with 2500B cap => at most 2 items fit in queue (2000B <= 2500B), so 2 older items dropped!
	tr := cCap.TraceReport()
	if tr.DiskQueueLen != 2 || tr.DiskQueueBytes != 2000 || tr.DiskWriteDropped != 2 {
		t.Fatalf("unexpected queue cap telemetry: len=%d bytes=%d dropped=%d (want len=2 bytes=2000 dropped=2)",
			tr.DiskQueueLen, tr.DiskQueueBytes, tr.DiskWriteDropped)
	}
	// Release simulated worker cleanly.
	cCap.diskWriteMu.Lock()
	cCap.diskWriteActive = false
	cCap.diskWriteOrder = nil
	clear(cCap.diskWriteMap)
	cCap.diskWriteBytes = 0
	cCap.diskWriteCond.Broadcast()
	cCap.diskWriteMu.Unlock()
}

func TestSharedAssetCacheWarmDisplayImagesFromDisk(t *testing.T) {
	iconPayload := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 1, 2, 3, 4}
	swfPayload := []byte("CWS\x0a\x10\x00\x00\x00dummy-swf-body")
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/image/goods/10001/icon.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(iconPayload)
		case "/flash/ui/zh_cn/swf/bagandinfo_v3_6_2_u60.swf":
			w.Header().Set("Content-Type", "application/x-shockwave-flash")
			_, _ = w.Write(swfPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	dir := t.TempDir()
	c1 := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              dir,
		AllowLoopbackForTest: true,
	})
	c1.RegisterOrigin(up.URL)
	iconURL := up.URL + "/image/goods/10001/icon.png?lv=362"
	swfURL := up.URL + "/flash/ui/zh_cn/swf/bagandinfo_v3_6_2_u60.swf"
	if _, _, st, _, err := c1.Fetch(context.Background(), AssetKindFlashSite, iconURL, ""); err != nil || st != 200 {
		t.Fatalf("seed icon failed: st=%d err=%v", st, err)
	}
	if _, _, st, _, err := c1.Fetch(context.Background(), AssetKindFlashSite, swfURL, ""); err != nil || st != 200 {
		t.Fatalf("seed swf failed: st=%d err=%v", st, err)
	}
	c1.FlushDiskWrites()

	// Cold instance over the same DiskDir: WarmDisplayImagesFromDisk should promote ONLY /image/*.png.
	c2 := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              dir,
		AllowLoopbackForTest: true,
	})
	c2.RegisterOrigin(up.URL)
	warmed := c2.WarmDisplayImagesFromDisk(8<<20, 1500)
	if warmed != 1 {
		t.Fatalf("expected WarmDisplayImagesFromDisk to warm 1 icon, got %d", warmed)
	}
	gotIcon, _, st, cs, err := c2.Fetch(context.Background(), AssetKindFlashSite, iconURL, "")
	if err != nil || st != 200 || cs != "HIT_MEM" || !bytes.Equal(gotIcon, iconPayload) {
		t.Fatalf("expected warmed icon HIT_MEM, got st=%d cs=%s err=%v", st, cs, err)
	}
	gotSWF, _, st, cs, err := c2.Fetch(context.Background(), AssetKindFlashSite, swfURL, "")
	if err != nil || st != 200 || cs != "HIT_DISK" || !bytes.Equal(gotSWF, swfPayload) {
		t.Fatalf("expected non-image SWF to remain HIT_DISK, got st=%d cs=%s err=%v", st, cs, err)
	}
}

func TestSharedAssetCachePackDisplayIconsAndBridgeEndpoint(t *testing.T) {
	iconA := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 'I', 'C', 'O', 'N', 'A'}
	spriteB := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 'G', 'A', 'M', 'E', 'B'}
	bigImg := bytes.Repeat([]byte("X"), 70<<10) // >64 KiB -> must be skipped
	swfImg := []byte("CWS\x0a\x10\x00\x00\x00bullet-swf")

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/image/goods/10001/icon.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(iconA)
		case "/image/equip/m/hair/hair1/game.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(spriteB)
		case "/image/goods/big/icon.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(bigImg)
		case "/image/bomb/bullet/bullet1.swf":
			w.Header().Set("Content-Type", "application/x-shockwave-flash")
			_, _ = w.Write(swfImg)
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	dir := t.TempDir()
	c1 := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              dir,
		AllowLoopbackForTest: true,
	})
	c1.RegisterOrigin(up.URL)
	for _, p := range []string{
		"/image/equip/m/hair/hair1/game.png?lv=362",
		"/image/goods/10001/icon.png?lv=854",
		"/image/goods/big/icon.png?lv=854",
		"/image/bomb/bullet/bullet1.swf?lv=854",
	} {
		if _, _, st, _, err := c1.Fetch(context.Background(), AssetKindFlashSite, up.URL+p, ""); err != nil || st != 200 {
			t.Fatalf("seed %s failed: st=%d err=%v", p, st, err)
		}
	}
	c1.FlushDiskWrites()

	// Cold instance over the same DiskDir: PackDisplayIcons should auto-warm from disk,
	// prioritize icon* ahead of game.png, skip >64 KiB and .swf, and stream cleanly via ClassicBridge.
	c2 := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              dir,
		AllowLoopbackForTest: true,
	})
	const tok = "pack-tok"
	cacheSrv := httptest.NewServer(c2.Handler("/asset-cache", tok))
	defer cacheSrv.Close()

	bridge, err := StartClassicBridge(BridgeOptions{
		SharedAssetCacheURL:   cacheSrv.URL + "/asset-cache/" + c2.Token(),
		SharedAssetCacheToken: tok,
		EnableFlashSiteCache:  true,
		EnableMovieProxy:      true,
	})
	if err != nil {
		t.Fatalf("StartClassicBridge: %v", err)
	}
	defer bridge.Close()

	resp, err := http.Get(bridge.ListenURL() + "/__ddthub_icon_pack")
	if err != nil {
		t.Fatalf("GET /__ddthub_icon_pack: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-DDTHub-Icons") != "2" {
		t.Fatalf("unexpected /__ddthub_icon_pack response: status=%d icons=%q len=%d",
			resp.StatusCode, resp.Header.Get("X-DDTHub-Icons"), len(body))
	}

	// Decode binary stream: [u16 BE keyLen][key][u32 BE bodyLen][body]
	var keys []string
	got := make(map[string][]byte)
	pos := 0
	for pos < len(body) {
		if pos+2 > len(body) {
			t.Fatalf("truncated key length at %d", pos)
		}
		kLen := int(binary.BigEndian.Uint16(body[pos : pos+2]))
		pos += 2
		if pos+kLen+4 > len(body) {
			t.Fatalf("truncated key/data header at %d", pos)
		}
		k := string(body[pos : pos+kLen])
		pos += kLen
		dLen := int(binary.BigEndian.Uint32(body[pos : pos+4]))
		pos += 4
		if pos+dLen > len(body) {
			t.Fatalf("truncated data body at %d", pos)
		}
		keys = append(keys, k)
		got[k] = append([]byte(nil), body[pos:pos+dLen]...)
		pos += dLen
	}
	if len(keys) != 2 {
		t.Fatalf("expected 2 packed images, got %d (%v)", len(keys), keys)
	}
	if keys[0] != "/image/goods/10001/icon.png" {
		t.Fatalf("expected icon* path prioritized first, got order %v", keys)
	}
	if !bytes.Equal(got["/image/goods/10001/icon.png"], iconA) || !bytes.Equal(got["/image/equip/m/hair/hair1/game.png"], spriteB) {
		t.Fatalf("packed payload mismatch: %+v", got)
	}
}

func TestIncidentSlowAssetSignals(t *testing.T) {
	for _, elapsed := range []time.Duration{500 * time.Millisecond, 80 * time.Millisecond} {
		now := time.Now().Truncate(time.Second)
		ch := make(chan time.Time, 8)
		h := assetIncidentHistory{onSlow: func(end time.Time) { ch <- end }}
		n := 1
		if elapsed < 500*time.Millisecond {
			n = 5
		}
		for i := 0; i < n-1; i++ {
			h.add(now, now.Add(-elapsed), "MISS", 200)
		}
		if !h.lastSignal.IsZero() {
			t.Fatal("early signal")
		}
		h.add(now, now.Add(-elapsed), "MISS", 200)
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Fatal("missing signal")
		}
		h.add(now.Add(time.Second), now, "MISS", 200)
		if h.lastSignal != now {
			t.Fatal("cooldown ignored")
		}
	}
}
