package protocol

import (
	"bytes"
	"context"
	"crypto/sha256"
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

// LoadAttemptSummary reports the outcome and timing of PrepareLoadAttempt's pre-flight gate.
type LoadAttemptSummary struct {
	Gen              uint64
	MovieProxied     bool
	SOLPatchVerified bool
	TurboCapable     bool
	StageRefLocked   bool
	MoviePrefix      string // "" | "/movie/" | "/m/<host>/"
	PreFlightFetchMs int64
	PreFlightPatchMs int64
	FallbackReason   string
}

type loadAttempt struct {
	gen                     uint64
	loginCtx                context.Context
	finishLogin             context.CancelFunc
	moviePrefix             string
	origHost                string
	movieProxied            bool
	allowFlashSiteOnServe   bool
	pinnedPatchedBootLoader []byte
	pinnedBootSOLDisabled   bool
	pinnedPatchedLoader     []byte
	pinnedLoaderSHA256      [32]byte
	pinnedTurboCapable      bool
	loadingServed           atomic.Bool
	ddtLoadingServed        atomic.Bool
	turboActivated          atomic.Bool
	retired                 atomic.Bool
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
	loginXMLOnly             bool
	enableFlashSiteCache     bool
	enableMovieProxy         bool
	enableSOLDisable         bool
	enableTurboAMF3          bool
	usePerHostMoviePath      bool
	solDisabledReady         atomic.Bool
	turboSWFReady            atomic.Bool
	loadGen                  atomic.Uint64
	curAttempt               atomic.Pointer[loadAttempt]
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
	tcpPacketCount      atomic.Uint64

	relayMu  sync.Mutex
	relays   map[string]int // "realIP:realPort" -> localPort
	relayLns []net.Listener

	subMu       sync.RWMutex
	subscribers map[chan StreamEvent]struct{}

	// Opt-in bridge HTTP/TCP perf counters (zero allocation on hot path; slow-req ring active only when traceEnabled)
	perfTraceEnabled   atomic.Bool
	perfReqCount       atomic.Uint64
	perfReqInFlight    atomic.Int64
	perfReqMaxInFlight atomic.Int64
	perfReqTotalNs     atomic.Uint64
	perfReqMaxNs       atomic.Int64
	perfMovieCount     atomic.Uint64
	perfTurboHits      atomic.Uint64
	perfTCPRxPackets   atomic.Uint64
	perfTCPRxBytes     atomic.Uint64
	perfTCPTxPackets   atomic.Uint64
	perfTCPTxBytes     atomic.Uint64
	perfSlowMu         sync.Mutex
	perfSlowReqs       []BridgeSlowReq
	perfIconPack       BridgeIconPackSample
	perfTCPMu          sync.Mutex
	perfTCPRecent      []BridgeTCPEvent
	perfTCPLastErr     string
}

// BridgeTCPEvent captures a compact, privacy-free TCP packet header for freeze forensics.
type BridgeTCPEvent struct {
	TimestampMs int64  `json:"ts_ms"`
	Dir         string `json:"dir"` // "S->C" | "C->S"
	Code        uint16 `json:"code"`
	Size        int    `json:"size"`
	ChecksumOK  bool   `json:"ok"`
}

// BridgeSlowReq captures a slow (>=40ms) or errored HTTP proxy call inside a worker's ClassicBridge.
type BridgeSlowReq struct {
	TimestampMs int64   `json:"ts_ms"`
	Path        string  `json:"path"`
	DurMs       float64 `json:"dur_ms"`
	Status      int     `json:"status"`
	Cache       string  `json:"cache,omitempty"`
	Turbo       string  `json:"turbo,omitempty"`
	Bytes       int     `json:"bytes"`
}

// BridgeIconPackSample records the last icon bundle sent (or attempted) for one Flash worker.
type BridgeIconPackSample struct {
	StartedMs int64   `json:"started_ms"`
	HeadersMs float64 `json:"headers_ms,omitempty"`
	TotalMs   float64 `json:"total_ms"`
	Icons     int     `json:"icons"`
	Bytes     int64   `json:"bytes"`
	Result    string  `json:"result"`
}

// BridgePerfStats captures cumulative HTTP/TCP proxy activity for a single worker bridge.
type BridgePerfStats struct {
	ReqCount       uint64          `json:"req_count"`
	ReqInFlight    int64           `json:"req_in_flight"`
	ReqMaxInFlight int64           `json:"req_max_in_flight"`
	ReqTotalNs     uint64          `json:"req_total_ns"`
	ReqMaxNs       int64           `json:"req_max_ns"`
	MovieCount     uint64          `json:"movie_count"`
	TurboHits      uint64          `json:"turbo_hits"`
	TCPRxPackets    uint64           `json:"tcp_rx_packets"`
	TCPRxBytes      uint64           `json:"tcp_rx_bytes"`
	TCPTxPackets    uint64           `json:"tcp_tx_packets"`
	TCPTxBytes      uint64           `json:"tcp_tx_bytes"`
	TCPConnected    bool             `json:"tcp_connected,omitempty"`
	TCPKeyRecovered bool             `json:"tcp_key_recovered,omitempty"`
	TCPLastErr      string           `json:"tcp_last_err,omitempty"`
	SlowReqs        []BridgeSlowReq  `json:"slow_reqs,omitempty"`
	RecentTCP       []BridgeTCPEvent `json:"recent_tcp,omitempty"`
	IconPack        *BridgeIconPackSample `json:"icon_pack,omitempty"`
}

// SetPerfTraceEnabled enables or disables detailed slow-request recording on this ClassicBridge.
func (b *ClassicBridge) SetPerfTraceEnabled(enabled bool) {
	if b == nil {
		return
	}
	b.perfTraceEnabled.Store(enabled)
}

// ResetPerfTrace clears peak gauges and the slow-request ring buffer.
func (b *ClassicBridge) ResetPerfTrace() {
	if b == nil {
		return
	}
	b.perfReqMaxInFlight.Store(b.perfReqInFlight.Load())
	b.perfReqMaxNs.Store(0)
	b.perfSlowMu.Lock()
	b.perfSlowReqs = nil
	b.perfIconPack = BridgeIconPackSample{}
	b.perfSlowMu.Unlock()
	b.perfTCPMu.Lock()
	b.perfTCPRecent = nil
	b.perfTCPLastErr = ""
	b.perfTCPMu.Unlock()
}

// PerfStats snapshots cumulative bridge HTTP/TCP counters and optional peak resets.
func (b *ClassicBridge) PerfStats(resetPeaks bool) BridgePerfStats {
	if b == nil {
		return BridgePerfStats{}
	}
	st := BridgePerfStats{
		ReqCount:       b.perfReqCount.Load(),
		ReqInFlight:    b.perfReqInFlight.Load(),
		ReqMaxInFlight: b.perfReqMaxInFlight.Load(),
		ReqTotalNs:     b.perfReqTotalNs.Load(),
		MovieCount:     b.perfMovieCount.Load(),
		TurboHits:      b.perfTurboHits.Load(),
		TCPRxPackets:   b.perfTCPRxPackets.Load(),
		TCPRxBytes:     b.perfTCPRxBytes.Load(),
		TCPTxPackets:   b.perfTCPTxPackets.Load(),
		TCPTxBytes:     b.perfTCPTxBytes.Load(),
	}
	if resetPeaks {
		st.ReqMaxNs = b.perfReqMaxNs.Swap(0)
	} else {
		st.ReqMaxNs = b.perfReqMaxNs.Load()
	}
	b.mu.RLock()
	st.TCPConnected = b.tcpConnected
	st.TCPKeyRecovered = b.tcpKeyRecovered
	b.mu.RUnlock()
	b.perfSlowMu.Lock()
	if len(b.perfSlowReqs) > 0 {
		st.SlowReqs = append([]BridgeSlowReq(nil), b.perfSlowReqs...)
	}
	if b.perfIconPack.StartedMs != 0 {
		sample := b.perfIconPack
		st.IconPack = &sample
	}
	b.perfSlowMu.Unlock()
	b.perfTCPMu.Lock()
	if len(b.perfTCPRecent) > 0 {
		st.RecentTCP = append([]BridgeTCPEvent(nil), b.perfTCPRecent...)
	}
	st.TCPLastErr = b.perfTCPLastErr
	b.perfTCPMu.Unlock()
	return st
}

func (b *ClassicBridge) recordBridgeTCPPacket(pkt TCPPacket) {
	if !b.perfTraceEnabled.Load() {
		return
	}
	ev := BridgeTCPEvent{
		TimestampMs: time.Now().UnixMilli(),
		Dir:         pkt.Direction,
		Code:        pkt.Code,
		Size:        int(pkt.Length),
		ChecksumOK:  pkt.ChecksumOK,
	}
	b.perfTCPMu.Lock()
	const maxTCP = 20
	if len(b.perfTCPRecent) >= maxTCP {
		copy(b.perfTCPRecent, b.perfTCPRecent[1:])
		b.perfTCPRecent[len(b.perfTCPRecent)-1] = ev
	} else {
		b.perfTCPRecent = append(b.perfTCPRecent, ev)
	}
	b.perfTCPMu.Unlock()
}

func (b *ClassicBridge) recordBridgeTCPErr(stage string, err error) {
	if err == nil {
		return
	}
	msg := fmt.Sprintf("%s %s: %v", time.Now().Format("15:04:05.000"), stage, err)
	if len(msg) > 120 {
		msg = msg[:120]
	}
	b.perfTCPMu.Lock()
	b.perfTCPLastErr = msg
	b.perfTCPMu.Unlock()
}

func (b *ClassicBridge) recordBridgeReq(path string, durNs int64, status, bytesLen int, cache, turbo string) {
	if durNs < 0 {
		durNs = 0
	}
	b.perfReqCount.Add(1)
	b.perfReqTotalNs.Add(uint64(durNs))
	updateAtomicMaxInt64(&b.perfReqMaxNs, durNs)
	if !b.perfTraceEnabled.Load() {
		return
	}
	if durNs < 40*int64(time.Millisecond) && (status == 0 || status == http.StatusOK) {
		return
	}
	cleanPath := path
	if idx := strings.IndexByte(cleanPath, '?'); idx >= 0 {
		cleanPath = cleanPath[:idx]
	}
	if len(cleanPath) > 96 {
		cleanPath = cleanPath[len(cleanPath)-96:]
	}
	ev := BridgeSlowReq{
		TimestampMs: time.Now().UnixMilli(),
		Path:        cleanPath,
		DurMs:       float64(durNs/10_000) / 100,
		Status:      status,
		Cache:       cache,
		Turbo:       turbo,
		Bytes:       bytesLen,
	}
	b.perfSlowMu.Lock()
	const maxSlow = 25
	if len(b.perfSlowReqs) >= maxSlow {
		copy(b.perfSlowReqs, b.perfSlowReqs[1:])
		b.perfSlowReqs[len(b.perfSlowReqs)-1] = ev
	} else {
		b.perfSlowReqs = append(b.perfSlowReqs, ev)
	}
	b.perfSlowMu.Unlock()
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
	LoginXMLOnly             bool              // cache raw config and XML only until the first successful login or TCP connection
	EnableFlashSiteCache     bool              // if true and SharedAssetCacheURL is set, proxy HTTP FLASHSITE/SITE via main shell cache
	EnableMovieProxy         bool              // if true and SharedAssetCacheURL is set, proxy & cache HTTP Loading.swf / DDT_Loading.swf locally
	EnableSOLDisable         bool              // fail-closed gate: pre-verify LoaderSavingManager SOL-disable patch & activate FLASHSITE/AMF3 only upon delivery
	EnableTurboAMF3          bool              // experimental: patch DDT_Loading.swf CompressTextLoader in memory & serve AMF3 for heavy XMLs (with automatic fallback)
	UsePerHostMoviePath      bool              // route proxied Loading.swf/DDT_Loading.swf under /m/<origHost>/ for per-server road.sol isolation
	OnHTTPTrace              func(path string, status int, hdr http.Header, body []byte) // optional test-only observer (nil in production = zero overhead)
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
	// The recommended profile never modifies the movie, even if another
	// caller accidentally supplies experimental options at the same time.
	if opts.LoginXMLOnly {
		opts.EnableMovieProxy, opts.EnableFlashSiteCache = false, false
		opts.EnableSOLDisable, opts.EnableTurboAMF3, opts.UsePerHostMoviePath = false, false, false
	}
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
		loginXMLOnly:             opts.LoginXMLOnly,
		enableFlashSiteCache:     opts.EnableFlashSiteCache && cacheURL != "",
		enableMovieProxy:         (opts.EnableMovieProxy || opts.EnableSOLDisable || opts.EnableTurboAMF3) && cacheURL != "",
		enableSOLDisable:         opts.EnableSOLDisable && cacheURL != "",
		enableTurboAMF3:          opts.EnableTurboAMF3 && cacheURL != "",
		usePerHostMoviePath:      opts.UsePerHostMoviePath,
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
	if !b.loginXMLOnly && cacheURL != "" {
		mux.HandleFunc("/__ddthub_icon_pack", b.handleIconPack)
	}
	mux.HandleFunc("/movie/", b.handleMovieProxy)
	mux.HandleFunc("/m/", b.handleMovieProxy)
	mux.HandleFunc("/req/", b.handleReqProxy)
	var rootHandler http.Handler = mux
	if opts.OnHTTPTrace != nil {
		traceFn := opts.OnHTTPTrace
		rootHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := &bridgeTraceResponseWriter{ResponseWriter: w, status: http.StatusOK}
			mux.ServeHTTP(rec, r)
			traceFn(r.URL.Path, rec.status, w.Header().Clone(), rec.buf.Bytes())
		})
	}
	b.srv = &http.Server{Handler: rootHandler}
	go func() { _ = b.srv.Serve(ln) }()

	return b, nil
}

