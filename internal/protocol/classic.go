package protocol

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ServerConfig represents parsed endpoints from a Classic server's config.xml.
type ServerConfig struct {
	ConfigURL    string `json:"config_url"`
	FlashSite    string `json:"flash_site"`
	Site         string `json:"site"`
	ResourceSite string `json:"resource_site,omitempty"`
	RequestPath  string `json:"request_path"`
	LoginPath    string `json:"login_path,omitempty"`
	FillPath           string `json:"fill_path,omitempty"`
	ResourceUpFileName string `json:"resource_upfile_name,omitempty"`
	Language           string `json:"language,omitempty"`
	UseMD5       bool   `json:"use_md5"`
}

// ChannelInfo represents a single TCP game channel returned by ServerList.ashx.
type ChannelInfo struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	IP          string `json:"ip"`
	Port        int    `json:"port"`
	State       int    `json:"state"`
	Online      int    `json:"online"`
	MustLevel   int    `json:"must_level"`
	LowestLevel int    `json:"lowest_level"`
}

// ChannelList represents the parsed ServerList.ashx response.
type ChannelList struct {
	AreaName string        `json:"area_name"`
	AgentID  string        `json:"agent_id,omitempty"`
	Total    int           `json:"total"`
	Channels []ChannelInfo `json:"channels"`
}

// PlayerProfile represents structured account/character state parsed from Login.ashx.
type PlayerProfile struct {
	ID            string            `json:"id"`
	UserName      string            `json:"user_name"`
	NickName      string            `json:"nick_name"`
	Grade         int               `json:"grade"`
	FightPower    int64             `json:"fight_power"`
	Attack        int               `json:"attack"`
	Defence       int               `json:"defence"`
	Agility       int               `json:"agility"`
	Luck          int               `json:"luck"`
	HP            int               `json:"hp"`
	Gold          int64             `json:"gold"`
	Money         int64             `json:"money"`
	GiftToken     int64             `json:"gift_token"`
	GP            int64             `json:"gp"`
	VIPLevel      int               `json:"vip_level"`
	ConsortiaID   int               `json:"consortia_id"`
	ConsortiaName string            `json:"consortia_name,omitempty"`
	WinCount      int               `json:"win_count"`
	TotalCount    int               `json:"total_count"`
	CapturedAt    time.Time         `json:"captured_at"`
	RawAttrs      map[string]string `json:"raw_attrs,omitempty"`
}

// SessionAuth holds non-secret identifiers and passively captured .ashx session tokens
// so Go can issue active read-only HTTP queries without kicking Flash offline.
type SessionAuth struct {
	SelfID       string    `json:"self_id,omitempty"`
	UserID       string    `json:"user_id,omitempty"`
	UserName     string    `json:"user_name,omitempty"`
	Key          string    `json:"-"` // never exposed in JSON
	CookieHeader string    `json:"-"` // never exposed in JSON
	HasKey       bool      `json:"has_key"`
	CapturedAt   time.Time `json:"captured_at,omitempty"`
}

// XMLRecordResult is a generic JSON-friendly representation of any DDTank .ashx/.xml response.
type XMLRecordResult struct {
	Endpoint   string              `json:"endpoint"`
	Compressed bool                `json:"compressed"`
	RootTag    string              `json:"root_tag"`
	RootAttrs  map[string]string   `json:"root_attrs,omitempty"`
	Items      []map[string]string `json:"items"`
}

type pooledZlibReader struct {
	br bytes.Reader
	zr io.ReadCloser
}

var (
	zlibReaderPool sync.Pool
	zlibWriterPool sync.Pool
)

// DecodeDDTXML transparently inflates zlib-compressed DDTank XML payloads (or returns raw XML as-is).
func DecodeDDTXML(raw []byte) ([]byte, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false, nil
	}
	if bytes.HasPrefix(trimmed, []byte("<")) || bytes.HasPrefix(trimmed, []byte{0xEF, 0xBB, 0xBF, '<'}) {
		return bytes.TrimPrefix(trimmed, []byte{0xEF, 0xBB, 0xBF}), false, nil
	}

	var holder *pooledZlibReader
	var err error
	if v := zlibReaderPool.Get(); v != nil {
		holder = v.(*pooledZlibReader)
		holder.br.Reset(raw)
		if rst, ok := holder.zr.(zlib.Resetter); ok {
			err = rst.Reset(&holder.br, nil)
		} else {
			err = errors.New("zlib reader missing Resetter")
		}
	} else {
		holder = &pooledZlibReader{}
		holder.br.Reset(raw)
		holder.zr, err = zlib.NewReader(&holder.br)
	}
	if err == nil {
		var buf bytes.Buffer
		hint := len(raw) * 8
		if hint < 4096 {
			hint = 4096
		} else if hint > 8<<20 {
			hint = 8 << 20
		}
		buf.Grow(hint)
		_, readErr := buf.ReadFrom(holder.zr)
		closeErr := holder.zr.Close()
		holder.br.Reset(nil)
		zlibReaderPool.Put(holder)
		if readErr == nil && closeErr == nil && buf.Len() > 0 {
			return bytes.TrimPrefix(bytes.TrimSpace(buf.Bytes()), []byte{0xEF, 0xBB, 0xBF}), true, nil
		}
	} else if holder != nil && holder.zr != nil {
		holder.br.Reset(nil)
		zlibReaderPool.Put(holder)
	}
	return raw, false, nil
}

