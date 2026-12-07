package worker

import (
	"encoding/xml"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"ddt-hub/internal/protocol"
)

// WorkerNavigateEvent is sent from an isolated Flash worker to the main shell over authenticated
// localhost HTTP whenever Flash requests opening an external http/https URL (e.g. lobby Recharge).
type WorkerNavigateEvent struct {
	SessionID  string                   `json:"session_id"`
	AccountID  string                   `json:"account_id"`
	URL        string                   `json:"url"`
	Target     string                   `json:"target,omitempty"`
	Source     string                   `json:"source,omitempty"` // "navigate_to_url" | "flash_call"
	IsRecharge bool                     `json:"is_recharge,omitempty"`
	Cookies    []protocol.SessionCookie `json:"cookies,omitempty"`
}

var (
	reWindowOpenURL = regexp.MustCompile(`(?i)window\.open\s*\(\s*["'](https?://[^"'\s]+)["']`)
	reAnyHTTPURLFC  = regexp.MustCompile(`(?i)\bhttps?://[^\s"'<>()]+`)
)

func isValidHTTPNavURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
}

// parseFlashCallNavigateURL inspects a Flash ExternalInterface <invoke> XML payload to catch
// explicit browser-open or recharge JS calls (e.g. window.open, sandaFillHandler) while ignoring
// harmless startup/UI calls such as setFavorite, testConsole, alterBackgroundImg, and document.title.
func parseFlashCallNavigateURL(rawXML, fallbackFillPath string) (targetURL string, isRecharge bool) {
	rawXML = strings.TrimSpace(rawXML)
	if rawXML == "" {
		return "", false
	}
	var inv flashInvokeXML
	if err := xml.Unmarshal([]byte(rawXML), &inv); err != nil {
		if m := reWindowOpenURL.FindStringSubmatch(rawXML); len(m) == 2 && isValidHTTPNavURL(m[1]) {
			return m[1], protocol.IsSevenRoadPayURL(m[1])
		}
		return "", false
	}

	name := strings.TrimSpace(inv.Name)
	lowName := strings.ToLower(name)

	// 1. Explicit window.open(...) embedded in an anonymous JS wrapper invoke name.
	if m := reWindowOpenURL.FindStringSubmatch(name); len(m) == 2 && isValidHTTPNavURL(m[1]) {
		return m[1], protocol.IsSevenRoadPayURL(m[1])
	}

	// 2. Direct open-window ExternalInterface function names.
	switch lowName {
	case "window.open", "open", "openurl", "openwindow", "navigatetourl", "openexternalurl":
		for _, arg := range inv.Arguments.Strings {
			cand := strings.TrimSpace(arg)
			if isValidHTTPNavURL(cand) {
				return cand, protocol.IsSevenRoadPayURL(cand)
			}
			if m := reAnyHTTPURLFC.FindString(cand); m != "" && isValidHTTPNavURL(m) {
				return m, protocol.IsSevenRoadPayURL(m)
			}
		}
		return "", false
	}

	// 3. DDTank FILL_JS_COMMAND recharge hooks (e.g. sandaFillHandler, fillHandler, openPay).
	if strings.Contains(lowName, "fillhandler") ||
		lowName == "leavetofillpath" ||
		lowName == "openpay" ||
		lowName == "openrecharge" ||
		lowName == "gotopay" {
		for _, arg := range inv.Arguments.Strings {
			cand := strings.TrimSpace(arg)
			if isValidHTTPNavURL(cand) {
				return cand, true
			}
		}
		fb := strings.TrimSpace(fallbackFillPath)
		if isValidHTTPNavURL(fb) {
			return fb, true
		}
		return "", false
	}

	// 4. Fallback: argument explicitly invokes window.open("http...")
	for _, arg := range inv.Arguments.Strings {
		if m := reWindowOpenURL.FindStringSubmatch(arg); len(m) == 2 && isValidHTTPNavURL(m[1]) {
			return m[1], protocol.IsSevenRoadPayURL(m[1])
		}
	}
	return "", false
}

// navDebouncer suppresses duplicate navigation triggers for the same URL within a short window
// (e.g. double clicks or dual FlashCall + navigateToURL firing).
type navDebouncer struct {
	mu       sync.Mutex
	window   time.Duration
	lastURL  string
	lastTime time.Time
}

func newNavDebouncer(window time.Duration) *navDebouncer {
	if window <= 0 {
		window = 700 * time.Millisecond
	}
	return &navDebouncer{window: window}
}

func (d *navDebouncer) Allow(rawURL string, now time.Time) bool {
	u := strings.TrimSpace(rawURL)
	if u == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lastURL == u && !d.lastTime.IsZero() && now.Sub(d.lastTime) < d.window {
		return false
	}
	d.lastURL = u
	d.lastTime = now
	return true
}
