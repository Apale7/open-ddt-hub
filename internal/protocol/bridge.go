package protocol

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	EventConfigLoaded    = "config_loaded"
	EventPlayerProfile   = "player_profile"
	EventChannelList     = "channel_list"
	EventSessionCaptured = "session_captured"
	EventHTTPData        = "http_data"
	EventTCPConnected    = "tcp_connected"
	EventTCPKeyRecovered = "tcp_key_recovered"
	EventTCPPacket       = "tcp_packet"
	EventTCPClosed       = "tcp_closed"
)

const flashSocketPolicyXML = `<?xml version="1.0"?><!DOCTYPE cross-domain-policy SYSTEM "http://www.adobe.com/xml/dtds/cross-domain-policy.dtd"><cross-domain-policy><allow-access-from domain="*" to-ports="*" secure="false" /></cross-domain-policy>` + "\x00"

var (
	reBridgeConfigParam    = regexp.MustCompile(`(?i)([?&]|^)config=[^&]*`)
	reBridgeRequestPathTag = regexp.MustCompile(`(?i)(<REQUEST_PATH\b[^>]*\bvalue\s*=\s*["'])([^"']+)(["'])`)
	reBridgePolicyFilesTag = regexp.MustCompile(`(?i)(<POLICY_FILES\s*>)`)
	reBridgeServerItemTag  = regexp.MustCompile(`(?i)<Item\b[^>]*>`)
	reBridgeAttrIP         = regexp.MustCompile(`(?i)\bIP\s*=\s*["']([^"']+)["']`)
	reBridgeAttrPort       = regexp.MustCompile(`(?i)\bPort\s*=\s*["'](\d+)["']`)
	reBridgeAttrName       = regexp.MustCompile(`(?i)\bName\s*=\s*["']([^"']+)["']`)
)

