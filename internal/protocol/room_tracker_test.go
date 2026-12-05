package protocol

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testPktBuf struct {
	bytes.Buffer
}

func (w *testPktBuf) byte(v byte) { _ = w.WriteByte(v) }
func (w *testPktBuf) bool(v bool) {
	if v {
		w.byte(1)
	} else {
		w.byte(0)
	}
}
func (w *testPktBuf) uint16(v uint16) { _ = binary.Write(&w.Buffer, binary.BigEndian, v) }
func (w *testPktBuf) int32(v int32)   { _ = binary.Write(&w.Buffer, binary.BigEndian, v) }
func (w *testPktBuf) utf(s string) {
	_ = binary.Write(&w.Buffer, binary.BigEndian, uint16(len(s)))
	_, _ = w.WriteString(s)
}

func TestRoomTrackerCreateJoinSetupAndExit(t *testing.T) {
	rt := NewRoomTracker()
	now := time.Now()

	// 1. Connect to channel 2 & capture RoleID=42680
	st, changed := rt.HandleEvent(StreamEvent{
		Type:      EventTCPConnected,
		Timestamp: now,
		Payload:   map[string]string{"channel": "第二频道"},
	})
	if !changed || st.ChannelNo != 2 || st.InRoom {
		t.Fatalf("unexpected initial channel state: %+v", st)
	}

	rt.HandleEvent(StreamEvent{
		Type:      EventPlayerProfile,
		Timestamp: now,
		Payload:   &PlayerProfile{ID: "42680", NickName: "测试射手"},
	})

	// 2. Player creates a passworded room ("888") via C->S code=94 sub=0
	var csCreate testPktBuf
	csCreate.int32(0) // GAME_ROOM_CREATE
	csCreate.byte(4)  // dungeon
	csCreate.byte(1)
	csCreate.utf("快上车")
	csCreate.utf("888")
	rt.HandleEvent(StreamEvent{
		Type:      EventTCPPacket,
		Timestamp: now,
		Payload: TCPPacket{
			Direction:  "C->S",
			Code:       94,
			PayloadB64: base64.StdEncoding.EncodeToString(csCreate.Bytes()),
		},
	})

	// Server pushes S->C code=94 sub=0 (roomNo=28, hasPwd=true, mapID=10000 unselected)
	var scCreate testPktBuf
	scCreate.byte(0)
	scCreate.int32(28)
	scCreate.byte(4)
	scCreate.byte(0)
	scCreate.byte(1)
	scCreate.byte(4)
	scCreate.byte(0)
	scCreate.byte(4)
	scCreate.bool(true) // hasPwd
	scCreate.int32(10000)
	scCreate.bool(false)
	scCreate.utf("快上车")
	scCreate.byte(0)
	scCreate.int32(0)
	scCreate.bool(false)
	scCreate.bool(false)
	scCreate.bool(false)
	scCreate.utf("")

	st, changed = rt.HandleEvent(StreamEvent{
		Type:      EventTCPPacket,
		Timestamp: now.Add(50 * time.Millisecond),
		Payload: TCPPacket{
			Direction:  "S->C",
			Code:       94,
			ClientID:   42680,
			PayloadB64: base64.StdEncoding.EncodeToString(scCreate.Bytes()),
		},
	})
	if !changed || !st.InRoom || st.RoomNo != 28 || st.RoomName != "快上车" {
		t.Fatalf("expected created room 28, got %+v", st)
	}

	// 3. Room owner changes dungeon to 邪神部落(3) 英雄(3) via S->C sub=2 (password wire field is skipped)
	var scSetup testPktBuf
	scSetup.byte(2)
	scSetup.bool(false) // openBoss
	scSetup.int32(0)
	scSetup.int32(3) // 邪神部落
	scSetup.byte(4)
	scSetup.utf("999")
	scSetup.utf("快上车")
	scSetup.byte(1)
	scSetup.byte(3) // 英雄
	scSetup.int32(0)
	scSetup.bool(false)

	st, changed = rt.HandleEvent(StreamEvent{
		Type:      EventTCPPacket,
		Timestamp: now.Add(200 * time.Millisecond),
		Payload: TCPPacket{
			Direction:  "S->C",
			Code:       94,
			ClientID:   42680,
			PayloadB64: base64.StdEncoding.EncodeToString(scSetup.Bytes()),
		},
	})
	if !changed || st.DungeonName != "邪神部落" || st.Difficulty != "英雄" {
		t.Fatalf("expected setup change to update dungeon/difficulty, got %+v", st)
	}

	// 4. Self exits room via S->C sub=5 -> collapses back to channel-only idle state
	var scExit testPktBuf
	scExit.byte(5)
	scExit.int32(42680)
	st, changed = rt.HandleEvent(StreamEvent{
		Type:      EventTCPPacket,
		Timestamp: now.Add(400 * time.Millisecond),
		Payload: TCPPacket{
			Direction:  "S->C",
			Code:       94,
			ClientID:   42680,
			PayloadB64: base64.StdEncoding.EncodeToString(scExit.Bytes()),
		},
	})
	if !changed || st.InRoom || st.RoomNo != 0 || st.ChannelNo != 2 {
		t.Fatalf("expected exit to clear room while preserving channel 2, got %+v", st)
	}

	// 5. Verify 4th channel mapping
	if VisibleChannelNo("第四频道") != 4 {
		t.Fatalf("expected 第四频道 -> 4, got %d", VisibleChannelNo("第四频道"))
	}
}

