package worker

import (
	"encoding/xml"
	"regexp"
	"strings"
	"sync"
	"time"
)

const fallbackTurnDurationSec = 10

var reDocTitleAssign = regexp.MustCompile(`(?i)document\.title\s*=\s*(?:"([^"]*)"|'([^']*)')`)

type flashInvokeXML struct {
	Name      string          `xml:"name,attr"`
	Arguments flashInvokeArgs `xml:"arguments"`
}

type flashInvokeArgs struct {
	Strings []string `xml:"string"`
}

// IsTurnAlertTitle matches the DDTank browser page-title scrolling alert ("轮到你出手了" / "手了" / "了"),
// mirroring the proven title-scroll detection rule used by DDTDesktop.
func IsTurnAlertTitle(title string) bool {
	t := strings.TrimSpace(title)
	if t == "" {
		return false
	}
	if strings.Contains(t, "轮到你") || strings.Contains(t, "出手了") || strings.Contains(t, "出手啦") {
		return true
	}
	runes := []rune(t)
	if len(runes) <= 6 {
		last := runes[len(runes)-1]
		if last == '了' || last == '啦' {
			return true
		}
	}
	return false
}

// parseFlashCallTitle inspects a Flash ExternalInterface XML <invoke> payload to detect
// page-title update calls (e.g. setTitle / changeTitle / document.title JS wrapper).
func parseFlashCallTitle(rawXML string) (title string, isTitleCall bool) {
	rawXML = strings.TrimSpace(rawXML)
	if rawXML == "" {
		return "", false
	}

	var inv flashInvokeXML
	if err := xml.Unmarshal([]byte(rawXML), &inv); err != nil {
		if m := reDocTitleAssign.FindStringSubmatch(rawXML); len(m) == 3 {
			if m[1] != "" {
				return m[1], true
			}
			return m[2], true
		}
		return "", false
	}

	lowName := strings.ToLower(strings.TrimSpace(inv.Name))
	nameIsTitle := strings.Contains(lowName, "title") || strings.Contains(lowName, "document.title")
	if nameIsTitle {
		if len(inv.Arguments.Strings) > 0 {
			return inv.Arguments.Strings[0], true
		}
		if m := reDocTitleAssign.FindStringSubmatch(inv.Name); len(m) == 3 {
			if m[1] != "" {
				return m[1], true
			}
			return m[2], true
		}
		return "", true
	}

	for _, s := range inv.Arguments.Strings {
		if m := reDocTitleAssign.FindStringSubmatch(s); len(m) == 3 {
			if m[1] != "" {
				return m[1], true
			}
			return m[2], true
		}
		if strings.Contains(s, "轮到你") || strings.Contains(s, "出手了") || strings.Contains(s, "出手啦") {
			return s, true
		}
	}

	if m := reDocTitleAssign.FindStringSubmatch(inv.Name); len(m) == 3 {
		if m[1] != "" {
			return m[1], true
		}
		return m[2], true
	}
	return "", false
}

// flashCallTurnFallback provides a degraded-mode backup for "my_turn" alerts via Flash ExternalInterface
// document.title scrolling calls. It remains completely silent while TCP key recovery & packet checksums
// are healthy, and activates automatically if TCP key recovery hasn't succeeded or packet decoding degrades.
type flashCallTurnFallback struct {
	mu             sync.Mutex
	tcpKeyReady    bool
	tcpDegraded    bool
	latched        bool
	fallbackActive bool
}

func newFlashCallTurnFallback() *flashCallTurnFallback {
	return &flashCallTurnFallback{}
}

func (f *flashCallTurnFallback) SetTCPConnected() {
	f.mu.Lock()
	f.tcpKeyReady = false
	f.tcpDegraded = false
	f.mu.Unlock()
}

func (f *flashCallTurnFallback) SetTCPClosed() {
	f.mu.Lock()
	f.tcpKeyReady = false
	f.tcpDegraded = false
	f.mu.Unlock()
}

func (f *flashCallTurnFallback) SetTCPKeyRecovered() {
	f.mu.Lock()
	f.tcpKeyReady = true
	f.tcpDegraded = false
	f.mu.Unlock()
}

func (f *flashCallTurnFallback) ObserveTCPPacket(checksumOK bool) {
	f.mu.Lock()
	if !checksumOK {
		f.tcpDegraded = true
	} else if f.tcpKeyReady {
		f.tcpDegraded = false
	}
	f.mu.Unlock()
}

func (f *flashCallTurnFallback) HandleFlashCall(rawXML string, now time.Time) (emit bool, attention string, countdown int, deadlineMs int64) {
	title, isTitleCall := parseFlashCallTitle(rawXML)
	if !isTitleCall {
		return false, "", 0, 0
	}
	isTurn := IsTurnAlertTitle(title)

	f.mu.Lock()
	defer f.mu.Unlock()

	degraded := !f.tcpKeyReady || f.tcpDegraded
	if !isTurn {
		wasActive := f.fallbackActive
		f.latched = false
		f.fallbackActive = false
		if wasActive && degraded {
			return true, "", 0, 0
		}
		return false, "", 0, 0
	}

	if f.latched {
		return false, "", 0, 0
	}
	f.latched = true
	if !degraded {
		return false, "", 0, 0
	}
	f.fallbackActive = true
	if now.IsZero() {
		now = time.Now()
	}
	return true, "my_turn", fallbackTurnDurationSec, now.Add(fallbackTurnDurationSec * time.Second).UnixMilli()
}
