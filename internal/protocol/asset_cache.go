package protocol

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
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
	assetTTLFlashStatic    = 2 * time.Hour
	assetTTLFlashVersioned = 24 * time.Hour

	assetCapTokenFilename   = ".cap_token"
	assetDiskTouchInterval  = 15 * time.Minute
	maxPendingDiskWrites    = 256
)

var (
	// Versioned immutable Classic DDTank resources such as:
	// 2_v3_6_2_u81.png, audio_v3_6_2_u70.swf, shape_v3_6_2_u7.swf, uicomponent_v3_6_2_u1.swf, xml_v3_6_2_u80.png
	reImmutableFlashAsset = regexp.MustCompile(`(?i)_v\d+(?:_\d+)+_u\d+\.(png|swf|ui|xml|txt|dat|bin|mp3|wav|jpg|jpeg|gif)$`)
)

// AssetCacheStats summarizes shared static asset cache effectiveness for diagnostics and perf telemetry.
type AssetCacheStats struct {
	Enabled        bool   `json:"enabled"`
	MemHits        uint64 `json:"mem_hits"`
	DiskHits       uint64 `json:"disk_hits"`
	Revalidated304 uint64 `json:"revalidated_304"`
	Misses         uint64 `json:"misses"`
	Coalesced      uint64 `json:"coalesced"`
	Bypassed       uint64 `json:"bypassed"`
	UpstreamErrors uint64 `json:"upstream_errors"`
	UpstreamBytes  uint64 `json:"upstream_bytes"`
	ServedBytes    uint64 `json:"served_bytes"`
	SavedBytes     uint64 `json:"saved_bytes"`
	MemEntries     int    `json:"mem_entries"`
	MemBytes       int64  `json:"mem_bytes"`
	DiskEntries    int    `json:"disk_entries"`
	DiskBytes      int64  `json:"disk_bytes"`
}

