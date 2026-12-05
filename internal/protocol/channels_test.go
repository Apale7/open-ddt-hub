package protocol

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestChannelRegistry(t *testing.T) {
	chs := SupportedChannels()
	if len(chs) != 3 {
		t.Fatalf("expected 3 exposed channels (7road + qqgame + 4399), got %d: %+v", len(chs), chs)
	}
	if chs[0].ID != Channel7RoadClassic || chs[1].ID != ChannelQQGameClassic || chs[2].ID != Channel4399Classic {
		t.Fatalf("unexpected channel order/ids: %+v", chs)
	}

	qq, ok := ResolveChannel(ChannelQQGameClassic)
	if !ok {
		t.Fatalf("expected qqgame_classic to resolve")
	}
	if qq.AuthMode != AuthModeBrowserLogin || qq.RequiresServer || !qq.PasswordOptional {
		t.Fatalf("unexpected qqgame_classic metadata: %+v", qq)
	}
	if qq.EntryURL != QQGameClassicEntryURL {
		t.Fatalf("unexpected QQGame entry URL: %q", qq.EntryURL)
	}
	if !strings.Contains(qq.EntryURL, "appid=10985") {
		t.Fatalf("expected appid=10985 in QQGame entry URL: %q", qq.EntryURL)
	}

	c4399, ok := ResolveChannel(Channel4399Classic)
	if !ok {
		t.Fatalf("expected 4399_classic to resolve")
	}
	if c4399.Name != "4399怀旧版" || c4399.ShortName != "4399" ||
		c4399.AuthMode != AuthModeBrowserLogin || !c4399.RequiresServer || !c4399.PasswordOptional {
		t.Fatalf("unexpected 4399_classic metadata: %+v", c4399)
	}
	if c4399.DefaultServerKey != Default4399ClassicServerKey || len(c4399.DefaultServerKey) > 32 {
		t.Fatalf("unexpected 4399_classic default_server_key: %q", c4399.DefaultServerKey)
	}
	if len(c4399.Servers) < 2 {
		t.Fatalf("expected 4399_classic to expose at least 2 fallback servers, got %+v", c4399.Servers)
	}

	if NormalizeChannelID("") != Channel7RoadClassic {
		t.Fatalf("empty channel should normalize to 7road_classic")
	}
	if NormalizeChannelID("unknown_future_partner") != "unknown_future_partner" {
		t.Fatalf("unknown future channel ID must be preserved for forward extensibility")
	}

	full, short := ResolveChannelServerDisplay(ChannelQQGameClassic, QQGameClassicServerKey)
	if full != "QQ游戏大厅" || short != "腾讯" {
		t.Fatalf("unexpected QQGame server display: full=%q short=%q", full, short)
	}
	full7, short7 := ResolveChannelServerDisplay(Channel7RoadClassic, "classic_4")
	if full7 != "经典 4 区" || short7 != "4区" {
		t.Fatalf("unexpected 7road server display: full=%q short=%q", full7, short7)
	}
	full4399S1, short4399S1 := ResolveChannelServerDisplay(Channel4399Classic, "4399_s1")
	if !strings.Contains(full4399S1, "4399") || !strings.Contains(full4399S1, "1-2服") || short4399S1 != "4399 1-2服" {
		t.Fatalf("unexpected 4399 S1 display: full=%q short=%q", full4399S1, short4399S1)
	}
	full4399S3, short4399S3 := ResolveChannelServerDisplay(Channel4399Classic, "4399_s3")
	if !strings.Contains(full4399S3, "4399") || !strings.Contains(full4399S3, "3服") || short4399S3 != "4399 3服" {
		t.Fatalf("unexpected 4399 S3 display: full=%q short=%q", full4399S3, short4399S3)
	}

	if gotURL := ResolveChannelEntryURL(Channel4399Classic, "4399_s1"); gotURL != "https://web.4399.com/stat/togame.php?target=ddts&server_id=S1" {
		t.Fatalf("unexpected 4399 S1 entry URL: %q", gotURL)
	}
	if gotURL := ResolveChannelEntryURL(Channel4399Classic, "S3"); gotURL != "https://web.4399.com/stat/togame.php?target=ddts&server_id=S3" {
		t.Fatalf("unexpected 4399 S3 entry URL: %q", gotURL)
	}
	if gotURL := ResolveChannelEntryURL(ChannelQQGameClassic, QQGameClassicServerKey); gotURL != QQGameClassicEntryURL {
		t.Fatalf("unexpected QQGame entry URL: %q", gotURL)
	}

	cfg := ExtractBridgeConfigURL(&GameLaunchParams{
		MovieURL:  "https://app1105673153.qqopenapp.com/Loading.swf?user=u1&config=https://app1105673153.qqopenapp.com/config.xml",
		FlashVars: "user=u1&key=abc",
	})
	if cfg != "https://app1105673153.qqopenapp.com/config.xml" {
		t.Fatalf("unexpected extracted config URL: %q", cfg)
	}
}

