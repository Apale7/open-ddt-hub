package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type benchStaticAsset struct {
	relPath string
	body    []byte
	etag    string
	lastMod string
	hasRnd  bool // Flash appends ?rnd=<random> on each login
}

func buildBenchXMLBlob(root string, itemCount int, attrTemplate func(i int) string) []byte {
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="utf-8"?><`)
	buf.WriteString(root)
	buf.WriteString(` value="true">`)
	for i := 1; i <= itemCount; i++ {
		buf.WriteString(`<Item `)
		buf.WriteString(attrTemplate(i))
		buf.WriteString(`/>`)
	}
	buf.WriteString(`</`)
	buf.WriteString(root)
	buf.WriteString(`>`)
	return EncodeDDTZlib(buf.Bytes())
}

func buildRealisticClassicXMLFixtures() []benchStaticAsset {
	type spec struct {
		name  string
		count int
		attrs func(i int) string
	}
	specs := []spec{
		{"TemplateAllList.xml", 5754, func(i int) string {
			cat := 1 + (i % 15)
			if i <= 120 {
				cat = 10
			}
			return fmt.Sprintf(`TemplateID="%d" CategoryID="%d" Name="经典道具%d" Description="这是经典怀旧服的物品详细属性描述文本%d" Attack="120" Defence="80" Agility="90" Luck="70" Property1="1" Property2="2" Property3="3" Property4="4" Property5="5" Property6="6" Property7="%d" MaxCount="999" NeedLevel="1" Pic="prop_%d"`, 10000+i, cat, i, i, 50+(i%4)*20, i)
		}},
		{"ShopItemList.xml", 4411, func(i int) string {
			return fmt.Sprintf(`ID="%d" ShopID="1" GroupID="0" TemplateID="%d" BuyType="1" IsContinue="true" IsBind="1" IsVouch="0" Label="0" Beat="1.00" AUnit="7" APrice1="-1" AValue1="1200" BUnit="30" BPrice1="-1" BValue1="3600" CUnit="-1" CPrice1="-1" CValue1="7200"`, i, 10000+i)
		}},
		{"LoadBoxTemp.xml", 5756, func(i int) string {
			return fmt.Sprintf(`ID="%d" TemplateId="%d" IsSelect="false" IsBind="true" ItemValid="7" ItemCount="1" StrengthenLevel="0" AttackCompose="0" DefendCompose="0" AgilityCompose="0" LuckCompose="0" Random="100"`, i, 11000+(i%500))
		}},
		{"QuestList.xml", 759, func(i int) string {
			return fmt.Sprintf(`ID="%d" QuestID="1" Title="经典任务%d" Detail="完成指定副本或竞技场对战任务获取丰厚奖励%d" Objective="击败指定目标" NeedMinLevel="1" NeedMaxLevel="70" RewardGP="1500" RewardGold="500" RewardGiftToken="100"`, i, i, i)
		}},
		{"ShopGoodsShowList.xml", 2008, func(i int) string {
			return fmt.Sprintf(`Type="1" ShopId="%d"`, i)
		}},
		{"BallList.xml", 1053, func(i int) string {
			pw := "1.0"
			if i%15 == 0 {
				pw = "0"
			}
			return fmt.Sprintf(`ID="%d" Name="炮弹%d" Power="%s" Radii="60" Weight="60" DragIndex="1" Wind="1" Mass="10"`, i, i, pw)
		}},
		{"NpcInfoList.xml", 808, func(i int) string {
			return fmt.Sprintf(`ID="%d" Name="副本怪物%d" Level="25" Blood="18000" Attack="250" Defence="180" Agility="120" Luck="90" MoveMin="50" MoveMax="150"`, i, i)
		}},
		{"AchievementList.xml", 728, func(i int) string {
			return fmt.Sprintf(`ID="%d" PlaceID="1" Title="经典成就%d" Detail="达成指定里程碑条件%d" NeedMinLevel="1" AchievementPoint="10"`, i, i, i)
		}},
		{"LoadMapsItems.xml", 236, func(i int) string {
			return fmt.Sprintf(`ID="%d" Name="地图%d" ForegroundWidth="1600" ForegroundHeight="960" DeadWidth="2000" DeadHeight="1200" Weight="60" DragIndex="1"`, 1000+i, i)
		}},
		{"CardUpdateInfo.xml", 180, func(i int) string {
			return fmt.Sprintf(`Id="%d" Level="%d" Attack="15" Defend="12" Agility="10" Lucky="8" Damage="5" Guard="5"`, i, i%30)
		}},
		{"PetTemplateInfo.xml", 94, func(i int) string {
			return fmt.Sprintf(`TemplateID="%d" Name="经典宠物%d" KindID="1" StarLevel="4" HighBlood="2500" HighAttack="180" HighDefence="150"`, 1000+i, i)
		}},
		{"WarriorFamSkillList.xml", 31, func(i int) string {
			return fmt.Sprintf(`ID="%d" SuitID="%d" SkillType="1" NeedSuitCount="0" SkillIcon="%d" SkillDesc="攻击+%d" TipsDesc="秘境属性"`, i, 19+(i%3), i, i*10)
		}},
		{"LoadPVEItems.xml", 60, func(i int) string {
			return fmt.Sprintf(`ID="%d" Name="远征副本%d" Type="4" LevelLimits="10" SimpleTemplateIds="1001" NormalTemplateIds="1002"`, i, i)
		}},
		{"BombConfig.xml", 80, func(i int) string {
			return fmt.Sprintf(`TemplateID="%d" Common="1" CommonAddWound="2" CommonMultiBall="3" Special="4"`, 7000+i)
		}},
		{"NewTitleInfo.xml", 50, func(i int) string {
			return fmt.Sprintf(`ID="%d" Name="经典称号%d" Att="10" Def="10" Agi="10" Luck="10"`, i, i)
		}},
		{"MapServerList.xml", 14, func(i int) string {
			return fmt.Sprintf(`ServerID="%d" OpenMap="1001,1002,1003,1004,1005"`, i)
		}},
		{"DailyAwardList.xml", 15, func(i int) string {
			return fmt.Sprintf(`ID="%d" AwardDays="%d" TemplateID="11025" Count="2"`, i, i)
		}},
		{"ItemStrengthenList.xml", 12, func(i int) string {
			return fmt.Sprintf(`StrengthenLevel="%d" Rock="1" Rock1="2" Rock2="3" Rock3="4"`, i)
		}},
		{"ConsortiaLevelList.xml", 10, func(i int) string {
			return fmt.Sprintf(`Level="%d" Count="%d" NeedRiches="%d"`, i, 50+i*10, i*10000)
		}},
		{"ActiveList.xml", 1, func(i int) string {
			return `ActiveID="1" Title="经典开服活动" Description="欢迎来到怀旧版弹弹堂"`
		}},
		{"Vote.xml", 1, func(i int) string {
			return `VoteId="1" Question="活动调研"`
		}},
		{"FightLabDropItemList.xml", 24, func(i int) string {
			return fmt.Sprintf(`ID="%d" Easy="1" AwardItem="11025" Count="1"`, i)
		}},
		{"LoadItemsCategory.xml", 20, func(i int) string {
			return fmt.Sprintf(`ID="%d" Name="分类%d"`, i, i)
		}},
		{"ConsortiaBadgeConfig.xml", 10, func(i int) string {
			return fmt.Sprintf(`BadgeID="%d" BadgeName="徽章%d" Cost="5000"`, i, i)
		}},
		{"LoadUserBox.xml", 10, func(i int) string {
			return fmt.Sprintf(`ID="%d" Type="1" Level="%d" Condition="10"`, i, i*10)
		}},
		{"CardUpdateCondition.xml", 15, func(i int) string {
			return fmt.Sprintf(`Level="%d" Exp="%d" MinCardCount="1"`, i, i*100)
		}},
		{"ServerConfig.xml", 20, func(i int) string {
			return fmt.Sprintf(`Name="ConfigKey_%d" Value="%d"`, i, i*100)
		}},
		{"PetSkillTemplateInfo.xml", 40, func(i int) string {
			return fmt.Sprintf(`ID="%d" Name="宠物技能%d" CostMP="20" ColdDown="2"`, i, i)
		}},
		{"PetSkillElementInfo.xml", 40, func(i int) string {
			return fmt.Sprintf(`ID="%d" Name="技能效果%d" EffectPic="e_%d"`, i, i, i)
		}},
	}

	out := make([]benchStaticAsset, 0, len(specs))
	for _, s := range specs {
		b := buildBenchXMLBlob("Result", s.count, s.attrs)
		sum := sha256.Sum256(b)
		out = append(out, benchStaticAsset{
			relPath: s.name,
			body:    b,
			etag:    `"` + hex.EncodeToString(sum[:8]) + `"`,
			lastMod: "Wed, 02 Dec 2026 15:14:50 GMT",
		})
	}
	return out
}

func buildRealisticFlashSiteFixtures() []benchStaticAsset {
	// Exact sizes measured from live http://ddts-cdnres.aiykj.com/flash/
	specs := []struct {
		rel    string
		size   int
		hasRnd bool
	}{
		{"resourceUpFile.xml", 15704, true},
		{"DDT_Loading.swf", 610119, true},
		{"1_v3_6_2_u80.png", 201155, false},
		{"2_v3_6_2_u81.png", 3021977, false},
		{"3_v3_6_2_u80.png", 196265, false},
		{"5.png", 351862, false},
		{"audio_v3_6_2_u70.swf", 1824849, false},
		{"shape_v3_6_2_u7.swf", 1620225, false},
		{"partical.xml", 862831, false},
		{"ui/zh_cn/language.txt", 205088, false},
		{"ui/zh_cn/zhancode2.txt", 493618, false},
		{"ui/zh_cn/xml/xml_v3_6_2_u80.png", 221480, false},
		{"ui/zh_cn/swf/corei.swf", 628515, false},
		{"ui/zh_cn/swf/coreii.swf", 532966, false},
		{"ui/zh_cn/swf/coreiconandtip.swf", 325805, false},
		{"ui/zh_cn/swf/uicomponent_v3_6_2_u1.swf", 363580, false},
	}
	out := make([]benchStaticAsset, 0, len(specs))
	for idx, s := range specs {
		b := make([]byte, s.size)
		for i := range b {
			b[i] = byte((i*31 + idx*17) & 0xFF)
		}
		sum := sha256.Sum256(b)
		out = append(out, benchStaticAsset{
			relPath: s.rel,
			body:    b,
			etag:    `"` + hex.EncodeToString(sum[:8]) + `"`,
			lastMod: "Fri, 27 Nov 2026 10:36:53 GMT",
			hasRnd:  s.hasRnd,
		})
	}
	return out
}

// BenchmarkClassicBridge29XMLProxyAndTap measures the pure Go CPU, memory, and allocation cost
// of proxying all 29 Classic REQUEST_PATH static XMLs through ClassicBridge for one worker login.
func BenchmarkClassicBridge29XMLProxyAndTap(b *testing.B) {
	benchmarkClassicBridge29XML(b, BridgeOptions{EnableTCPRelay: false, BindPolicyPort843: false})
}

func BenchmarkClassicBridge29XMLProxyAndTapStreamer(b *testing.B) {
	benchmarkClassicBridge29XML(b, BridgeOptions{EnableTCPRelay: false, BindPolicyPort843: false, EnableStreamerCatalogTap: true})
}

func BenchmarkClassicBridge29XMLProxyAndTapLegacyAll(b *testing.B) {
	benchmarkClassicBridge29XML(b, BridgeOptions{EnableTCPRelay: false, BindPolicyPort843: false, HTTPXMLTapAll: true})
}

func benchmarkClassicBridge29XML(b *testing.B, opts BridgeOptions) {
	fixtures := buildRealisticClassicXMLFixtures()
	byPath := make(map[string]benchStaticAsset, len(fixtures))
	for _, f := range fixtures {
		byPath["/"+strings.ToLower(f.relPath)] = f
	}

	reqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := byPath[strings.ToLower(r.URL.Path)]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		w.Header().Set("ETag", f.etag)
		w.Header().Set("Last-Modified", f.lastMod)
		_, _ = w.Write(f.body)
	}))
	defer reqSrv.Close()

	cfgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0"?><root><config><FLASHSITE value="http://ddts-cdnres.aiykj.com/flash/"/><REQUEST_PATH value="` + reqSrv.URL + `/"/></config></root>`))
	}))
	defer cfgSrv.Close()

	bridge, err := StartClassicBridge(opts)
	if err != nil {
		b.Fatalf("StartClassicBridge: %v", err)
	}
	defer bridge.Close()

	// Attach realistic worker subscriber (draining stream events like runner_windows.go).
	evCh, unsub := bridge.Subscribe()
	defer unsub()
	stopDrain := make(chan struct{})
	go func() {
		for {
			select {
			case <-stopDrain:
				return
			case _, ok := <-evCh:
				if !ok {
					return
				}
			}
		}
	}()
	defer close(stopDrain)

	if _, err := bridge.RewriteLaunchParams(&GameLaunchParams{
		MovieURL: "http://s2000.ddt.7road.net/Loading.swf?config=" + cfgSrv.URL + "/config.xml",
	}); err != nil {
		b.Fatalf("RewriteLaunchParams: %v", err)
	}
	// Prime config.xml once so REQUEST_PATH is set.
	if resp, err := http.Get(bridge.ConfigURL()); err != nil {
		b.Fatalf("GET config.xml: %v", err)
	} else {
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
	}

	client := &http.Client{
		Transport: &http.Transport{
			MaxIdleConnsPerHost: 16,
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, f := range fixtures {
			resp, err := client.Get(bridge.ListenURL() + "/req/" + f.relPath)
			if err != nil {
				b.Fatalf("GET %s: %v", f.relPath, err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
	}
	b.ReportMetric(float64(len(fixtures)), "xmls/op")
}

// TestLoading4WorkersRealisticWANBaseline simulates 4 accounts launching simultaneously on the same
// Classic server over a realistic 35ms-RTT upstream (with ETag/304 support and empty Cache-Control,
// matching live quest2000.ddt.7road.net & ddts-cdnres.aiykj.com).
func TestLoading4WorkersRealisticWANBaseline(t *testing.T) {
	xmlFixtures := buildRealisticClassicXMLFixtures()
	flashFixtures := buildRealisticFlashSiteFixtures()

	xmlMap := make(map[string]benchStaticAsset, len(xmlFixtures))
	for _, f := range xmlFixtures {
		xmlMap["/"+strings.ToLower(f.relPath)] = f
	}
	flashMap := make(map[string]benchStaticAsset, len(flashFixtures))
	for _, f := range flashFixtures {
		flashMap["/flash/"+strings.ToLower(f.relPath)] = f
	}

	const wanRTT = 35 * time.Millisecond
	var upReqs atomic.Int64
	var up304s atomic.Int64
	var upBytes atomic.Int64

	serveFixture := func(w http.ResponseWriter, r *http.Request, f benchStaticAsset) {
		upReqs.Add(1)
		time.Sleep(wanRTT)
		w.Header().Set("ETag", f.etag)
		w.Header().Set("Last-Modified", f.lastMod)
		// Intentionally omit Cache-Control / Expires to match real live Classic servers!
		if r.Header.Get("If-None-Match") == f.etag {
			up304s.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		upBytes.Add(int64(len(f.body)))
		_, _ = w.Write(f.body)
	}

	reqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		low := strings.ToLower(r.URL.Path)
		if low == "/login.ashx" {
			upReqs.Add(1)
			time.Sleep(wanRTT)
			body := []byte(`<Result value="true" message="Success!"><Item ID="42680" UserName="u" NickName="n" Grade="40" FightPower="50000"/></Result>`)
			upBytes.Add(int64(len(body)))
			_, _ = w.Write(body)
			return
		}
		if low == "/serverlist.ashx" {
			upReqs.Add(1)
			time.Sleep(wanRTT)
			body := []byte(`<Result value="true" AreaName="经典4区"><Item ID="1" Name="第一频道" IP="127.0.0.1" Port="9200" State="2" Online="500"/></Result>`)
			upBytes.Add(int64(len(body)))
			_, _ = w.Write(body)
			return
		}
		if f, ok := xmlMap[low]; ok {
			serveFixture(w, r, f)
			return
		}
		http.NotFound(w, r)
	}))
	defer reqSrv.Close()

	flashSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f, ok := flashMap[strings.ToLower(r.URL.Path)]; ok {
			serveFixture(w, r, f)
			return
		}
		http.NotFound(w, r)
	}))
	defer flashSrv.Close()

	cfgBody := []byte(`<?xml version="1.0" encoding="utf-8"?><root><config>` +
		`<FLASHSITE value="` + flashSrv.URL + `/flash/"/>` +
		`<BACKUP_FLASHSITE value="` + flashSrv.URL + `/flash/"/>` +
		`<SITE value="` + flashSrv.URL + `/"/>` +
		`<REQUEST_PATH value="` + reqSrv.URL + `/"/>` +
		`<POLICY_FILES><file value="` + flashSrv.URL + `/crossdomain.xml"/></POLICY_FILES>` +
		`</config></root>`)
	cfgSum := sha256.Sum256(cfgBody)
	cfgETag := `"` + hex.EncodeToString(cfgSum[:8]) + `"`
	cfgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upReqs.Add(1)
		time.Sleep(wanRTT)
		w.Header().Set("ETag", cfgETag)
		if r.Header.Get("If-None-Match") == cfgETag {
			up304s.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		upBytes.Add(int64(len(cfgBody)))
		_, _ = w.Write(cfgBody)
	}))
	defer cfgSrv.Close()

	runWave := func(label string, workers int, cacheBaseURL, cacheAuthTok string) (firstDone, allDone time.Duration, reqs, r304, bytesSent int64) {
		upReqs.Store(0)
		up304s.Store(0)
		upBytes.Store(0)

		t0 := time.Now()
		var timeMu sync.Mutex
		var first, lastLoad, maxClose time.Duration
		var wg sync.WaitGroup
		wg.Add(workers)
		for wi := 0; wi < workers; wi++ {
			go func(idx int) {
				defer wg.Done()
				bridge, err := StartClassicBridge(BridgeOptions{
					EnableTCPRelay:        false,
					BindPolicyPort843:     false,
					SharedAssetCacheURL:   cacheBaseURL,
					SharedAssetCacheToken: cacheAuthTok,
					EnableFlashSiteCache:  cacheBaseURL != "",
				})
				if err != nil {
					t.Errorf("worker %d StartClassicBridge: %v", idx, err)
					return
				}
				defer func() {
					tc := time.Now()
					_ = bridge.Close()
					cd := time.Since(tc)
					timeMu.Lock()
					if cd > maxClose {
						maxClose = cd
					}
					timeMu.Unlock()
				}()

				if _, err := bridge.RewriteLaunchParams(&GameLaunchParams{
					MovieURL: fmt.Sprintf("http://s2000.ddt.7road.net/Loading.swf?user=u%d&config=%s/config.xml", idx, cfgSrv.URL),
				}); err != nil {
					t.Errorf("worker %d RewriteLaunchParams: %v", idx, err)
					return
				}

				// Simulate Flash WinINet HTTP/1.1 client (max 4 concurrent connections per host)
				hc := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 6}}
				defer hc.CloseIdleConnections()
				fetch := func(u string) []byte {
					resp, err := hc.Get(u)
					if err != nil {
						t.Errorf("worker %d GET %s: %v", idx, u, err)
						return nil
					}
					b, _ := io.ReadAll(resp.Body)
					resp.Body.Close()
					return b
				}

				// 1. config.xml?rnd=...
				cfgBytes := fetch(fmt.Sprintf("%s?rnd=%d_%d", bridge.ConfigURL(), idx, time.Now().UnixNano()))
				parsedCfg, err := ParseServerConfigXML(bridge.ConfigURL(), cfgBytes)
				if err != nil {
					t.Errorf("worker %d parse rewritten config.xml: %v", idx, err)
					return
				}

				// 2. Login.ashx & ServerList.ashx (always per-account)
				_ = fetch(fmt.Sprintf("%sLogin.ashx?selfid=%d&key=k%d", parsedCfg.RequestPath, 1000+idx, idx))
				_ = fetch(fmt.Sprintf("%sServerList.ashx?rnd=%d", parsedCfg.RequestPath, idx))

				// 3. Flash LoaderManager concurrency=4: fetch FLASHSITE (16 core files) + REQUEST_PATH (29 static XMLs)
				urls := make([]string, 0, len(flashFixtures)+len(xmlFixtures))
				for _, ff := range flashFixtures {
					u := parsedCfg.FlashSite + ff.relPath
					if ff.hasRnd {
						u += fmt.Sprintf("?rnd=0.%d%d", idx, time.Now().UnixNano()%100000)
					}
					urls = append(urls, u)
				}
				for _, xf := range xmlFixtures {
					urls = append(urls, fmt.Sprintf("%s%s?rnd=0.%d", parsedCfg.RequestPath, xf.relPath, idx))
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
				timeMu.Lock()
				if first == 0 || dt < first {
					first = dt
				}
				if dt > lastLoad {
					lastLoad = dt
				}
				timeMu.Unlock()
			}(wi)
		}
		wg.Wait()
		t.Logf("[%s] 4 workers: first=%v | all=%v (closeMax=%v) | upstream_reqs=%d (304=%d) | upstream_download=%.2f MB",
			label, first.Round(time.Millisecond), lastLoad.Round(time.Millisecond), maxClose.Round(time.Millisecond),
			upReqs.Load(), up304s.Load(), float64(upBytes.Load())/1024/1024)
		return first, lastLoad, upReqs.Load(), up304s.Load(), upBytes.Load()
	}

	// Baseline WITHOUT shared cache (old behavior)
	_, _, noCacheReqs, _, noCacheBytes := runWave("BEFORE_NO_CACHE", 4, "", "")

	// Optimized WITH Main Shell SharedAssetCache (Memory LRU + Disk + singleflight)
	cacheDir := t.TempDir()
	const authTok = "bench-auth-tok"
	startShellCache := func(clockOffset time.Duration) (*SharedAssetCache, *httptest.Server, string) {
		c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
			DiskDir:              cacheDir,
			AllowLoopbackForTest: true,
		})
		if clockOffset != 0 {
			c.nowFn = func() time.Time { return time.Now().Add(clockOffset) }
		}
		mux := http.NewServeMux()
		mux.Handle("/asset-cache/", c.Handler("/asset-cache", authTok))
		mux.HandleFunc("/crossdomain.xml", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(FlashCrossDomainPolicyXML))
		})
		srv := httptest.NewServer(mux)
		return c, srv, srv.URL + "/asset-cache/" + c.Token()
	}

	c1, srv1, base1 := startShellCache(0)
	_, _, coldReqs, _, coldBytes := runWave("AFTER_WAVE1_COLD", 4, base1, authTok)
	_, _, warmReqs, _, warmBytes := runWave("AFTER_WAVE2_WARM_RAM", 4, base1, authTok)
	c1.FlushDiskWrites()
	st1 := c1.Stats()
	t.Logf("[AFTER_CACHE_STATS] memHits=%d diskHits=%d reval304=%d coalesced=%d misses=%d saved=%.2f MB",
		st1.MemHits, st1.DiskHits, st1.Revalidated304, st1.Coalesced, st1.Misses, float64(st1.SavedBytes)/1024/1024)
	srv1.Close()

	// Wave 3: Simulate app restart within TTL (empty RAM, warm Disk)
	c2, srv2, base2 := startShellCache(0)
	_, _, restartFreshReqs, _, restartFreshBytes := runWave("AFTER_WAVE3_RESTART_DISK", 4, base2, authTok)
	c2.FlushDiskWrites()
	srv2.Close()

	// Wave 4: Simulate next-day restart (24h later -> immutable versioned files stay 0-RTT disk hits;
	// mutable files do ETag 304 revalidation with 0 payload download!)
	c3, srv3, base3 := startShellCache(24 * time.Hour)
	_, _, restartExpiredReqs, restartExpired304s, restartExpiredBytes := runWave("AFTER_WAVE4_NEXTDAY_304", 4, base3, authTok)
	c3.FlushDiskWrites()
	srv3.Close()

	// Regression assertions:
	if coldReqs > noCacheReqs/3+10 || coldBytes > noCacheBytes/3 {
		t.Fatalf("cold singleflight regression: before=(%d reqs, %d B) vs cold=(%d reqs, %d B)", noCacheReqs, noCacheBytes, coldReqs, coldBytes)
	}
	if warmReqs != 8 || warmBytes > 4096 {
		t.Fatalf("warm RAM wave expected only 8 auth reqs (<4KB), got reqs=%d bytes=%d", warmReqs, warmBytes)
	}
	if restartFreshReqs != 8 || restartFreshBytes > 4096 {
		t.Fatalf("fresh restart disk wave expected only 8 auth reqs (<4KB), got reqs=%d bytes=%d", restartFreshReqs, restartFreshBytes)
	}
	if restartExpiredBytes > 4096 || restartExpired304s == 0 || restartExpiredReqs >= coldReqs {
		t.Fatalf("next-day 304 wave regression: reqs=%d 304s=%d bytes=%d (coldReqs=%d)",
			restartExpiredReqs, restartExpired304s, restartExpiredBytes, coldReqs)
	}
}
