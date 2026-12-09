package protocol

import (
	"bytes"
	"context"
	"encoding/json"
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
	"sync/atomic"
	"time"
)

const (
	EventConfigLoaded    = "config_loaded"
	EventLoadBoostHint   = "load_boost_hint"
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
	reBridgeConfigParam     = regexp.MustCompile(`(?i)([?&]|^)config=[^&]*`)
	reBridgeRequestPathTag  = regexp.MustCompile(`(?i)(<REQUEST_PATH\b[^>]*\bvalue\s*=\s*["'])([^"']+)(["'])`)
	reBridgeFlashSiteTag    = regexp.MustCompile(`(?i)(<FLASHSITE\b[^>]*\bvalue\s*=\s*["'])([^"']+)(["'])`)
	reBridgeSiteTag         = regexp.MustCompile(`(?i)(<SITE\b[^>]*\bvalue\s*=\s*["'])([^"']+)(["'])`)
	reBridgeResourceSiteTag = regexp.MustCompile(`(?i)(<RESOURCE_SITE\b[^>]*\bvalue\s*=\s*["'])([^"']+)(["'])`)
	reBridgePolicyFilesTag  = regexp.MustCompile(`(?i)(<POLICY_FILES\s*>)`)
	reBridgeServerItemTag   = regexp.MustCompile(`(?i)<Item\b[^>]*>`)
	reBridgeAttrIP          = regexp.MustCompile(`(?i)\bIP\s*=\s*["']([^"']+)["']`)
	reBridgeAttrPort        = regexp.MustCompile(`(?i)\bPort\s*=\s*["'](\d+)["']`)
	reBridgeAttrName        = regexp.MustCompile(`(?i)\bName\s*=\s*["']([^"']+)["']`)
)

type httpTapMode uint8

const (
	tapModeSkip httpTapMode = iota
	tapModeFull
	tapModeTemplateLight
)

type httpTapJob struct {
	rel     string
	rawBody []byte
	mode    httpTapMode
}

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
	ln                       net.Listener
	srv                      *http.Server
	httpClient               *http.Client
	cacheClient              *http.Client
	listenURL                string
	enableTCP                bool
	stopPolicy843            func()
	upstreamCookies          map[string]string // optional channel URL/domain -> Cookie header (never logged or serialized)
	upstreamReferer          string            // optional channel Referer for anti-hotlink config.xml/.ashx requests
	sharedCacheURL           string            // e.g. http://127.0.0.1:<shellPort>/asset-cache/<capToken>
	sharedCacheOrigin        string            // e.g. http://127.0.0.1:<shellPort> (for /crossdomain.xml)
	sharedCacheToken         string            // X-DDTHub-Token for internal register/fetch calls
	enableFlashSiteCache     bool
	enableMovieProxy         bool
	enableTurboAMF3          bool
	turboSWFReady            atomic.Bool
	httpXMLTapAll            bool
	enableStreamerCatalogTap bool
	rawStreamTapCount        atomic.Int32
	configFetchCount         atomic.Int32

	regMu             sync.Mutex
	registeredOrigins map[string]bool

	tapMu     sync.Mutex
	tapClosed bool
	tapCh     chan httpTapJob
	tapDone   chan struct{}

	mu                  sync.RWMutex
	upstreamConfigURL   string
	upstreamMovieBase   string
	movieIsHTTPS        bool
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

	relayMu  sync.Mutex
	relays   map[string]int // "realIP:realPort" -> localPort
	relayLns []net.Listener

	subMu       sync.RWMutex
	subscribers map[chan StreamEvent]struct{}
}

type BridgeOptions struct {
	HTTPClient               *http.Client
	EnableTCPRelay           bool              // default true when using StartClassicBridge
	BindPolicyPort843        bool              // best-effort bind 127.0.0.1:843 (inline port policy is always active)
	UpstreamCookies          map[string]string // optional URL/origin/host -> "k1=v1; k2=v2" captured from browser login
	UpstreamReferer          string            // optional Referer forwarded to upstream config.xml / .ashx
	HTTPXMLTapAll            bool              // if true, parse every .xml/.ashx for EventHTTPData (legacy behavior); default false uses allowlist
	EnableStreamerCatalogTap bool              // if true, also parse loadmapsitems/loadallmaps/balllist & lightweight templatealllist
	SharedAssetCacheURL      string            // optional main-shell /asset-cache/<token> base URL for cross-worker reuse
	SharedAssetCacheToken    string            // optional X-DDTHub-Token for internal /register & /fetch calls
	EnableFlashSiteCache     bool              // if true and SharedAssetCacheURL is set, proxy HTTP FLASHSITE/SITE via main shell cache
	EnableMovieProxy         bool              // if true and SharedAssetCacheURL is set, proxy & cache HTTP Loading.swf / DDT_Loading.swf locally
	EnableTurboAMF3          bool              // experimental: patch DDT_Loading.swf CompressTextLoader in memory & serve AMF3 for heavy XMLs (with automatic fallback)
}

func newBridgeHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		MaxConnsPerHost:       32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   15 * time.Second,
	}
}

func newLocalCacheHTTPClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 nil, // NEVER route 127.0.0.1 IPC through system proxy
		DialContext:           (&net.Dialer{Timeout: 3 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   30 * time.Second,
	}
}

func StartClassicBridge(opts BridgeOptions) (*ClassicBridge, error) {
	hc := opts.HTTPClient
	if hc == nil {
		hc = newBridgeHTTPClient()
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
	cacheURL := strings.TrimRight(strings.TrimSpace(opts.SharedAssetCacheURL), "/")
	cacheOrigin := ""
	if cacheURL != "" {
		if orig, ok := NormalizeAssetOrigin(cacheURL); ok {
			cacheOrigin = orig
		} else {
			cacheURL = ""
		}
	}
	b := &ClassicBridge{
		ln:                       ln,
		httpClient:               hc,
		listenURL:                "http://" + ln.Addr().String(),
		enableTCP:                opts.EnableTCPRelay,
		upstreamCookies:          ckCopy,
		upstreamReferer:          strings.TrimSpace(opts.UpstreamReferer),
		sharedCacheURL:           cacheURL,
		sharedCacheOrigin:        cacheOrigin,
		sharedCacheToken:         strings.TrimSpace(opts.SharedAssetCacheToken),
		enableFlashSiteCache:     opts.EnableFlashSiteCache && cacheURL != "",
		enableMovieProxy:         (opts.EnableMovieProxy || opts.EnableTurboAMF3) && cacheURL != "",
		enableTurboAMF3:          opts.EnableTurboAMF3 && cacheURL != "",
		httpXMLTapAll:            opts.HTTPXMLTapAll,
		enableStreamerCatalogTap: opts.EnableStreamerCatalogTap,
		registeredOrigins:        make(map[string]bool),
		tapCh:                    make(chan httpTapJob, 64),
		tapDone:                  make(chan struct{}),
		relays:                   make(map[string]int),
		subscribers:              make(map[chan StreamEvent]struct{}),
	}
	if cacheURL != "" {
		b.cacheClient = newLocalCacheHTTPClient()
	}
	go b.tapLoop()

	if opts.EnableTCPRelay && opts.BindPolicyPort843 {
		if stopFn, err := startLocalSocketPolicy843(); err == nil {
			b.stopPolicy843 = stopFn
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/crossdomain.xml", b.handleCrossDomain)
	mux.HandleFunc("/config.xml", b.handleConfigXML)
	mux.HandleFunc("/movie/", b.handleMovieProxy)
	mux.HandleFunc("/req/", b.handleReqProxy)
	b.srv = &http.Server{Handler: mux}
	go func() { _ = b.srv.Serve(ln) }()

	return b, nil
}

// TurboSWFActive reports whether the experimental Turbo AMF3 SWF patch succeeded for this bridge session.
func (b *ClassicBridge) TurboSWFActive() bool {
	if b == nil {
		return false
	}
	return b.turboSWFReady.Load()
}

// ResetLoadCycle clears per-boot counters (e.g. on explicit movie reload) so load-phase hints re-arm cleanly.
func (b *ClassicBridge) ResetLoadCycle() {
	if b == nil {
		return
	}
	b.configFetchCount.Store(0)
	b.turboSWFReady.Store(false)
}

// SetRawStreamTap increments or decrements the reference count of external raw-stream listeners.
// When > 0, ClassicBridge temporarily enables full EventHTTPData XML parsing for external consumers.
func (b *ClassicBridge) SetRawStreamTap(active bool) {
	if b == nil {
		return
	}
	if active {
		b.rawStreamTapCount.Add(1)
		return
	}
	for {
		cur := b.rawStreamTapCount.Load()
		if cur <= 0 {
			return
		}
		if b.rawStreamTapCount.CompareAndSwap(cur, cur-1) {
			return
		}
	}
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

	var srvErr error
	if b.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srvErr = b.srv.Shutdown(ctx)
	}

	b.tapMu.Lock()
	if !b.tapClosed {
		b.tapClosed = true
		close(b.tapCh)
	}
	b.tapMu.Unlock()
	if b.tapDone != nil {
		<-b.tapDone
	}
	return srvErr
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
	movieHTTPS := strings.HasPrefix(strings.ToLower(strings.TrimSpace(launch.MovieURL)), "https://")
	var movieBase string
	var rewrittenMovieURL string
	if b.enableMovieProxy && !movieHTTPS && b.lookupUpstreamCookie(launch.MovieURL) == "" {
		if mu, mErr := url.Parse(strings.TrimSpace(launch.MovieURL)); mErr == nil && strings.EqualFold(mu.Scheme, "http") && mu.Host != "" {
			lowPath := strings.ToLower(mu.Path)
			if strings.HasSuffix(lowPath, "/loading.swf") || lowPath == "loading.swf" {
				lastSlash := strings.LastIndexByte(mu.Path, '/')
				dirPath := "/"
				fileName := "Loading.swf"
				if lastSlash >= 0 {
					dirPath = mu.Path[:lastSlash+1]
					fileName = mu.Path[lastSlash+1:]
				}
				movieBase = "http://" + mu.Host + dirPath
				rewrittenMovieURL = b.listenURL + "/movie/" + fileName
				if mu.RawQuery != "" {
					rewrittenMovieURL += "?" + mu.RawQuery
				}
			}
		}
	}
	b.mu.Lock()
	b.upstreamConfigURL = upCfg
	b.upstreamMovieBase = movieBase
	b.movieIsHTTPS = movieHTTPS
	b.mu.Unlock()

	cp := *launch
	if rewrittenMovieURL != "" {
		cp.MovieURL = rewrittenMovieURL
	}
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
	_, _ = w.Write([]byte(FlashCrossDomainPolicyXML))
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

func (b *ClassicBridge) registerSharedCacheOrigins(ctx context.Context, rawURLs ...string) bool {
	if b.sharedCacheURL == "" || b.cacheClient == nil {
		return false
	}
	var toReg []string
	b.regMu.Lock()
	for _, raw := range rawURLs {
		orig, ok := NormalizeAssetOrigin(raw)
		if !ok {
			continue
		}
		if !b.registeredOrigins[orig] {
			toReg = append(toReg, orig)
		}
	}
	b.regMu.Unlock()
	if len(toReg) == 0 {
		return true
	}

	payload, err := json.Marshal(struct {
		Origins []string `json:"origins"`
	}{Origins: toReg})
	if err != nil {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, b.sharedCacheURL+"/register", bytes.NewReader(payload))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	if b.sharedCacheToken != "" {
		req.Header.Set("X-DDTHub-Token", b.sharedCacheToken)
	}
	resp, err := b.cacheClient.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	b.regMu.Lock()
	for _, orig := range toReg {
		b.registeredOrigins[orig] = true
	}
	b.regMu.Unlock()
	return true
}

func (b *ClassicBridge) fetchViaSharedCache(ctx context.Context, kind, upstreamURL, referer string) (body []byte, contentType string, cacheStatus string, statusCode int, ok bool) {
	if b.sharedCacheURL == "" || b.cacheClient == nil {
		return nil, "", "", 0, false
	}
	endpoint := b.sharedCacheURL + "/fetch?kind=" + url.QueryEscape(kind) + "&url=" + url.QueryEscape(upstreamURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "", "", 0, false
	}
	if b.sharedCacheToken != "" {
		req.Header.Set("X-DDTHub-Token", b.sharedCacheToken)
	}
	if referer != "" {
		req.Header.Set("X-DDTHub-Referer", referer)
	}
	resp, err := b.cacheClient.Do(req)
	if err != nil {
		return nil, "", "", 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, "", "", resp.StatusCode, false
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil || len(raw) == 0 {
		return nil, "", "", resp.StatusCode, false
	}
	return raw, resp.Header.Get("Content-Type"), resp.Header.Get("X-DDTHub-Cache"), resp.StatusCode, true
}

func (b *ClassicBridge) handleConfigXML(w http.ResponseWriter, r *http.Request) {
	b.mu.RLock()
	upCfg := b.upstreamConfigURL
	movieIsHTTPS := b.movieIsHTTPS
	b.mu.RUnlock()
	if upCfg == "" {
		http.Error(w, "upstream config.xml not set", http.StatusServiceUnavailable)
		return
	}

	var raw []byte
	ck := b.lookupUpstreamCookie(upCfg)
	if b.sharedCacheURL != "" && ck == "" && b.registerSharedCacheOrigins(r.Context(), upCfg) {
		if cached, _, _, _, ok := b.fetchViaSharedCache(r.Context(), AssetKindConfig, upCfg, b.upstreamReferer); ok {
			raw = cached
		}
	}
	if len(raw) == 0 {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upCfg, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		req.Header.Set("User-Agent", DefaultUserAgent)
		if b.upstreamReferer != "" {
			req.Header.Set("Referer", b.upstreamReferer)
		}
		if ck != "" {
			req.Header.Set("Cookie", ck)
		}
		resp, err := b.httpClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		var readErr error
		raw, readErr = io.ReadAll(resp.Body)
		if readErr != nil {
			http.Error(w, readErr.Error(), http.StatusBadGateway)
			return
		}
	}

	var parsedCfg *ServerConfig
	if cfg, err := ParseServerConfigXML(upCfg, raw); err == nil {
		parsedCfg = cfg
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

	// Pre-register REQUEST_PATH (Layer 2) and optionally FLASHSITE/SITE/RESOURCE_SITE (Layer 3)
	// synchronously before replying so Flash's immediate asset requests are authorized with zero race.
	rewriteFlashSite := false
	if b.sharedCacheURL != "" && parsedCfg != nil {
		if parsedCfg.RequestPath != "" && b.lookupUpstreamCookie(parsedCfg.RequestPath) == "" {
			b.registerSharedCacheOrigins(r.Context(), parsedCfg.RequestPath)
		}
		if b.enableFlashSiteCache && !movieIsHTTPS &&
			strings.HasPrefix(strings.ToLower(parsedCfg.FlashSite), "http://") &&
			b.lookupUpstreamCookie(parsedCfg.FlashSite) == "" {
			var flashOrigins []string
			flashOrigins = append(flashOrigins, parsedCfg.FlashSite)
			if strings.HasPrefix(strings.ToLower(parsedCfg.Site), "http://") && b.lookupUpstreamCookie(parsedCfg.Site) == "" {
				flashOrigins = append(flashOrigins, parsedCfg.Site)
			}
			if strings.HasPrefix(strings.ToLower(parsedCfg.ResourceSite), "http://") && b.lookupUpstreamCookie(parsedCfg.ResourceSite) == "" {
				flashOrigins = append(flashOrigins, parsedCfg.ResourceSite)
			}
			if b.registerSharedCacheOrigins(r.Context(), flashOrigins...) {
				rewriteFlashSite = true
			}
		}
	}

	if rewriteFlashSite {
		rewriteTag := func(re *regexp.Regexp, src string) string {
			return re.ReplaceAllStringFunc(src, func(match string) string {
				sub := re.FindStringSubmatch(match)
				if len(sub) != 4 {
					return match
				}
				if b.lookupUpstreamCookie(sub[2]) != "" {
					return match
				}
				if proxied, ok := BuildFlashProxyURL(b.sharedCacheURL, sub[2]); ok {
					return sub[1] + proxied + sub[3]
				}
				return match
			})
		}
		// Rewrite FLASHSITE / SITE / RESOURCE_SITE while intentionally leaving BACKUP_FLASHSITE
		// pointing at the real CDN for automatic client-side fallback.
		rewritten = rewriteTag(reBridgeFlashSiteTag, rewritten)
		rewritten = rewriteTag(reBridgeSiteTag, rewritten)
		rewritten = rewriteTag(reBridgeResourceSiteTag, rewritten)
	}

	policyTags := []string{fmt.Sprintf(`<file value="%s/crossdomain.xml"/>`, b.listenURL)}
	if rewriteFlashSite && b.sharedCacheOrigin != "" {
		policyTags = append(policyTags, fmt.Sprintf(`<file value="%s/crossdomain.xml"/>`, b.sharedCacheOrigin))
	}
	for _, pt := range policyTags {
		if !strings.Contains(rewritten, pt) {
			rewritten = reBridgePolicyFilesTag.ReplaceAllString(rewritten, "${1}\n      "+pt)
		}
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	_, _ = w.Write([]byte(rewritten))
	if b.configFetchCount.Add(1) >= 2 {
		b.emit(StreamEvent{
			Source:   "http",
			Type:     EventLoadBoostHint,
			Endpoint: "config.xml",
		})
	}
}

func (b *ClassicBridge) handleMovieProxy(w http.ResponseWriter, r *http.Request) {
	b.mu.RLock()
	upBase := b.upstreamMovieBase
	b.mu.RUnlock()
	if upBase == "" {
		http.NotFound(w, r)
		return
	}
	rel := strings.TrimPrefix(r.URL.Path, "/movie/")
	if rel == "" || strings.Contains(rel, "..") || strings.Contains(rel, "\\") {
		http.Error(w, "invalid movie path", http.StatusBadRequest)
		return
	}
	lowRel := strings.ToLower(rel)
	isStaticLoaderSWF := lowRel == "loading.swf" || lowRel == "ddt_loading.swf"

	var raw []byte
	var ct string
	if isStaticLoaderSWF && b.sharedCacheURL != "" && b.registerSharedCacheOrigins(r.Context(), upBase) {
		// Fetch static Loading.swf / DDT_Loading.swf WITHOUT user/key/config query params so
		// credentials never hit cache keys and all accounts reuse one cached copy at 0ms.
		cleanTarget := upBase + rel
		if cached, ctype, _, _, ok := b.fetchViaSharedCache(r.Context(), AssetKindFlashSite, cleanTarget, b.upstreamReferer); ok {
			raw = cached
			ct = ctype
		}
	}
	if len(raw) == 0 {
		target := upBase + rel
		if !isStaticLoaderSWF && r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		req.Header.Set("User-Agent", DefaultUserAgent)
		if b.upstreamReferer != "" {
			req.Header.Set("Referer", b.upstreamReferer)
		}
		resp, err := b.httpClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		bBytes, rErr := io.ReadAll(resp.Body)
		if rErr != nil {
			http.Error(w, rErr.Error(), http.StatusBadGateway)
			return
		}
		if resp.StatusCode != http.StatusOK {
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(bBytes)
			return
		}
		raw = bBytes
		ct = resp.Header.Get("Content-Type")
	}

	outBody := raw
	if b.enableTurboAMF3 && lowRel == "ddt_loading.swf" {
		if patched, pErr := PatchDDTLoadingForTurbo(raw); pErr == nil && len(patched) > 0 {
			outBody = patched
			b.turboSWFReady.Store(true)
			w.Header().Set("X-DDTHub-Turbo", "SWF_PATCHED")
		} else {
			b.turboSWFReady.Store(false)
		}
	}
	if ct == "" && strings.HasSuffix(lowRel, ".swf") {
		ct = "application/x-shockwave-flash"
	}
	if ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	// Never let WinINet cache patched vs stock DDT_Loading.swf across mode switches.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(outBody)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(outBody)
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

	// Layer 2: Serve static, credential-free REQUEST_PATH/*.xml via Main Shell SharedAssetCache
	// (strictly host-isolated, singleflight-coalesced, memory LRU + disk 304).
	// Note: Do NOT gate on r.Header.Get("Cookie") — WinINet shares 127.0.0.1 cookies across all
	// local requests and upstream CLB/IIS responses (e.g. tgw_l7_route, ASP.NET_SessionId) pollute
	// every /req/*.xml request with a harmless loopback cookie. Static *.xml assets never require cookies;
	// channel-specific authenticated hosts remain protected by b.lookupUpstreamCookie(target) == "".
	if b.sharedCacheURL != "" && r.Method == http.MethodGet &&
		IsCacheableRequestXML(rel, r.URL.Query()) &&
		b.lookupUpstreamCookie(target) == "" {
		ref := r.Header.Get("Referer")
		if ref == "" {
			ref = b.upstreamReferer
		}
		if respBody, ct, cacheSt, _, ok := b.fetchViaSharedCache(r.Context(), AssetKindRequestXML, target, ref); ok {
			outBody := respBody
			if b.enableTurboAMF3 && b.turboSWFReady.Load() {
				if amfBody, turboOK := CompileTurboXMLForEndpoint(rel, respBody); turboOK {
					outBody = amfBody
					ct = "application/octet-stream"
					w.Header().Set("X-DDTHub-Turbo", "AMF3")
					w.Header().Set("Cache-Control", "no-store")
				}
			}
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			if cacheSt != "" {
				w.Header().Set("X-DDTHub-Cache", cacheSt)
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(outBody)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(outBody)
			b.tapHTTPResponse(rel, http.StatusOK, respBody)
			return
		}
	}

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
	turboEncoded := false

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
	} else if b.enableTurboAMF3 && b.turboSWFReady.Load() && resp.StatusCode == http.StatusOK &&
		r.Method == http.MethodGet && IsCacheableRequestXML(rel, r.URL.Query()) {
		if amfBody, turboOK := CompileTurboXMLForEndpoint(rel, respBody); turboOK {
			outBody = amfBody
			turboEncoded = true
		}
	}

	for k, vals := range resp.Header {
		low := strings.ToLower(k)
		if low == "content-length" || low == "transfer-encoding" || low == "connection" {
			continue
		}
		if turboEncoded && (low == "content-type" || low == "cache-control" || low == "etag" || low == "last-modified") {
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	if turboEncoded {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-DDTHub-Turbo", "AMF3")
		w.Header().Set("Cache-Control", "no-store")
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

func (b *ClassicBridge) httpXMLTapMode(lowRel string) httpTapMode {
	if !strings.HasSuffix(lowRel, ".ashx") && !strings.HasSuffix(lowRel, ".xml") {
		return tapModeSkip
	}
	if b.httpXMLTapAll || b.rawStreamTapCount.Load() > 0 {
		return tapModeFull
	}
	// Core allowlist consumed across Standard / Pro / OSS trackers:
	// - WarriorFamSkillList.xml (LabyrinthTracker)
	// - LoadUserMail.ashx / *mail* (GameObserver)
	if strings.Contains(lowRel, "warriorfamskilllist") ||
		strings.Contains(lowRel, "loadusermail") ||
		strings.Contains(lowRel, "mail") {
		return tapModeFull
	}
	// Streamer-only catalog allowlist (PVPTracker & FactTracker):
	if b.enableStreamerCatalogTap {
		if strings.Contains(lowRel, "loadmapsitems") ||
			strings.Contains(lowRel, "loadallmaps") ||
			strings.Contains(lowRel, "balllist") {
			return tapModeFull
		}
		if strings.Contains(lowRel, "templatealllist") {
			return tapModeTemplateLight
		}
	}
	return tapModeSkip
}

func (b *ClassicBridge) tapLoop() {
	defer close(b.tapDone)
	for job := range b.tapCh {
		var (
			rec *XMLRecordResult
			err error
		)
		if job.mode == tapModeTemplateLight {
			rec, err = ParseTemplateLightXMLRecords(job.rel, job.rawBody)
		} else {
			rec, err = ParseGenericXMLRecords(job.rel, job.rawBody)
		}
		if err == nil && rec != nil && (len(rec.Items) > 0 || len(rec.RootAttrs) > 0) {
			b.emit(StreamEvent{
				Source:   "http",
				Type:     EventHTTPData,
				Endpoint: job.rel,
				Payload:  rec,
			})
		}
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

	if strings.Contains(low, "activelist.xml") ||
		strings.Contains(low, "templatealllist.xml") ||
		strings.Contains(low, "shopitemlist.xml") ||
		strings.Contains(low, "questlist.xml") {
		b.emit(StreamEvent{
			Source:   "http",
			Type:     EventLoadBoostHint,
			Endpoint: rel,
		})
	}

	mode := b.httpXMLTapMode(low)
	if mode == tapModeSkip {
		return
	}
	// Dispatch allowlisted XML parsing asynchronously off the HTTP Keep-Alive handler goroutine.
	b.tapMu.Lock()
	if !b.tapClosed {
		select {
		case b.tapCh <- httpTapJob{rel: rel, rawBody: rawBody, mode: mode}:
		default:
			// Extremely rare backpressure fallback: parse inline without blocking the lock.
			b.tapMu.Unlock()
			var rec *XMLRecordResult
			var err error
			if mode == tapModeTemplateLight {
				rec, err = ParseTemplateLightXMLRecords(rel, rawBody)
			} else {
				rec, err = ParseGenericXMLRecords(rel, rawBody)
			}
			if err == nil && rec != nil && (len(rec.Items) > 0 || len(rec.RootAttrs) > 0) {
				b.emit(StreamEvent{
					Source:   "http",
					Type:     EventHTTPData,
					Endpoint: rel,
					Payload:  rec,
				})
			}
			return
		}
	}
	b.tapMu.Unlock()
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
	decoder.SetSkipBase64(true)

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
				if _, werr := upConn.Write(buf[:rn]); werr != nil {
					return
				}
				decoder.FeedCS(buf[:rn])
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
				if _, werr := clientConn.Write(buf[:rn]); werr != nil {
					return
				}
				decoder.FeedSC(buf[:rn])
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
