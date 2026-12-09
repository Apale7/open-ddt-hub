package protocol

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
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
