package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// Default4399ClassicServerKey is the canonical default server_key for 4399 Classic DDTank (ddts).
	Default4399ClassicServerKey = "4399_s3"
	// Default4399ClassicServerID is the upstream 4399 server_id corresponding to Default4399ClassicServerKey.
	Default4399ClassicServerID = "S3"

	classic4399GamesAPIBase  = "https://web.4399.com/games.php"
	classic4399ToGameBaseURL = "https://web.4399.com/stat/togame.php?target=ddts&server_id="
	classic4399CacheTTL      = 10 * time.Minute
	classic4399MaxPages      = 5
)

var (
	re4399ServerID    = regexp.MustCompile(`(?i)^(?:4399_)?s(\d{1,5})$`)
	re4399PlainNumber = regexp.MustCompile(`^(\d{1,5})$`)
	re4399BracketTrim = regexp.MustCompile(`[【】\[\]\s]+`)
)

// fallback4399ClassicServers is the verified static fallback server list for 4399 Classic DDTank (ddts),
// ordered ascending by server number to match 7road Classic's 1~3 -> 4 -> 5 convention.
var fallback4399ClassicServers = []ClassicServerOption{
	{
		Key:        "4399_s1",
		Name:       "【1-2服】初心启航",
		ShortName:  "4399 1-2服",
		EndpointID: "S1",
		PlayURL:    classic4399ToGameBaseURL + "S1",
	},
	{
		Key:        "4399_s3",
		Name:       "【3服】弹王争霸",
		ShortName:  "4399 3服",
		EndpointID: "S3",
		PlayURL:    classic4399ToGameBaseURL + "S3",
	},
}

type games4399Response struct {
	ServerStatus  int             `json:"server_status"`
	Data          json.RawMessage `json:"data"`
	Max           int             `json:"max"`
	Count         int             `json:"count"`
	DefaultServer string          `json:"default_server"`
	Game          string          `json:"game"`
}

type games4399ServerItem struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Desc          string `json:"desc"`
	IsOpen        string `json:"is_open"`
	IsNew         string `json:"is_new"`
	IsRecommended string `json:"is_recommended"`
	Status        string `json:"status"`
}

type classic4399Cache struct {
	mu            sync.RWMutex
	servers       []ClassicServerOption
	defaultKey    string
	lastFetchedAt time.Time
	refreshing    bool
	apiBaseURL    string
	httpClient    *http.Client
}

var ddts4399Cache = &classic4399Cache{
	apiBaseURL: classic4399GamesAPIBase,
	httpClient: &http.Client{Timeout: 6 * time.Second},
}

// Default4399ClassicServers returns a copy of the built-in static fallback 4399 ddts servers.
func Default4399ClassicServers() []ClassicServerOption {
	out := make([]ClassicServerOption, len(fallback4399ClassicServers))
	copy(out, fallback4399ClassicServers)
	return out
}

// Classic4399Servers returns the current in-memory cached 4399 ddts server list merged with static fallbacks.
// It never performs network I/O and is safe to call on every UI state snapshot.
func Classic4399Servers() []ClassicServerOption {
	ddts4399Cache.mu.RLock()
	cached := ddts4399Cache.servers
	ddts4399Cache.mu.RUnlock()

	if len(cached) > 0 {
		out := make([]ClassicServerOption, len(cached))
		copy(out, cached)
		return out
	}
	return Default4399ClassicServers()
}

// Default4399ClassicKey returns the preferred default server_key for 4399 Classic (4399_s3 unless updated dynamically).
func Default4399ClassicKey() string {
	ddts4399Cache.mu.RLock()
	dk := ddts4399Cache.defaultKey
	ddts4399Cache.mu.RUnlock()
	if dk != "" {
		return dk
	}
	return Default4399ClassicServerKey
}

// Normalize4399ServerID canonicalizes selectors like "4399_s3", "S3", "s1", or "3" into uppercase "S3".
func Normalize4399ServerID(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if m := re4399ServerID.FindStringSubmatch(s); len(m) == 2 {
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 {
			return "", false
		}
		return fmt.Sprintf("S%d", n), true
	}
	if m := re4399PlainNumber.FindStringSubmatch(s); len(m) == 2 {
		n, err := strconv.Atoi(m[1])
		if err != nil || n <= 0 {
			return "", false
		}
		return fmt.Sprintf("S%d", n), true
	}
	return "", false
}

