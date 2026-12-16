package protocol

import (
	"encoding/binary"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	ddtCodeSceneLogin uint16 = 16 // 0x0010 C->S scene login (main hall / spa)
	ddtCodeGameCmd    uint16 = 91 // 0x005B battle lifecycle & in-battle actions
	ddtCodeGameRoom   uint16 = 94 // 0x005E room lifecycle
)

var classicDungeonNames = map[int]string{
	1:  "啵咕王城",
	2:  "魔蚁之巢",
	3:  "邪神部落",
	4:  "黑暗堡垒",
	5:  "龙巢之战",
	6:  "啵咕运动会",
	7:  "小鸡快跑",
	12: "时空漩涡",
	13: "勇士竞技场",
	40: "冰封雪域",
}

// ClassicDungeonName maps a Classic DDTank PVE MapID to its display name (empty if unselected/unknown).
func ClassicDungeonName(mapID int) string {
	if mapID <= 0 || mapID == 10000 {
		return ""
	}
	return classicDungeonNames[mapID]
}

// ClassicDifficultyName maps HardLevel (0..3) to Chinese difficulty label.
func ClassicDifficultyName(level int) string {
	switch level {
	case 0:
		return "简单"
	case 1:
		return "普通"
	case 2:
		return "困难"
	case 3:
		return "英雄"
	default:
		return ""
	}
}

// VisibleChannelNo maps a Classic ServerList.ashx channel Name to 1-based UI channel number.
// Note: Classic 4 has up to 4 channels ("第一频道".."第四频道").
func VisibleChannelNo(name string) int {
	s := strings.TrimSpace(name)
	switch s {
	case "第一频道", "频道1", "1频道", "1线":
		return 1
	case "第二频道", "频道2", "2频道", "2线":
		return 2
	case "第三频道", "频道3", "3频道", "3线":
		return 3
	case "第四频道", "频道4", "4频道", "4线":
		return 4
	case "第五频道", "频道5", "5频道", "5线":
		return 5
	}
	return 0
}

// RoomState represents the live, passively observed channel, room, battle, and turn state of one worker session.
type RoomState struct {
	ChannelNo      int    `json:"channel_no,omitempty"`
	ChannelName    string `json:"channel_name,omitempty"`
	InRoom         bool   `json:"in_room"`
	InBattle       bool   `json:"in_battle"`
	RoomNo         int    `json:"room_no,omitempty"`
	RoomName       string `json:"room_name,omitempty"`
	RoomType       int    `json:"room_type,omitempty"` // 4 = Dungeon/PVE
	MapID          int    `json:"map_id,omitempty"`
	DungeonName    string `json:"dungeon_name,omitempty"`
	HardLevel      int    `json:"hard_level,omitempty"`
	Difficulty     string `json:"difficulty,omitempty"`
	Started        bool   `json:"started,omitempty"`
	OpenBoss       bool   `json:"open_boss,omitempty"`
	MyTurn         bool   `json:"my_turn,omitempty"`
	TurnIndex      int    `json:"turn_index,omitempty"`
	TurnDuration   int    `json:"turn_duration,omitempty"`    // Seconds for current turn (e.g. 5/7/10/15)
	TurnDeadlineMs int64  `json:"turn_deadline_ms,omitempty"` // Unix ms when current turn expires
}

// RoomTracker passively tracks live channel, room, battle, and turn state from ClassicBridge HTTP + TCP events.
// Any malformed or unrecognized packet is silently ignored so gameplay is never affected.
type RoomTracker struct {
	mu                sync.Mutex
	selfRoleID        int64
	state             RoomState
	lastBattleEndAt   time.Time
	roomTimeType      int
	selfLivingID      int
	hasSelfLiving     bool
	createFirstIsSelf bool
	battleLivingIDs   map[int]bool
	pendingTurnValid  bool
	pendingTurnActor  int
	pendingTurnIdx    int
	pendingTurnSec    int
	pendingTurnAt     time.Time
	pendingPlayers    map[int]bool
}

func NewRoomTracker() *RoomTracker {
	return &RoomTracker{}
}

func (t *RoomTracker) State() RoomState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}

