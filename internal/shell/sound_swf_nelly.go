package shell

/*
 * Pure Go SWF DefineSound extractor & Nellymoser Asao decoder.
 *
 * Nellymoser Asao decoding tables and bit-allocation algorithm are ported from
 * nelly2pcm / FFmpeg (libavcodec/nellymoser.c, libavcodec/nellymoserdec.c),
 * originally licensed under the MIT License:
 *
 * Copyright (c) 2007 a840bda5870ba11f19698ff6eb9581dfb0f95fa5,
 *                    539459aeb7d425140b62a3ec7dbf6dc8e408a306, and
 *                    520e17cd55896441042b14df2566a6eb610ed444
 * Copyright (c) 2007 Loic Minier <lool at dooz.org>, Benjamin Larsson
 *
 * Permission is hereby granted, free of charge, to any person obtaining a
 * copy of this software and associated documentation files (the "Software"),
 * to deal in the Software without restriction, including without limitation
 * the rights to use, copy, modify, merge, publish, distribute, sublicense,
 * and/or sell copies of the Software, and to permit persons to whom the
 * Software is furnished to do so, subject to the following conditions:
 *
 * The above copyright notice and this permission notice shall be included in
 * all copies or substantial portions of the Software.
 */

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"net/url"
	"strings"
	"sync"
)

const (
	defaultClassicFlashSite = "http://ddts-cdnres.aiykj.com/flash/"
	turnAlertSymbolName     = "Sound016"
	turnAlertCacheFilename  = "turn_alert_Sound016.wav"
	maxAudioSWFBytes        = 16 << 20 // 16 MiB compressed safety limit
	maxAudioSWFBodyBytes    = 32 << 20 // 32 MiB decompressed safety limit
)

var (
	nellyDequantTable = [127]float32{
		0.0000000000,
		-0.8472560048, 0.7224709988,
		-1.5247479677, -0.4531480074, 0.3753609955, 1.4717899561,
		-1.9822579622, -1.1929379702, -0.5829370022, -0.0693780035, 0.3909569979, 0.9069200158, 1.4862740040, 2.2215409279,
		-2.3887870312, -1.8067539930, -1.4105420113, -1.0773609877, -0.7995010018, -0.5558109879, -0.3334020078, -0.1324490011,
		0.0568020009, 0.2548770010, 0.4773550034, 0.7386850119, 1.0443060398, 1.3954459429, 1.8098750114, 2.3918759823,
		-2.3893830776, -1.9884680510, -1.7514040470, -1.5643119812, -1.3922129869, -1.2164649963, -1.0469499826, -0.8905100226,
		-0.7645580173, -0.6454579830, -0.5259280205, -0.4059549868, -0.3029719889, -0.2096900046, -0.1239869967, -0.0479229987,
		0.0257730000, 0.1001340002, 0.1737180054, 0.2585540116, 0.3522900045, 0.4569880068, 0.5767750144, 0.7003160119,
		0.8425520062, 1.0093879700, 1.1821349859, 1.3534560204, 1.5320819616, 1.7332619429, 1.9722349644, 2.3978140354,
		-2.5756309032, -2.0573320389, -1.8984919786, -1.7727810144, -1.6662600040, -1.5742180347, -1.4993319511, -1.4316639900,
		-1.3652280569, -1.3000990152, -1.2280930281, -1.1588579416, -1.0921250582, -1.0135740042, -0.9202849865, -0.8287050128,
		-0.7374889851, -0.6447759867, -0.5590940118, -0.4857139885, -0.4110319912, -0.3459700048, -0.2851159871, -0.2341620028,
		-0.1870580018, -0.1442500055, -0.1107169986, -0.0739680007, -0.0365610011, -0.0073290002, 0.0203610007, 0.0479039997,
		0.0751969963, 0.0980999991, 0.1220389977, 0.1458999962, 0.1694349945, 0.1970459968, 0.2252430022, 0.2556869984,
		0.2870100141, 0.3197099864, 0.3525829911, 0.3889069855, 0.4334920049, 0.4769459963, 0.5204820037, 0.5644530058,
		0.6122040153, 0.6685929894, 0.7341650128, 0.8032159805, 0.8784040213, 0.9566209912, 1.0397069454, 1.1293770075,
		1.2211159468, 1.3080279827, 1.4024800062, 1.5056819916, 1.6227730513, 1.7724959850, 1.9430880547, 2.2903931141,
	}

	nellyBandSizes = [23]int{2, 2, 2, 2, 2, 2, 2, 2, 2, 3, 3, 4, 4, 5, 6, 6, 7, 8, 9, 10, 12, 14, 15}

	nellyInitTable = [64]int32{
		3134, 5342, 6870, 7792, 8569, 9185, 9744, 10191, 10631, 11061, 11434, 11770,
		12116, 12513, 12925, 13300, 13674, 14027, 14352, 14716, 15117, 15477, 15824,
		16157, 16513, 16804, 17090, 17401, 17679, 17948, 18238, 18520, 18764, 19078,
		19381, 19640, 19921, 20205, 20500, 20813, 21162, 21465, 21794, 22137, 22453,
		22756, 23067, 23350, 23636, 23926, 24227, 24521, 24819, 25107, 25414, 25730,
		26120, 26497, 26895, 27344, 27877, 28463, 29426, 31355,
	}

	nellyDeltaTable = [32]int32{
		-11725, -9420, -7910, -6801, -5948, -5233, -4599, -4039, -3507, -3030, -2596,
		-2170, -1774, -1383, -1016, -660, -329, -1, 337, 696, 1085, 1512, 1962, 2433,
		2968, 3569, 4314, 5279, 6622, 8154, 10076, 12975,
	}

	nellyTablesOnce sync.Once
	nellyIMDCTCos   [128][128]float32
	nellySine128    [128]float32
)

