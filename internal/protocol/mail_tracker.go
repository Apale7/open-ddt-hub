package protocol

import (
	"strconv"
	"strings"
	"sync"
	"time"
)

const ddtCodeMailNotify uint16 = 112 // 0x0070 S->C mail update / new-mail notification

// MailSummaryState holds passively observed mailbox counters without exposing private mail contents.
type MailSummaryState struct {
	HasData         bool      `json:"has_data"`
	Total           int       `json:"total"`
	Unread          int       `json:"unread"`
	WithAttachments int       `json:"with_attachments"`
	HasNewNotify    bool      `json:"has_new_notify"`
	CapturedAt      time.Time `json:"captured_at,omitempty"`
}

// MailTracker passively aggregates inbox counts from LoadUserMail.ashx and S->C mail notifications.
// It never stores mail titles, senders, bodies, or message IDs.
type MailTracker struct {
	mu         sync.Mutex
	selfRoleID string
	state      MailSummaryState
}

func NewMailTracker() *MailTracker {
	return &MailTracker{}
}

func (t *MailTracker) State() MailSummaryState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}

func (t *MailTracker) Reset() {
	t.mu.Lock()
	t.selfRoleID = ""
	t.state = MailSummaryState{}
	t.mu.Unlock()
}

// HandleEvent updates MailSummaryState when LoadUserMail.ashx or S->C mail notification arrives.
func (t *MailTracker) HandleEvent(ev StreamEvent) (MailSummaryState, bool) {
	switch ev.Type {
	case EventHTTPData:
		res, ok := ev.Payload.(*XMLRecordResult)
		if !ok || res == nil {
			return MailSummaryState{}, false
		}
		if !isLoadUserMailEndpoint(res.Endpoint) {
			return MailSummaryState{}, false
		}
		if v := pickMailAttrCI(res.RootAttrs, "value"); strings.EqualFold(v, "false") {
			return MailSummaryState{}, false
		}
		now := ev.Timestamp
		if now.IsZero() {
			now = time.Now().UTC()
		}
		unread := 0
		withAtt := 0
		for _, it := range res.Items {
			isRead := pickMailAttrCI(it, "IsRead")
			if !strings.EqualFold(isRead, "true") && isRead != "1" {
				unread++
			}
			money, _ := strconv.ParseInt(pickMailAttrCI(it, "Money"), 10, 64)
			gold, _ := strconv.ParseInt(pickMailAttrCI(it, "Gold"), 10, 64)
			hasAnnex := money > 0 || gold > 0
			if !hasAnnex {
				for _, ak := range []string{"Annex1", "Annex2", "Annex3", "Annex4", "Annex5", "Annex1ID", "Annex2ID", "Annex3ID", "Annex4ID", "Annex5ID"} {
					val := strings.TrimSpace(pickMailAttrCI(it, ak))
					if val != "" && val != "0" {
						hasAnnex = true
						break
					}
				}
			}
			if hasAnnex {
				withAtt++
			}
		}
		next := MailSummaryState{
			HasData:         true,
			Total:           len(res.Items),
			Unread:          unread,
			WithAttachments: withAtt,
			HasNewNotify:    false,
			CapturedAt:      now.UTC(),
		}
		t.mu.Lock()
		// CapturedAt also changes when the refreshed counts stay the same.
		changed := t.state != next
		t.state = next
		t.mu.Unlock()
		return next, changed

	case EventTCPPacket:
		var pkt TCPPacket
		switch p := ev.Payload.(type) {
		case TCPPacket:
			pkt = p
		case *TCPPacket:
			if p == nil {
				return MailSummaryState{}, false
			}
			pkt = *p
		default:
			return MailSummaryState{}, false
		}
		if pkt.Direction == "C->S" || pkt.Code != ddtCodeMailNotify || !pkt.HasPayload() {
			return MailSummaryState{}, false
		}
		t.mu.Lock()
		changed := !t.state.HasNewNotify
		t.state.HasNewNotify = true
		st := t.state
		t.mu.Unlock()
		return st, changed

	case EventPlayerProfile:
		p, ok := ev.Payload.(*PlayerProfile)
		if !ok || p == nil {
			return MailSummaryState{}, false
		}
		rid := strings.TrimSpace(p.ID)
		if rid == "" {
			return MailSummaryState{}, false
		}
		t.mu.Lock()
		prevID := t.selfRoleID
		t.selfRoleID = rid
		if prevID != "" && prevID != rid && (t.state.HasData || t.state.HasNewNotify) {
			t.state = MailSummaryState{}
			t.mu.Unlock()
			return MailSummaryState{}, true
		}
		t.mu.Unlock()
		return MailSummaryState{}, false
	}
	return MailSummaryState{}, false
}

func isLoadUserMailEndpoint(endpoint string) bool {
	ep := strings.ToLower(strings.TrimSpace(endpoint))
	if idx := strings.IndexByte(ep, '?'); idx >= 0 {
		ep = ep[:idx]
	}
	return strings.Contains(ep, "loadusermail")
}

func pickMailAttrCI(m map[string]string, keys ...string) string {
	for _, want := range keys {
		for k, v := range m {
			if strings.EqualFold(k, want) {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}
