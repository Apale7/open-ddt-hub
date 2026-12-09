package protocol

import (
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	ddtCodeSceneChat    uint16 = 19  // 0x0013 ePackageType.SCENE_CHAT (channel chat: private/guild/team/room/current)
	ddtCodeChatPersonal uint16 = 37  // 0x0025 ePackageType.CHAT_PERSONAL (whisper / private chat)
	ddtCodeIM           uint16 = 160 // 0x00A0 ePackageType.IM_CMD (friend list & 1v1 IM chat)

	imSubOneOnOneTalk byte = 51 // 0x33 IMPackageType.ONE_ON_ONE_TALK

	// Classic DDTank ChatInputView channel IDs carried inside SCENE_CHAT (code=19).
	sceneChatChPrivate   byte = 2 // 密语/私聊
	sceneChatChConsortia byte = 3 // 公会
	sceneChatChTeam      byte = 4 // 队伍/战斗队友
	sceneChatChCurrent   byte = 5 // 当前/房间聊天

	ChatChannelPrivate = "private"
	ChatChannelFriend  = "friend"
	ChatChannelRoom    = "room"
	ChatChannelGuild   = "guild"
)

// ChatMessage represents a single passively decoded incoming chat message for one session.
type ChatMessage struct {
	ID          string `json:"id"`
	Channel     string `json:"channel"` // "private" | "friend" | "room" | "guild"
	SenderID    int64  `json:"sender_id,omitempty"`
	Sender      string `json:"sender"`
	Content     string `json:"content"`
	TimestampMs int64  `json:"timestamp_ms"`
}

// ChatChannelLabel returns a concise Chinese badge label for a normalized chat channel.
func ChatChannelLabel(ch string) string {
	switch strings.ToLower(strings.TrimSpace(ch)) {
	case ChatChannelFriend:
		return "好友"
	case ChatChannelRoom:
		return "房间"
	case ChatChannelGuild:
		return "公会"
	default:
		return "私聊"
	}
}

var (
	reChatHTMLTag    = regexp.MustCompile(`<[^>]{1,120}>`)
	reChatFaceMarker = regexp.MustCompile(`(?i)\bface\d+\b|/\d{1,3}\b`)
)

// ChatTracker passively extracts incoming private/friend/room/guild chat messages from ClassicBridge
// events without modifying traffic or risking gameplay disruption.
type ChatTracker struct {
	mu           sync.Mutex
	selfRoleID   int64
	selfNick     string
	seq          uint64
	recentDedup  map[string]time.Time
	lastDiagLog  time.Time
}

func NewChatTracker() *ChatTracker {
	return &ChatTracker{
		recentDedup: make(map[string]time.Time),
	}
}

// HandleEvent observes a StreamEvent and returns (ChatMessage, true) when a new incoming
// non-self chat message is decoded.
func (t *ChatTracker) HandleEvent(ev StreamEvent, inRoom bool) (ChatMessage, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := ev.Timestamp
	if now.IsZero() {
		now = time.Now()
	}

	switch ev.Type {
	case EventPlayerProfile:
		if p, ok := ev.Payload.(*PlayerProfile); ok && p != nil {
			if id, err := strconv.ParseInt(strings.TrimSpace(p.ID), 10, 64); err == nil && id > 0 {
				t.selfRoleID = id
			}
			if nick := strings.TrimSpace(p.NickName); nick != "" {
				t.selfNick = nick
			}
		}
		return ChatMessage{}, false

	case EventTCPClosed:
		t.recentDedup = make(map[string]time.Time)
		return ChatMessage{}, false

	case EventTCPPacket:
		pkt, ok := ev.Payload.(TCPPacket)
		if !ok {
			if pktPtr, ok2 := ev.Payload.(*TCPPacket); ok2 && pktPtr != nil {
				pkt = *pktPtr
			} else {
				return ChatMessage{}, false
			}
		}
		if pkt.Direction == "S->C" && pkt.Code == DDTCodeLogin && pkt.ClientID > 0 {
			t.selfRoleID = int64(pkt.ClientID)
			return ChatMessage{}, false
		}
		if pkt.Direction != "S->C" {
			return ChatMessage{}, false
		}
		return t.parseServerPacketLocked(pkt, inRoom, now)
	}

	return ChatMessage{}, false
}

