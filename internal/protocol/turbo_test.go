package protocol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEncodeTurboTemplateAndShopAMF3(t *testing.T) {
	tplXML := EncodeDDTZlib([]byte(`<Result value="true" message="Success!"><ItemTemplate>` +
		`<Item TemplateID="-2500" Name="评选赛金币" CategoryID="11" CanCompose="false" CanDelete="true" Pic="01" Property1="10" RefineryLevel="-1" />` +
		`<Item TemplateID="10001" Name="加二" CategoryID="10" CanCompose="true" CanDelete="false" Pic="prop10001" Property1="0" RefineryLevel="0" />` +
		`</ItemTemplate></Result>`))

	out1, err := EncodeTurboTemplateAllList(tplXML)
	if err != nil {
		t.Fatalf("EncodeTurboTemplateAllList: %v", err)
	}
	if !bytes.HasPrefix(out1, TurboAMF3Magic) {
		t.Fatalf("expected DDT3 magic prefix, got %x", out1[:4])
	}
	if !bytes.Contains(out1, []byte("ddt.data.analyze::ItemTempleteAnalyzer")) || !bytes.Contains(out1, []byte("DDTHubT1")) {
		t.Fatalf("missing expected analyzer/alias metadata in Mode 1 AMF3 output")
	}
	// Leading-zero string "01" must remain String (preceded by amf3String 0x06), not integer!
	if !bytes.Contains(out1, []byte{amf3String, 0x05, '0', '1'}) {
		t.Fatalf("expected leading-zero string '01' preserved as AMF3 string")
	}

	// Verify CompileTurboXMLForEndpoint memoizes cleanly
	c1, ok1 := CompileTurboXMLForEndpoint("TemplateAllList.xml?rnd=0.1", tplXML)
	c2, ok2 := CompileTurboXMLForEndpoint("templatealllist.xml?rnd=0.9", tplXML)
	if !ok1 || !ok2 || !bytes.Equal(c1, c2) {
		t.Fatalf("expected deterministic memoized compile for TemplateAllList.xml")
	}

	shopXML := EncodeDDTZlib([]byte(`<Result value="true" message="Success!"><Store>` +
		`<Item ID="1202" ShopID="1000" TemplateID="1202" IsVouch="0" IsContinue="true" IsCheap="false" LimitCount="-1" Beat="1.00" StartDate="2000-01-01T00:00:00" />` +
		`</Store></Result>`))

	out2, err := EncodeTurboShopItemList(shopXML)
	if err != nil {
		t.Fatalf("EncodeTurboShopItemList: %v", err)
	}
	if !bytes.HasPrefix(out2, TurboAMF3Magic) {
		t.Fatalf("expected DDT3 magic prefix on ShopItemList, got %x", out2[:4])
	}
	if !bytes.Contains(out2, []byte("ddt.data.analyze::ShopItemAnalyzer")) || !bytes.Contains(out2, []byte("shopinfolist")) {
		t.Fatalf("missing expected ShopItemAnalyzer metadata in Mode 2 AMF3 output")
	}
	// IsVouch="0" MUST stay AMF3 String "0" (0x06 0x03 '0') so AS3 Boolean("0") == true matches stock ObjectUtils!
	if !bytes.Contains(out2, []byte{amf3String, 0x03, '0'}) {
		t.Fatalf("expected IsVouch='0' encoded as AMF3 String '0' to preserve AS3 Boolean('0')==true semantics")
	}

	// Unsupported endpoint must return (nil, false)
	if b, ok := CompileTurboXMLForEndpoint("QuestList.xml", shopXML); ok || b != nil {
		t.Fatalf("unsupported endpoint must return false")
	}
}

func TestTurboBridgeIgnoresLoopbackCLBCookie(t *testing.T) {
	tplXML := EncodeDDTZlib([]byte(`<Result value="true" message="Success!"><ItemTemplate>` +
		`<Item TemplateID="1001" Name="测试武器" CategoryID="7" CanDrop="true" CanDelete="false" />` +
		`</ItemTemplate></Result>`))

	var upstreamHits atomic.Int32
	upReqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "text/xml")
		w.Header().Set("Set-Cookie", "tgw_l7_route=02538d6e053353f324cabac54fe6c304; Path=/")
		_, _ = w.Write(tplXML)
	}))
	defer upReqSrv.Close()

	cfgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(`<config><SITE value="http://cdn.example/" /><FLASHSITE value="http://cdn.example/" /><REQUEST_PATH value="` + upReqSrv.URL + `/" /></config>`))
	}))
	defer cfgSrv.Close()

	cache := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	defer cache.FlushDiskWrites()
	const tok = "clb-cookie-tok"
	cacheSrv := httptest.NewServer(cache.Handler("/asset-cache", tok))
	defer cacheSrv.Close()

	bridge, err := StartClassicBridge(BridgeOptions{
		SharedAssetCacheURL:   cacheSrv.URL + "/asset-cache/" + cache.Token(),
		SharedAssetCacheToken: tok,
		EnableFlashSiteCache:  true,
		EnableMovieProxy:      true,
		EnableTurboAMF3:       true,
	})
	if err != nil {
		t.Fatalf("StartClassicBridge: %v", err)
	}
	defer bridge.Close()

	// Initialize upstreamRequestPath via /config.xml
	if _, err := bridge.RewriteLaunchParams(&GameLaunchParams{
		MovieURL:  "http://s2000.ddt.7road.net/Loading.swf?config=" + cfgSrv.URL + "/config.xml",
		FlashVars: "config=" + cfgSrv.URL + "/config.xml",
		BaseURL:   "http://s2000.ddt.7road.net/",
	}); err != nil {
		t.Fatalf("RewriteLaunchParams: %v", err)
	}
	cfgResp, err := http.Get(bridge.ListenURL() + "/config.xml")
	if err != nil {
		t.Fatalf("GET /config.xml: %v", err)
	}
	_, _ = io.ReadAll(cfgResp.Body)
	cfgResp.Body.Close()

	// Simulate successful DDT_Loading.swf patch activation
	bridge.turboSWFReady.Store(true)

	// Send 2 requests WITH WinINet loopback CLB/IIS cookies — both must hit SharedAssetCache & return DDT3 AMF3!
	for i, rnd := range []string{"0.111", "0.999"} {
		req, _ := http.NewRequest(http.MethodGet, bridge.ListenURL()+"/req/TemplateAllList.xml?rnd="+rnd, nil)
		req.Header.Set("Cookie", "tgw_l7_route=02538d6e053353f324cabac54fe6c304; ASP.NET_SessionId=abc123")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("req #%d failed: %v", i+1, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !bytes.HasPrefix(body, TurboAMF3Magic) {
			t.Fatalf("req #%d expected DDT3 AMF3 payload despite loopback Cookie, got prefix=%x", i+1, body[:min(8, len(body))])
		}
		if resp.Header.Get("X-DDTHub-Turbo") != "AMF3" {
			t.Fatalf("req #%d expected X-DDTHub-Turbo=AMF3, got %q", i+1, resp.Header.Get("X-DDTHub-Turbo"))
		}
		if i == 1 && resp.Header.Get("X-DDTHub-Cache") != "HIT_MEM" {
			t.Fatalf("req #2 expected X-DDTHub-Cache=HIT_MEM despite loopback Cookie, got %q", resp.Header.Get("X-DDTHub-Cache"))
		}
	}
	if got := upstreamHits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 upstream hit across 2 loopback-cookie requests, got %d", got)
	}
}