func Test4399ClassicServersJSONPAndDynamicCacheFallback(t *testing.T) {
	// 1. Parse live-format JSONP including unicode escapes, closed server filtering, and ascending sort
	sampleJSONP := `cb({"server_status":1,"data":{` +
		`"S10":{"id":"S10","name":"\u301010\u670d\u3011","desc":"\u5168\u65b0\u5f00\u542f","is_open":"1"},` +
		`"S3":{"id":"S3","name":"\u30103\u670d\u3011","desc":"\u5f39\u738b\u4e89\u9738","is_open":"1","is_new":"1"},` +
		`"S2":{"id":"S2","name":"\u30102\u670d\u3011","desc":"\u5df2\u5173\u95ed","is_open":"0"},` +
		`"S1":{"id":"S1","name":"\u30101-2\u670d\u3011","desc":"\u521d\u5fc3\u542f\u822a","is_open":"1"}` +
		`},"max":1,"count":3,"default_server":"http:\/\/web.4399.com\/stat\/togame.php?target=ddts&server_id=S10","game":"ddts"})`

	srvs, defKey, maxPage, err := Parse4399ClassicServersJSONP([]byte(sampleJSONP))
	if err != nil {
		t.Fatalf("Parse4399ClassicServersJSONP failed: %v", err)
	}
	if maxPage != 1 || defKey != "4399_s10" {
		t.Fatalf("unexpected metadata: maxPage=%d defKey=%q", maxPage, defKey)
	}
	if len(srvs) != 3 {
		t.Fatalf("expected 3 open servers (S2 closed filtered), got %d: %+v", len(srvs), srvs)
	}
	if srvs[0].Key != "4399_s1" || srvs[1].Key != "4399_s3" || srvs[2].Key != "4399_s10" {
		t.Fatalf("expected ascending numeric server order [S1, S3, S10], got %+v", srvs)
	}
	if srvs[0].Name != "【1-2服】初心启航" || srvs[0].ShortName != "4399 1-2服" || srvs[0].PlayURL != "https://web.4399.com/stat/togame.php?target=ddts&server_id=S1" {
		t.Fatalf("unexpected parsed S1 option: %+v", srvs[0])
	}
	if srvs[2].Name != "【10服】全新开启" || srvs[2].ShortName != "4399 10服" || len(srvs[2].Key) > 32 {
		t.Fatalf("unexpected parsed S10 option: %+v", srvs[2])
	}

	// 2. Reject invalid JSONP / empty PHP array data cleanly
	for _, bad := range []string{"", "not jsonp", `cb({"server_status":1,"data":[]})`, `cb({"server_status":1,"data":{}})`} {
		if _, _, _, err := Parse4399ClassicServersJSONP([]byte(bad)); err == nil {
			t.Fatalf("expected parse error for bad payload %q", bad)
		}
	}

	// 3. Dynamic multi-page refresh + error fallback retains cache/static fallback cleanly
	failMode := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failMode {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		if r.URL.Query().Get("game") != "ddts" {
			t.Errorf("expected game=ddts query, got %q", r.URL.RawQuery)
		}
		page := r.URL.Query().Get("page")
		if page == "2" {
			_, _ = fmt.Fprint(w, `cb({"server_status":1,"data":{"S4":{"id":"S4","name":"【4服】","desc":"经典再续","is_open":"1"}},"max":2,"game":"ddts"})`)
			return
		}
		_, _ = fmt.Fprint(w, `cb({"server_status":1,"data":{"S3":{"id":"S3","name":"【3服】","desc":"弹王争霸","is_open":"1"},"S1":{"id":"S1","name":"【1-2服】","desc":"初心启航","is_open":"1"}},"max":2,"default_server":"https://web.4399.com/stat/togame.php?target=ddts&server_id=S4","game":"ddts"})`)
	}))
	defer ts.Close()

	restore := configure4399CacheForTest(ts.URL, ts.Client())
	defer restore()

	// Before refresh: built-in static fallback is immediately available
	fb := Classic4399Servers()
	if len(fb) != 2 || fb[0].Key != "4399_s1" || fb[1].Key != "4399_s3" {
		t.Fatalf("unexpected initial static fallback: %+v", fb)
	}

	// Refresh succeeds and merges page 1 + page 2 -> [S1, S3, S4]
	changed, err := Refresh4399ClassicServers(context.Background())
	if err != nil || !changed {
		t.Fatalf("expected successful refresh with changes, changed=%v err=%v", changed, err)
	}
	live := Classic4399Servers()
	if len(live) != 3 || live[2].Key != "4399_s4" || live[2].Name != "【4服】经典再续" {
		t.Fatalf("expected merged live servers with S4, got %+v", live)
	}
	if Default4399ClassicKey() != "4399_s4" {
		t.Fatalf("expected dynamic default key 4399_s4, got %q", Default4399ClassicKey())
	}

	// Subsequent upstream outage must preserve the previously cached server list
	failMode = true
	if _, err := Refresh4399ClassicServers(context.Background()); err == nil {
		t.Fatalf("expected error on upstream 502")
	}
	stillLive := Classic4399Servers()
	if len(stillLive) != 3 || stillLive[2].Key != "4399_s4" {
		t.Fatalf("expected cached servers preserved on upstream failure, got %+v", stillLive)
	}

	// Invalid selector rejected; valid future S8 selector resolved dynamically
	if _, ok := Resolve4399ClassicServer("not_a_server"); ok {
		t.Fatalf("expected invalid 4399 selector to be rejected")
	}
	s8, ok := Resolve4399ClassicServer("4399_s8")
	if !ok || s8.EndpointID != "S8" || s8.PlayURL != "https://web.4399.com/stat/togame.php?target=ddts&server_id=S8" {
		t.Fatalf("unexpected dynamic resolve for 4399_s8: ok=%v srv=%+v", ok, s8)
	}
}