func (t *ChatTracker) parseServerPacketLocked(pkt TCPPacket, inRoom bool, now time.Time) (ChatMessage, bool) {
	switch pkt.Code {
	case ddtCodeChatPersonal, ddtCodeIM, ddtCodeSceneChat:
	default:
		return ChatMessage{}, false
	}

	raw, ok := pkt.PayloadBytes()
	if !ok || len(raw) < 4 {
		return ChatMessage{}, false
	}

	var msg ChatMessage
	var parsed bool
	switch pkt.Code {
	case ddtCodeChatPersonal:
		msg, parsed = t.parseChatPersonalLocked(pkt.ClientID, raw, now)
	case ddtCodeIM:
		msg, parsed = t.parseIMPacketLocked(pkt.ClientID, raw, now)
	case ddtCodeSceneChat:
		msg, parsed = t.parseSceneChatLocked(pkt.ClientID, raw, inRoom, now)
	}
	if !parsed {
		return ChatMessage{}, false
	}

	if t.isSelfMessageLocked(msg.SenderID, msg.Sender) {
		return ChatMessage{}, false
	}
	msg.Sender = sanitizeChatSender(msg.Sender)
	msg.Content = sanitizeChatContent(msg.Content)
	if msg.Sender == "" || msg.Content == "" {
		return ChatMessage{}, false
	}

	if t.isDuplicateLocked(msg, now) {
		return ChatMessage{}, false
	}

	t.seq++
	msg.ID = fmt.Sprintf("chat_%d_%d", now.UnixMilli(), t.seq)
	msg.TimestampMs = now.UnixMilli()
	return msg, true
}

func (t *ChatTracker) isSelfMessageLocked(senderID int64, senderNick string) bool {
	if senderID > 0 && t.selfRoleID > 0 && senderID == t.selfRoleID {
		return true
	}
	if t.selfNick != "" && strings.EqualFold(strings.TrimSpace(senderNick), t.selfNick) {
		return true
	}
	return false
}

func (t *ChatTracker) isDuplicateLocked(msg ChatMessage, now time.Time) bool {
	for k, ts := range t.recentDedup {
		if now.Sub(ts) > 2*time.Second {
			delete(t.recentDedup, k)
		}
	}
	key := strings.ToLower(msg.Sender) + "\x00" + msg.Content
	if prev, ok := t.recentDedup[key]; ok && now.Sub(prev) <= 1500*time.Millisecond {
		return true
	}
	t.recentDedup[key] = now
	return false
}

func (t *ChatTracker) logUnmatchedLocked(code uint16, raw []byte, now time.Time) {
	if now.Sub(t.lastDiagLog) < 5*time.Second {
		return
	}
	t.lastDiagLog = now
	log.Printf("[chat] unmatched S->C code=%d len=%d", code, len(raw))
}

