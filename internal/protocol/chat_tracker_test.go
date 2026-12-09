package protocol

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func buildChatTestPayload(write func(buf *bytes.Buffer)) []byte {
	var b bytes.Buffer
	write(&b)
	return b.Bytes()
}

func writeChatTestInt32(b *bytes.Buffer, v int32) {
	var tmp [4]byte
	binary.BigEndian.PutUint32(tmp[:], uint32(v))
	b.Write(tmp[:])
}

func writeChatTestUTF(b *bytes.Buffer, s string) {
	var tmp [2]byte
	binary.BigEndian.PutUint16(tmp[:], uint16(len(s)))
	b.Write(tmp[:])
	b.WriteString(s)
}

func TestChatTrackerPersonalWhisperVariants(t *testing.T) {
	ct := NewChatTracker()
	now := time.Now()
	_, _ = ct.HandleEvent(StreamEvent{
		Type:      EventPlayerProfile,
		Timestamp: now,
		Payload:   &PlayerProfile{ID: "10001", NickName: "老板大号"},
	}, false)

	// Variant A: int32(zoneID) + utf(receiver) + utf(sender) + utf(msg) + bool(isAutoReply)
	pkt := TCPPacket{
		Direction:  "S->C",
		Code:       ddtCodeChatPersonal,
		ClientID:   20002,
		PayloadRaw: buildChatTestPayload(func(b *bytes.Buffer) {
			writeChatTestInt32(b, 1004)
			writeChatTestUTF(b, "老板大号")
			writeChatTestUTF(b, "老板小号")
			writeChatTestUTF(b, "哥，先帮我清下英雄龙巢")
			b.WriteByte(0)
		}),
	}
	msg, ok := ct.HandleEvent(StreamEvent{Type: EventTCPPacket, Timestamp: now, Payload: pkt}, false)
	if !ok {
		t.Fatalf("expected personal whisper to decode")
	}
	if msg.Channel != ChatChannelPrivate || msg.Sender != "老板小号" || msg.Content != "哥，先帮我清下英雄龙巢" {
		t.Fatalf("unexpected decoded whisper: %+v", msg)
	}

	// Duplicate within 1.5s should be suppressed
	if _, dup := ct.HandleEvent(StreamEvent{Type: EventTCPPacket, Timestamp: now.Add(300 * time.Millisecond), Payload: pkt}, false); dup {
		t.Fatalf("expected rapid duplicate whisper to be deduplicated")
	}

	// Reversed (sender, receiver) order without leading int32 should also resolve counterpart via selfNick
	pktRev := TCPPacket{
		Direction:  "S->C",
		Code:       ddtCodeChatPersonal,
		ClientID:   20003,
		PayloadRaw: buildChatTestPayload(func(b *bytes.Buffer) {
			writeChatTestUTF(b, "甜心本尊")
			writeChatTestUTF(b, "老板大号")
			writeChatTestUTF(b, "9点我自己上号打公会战")
		}),
	}
	msg2, ok2 := ct.HandleEvent(StreamEvent{Type: EventTCPPacket, Timestamp: now.Add(2 * time.Second), Payload: pktRev}, false)
	if !ok2 || msg2.Sender != "甜心本尊" || msg2.Content != "9点我自己上号打公会战" {
		t.Fatalf("expected reversed order whisper to resolve sender, got ok=%v msg=%+v", ok2, msg2)
	}

	// Self-sent echo (clientID == selfRoleID) must be ignored
	selfEcho := TCPPacket{
		Direction:  "S->C",
		Code:       ddtCodeChatPersonal,
		ClientID:   10001,
		PayloadRaw: buildChatTestPayload(func(b *bytes.Buffer) {
			writeChatTestInt32(b, 1004)
			writeChatTestUTF(b, "老板小号")
			writeChatTestUTF(b, "老板大号")
			writeChatTestUTF(b, "好的收到")
			b.WriteByte(0)
		}),
	}
	if _, got := ct.HandleEvent(StreamEvent{Type: EventTCPPacket, Timestamp: now.Add(3 * time.Second), Payload: selfEcho}, false); got {
		t.Fatalf("expected self-sent whisper echo to be ignored")
	}
}