// Format4399ServerKey formats an upstream 4399 server_id (e.g. "S3") into a namespaced server_key ("4399_s3").
func Format4399ServerKey(serverID string) string {
	norm, ok := Normalize4399ServerID(serverID)
	if !ok {
		return Default4399ClassicServerKey
	}
	return "4399_" + strings.ToLower(norm)
}

// Build4399ClassicEntryURL returns the canonical direct-entry togame.php URL for a 4399 Classic server_id.
func Build4399ClassicEntryURL(serverID string) string {
	norm, ok := Normalize4399ServerID(serverID)
	if !ok {
		norm = Default4399ClassicServerID
	}
	return classic4399ToGameBaseURL + url.QueryEscape(norm)
}

// Resolve4399ClassicServer resolves a 4399 Classic server selector ("4399_s1", "S3", "【3服】弹王争霸", "4399 3服", etc.).
func Resolve4399ClassicServer(selector string) (ClassicServerOption, bool) {
	q := strings.TrimSpace(selector)
	if q == "" {
		return ClassicServerOption{}, false
	}
	lowQ := strings.ToLower(q)

	normID, hasNormID := Normalize4399ServerID(q)
	normKey := ""
	if hasNormID {
		normKey = "4399_" + strings.ToLower(normID)
	}

	matchIn := func(list []ClassicServerOption) (ClassicServerOption, bool) {
		for _, srv := range list {
			if strings.EqualFold(srv.Key, q) ||
				strings.EqualFold(srv.EndpointID, q) ||
				strings.EqualFold(srv.Name, q) ||
				strings.EqualFold(srv.ShortName, q) ||
				(normKey != "" && strings.EqualFold(srv.Key, normKey)) ||
				(hasNormID && strings.EqualFold(srv.EndpointID, normID)) {
				return srv, true
			}
			// Match stripped short label like "1-2服" or "3服"
			trimmedShort := strings.ToLower(strings.TrimPrefix(srv.ShortName, "4399 "))
			if trimmedShort != "" && lowQ == trimmedShort {
				return srv, true
			}
		}
		return ClassicServerOption{}, false
	}

	if srv, ok := matchIn(Classic4399Servers()); ok {
		return srv, true
	}
	if srv, ok := matchIn(fallback4399ClassicServers); ok {
		return srv, true
	}
	if hasNormID {
		num := strings.TrimPrefix(normID, "S")
		return ClassicServerOption{
			Key:        normKey,
			Name:       fmt.Sprintf("【%s服】", num),
			ShortName:  fmt.Sprintf("4399 %s服", num),
			EndpointID: normID,
			PlayURL:    Build4399ClassicEntryURL(normID),
		}, true
	}
	return ClassicServerOption{}, false
}

// Parse4399ClassicServersJSONP parses 4399's games.php?game=ddts JSONP (or plain JSON) response.
func Parse4399ClassicServersJSONP(raw []byte) (servers []ClassicServerOption, defaultKey string, maxPage int, err error) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF}))
	if len(trimmed) == 0 {
		return nil, "", 0, errors.New("empty 4399 server list response")
	}

	start := bytes.IndexByte(trimmed, '{')
	end := bytes.LastIndexByte(trimmed, '}')
	if start < 0 || end <= start {
		return nil, "", 0, errors.New("invalid 4399 JSONP payload: missing JSON object")
	}
	jsonPayload := trimmed[start : end+1]

	var resp games4399Response
	if err := json.Unmarshal(jsonPayload, &resp); err != nil {
		return nil, "", 0, fmt.Errorf("parse 4399 server list json: %w", err)
	}

	if resp.DefaultServer != "" {
		if u, uErr := url.Parse(strings.TrimSpace(resp.DefaultServer)); uErr == nil {
			if sid := strings.TrimSpace(u.Query().Get("server_id")); sid != "" {
				if normID, ok := Normalize4399ServerID(sid); ok {
					defaultKey = Format4399ServerKey(normID)
				}
			}
		}
	}

	dataRaw := bytes.TrimSpace(resp.Data)
	if len(dataRaw) == 0 || dataRaw[0] != '{' {
		return nil, defaultKey, resp.Max, errors.New("4399 server list data object is empty")
	}

	var dataMap map[string]games4399ServerItem
	if err := json.Unmarshal(dataRaw, &dataMap); err != nil {
		return nil, defaultKey, resp.Max, fmt.Errorf("parse 4399 server data map: %w", err)
	}

	fallbackByKey := make(map[string]ClassicServerOption, len(fallback4399ClassicServers))
	for _, fb := range fallback4399ClassicServers {
		fallbackByKey[fb.Key] = fb
	}

	seen := make(map[string]bool, len(dataMap))
	out := make([]ClassicServerOption, 0, len(dataMap))
	for mapKey, item := range dataMap {
		if strings.TrimSpace(item.IsOpen) == "0" {
			continue
		}
		rawID := strings.TrimSpace(item.ID)
		if rawID == "" {
			rawID = strings.TrimSpace(mapKey)
		}
		normID, ok := Normalize4399ServerID(rawID)
		if !ok {
			continue
		}
		key := Format4399ServerKey(normID)
		if seen[key] {
			continue
		}
		seen[key] = true

		opt := build4399ServerOption(normID, item.Name, item.Desc, fallbackByKey[key])
		out = append(out, opt)
	}
	if len(out) == 0 {
		return nil, defaultKey, resp.Max, errors.New("no open 4399 ddts servers found in response")
	}

	sort4399Servers(out)
	return out, defaultKey, resp.Max, nil
}