func TestPatchLoaderSavingManagerABC(t *testing.T) {
	// Build a minimal valid ABC defining a class with static traits:
	//   - cacheFile (Method, idx 0)
	//   - saveFilesToLocal (Method, idx 1, with 1 exception handler to verify exception clearing)
	//   - loadCachedFile (Method, idx 2)
	//   - hasFileToSave (Getter, idx 3)
	//   - parseUpdate (Method, idx 4 - must stay untouched)
	//   - Version (Getter, idx 5 - must stay untouched)
	var a abcParsed
	a.versionRaw = [4]byte{0x10, 0x00, 0x2E, 0x00}
	mnClass := a.addPublicQName("com.pickgliss.loader", "LoaderSavingManager")
	mnObject := a.addPublicQName("", "Object")
	mnCache := a.addPublicQName("", "cacheFile")
	mnSave := a.addPublicQName("", "saveFilesToLocal")
	mnLoad := a.addPublicQName("", "loadCachedFile")
	mnHas := a.addPublicQName("", "hasFileToSave")
	mnParse := a.addPublicQName("", "parseUpdate")
	mnVer := a.addPublicQName("", "Version")
	mnVoid := a.addPublicQName("", "void")

	// 8 methods: 0..5 traits + 6 iinit + 7 cinit
	a.methodCount = 8
	var methods bytes.Buffer
	for i := 0; i < 8; i++ {
		abcWriteU30(&methods, 0)      // param_count
		abcWriteU30(&methods, mnVoid) // return_type
		abcWriteU30(&methods, 0)      // name
		methods.WriteByte(0)          // flags
	}
	a.methodsRaw = methods.Bytes()
	a.metadataRaw = []byte{0x00}

	var inst bytes.Buffer
	abcWriteU30(&inst, 1) // class_count = 1
	abcWriteU30(&inst, mnClass)
	abcWriteU30(&inst, mnObject)
	inst.WriteByte(0) // flags
	abcWriteU30(&inst, 0) // interface_count
	abcWriteU30(&inst, 6) // iinit
	abcWriteU30(&inst, 0) // trait_count
	a.instancesRaw = inst.Bytes()

	var cls bytes.Buffer
	abcWriteU30(&cls, 7) // cinit
	abcWriteU30(&cls, 6) // 6 static traits
	writeTrait := func(mn uint32, kind byte, midx uint32) {
		abcWriteU30(&cls, mn)
		cls.WriteByte(kind)
		abcWriteU30(&cls, 0)
		abcWriteU30(&cls, midx)
	}
	writeTrait(mnCache, 1, 0)
	writeTrait(mnSave, 1, 1)
	writeTrait(mnLoad, 1, 2)
	writeTrait(mnHas, 2, 3)
	writeTrait(mnParse, 1, 4)
	writeTrait(mnVer, 2, 5)
	a.classesRaw = cls.Bytes()

	var scr bytes.Buffer
	abcWriteU30(&scr, 1)
	abcWriteU30(&scr, 7)
	abcWriteU30(&scr, 0)
	a.scriptsRaw = scr.Bytes()

	var oneExc bytes.Buffer
	abcWriteU30(&oneExc, 1) // 1 exception
	for i := 0; i < 5; i++ {
		abcWriteU30(&oneExc, 0)
	}

	origParseCode := []byte{0xD0, 0x30, 0x24, 0x07, 0x47}
	origVerCode := []byte{0xD0, 0x30, 0x24, 0x54, 0x48}
	a.bodies = []abcMethodBody{
		{methodIdx: 0, maxStack: 5, localCount: 5, initScopeDepth: 0, maxScopeDepth: 1, code: []byte{0xD0, 0x30, 0x47}, exceptionsRaw: []byte{0x00}, traitsRaw: []byte{0x00}},
		{methodIdx: 1, maxStack: 3, localCount: 3, initScopeDepth: 0, maxScopeDepth: 2, code: []byte{0xD0, 0x30, 0x47}, exceptionsRaw: oneExc.Bytes(), traitsRaw: []byte{0x00}},
		{methodIdx: 2, maxStack: 6, localCount: 7, initScopeDepth: 0, maxScopeDepth: 1, code: []byte{0xD0, 0x30, 0x20, 0x48}, exceptionsRaw: []byte{0x00}, traitsRaw: []byte{0x00}},
		{methodIdx: 3, maxStack: 2, localCount: 1, initScopeDepth: 0, maxScopeDepth: 1, code: []byte{0x26, 0x48}, exceptionsRaw: []byte{0x00}, traitsRaw: []byte{0x00}},
		{methodIdx: 4, maxStack: 5, localCount: 4, initScopeDepth: 0, maxScopeDepth: 2, code: origParseCode, exceptionsRaw: []byte{0x00}, traitsRaw: []byte{0x00}},
		{methodIdx: 5, maxStack: 1, localCount: 1, initScopeDepth: 0, maxScopeDepth: 1, code: origVerCode, exceptionsRaw: []byte{0x00}, traitsRaw: []byte{0x00}},
	}

	patchedRaw, err := patchLoaderSavingManagerABC(a.encode())
	if err != nil {
		t.Fatalf("patchLoaderSavingManagerABC failed: %v", err)
	}
	parsed, err := parseABC(patchedRaw)
	if err != nil {
		t.Fatalf("re-parse patched ABC failed: %v", err)
	}
	if len(parsed.bodies) != 6 {
		t.Fatalf("expected 6 method bodies, got %d", len(parsed.bodies))
	}
	wantCodes := map[uint32][]byte{
		0: {0x47},       // cacheFile -> returnvoid
		1: {0x47},       // saveFilesToLocal -> returnvoid
		2: {0x20, 0x48}, // loadCachedFile -> pushnull; returnvalue
		3: {0x27, 0x48}, // hasFileToSave -> pushfalse; returnvalue
		4: origParseCode,
		5: origVerCode,
	}
	for _, mb := range parsed.bodies {
		want := wantCodes[mb.methodIdx]
		if !bytes.Equal(mb.code, want) {
			t.Fatalf("method %d code = %x, want %x", mb.methodIdx, mb.code, want)
		}
		if mb.methodIdx <= 3 && !bytes.Equal(mb.exceptionsRaw, []byte{0x00}) {
			t.Fatalf("method %d exceptionsRaw = %x, expected cleared 00", mb.methodIdx, mb.exceptionsRaw)
		}
	}
	if parsed.bodies[0].localCount != 5 || parsed.bodies[2].localCount != 7 {
		t.Fatalf("expected original localCount preserved for AVM2 verifier")
	}
}