func initNellyTables() {
	nellyTablesOnce.Do(func() {
		for m := 0; m < 128; m++ {
			nellySine128[m] = float32(math.Sin((float64(m) + 0.5) * math.Pi / 256.0))
			for k := 0; k < 128; k++ {
				angle := (math.Pi / 128.0) * (float64(m) + 128.5) * (float64(k) + 0.5)
				nellyIMDCTCos[m][k] = float32(math.Cos(angle))
			}
		}
	})
}

type nellyBitReader struct {
	data []byte
	pos  int
}

func (r *nellyBitReader) read(n int) uint32 {
	var v uint32
	for i := 0; i < n; i++ {
		byteIdx := r.pos >> 3
		bitIdx := uint(r.pos & 7)
		if byteIdx < len(r.data) {
			v |= uint32((r.data[byteIdx]>>bitIdx)&1) << uint(i)
		}
		r.pos++
	}
	return v
}

func nellySignedShift(i, shift int32) int32 {
	if shift > 0 {
		return int32(uint32(i) << uint(shift))
	}
	return i >> uint(-shift)
}

func nellyClipInt(v, lo, hi int32) int32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func nellyAbsInt32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

func nellyHeadroom(la *int32) int32 {
	if *la == 0 {
		return 31
	}
	a := uint32(nellyAbsInt32(*la))
	log2 := int32(bits.Len32(a) - 1)
	l := 30 - log2
	*la *= 1 << uint(l)
	return l
}

func nellySumBits(sbuf *[128]int16, shift, off int32) int32 {
	var ret int32
	for i := 0; i < 124; i++ {
		b := int32(sbuf[i]) - off
		b = ((b >> uint(shift-1)) + 1) >> 1
		ret += nellyClipInt(b, 0, 6)
	}
	return ret
}

