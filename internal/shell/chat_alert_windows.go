//go:build windows

package shell

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"ddt-hub/internal/account"
	"ddt-hub/internal/protocol"
	"ddt-hub/internal/theme"
)

const (
	maxUnreadChatsPerSession = 6
	maxVisibleChatBubbles    = 3
)

type chatBubbleHooks interface {
	OnChatBubbleUpdated()
}

// ChatAnchorRect describes one logged-in session item's vertical position inside the left sidebar (in logical DIP).
type ChatAnchorRect struct {
	SessionID string `json:"session_id"`
	TopDIP    int    `json:"top_dip"`
	HeightDIP int    `json:"height_dip"`
}

// ChatBubbleItem is one currently visible floating bubble entry rendered by ChatBubbleWindow.vue.
type ChatBubbleItem struct {
	SessionID    string                 `json:"session_id"`
	AccountLabel string                 `json:"account_label"`
	ServerShort  string                 `json:"server_short,omitempty"`
	UnreadCount  int                    `json:"unread_count"`
	Messages     []protocol.ChatMessage `json:"messages"`
	AnchorTopDIP int                    `json:"anchor_top_dip"`
	IsHoverPeek  bool                   `json:"is_hover_peek,omitempty"`
	IsTest       bool                   `json:"is_test,omitempty"`
	OpenedAtMs   int64                  `json:"opened_at_ms"`
	ExpiresAtMs  int64                  `json:"expires_at_ms,omitempty"`
	DurationMs   int                    `json:"duration_ms,omitempty"`
}

// ChatBubbleSnapshot is pushed to the floating transparent WebView2 bubble host.
type ChatBubbleSnapshot struct {
	Rev           uint64           `json:"rev"`
	Enabled       bool             `json:"enabled"`
	Direction     string           `json:"direction"` // resolved physical side: "left" | "right"
	Collapsed     bool             `json:"collapsed"`
	Style         string           `json:"style"`      // "native" | "graphite" | "slim" | "fluent"
	WidthDIP      int              `json:"width_dip"`  // 180..360
	Opacity       int              `json:"opacity"`    // 45..100
	Blur          int              `json:"blur"`       // 0..18
	Contrast      int              `json:"contrast"`   // 90..130
	DurationSec   int              `json:"duration_sec"`
	ClickMode     string           `json:"click_mode"` // "switch" | "passthrough"
	ThemeMode     string           `json:"theme_mode"` // "light" | "dark"
	CustomCSS     string           `json:"custom_css,omitempty"`
	Items         []ChatBubbleItem `json:"items"`
}

type openChatBubble struct {
	sessionID   string
	openedAtMs  int64
	expiresAtMs int64
	durationMs  int
	isTest      bool
	testLabel   string
	testServer  string
	testMsgs    []protocol.ChatMessage
}

type chatAlertState struct {
	mu           sync.Mutex
	rev          uint64
	open         map[string]*openChatBubble // sessionID -> open popup bubble
	order        []string                   // newest first
	anchors      map[string]ChatAnchorRect
	collapsed    bool
	sidebarHover string // sessionID hovered in sidebar
	bubbleHover  string // sessionID hovered inside bubble window
	expireTimer  *time.Timer
	testSeq      uint64
}

func newChatAlertState() *chatAlertState {
	return &chatAlertState{
		open:    make(map[string]*openChatBubble),
		anchors: make(map[string]ChatAnchorRect),
	}
}

func (c *chatAlertState) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.expireTimer != nil {
		c.expireTimer.Stop()
		c.expireTimer = nil
	}
	c.open = make(map[string]*openChatBubble)
	c.order = nil
	c.sidebarHover = ""
	c.bubbleHover = ""
	c.mu.Unlock()
}

func chatAlertsEnabled(prefs account.Preferences) bool {
	return prefs.ChatAlertEnabled && prefs.HomeLayout != "launchpad"
}

// Focus can belong to a detached game while the main stage still shows another.
func (v *SessionView) isBackgroundTab(dockedID string) bool {
	return !v.Detached && v.ID != dockedID
}