func TestPatchDDTLoadingRealCachedSWF(t *testing.T) {
	appData := os.Getenv("APPDATA")
	if appData == "" {
		t.Skip("APPDATA unset")
	}
	matches, err := filepath.Glob(filepath.Join(appData, "ddt-hub", "cache", "game_assets", "*.cache"))
	if err != nil || len(matches) == 0 {
		t.Skip("no local cached game assets available")
	}
	var rawSWF []byte
	for _, p := range matches {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		br := bufio.NewReader(f)
		meta, err := br.ReadString('\n')
		if err == nil && strings.Contains(strings.ToLower(meta), "ddt_loading.swf") {
			data, rErr := io.ReadAll(br)
			_ = f.Close()
			if rErr == nil && len(data) > 1000 {
				rawSWF = data
				break
			}
			continue
		}
		_ = f.Close()
	}
	if len(rawSWF) == 0 {
		t.Skip("no local cached DDT_Loading.swf found")
	}

	fullRes, err := PatchDDTLoading(rawSWF, DDTPatchOptions{
		DisableSOLCache: true,
		EnableTurboAMF3: true,
	})
	if err != nil {
		t.Fatalf("PatchDDTLoading on real DDT_Loading.swf failed: %v", err)
	}
	if !fullRes.SOLDisabled || !fullRes.TurboActive || !fullRes.StageRefLocked {
		t.Fatalf("unexpected PatchDDTLoading flags: SOLDisabled=%v TurboActive=%v StageRefLocked=%v",
			fullRes.SOLDisabled, fullRes.TurboActive, fullRes.StageRefLocked)
	}
	patched, err := PatchDDTLoadingForTurbo(rawSWF)
	if err != nil {
		t.Fatalf("PatchDDTLoadingForTurbo on real DDT_Loading.swf failed: %v", err)
	}
	if string(patched[:3]) != "FWS" {
		t.Fatalf("expected FWS signature, got %q", string(patched[:3]))
	}
	if gotLen := int(binary.LittleEndian.Uint32(patched[4:8])); gotLen != len(patched) {
		t.Fatalf("SWF header length %d != actual %d", gotLen, len(patched))
	}
	if bytes.Count(patched, mailFocusABC) != 1 {
		t.Fatal("expected one paid mail focus helper in the Turbo loader")
	}

	nbits := int(patched[8] >> 3)
	p := 8 + (5+nbits*4+7)/8 + 4
	var sawLSM, sawAnalyzer, sawLoader, sawStageRef bool
	for p+2 <= len(patched) {
		hdr := binary.LittleEndian.Uint16(patched[p : p+2])
		tag := hdr >> 6
		length := int(hdr & 0x3F)
		p += 2
		if length == 0x3F {
			length = int(binary.LittleEndian.Uint32(patched[p : p+4]))
			p += 4
		}
		body := patched[p : p+length]
		p += length
		if tag != 82 || len(body) <= 8 {
			continue
		}
		nul := bytes.IndexByte(body[4:], 0)
		if nul <= 0 {
			continue
		}
		name := string(body[4 : 4+nul])
		abcBytes := body[4+nul+1:]
		switch name {
		case "DDT_Loading", "Loading":
			a, err := parseABC(abcBytes)
			if err != nil {
				t.Fatalf("re-parse patched %s failed: %v", name, err)
			}
			hasShowAll := false
			for _, s := range a.strs {
				if s == "showAll" {
					hasShowAll = true
				}
				if s == "exactFit" || s == "TL" {
					t.Fatalf("patched %s still contains unpatched scale/align string %q", name, s)
				}
			}
			if !hasShowAll {
				t.Fatalf("patched %s missing showAll replacement string", name)
			}
			if name == "DDT_Loading" && (a.findQNameByName("MailFocus") == 0 || a.findQNameByName("install") == 0) {
				t.Fatal("DDT_Loading missing paid mail focus installation")
			}
		case "com/pickgliss/toplevel/StageReferance":
			a, err := parseABC(abcBytes)
			if err != nil {
				t.Fatalf("re-parse patched StageReferance failed: %v", err)
			}
			clsIdx, cc, _, okSR, srErr := a.findInstanceClassIndex("com.pickgliss.toplevel", "StageReferance")
			if srErr != nil || !okSR {
				t.Fatalf("find StageReferance class failed: ok=%v err=%v", okSR, srErr)
			}
			stM, _, err := a.collectClassStaticTraits(cc, clsIdx)
			if err != nil {
				t.Fatalf("collect StageReferance static traits failed: %v", err)
			}
			bodyMap := make(map[uint32][]byte, len(a.bodies))
			for _, mb := range a.bodies {
				bodyMap[mb.methodIdx] = mb.code
			}
			for _, mName := range []string{"__onNextFrame", "__onResize"} {
				mid, okM := stM[abcTraitKey{name: mName, kind: 1}]
				if !okM {
					t.Fatalf("missing StageReferance.%s", mName)
				}
				code := bodyMap[mid]
				if !bytes.Contains(code, []byte{0x25, 0xE8, 0x07}) || !bytes.Contains(code, []byte{0x25, 0xD8, 0x04}) {
					t.Fatalf("StageReferance.%s missing pushshort 1000/600 lock: %x", mName, code)
				}
			}
			sawStageRef = true
		case "com/pickgliss/loader/DataAnalyzer":
			a, err := parseABC(abcBytes)
			if err != nil {
				t.Fatalf("re-parse patched DataAnalyzer failed: %v", err)
			}
			if a.findQNameByName("__ddtTurboDone") == 0 {
				t.Fatalf("DataAnalyzer missing __ddtTurboDone after patch")
			}
			sawAnalyzer = true
		case "com/pickgliss/loader/CompressTextLoader":
			if _, err := parseABC(abcBytes); err != nil {
				t.Fatalf("re-parse patched CompressTextLoader failed: %v", err)
			}
			sawLoader = true
		case "com/pickgliss/loader/LoaderManager":
			a, err := parseABC(abcBytes)
			if err != nil {
				t.Fatalf("re-parse patched LoaderManager failed: %v", err)
			}
			if len(a.ints) == 0 || a.ints[0] != uint32(loaderManagerTargetConcurrency) {
				t.Fatalf("expected LoaderManager ALLOW_MUTI_LOAD_COUNT=%d, got %v", loaderManagerTargetConcurrency, a.ints)
			}
			_, _, instM, okLM, lmErr := a.findInstanceClassIndex("com.pickgliss.loader", "LoaderManager")
			if lmErr != nil || !okLM {
				t.Fatalf("find LoaderManager class failed: ok=%v err=%v", okLM, lmErr)
			}
			bodyMap := make(map[uint32][]byte, len(a.bodies))
			for _, mb := range a.bodies {
				bodyMap[mb.methodIdx] = mb.code
			}
			for _, mName := range []string{"startLoad", "tryLoadWaiting"} {
				mid, okM := instM[abcTraitKey{name: mName, kind: 1}]
				if !okM {
					t.Fatalf("missing %s method on LoaderManager", mName)
				}
				code := bodyMap[mid]
				if !bytes.Contains(code, []byte{0x24, loaderManagerTargetConcurrency}) {
					t.Fatalf("%s missing raised concurrency byte %d: %x", mName, loaderManagerTargetConcurrency, code)
				}
			}
		case "com/pickgliss/loader/LoaderSavingManager":
			a, err := parseABC(abcBytes)
			if err != nil {
				t.Fatalf("re-parse patched LoaderSavingManager failed: %v", err)
			}
			// Verify pure-RAM icon pack strings & multinames were injected cleanly,
			// disk-writing SOL hooks are neutralized, `get cacheAble` returns true,
			// `get hasFileToSave` returns false, and parseUpdate retains its stock body.
			for _, wantStr := range []string{"/__ddthub_icon_pack", "/image/", "readUTF", "readUnsignedInt", "readBytes"} {
				foundStr := false
				for _, s := range a.strs {
					if s == wantStr {
						foundStr = true
						break
					}
				}
				if !foundStr {
					t.Fatalf("patched LoaderSavingManager missing expected string %q", wantStr)
				}
			}
			clsIdx, cc, _, okLSM, lsmErr := a.findInstanceClassIndex("com.pickgliss.loader", "LoaderSavingManager")
			if lsmErr != nil || !okLSM {
				t.Fatalf("find LoaderSavingManager class failed: ok=%v err=%v", okLSM, lsmErr)
			}
			stM, _, err := a.collectClassStaticTraits(cc, clsIdx)
			if err != nil {
				t.Fatalf("collect LoaderSavingManager static traits failed: %v", err)
			}
			bodyMap := make(map[uint32]abcMethodBody, len(a.bodies))
			for _, mb := range a.bodies {
				bodyMap[mb.methodIdx] = mb
			}
			if !bytes.Equal(bodyMap[stM[abcTraitKey{name: "cacheAble", kind: 2}]].code, []byte{0x26, 0x48}) {
				t.Fatalf("get cacheAble must return true")
			}
			if !bytes.Equal(bodyMap[stM[abcTraitKey{name: "hasFileToSave", kind: 2}]].code, []byte{0x27, 0x48}) {
				t.Fatalf("get hasFileToSave must return false")
			}
			for _, mName := range []string{"saveFilesToLocal", "applyUpdate", "clearFiles", "clearAllCache", "__netStatus"} {
				mb := bodyMap[stM[abcTraitKey{name: mName, kind: 1}]]
				if !bytes.Equal(mb.code, []byte{0x47}) || !bytes.Equal(mb.exceptionsRaw, []byte{0x00}) {
					t.Fatalf("LoaderSavingManager.%s not neutralized: code=%x exc=%x", mName, mb.code, mb.exceptionsRaw)
				}
			}
			for _, mName := range []string{"getPath", "loadFilesInLocal", "save", "loadCachedFile", "cacheFile"} {
				mb := bodyMap[stM[abcTraitKey{name: mName, kind: 1}]]
				if len(mb.code) < 20 {
					t.Fatalf("LoaderSavingManager.%s expected RAM icon-pack body, got len=%d (%x)", mName, len(mb.code), mb.code)
				}
			}
			// loadFilesInLocal and save must each have a 1-entry try/catch exception table.
			for _, mName := range []string{"loadFilesInLocal", "save"} {
				mb := bodyMap[stM[abcTraitKey{name: mName, kind: 1}]]
				if len(mb.exceptionsRaw) <= 1 || mb.exceptionsRaw[0] != 1 {
					t.Fatalf("LoaderSavingManager.%s expected 1 try/catch exception entry, got %x", mName, mb.exceptionsRaw)
				}
			}
			if len(bodyMap[stM[abcTraitKey{name: "parseUpdate", kind: 1}]].code) <= 100 {
				t.Fatalf("LoaderSavingManager.parseUpdate should retain its stock body")
			}
			sawLSM = true
		}
	}
	if !sawAnalyzer || !sawLoader || !sawLSM || !sawStageRef {
		t.Fatalf("missing expected DoABC tags: analyzer=%v loader=%v lsm=%v stageRef=%v", sawAnalyzer, sawLoader, sawLSM, sawStageRef)
	}

	// Verify SOL-only mode leaves DataAnalyzer & CompressTextLoader completely untouched while patching LSM.
	solOnly, err := PatchDDTLoading(rawSWF, DDTPatchOptions{
		DisableSOLCache: true,
		EnableTurboAMF3: false,
	})
	if err != nil {
		t.Fatalf("PatchDDTLoading SOL-only on real DDT_Loading.swf failed: %v", err)
	}
	if !solOnly.SOLDisabled || solOnly.TurboActive {
		t.Fatalf("unexpected SOL-only flags: %+v", solOnly)
	}
	if bytes.Contains(solOnly.Bytes, []byte("__ddtTurboDone")) {
		t.Fatalf("SOL-only patch must NOT inject __ddtTurboDone")
	}
	if bytes.Count(solOnly.Bytes, mailFocusABC) != 1 {
		t.Fatal("AMF3 fallback lost paid mail focus helper")
	}

	// Verify patchLoaderManagerABC leaves unrelated `pushbyte 8` intact while raising LoaderManager concurrency 8 -> 48.
	var lmABC abcParsed
	lmABC.versionRaw = [4]byte{0x10, 0x00, 0x2E, 0x00}
	lmABC.ints = []uint32{8}
	mnLM := lmABC.addPublicQName("com.pickgliss.loader", "LoaderManager")
	mnObj := lmABC.addPublicQName("", "Object")
	mnList := lmABC.addPublicQName("", "_loadingLoaderList")
	mnLen := lmABC.addPublicQName("", "length")
	mnStart := lmABC.addPublicQName("", "startLoad")
	mnTry := lmABC.addPublicQName("", "tryLoadWaiting")
	mnFixed := lmABC.addPublicQName("", "fixedVariablesURL")
	mnConst := lmABC.addPublicQName("", "ALLOW_MUTI_LOAD_COUNT")
	mnInt := lmABC.addPublicQName("", "int")
	mnVoid := lmABC.addPublicQName("", "void")
	lmABC.methodCount = 5
	var mBuf bytes.Buffer
	for i := 0; i < 5; i++ {
		abcWriteU30(&mBuf, 0)
		abcWriteU30(&mBuf, mnVoid)
		abcWriteU30(&mBuf, 0)
		mBuf.WriteByte(0)
	}
	lmABC.methodsRaw = mBuf.Bytes()
	lmABC.metadataRaw = []byte{0x00}
	var instBuf bytes.Buffer
	abcWriteU30(&instBuf, 1)
	abcWriteU30(&instBuf, mnLM)
	abcWriteU30(&instBuf, mnObj)
	instBuf.WriteByte(0)
	abcWriteU30(&instBuf, 0)
	abcWriteU30(&instBuf, 3)
	abcWriteU30(&instBuf, 3) // 3 instance traits
	for _, tr := range []struct {
		mn   uint32
		midx uint32
	}{{mnStart, 0}, {mnTry, 1}, {mnFixed, 2}} {
		abcWriteU30(&instBuf, tr.mn)
		instBuf.WriteByte(1)
		abcWriteU30(&instBuf, 0)
		abcWriteU30(&instBuf, tr.midx)
	}
	lmABC.instancesRaw = instBuf.Bytes()
	var clsBuf bytes.Buffer
	abcWriteU30(&clsBuf, 4)
	abcWriteU30(&clsBuf, 1)
	abcWriteU30(&clsBuf, mnConst)
	clsBuf.WriteByte(6)
	abcWriteU30(&clsBuf, 0)
	abcWriteU30(&clsBuf, mnInt)
	abcWriteU30(&clsBuf, 1)
	clsBuf.WriteByte(0x03) // Constant_Int -> ints[0]=8
	lmABC.classesRaw = clsBuf.Bytes()
	var scrBuf bytes.Buffer
	abcWriteU30(&scrBuf, 1)
	abcWriteU30(&scrBuf, 4)
	abcWriteU30(&scrBuf, 0)
	lmABC.scriptsRaw = scrBuf.Bytes()
	var sCode, tCode bytes.Buffer
	sCode.WriteByte(0x60)
	abcWriteU30(&sCode, mnList)
	sCode.WriteByte(0x66)
	abcWriteU30(&sCode, mnLen)
	sCode.Write([]byte{0x24, 0x08, 0xB0, 0x47})
	tCode.WriteByte(0x60)
	abcWriteU30(&tCode, mnList)
	tCode.WriteByte(0x66)
	abcWriteU30(&tCode, mnLen)
	tCode.Write([]byte{0x24, 0x08, 0x0C, 0x00, 0x00, 0x47})
	fCode := []byte{0xD2, 0x24, 0x08, 0xAB, 0x47} // unrelated pushbyte 8 in fixedVariablesURL
	lmABC.bodies = []abcMethodBody{
		{methodIdx: 0, maxStack: 3, localCount: 2, initScopeDepth: 0, maxScopeDepth: 1, code: sCode.Bytes(), exceptionsRaw: []byte{0x00}, traitsRaw: []byte{0x00}},
		{methodIdx: 1, maxStack: 3, localCount: 2, initScopeDepth: 0, maxScopeDepth: 1, code: tCode.Bytes(), exceptionsRaw: []byte{0x00}, traitsRaw: []byte{0x00}},
		{methodIdx: 2, maxStack: 3, localCount: 2, initScopeDepth: 0, maxScopeDepth: 1, code: append([]byte(nil), fCode...), exceptionsRaw: []byte{0x00}, traitsRaw: []byte{0x00}},
	}
	patchedLM, lmPatchErr := patchLoaderManagerABC(lmABC.encode())
	if lmPatchErr != nil {
		t.Fatalf("patchLoaderManagerABC failed on synthetic ABC: %v", lmPatchErr)
	}
	reLM, err := parseABC(patchedLM)
	if err != nil {
		t.Fatalf("re-parse synthetic LoaderManager failed: %v", err)
	}
	if reLM.ints[0] != uint32(loaderManagerTargetConcurrency) {
		t.Fatalf("expected synthetic ALLOW_MUTI_LOAD_COUNT=%d, got %d", loaderManagerTargetConcurrency, reLM.ints[0])
	}
	if !bytes.Contains(reLM.bodies[0].code, []byte{0x24, loaderManagerTargetConcurrency}) ||
		!bytes.Contains(reLM.bodies[1].code, []byte{0x24, loaderManagerTargetConcurrency}) ||
		!bytes.Equal(reLM.bodies[2].code, fCode) {
		t.Fatalf("unexpected synthetic LoaderManager bodies: b0=%x b1=%x b2=%x", reLM.bodies[0].code, reLM.bodies[1].code, reLM.bodies[2].code)
	}

	// Verify real cached Loading.swf (if present) also contains LoaderSavingManager and is neutralized cleanly by PatchBootLoaderSOL.
	var rawBootSWF []byte
	for _, p := range matches {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		br := bufio.NewReader(f)
		meta, err := br.ReadString('\n')
		lowMeta := strings.ToLower(meta)
		if err == nil && strings.Contains(lowMeta, "/loading.swf") && !strings.Contains(lowMeta, "ddt_loading.swf") {
			data, rErr := io.ReadAll(br)
			_ = f.Close()
			if rErr == nil && len(data) > 1000 {
				rawBootSWF = data
				break
			}
			continue
		}
		_ = f.Close()
	}
	if len(rawBootSWF) > 0 {
		bootRes, err := PatchBootLoaderSOL(rawBootSWF)
		if err != nil || bootRes == nil || !bootRes.SOLDisabled || len(bootRes.Bytes) < 1000 {
			t.Fatalf("PatchBootLoaderSOL on real Loading.swf failed: res=%+v err=%v", bootRes, err)
		}
		if string(bootRes.Bytes[:3]) != "FWS" {
			t.Fatalf("expected FWS output for real Loading.swf, got %q", string(bootRes.Bytes[:3]))
		}
	}
}