func nellyGetSampleBits(buf *[124]float32, out *[128]int) {
	var sbuf [128]int16
	var maxVal int32
	for i := 0; i < 124; i++ {
		if v := int32(buf[i]); v > maxVal {
			maxVal = v
		}
	}
	shift := int32(-16) + nellyHeadroom(&maxVal)
	var sum int32
	for i := 0; i < 124; i++ {
		s := nellySignedShift(int32(buf[i]), shift)
		s = (3 * s) >> 2
		sbuf[i] = int16(s)
		sum += int32(sbuf[i])
	}
	shift += 11
	shiftSaved := shift
	sum -= 198 << uint(shift)
	shift += nellyHeadroom(&sum)
	smallOff := (4228 * (sum >> 16)) >> 15
	shift = shiftSaved - (19 + shift - 31)
	smallOff = nellySignedShift(smallOff, shift)
	bitsum := nellySumBits(&sbuf, shiftSaved, smallOff)

	if bitsum != 198 {
		off := bitsum - 198
		var sh int32
		for sh = 0; nellyAbsInt32(off) <= 16383; sh++ {
			off *= 2
		}
		off = (off * 4228) >> 15
		sh = shiftSaved - (19 + sh - 15)
		off = nellySignedShift(off, sh)

		var lastOff, lastBitsum int32
		j := 1
		for ; j < 20; j++ {
			lastOff = smallOff
			smallOff += off
			lastBitsum = bitsum
			bitsum = nellySumBits(&sbuf, shiftSaved, smallOff)
			if (bitsum-198)*(lastBitsum-198) <= 0 {
				break
			}
		}
		var bigOff, bigBitsum, smallBitsum int32
		if bitsum > 198 {
			bigOff = smallOff
			smallOff = lastOff
			bigBitsum = bitsum
			smallBitsum = lastBitsum
		} else {
			bigOff = lastOff
			bigBitsum = lastBitsum
			smallBitsum = bitsum
		}
		for bitsum != 198 && j <= 19 {
			off = (bigOff + smallOff) >> 1
			bitsum = nellySumBits(&sbuf, shiftSaved, off)
			if bitsum > 198 {
				bigOff = off
				bigBitsum = bitsum
			} else {
				smallOff = off
				smallBitsum = bitsum
			}
			j++
		}
		if nellyAbsInt32(bigBitsum-198) >= nellyAbsInt32(smallBitsum-198) {
			bitsum = smallBitsum
		} else {
			smallOff = bigOff
			bitsum = bigBitsum
		}
	}
	for i := 0; i < 124; i++ {
		tmp := int32(sbuf[i]) - smallOff
		tmp = ((tmp >> uint(shiftSaved-1)) + 1) >> 1
		out[i] = int(nellyClipInt(tmp, 0, 6))
	}
	if bitsum > 198 {
		var tmp int
		i := 0
		for tmp < 198 && i < 124 {
			tmp += out[i]
			i++
		}
		if i > 0 {
			out[i-1] -= tmp - 198
		}
		for ; i < 124; i++ {
			out[i] = 0
		}
	}
}