func TestRoomTrackerBattleLifecycle(t *testing.T) {
	rt := NewRoomTracker()
	now := time.Now()

	rt.HandleEvent(StreamEvent{
		Type:      EventTCPConnected,
		Timestamp: now,
		Payload:   map[string]string{"channel": "第一频道"},
	})
	rt.HandleEvent(StreamEvent{
		Type:      EventPlayerProfile,
		Timestamp: now,
		Payload:   &PlayerProfile{ID: "10086", NickName: "炮手"},
	})

	sendPkt := func(offset time.Duration, dir string, code uint16, payload []byte) (RoomState, bool) {
		return rt.HandleEvent(StreamEvent{
			Type:      EventTCPPacket,
			Timestamp: now.Add(offset),
			Payload: TCPPacket{
				Direction:  dir,
				Code:       code,
				ClientID:   10086,
				PayloadB64: base64.StdEncoding.EncodeToString(payload),
			},
		})
	}

	// 1. Pre-battle loading (gameCreate=101, gameLoad=103) MUST keep InBattle=false (no angle/power bar yet)
	var scLoad testPktBuf
	scLoad.byte(103)
	scLoad.int32(100)
	st, _ := sendPkt(100*time.Millisecond, "S->C", 91, scLoad.Bytes())
	if st.InBattle {
		t.Fatalf("expected InBattle=false during gameLoad screen, got %+v", st)
	}

	// 2. Stage 1 gameStart (code=91, sub=99, playerCount=2) -> InBattle=true
	var scStart testPktBuf
	scStart.byte(99)
	scStart.int32(2)
	st, changed := sendPkt(300*time.Millisecond, "S->C", 91, scStart.Bytes())
	if !changed || !st.InBattle {
		t.Fatalf("expected gameStart (playerCount=2) to set InBattle=true, got %+v", st)
	}

	// 3. Stage 1 missionOver (code=91, sub=112) -> InBattle=false immediately
	var scMissionOver testPktBuf
	scMissionOver.byte(112)
	scMissionOver.int32(0)
	st, changed = sendPkt(5*time.Second, "S->C", 91, scMissionOver.Bytes())
	if !changed || st.InBattle {
		t.Fatalf("expected missionOver to set InBattle=false, got %+v", st)
	}

	// 4. Trailing C->S direction keystroke 100ms after missionOver MUST NOT re-enable InBattle
	var csDir testPktBuf
	csDir.byte(7)
	csDir.int32(1)
	st, _ = sendPkt(5100*time.Millisecond, "C->S", 91, csDir.Bytes())
	if st.InBattle {
		t.Fatalf("expected trailing C->S packet within 2s cooldown not to re-open InBattle, got %+v", st)
	}

	// 5. Stage 2 gameStart (code=91, sub=99, playerCount=2) -> InBattle=true again
	st, changed = sendPkt(12*time.Second, "S->C", 91, scStart.Bytes())
	if !changed || !st.InBattle {
		t.Fatalf("expected Stage 2 gameStart to set InBattle=true, got %+v", st)
	}

	// 6. Player clicks mid-battle Exit (C->S code=94, sub=5) -> InBattle=false immediately
	var csExit testPktBuf
	csExit.int32(5)
	st, changed = sendPkt(15*time.Second, "C->S", 94, csExit.Bytes())
	if !changed || st.InBattle {
		t.Fatalf("expected C->S sendGamePlayerExit to clear InBattle immediately, got %+v", st)
	}

	// 7. Self-healing mid-battle fallback when player charges spacebar (C->S code=91, sub=96) >2s later
	var csShootTag testPktBuf
	csShootTag.byte(96)
	csShootTag.bool(true)
	csShootTag.byte(1)
	st, changed = sendPkt(20*time.Second, "C->S", 91, csShootTag.Bytes())
	if !changed || !st.InBattle {
		t.Fatalf("expected mid-battle C->S sendShootTag fallback to set InBattle=true, got %+v", st)
	}

	// 8. PVP gameOver (S->C code=91, sub=100) -> InBattle=false
	var scGameOver testPktBuf
	scGameOver.byte(100)
	scGameOver.int32(0)
	st, changed = sendPkt(25*time.Second, "S->C", 91, scGameOver.Bytes())
	if !changed || st.InBattle {
		t.Fatalf("expected gameOver to clear InBattle, got %+v", st)
	}
}