func TestPatchLoaderSavingManagerExactClassAndAllFourTraitsRequired(t *testing.T) {
	// Build an ABC containing TWO classes:
	//   class 0: com.other::DecoyManager (has cacheFile & saveFilesToLocal - must NOT be patched!)
	//   class 1: com.pickgliss.loader::LoaderSavingManager (missing hasFileToSave -> MUST fail!)
	buildTwoClassABC := func(includeHasFileToSave bool) []byte {
		var a abcParsed
		a.versionRaw = [4]byte{0x10, 0x00, 0x2E, 0x00}
		mnDecoy := a.addPublicQName("com.other", "DecoyManager")
		mnLSM := a.addPublicQName("com.pickgliss.loader", "LoaderSavingManager")
		mnObject := a.addPublicQName("", "Object")
		mnCache := a.addPublicQName("", "cacheFile")
		mnSave := a.addPublicQName("", "saveFilesToLocal")
		mnLoad := a.addPublicQName("", "loadCachedFile")
		mnHas := a.addPublicQName("", "hasFileToSave")
		mnVoid := a.addPublicQName("", "void")

		// methods: 0=decoy.cacheFile, 1=decoy.save, 2=lsm.cacheFile, 3=lsm.save, 4=lsm.load, 5=lsm.has, 6=iinit0, 7=cinit0, 8=iinit1, 9=cinit1
		a.methodCount = 10
		var methods bytes.Buffer
		for i := 0; i < 10; i++ {
			abcWriteU30(&methods, 0)
			abcWriteU30(&methods, mnVoid)
			abcWriteU30(&methods, 0)
			methods.WriteByte(0)
		}
		a.methodsRaw = methods.Bytes()
		a.metadataRaw = []byte{0x00}

		var inst bytes.Buffer
		abcWriteU30(&inst, 2) // 2 classes
		for _, pair := range [][2]uint32{{mnDecoy, 6}, {mnLSM, 8}} {
			abcWriteU30(&inst, pair[0])
			abcWriteU30(&inst, mnObject)
			inst.WriteByte(0)
			abcWriteU30(&inst, 0)
			abcWriteU30(&inst, pair[1])
			abcWriteU30(&inst, 0)
		}
		a.instancesRaw = inst.Bytes()

		var cls bytes.Buffer
		writeTrait := func(mn uint32, kind byte, midx uint32) {
			abcWriteU30(&cls, mn)
			cls.WriteByte(kind)
			abcWriteU30(&cls, 0)
			abcWriteU30(&cls, midx)
		}
		// class 0 (DecoyManager)
		abcWriteU30(&cls, 7)
		abcWriteU30(&cls, 2)
		writeTrait(mnCache, 1, 0)
		writeTrait(mnSave, 1, 1)
		// class 1 (LoaderSavingManager)
		abcWriteU30(&cls, 9)
		if includeHasFileToSave {
			abcWriteU30(&cls, 4)
		} else {
			abcWriteU30(&cls, 3)
		}
		writeTrait(mnCache, 1, 2)
		writeTrait(mnSave, 1, 3)
		writeTrait(mnLoad, 1, 4)
		if includeHasFileToSave {
			writeTrait(mnHas, 2, 5)
		}
		a.classesRaw = cls.Bytes()

		var scr bytes.Buffer
		abcWriteU30(&scr, 1)
		abcWriteU30(&scr, 7)
		abcWriteU30(&scr, 0)
		a.scriptsRaw = scr.Bytes()

		decoyCode := []byte{0xD0, 0x30, 0x24, 0x42, 0x47}
		for i := uint32(0); i < 6; i++ {
			a.bodies = append(a.bodies, abcMethodBody{
				methodIdx: i, maxStack: 3, localCount: 3, initScopeDepth: 0, maxScopeDepth: 1,
				code: append([]byte(nil), decoyCode...), exceptionsRaw: []byte{0x00}, traitsRaw: []byte{0x00},
			})
		}
		return a.encode()
	}

	// Missing hasFileToSave MUST fail closed!
	if _, err := patchLoaderSavingManagerABC(buildTwoClassABC(false)); err == nil {
		t.Fatalf("expected error when hasFileToSave getter is missing on LoaderSavingManager")
	}

	// Complete LoaderSavingManager MUST patch ONLY class 1 methods and leave class 0 DecoyManager untouched!
	patched, err := patchLoaderSavingManagerABC(buildTwoClassABC(true))
	if err != nil {
		t.Fatalf("patchLoaderSavingManagerABC failed on valid 2-class ABC: %v", err)
	}
	re, err := parseABC(patched)
	if err != nil {
		t.Fatalf("re-parse patched 2-class ABC failed: %v", err)
	}
	wantDecoy := []byte{0xD0, 0x30, 0x24, 0x42, 0x47}
	if !bytes.Equal(re.bodies[0].code, wantDecoy) || !bytes.Equal(re.bodies[1].code, wantDecoy) {
		t.Fatalf("DecoyManager methods were unexpectedly modified: b0=%x b1=%x", re.bodies[0].code, re.bodies[1].code)
	}
	if !bytes.Equal(re.bodies[2].code, []byte{0x47}) || !bytes.Equal(re.bodies[3].code, []byte{0x47}) ||
		!bytes.Equal(re.bodies[4].code, []byte{0x20, 0x48}) || !bytes.Equal(re.bodies[5].code, []byte{0x27, 0x48}) {
		t.Fatalf("LoaderSavingManager methods not patched as expected")
	}
}

