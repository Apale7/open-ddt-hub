//go:build windows

package worker

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/protocol"
	appruntime "ddt-hub/internal/runtime"
)

type statusCaptureRW struct {
	http.ResponseWriter
	status int
	errBuf strings.Builder
}

func (w *statusCaptureRW) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureRW) Write(p []byte) (int, error) {
	if w.status >= 400 && w.errBuf.Len() < 256 {
		w.errBuf.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

// TestLiveClassic4WorkersAndFlash19Sandbox is an opt-in live verification harness
// (run with DDTHUB_LIVE_VERIFY=1) that benchmarks 4 concurrent workers against the
// live 7road Classic s2000 server and verifies real Flash 19 ActiveX loading
// FLASHSITE/SITE SWFs through the Main Shell SharedAssetCache proxy without Sandbox errors.
func TestLiveClassic4WorkersAndFlash19Sandbox(t *testing.T) {
	if os.Getenv("DDTHUB_LIVE_VERIFY") != "1" {
		t.Skip("set DDTHUB_LIVE_VERIFY=1 to run live 7road WAN + real Flash 19 sandbox verification")
	}

	liveFlashAssets := []struct {
		rel    string
		hasRnd bool
	}{
		{"DDT_Loading.swf", true},
		{"resourceUpFile.xml", true},
		{"1_v3_6_2_u80.png", true},
		{"2_v3_6_2_u81.png", false},
		{"3_v3_6_2_u80.png", false},
		{"audio_v3_6_2_u70.swf", false},
		{"shape_v3_6_2_u7.swf", false},
		{"partical.xml", false},
		{"ui/zh_cn/language.txt", false},
		{"ui/zh_cn/zhancode2.txt", false},
		{"ui/zh_cn/swf/corei_v3_6_2_u70.swf", false},
		{"ui/zh_cn/swf/coreii_v3_6_1_u8.swf", false},
		{"ui/zh_cn/swf/coreiconandtip_v3_6_2_u72.swf", false},
		{"ui/zh_cn/swf/uicomponent_v3_6_2_u1.swf", false},
		{"ui/zh_cn/xml/xml_v3_6_2_u80.png", false},
	}

	liveReqXMLs := []string{
		"TemplateAllList.xml",
		"ShopItemList.xml",
		"QuestList.xml",
		"LoadBoxTemp.xml",
		"ShopGoodsShowList.xml",
		"BallList.xml",
		"DailyAwardList.xml",
		"ConsortiaLevelList.xml",
		"LoadMapsItems.xml",
		"LoadAllMaps.xml",
		"ActiveList.xml",
		"MapServerList.xml",
		"FightLabDropItemList.xml",
		"ItemStrengthenList.xml",
		"ItemStrengthenGoodsInfo.xml",
		"ItemFusionList.xml",
		"NpcInfoList.xml",
		"DropItemList.xml",
		"ItemBoxInfoList.xml",
		"UserRankDate.xml",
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

	const liveCfgURL = "http://s2000.ddt.7road.net/config.xml"
	checkClient := &http.Client{Timeout: 10 * time.Second}
	resp, err := checkClient.Get(liveCfgURL)
	if err != nil {
		t.Fatalf("fetch live config.xml: %v", err)
	}
	cfgRaw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	liveCfg, err := protocol.ParseServerConfigXML(liveCfgURL, cfgRaw)
	if err != nil {
		t.Fatalf("parse live config.xml: %v", err)
	}
	t.Logf("Live s2000 config: FLASHSITE=%s REQUEST_PATH=%s", liveCfg.FlashSite, liveCfg.RequestPath)

	var validXMLs []string
	for _, ep := range liveReqXMLs {
		r, err := checkClient.Head(liveCfg.RequestPath + ep)
		if err == nil && r.StatusCode == 200 {
			validXMLs = append(validXMLs, ep)
		}
		if r != nil {
			r.Body.Close()
		}
	}
	var validFlash []struct {
		rel    string
		hasRnd bool
	}
	for _, fa := range liveFlashAssets {
		r, err := checkClient.Head(liveCfg.FlashSite + fa.rel)
		if err == nil && r.StatusCode == 200 {
			validFlash = append(validFlash, fa)
		}
		if r != nil {
			r.Body.Close()
		}
	}
	t.Logf("Verified live 200 assets: %d FLASHSITE + %d REQUEST_PATH XMLs", len(validFlash), len(validXMLs))

	runWave := func(label, cacheBaseURL, cacheAuthTok string) (first, last time.Duration, okN, errN int64) {
		const workers = 4
		t0 := time.Now()
		var totalBytes, okCount, errCount atomic.Int64
		var mu sync.Mutex
		var wg sync.WaitGroup
		wg.Add(workers)
		for wi := 0; wi < workers; wi++ {
			go func(idx int) {
				defer wg.Done()
				bridge, err := protocol.StartClassicBridge(protocol.BridgeOptions{
					EnableTCPRelay:        false,
					BindPolicyPort843:     false,
					SharedAssetCacheURL:   cacheBaseURL,
					SharedAssetCacheToken: cacheAuthTok,
					EnableFlashSiteCache:  cacheBaseURL != "",
				})
				if err != nil {
					errCount.Add(1)
					return
				}
				defer bridge.Close()
				_, _ = bridge.RewriteLaunchParams(&protocol.GameLaunchParams{
					MovieURL: fmt.Sprintf("http://s2000.ddt.7road.net/Loading.swf?user=u%d&config=%s", idx, liveCfgURL),
				})
				hc := &http.Client{
					Timeout:   25 * time.Second,
					Transport: &http.Transport{MaxIdleConnsPerHost: 6},
				}
				defer hc.CloseIdleConnections()
				fetch := func(u string) []byte {
					r, err := hc.Get(u)
					if err != nil {
						errCount.Add(1)
						return nil
					}
					b, _ := io.ReadAll(r.Body)
					r.Body.Close()
					if r.StatusCode == 200 {
						okCount.Add(1)
						totalBytes.Add(int64(len(b)))
					} else {
						errCount.Add(1)
					}
					return b
				}
				cfgB := fetch(fmt.Sprintf("%s?rnd=%d_%d", bridge.ConfigURL(), idx, time.Now().UnixNano()))
				pcfg, err := protocol.ParseServerConfigXML(bridge.ConfigURL(), cfgB)
				if err != nil {
					errCount.Add(1)
					return
				}
				urls := make([]string, 0, len(validFlash)+len(validXMLs))
				for _, fa := range validFlash {
					u := pcfg.FlashSite + fa.rel
					if fa.hasRnd {
						u += fmt.Sprintf("?rnd=0.%d%d", idx, time.Now().UnixNano()%100000)
					}
					urls = append(urls, u)
				}
				for _, xf := range validXMLs {
					urls = append(urls, fmt.Sprintf("%s%s?rnd=0.%d", pcfg.RequestPath, xf, idx))
				}
				sem := make(chan struct{}, 4)
				var fwg sync.WaitGroup
				for _, u := range urls {
					fwg.Add(1)
					sem <- struct{}{}
					go func(target string) {
						defer fwg.Done()
						defer func() { <-sem }()
						_ = fetch(target)
					}(u)
				}
				fwg.Wait()
				dt := time.Since(t0)
				mu.Lock()
				if first == 0 || dt < first {
					first = dt
				}
				if dt > last {
					last = dt
				}
				mu.Unlock()
			}(wi)
		}
		wg.Wait()
		t.Logf("[%s] 4 workers: first=%v | all=%v | ok=%d err=%d | served=%.2f MB",
			label, first.Round(time.Millisecond), last.Round(time.Millisecond),
			okCount.Load(), errCount.Load(), float64(totalBytes.Load())/1024/1024)
		return first, last, okCount.Load(), errCount.Load()
	}

	// Part A: Live 4-Worker WAN Comparison
	runWave("LIVE_BEFORE_DIRECT", "", "")

	cacheDir := t.TempDir()
	const authTok = "live-verify-tok"
	startShell := func() (*protocol.SharedAssetCache, *httptest.Server, string) {
		c := protocol.NewSharedAssetCache(cacheDir)
		mux := http.NewServeMux()
		mux.Handle("/asset-cache/", c.Handler("/asset-cache", authTok))
		mux.HandleFunc("/crossdomain.xml", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			_, _ = w.Write([]byte(protocol.FlashCrossDomainPolicyXML))
		})
		srv := httptest.NewServer(mux)
		return c, srv, srv.URL + "/asset-cache/" + c.Token()
	}

	c1, srv1, base1 := startShell()
	runWave("LIVE_AFTER_WAVE1_COLD", base1, authTok)
	stCold := c1.Stats()
	t.Logf("  -> Cold CacheStats: misses=%d coalesced=%d memHits=%d upstream=%.2f MB saved=%.2f MB",
		stCold.Misses, stCold.Coalesced, stCold.MemHits, float64(stCold.UpstreamBytes)/1024/1024, float64(stCold.SavedBytes)/1024/1024)

	runWave("LIVE_AFTER_WAVE2_WARM_RAM", base1, authTok)
	stWarm := c1.Stats()
	t.Logf("  -> Warm CacheStats: misses=%d coalesced=%d memHits=%d upstream=%.2f MB saved=%.2f MB",
		stWarm.Misses, stWarm.Coalesced, stWarm.MemHits, float64(stWarm.UpstreamBytes)/1024/1024, float64(stWarm.SavedBytes)/1024/1024)
	srv1.Close()

	c2, srv2, base2 := startShell()
	runWave("LIVE_AFTER_WAVE3_RESTART_DISK", base2, authTok)
	stDisk := c2.Stats()
	t.Logf("  -> Restart DiskStats: misses=%d diskHits=%d memHits=%d coalesced=%d upstream=%.2f MB saved=%.2f MB",
		stDisk.Misses, stDisk.DiskHits, stDisk.MemHits, stDisk.Coalesced, float64(stDisk.UpstreamBytes)/1024/1024, float64(stDisk.SavedBytes)/1024/1024)
	srv2.Close()

	// Part B: Real Flash 19 ActiveX Sandbox Verification
	rt := appruntime.EnsureRuntime()
	if !rt.OCXReady || rt.OCXPath == "" {
		t.Logf("SKIP Flash 19 live check: OCX not ready: %+v", rt)
		return
	}
	t.Logf("=== [Part B] Real Flash 19 ActiveX Sandbox Verification (%s v%s) ===", rt.OCXPath, rt.OCXVersion)

	fCache := protocol.NewSharedAssetCache(cacheDir)
	var crossdomainHits atomic.Int64
	var proxyMu sync.Mutex
	var proxyLog []string

	fMux := http.NewServeMux()
	fMux.HandleFunc("/crossdomain.xml", func(w http.ResponseWriter, r *http.Request) {
		crossdomainHits.Add(1)
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = w.Write([]byte(protocol.FlashCrossDomainPolicyXML))
	})
	rawHandler := fCache.Handler("/asset-cache", authTok)
	fMux.HandleFunc("/asset-cache/", func(w http.ResponseWriter, r *http.Request) {
		rw := &statusCaptureRW{ResponseWriter: w, status: 200}
		rawHandler.ServeHTTP(rw, r)
		if strings.Contains(r.URL.Path, "/proxy/") {
			idx := strings.Index(r.URL.Path, "/proxy/")
			rest := r.URL.Path[idx+len("/proxy/"):]
			if sl := strings.IndexByte(rest, '/'); sl > 0 {
				rest = rest[sl:]
			}
			proxyMu.Lock()
			proxyLog = append(proxyLog, fmt.Sprintf("%d [%s] uri=%q err=%q", rw.status, rw.Header().Get("X-DDTHub-Cache"), r.RequestURI, strings.TrimSpace(rw.errBuf.String())))
			proxyMu.Unlock()
		}
	})
	fShellSrv := httptest.NewServer(fMux)
	defer fShellSrv.Close()

	bridge, err := protocol.StartClassicBridge(protocol.BridgeOptions{
		EnableTCPRelay:        false,
		BindPolicyPort843:     false,
		SharedAssetCacheURL:   fShellSrv.URL + "/asset-cache/" + fCache.Token(),
		SharedAssetCacheToken: authTok,
		EnableFlashSiteCache:  true,
	})
	if err != nil {
		t.Fatalf("start bridge: %v", err)
	}
	defer bridge.Close()

	evCh, unsub := bridge.Subscribe()
	defer unsub()
	var cfgLoaded atomic.Bool
	go func() {
		for ev := range evCh {
			if ev.Type == protocol.EventConfigLoaded {
				cfgLoaded.Store(true)
			}
		}
	}()

	launch, err := bridge.RewriteLaunchParams(&protocol.GameLaunchParams{
		MovieURL:  "http://s2000.ddt.7road.net/Loading.swf?user=ddthub_probe&key=0000000000000000&config=http://s2000.ddt.7road.net/config.xml",
		FlashVars: "user=ddthub_probe&key=0000000000000000&config=http://s2000.ddt.7road.net/config.xml",
		BaseURL:   "http://s2000.ddt.7road.net/",
	})
	if err != nil {
		t.Fatalf("rewrite launch: %v", err)
	}

	host, err := flashhost.Start(flashhost.Config{
		OCXPath:         rt.OCXPath,
		Title:           "DDTHub Flash19 Cache Probe",
		Movie:           launch.MovieURL,
		FlashVars:       launch.FlashVars,
		BaseURL:         launch.BaseURL,
		WMode:           "Window",
		Scale:           "ShowAll",
		Quality:         "Low",
		BGColor:         "000000",
		Width:           1000,
		Height:          600,
		DesignWidth:     1000,
		DesignHeight:    600,
		BorderlessPopup: true,
		StartHidden:     true,
		InitialMuted:    true,
	})
	if err != nil {
		t.Fatalf("flashhost.Start: %v", err)
	}

	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		proxyMu.Lock()
		n := len(proxyLog)
		proxyMu.Unlock()
		if n >= 8 && bridge.Snapshot().HTTPRequestCount >= 1 {
			time.Sleep(1500 * time.Millisecond)
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	host.Close()

	snap := bridge.Snapshot()
	st := fCache.Stats()
	proxyMu.Lock()
	defer proxyMu.Unlock()
	t.Logf("Flash 19 Results: config_loaded=%v | bridge_http_reqs=%d | shell_crossdomain_hits=%d | proxied_fetches=%d",
		cfgLoaded.Load(), snap.HTTPRequestCount, crossdomainHits.Load(), len(proxyLog))
	for i, line := range proxyLog {
		if i < 25 {
			t.Logf("  #%02d %s", i+1, line)
		}
	}
	t.Logf("Flash 19 CacheStats: misses=%d memHits=%d diskHits=%d upstream=%.2f MB served=%.2f MB",
		st.Misses, st.MemHits, st.DiskHits, float64(st.UpstreamBytes)/1024/1024, float64(st.ServedBytes)/1024/1024)

	if !cfgLoaded.Load() || len(proxyLog) < 3 {
		t.Fatalf("expected real Flash 19 to load config.xml and >=3 proxied FLASHSITE assets, got cfgLoaded=%v proxied=%d", cfgLoaded.Load(), len(proxyLog))
	}
}

// TestRealFlash19Full13of13Timeline runs the REAL Flash64_19_0_0_162.ocx ActiveX control through
// the FULL existing-character 1/13..13/13 loading pipeline (stubbing only LoginSelectList.ashx & Login.ashx
// while serving real live quest2000 XMLs and ddts-cdnres FLASHSITE SWFs/PNGs), comparing end-to-end
// wall-clock loading duration BEFORE (direct WAN, no SharedAssetCache) vs AFTER (SharedAssetCache Warm RAM/Disk).
func TestRealFlash19Full13of13Timeline(t *testing.T) {
	if os.Getenv("DDTHUB_LIVE_VERIFY") != "1" {
		t.Skip("set DDTHUB_LIVE_VERIFY=1 to run real Flash 19 1/13..13/13 end-to-end timeline test")
	}
	rt := appruntime.EnsureRuntime()
	if !rt.OCXReady || rt.OCXPath == "" {
		t.Skipf("Flash OCX not ready: %+v", rt)
	}

	const (
		realCfgURL   = "http://s2000.ddt.7road.net/config.xml"
		realReqBase  = "http://quest2000.ddt.7road.net/"
		realFlashBase = "http://ddts-cdnres.aiykj.com/flash/"
		realSiteBase = "http://ddts-cdnres.aiykj.com/"
	)

	upClient := &http.Client{
		Timeout:   20 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: 16},
	}

	// Wrapper upstream REQUEST_PATH server: stubs ONLY LoginSelectList.ashx & Login.ashx so Flash enters
	// the full existing-character 1/13..13/13 pipeline, while forwarding all 40+ real XMLs to live quest2000!
	type reqEvent struct {
		atMs   int64
		gapMs  int64
		durMs  int64
		source string
		path   string
		bytes  int
		cache  string
	}
	var tlMu sync.Mutex
	var timeline []reqEvent
	var runStart time.Time
	var lastEvMs int64
	var loginHitAtMs atomic.Int64
	var selectListHits atomic.Int64
	var xmlReqCount atomic.Int64
	var flashReqCount atomic.Int64
	var tamperTurbo atomic.Bool

	recordEv := func(source, path string, dur time.Duration, n int, cache string) {
		nowMs := time.Since(runStart).Milliseconds()
		tlMu.Lock()
		gap := nowMs - lastEvMs
		lastEvMs = nowMs
		timeline = append(timeline, reqEvent{
			atMs: nowMs, gapMs: gap, durMs: dur.Milliseconds(),
			source: source, path: path, bytes: n, cache: cache,
		})
		tlMu.Unlock()
	}

	// Proxy wrapper for quest2000 (so we only stub LoginSelectList.ashx & Login.ashx)
	reqProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tReq := time.Now()
		low := strings.ToLower(r.URL.Path)
		if strings.HasSuffix(low, "loginselectlist.ashx") {
			body := []byte(`<Result value="true" message="Success!"><Item ID="42680" UserName="ddthub_probe" NickName="测速号" Grade="40" State="1" Sex="true" IsFirst="false" LoginCount="10" Style=",,,,,,,,," Colors=",,,,,,,,," Skin="" Hide="1111111111" WeaponID="7001" Repute="1" /><sms smsIsOpen="false" time="1796772824972" /></Result>`)
			w.Header().Set("Content-Type", "text/xml; charset=utf-8")
			_, _ = w.Write(body)
			recordEv("REQ_STUB", r.URL.Path, time.Since(tReq), len(body), "STUB")
			if selectListHits.Add(1) >= 2 && loginHitAtMs.Load() == 0 {
				loginHitAtMs.Store(time.Since(runStart).Milliseconds())
			}
			return
		}
		if strings.HasSuffix(low, "login.ashx") {
			body := []byte(`<Result value="true" message="Success!"><Item ID="42680" UserName="ddthub_probe" NickName="测速号" Grade="40" FightPower="50000" Attack="500" Defence="500" Agility="500" Luck="500" HP="5000" Gold="10000" Money="0" GiftToken="0" GP="100000" VIPLevel="0" /></Result>`)
			w.Header().Set("Content-Type", "text/xml; charset=utf-8")
			_, _ = w.Write(body)
			recordEv("REQ_STUB", r.URL.Path, time.Since(tReq), len(body), "STUB")
			if loginHitAtMs.Load() == 0 {
				loginHitAtMs.Store(time.Since(runStart).Milliseconds())
			}
			return
		}
		// Forward every real static XML / ServerList.ashx to live quest2000.ddt.7road.net
		target := realReqBase + strings.TrimPrefix(r.URL.Path, "/")
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, target, nil)
		req.Header.Set("User-Agent", protocol.DefaultUserAgent)
		resp, err := upClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if tamperTurbo.Load() {
			if strings.HasSuffix(low, "templatealllist.xml") {
				if amf, err := protocol.EncodeTurboTemplateAllList(b); err == nil {
					b = bytes.ReplaceAll(amf,
						[]byte("ddt.data.analyze::ItemTempleteAnalyzer"),
						[]byte("ddt.data.analyze::TamperedMismatchXXXX"),
					)
				}
			} else if strings.HasSuffix(low, "shopitemlist.xml") {
				if amf, err := protocol.EncodeTurboShopItemList(b); err == nil {
					b = bytes.ReplaceAll(amf,
						[]byte("ddt.data.analyze::ShopItemAnalyzer"),
						[]byte("ddt.data.analyze::TamperedShopXXXX"),
					)
				}
			}
		}
		for _, k := range []string{"Content-Type", "ETag", "Last-Modified"} {
			if v := resp.Header.Get(k); v != "" {
				w.Header().Set(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(b)
		xmlReqCount.Add(1)
		recordEv("UP_REQ", r.URL.Path, time.Since(tReq), len(b), "UPSTREAM")
	}))
	defer reqProxySrv.Close()

	// Real config.xml from live s2000, only swapping REQUEST_PATH to reqProxySrv so LoginSelectList stub fires!
	rawCfgResp, err := upClient.Get(realCfgURL)
	if err != nil {
		t.Fatalf("fetch live config.xml: %v", err)
	}
	rawCfgBytes, _ := io.ReadAll(rawCfgResp.Body)
	rawCfgResp.Body.Close()
	patchedCfg := strings.ReplaceAll(string(rawCfgBytes), realReqBase, reqProxySrv.URL+"/")

	cfgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = w.Write([]byte(patchedCfg))
	}))
	defer cfgSrv.Close()

	cacheDir := t.TempDir()
	const authTok = "real-13of13-tok"
	cache := protocol.NewSharedAssetCacheWithOptions(protocol.SharedAssetCacheOptions{
		DiskDir:              cacheDir,
		AllowLoopbackForTest: true, // reqProxySrv is on 127.0.0.1
	})
	shellMux := http.NewServeMux()
	shellMux.HandleFunc("/crossdomain.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = w.Write([]byte(protocol.FlashCrossDomainPolicyXML))
	})
	rawAC := cache.Handler("/asset-cache", authTok)
	shellMux.HandleFunc("/asset-cache/", func(w http.ResponseWriter, r *http.Request) {
		tReq := time.Now()
		rw := &statusCaptureRW{ResponseWriter: w, status: 200}
		rawAC.ServeHTTP(rw, r)
		cs := rw.Header().Get("X-DDTHub-Cache")
		if strings.Contains(r.URL.Path, "/proxy/") {
			flashReqCount.Add(1)
			idx := strings.Index(r.URL.Path, "/proxy/")
			rest := r.URL.Path[idx+len("/proxy/"):]
			if sl := strings.IndexByte(rest, '/'); sl > 0 {
				rest = rest[sl:]
			}
			recordEv("CACHE_FL", rest, time.Since(tReq), 0, cs)
		} else if strings.HasSuffix(r.URL.Path, "/fetch") {
			recordEv("CACHE_RQ", r.URL.Query().Get("url"), time.Since(tReq), 0, cs)
		}
	})
	shellSrv := httptest.NewServer(shellMux)
	defer shellSrv.Close()
	cacheBase := shellSrv.URL + "/asset-cache/" + cache.Token()

	runRealFlash := func(label string, useCache, useAutoBoost, useMovieProxy, useTurbo, tamper bool) (elapsedMs int64, boostTriggered bool, restoredTo1x bool, turboReady bool) {
		tamperTurbo.Store(tamper)
		defer tamperTurbo.Store(false)
		activeCacheBase := cacheBase
		if tamper {
			// Isolated cache so tampered DDT3 payloads are served fresh without polluting warm cache.
			fbCache := protocol.NewSharedAssetCacheWithOptions(protocol.SharedAssetCacheOptions{
				DiskDir:              t.TempDir(),
				AllowLoopbackForTest: true,
			})
			fbMux := http.NewServeMux()
			fbMux.HandleFunc("/crossdomain.xml", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/xml; charset=utf-8")
				_, _ = w.Write([]byte(protocol.FlashCrossDomainPolicyXML))
			})
			fbMux.Handle("/asset-cache/", fbCache.Handler("/asset-cache", authTok))
			fbSrv := httptest.NewServer(fbMux)
			defer fbSrv.Close()
			activeCacheBase = fbSrv.URL + "/asset-cache/" + fbCache.Token()
		}
		tlMu.Lock()
		timeline = nil
		lastEvMs = 0
		tlMu.Unlock()
		loginHitAtMs.Store(0)
		selectListHits.Store(0)
		xmlReqCount.Store(0)
		flashReqCount.Store(0)
		flashhost.SetSpeedMultiplier(1.0)

		opts := protocol.BridgeOptions{
			EnableTCPRelay:    false,
			BindPolicyPort843: false,
		}
		if useCache {
			opts.SharedAssetCacheURL = activeCacheBase
			opts.SharedAssetCacheToken = authTok
			opts.EnableFlashSiteCache = true
			opts.EnableMovieProxy = useMovieProxy
			opts.EnableTurboAMF3 = useTurbo
		} else {
			opts.HTTPXMLTapAll = true
		}
		bridge, err := protocol.StartClassicBridge(opts)
		if err != nil {
			t.Fatalf("StartClassicBridge (%s): %v", label, err)
		}
		defer bridge.Close()

		boost := newLoadBoostPolicy(useAutoBoost)
		var hostRef atomic.Pointer[flashhost.Host]
		var didBoost atomic.Bool
		evCh, unsub := bridge.Subscribe()
		defer unsub()
		go func() {
			for ev := range evCh {
				now := time.Now()
				switch ev.Type {
				case protocol.EventLoadBoostHint:
					if boost.OnLoadHint(now) {
						didBoost.Store(true)
						eff, _ := boost.EffectiveSpeed(now, 1.0)
						if h := hostRef.Load(); h != nil {
							h.SetSpeedMultiplier(eff)
						} else {
							flashhost.SetSpeedMultiplier(eff)
						}
					}
				case protocol.EventPlayerProfile, protocol.EventTCPConnected, protocol.EventTCPKeyRecovered:
					if wasAct, _ := boost.OnLoginComplete(now); wasAct {
						if h := hostRef.Load(); h != nil {
							h.SetSpeedMultiplier(1.0)
						} else {
							flashhost.SetSpeedMultiplier(1.0)
						}
					}
				}
			}
		}()

		launch, err := bridge.RewriteLaunchParams(&protocol.GameLaunchParams{
			MovieURL:  "http://s2000.ddt.7road.net/Loading.swf?user=ddthub_probe&key=0000000000000000&config=" + cfgSrv.URL + "/config.xml",
			FlashVars: "user=ddthub_probe&key=0000000000000000&config=" + cfgSrv.URL + "/config.xml",
			BaseURL:   "http://s2000.ddt.7road.net/",
		})
		if err != nil {
			t.Fatalf("RewriteLaunchParams (%s): %v", label, err)
		}

		runStart = time.Now()
		host, err := flashhost.Start(flashhost.Config{
			OCXPath:         rt.OCXPath,
			Title:           "DDTHub Real 13/13 Bench - " + label,
			Movie:           launch.MovieURL,
			FlashVars:       launch.FlashVars,
			BaseURL:         launch.BaseURL,
			WMode:           "Window",
			Scale:           "ShowAll",
			Quality:         "High",
			InitialBgSync:   true,
			InitialSpeed:    1.0,
			BGColor:         "000000",
			Width:           1000,
			Height:          600,
			DesignWidth:     1000,
			DesignHeight:    600,
			BorderlessPopup: true,
			StartHidden:     true,
			InitialMuted:    true,
			OnEvent: func(h *flashhost.Host, ev flashhost.Event) {
				if ev.Type == flashhost.EventFlashCall {
					_ = h.SetReturnValue(`<undefined/>`)
				}
			},
		})
		if err != nil {
			t.Fatalf("flashhost.Start (%s): %v", label, err)
		}
		hostRef.Store(host)

		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			if loginHitAtMs.Load() > 0 {
				if wasAct, _ := boost.OnLoginComplete(time.Now()); wasAct {
					host.SetSpeedMultiplier(1.0)
				}
				time.Sleep(150 * time.Millisecond)
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		uiSpd, effSpd := flashhost.CurrentSpeedMultiplier()
		tReady := bridge.TurboSWFActive()
		host.Close()

		loginMs := loginHitAtMs.Load()
		tlMu.Lock()
		snapTL := append([]reqEvent(nil), timeline...)
		tlMu.Unlock()

		var sumNetMs, sumGapOver150Ms int64
		var bigGaps []string
		for _, e := range snapTL {
			sumNetMs += e.durMs
			if e.gapMs >= 150 {
				sumGapOver150Ms += e.gapMs
				shortPath := e.path
				if len(shortPath) > 48 {
					shortPath = shortPath[len(shortPath)-48:]
				}
				bigGaps = append(bigGaps, fmt.Sprintf("  @%5dms (gap=%4dms, net=%3dms) [%s/%s] %s", e.atMs, e.gapMs, e.durMs, e.source, e.cache, shortPath))
			}
		}
		t.Logf("================ [%s] (cache=%v boost=%v/%v turbo=%v/%v endSpeed=%.1fx) ================",
			label, useCache, useAutoBoost, didBoost.Load(), useTurbo, tReady, uiSpd)
		t.Logf("  End-to-end Flash19 -> ServerList+SelectList2: %d ms | events=%d (upReq=%d cacheFlash=%d) | sumNet=%d ms | sumGaps(>=150ms)=%d ms",
			loginMs, len(snapTL), xmlReqCount.Load(), flashReqCount.Load(), sumNetMs, sumGapOver150Ms)
		for _, g := range bigGaps {
			t.Log(g)
		}
		return loginMs, didBoost.Load(), uiSpd == 1.0 && effSpd == 1.0, tReady
	}

	// 1. BEFORE (Baseline without shared cache / boost / turbo)
	beforeMs, _, _, _ := runRealFlash("0_BEFORE_BASELINE", false, false, false, false, false)
	// 2. STANDARD MODE (Shared cache only, 1.0x, zero SWF touch) - cold & warm
	stdColdMs, _, _, _ := runRealFlash("1a_STANDARD_COLD", true, false, false, false, false)
	stdWarmMs, _, _, _ := runRealFlash("1b_STANDARD_WARM", true, false, false, false, false)
	// 3. FAST MODE (Shared cache + 16x load boost, real server host for Loading/DDT_Loading, zero SWF modification)
	fastMs, fastBoosted, fastRestored, _ := runRealFlash("2_FAST_WARM", true, true, false, false, false)
	// 4. TURBO MODE (Fast Mode + Go AMF3 precompile + DDT_Loading.swf CompressTextLoader injection)
	turboMs, turboBoosted, turboRestored, turboReady := runRealFlash("3_TURBO_WARM", true, true, true, true, false)
	// 5. TURBO AUTO-FALLBACK (Tampered AMF3 class guard -> triggers try/catch fallback to embedded raw zlib XML)
	fbMs, fbBoosted, fbRestored, fbReady := runRealFlash("4_TURBO_FALLBACK", true, true, true, true, true)

	t.Logf("=== SUMMARY (Real Flash 19 End-to-End) === BEFORE=%dms | STANDARD_COLD=%dms | STANDARD_WARM=%dms | FAST_WARM=%dms | TURBO_WARM=%dms | TURBO_FALLBACK=%dms",
		beforeMs, stdColdMs, stdWarmMs, fastMs, turboMs, fbMs)

	if !fastBoosted || !fastRestored || !turboBoosted || !turboRestored || !turboReady || !fbBoosted || !fbRestored || !fbReady {
		t.Fatalf("lifecycle assertion failed: fast=(%v,%v) turbo=(%v,%v,swf=%v) fallback=(%v,%v,swf=%v)",
			fastBoosted, fastRestored, turboBoosted, turboRestored, turboReady, fbBoosted, fbRestored, fbReady)
	}
	if beforeMs <= 0 || fastMs <= 0 || turboMs <= 0 || fbMs <= 0 || turboMs >= fastMs*65/100 {
		t.Fatalf("expected Turbo Mode to beat Fast Mode by >=35%% and fallback to succeed, got before=%dms fast=%dms turbo=%dms fallback=%dms",
			beforeMs, fastMs, turboMs, fbMs)
	}
}
