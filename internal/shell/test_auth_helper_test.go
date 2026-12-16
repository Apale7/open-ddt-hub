//go:build windows

package shell

import (
	"net/http"
	"strings"
)

type shellTestAuthTransport struct {
	base       http.RoundTripper
	serverURL  string
	headerName string
	headerVal  string
	cookieName string
	cookieVal  string
}

func (t *shellTestAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	clone := req.Clone(req.Context())
	if t.serverURL == "" || strings.HasPrefix(clone.URL.String(), t.serverURL+"/api/") {
		if t.headerName != "" && clone.Header.Get(t.headerName) == "" {
			clone.Header.Set(t.headerName, t.headerVal)
		}
		if t.cookieName != "" {
			clone.AddCookie(&http.Cookie{Name: t.cookieName, Value: t.cookieVal})
		}
	}
	return base.RoundTrip(clone)
}

func newShellAuthClient(srv *Server) *http.Client {
	return &http.Client{
		Transport: &shellTestAuthTransport{
			base:       http.DefaultTransport,
			serverURL:  srv.URL(),
			headerName: uiAuthHeaderName,
			headerVal:  srv.UIAuthToken(),
		},
	}
}

func newShellCookieClient(srv *Server) *http.Client {
	return &http.Client{
		Transport: &shellTestAuthTransport{
			base:       http.DefaultTransport,
			serverURL:  srv.URL(),
			cookieName: uiAuthCookieName,
			cookieVal:  srv.UIAuthToken(),
		},
	}
}
