package protocol

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/ulikunitz/xz/lzma"
)

var (
	turboSWFMu    sync.RWMutex
	turboSWFCache = make(map[[32]byte][]byte)
)

// PatchDDTLoadingForTurbo transforms an official DDT_Loading.swf (ZWS/CWS/FWS) into an uncompressed
// FWS binary in memory by:
//  1. Adding a tiny public bridge `DataAnalyzer.__ddtTurboDone():void` calling protected `onAnalyzeComplete()`;
//  2. Extending `CompressTextLoader.__onDataLoadComplete` to detect the 4-byte "DDT3" AMF3 magic header,
//     execute C++ AMF3 deserialization (Mode 1 native typed Array / Mode 2 constructor-safe flat rows),
//     and automatically fall back via try/catch to the embedded raw zlib XML on ANY mismatch or runtime error;
//  3. Best-effort neutralizing `LoaderSavingManager` local `.sol` caching (`cacheFile`, `saveFilesToLocal`,
//     `loadCachedFile`, `hasFileToSave`) while keeping `Version`/`parseUpdate`/`applyUpdate` intact, so running
//     DDT_Loading.swf from `127.0.0.1` never hits Flash's 100 KB SharedObject flush(20MB) ENTER_FRAME stall loop
//     or cross-server `files.sol` pollution (all static assets already hit SharedAssetCache over loopback RAM).
//
// Never modifies 2_v3_6_2_u81.png; results are cached by SHA-256 across all workers.
func PatchDDTLoadingForTurbo(rawSWF []byte) ([]byte, error) {
	if len(rawSWF) < 20 {
		return nil, errors.New("swf too short")
	}
	sum := sha256.Sum256(rawSWF)
	turboSWFMu.RLock()
	if cached, ok := turboSWFCache[sum]; ok {
		turboSWFMu.RUnlock()
		return cached, nil
	}
	turboSWFMu.RUnlock()

	fws, err := decompressSWFToFWS(rawSWF)
	if err != nil {
		return nil, fmt.Errorf("decompress swf: %w", err)
	}

	// Skip SWF header: 8 bytes + RECT + FrameRate (2) + FrameCount (2)
	if len(fws) < 16 {
		return nil, errors.New("fws too short")
	}
	nbits := int(fws[8] >> 3)
	rectBytes := (5 + nbits*4 + 7) / 8
	hdrEnd := 8 + rectBytes + 4
	if hdrEnd >= len(fws) {
		return nil, errors.New("invalid swf header")
	}

	var out bytes.Buffer
	out.Grow(len(fws) + 2048)
	out.Write(fws[:hdrEnd])

	var patchedAnalyzer, patchedLoader bool
	p := hdrEnd
	for p+2 <= len(fws) {
		tagStart := p
		hdr := binary.LittleEndian.Uint16(fws[p : p+2])
		tag := hdr >> 6
		length := int(hdr & 0x3F)
		p += 2
		if length == 0x3F {
			if p+4 > len(fws) {
				return nil, errors.New("truncated long swf tag")
			}
			length = int(binary.LittleEndian.Uint32(fws[p : p+4]))
			p += 4
		}
		if p+length > len(fws) {
			return nil, errors.New("truncated swf tag body")
		}
		body := fws[p : p+length]
		p += length

		if tag == 82 && len(body) > 8 {
			nul := bytes.IndexByte(body[4:], 0)
			if nul > 0 {
				name := string(body[4 : 4+nul])
				abcOff := 4 + nul + 1
				switch name {
				case "com/pickgliss/loader/DataAnalyzer":
					newABC, pErr := patchDataAnalyzerABC(body[abcOff:])
					if pErr != nil {
						return nil, fmt.Errorf("patch DataAnalyzer: %w", pErr)
					}
					newBody := append(append([]byte(nil), body[:abcOff]...), newABC...)
					writeSWFLongTag(&out, 82, newBody)
					patchedAnalyzer = true
					continue
				case "com/pickgliss/loader/CompressTextLoader":
					newABC, pErr := patchCompressTextLoaderABC(body[abcOff:])
					if pErr != nil {
						return nil, fmt.Errorf("patch CompressTextLoader: %w", pErr)
					}
					newBody := append(append([]byte(nil), body[:abcOff]...), newABC...)
					writeSWFLongTag(&out, 82, newBody)
					patchedLoader = true
					continue
				case "com/pickgliss/loader/LoaderSavingManager":
					// Best-effort: prevent 127.0.0.1 SharedObject 100KB flush(20MB) ENTER_FRAME stall loop
					// and unbounded _save ByteArray RAM growth without breaking turbo if layout differs.
					if newABC, pErr := patchLoaderSavingManagerABC(body[abcOff:]); pErr == nil {
						newBody := append(append([]byte(nil), body[:abcOff]...), newABC...)
						writeSWFLongTag(&out, 82, newBody)
						continue
					}
				}
			}
		}
		out.Write(fws[tagStart:p])
	}

	if !patchedAnalyzer || !patchedLoader {
		return nil, fmt.Errorf("target ABC tags not found (analyzer=%v loader=%v)", patchedAnalyzer, patchedLoader)
	}
	res := out.Bytes()
	binary.LittleEndian.PutUint32(res[4:8], uint32(len(res)))

	turboSWFMu.Lock()
	if len(turboSWFCache) >= 4 {
		clear(turboSWFCache)
	}
	turboSWFCache[sum] = res
	turboSWFMu.Unlock()
	return res, nil
}

func decompressSWFToFWS(raw []byte) ([]byte, error) {
	sig := string(raw[:3])
	switch sig {
	case "FWS":
		cp := make([]byte, len(raw))
		copy(cp, raw)
		return cp, nil
	case "CWS":
		zr, err := zlib.NewReader(bytes.NewReader(raw[8:]))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		body, err := io.ReadAll(zr)
		if err != nil {
			return nil, err
		}
		out := make([]byte, 8+len(body))
		copy(out[:3], "FWS")
		copy(out[3:8], raw[3:8])
		copy(out[8:], body)
		binary.LittleEndian.PutUint32(out[4:8], uint32(len(out)))
		return out, nil
	case "ZWS":
		if len(raw) < 17 {
			return nil, errors.New("truncated ZWS header")
		}
		// ZWS layout: [0..3]="ZWS", [3]=ver, [4..8]=uncompLen, [8..12]=compLen, [12..17]=5-byte LZMA props, [17..]=LZMA stream
		// Standard .lzma header = 5-byte props + 8-byte little-endian uncompressed size (0xFF*8 = EOS stream).
		lzmaHdr := make([]byte, 13)
		copy(lzmaHdr[:5], raw[12:17])
		for i := 5; i < 13; i++ {
			lzmaHdr[i] = 0xFF
		}
		lr, err := lzma.NewReader(io.MultiReader(bytes.NewReader(lzmaHdr), bytes.NewReader(raw[17:])))
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(lr)
		if err != nil {
			return nil, err
		}
		out := make([]byte, 8+len(body))
		copy(out[:3], "FWS")
		copy(out[3:8], raw[3:8])
		copy(out[8:], body)
		binary.LittleEndian.PutUint32(out[4:8], uint32(len(out)))
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported SWF signature %q", sig)
	}
}

