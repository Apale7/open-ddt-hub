package protocol

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"testing"
	"time"
)

func TestTrackersDiscardPreviousRole(t *testing.T) {
	lab, room := NewLabyrinthTracker(), NewRoomTracker()
	login := func(id string) {
		ev := StreamEvent{Type: EventPlayerProfile, Payload: &PlayerProfile{ID: id}}
		lab.HandleEvent(ev)
		room.HandleEvent(ev)
	}
	login("101")
	lab.state = LabyrinthState{HasData: true, InLabyrinth: true, CurFloor: 42}
	room.state = RoomState{InRoom: true, RoomNo: 7, MyTurn: true}
	login("101")
	if lab.State().CurFloor != 42 || !room.State().InRoom {
		t.Fatal("same-role profile refresh lost current state")
	}
	login("102")
	if room.State().InRoom || room.State().MyTurn || lab.State().HasData {
		t.Error("old room or progress survived a character change")
	}
	if _, changed := lab.HandleEvent(StreamEvent{Type: EventTCPClosed}); changed {
		t.Error("closing the old connection republished stale progress")
	}
	lab.state = LabyrinthState{HasData: true, InLabyrinth: true, CurFloor: 8}
	lab.Reset()
	if _, changed := lab.HandleEvent(StreamEvent{Type: EventTCPClosed}); changed || lab.State().HasData {
		t.Error("reload republished stale progress")
	}
}