// StreamEvent is the unified real-time protocol event pushed from ClassicBridge to the external GUI shell.
type StreamEvent struct {
	Source    string    `json:"source"` // "http" | "tcp"
	Type      string    `json:"type"`
	Endpoint  string    `json:"endpoint,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	Payload   any       `json:"payload"`
}

// BridgeSnapshot summarizes live ClassicBridge state for diagnostics and shell status endpoints.
type BridgeSnapshot struct {
	ListenURL           string         `json:"listen_url"`
	UpstreamConfigURL   string         `json:"upstream_config_url,omitempty"`
	UpstreamRequestPath string         `json:"upstream_request_path,omitempty"`
	ServerConfig        *ServerConfig  `json:"server_config,omitempty"`
	Channels            *ChannelList   `json:"channels,omitempty"`
	PlayerProfile       *PlayerProfile `json:"player_profile,omitempty"`
	Session             SessionAuth    `json:"session"`
	HTTPRequestCount    uint64         `json:"http_request_count"`
	TCPConnected        bool           `json:"tcp_connected"`
	TCPChannel          string         `json:"tcp_channel,omitempty"`
	TCPKeyRecovered     bool           `json:"tcp_key_recovered"`
	TCPPacketCount      uint64         `json:"tcp_packet_count"`
}

// ClassicBridge provides zero-system-intrusion localhost HTTP + TCP transparent proxying
// for 7road Classic DDTank (怀旧版弹弹堂). It never modifies game wire payloads, never touches
// Flash memory or OS drivers, and streams all decoded HTTP and TCP protocol data to subscribers.
type ClassicBridge struct {
	ln              net.Listener
	srv             *http.Server
	httpClient      *http.Client
	listenURL       string
	enableTCP       bool
	stopPolicy843   func()
	upstreamCookies map[string]string // optional channel URL/domain -> Cookie header (never logged or serialized)
	upstreamReferer string            // optional channel Referer for anti-hotlink config.xml/.ashx requests

	mu                  sync.RWMutex
	upstreamConfigURL   string
	upstreamRequestPath string
	serverConfig        *ServerConfig
	channels            *ChannelList
	profile             *PlayerProfile
	session             SessionAuth
	activeClient        *RequestClient
	httpCount           uint64
	tcpConnected        bool
	tcpChannel          string
	tcpKeyRecovered     bool
	tcpPacketCount      uint64

	relayMu   sync.Mutex
	relays    map[string]int          // "realIP:realPort" -> localPort
	relayLns  []net.Listener

	subMu       sync.RWMutex
	subscribers map[chan StreamEvent]struct{}
}

type BridgeOptions struct {
	HTTPClient        *http.Client
	EnableTCPRelay    bool              // default true when using StartClassicBridge
	BindPolicyPort843 bool              // best-effort bind 127.0.0.1:843 (inline port policy is always active)
	UpstreamCookies   map[string]string // optional URL/origin/host -> "k1=v1; k2=v2" captured from browser login
	UpstreamReferer   string            // optional Referer forwarded to upstream config.xml / .ashx
}

func StartClassicBridge(opts BridgeOptions) (*ClassicBridge, error) {
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen classic bridge: %w", err)
	}
	var ckCopy map[string]string
	if len(opts.UpstreamCookies) > 0 {
		ckCopy = make(map[string]string, len(opts.UpstreamCookies))
		for k, v := range opts.UpstreamCookies {
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			if k != "" && v != "" {
				ckCopy[k] = v
			}
		}
	}
	b := &ClassicBridge{
		ln:              ln,
		httpClient:      hc,
		listenURL:       "http://" + ln.Addr().String(),
		enableTCP:       opts.EnableTCPRelay,
		upstreamCookies: ckCopy,
		upstreamReferer: strings.TrimSpace(opts.UpstreamReferer),
		relays:          make(map[string]int),
		subscribers:     make(map[chan StreamEvent]struct{}),
	}

	if opts.EnableTCPRelay && opts.BindPolicyPort843 {
		if stopFn, err := startLocalSocketPolicy843(); err == nil {
			b.stopPolicy843 = stopFn
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/crossdomain.xml", b.handleCrossDomain)
	mux.HandleFunc("/config.xml", b.handleConfigXML)
	mux.HandleFunc("/req/", b.handleReqProxy)
	b.srv = &http.Server{Handler: mux}
	go func() { _ = b.srv.Serve(ln) }()

	return b, nil
}

func (b *ClassicBridge) ListenURL() string { return b.listenURL }
func (b *ClassicBridge) ConfigURL() string { return b.listenURL + "/config.xml" }

func (b *ClassicBridge) Close() error {
	if b.stopPolicy843 != nil {
		b.stopPolicy843()
	}
	b.relayMu.Lock()
	for _, rln := range b.relayLns {
		_ = rln.Close()
	}
	b.relayLns = nil
	b.relayMu.Unlock()

	if b.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return b.srv.Shutdown(ctx)
}

// RewriteLaunchParams extracts the upstream config.xml URL from launch params, configures the bridge,
// and surgically replaces ONLY the config= parameter so all auth tokens remain byte-for-byte untouched.
func (b *ClassicBridge) RewriteLaunchParams(launch *GameLaunchParams) (*GameLaunchParams, error) {
	if launch == nil {
		return nil, errors.New("launch params is nil")
	}
	upCfg := extractBridgeConfigURL(launch)
	if upCfg == "" {
		return nil, errors.New("could not extract config.xml URL from launch params")
	}
	b.mu.Lock()
	b.upstreamConfigURL = upCfg
	b.mu.Unlock()

	cp := *launch
	localCfg := b.ConfigURL()
	cp.MovieURL = replaceBridgeConfigParam(cp.MovieURL, localCfg)
	cp.FlashVars = replaceBridgeConfigParam(cp.FlashVars, localCfg)
	if !reBridgeConfigParam.MatchString(cp.MovieURL) && !reBridgeConfigParam.MatchString(cp.FlashVars) {
		if cp.FlashVars != "" {
			cp.FlashVars += "&"
		}
		cp.FlashVars += "config=" + localCfg
	}
	return &cp, nil
}

// ActiveClient returns a read-only RequestClient wired to upstream REQUEST_PATH and live captured SessionAuth.
func (b *ClassicBridge) ActiveClient() *RequestClient {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.activeClient
}

func (b *ClassicBridge) Session() SessionAuth {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.session
}

func (b *ClassicBridge) Snapshot() BridgeSnapshot {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return BridgeSnapshot{
		ListenURL:           b.listenURL,
		UpstreamConfigURL:   b.upstreamConfigURL,
		UpstreamRequestPath: b.upstreamRequestPath,
		ServerConfig:        b.serverConfig,
		Channels:            b.channels,
		PlayerProfile:       b.profile,
		Session:             b.session,
		HTTPRequestCount:    b.httpCount,
		TCPConnected:        b.tcpConnected,
		TCPChannel:          b.tcpChannel,
		TCPKeyRecovered:     b.tcpKeyRecovered,
		TCPPacketCount:      b.tcpPacketCount,
	}
}

// Subscribe registers a non-blocking real-time event subscriber channel.
func (b *ClassicBridge) Subscribe() (<-chan StreamEvent, func()) {
	ch := make(chan StreamEvent, 256)
	b.subMu.Lock()
	b.subscribers[ch] = struct{}{}
	b.subMu.Unlock()
	return ch, func() {
		b.subMu.Lock()
		delete(b.subscribers, ch)
		b.subMu.Unlock()
	}
}

func (b *ClassicBridge) emit(ev StreamEvent) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}
	b.subMu.RLock()
	for ch := range b.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
	b.subMu.RUnlock()
}

func (b *ClassicBridge) handleCrossDomain(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><cross-domain-policy><site-control permitted-cross-domain-policies="all"/><allow-access-from domain="*" secure="false" /><allow-http-request-headers-from domain="*" headers="*" secure="false" /></cross-domain-policy>`))
}