type bridgeTraceResponseWriter struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (w *bridgeTraceResponseWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *bridgeTraceResponseWriter) Write(p []byte) (int, error) {
	_, _ = w.buf.Write(p)
	return w.ResponseWriter.Write(p)
}

// TurboSWFActive reports whether the experimental Turbo AMF3 SWF patch was actually delivered for this load attempt.
func (b *ClassicBridge) TurboSWFActive() bool {
	if b == nil {
		return false
	}
	if b.enableSOLDisable {
		att := b.curAttempt.Load()
		return att != nil && !att.retired.Load() && att.turboActivated.Load()
	}
	return b.turboSWFReady.Load()
}

// SOLDisabledActive reports whether a verified LoaderSavingManager SOL-disable patch was actually delivered.
func (b *ClassicBridge) SOLDisabledActive() bool {
	if b == nil {
		return false
	}
	att := b.curAttempt.Load()
	if att != nil {
		return !att.retired.Load() && att.ddtLoadingServed.Load()
	}
	return b.solDisabledReady.Load()
}

func (b *ClassicBridge) useXMLCache() bool {
	if b.sharedCacheURL == "" {
		return false
	}
	if !b.loginXMLOnly {
		return true
	}
	att := b.curAttempt.Load()
	return att != nil && att.loginCtx != nil && att.loginCtx.Err() == nil
}

