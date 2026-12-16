package protocol

import (
	"testing"
	"time"
)

func TestMailTrackerRefreshWithSameCounts(t *testing.T) {
	tr := NewMailTracker()
	ev := StreamEvent{Type: EventHTTPData, Timestamp: time.Now(), Payload: &XMLRecordResult{Endpoint: "LoadUserMail.ashx"}}
	tr.HandleEvent(ev)
	ev.Timestamp = ev.Timestamp.Add(time.Minute)
	if st, changed := tr.HandleEvent(ev); !changed || !st.CapturedAt.Equal(ev.Timestamp) {
		t.Fatal("a fresh mailbox snapshot must reach the shell even if counts are unchanged")
	}
}

func TestMailTrackerLoadUserMailNotifyAndRoleSwitch(t *testing.T) {
	tr := NewMailTracker()
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

	// Unrelated mail endpoint (e.g. DeleteMail.ashx) must be ignored.
	if _, changed := tr.HandleEvent(StreamEvent{
		Type:      EventHTTPData,
		Timestamp: t0,
		Payload: &XMLRecordResult{
			Endpoint: "DeleteMail.ashx",
			Items:    []map[string]string{},
		},
	}); changed {
		t.Fatal("DeleteMail.ashx should not update mail summary")
	}

	// Failed LoadUserMail response must be ignored.
	if _, changed := tr.HandleEvent(StreamEvent{
		Type:      EventHTTPData,
		Timestamp: t0,
		Payload: &XMLRecordResult{
			Endpoint:  "LoadUserMail.ashx",
			RootAttrs: map[string]string{"value": "false"},
		},
	}); changed {
		t.Fatal("failed LoadUserMail.ashx should be ignored")
	}

	// Initial LoadUserMail.ashx populates counts cleanly.
	st, changed := tr.HandleEvent(StreamEvent{
		Type:      EventHTTPData,
		Timestamp: t0,
		Payload: &XMLRecordResult{
			Endpoint:  "LoadUserMail.ashx?page=1",
			RootAttrs: map[string]string{"value": "true"},
			Items: []map[string]string{
				{"ID": "1", "Title": "Secret", "Sender": "GM", "IsRead": "false", "Annex1": "11025"},
				{"ID": "2", "Title": "GoldMail", "Sender": "Friend", "IsRead": "true", "Gold": "500"},
				{"ID": "3", "Title": "Notice", "Sender": "System", "IsRead": "1", "Annex1": "0"},
			},
		},
	})
	if !changed || !st.HasData || st.Total != 3 || st.Unread != 1 || st.WithAttachments != 2 || st.HasNewNotify {
		t.Fatalf("unexpected mail summary: %+v changed=%v", st, changed)
	}

	// S->C mail notify sets HasNewNotify=true once.
	st, changed = tr.HandleEvent(StreamEvent{
		Type: EventTCPPacket,
		Payload: TCPPacket{
			Direction:  "S->C",
			Code:       ddtCodeMailNotify,
			PayloadB64: "AQ==",
		},
	})
	if !changed || !st.HasNewNotify {
		t.Fatalf("expected has_new_notify=true, got %+v changed=%v", st, changed)
	}
	if _, changed2 := tr.HandleEvent(StreamEvent{
		Type: EventTCPPacket,
		Payload: TCPPacket{
			Direction:  "S->C",
			Code:       ddtCodeMailNotify,
			PayloadB64: "AQ==",
		},
	}); changed2 {
		t.Fatal("duplicate mail notify should not emit change")
	}

	// Switching role clears stale mailbox state.
	tr.HandleEvent(StreamEvent{Type: EventPlayerProfile, Payload: &PlayerProfile{ID: "1001"}})
	st, changed = tr.HandleEvent(StreamEvent{Type: EventPlayerProfile, Payload: &PlayerProfile{ID: "2002"}})
	if !changed || st.HasData || st.Total != 0 || st.HasNewNotify {
		t.Fatalf("expected mail reset on role switch, got %+v changed=%v", st, changed)
	}
}