// SharedAssetCacheOptions configures a SharedAssetCache instance.
type SharedAssetCacheOptions struct {
	DiskDir              string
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

type sfAssetCall struct {
	done  chan struct{}
	entry *assetCacheEntry
	hit   string
	err   error
	// upstreamStatus & upstreamHeaders carry non-200 pass-through responses without caching.
	passStatus  int
	passHeaders http.Header
	passBody    []byte
	waiters     atomic.Int64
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

	sfMu    sync.Mutex
	sfCalls map[string]*sfAssetCall

	evictMu      sync.Mutex
	lastEvictRun time.Time

	diskWriteMu     sync.Mutex
	diskWriteCond   *sync.Cond
	diskWriteOrder  []string
	diskWriteMap    map[string]*assetCacheEntry
	diskWriteActive bool

	memHits        atomic.Uint64
	diskHits       atomic.Uint64
	revalidated304 atomic.Uint64
	misses         atomic.Uint64
	coalesced      atomic.Uint64
	bypassed       atomic.Uint64
	upstreamErrors atomic.Uint64
	upstreamBytes  atomic.Uint64
	servedBytes    atomic.Uint64
	savedBytes     atomic.Uint64

	nowFn func() time.Time // testable clock hook; defaults to time.Now
}

// NewSharedAssetCache constructs a SharedAssetCache backed by diskDir (may be empty for memory-only).
func NewSharedAssetCache(diskDir string) *SharedAssetCache {
	return NewSharedAssetCacheWithOptions(SharedAssetCacheOptions{DiskDir: diskDir})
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
	if diskDir != "" {
		_ = os.MkdirAll(diskDir, 0o755)
	}
	token := loadOrCreateAssetCapToken(diskDir)

	hc := opts.HTTPClient
	if hc == nil {
		hc = newAssetCacheHTTPClient(opts.AllowLoopbackForTest)
	}

	c := &SharedAssetCache{
		token:                token,
		diskDir:              diskDir,
		maxMemBytes:          maxMem,
		maxDiskBytes:         maxDisk,
		maxEntryBytes:        maxEntry,
		allowLoopbackForTest: opts.AllowLoopbackForTest,
		httpClient:           hc,
		allowedOrigins:       make(map[string]struct{}),
		memList:              list.New(),
		memMap:               make(map[string]*list.Element),
		sfCalls:              make(map[string]*sfAssetCall),
		diskWriteMap:         make(map[string]*assetCacheEntry),
		nowFn:                time.Now,
	}
	c.diskWriteCond = sync.NewCond(&c.diskWriteMu)
	return c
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

func newAssetCacheHTTPClient(allowLoopback bool) *http.Client {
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
	return c.token
}

// RegisterOrigin authorizes an upstream origin (extracted from any full URL) for proxy/fetch access.
func (c *SharedAssetCache) RegisterOrigin(rawURL string) bool {
	if c == nil {
		return false
	}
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

// Fetch retrieves a cacheable asset through Memory LRU -> Disk Cache -> singleflight Upstream
// (with conditional ETag/Last-Modified 304 revalidation when expired).
func (c *SharedAssetCache) Fetch(ctx context.Context, kind, upstreamURL, referer string) (body []byte, contentType string, statusCode int, cacheStatus string, err error) {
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

	pathLower := strings.ToLower(u.Path)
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
		return c.fetchDirectPassthrough(ctx, upstreamURL, referer)
	}

	key := canonicalAssetCacheKey(kind, u)
	ttl, immutable := assetPolicy(kind, pathLower, u.Query())
	now := c.nowFn()

	// 1. Hot RAM LRU check
	if ent, ok := c.getMem(key); ok {
		if ent.Immutable || immutable || now.Sub(ent.CheckedAt) < ttl {
			c.memHits.Add(1)
			c.servedBytes.Add(uint64(len(ent.Body)))
			c.savedBytes.Add(uint64(len(ent.Body)))
			return ent.Body, ent.ContentType, http.StatusOK, "HIT_MEM", nil
		}
	}

	// 2. Singleflight coalescing across concurrent workers (covers disk read + upstream fetch/304)
	c.sfMu.Lock()
	if existing, ok := c.sfCalls[key]; ok {
		existing.waiters.Add(1)
		c.sfMu.Unlock()
		select {
		case <-existing.done:
		case <-ctx.Done():
			return nil, "", http.StatusGatewayTimeout, "CANCELLED", ctx.Err()
		}
		if existing.err != nil {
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

	call := &sfAssetCall{done: make(chan struct{})}
	c.sfCalls[key] = call
	c.sfMu.Unlock()

	// Detach upstream fetch context from a single caller's cancellation when waiters may exist,
	// bounded by the HTTP client's own 25s timeout.
	fetchCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	ent, hitKind, passStatus, passHdrs, passBody, fetchErr := c.resolveMissOrRevalidate(fetchCtx, key, upstreamURL, referer, ttl, immutable)
	call.entry = ent
	call.hit = hitKind
	call.passStatus = passStatus
	call.passHeaders = passHdrs
	call.passBody = passBody
	call.err = fetchErr
	close(call.done)

	c.sfMu.Lock()
	delete(c.sfCalls, key)
	c.sfMu.Unlock()

	if fetchErr != nil {
		return nil, "", http.StatusBadGateway, "ERROR", fetchErr
	}
	if passStatus != 0 {
		ct := ""
		if passHdrs != nil {
			ct = passHdrs.Get("Content-Type")
		}
		return passBody, ct, passStatus, "PASS", nil
	}
	c.servedBytes.Add(uint64(len(ent.Body)))
	if hitKind == "HIT_DISK" || hitKind == "REVAL_304" {
		c.savedBytes.Add(uint64(len(ent.Body)))
	}
	return ent.Body, ent.ContentType, http.StatusOK, hitKind, nil
}

func (c *SharedAssetCache) resolveMissOrRevalidate(
	ctx context.Context,
	key, upstreamURL, referer string,
	ttl time.Duration,
	immutable bool,
) (*assetCacheEntry, string, int, http.Header, []byte, error) {
	now := c.nowFn()

	// Check memory again inside singleflight leader (another call may have populated it just before).
	var stale *assetCacheEntry
	if ent, ok := c.getMem(key); ok {
		if ent.Immutable || immutable || now.Sub(ent.CheckedAt) < ttl {
			c.memHits.Add(1)
			return ent, "HIT_MEM", 0, nil, nil, nil
		}
		stale = ent
	}

	// Check persistent disk cache if not in RAM.
	if stale == nil && c.diskDir != "" {
		if ent, ok := c.loadDisk(key); ok {
			if ent.Immutable || immutable {
				ent.Immutable = true
				c.putMem(ent)
				c.diskHits.Add(1)
				return ent, "HIT_DISK", 0, nil, nil, nil
			}
			if now.Sub(ent.CheckedAt) < ttl {
				c.putMem(ent)
				c.diskHits.Add(1)
				return ent, "HIT_DISK", 0, nil, nil, nil
			}
			stale = ent
		}
	}

	// Build upstream HTTP GET request (with conditional validators when we have a stale copy).
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstreamURL, nil)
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
		c.upstreamErrors.Add(1)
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
		c.putMem(refreshed)
		if c.diskDir != "" {
			c.enqueueDiskWrite(refreshed)
		}
		c.revalidated304.Add(1)
		return refreshed, "REVAL_304", 0, nil, nil, nil
	}

	// Read body bounded to maxEntryBytes + 1 to detect oversized files safely.
	body, err := io.ReadAll(io.LimitReader(resp.Body, c.maxEntryBytes+1))
	if err != nil {
		c.upstreamErrors.Add(1)
		return nil, "", 0, nil, nil, err
	}
	c.upstreamBytes.Add(uint64(len(body)))

	if resp.StatusCode != http.StatusOK || len(body) == 0 || int64(len(body)) > c.maxEntryBytes {
		if resp.StatusCode == http.StatusOK && int64(len(body)) > c.maxEntryBytes {
			// Read remainder so caller still receives complete file (uncached).
			if rest, rErr := io.ReadAll(resp.Body); rErr == nil {
				c.upstreamBytes.Add(uint64(len(rest)))
				body = append(body, rest...)
			}
		}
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
	c.putMem(ent)
	if c.diskDir != "" {
		c.enqueueDiskWrite(ent)
	}
	c.misses.Add(1)
	return ent, "MISS", 0, nil, nil, nil
}

func (c *SharedAssetCache) fetchDirectPassthrough(ctx context.Context, upstreamURL, referer string) ([]byte, string, int, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstreamURL, nil)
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

func (c *SharedAssetCache) loadDisk(key string) (*assetCacheEntry, bool) {
	// Fast path: if an entry was evicted from RAM LRU while still waiting in the async disk queue,
	// serve it directly from the pending write buffer without touching the filesystem.
	c.diskWriteMu.Lock()
	pending := c.diskWriteMap[key]
	c.diskWriteMu.Unlock()
	if pending != nil {
		return pending, true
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
func (c *SharedAssetCache) enqueueDiskWrite(ent *assetCacheEntry) {
	if c == nil || c.diskDir == "" || ent == nil || len(ent.Body) == 0 {
		return
	}
	c.diskWriteMu.Lock()
	if _, exists := c.diskWriteMap[ent.Key]; exists {
		c.diskWriteMap[ent.Key] = ent
	} else {
		if len(c.diskWriteOrder) >= maxPendingDiskWrites {
			oldest := c.diskWriteOrder[0]
			c.diskWriteOrder = c.diskWriteOrder[1:]
			delete(c.diskWriteMap, oldest)
		}
		c.diskWriteOrder = append(c.diskWriteOrder, ent.Key)
		c.diskWriteMap[ent.Key] = ent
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
			c.diskWriteActive = false
			c.diskWriteCond.Broadcast()
			c.diskWriteMu.Unlock()
			return
		}
		key := c.diskWriteOrder[0]
		c.diskWriteOrder = c.diskWriteOrder[1:]
		ent := c.diskWriteMap[key]
		delete(c.diskWriteMap, key)
		c.diskWriteMu.Unlock()

		if ent != nil {
			if c.saveDisk(ent) == nil {
				wroteAny = true
			}
		}
	}
}

// FlushDiskWrites blocks until all queued background disk writes have finished persisting.
func (c *SharedAssetCache) FlushDiskWrites() {
	if c == nil || c.diskWriteCond == nil {
		return
	}
	c.diskWriteMu.Lock()
	for c.diskWriteActive || len(c.diskWriteOrder) > 0 {
		c.diskWriteCond.Wait()
	}
	c.diskWriteMu.Unlock()
}

func (c *SharedAssetCache) saveDisk(ent *assetCacheEntry) error {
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
	return nil
}

func (c *SharedAssetCache) maybeEvictDiskInline() {
	if c.diskDir == "" || c.maxDiskBytes <= 0 {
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
	entries, err := os.ReadDir(c.diskDir)
	if err != nil {
		return
	}
	type diskFile struct {
		path    string
		size    int64
		modTime time.Time
	}
	var files []diskFile
	var total int64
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
		total += info.Size()
		files = append(files, diskFile{
			path:    filepath.Join(c.diskDir, name),
			size:    info.Size(),
			modTime: info.ModTime(),
		})
	}
	if total <= c.maxDiskBytes {
		return
	}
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
		}
	}
}

// Clear removes all entries from RAM LRU and deletes all cached files from DiskDir.
func (c *SharedAssetCache) Clear() (int, error) {
	if c == nil {
		return 0, nil
	}
	c.memMu.Lock()
	c.memList = list.New()
	c.memMap = make(map[string]*list.Element)
	c.memBytes = 0
	c.memMu.Unlock()

	// Cancel pending queued writes and wait for any in-flight saveDisk to finish so
	// a background writer cannot recreate a deleted .cache file after Clear returns.
	if c.diskWriteCond != nil {
		c.diskWriteMu.Lock()
		c.diskWriteOrder = nil
		clear(c.diskWriteMap)
		for c.diskWriteActive {
			c.diskWriteCond.Wait()
		}
		c.diskWriteMu.Unlock()
	}

	removed := 0
	if c.diskDir != "" {
		entries, err := os.ReadDir(c.diskDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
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
				}
			}
		}
	}
	return removed, nil
}

