package protocol

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// AssetKindConfig caches server config.xml (60s fresh TTL + singleflight + ETag/Last-Modified 304).
	AssetKindConfig = "config"
	// AssetKindRequestXML caches static per-server REQUEST_PATH/*.xml (host-isolated, zero credentials).
	AssetKindRequestXML = "req"
	// AssetKindFlashSite caches static FLASHSITE / SITE / RESOURCE_SITE assets (SWF/PNG/XML/TXT/UI/audio).
	AssetKindFlashSite = "flash"

	defaultAssetMemCapBytes   = 64 << 20  // 64 MiB hot RAM LRU
	defaultAssetDiskCapBytes  = 256 << 20 // 256 MiB persistent disk cache
	defaultAssetMaxEntryBytes = 32 << 20  // 32 MiB single-object ceiling

	assetTTLConfig         = 60 * time.Second
	assetTTLRequestStatic  = 5 * time.Minute
	assetTTLRequestShort   = 60 * time.Second
	assetTTLFlashManifest  = 60 * time.Second
	assetTTLFlashLoader    = 5 * time.Minute
	assetTTLFlashStatic        = 2 * time.Hour
	assetTTLFlashVersioned     = 24 * time.Hour
	assetSWRDisplayImageWindow = 7 * 24 * time.Hour

	assetCapTokenFilename      = ".cap_token"
	assetDiskTouchInterval     = 15 * time.Minute
	maxPendingDiskWrites       = 2048
	maxPendingDiskWriteBytes   = 64 << 20 // 64 MiB pending async write cap
	defaultBgConcurrencyLimit  = 4
	maxPendingSWRTasks         = 32
)

var (
	// Versioned immutable Classic DDTank resources such as:
	// 2_v3_6_2_u81.png, audio_v3_6_2_u70.swf, shape_v3_6_2_u7.swf, uicomponent_v3_6_2_u1.swf, xml_v3_6_2_u80.png
	reImmutableFlashAsset = regexp.MustCompile(`(?i)_v\d+(?:_\d+)+_u\d+\.(png|swf|ui|xml|txt|dat|bin|mp3|wav|jpg|jpeg|gif)$`)
)

// AssetCacheStats summarizes shared static asset cache effectiveness for diagnostics and perf telemetry.
type AssetCacheStats struct {
	Enabled              bool   `json:"enabled"`
	MemHits              uint64 `json:"mem_hits"`
	DiskHits             uint64 `json:"disk_hits"`
	StaleHits            uint64 `json:"stale_hits"`
	SWRRevalidations     uint64 `json:"swr_revalidations"`
	Revalidated304       uint64 `json:"revalidated_304"`
	Misses               uint64 `json:"misses"`
	Coalesced            uint64 `json:"coalesced"`
	Bypassed             uint64 `json:"bypassed"`
	UpstreamErrors       uint64 `json:"upstream_errors"`
	UpstreamBytes        uint64 `json:"upstream_bytes"`
	ServedBytes          uint64 `json:"served_bytes"`
	SavedBytes           uint64 `json:"saved_bytes"`
	MemEntries           int    `json:"mem_entries"`
	MemBytes             int64  `json:"mem_bytes"`
	DiskEntries          int    `json:"disk_entries"`
	DiskBytes            int64  `json:"disk_bytes"`
	PrefetchRequests     uint64 `json:"prefetch_requests,omitempty"`
	PrefetchSkippedFresh uint64 `json:"prefetch_skipped_fresh,omitempty"`
	PrefetchFetched      uint64 `json:"prefetch_fetched,omitempty"`
	PrefetchBytesRead    uint64 `json:"prefetch_bytes_read,omitempty"`
	PrefetchPromoted     uint64 `json:"prefetch_promoted,omitempty"`
	PrefetchBudgetAborts uint64 `json:"prefetch_budget_aborts,omitempty"`
	PrefetchNeg404Hits   uint64 `json:"prefetch_neg404_hits,omitempty"`
}

// AssetLatencyBucket summarizes request latency counts & peaks for one cache outcome.
type AssetLatencyBucket struct {
	Count   uint64  `json:"count"`
	AvgMs   float64 `json:"avg_ms"`
	MaxMs   float64 `json:"max_ms"`
	LT1Ms   uint64  `json:"lt_1ms"`
	LT10Ms  uint64  `json:"lt_10ms"`
	LT50Ms  uint64  `json:"lt_50ms"`
	LT200Ms uint64  `json:"lt_200ms"`
	GE200Ms uint64  `json:"ge_200ms"`
}

type assetLatencyAcc struct {
	count   uint64
	totalNs int64
	maxNs   int64
	lt1     uint64
	lt10    uint64
	lt50    uint64
	lt200   uint64
	ge200   uint64
}

// AssetTraceEvent records a single privacy-sanitized asset fetch with upstream stage breakdown.
type AssetTraceEvent struct {
	TimestampMs int64   `json:"ts_ms"`
	StartedMs   int64   `json:"started_ms,omitempty"`
	Kind        string  `json:"kind"`
	CacheStatus string  `json:"cache"`
	StatusCode  int     `json:"status"`
	Bytes       int     `json:"bytes"`
	TotalMs     float64 `json:"total_ms"`
	DNSMs       float64 `json:"dns_ms,omitempty"`
	ConnMs      float64 `json:"conn_ms,omitempty"`
	TTFBMs      float64 `json:"ttfb_ms,omitempty"`
	DiskMs      float64 `json:"disk_ms,omitempty"`
	InFlight    int64   `json:"in_flight"`
	Path        string  `json:"path"`
}

// AssetCacheTraceReport exposes concurrency, async disk queue pressure, per-status latency
// histograms, and slow/recent sanitized request timelines for local perf troubleshooting.
type AssetCacheTraceReport struct {
	TraceEnabled       bool                          `json:"trace_enabled"`
	InFlight           int64                         `json:"in_flight"`
	PeakInFlight       int64                         `json:"peak_in_flight"`
	DiskQueueLen       int                           `json:"disk_queue_len"`
	PeakDiskQueueLen   int                           `json:"peak_disk_queue_len"`
	DiskQueueBytes     int64                         `json:"disk_queue_bytes"`
	PeakDiskQueueBytes int64                         `json:"peak_disk_queue_bytes"`
	DiskWritesTotal    uint64                        `json:"disk_writes_total"`
	DiskWriteErrors    uint64                        `json:"disk_write_errors"`
	DiskWriteDropped   uint64                        `json:"disk_write_dropped"`
	DiskWriteAvgMs     float64                       `json:"disk_write_avg_ms"`
	DiskWriteMaxMs     float64                       `json:"disk_write_max_ms"`
	ByStatus           map[string]AssetLatencyBucket `json:"by_status,omitempty"`
	SlowRequests       []AssetTraceEvent             `json:"slow_requests,omitempty"`
	RecentRequests     []AssetTraceEvent             `json:"recent_requests,omitempty"`
	CharacterRequests  []AssetTraceEvent             `json:"character_requests,omitempty"`
}

type assetFetchTimings struct {
	dnsNs  int64
	connNs int64
	ttfbNs int64
	diskNs int64
}

// SharedAssetCacheOptions configures a SharedAssetCache instance.
type SharedAssetCacheOptions struct {
	DiskDir              string
	DeferDiskInit        bool // leave disk untouched until a cache-using worker requests a URL
	MaxMemBytes          int64
	MaxDiskBytes         int64
	MaxEntryBytes        int64
	HTTPClient           *http.Client
	AllowLoopbackForTest bool // unit tests only; production blocks loopback/private/link-local SSRF targets
}

type assetCacheEntry struct {
	Key          string
	ContentType  string
	ETag         string
	LastModified string
	Immutable    bool
	StoredAt     time.Time
	CheckedAt    time.Time
	Body         []byte
}

type diskAssetMeta struct {
	Key           string `json:"key"`
	ContentType   string `json:"content_type,omitempty"`
	ETag          string `json:"etag,omitempty"`
	LastModified  string `json:"last_modified,omitempty"`
	Immutable     bool   `json:"immutable,omitempty"`
	StoredAtUnix  int64  `json:"stored_at"`
	CheckedAtUnix int64  `json:"checked_at"`
	Size          int    `json:"size"`
}

var (
	errPrefetchBudgetExceeded = errors.New("prefetch byte budget exceeded")
	errPrefetchOversize       = errors.New("prefetch object exceeds max entry size")
)

type sfAssetCall struct {
	done        chan struct{}
	epoch       uint64
	cancelMu    sync.Mutex
	cancel      context.CancelFunc
	canceled    bool
	entry       *assetCacheEntry
	hit         string
	err         error
	// upstreamStatus & upstreamHeaders carry non-200 or non-shareable pass-through responses without caching.
	passStatus  int
	passHeaders http.Header
	passBody    []byte
	fgWaiters   atomic.Int64
	bgWaiters   atomic.Int64
	promoted    atomic.Bool
	bgInitiated bool
}

func (call *sfAssetCall) attachCancel(fn context.CancelFunc) {
	call.cancelMu.Lock()
	if call.canceled {
		call.cancelMu.Unlock()
		fn()
		return
	}
	call.cancel = fn
	call.cancelMu.Unlock()
}

func (call *sfAssetCall) abort() {
	call.cancelMu.Lock()
	call.canceled = true
	fn := call.cancel
	call.cancelMu.Unlock()
	if fn != nil {
		fn()
	}
}

type budgetedReader struct {
	r         io.Reader
	remaining *atomic.Int64
	promoted  *atomic.Bool
	maxBytes  int64
	readBytes int64
	bytesRead *atomic.Uint64
}

func (br *budgetedReader) Read(p []byte) (int, error) {
	n, err := br.r.Read(p)
	if n > 0 {
		br.readBytes += int64(n)
		isPromoted := br.promoted != nil && br.promoted.Load()
		if !isPromoted {
			if br.bytesRead != nil {
				br.bytesRead.Add(uint64(n))
			}
			if br.maxBytes > 0 && br.readBytes > br.maxBytes {
				return n, errPrefetchOversize
			}
			if br.remaining != nil && br.remaining.Add(-int64(n)) < 0 {
				return n, errPrefetchBudgetExceeded
			}
		}
	}
	return n, err
}

type diskWriteItem struct {
	entry *assetCacheEntry
	epoch uint64
}

type swrBackoffState struct {
	failures    int
	nextAllowed time.Time
}

type memLRUItem struct {
	key   string
	entry *assetCacheEntry
}

// SharedAssetCache is a process-shared, cross-worker, cross-restart static game asset cache
// hosted by the main shell on 127.0.0.1. It deduplicates concurrent multi-account logins via
// singleflight, keeps hot assets in a bounded RAM LRU, persists atomically to disk, and enforces
// strict origin allowlists + SSRF guards + zero-credential isolation.
type SharedAssetCache struct {
	initOnce             sync.Once
	initialized          atomic.Bool
	token                string
	diskDir              string
	maxMemBytes          int64
	maxDiskBytes         int64
	maxEntryBytes        int64
	allowLoopbackForTest bool
	httpClient           *http.Client

	originsMu      sync.RWMutex
	allowedOrigins map[string]struct{} // normalized lowercase "scheme://host"

	memMu    sync.Mutex
	memList  *list.List
	memMap   map[string]*list.Element
	memBytes int64

	sfMu       sync.Mutex
	sfCalls    map[string]*sfAssetCall
	cacheEpoch atomic.Uint64

	evictMu      sync.Mutex
	lastEvictRun time.Time

	diskOpMu       sync.Mutex
	diskIndexMu    sync.Mutex
	diskFileSizes  map[string]int64
	diskTotalBytes int64
	diskInitDone   chan struct{}

	diskWriteMu              sync.Mutex
	diskWriteCond            *sync.Cond
	diskWriteOrder           []string
	diskWriteMap             map[string]diskWriteItem
	diskWriteBytes           int64
	diskWriteActive          bool
	peakDiskQueue            int
	peakDiskQueueBytes       int64
	maxPendingDiskWrites     int
	maxPendingDiskWriteBytes int64

	bgSem           chan struct{}
	bgWG            sync.WaitGroup
	bgRevalMu       sync.Mutex
	bgRevalInFlight map[string]uint64
	bgRevalBackoff  map[string]swrBackoffState

	prefetchMu       sync.Mutex
	prefetchNeg404   map[string]time.Time
	prefetchWaveSeen map[string]time.Time
	prefetchCancels  map[uint64]context.CancelFunc
	prefetchWaveSeq  atomic.Uint64

	bootMu       sync.Mutex
	bootSessions map[string]time.Time

	fgInFlight       atomic.Int64
	inFlight         atomic.Int64
	peakInFlight     atomic.Int64
	diskWritesTotal  atomic.Uint64
	diskWriteErrors  atomic.Uint64
	diskWriteDropped atomic.Uint64
	diskWriteTotalNs atomic.Uint64
	diskWriteMaxNs   atomic.Int64

	traceEnabled       atomic.Bool
	traceMu            sync.Mutex
	traceBuckets       map[string]*assetLatencyAcc
	traceSlowRing      []AssetTraceEvent
	traceRecRing       []AssetTraceEvent
	traceCharacterRing []AssetTraceEvent
	traceCharacterNext int
	incidentTiming     atomic.Bool
	incidentAssets     assetIncidentHistory

	memHits              atomic.Uint64
	diskHits             atomic.Uint64
	staleHits            atomic.Uint64
	swrRevalidations     atomic.Uint64
	revalidated304       atomic.Uint64
	misses               atomic.Uint64
	coalesced            atomic.Uint64
	bypassed             atomic.Uint64
	upstreamErrors       atomic.Uint64
	upstreamBytes        atomic.Uint64
	servedBytes          atomic.Uint64
	savedBytes           atomic.Uint64
	prefetchRequests     atomic.Uint64
	prefetchSkippedFresh atomic.Uint64
	prefetchFetched      atomic.Uint64
	prefetchBytesRead    atomic.Uint64
	prefetchPromoted     atomic.Uint64
	prefetchBudgetAborts atomic.Uint64
	prefetchNeg404Hits   atomic.Uint64

	nowFn           func() time.Time // testable clock hook; defaults to time.Now
	warmDisplayOnce sync.Once
}