func writeSWFLongTag(w *bytes.Buffer, tag uint16, body []byte) {
	var hdr [6]byte
	binary.LittleEndian.PutUint16(hdr[0:2], (tag<<6)|0x3F)
	binary.LittleEndian.PutUint32(hdr[2:6], uint32(len(body)))
	w.Write(hdr[:])
	w.Write(body)
}

// ---------------- Minimal Pure-Go AVM2 ABC Parser & Rebuilder ----------------

type abcNamespace struct {
	kind byte
	name uint32
}

type abcMultiname struct {
	raw     []byte
	kind    byte
	nsIdx   uint32
	nameIdx uint32
}

type abcMethodBody struct {
	methodIdx      uint32
	maxStack       uint32
	localCount     uint32
	initScopeDepth uint32
	maxScopeDepth  uint32
	code           []byte
	exceptionsRaw  []byte // raw exception_count + exceptions
	traitsRaw      []byte // raw trait_count + traits
}

type abcParsed struct {
	versionRaw    [4]byte
	ints          []uint32
	uints         []uint32
	doublesCount  uint32
	doublesRaw    []byte
	strs          []string // 1-indexed logically; slice[0] is index 1
	nss           []abcNamespace
	nsSets        [][]uint32
	mns           []abcMultiname
	methodsRaw    []byte // starts right after methods count? No, raw method entries
	methodCount   uint32
	metadataRaw   []byte
	instancesRaw  []byte // full class_count + instances section
	classesRaw    []byte
	scriptsRaw    []byte
	bodies        []abcMethodBody
}

func abcReadU30(b []byte, p int) (uint32, int, error) {
	var res uint32
	var shift uint
	for i := 0; i < 5; i++ {
		if p >= len(b) {
			return 0, p, errors.New("abc u30 eof")
		}
		x := b[p]
		p++
		res |= uint32(x&0x7F) << shift
		if x&0x80 == 0 {
			return res, p, nil
		}
		shift += 7
	}
	return 0, p, errors.New("abc u30 overflow")
}

func abcWriteU30(w *bytes.Buffer, v uint32) {
	for {
		b := byte(v & 0x7F)
		v >>= 7
		if v != 0 {
			w.WriteByte(b | 0x80)
		} else {
			w.WriteByte(b)
			return
		}
	}
}

func abcSkipTraits(b []byte, p int) (int, error) {
	tc, p, err := abcReadU30(b, p)
	if err != nil {
		return p, err
	}
	for i := uint32(0); i < tc; i++ {
		if _, p, err = abcReadU30(b, p); err != nil {
			return p, err
		}
		if p >= len(b) {
			return p, errors.New("trait kind eof")
		}
		k := b[p]
		p++
		kt := k & 0x0F
		switch kt {
		case 0, 6: // Slot, Const
			if _, p, err = abcReadU30(b, p); err != nil {
				return p, err
			}
			if _, p, err = abcReadU30(b, p); err != nil {
				return p, err
			}
			var vi uint32
			if vi, p, err = abcReadU30(b, p); err != nil {
				return p, err
			}
			if vi != 0 {
				p++
			}
		case 1, 2, 3, 4, 5: // Method, Getter, Setter, Class, Function
			if _, p, err = abcReadU30(b, p); err != nil {
				return p, err
			}
			if _, p, err = abcReadU30(b, p); err != nil {
				return p, err
			}
		default:
			return p, fmt.Errorf("unknown trait kind %d", kt)
		}
		if k&0x40 != 0 {
			var mc uint32
			if mc, p, err = abcReadU30(b, p); err != nil {
				return p, err
			}
			for j := uint32(0); j < mc; j++ {
				if _, p, err = abcReadU30(b, p); err != nil {
					return p, err
				}
			}
		}
	}
	return p, nil
}