// HandleEvent processes a StreamEvent and returns (newState, true) whenever RoomState changes.
func (t *RoomTracker) HandleEvent(ev StreamEvent) (RoomState, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	prev := t.state
	now := ev.Timestamp
	if now.IsZero() {
		now = time.Now()
	}

	switch ev.Type {
	case EventPlayerProfile:
		if p, ok := ev.Payload.(*PlayerProfile); ok && p != nil {
			if id, err := strconv.ParseInt(strings.TrimSpace(p.ID), 10, 64); err == nil && id > 0 {
				if t.selfRoleID != 0 && t.selfRoleID != id {
					t.resetRoomLocked()
				}
				t.selfRoleID = id
			}
		}

	case EventTCPConnected:
		if m, ok := ev.Payload.(map[string]string); ok {
			chName := strings.TrimSpace(m["channel"])
			t.state = RoomState{
				ChannelName: chName,
				ChannelNo:   VisibleChannelNo(chName),
			}
			t.lastBattleEndAt = time.Time{}
			t.roomTimeType = 0
			t.resetBattleTurnLocked()
		}

	case EventTCPClosed:
		t.resetRoomLocked()

	case EventTCPPacket:
		pkt, ok := ev.Payload.(TCPPacket)
		if !ok {
			if pktPtr, ok2 := ev.Payload.(*TCPPacket); ok2 && pktPtr != nil {
				pkt = *pktPtr
			} else {
				return prev, false
			}
		}
		if pkt.Channel != "" && t.state.ChannelName == "" {
			t.state.ChannelName = pkt.Channel
			t.state.ChannelNo = VisibleChannelNo(pkt.Channel)
		}
		t.applyTCPPacketLocked(pkt, now)
	}

	if t.state != prev {
		return t.state, true
	}
	return t.state, false
}

func (t *RoomTracker) applyTCPPacketLocked(pkt TCPPacket, now time.Time) {
	if pkt.Direction == "S->C" && pkt.Code == DDTCodeLogin && pkt.ClientID > 0 {
		t.selfRoleID = int64(pkt.ClientID)
		return
	}
	if pkt.Direction == "C->S" && pkt.Code == ddtCodeSceneLogin {
		t.state.InBattle = false
		t.resetBattleTurnLocked()
		return
	}
	if pkt.Code != ddtCodeGameRoom && pkt.Code != ddtCodeGameCmd {
		return
	}
	raw, ok := pkt.PayloadBytes()
	if !ok {
		return
	}

	if pkt.Direction == "C->S" {
		switch pkt.Code {
		case ddtCodeGameRoom:
			t.applyCSGameRoomLocked(raw, now)
		case ddtCodeGameCmd:
			t.applyCSGameCmdLocked(raw, now)
		}
		return
	}
	if pkt.Direction == "S->C" {
		switch pkt.Code {
		case ddtCodeGameRoom:
			t.applySCGameRoomLocked(pkt.ClientID, raw, now)
		case ddtCodeGameCmd:
			t.applySCGameCmdLocked(pkt, raw, now)
		}
	}
}

func (t *RoomTracker) applyCSGameRoomLocked(raw []byte, now time.Time) {
	r := newPktReader(raw)
	sub := r.int32()
	if r.err != nil {
		return
	}
	switch sub {
	case 0, 1: // GAME_ROOM_CREATE / GAME_ROOM_LOGIN
		t.state.InBattle = false
		t.resetBattleTurnLocked()

	case 2: // GAME_ROOM_SETUP_CHANGE (C->S: int32(2), int32(mapId), byte(roomType), bool(openBoss), utf(pwd), utf(name), byte(timeType), byte(hardLevel)...)
		t.state.InBattle = false
		t.clearMyTurnLocked()
		mapID := int(r.int32())
		roomType := int(r.byte())
		openBoss := r.bool()
		_ = r.utf() // skip password field; never read or store room passwords
		name := r.utf()
		timeType := int(r.byte())
		hardLevel := int(r.byte())
		if r.err == nil && t.state.InRoom && t.state.RoomNo > 0 {
			t.state.MapID = mapID
			t.state.DungeonName = ClassicDungeonName(mapID)
			t.state.RoomType = roomType
			t.state.OpenBoss = openBoss
			if name != "" {
				t.state.RoomName = name
			}
			if timeType > 0 {
				t.roomTimeType = timeType
			}
			if hardLevel >= 0 && hardLevel <= 3 {
				t.state.HardLevel = hardLevel
				t.state.Difficulty = ClassicDifficultyName(hardLevel)
			}
		}

	case 5: // GAME_PLAYER_EXIT (C->S: sendGamePlayerExit from battle, loading, fightLib, labyrinth, or room)
		t.state.InBattle = false
		t.lastBattleEndAt = now
		t.resetBattleTurnLocked()
	}
}