func shouldAlertChatChannel(ch string, prefs account.Preferences) bool {
	if !chatAlertsEnabled(prefs) {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(ch)) {
	case protocol.ChatChannelPrivate, protocol.ChatChannelFriend:
		return true
	case protocol.ChatChannelRoom:
		return prefs.ChatAlertIncludeRoom
	case protocol.ChatChannelGuild:
		return prefs.ChatAlertIncludeGuild
	default:
		return false
	}
}

func (m *Manager) notifyChatBubbleHooks() {
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if cb, ok := hooks.(chatBubbleHooks); ok && cb != nil {
		cb.OnChatBubbleUpdated()
	}
}

func sessionDisplayLabel(v SessionView) string {
	if s := strings.TrimSpace(v.Remark); s != "" {
		return s
	}
	if s := strings.TrimSpace(v.RoleNick); s != "" {
		return s
	}
	return strings.TrimSpace(v.Username)
}

// ingestChatMessageLocked stores an incoming chat message on ms (when background & allowed by prefs)
// and returns true if unread state / bubble state changed.
func (m *Manager) ingestChatMessageLocked(ms *managedSession, msg protocol.ChatMessage) bool {
	if ms == nil || !ms.view.isBackgroundTab(m.dockedIDLocked()) {
		return false
	}
	prefs := m.store.Preferences()
	if !shouldAlertChatChannel(msg.Channel, prefs) {
		return false
	}
	// Prepend newest message first, cap history at maxUnreadChatsPerSession.
	next := make([]protocol.ChatMessage, 0, min(len(ms.unreadChats)+1, maxUnreadChatsPerSession))
	next = append(next, msg)
	for i := 0; i < len(ms.unreadChats) && len(next) < maxUnreadChatsPerSession; i++ {
		next = append(next, ms.unreadChats[i])
	}
	ms.unreadChats = next
	ms.view.UnreadChatCount++
	ms.view.UnreadChats = append([]protocol.ChatMessage(nil), ms.unreadChats...)

	if m.chatAlert != nil {
		m.openChatBubbleEntry(ms.view.ID, prefs.ChatAlertDurationSec, false, "", "", nil)
	}
	return true
}

func (m *Manager) clearSessionChatsLocked(ms *managedSession) bool {
	if ms == nil {
		return false
	}
	changed := ms.view.UnreadChatCount > 0 || len(ms.unreadChats) > 0
	ms.unreadChats = nil
	ms.view.UnreadChatCount = 0
	ms.view.UnreadChats = nil
	if m.chatAlert != nil {
		if m.removeChatBubbleEntry(ms.view.ID) {
			changed = true
		}
	}
	return changed
}

func (m *Manager) openChatBubbleEntry(sessionID string, durationSec int, isTest bool, testLabel, testServer string, testMsgs []protocol.ChatMessage) {
	c := m.chatAlert
	if c == nil || sessionID == "" {
		return
	}
	nowMs := time.Now().UnixMilli()
	var expMs int64
	durMs := 0
	if durationSec > 0 {
		durMs = durationSec * 1000
		expMs = nowMs + int64(durMs)
	}

	c.mu.Lock()
	c.open[sessionID] = &openChatBubble{
		sessionID:   sessionID,
		openedAtMs:  nowMs,
		expiresAtMs: expMs,
		durationMs:  durMs,
		isTest:      isTest,
		testLabel:   testLabel,
		testServer:  testServer,
		testMsgs:    testMsgs,
	}
	// Move sessionID to front of order
	nextOrder := make([]string, 0, len(c.order)+1)
	nextOrder = append(nextOrder, sessionID)
	for _, id := range c.order {
		if id != sessionID {
			nextOrder = append(nextOrder, id)
		}
	}
	if len(nextOrder) > maxVisibleChatBubbles {
		for _, dropped := range nextOrder[maxVisibleChatBubbles:] {
			delete(c.open, dropped)
		}
		nextOrder = nextOrder[:maxVisibleChatBubbles]
	}
	c.order = nextOrder
	c.rev++
	c.rescheduleExpireLocked(m)
	c.mu.Unlock()
}