type testTurnPlayer struct {
	livingID int32
	alive    bool
}

func buildTestTurnPacket(turnWait int32, boxCount int, players []testTurnPlayer, turnIdx int32) []byte {
	var b testPktBuf
	b.byte(6)     // sub=6 TURN
	b.bool(true)  // windPositive
	b.byte(6)     // windPic[0]
	b.byte(2)     // windPic[1]
	b.byte(1)     // windPic[2]
	b.bool(false) // isHideWind
	b.int32(turnWait)
	b.int32(int32(boxCount))
	for i := 0; i < boxCount; i++ {
		b.int32(int32(20 + i))
		b.int32(500)
		b.int32(400)
		b.int32(1)
	}
	b.int32(int32(len(players)))
	for _, p := range players {
		b.int32(p.livingID)
		b.bool(p.alive)
		for z := 0; z < 37; z++ {
			b.byte(0)
		}
	}
	b.int32(turnIdx)
	b.byte(0)
	return b.Bytes()
}

func buildTestMoveCS(turnIdx uint16, alive bool) []byte {
	var b testPktBuf
	b.byte(9)
	b.byte(0)
	b.int32(680)
	b.int32(504)
	b.byte(1)
	b.bool(alive)
	b.uint16(turnIdx)
	return b.Bytes()
}