func parseABC(b []byte) (*abcParsed, error) {
	if len(b) < 8 {
		return nil, errors.New("abc too short")
	}
	a := &abcParsed{}
	copy(a.versionRaw[:], b[:4])
	p := 4
	var err error
	var cnt uint32

	if cnt, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	for i := uint32(1); i < cnt; i++ {
		var v uint32
		if v, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		a.ints = append(a.ints, v)
	}

	if cnt, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	for i := uint32(1); i < cnt; i++ {
		var v uint32
		if v, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		a.uints = append(a.uints, v)
	}

	if cnt, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	a.doublesCount = cnt
	if cnt > 1 {
		n := int(cnt-1) * 8
		if p+n > len(b) {
			return nil, errors.New("doubles eof")
		}
		a.doublesRaw = append([]byte(nil), b[p:p+n]...)
		p += n
	}

	if cnt, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	for i := uint32(1); i < cnt; i++ {
		var l uint32
		if l, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if p+int(l) > len(b) {
			return nil, errors.New("string eof")
		}
		a.strs = append(a.strs, string(b[p:p+int(l)]))
		p += int(l)
	}

	if cnt, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	for i := uint32(1); i < cnt; i++ {
		if p >= len(b) {
			return nil, errors.New("ns eof")
		}
		k := b[p]
		p++
		var ni uint32
		if ni, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		a.nss = append(a.nss, abcNamespace{kind: k, name: ni})
	}

	if cnt, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	for i := uint32(1); i < cnt; i++ {
		var c uint32
		if c, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		set := make([]uint32, c)
		for j := uint32(0); j < c; j++ {
			if set[j], p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
		}
		a.nsSets = append(a.nsSets, set)
	}

	if cnt, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	for i := uint32(1); i < cnt; i++ {
		s0 := p
		if p >= len(b) {
			return nil, errors.New("mn eof")
		}
		k := b[p]
		p++
		var nsi, ni uint32
		switch k {
		case 7, 13: // QName, QNameA
			if nsi, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
			if ni, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
		case 15, 16: // RTQName, RTQNameA
			if ni, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
		case 17, 18: // RTQNameL, RTQNameLA
		case 9, 14: // Multiname, MultinameA
			if ni, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
			if _, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
		case 27, 28: // MultinameL, MultinameLA
			if _, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
		case 29: // TypeName
			if _, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
			var pc uint32
			if pc, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
			for j := uint32(0); j < pc; j++ {
				if _, p, err = abcReadU30(b, p); err != nil {
					return nil, err
				}
			}
		default:
			return nil, fmt.Errorf("unknown multiname kind %d", k)
		}
		a.mns = append(a.mns, abcMultiname{
			raw:     append([]byte(nil), b[s0:p]...),
			kind:    k,
			nsIdx:   nsi,
			nameIdx: ni,
		})
	}

	// Methods
	if a.methodCount, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	mStart := p
	for i := uint32(0); i < a.methodCount; i++ {
		var pc uint32
		if pc, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if _, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		for j := uint32(0); j < pc; j++ {
			if _, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
		}
		if _, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if p >= len(b) {
			return nil, errors.New("method flags eof")
		}
		fl := b[p]
		p++
		if fl&0x08 != 0 {
			var oc uint32
			if oc, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
			for j := uint32(0); j < oc; j++ {
				if _, p, err = abcReadU30(b, p); err != nil {
					return nil, err
				}
				p++
			}
		}
		if fl&0x80 != 0 {
			for j := uint32(0); j < pc; j++ {
				if _, p, err = abcReadU30(b, p); err != nil {
					return nil, err
				}
			}
		}
	}
	a.methodsRaw = append([]byte(nil), b[mStart:p]...)

	// Metadata
	mdStart := p
	var mdc uint32
	if mdc, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	for i := uint32(0); i < mdc; i++ {
		if _, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		var ic2 uint32
		if ic2, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		for j := uint32(0); j < ic2; j++ {
			if _, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
			if _, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
		}
	}
	a.metadataRaw = append([]byte(nil), b[mdStart:p]...)

	// Instances
	instStart := p
	var cc uint32
	if cc, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	for i := uint32(0); i < cc; i++ {
		if _, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if _, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if p >= len(b) {
			return nil, errors.New("inst flags eof")
		}
		fl := b[p]
		p++
		if fl&0x08 != 0 {
			if _, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
		}
		var ifc uint32
		if ifc, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		for j := uint32(0); j < ifc; j++ {
			if _, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
		}
		if _, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if p, err = abcSkipTraits(b, p); err != nil {
			return nil, err
		}
	}
	a.instancesRaw = append([]byte(nil), b[instStart:p]...)

	// Classes
	clsStart := p
	for i := uint32(0); i < cc; i++ {
		if _, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if p, err = abcSkipTraits(b, p); err != nil {
			return nil, err
		}
	}
	a.classesRaw = append([]byte(nil), b[clsStart:p]...)

	// Scripts
	scrStart := p
	var sc2 uint32
	if sc2, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	for i := uint32(0); i < sc2; i++ {
		if _, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if p, err = abcSkipTraits(b, p); err != nil {
			return nil, err
		}
	}
	a.scriptsRaw = append([]byte(nil), b[scrStart:p]...)

	// Method bodies
	var mbc uint32
	if mbc, p, err = abcReadU30(b, p); err != nil {
		return nil, err
	}
	for i := uint32(0); i < mbc; i++ {
		var mb abcMethodBody
		if mb.methodIdx, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if mb.maxStack, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if mb.localCount, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if mb.initScopeDepth, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if mb.maxScopeDepth, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		var cl uint32
		if cl, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		if p+int(cl) > len(b) {
			return nil, errors.New("body code eof")
		}
		mb.code = append([]byte(nil), b[p:p+int(cl)]...)
		p += int(cl)
		excStart := p
		var ec uint32
		if ec, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		for j := uint32(0); j < ec; j++ {
			for k := 0; k < 5; k++ {
				if _, p, err = abcReadU30(b, p); err != nil {
					return nil, err
				}
			}
		}
		mb.exceptionsRaw = append([]byte(nil), b[excStart:p]...)
		trStart := p
		if p, err = abcSkipTraits(b, p); err != nil {
			return nil, err
		}
		mb.traitsRaw = append([]byte(nil), b[trStart:p]...)
		a.bodies = append(a.bodies, mb)
	}
	return a, nil
}

func (a *abcParsed) addString(s string) uint32 {
	for i, existing := range a.strs {
		if existing == s {
			return uint32(i + 1)
		}
	}
	a.strs = append(a.strs, s)
	return uint32(len(a.strs))
}

func (a *abcParsed) addNamespace(kind byte, name string) uint32 {
	si := a.addString(name)
	for i, ns := range a.nss {
		if ns.kind == kind && ns.name == si {
			return uint32(i + 1)
		}
	}
	a.nss = append(a.nss, abcNamespace{kind: kind, name: si})
	return uint32(len(a.nss))
}

func (a *abcParsed) addQName(nsKind byte, nsName, name string) uint32 {
	nsi := a.addNamespace(nsKind, nsName)
	ni := a.addString(name)
	for i, mn := range a.mns {
		if mn.kind == 0x07 && mn.nsIdx == nsi && mn.nameIdx == ni {
			return uint32(i + 1)
		}
	}
	var rb bytes.Buffer
	rb.WriteByte(0x07)
	abcWriteU30(&rb, nsi)
	abcWriteU30(&rb, ni)
	a.mns = append(a.mns, abcMultiname{
		raw:     rb.Bytes(),
		kind:    0x07,
		nsIdx:   nsi,
		nameIdx: ni,
	})
	return uint32(len(a.mns))
}

func (a *abcParsed) addPublicQName(pkg, name string) uint32 {
	return a.addQName(0x16, pkg, name)
}

func (a *abcParsed) addMultinameL() uint32 {
	// MultinameL with empty public namespace set ([ns("")]) for dynamic obj[key] indexing
	pubNS := a.addNamespace(0x16, "")
	nsSetIdx := uint32(0)
	for i, s := range a.nsSets {
		if len(s) == 1 && s[0] == pubNS {
			nsSetIdx = uint32(i + 1)
			break
		}
	}
	if nsSetIdx == 0 {
		a.nsSets = append(a.nsSets, []uint32{pubNS})
		nsSetIdx = uint32(len(a.nsSets))
	}
	for i, mn := range a.mns {
		if mn.kind == 0x1B && len(mn.raw) >= 2 {
			// Check existing MultinameL using nsSetIdx
			var rb bytes.Buffer
			rb.WriteByte(0x1B)
			abcWriteU30(&rb, nsSetIdx)
			if bytes.Equal(mn.raw, rb.Bytes()) {
				return uint32(i + 1)
			}
		}
	}
	var rb bytes.Buffer
	rb.WriteByte(0x1B)
	abcWriteU30(&rb, nsSetIdx)
	a.mns = append(a.mns, abcMultiname{raw: rb.Bytes(), kind: 0x1B})
	return uint32(len(a.mns))
}