func TestLabyrinthTrackerReal54FloorBuffData(t *testing.T) {
	// Real captured S->C code=733 sub=11 payload from Classic 4 (54-floor account).
	const rawHex = "0b" +
		"00000050" + // 0: AtkFlat = 80
		"00000000" + // 1: DefFlat = 0
		"00000000" + // 2: AgiFlat = 0
		"00000050" + // 3: LukFlat = 80
		"0000002d" + // 4: AtkRate% = 45
		"00000000" + // 5: DefRate% = 0
		"00000005" + // 6: AgiRate% = 5
		"0000000f" + // 7: LukRate% = 15
		"00000000" + // 8: ReduceDmg% = 0
		"0000021c" + // 9: DmgFlat = 540
		"0000002d" + // 10: DmgRate% = 45
		"00000048" + // 11: CritRate = 72
		"00000078" + // 12: CritDmg = 120
		"00000000" + // 13: ArmorFlat = 0
		"00000000" + // 14: ArmorRate% = 0
		"00000320" + // 15: HPFlat = 800
		"00000010" + // 16: HPRate% = 16
		"00000000" + // 17: TurnRecoverPermille = 0
		"00000027" + // 18: VampirePermille = 39 (3.9%)
		"0000001e" + // 19: AddDmg% = 30
		"00000000" + // 20
		"00000000" + // 21
		"00000007" + // suitCount = 7
		"00000013" + // 19 (狂热10)
		"00000014" + // 20 (狂热15)
		"00000015" + // 21 (狂热20)
		"00000016" + // 22 (狂热25)
		"00000018" + // 24 (血战10)
		"00000019" + // 25 (血战15)
		"0000001d"   // 29 (强体10)

	raw, err := hex.DecodeString(rawHex)
	if err != nil {
		t.Fatalf("decode hex: %v", err)
	}

	tr := NewLabyrinthTracker()
	st, changed := tr.HandleEvent(StreamEvent{
		Source:    "tcp",
		Type:      EventTCPPacket,
		Timestamp: time.Now(),
		Payload: TCPPacket{
			Direction:  "S->C",
			Code:       ddtCodeLabyrinth,
			PayloadB64: base64.StdEncoding.EncodeToString(raw),
		},
	})
	if !changed {
		t.Fatalf("expected changed=true on sub=11")
	}
	if !st.HasData || !st.HasBuffData {
		t.Fatalf("expected HasData & HasBuffData true, got %+v", st)
	}
	if st.SuitCountSource != "exact_deduced" {
		t.Fatalf("expected exact_deduced, got %q", st.SuitCountSource)
	}
	if st.SuitCounts != [3]int{10, 29, 15} {
		t.Fatalf("expected SuitCounts [10 29 15], got %v", st.SuitCounts)
	}
	if st.PickedTotal != 54 || st.CurFloor != 54 || st.RemainingPicks != 5 {
		t.Fatalf("unexpected totals: picked=%d floor=%d rem=%d", st.PickedTotal, st.CurFloor, st.RemainingPicks)
	}
	if st.Totals.VampirePermille != 39 || st.Totals.DamageFlat != 540 || st.Totals.AddDamageRate != 30 {
		t.Fatalf("unexpected totals: %+v", st.Totals)
	}
	wantSingles := map[int]int{
		1: 1, 4: 1, 5: 4, 7: 1, 8: 3,
		9: 7, 10: 7, 11: 5, 12: 10,
		13: 4, 15: 1, 16: 2, 18: 8,
	}
	if len(st.SingleCounts) != len(wantSingles) {
		t.Fatalf("single counts len=%d want=%d: %v", len(st.SingleCounts), len(wantSingles), st.SingleCounts)
	}
	for k, want := range wantSingles {
		if st.SingleCounts[k] != want {
			t.Fatalf("single[%d]=%d want=%d", k, st.SingleCounts[k], want)
		}
	}

	// Now simulate stage 55 clear -> S->C sub=5 offering [11 (伤害+4%, 狂热), 1, 17] with suitCounts=[10, 29, 15].
	var selBuf bytes.Buffer
	selBuf.WriteByte(labyrinthSubSelectSkill)
	_ = binary.Write(&selBuf, binary.BigEndian, int32(55))
	selBuf.WriteByte(0) // isRefresh=false
	_ = binary.Write(&selBuf, binary.BigEndian, int32(3))
	for _, bid := range []int32{11, 1, 17} {
		_ = binary.Write(&selBuf, binary.BigEndian, bid)
		_ = binary.Write(&selBuf, binary.BigEndian, int32(0))
		_ = binary.Write(&selBuf, binary.BigEndian, int32(0))
		_ = binary.Write(&selBuf, binary.BigEndian, uint16(0))
	}
	_ = binary.Write(&selBuf, binary.BigEndian, int32(10))
	_ = binary.Write(&selBuf, binary.BigEndian, int32(29))
	_ = binary.Write(&selBuf, binary.BigEndian, int32(15))

	st2, changed := tr.HandleEvent(StreamEvent{
		Source: "tcp",
		Type:   EventTCPPacket,
		Payload: TCPPacket{
			Direction:  "S->C",
			Code:       ddtCodeLabyrinth,
			PayloadB64: base64.StdEncoding.EncodeToString(selBuf.Bytes()),
		},
	})
	if !changed || !st2.Selecting || len(st2.OfferBuffIDs) != 3 || st2.SuitCountSource != "server_select" {
		t.Fatalf("unexpected sub=5 state: %+v", st2)
	}

	// Player selects index 1 (buffID=11, 伤害+4%) -> triggers 狂热 30 (+25% extra damage rate)!
	var resBuf bytes.Buffer
	resBuf.WriteByte(labyrinthSubSelectResult)
	_ = binary.Write(&resBuf, binary.BigEndian, int32(55))
	resBuf.WriteByte(1)
	resBuf.WriteByte(0)
	_ = binary.Write(&resBuf, binary.BigEndian, int32(1))

	st3, changed := tr.HandleEvent(StreamEvent{
		Source: "tcp",
		Type:   EventTCPPacket,
		Payload: TCPPacket{
			Direction:  "S->C",
			Code:       ddtCodeLabyrinth,
			PayloadB64: base64.StdEncoding.EncodeToString(resBuf.Bytes()),
		},
	})
	if !changed {
		t.Fatalf("expected changed on sub=6")
	}
	if st3.SuitCounts != [3]int{10, 30, 15} {
		t.Fatalf("expected SuitCounts [10 30 15], got %v", st3.SuitCounts)
	}
	if st3.SelectedBuffID != 11 || st3.SingleCounts[11] != 6 {
		t.Fatalf("expected selected buff 11 count 6, got id=%d cnt=%d", st3.SelectedBuffID, st3.SingleCounts[11])
	}
	// DamageRate was 45% + 4% (buff 11) + 25% (狂热30 tier jump 25%->50%) = 74%!
	if st3.Totals.DamageRate != 74 {
		t.Fatalf("expected DamageRate=74 after crossing 狂热30, got %d", st3.Totals.DamageRate)
	}
	found23 := false
	for _, id := range st3.ActiveSuitIDs {
		if id == 23 {
			found23 = true
		}
	}
	if !found23 {
		t.Fatalf("expected 狂热30 (ID=23) in ActiveSuitIDs, got %v", st3.ActiveSuitIDs)
	}
	if st3.RemainingPicks != 4 {
		t.Fatalf("expected RemainingPicks=4, got %d", st3.RemainingPicks)
	}
}