func (m *Manager) removeChatBubbleEntry(sessionID string) bool {
	c := m.chatAlert
	if c == nil || sessionID == "" {
		return false
	}
	c.mu.Lock()
	_, existed := c.open[sessionID]
	if existed {
		delete(c.open, sessionID)
		kept := c.order[:0]
		for _, id := range c.order {
			if id != sessionID {
				kept = append(kept, id)
			}
		}
		c.order = kept
		c.rev++
		c.rescheduleExpireLocked(m)
	}
	if c.sidebarHover == sessionID {
		c.sidebarHover = ""
		c.rev++
		existed = true
	}
	if c.bubbleHover == sessionID {
		c.bubbleHover = ""
		c.rev++
		existed = true
	}
	c.mu.Unlock()
	return existed
}

func (c *chatAlertState) rescheduleExpireLocked(m *Manager) {
	if c.expireTimer != nil {
		c.expireTimer.Stop()
		c.expireTimer = nil
	}
	nowMs := time.Now().UnixMilli()
	var earliest int64
	for _, b := range c.open {
		if b.expiresAtMs <= 0 {
			continue
		}
		// Keep open while hovered
		if b.sessionID == c.sidebarHover || b.sessionID == c.bubbleHover {
			continue
		}
		if earliest == 0 || b.expiresAtMs < earliest {
			earliest = b.expiresAtMs
		}
	}
	if earliest == 0 {
		return
	}
	delay := time.Duration(earliest-nowMs) * time.Millisecond
	if delay < 60*time.Millisecond {
		delay = 60 * time.Millisecond
	}
	c.expireTimer = time.AfterFunc(delay, func() {
		m.sweepExpiredChatBubbles()
	})
}

func (m *Manager) sweepExpiredChatBubbles() {
	c := m.chatAlert
	if c == nil {
		return
	}
	nowMs := time.Now().UnixMilli()
	changed := false
	c.mu.Lock()
	for id, b := range c.open {
		if b.expiresAtMs > 0 && nowMs >= b.expiresAtMs && id != c.sidebarHover && id != c.bubbleHover {
			delete(c.open, id)
			changed = true
		}
	}
	if changed {
		kept := c.order[:0]
		for _, id := range c.order {
			if _, ok := c.open[id]; ok {
				kept = append(kept, id)
			}
		}
		c.order = kept
		c.rev++
	}
	c.rescheduleExpireLocked(m)
	c.mu.Unlock()

	if changed {
		m.notifyChatBubbleHooks()
	}
}

// UpdateChatAnchors updates sidebar anchor positions (in logical DIP) reported by App.vue.
func (m *Manager) UpdateChatAnchors(collapsed bool, anchors []ChatAnchorRect) {
	c := m.chatAlert
	if c == nil {
		return
	}
	c.mu.Lock()
	changed := c.collapsed != collapsed || len(c.anchors) != len(anchors)
	next := make(map[string]ChatAnchorRect, len(anchors))
	for _, a := range anchors {
		id := strings.TrimSpace(a.SessionID)
		if id == "" {
			continue
		}
		next[id] = ChatAnchorRect{SessionID: id, TopDIP: a.TopDIP, HeightDIP: a.HeightDIP}
		if prev, ok := c.anchors[id]; !ok || prev.TopDIP != a.TopDIP || prev.HeightDIP != a.HeightDIP {
			changed = true
		}
	}
	c.collapsed = collapsed
	c.anchors = next
	hasVisible := len(c.open) > 0 || c.sidebarHover != "" || c.bubbleHover != ""
	if changed && hasVisible {
		c.rev++
	}
	c.mu.Unlock()
	if changed && hasVisible {
		m.notifyChatBubbleHooks()
	}
}