func build4399ServerOption(normID, rawName, rawDesc string, fb ClassicServerOption) ClassicServerOption {
	key := Format4399ServerKey(normID)
	namePart := strings.TrimSpace(rawName)
	descPart := strings.TrimSpace(rawDesc)

	fullName := ""
	switch {
	case namePart != "" && descPart != "" && !strings.Contains(namePart, descPart):
		fullName = namePart + descPart
	case namePart != "":
		fullName = namePart
	case descPart != "":
		fullName = descPart
	case fb.Name != "":
		fullName = fb.Name
	default:
		fullName = fmt.Sprintf("【%s服】", strings.TrimPrefix(normID, "S"))
	}

	shortLabel := strings.TrimSpace(re4399BracketTrim.ReplaceAllString(namePart, ""))
	shortName := ""
	switch {
	case shortLabel != "":
		shortName = "4399 " + shortLabel
	case fb.ShortName != "":
		shortName = fb.ShortName
	default:
		shortName = fmt.Sprintf("4399 %s服", strings.TrimPrefix(normID, "S"))
	}

	return ClassicServerOption{
		Key:        key,
		Name:       fullName,
		ShortName:  shortName,
		EndpointID: normID,
		PlayURL:    Build4399ClassicEntryURL(normID),
	}
}

func sort4399Servers(list []ClassicServerOption) {
	sort.SliceStable(list, func(i, j int) bool {
		ni := extract4399ServerNum(list[i].EndpointID)
		nj := extract4399ServerNum(list[j].EndpointID)
		if ni != nj {
			return ni < nj
		}
		return list[i].Key < list[j].Key
	})
}

func extract4399ServerNum(endpointID string) int {
	norm, ok := Normalize4399ServerID(endpointID)
	if !ok {
		return 1 << 30
	}
	n, err := strconv.Atoi(strings.TrimPrefix(norm, "S"))
	if err != nil {
		return 1 << 30
	}
	return n
}

func classicServerSlicesEqual(a, b []ClassicServerOption) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func fetch4399GamesPage(ctx context.Context, hc *http.Client, apiBase string, page int) ([]ClassicServerOption, string, int, error) {
	u, err := url.Parse(apiBase)
	if err != nil {
		return nil, "", 0, err
	}
	q := u.Query()
	q.Set("page", strconv.Itoa(page))
	q.Set("totalPage", "1")
	q.Set("game", "ddts")
	q.Set("jsoncallback", "cb")
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", 0, err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	req.Header.Set("Referer", "https://web.4399.com/ddts/")

	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", 0, fmt.Errorf("4399 games.php HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil, "", 0, err
	}
	return Parse4399ClassicServersJSONP(body)
}