// NewSharedAssetCache constructs a SharedAssetCache backed by diskDir (may be empty for memory-only).
func NewSharedAssetCache(diskDir string) *SharedAssetCache {
	c := NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{DiskDir: diskDir})
	if strings.TrimSpace(diskDir) != "" {
		c.bgWG.Add(1)
		go func() {
			defer c.bgWG.Done()
			c.ensureDisplayImagesWarmed()
		}()
	}
	return c
}

func (c *SharedAssetCache) ensureDisplayImagesWarmed() {
	if c == nil || c.diskDir == "" {
		return
	}
	c.warmDisplayOnce.Do(func() {
		c.WarmDisplayImagesFromDisk(12<<20, 2500)
	})
}

// WarmDisplayImages is requested only by the first experimental worker.
// PackDisplayIcons uses the same sync.Once if the first request arrives early.
func (c *SharedAssetCache) WarmDisplayImages() {
	c.initialize()
	c.ensureDisplayImagesWarmed()
}

// NewSharedAssetCacheWithOptions constructs a SharedAssetCache with custom limits/transport.
func NewSharedAssetCacheWithOptions(opts SharedAssetCacheOptions) *SharedAssetCache {
	maxMem := opts.MaxMemBytes
	if maxMem <= 0 {
		maxMem = defaultAssetMemCapBytes
	}
	maxDisk := opts.MaxDiskBytes
	if maxDisk <= 0 {
		maxDisk = defaultAssetDiskCapBytes
	}
	maxEntry := opts.MaxEntryBytes
	if maxEntry <= 0 {
		maxEntry = defaultAssetMaxEntryBytes
	}

	diskDir := strings.TrimSpace(opts.DiskDir)
	c := &SharedAssetCache{
		diskDir:                  diskDir,
		maxMemBytes:              maxMem,
		maxDiskBytes:             maxDisk,
		maxEntryBytes:            maxEntry,
		allowLoopbackForTest:     opts.AllowLoopbackForTest,
		httpClient:               opts.HTTPClient,
		allowedOrigins:           make(map[string]struct{}),
		memList:                  list.New(),
		memMap:                   make(map[string]*list.Element),
		sfCalls:                  make(map[string]*sfAssetCall),
		diskFileSizes:            make(map[string]int64),
		diskInitDone:             make(chan struct{}),
		diskWriteMap:             make(map[string]diskWriteItem),
		maxPendingDiskWrites:     maxPendingDiskWrites,
		maxPendingDiskWriteBytes: maxPendingDiskWriteBytes,
		bgSem:                    make(chan struct{}, defaultBgConcurrencyLimit),
		bgRevalInFlight:          make(map[string]uint64),
		bgRevalBackoff:           make(map[string]swrBackoffState),
		prefetchNeg404:           make(map[string]time.Time),
		prefetchWaveSeen:         make(map[string]time.Time),
		prefetchCancels:          make(map[uint64]context.CancelFunc),
		bootSessions:             make(map[string]time.Time),
		traceBuckets:             make(map[string]*assetLatencyAcc),
		nowFn:                    time.Now,
	}
	if c.httpClient == nil {
		c.httpClient = newAssetCacheHTTPClient(opts.AllowLoopbackForTest, c.isOriginAllowed)
	}
	c.diskWriteCond = sync.NewCond(&c.diskWriteMu)
	if !opts.DeferDiskInit {
		c.initialize()
	}
	return c
}

func (c *SharedAssetCache) initialize() {
	c.initOnce.Do(func() {
		if c.diskDir != "" {
			_ = os.MkdirAll(c.diskDir, 0o755)
		}
		c.token = loadOrCreateAssetCapToken(c.diskDir)
		if c.diskDir != "" {
			go c.initDiskIndex()
		} else {
			close(c.diskInitDone)
		}
		c.initialized.Store(true)
	})
}

// loadOrCreateAssetCapToken returns a stable 16-hex-char (64-bit) capability token persisted
// in diskDir/.cap_token so Flash's internal URL cache keys survive DDTHub restarts and stay
// compact (well below Windows MAX_PATH). Memory-only instances use an ephemeral random token.
func loadOrCreateAssetCapToken(diskDir string) string {
	isValidHexToken := func(s string) bool {
		if len(s) < 16 || len(s) > 64 || len(s)%2 != 0 {
			return false
		}
		for i := 0; i < len(s); i++ {
			ch := s[i]
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
				return false
			}
		}
		return true
	}

	if diskDir != "" {
		tokPath := filepath.Join(diskDir, assetCapTokenFilename)
		if raw, err := os.ReadFile(tokPath); err == nil {
			tok := strings.ToLower(strings.TrimSpace(string(raw)))
			if isValidHexToken(tok) {
				return tok
			}
		}
	}

	var tokBytes [8]byte
	_, _ = rand.Read(tokBytes[:])
	tok := hex.EncodeToString(tokBytes[:])

	if diskDir != "" {
		tokPath := filepath.Join(diskDir, assetCapTokenFilename)
		var suffix [4]byte
		_, _ = rand.Read(suffix[:])
		tmpPath := tokPath + "." + hex.EncodeToString(suffix[:]) + ".tmp"
		if os.WriteFile(tmpPath, []byte(tok+"\n"), 0o600) == nil {
			if os.Rename(tmpPath, tokPath) != nil {
				_ = os.Remove(tmpPath)
			}
		}
	}
	return tok
}