func TestLabyrinthDeduceBlood25AndMaxTiers(t *testing.T) {
	// Case A: Blood 30 where +22% IS included in sub=11 AddDamageRate (18+22=40 + 5*3 = 55), plus 强体30 (65% atk).
	totA := LabyrinthTotals{
		AttackFlat:          80 * 5,       // 5
		AttackRate:          65 + 5*10,    // 10 (+65% suit)
		ReduceDamageRate:    20 + 4*5,     // 5 (+20% suit)
		AgilityRate:         25 + 5*5,     // 5 (+25% suit)
		LuckRate:            25 + 5*5,     // 5 (+25% suit) -> 强体 total = 30
		AddDamageRate:       40 + 3*5,     // 5 (+18%+22% suit)
		HPFlat:              800 * 5,      // 5
		HPRate:              40 + 8*10,    // 10 (+40% suit)
		TurnRecoverPermille: 5 * 4,        // 4 (2.0%)
		VampirePermille:     15 + 3*6,     // 6 (+1.5% suit) -> 血战 total = 30
	}
	suits := computeActiveSuitIDs([3]int{30, 0, 30})
	singles, cnts, exact, b25 := deduceCountsFromBuffData(totA, suits)
	if !exact || !b25 || cnts != [3]int{30, 0, 30} {
		t.Fatalf("Case A failed: exact=%v b25=%v cnts=%v singles=%v", exact, b25, cnts, singles)
	}
	if singles[13] != 5 || singles[17] != 4 || singles[18] != 6 {
		t.Fatalf("Case A singles mismatch: %v", singles)
	}

	// Case B: Blood 30 where +22% is NOT included in sub=11 AddDamageRate (only +18% + 5*3 = 33).
	totB := totA
	totB.AddDamageRate = 18 + 3*5
	singlesB, cntsB, exactB, b25B := deduceCountsFromBuffData(totB, suits)
	if !exactB || b25B || cntsB != [3]int{30, 0, 30} || singlesB[13] != 5 {
		t.Fatalf("Case B failed: exact=%v b25=%v cnts=%v singles=%v", exactB, b25B, cntsB, singlesB)
	}
}

func TestLabyrinthTrackerOpcodePreFilterAndSceneLogin(t *testing.T) {
	tr := NewLabyrinthTracker()
	tr.mu.Lock()
	tr.state.InLabyrinth = true
	tr.state.Selecting = true
	tr.mu.Unlock()

	// Unrelated TCP opcodes return false before base64 decoding.
	if _, changed := tr.HandleEvent(StreamEvent{
		Source: "tcp",
		Type:   EventTCPPacket,
		Payload: TCPPacket{
			Direction:  "S->C",
			Code:       12345,
			PayloadB64: "!!!not-valid-base64!!!",
		},
	}); changed {
		t.Fatalf("expected ignored opcode to return changed=false")
	}

	// C->S SCENE_LOGIN resets InLabyrinth/Selecting without requiring PayloadB64 decoding.
	st, changed := tr.HandleEvent(StreamEvent{
		Source: "tcp",
		Type:   EventTCPPacket,
		Payload: TCPPacket{
			Direction: "C->S",
			Code:      ddtCodeSceneLogin,
		},
	})
	if !changed || st.InLabyrinth || st.Selecting {
		t.Fatalf("expected SCENE_LOGIN reset: changed=%v state=%+v", changed, st)
	}
}
