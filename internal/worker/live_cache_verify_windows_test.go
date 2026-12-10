//go:build windows

package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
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
	status       int
	forceNoStore bool
	errBuf       strings.Builder
}

func (w *statusCaptureRW) WriteHeader(code int) {
	if w.forceNoStore && code == http.StatusOK {
		w.Header().Set("Cache-Control", "no-store")
	}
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
			opts.EnableSOLDisable = useMovieProxy
			opts.EnableTurboAMF3 = useTurbo
			opts.UsePerHostMoviePath = useMovieProxy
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

		// Start end-to-end clock BEFORE PrepareLoadAttempt so synchronous Pre-Flight fetch+patch
		// time is honestly included in total login duration (RFC v2 §5 Phase 1).
		runStart = time.Now()
		launch, _, err := bridge.PrepareLoadAttempt(context.Background(), &protocol.GameLaunchParams{
			MovieURL:  "http://s2000.ddt.7road.net/Loading.swf?user=ddthub_probe&key=0000000000000000&config=" + cfgSrv.URL + "/config.xml",
			FlashVars: "user=ddthub_probe&key=0000000000000000&config=" + cfgSrv.URL + "/config.xml",
			BaseURL:   "http://s2000.ddt.7road.net/",
		})
		if err != nil {
			t.Fatalf("PrepareLoadAttempt (%s): %v", label, err)
		}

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

type solFileState struct {
	size  int64
	mtime int64
}

func snapshotLoopbackSOLs() map[string]solFileState {
	out := make(map[string]solFileState)
	root := protocol.DefaultFlashSharedObjectsRoot()
	if root == "" {
		return out
	}
	salts, err := os.ReadDir(root)
	if err != nil {
		return out
	}
	for _, s := range salts {
		if !s.IsDir() {
			continue
		}
		lbDir := filepath.Join(root, s.Name(), "127.0.0.1")
		_ = filepath.WalkDir(lbDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(d.Name()), ".sol") {
				return nil
			}
			if info, statErr := d.Info(); statErr == nil {
				rel, _ := filepath.Rel(lbDir, p)
				out[filepath.ToSlash(rel)] = solFileState{
					size:  info.Size(),
					mtime: info.ModTime().UnixNano(),
				}
			}
			return nil
		})
	}
	return out
}

func diffLoopbackSOLs(before, after map[string]solFileState) (newResourceSOLs []string, touchedRoadSOLs []string, otherNewSOLs []string) {
	for rel, stAfter := range after {
		stBefore, existed := before[rel]
		if existed && stBefore.size == stAfter.size && stBefore.mtime == stAfter.mtime {
			continue
		}
		low := strings.ToLower(rel)
		base := filepath.Base(low)
		switch {
		case base == "road.sol":
			touchedRoadSOLs = append(touchedRoadSOLs, fmt.Sprintf("%s (%dB)", rel, stAfter.size))
		case strings.HasPrefix(base, "asset-cache-"):
			newResourceSOLs = append(newResourceSOLs, fmt.Sprintf("%s (%dB)", rel, stAfter.size))
		default:
			otherNewSOLs = append(otherNewSOLs, fmt.Sprintf("%s (%dB)", rel, stAfter.size))
		}
	}
	sort.Strings(newResourceSOLs)
	sort.Strings(touchedRoadSOLs)
	sort.Strings(otherNewSOLs)
	return newResourceSOLs, touchedRoadSOLs, otherNewSOLs
}