func newAssetCacheHTTPClient(allowLoopback bool, isOriginAllowed func(string) bool) *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		MaxConnsPerHost:       32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !allowLoopback {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				ips, err := resolveValidatedPublicIPs(ctx, host)
				if err != nil {
					return nil, err
				}
				// Dial already-validated IPs in order (single DNS lookup + anti-rebinding + multi-IP CDN failover).
				var lastErr error
				for _, ip := range ips {
					conn, dErr := dialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
					if dErr == nil {
						return conn, nil
					}
					lastErr = dErr
					if ctx.Err() != nil {
						break
					}
				}
				return nil, lastErr
			}
			return dialer.DialContext(ctx, network, addr)
		},
	}
	return &http.Client{
		Transport: tr,
		Timeout:   25 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 4 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("disallowed redirect scheme")
			}
			// Never allow HTTPS -> HTTP downgrade on redirects.
			for _, prev := range via {
				if prev != nil && prev.URL != nil && strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
					return errors.New("disallowed https downgrade redirect")
				}
			}
			// Keep redirects strictly within authorized origins.
			if isOriginAllowed != nil && !isOriginAllowed(req.URL.String()) {
				return errors.New("disallowed cross-origin redirect")
			}
			if !allowLoopback {
				if err := validatePublicHost(req.Context(), req.URL.Hostname()); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// Token returns the per-process capability token required in /asset-cache/<token>/... paths.
func (c *SharedAssetCache) Token() string {
	if c == nil {
		return ""
	}
	c.initialize()
	return c.token
}

// RegisterOrigin authorizes an upstream origin (extracted from any full URL) for proxy/fetch access.
func (c *SharedAssetCache) RegisterOrigin(rawURL string) bool {
	if c == nil {
		return false
	}
	c.initialize()
	origin, ok := NormalizeAssetOrigin(rawURL)
	if !ok {
		return false
	}
	c.originsMu.Lock()
	c.allowedOrigins[origin] = struct{}{}
	c.originsMu.Unlock()
	return true
}

func (c *SharedAssetCache) isOriginAllowed(rawURL string) bool {
	origin, ok := NormalizeAssetOrigin(rawURL)
	if !ok {
		return false
	}
	c.originsMu.RLock()
	_, allowed := c.allowedOrigins[origin]
	c.originsMu.RUnlock()
	return allowed
}

// NormalizeAssetOrigin returns lowercase "scheme://host" for valid http/https URLs without userinfo.
func NormalizeAssetOrigin(rawURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" || u.User != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	return scheme + "://" + strings.ToLower(u.Host), true
}

// EncodeProxyOrigin encodes an origin ("http://host[:port]") into a compact, all-lowercase,
// URL-safe & MAX_PATH-friendly path segment (`h-<host>` / `s-<host>`, `:` -> `_`) so
// ActionScript URL.toLowerCase() never corrupts the encoded origin and Flash `.sol` paths stay
// safely below Windows' 260-char MAX_PATH. Exotic origins (e.g. IPv6 literals) fall back to hex.
func EncodeProxyOrigin(origin string) string {
	norm, ok := NormalizeAssetOrigin(origin)
	if !ok {
		return hex.EncodeToString([]byte(origin))
	}
	prefix := "h-"
	rest := strings.TrimPrefix(norm, "http://")
	if strings.HasPrefix(norm, "https://") {
		prefix = "s-"
		rest = strings.TrimPrefix(norm, "https://")
	}
	if isCompactProxyHost(rest) {
		return prefix + strings.Replace(rest, ":", "_", 1)
	}
	return hex.EncodeToString([]byte(norm))
}

func isCompactProxyHost(host string) bool {
	if host == "" || strings.Contains(host, "..") {
		return false
	}
	colons := 0
	for i := 0; i < len(host); i++ {
		ch := host[i]
		switch {
		case (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '.' || ch == '-':
		case ch == ':':
			colons++
			if colons > 1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// DecodeProxyOrigin decodes either the compact (`h-...` / `s-...`) or legacy hex proxy path
// segment back into a normalized origin ("http(s)://host[:port]").
func DecodeProxyOrigin(seg string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(seg))
	if s == "" || strings.ContainsAny(s, "/\\?#@%") || strings.Contains(s, "..") {
		return "", false
	}
	var candidate string
	if strings.HasPrefix(s, "h-") || strings.HasPrefix(s, "s-") {
		hostSeg := s[2:]
		if hostSeg == "" || strings.Contains(hostSeg, ":") || strings.Count(hostSeg, "_") > 1 {
			return "", false
		}
		for i := 0; i < len(hostSeg); i++ {
			ch := hostSeg[i]
			if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '.' || ch == '-' || ch == '_') {
				return "", false
			}
		}
		scheme := "http://"
		if strings.HasPrefix(s, "s-") {
			scheme = "https://"
		}
		candidate = scheme + strings.Replace(hostSeg, "_", ":", 1)
	} else {
		raw, err := hex.DecodeString(s)
		if err != nil || len(raw) == 0 {
			return "", false
		}
		candidate = string(raw)
	}
	u, err := url.Parse(candidate)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	if u.Path != "" && u.Path != "/" {
		return "", false
	}
	return NormalizeAssetOrigin(candidate)
}

// BuildFlashProxyURL rewrites an HTTP FLASHSITE/SITE URL onto the shared asset cache proxy endpoint.
func BuildFlashProxyURL(cacheBaseURL, upstreamURL string) (string, bool) {
	cacheBaseURL = strings.TrimRight(strings.TrimSpace(cacheBaseURL), "/")
	if cacheBaseURL == "" {
		return "", false
	}
	u, err := url.Parse(strings.TrimSpace(upstreamURL))
	if err != nil || u.Host == "" || u.User != nil {
		return "", false
	}
	if !strings.EqualFold(u.Scheme, "http") {
		return "", false
	}
	origin := "http://" + strings.ToLower(u.Host)
	pathPart := u.Path
	if pathPart == "" {
		pathPart = "/"
	}
	if !strings.HasPrefix(pathPart, "/") {
		pathPart = "/" + pathPart
	}
	if !strings.HasSuffix(pathPart, "/") {
		pathPart += "/"
	}
	return cacheBaseURL + "/proxy/" + EncodeProxyOrigin(origin) + pathPart, true
}

// IsCacheableRequestXML returns true iff a REQUEST_PATH relative path + query is a safe static XML
// with zero user/session credentials (never caches .ashx or authenticated queries).
func IsCacheableRequestXML(relPath string, query url.Values) bool {
	p := strings.ToLower(strings.TrimSpace(relPath))
	if p == "" || strings.Contains(p, "..") || strings.Contains(p, "://") || strings.Contains(p, "\\") {
		return false
	}
	if idx := strings.IndexByte(p, '?'); idx >= 0 {
		p = p[:idx]
	}
	if !strings.HasSuffix(p, ".xml") {
		return false
	}
	return !hasSensitiveQueryParam(query)
}

// IsCacheableFlashAsset returns true iff a FLASHSITE/SITE relative path + query is a safe static file.
func IsCacheableFlashAsset(relPath string, query url.Values) bool {
	p := strings.ToLower(strings.TrimSpace(relPath))
	if p == "" || strings.Contains(p, "..") || strings.Contains(p, "://") || strings.Contains(p, "\\") {
		return false
	}
	if idx := strings.IndexByte(p, '?'); idx >= 0 {
		p = p[:idx]
	}
	if hasSensitiveQueryParam(query) {
		return false
	}
	ext := strings.ToLower(filepath.Ext(p))
	switch ext {
	case ".swf", ".png", ".jpg", ".jpeg", ".gif", ".webp",
		".xml", ".txt", ".ui", ".mp3", ".wav", ".flv",
		".dat", ".bin", ".json", ".zip", ".css", ".ico":
		return true
	default:
		return false
	}
}

// IsImmutableFlashAsset returns true for version-stamped DDTank assets (e.g. 2_v3_6_2_u81.png).
func IsImmutableFlashAsset(relPath string) bool {
	p := strings.TrimSpace(relPath)
	if idx := strings.IndexByte(p, '?'); idx >= 0 {
		p = p[:idx]
	}
	return reImmutableFlashAsset.MatchString(p)
}

func hasSensitiveQueryParam(q url.Values) bool {
	for k := range q {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "selfid", "userid", "uid", "key", "user", "username", "pass", "password",
			"p", "token", "cookie", "smskey", "sign", "auth", "session", "sid",
			"openid", "openkey", "pfkey", "skey", "uin", "ticket":
			return true
		}
	}
	return false
}

func isCacheBusterParam(k string) bool {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "rnd", "rn", "rand", "r", "t", "_", "time", "timestamp", "nocache", "v_rnd":
		return true
	default:
		return false
	}
}

// isRandomFloatLV detects DDTank's random cache-buster passed in ?lv=0.37385450350120664
// (e.g. bullet121.swf / blastOut121.swf), while preserving integer version tags like ?lv=852.
func isRandomFloatLV(k string, vals []string) bool {
	if !strings.EqualFold(strings.TrimSpace(k), "lv") || len(vals) != 1 {
		return false
	}
	v := strings.TrimSpace(vals[0])
	if !strings.HasPrefix(v, "0.") || len(v) < 4 {
		return false
	}
	for i := 2; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

// isBareNumericCacheBuster detects DDTank's valueless random float/int query strings
// such as "1_v3_6_2_u80.png?0.002455896232277155" or "foo.swf?1733700000".
func isBareNumericCacheBuster(k string, vals []string) bool {
	if len(vals) != 1 || vals[0] != "" || k == "" {
		return false
	}
	dots := 0
	digits := 0
	for i := 0; i < len(k); i++ {
		ch := k[i]
		if ch >= '0' && ch <= '9' {
			digits++
		} else if ch == '.' {
			dots++
			if dots > 1 {
				return false
			}
		} else {
			return false
		}
	}
	return digits > 0
}

func canonicalAssetCacheKey(kind string, u *url.URL) string {
	cleanPath := collapseSlashes(strings.ToLower(u.Path))
	if !strings.HasPrefix(cleanPath, "/") {
		cleanPath = "/" + cleanPath
	}
	immutable := kind == AssetKindFlashSite && reImmutableFlashAsset.MatchString(cleanPath)
	q := u.Query()
	var keptKeys []string
	for k, vals := range q {
		if isCacheBusterParam(k) || isBareNumericCacheBuster(k, vals) || isRandomFloatLV(k, vals) {
			continue
		}
		// Immutable _vX_Y_Z_uN files already embed their exact version in the filename,
		// so redundant ?lv=852 query hints can be normalized away for higher hit rates.
		if immutable && strings.EqualFold(strings.TrimSpace(k), "lv") {
			continue
		}
		keptKeys = append(keptKeys, k)
	}
	sort.Strings(keptKeys)
	var qb strings.Builder
	for _, k := range keptKeys {
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		for _, v := range vals {
			if qb.Len() > 0 {
				qb.WriteByte('&')
			}
			qb.WriteString(url.QueryEscape(strings.ToLower(k)))
			qb.WriteByte('=')
			qb.WriteString(url.QueryEscape(v))
		}
	}
	base := kind + ":" + strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + cleanPath
	if qb.Len() > 0 {
		return base + "?" + qb.String()
	}
	return base
}

func collapseSlashes(p string) string {
	if !strings.Contains(p, "//") {
		return p
	}
	var b strings.Builder
	b.Grow(len(p))
	prevSlash := false
	for i := 0; i < len(p); i++ {
		if p[i] == '/' {
			if prevSlash {
				continue
			}
			prevSlash = true
		} else {
			prevSlash = false
		}
		b.WriteByte(p[i])
	}
	return b.String()
}

// hasIntegerLVParam reports whether query carries a DDTank integer version stamp such as ?lv=854
// (and NOT a random float cache-buster like ?lv=0.3738545). Because canonicalAssetCacheKey preserves
// integer ?lv= values, version upgrades automatically map to a new cache key and can safely use a
// 24-hour fresh TTL without risk of serving stale icons/assets.
func hasIntegerLVParam(q url.Values) bool {
	for k, vals := range q {
		if !strings.EqualFold(strings.TrimSpace(k), "lv") || len(vals) != 1 {
			continue
		}
		v := strings.TrimSpace(vals[0])
		if v == "" || len(v) > 10 {
			return false
		}
		for i := 0; i < len(v); i++ {
			if v[i] < '0' || v[i] > '9' {
				return false
			}
		}
		return true
	}
	return false
}

func assetPolicy(kind, pathLower string, query url.Values) (ttl time.Duration, immutable bool) {
	base := strings.ToLower(filepath.Base(pathLower))
	switch kind {
	case AssetKindConfig:
		return assetTTLConfig, false
	case AssetKindRequestXML:
		switch base {
		case "activelist.xml", "vote.xml", "activitysystemitems.xml", "activityquestlist.xml":
			return assetTTLRequestShort, false
		default:
			return assetTTLRequestStatic, false
		}
	case AssetKindFlashSite:
		if reImmutableFlashAsset.MatchString(pathLower) {
			return 365 * 24 * time.Hour, true
		}
		if base == "resourceupfile.xml" {
			return assetTTLFlashManifest, false
		}
		if base == "loading.swf" || base == "ddt_loading.swf" {
			return assetTTLFlashLoader, false
		}
		if hasIntegerLVParam(query) {
			return assetTTLFlashVersioned, false
		}
		return assetTTLFlashStatic, false
	default:
		return assetTTLConfig, false
	}
}

// isDisplayImagePath reports whether pathLower points to a static display image under /image/
// (equipment/weapon/item icons and avatars) that can safely tolerate conservative SWR.
func isDisplayImagePath(pathLower string) bool {
	clean := collapseSlashes(pathLower)
	if !strings.HasPrefix(clean, "/") {
		clean = "/" + clean
	}
	if !strings.HasPrefix(clean, "/image/") {
		return false
	}
	switch strings.ToLower(filepath.Ext(clean)) {
	case ".png", ".jpg", ".jpeg", ".gif":
		return true
	default:
		return false
	}
}

// assetSWRWindow returns the conservative stale-while-revalidate window past TTL.
// Only version-stamped (?lv=<int>) display images under /image/ qualify (Fresh=24h, SWR=7d).
// Control manifests, REQUEST_PATH/*.xml, loader SWFs, text configs, and unversioned SWFs return 0
// so they always perform synchronous 304 validation once expired.
func assetSWRWindow(kind, pathLower string, query url.Values) time.Duration {
	if kind != AssetKindFlashSite {
		return 0
	}
	if reImmutableFlashAsset.MatchString(pathLower) {
		return 0
	}
	if isDisplayImagePath(pathLower) && hasIntegerLVParam(query) {
		return assetSWRDisplayImageWindow
	}
	return 0
}

func validatePublicHost(ctx context.Context, host string) error {
	_, err := resolveValidatedPublicIPs(ctx, host)
	return err
}

func resolveValidatedPublicIPs(ctx context.Context, host string) ([]string, error) {
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	if host == "" {
		return nil, errors.New("empty upstream host")
	}
	if strings.EqualFold(host, "localhost") || strings.HasSuffix(strings.ToLower(host), ".localhost") {
		return nil, errors.New("loopback host blocked")
	}
	if ip := net.ParseIP(host); ip != nil {
		if isBlockedIP(ip) {
			return nil, fmt.Errorf("non-public IP blocked: %s", ip.String())
		}
		return []string{ip.String()}, nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IP resolved for %s", host)
	}
	var v4, v6 []string
	for _, ipa := range ips {
		if isBlockedIP(ipa.IP) {
			return nil, fmt.Errorf("resolved non-public IP blocked: %s", ipa.IP.String())
		}
		if ipa.IP.To4() != nil {
			v4 = append(v4, ipa.IP.String())
		} else {
			v6 = append(v6, ipa.IP.String())
		}
	}
	return append(v4, v6...), nil
}

func isBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified()
}

// sanitizePublicReferer strips path, query params, fragment, and userinfo from a Referer URL
// so session tokens on browser-login PageURLs can never leak to upstream CDNs via shared fetches.
func sanitizePublicReferer(raw string) string {
	orig, ok := NormalizeAssetOrigin(raw)
	if !ok {
		return ""
	}
	return orig + "/"
}

func headerContainsToken(hdr http.Header, name string, targets ...string) bool {
	for _, val := range hdr.Values(name) {
		for _, part := range strings.Split(val, ",") {
			tok := strings.ToLower(strings.TrimSpace(part))
			if eq := strings.IndexByte(tok, '='); eq > 0 {
				tok = strings.TrimSpace(tok[:eq])
			}
			for _, want := range targets {
				if tok == want {
					return true
				}
			}
		}
	}
	return false
}

func looksLikeHTMLBody(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) < 5 {
		return false
	}
	n := len(trimmed)
	if n > 64 {
		n = 64
	}
	low := strings.ToLower(string(trimmed[:n]))
	return strings.HasPrefix(low, "<!doctype html") ||
		strings.HasPrefix(low, "<html") ||
		strings.HasPrefix(low, "<head") ||
		strings.HasPrefix(low, "<script")
}

// isResponseShareable ensures private, cookie-varying, or HTML error/login responses returned with
// HTTP 200 are never admitted into the cross-account SharedAssetCache.
func isResponseShareable(kind, pathLower string, hdr http.Header, body []byte) bool {
	if headerContainsToken(hdr, "Cache-Control", "private", "no-store") {
		return false
	}
	if headerContainsToken(hdr, "Vary", "*", "cookie", "authorization") {
		return false
	}
	ctLow := strings.ToLower(strings.TrimSpace(hdr.Get("Content-Type")))
	if strings.Contains(ctLow, "text/html") || looksLikeHTMLBody(body) {
		// Static DDTank config/XML/SWF/PNG/UI/audio assets are never HTML pages.
		return false
	}
	_ = kind
	_ = pathLower
	return true
}