func (t *RoomTracker) applySCGameRoomLocked(clientID uint32, raw []byte, now time.Time) {
	r := newPktReader(raw)
	sub := r.byte()
	if r.err != nil {
		return
	}
	switch sub {
	case 0: // GAME_ROOM_CREATE S->C full snapshot
		id := int(r.int32())
		roomType := int(r.byte())
		hardLevel := int(r.byte())
		timeType := int(r.byte())
		_ = r.byte() // totalPlayer
		_ = r.byte() // viewerCnt
		_ = r.byte() // placeCount
		_ = r.bool() // skip hasPwd; never expose hidden password state
		mapID := int(r.int32())
		started := r.bool()
		name := r.utf()
		_ = r.byte()
		_ = r.int32()
		_ = r.bool()
		_ = r.bool()
		openBoss := r.bool()
		_ = r.utf() // pic
		if r.err != nil || id <= 0 {
			return
		}

		t.state.InRoom = true
		if !started {
			t.state.InBattle = false
			t.resetBattleTurnLocked()
		}
		if timeType > 0 {
			t.roomTimeType = timeType
		}
		t.state.RoomNo = id
		t.state.RoomName = name
		t.state.RoomType = roomType
		t.state.MapID = mapID
		t.state.DungeonName = ClassicDungeonName(mapID)
		t.state.HardLevel = hardLevel
		t.state.Difficulty = ClassicDifficultyName(hardLevel)
		t.state.Started = started
		t.state.OpenBoss = openBoss

	case 2: // GAME_ROOM_SETUP_CHANGE S->C room settings broadcast
		openBoss := r.bool()
		if openBoss {
			_ = r.utf() // conditional pic
		}
		_ = r.int32()
		mapID := int(r.int32())
		roomType := int(r.byte())
		_ = r.utf() // skip password field; never read or store room passwords
		name := r.utf()
		timeType := int(r.byte())
		hardLevel := int(r.byte())
		_ = r.int32()
		_ = r.bool()
		if r.err != nil || t.state.RoomNo <= 0 {
			return
		}
		t.state.InRoom = true
		t.state.InBattle = false
		t.clearMyTurnLocked()
		if timeType > 0 {
			t.roomTimeType = timeType
		}
		t.state.OpenBoss = openBoss
		t.state.MapID = mapID
		t.state.DungeonName = ClassicDungeonName(mapID)
		t.state.RoomType = roomType
		if name != "" {
			t.state.RoomName = name
		}
		t.state.HardLevel = hardLevel
		t.state.Difficulty = ClassicDifficultyName(hardLevel)

	case 4: // GAME_ROOM_ADDPLAYER
		if t.selfRoleID > 0 && int64(clientID) == t.selfRoleID {
			if t.state.RoomNo > 0 {
				t.state.InRoom = true
			}
			if t.state.RoomType != 5 {
				t.state.InBattle = false
				t.clearMyTurnLocked()
			}
		}

	case 5: // GAME_ROOM_REMOVEPLAYER
		if t.selfRoleID > 0 && int64(clientID) == t.selfRoleID {
			t.clearRoomOnlyLocked()
			t.lastBattleEndAt = now
			t.roomTimeType = 0
			t.resetBattleTurnLocked()
		}
	}
}