func buildMinimalSyntheticDDTLoadingSWF(t *testing.T, includeValidLSM bool) []byte {
	t.Helper()
	var swf bytes.Buffer
	// FWS v19, dummy length (filled at end), minimal RECT (nbits=0 -> 1 byte = 0x00), frameRate=25, frameCount=1
	swf.Write([]byte{'F', 'W', 'S', 19, 0, 0, 0, 0, 0x00, 0x00, 25, 1, 0})
	if includeValidLSM {
		var a abcParsed
		a.versionRaw = [4]byte{0x10, 0x00, 0x2E, 0x00}
		mnLSM := a.addPublicQName("com.pickgliss.loader", "LoaderSavingManager")
		mnObj := a.addPublicQName("", "Object")
		mnCache := a.addPublicQName("", "cacheFile")
		mnSave := a.addPublicQName("", "saveFilesToLocal")
		mnLoad := a.addPublicQName("", "loadCachedFile")
		mnHas := a.addPublicQName("", "hasFileToSave")
		mnVoid := a.addPublicQName("", "void")
		a.methodCount = 6
		var methods bytes.Buffer
		for i := 0; i < 6; i++ {
			abcWriteU30(&methods, 0)
			abcWriteU30(&methods, mnVoid)
			abcWriteU30(&methods, 0)
			methods.WriteByte(0)
		}
		a.methodsRaw = methods.Bytes()
		a.metadataRaw = []byte{0x00}
		var inst bytes.Buffer
		abcWriteU30(&inst, 1)
		abcWriteU30(&inst, mnLSM)
		abcWriteU30(&inst, mnObj)
		inst.WriteByte(0)
		abcWriteU30(&inst, 0)
		abcWriteU30(&inst, 4)
		abcWriteU30(&inst, 0)
		a.instancesRaw = inst.Bytes()
		var cls bytes.Buffer
		abcWriteU30(&cls, 5)
		abcWriteU30(&cls, 4)
		for _, tr := range []struct {
			mn   uint32
			kind byte
			idx  uint32
		}{{mnCache, 1, 0}, {mnSave, 1, 1}, {mnLoad, 1, 2}, {mnHas, 2, 3}} {
			abcWriteU30(&cls, tr.mn)
			cls.WriteByte(tr.kind)
			abcWriteU30(&cls, 0)
			abcWriteU30(&cls, tr.idx)
		}
		a.classesRaw = cls.Bytes()
		var scr bytes.Buffer
		abcWriteU30(&scr, 1)
		abcWriteU30(&scr, 5)
		abcWriteU30(&scr, 0)
		a.scriptsRaw = scr.Bytes()
		for i := uint32(0); i < 4; i++ {
			a.bodies = append(a.bodies, abcMethodBody{
				methodIdx: i, maxStack: 2, localCount: 2, initScopeDepth: 0, maxScopeDepth: 1,
				code: []byte{0xD0, 0x30, 0x47}, exceptionsRaw: []byte{0x00}, traitsRaw: []byte{0x00},
			})
		}
		var tagBody bytes.Buffer
		tagBody.Write([]byte{1, 0, 0, 0})
		tagBody.WriteString("com/pickgliss/loader/LoaderSavingManager")
		tagBody.WriteByte(0)
		tagBody.Write(a.encode())
		writeSWFLongTag(&swf, 82, tagBody.Bytes())
	} else {
		// Corrupted/unknown SWF without LoaderSavingManager tag
		writeSWFLongTag(&swf, 82, append([]byte{1, 0, 0, 0}, []byte("com/example/Unknown\x00bad")...))
	}
	swf.Write([]byte{0x00, 0x00}) // End tag
	out := swf.Bytes()
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(out)))
	return out
}