// Fetch retrieves a cacheable asset through Memory LRU -> Disk Cache -> singleflight Upstream
// (with conditional ETag/Last-Modified 304 revalidation when expired).
func (c *SharedAssetCache) Fetch(ctx context.Context, kind, upstreamURL, referer string) (body []byte, contentType string, statusCode int, cacheStatus string, err error) {
	c.fgInFlight.Add(1)
	defer c.fgInFlight.Add(-1)
	curInFlight := c.inFlight.Add(1)
	updateAtomicMaxInt64(&c.peakInFlight, curInFlight)
	defer c.inFlight.Add(-1)

	traceOn := c.traceEnabled.Load()
	var tStart time.Time
	var tm assetFetchTimings
	if traceOn {
		tStart = time.Now()
	}

	u, parseErr := url.Parse(strings.TrimSpace(upstreamURL))
	if parseErr != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, "", http.StatusBadRequest, "INVALID", errors.New("invalid upstream URL")
	}
	if !c.isOriginAllowed(upstreamURL) {
		return nil, "", http.StatusForbidden, "FORBIDDEN", errors.New("upstream origin not registered")
	}
	if !c.allowLoopbackForTest {
		if ip := net.ParseIP(u.Hostname()); ip != nil && isBlockedIP(ip) {
			return nil, "", http.StatusForbidden, "FORBIDDEN", errors.New("non-public upstream IP blocked")
		}
	}

	if traceOn {
		defer func() {
			c.recordAssetTrace(kind, u, cacheStatus, statusCode, len(body), tStart, tm, curInFlight, err)
		}()
	}

	pubReferer := sanitizePublicReferer(referer)
	pathLower := strings.ToLower(u.Path)
	if kind == AssetKindFlashSite && c.incidentTiming.Load() && isCharacterAssetPath(pathLower) {
		if tStart.IsZero() {
			tStart = time.Now()
		}
		defer func() {
			if c.incidentTiming.Load() {
				c.incidentAssets.add(time.Now(), tStart, cacheStatus, statusCode)
			}
		}()
	}
	cacheable := false
	switch kind {
	case AssetKindConfig:
		cacheable = !hasSensitiveQueryParam(u.Query())
	case AssetKindRequestXML:
		cacheable = IsCacheableRequestXML(u.Path, u.Query())
	case AssetKindFlashSite:
		cacheable = IsCacheableFlashAsset(u.Path, u.Query())
	default:
		return nil, "", http.StatusBadRequest, "INVALID", errors.New("unsupported asset kind")
	}

	if !cacheable {
		c.bypassed.Add(1)
		return c.fetchDirectPassthrough(ctx, upstreamURL, pubReferer, traceOn, &tm)
	}

	key := canonicalAssetCacheKey(kind, u)
	ttl, immutable := assetPolicy(kind, pathLower, u.Query())
	swr := assetSWRWindow(kind, pathLower, u.Query())
	now := c.nowFn()

	// 1. Hot RAM LRU check
	if ent, ok := c.getMem(key); ok {
		age := now.Sub(ent.CheckedAt)
		if ent.Immutable || immutable || age < ttl {
			c.memHits.Add(1)
			c.servedBytes.Add(uint64(len(ent.Body)))
			c.savedBytes.Add(uint64(len(ent.Body)))
			return ent.Body, ent.ContentType, http.StatusOK, "HIT_MEM", nil
		}
		if swr > 0 && age < ttl+swr {
			epoch := c.cacheEpoch.Load()
			c.staleHits.Add(1)
			c.servedBytes.Add(uint64(len(ent.Body)))
			c.savedBytes.Add(uint64(len(ent.Body)))
			c.triggerBackgroundSWR(epoch, kind, pathLower, key, upstreamURL, pubReferer, ent, immutable)
			return ent.Body, ent.ContentType, http.StatusOK, "HIT_STALE", nil
		}
	}

	// 2. Singleflight coalescing with reference-counted cancellation and foreground promotion.
	for attempt := 0; attempt < 2; attempt++ {
		c.sfMu.Lock()
		startEpoch := c.cacheEpoch.Load()
		if existing, ok := c.sfCalls[key]; ok {
			existing.fgWaiters.Add(1)
			wasPromoted := existing.promoted.Swap(true)
			if existing.bgInitiated && !wasPromoted {
				c.prefetchPromoted.Add(1)
			}
			c.sfMu.Unlock()

			select {
			case <-existing.done:
				c.releaseFlightWaiter(key, existing, true)
			case <-ctx.Done():
				c.releaseFlightWaiter(key, existing, true)
				return nil, "", http.StatusGatewayTimeout, "CANCELLED", ctx.Err()
			}
			if existing.err != nil {
				// If a background prefetch aborted on budget/oversize/cancel right as foreground joined,
				// transparently retry once as a clean foreground flight instead of surfacing 502 to Flash.
				if existing.bgInitiated && (errors.Is(existing.err, errPrefetchBudgetExceeded) || errors.Is(existing.err, errPrefetchOversize) || errors.Is(existing.err, context.Canceled)) {
					continue
				}
				return nil, "", http.StatusBadGateway, "ERROR", existing.err
			}
			if existing.passStatus != 0 {
				ct := ""
				if existing.passHeaders != nil {
					ct = existing.passHeaders.Get("Content-Type")
				}
				return existing.passBody, ct, existing.passStatus, "PASS", nil
			}
			c.coalesced.Add(1)
			c.servedBytes.Add(uint64(len(existing.entry.Body)))
			c.savedBytes.Add(uint64(len(existing.entry.Body)))
			return existing.entry.Body, existing.entry.ContentType, http.StatusOK, "COALESCED", nil
		}

		call := &sfAssetCall{
			done:  make(chan struct{}),
			epoch: startEpoch,
		}
		call.fgWaiters.Store(1)
		call.promoted.Store(true)
		flightCtx, flightCancel := context.WithTimeout(context.Background(), 25*time.Second)
		call.attachCancel(flightCancel)
		c.sfCalls[key] = call
		c.sfMu.Unlock()

		var tmPtr *assetFetchTimings
		if traceOn {
			tmPtr = &tm
		}
		go func() {
			defer flightCancel()
			ent, hitKind, passStatus, passHdrs, passBody, fetchErr := c.resolveMissOrRevalidate(
				flightCtx, startEpoch, kind, pathLower, key, upstreamURL, pubReferer, ttl, swr, immutable,
				call, nil, false, tmPtr,
			)
			call.entry = ent
			call.hit = hitKind
			call.passStatus = passStatus
			call.passHeaders = passHdrs
			call.passBody = passBody
			call.err = fetchErr
			close(call.done)

			c.sfMu.Lock()
			if c.sfCalls[key] == call {
				delete(c.sfCalls, key)
			}
			c.sfMu.Unlock()
		}()

		select {
		case <-call.done:
			c.releaseFlightWaiter(key, call, true)
		case <-ctx.Done():
			c.releaseFlightWaiter(key, call, true)
			return nil, "", http.StatusGatewayTimeout, "CANCELLED", ctx.Err()
		}

		if call.err != nil {
			return nil, "", http.StatusBadGateway, "ERROR", call.err
		}
		if call.passStatus != 0 {
			ct := ""
			if call.passHeaders != nil {
				ct = call.passHeaders.Get("Content-Type")
			}
			return call.passBody, ct, call.passStatus, "PASS", nil
		}
		c.servedBytes.Add(uint64(len(call.entry.Body)))
		if call.hit == "HIT_DISK" || call.hit == "REVAL_304" || call.hit == "HIT_STALE" {
			c.savedBytes.Add(uint64(len(call.entry.Body)))
		}
		return call.entry.Body, call.entry.ContentType, http.StatusOK, call.hit, nil
	}
	return nil, "", http.StatusBadGateway, "ERROR", errors.New("asset fetch retry exhausted")
}

func (c *SharedAssetCache) releaseFlightWaiter(key string, call *sfAssetCall, isFg bool) {
	if isFg {
		call.fgWaiters.Add(-1)
	} else {
		call.bgWaiters.Add(-1)
	}
	if call.fgWaiters.Load()+call.bgWaiters.Load() > 0 {
		return
	}
	// Double-check under sfMu so a concurrent joiner cannot race with cancellation.
	c.sfMu.Lock()
	stillEmpty := call.fgWaiters.Load()+call.bgWaiters.Load() <= 0
	if stillEmpty && c.sfCalls[key] == call {
		delete(c.sfCalls, key)
	}
	c.sfMu.Unlock()
	if stillEmpty {
		call.abort()
	}
}

func (c *SharedAssetCache) resolveMissOrRevalidate(
	ctx context.Context,
	startEpoch uint64,
	kind, pathLower, key, upstreamURL, referer string,
	ttl, swr time.Duration,
	immutable bool,
	call *sfAssetCall,
	bgBudget *atomic.Int64,
	isBgFlight bool,
	tm *assetFetchTimings,
) (*assetCacheEntry, string, int, http.Header, []byte, error) {
	now := c.nowFn()

	// Check memory again inside singleflight leader (another call may have populated it just before).
	var stale *assetCacheEntry
	if ent, ok := c.getMem(key); ok {
		age := now.Sub(ent.CheckedAt)
		if ent.Immutable || immutable || age < ttl {
			if !isBgFlight {
				c.memHits.Add(1)
			}
			return ent, "HIT_MEM", 0, nil, nil, nil
		}
		if !isBgFlight && swr > 0 && age < ttl+swr {
			c.staleHits.Add(1)
			c.triggerBackgroundSWR(startEpoch, kind, pathLower, key, upstreamURL, referer, ent, immutable)
			return ent, "HIT_STALE", 0, nil, nil, nil
		}
		stale = ent
	}

	// Check persistent disk cache if not in RAM.
	if stale == nil && c.diskDir != "" {
		var tDisk time.Time
		if tm != nil {
			tDisk = time.Now()
		}
		ent, ok := c.loadDisk(key, startEpoch)
		if tm != nil {
			tm.diskNs = time.Since(tDisk).Nanoseconds()
		}
		if ok {
			if ent.Immutable || immutable {
				ent.Immutable = true
				if c.cacheEpoch.Load() == startEpoch {
					c.putMem(ent)
				}
				if !isBgFlight {
					c.diskHits.Add(1)
				}
				return ent, "HIT_DISK", 0, nil, nil, nil
			}
			age := now.Sub(ent.CheckedAt)
			if age < ttl {
				if c.cacheEpoch.Load() == startEpoch {
					c.putMem(ent)
				}
				if !isBgFlight {
					c.diskHits.Add(1)
				}
				return ent, "HIT_DISK", 0, nil, nil, nil
			}
			if !isBgFlight && swr > 0 && age < ttl+swr {
				if c.cacheEpoch.Load() == startEpoch {
					c.putMem(ent)
				}
				c.staleHits.Add(1)
				c.triggerBackgroundSWR(startEpoch, kind, pathLower, key, upstreamURL, referer, ent, immutable)
				return ent, "HIT_STALE", 0, nil, nil, nil
			}
			stale = ent
		}
	}

	// Build upstream HTTP GET request (with conditional validators when we have a stale copy).
	reqCtx := ctx
	if tm != nil {
		reqCtx = attachAssetHTTPTrace(ctx, tm)
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, upstreamURL, nil)
	if err != nil {
		c.upstreamErrors.Add(1)
		return nil, "", 0, nil, nil, err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	if stale != nil {
		if stale.ETag != "" {
			req.Header.Set("If-None-Match", stale.ETag)
		}
		if stale.LastModified != "" {
			req.Header.Set("If-Modified-Since", stale.LastModified)
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			c.upstreamErrors.Add(1)
		}
		return nil, "", 0, nil, nil, err
	}
	defer resp.Body.Close()

	// Conditional 304 Not Modified: refresh timestamp & promote to RAM without re-downloading payload!
	if resp.StatusCode == http.StatusNotModified && stale != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		refreshed := &assetCacheEntry{
			Key:          stale.Key,
			ContentType:  stale.ContentType,
			ETag:         stale.ETag,
			LastModified: stale.LastModified,
			Immutable:    stale.Immutable || immutable,
			StoredAt:     stale.StoredAt,
			CheckedAt:    c.nowFn(),
			Body:         stale.Body,
		}
		if et := strings.TrimSpace(resp.Header.Get("ETag")); et != "" {
			refreshed.ETag = et
		}
		if lm := strings.TrimSpace(resp.Header.Get("Last-Modified")); lm != "" {
			refreshed.LastModified = lm
		}
		if c.cacheEpoch.Load() == startEpoch {
			c.putMem(refreshed)
			if c.diskDir != "" {
				c.enqueueDiskWrite(refreshed, startEpoch)
			}
		}
		if !isBgFlight {
			c.revalidated304.Add(1)
		}
		return refreshed, "REVAL_304", 0, nil, nil, nil
	}

	// Read body with streaming budget + early oversize abort for pure background prefetch,
	// seamlessly lifting budget limits if a foreground Flash caller promotes this flight mid-download!
	var body []byte
	var readErr error
	if isBgFlight {
		var promotedPtr *atomic.Bool
		if call != nil {
			promotedPtr = &call.promoted
		}
		br := &budgetedReader{
			r:         resp.Body,
			remaining: bgBudget,
			promoted:  promotedPtr,
			maxBytes:  c.maxEntryBytes,
			bytesRead: &c.prefetchBytesRead,
		}
		body, readErr = io.ReadAll(io.LimitReader(br, c.maxEntryBytes+1))
	} else {
		body, readErr = io.ReadAll(io.LimitReader(resp.Body, c.maxEntryBytes+1))
	}
	if readErr != nil {
		if errors.Is(readErr, errPrefetchBudgetExceeded) || errors.Is(readErr, errPrefetchOversize) {
			c.prefetchBudgetAborts.Add(1)
			c.upstreamBytes.Add(uint64(len(body)))
			return nil, "", 0, nil, nil, readErr
		}
		if !errors.Is(readErr, context.Canceled) {
			c.upstreamErrors.Add(1)
		}
		return nil, "", 0, nil, nil, readErr
	}
	c.upstreamBytes.Add(uint64(len(body)))

	if resp.StatusCode != http.StatusOK || len(body) == 0 || int64(len(body)) > c.maxEntryBytes {
		if isBgFlight && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone) && c.cacheEpoch.Load() == startEpoch {
			c.recordPrefetchNeg404(key)
		}
		if resp.StatusCode == http.StatusOK && int64(len(body)) > c.maxEntryBytes {
			// Only read remainder for foreground (or promoted) callers; pure background aborts immediately.
			isPromoted := !isBgFlight || (call != nil && call.promoted.Load())
			if isPromoted {
				if rest, rErr := io.ReadAll(resp.Body); rErr == nil {
					c.upstreamBytes.Add(uint64(len(rest)))
					body = append(body, rest...)
				}
			} else {
				c.prefetchBudgetAborts.Add(1)
				return nil, "", 0, nil, nil, errPrefetchOversize
			}
		}
		return nil, "", resp.StatusCode, resp.Header.Clone(), body, nil
	}

	if !isResponseShareable(kind, pathLower, resp.Header, body) {
		return nil, "", resp.StatusCode, resp.Header.Clone(), body, nil
	}

	now = c.nowFn()
	ent := &assetCacheEntry{
		Key:          key,
		ContentType:  strings.TrimSpace(resp.Header.Get("Content-Type")),
		ETag:         strings.TrimSpace(resp.Header.Get("ETag")),
		LastModified: strings.TrimSpace(resp.Header.Get("Last-Modified")),
		Immutable:    immutable,
		StoredAt:     now,
		CheckedAt:    now,
		Body:         body,
	}
	if c.cacheEpoch.Load() == startEpoch {
		c.putMem(ent)
		if c.diskDir != "" {
			c.enqueueDiskWrite(ent, startEpoch)
		}
	}
	if isBgFlight {
		c.prefetchFetched.Add(1)
	} else {
		c.misses.Add(1)
	}
	return ent, "MISS", 0, nil, nil, nil
}