// TestRealFlash19Phase1Verification runs RFC v2 Phase 1 empirical checks directly on the real
// Flash64_19_0_0_162.ocx ActiveX control against live s2000 Loading.swf + DDT_Loading.swf + config.xml:
//   1. Exact request arrival timeline (Loading.swf, config.xml #1, DDT_Loading.swf, config.xml #2)
//      for BOTH /m/<origHost>/ and /movie/ paths, including delivered DDT_Loading.swf SHA-256.
//   2. SOL-only (Phase 2 fast candidate) vs SOL+AMF3 (Phase 1 turbo) verification + ZERO new resource SOLs.
//   3. Dual-port sandbox + BACKUP_FLASHSITE 502 fallback verification.
//   4. Reload cycle (PrepareLoadAttempt Gen 2) verification.
//   5. Fail-closed verification when DDT_Loading.swf is unpatchable/500.
func TestRealFlash19Phase1Verification(t *testing.T) {
	if os.Getenv("DDTHUB_LIVE_VERIFY") != "1" {
		t.Skip("set DDTHUB_LIVE_VERIFY=1 to run real Flash 19 Phase 1 empirical verification")
	}
	rt := appruntime.EnsureRuntime()
	if !rt.OCXReady || rt.OCXPath == "" {
		t.Skipf("Flash OCX not ready: %+v", rt)
	}

	const (
		realCfgURL  = "http://s2000.ddt.7road.net/config.xml"
		realReqBase = "http://quest2000.ddt.7road.net/"
	)
	upClient := &http.Client{
		Timeout:   20 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: 16},
	}

	var loginHitAtMs atomic.Int64
	var selectListHits atomic.Int64
	var runStart time.Time

	reqProxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		low := strings.ToLower(r.URL.Path)
		if strings.HasSuffix(low, "loginselectlist.ashx") {
			w.Header().Set("Content-Type", "text/xml; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(`<Result value="true" message="Success!"><Item ID="42680" UserName="ddthub_probe" NickName="测速号" Grade="40" State="1" Sex="true" IsFirst="false" LoginCount="10" Style=",,,,,,,,," Colors=",,,,,,,,," Skin="" Hide="1111111111" WeaponID="7001" Repute="1" /><sms smsIsOpen="false" time="1796772824972" /></Result>`))
			if selectListHits.Add(1) >= 2 && loginHitAtMs.Load() == 0 {
				loginHitAtMs.Store(time.Since(runStart).Milliseconds())
			}
			return
		}
		if strings.HasSuffix(low, "login.ashx") {
			w.Header().Set("Content-Type", "text/xml; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(`<Result value="true" message="Success!"><Item ID="42680" UserName="ddthub_probe" NickName="测速号" Grade="40" FightPower="50000" Attack="500" Defence="500" Agility="500" Luck="500" HP="5000" Gold="10000" Money="0" GiftToken="0" GP="100000" VIPLevel="0" /></Result>`))
			if loginHitAtMs.Load() == 0 {
				loginHitAtMs.Store(time.Since(runStart).Milliseconds())
			}
			return
		}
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
		for _, k := range []string{"Content-Type", "ETag", "Last-Modified"} {
			if v := resp.Header.Get(k); v != "" {
				w.Header().Set(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(b)
	}))
	defer reqProxySrv.Close()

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
	const authTok = "phase1-verify-tok"
	cache := protocol.NewSharedAssetCacheWithOptions(protocol.SharedAssetCacheOptions{
		DiskDir:              cacheDir,
		AllowLoopbackForTest: true,
	})
	defer func() {
		cache.WaitBackgroundTasks()
		cache.FlushDiskWrites()
	}()
	// Seed 3 small PNG icons into SharedAssetCache so Flash 19 exercises the non-empty
	// /__ddthub_icon_pack binary unpack loop (LoaderSavingManager.save) end-to-end.
	iconSeedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A, 0, 0, 0, 13, 'I', 'H', 'D', 'R', 0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0})
	}))
	defer iconSeedSrv.Close()
	cache.RegisterOrigin(iconSeedSrv.URL)
	for _, iconPath := range []string{
		"/image/goods/10001/icon.png?lv=854",
		"/image/goods/10002/icon.png?lv=854",
		"/image/equip/f/head/head101/icon_1.png?lv=854",
	} {
		_, _, _, _, _ = cache.Fetch(context.Background(), protocol.AssetKindFlashSite, iconSeedSrv.URL+iconPath, "")
	}

	var injectProxy502Substr atomic.Value
	injectProxy502Substr.Store("")
	var forceNoStoreProxy atomic.Bool
	var injected502Count atomic.Int64
	var proxyMu sync.Mutex
	var proxyHits []string
	var crossdomainHits atomic.Int64

	newShellServer := func() (*httptest.Server, string) {
		mux := http.NewServeMux()
		mux.HandleFunc("/crossdomain.xml", func(w http.ResponseWriter, r *http.Request) {
			crossdomainHits.Add(1)
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			_, _ = w.Write([]byte(protocol.FlashCrossDomainPolicyXML))
		})
		rawAC := cache.Handler("/asset-cache", authTok)
		mux.HandleFunc("/asset-cache/", func(w http.ResponseWriter, r *http.Request) {
			if sub, _ := injectProxy502Substr.Load().(string); sub != "" && strings.Contains(r.URL.Path, "/proxy/") && strings.Contains(strings.ToLower(r.URL.Path), strings.ToLower(sub)) {
				injected502Count.Add(1)
				proxyMu.Lock()
				proxyHits = append(proxyHits, fmt.Sprintf("502 [INJECTED] %s", r.URL.Path))
				proxyMu.Unlock()
				http.Error(w, "injected primary proxy 502", http.StatusBadGateway)
				return
			}
			rw := &statusCaptureRW{
				ResponseWriter: w,
				status:         200,
				forceNoStore:   forceNoStoreProxy.Load() && strings.Contains(r.URL.Path, "/proxy/"),
			}
			rawAC.ServeHTTP(rw, r)
			if strings.Contains(r.URL.Path, "/proxy/") {
				idx := strings.Index(r.URL.Path, "/proxy/")
				rest := r.URL.Path[idx+len("/proxy/"):]
				if sl := strings.IndexByte(rest, '/'); sl > 0 {
					rest = rest[sl:]
				}
				proxyMu.Lock()
				proxyHits = append(proxyHits, fmt.Sprintf("%d [%s cc=%q] %s", rw.status, rw.Header().Get("X-DDTHub-Cache"), rw.Header().Get("Cache-Control"), rest))
				proxyMu.Unlock()
			}
		})
		srv := httptest.NewServer(mux)
		return srv, srv.URL + "/asset-cache/" + cache.Token()
	}
	shellSrv, cacheBase := newShellServer()
	defer shellSrv.Close()

	type scenarioResult struct {
		elapsedMs        int64
		summary          protocol.LoadAttemptSummary
		solActive        bool
		turboActive      bool
		bridgeEvents     []string
		proxyCount       int
		ddtLoadingPath   string
		ddtLoadingSHA    string
		configRewriteSeq []bool
		newResourceSOLs  []string
		touchedRoadSOLs  []string
		otherNewSOLs     []string
		launchBaseURL    string
		launchMovieURL   string
	}

	runScenario := func(label string, opts protocol.BridgeOptions, movieURL, baseURL, failProxySubstr string, freshShellPort, noStoreAll, secondReload bool) scenarioResult {
		injectProxy502Substr.Store(failProxySubstr)
		defer injectProxy502Substr.Store("")
		injected502Count.Store(0)
		forceNoStoreProxy.Store(noStoreAll)
		defer forceNoStoreProxy.Store(false)

		activeCacheBase := cacheBase
		if freshShellPort {
			tmpSrv, tmpBase := newShellServer()
			defer tmpSrv.Close()
			activeCacheBase = tmpBase
		}

		var traceMu sync.Mutex
		var brEvents []string
		var ddtPath, ddtSHA string
		var cfgSeq []bool

		opts.EnableTCPRelay = false
		opts.BindPolicyPort843 = false
		opts.SharedAssetCacheURL = activeCacheBase
		opts.SharedAssetCacheToken = authTok
		opts.OnHTTPTrace = func(p string, status int, hdr http.Header, body []byte) {
			lowP := strings.ToLower(p)
			atMs := time.Since(runStart).Milliseconds()
			traceMu.Lock()
			defer traceMu.Unlock()
			switch {
			case lowP == "/config.xml":
				hasProxyFlash := strings.Contains(string(body), "/asset-cache/")
				cfgSeq = append(cfgSeq, hasProxyFlash)
				brEvents = append(brEvents, fmt.Sprintf("@%4dms %s %d flashProxied=%v cc=%q", atMs, p, status, hasProxyFlash, hdr.Get("Cache-Control")))
			case strings.HasSuffix(lowP, "loading.swf"):
				sum := sha256.Sum256(body)
				shaShort := hex.EncodeToString(sum[:8])
				if strings.HasSuffix(lowP, "ddt_loading.swf") {
					ddtPath = p
					ddtSHA = shaShort
				}
				brEvents = append(brEvents, fmt.Sprintf("@%4dms %s %d bytes=%d sha=%s sol=%q turbo=%q cc=%q",
					atMs, p, status, len(body), shaShort, hdr.Get("X-DDTHub-SOL"), hdr.Get("X-DDTHub-Turbo"), hdr.Get("Cache-Control")))
			case lowP == "/__ddthub_icon_pack":
				brEvents = append(brEvents, fmt.Sprintf("@%4dms %s %d bytes=%d icons=%q cc=%q",
					atMs, p, status, len(body), hdr.Get("X-DDTHub-Icons"), hdr.Get("Cache-Control")))
			case strings.HasPrefix(lowP, "/req/") && (strings.Contains(lowP, "templatealllist") || strings.Contains(lowP, "loginselectlist")):
				brEvents = append(brEvents, fmt.Sprintf("@%4dms %s %d bytes=%d cache=%q turbo=%q",
					atMs, p, status, len(body), hdr.Get("X-DDTHub-Cache"), hdr.Get("X-DDTHub-Turbo")))
			}
		}

		bridge, err := protocol.StartClassicBridge(opts)
		if err != nil {
			t.Fatalf("StartClassicBridge (%s): %v", label, err)
		}
		defer bridge.Close()

		solBefore := snapshotLoopbackSOLs()
		proxyMu.Lock()
		proxyHits = nil
		proxyMu.Unlock()
		loginHitAtMs.Store(0)
		selectListHits.Store(0)
		flashhost.SetSpeedMultiplier(1.0)

		origLaunch := &protocol.GameLaunchParams{
			MovieURL:  movieURL,
			FlashVars: "user=ddthub_probe&key=0000000000000000&config=" + cfgSrv.URL + "/config.xml",
			BaseURL:   baseURL,
		}

		runStart = time.Now()
		launch, summary, err := bridge.PrepareLoadAttempt(context.Background(), origLaunch)
		if err != nil {
			t.Fatalf("PrepareLoadAttempt (%s): %v", label, err)
		}

		var boostMu sync.Mutex
		boost := newLoadBoostPolicy(true)
		var hostRef atomic.Pointer[flashhost.Host]
		evCh, unsub := bridge.Subscribe()
		defer unsub()
		go func() {
			for ev := range evCh {
				if ev.Type == protocol.EventLoadBoostHint {
					boostMu.Lock()
					on := boost.OnLoadHint(time.Now())
					eff, _ := boost.EffectiveSpeed(time.Now(), 1.0)
					boostMu.Unlock()
					if on {
						if h := hostRef.Load(); h != nil {
							h.SetSpeedMultiplier(eff)
						}
					}
				}
			}
		}()

		startAndWait := func(l *protocol.GameLaunchParams) {
			host, err := flashhost.Start(flashhost.Config{
				OCXPath:         rt.OCXPath,
				Title:           "DDTHub Phase1 - " + label,
				Movie:           l.MovieURL,
				FlashVars:       l.FlashVars,
				BaseURL:         l.BaseURL,
				WMode:           "Window",
				Scale:           "ShowAll",
				Quality:         "Low",
				InitialBgSync:   true,
				InitialSpeed:    1.0,
				BGColor:         "000000",
				Width:           1000,
				Height:          600,
				DesignWidth:     1000,
				DesignHeight:    600,
				StageRefLocked:  summary.StageRefLocked,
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
			preBefore := flashhost.PrePaintScaleInterceptCount()
			if summary.StageRefLocked {
				_ = host.SetProportionalScale(true)
			}
			deadline := time.Now().Add(20 * time.Second)
			nonShowAllSeen := 0
			for time.Now().Before(deadline) {
				if summary.StageRefLocked {
					if sm, err := host.GetScaleMode(); err == nil && sm != flashhost.ScaleModeShowAll {
						nonShowAllSeen++
					}
				}
				if loginHitAtMs.Load() > 0 {
					host.SetSpeedMultiplier(1.0)
					time.Sleep(250 * time.Millisecond)
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			if summary.StageRefLocked {
				t.Logf("    [PREPAINT_GUARD] %s intercepts=%d nonShowAllPolls=%d", label, flashhost.PrePaintScaleInterceptCount()-preBefore, nonShowAllSeen)
			}
			host.Close()
			hostRef.Store(nil)
		}

		startAndWait(launch)

		if secondReload {
			loginHitAtMs.Store(0)
			selectListHits.Store(0)
			boostMu.Lock()
			boost = newLoadBoostPolicy(true)
			boostMu.Unlock()
			runStart = time.Now()
			launch2, sum2, err2 := bridge.PrepareLoadAttempt(context.Background(), origLaunch)
			if err2 != nil {
				t.Fatalf("2nd PrepareLoadAttempt (%s): %v", label, err2)
			}
			if bridge.SOLDisabledActive() || bridge.TurboSWFActive() {
				t.Fatalf("reload PrepareLoadAttempt must reset SOL/Turbo flags before Flash fetches 2nd SWF!")
			}
			summary = sum2
			launch = launch2
			startAndWait(launch2)
		}

		solAfter := snapshotLoopbackSOLs()
		newRes, roadTouched, otherNew := diffLoopbackSOLs(solBefore, solAfter)

		traceMu.Lock()
		evCopy := append([]string(nil), brEvents...)
		cfgCopy := append([]bool(nil), cfgSeq...)
		pDdt, sDdt := ddtPath, ddtSHA
		traceMu.Unlock()

		proxyMu.Lock()
		pCnt := len(proxyHits)
		pSample := append([]string(nil), proxyHits...)
		proxyMu.Unlock()

		res := scenarioResult{
			elapsedMs:        loginHitAtMs.Load(),
			summary:          summary,
			solActive:        bridge.SOLDisabledActive(),
			turboActive:      bridge.TurboSWFActive(),
			bridgeEvents:     evCopy,
			proxyCount:       pCnt,
			ddtLoadingPath:   pDdt,
			ddtLoadingSHA:    sDdt,
			configRewriteSeq: cfgCopy,
			newResourceSOLs:  newRes,
			touchedRoadSOLs:  roadTouched,
			otherNewSOLs:     otherNew,
			launchBaseURL:    launch.BaseURL,
			launchMovieURL:   launch.MovieURL,
		}

		t.Logf("================ [%s] ================", label)
		t.Logf("  elapsed=%dms | preflight=(fetch=%dms, patch=%dms, gen=%d, proxied=%v, solVer=%v, turboCap=%v, prefix=%q, fb=%q)",
			res.elapsedMs, summary.PreFlightFetchMs, summary.PreFlightPatchMs, summary.Gen,
			summary.MovieProxied, summary.SOLPatchVerified, summary.TurboCapable, summary.MoviePrefix, summary.FallbackReason)
		t.Logf("  launch: BaseURL=%q MovieURL=%q", res.launchBaseURL, res.launchMovieURL)
		t.Logf("  delivered: solActive=%v turboActive=%v ddtPath=%q ddtSHA=%s configFlashProxiedSeq=%v proxyHits=%d crossdomainHits=%d",
			res.solActive, res.turboActive, res.ddtLoadingPath, res.ddtLoadingSHA, res.configRewriteSeq, res.proxyCount, crossdomainHits.Load())
		t.Logf("  SOL diff: newResourceSOLs=%v | touchedRoadSOLs=%v | otherNewSOLs=%v",
			res.newResourceSOLs, res.touchedRoadSOLs, res.otherNewSOLs)
		for _, line := range res.bridgeEvents {
			t.Logf("    [BRIDGE] %s", line)
		}
		for i, line := range pSample {
			if i < 12 {
				t.Logf("    [PROXY#%02d] %s", i+1, line)
			}
		}
		return res
	}

	s2000Movie := "http://s2000.ddt.7road.net/Loading.swf?user=ddthub_probe&key=0000000000000000&config=" + cfgSrv.URL + "/config.xml"
	s2000Base := "http://s2000.ddt.7road.net/"

	// 1. Per-host /m/<origHost>/ with SOL-only (Phase 2 fast candidate) — cold populate SharedAssetCache
	rPerHostSOL := runScenario("1_PERHOST_SOL_ONLY", protocol.BridgeOptions{
		EnableFlashSiteCache: true,
		EnableMovieProxy:     true,
		EnableSOLDisable:     true,
		EnableTurboAMF3:      false,
		UsePerHostMoviePath:  true,
	}, s2000Movie, s2000Base, "", false, false, false)

	// 2. Per-host /m/<origHost>/ with SOL + AMF3 (Phase 1 turbo) + Reload cycle!
	// Uses a fresh shell port to simulate a cold DDTHub restart (WinINet cold, Go RAM LRU warm) so 100% of FLASHSITE hits Go!
	rPerHostTurbo := runScenario("2_PERHOST_SOL_AMF3_AND_RELOAD", protocol.BridgeOptions{
		EnableFlashSiteCache: true,
		EnableMovieProxy:     true,
		EnableSOLDisable:     true,
		EnableTurboAMF3:      true,
		UsePerHostMoviePath:  true,
	}, s2000Movie, s2000Base, "", true, false, true)

	// 3. Legacy /movie/ path comparison with SOL + AMF3 (fresh shell port + all no-store benchmark vs immutable!)
	rLegacyMovie := runScenario("3_LEGACY_MOVIE_NOSTORE_ALL", protocol.BridgeOptions{
		EnableFlashSiteCache: true,
		EnableMovieProxy:     true,
		EnableSOLDisable:     true,
		EnableTurboAMF3:      true,
		UsePerHostMoviePath:  false,
	}, s2000Movie, s2000Base, "", true, true, false)

	// 4. BACKUP_FLASHSITE fallback when primary /proxy/ returns 502 for uicomponent SWF (fresh port so WinINet hits Go and triggers real 502!)
	rBackup502 := runScenario("4_BACKUP_FLASHSITE_502_FALLBACK", protocol.BridgeOptions{
		EnableFlashSiteCache: true,
		EnableMovieProxy:     true,
		EnableSOLDisable:     true,
		EnableTurboAMF3:      true,
		UsePerHostMoviePath:  true,
	}, s2000Movie, s2000Base, "uicomponent", true, false, false)
	if injected502Count.Load() == 0 {
		t.Errorf("[BACKUP_502_FALLBACK] expected injected 502 to actually fire on uicomponent, got 0!")
	} else {
		t.Logf("[BACKUP_502_FALLBACK] Confirmed %d real 502 injected -> Flash 19 recovered via BACKUP_FLASHSITE in %dms!",
			injected502Count.Load(), rBackup502.elapsedMs)
	}

	// 5. Fail-Closed: upstream movie server serves real Loading.swf but 500 on DDT_Loading.swf
	realLoadingResp, err := upClient.Get("http://s2000.ddt.7road.net/Loading.swf")
	if err != nil {
		t.Fatalf("fetch live Loading.swf: %v", err)
	}
	realLoadingBytes, _ := io.ReadAll(realLoadingResp.Body)
	realLoadingResp.Body.Close()
	brokenMovieSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(strings.ToLower(r.URL.Path), "loading.swf") && !strings.Contains(strings.ToLower(r.URL.Path), "ddt_") {
			w.Header().Set("Content-Type", "application/x-shockwave-flash")
			_, _ = w.Write(realLoadingBytes)
			return
		}
		http.Error(w, "corrupt loader", http.StatusInternalServerError)
	}))
	defer brokenMovieSrv.Close()
	brokenBridge, err := protocol.StartClassicBridge(protocol.BridgeOptions{
		SharedAssetCacheURL:   cacheBase,
		SharedAssetCacheToken: authTok,
		EnableFlashSiteCache:  true,
		EnableMovieProxy:      true,
		EnableSOLDisable:      true,
		EnableTurboAMF3:       true,
		UsePerHostMoviePath:   true,
	})
	if err != nil {
		t.Fatalf("StartClassicBridge fail-closed: %v", err)
	}
	defer brokenBridge.Close()
	fcOrig := &protocol.GameLaunchParams{
		MovieURL:  brokenMovieSrv.URL + "/Loading.swf?config=" + cfgSrv.URL + "/config.xml",
		FlashVars: "config=" + cfgSrv.URL + "/config.xml",
		BaseURL:   brokenMovieSrv.URL + "/",
	}
	fcLaunch, fcSum, fcErr := brokenBridge.PrepareLoadAttempt(context.Background(), fcOrig)
	if fcErr != nil {
		t.Fatalf("fail-closed PrepareLoadAttempt must not fail fatally: %v", fcErr)
	}
	t.Logf("================ [5_FAIL_CLOSED_PREFLIGHT] ================")
	t.Logf("  summary=%+v | BaseURL=%q MovieURL=%q", fcSum, fcLaunch.BaseURL, fcLaunch.MovieURL)
	if fcSum.MovieProxied || fcSum.SOLPatchVerified || fcSum.FallbackReason == "" || fcLaunch.BaseURL != fcOrig.BaseURL {
		t.Fatalf("expected clean fail-closed fallback to original BaseURL, got sum=%+v launch=%+v", fcSum, fcLaunch)
	}

	// Hard assertions across all real Flash 19 runs:
	for name, r := range map[string]scenarioResult{
		"PERHOST_SOL_ONLY":      rPerHostSOL,
		"PERHOST_SOL_AMF3_RLD":  rPerHostTurbo,
		"LEGACY_MOVIE_SOL_AMF3": rLegacyMovie,
		"BACKUP_502_FALLBACK":   rBackup502,
	} {
		if r.elapsedMs <= 0 {
			t.Errorf("[%s] Flash 19 did not reach LoginSelectList #2 within 20s!", name)
		}
		if !r.solActive {
			t.Errorf("[%s] SOLDisabledActive() was false on real Flash 19! ddtPath=%q", name, r.ddtLoadingPath)
		}
		if r.ddtLoadingPath == "" {
			t.Errorf("[%s] DDT_Loading.swf never hit handleMovieProxy!", name)
		}
		if r.proxyCount < 5 {
			t.Errorf("[%s] expected >=5 FLASHSITE assets via SharedAssetCache /proxy/, got %d (configRewriteSeq=%v)", name, r.proxyCount, r.configRewriteSeq)
		}
		if len(r.newResourceSOLs) > 0 {
			t.Errorf("[%s] REGRESSION: real Flash 19 wrote %d new resource SOLs: %v", name, len(r.newResourceSOLs), r.newResourceSOLs)
		}
	}
	if rPerHostSOL.turboActive {
		t.Errorf("PERHOST_SOL_ONLY must NOT activate TurboAMF3")
	}
	if !rPerHostTurbo.turboActive || rPerHostTurbo.summary.Gen != 2 {
		t.Errorf("PERHOST_SOL_AMF3_AND_RELOAD expected turboActive=true & Gen=2, got turbo=%v gen=%d", rPerHostTurbo.turboActive, rPerHostTurbo.summary.Gen)
	}
}