// EncodeDDTZlib compresses XML back into zlib format when rewriting a compressed response.
func EncodeDDTZlib(raw []byte) []byte {
	var buf bytes.Buffer
	buf.Grow(len(raw)/4 + 64)
	var zw *zlib.Writer
	if v := zlibWriterPool.Get(); v != nil {
		zw = v.(*zlib.Writer)
		zw.Reset(&buf)
	} else {
		zw = zlib.NewWriter(&buf)
	}
	_, _ = zw.Write(raw)
	_ = zw.Close()
	zw.Reset(io.Discard)
	zlibWriterPool.Put(zw)
	return buf.Bytes()
}

// ParseGenericXMLRecords extracts root attributes and every <Item>/<item> element into JSON-ready maps.
func ParseGenericXMLRecords(endpoint string, raw []byte) (*XMLRecordResult, error) {
	xmlBytes, compressed, err := DecodeDDTXML(raw)
	if err != nil {
		return nil, err
	}
	if len(xmlBytes) == 0 {
		return &XMLRecordResult{Endpoint: endpoint, Compressed: compressed, Items: []map[string]string{}}, nil
	}
	dec := xml.NewDecoder(bytes.NewReader(xmlBytes))
	dec.Strict = false
	res := &XMLRecordResult{
		Endpoint:   endpoint,
		Compressed: compressed,
		RootAttrs:  make(map[string]string),
		Items:      make([]map[string]string, 0),
	}
	depth := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse xml %s: %w", endpoint, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				res.RootTag = t.Name.Local
				for _, a := range t.Attr {
					res.RootAttrs[a.Name.Local] = a.Value
				}
			} else if strings.EqualFold(t.Name.Local, "Item") {
				row := make(map[string]string, len(t.Attr))
				for _, a := range t.Attr {
					row[a.Name.Local] = a.Value
				}
				res.Items = append(res.Items, row)
			}
			depth++
		case xml.EndElement:
			depth--
		}
	}
	return res, nil
}

// ParseTemplateLightXMLRecords is a low-allocation streaming parser for TemplateAllList.xml.
// Streamer-mode trackers (PVPTracker & FactTracker) only read TemplateID, CategoryID, Name, and Property7;
// discarding the other 30+ item attributes cuts heap allocations by ~85% on 5,700+ item catalogs.
func ParseTemplateLightXMLRecords(endpoint string, raw []byte) (*XMLRecordResult, error) {
	xmlBytes, compressed, err := DecodeDDTXML(raw)
	if err != nil {
		return nil, err
	}
	if len(xmlBytes) == 0 {
		return &XMLRecordResult{Endpoint: endpoint, Compressed: compressed, Items: []map[string]string{}}, nil
	}
	res := &XMLRecordResult{
		Endpoint:   endpoint,
		Compressed: compressed,
		Items:      make([]map[string]string, 0, max(len(xmlBytes)/400, 64)),
	}
	smallIntern := make(map[string]string, 32)
	internSmall := func(b []byte) string {
		if len(b) == 0 {
			return ""
		}
		if s, ok := smallIntern[bytesAsTempString(b)]; ok {
			return s
		}
		s := string(b)
		if len(s) <= 8 && len(smallIntern) < 64 {
			smallIntern[s] = s
		}
		return s
	}
	var scratch []byte
	decodeAttr := func(v []byte) string {
		if !needsXMLAttrUnescape(v) {
			return string(v)
		}
		scratch = unescapeXMLAttrAppend(v, scratch[:0])
		return string(scratch)
	}

	scanErr := scanDDTItemTags(xmlBytes, func(tagLocal, attrBytes []byte) {
		res.RootTag = string(tagLocal)
		if len(attrBytes) > 0 {
			forEachXMLAttr(attrBytes, func(k, v []byte) bool {
				if res.RootAttrs == nil {
					res.RootAttrs = make(map[string]string, 4)
				}
				res.RootAttrs[string(k)] = decodeAttr(v)
				return true
			})
		}
	}, func(sp xmlTagSpan) error {
		var tid, cat, name, p7 string
		forEachXMLAttr(xmlBytes[sp.attrStart:sp.attrEnd], func(k, v []byte) bool {
			switch bytesAsTempString(k) {
			case "TemplateID":
				tid = decodeAttr(v)
			case "CategoryID":
				if !needsXMLAttrUnescape(v) {
					cat = internSmall(v)
				} else {
					cat = decodeAttr(v)
				}
			case "Name":
				name = decodeAttr(v)
			case "Property7":
				if !needsXMLAttrUnescape(v) {
					p7 = internSmall(v)
				} else {
					p7 = decodeAttr(v)
				}
			}
			return true
		})
		if tid != "" {
			row := make(map[string]string, 4)
			row["TemplateID"] = tid
			if cat != "" {
				row["CategoryID"] = cat
			}
			if name != "" {
				row["Name"] = name
			}
			if p7 != "" {
				row["Property7"] = p7
			}
			res.Items = append(res.Items, row)
		}
		return nil
	})
	if scanErr != nil {
		return nil, fmt.Errorf("parse template light xml %s: %w", endpoint, scanErr)
	}
	return res, nil
}