func swrBackoffDuration(failures int) time.Duration {
	switch {
	case failures <= 1:
		return 1 * time.Minute
	case failures == 2:
		return 5 * time.Minute
	default:
		return 15 * time.Minute
	}
}

// WaitBackgroundTasks blocks until all active background SWR/prefetch tasks have finished (useful in tests).
func (c *SharedAssetCache) WaitBackgroundTasks() {
	if c == nil {
		return
	}
	c.bgWG.Wait()
}

// triggerBackgroundSWR schedules a deduplicated, concurrency-bounded, epoch-guarded background
// conditional refresh for a display image served from its conservative SWR window.
// It NEVER falls back to uncached passthrough and backs off exponentially (1m -> 5m -> 15m) on errors.
func (c *SharedAssetCache) triggerBackgroundSWR(
	epoch uint64,
	kind, pathLower, key, upstreamURL, referer string,
	stale *assetCacheEntry,
	immutable bool,
) {
	if c == nil || stale == nil || c.cacheEpoch.Load() != epoch {
		return
	}
	now := c.nowFn()
	c.bgRevalMu.Lock()
	if _, active := c.bgRevalInFlight[key]; active {
		c.bgRevalMu.Unlock()
		return
	}
	if len(c.bgRevalInFlight) >= maxPendingSWRTasks {
		c.bgRevalMu.Unlock()
		return
	}
	if bo, ok := c.bgRevalBackoff[key]; ok && now.Before(bo.nextAllowed) {
		c.bgRevalMu.Unlock()
		return
	}
	c.bgRevalInFlight[key] = epoch
	c.bgRevalMu.Unlock()

	c.bgWG.Add(1)
	go func() {
		defer c.bgWG.Done()
		defer func() {
			c.bgRevalMu.Lock()
			if c.bgRevalInFlight[key] == epoch {
				delete(c.bgRevalInFlight, key)
			}
			c.bgRevalMu.Unlock()
		}()

		// Bounded shared background concurrency pool.
		c.bgSem <- struct{}{}
		defer func() { <-c.bgSem }()

		if c.cacheEpoch.Load() != epoch {
			return
		}
		u, parseErr := url.Parse(upstreamURL)
		if parseErr != nil || !c.isOriginAllowed(upstreamURL) || kind != AssetKindFlashSite || !IsCacheableFlashAsset(u.Path, u.Query()) {
			return
		}

		recordFailure := func() {
			if c.cacheEpoch.Load() != epoch {
				return
			}
			c.bgRevalMu.Lock()
			bo := c.bgRevalBackoff[key]
			bo.failures++
			bo.nextAllowed = c.nowFn().Add(swrBackoffDuration(bo.failures))
			c.bgRevalBackoff[key] = bo
			c.bgRevalMu.Unlock()
		}
		clearFailure := func() {
			c.bgRevalMu.Lock()
			delete(c.bgRevalBackoff, key)
			c.bgRevalMu.Unlock()
		}

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstreamURL, nil)
		if err != nil {
			recordFailure()
			return
		}
		req.Header.Set("User-Agent", DefaultUserAgent)
		if referer != "" {
			req.Header.Set("Referer", referer)
		}
		if stale.ETag != "" {
			req.Header.Set("If-None-Match", stale.ETag)
		}
		if stale.LastModified != "" {
			req.Header.Set("If-Modified-Since", stale.LastModified)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			c.upstreamErrors.Add(1)
			recordFailure()
			return
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusNotModified {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			if c.cacheEpoch.Load() != epoch {
				return
			}
			refreshed := &assetCacheEntry{
				Key:          stale.Key,
				ContentType:  stale.ContentType,
				ETag:         stale.ETag,
				LastModified: stale.LastModified,
				Immutable:    stale.Immutable || immutable,
				StoredAt:     stale.StoredAt,
				CheckedAt:    c.nowFn(),
				Body:         stale.Body,
			}
			if et := strings.TrimSpace(resp.Header.Get("ETag")); et != "" {
				refreshed.ETag = et
			}
			if lm := strings.TrimSpace(resp.Header.Get("Last-Modified")); lm != "" {
				refreshed.LastModified = lm
			}
			c.putMem(refreshed)
			if c.diskDir != "" {
				c.enqueueDiskWrite(refreshed, epoch)
			}
			c.revalidated304.Add(1)
			c.swrRevalidations.Add(1)
			clearFailure()
			return
		}

		if resp.StatusCode != http.StatusOK {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			recordFailure()
			return
		}

		// Background SWR aborts immediately if response exceeds maxEntryBytes (never reads unbounded remainder).
		body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxEntryBytes+1))
		if err != nil {
			c.upstreamErrors.Add(1)
			recordFailure()
			return
		}
		c.upstreamBytes.Add(uint64(len(body)))
		if len(body) == 0 || int64(len(body)) > c.maxEntryBytes || !isResponseShareable(kind, pathLower, resp.Header, body) {
			recordFailure()
			return
		}
		if c.cacheEpoch.Load() != epoch {
			return
		}
		ts := c.nowFn()
		ent := &assetCacheEntry{
			Key:          key,
			ContentType:  strings.TrimSpace(resp.Header.Get("Content-Type")),
			ETag:         strings.TrimSpace(resp.Header.Get("ETag")),
			LastModified: strings.TrimSpace(resp.Header.Get("Last-Modified")),
			Immutable:    immutable,
			StoredAt:     ts,
			CheckedAt:    ts,
			Body:         body,
		}
		c.putMem(ent)
		if c.diskDir != "" {
			c.enqueueDiskWrite(ent, epoch)
		}
		c.swrRevalidations.Add(1)
		clearFailure()
	}()
}

func (c *SharedAssetCache) fetchDirectPassthrough(ctx context.Context, upstreamURL, referer string, traceOn bool, tm *assetFetchTimings) ([]byte, string, int, string, error) {
	reqCtx := ctx
	if traceOn && tm != nil {
		reqCtx = attachAssetHTTPTrace(ctx, tm)
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, upstreamURL, nil)
	if err != nil {
		c.upstreamErrors.Add(1)
		return nil, "", http.StatusBadGateway, "ERROR", err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.upstreamErrors.Add(1)
		return nil, "", http.StatusBadGateway, "ERROR", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		c.upstreamErrors.Add(1)
		return nil, "", http.StatusBadGateway, "ERROR", err
	}
	c.upstreamBytes.Add(uint64(len(body)))
	c.servedBytes.Add(uint64(len(body)))
	return body, resp.Header.Get("Content-Type"), resp.StatusCode, "BYPASS", nil
}

// getMem fetches an entry from the hot RAM LRU and moves it to front.
func (c *SharedAssetCache) getMem(key string) (*assetCacheEntry, bool) {
	c.memMu.Lock()
	defer c.memMu.Unlock()
	if elem, ok := c.memMap[key]; ok {
		c.memList.MoveToFront(elem)
		return elem.Value.(*memLRUItem).entry, true
	}
	return nil, false
}

// putMem inserts/updates an entry in the bounded RAM LRU, evicting oldest entries if over cap.
func (c *SharedAssetCache) putMem(ent *assetCacheEntry) {
	if ent == nil || int64(len(ent.Body)) > c.maxMemBytes {
		return
	}
	c.memMu.Lock()
	defer c.memMu.Unlock()
	if elem, ok := c.memMap[ent.Key]; ok {
		item := elem.Value.(*memLRUItem)
		c.memBytes -= int64(len(item.entry.Body))
		item.entry = ent
		c.memBytes += int64(len(ent.Body))
		c.memList.MoveToFront(elem)
	} else {
		elem := c.memList.PushFront(&memLRUItem{key: ent.Key, entry: ent})
		c.memMap[ent.Key] = elem
		c.memBytes += int64(len(ent.Body))
	}
	for c.memBytes > c.maxMemBytes && c.memList.Len() > 0 {
		back := c.memList.Back()
		if back == nil {
			break
		}
		item := back.Value.(*memLRUItem)
		c.memList.Remove(back)
		delete(c.memMap, item.key)
		c.memBytes -= int64(len(item.entry.Body))
	}
}

func (c *SharedAssetCache) diskPathForKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(c.diskDir, hex.EncodeToString(sum[:])+".cache")
}

func (c *SharedAssetCache) initDiskIndex() {
	defer close(c.diskInitDone)
	if c.diskDir == "" {
		return
	}
	entries, err := os.ReadDir(c.diskDir)
	if err != nil {
		return
	}
	scanned := make(map[string]int64, len(entries))
	var total int64
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".cache") {
			continue
		}
		if info, err := de.Info(); err == nil {
			sz := info.Size()
			scanned[de.Name()] = sz
			total += sz
		}
	}
	c.diskIndexMu.Lock()
	// Merge with any files recorded concurrently before init completed.
	for name, sz := range scanned {
		if _, exists := c.diskFileSizes[name]; !exists {
			c.diskFileSizes[name] = sz
			c.diskTotalBytes += sz
		}
	}
	c.diskIndexMu.Unlock()
}