func (b *ClassicBridge) lookupUpstreamCookie(targetURL string) string {
	if len(b.upstreamCookies) == 0 {
		return ""
	}
	if exact := b.upstreamCookies[targetURL]; exact != "" {
		return exact
	}
	u, err := url.Parse(targetURL)
	if err != nil || u.Host == "" {
		return ""
	}
	targetHost := strings.ToLower(u.Hostname())
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	for _, key := range []string{origin + "/", origin, strings.ToLower(u.Host), targetHost} {
		if v := b.upstreamCookies[key]; v != "" {
			return v
		}
	}

	// Merge domain-matching cookies from any URL/host key in upstreamCookies.
	seen := make(map[string]bool)
	var pairs []string
	addHeader := func(raw string) {
		for _, seg := range strings.Split(raw, ";") {
			seg = strings.TrimSpace(seg)
			eq := strings.IndexByte(seg, '=')
			if eq <= 0 {
				continue
			}
			name := strings.TrimSpace(seg[:eq])
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			pairs = append(pairs, seg)
		}
	}
	for k, v := range b.upstreamCookies {
		kHost := ""
		if strings.Contains(k, "://") {
			if ku, kerr := url.Parse(k); kerr == nil {
				kHost = strings.ToLower(ku.Hostname())
			}
		} else {
			kHost = strings.ToLower(strings.TrimPrefix(k, "."))
		}
		if kHost == "" {
			continue
		}
		if targetHost == kHost || strings.HasSuffix(targetHost, "."+kHost) {
			addHeader(v)
		}
	}
	return strings.Join(pairs, "; ")
}