// decodeNellymoserPCM decodes raw Flash Nellymoser Asao 64-byte blocks into 16-bit mono PCM samples.
func decodeNellymoserPCM(data []byte, expectedSamples int) []int16 {
	initNellyTables()

	blocks := len(data) / 64
	if blocks <= 0 {
		return nil
	}
	out := make([]int16, 0, blocks*256)
	var prev [128]float32
	var cur [128]float32
	var rng uint32 = 1234567
	const scaleBias = float32(1.0 / (32768.0 * 8.0))
	const sqrt1Over2 = float32(math.Sqrt2 * 0.5)

	for b := 0; b < blocks; b++ {
		blk := data[b*64 : (b+1)*64]
		br := nellyBitReader{data: blk}
		var buf [124]float32
		var pows [124]float32
		val := float32(nellyInitTable[br.read(6)])
		idx := 0
		for band := 0; band < 23; band++ {
			if band > 0 {
				val += float32(nellyDeltaTable[br.read(5)])
			}
			pval := -float32(math.Exp2(float64(val)/2048.0)) * scaleBias
			for j := 0; j < nellyBandSizes[band]; j++ {
				buf[idx] = val
				pows[idx] = pval
				idx++
			}
		}
		var sampleBits [128]int
		nellyGetSampleBits(&buf, &sampleBits)

		for half := 0; half < 2; half++ {
			br2 := nellyBitReader{data: blk, pos: 116 + half*198}
			var spec [128]float32
			for j := 0; j < 124; j++ {
				if sampleBits[j] <= 0 {
					v := sqrt1Over2 * pows[j]
					rng = rng*1664525 + 1013904223
					if (rng >> 31) != 0 {
						v = -v
					}
					spec[j] = v
				} else {
					code := int(br2.read(sampleBits[j]))
					spec[j] = nellyDequantTable[(1<<uint(sampleBits[j]))-1+code] * pows[j]
				}
			}
			for m := 0; m < 128; m++ {
				var sum float32
				row := &nellyIMDCTCos[m]
				for k := 0; k < 124; k++ {
					sum += spec[k] * row[k]
				}
				cur[m] = sum * 0.5
			}
			var pcm [128]float32
			for p := 0; p < 64; p++ {
				s0 := prev[64+p]
				s1 := cur[63-p]
				wi := nellySine128[p]
				wj := nellySine128[127-p]
				pcm[p] = s0*wj - s1*wi
				pcm[127-p] = s0*wi + s1*wj
			}
			prev = cur
			for i := 0; i < 128; i++ {
				v := pcm[i]
				if v > 1.0 {
					v = 1.0
				} else if v < -1.0 {
					v = -1.0
				}
				out = append(out, int16(v*32767.0))
			}
		}
	}
	if expectedSamples > 0 && expectedSamples < len(out) {
		out = out[:expectedSamples]
	}
	return out
}

func encodeMono16WAV(sampleRate int, samples []int16) []byte {
	dataBytes := len(samples) * 2
	buf := make([]byte, 44+dataBytes)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataBytes))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 1)
	binary.LittleEndian.PutUint32(buf[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(buf[28:32], uint32(sampleRate*2))
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataBytes))
	for i, s := range samples {
		binary.LittleEndian.PutUint16(buf[44+i*2:44+i*2+2], uint16(s))
	}
	return buf
}

func isValidWAV(b []byte) bool {
	if len(b) <= 44 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return false
	}
	return true
}

// buildAudioSWFURL resolves "<flashSite>/audio.swf", falling back to the Classic CDN default.
func buildAudioSWFURL(flashSite string) string {
	base := strings.TrimSpace(flashSite)
	if base != "" {
		if u, err := url.Parse(base); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			return strings.TrimRight(base, "/") + "/audio.swf"
		}
	}
	return strings.TrimRight(defaultClassicFlashSite, "/") + "/audio.swf"
}

