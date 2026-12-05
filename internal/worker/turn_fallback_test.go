package worker

import (
	"testing"
	"time"
)

func TestIsTurnAlertTitleAndParseFlashCall(t *testing.T) {
	positives := []string{
		"轮到你出手了",
		"到你出手了",
		"你出手了",
		"出手了",
		"手了",
		"了",
		"出手啦",
	}
	for _, s := range positives {
		if !IsTurnAlertTitle(s) {
			t.Errorf("expected IsTurnAlertTitle(%q) = true", s)
		}
	}
	negatives := []string{
		"",
		"弹弹堂经典版",
		"第七大道弹弹堂 - 经典4区",
		"腾讯游戏大厅 - 弹弹堂经典版",
		"副本房间等待开始了啊啊啊", // >6 runes without keyword
	}
	for _, s := range negatives {
		if IsTurnAlertTitle(s) {
			t.Errorf("expected IsTurnAlertTitle(%q) = false", s)
		}
	}

	cases := []struct {
		xml       string
		wantTitle string
		wantOK    bool
	}{
		{
			xml:       `<invoke name="setTitle" returntype="xml"><arguments><string>轮到你出手了</string></arguments></invoke>`,
			wantTitle: "轮到你出手了",
			wantOK:    true,
		},
		{
			xml:       `<invoke name="eval" returntype="xml"><arguments><string>document.title="手了"</string></arguments></invoke>`,
			wantTitle: "手了",
			wantOK:    true,
		},
		{
			xml:       `<invoke name="function(){document.title='弹弹堂经典版';}" returntype="xml"><arguments></arguments></invoke>`,
			wantTitle: "弹弹堂经典版",
			wantOK:    true,
		},
		{
			xml:       `<invoke name="getServerTime" returntype="xml"><arguments><string>123</string></arguments></invoke>`,
			wantTitle: "",
			wantOK:    false,
		},
	}
	for _, tc := range cases {
		gotTitle, gotOK := parseFlashCallTitle(tc.xml)
		if gotOK != tc.wantOK || gotTitle != tc.wantTitle {
			t.Errorf("parseFlashCallTitle(%q) = (%q, %v), want (%q, %v)", tc.xml, gotTitle, gotOK, tc.wantTitle, tc.wantOK)
		}
	}
}

func TestFlashCallTurnFallbackStateMachine(t *testing.T) {
	fb := newFlashCallTurnFallback()
	now := time.Unix(1700000000, 0)
	turnXML := `<invoke name="setTitle"><arguments><string>轮到你出手了</string></arguments></invoke>`
	scrollXML := `<invoke name="setTitle"><arguments><string>手了</string></arguments></invoke>`
	normalXML := `<invoke name="setTitle"><arguments><string>弹弹堂经典版</string></arguments></invoke>`

	// 1. Before TCP key recovery -> fallback is active and latches on first turn frame
	emit, att, cd, deadline := fb.HandleFlashCall(turnXML, now)
	if !emit || att != "my_turn" || cd != fallbackTurnDurationSec || deadline != now.Add(fallbackTurnDurationSec*time.Second).UnixMilli() {
		t.Fatalf("expected fallback my_turn emit when TCP key not recovered, got emit=%v att=%q cd=%d", emit, att, cd)
	}
	// Subsequent scrolling frame within same turn must be suppressed by latch
	if emit2, _, _, _ := fb.HandleFlashCall(scrollXML, now.Add(time.Second)); emit2 {
		t.Fatalf("expected latched scrolling frame to be suppressed")
	}
	// Restoring normal title re-arms and emits explicit clear
	emitClr, attClr, _, _ := fb.HandleFlashCall(normalXML, now.Add(2*time.Second))
	if !emitClr || attClr != "" {
		t.Fatalf("expected explicit clear on normal title restore, got emit=%v att=%q", emitClr, attClr)
	}

	// 2. Once TCP key is recovered & packets are healthy -> fallback MUST stay silent!
	fb.SetTCPKeyRecovered()
	fb.ObserveTCPPacket(true)
	if emit3, _, _, _ := fb.HandleFlashCall(turnXML, now.Add(5*time.Second)); emit3 {
		t.Fatalf("expected fallback to stay completely silent while TCP key & checksums are healthy")
	}
	_, _, _, _ = fb.HandleFlashCall(normalXML, now.Add(6*time.Second))

	// 3. If TCP packet decoding degrades (checksum failure) -> fallback activates automatically
	fb.ObserveTCPPacket(false)
	emitDeg, attDeg, _, _ := fb.HandleFlashCall(turnXML, now.Add(7*time.Second))
	if !emitDeg || attDeg != "my_turn" {
		t.Fatalf("expected fallback to activate on TCP checksum degradation, got emit=%v att=%q", emitDeg, attDeg)
	}

	// 4. Healthy TCP packet restores primary TCP mode -> next turn stays silent
	_, _, _, _ = fb.HandleFlashCall(normalXML, now.Add(8*time.Second))
	fb.ObserveTCPPacket(true)
	if emitRec, _, _, _ := fb.HandleFlashCall(turnXML, now.Add(9*time.Second)); emitRec {
		t.Fatalf("expected fallback to yield back to TCP once healthy packets resume")
	}
}