// finishLogin stops speculative work without aborting foreground loads already
// using the same cache entry. Reloading creates an independent context.
func (b *ClassicBridge) finishLogin() {
	if att := b.curAttempt.Load(); att != nil && att.finishLogin != nil {
		att.finishLogin()
	}
}

// ResetLoadCycle clears per-boot counters and retires the active loadAttempt before a reload.
func (b *ClassicBridge) ResetLoadCycle() {
	if b == nil {
		return
	}
	if prev := b.curAttempt.Swap(nil); prev != nil {
		prev.retired.Store(true)
		if prev.finishLogin != nil {
			prev.finishLogin()
		}
	}
	b.configFetchCount.Store(0)
	b.solDisabledReady.Store(false)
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
	b.finishLogin()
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

func sanitizeMovieHostSegment(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || len(h) > 96 || strings.Contains(h, "..") {
		return ""
	}
	for i := 0; i < len(h); i++ {
		ch := h[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '.' || ch == '-' || ch == '_') {
			return ""
		}
	}
	return h
}

// RewriteLaunchParams extracts the upstream config.xml URL from launch params, configures the bridge,
// and surgically replaces ONLY the config= parameter (and MovieURL/BaseURL when local movie proxying is active).
func (b *ClassicBridge) RewriteLaunchParams(launch *GameLaunchParams) (*GameLaunchParams, error) {
	if b.enableSOLDisable {
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		defer cancel()
		rewritten, _, err := b.PrepareLoadAttempt(ctx, launch)
		return rewritten, err
	}
	rewritten, _, err := b.prepareLaunchInternal(context.Background(), launch, false)
	return rewritten, err
}

// PrepareLoadAttempt executes the fail-closed pre-flight gate (when EnableSOLDisable is enabled),
// pins verified patched DDT_Loading.swf bytes to a fresh loadAttempt generation, and returns
// consistent (MovieURL, FlashVars, BaseURL) ready for flashhost.Start / Host.LoadMovie.
func (b *ClassicBridge) PrepareLoadAttempt(ctx context.Context, launch *GameLaunchParams) (*GameLaunchParams, LoadAttemptSummary, error) {
	return b.prepareLaunchInternal(ctx, launch, b.enableSOLDisable)
}

// TriggerPrefetch posts a conservative, strictly public-origin prefetch wave request to the Main Shell's
// SharedAssetCache (/prefetch). It never sends credentials or cookies, skips authenticated origins, and
// only requests FLASHSITE prefetch for a proxied, non-HTTPS loader. A queued
// goroutine from a previous launch must not attach to the new login window.
func (b *ClassicBridge) TriggerPrefetch(ctx context.Context, sessionID string, attempt LoadAttemptSummary) bool {
	if b == nil || b.sharedCacheURL == "" || b.cacheClient == nil {
		return false
	}
	b.mu.RLock()
	upCfg := b.upstreamConfigURL
	movieBase := b.upstreamMovieBase
	movieHTTPS := b.movieIsHTTPS
	b.mu.RUnlock()

	if attempt.Gen != b.loadGen.Load() || upCfg == "" || b.lookupUpstreamCookie(upCfg) != "" {
		return false
	}
	useFlash := !b.loginXMLOnly && attempt.MovieProxied && !movieHTTPS && (movieBase == "" || b.lookupUpstreamCookie(movieBase) == "")
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := 2 * time.Second
	if b.loginXMLOnly {
		// The shell holds the HTTP request open for this short, cancellable wave.
		timeout = defaultPrefetchTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if b.loginXMLOnly {
		att := b.curAttempt.Load()
		if att == nil || att.gen != attempt.Gen || att.loginCtx == nil || att.loginCtx.Err() != nil {
			return false
		}
		stop := context.AfterFunc(att.loginCtx, cancel)
		defer stop()
	}

	origins := []string{upCfg}
	movieURL := ""
	if useFlash && movieBase != "" {
		origins = append(origins, movieBase)
		movieURL = movieBase + "Loading.swf"
	}
	if !b.registerSharedCacheOrigins(reqCtx, origins...) {
		return false
	}

	payload, err := json.Marshal(PrefetchOptions{
		SessionID:        sessionID,
		LoginXMLOnly:     b.loginXMLOnly,
		ConfigURL:        upCfg,
		MovieURL:         movieURL,
		Referer:          sanitizePublicReferer(b.upstreamReferer),
		EnableFlashSite:  useFlash,
		EnableRequestXML: true,
		MaxPerHost:       defaultPrefetchMaxPerHost,
		MaxBytes:         defaultPrefetchMaxBytes,
		TimeoutMs:        int(defaultPrefetchTimeout / time.Millisecond),
	})
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, b.sharedCacheURL+"/prefetch", bytes.NewReader(payload))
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
	return resp.StatusCode == http.StatusOK
}

func (b *ClassicBridge) prepareLaunchInternal(ctx context.Context, launch *GameLaunchParams, runSOLGate bool) (*GameLaunchParams, LoadAttemptSummary, error) {
	var summary LoadAttemptSummary
	b.ResetLoadCycle()
	if launch == nil {
		return nil, summary, errors.New("launch params is nil")
	}
	upCfg := extractBridgeConfigURL(launch)
	if upCfg == "" {
		return nil, summary, errors.New("could not extract config.xml URL from launch params")
	}

	gen := b.loadGen.Add(1)
	summary.Gen = gen

	movieHTTPS := strings.HasPrefix(strings.ToLower(strings.TrimSpace(launch.MovieURL)), "https://")
	var movieBase string
	var moviePrefix string
	var rewrittenMovieURL string
	var rewrittenBaseURL string
	var origHost string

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
				origHost = sanitizeMovieHostSegment(mu.Hostname())
				movieBase = "http://" + mu.Host + dirPath
				moviePrefix = "/movie/"
				if b.usePerHostMoviePath && origHost != "" {
					moviePrefix = "/m/" + origHost + "/"
				}
				if runSOLGate {
					// Fail-closed pre-flight gate: fetch & patch DDT_Loading.swf BEFORE rewriting MovieURL/BaseURL.
					if ctx == nil {
						ctx = context.Background()
					}
					gateCtx := ctx
					var cancel context.CancelFunc
					if _, hasDL := ctx.Deadline(); !hasDL {
						gateCtx, cancel = context.WithTimeout(ctx, 2500*time.Millisecond)
						defer cancel()
					}
					tFetch := time.Now()
					bootTarget := movieBase + fileName
					ddtTarget := movieBase + "DDT_Loading.swf"
					var rawBoot, rawDDT []byte
					if b.registerSharedCacheOrigins(gateCtx, movieBase) {
						var wg sync.WaitGroup
						wg.Add(2)
						go func() {
							defer wg.Done()
							if cached, _, _, _, ok := b.fetchViaSharedCache(gateCtx, AssetKindFlashSite, bootTarget, b.upstreamReferer); ok {
								rawBoot = cached
							}
						}()
						go func() {
							defer wg.Done()
							if cached, _, _, _, ok := b.fetchViaSharedCache(gateCtx, AssetKindFlashSite, ddtTarget, b.upstreamReferer); ok {
								rawDDT = cached
							}
						}()
						wg.Wait()
					}
					summary.PreFlightFetchMs = time.Since(tFetch).Milliseconds()
					if len(rawBoot) == 0 {
						summary.FallbackReason = "loading_swf_fetch_failed"
					} else if len(rawDDT) == 0 {
						summary.FallbackReason = "ddt_loading_fetch_failed"
					} else {
						tPatch := time.Now()
						bootRes, bErr := PatchBootLoaderSOL(rawBoot)
						patchRes, pErr := PatchDDTLoading(rawDDT, DDTPatchOptions{
							DisableSOLCache: true,
							EnableTurboAMF3: b.enableTurboAMF3,
						})
						summary.PreFlightPatchMs = time.Since(tPatch).Milliseconds()
						if bErr != nil || bootRes == nil || len(bootRes.Bytes) == 0 {
							if bErr != nil {
								summary.FallbackReason = "loading_patch_failed:" + bErr.Error()
							} else {
								summary.FallbackReason = "loading_patch_empty"
							}
						} else if pErr != nil || patchRes == nil || !patchRes.SOLDisabled || len(patchRes.Bytes) == 0 {
							if pErr != nil {
								summary.FallbackReason = "patch_failed:" + pErr.Error()
							} else {
								summary.FallbackReason = "patch_sol_not_verified"
							}
						} else {
							att := &loadAttempt{
								gen:                     gen,
								moviePrefix:             moviePrefix,
								origHost:                origHost,
								movieProxied:            true,
								allowFlashSiteOnServe:   b.enableFlashSiteCache,
								pinnedPatchedBootLoader: bootRes.Bytes,
								pinnedBootSOLDisabled:   bootRes.SOLDisabled,
								pinnedPatchedLoader:     patchRes.Bytes,
								pinnedLoaderSHA256:      sha256.Sum256(rawDDT),
								pinnedTurboCapable:      patchRes.TurboActive,
							}
							b.curAttempt.Store(att)
							summary.MovieProxied = true
							summary.SOLPatchVerified = true
							summary.TurboCapable = patchRes.TurboActive
							summary.StageRefLocked = patchRes.StageRefLocked
							summary.MoviePrefix = moviePrefix
							rewrittenMovieURL = b.listenURL + moviePrefix + fileName
							if mu.RawQuery != "" {
								rewrittenMovieURL += "?" + mu.RawQuery
							}
							rewrittenBaseURL = b.listenURL + moviePrefix
						}
					}
					if !summary.MovieProxied {
						// Fail-closed: keep original host MovieURL & BaseURL, store disabled attempt.
						b.curAttempt.Store(&loadAttempt{
							gen:                   gen,
							origHost:              origHost,
							movieProxied:          false,
							allowFlashSiteOnServe: false,
						})
						movieBase = ""
						moviePrefix = ""
					}
				} else {
					rewrittenMovieURL = b.listenURL + moviePrefix + fileName
					if mu.RawQuery != "" {
						rewrittenMovieURL += "?" + mu.RawQuery
					}
					rewrittenBaseURL = b.listenURL + moviePrefix
					summary.MovieProxied = true
					summary.MoviePrefix = moviePrefix
				}
			} else if runSOLGate {
				summary.FallbackReason = "non_loading_swf_entry"
			}
		} else if runSOLGate {
			summary.FallbackReason = "invalid_movie_url"
		}
	} else if runSOLGate {
		switch {
		case movieHTTPS:
			summary.FallbackReason = "https_movie"
		case b.lookupUpstreamCookie(launch.MovieURL) != "":
			summary.FallbackReason = "cookie_bound_movie"
		default:
			summary.FallbackReason = "proxy_disabled"
		}
		b.curAttempt.Store(&loadAttempt{
			gen:                   gen,
			movieProxied:          false,
			allowFlashSiteOnServe: false,
		})
	}

	b.mu.Lock()
	b.upstreamConfigURL = upCfg
	b.upstreamMovieBase = movieBase
	b.movieIsHTTPS = movieHTTPS
	b.mu.Unlock()
	if b.loginXMLOnly && b.sharedCacheURL != "" {
		// The pre-flight context ends before Flash starts. Bound a separate
		// window in case a failed login never produces a completion event.
		loginCtx, finish := context.WithTimeout(context.Background(), defaultPrefetchTimeout)
		b.curAttempt.Store(&loadAttempt{gen: gen, loginCtx: loginCtx, finishLogin: finish})
	}

	cp := *launch
	if rewrittenMovieURL != "" {
		cp.MovieURL = rewrittenMovieURL
	}
	if rewrittenBaseURL != "" {
		cp.BaseURL = rewrittenBaseURL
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
	return &cp, summary, nil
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
		TCPPacketCount:      b.tcpPacketCount.Load(),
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
	if b.loginXMLOnly && (ev.Type == EventPlayerProfile || ev.Type == EventTCPConnected || ev.Type == EventTCPKeyRecovered) {
		b.finishLogin()
	}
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

// handleIconPack streams a single packed binary bundle of cached `/image/` display icons from
// the main shell's SharedAssetCache so Flash's patched LoaderSavingManager can unpack them into
// in-VM RAM once during login (~5ms) and serve Bag/Warehouse icons via synchronous loadFromBytes
// (1-frame ~34ms decode, zero URLLoader HTTP queue, zero spinning animation, zero .sol disk I/O).
func (b *ClassicBridge) handleIconPack(w http.ResponseWriter, r *http.Request) {
	t0 := time.Now()
	var sample BridgeIconPackSample
	traceOn := b.perfTraceEnabled.Load()
	if traceOn {
		sample.StartedMs = t0.UnixMilli()
		defer func() {
			sample.TotalMs = float64(time.Since(t0).Microseconds()) / 1000
			b.perfSlowMu.Lock()
			b.perfIconPack = sample
			b.perfSlowMu.Unlock()
		}()
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "no-store")
	if b.sharedCacheURL == "" || b.cacheClient == nil {
		sample.Result = "cache_unavailable"
		w.Header().Set("X-DDTHub-Icons", "0")
		w.WriteHeader(http.StatusOK)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.sharedCacheURL+"/icon-pack", nil)
	if err != nil {
		sample.Result = "request_error"
		w.WriteHeader(http.StatusOK)
		return
	}
	if b.sharedCacheToken != "" {
		req.Header.Set("X-DDTHub-Token", b.sharedCacheToken)
	}
	resp, err := b.cacheClient.Do(req)
	if err != nil {
		sample.Result = "cache_request_error"
		w.WriteHeader(http.StatusOK)
		return
	}
	defer resp.Body.Close()
	if traceOn {
		sample.HeadersMs = float64(time.Since(t0).Microseconds()) / 1000
	}
	if resp.StatusCode != http.StatusOK {
		sample.Result = "cache_http_error"
		w.WriteHeader(http.StatusOK)
		return
	}
	if cnt := resp.Header.Get("X-DDTHub-Icons"); cnt != "" {
		w.Header().Set("X-DDTHub-Icons", cnt)
		if traceOn {
			sample.Icons, _ = strconv.Atoi(cnt)
		}
	}
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	w.WriteHeader(http.StatusOK)
	var written int64
	if r.Method != http.MethodHead {
		written, err = io.Copy(w, resp.Body)
	}
	if traceOn {
		sample.Bytes = written
		switch {
		case err != nil:
			sample.Result = "copy_error"
		case r.Method == http.MethodHead:
			sample.Result = "head"
		case written == 0:
			sample.Result = "empty"
		default:
			sample.Result = "ok"
		}
	}
	b.recordBridgeReq("/__ddthub_icon_pack", time.Since(t0).Nanoseconds(), http.StatusOK, int(written), "ICON_PACK", "")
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
	if pubRef := sanitizePublicReferer(referer); pubRef != "" {
		req.Header.Set("X-DDTHub-Referer", pubRef)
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
	if b.useXMLCache() && ck == "" && b.registerSharedCacheOrigins(r.Context(), upCfg) {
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
	// When EnableSOLDisable is enabled, Layer-3 FLASHSITE rewriting is gated on ACTUAL delivery of
	// the verified SOL-disabled DDT_Loading.swf for the active loadAttempt (fail-closed Invariant I1).
	allowFlashRewrite := b.enableFlashSiteCache
	if b.enableSOLDisable {
		att := b.curAttempt.Load()
		allowFlashRewrite = att != nil && !att.retired.Load() && att.allowFlashSiteOnServe && att.ddtLoadingServed.Load()
	}
	rewriteFlashSite := false
	if b.useXMLCache() && parsedCfg != nil {
		if parsedCfg.RequestPath != "" && b.lookupUpstreamCookie(parsedCfg.RequestPath) == "" {
			b.registerSharedCacheOrigins(r.Context(), parsedCfg.RequestPath)
		}
		if allowFlashRewrite && !movieIsHTTPS &&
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
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(rewritten))
	if b.configFetchCount.Add(1) >= 2 {
		b.emit(StreamEvent{
			Source:   "http",
			Type:     EventLoadBoostHint,
			Endpoint: "config.xml",
		})
	}
}

func extractMovieProxyRel(urlPath string) (prefix, rel string, ok bool) {
	if strings.HasPrefix(urlPath, "/movie/") {
		return "/movie/", strings.TrimPrefix(urlPath, "/movie/"), true
	}
	if strings.HasPrefix(urlPath, "/m/") {
		rest := strings.TrimPrefix(urlPath, "/m/")
		slash := strings.IndexByte(rest, '/')
		if slash <= 0 || slash+1 >= len(rest) {
			return "", "", false
		}
		return "/m/" + rest[:slash+1], rest[slash+1:], true
	}
	return "", "", false
}

func (b *ClassicBridge) handleMovieProxy(w http.ResponseWriter, r *http.Request) {
	t0 := time.Now()
	b.perfMovieCount.Add(1)
	curIF := b.perfReqInFlight.Add(1)
	updateAtomicMaxInt64(&b.perfReqMaxInFlight, curIF)
	defer b.perfReqInFlight.Add(-1)

	b.mu.RLock()
	upBase := b.upstreamMovieBase
	b.mu.RUnlock()
	if upBase == "" {
		http.NotFound(w, r)
		return
	}
	reqPrefix, rel, pathOK := extractMovieProxyRel(r.URL.Path)
	if !pathOK || rel == "" || strings.Contains(rel, "..") || strings.Contains(rel, "\\") {
		http.Error(w, "invalid movie path", http.StatusBadRequest)
		return
	}
	lowRel := strings.ToLower(rel)
	isStaticLoaderSWF := lowRel == "loading.swf" || lowRel == "ddt_loading.swf"

	att := b.curAttempt.Load()
	attMatches := att != nil && !att.retired.Load() && att.movieProxied && att.moviePrefix == reqPrefix

	// Delivery-bound fast path: serve the exact pre-verified patched Loading.swf and DDT_Loading.swf pinned to this loadAttempt
	// (eliminates TOCTOU race and ensures Loading.swf cannot register an unpatched LoaderSavingManager before DDT_Loading.swf).
	if attMatches && lowRel == "loading.swf" && len(att.pinnedPatchedBootLoader) > 0 {
		outBody := att.pinnedPatchedBootLoader
		w.Header().Set("Content-Type", "application/x-shockwave-flash")
		w.Header().Set("Cache-Control", "no-store")
		if att.pinnedBootSOLDisabled {
			w.Header().Set("X-DDTHub-SOL", "DISABLED")
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(outBody)))
		w.WriteHeader(http.StatusOK)
		if _, wErr := w.Write(outBody); wErr == nil && !att.retired.Load() {
			att.loadingServed.Store(true)
		}
		b.recordBridgeReq(reqPrefix+rel, time.Since(t0).Nanoseconds(), http.StatusOK, len(outBody), "PINNED", "")
		return
	}
	if attMatches && lowRel == "ddt_loading.swf" && len(att.pinnedPatchedLoader) > 0 {
		outBody := att.pinnedPatchedLoader
		w.Header().Set("Content-Type", "application/x-shockwave-flash")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-DDTHub-SOL", "DISABLED")
		turboHdr := ""
		if att.pinnedTurboCapable {
			turboHdr = "SWF_PATCHED"
			w.Header().Set("X-DDTHub-Turbo", turboHdr)
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(outBody)))
		w.WriteHeader(http.StatusOK)
		if _, wErr := w.Write(outBody); wErr == nil && !att.retired.Load() {
			att.ddtLoadingServed.Store(true)
			b.solDisabledReady.Store(true)
			if att.pinnedTurboCapable {
				att.turboActivated.Store(true)
				b.turboSWFReady.Store(true)
			}
		}
		b.recordBridgeReq(reqPrefix+rel, time.Since(t0).Nanoseconds(), http.StatusOK, len(outBody), "PINNED", turboHdr)
		return
	}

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
	if !b.enableSOLDisable && b.enableTurboAMF3 && lowRel == "ddt_loading.swf" {
		if patched, pErr := PatchDDTLoadingForTurbo(raw); pErr == nil && len(patched) > 0 {
			outBody = patched
			b.turboSWFReady.Store(true)
			w.Header().Set("X-DDTHub-Turbo", "SWF_PATCHED")
		} else {
			b.turboSWFReady.Store(false)
		}
	}
	if attMatches && lowRel == "loading.swf" {
		att.loadingServed.Store(true)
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
	b.recordBridgeReq(reqPrefix+rel, time.Since(t0).Nanoseconds(), http.StatusOK, len(outBody), "", w.Header().Get("X-DDTHub-Turbo"))
}

func (b *ClassicBridge) handleReqProxy(w http.ResponseWriter, r *http.Request) {
	t0 := time.Now()
	curIF := b.perfReqInFlight.Add(1)
	updateAtomicMaxInt64(&b.perfReqMaxInFlight, curIF)
	defer b.perfReqInFlight.Add(-1)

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
	if b.useXMLCache() && r.Method == http.MethodGet &&
		IsCacheableRequestXML(rel, r.URL.Query()) &&
		b.lookupUpstreamCookie(target) == "" {
		ref := r.Header.Get("Referer")
		if ref == "" {
			ref = b.upstreamReferer
		}
		if respBody, ct, cacheSt, _, ok := b.fetchViaSharedCache(r.Context(), AssetKindRequestXML, target, ref); ok {
			outBody := respBody
			if b.enableTurboAMF3 && b.TurboSWFActive() {
				if amfBody, turboOK := CompileTurboXMLForEndpoint(rel, respBody); turboOK {
					outBody = amfBody
					ct = "application/octet-stream"
					w.Header().Set("X-DDTHub-Turbo", "AMF3")
					w.Header().Set("Cache-Control", "no-store")
					b.perfTurboHits.Add(1)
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
			b.recordBridgeReq("/req/"+rel, time.Since(t0).Nanoseconds(), http.StatusOK, len(outBody), cacheSt, w.Header().Get("X-DDTHub-Turbo"))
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
	} else if b.enableTurboAMF3 && b.TurboSWFActive() && resp.StatusCode == http.StatusOK &&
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
	turboLbl := ""
	if turboEncoded {
		turboLbl = "AMF3"
		b.perfTurboHits.Add(1)
	}
	b.recordBridgeReq("/req/"+rel, time.Since(t0).Nanoseconds(), resp.StatusCode, len(outBody), "UPSTREAM", turboLbl)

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
			strings.Contains(lowRel, "mapserverlist") ||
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
			b.tcpPacketCount.Add(1)
			if pkt.Direction == "S->C" {
				b.perfTCPRxPackets.Add(1)
			} else {
				b.perfTCPTxPackets.Add(1)
			}
			b.recordBridgeTCPPacket(pkt)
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
				b.perfTCPTxBytes.Add(uint64(rn))
				if _, werr := upConn.Write(buf[:rn]); werr != nil {
					b.recordBridgeTCPErr("cs_write", werr)
					return
				}
				decoder.FeedCS(buf[:rn])
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					b.recordBridgeTCPErr("cs_read", rerr)
				}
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
				b.perfTCPRxBytes.Add(uint64(rn))
				if _, werr := clientConn.Write(buf[:rn]); werr != nil {
					b.recordBridgeTCPErr("sc_write", werr)
					return
				}
				decoder.FeedSC(buf[:rn])
			}
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					b.recordBridgeTCPErr("sc_read", rerr)
				}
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