// ParseServerConfigXML parses a Classic server's config.xml.
func ParseServerConfigXML(configURL string, raw []byte) (*ServerConfig, error) {
	xmlBytes, _, err := DecodeDDTXML(raw)
	if err != nil {
		return nil, err
	}
	dec := xml.NewDecoder(bytes.NewReader(xmlBytes))
	dec.Strict = false
	cfg := &ServerConfig{ConfigURL: configURL}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse config.xml: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		val := xmlAttrValue(se.Attr, "value")
		switch strings.ToUpper(se.Name.Local) {
		case "FLASHSITE":
			cfg.FlashSite = ensureTrailingSlash(val)
		case "SITE":
			cfg.Site = ensureTrailingSlash(val)
		case "RESOURCE_SITE":
			cfg.ResourceSite = ensureTrailingSlash(val)
		case "REQUEST_PATH":
			cfg.RequestPath = ensureTrailingSlash(val)
		case "LOGIN_PATH":
			cfg.LoginPath = val
		case "FILL_PATH":
			cfg.FillPath = strings.TrimSpace(val)
		case "RESOURCE_UPFILE_NAME":
			cfg.ResourceUpFileName = strings.TrimSpace(val)
		case "LANGUAGE":
			cfg.Language = val
		case "USE_MD5":
			cfg.UseMD5 = strings.EqualFold(val, "true")
		}
	}
	if cfg.RequestPath == "" {
		return nil, errors.New("config.xml missing REQUEST_PATH")
	}
	return cfg, nil
}

// ParseServerListXML parses ServerList.ashx into structured channels.
func ParseServerListXML(raw []byte) (*ChannelList, error) {
	rec, err := ParseGenericXMLRecords("ServerList.ashx", raw)
	if err != nil {
		return nil, err
	}
	out := &ChannelList{
		AreaName: rec.RootAttrs["AreaName"],
		AgentID:  rec.RootAttrs["agentId"],
		Total:    atoi(rec.RootAttrs["total"]),
		Channels: make([]ChannelInfo, 0, len(rec.Items)),
	}
	for _, m := range rec.Items {
		out.Channels = append(out.Channels, ChannelInfo{
			ID:          atoi(m["ID"]),
			Name:        m["Name"],
			IP:          m["IP"],
			Port:        atoi(m["Port"]),
			State:       atoi(m["State"]),
			Online:      atoi(m["Online"]),
			MustLevel:   atoi(m["MustLevel"]),
			LowestLevel: atoi(m["LowestLevel"]),
		})
	}
	return out, nil
}

// ParseLoginProfileXML parses Login.ashx response XML into PlayerProfile.
func ParseLoginProfileXML(raw []byte) (*PlayerProfile, error) {
	rec, err := ParseGenericXMLRecords("Login.ashx", raw)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(rec.RootAttrs["value"], "true") || len(rec.Items) == 0 {
		return nil, fmt.Errorf("Login.ashx returned no profile (value=%q)", rec.RootAttrs["value"])
	}
	m := rec.Items[0]
	return &PlayerProfile{
		ID:            m["ID"],
		UserName:      m["UserName"],
		NickName:      m["NickName"],
		Grade:         atoi(m["Grade"]),
		FightPower:    atoi64(m["FightPower"]),
		Attack:        atoi(m["Attack"]),
		Defence:       atoi(m["Defence"]),
		Agility:       atoi(m["Agility"]),
		Luck:          atoi(m["Luck"]),
		HP:            atoi(m["HP"]),
		Gold:          atoi64(m["Gold"]),
		Money:         atoi64(m["Money"]),
		GiftToken:     atoi64(m["GiftToken"]),
		GP:            atoi64(m["GP"]),
		VIPLevel:      atoi(m["VIPLevel"]),
		ConsortiaID:   atoi(m["ConsortiaID"]),
		ConsortiaName: m["ConsortiaName"],
		WinCount:      atoi(m["WinCount"]),
		TotalCount:    atoi(m["TotalCount"]),
		CapturedAt:    time.Now(),
		RawAttrs:      m,
	}, nil
}