// applySCGameCmdLocked tracks Classic DDTank S->C code=91 (ePackageType.GAME_CMD) battle and turn transitions.
// Verified on live Classic 4 captures:
//   - sub=101 (GAME_CREATE): int32(roomType), int32(gameType), int32(timeType), int32(playerCount), player[0](zoneId, zoneName, uid, ...)
//   - sub=99  (GAME_START):  int32(playerCount), player[0](int32 livingID, ...)
//   - sub=6   (TURN):        pkt.Extend1=actorLivingID; wind(4B)+hide(1B)+int32(turnWaitSec)+boxes(16B*N)+players(42B*M)+int32(turnIdx)+byte
//   - sub=2   (FIRE) & sub=14 (DANDER): pkt.Extend1=actorLivingID; arrive immediately when player's manual turn input finishes
func (t *RoomTracker) applySCGameCmdLocked(pkt TCPPacket, raw []byte, now time.Time) {
	r := newPktReader(raw)
	sub := r.byte()
	if r.err != nil {
		return
	}
	switch sub {
	case 101: // GAME_CREATE
		t.state.InBattle = false
		t.resetBattleTurnLocked()
		_ = r.int32() // roomType
		_ = r.int32() // gameType
		timeType := int(r.int32())
		playerCount := int(r.int32())
		if r.err != nil {
			return
		}
		if timeType > 0 {
			t.roomTimeType = timeType
		}
		if playerCount > 0 && t.selfRoleID > 0 {
			_ = r.int32() // player[0].zoneID
			_ = r.utf()   // player[0].zoneName
			firstUID := int64(r.int32())
			if r.err == nil && firstUID == t.selfRoleID {
				t.createFirstIsSelf = true
			}
		}

	case 99: // GAME_START (int32 playerCount, [int32 livingID, ...])
		playerCount := int(r.int32())
		if r.err != nil {
			return
		}
		t.clearMyTurnLocked()
		t.clearPendingTurnLocked()
		if playerCount > 0 || t.state.RoomType == 5 || t.state.RoomType == 10 {
			t.state.InBattle = true
			t.state.Started = true
			t.lastBattleEndAt = time.Time{}
			if playerCount > 0 {
				firstLivingID := int(r.int32())
				if r.err == nil && (playerCount == 1 || t.createFirstIsSelf) {
					t.selfLivingID = firstLivingID
					t.hasSelfLiving = true
				}
			}
		} else {
			t.state.InBattle = false
			t.lastBattleEndAt = now
		}

	case 6: // TURN
		actorID := int(pkt.Extend1)
		_ = r.take(5) // windPositive(1B) + windPic(3B) + isHideWind(1B)
		rawTurnWait := int(r.int32())
		boxCount := int(r.int32())
		if r.err != nil || boxCount < 0 || boxCount > 64 {
			return
		}
		if boxCount > 0 {
			_ = r.take(boxCount * 16)
		}
		playerCount := int(r.int32())
		if r.err != nil || playerCount < 0 || playerCount > 16 {
			return
		}
		playersAlive := make(map[int]bool, playerCount)
		for i := 0; i < playerCount; i++ {
			lid := int(r.int32())
			alive := r.bool()
			_ = r.take(37) // x(4)+y(4)+blood(4)+isNoHole(1)+energy(4)+psychic(4)+dander(4)+u1(4)+u2(4)+shootCount(4)
			if r.err != nil {
				return
			}
			playersAlive[lid] = alive
		}
		turnIdx := int(r.int32())
		if r.err != nil {
			return
		}

		t.battleLivingIDs = playersAlive
		if !t.state.InBattle && (t.lastBattleEndAt.IsZero() || now.Sub(t.lastBattleEndAt) > 2*time.Second) {
			t.state.InBattle = true
		}

		// Any new TURN transitions away from the previous turn's alert state.
		t.clearMyTurnLocked()
		turnSec := t.resolveTurnDurationLocked(rawTurnWait)
		t.pendingTurnValid = true
		t.pendingTurnActor = actorID
		t.pendingTurnIdx = turnIdx
		t.pendingTurnSec = turnSec
		t.pendingTurnAt = now
		t.pendingPlayers = playersAlive

		if t.hasSelfLiving && actorID == t.selfLivingID {
			if alive, known := playersAlive[t.selfLivingID]; !known || alive {
				t.setMyTurnLocked(turnIdx, turnSec, now)
			}
		}

	case 2, 14: // FIRE (2) & DANDER (14): confirm player's shot / multi-shot / skip input has completed
		if t.state.MyTurn && t.hasSelfLiving && int(pkt.Extend1) == t.selfLivingID {
			t.clearMyTurnLocked()
			t.clearPendingTurnLocked()
		}

	case 16, 32, 46, 20, 7, 96: // Non-zero Extend1 on self-addressed packets can also identify non-slot-0 LivingID early
		if t.selfRoleID > 0 && int64(pkt.ClientID) == t.selfRoleID && pkt.Extend1 > 0 {
			lid := int(pkt.Extend1)
			if len(t.battleLivingIDs) == 0 || t.battleLivingIDs[lid] {
				t.selfLivingID = lid
				t.hasSelfLiving = true
			}
		}

	case 100, 112, 115: // gameOver (100), missionOver (112), gameAllMissionOver (115)
		t.state.InBattle = false
		t.lastBattleEndAt = now
		t.clearMyTurnLocked()
		t.clearPendingTurnLocked()
		if sub == 100 || sub == 115 {
			t.state.Started = false
			t.resetBattleTurnLocked()
		}

	case 103, 120, 98, 89: // gameLoad (103), playInfoInGame/missionResult (120), gameTakeOut (98), showCard (89)
		t.state.InBattle = false
		t.clearMyTurnLocked()
		t.clearPendingTurnLocked()
	}
}

