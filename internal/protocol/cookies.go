package protocol

import (
	"net/url"
	"strings"
)

// SevenRoadPayURL is the canonical HTTPS URL of the official 7road wan.com recharge page.
const SevenRoadPayURL = "https://www.wan.com/pay.html"

// SessionCookie carries structured browser cookie attributes (including HttpOnly/Secure)
// for faithful injection into isolated per-account WebView2 profiles without logging secrets.
type SessionCookie struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	Domain   string `json:"domain"`
	Path     string `json:"path"`
	Expires  int64  `json:"expires,omitempty"`
	HttpOnly bool   `json:"http_only,omitempty"`
	Secure   bool   `json:"secure,omitempty"`
}

// SevenRoadPayServer describes one candidate (name, sid) entry on www.wan.com/pay.html.
type SevenRoadPayServer struct {
	Name string `json:"name"`
	SID  string `json:"sid"`
}

// IsSevenRoadPayURL reports whether rawURL points to the official 7road wan.com recharge page.
func IsSevenRoadPayURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return false
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host != "www.wan.com" && host != "wan.com" && host != "pay.wan.com" {
		return false
	}
	p := strings.ToLower(strings.TrimSpace(u.Path))
	return p == "/pay" || p == "/pay/" || p == "/pay.html" || strings.HasPrefix(p, "/pay/")
}

// NormalizeSevenRoadPayURL canonicalizes a 7road recharge URL to HTTPS www.wan.com/pay.html
// (avoiding extra HTTP->HTTPS and /pay->/pay.html redirect hops) while preserving any query params.
func NormalizeSevenRoadPayURL(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Host == "" {
		return "https://www.wan.com/pay.html"
	}
	host := strings.ToLower(u.Hostname())
	p := strings.ToLower(strings.TrimSpace(u.Path))
	if (host == "www.wan.com" || host == "wan.com" || host == "pay.wan.com") &&
		(p == "" || p == "/" || p == "/pay" || p == "/pay/" || p == "/pay.html" || p == "/pay/index.html") {
		out := url.URL{
			Scheme:   "https",
			Host:     "www.wan.com",
			Path:     "/pay.html",
			RawQuery: u.RawQuery,
		}
		return out.String()
	}
	if strings.EqualFold(u.Scheme, "http") && (host == "www.wan.com" || host == "wan.com" || strings.HasSuffix(host, ".wan.com")) {
		u.Scheme = "https"
	}
	return u.String()
}

// SevenRoadPayServerCandidates returns the ordered (servername, sid) candidates on www.wan.com/pay.html
// for a 7road Classic serverKey. Merged classic_1_3 tries 1区 first and falls back to 2区/3区 when matching role.
func SevenRoadPayServerCandidates(serverKey string) []SevenRoadPayServer {
	srv, ok := ResolveClassicServer(serverKey)
	if !ok {
		return nil
	}
	switch srv.Key {
	case "classic_1_3":
		return []SevenRoadPayServer{
			{Name: "官网经典服1区", SID: "4048"},
			{Name: "官网经典版2区", SID: "6659"},
			{Name: "官网经典版3区", SID: "8665"},
		}
	case "classic_4":
		return []SevenRoadPayServer{
			{Name: "官网经典版4区", SID: "11141"},
		}
	case "classic_5":
		return []SevenRoadPayServer{
			{Name: "官网经典版5区", SID: "11309"},
		}
	default:
		if srv.EndpointID != "" {
			return []SevenRoadPayServer{{Name: srv.Name, SID: srv.EndpointID}}
		}
		return nil
	}
}
