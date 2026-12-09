package protocol

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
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

	nbits := int(patched[8] >> 3)
	p := 8 + (5+nbits*4+7)/8 + 4
	var sawLSM, sawAnalyzer, sawLoader bool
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
		case "com/pickgliss/loader/LoaderSavingManager":
			a, err := parseABC(abcBytes)
			if err != nil {
				t.Fatalf("re-parse patched LoaderSavingManager failed: %v", err)
			}
			// Verify the 4 patched bodies exist with expected opcodes and cleared exceptions,
			// while parseUpdate/loadFilesInLocal retain non-trivial bodies.
			var retVoidCnt, retNullCnt, retFalseCnt, preservedLongCnt int
			for _, mb := range a.bodies {
				switch {
				case bytes.Equal(mb.code, []byte{0x47}):
					if !bytes.Equal(mb.exceptionsRaw, []byte{0x00}) {
						t.Fatalf("method %d returnvoid still has exceptions %x", mb.methodIdx, mb.exceptionsRaw)
					}
					retVoidCnt++
				case bytes.Equal(mb.code, []byte{0x20, 0x48}):
					retNullCnt++
				case bytes.Equal(mb.code, []byte{0x27, 0x48}):
					retFalseCnt++
				case len(mb.code) > 100:
					preservedLongCnt++
				}
			}
			if retVoidCnt < 2 || retNullCnt < 1 || retFalseCnt < 1 || preservedLongCnt < 3 {
				t.Fatalf("unexpected LoaderSavingManager body counts: retVoid=%d retNull=%d retFalse=%d long=%d",
					retVoidCnt, retNullCnt, retFalseCnt, preservedLongCnt)
			}
			sawLSM = true
		}
	}
	if !sawAnalyzer || !sawLoader || !sawLSM {
		t.Fatalf("missing expected DoABC tags: analyzer=%v loader=%v lsm=%v", sawAnalyzer, sawLoader, sawLSM)
	}
}