// WarmDisplayImagesFromDisk asynchronously pre-populates small cached `/image/` display icons
// (<=64 KiB) from diskDir into hot RAM LRU (`memCache`) on cold app startup so opening Bag or
// Warehouse serves previously seen item icons at ~0.02ms RAM speed with zero disk I/O.
// Stops immediately if Clear() advances cacheEpoch or once maxBytes / maxFiles budget is reached.
func (c *SharedAssetCache) WarmDisplayImagesFromDisk(maxBytes int64, maxFiles int) int {
	if c == nil || c.diskDir == "" || maxBytes <= 0 || maxFiles <= 0 {
		return 0
	}
	if capLimit := c.maxMemBytes / 4; capLimit > 0 && maxBytes > capLimit {
		maxBytes = capLimit
	}
	startEpoch := c.cacheEpoch.Load()
	entries, err := os.ReadDir(c.diskDir)
	if err != nil {
		return 0
	}
	const maxIconDiskFileBytes = 64<<10 + 1024
	var warmedBytes int64
	warmed := 0
	for _, de := range entries {
		if warmed >= maxFiles || warmedBytes >= maxBytes {
			break
		}
		if c.cacheEpoch.Load() != startEpoch {
			break
		}
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".cache") {
			continue
		}
		info, err := de.Info()
		if err != nil || info.Size() <= 0 || info.Size() > maxIconDiskFileBytes {
			continue
		}
		p := filepath.Join(c.diskDir, de.Name())
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		nl := bytes.IndexByte(raw, '\n')
		if nl <= 0 || nl+1 >= len(raw) {
			continue
		}
		var meta diskAssetMeta
		if err := json.Unmarshal(bytes.TrimSpace(raw[:nl]), &meta); err != nil {
			continue
		}
		body := raw[nl+1:]
		if meta.Size <= 0 || len(body) != meta.Size || meta.Size > 64<<10 {
			continue
		}
		if !strings.HasPrefix(meta.Key, AssetKindFlashSite+":") {
			continue
		}
		u, err := url.Parse(strings.TrimPrefix(meta.Key, AssetKindFlashSite+":"))
		if err != nil || !isDisplayImagePath(strings.ToLower(u.Path)) {
			continue
		}
		if c.cacheEpoch.Load() != startEpoch {
			break
		}
		c.memMu.Lock()
		_, exists := c.memMap[meta.Key]
		c.memMu.Unlock()
		if exists {
			continue
		}
		ent := &assetCacheEntry{
			Key:          meta.Key,
			ContentType:  meta.ContentType,
			ETag:         meta.ETag,
			LastModified: meta.LastModified,
			Immutable:    meta.Immutable,
			StoredAt:     time.Unix(meta.StoredAtUnix, 0),
			CheckedAt:    time.Unix(meta.CheckedAtUnix, 0),
			Body:         append([]byte(nil), body...),
		}
		if c.cacheEpoch.Load() != startEpoch {
			break
		}
		c.putMem(ent)
		warmed++
		warmedBytes += int64(len(ent.Body))
	}
	return warmed
}

// PackDisplayIcons serializes cached small `/image/` display icons (<=64 KiB, PNG/JPG/GIF) from
// hot RAM LRU into a compact binary stream natively readable by AS3 ByteArray (`readUTF` + `readUnsignedInt` + `readBytes`):
//
//	repeated [uint16 BE keyLen][key UTF-8][uint32 BE dataLen][imageBytes]
//
// Keys are canonical lowercase paths starting at "/image/" without query strings so Flash's
// LoaderSavingManager.loadCachedFile can hit them synchronously in O(1) RAM regardless of port/token/?lv=.
// Bag/Warehouse `icon*` assets are prioritized ahead of larger battle sprites (`game.png`/`show.png`).
func (c *SharedAssetCache) PackDisplayIcons(maxBytes int64, maxIcons int) ([]byte, int) {
	if c == nil || maxBytes <= 0 || maxIcons <= 0 {
		return nil, 0
	}
	// On a cold app start, ensure disk-persisted icons are warmed into memCache (synchronizing with
	// NewSharedAssetCache's startup goroutine via sync.Once) so the very first login receives the full pack.
	if c.diskDir != "" {
		c.ensureDisplayImagesWarmed()
	}

	type packedIcon struct {
		key  string
		body []byte
	}
	seen := make(map[string]struct{}, 512)
	icons := make([]packedIcon, 0, 512)
	others := make([]packedIcon, 0, 256)

	c.memMu.Lock()
	for elem := c.memList.Front(); elem != nil; elem = elem.Next() {
		it := elem.Value.(*memLRUItem)
		if it == nil || it.entry == nil {
			continue
		}
		ent := it.entry
		if len(ent.Body) == 0 || len(ent.Body) > 64<<10 {
			continue
		}
		if !strings.HasPrefix(ent.Key, AssetKindFlashSite+":") {
			continue
		}
		u, err := url.Parse(strings.TrimPrefix(ent.Key, AssetKindFlashSite+":"))
		if err != nil {
			continue
		}
		cleanPath := collapseSlashes(strings.ToLower(u.Path))
		if !strings.HasPrefix(cleanPath, "/") {
			cleanPath = "/" + cleanPath
		}
		if !isDisplayImagePath(cleanPath) || len(cleanPath) > 0xFFFF {
			continue
		}
		if _, dup := seen[cleanPath]; dup {
			continue
		}
		seen[cleanPath] = struct{}{}
		item := packedIcon{key: cleanPath, body: ent.Body}
		if strings.Contains(cleanPath, "icon") {
			icons = append(icons, item)
		} else {
			others = append(others, item)
		}
	}
	c.memMu.Unlock()

	if len(icons) == 0 && len(others) == 0 {
		return nil, 0
	}
	selected := make([]packedIcon, 0, min(len(icons)+len(others), maxIcons))
	var totalBytes int64
	appendFrom := func(src []packedIcon) {
		for _, it := range src {
			if len(selected) >= maxIcons {
				return
			}
			recSize := int64(2 + len(it.key) + 4 + len(it.body))
			if totalBytes+recSize > maxBytes && len(selected) > 0 {
				continue
			}
			selected = append(selected, it)
			totalBytes += recSize
		}
	}
	appendFrom(icons)
	appendFrom(others)
	if len(selected) == 0 {
		return nil, 0
	}
	var buf bytes.Buffer
	buf.Grow(int(totalBytes))
	var hdr [4]byte
	for _, it := range selected {
		binary.BigEndian.PutUint16(hdr[:2], uint16(len(it.key)))
		buf.Write(hdr[:2])
		buf.WriteString(it.key)
		binary.BigEndian.PutUint32(hdr[:4], uint32(len(it.body)))
		buf.Write(hdr[:4])
		buf.Write(it.body)
	}
	return buf.Bytes(), len(selected)
}

func (c *SharedAssetCache) recordDiskFileSize(name string, sz int64) {
	if name == "" || sz < 0 {
		return
	}
	c.diskIndexMu.Lock()
	if old, ok := c.diskFileSizes[name]; ok {
		c.diskTotalBytes -= old
	}
	c.diskFileSizes[name] = sz
	c.diskTotalBytes += sz
	c.diskIndexMu.Unlock()
}

func (c *SharedAssetCache) removeDiskFileSize(name string) {
	if name == "" {
		return
	}
	c.diskIndexMu.Lock()
	if old, ok := c.diskFileSizes[name]; ok {
		delete(c.diskFileSizes, name)
		c.diskTotalBytes -= old
		if c.diskTotalBytes < 0 {
			c.diskTotalBytes = 0
		}
	}
	c.diskIndexMu.Unlock()
}

func (c *SharedAssetCache) diskStatsO1() (entries int, totalBytes int64) {
	c.diskIndexMu.Lock()
	entries = len(c.diskFileSizes)
	totalBytes = c.diskTotalBytes
	c.diskIndexMu.Unlock()
	return entries, totalBytes
}

func (c *SharedAssetCache) loadDisk(key string, wantEpoch uint64) (*assetCacheEntry, bool) {
	// Fast path: if an entry was evicted from RAM LRU while still waiting in the async disk queue,
	// serve it directly from the pending write buffer without touching the filesystem.
	c.diskWriteMu.Lock()
	pending, hasPending := c.diskWriteMap[key]
	c.diskWriteMu.Unlock()
	if hasPending && pending.entry != nil && pending.epoch == wantEpoch {
		return pending.entry, true
	}

	p := c.diskPathForKey(key)
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	defer f.Close()

	info, statErr := f.Stat()
	br := bufio.NewReaderSize(f, 64*1024)
	metaLine, err := br.ReadBytes('\n')
	if err != nil || len(metaLine) == 0 {
		return nil, false
	}
	var meta diskAssetMeta
	if err := json.Unmarshal(bytes.TrimSpace(metaLine), &meta); err != nil {
		return nil, false
	}
	if meta.Key != key || meta.Size <= 0 || int64(meta.Size) > c.maxEntryBytes {
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(br, int64(meta.Size)+1))
	if err != nil || len(body) != meta.Size {
		return nil, false
	}
	// Throttled mtime touch for LRU disk eviction without incurring a synchronous NTFS write on every hit.
	now := c.nowFn()
	if statErr == nil && now.Sub(info.ModTime()) > assetDiskTouchInterval {
		_ = os.Chtimes(p, now, now)
	}
	return &assetCacheEntry{
		Key:          meta.Key,
		ContentType:  meta.ContentType,
		ETag:         meta.ETag,
		LastModified: meta.LastModified,
		Immutable:    meta.Immutable,
		StoredAt:     time.Unix(meta.StoredAtUnix, 0),
		CheckedAt:    time.Unix(meta.CheckedAtUnix, 0),
		Body:         body,
	}, true
}

// enqueueDiskWrite schedules ent for non-blocking background persistence on an on-demand worker
// goroutine (exits cleanly once drained, zero leaked idle goroutines).
func (c *SharedAssetCache) enqueueDiskWrite(ent *assetCacheEntry, epoch uint64) {
	if c == nil || c.diskDir == "" || ent == nil || len(ent.Body) == 0 {
		return
	}
	if c.cacheEpoch.Load() != epoch {
		return
	}
	c.diskWriteMu.Lock()
	if c.cacheEpoch.Load() != epoch {
		c.diskWriteMu.Unlock()
		return
	}
	maxEntries := c.maxPendingDiskWrites
	if maxEntries <= 0 {
		maxEntries = maxPendingDiskWrites
	}
	maxBytes := c.maxPendingDiskWriteBytes
	if maxBytes <= 0 {
		maxBytes = maxPendingDiskWriteBytes
	}
	entryBytes := int64(len(ent.Body))
	if entryBytes > maxBytes {
		c.diskWriteDropped.Add(1)
		c.diskWriteMu.Unlock()
		return
	}
	if old, exists := c.diskWriteMap[ent.Key]; exists {
		var oldBytes int64
		if old.entry != nil {
			oldBytes = int64(len(old.entry.Body))
		}
		c.diskWriteBytes -= oldBytes
		for len(c.diskWriteOrder) > 1 && c.diskWriteBytes+entryBytes > maxBytes {
			oldest := c.diskWriteOrder[0]
			if oldest == ent.Key {
				// Avoid evicting the key being updated; pop the next oldest instead.
				oldest = c.diskWriteOrder[1]
				c.diskWriteOrder = append(c.diskWriteOrder[:1], c.diskWriteOrder[2:]...)
			} else {
				c.diskWriteOrder = c.diskWriteOrder[1:]
			}
			if ev, ok := c.diskWriteMap[oldest]; ok {
				if ev.entry != nil {
					c.diskWriteBytes -= int64(len(ev.entry.Body))
				}
				delete(c.diskWriteMap, oldest)
				c.diskWriteDropped.Add(1)
			}
		}
		c.diskWriteMap[ent.Key] = diskWriteItem{entry: ent, epoch: epoch}
		c.diskWriteBytes += entryBytes
		if c.diskWriteBytes < 0 {
			c.diskWriteBytes = entryBytes
		}
		if c.diskWriteBytes > c.peakDiskQueueBytes {
			c.peakDiskQueueBytes = c.diskWriteBytes
		}
	} else {
		for len(c.diskWriteOrder) >= maxEntries || (len(c.diskWriteOrder) > 0 && c.diskWriteBytes+entryBytes > maxBytes) {
			oldest := c.diskWriteOrder[0]
			c.diskWriteOrder = c.diskWriteOrder[1:]
			if ev, ok := c.diskWriteMap[oldest]; ok {
				if ev.entry != nil {
					c.diskWriteBytes -= int64(len(ev.entry.Body))
				}
				delete(c.diskWriteMap, oldest)
				c.diskWriteDropped.Add(1)
			}
		}
		if c.diskWriteBytes < 0 {
			c.diskWriteBytes = 0
		}
		c.diskWriteOrder = append(c.diskWriteOrder, ent.Key)
		c.diskWriteMap[ent.Key] = diskWriteItem{entry: ent, epoch: epoch}
		c.diskWriteBytes += entryBytes
		if len(c.diskWriteOrder) > c.peakDiskQueue {
			c.peakDiskQueue = len(c.diskWriteOrder)
		}
		if c.diskWriteBytes > c.peakDiskQueueBytes {
			c.peakDiskQueueBytes = c.diskWriteBytes
		}
	}
	if !c.diskWriteActive {
		c.diskWriteActive = true
		go c.drainDiskWrites()
	}
	c.diskWriteMu.Unlock()
}