func TestRoomTrackerTurnAlertLifecycle(t *testing.T) {
	rt := NewRoomTracker()
	base := time.Date(2026, 12, 4, 13, 30, 0, 0, time.UTC)

	rt.HandleEvent(StreamEvent{Type: EventTCPConnected, Timestamp: base, Payload: map[string]string{"channel": "第一频道"}})
	rt.HandleEvent(StreamEvent{Type: EventPlayerProfile, Timestamp: base, Payload: &PlayerProfile{ID: "42680", NickName: "测试号"}})

	send := func(off time.Duration, dir string, code uint16, cid, ext1 uint32, payload []byte) (RoomState, bool) {
		return rt.HandleEvent(StreamEvent{
			Type:      EventTCPPacket,
			Timestamp: base.Add(off),
			Payload: TCPPacket{
				Direction:  dir,
				Code:       code,
				ClientID:   cid,
				Extend1:    ext1,
				PayloadB64: base64.StdEncoding.EncodeToString(payload),
			},
		})
	}

	// 1. Single-player GAME_CREATE(101) + GAME_START(99) -> locks selfLivingID=0 immediately
	var scCreate testPktBuf
	scCreate.byte(101)
	scCreate.int32(4) // roomType
	scCreate.int32(7) // gameType
	scCreate.int32(3) // timeType=3 (10s)
	scCreate.int32(1) // playerCount=1
	scCreate.int32(1005982)
	scCreate.utf("第七大道经典4区")
	scCreate.int32(42680)
	send(1*time.Second, "S->C", 91, 0, 0, scCreate.Bytes())

	var scStart testPktBuf
	scStart.byte(99)
	scStart.int32(1)
	scStart.int32(0) // livingID=0
	st, _ := send(2*time.Second, "S->C", 91, 0, 0, scStart.Bytes())
	if !st.InBattle || st.MyTurn {
		t.Fatalf("expected InBattle=true, MyTurn=false at gameStart, got %+v", st)
	}

	// 2. Monster turn (ext1=1) -> must NOT alert
	st, _ = send(5*time.Second, "S->C", 91, 0, 1, buildTestTurnPacket(11, 0, []testTurnPlayer{{0, true}}, 1))
	if st.MyTurn {
		t.Fatalf("monster turn must not trigger MyTurn, got %+v", st)
	}

	// 3. Player turn (ext1=0, rawTurnWait=11 -> 10s) -> MyTurn=true, deadline = base+10s+10s
	st, changed := send(10*time.Second, "S->C", 91, 0, 0, buildTestTurnPacket(11, 2, []testTurnPlayer{{0, true}}, 2))
	wantDeadline := base.Add(20 * time.Second).UnixMilli()
	if !changed || !st.MyTurn || st.TurnIndex != 2 || st.TurnDuration != 10 || st.TurnDeadlineMs != wantDeadline {
		t.Fatalf("expected MyTurn=true turnIdx=2 dur=10s deadline=%d, got %+v", wantDeadline, st)
	}

	// 4. Charging spacebar (C->S sub=96) and using props (C->S sub=32) MUST NOT clear MyTurn
	send(11*time.Second, "C->S", 91, 0, 0, []byte{32, 1, 0xff, 0xff, 0xff, 0xff, 0, 0, 0x27, 0x11})
	st, _ = send(12*time.Second, "C->S", 91, 0, 0, []byte{96, 1, 0})
	if !st.MyTurn {
		t.Fatalf("shootTag/prop must keep MyTurn active, got %+v", st)
	}

	// 5. Multi-shot (+2): first confirmed S->C sub=2 (ext1=0) immediately clears MyTurn,
	//    and subsequent auto-shots & trailing sub=14 do not re-trigger it.
	st, changed = send(13*time.Second, "S->C", 91, 0, 0, []byte{2, 0, 0, 0, 1})
	if !changed || st.MyTurn || st.TurnDeadlineMs != 0 {
		t.Fatalf("expected S->C FIRE to clear MyTurn immediately, got %+v", st)
	}
	// Trailing C->S move with same turnIdx after firing MUST NOT re-enable MyTurn
	st, _ = send(13100*time.Millisecond, "C->S", 91, 0, 0, buildTestMoveCS(2, true))
	if st.MyTurn {
		t.Fatalf("trailing C->S move after fire must not re-enable MyTurn, got %+v", st)
	}
	st, _ = send(14*time.Second, "S->C", 91, 0, 0, []byte{14, 0, 0, 0, 34})
	if st.MyTurn {
		t.Fatalf("DANDER after fire must keep MyTurn=false, got %+v", st)
	}

	// 6. Player turn + press P skip (C->S sub=12) -> clears immediately
	st, _ = send(20*time.Second, "S->C", 91, 0, 0, buildTestTurnPacket(11, 0, []testTurnPlayer{{0, true}}, 6))
	if !st.MyTurn {
		t.Fatalf("expected MyTurn=true on turn 6, got %+v", st)
	}
	st, changed = send(22*time.Second, "C->S", 91, 0, 0, []byte{12, 0})
	if !changed || st.MyTurn {
		t.Fatalf("expected C->S SKIPNEXT to clear MyTurn immediately, got %+v", st)
	}

	// 7. Frozen turns: server only emits sub=104 (no sub=6 for self), then unfreezes (sub=33) + sub=6
	st, _ = send(26*time.Second, "S->C", 91, 0, 0, []byte{104, 0, 0, 0, 16, 0, 0, 0, 2})
	if st.MyTurn {
		t.Fatalf("frozen skip sub=104 must not trigger MyTurn, got %+v", st)
	}
	st, _ = send(32*time.Second, "S->C", 91, 0, 0, []byte{33, 0})
	if st.MyTurn {
		t.Fatalf("unfreeze sub=33 alone must not trigger MyTurn, got %+v", st)
	}
	st, changed = send(32*time.Second, "S->C", 91, 0, 0, buildTestTurnPacket(11, 0, []testTurnPlayer{{0, true}}, 19))
	if !changed || !st.MyTurn || st.TurnIndex != 19 {
		t.Fatalf("expected MyTurn=true after unfreeze TURN, got %+v", st)
	}

	// 8. Dead/ghost state (isLiving=false in sub=6) must NOT trigger MyTurn
	st, _ = send(40*time.Second, "S->C", 91, 0, 0, buildTestTurnPacket(11, 0, []testTurnPlayer{{0, false}}, 20))
	if st.MyTurn {
		t.Fatalf("ghost/dead player must not trigger MyTurn, got %+v", st)
	}

	// 9. Stage transition missionOver(112) clears MyTurn
	st, _ = send(45*time.Second, "S->C", 91, 0, 0, buildTestTurnPacket(11, 0, []testTurnPlayer{{0, true}}, 21))
	if !st.MyTurn {
		t.Fatalf("expected MyTurn=true on turn 21")
	}
	st, changed = send(46*time.Second, "S->C", 91, 0, 0, []byte{112, 0, 0, 0, 0})
	if !changed || st.InBattle || st.MyTurn {
		t.Fatalf("expected missionOver to clear InBattle and MyTurn, got %+v", st)
	}
}

