package protocol

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"sync"
	"time"
)

const (
	DDTPacketMagic      uint16 = 0x71AB
	DDTPacketHeaderSize        = 20
	DDTCodeLogin        uint16 = 0x0001
	maxDDTPacketSize           = 65535
)

// DefaultDDTKey is the classic 7road DDTank initial handshake key used on the first C->S LOGIN packet.
var DefaultDDTKey = [8]byte{0xAE, 0xBF, 0x56, 0x78, 0xAB, 0xCD, 0xEF, 0xF1}

// TCPPacket represents a single decoded Classic DDTank game-server TCP packet
// ready to be streamed as JSON to an external GUI shell (WebView2 / plugins).
type TCPPacket struct {
	Seq        uint64    `json:"seq"`
	Direction  string    `json:"direction"` // "S->C" or "C->S"
	Channel    string    `json:"channel,omitempty"`
	Code       uint16    `json:"code"`
	CodeHex    string    `json:"code_hex"`
	Length     uint16    `json:"length"`
	ClientID   uint32    `json:"client_id"`
	Extend1    uint32    `json:"extend1"`
	Extend2    uint32    `json:"extend2"`
	ChecksumOK bool      `json:"checksum_ok"`
	PayloadB64 string    `json:"payload_b64,omitempty"` // base64 decoded payload (redacted on C->S LOGIN 0x0001)
	Timestamp  time.Time `json:"timestamp"`
}

// CalcDDTChecksum computes the classic 7road GSPacketIn checksum: (0x77 + sum(plain[6:])) & 0x7F7F.
func CalcDDTChecksum(plainPkt []byte) uint16 {
	if len(plainPkt) < DDTPacketHeaderSize {
		return 0
	}
	var sum uint32 = 0x77
	for i := 6; i < len(plainPkt); i++ {
		sum += uint32(plainPkt[i])
	}
	return uint16(sum & 0x7F7F)
}

// DecryptClassicRoll decrypts a single Classic DDTank packet using the 8-byte rolling cipher
// and mutates key in-place for the next packet.
func DecryptClassicRoll(enc []byte, key *[8]byte) []byte {
	out := make([]byte, len(enc))
	for i := 0; i < len(enc); i++ {
		if i > 0 {
			key[i%8] = (key[i%8] + enc[i-1]) ^ byte(i)
			out[i] = (enc[i] - enc[i-1]) ^ key[i%8]
		} else {
			out[0] = enc[0] ^ key[0]
		}
	}
	return out
}

// RecoverClassicSessionKey mathematically recovers the 8-byte session key from the first S->C packet's
// known 20-byte header (extend1=0, extend2=0) and validates magic (0x71AB), packet length, and exact checksum.
func RecoverClassicSessionKey(enc []byte) ([8]byte, bool) {
	var initKey [8]byte
	if len(enc) < DDTPacketHeaderSize {
		return initKey, false
	}

	// Walk backward from known zero bytes at indices [12..19] (covering all 8 residues mod 8)
	for slot := 0; slot < 8; slot++ {
		idx := 12 + ((slot - 4 + 8) % 8)
		cur := (enc[idx] - enc[idx-1]) ^ 0x00
		for j := idx; j > 0; j -= 8 {
			cur = (cur ^ byte(j)) - enc[j-1]
		}
		initKey[slot] = cur
	}

	// Verify header magic, length, and exact checksum
	kCheck := initKey
	hdr := DecryptClassicRoll(enc[:DDTPacketHeaderSize], &kCheck)
	if binary.BigEndian.Uint16(hdr[0:2]) != DDTPacketMagic {
		return [8]byte{}, false
	}
	pktLen := int(binary.BigEndian.Uint16(hdr[2:4]))
	if pktLen < DDTPacketHeaderSize || pktLen > len(enc) {
		return [8]byte{}, false
	}
	kFull := initKey
	full := DecryptClassicRoll(enc[:pktLen], &kFull)
	wantCK := binary.BigEndian.Uint16(full[4:6])
	if CalcDDTChecksum(full) != wantCK {
		return [8]byte{}, false
	}
	return initKey, true
}

// ClassicTCPDecoder maintains stateful, bidirectional, zero-intrusion stream deframing & decryption
// for a single Classic DDTank TCP connection. It seamlessly handles both TCP packet coalescing (粘包)
// and fragmentation (拆包).
type ClassicTCPDecoder struct {
	mu      sync.Mutex
	channel string
	onPkt   func(pkt TCPPacket)
	onKey   func(channel string)

	seq uint64

	csLoginDone bool
	csBuf       []byte
	csKey       [8]byte

	keyRecovered bool
	scBuf        []byte
	scKey        [8]byte

	scDesynced bool
	csDesynced bool
}

func NewClassicTCPDecoder(channel string, onPkt func(pkt TCPPacket), onKey func(channel string)) *ClassicTCPDecoder {
	return &ClassicTCPDecoder{
		channel: channel,
		onPkt:   onPkt,
		onKey:   onKey,
		csKey:   DefaultDDTKey,
	}
}

func (d *ClassicTCPDecoder) KeyRecovered() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.keyRecovered
}