func TestChatTrackerFriendIMAndSceneChannels(t *testing.T) {
	ct := NewChatTracker()
	now := time.Now()
	_, _ = ct.HandleEvent(StreamEvent{
		Type:      EventPlayerProfile,
		Timestamp: now,
		Payload:   &PlayerProfile{ID: "10001", NickName: "战神大号"},
	}, false)

	// IM_CMD (160) sub=51 ONE_ON_ONE_TALK
	imPkt := TCPPacket{
		Direction:  "S->C",
		Code:       ddtCodeIM,
		ClientID:   30005,
		PayloadRaw: buildChatTestPayload(func(b *bytes.Buffer) {
			b.WriteByte(imSubOneOnOneTalk)
			writeChatTestInt32(b, 30005)
			writeChatTestUTF(b, "好友阿强")
			writeChatTestUTF(b, "在吗，迷宫先别扫")
			b.WriteByte(0)
		}),
	}
	msg, ok := ct.HandleEvent(StreamEvent{Type: EventTCPPacket, Timestamp: now, Payload: imPkt}, false)
	if !ok || msg.Channel != ChatChannelFriend || msg.Sender != "好友阿强" || msg.Content != "在吗，迷宫先别扫" {
		t.Fatalf("unexpected IM decode: ok=%v msg=%+v", ok, msg)
	}

	// SCENE_CHAT (19): current hall chat while NOT in room must be ignored
	hallPkt := TCPPacket{
		Direction:  "S->C",
		Code:       ddtCodeSceneChat,
		ClientID:   40001,
		PayloadRaw: buildChatTestPayload(func(b *bytes.Buffer) {
			writeChatTestInt32(b, 1004)
			b.WriteByte(sceneChatChCurrent)
			b.WriteByte(0)
			writeChatTestUTF(b, "路人甲")
			writeChatTestUTF(b, "收+12牛头")
		}),
	}
	if _, got := ct.HandleEvent(StreamEvent{Type: EventTCPPacket, Timestamp: now, Payload: hallPkt}, false); got {
		t.Fatalf("expected main-hall current chat to be ignored outside room")
	}
	// Same packet while inside a room should classify as room chat
	roomMsg, gotRoom := ct.HandleEvent(StreamEvent{Type: EventTCPPacket, Timestamp: now.Add(2 * time.Second), Payload: hallPkt}, true)
	if !gotRoom || roomMsg.Channel != ChatChannelRoom || roomMsg.Sender != "路人甲" {
		t.Fatalf("expected in-room current chat to decode as room: ok=%v msg=%+v", gotRoom, roomMsg)
	}

	// SCENE_CHAT (19): guild chat (ch=3) with HTML rich text cleanup
	guildPkt := TCPPacket{
		Direction:  "S->C",
		Code:       ddtCodeSceneChat,
		ClientID:   40002,
		PayloadRaw: buildChatTestPayload(func(b *bytes.Buffer) {
			writeChatTestInt32(b, 1004)
			b.WriteByte(sceneChatChConsortia)
			b.WriteByte(0)
			writeChatTestUTF(b, "副会长")
			writeChatTestUTF(b, `<font color="#ff0000">今晚9点公会战</font>`)
		}),
	}
	gMsg, gOk := ct.HandleEvent(StreamEvent{Type: EventTCPPacket, Timestamp: now.Add(4 * time.Second), Payload: guildPkt}, false)
	if !gOk || gMsg.Channel != ChatChannelGuild || gMsg.Content != "今晚9点公会战" {
		t.Fatalf("unexpected guild chat decode: ok=%v msg=%+v", gOk, gMsg)
	}

	// Bugle (ch=0) must be ignored
	buglePkt := TCPPacket{
		Direction:  "S->C",
		Code:       ddtCodeSceneChat,
		ClientID:   40003,
		PayloadRaw: buildChatTestPayload(func(b *bytes.Buffer) {
			writeChatTestInt32(b, 1004)
			b.WriteByte(0) // BIG_BUGLE
			b.WriteByte(0)
			writeChatTestUTF(b, "土豪")
			writeChatTestUTF(b, "全区收购")
		}),
	}
	if _, got := ct.HandleEvent(StreamEvent{Type: EventTCPPacket, Timestamp: now.Add(5 * time.Second), Payload: buglePkt}, true); got {
		t.Fatalf("expected bugle broadcast to be ignored")
	}
}