func (b *ClassicBridge) handleConfigXML(w http.ResponseWriter, r *http.Request) {
	b.mu.RLock()
	upCfg := b.upstreamConfigURL
	b.mu.RUnlock()
	if upCfg == "" {
		http.Error(w, "upstream config.xml not set", http.StatusServiceUnavailable)
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upCfg, nil)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	if b.upstreamReferer != "" {
		req.Header.Set("Referer", b.upstreamReferer)
	}
	if ck := b.lookupUpstreamCookie(upCfg); ck != "" {
		req.Header.Set("Cookie", ck)
	}
	resp, err := b.httpClient.Do(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	if cfg, err := ParseServerConfigXML(upCfg, raw); err == nil {
		b.mu.Lock()
		b.upstreamRequestPath = cfg.RequestPath
		b.serverConfig = cfg
		if b.activeClient == nil || b.activeClient.RequestBase() != cfg.RequestPath {
			rc := NewRequestClient(cfg.RequestPath, b.httpClient)
			rc.SetSessionProvider(b.Session)
			b.activeClient = rc
		}
		b.mu.Unlock()
		b.emit(StreamEvent{
			Source:   "http",
			Type:     EventConfigLoaded,
			Endpoint: "config.xml",
			Payload:  cfg,
		})
	}

	localReq := b.listenURL + "/req/"
	txt := string(raw)
	rewritten := reBridgeRequestPathTag.ReplaceAllString(txt, "${1}"+localReq+"${3}")
	policyTag := fmt.Sprintf(`<file value="%s/crossdomain.xml"/>`, b.listenURL)
	if !strings.Contains(rewritten, policyTag) {
		rewritten = reBridgePolicyFilesTag.ReplaceAllString(rewritten, "${1}\n      "+policyTag)
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_, _ = w.Write([]byte(rewritten))
}

func (b *ClassicBridge) handleReqProxy(w http.ResponseWriter, r *http.Request) {
	b.mu.RLock()
	upBase := b.upstreamRequestPath
	b.mu.RUnlock()
	if upBase == "" {
		http.Error(w, "upstream REQUEST_PATH not initialized", http.StatusServiceUnavailable)
		return
	}

	rel := strings.TrimPrefix(r.URL.Path, "/req/")
	target := upBase + rel
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}

	var reqBody []byte
	if r.Body != nil {
		reqBody, _ = io.ReadAll(r.Body)
		r.Body.Close()
	}

	// Passively capture live .ashx session credentials (selfid/userid/key)
	b.captureSessionFromRequest(r.URL.Query(), reqBody, r.Header.Get("Cookie"))

	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, target, bytes.NewReader(reqBody))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	for k, vals := range r.Header {
		low := strings.ToLower(k)
		if low == "host" || low == "content-length" || low == "connection" {
			continue
		}
		for _, v := range vals {
			upReq.Header.Add(k, v)
		}
	}
	if upReq.Header.Get("Referer") == "" && b.upstreamReferer != "" {
		upReq.Header.Set("Referer", b.upstreamReferer)
	}
	if upReq.Header.Get("Cookie") == "" {
		if ck := b.lookupUpstreamCookie(target); ck != "" {
			upReq.Header.Set("Cookie", ck)
		}
	}

	resp, err := b.httpClient.Do(upReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}

	outBody := respBody
	lowRel := strings.ToLower(rel)

	// Rewrite ServerList.ashx channel IP/Port to local transparent TCP relays
	if b.enableTCP && strings.HasSuffix(lowRel, "serverlist.ashx") && resp.StatusCode == http.StatusOK {
		if plainXML, wasZlib, err := DecodeDDTXML(respBody); err == nil && len(plainXML) > 0 {
			rewritten := b.rewriteServerListForTCP(string(plainXML))
			if wasZlib {
				outBody = EncodeDDTZlib([]byte(rewritten))
			} else {
				outBody = []byte(rewritten)
			}
		}
	}

	for k, vals := range resp.Header {
		low := strings.ToLower(k)
		if low == "content-length" || low == "transfer-encoding" || low == "connection" {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(outBody)))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(outBody)

	// Passively parse & stream HTTP data event to external shell
	b.tapHTTPResponse(rel, resp.StatusCode, respBody)
}

func (b *ClassicBridge) captureSessionFromRequest(query url.Values, body []byte, cookieHdr string) {
	formVals, _ := url.ParseQuery(string(body))
	lookup := func(keys ...string) string {
		for _, k := range keys {
			if v := strings.TrimSpace(query.Get(k)); v != "" {
				return v
			}
			if v := strings.TrimSpace(formVals.Get(k)); v != "" {
				return v
			}
		}
		return ""
	}
	selfID := lookup("selfid", "selfId")
	userID := lookup("userid", "userID", "userId")
	userName := lookup("username", "userName", "user")
	key := lookup("key", "Key")
	if selfID == "" && userID == "" && userName == "" && key == "" && cookieHdr == "" {
		return
	}

	changed := false
	b.mu.Lock()
	if selfID != "" && b.session.SelfID != selfID {
		b.session.SelfID = selfID
		changed = true
	}
	if userID != "" && b.session.UserID != userID {
		b.session.UserID = userID
		changed = true
	}
	if userName != "" && b.session.UserName != userName {
		b.session.UserName = userName
		changed = true
	}
	if key != "" && b.session.Key != key {
		b.session.Key = key
		b.session.HasKey = true
		changed = true
	}
	if cookieHdr != "" && b.session.CookieHeader != cookieHdr {
		b.session.CookieHeader = cookieHdr
	}
	if changed {
		b.session.CapturedAt = time.Now()
	}
	snapSess := b.session
	b.mu.Unlock()

	if changed {
		b.emit(StreamEvent{
			Source:  "http",
			Type:    EventSessionCaptured,
			Payload: snapSess,
		})
	}
}