func TestBridgeDeliveryBoundGateAndFailClosedReload(t *testing.T) {
	validBootSWF := buildMinimalSyntheticDDTLoadingSWF(t, true)
	noLSMBootSWF := buildMinimalSyntheticDDTLoadingSWF(t, false)
	validSWF := buildMinimalSyntheticDDTLoadingSWF(t, true)
	brokenSWF := buildMinimalSyntheticDDTLoadingSWF(t, false)
	var serveBroken atomic.Bool
	var serveBrokenBoot atomic.Bool
	var serveNoLSMBoot atomic.Bool

	// Verify PatchBootLoaderSOL handles a valid SWF without LoaderSavingManager cleanly.
	noLSMRes, noLSMErr := PatchBootLoaderSOL(noLSMBootSWF)
	if noLSMErr != nil || noLSMRes == nil || noLSMRes.SOLDisabled || !bytes.Equal(noLSMRes.Bytes, noLSMBootSWF) {
		t.Fatalf("PatchBootLoaderSOL on non-LSM SWF unexpected result: res=%+v err=%v", noLSMRes, noLSMErr)
	}

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.ToLower(r.URL.Path) {
		case "/loading.swf":
			w.Header().Set("Content-Type", "application/x-shockwave-flash")
			switch {
			case serveBrokenBoot.Load():
				_, _ = w.Write([]byte("BAD_TRUNCATED_LOADING_SWF_0123456789"))
			case serveNoLSMBoot.Load():
				_, _ = w.Write(noLSMBootSWF)
			default:
				_, _ = w.Write(validBootSWF)
			}
		case "/ddt_loading.swf":
			w.Header().Set("Content-Type", "application/x-shockwave-flash")
			if serveBroken.Load() {
				_, _ = w.Write(brokenSWF)
			} else {
				_, _ = w.Write(validSWF)
			}
		case "/config.xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<root><config><FLASHSITE value="http://cdn.example/flash/"/><SITE value="http://cdn.example/"/><REQUEST_PATH value="http://req.example/"/><POLICY_FILES></POLICY_FILES></config></root>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upSrv.Close()

	cache := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{
		DiskDir:              t.TempDir(),
		AllowLoopbackForTest: true,
	})
	defer cache.FlushDiskWrites()
	const tok = "gate-tok"
	cacheSrv := httptest.NewServer(cache.Handler("/asset-cache", tok))
	defer cacheSrv.Close()

	bridge, err := StartClassicBridge(BridgeOptions{
		SharedAssetCacheURL:   cacheSrv.URL + "/asset-cache/" + cache.Token(),
		SharedAssetCacheToken: tok,
		EnableFlashSiteCache:  true,
		EnableMovieProxy:      true,
		EnableSOLDisable:      true,
		EnableTurboAMF3:       true, // synthetic SWF lacks CompressTextLoader -> must cleanly fall back to SOL-only!
		UsePerHostMoviePath:   true,
	})
	if err != nil {
		t.Fatalf("StartClassicBridge: %v", err)
	}
	defer bridge.Close()

	orig := &GameLaunchParams{
		MovieURL:  upSrv.URL + "/Loading.swf?user=u1&config=" + upSrv.URL + "/config.xml",
		FlashVars: "user=u1&config=" + upSrv.URL + "/config.xml",
		BaseURL:   upSrv.URL + "/",
	}

	// 1. Pre-Flight succeeds in SOL-only fallback (BaseURL & MovieURL MUST both be rewritten onto /m/<host>/)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	rw1, sum1, err := bridge.PrepareLoadAttempt(ctx, orig)
	cancel()
	if err != nil || !sum1.MovieProxied || !sum1.SOLPatchVerified || sum1.TurboCapable {
		t.Fatalf("expected SOL-only verified pre-flight, got sum=%+v err=%v", sum1, err)
	}
	if !strings.HasPrefix(rw1.MovieURL, bridge.ListenURL()+"/m/") || !strings.HasPrefix(rw1.BaseURL, bridge.ListenURL()+"/m/") {
		t.Fatalf("expected BOTH MovieURL & BaseURL rewritten onto /m/<host>/, got movie=%q base=%q", rw1.MovieURL, rw1.BaseURL)
	}
	if bridge.SOLDisabledActive() || bridge.TurboSWFActive() {
		t.Fatalf("delivery flags MUST remain false before Flash actually fetches DDT_Loading.swf")
	}

	// 2. 1st config.xml BEFORE DDT_Loading.swf delivery MUST NOT rewrite FLASHSITE (and MUST return Cache-Control: no-store)
	rCfg1, err := http.Get(bridge.ConfigURL())
	if err != nil || rCfg1.StatusCode != 200 {
		t.Fatalf("1st config.xml failed: %v", err)
	}
	cfg1Body, _ := io.ReadAll(rCfg1.Body)
	rCfg1.Body.Close()
	if rCfg1.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("config.xml must set Cache-Control: no-store, got %q", rCfg1.Header.Get("Cache-Control"))
	}
	if strings.Contains(string(cfg1Body), "/asset-cache/") {
		t.Fatalf("FLASHSITE must NOT be rewritten before patched DDT_Loading.swf is delivered! got: %s", string(cfg1Body))
	}

	// 2b. Deliver pinned patched Loading.swf -> must carry X-DDTHub-SOL=DISABLED,
	// patched LoaderSavingManager bodies, and MUST NOT prematurely activate FLASHSITE before DDT_Loading.swf!
	rBoot, err := http.Get(rw1.MovieURL)
	if err != nil || rBoot.StatusCode != 200 {
		t.Fatalf("GET Loading.swf failed: resp=%v err=%v", rBoot, err)
	}
	bootBody, _ := io.ReadAll(rBoot.Body)
	rBoot.Body.Close()
	if rBoot.Header.Get("X-DDTHub-SOL") != "DISABLED" || rBoot.Header.Get("Cache-Control") != "no-store" || string(bootBody[:3]) != "FWS" {
		t.Fatalf("expected patched Loading.swf with X-DDTHub-SOL=DISABLED and no-store, headers=%v", rBoot.Header)
	}
	if bridge.SOLDisabledActive() {
		t.Fatalf("SOLDisabledActive MUST still wait for DDT_Loading.swf after Loading.swf delivery")
	}

	// 3. Deliver pinned patched DDT_Loading.swf -> activates SOLDisabledActive!
	rDDT, err := http.Get(rw1.BaseURL + "DDT_Loading.swf")
	if err != nil || rDDT.StatusCode != 200 {
		t.Fatalf("GET DDT_Loading.swf failed: resp=%v err=%v", rDDT, err)
	}
	_, _ = io.ReadAll(rDDT.Body)
	rDDT.Body.Close()
	if rDDT.Header.Get("X-DDTHub-SOL") != "DISABLED" || !bridge.SOLDisabledActive() {
		t.Fatalf("expected X-DDTHub-SOL=DISABLED and SOLDisabledActive=true after delivery")
	}

	// 4. 2nd config.xml AFTER delivery MUST rewrite FLASHSITE!
	rCfg2, err := http.Get(bridge.ConfigURL())
	if err != nil || rCfg2.StatusCode != 200 {
		t.Fatalf("2nd config.xml failed: %v", err)
	}
	cfg2Body, _ := io.ReadAll(rCfg2.Body)
	rCfg2.Body.Close()
	if !strings.Contains(string(cfg2Body), "/asset-cache/") {
		t.Fatalf("expected FLASHSITE rewritten after DDT_Loading.swf delivery, got: %s", string(cfg2Body))
	}

	// 5. Simulate reload when upstream DDT_Loading.swf becomes unpatchable -> MUST FAIL CLOSED!
	serveBroken.Store(true)
	_, _ = cache.Clear()
	bridge.ResetLoadCycle()
	rw2, sum2, err := bridge.PrepareLoadAttempt(context.Background(), orig)
	if err != nil {
		t.Fatalf("PrepareLoadAttempt fail-closed should return fallback params without error, got: %v", err)
	}
	if sum2.MovieProxied || sum2.SOLPatchVerified || sum2.FallbackReason == "" {
		t.Fatalf("expected fail-closed fallback on broken SWF, got sum=%+v", sum2)
	}
	if rw2.BaseURL != orig.BaseURL || !strings.HasPrefix(rw2.MovieURL, upSrv.URL+"/Loading.swf") {
		t.Fatalf("fail-closed reload must restore original host MovieURL & BaseURL, got movie=%q base=%q", rw2.MovieURL, rw2.BaseURL)
	}
	// And config.xml MUST NOT rewrite FLASHSITE after fail-closed!
	rCfg3, _ := http.Get(bridge.ConfigURL())
	cfg3Body, _ := io.ReadAll(rCfg3.Body)
	rCfg3.Body.Close()
	if strings.Contains(string(cfg3Body), "/asset-cache/") {
		t.Fatalf("FLASHSITE must stay unrewritten after fail-closed reload! got: %s", string(cfg3Body))
	}

	// 6. Simulate corrupt Loading.swf while DDT_Loading.swf is healthy -> MUST ALSO FAIL CLOSED!
	serveBroken.Store(false)
	serveBrokenBoot.Store(true)
	_, _ = cache.Clear()
	bridge.ResetLoadCycle()
	rw3, sum3, err := bridge.PrepareLoadAttempt(context.Background(), orig)
	if err != nil {
		t.Fatalf("PrepareLoadAttempt broken Loading.swf error: %v", err)
	}
	if sum3.MovieProxied || sum3.SOLPatchVerified || !strings.HasPrefix(sum3.FallbackReason, "loading_patch_failed:") {
		t.Fatalf("expected fail-closed loading_patch_failed, got sum=%+v", sum3)
	}
	if rw3.BaseURL != orig.BaseURL || !strings.HasPrefix(rw3.MovieURL, upSrv.URL+"/Loading.swf") {
		t.Fatalf("broken Loading.swf fail-closed must preserve original URLs, got movie=%q base=%q", rw3.MovieURL, rw3.BaseURL)
	}

	// 7. Loading.swf without LoaderSavingManager (valid SWF) + valid DDT_Loading.swf -> passes cleanly!
	serveBrokenBoot.Store(false)
	serveNoLSMBoot.Store(true)
	_, _ = cache.Clear()
	bridge.ResetLoadCycle()
	rw4, sum4, err := bridge.PrepareLoadAttempt(context.Background(), orig)
	if err != nil || !sum4.MovieProxied || !sum4.SOLPatchVerified {
		t.Fatalf("expected valid Loading.swf without LSM to pass Pre-Flight, got sum=%+v err=%v", sum4, err)
	}
	rBoot4, err := http.Get(rw4.MovieURL)
	if err != nil || rBoot4.StatusCode != 200 {
		t.Fatalf("GET non-LSM Loading.swf failed: %v", err)
	}
	_, _ = io.ReadAll(rBoot4.Body)
	rBoot4.Body.Close()
	if rBoot4.Header.Get("X-DDTHub-SOL") != "" {
		t.Fatalf("expected empty X-DDTHub-SOL on SWF without LSM, got %q", rBoot4.Header.Get("X-DDTHub-SOL"))
	}
}