func (c *SharedAssetCache) drainDiskWrites() {
	wroteAny := false
	for {
		c.diskWriteMu.Lock()
		if len(c.diskWriteOrder) == 0 {
			if wroteAny {
				wroteAny = false
				c.diskWriteMu.Unlock()
				c.maybeEvictDiskInline()
				continue
			}
			c.diskWriteOrder = nil
			c.diskWriteBytes = 0
			c.diskWriteActive = false
			c.diskWriteCond.Broadcast()
			c.diskWriteMu.Unlock()
			return
		}
		key := c.diskWriteOrder[0]
		c.diskWriteOrder = c.diskWriteOrder[1:]
		item := c.diskWriteMap[key]
		delete(c.diskWriteMap, key)
		if item.entry != nil {
			c.diskWriteBytes -= int64(len(item.entry.Body))
			if c.diskWriteBytes < 0 {
				c.diskWriteBytes = 0
			}
		}
		c.diskWriteMu.Unlock()

		if item.entry != nil && item.epoch == c.cacheEpoch.Load() {
			t0 := time.Now()
			if err := c.saveDisk(item.entry, item.epoch); err == nil {
				wroteAny = true
				durNs := time.Since(t0).Nanoseconds()
				c.diskWritesTotal.Add(1)
				c.diskWriteTotalNs.Add(uint64(durNs))
				updateAtomicMaxInt64(&c.diskWriteMaxNs, durNs)
			} else {
				c.diskWriteErrors.Add(1)
			}
		}
	}
}

// FlushDiskWrites blocks until all queued background disk writes have finished persisting.
func (c *SharedAssetCache) FlushDiskWrites() {
	if c == nil || c.diskWriteCond == nil || !c.initialized.Load() {
		return
	}
	if c.diskInitDone != nil {
		<-c.diskInitDone
	}
	c.bgWG.Wait()
	c.diskWriteMu.Lock()
	for c.diskWriteActive || len(c.diskWriteOrder) > 0 {
		c.diskWriteCond.Wait()
	}
	c.diskWriteMu.Unlock()
}

func (c *SharedAssetCache) saveDisk(ent *assetCacheEntry, epoch uint64) error {
	if c.diskDir == "" || ent == nil || len(ent.Body) == 0 {
		return nil
	}
	meta := diskAssetMeta{
		Key:           ent.Key,
		ContentType:   ent.ContentType,
		ETag:          ent.ETag,
		LastModified:  ent.LastModified,
		Immutable:     ent.Immutable,
		StoredAtUnix:  ent.StoredAt.Unix(),
		CheckedAtUnix: ent.CheckedAt.Unix(),
		Size:          len(ent.Body),
	}
	metaRaw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	finalPath := c.diskPathForKey(ent.Key)
	var suffix [6]byte
	_, _ = rand.Read(suffix[:])
	tmpPath := finalPath + "." + hex.EncodeToString(suffix[:]) + ".tmp"

	c.diskOpMu.Lock()
	defer c.diskOpMu.Unlock()
	if c.cacheEpoch.Load() != epoch {
		return nil
	}

	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(metaRaw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := f.Write([]byte{'\n'}); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if _, err := f.Write(ent.Body); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		// On Windows, if destination is momentarily locked, clean up tmp and ignore best-effort.
		_ = os.Remove(tmpPath)
		return err
	}
	c.recordDiskFileSize(filepath.Base(finalPath), int64(len(metaRaw)+1+len(ent.Body)))
	return nil
}

func (c *SharedAssetCache) maybeEvictDiskInline() {
	if c.diskDir == "" || c.maxDiskBytes <= 0 {
		return
	}
	if _, total := c.diskStatsO1(); total <= c.maxDiskBytes {
		return
	}
	c.evictMu.Lock()
	if time.Since(c.lastEvictRun) < time.Minute {
		c.evictMu.Unlock()
		return
	}
	c.lastEvictRun = time.Now()
	c.evictMu.Unlock()

	c.evictDiskIfOverCap()
}

func (c *SharedAssetCache) evictDiskIfOverCap() {
	c.diskOpMu.Lock()
	defer c.diskOpMu.Unlock()
	entries, err := os.ReadDir(c.diskDir)
	if err != nil {
		return
	}
	type diskFile struct {
		name    string
		path    string
		size    int64
		modTime time.Time
	}
	var files []diskFile
	var total int64
	reconciled := make(map[string]int64, len(entries))
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasSuffix(name, ".tmp") {
			if info, err := de.Info(); err == nil && time.Since(info.ModTime()) > 5*time.Minute {
				_ = os.Remove(filepath.Join(c.diskDir, name))
			}
			continue
		}
		if !strings.HasSuffix(name, ".cache") {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		sz := info.Size()
		total += sz
		reconciled[name] = sz
		files = append(files, diskFile{
			name:    name,
			path:    filepath.Join(c.diskDir, name),
			size:    sz,
			modTime: info.ModTime(),
		})
	}
	if total > c.maxDiskBytes {
		sort.Slice(files, func(i, j int) bool {
			return files[i].modTime.Before(files[j].modTime)
		})
		target := (c.maxDiskBytes * 8) / 10
		for _, f := range files {
			if total <= target {
				break
			}
			if os.Remove(f.path) == nil {
				total -= f.size
				delete(reconciled, f.name)
			}
		}
	}
	c.diskIndexMu.Lock()
	c.diskFileSizes = reconciled
	c.diskTotalBytes = total
	c.diskIndexMu.Unlock()
}

// Clear removes all entries from RAM LRU and deletes all cached files from DiskDir.
// It advances cacheEpoch and detaches pre-Clear singleflight calls so online sessions keep
// their active capability token without 403 errors while stale in-flight fetches cannot write back.
func (c *SharedAssetCache) Clear() (int, error) {
	if c == nil {
		return 0, nil
	}
	c.initialize()
	// 1. Advance generation & detach existing singleflight / SWR state atomically.
	c.sfMu.Lock()
	c.cacheEpoch.Add(1)
	c.sfCalls = make(map[string]*sfAssetCall)
	c.sfMu.Unlock()

	c.bgRevalMu.Lock()
	clear(c.bgRevalInFlight)
	clear(c.bgRevalBackoff)
	c.bgRevalMu.Unlock()

	c.prefetchMu.Lock()
	clear(c.prefetchNeg404)
	clear(c.prefetchWaveSeen)
	for id, fn := range c.prefetchCancels {
		fn()
		delete(c.prefetchCancels, id)
	}
	c.prefetchMu.Unlock()

	// 2. Evict hot RAM LRU.
	c.memMu.Lock()
	c.memList = list.New()
	c.memMap = make(map[string]*list.Element)
	c.memBytes = 0
	c.memMu.Unlock()

	// 3. Cancel pending queued writes and wait for any in-flight saveDisk to finish.
	if c.diskWriteCond != nil {
		c.diskWriteMu.Lock()
		c.diskWriteOrder = nil
		c.diskWriteBytes = 0
		clear(c.diskWriteMap)
		for c.diskWriteActive {
			c.diskWriteCond.Wait()
		}
		c.diskWriteMu.Unlock()
	}

	if c.diskInitDone != nil {
		<-c.diskInitDone
	}

	removed := 0
	if c.diskDir != "" {
		c.diskOpMu.Lock()
		entries, err := os.ReadDir(c.diskDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			c.diskOpMu.Unlock()
			return 0, err
		}
		for _, de := range entries {
			if de.IsDir() {
				continue
			}
			name := de.Name()
			if strings.HasSuffix(name, ".cache") || strings.HasSuffix(name, ".tmp") {
				if os.Remove(filepath.Join(c.diskDir, name)) == nil {
					removed++
					c.removeDiskFileSize(name)
				}
			}
		}
		c.diskOpMu.Unlock()
	}
	return removed, nil
}

// Stats returns an O(1) point-in-time telemetry snapshot (zero filesystem scans on hot polling paths).
func (c *SharedAssetCache) Stats() AssetCacheStats {
	if c == nil {
		return AssetCacheStats{}
	}
	c.memMu.Lock()
	memEntries := len(c.memMap)
	memBytes := c.memBytes
	c.memMu.Unlock()

	diskEntries, diskBytes := c.diskStatsO1()
	return AssetCacheStats{
		Enabled:          true,
		MemHits:          c.memHits.Load(),
		DiskHits:         c.diskHits.Load(),
		StaleHits:        c.staleHits.Load(),
		SWRRevalidations: c.swrRevalidations.Load(),
		Revalidated304:   c.revalidated304.Load(),
		Misses:           c.misses.Load(),
		Coalesced:        c.coalesced.Load(),
		Bypassed:         c.bypassed.Load(),
		UpstreamErrors:   c.upstreamErrors.Load(),
		UpstreamBytes:    c.upstreamBytes.Load(),
		ServedBytes:      c.servedBytes.Load(),
		SavedBytes:       c.savedBytes.Load(),
		MemEntries:           memEntries,
		MemBytes:             memBytes,
		DiskEntries:          diskEntries,
		DiskBytes:            diskBytes,
		PrefetchRequests:     c.prefetchRequests.Load(),
		PrefetchSkippedFresh: c.prefetchSkippedFresh.Load(),
		PrefetchFetched:      c.prefetchFetched.Load(),
		PrefetchBytesRead:    c.prefetchBytesRead.Load(),
		PrefetchPromoted:     c.prefetchPromoted.Load(),
		PrefetchBudgetAborts: c.prefetchBudgetAborts.Load(),
		PrefetchNeg404Hits:   c.prefetchNeg404Hits.Load(),
	}
}