// Refresh4399ClassicServers fetches the live 4399 ddts server list and updates the in-memory cache.
// On network or parse failure, the previous cache / built-in fallback list remains intact.
func Refresh4399ClassicServers(ctx context.Context) (changed bool, err error) {
	ddts4399Cache.mu.RLock()
	apiBase := ddts4399Cache.apiBaseURL
	hc := ddts4399Cache.httpClient
	ddts4399Cache.mu.RUnlock()

	if hc == nil {
		hc = &http.Client{Timeout: 6 * time.Second}
	}
	if strings.TrimSpace(apiBase) == "" {
		apiBase = classic4399GamesAPIBase
	}

	firstPage, defaultKey, maxPage, err := fetch4399GamesPage(ctx, hc, apiBase, 1)
	if err != nil {
		return false, err
	}

	mergedByKey := make(map[string]ClassicServerOption, len(firstPage))
	for _, s := range firstPage {
		mergedByKey[s.Key] = s
	}
	if maxPage > 1 {
		limit := maxPage
		if limit > classic4399MaxPages {
			limit = classic4399MaxPages
		}
		for p := 2; p <= limit; p++ {
			more, _, _, pErr := fetch4399GamesPage(ctx, hc, apiBase, p)
			if pErr != nil {
				break
			}
			for _, s := range more {
				if _, exists := mergedByKey[s.Key]; !exists {
					mergedByKey[s.Key] = s
				}
			}
		}
	}

	merged := make([]ClassicServerOption, 0, len(mergedByKey))
	for _, s := range mergedByKey {
		merged = append(merged, s)
	}
	sort4399Servers(merged)

	ddts4399Cache.mu.Lock()
	prev := ddts4399Cache.servers
	if len(prev) == 0 {
		prev = fallback4399ClassicServers
	}
	changed = !classicServerSlicesEqual(prev, merged) || (defaultKey != "" && defaultKey != ddts4399Cache.defaultKey)
	ddts4399Cache.servers = merged
	if defaultKey != "" {
		ddts4399Cache.defaultKey = defaultKey
	}
	ddts4399Cache.lastFetchedAt = time.Now()
	ddts4399Cache.mu.Unlock()

	return changed, nil
}

// Refresh4399ClassicServersAsync triggers a non-blocking background refresh of the 4399 ddts server list.
// If the server list changes, onUpdated is invoked asynchronously so callers (e.g. Shell Manager) can broadcast SSE state.
func Refresh4399ClassicServersAsync(onUpdated func()) {
	ddts4399Cache.mu.Lock()
	if ddts4399Cache.refreshing || (!ddts4399Cache.lastFetchedAt.IsZero() && time.Since(ddts4399Cache.lastFetchedAt) < classic4399CacheTTL) {
		ddts4399Cache.mu.Unlock()
		return
	}
	ddts4399Cache.refreshing = true
	ddts4399Cache.mu.Unlock()

	go func() {
		defer func() {
			ddts4399Cache.mu.Lock()
			ddts4399Cache.refreshing = false
			ddts4399Cache.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		changed, err := Refresh4399ClassicServers(ctx)
		if err == nil && changed && onUpdated != nil {
			onUpdated()
		}
	}()
}

// configure4399CacheForTest overrides endpoint/client and resets cache state for deterministic unit tests.
func configure4399CacheForTest(apiBaseURL string, hc *http.Client) func() {
	ddts4399Cache.mu.Lock()
	prevBase := ddts4399Cache.apiBaseURL
	prevHC := ddts4399Cache.httpClient
	prevServers := ddts4399Cache.servers
	prevDef := ddts4399Cache.defaultKey
	prevTime := ddts4399Cache.lastFetchedAt
	prevRef := ddts4399Cache.refreshing

	ddts4399Cache.apiBaseURL = apiBaseURL
	ddts4399Cache.httpClient = hc
	ddts4399Cache.servers = nil
	ddts4399Cache.defaultKey = ""
	ddts4399Cache.lastFetchedAt = time.Time{}
	ddts4399Cache.refreshing = false
	ddts4399Cache.mu.Unlock()

	return func() {
		ddts4399Cache.mu.Lock()
		ddts4399Cache.apiBaseURL = prevBase
		ddts4399Cache.httpClient = prevHC
		ddts4399Cache.servers = prevServers
		ddts4399Cache.defaultKey = prevDef
		ddts4399Cache.lastFetchedAt = prevTime
		ddts4399Cache.refreshing = prevRef
		ddts4399Cache.mu.Unlock()
	}
}
