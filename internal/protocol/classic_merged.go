package protocol

import (
	"net/url"
	"regexp"
	"strings"
)

// ClassicServerOption represents one of the 3 merged 7road Classic DDTank server choices.
// Note: Official Classic servers 1, 2, and 3 are merged into the same realm and share server 1's endpoint.
type ClassicServerOption struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	ShortName  string `json:"short_name"`
	EndpointID string `json:"endpoint_id"`
	PlayURL    string `json:"play_url"`
}

// ResolvedClassicURL describes a channel/server endpoint resolved from an external browser launch URL
// (e.g., Tango browser accouts2.dat entries across 7road, 4399, and QQ Game Hall).
type ResolvedClassicURL struct {
	Channel     string `json:"channel"`
	ServerKey   string `json:"server_key"`
	ServerName  string `json:"server_name"`
	ServerShort string `json:"server_short"`
	BaseURL     string `json:"base_url"`
}

var reClassicPlayID = regexp.MustCompile(`(?i)/game/play/id/(\d+)\.html`)

var mergedClassicServers = []ClassicServerOption{
	{
		Key:        "classic_1_3",
		Name:       "经典 1~3 区",
		ShortName:  "1-3区",
		EndpointID: "4048",
		PlayURL:    "https://www.wan.com/game/play/id/4048.html",
	},
	{
		Key:        "classic_4",
		Name:       "经典 4 区",
		ShortName:  "4区",
		EndpointID: "11141",
		PlayURL:    "https://www.wan.com/game/play/id/11141.html",
	},
	{
		Key:        "classic_5",
		Name:       "经典 5 区",
		ShortName:  "5区",
		EndpointID: "11309",
		PlayURL:    "https://www.wan.com/game/play/id/11309.html",
	},
}

// MergedClassicServers returns the 3 canonical 7road Classic server entries (1~3 merged, 4, 5).
func MergedClassicServers() []ClassicServerOption {
	out := make([]ClassicServerOption, len(mergedClassicServers))
	copy(out, mergedClassicServers)
	return out
}

// ResolveClassicServer maps a server key, official play ID (covering both ddt.wan.com and ddts.wan.com IDs),
// or short name to one of the 3 canonical ClassicServerOption values.
func ResolveClassicServer(selector string) (ClassicServerOption, bool) {
	q := strings.ToLower(strings.TrimSpace(selector))
	switch q {
	case "classic_1_3", "1-3", "1~3", "1-3区", "经典1~3区", "经典 1~3 区", "1", "1区", "经典一区", "4048", "6659", "8665", "11072":
		return mergedClassicServers[0], true
	case "classic_4", "4", "4区", "经典4区", "经典 4 区", "经典四区", "11140", "11141":
		return mergedClassicServers[1], true
	case "classic_5", "5", "5区", "经典5区", "经典 5 区", "经典五区", "11308", "11309":
		return mergedClassicServers[2], true
	}
	for _, s := range mergedClassicServers {
		if strings.EqualFold(s.Key, q) || strings.EqualFold(s.Name, q) || strings.EqualFold(s.EndpointID, q) {
			return s, true
		}
	}
	return ClassicServerOption{}, false
}

// ResolveClassicURL maps an external game launch URL (such as from Tango browser config)
// to a supported Classic DDTank (channel, server_key) pair. Query credentials are never returned.
func ResolveClassicURL(rawURL string) (ResolvedClassicURL, bool) {
	s := strings.TrimSpace(rawURL)
	if len(s) >= 2 && s[0] == '{' && s[len(s)-1] == '}' {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if s == "" {
		return ResolvedClassicURL{}, false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return ResolvedClassicURL{}, false
	}
	host := strings.ToLower(u.Hostname())
	baseURL := strings.ToLower(u.Scheme) + "://" + host + u.Path

	// 1. 7road wan.com Classic DDTank play URLs (both ddt.wan.com & ddts.wan.com IDs)
	if host == "www.wan.com" || host == "wan.com" || strings.HasSuffix(host, ".wan.com") {
		if m := reClassicPlayID.FindStringSubmatch(u.Path); len(m) == 2 {
			if srv, ok := ResolveClassicServer(m[1]); ok {
				return ResolvedClassicURL{
					Channel:     Channel7RoadClassic,
					ServerKey:   srv.Key,
					ServerName:  srv.Name,
					ServerShort: srv.ShortName,
					BaseURL:     baseURL,
				}, true
			}
		}
		return ResolvedClassicURL{BaseURL: baseURL}, false
	}

	// 2. 4399 Classic DDTank (target=ddts&server_id=S*)
	if host == "web.4399.com" || host == "4399.com" || strings.HasSuffix(host, ".4399.com") {
		q := u.Query()
		target := strings.ToLower(strings.TrimSpace(q.Get("target")))
		serverID := strings.TrimSpace(q.Get("server_id"))
		if target == "ddts" || strings.Contains(strings.ToLower(u.Path), "/ddts") {
			if serverID == "" {
				serverID = Default4399ClassicServerID
			}
			if srv, ok := Resolve4399ClassicServer(serverID); ok {
				fullName, shortName := ResolveChannelServerDisplay(Channel4399Classic, srv.Key)
				safeBase := baseURL
				if target != "" || serverID != "" {
					safeQ := url.Values{}
					if target != "" {
						safeQ.Set("target", target)
					}
					if serverID != "" {
						safeQ.Set("server_id", srv.EndpointID)
					}
					safeBase = baseURL + "?" + safeQ.Encode()
				}
				return ResolvedClassicURL{
					Channel:     Channel4399Classic,
					ServerKey:   srv.Key,
					ServerName:  fullName,
					ServerShort: shortName,
					BaseURL:     safeBase,
				}, true
			}
		}
		return ResolvedClassicURL{BaseURL: baseURL}, false
	}

	// 3. Tencent QQ Game Hall Classic DDTank (appid=10985)
	if host == "minigame.qq.com" || strings.HasSuffix(host, ".qq.com") {
		if strings.TrimSpace(u.Query().Get("appid")) == "10985" {
			fullName, shortName := ResolveChannelServerDisplay(ChannelQQGameClassic, QQGameClassicServerKey)
			return ResolvedClassicURL{
				Channel:     ChannelQQGameClassic,
				ServerKey:   QQGameClassicServerKey,
				ServerName:  fullName,
				ServerShort: shortName,
				BaseURL:     baseURL + "?appid=10985",
			}, true
		}
		return ResolvedClassicURL{BaseURL: baseURL}, false
	}

	return ResolvedClassicURL{BaseURL: baseURL}, false
}