// parseChatPersonalLocked decodes S->C CHAT_PERSONAL (code=37).
// Supports standard Classic 3.x/3.6/4.x layouts:
//   A) int32(senderOrZoneID) + utf(nickA) + utf(nickB) + utf(msg) [+ bool(isAutoReply)]
//   B) int32(zoneID) + int32(senderID) + utf(nickA) + utf(nickB) + utf(msg) [+ bool(isAutoReply)]
//   C) utf(nickA) + utf(nickB) + utf(msg) [+ bool(isAutoReply)]
// Uses selfNick/selfRoleID to unambiguously identify sender vs receiver across server variants.
func (t *ChatTracker) parseChatPersonalLocked(clientID uint32, raw []byte, now time.Time) (ChatMessage, bool) {
	type probeResult struct {
		senderID int64
		s1, s2   string
		body     string
		ok       bool
	}
	tryLayout := func(leadInts int) probeResult {
		r := newPktReader(raw)
		var lead1, lead2 int32
		if leadInts >= 1 {
			lead1 = r.int32()
		}
		if leadInts >= 2 {
			lead2 = r.int32()
		}
		s1 := r.utf()
		s2 := r.utf()
		body := r.utf()
		if r.err != nil {
			return probeResult{}
		}
		rem := len(raw) - r.off
		// Allow optional isAutoReply bool (1B) or small trailing metadata (<= 8B)
		if rem < 0 || rem > 8 {
			return probeResult{}
		}
		if rem >= 1 && raw[r.off] > 1 {
			// If first trailing byte isn't a boolean (0/1), treat as weaker/mismatched only if rem==1
			if rem == 1 {
				return probeResult{}
			}
		}
		if !looksPlausibleNick(s1) || !looksPlausibleNick(s2) || strings.TrimSpace(body) == "" {
			return probeResult{}
		}
		var sid int64
		if leadInts == 2 && lead2 > 0 {
			sid = int64(lead2)
		} else if leadInts == 1 && lead1 > 1000 && clientID == 0 {
			sid = int64(lead1)
		}
		return probeResult{senderID: sid, s1: s1, s2: s2, body: body, ok: true}
	}

	var res probeResult
	for _, ints := range []int{1, 2, 0} {
		if p := tryLayout(ints); p.ok {
			res = p
			break
		}
	}
	if !res.ok {
		t.logUnmatchedLocked(ddtCodeChatPersonal, raw, now)
		return ChatMessage{}, false
	}

	// Self-sent echo check via header clientID when selfRoleID is known
	if t.selfRoleID > 0 && clientID > 0 && int64(clientID) == t.selfRoleID {
		return ChatMessage{}, false
	}

	sender := resolvePrivateSender(res.s1, res.s2, t.selfNick)
	if sender == "" {
		return ChatMessage{}, false
	}
	senderID := res.senderID
	if senderID == 0 && clientID > 0 {
		senderID = int64(clientID)
	}
	return ChatMessage{
		Channel:  ChatChannelPrivate,
		SenderID: senderID,
		Sender:   sender,
		Content:  res.body,
	}, true
}

// resolvePrivateSender distinguishes sender vs receiver between the two nickname strings in CHAT_PERSONAL.
func resolvePrivateSender(s1, s2, selfNick string) string {
	s1 = strings.TrimSpace(s1)
	s2 = strings.TrimSpace(s2)
	selfNick = strings.TrimSpace(selfNick)
	if selfNick != "" {
		eq1 := strings.EqualFold(s1, selfNick)
		eq2 := strings.EqualFold(s2, selfNick)
		if eq1 && eq2 {
			return "" // self-to-self echo
		}
		if eq1 && !eq2 {
			return s2
		}
		if eq2 && !eq1 {
			return s1
		}
	}
	// Classic 3.6 server typically writes (receiverNick, senderNick) or (senderNick, receiverNick);
	// when selfNick isn't available yet, prefer s2 if non-empty (standard Road7 S->C writes receiver then sender).
	if s2 != "" {
		return s2
	}
	return s1
}

// parseIMPacketLocked decodes S->C IM_CMD (code=160) sub=51 (ONE_ON_ONE_TALK — friend chat window).
// Supports:
//   A) byte(51) + int32(senderID) + utf(senderNick) + utf(msg) [+ bool(isAutoReply)]
//   B) byte(51) + int32(senderID) + int32(targetID) + utf(senderNick) + utf(msg) [+ bool(isAutoReply)]
//   C) byte(51) + int32(zoneID) + int32(senderID) + utf(senderNick) + utf(msg) [+ bool(isAutoReply)]
func (t *ChatTracker) parseIMPacketLocked(clientID uint32, raw []byte, now time.Time) (ChatMessage, bool) {
	if len(raw) < 2 || raw[0] != imSubOneOnOneTalk {
		return ChatMessage{}, false
	}
	subBody := raw[1:]

	tryIM := func(leadInts int) (int64, string, string, bool) {
		r := newPktReader(subBody)
		var v1, v2 int32
		if leadInts >= 1 {
			v1 = r.int32()
		}
		if leadInts >= 2 {
			v2 = r.int32()
		}
		nick := r.utf()
		body := r.utf()
		if r.err != nil {
			return 0, "", "", false
		}
		rem := len(subBody) - r.off
		if rem < 0 || rem > 12 {
			return 0, "", "", false
		}
		if !looksPlausibleNick(nick) || strings.TrimSpace(body) == "" {
			return 0, "", "", false
		}
		sid := int64(v1)
		if leadInts == 2 {
			// If v1 matches selfRoleID, v2 is likely counterpart; otherwise if v1 is small zoneID, v2 is senderID.
			if t.selfRoleID > 0 && int64(v1) == t.selfRoleID {
				return int64(v1), nick, body, true
			}
			if v1 > 0 && v1 < 1000 && v2 > 1000 {
				sid = int64(v2)
			}
		}
		return sid, nick, body, true
	}

	for _, ints := range []int{1, 2} {
		if sid, nick, body, ok := tryIM(ints); ok {
			if sid == 0 && clientID > 0 {
				sid = int64(clientID)
			}
			return ChatMessage{
				Channel:  ChatChannelFriend,
				SenderID: sid,
				Sender:   nick,
				Content:  body,
			}, true
		}
	}

	t.logUnmatchedLocked(ddtCodeIM, raw, now)
	return ChatMessage{}, false
}