// extractSWFSoundWAV locates symbolName (e.g. "Sound016") in an FWS/CWS Flash SWF archive
// and decodes its audio payload into a standard 16-bit mono PCM WAV buffer.
func extractSWFSoundWAV(swfBytes []byte, symbolName string) ([]byte, error) {
	if len(swfBytes) < 16 {
		return nil, errors.New("swf too short")
	}
	sig := string(swfBytes[0:3])
	var body []byte
	switch sig {
	case "FWS":
		body = swfBytes[8:]
	case "CWS":
		zr, err := zlib.NewReader(bytes.NewReader(swfBytes[8:]))
		if err != nil {
			return nil, fmt.Errorf("swf zlib init: %w", err)
		}
		var errRead error
		body, errRead = io.ReadAll(io.LimitReader(zr, maxAudioSWFBodyBytes))
		_ = zr.Close()
		if errRead != nil {
			return nil, fmt.Errorf("swf zlib read: %w", errRead)
		}
	default:
		return nil, fmt.Errorf("unsupported swf signature: %q", sig)
	}
	if len(body) < 8 {
		return nil, errors.New("swf body truncated")
	}

	nbits := int(body[0] >> 3)
	rectBytes := (5 + 4*nbits + 7) / 8
	off := rectBytes + 4 // RECT + FrameRate(2) + FrameCount(2)
	if off >= len(body) {
		return nil, errors.New("swf header exceeds body")
	}

	type swfSoundRec struct {
		fmtCode     int
		rate        int
		size16      bool
		stereo      bool
		sampleCount uint32
		payload     []byte
	}
	rates := [4]int{5512, 11025, 22050, 44100}
	sounds := make(map[uint16]swfSoundRec)
	var targetID uint16
	foundSymbol := false

	for off+2 <= len(body) {
		cl := binary.LittleEndian.Uint16(body[off : off+2])
		off += 2
		tagType := cl >> 6
		tagLen := int(cl & 0x3F)
		if tagLen == 0x3F {
			if off+4 > len(body) {
				break
			}
			tagLen = int(binary.LittleEndian.Uint32(body[off : off+4]))
			off += 4
		}
		if tagLen < 0 || off+tagLen > len(body) {
			break
		}
		tagData := body[off : off+tagLen]
		off += tagLen

		if tagType == 0 {
			break
		}
		switch tagType {
		case 14: // DefineSound
			if len(tagData) < 7 {
				continue
			}
			id := binary.LittleEndian.Uint16(tagData[0:2])
			flags := tagData[2]
			sounds[id] = swfSoundRec{
				fmtCode:     int(flags >> 4),
				rate:        rates[(flags>>2)&3],
				size16:      ((flags >> 1) & 1) == 1,
				stereo:      (flags & 1) == 1,
				sampleCount: binary.LittleEndian.Uint32(tagData[3:7]),
				payload:     tagData[7:],
			}
		case 76: // SymbolClass
			if len(tagData) < 2 {
				continue
			}
			cnt := int(binary.LittleEndian.Uint16(tagData[0:2]))
			p := 2
			for i := 0; i < cnt && p+2 <= len(tagData); i++ {
				id := binary.LittleEndian.Uint16(tagData[p : p+2])
				p += 2
				end := p
				for end < len(tagData) && tagData[end] != 0 {
					end++
				}
				if string(tagData[p:end]) == symbolName {
					targetID = id
					foundSymbol = true
				}
				p = end + 1
			}
		}
	}

	if !foundSymbol {
		return nil, fmt.Errorf("symbol %q not found in audio.swf", symbolName)
	}
	rec, ok := sounds[targetID]
	if !ok {
		return nil, fmt.Errorf("DefineSound id=%d for %q missing", targetID, symbolName)
	}

	switch rec.fmtCode {
	case 6: // Nellymoser Asao
		pcm := decodeNellymoserPCM(rec.payload, int(rec.sampleCount))
		if len(pcm) == 0 {
			return nil, fmt.Errorf("decoded empty Nellymoser PCM for %q", symbolName)
		}
		return encodeMono16WAV(rec.rate, pcm), nil
	case 3, 0: // Uncompressed 16-bit mono PCM (LE/NE on x86-64)
		if !rec.size16 || rec.stereo || len(rec.payload) < 2 {
			return nil, fmt.Errorf("unsupported raw PCM layout for %q", symbolName)
		}
		n := len(rec.payload) / 2
		pcm := make([]int16, n)
		for i := 0; i < n; i++ {
			pcm[i] = int16(binary.LittleEndian.Uint16(rec.payload[i*2 : i*2+2]))
		}
		return encodeMono16WAV(rec.rate, pcm), nil
	default:
		return nil, fmt.Errorf("unsupported SWF sound format code %d for %q", rec.fmtCode, symbolName)
	}
}
