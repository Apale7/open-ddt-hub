//go:build windows

package shell

import (
	"path/filepath"
	"testing"
	"time"

	"ddt-hub/internal/account"
	"ddt-hub/internal/protocol"
	"ddt-hub/internal/worker"
)

func TestChatAlertLifecycleAndCustomCSSValidation(t *testing.T) {
	st, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(st)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	if !st.Preferences().ChatAlertEnabled {
		t.Fatalf("expected chat_alert_enabled default true")
	}

	// Inject two mock running sessions (s1 active, s2 background)
	mgr.mu.Lock()
	mgr.sessions = []*managedSession{
		{view: SessionView{ID: "s1", AccountID: "a1", Username: "u1", Remark: "大号", Stage: "online", Active: true}},
		{view: SessionView{ID: "s2", AccountID: "a2", Username: "u2", Remark: "老板号", ServerShort: "经4", Stage: "online"}},
	}
	mgr.activeSessionID = "s1"
	mgr.mu.Unlock()

	nowMs := time.Now().UnixMilli()
	// 1. Background private message -> creates unread red dot + open bubble
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID: "s2",
		AccountID: "a2",
		Chat: &protocol.ChatMessage{
			ID:          "m1",
			Channel:     protocol.ChatChannelPrivate,
			Sender:      "老板小号",
			Content:     "先打英雄龙巢",
			TimestampMs: nowMs,
		},
	})

	snap := mgr.ChatBubbleState("left")
	if len(snap.Items) != 1 || snap.Items[0].SessionID != "s2" || snap.Items[0].UnreadCount != 1 {
		t.Fatalf("expected 1 open bubble for s2, got %+v", snap.Items)
	}
	if snap.Direction != "left" || snap.WidthDIP != 236 {
		t.Fatalf("unexpected bubble snapshot config: dir=%s width=%d", snap.Direction, snap.WidthDIP)
	}

	// 2. Guild chat should be ignored while chat_alert_include_guild is false
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID: "s2",
		AccountID: "a2",
		Chat: &protocol.ChatMessage{
			ID:          "m2",
			Channel:     protocol.ChatChannelGuild,
			Sender:      "副会长",
			Content:     "公会战集合",
			TimestampMs: nowMs + 100,
		},
	})
	if got := mgr.ChatBubbleState("right").Items[0].UnreadCount; got != 1 {
		t.Fatalf("expected guild message ignored by default, got unread=%d", got)
	}

	// 3. Active foreground session private message should NOT spam bubble
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID: "s1",
		AccountID: "a1",
		Chat: &protocol.ChatMessage{
			ID:          "m3",
			Channel:     protocol.ChatChannelPrivate,
			Sender:      "路人",
			Content:     "你在前台看得到",
			TimestampMs: nowMs + 200,
		},
	})
	if got := len(mgr.ChatBubbleState("right").Items); got != 1 {
		t.Fatalf("expected active session s1 chat not to spawn bubble, got %d items", got)
	}

	// 4. Dismiss bubble keeps red dot on s2, and hovering s2 peeks the bubble again!
	mgr.DismissChatBubble("s2")
	if got := len(mgr.ChatBubbleState("right").Items); got != 0 {
		t.Fatalf("expected dismissed bubble hidden, got %d", got)
	}
	appSt := mgr.StateLite()
	if appSt.Sessions[1].UnreadChatCount != 1 {
		t.Fatalf("expected red dot unread count preserved after dismiss, got %d", appSt.Sessions[1].UnreadChatCount)
	}
	mgr.SetChatHover("s2", false)
	peekSnap := mgr.ChatBubbleState("right")
	if len(peekSnap.Items) != 1 || !peekSnap.Items[0].IsHoverPeek {
		t.Fatalf("expected hover peek bubble for s2, got %+v", peekSnap.Items)
	}

	// 5. Activating s2 clears both unread red dot and bubble
	if err := mgr.ActivateSession("s2"); err != nil {
		t.Fatalf("ActivateSession(s2): %v", err)
	}
	if got := len(mgr.ChatBubbleState("right").Items); got != 0 {
		t.Fatalf("expected bubble cleared after activating s2, got %d", got)
	}
	if appSt2 := mgr.StateLite(); appSt2.Sessions[1].UnreadChatCount != 0 {
		t.Fatalf("expected unread count cleared on activate, got %d", appSt2.Sessions[1].UnreadChatCount)
	}

	// 6. Custom bubble CSS validation blocks unsafe @import / remote url and accepts clean AI CSS
	if _, err := mgr.SetChatAlertCustomCSS(`@import url("https://evil.example/a.css");`); err == nil {
		t.Fatalf("expected unsafe @import CSS to be rejected")
	}
	validAI := "```css\n/* @name 赛博气泡 */\n[data-ddt-part=\"chat-bubble\"] { --ddt-bubble-border: #22d3ee; }\n```"
	prefs, err := mgr.SetChatAlertCustomCSS(validAI)
	if err != nil {
		t.Fatalf("expected valid AI CSS accepted, got err: %v", err)
	}
	if prefs.ChatAlertCustomCSS == "" {
		t.Fatalf("expected extracted custom CSS persisted")
	}
}