// FeedCS feeds raw client->server TCP bytes verbatim from the relay.
func (d *ClassicTCPDecoder) FeedCS(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	d.mu.Lock()
	if d.csDesynced {
		d.mu.Unlock()
		return
	}
	d.csBuf = append(d.csBuf, chunk...)
	pkts := d.drainCSLocked()
	d.mu.Unlock()
	d.emitPackets(pkts)
}

// FeedSC feeds raw server->client TCP bytes verbatim from the relay.
func (d *ClassicTCPDecoder) FeedSC(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	d.mu.Lock()
	if d.scDesynced {
		d.mu.Unlock()
		return
	}
	d.scBuf = append(d.scBuf, chunk...)

	justRecovered := false
	if !d.keyRecovered && len(d.scBuf) >= DDTPacketHeaderSize {
		if key, ok := RecoverClassicSessionKey(d.scBuf); ok {
			d.keyRecovered = true
			d.scKey = key
			d.csKey = key
			justRecovered = true
		}
	}

	var pkts []TCPPacket
	if d.keyRecovered {
		pkts = append(pkts, d.drainSCLocked()...)
		// Flush any C->S post-LOGIN packets that arrived before S->C #1 recovered the session key
		if d.csLoginDone && len(d.csBuf) >= DDTPacketHeaderSize {
			pkts = append(pkts, d.drainCSLocked()...)
		}
	}
	d.mu.Unlock()

	if justRecovered && d.onKey != nil {
		d.onKey(d.channel)
	}
	d.emitPackets(pkts)
}

func (d *ClassicTCPDecoder) drainCSLocked() []TCPPacket {
	var out []TCPPacket
	for len(d.csBuf) >= DDTPacketHeaderSize {
		// Packet #1 (LOGIN) uses DefaultDDTKey; subsequent C->S packets wait until S->C #1 recovers sessionKey
		if d.csLoginDone && !d.keyRecovered {
			break
		}
		pkt, consumed, needMore, ok := decodeNextPacket("C->S", d.channel, d.csBuf, &d.csKey, !d.csLoginDone)
		if needMore {
			break
		}
		if !ok {
			d.csDesynced = true
			d.csBuf = nil
			break
		}
		d.seq++
		pkt.Seq = d.seq
		d.csBuf = d.csBuf[consumed:]
		if !d.csLoginDone {
			d.csLoginDone = true
		}
		out = append(out, pkt)
	}
	return out
}

func (d *ClassicTCPDecoder) drainSCLocked() []TCPPacket {
	var out []TCPPacket
	for len(d.scBuf) >= DDTPacketHeaderSize {
		pkt, consumed, needMore, ok := decodeNextPacket("S->C", d.channel, d.scBuf, &d.scKey, false)
		if needMore {
			break
		}
		if !ok {
			d.scDesynced = true
			d.scBuf = nil
			break
		}
		d.seq++
		pkt.Seq = d.seq
		d.scBuf = d.scBuf[consumed:]
		out = append(out, pkt)
	}
	return out
}

func decodeNextPacket(dir, channel string, buf []byte, key *[8]byte, redactPayload bool) (pkt TCPPacket, consumed int, needMore bool, ok bool) {
	if len(buf) < DDTPacketHeaderSize {
		return pkt, 0, true, false
	}
	// Peek header with a copy of key first so partial reads never corrupt key state
	kPeek := *key
	hdr := DecryptClassicRoll(buf[:DDTPacketHeaderSize], &kPeek)
	magic := binary.BigEndian.Uint16(hdr[0:2])
	if magic != DDTPacketMagic {
		return pkt, 0, false, false
	}
	pktLen := int(binary.BigEndian.Uint16(hdr[2:4]))
	if pktLen < DDTPacketHeaderSize || pktLen > maxDDTPacketSize {
		return pkt, 0, false, false
	}
	if len(buf) < pktLen {
		return pkt, 0, true, false
	}

	// Complete packet present: decrypt full packet advancing key in-place
	plain := DecryptClassicRoll(buf[:pktLen], key)
	wantCK := binary.BigEndian.Uint16(plain[4:6])
	code := binary.BigEndian.Uint16(plain[6:8])
	cid := binary.BigEndian.Uint32(plain[8:12])
	ext1 := binary.BigEndian.Uint32(plain[12:16])
	ext2 := binary.BigEndian.Uint32(plain[16:20])

	payloadB64 := ""
	if !redactPayload && !(dir == "C->S" && code == DDTCodeLogin) && pktLen > DDTPacketHeaderSize {
		payloadB64 = base64.StdEncoding.EncodeToString(plain[DDTPacketHeaderSize:pktLen])
	}

	return TCPPacket{
		Direction:  dir,
		Channel:    channel,
		Code:       code,
		CodeHex:    fmt.Sprintf("0x%04X", code),
		Length:     uint16(pktLen),
		ClientID:   cid,
		Extend1:    ext1,
		Extend2:    ext2,
		ChecksumOK: CalcDDTChecksum(plain) == wantCK,
		PayloadB64: payloadB64,
		Timestamp:  time.Now(),
	}, pktLen, false, true
}

func (d *ClassicTCPDecoder) emitPackets(pkts []TCPPacket) {
	if d.onPkt == nil {
		return
	}
	for _, p := range pkts {
		d.onPkt(p)
	}
}