// applyCSGameCmdLocked provides mid-battle self-healing, automatic selfLivingID discovery via C->S sub=9
// (sent automatically by the local Flash client ~250ms after its own TURN with matching turnIdx), and
// immediate turn-alert dismissal when the local player presses P (sub=12 SKIPNEXT).
func (t *RoomTracker) applyCSGameCmdLocked(raw []byte, now time.Time) {
	r := newPktReader(raw)
	sub := r.byte()
	if r.err != nil {
		return
	}
	switch sub {
	case 9: // sendGameStartMove(9): byte(moveType)+int32(x)+int32(y)+byte(dir)+byte(isLiving)+uint16(turnIdx)
		if !t.state.InBattle && (t.lastBattleEndAt.IsZero() || now.Sub(t.lastBattleEndAt) > 2*time.Second) {
			t.state.InBattle = true
		}
		_ = r.byte()  // moveType
		_ = r.int32() // x
		_ = r.int32() // y
		_ = r.byte()  // dir
		moveAlive := r.byte() != 0
		moveTurnIdx := int(r.uint16())
		if r.err == nil && t.pendingTurnValid && moveTurnIdx == t.pendingTurnIdx {
			if alive, isHuman := t.pendingPlayers[t.pendingTurnActor]; isHuman {
				t.selfLivingID = t.pendingTurnActor
				t.hasSelfLiving = true
				if !t.state.MyTurn && alive && moveAlive && now.Sub(t.pendingTurnAt) < time.Duration(t.pendingTurnSec)*time.Second {
					t.setMyTurnLocked(t.pendingTurnIdx, t.pendingTurnSec, t.pendingTurnAt)
				}
			}
		}

	case 12: // sendGameSkipNext(12): local player pressed P to skip turn
		if !t.state.InBattle && (t.lastBattleEndAt.IsZero() || now.Sub(t.lastBattleEndAt) > 2*time.Second) {
			t.state.InBattle = true
		}
		if t.state.MyTurn {
			t.clearMyTurnLocked()
			t.clearPendingTurnLocked()
		}

	case 2, 7, 96: // sendGameCMDShoot(2), sendGameCMDDirection(7), sendShootTag(96)
		if !t.state.InBattle && (t.lastBattleEndAt.IsZero() || now.Sub(t.lastBattleEndAt) > 2*time.Second) {
			t.state.InBattle = true
		}

	case 98, 114, 116, 130: // sendGameTakeOut(98), sendPaymentTakeCard(114), sendGameMissionPrepare(116), sendBossTakeOut(130)
		t.state.InBattle = false
		t.clearMyTurnLocked()
		t.clearPendingTurnLocked()
	}
}

func (t *RoomTracker) resolveTurnDurationLocked(rawTurnWait int) int {
	// Live Classic 4 captures confirm sub=6 sends turnWaitSec = displaySeconds + 1 (e.g. 11 for a 10s turn).
	if rawTurnWait >= 4 && rawTurnWait <= 61 {
		return rawTurnWait - 1
	}
	switch t.roomTimeType {
	case 1:
		return 5
	case 2:
		return 7
	case 3:
		return 10
	case 4:
		return 15
	case 5:
		return 20
	default:
		return 10
	}
}

