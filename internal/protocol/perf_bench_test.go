package protocol

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"testing"
)

func buildBenchTurnPayload(turnIdx int32, playerCount int) []byte {
	var buf bytes.Buffer
	buf.WriteByte(6)                               // sub=6 TURN
	buf.Write([]byte{1, 1, 2, 3, 0})               // wind(4B) + hide(1B)
	_ = binary.Write(&buf, binary.BigEndian, int32(11)) // turnWaitSec
	_ = binary.Write(&buf, binary.BigEndian, int32(2))  // boxCount=2
	buf.Write(make([]byte, 2*16))
	_ = binary.Write(&buf, binary.BigEndian, int32(playerCount))
	for i := 0; i < playerCount; i++ {
		_ = binary.Write(&buf, binary.BigEndian, int32(i+1))
		buf.WriteByte(1) // alive
		// x, y, blood, isNoHole(1B), energy, psychic, dander, u1, u2, shootCount
		_ = binary.Write(&buf, binary.BigEndian, int32(300+i*120))
		_ = binary.Write(&buf, binary.BigEndian, int32(500))
		_ = binary.Write(&buf, binary.BigEndian, int32(12000-i*500))
		buf.WriteByte(0)
		_ = binary.Write(&buf, binary.BigEndian, int32(240))
		_ = binary.Write(&buf, binary.BigEndian, int32(100))
		_ = binary.Write(&buf, binary.BigEndian, int32(80))
		_ = binary.Write(&buf, binary.BigEndian, int32(0))
		_ = binary.Write(&buf, binary.BigEndian, int32(0))
		_ = binary.Write(&buf, binary.BigEndian, int32(1))
	}
	_ = binary.Write(&buf, binary.BigEndian, turnIdx)
	buf.WriteByte(0)
	return buf.Bytes()
}

func buildBenchHealthPayload(blood, delta int32) []byte {
	var buf bytes.Buffer
	buf.WriteByte(11) // sub=11 HEALTH
	buf.WriteByte(0)
	_ = binary.Write(&buf, binary.BigEndian, blood)
	_ = binary.Write(&buf, binary.BigEndian, delta)
	return buf.Bytes()
}

func buildBenchMovePayload(x, y int32) []byte {
	var buf bytes.Buffer
	buf.WriteByte(9) // sub=9 START_MOVE
	buf.WriteByte(0)
	_ = binary.Write(&buf, binary.BigEndian, x)
	_ = binary.Write(&buf, binary.BigEndian, y)
	buf.WriteByte(1)
	buf.WriteByte(1)
	return buf.Bytes()
}

func BenchmarkPktReaderTurn8Players(b *testing.B) {
	raw := buildBenchTurnPayload(12, 8)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := newPktReader(raw)
		_ = r.byte()
		_ = r.take(5)
		_ = r.int32()
		bc := int(r.int32())
		_ = r.take(bc * 16)
		pc := int(r.int32())
		for j := 0; j < pc; j++ {
			_ = r.int32()
			_ = r.bool()
			_ = r.take(37)
		}
		_ = r.int32()
	}
}

func TestTCPPacketLazyMarshalJSON(t *testing.T) {
	rawPayload := []byte{0x06, 0x01, 0x02, 0x03, 0x04}
	pkt := TCPPacket{
		Direction:  "S->C",
		Code:       ddtCodeGameCmd,
		CodeHex:    "0x005B",
		Length:     uint16(DDTPacketHeaderSize + len(rawPayload)),
		PayloadRaw: rawPayload,
		ChecksumOK: true,
	}
	if pkt.PayloadB64 != "" {
		t.Fatalf("expected empty PayloadB64 initially, got %q", pkt.PayloadB64)
	}
	gotRaw, ok := pkt.PayloadBytes()
	if !pkt.HasPayload() || !ok || !bytes.Equal(gotRaw, rawPayload) {
		t.Fatalf("PayloadBytes mismatch")
	}
	enc, err := json.Marshal(pkt)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	var decoded struct {
		PayloadB64 string `json:"payload_b64"`
	}
	if err := json.Unmarshal(enc, &decoded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	want := base64.StdEncoding.EncodeToString(rawPayload)
	if decoded.PayloadB64 != want {
		t.Fatalf("lazy PayloadB64 = %q, want %q", decoded.PayloadB64, want)
	}
}