// Stats returns a point-in-time telemetry snapshot (including current disk entry count & size).
func (c *SharedAssetCache) Stats() AssetCacheStats {
	if c == nil {
		return AssetCacheStats{}
	}
	c.memMu.Lock()
	memEntries := len(c.memMap)
	memBytes := c.memBytes
	c.memMu.Unlock()

	var diskEntries int
	var diskBytes int64
	if c.diskDir != "" {
		if entries, err := os.ReadDir(c.diskDir); err == nil {
			for _, de := range entries {
				if !de.IsDir() && strings.HasSuffix(de.Name(), ".cache") {
					if info, err := de.Info(); err == nil {
						diskEntries++
						diskBytes += info.Size()
					}
				}
			}
		}
	}
	return AssetCacheStats{
		Enabled:        true,
		MemHits:        c.memHits.Load(),
		DiskHits:       c.diskHits.Load(),
		Revalidated304: c.revalidated304.Load(),
		Misses:         c.misses.Load(),
		Coalesced:      c.coalesced.Load(),
		Bypassed:       c.bypassed.Load(),
		UpstreamErrors: c.upstreamErrors.Load(),
		UpstreamBytes:  c.upstreamBytes.Load(),
		ServedBytes:    c.servedBytes.Load(),
		SavedBytes:     c.savedBytes.Load(),
		MemEntries:     memEntries,
		MemBytes:       memBytes,
		DiskEntries:    diskEntries,
		DiskBytes:      diskBytes,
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
		if subtle.ConstantTimeCompare([]byte(gotTok), []byte(c.token)) != 1 {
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
				baseLower := strings.ToLower(filepath.Base(relPath))
				if IsImmutableFlashAsset(relPath) {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				} else if baseLower == "resourceupfile.xml" {
					w.Header().Set("Cache-Control", "no-cache")
				} else if baseLower == "loading.swf" || baseLower == "ddt_loading.swf" {
					w.Header().Set("Cache-Control", "public, max-age=300")
				} else if hasIntegerLVParam(r.URL.Query()) {
					w.Header().Set("Cache-Control", "public, max-age=86400")
				} else {
					w.Header().Set("Cache-Control", "public, max-age=7200")
				}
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

// FlashCrossDomainPolicyXML returns a Flash 19 compatible crossdomain.xml granting localhost access.
const FlashCrossDomainPolicyXML = `<?xml version="1.0" encoding="UTF-8"?><cross-domain-policy><site-control permitted-cross-domain-policies="all"/><allow-access-from domain="*" secure="false" /><allow-http-request-headers-from domain="*" headers="*" secure="false" /></cross-domain-policy>`
