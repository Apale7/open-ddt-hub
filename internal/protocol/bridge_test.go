package protocol

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func buildPlainDDTPacket(code uint16, clientID uint32, payload []byte) []byte {
	pktLen := DDTPacketHeaderSize + len(payload)
	buf := make([]byte, pktLen)
	binary.BigEndian.PutUint16(buf[0:2], DDTPacketMagic)
	binary.BigEndian.PutUint16(buf[2:4], uint16(pktLen))
	binary.BigEndian.PutUint16(buf[6:8], code)
	binary.BigEndian.PutUint32(buf[8:12], clientID)
	copy(buf[20:], payload)
	binary.BigEndian.PutUint16(buf[4:6], CalcDDTChecksum(buf))
	return buf
}

func encryptMockDDTPacket(plain []byte, key *[8]byte) []byte {
	out := make([]byte, len(plain))
	for i := 0; i < len(plain); i++ {
		if i > 0 {
			key[i%8] = (key[i%8] + out[i-1]) ^ byte(i)
			out[i] = (plain[i] ^ key[i%8]) + out[i-1]
		} else {
			out[0] = plain[0] ^ key[0]
		}
	}
	return out
}

func TestClassicTCPDecoderAgainstRealCapturedPackets(t *testing.T) {
	// Real encrypted packets captured from 7road Classic Server 4 (ddtjd-7road-road-2000.7road.net:9300)
	scPkt1, _ := hex.DecodeString("896459bf3078304c98991db8ddbe36c3e2d41ec8c1")
	csPkt2, _ := hex.DecodeString("896459c44382502c58191db8f2f9c2e302d49ec8dece4fb6")
	csPkt3, _ := hex.DecodeString("6e58783172baf77a0b50ca2a8b8a53f68d5028c3f3daed2c")
	csPkt4, _ := hex.DecodeString("e6e9ac09417aa32ffda90f670f40a782c241f65342db860fb7")

	// Synthetic encrypted LOGIN C->S #1 using DefaultDDTKey
	kDef := DefaultDDTKey
	csLogin := encryptMockDDTPacket(buildPlainDDTPacket(DDTCodeLogin, 0, []byte("secret_rsa_blob_must_be_redacted")), &kDef)

	var pkts []TCPPacket
	keyHit := false
	dec := NewClassicTCPDecoder("第二频道", func(p TCPPacket) {
		pkts = append(pkts, p)
	}, func(ch string) {
		keyHit = true
	})

	// 1. Feed LOGIN C->S #1 fragmented in 2 chunks
	dec.FeedCS(csLogin[:11])
	dec.FeedCS(csLogin[11:])

	// 2. Feed S->C #1 byte-by-byte to verify fragmented key recovery
	for i := range scPkt1 {
		dec.FeedSC(scPkt1[i : i+1])
	}
	if !keyHit || !dec.KeyRecovered() {
		t.Fatal("expected session key to be recovered from real Classic Server 4 S->C #1")
	}

	// 3. Glue 3 consecutive real C->S packets together (粘包) into a single FeedCS call!
	glued := append(append(append([]byte(nil), csPkt2...), csPkt3...), csPkt4...)
	dec.FeedCS(glued)

	if len(pkts) != 5 {
		t.Fatalf("expected 5 decoded packets (1 login + 1 S->C + 3 C->S), got %d", len(pkts))
	}

	// Verify LOGIN payload was redacted
	if pkts[0].Code != DDTCodeLogin || pkts[0].PayloadB64 != "" || !pkts[0].ChecksumOK {
		t.Fatalf("LOGIN packet not properly decoded/redacted: %+v", pkts[0])
	}
	// Verify S->C #1 (code=0x0050, len=21, checksum OK)
	if pkts[1].Direction != "S->C" || pkts[1].Code != 0x0050 || pkts[1].Length != 21 || !pkts[1].ChecksumOK {
		t.Fatalf("unexpected S->C #1: %+v", pkts[1])
	}
	// Verify C->S #2..#4 (0x00B0, 0x00DA with UserID 42680=0x0000A6B8, 0x00A1)
	wantCodes := []uint16{0x00B0, 0x00DA, 0x00A1}
	for i, want := range wantCodes {
		p := pkts[2+i]
		if p.Direction != "C->S" || p.Code != want || !p.ChecksumOK {
			t.Fatalf("C->S pkt[%d]: got code=0x%04X cksum=%v, want 0x%04X true", i, p.Code, p.ChecksumOK, want)
		}
	}
	rawUID, _ := base64.StdEncoding.DecodeString(pkts[3].PayloadB64)
	if len(rawUID) != 4 || binary.BigEndian.Uint32(rawUID) != 42680 {
		t.Fatalf("expected UserID 42680 (0x0000A6B8) in C->S 0x00DA payload, got %x", rawUID)
	}
}