func (a *abcParsed) findQNameByName(name string) uint32 {
	for i, mn := range a.mns {
		if mn.kind == 0x07 && mn.nameIdx > 0 && int(mn.nameIdx) <= len(a.strs) {
			if a.strs[mn.nameIdx-1] == name {
				return uint32(i + 1)
			}
		}
	}
	return 0
}

func (a *abcParsed) encode() []byte {
	var w bytes.Buffer
	w.Write(a.versionRaw[:])
	if len(a.ints) > 0 {
		abcWriteU30(&w, uint32(len(a.ints)+1))
		for _, v := range a.ints {
			abcWriteU30(&w, v)
		}
	} else {
		abcWriteU30(&w, 0)
	}
	if len(a.uints) > 0 {
		abcWriteU30(&w, uint32(len(a.uints)+1))
		for _, v := range a.uints {
			abcWriteU30(&w, v)
		}
	} else {
		abcWriteU30(&w, 0)
	}
	abcWriteU30(&w, a.doublesCount)
	w.Write(a.doublesRaw)

	abcWriteU30(&w, uint32(len(a.strs)+1))
	for _, s := range a.strs {
		abcWriteU30(&w, uint32(len(s)))
		w.WriteString(s)
	}
	abcWriteU30(&w, uint32(len(a.nss)+1))
	for _, ns := range a.nss {
		w.WriteByte(ns.kind)
		abcWriteU30(&w, ns.name)
	}
	if len(a.nsSets) > 0 {
		abcWriteU30(&w, uint32(len(a.nsSets)+1))
		for _, set := range a.nsSets {
			abcWriteU30(&w, uint32(len(set)))
			for _, it := range set {
				abcWriteU30(&w, it)
			}
		}
	} else {
		abcWriteU30(&w, 0)
	}
	abcWriteU30(&w, uint32(len(a.mns)+1))
	for _, mn := range a.mns {
		w.Write(mn.raw)
	}

	abcWriteU30(&w, a.methodCount)
	w.Write(a.methodsRaw)
	w.Write(a.metadataRaw)
	w.Write(a.instancesRaw)
	w.Write(a.classesRaw)
	w.Write(a.scriptsRaw)

	abcWriteU30(&w, uint32(len(a.bodies)))
	for _, mb := range a.bodies {
		abcWriteU30(&w, mb.methodIdx)
		abcWriteU30(&w, mb.maxStack)
		abcWriteU30(&w, mb.localCount)
		abcWriteU30(&w, mb.initScopeDepth)
		abcWriteU30(&w, mb.maxScopeDepth)
		abcWriteU30(&w, uint32(len(mb.code)))
		w.Write(mb.code)
		w.Write(mb.exceptionsRaw)
		w.Write(mb.traitsRaw)
	}
	return w.Bytes()
}

// ---------------- Label-Based AVM2 Bytecode Assembler ----------------

type abcFixup struct {
	pos   int // start of 3-byte s24 operand
	label string
}

type abcAsm struct {
	buf    bytes.Buffer
	labels map[string]int
	fixups []abcFixup
}

func newABCAsm() *abcAsm {
	return &abcAsm{labels: make(map[string]int, 16)}
}

func (g *abcAsm) Pos() int             { return g.buf.Len() }
func (g *abcAsm) Label(name string)    { g.labels[name] = g.buf.Len() }
func (g *abcAsm) Op(b ...byte)         { g.buf.Write(b) }
func (g *abcAsm) Raw(b []byte)         { g.buf.Write(b) }
func (g *abcAsm) U30(v uint32)         { abcWriteU30(&g.buf, v) }
func (g *abcAsm) OpU30(op byte, v uint32) {
	g.buf.WriteByte(op)
	abcWriteU30(&g.buf, v)
}
func (g *abcAsm) OpU30Arg(op byte, mn, argc uint32) {
	g.buf.WriteByte(op)
	abcWriteU30(&g.buf, mn)
	abcWriteU30(&g.buf, argc)
}
func (g *abcAsm) Jump(op byte, label string) {
	g.buf.WriteByte(op)
	pos := g.buf.Len()
	g.buf.Write([]byte{0, 0, 0})
	g.fixups = append(g.fixups, abcFixup{pos: pos, label: label})
}
func (g *abcAsm) GetLocal(idx uint32) {
	switch idx {
	case 0:
		g.Op(0xD0)
	case 1:
		g.Op(0xD1)
	case 2:
		g.Op(0xD2)
	case 3:
		g.Op(0xD3)
	default:
		g.OpU30(0x62, idx)
	}
}
func (g *abcAsm) SetLocal(idx uint32) {
	switch idx {
	case 0:
		g.Op(0xD4)
	case 1:
		g.Op(0xD5)
	case 2:
		g.Op(0xD6)
	case 3:
		g.Op(0xD7)
	default:
		g.OpU30(0x63, idx)
	}
}
func (g *abcAsm) Build() ([]byte, error) {
	out := append([]byte(nil), g.buf.Bytes()...)
	for _, fx := range g.fixups {
		target, ok := g.labels[fx.label]
		if !ok {
			return nil, fmt.Errorf("undefined abc label %q", fx.label)
		}
		// AVM2 jump offset is relative to the instruction AFTER the 3-byte s24 operand.
		delta := target - (fx.pos + 3)
		if delta < -(1<<23) || delta >= (1<<23) {
			return nil, fmt.Errorf("abc jump out of s24 range: %d", delta)
		}
		u := uint32(delta)
		out[fx.pos] = byte(u & 0xFF)
		out[fx.pos+1] = byte((u >> 8) & 0xFF)
		out[fx.pos+2] = byte((u >> 16) & 0xFF)
	}
	return out, nil
}

// ---------------- Patch 1: DataAnalyzer.__ddtTurboDone() ----------------