func (b *ClassicBridge) tapHTTPResponse(rel string, status int, rawBody []byte) {
	b.mu.Lock()
	b.httpCount++
	b.mu.Unlock()

	if status != http.StatusOK || len(rawBody) == 0 {
		return
	}
	low := strings.ToLower(rel)

	switch {
	case strings.HasSuffix(low, "login.ashx"):
		if prof, err := ParseLoginProfileXML(rawBody); err == nil {
			b.mu.Lock()
			b.profile = prof
			if prof.ID != "" {
				if b.session.SelfID == "" {
					b.session.SelfID = prof.ID
				}
				if b.session.UserID == "" {
					b.session.UserID = prof.ID
				}
			}
			b.mu.Unlock()
			b.emit(StreamEvent{
				Source:   "http",
				Type:     EventPlayerProfile,
				Endpoint: rel,
				Payload:  prof,
			})
			return
		}

	case strings.HasSuffix(low, "serverlist.ashx"):
		if ch, err := ParseServerListXML(rawBody); err == nil {
			b.mu.Lock()
			b.channels = ch
			b.mu.Unlock()
			b.emit(StreamEvent{
				Source:   "http",
				Type:     EventChannelList,
				Endpoint: rel,
				Payload:  ch,
			})
			return
		}
	}

	if strings.HasSuffix(low, ".ashx") || strings.HasSuffix(low, ".xml") {
		if rec, err := ParseGenericXMLRecords(rel, rawBody); err == nil && (len(rec.Items) > 0 || len(rec.RootAttrs) > 0) {
			b.emit(StreamEvent{
				Source:   "http",
				Type:     EventHTTPData,
				Endpoint: rel,
				Payload:  rec,
			})
		}
	}
}

func (b *ClassicBridge) rewriteServerListForTCP(xmlText string) string {
	return reBridgeServerItemTag.ReplaceAllStringFunc(xmlText, func(tag string) string {
		ipM := reBridgeAttrIP.FindStringSubmatch(tag)
		portM := reBridgeAttrPort.FindStringSubmatch(tag)
		if len(ipM) < 2 || len(portM) < 2 {
			return tag
		}
		realAddr := net.JoinHostPort(ipM[1], portM[1])
		chName := ""
		if nm := reBridgeAttrName.FindStringSubmatch(tag); len(nm) >= 2 {
			chName = nm[1]
		}
		localPort, err := b.ensureTCPRelay(realAddr, chName)
		if err != nil {
			return tag
		}
		out := reBridgeAttrIP.ReplaceAllString(tag, `IP="127.0.0.1"`)
		out = reBridgeAttrPort.ReplaceAllString(out, fmt.Sprintf(`Port="%d"`, localPort))
		return out
	})
}

func (b *ClassicBridge) ensureTCPRelay(realAddr, channelName string) (int, error) {
	b.relayMu.Lock()
	if port, ok := b.relays[realAddr]; ok {
		b.relayMu.Unlock()
		return port, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.relayMu.Unlock()
		return 0, err
	}
	localPort := ln.Addr().(*net.TCPAddr).Port
	b.relays[realAddr] = localPort
	b.relayLns = append(b.relayLns, ln)
	b.relayMu.Unlock()

	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go b.handleTCPConn(c, realAddr, channelName)
		}
	}()
	return localPort, nil
}