// SetChatHover updates hover-peek state from either the sidebar row/tile or the floating bubble window.
func (m *Manager) SetChatHover(sessionID string, fromBubble bool) {
	c := m.chatAlert
	if c == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	c.mu.Lock()
	changed := false
	if fromBubble {
		if c.bubbleHover != sessionID {
			c.bubbleHover = sessionID
			changed = true
		}
	} else {
		if c.sidebarHover != sessionID {
			c.sidebarHover = sessionID
			changed = true
		}
	}
	if changed {
		c.rev++
		c.rescheduleExpireLocked(m)
	}
	c.mu.Unlock()
	if changed {
		m.notifyChatBubbleHooks()
	}
}

// DismissChatBubble collapses the floating bubble for sessionID while preserving its unread red dot.
func (m *Manager) DismissChatBubble(sessionID string) {
	c := m.chatAlert
	if c == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	c.mu.Lock()
	changed := false
	if sessionID == "" {
		if len(c.open) > 0 || c.sidebarHover != "" || c.bubbleHover != "" {
			c.open = make(map[string]*openChatBubble)
			c.order = nil
			c.sidebarHover = ""
			c.bubbleHover = ""
			c.rev++
			c.rescheduleExpireLocked(m)
			changed = true
		}
	} else {
		if _, ok := c.open[sessionID]; ok {
			delete(c.open, sessionID)
			kept := c.order[:0]
			for _, id := range c.order {
				if id != sessionID {
					kept = append(kept, id)
				}
			}
			c.order = kept
			changed = true
		}
		if c.sidebarHover == sessionID {
			c.sidebarHover = ""
			changed = true
		}
		if c.bubbleHover == sessionID {
			c.bubbleHover = ""
			changed = true
		}
		if changed {
			c.rev++
			c.rescheduleExpireLocked(m)
		}
	}
	c.mu.Unlock()
	if changed {
		m.notifyChatBubbleHooks()
	}
}

// ClearChatUnread clears unread chat messages and red dots for one session (or all sessions if empty).
func (m *Manager) ClearChatUnread(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	changed := false
	m.mu.Lock()
	for _, ms := range m.sessions {
		if sessionID == "" || ms.view.ID == sessionID {
			if m.clearSessionChatsLocked(ms) {
				changed = true
			}
		}
	}
	m.mu.Unlock()
	if sessionID == "" {
		m.DismissChatBubble("")
		changed = true
	} else if m.removeChatBubbleEntry(sessionID) {
		changed = true
	}
	if changed {
		m.notifyChatBubbleHooks()
		m.BroadcastState()
	}
}

// SetChatAlertCustomCSS validates (via the same CSS sanitizer as themes) and saves a custom bubble skin.
func (m *Manager) SetChatAlertCustomCSS(rawCSS string) (account.Preferences, error) {
	cleaned := strings.TrimSpace(rawCSS)
	if cleaned != "" {
		parsed, err := theme.ValidateAndParseCSS(cleaned)
		if err != nil {
			return m.store.Preferences(), err
		}
		cleaned = parsed.RawCSS
	}
	prefs, err := m.store.UpdatePreferences(func(p *account.Preferences) {
		p.ChatAlertCustomCSS = cleaned
	})
	if err != nil {
		return prefs, err
	}
	if m.chatAlert != nil {
		m.chatAlert.mu.Lock()
		m.chatAlert.rev++
		m.chatAlert.mu.Unlock()
	}
	m.notifyChatBubbleHooks()
	m.BroadcastState()
	return prefs, nil
}

var sampleChatTestMessages = []struct {
	sender  string
	channel string
	content string
}{
	{sender: "老板小号_01", channel: protocol.ChatChannelPrivate, content: "哥，帮我先清下英雄龙巢，秘境今天先别扫啦"},
	{sender: "甜心本尊", channel: protocol.ChatChannelFriend, content: "在吗？我 9 点自己上号打公会战，麻烦提前退下~"},
	{sender: "金主阿强", channel: protocol.ChatChannelPrivate, content: "背包里那 3 颗 5 级强化石别用，留着我晚上自己强"},
}