// Handler mounts the shared asset cache HTTP endpoints under prefix (e.g. "/asset-cache").
// Routes:
//   - POST <prefix>/<capToken>/register            (requires X-DDTHub-Token == internalAuthToken)
//   - GET  <prefix>/<capToken>/fetch?kind=&url=    (requires X-DDTHub-Token == internalAuthToken)
//   - GET  <prefix>/<capToken>/proxy/<b64origin>/<path>  (Flash 19 direct static asset fetch)
func (c *SharedAssetCache) Handler(prefix, internalAuthToken string) http.Handler {
	prefix = strings.TrimRight(prefix, "/")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, prefix+"/") {
			http.NotFound(w, r)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, prefix+"/")
		slash := strings.IndexByte(rest, '/')
		if slash <= 0 {
			http.NotFound(w, r)
			return
		}
		gotTok := strings.ToLower(rest[:slash])
		if !c.initialized.Load() || subtle.ConstantTimeCompare([]byte(gotTok), []byte(c.token)) != 1 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		sub := rest[slash+1:]

		switch {
		case sub == "register":
			if !checkInternalAuth(r, internalAuthToken) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			var req struct {
				Origins []string `json:"origins"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			registered := 0
			for _, orig := range req.Origins {
				if c.RegisterOrigin(orig) {
					registered++
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"ok":true,"registered":%d}`, registered)

		case sub == "icon-pack":
			if !checkInternalAuth(r, internalAuthToken) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			pack, cnt := c.PackDisplayIcons(12<<20, 2500)
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-DDTHub-Icons", strconv.Itoa(cnt))
			w.Header().Set("Content-Length", strconv.Itoa(len(pack)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead && len(pack) > 0 {
				_, _ = w.Write(pack)
			}

		case sub == "prefetch":
			if !checkInternalAuth(r, internalAuthToken) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			var req PrefetchOptions
			if err := json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&req); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			var started bool
			if req.LoginXMLOnly {
				started = c.startPrefetchWave(r.Context(), req, true)
			} else {
				started = c.StartPrefetchWave(req)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"ok":true,"started":%v}`, started)

		case sub == "stage":
			if !checkInternalAuth(r, internalAuthToken) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			var req struct {
				SessionID string `json:"session_id"`
				Critical  bool   `json:"critical"`
			}
			if err := json.NewDecoder(io.LimitReader(r.Body, 4*1024)).Decode(&req); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			c.SetSessionBootCritical(req.SessionID, req.Critical)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))

		case sub == "fetch":
			if !checkInternalAuth(r, internalAuthToken) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if r.Method != http.MethodGet {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			kind := strings.TrimSpace(r.URL.Query().Get("kind"))
			target := strings.TrimSpace(r.URL.Query().Get("url"))
			referer := strings.TrimSpace(r.Header.Get("X-DDTHub-Referer"))
			body, ct, status, cacheSt, err := c.Fetch(r.Context(), kind, target, referer)
			if err != nil {
				http.Error(w, err.Error(), status)
				return
			}
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.Header().Set("X-DDTHub-Cache", cacheSt)
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(status)
			_, _ = w.Write(body)

		case strings.HasPrefix(sub, "proxy/"):
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			proxyRest := strings.TrimPrefix(sub, "proxy/")
			pSlash := strings.IndexByte(proxyRest, '/')
			if pSlash <= 0 {
				http.NotFound(w, r)
				return
			}
			originSeg := proxyRest[:pSlash]
			relPath := proxyRest[pSlash:] // starts with "/"
			if strings.Contains(relPath, "..") || strings.Contains(relPath, "\\") {
				http.Error(w, "invalid path", http.StatusBadRequest)
				return
			}
			origin, ok := DecodeProxyOrigin(originSeg)
			if !ok {
				http.Error(w, "invalid origin", http.StatusBadRequest)
				return
			}
			if !c.isOriginAllowed(origin) {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			origU, _ := url.Parse(origin)
			upstreamURL := (&url.URL{
				Scheme:   origU.Scheme,
				Host:     origU.Host,
				Path:     relPath,
				RawQuery: r.URL.RawQuery,
			}).String()
			body, ct, status, cacheSt, err := c.Fetch(r.Context(), AssetKindFlashSite, upstreamURL, "")
			if err != nil {
				http.Error(w, err.Error(), status)
				return
			}
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.Header().Set("X-DDTHub-Cache", cacheSt)
			if status == http.StatusOK {
				// Always serve /proxy/ responses with `no-store` so WinINet bypasses its slow
				// NTFS INetCache + WebCacheV01.dat ESE DB + Defender file-open hook and fetches
				// straight from Go's hot-RAM SharedAssetCache (~0.02ms) over the 16-connection
				// loopback pool (verified 1.7x-3.0x faster with 99.8% fewer OS disk reads in
				// real Flash64_19 benchmarks, and avoids port-bound WinINet cache bloat).
				w.Header().Set("Cache-Control", "no-store")
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(status)
			if r.Method != http.MethodHead {
				_, _ = w.Write(body)
			}

		default:
			http.NotFound(w, r)
		}
	})
}

func checkInternalAuth(r *http.Request, expected string) bool {
	if expected == "" {
		return true
	}
	got := r.Header.Get("X-DDTHub-Token")
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

// SetTraceEnabled toggles per-request latency/httptrace ring collection (default false = zero overhead).
func (c *SharedAssetCache) SetTraceEnabled(enabled bool) {
	if c == nil {
		return
	}
	c.traceEnabled.Store(enabled)
}

// ResetTrace clears latency buckets, slow/recent request rings, and peak concurrency/disk counters
// without evicting cached entries.
func (c *SharedAssetCache) ResetTrace() {
	if c == nil {
		return
	}
	c.peakInFlight.Store(c.inFlight.Load())
	c.diskWriteMaxNs.Store(0)
	c.diskWriteMu.Lock()
	c.peakDiskQueue = len(c.diskWriteOrder)
	c.peakDiskQueueBytes = c.diskWriteBytes
	c.diskWriteMu.Unlock()
	c.traceMu.Lock()
	c.traceBuckets = make(map[string]*assetLatencyAcc)
	c.traceSlowRing = nil
	c.traceRecRing = nil
	c.traceCharacterRing = nil
	c.traceCharacterNext = 0
	c.traceMu.Unlock()
}

// TraceReport returns a point-in-time snapshot of cache concurrency, disk queue health,
// latency histograms by cache outcome, and slow/recent sanitized request logs.
func (c *SharedAssetCache) TraceReport() AssetCacheTraceReport {
	if c == nil {
		return AssetCacheTraceReport{}
	}
	c.diskWriteMu.Lock()
	dqLen := len(c.diskWriteOrder)
	dqPeak := c.peakDiskQueue
	dqBytes := c.diskWriteBytes
	dqPeakBytes := c.peakDiskQueueBytes
	c.diskWriteMu.Unlock()

	dwCnt := c.diskWritesTotal.Load()
	dwAvgMs := 0.0
	if dwCnt > 0 {
		dwAvgMs = float64(c.diskWriteTotalNs.Load()) / float64(dwCnt) / 1e6
	}
	rep := AssetCacheTraceReport{
		TraceEnabled:       c.traceEnabled.Load(),
		InFlight:           c.inFlight.Load(),
		PeakInFlight:       c.peakInFlight.Load(),
		DiskQueueLen:       dqLen,
		PeakDiskQueueLen:   dqPeak,
		DiskQueueBytes:     dqBytes,
		PeakDiskQueueBytes: dqPeakBytes,
		DiskWritesTotal:    dwCnt,
		DiskWriteErrors:    c.diskWriteErrors.Load(),
		DiskWriteDropped:   c.diskWriteDropped.Load(),
		DiskWriteAvgMs:     float64(int64(dwAvgMs*100+0.5)) / 100,
		DiskWriteMaxMs:     float64(c.diskWriteMaxNs.Load()/10_000) / 100,
	}

	c.traceMu.Lock()
	if len(c.traceBuckets) > 0 {
		rep.ByStatus = make(map[string]AssetLatencyBucket, len(c.traceBuckets))
		for k, acc := range c.traceBuckets {
			avg := 0.0
			if acc.count > 0 {
				avg = float64(acc.totalNs) / float64(acc.count) / 1e6
			}
			rep.ByStatus[k] = AssetLatencyBucket{
				Count:   acc.count,
				AvgMs:   float64(int64(avg*100+0.5)) / 100,
				MaxMs:   float64(acc.maxNs/10_000) / 100,
				LT1Ms:   acc.lt1,
				LT10Ms:  acc.lt10,
				LT50Ms:  acc.lt50,
				LT200Ms: acc.lt200,
				GE200Ms: acc.ge200,
			}
		}
	}
	if len(c.traceSlowRing) > 0 {
		rep.SlowRequests = append([]AssetTraceEvent(nil), c.traceSlowRing...)
	}
	if len(c.traceRecRing) > 0 {
		rep.RecentRequests = append([]AssetTraceEvent(nil), c.traceRecRing...)
	}
	if len(c.traceCharacterRing) > 0 {
		rep.CharacterRequests = make([]AssetTraceEvent, 0, len(c.traceCharacterRing))
		rep.CharacterRequests = append(rep.CharacterRequests, c.traceCharacterRing[c.traceCharacterNext:]...)
		rep.CharacterRequests = append(rep.CharacterRequests, c.traceCharacterRing[:c.traceCharacterNext]...)
	}
	c.traceMu.Unlock()
	return rep
}

func updateAtomicMaxInt64(dst *atomic.Int64, val int64) {
	for {
		cur := dst.Load()
		if val <= cur {
			return
		}
		if dst.CompareAndSwap(cur, val) {
			return
		}
	}
}

func attachAssetHTTPTrace(ctx context.Context, tm *assetFetchTimings) context.Context {
	var dnsStart, connStart, reqStart time.Time
	ct := &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) {
			dnsStart = time.Now()
		},
		DNSDone: func(httptrace.DNSDoneInfo) {
			if !dnsStart.IsZero() {
				tm.dnsNs += time.Since(dnsStart).Nanoseconds()
			}
		},
		ConnectStart: func(string, string) {
			connStart = time.Now()
		},
		ConnectDone: func(string, string, error) {
			if !connStart.IsZero() {
				tm.connNs += time.Since(connStart).Nanoseconds()
			}
		},
		WroteRequest: func(httptrace.WroteRequestInfo) {
			reqStart = time.Now()
		},
		GotFirstResponseByte: func() {
			if !reqStart.IsZero() {
				tm.ttfbNs = time.Since(reqStart).Nanoseconds()
			}
		},
	}
	return httptrace.WithClientTrace(ctx, ct)
}

func sanitizeAssetTracePath(u *url.URL) string {
	if u == nil {
		return ""
	}
	out := u.Host + u.Path
	if lv := strings.TrimSpace(u.Query().Get("lv")); lv != "" && len(lv) <= 12 {
		out += "?lv=" + lv
	}
	if len(out) > 120 {
		out = out[:40] + "..." + out[len(out)-75:]
	}
	return out
}

func (c *SharedAssetCache) recordAssetTrace(kind string, u *url.URL, cacheStatus string, statusCode, bodyLen int, started time.Time, tm assetFetchTimings, inFlight int64, fetchErr error) {
	ended := time.Now()
	totalNs := ended.Sub(started).Nanoseconds()
	if cacheStatus == "" {
		if fetchErr != nil {
			cacheStatus = "ERROR"
		} else {
			cacheStatus = "OTHER"
		}
	}
	ev := AssetTraceEvent{
		TimestampMs: ended.UnixMilli(),
		StartedMs:   started.UnixMilli(),
		Kind:        kind,
		CacheStatus: cacheStatus,
		StatusCode:  statusCode,
		Bytes:       bodyLen,
		TotalMs:     float64(totalNs/10_000) / 100,
		DNSMs:       float64(tm.dnsNs/10_000) / 100,
		ConnMs:      float64(tm.connNs/10_000) / 100,
		TTFBMs:      float64(tm.ttfbNs/10_000) / 100,
		DiskMs:      float64(tm.diskNs/10_000) / 100,
		InFlight:    inFlight,
		Path:        sanitizeAssetTracePath(u),
	}
	characterAsset := kind == AssetKindFlashSite && isCharacterAssetPath(strings.ToLower(u.Path))

	c.traceMu.Lock()
	acc := c.traceBuckets[cacheStatus]
	if acc == nil {
		acc = &assetLatencyAcc{}
		c.traceBuckets[cacheStatus] = acc
	}
	acc.count++
	acc.totalNs += totalNs
	if totalNs > acc.maxNs {
		acc.maxNs = totalNs
	}
	switch {
	case totalNs < int64(time.Millisecond):
		acc.lt1++
	case totalNs < 10*int64(time.Millisecond):
		acc.lt10++
	case totalNs < 50*int64(time.Millisecond):
		acc.lt50++
	case totalNs < 200*int64(time.Millisecond):
		acc.lt200++
	default:
		acc.ge200++
	}

	const maxRecent = 30
	if len(c.traceRecRing) >= maxRecent {
		copy(c.traceRecRing, c.traceRecRing[1:])
		c.traceRecRing[len(c.traceRecRing)-1] = ev
	} else {
		c.traceRecRing = append(c.traceRecRing, ev)
	}

	if totalNs >= 40*int64(time.Millisecond) || fetchErr != nil || (statusCode != 0 && statusCode != http.StatusOK) {
		const maxSlow = 50
		if len(c.traceSlowRing) >= maxSlow {
			copy(c.traceSlowRing, c.traceSlowRing[1:])
			c.traceSlowRing[len(c.traceSlowRing)-1] = ev
		} else {
			c.traceSlowRing = append(c.traceSlowRing, ev)
		}
	}
	if characterAsset {
		const maxCharacterRequests = 96
		ev.Path, _, _ = strings.Cut(ev.Path, "?")
		if len(c.traceCharacterRing) < maxCharacterRequests {
			c.traceCharacterRing = append(c.traceCharacterRing, ev)
		} else {
			c.traceCharacterRing[c.traceCharacterNext] = ev
			c.traceCharacterNext = (c.traceCharacterNext + 1) % maxCharacterRequests
		}
	}
	c.traceMu.Unlock()
}

// FlashCrossDomainPolicyXML returns a Flash 19 compatible crossdomain.xml granting localhost access.
const FlashCrossDomainPolicyXML = `<?xml version="1.0" encoding="UTF-8"?><cross-domain-policy><site-control permitted-cross-domain-policies="all"/><allow-access-from domain="*" secure="false" /><allow-http-request-headers-from domain="*" headers="*" secure="false" /></cross-domain-policy>`