func (b *ClassicBridge) handleTCPConn(clientConn net.Conn, realAddr, channelName string) {
	defer clientConn.Close()

	firstBuf := make([]byte, 4096)
	_ = clientConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, err := clientConn.Read(firstBuf)
	_ = clientConn.SetReadDeadline(time.Time{})
	if err != nil || n == 0 {
		return
	}
	initial := firstBuf[:n]
	if bytes.HasPrefix(initial, []byte("<policy-file-request/>")) {
		_, _ = clientConn.Write([]byte(flashSocketPolicyXML))
		return
	}

	upConn, err := net.DialTimeout("tcp", realAddr, 10*time.Second)
	if err != nil {
		return
	}
	defer upConn.Close()

	b.mu.Lock()
	b.tcpConnected = true
	b.tcpChannel = channelName
	b.tcpKeyRecovered = false
	b.mu.Unlock()

	b.emit(StreamEvent{
		Source: "tcp",
		Type:   EventTCPConnected,
		Payload: map[string]string{
			"channel": channelName,
			"remote":  realAddr,
		},
	})

	decoder := NewClassicTCPDecoder(
		channelName,
		func(pkt TCPPacket) {
			b.mu.Lock()
			b.tcpPacketCount++
			b.mu.Unlock()
			b.emit(StreamEvent{
				Source:   "tcp",
				Type:     EventTCPPacket,
				Endpoint: pkt.CodeHex,
				Payload:  pkt,
			})
		},
		func(ch string) {
			b.mu.Lock()
			b.tcpKeyRecovered = true
			b.mu.Unlock()
			b.emit(StreamEvent{
				Source: "tcp",
				Type:   EventTCPKeyRecovered,
				Payload: map[string]string{
					"channel": ch,
				},
			})
		},
	)

	if _, err := upConn.Write(initial); err != nil {
		return
	}
	decoder.FeedCS(initial)

	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		buf := make([]byte, 16384)
		for {
			rn, rerr := clientConn.Read(buf)
			if rn > 0 {
				chunk := append([]byte(nil), buf[:rn]...)
				if _, werr := upConn.Write(chunk); werr != nil {
					return
				}
				decoder.FeedCS(chunk)
			}
			if rerr != nil {
				return
			}
		}
	}()

	go func() {
		defer wg.Done()
		buf := make([]byte, 32768)
		for {
			rn, rerr := upConn.Read(buf)
			if rn > 0 {
				chunk := append([]byte(nil), buf[:rn]...)
				if _, werr := clientConn.Write(chunk); werr != nil {
					return
				}
				decoder.FeedSC(chunk)
			}
			if rerr != nil {
				return
			}
		}
	}()

	wg.Wait()

	b.mu.Lock()
	b.tcpConnected = false
	b.mu.Unlock()
	b.emit(StreamEvent{
		Source:  "tcp",
		Type:    EventTCPClosed,
		Payload: map[string]string{"channel": channelName},
	})
}

func startLocalSocketPolicy843() (func(), error) {
	ln, err := net.Listen("tcp", "127.0.0.1:843")
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
				buf := make([]byte, 64)
				_, _ = conn.Read(buf)
				_, _ = conn.Write([]byte(flashSocketPolicyXML))
			}(c)
		}
	}()
	return func() { _ = ln.Close() }, nil
}

// ExtractBridgeConfigURL resolves the upstream config.xml URL referenced by launch params.
func ExtractBridgeConfigURL(launch *GameLaunchParams) string {
	if launch == nil {
		return ""
	}
	return extractBridgeConfigURL(launch)
}

func extractBridgeConfigURL(launch *GameLaunchParams) string {
	for _, src := range []string{launch.FlashVars, queryOfURL(launch.MovieURL)} {
		if m := reBridgeConfigParam.FindString(src); m != "" {
			eq := strings.IndexByte(m, '=')
			if eq >= 0 {
				val := m[eq+1:]
				if unesc, err := url.QueryUnescape(val); err == nil && unesc != "" {
					val = unesc
				}
				return resolveBridgeRel(launch.BaseURL, val)
			}
		}
	}
	if launch.BaseURL != "" {
		return resolveBridgeRel(launch.BaseURL, "config.xml")
	}
	return ""
}

func replaceBridgeConfigParam(raw, newCfgURL string) string {
	if raw == "" {
		return ""
	}
	return reBridgeConfigParam.ReplaceAllStringFunc(raw, func(match string) string {
		prefix := ""
		if strings.HasPrefix(match, "?") || strings.HasPrefix(match, "&") {
			prefix = match[:1]
		}
		return prefix + "config=" + newCfgURL
	})
}

func queryOfURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.RawQuery
}

func resolveBridgeRel(baseStr, ref string) string {
	ref = strings.TrimSpace(ref)
	if strings.HasPrefix(strings.ToLower(ref), "http://") || strings.HasPrefix(strings.ToLower(ref), "https://") {
		return ref
	}
	if b, err := url.Parse(baseStr); err == nil && baseStr != "" {
		if u, err := url.Parse(ref); err == nil {
			return b.ResolveReference(u).String()
		}
	}
	return ref
}