func TestClassicBridgeEndToEndHTTPAndTCPStream(t *testing.T) {
	// 1. Start mock Classic Game TCP server
	sessionKey := [8]byte{0x12, 0x34, 0x56, 0x78, 0x9A, 0xBC, 0xDE, 0xF0}
	gameLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen mock game tcp: %v", err)
	}
	defer gameLn.Close()
	gameHost, gamePort, _ := net.SplitHostPort(gameLn.Addr().String())

	go func() {
		conn, err := gameLn.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buf := make([]byte, 512)
		n, err := conn.Read(buf)
		if err != nil || n < 20 {
			return
		}
		// Send 2 glued encrypted S->C packets (e.g., 0x0050 handshake + 0x005B wind/battle data)
		kSC := sessionKey
		p1 := encryptMockDDTPacket(buildPlainDDTPacket(0x0050, 0, []byte{0x00}), &kSC)
		p2 := encryptMockDDTPacket(buildPlainDDTPacket(0x005B, 42680, []byte{0x01, 0x02, 0x03, 0x04}), &kSC)
		_, _ = conn.Write(append(p1, p2...))
		// Read one post-login C->S packet before closing
		_, _ = conn.Read(buf)
	}()

	// 2. Start mock Classic HTTP Request server
	reqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch strings.ToLower(r.URL.Path) {
		case "/serverlist.ashx":
			_, _ = w.Write([]byte(`<Result value="true" AreaName="7road经典4区"><Item ID="2" Name="第二频道" IP="` + gameHost + `" Port="` + gamePort + `" State="2" Online="999"/></Result>`))
		case "/login.ashx":
			_, _ = w.Write([]byte(`<Result value="true" message="Success!"><Item ID="42680" UserName="classic_u" NickName="经典弹友" Grade="16" FightPower="883"/></Result>`))
		case "/consortialist.ashx":
			if r.URL.Query().Get("selfid") != "42680" || r.URL.Query().Get("key") != "sess_k_99" {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write(EncodeDDTZlib([]byte(`<Result value="true"><Item ConsortiaID="10" ConsortiaName="经典公会" Level="8"/></Result>`)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer reqSrv.Close()

	cfgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<?xml version="1.0"?><root><config><FLASHSITE value="http://ddts-cdnres.aiykj.com/flash/"/><REQUEST_PATH value="` + reqSrv.URL + `/"/><POLICY_FILES><file value="http://ddts-cdnres.aiykj.com/crossdomain.xml"/></POLICY_FILES></config></root>`))
	}))
	defer cfgSrv.Close()

	// 3. Start ClassicBridge (without port 843 in unit test)
	bridge, err := StartClassicBridge(BridgeOptions{EnableTCPRelay: true, BindPolicyPort843: false})
	if err != nil {
		t.Fatalf("StartClassicBridge: %v", err)
	}
	defer bridge.Close()

	var evMu sync.Mutex
	var events []StreamEvent
	evCh, unsub := bridge.Subscribe()
	defer unsub()
	go func() {
		for ev := range evCh {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
		}
	}()

	launch := &GameLaunchParams{
		MovieURL:  "http://s2000.ddt.7road.net/Loading.swf?user=u1&key=raw+tok/==&config=" + cfgSrv.URL + "/config.xml",
		FlashVars: "user=u1&key=raw+tok/==",
		BaseURL:   "http://s2000.ddt.7road.net/",
	}
	rewritten, err := bridge.RewriteLaunchParams(launch)
	if err != nil {
		t.Fatalf("RewriteLaunchParams: %v", err)
	}
	// Verify raw auth token in MovieURL was NOT re-encoded!
	if !strings.Contains(rewritten.MovieURL, "key=raw+tok/==") {
		t.Fatalf("auth token in MovieURL was mutated: %s", rewritten.MovieURL)
	}

	// Simulate Flash fetching /config.xml, /req/login.ashx, /req/serverlist.ashx
	for _, path := range []string{
		"/config.xml",
		"/req/login.ashx?selfid=42680&key=sess_k_99",
	} {
		r, err := http.Get(bridge.ListenURL() + path)
		if err != nil || r.StatusCode != 200 {
			t.Fatalf("GET %s failed: %v", path, err)
		}
		_, _ = io.ReadAll(r.Body)
		r.Body.Close()
	}

	// Fetch rewritten /req/serverlist.ashx and extract local TCP relay port
	r, err := http.Get(bridge.ListenURL() + "/req/serverlist.ashx")
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("GET serverlist.ashx failed: %v", err)
	}
	slBody, _ := io.ReadAll(r.Body)
	r.Body.Close()
	cl, err := ParseServerListXML(slBody)
	if err != nil || len(cl.Channels) != 1 || cl.Channels[0].IP != "127.0.0.1" {
		t.Fatalf("ServerList.ashx not rewritten to 127.0.0.1: %s", string(slBody))
	}
	localTCPAddr := net.JoinHostPort(cl.Channels[0].IP, net.JoinHostPort("", "")[1:])
	_ = localTCPAddr

	relayAddr := net.JoinHostPort("127.0.0.1", strings.TrimSpace(reBridgeAttrPort.FindStringSubmatch(string(slBody))[1]))

	// 4a. Test inline Flash socket policy on the relay port
	pConn, err := net.DialTimeout("tcp", relayAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial relay for policy: %v", err)
	}
	_, _ = pConn.Write([]byte("<policy-file-request/>\x00"))
	pResp, _ := io.ReadAll(pConn)
	pConn.Close()
	if !strings.Contains(string(pResp), "<allow-access-from") {
		t.Fatalf("expected inline socket policy, got %q", string(pResp))
	}

	// 4b. Simulate Flash game TCP connection through the relay
	gConn, err := net.DialTimeout("tcp", relayAddr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial relay for game: %v", err)
	}
	kDef := DefaultDDTKey
	_, _ = gConn.Write(encryptMockDDTPacket(buildPlainDDTPacket(DDTCodeLogin, 0, []byte("rsa_login_secret")), &kDef))
	// Read server's 2 encrypted packets
	tmp := make([]byte, 512)
	_, _ = gConn.Read(tmp)
	// Send one post-login C->S packet with sessionKey
	kCS := sessionKey
	_, _ = gConn.Write(encryptMockDDTPacket(buildPlainDDTPacket(0x00B0, 42680, []byte{0x00, 0x01}), &kCS))
	time.Sleep(100 * time.Millisecond)
	gConn.Close()

	time.Sleep(150 * time.Millisecond)

	// 5. Verify active read-only HTTP query works using passively captured selfid/key!
	activeRes, err := bridge.ActiveClient().QueryEndpoint(context.Background(), http.MethodGet, "consortialist.ashx", url.Values{"page": {"1"}})
	if err != nil || len(activeRes.Items) != 1 || activeRes.Items[0]["ConsortiaName"] != "经典公会" {
		t.Fatalf("active consortialist query failed: res=%+v err=%v", activeRes, err)
	}

	// 6. Verify unified stream emitted HTTP + TCP key recovery + decoded S->C & C->S packets!
	snap := bridge.Snapshot()
	if !snap.TCPKeyRecovered || snap.TCPPacketCount < 4 {
		t.Fatalf("expected TCP key recovery and >=4 decoded packets, got %+v", snap)
	}

	evMu.Lock()
	defer evMu.Unlock()
	var gotSC005B, gotCS00B0 bool
	for _, ev := range events {
		if ev.Type == EventTCPPacket {
			p := ev.Payload.(TCPPacket)
			if p.Direction == "S->C" && p.Code == 0x005B && p.ClientID == 42680 && p.ChecksumOK {
				gotSC005B = true
			}
			if p.Direction == "C->S" && p.Code == 0x00B0 && p.ClientID == 42680 && p.ChecksumOK {
				gotCS00B0 = true
			}
		}
	}
	if !gotSC005B || !gotCS00B0 {
		t.Fatalf("missing expected decoded bidirectional TCP stream events: sc005B=%v cs00B0=%v", gotSC005B, gotCS00B0)
	}
}

func TestClassicBridgeSecurePolicyAndUpstreamCookieReferer(t *testing.T) {
	var gotCfgCookie, gotCfgReferer string
	var gotReqCookie, gotReqReferer string

	reqSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReqCookie = r.Header.Get("Cookie")
		gotReqReferer = r.Header.Get("Referer")
		_, _ = w.Write([]byte(`<Result value="true"/>`))
	}))
	defer reqSrv.Close()

	cfgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCfgCookie = r.Header.Get("Cookie")
		gotCfgReferer = r.Header.Get("Referer")
		_, _ = w.Write([]byte(`<?xml version="1.0"?><root><config><REQUEST_PATH value="` + reqSrv.URL + `/"/></config></root>`))
	}))
	defer cfgSrv.Close()

	bridge, err := StartClassicBridge(BridgeOptions{
		EnableTCPRelay:    false,
		BindPolicyPort843: false,
		UpstreamReferer:   "https://app1105673153.qqopenapp.com/Default.aspx?pf=qqgame",
		UpstreamCookies: map[string]string{
			"127.0.0.1": "uin=o10001; skey=@testToken",
		},
	})
	if err != nil {
		t.Fatalf("StartClassicBridge: %v", err)
	}
	defer bridge.Close()

	// 1. Verify /crossdomain.xml includes secure="false" and site-control for HTTPS -> 127.0.0.1 Flash 19 sandbox
	cdResp, err := http.Get(bridge.ListenURL() + "/crossdomain.xml")
	if err != nil || cdResp.StatusCode != 200 {
		t.Fatalf("GET /crossdomain.xml failed: err=%v resp=%v", err, cdResp)
	}
	cdBody, _ := io.ReadAll(cdResp.Body)
	_ = cdResp.Body.Close()
	if !strings.Contains(string(cdBody), `secure="false"`) || !strings.Contains(string(cdBody), `permitted-cross-domain-policies="all"`) {
		t.Fatalf("expected secure=\"false\" & site-control in /crossdomain.xml, got: %s", string(cdBody))
	}
	if !strings.Contains(flashSocketPolicyXML, `secure="false"`) {
		t.Fatalf("expected secure=\"false\" in flashSocketPolicyXML, got: %s", flashSocketPolicyXML)
	}

	// 2. Verify Cookie & Referer passthrough on /config.xml and /req/*
	_, err = bridge.RewriteLaunchParams(&GameLaunchParams{
		MovieURL: "https://app1105673153.qqopenapp.com/Loading.swf?config=" + cfgSrv.URL + "/config.xml",
	})
	if err != nil {
		t.Fatalf("RewriteLaunchParams: %v", err)
	}

	for _, path := range []string{"/config.xml", "/req/ping.ashx"} {
		r, err := http.Get(bridge.ListenURL() + path)
		if err != nil || r.StatusCode != 200 {
			t.Fatalf("GET %s failed: err=%v resp=%v", path, err, r)
		}
		_, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
	}

	if gotCfgCookie != "uin=o10001; skey=@testToken" || gotCfgReferer != "https://app1105673153.qqopenapp.com/Default.aspx?pf=qqgame" {
		t.Fatalf("config.xml missing forwarded Cookie/Referer: cookie=%q referer=%q", gotCfgCookie, gotCfgReferer)
	}
	if gotReqCookie != "uin=o10001; skey=@testToken" || gotReqReferer != "https://app1105673153.qqopenapp.com/Default.aspx?pf=qqgame" {
		t.Fatalf("/req/ missing forwarded Cookie/Referer: cookie=%q referer=%q", gotReqCookie, gotReqReferer)
	}

	// 3. Verify subdomain cookie matching helper for channel sibling domains
	bridge.upstreamCookies = map[string]string{
		"qqopenapp.com":                "pf=qqgame; openid=ABC",
		"https://s1.qqopenapp.com/":    "sid=S1",
	}
	if got := bridge.lookupUpstreamCookie("https://quest.qqopenapp.com/config.xml"); got != "pf=qqgame; openid=ABC" {
		t.Fatalf("expected parent domain cookie match for sibling subdomain, got %q", got)
	}
	if got := bridge.lookupUpstreamCookie("https://s1.qqopenapp.com/config.xml"); got != "sid=S1" {
		t.Fatalf("expected exact origin cookie priority over parent domain, got %q", got)
	}
}

func TestBridgeIconPackPerfTracksSuccessAndFallback(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusOK)
	cache := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-DDTHub-Icons", "2")
		w.WriteHeader(int(status.Load()))
		_, _ = io.WriteString(w, "icons")
	}))
	defer cache.Close()
	bridge := &ClassicBridge{sharedCacheURL: cache.URL, cacheClient: cache.Client()}
	req := httptest.NewRequest(http.MethodGet, "/__ddthub_icon_pack", nil)
	bridge.handleIconPack(httptest.NewRecorder(), req)
	if sample := bridge.PerfStats(false).IconPack; sample != nil {
		t.Fatalf("unexpected sample with trace disabled: %+v", sample)
	}
	bridge.SetPerfTraceEnabled(true)
	result := httptest.NewRecorder()
	bridge.handleIconPack(result, req)
	if sample := bridge.PerfStats(false).IconPack; sample == nil || sample.Result != "ok" || sample.Icons != 2 ||
		sample.Bytes != 5 || sample.StartedMs == 0 || sample.TotalMs < sample.HeadersMs || result.Body.String() != "icons" {
		t.Fatalf("unexpected icon pack outcome: %+v, body=%q", sample, result.Body.String())
	}
	status.Store(http.StatusServiceUnavailable)
	result = httptest.NewRecorder()
	bridge.handleIconPack(result, req)
	if sample := bridge.PerfStats(false).IconPack; sample == nil || sample.Result != "cache_http_error" || result.Code != http.StatusOK || result.Body.Len() != 0 {
		t.Fatalf("unexpected icon pack fallback: %+v, status=%d body=%q", sample, result.Code, result.Body.String())
	}
	bridge.ResetPerfTrace()
	if sample := bridge.PerfStats(false).IconPack; sample != nil {
		t.Fatalf("unexpected sample after reset: %+v", sample)
	}
}

func TestBridgePerfStatsRecentTCPRingAndLastErr(t *testing.T) {
	b := &ClassicBridge{}
	b.SetPerfTraceEnabled(false)
	b.recordBridgeTCPPacket(TCPPacket{Direction: "C->S", Code: 100, Length: 24, ChecksumOK: true})
	if st := b.PerfStats(false); len(st.RecentTCP) != 0 {
		t.Fatalf("expected zero RecentTCP when perfTraceEnabled=false, got %d", len(st.RecentTCP))
	}

	b.SetPerfTraceEnabled(true)
	for i := 1; i <= 25; i++ {
		dir := "S->C"
		if i%2 == 1 {
			dir = "C->S"
		}
		b.recordBridgeTCPPacket(TCPPacket{
			Direction:  dir,
			Code:       uint16(i),
			Length:     uint16(20 + i),
			ChecksumOK: i%3 != 0,
		})
	}
	b.recordBridgeTCPErr("upstream->client", io.ErrUnexpectedEOF)

	st := b.PerfStats(false)
	if len(st.RecentTCP) != 20 {
		t.Fatalf("expected RecentTCP capped at 20, got %d", len(st.RecentTCP))
	}
	if st.RecentTCP[0].Code != 6 || st.RecentTCP[19].Code != 25 {
		t.Fatalf("expected ring to retain packets 6..25, got first=%d last=%d", st.RecentTCP[0].Code, st.RecentTCP[19].Code)
	}
	if st.RecentTCP[19].Dir != "C->S" || st.RecentTCP[19].Size != 45 || !st.RecentTCP[19].ChecksumOK {
		t.Fatalf("unexpected last RecentTCP event: %+v", st.RecentTCP[19])
	}
	if !strings.Contains(st.TCPLastErr, "upstream->client") || !strings.Contains(st.TCPLastErr, "unexpected EOF") {
		t.Fatalf("unexpected TCPLastErr: %q", st.TCPLastErr)
	}

	b.ResetPerfTrace()
	after := b.PerfStats(false)
	if len(after.RecentTCP) != 0 || after.TCPLastErr != "" {
		t.Fatalf("expected ResetPerfTrace to clear RecentTCP and TCPLastErr, got len=%d err=%q", len(after.RecentTCP), after.TCPLastErr)
	}
}