// TriggerTestChatAlert emits a realistic preview chat bubble so the user can live-test styles, size,
// opacity, blur, and A+D adaptive direction even with 0 or 1 logged-in accounts.
func (m *Manager) TriggerTestChatAlert(sessionID string) ChatBubbleItem {
	m.mu.Lock()
	prefs := m.store.Preferences()
	if !chatAlertsEnabled(prefs) {
		m.mu.Unlock()
		return ChatBubbleItem{}
	}
	sessionID = strings.TrimSpace(sessionID)

	var target *managedSession
	dockedID := m.dockedIDLocked()
	for _, ms := range m.sessions {
		if !ms.view.isBackgroundTab(dockedID) {
			continue
		}
		if sessionID == "" || ms.view.ID == sessionID {
			target = ms
			break
		}
	}

	c := m.chatAlert
	c.mu.Lock()
	c.testSeq++
	seq := c.testSeq
	c.mu.Unlock()

	sample := sampleChatTestMessages[int(seq-1)%len(sampleChatTestMessages)]
	nowMs := time.Now().UnixMilli()
	msg := protocol.ChatMessage{
		ID:          fmt.Sprintf("test_chat_%d_%d", nowMs, seq),
		Channel:     sample.channel,
		Sender:      sample.sender,
		Content:     sample.content,
		TimestampMs: nowMs,
	}

	var out ChatBubbleItem
	if target != nil {
		next := make([]protocol.ChatMessage, 0, min(len(target.unreadChats)+1, maxUnreadChatsPerSession))
		next = append(next, msg)
		for i := 0; i < len(target.unreadChats) && len(next) < maxUnreadChatsPerSession; i++ {
			next = append(next, target.unreadChats[i])
		}
		target.unreadChats = next
		target.view.UnreadChatCount++
		target.view.UnreadChats = append([]protocol.ChatMessage(nil), target.unreadChats...)
		sid := target.view.ID
		lbl := sessionDisplayLabel(target.view)
		srv := target.view.ServerShort
		cnt := target.view.UnreadChatCount
		msgs := append([]protocol.ChatMessage(nil), target.unreadChats...)
		m.openChatBubbleEntry(sid, prefs.ChatAlertDurationSec, true, lbl, srv, nil)
		out = ChatBubbleItem{
			SessionID:    sid,
			AccountLabel: lbl,
			ServerShort:  srv,
			UnreadCount:  cnt,
			Messages:     msgs,
			IsTest:       true,
			OpenedAtMs:   nowMs,
		}
	} else {
		testSID := "__chat_preview__"
		testMsgs := []protocol.ChatMessage{msg}
		m.openChatBubbleEntry(testSID, prefs.ChatAlertDurationSec, true, "测试账号·托管示例", "经4", testMsgs)
		out = ChatBubbleItem{
			SessionID:    testSID,
			AccountLabel: "测试账号·托管示例",
			ServerShort:  "经4",
			UnreadCount:  1,
			Messages:     testMsgs,
			IsTest:       true,
			OpenedAtMs:   nowMs,
		}
	}

	m.mu.Unlock()
	m.notifyChatBubbleHooks()
	m.BroadcastState()
	return out
}