// RequestClient issues active read-only HTTP .ashx/.xml queries directly to a Classic server's REQUEST_PATH,
// reusing captured live session credentials (selfid/userid/key/rnd) without interfering with Flash.
type RequestClient struct {
	requestBase string
	httpClient  *http.Client

	mu        sync.RWMutex
	sessionFn func() SessionAuth
}

func NewRequestClient(requestBase string, httpClient *http.Client) *RequestClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 12 * time.Second}
	}
	return &RequestClient{
		requestBase: ensureTrailingSlash(requestBase),
		httpClient:  httpClient,
	}
}

func (c *RequestClient) RequestBase() string {
	return c.requestBase
}

func (c *RequestClient) SetSessionProvider(fn func() SessionAuth) {
	c.mu.Lock()
	c.sessionFn = fn
	c.mu.Unlock()
}

// QueryEndpoint executes a read-only .ashx/.xml request against REQUEST_PATH (GET by default on Classic servers),
// automatically injecting captured selfid/userid/key/rnd parameters if absent.
func (c *RequestClient) QueryEndpoint(ctx context.Context, method, endpoint string, params url.Values) (*XMLRecordResult, error) {
	if !isAllowedReadOnlyEndpoint(endpoint) {
		return nil, fmt.Errorf("endpoint %q is blocked by read-only safety guard", endpoint)
	}
	ep := strings.TrimLeft(strings.TrimSpace(endpoint), "/")
	if method == "" {
		method = http.MethodGet
	}

	merged := url.Values{}
	for k, vals := range params {
		for _, v := range vals {
			merged.Add(k, v)
		}
	}

	var sess *SessionAuth
	c.mu.RLock()
	fn := c.sessionFn
	c.mu.RUnlock()
	if fn != nil {
		s := fn()
		sess = &s
		if merged.Get("selfid") == "" && s.SelfID != "" {
			merged.Set("selfid", s.SelfID)
		}
		if merged.Get("userid") == "" && s.UserID != "" {
			merged.Set("userid", s.UserID)
		}
		if merged.Get("key") == "" && s.Key != "" {
			merged.Set("key", s.Key)
		}
	}
	if merged.Get("rnd") == "" {
		merged.Set("rnd", fmt.Sprintf("0.%d", time.Now().UnixNano()%1000000000))
	}

	target := c.requestBase + ep
	var bodyReader io.Reader
	if strings.EqualFold(method, http.MethodPost) {
		bodyReader = strings.NewReader(merged.Encode())
	} else if len(merged) > 0 {
		sep := "?"
		if strings.Contains(target, "?") {
			sep = "&"
		}
		target += sep + merged.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, target, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	if bodyReader != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if sess != nil && sess.CookieHeader != "" {
		req.Header.Set("Cookie", sess.CookieHeader)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s HTTP %d", ep, resp.StatusCode)
	}
	return ParseGenericXMLRecords(ep, raw)
}

func isAllowedReadOnlyEndpoint(endpoint string) bool {
	ep := strings.ToLower(strings.TrimLeft(strings.TrimSpace(endpoint), "/"))
	if ep == "" || strings.Contains(ep, "..") || strings.Contains(ep, "://") {
		return false
	}
	if idx := strings.IndexByte(ep, '?'); idx >= 0 {
		ep = ep[:idx]
	}
	blocked := []string{"login.ashx", "createlogin", "charge", "buy", "delete", "rename", "pass", "updateversion"}
	for _, b := range blocked {
		if strings.Contains(ep, b) {
			return false
		}
	}
	return strings.HasSuffix(ep, ".xml") || strings.HasSuffix(ep, ".ashx")
}

func xmlAttrValue(attrs []xml.Attr, name string) string {
	for _, a := range attrs {
		if strings.EqualFold(a.Name.Local, name) {
			return a.Value
		}
	}
	return ""
}

func ensureTrailingSlash(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if !strings.HasSuffix(s, "/") {
		return s + "/"
	}
	return s
}

func atoi(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

func atoi64(s string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n
}