func patchDataAnalyzerABC(rawABC []byte) ([]byte, error) {
	a, err := parseABC(rawABC)
	if err != nil {
		return nil, err
	}
	mnOnComplete := a.findQNameByName("onAnalyzeComplete")
	mnVoid := a.addPublicQName("", "void")
	if mnOnComplete == 0 {
		return nil, errors.New("DataAnalyzer missing onAnalyzeComplete")
	}
	mnTurboDone := a.addPublicQName("", "__ddtTurboDone")
	strTurboDone := a.addString("__ddtTurboDone")

	// Append new method_info: 0 params, return void, name="__ddtTurboDone", flags=0
	newMethodIdx := a.methodCount
	a.methodCount++
	var mi bytes.Buffer
	abcWriteU30(&mi, 0) // param_count
	abcWriteU30(&mi, mnVoid)
	abcWriteU30(&mi, strTurboDone)
	mi.WriteByte(0x00) // flags
	a.methodsRaw = append(a.methodsRaw, mi.Bytes()...)

	// Append Method trait for __ddtTurboDone to instance[0] (DataAnalyzer)
	// instancesRaw starts with class_count (must be 1), then instance[0] ending with trait_count + traits.
	inst := a.instancesRaw
	cc, p, err := abcReadU30(inst, 0)
	if err != nil || cc != 1 {
		return nil, fmt.Errorf("unexpected DataAnalyzer class count %d", cc)
	}
	// Skip name, super_name, flags, optional protectedNs, interfaces, iinit to reach traits_count
	if _, p, err = abcReadU30(inst, p); err != nil {
		return nil, err
	}
	if _, p, err = abcReadU30(inst, p); err != nil {
		return nil, err
	}
	fl := inst[p]
	p++
	if fl&0x08 != 0 {
		if _, p, err = abcReadU30(inst, p); err != nil {
			return nil, err
		}
	}
	var ifc uint32
	if ifc, p, err = abcReadU30(inst, p); err != nil {
		return nil, err
	}
	for j := uint32(0); j < ifc; j++ {
		if _, p, err = abcReadU30(inst, p); err != nil {
			return nil, err
		}
	}
	if _, p, err = abcReadU30(inst, p); err != nil {
		return nil, err
	}
	tcPos := p
	tc, afterTC, err := abcReadU30(inst, p)
	if err != nil {
		return nil, err
	}
	var newInst bytes.Buffer
	newInst.Write(inst[:tcPos])
	abcWriteU30(&newInst, tc+1)
	newInst.Write(inst[afterTC:])
	// Append new Method trait: name=mnTurboDone, kind=1 (Trait_Method), disp_id=0, method=newMethodIdx
	abcWriteU30(&newInst, mnTurboDone)
	newInst.WriteByte(0x01)
	abcWriteU30(&newInst, 0)
	abcWriteU30(&newInst, newMethodIdx)
	a.instancesRaw = newInst.Bytes()

	// Append method body: getlocal_0; pushscope; findpropstrict onAnalyzeComplete; callpropvoid onAnalyzeComplete, 0; returnvoid
	g := newABCAsm()
	g.Op(0xD0, 0x30)
	g.OpU30(0x5D, mnOnComplete)
	g.OpU30Arg(0x4F, mnOnComplete, 0)
	g.Op(0x47)
	code, err := g.Build()
	if err != nil {
		return nil, err
	}
	isd := uint32(0)
	msd := uint32(1)
	if len(a.bodies) > 0 {
		isd = a.bodies[0].initScopeDepth
		msd = a.bodies[0].maxScopeDepth
		if msd < isd+1 {
			msd = isd + 1
		}
	}
	a.bodies = append(a.bodies, abcMethodBody{
		methodIdx:      newMethodIdx,
		maxStack:       2,
		localCount:     1,
		initScopeDepth: isd,
		maxScopeDepth:  msd,
		code:           code,
		exceptionsRaw:  []byte{0x00},
		traitsRaw:      []byte{0x00},
	})
	return a.encode(), nil
}

// ---------------- Patch 2: CompressTextLoader.__onDataLoadComplete ----------------