// ChatBubbleState builds the live snapshot for the floating transparent bubble window.
func (m *Manager) ChatBubbleState(resolvedSide string) ChatBubbleSnapshot {
	prefs := m.store.Preferences()
	themeMode := "light"
	if m.themeMgr != nil && m.themeMgr.State().Native.DarkTitlebar {
		themeMode = "dark"
	}
	if resolvedSide != "left" && resolvedSide != "right" {
		resolvedSide = "right"
	}

	snap := ChatBubbleSnapshot{
		Enabled:     chatAlertsEnabled(prefs),
		Direction:   resolvedSide,
		Style:       prefs.ChatAlertStyle,
		WidthDIP:    prefs.ChatAlertWidth,
		Opacity:     prefs.ChatAlertOpacity,
		Blur:        prefs.ChatAlertBlur,
		Contrast:    prefs.ChatAlertContrast,
		DurationSec: prefs.ChatAlertDurationSec,
		ClickMode:   prefs.ChatAlertClickMode,
		ThemeMode:   themeMode,
		CustomCSS:   prefs.ChatAlertCustomCSS,
		Items:       []ChatBubbleItem{},
	}

	c := m.chatAlert
	if c == nil || !snap.Enabled {
		return snap
	}

	// Snapshot sessions under m.mu first to keep lock ordering consistent (m.mu -> c.mu).
	m.mu.RLock()
	sessByID := make(map[string]SessionView, len(m.sessions))
	sessIdxByID := make(map[string]int, len(m.sessions))
	dockedID := m.dockedIDLocked()
	for i, ms := range m.sessions {
		v := ms.view
		if !v.isBackgroundTab(dockedID) {
			continue
		}
		if len(ms.unreadChats) > 0 {
			v.UnreadChats = append([]protocol.ChatMessage(nil), ms.unreadChats...)
		}
		sessByID[v.ID] = v
		sessIdxByID[v.ID] = i
	}
	m.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()

	snap.Rev = c.rev
	snap.Collapsed = c.collapsed

	resolveAnchor := func(sid string) int {
		if a, ok := c.anchors[sid]; ok && a.TopDIP >= 0 {
			return a.TopDIP
		}
		idx := sessIdxByID[sid]
		if c.collapsed {
			return 42 + idx*44
		}
		return 28 + idx*28
	}

	seen := make(map[string]bool)
	for _, sid := range c.order {
		b, ok := c.open[sid]
		if !ok {
			continue
		}
		if sv, exists := sessByID[sid]; exists {
			if len(sv.UnreadChats) == 0 && !b.isTest {
				continue
			}
			msgs := sv.UnreadChats
			if len(msgs) == 0 {
				msgs = b.testMsgs
			}
			if len(msgs) == 0 {
				continue
			}
			cnt := sv.UnreadChatCount
			if cnt <= 0 {
				cnt = len(msgs)
			}
			snap.Items = append(snap.Items, ChatBubbleItem{
				SessionID:    sid,
				AccountLabel: sessionDisplayLabel(sv),
				ServerShort:  sv.ServerShort,
				UnreadCount:  cnt,
				Messages:     msgs,
				AnchorTopDIP: resolveAnchor(sid),
				IsHoverPeek:  sid == c.sidebarHover || sid == c.bubbleHover,
				IsTest:       b.isTest,
				OpenedAtMs:   b.openedAtMs,
				ExpiresAtMs:  b.expiresAtMs,
				DurationMs:   b.durationMs,
			})
			seen[sid] = true
		} else if b.isTest && len(b.testMsgs) > 0 {
			snap.Items = append(snap.Items, ChatBubbleItem{
				SessionID:    sid,
				AccountLabel: b.testLabel,
				ServerShort:  b.testServer,
				UnreadCount:  len(b.testMsgs),
				Messages:     append([]protocol.ChatMessage(nil), b.testMsgs...),
				AnchorTopDIP: 36,
				IsHoverPeek:  sid == c.sidebarHover || sid == c.bubbleHover,
				IsTest:       true,
				OpenedAtMs:   b.openedAtMs,
				ExpiresAtMs:  b.expiresAtMs,
				DurationMs:   b.durationMs,
			})
			seen[sid] = true
		}
	}

	// Hover-peek: when hovering a red-dot account row whose bubble already collapsed, show its history bubble!
	hoverSID := c.sidebarHover
	if hoverSID == "" {
		hoverSID = c.bubbleHover
	}
	if hoverSID != "" && !seen[hoverSID] {
		if sv, exists := sessByID[hoverSID]; exists && sv.UnreadChatCount > 0 && len(sv.UnreadChats) > 0 {
			snap.Items = append(snap.Items, ChatBubbleItem{
				SessionID:    hoverSID,
				AccountLabel: sessionDisplayLabel(sv),
				ServerShort:  sv.ServerShort,
				UnreadCount:  sv.UnreadChatCount,
				Messages:     sv.UnreadChats,
				AnchorTopDIP: resolveAnchor(hoverSID),
				IsHoverPeek:  true,
				OpenedAtMs:   time.Now().UnixMilli(),
			})
		}
	}

	return snap
}