func (t *RoomTracker) setMyTurnLocked(turnIdx, turnSec int, startedAt time.Time) {
	if turnSec <= 0 {
		turnSec = 10
	}
	t.state.MyTurn = true
	t.state.TurnIndex = turnIdx
	t.state.TurnDuration = turnSec
	t.state.TurnDeadlineMs = startedAt.Add(time.Duration(turnSec) * time.Second).UnixMilli()
}

func (t *RoomTracker) clearMyTurnLocked() {
	t.state.MyTurn = false
	t.state.TurnIndex = 0
	t.state.TurnDuration = 0
	t.state.TurnDeadlineMs = 0
}

func (t *RoomTracker) clearPendingTurnLocked() {
	t.pendingTurnValid = false
	t.pendingTurnActor = 0
	t.pendingTurnIdx = 0
	t.pendingTurnSec = 0
	t.pendingTurnAt = time.Time{}
	t.pendingPlayers = nil
}

func (t *RoomTracker) resetRoomLocked() {
	t.state = RoomState{}
	t.lastBattleEndAt = time.Time{}
	t.roomTimeType = 0
	t.resetBattleTurnLocked()
}

func (t *RoomTracker) resetBattleTurnLocked() {
	t.clearMyTurnLocked()
	t.clearPendingTurnLocked()
	t.selfLivingID = 0
	t.hasSelfLiving = false
	t.createFirstIsSelf = false
	t.battleLivingIDs = nil
}

func (t *RoomTracker) clearRoomOnlyLocked() {
	chNo := t.state.ChannelNo
	chName := t.state.ChannelName
	t.state = RoomState{
		ChannelNo:   chNo,
		ChannelName: chName,
	}
}

type pktReader struct {
	buf []byte
	off int
	err error
}

func newPktReader(b []byte) *pktReader {
	return &pktReader{buf: b}
}

func (r *pktReader) Len() int {
	if r.off >= len(r.buf) {
		return 0
	}
	return len(r.buf) - r.off
}

func (r *pktReader) Size() int64 {
	return int64(len(r.buf))
}

func (r *pktReader) Seek(offset int64, whence int) (int64, error) {
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = offset
	case io.SeekCurrent:
		abs = int64(r.off) + offset
	case io.SeekEnd:
		abs = int64(len(r.buf)) + offset
	default:
		return 0, io.ErrUnexpectedEOF
	}
	if abs < 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if abs > int64(len(r.buf)) {
		abs = int64(len(r.buf))
	}
	r.off = int(abs)
	return abs, nil
}

func (r *pktReader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.buf)-r.off {
		r.err = io.ErrUnexpectedEOF
		return nil
	}
	out := r.buf[r.off : r.off+n]
	r.off += n
	return out
}

func (r *pktReader) byte() byte {
	if r.err != nil {
		return 0
	}
	if r.off >= len(r.buf) {
		r.err = io.ErrUnexpectedEOF
		return 0
	}
	v := r.buf[r.off]
	r.off++
	return v
}

func (r *pktReader) bool() bool {
	v := r.byte()
	if v > 1 && r.err == nil {
		r.err = io.ErrUnexpectedEOF
		return false
	}
	return v == 1
}

func (r *pktReader) uint16() uint16 {
	if r.err != nil {
		return 0
	}
	if len(r.buf)-r.off < 2 {
		r.err = io.ErrUnexpectedEOF
		return 0
	}
	v := binary.BigEndian.Uint16(r.buf[r.off : r.off+2])
	r.off += 2
	return v
}

func (r *pktReader) int32() int32 {
	if r.err != nil {
		return 0
	}
	if len(r.buf)-r.off < 4 {
		r.err = io.ErrUnexpectedEOF
		return 0
	}
	v := int32(binary.BigEndian.Uint32(r.buf[r.off : r.off+4]))
	r.off += 4
	return v
}

func (r *pktReader) utf() string {
	n := int(r.uint16())
	if r.err != nil || n == 0 {
		return ""
	}
	strBytes := r.take(n)
	if r.err != nil {
		return ""
	}
	if !utf8.Valid(strBytes) {
		r.err = io.ErrUnexpectedEOF
		return ""
	}
	return strings.TrimRight(string(strBytes), "\x00")
}
