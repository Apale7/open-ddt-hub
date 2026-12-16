package protocol

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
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
	PayloadRaw []byte    `json:"-"`                     // zero-copy raw payload bytes for in-process trackers
	Timestamp  time.Time `json:"timestamp"`
}

// HasPayload reports whether this packet carries non-empty payload bytes (raw or base64).
func (p TCPPacket) HasPayload() bool {
	return len(p.PayloadRaw) > 0 || p.PayloadB64 != ""
}

// PayloadBytes returns the raw packet payload without base64 decoding when PayloadRaw is populated,
// falling back to decoding PayloadB64 for JSON-deserialized or unit-test packets.
func (p TCPPacket) PayloadBytes() ([]byte, bool) {
	if len(p.PayloadRaw) > 0 {
		return p.PayloadRaw, true
	}
	if p.PayloadB64 == "" {
		return nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(p.PayloadB64)
	if err != nil || len(raw) == 0 {
		return nil, false
	}
	return raw, true
}

// MarshalJSON lazily populates payload_b64 from PayloadRaw when streaming packets as JSON (e.g. raw-stream SSE),
// keeping the live TCP hot path free of unnecessary base64 encoding.
func (p TCPPacket) MarshalJSON() ([]byte, error) {
	type tcpPacketJSON TCPPacket
	out := tcpPacketJSON(p)
	if out.PayloadB64 == "" && len(out.PayloadRaw) > 0 {
		out.PayloadB64 = base64.StdEncoding.EncodeToString(out.PayloadRaw)
	}
	return json.Marshal(out)
}

var precomputedDDTCodeHex = func() [1024]string {
	var tbl [1024]string
	for i := range tbl {
		tbl[i] = fmt.Sprintf("0x%04X", i)
	}
	return tbl
}()

func formatDDTCodeHex(code uint16) string {
	if int(code) < len(precomputedDDTCodeHex) {
		return precomputedDDTCodeHex[code]
	}
	return fmt.Sprintf("0x%04X", code)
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

func calcDDTChecksumSplit(hdr, payload []byte) uint16 {
	var sum uint32 = 0x77
	for i := 6; i < len(hdr); i++ {
		sum += uint32(hdr[i])
	}
	for _, b := range payload {
		sum += uint32(b)
	}
	return uint16(sum & 0x7F7F)
}

// decryptClassicRollInto decrypts enc into dst (len(dst) >= len(enc)) and mutates key in-place.
func decryptClassicRollInto(dst, enc []byte, key *[8]byte) {
	if len(enc) == 0 {
		return
	}
	dst[0] = enc[0] ^ key[0]
	for i := 1; i < len(enc); i++ {
		prev := enc[i-1]
		slot := i & 7
		k := (key[slot] + prev) ^ byte(i)
		key[slot] = k
		dst[i] = (enc[i] - prev) ^ k
	}
}

// decryptClassicRollTailInto continues decryption from byte offset startIdx (>= 1) into dst,
// given the immediately preceding ciphertext byte prevEnc and the rolling key state at startIdx.
func decryptClassicRollTailInto(dst, encTail []byte, prevEnc byte, startIdx int, key *[8]byte) {
	prev := prevEnc
	for j, cur := range encTail {
		idx := startIdx + j
		slot := idx & 7
		k := (key[slot] + prev) ^ byte(idx)
		key[slot] = k
		dst[j] = (cur - prev) ^ k
		prev = cur
	}
}

// DecryptClassicRoll decrypts a single Classic DDTank packet using the 8-byte rolling cipher
// and mutates key in-place for the next packet.
func DecryptClassicRoll(enc []byte, key *[8]byte) []byte {
	out := make([]byte, len(enc))
	decryptClassicRollInto(out, enc, key)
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
	skipBase64 bool
}

// SetSkipBase64 disables eager base64 string encoding on decoded TCPPackets when in-process
// trackers read PayloadRaw directly (TCPPacket.MarshalJSON still encodes payload_b64 lazily).
func (d *ClassicTCPDecoder) SetSkipBase64(skip bool) {
	d.mu.Lock()
	d.skipBase64 = skip
	d.mu.Unlock()
}

func compactStreamBuf(buf []byte, consumed int) []byte {
	rem := len(buf) - consumed
	if rem <= 0 {
		return buf[:0]
	}
	// Shift remaining partial packet bytes back to index 0 so the backing array is reused
	// across the entire session instead of drifting and reallocating.
	copy(buf, buf[consumed:])
	return buf[:rem]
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
	now := time.Now()
	d.mu.Lock()
	if d.csDesynced {
		d.mu.Unlock()
		return
	}
	d.csBuf = append(d.csBuf, chunk...)
	pkts := d.drainCSLocked(now)
	// Only one packet can be needed to finish LOGIN. Bound any further
	// client backlog while waiting for the first server packet.
	if !d.keyRecovered && len(d.csBuf) > maxDDTPacketSize {
		d.csDesynced = true
		d.csBuf = nil
	}
	d.mu.Unlock()
	d.emitPackets(pkts)
}

// FeedSC feeds raw server->client TCP bytes verbatim from the relay.
func (d *ClassicTCPDecoder) FeedSC(chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	now := time.Now()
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
		} else if len(d.scBuf) >= maxDDTPacketSize {
			// The first packet must be complete by now. More bytes cannot
			// fix its header or checksum. Stop observing, keep relaying.
			d.scDesynced, d.csDesynced = true, true
			d.scBuf, d.csBuf = nil, nil
		}
	}

	var stackBuf [8]TCPPacket
	pkts := stackBuf[:0]
	if d.keyRecovered {
		pkts = d.drainSCLockedInto(pkts, now)
		// Flush any C->S post-LOGIN packets that arrived before S->C #1 recovered the session key
		if d.csLoginDone && len(d.csBuf) >= DDTPacketHeaderSize {
			pkts = d.drainCSLockedInto(pkts, now)
		}
	}
	d.mu.Unlock()

	if justRecovered && d.onKey != nil {
		d.onKey(d.channel)
	}
	d.emitPackets(pkts)
}