func patchCompressTextLoaderABC(rawABC []byte) ([]byte, error) {
	a, err := parseABC(rawABC)
	if err != nil {
		return nil, err
	}
	if len(a.bodies) == 0 {
		return nil, errors.New("CompressTextLoader has no method bodies")
	}

	// Verify expected stock __onDataLoadComplete structure in body[0]
	mnRemoveEvent := a.findQNameByName("removeEvent")
	mnLoader := a.findQNameByName("_loader")
	mnClose := a.findQNameByName("close")
	mnData := a.findQNameByName("data")
	mnByteArray := a.findQNameByName("ByteArray")
	mnUncompress := a.findQNameByName("uncompress")
	mnPosition := a.findQNameByName("position")
	mnBytesAvail := a.findQNameByName("bytesAvailable")
	mnReadUTF := a.findQNameByName("readUTFBytes")
	mnDecompText := a.findQNameByName("_deComressedText")
	mnAnalyzer := a.findQNameByName("analyzer")
	mnFireComplete := a.findQNameByName("fireCompleteEvent")
	mnAnalyzeComp := a.findQNameByName("analyzeCompleteCall")
	mnFireErr := a.findQNameByName("fireErrorEvent")
	mnAnalyzeErr := a.findQNameByName("analyzeErrorCall")
	mnAnalyze := a.findQNameByName("analyze")
	for _, req := range []uint32{
		mnRemoveEvent, mnLoader, mnClose, mnData, mnByteArray, mnUncompress,
		mnPosition, mnBytesAvail, mnReadUTF, mnDecompText, mnAnalyzer,
		mnFireComplete, mnAnalyzeComp, mnFireErr, mnAnalyzeErr, mnAnalyze,
	} {
		if req == 0 {
			return nil, errors.New("CompressTextLoader multiname signature mismatch")
		}
	}

	// Add Flash stdlib + dynamic property multinames needed by Turbo AMF3 decoder
	mnReadObj := a.addPublicQName("", "readObject")
	mnGQC := a.addPublicQName("flash.utils", "getQualifiedClassName")
	mnGDN := a.addPublicQName("flash.utils", "getDefinitionByName")
	mnRegAlias := a.addPublicQName("flash.net", "registerClassAlias")
	mnError := a.addPublicQName("", "Error")
	mnHasOwn := a.addPublicQName("", "hasOwnProperty")
	mnPush := a.addPublicQName("", "push")
	mnLength := a.addPublicQName("", "length")
	mnAdd := a.addPublicQName("", "add")
	mnTurboDone := a.addPublicQName("", "__ddtTurboDone")
	mnMNL := a.addMultinameL()

	// Compact package field names: m, ac, ic, dc, df, al, kf, ib, ks, rs, fb
	mnM := a.addPublicQName("", "m")
	mnAC := a.addPublicQName("", "ac")
	mnIC := a.addPublicQName("", "ic")
	mnDC := a.addPublicQName("", "dc")
	mnDF := a.addPublicQName("", "df")
	mnAL := a.addPublicQName("", "al")
	mnKF := a.addPublicQName("", "kf")
	mnIB := a.addPublicQName("", "ib")
	mnKS := a.addPublicQName("", "ks")
	mnRS := a.addPublicQName("", "rs")
	mnFB := a.addPublicQName("", "fb")
	strErrCls := a.addString("turbo_cls_mismatch")

	// Local registers:
	//  0: this
	//  1: event
	//  2: b (ByteArray)
	//  3: pkg (Object)
	//  4: an (DataAnalyzer)
	//  5: dictCls (Class)
	//  6: itemCls (Class)
	//  7: d (DictionaryData)
	//  8: arr / ks
	//  9: kf / rs
	// 10: n / sample
	// 11: i / vk
	// 12: it / vi
	// 13: kn / rn
	// 14: k / vkn
	// 15: ri
	// 16: row
	// 17: obj
	// 18: j
	// 19: val
	g := newABCAsm()
	// Prologue: removeEvent(); _loader.close(); b = _loader.data as ByteArray;
	g.Op(0xD0, 0x30) // getlocal_0; pushscope
	g.OpU30(0x5D, mnRemoveEvent)
	g.OpU30Arg(0x4F, mnRemoveEvent, 0)
	g.OpU30(0x60, mnLoader)
	g.OpU30Arg(0x4F, mnClose, 0)
	g.OpU30(0x60, mnLoader)
	g.OpU30(0x66, mnData)
	g.OpU30(0x80, mnByteArray)
	g.SetLocal(2)

	// Check 4-byte magic "DDT3": b.bytesAvailable > 4 && b[0]==0x44 && b[1]==0x44 && b[2]==0x54 && b[3]==0x33
	g.GetLocal(2)
	g.OpU30(0x66, mnBytesAvail)
	g.Op(0x24, 4)
	g.Jump(0x16, "stock_xml") // ifle stock_xml
	for i, want := range TurboAMF3Magic {
		g.GetLocal(2)
		g.Op(0x24, byte(i))
		g.OpU30(0x66, mnMNL)
		g.Op(0x24, want)
		g.Jump(0x14, "stock_xml") // ifne stock_xml
	}

	// Turbo AMF3 path: b.position = 4; pkg = b.readObject();
	g.GetLocal(2)
	g.Op(0x24, 4)
	g.OpU30(0x61, mnPosition)
	g.GetLocal(2)
	g.OpU30Arg(0x46, mnReadObj, 0)
	g.SetLocal(3)

	// an = analyzer; if (!an) { fireCompleteEvent(); return; }
	g.OpU30(0x60, mnAnalyzer)
	g.SetLocal(4)
	g.GetLocal(4)
	g.Jump(0x12, "fire_complete")
	g.GetLocal(4)
	g.OpU30(0x60, mnFireComplete)
	g.OpU30(0x61, mnAnalyzeComp)
	g.GetLocal(4)
	g.OpU30(0x60, mnFireErr)
	g.OpU30(0x61, mnAnalyzeErr)

	// --- try { ---
	g.Label("try_start")
	// if (getQualifiedClassName(an) != pkg.ac) throw new Error("turbo_cls_mismatch");
	g.OpU30(0x5D, mnGQC)
	g.GetLocal(4)
	g.OpU30Arg(0x46, mnGQC, 1)
	g.GetLocal(3)
	g.OpU30(0x66, mnAC)
	g.Jump(0x13, "cls_ok") // ifeq cls_ok
	g.OpU30(0x5D, mnError)
	g.OpU30(0x2C, strErrCls)
	g.OpU30Arg(0x4A, mnError, 1) // constructprop Error, 1
	g.Op(0x03)                   // throw

	g.Label("cls_ok")
	// dictCls = getDefinitionByName(pkg.dc); itemCls = getDefinitionByName(pkg.ic); d = new dictCls();
	g.OpU30(0x5D, mnGDN)
	g.GetLocal(3)
	g.OpU30(0x66, mnDC)
	g.OpU30Arg(0x46, mnGDN, 1)
	g.SetLocal(5)

	g.OpU30(0x5D, mnGDN)
	g.GetLocal(3)
	g.OpU30(0x66, mnIC)
	g.OpU30Arg(0x46, mnGDN, 1)
	g.SetLocal(6)

	g.GetLocal(5)
	g.OpU30(0x42, 0) // construct 0
	g.SetLocal(7)

	// if (pkg.m != 1) goto mode2
	g.GetLocal(3)
	g.OpU30(0x66, mnM)
	g.Op(0x24, 1)
	g.Jump(0x14, "mode2")

	// ---- Mode 1: registerClassAlias(pkg.al, itemCls); ib = pkg.ib; ib.position=0; arr = ib.readObject(); ----
	g.OpU30(0x5D, mnRegAlias)
	g.GetLocal(3)
	g.OpU30(0x66, mnAL)
	g.GetLocal(6)
	g.OpU30Arg(0x4F, mnRegAlias, 2)

	g.GetLocal(3)
	g.OpU30(0x66, mnIB)
	g.Op(0x2A) // dup
	g.Op(0x24, 0)
	g.OpU30(0x61, mnPosition)
	g.OpU30Arg(0x46, mnReadObj, 0)
	g.SetLocal(8) // arr

	g.GetLocal(3)
	g.OpU30(0x66, mnKF)
	g.SetLocal(9) // kf

	g.GetLocal(8)
	g.OpU30(0x66, mnLength)
	g.Op(0x73) // convert_i
	g.SetLocal(10) // n
	g.Op(0x24, 0)
	g.SetLocal(11) // i = 0

	g.Label("m1_loop")
	g.Op(0x09) // OP_label required by Tamarin AVM2 verifier for backward jump targets
	g.GetLocal(11)
	g.GetLocal(10)
	g.Jump(0x18, "finish_turbo") // ifge finish_turbo
	// it = arr[i]; d.add(it[kf], it); i++;
	g.GetLocal(8)
	g.GetLocal(11)
	g.OpU30(0x66, mnMNL)
	g.SetLocal(12)
	g.GetLocal(7)
	g.GetLocal(12)
	g.GetLocal(9)
	g.OpU30(0x66, mnMNL)
	g.GetLocal(12)
	g.OpU30Arg(0x4F, mnAdd, 2)
	g.OpU30(0xC2, 11) // inclocal_i 11
	g.Jump(0x10, "m1_loop")

	// ---- Mode 2: 2-arg constructor flat AMF3 rows (ShopItemInfo) ----
	g.Label("mode2")
	g.GetLocal(3)
	g.OpU30(0x66, mnKS)
	g.SetLocal(8) // ks
	g.GetLocal(3)
	g.OpU30(0x66, mnRS)
	g.SetLocal(9) // rs

	// sample = new itemCls(0, 0); vk = []; vi = [];
	g.GetLocal(6)
	g.Op(0x24, 0)
	g.Op(0x24, 0)
	g.OpU30(0x42, 2)
	g.SetLocal(10)
	g.OpU30(0x56, 0) // newarray 0
	g.SetLocal(11)   // vk
	g.OpU30(0x56, 0) // newarray 0
	g.SetLocal(12)   // vi

	// kn = ks.length; k = 0;
	g.GetLocal(8)
	g.OpU30(0x66, mnLength)
	g.Op(0x73)
	g.SetLocal(13)
	g.Op(0x24, 0)
	g.SetLocal(14)

	g.Label("m2_key_loop")
	g.Op(0x09) // OP_label required by Tamarin AVM2 verifier for backward jump targets
	g.GetLocal(14)
	g.GetLocal(13)
	g.Jump(0x18, "m2_rows_init") // ifge
	// if (sample.hasOwnProperty(ks[k])) { vk.push(ks[k]); vi.push(k + 2); }
	g.GetLocal(10)
	g.GetLocal(8)
	g.GetLocal(14)
	g.OpU30(0x66, mnMNL)
	g.OpU30Arg(0x46, mnHasOwn, 1)
	g.Jump(0x12, "m2_key_next") // iffalse
	g.GetLocal(11)
	g.GetLocal(8)
	g.GetLocal(14)
	g.OpU30(0x66, mnMNL)
	g.OpU30Arg(0x4F, mnPush, 1)
	g.GetLocal(12)
	g.GetLocal(14)
	g.Op(0x24, 2)
	g.Op(0xC5) // add_i
	g.OpU30Arg(0x4F, mnPush, 1)
	g.Label("m2_key_next")
	g.OpU30(0xC2, 14) // inclocal_i 14
	g.Jump(0x10, "m2_key_loop")

	// rn = rs.length; vkn = vk.length; ri = 0;
	g.Label("m2_rows_init")
	g.GetLocal(9)
	g.OpU30(0x66, mnLength)
	g.Op(0x73)
	g.SetLocal(13) // rn
	g.GetLocal(11)
	g.OpU30(0x66, mnLength)
	g.Op(0x73)
	g.SetLocal(14) // vkn
	g.Op(0x24, 0)
	g.SetLocal(15) // ri

	g.Label("m2_row_loop")
	g.Op(0x09) // OP_label required by Tamarin AVM2 verifier for backward jump targets
	g.GetLocal(15)
	g.GetLocal(13)
	g.Jump(0x18, "finish_turbo") // ifge
	// row = rs[ri]; obj = new itemCls(row[0], row[1]);
	g.GetLocal(9)
	g.GetLocal(15)
	g.OpU30(0x66, mnMNL)
	g.SetLocal(16) // row

	g.GetLocal(6)
	g.GetLocal(16)
	g.Op(0x24, 0)
	g.OpU30(0x66, mnMNL)
	g.GetLocal(16)
	g.Op(0x24, 1)
	g.OpU30(0x66, mnMNL)
	g.OpU30(0x42, 2)
	g.SetLocal(17) // obj

	// j = 0; while (j < vkn) { val = row[vi[j]]; if (val !== undefined) obj[vk[j]] = val; j++; }
	g.Op(0x24, 0)
	g.SetLocal(18)
	g.Label("m2_col_loop")
	g.Op(0x09) // OP_label required by Tamarin AVM2 verifier for backward jump targets
	g.GetLocal(18)
	g.GetLocal(14)
	g.Jump(0x18, "m2_row_add") // ifge
	g.GetLocal(16)
	g.GetLocal(12)
	g.GetLocal(18)
	g.OpU30(0x66, mnMNL)
	g.OpU30(0x66, mnMNL)
	g.SetLocal(19) // val
	g.GetLocal(19)
	g.Op(0x21) // pushundefined
	g.Jump(0x19, "m2_col_next") // ifstricteq -> skip undefined
	g.GetLocal(17)
	g.GetLocal(11)
	g.GetLocal(18)
	g.OpU30(0x66, mnMNL)
	g.GetLocal(19)
	g.OpU30(0x61, mnMNL) // obj[vk[j]] = val
	g.Label("m2_col_next")
	g.OpU30(0xC2, 18) // inclocal_i 18
	g.Jump(0x10, "m2_col_loop")

	// d.add(row[0], obj); ri++;
	g.Label("m2_row_add")
	g.GetLocal(7)
	g.GetLocal(16)
	g.Op(0x24, 0)
	g.OpU30(0x66, mnMNL)
	g.GetLocal(17)
	g.OpU30Arg(0x4F, mnAdd, 2)
	g.OpU30(0xC2, 15) // inclocal_i 15
	g.Jump(0x10, "m2_row_loop")

	// ---- Assign an[pkg.df] = d; an.__ddtTurboDone(); return; ----
	g.Label("finish_turbo")
	g.GetLocal(4)
	g.GetLocal(3)
	g.OpU30(0x66, mnDF)
	g.GetLocal(7)
	g.OpU30(0x61, mnMNL)
	g.GetLocal(4)
	g.OpU30Arg(0x4F, mnTurboDone, 0)
	g.Op(0x47) // returnvoid
	g.Label("try_end")

	// ---- catch (e:*): restore scope & fall back seamlessly to raw zlib XML in pkg.fb ----
	g.Label("catch_handler")
	g.Op(0x29)       // pop exception
	g.Op(0xD0, 0x30) // getlocal_0; pushscope
	g.GetLocal(3)
	g.OpU30(0x66, mnFB)
	g.OpU30(0x80, mnByteArray)
	g.Op(0x2A) // dup
	g.Op(0x24, 0)
	g.OpU30(0x61, mnPosition)
	g.SetLocal(2) // b = fb

	// ---- 100% stock CompressTextLoader XML uncompress + analyze path ----
	g.Label("stock_xml")
	g.GetLocal(2)
	g.OpU30Arg(0x4F, mnUncompress, 0)
	g.GetLocal(2)
	g.Op(0x24, 0)
	g.OpU30(0x61, mnPosition)
	g.GetLocal(2)
	g.GetLocal(2)
	g.OpU30(0x66, mnBytesAvail)
	g.OpU30Arg(0x46, mnReadUTF, 1)
	g.OpU30(0x5E, mnDecompText)
	g.Op(0x2B) // swap
	g.OpU30(0x61, mnDecompText)
	g.OpU30(0x60, mnAnalyzer)
	g.Jump(0x12, "fire_complete")
	g.OpU30(0x60, mnAnalyzer)
	g.OpU30(0x60, mnFireComplete)
	g.OpU30(0x61, mnAnalyzeComp)
	g.OpU30(0x60, mnAnalyzer)
	g.OpU30(0x60, mnFireErr)
	g.OpU30(0x61, mnAnalyzeErr)
	g.OpU30(0x60, mnAnalyzer)
	g.OpU30(0x60, mnDecompText)
	g.OpU30Arg(0x4F, mnAnalyze, 1)
	g.Op(0x47)

	g.Label("fire_complete")
	g.OpU30(0x5D, mnFireComplete)
	g.OpU30Arg(0x4F, mnFireComplete, 0)
	g.Op(0x47)

	newCode, err := g.Build()
	if err != nil {
		return nil, err
	}

	// Build 1 exception_info covering [try_start, try_end) -> catch_handler (exc_type=0 '*', var_name=0)
	var exc bytes.Buffer
	abcWriteU30(&exc, 1)
	abcWriteU30(&exc, uint32(g.labels["try_start"]))
	abcWriteU30(&exc, uint32(g.labels["try_end"]))
	abcWriteU30(&exc, uint32(g.labels["catch_handler"]))
	abcWriteU30(&exc, 0)
	abcWriteU30(&exc, 0)

	a.bodies[0].code = newCode
	a.bodies[0].maxStack = 10
	a.bodies[0].localCount = 22
	if a.bodies[0].maxScopeDepth < a.bodies[0].initScopeDepth+1 {
		a.bodies[0].maxScopeDepth = a.bodies[0].initScopeDepth + 1
	}
	a.bodies[0].exceptionsRaw = exc.Bytes()
	return a.encode(), nil
}