func TestExtract4399GameBoxAndResolveExternalGameLaunch(t *testing.T) {
	shellHTML := `<html><body>
		<iframe name="userlog" src="https://record.4399.com/a.php?u=1"></iframe>
		<iframe id="game_box" name="game_box" src="http://login.ddts.aiykj.com/4399/Auth?username=u1&amp;time=123&amp;flag=abc&amp;cm=1&amp;server=S1"></iframe>
	</body></html>`
	gotBox := Extract4399GameBoxURL(shellHTML, "https://web.4399.com/stat/togame.php?target=ddts&server_id=S1")
	wantBox := "http://login.ddts.aiykj.com/4399/Auth?username=u1&time=123&flag=abc&cm=1&server=S1"
	if gotBox != wantBox {
		t.Fatalf("Extract4399GameBoxURL = %q, want %q", gotBox, wantBox)
	}

	// Simulate pure-HTTP 4399 Auth -> 302 -> Default.aspx with Set-Cookie and SWFObject 1.5 addVariable
	var srvURL string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/4399/Auth":
			http.SetCookie(w, &http.Cookie{Name: "aiykj_sid", Value: "sid_999", Path: "/"})
			http.Redirect(w, r, srvURL+"/s1/Default.aspx?ticket=ok", http.StatusFound)
		case "/s1/Default.aspx":
			if !strings.Contains(r.Header.Get("Cookie"), "aiykj_sid=sid_999") {
				t.Errorf("expected redirected Default.aspx to carry aiykj_sid cookie, got %q", r.Header.Get("Cookie"))
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<html><head><script>
				var so = new SWFObject("%s/s1/Loading.swf?v=1", "ddt", "1000", "600", "10", "#000000");
				so.addVariable("user", "p4399");
				so.addVariable("key", "k123");
				so.addVariable("config", "%s/s1/config.xml");
			</script></head><body></body></html>`, srvURL, srvURL)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	srvURL = ts.URL

	seed := map[string]string{
		"https://web.4399.com/": "Pauth=seeded_auth",
		"4399.com":              "Pauth=seeded_auth",
	}
	params, mergedCookies, trace, finalURL, err := ResolveExternalGameLaunch(
		context.Background(),
		srvURL+"/4399/Auth?username=u1&server=S1",
		"https://web.4399.com/stat/togame.php?target=ddts&server_id=S1",
		seed,
	)
	if err != nil {
		t.Fatalf("ResolveExternalGameLaunch failed: err=%v trace=%v", err, trace)
	}
	if params == nil || !strings.Contains(params.MovieURL, "/s1/Loading.swf") {
		t.Fatalf("unexpected resolved params: %+v", params)
	}
	if !strings.Contains(params.FlashVars, "user=p4399") || !strings.Contains(params.FlashVars, "config=") {
		t.Fatalf("expected SWFObject addVariable flashvars extracted, got %q", params.FlashVars)
	}
	if !strings.Contains(finalURL, "/s1/Default.aspx") {
		t.Fatalf("unexpected finalURL: %q", finalURL)
	}
	if !strings.Contains(mergedCookies[srvURL+"/"], "aiykj_sid=sid_999") {
		t.Fatalf("expected new Set-Cookie from Auth merged into cookieMap, got %+v", mergedCookies)
	}
	if mergedCookies["4399.com"] != "Pauth=seeded_auth" {
		t.Fatalf("expected seeded 4399.com cookie preserved, got %+v", mergedCookies)
	}
}

func TestResolveClassicServerAndURLMapping(t *testing.T) {
	// Verify both ddt.wan.com and ddts.wan.com official Classic server play IDs resolve cleanly.
	cases := []struct {
		selector string
		wantKey  string
	}{
		{"4048", "classic_1_3"},
		{"6659", "classic_1_3"},
		{"8665", "classic_1_3"},
		{"11072", "classic_1_3"},
		{"11140", "classic_4"},
		{"11141", "classic_4"},
		{"11308", "classic_5"},
		{"11309", "classic_5"},
		{"经典一区", "classic_1_3"},
		{"经典四区", "classic_4"},
		{"经典五区", "classic_5"},
	}
	for _, tc := range cases {
		srv, ok := ResolveClassicServer(tc.selector)
		if !ok || srv.Key != tc.wantKey {
			t.Fatalf("ResolveClassicServer(%q) = (%+v, %v), want key %q", tc.selector, srv, ok, tc.wantKey)
		}
	}

	urlCases := []struct {
		rawURL     string
		wantOK     bool
		wantCh     string
		wantSrvKey string
	}{
		{"{http://www.wan.com/game/play/id/8665.html?username=u1&pwd=secret}", true, Channel7RoadClassic, "classic_1_3"},
		{"https://www.wan.com/game/play/id/11072.html", true, Channel7RoadClassic, "classic_1_3"},
		{"{http://www.wan.com/game/play/id/11140.html?username=u2}", true, Channel7RoadClassic, "classic_4"},
		{"https://www.wan.com/game/play/id/11141.html", true, Channel7RoadClassic, "classic_4"},
		{"{http://www.wan.com/game/play/id/11308.html?username=u3}", true, Channel7RoadClassic, "classic_5"},
		{"https://www.wan.com/game/play/id/11309.html", true, Channel7RoadClassic, "classic_5"},
		{"{http://web.4399.com/stat/togame.php?target=ddts&server_id=S1&_tg=1}", true, Channel4399Classic, "4399_s1"},
		{"https://web.4399.com/stat/togame.php?target=ddts&server_id=S3", true, Channel4399Classic, "4399_s3"},
		{"https://minigame.qq.com/plat/social_hall/app_frame/index_v4.html?appid=10985&hall=5.16", true, ChannelQQGameClassic, QQGameClassicServerKey},
		{"http://www.wan.com/game/play/id/99999.html", false, "", ""},
		{"https://web.4399.com/stat/togame.php?target=othergame&server_id=S1", false, "", ""},
		{"not-a-url", false, "", ""},
	}
	for _, tc := range urlCases {
		got, ok := ResolveClassicURL(tc.rawURL)
		if ok != tc.wantOK {
			t.Fatalf("ResolveClassicURL(%q) ok=%v, want %v (got=%+v)", tc.rawURL, ok, tc.wantOK, got)
		}
		if tc.wantOK {
			if got.Channel != tc.wantCh || got.ServerKey != tc.wantSrvKey {
				t.Fatalf("ResolveClassicURL(%q) = (%q, %q), want (%q, %q)", tc.rawURL, got.Channel, got.ServerKey, tc.wantCh, tc.wantSrvKey)
			}
			if strings.Contains(got.BaseURL, "pwd=") || strings.Contains(got.BaseURL, "username=") {
				t.Fatalf("ResolveClassicURL leaked query credentials into BaseURL: %q", got.BaseURL)
			}
		}
	}
}