func (d *ClassicTCPDecoder) drainCSLocked(now time.Time) []TCPPacket {
	var stackBuf [8]TCPPacket
	return d.drainCSLockedInto(stackBuf[:0], now)
}

func (d *ClassicTCPDecoder) drainCSLockedInto(out []TCPPacket, now time.Time) []TCPPacket {
	off := 0
	for len(d.csBuf)-off >= DDTPacketHeaderSize {
		// Packet #1 (LOGIN) uses DefaultDDTKey; subsequent C->S packets wait until S->C #1 recovers sessionKey
		if d.csLoginDone && !d.keyRecovered {
			break
		}
		pkt, consumed, needMore, ok := decodeNextPacket("C->S", d.channel, d.csBuf[off:], &d.csKey, !d.csLoginDone, d.skipBase64, now)
		if needMore {
			break
		}
		if !ok {
			d.csDesynced = true
			d.csBuf = nil
			return out
		}
		d.seq++
		pkt.Seq = d.seq
		off += consumed
		if !d.csLoginDone {
			d.csLoginDone = true
		}
		out = append(out, pkt)
	}
	if off > 0 {
		d.csBuf = compactStreamBuf(d.csBuf, off)
	}
	return out
}

func (d *ClassicTCPDecoder) drainSCLockedInto(out []TCPPacket, now time.Time) []TCPPacket {
	off := 0
	for len(d.scBuf)-off >= DDTPacketHeaderSize {
		pkt, consumed, needMore, ok := decodeNextPacket("S->C", d.channel, d.scBuf[off:], &d.scKey, false, d.skipBase64, now)
		if needMore {
			break
		}
		if !ok {
			d.scDesynced = true
			d.scBuf = nil
			return out
		}
		d.seq++
		pkt.Seq = d.seq
		off += consumed
		out = append(out, pkt)
	}
	if off > 0 {
		d.scBuf = compactStreamBuf(d.scBuf, off)
	}
	return out
}

func decodeNextPacket(dir, channel string, buf []byte, key *[8]byte, redactPayload, skipBase64 bool, now time.Time) (pkt TCPPacket, consumed int, needMore bool, ok bool) {
	if len(buf) < DDTPacketHeaderSize {
		return pkt, 0, true, false
	}
	// Peek header into stack array with a copy of key first so partial reads never allocate or corrupt key state.
	kPeek := *key
	var hdr [DDTPacketHeaderSize]byte
	decryptClassicRollInto(hdr[:], buf[:DDTPacketHeaderSize], &kPeek)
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

	wantCK := binary.BigEndian.Uint16(hdr[4:6])
	code := binary.BigEndian.Uint16(hdr[6:8])
	cid := binary.BigEndian.Uint32(hdr[8:12])
	ext1 := binary.BigEndian.Uint32(hdr[12:16])
	ext2 := binary.BigEndian.Uint32(hdr[16:20])

	payloadLen := pktLen - DDTPacketHeaderSize
	var payloadBuf []byte
	if payloadLen > 0 {
		// Continue decrypting ONLY the tail bytes [20:pktLen] without re-decrypting the 20-byte header.
		if payloadLen <= 256 && (redactPayload || (dir == "C->S" && code == DDTCodeLogin)) {
			var scratch [256]byte
			payloadBuf = scratch[:payloadLen]
		} else {
			payloadBuf = make([]byte, payloadLen)
		}
		decryptClassicRollTailInto(payloadBuf, buf[DDTPacketHeaderSize:pktLen], buf[DDTPacketHeaderSize-1], DDTPacketHeaderSize, &kPeek)
	}
	*key = kPeek

	var payloadRaw []byte
	payloadB64 := ""
	if payloadLen > 0 && !redactPayload && !(dir == "C->S" && code == DDTCodeLogin) {
		payloadRaw = payloadBuf
		if !skipBase64 {
			payloadB64 = base64.StdEncoding.EncodeToString(payloadRaw)
		}
	}

	return TCPPacket{
		Direction:  dir,
		Channel:    channel,
		Code:       code,
		CodeHex:    formatDDTCodeHex(code),
		Length:     uint16(pktLen),
		ClientID:   cid,
		Extend1:    ext1,
		Extend2:    ext2,
		ChecksumOK: calcDDTChecksumSplit(hdr[:], payloadBuf) == wantCK,
		PayloadB64: payloadB64,
		PayloadRaw: payloadRaw,
		Timestamp:  now,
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