func TestRoomTrackerMultiplayerSelfLivingAutoDiscovery(t *testing.T) {
	rt := NewRoomTracker()
	base := time.Date(2026, 12, 4, 14, 0, 0, 0, time.UTC)

	rt.HandleEvent(StreamEvent{Type: EventTCPConnected, Timestamp: base, Payload: map[string]string{"channel": "第一频道"}})
	rt.HandleEvent(StreamEvent{Type: EventPlayerProfile, Timestamp: base, Payload: &PlayerProfile{ID: "99999", NickName: "二号位"}})

	send := func(off time.Duration, dir string, ext1 uint32, payload []byte) (RoomState, bool) {
		return rt.HandleEvent(StreamEvent{
			Type:      EventTCPPacket,
			Timestamp: base.Add(off),
			Payload: TCPPacket{
				Direction:  dir,
				Code:       91,
				Extend1:    ext1,
				PayloadB64: base64.StdEncoding.EncodeToString(payload),
			},
		})
	}

	// 2-player GAME_CREATE where player[0] is teammate (uid=11111 != 99999), self is slot 2 (LivingID=2)
	var scCreate testPktBuf
	scCreate.byte(101)
	scCreate.int32(0) // PVP
	scCreate.int32(0)
	scCreate.int32(2) // timeType=2 (7s)
	scCreate.int32(2) // playerCount=2
	scCreate.int32(1005982)
	scCreate.utf("第七大道经典4区")
	scCreate.int32(11111) // teammate first!
	send(1*time.Second, "S->C", 0, scCreate.Bytes())

	var scStart testPktBuf
	scStart.byte(99)
	scStart.int32(2)
	scStart.int32(0) // teammate livingID=0
	send(2*time.Second, "S->C", 0, scStart.Bytes())

	players := []testTurnPlayer{{0, true}, {2, true}}

	// Turn 1 belongs to teammate (ext1=0): selfLivingID unknown -> MUST NOT false-alert on 0!
	st, _ := send(5*time.Second, "S->C", 0, buildTestTurnPacket(8, 0, players, 1))
	if st.MyTurn {
		t.Fatalf("teammate turn (livingID=0) must not false-trigger when selfLivingID is unknown, got %+v", st)
	}

	// Turn 2 belongs to self (ext1=2, rawTurnWait=8 -> 7s): unknown at 0ms, then C->S sub=9 arrives 250ms later
	st, _ = send(15*time.Second, "S->C", 2, buildTestTurnPacket(8, 0, players, 2))
	if st.MyTurn {
		t.Fatalf("expected wait for auto-discovery before C->S sub=9 on first self turn, got %+v", st)
	}
	st, changed := send(15250*time.Millisecond, "C->S", 0, buildTestMoveCS(2, true))
	wantDeadline := base.Add(15*time.Second + 7*time.Second).UnixMilli()
	if !changed || !st.MyTurn || st.TurnDuration != 7 || st.TurnDeadlineMs != wantDeadline {
		t.Fatalf("expected C->S sub=9 to discover selfLivingID=2 and start 7s turn anchored at TURN time, got %+v", st)
	}

	// Finish turn 2 via S->C DANDER (ext1=2)
	st, changed = send(18*time.Second, "S->C", 2, []byte{14, 0, 0, 0, 20})
	if !changed || st.MyTurn {
		t.Fatalf("expected DANDER(ext1=2) to clear MyTurn, got %+v", st)
	}

	// Turn 3 belongs to teammate (ext1=0) -> stays false
	st, _ = send(20*time.Second, "S->C", 0, buildTestTurnPacket(8, 0, players, 3))
	if st.MyTurn {
		t.Fatalf("teammate turn 3 must not alert, got %+v", st)
	}

	// Turn 4 belongs to self (ext1=2) -> now fires IMMEDIATELY at 0ms without waiting for C->S sub=9!
	st, changed = send(30*time.Second, "S->C", 2, buildTestTurnPacket(8, 0, players, 4))
	if !changed || !st.MyTurn || st.TurnIndex != 4 || st.TurnDuration != 7 {
		t.Fatalf("expected instant 0ms MyTurn on subsequent turn after discovery, got %+v", st)
	}
}