// parseSceneChatLocked decodes S->C SCENE_CHAT (code=19).
// Supports:
//   A) int32(zoneID) + byte(channel) + bool(team/flag) + utf(sender) + utf(msg)
//   B) byte(channel) + bool(team/flag) + utf(sender) + utf(msg)
//   C) byte(channel) + utf(sender) + utf(msg)
// Only surfaces private(2), guild(3), team(4), and in-room current(5); suppresses bugles & system broadcasts.
func (t *ChatTracker) parseSceneChatLocked(clientID uint32, raw []byte, inRoom bool, now time.Time) (ChatMessage, bool) {
	tryScene := func(hasZone bool, hasFlag bool) (byte, string, string, bool) {
		r := newPktReader(raw)
		if hasZone {
			_ = r.int32()
		}
		ch := r.byte()
		if hasFlag {
			_ = r.bool()
		}
		sender := r.utf()
		body := r.utf()
		if r.err != nil {
			return 0, "", "", false
		}
		rem := len(raw) - r.off
		if rem < 0 || rem > 24 {
			return 0, "", "", false
		}
		if !looksPlausibleNick(sender) || strings.TrimSpace(body) == "" {
			return 0, "", "", false
		}
		return ch, sender, body, true
	}

	var ch byte
	var sender, body string
	var matched bool
	layouts := [][2]bool{
		{true, true},
		{false, true},
		{true, false},
		{false, false},
	}
	for _, l := range layouts {
		if c, s, b, ok := tryScene(l[0], l[1]); ok {
			ch, sender, body, matched = c, s, b, true
			break
		}
	}
	if !matched {
		return ChatMessage{}, false
	}

	var normCh string
	switch ch {
	case sceneChatChPrivate:
		normCh = ChatChannelPrivate
	case sceneChatChConsortia:
		normCh = ChatChannelGuild
	case sceneChatChTeam:
		normCh = ChatChannelRoom
	case sceneChatChCurrent:
		if !inRoom {
			// Suppress noisy main-hall global chat broadcasts.
			return ChatMessage{}, false
		}
		normCh = ChatChannelRoom
	default:
		// Ignore big/small bugles (0,1), system notices (6,7,8), church/cross announcements, etc.
		return ChatMessage{}, false
	}

	return ChatMessage{
		Channel:  normCh,
		SenderID: int64(clientID),
		Sender:   sender,
		Content:  body,
	}, true
}

func looksPlausibleNick(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	runes := []rune(s)
	if len(runes) > 36 {
		return false
	}
	for _, r := range runes {
		if r < 0x20 || r == 0x7F {
			return false
		}
	}
	return true
}

func sanitizeChatSender(s string) string {
	s = strings.TrimSpace(reChatHTMLTag.ReplaceAllString(s, ""))
	var b strings.Builder
	for _, r := range s {
		if !unicode.IsControl(r) {
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	runes := []rune(out)
	if len(runes) > 24 {
		out = string(runes[:24])
	}
	return out
}

func sanitizeChatContent(s string) string {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return ""
	}
	hadTag := strings.Contains(raw, "<") && strings.Contains(raw, ">")
	cleaned := reChatHTMLTag.ReplaceAllString(raw, " ")
	var b strings.Builder
	prevSpace := false
	for _, r := range cleaned {
		if unicode.IsControl(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		if unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		prevSpace = false
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		if hadTag || reChatFaceMarker.MatchString(raw) {
			return "[表情/富文本消息]"
		}
		return ""
	}
	runes := []rune(out)
	if len(runes) > 200 {
		out = string(runes[:200]) + "…"
	}
	return out
}