// ---------------- Patch 3: LoaderSavingManager (127.0.0.1 SOL Loop Guard) ----------------

// patchLoaderSavingManagerABC replaces the four `.sol` local-cache read/write entry points on
// `com.pickgliss.loader::LoaderSavingManager` while preserving `setup`, `loadFilesInLocal`,
// `parseUpdate`, `applyUpdate`, `Version`, and `VersionStr` completely untouched:
//   - `cacheFile(url, data, ...) : void`       -> `returnvoid` (prevents unbounded `_save` ByteArray RAM retention)
//   - `saveFilesToLocal() : void`              -> `returnvoid` (prevents `ENTER_FRAME -> _so.flush(20MB)` UI stall loop)
//   - `loadCachedFile(url, ...) : ByteArray`   -> `pushnull; returnvalue` (bypasses slow/cross-server 127.0.0.1 `.sol` I/O)
//   - `get hasFileToSave() : Boolean`          -> `pushfalse; returnvalue` (never reports dirty pending `.sol` writes)
func patchLoaderSavingManagerABC(rawABC []byte) ([]byte, error) {
	a, err := parseABC(rawABC)
	if err != nil {
		return nil, err
	}
	cc, _, err := abcReadU30(a.instancesRaw, 0)
	if err != nil || cc == 0 {
		return nil, errors.New("LoaderSavingManager missing class_count")
	}

	type traitKey struct {
		name string
		kind byte // 1=Method, 2=Getter, 3=Setter
	}
	staticMethods := make(map[traitKey]uint32, 32)

	b := a.classesRaw
	p := 0
	for i := uint32(0); i < cc; i++ {
		// Skip cinit
		if _, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		var tc uint32
		if tc, p, err = abcReadU30(b, p); err != nil {
			return nil, err
		}
		for t := uint32(0); t < tc; t++ {
			var mnIdx uint32
			if mnIdx, p, err = abcReadU30(b, p); err != nil {
				return nil, err
			}
			if p >= len(b) {
				return nil, errors.New("class trait kind eof")
			}
			k := b[p]
			p++
			kt := k & 0x0F
			switch kt {
			case 0, 6: // Slot, Const
				if _, p, err = abcReadU30(b, p); err != nil {
					return nil, err
				}
				if _, p, err = abcReadU30(b, p); err != nil {
					return nil, err
				}
				var vi uint32
				if vi, p, err = abcReadU30(b, p); err != nil {
					return nil, err
				}
				if vi != 0 {
					p++
				}
			case 1, 2, 3, 4, 5: // Method, Getter, Setter, Class, Function
				if _, p, err = abcReadU30(b, p); err != nil {
					return nil, err
				}
				var idx uint32
				if idx, p, err = abcReadU30(b, p); err != nil {
					return nil, err
				}
				if (kt == 1 || kt == 2) && mnIdx > 0 && int(mnIdx) <= len(a.mns) {
					mn := a.mns[mnIdx-1]
					if mn.kind == 0x07 && mn.nameIdx > 0 && int(mn.nameIdx) <= len(a.strs) {
						staticMethods[traitKey{name: a.strs[mn.nameIdx-1], kind: kt}] = idx
					}
				}
			default:
				return nil, fmt.Errorf("unknown class trait kind %d", kt)
			}
			if k&0x40 != 0 {
				var mc uint32
				if mc, p, err = abcReadU30(b, p); err != nil {
					return nil, err
				}
				for j := uint32(0); j < mc; j++ {
					if _, p, err = abcReadU30(b, p); err != nil {
						return nil, err
					}
				}
			}
		}
	}

	bodyByMethod := make(map[uint32]int, len(a.bodies))
	for i := range a.bodies {
		bodyByMethod[a.bodies[i].methodIdx] = i
	}

	patchBody := func(name string, kind byte, code []byte) bool {
		midx, ok := staticMethods[traitKey{name: name, kind: kind}]
		if !ok {
			return false
		}
		bi, ok := bodyByMethod[midx]
		if !ok {
			return false
		}
		a.bodies[bi].code = append([]byte(nil), code...)
		if a.bodies[bi].maxStack < 1 {
			a.bodies[bi].maxStack = 1
		}
		a.bodies[bi].exceptionsRaw = []byte{0x00}
		a.bodies[bi].traitsRaw = []byte{0x00}
		return true
	}

	patchedCache := patchBody("cacheFile", 1, []byte{0x47})              // returnvoid
	patchedSave := patchBody("saveFilesToLocal", 1, []byte{0x47})      // returnvoid
	_ = patchBody("loadCachedFile", 1, []byte{0x20, 0x48})             // pushnull; returnvalue
	_ = patchBody("hasFileToSave", 2, []byte{0x27, 0x48})              // pushfalse; returnvalue

	if !patchedCache || !patchedSave {
		return nil, fmt.Errorf("LoaderSavingManager expected methods missing (cacheFile=%v saveFilesToLocal=%v)", patchedCache, patchedSave)
	}
	return a.encode(), nil
}