func TestRoomTrackerReplayLiveSampleIfPresent(t *testing.T) {
	samplePath := filepath.Join("..", "..", "runtime", "turn_sample.sse.log")
	f, err := os.Open(samplePath)
	if err != nil {
		t.Skipf("live sample %s not present: %v", samplePath, err)
	}
	defer f.Close()

	type rawSSE struct {
		Source    string          `json:"source"`
		Type      string          `json:"type"`
		Endpoint  string          `json:"endpoint"`
		Timestamp time.Time       `json:"timestamp"`
		Payload   json.RawMessage `json:"payload"`
	}

	rt := NewRoomTracker()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var t0 time.Time
	idx := 0
	prevMyTurn := false
	var onTurns []int
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var env rawSSE
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &env); err != nil {
			continue
		}
		idx++
		if t0.IsZero() {
			t0 = env.Timestamp
		}
		ev := StreamEvent{
			Source:    env.Source,
			Type:      env.Type,
			Endpoint:  env.Endpoint,
			Timestamp: env.Timestamp,
		}
		switch env.Type {
		case EventTCPConnected, EventTCPClosed, EventTCPKeyRecovered:
			var m map[string]string
			_ = json.Unmarshal(env.Payload, &m)
			ev.Payload = m
		case EventTCPPacket:
			var pkt TCPPacket
			_ = json.Unmarshal(env.Payload, &pkt)
			ev.Payload = pkt
		}
		st, changed := rt.HandleEvent(ev)
		if changed && st.MyTurn != prevMyTurn {
			dt := env.Timestamp.Sub(t0).Seconds()
			t.Logf("[%04d] +%7.3fs MyTurn=%-5v turnIdx=%-2d dur=%ds inBattle=%v", idx, dt, st.MyTurn, st.TurnIndex, st.TurnDuration, st.InBattle)
			if st.MyTurn {
				onTurns = append(onTurns, st.TurnIndex)
			}
			prevMyTurn = st.MyTurn
		}
	}

	wantTurns := []int{2, 5, 6, 8, 10, 12, 13, 19}
	if len(onTurns) != len(wantTurns) {
		t.Fatalf("expected MyTurn activations on turns %v, got %v", wantTurns, onTurns)
	}
	for i := range wantTurns {
		if onTurns[i] != wantTurns[i] {
			t.Fatalf("expected MyTurn activations on turns %v, got %v", wantTurns, onTurns)
		}
	}
}
