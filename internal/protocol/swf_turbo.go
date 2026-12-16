package protocol

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/ulikunitz/xz/lzma"
)

const maxDecompressedSWFBytes = 16 << 20 // 16 MiB hard decompression ceiling

//go:embed as3/MailFocus.abc
var mailFocusABC []byte

// DDTPatchOptions controls which in-memory AVM2 bytecode patches are applied to DDT_Loading.swf.
type DDTPatchOptions struct {
	DisableSOLCache bool // Neutralize LoaderSavingManager .sol asset caching (cacheFile/saveFilesToLocal/loadCachedFile/hasFileToSave)
	EnableTurboAMF3 bool // Inject DataAnalyzer.__ddtTurboDone + CompressTextLoader DDT3 AMF3 fast path
}

// DDTPatchResult summarizes the produced FWS SWF binary and which patch features succeeded.
type DDTPatchResult struct {
	Bytes          []byte
	SOLDisabled    bool
	TurboActive    bool
	StageRefLocked bool
}

type turboSWFCacheKey struct {
	sum        [32]byte
	disableSOL bool
	turboAMF3  bool
	bootOnly   bool
}

var (
	turboSWFMu    sync.RWMutex
	turboSWFCache = make(map[turboSWFCacheKey]*DDTPatchResult)
)

func lookupOrBuildTurboSWF(rawSWF []byte, ck turboSWFCacheKey, build func() (*DDTPatchResult, error)) (*DDTPatchResult, error) {
	turboSWFMu.RLock()
	if cached, ok := turboSWFCache[ck]; ok && cached != nil {
		turboSWFMu.RUnlock()
		return cached, nil
	}
	turboSWFMu.RUnlock()

	res, err := build()
	if err != nil {
		return nil, err
	}

	turboSWFMu.Lock()
	if len(turboSWFCache) >= 8 {
		clear(turboSWFCache)
	}
	turboSWFCache[ck] = res
	turboSWFMu.Unlock()
	return res, nil
}

// PatchBootLoaderSOL inspects Loading.swf (which runs first in ApplicationDomain.currentDomain and
// otherwise shadows DDT_Loading.swf's LoaderSavingManager) and neutralizes LoaderSavingManager if present.
// Valid SWFs that do not embed LoaderSavingManager are returned intact with SOLDisabled=false.
func PatchBootLoaderSOL(rawSWF []byte) (*DDTPatchResult, error) {
	if len(rawSWF) < 20 {
		return nil, errors.New("boot swf too short")
	}
	ck := turboSWFCacheKey{
		sum:        sha256.Sum256(rawSWF),
		disableSOL: true,
		bootOnly:   true,
	}
	return lookupOrBuildTurboSWF(rawSWF, ck, func() (*DDTPatchResult, error) {
		fws, err := decompressSWFToFWS(rawSWF)
		if err != nil {
			return nil, fmt.Errorf("decompress boot swf: %w", err)
		}
		res, err := applyDDTLoadingPatchesToFWS(fws, true, false, false)
		if err != nil {
			return nil, err
		}
		if !res.SOLDisabled {
			return &DDTPatchResult{Bytes: rawSWF, SOLDisabled: false}, nil
		}
		return res, nil
	})
}

// PatchDDTLoadingForTurbo transforms an official DDT_Loading.swf (ZWS/CWS/FWS) into an uncompressed
// FWS binary in memory with both Turbo AMF3 and LoaderSavingManager SOL-disable patches verified.
// Never modifies 2_v3_6_2_u81.png; results are cached by SHA-256 + options across all workers.
func PatchDDTLoadingForTurbo(rawSWF []byte) ([]byte, error) {
	res, err := PatchDDTLoading(rawSWF, DDTPatchOptions{
		DisableSOLCache: true,
		EnableTurboAMF3: true,
	})
	if err != nil {
		return nil, err
	}
	if !res.TurboActive {
		return nil, errors.New("turbo AMF3 patch did not activate")
	}
	return res.Bytes, nil
}

// PatchDDTLoading transforms an official DDT_Loading.swf into an uncompressed FWS binary in memory
// according to opts. When DisableSOLCache is requested, failure to patch all 4 LoaderSavingManager
// entry points returns an error (fail-closed, never silent). When both DisableSOLCache and
// EnableTurboAMF3 are requested and only AMF3 fails, it cleanly re-patches from raw FWS in
// SOL-only mode so no half-patched DataAnalyzer/CompressTextLoader tags remain.
func PatchDDTLoading(rawSWF []byte, opts DDTPatchOptions) (*DDTPatchResult, error) {
	if len(rawSWF) < 20 {
		return nil, errors.New("swf too short")
	}
	if !opts.DisableSOLCache && !opts.EnableTurboAMF3 {
		return nil, errors.New("no DDT_Loading patch options enabled")
	}
	ck := turboSWFCacheKey{
		sum:        sha256.Sum256(rawSWF),
		disableSOL: opts.DisableSOLCache,
		turboAMF3:  opts.EnableTurboAMF3,
	}
	return lookupOrBuildTurboSWF(rawSWF, ck, func() (*DDTPatchResult, error) {
		fws, err := decompressSWFToFWS(rawSWF)
		if err != nil {
			return nil, fmt.Errorf("decompress swf: %w", err)
		}

		res, err := applyDDTLoadingPatchesToFWS(fws, opts.DisableSOLCache, opts.DisableSOLCache, opts.EnableTurboAMF3)
		if err != nil && opts.DisableSOLCache && opts.EnableTurboAMF3 {
			// Cleanly fall back to SOL-only from pristine FWS so no partial DataAnalyzer/CompressTextLoader patch survives.
			if solRes, solErr := applyDDTLoadingPatchesToFWS(fws, true, true, false); solErr == nil {
				res = solRes
				err = nil
			}
		}
		if err != nil {
			return nil, err
		}
		return res, nil
	})
}

func applyDDTLoadingPatchesToFWS(fws []byte, wantSOL, requireSOL, wantTurbo bool) (*DDTPatchResult, error) {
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

	var patchedAnalyzer, patchedLoader, patchedLSM, patchedStageRef bool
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
					if wantTurbo {
						newABC, pErr := patchDataAnalyzerABC(body[abcOff:])
						if pErr != nil {
							return nil, fmt.Errorf("patch DataAnalyzer: %w", pErr)
						}
						newBody := append(append([]byte(nil), body[:abcOff]...), newABC...)
						writeSWFLongTag(&out, 82, newBody)
						patchedAnalyzer = true
						continue
					}
				case "com/pickgliss/loader/CompressTextLoader":
					if wantTurbo {
						newABC, pErr := patchCompressTextLoaderABC(body[abcOff:])
						if pErr != nil {
							return nil, fmt.Errorf("patch CompressTextLoader: %w", pErr)
						}
						newBody := append(append([]byte(nil), body[:abcOff]...), newABC...)
						writeSWFLongTag(&out, 82, newBody)
						patchedLoader = true
						continue
					}
				case "Loading", "DDT_Loading":
					if wantSOL {
						abc := body[abcOff:]
						if scaled, err := patchBootStageScaleABC(abc); err == nil {
							abc = scaled
						}
						// Only the Turbo game loader, including its AMF3 fallback.
						// Leave the boot movie and the original game assets alone.
						if requireSOL && name == "DDT_Loading" {
							if patched, ok := patchMailFocusABC(abc); ok {
								writeSWFLongTag(&out, 82, append([]byte("\x01\x00\x00\x00ddthub/MailFocus\x00"), mailFocusABC...))
								abc = patched
							}
						}
						writeSWFLongTag(&out, 82, append(body[:abcOff:abcOff], abc...))
						continue
					}
				case "com/pickgliss/toplevel/StageReferance":
					if wantSOL && requireSOL {
						if newABC, pErr := patchStageReferanceABC(body[abcOff:]); pErr == nil {
							newBody := append(append([]byte(nil), body[:abcOff]...), newABC...)
							writeSWFLongTag(&out, 82, newBody)
							patchedStageRef = true
							continue
						}
					}
				case "com/pickgliss/loader/LoaderManager":
					if wantSOL && requireSOL {
						if newABC, pErr := patchLoaderManagerABC(body[abcOff:]); pErr == nil {
							newBody := append(append([]byte(nil), body[:abcOff]...), newABC...)
							writeSWFLongTag(&out, 82, newBody)
							continue
						}
					}
				case "com/pickgliss/loader/LoaderSavingManager":
					if wantSOL {
						newABC, pErr := patchLoaderSavingManagerABC(body[abcOff:])
						if pErr != nil {
							return nil, fmt.Errorf("patch LoaderSavingManager: %w", pErr)
						}
						newBody := append(append([]byte(nil), body[:abcOff]...), newABC...)
						writeSWFLongTag(&out, 82, newBody)
						patchedLSM = true
						continue
					}
				}
			}
		}
		out.Write(fws[tagStart:p])
	}

	if requireSOL && !patchedLSM {
		return nil, errors.New("target ABC tag LoaderSavingManager not found")
	}
	if wantTurbo && (!patchedAnalyzer || !patchedLoader) {
		return nil, fmt.Errorf("target turbo ABC tags not found (analyzer=%v loader=%v)", patchedAnalyzer, patchedLoader)
	}
	resBytes := out.Bytes()
	binary.LittleEndian.PutUint32(resBytes[4:8], uint32(len(resBytes)))
	return &DDTPatchResult{
		Bytes:          resBytes,
		SOLDisabled:    patchedLSM,
		TurboActive:    wantTurbo && patchedAnalyzer && patchedLoader,
		StageRefLocked: patchedStageRef,
	}, nil
}

func decompressSWFToFWS(raw []byte) ([]byte, error) {
	sig := string(raw[:3])
	switch sig {
	case "FWS":
		if len(raw) > maxDecompressedSWFBytes {
			return nil, errors.New("fws exceeds max size limit")
		}
		cp := make([]byte, len(raw))
		copy(cp, raw)
		return cp, nil
	case "CWS":
		zr, err := zlib.NewReader(bytes.NewReader(raw[8:]))
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		body, err := io.ReadAll(io.LimitReader(zr, maxDecompressedSWFBytes+1))
		if err != nil {
			return nil, err
		}
		if len(body) > maxDecompressedSWFBytes {
			return nil, errors.New("cws decompressed size exceeds limit")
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
		body, err := io.ReadAll(io.LimitReader(lr, maxDecompressedSWFBytes+1))
		if err != nil {
			return nil, err
		}
		if len(body) > maxDecompressedSWFBytes {
			return nil, errors.New("zws decompressed size exceeds limit")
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

func (a *abcParsed) addInt(v uint32) uint32 {
	for i, existing := range a.ints {
		if existing == v {
			return uint32(i + 1)
		}
	}
	a.ints = append(a.ints, v)
	return uint32(len(a.ints))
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

type abcTraitKey struct {
	name string
	kind byte // 1=Method, 2=Getter, 3=Setter
}

func (a *abcParsed) resolveMultinameName(mn abcMultiname) string {
	if mn.nameIdx > 0 && int(mn.nameIdx) <= len(a.strs) {
		return a.strs[mn.nameIdx-1]
	}
	return ""
}

func (a *abcParsed) collectMethodTraitsBlock(b []byte, p int, record bool, dst map[abcTraitKey]uint32) (int, error) {
	tc, p, err := abcReadU30(b, p)
	if err != nil {
		return p, err
	}
	for t := uint32(0); t < tc; t++ {
		var mnIdx uint32
		if mnIdx, p, err = abcReadU30(b, p); err != nil {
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
				if p >= len(b) {
					return p, errors.New("trait vkind eof")
				}
				p++
			}
		case 1, 2, 3, 4, 5: // Method, Getter, Setter, Class, Function
			if _, p, err = abcReadU30(b, p); err != nil {
				return p, err
			}
			var idx uint32
			if idx, p, err = abcReadU30(b, p); err != nil {
				return p, err
			}
			if record && (kt == 1 || kt == 2) && mnIdx > 0 && int(mnIdx) <= len(a.mns) {
				mn := a.mns[mnIdx-1]
				if nm := a.resolveMultinameName(mn); nm != "" && (mn.kind == 0x07 || mn.kind == 0x0D) {
					dst[abcTraitKey{name: nm, kind: kt}] = idx
				}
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

// findInstanceClassIndex locates the exact class index and instance method traits in instancesRaw matching (pkgName, className).
func (a *abcParsed) findInstanceClassIndex(wantPkg, wantName string) (uint32, uint32, map[abcTraitKey]uint32, bool, error) {
	b := a.instancesRaw
	cc, p, err := abcReadU30(b, 0)
	if err != nil || cc == 0 {
		return 0, 0, nil, false, errors.New("ABC missing class_count")
	}
	instMethods := make(map[abcTraitKey]uint32, 16)
	for i := uint32(0); i < cc; i++ {
		var nameIdx uint32
		if nameIdx, p, err = abcReadU30(b, p); err != nil {
			return 0, cc, nil, false, err
		}
		if _, p, err = abcReadU30(b, p); err != nil {
			return 0, cc, nil, false, err
		}
		if p >= len(b) {
			return 0, cc, nil, false, errors.New("instance flags eof")
		}
		fl := b[p]
		p++
		if fl&0x08 != 0 {
			if _, p, err = abcReadU30(b, p); err != nil {
				return 0, cc, nil, false, err
			}
		}
		var ifc uint32
		if ifc, p, err = abcReadU30(b, p); err != nil {
			return 0, cc, nil, false, err
		}
		for j := uint32(0); j < ifc; j++ {
			if _, p, err = abcReadU30(b, p); err != nil {
				return 0, cc, nil, false, err
			}
		}
		if _, p, err = abcReadU30(b, p); err != nil {
			return 0, cc, nil, false, err
		}

		match := false
		if nameIdx > 0 && int(nameIdx) <= len(a.mns) {
			mn := a.mns[nameIdx-1]
			if mn.kind == 0x07 && mn.nameIdx > 0 && int(mn.nameIdx) <= len(a.strs) {
				clsName := a.strs[mn.nameIdx-1]
				pkgName := ""
				if mn.nsIdx > 0 && int(mn.nsIdx) <= len(a.nss) {
					ns := a.nss[mn.nsIdx-1]
					if ns.name > 0 && int(ns.name) <= len(a.strs) {
						pkgName = a.strs[ns.name-1]
					}
				}
				match = (clsName == wantName && pkgName == wantPkg)
			}
		}
		if p, err = a.collectMethodTraitsBlock(b, p, match, instMethods); err != nil {
			return 0, cc, nil, false, err
		}
		if match {
			return i, cc, instMethods, true, nil
		}
	}
	return 0, cc, nil, false, nil
}

const loaderManagerTargetConcurrency byte = 32 // 2x WinINet 16-conn loopback pool (16 HTTP + 16 loadBytes decode), smooth 25fps Bag/Bank load without 48-cell burst stalls

// patchLoaderManagerABC raises `com.pickgliss.loader::LoaderManager`'s hardcoded concurrent
// download ceiling from 8 to 32 in `startLoad` and `tryLoadWaiting` (plus `ALLOW_MUTI_LOAD_COUNT`)
// to saturate the 16-connection WinINet loopback pool while keeping per-frame AS3 callbacks smooth.
func patchLoaderManagerABC(rawABC []byte) ([]byte, error) {
	a, err := parseABC(rawABC)
	if err != nil {
		return nil, err
	}
	targetClassIdx, cc, instMethods, foundClass, err := a.findInstanceClassIndex("com.pickgliss.loader", "LoaderManager")
	if err != nil || !foundClass {
		return nil, errors.New("LoaderManager class not found")
	}
	startIdx, okStart := instMethods[abcTraitKey{name: "startLoad", kind: 1}]
	tryIdx, okTry := instMethods[abcTraitKey{name: "tryLoadWaiting", kind: 1}]
	if !okStart || !okTry {
		return nil, errors.New("LoaderManager startLoad/tryLoadWaiting traits missing")
	}

	var listMNs, lenMNs []uint32
	for i, mn := range a.mns {
		if nm := a.resolveMultinameName(mn); nm == "_loadingLoaderList" {
			listMNs = append(listMNs, uint32(i+1))
		} else if nm == "length" {
			lenMNs = append(lenMNs, uint32(i+1))
		}
	}
	if len(listMNs) == 0 || len(lenMNs) == 0 {
		return nil, errors.New("LoaderManager multinames missing")
	}

	bodyByMethod := make(map[uint32]int, len(a.bodies))
	for i := range a.bodies {
		bodyByMethod[a.bodies[i].methodIdx] = i
	}
	patchLimitOp := func(midx uint32, wantNext byte) error {
		bi, ok := bodyByMethod[midx]
		if !ok {
			return fmt.Errorf("missing body %d", midx)
		}
		code := a.bodies[bi].code
		hits := 0
		patchPos := -1
		for _, mnList := range listMNs {
			for _, mnLen := range lenMNs {
				var pat bytes.Buffer
				pat.WriteByte(0x60) // getlex _loadingLoaderList
				abcWriteU30(&pat, mnList)
				pat.WriteByte(0x66) // getproperty length
				abcWriteU30(&pat, mnLen)
				pat.Write([]byte{0x24, 0x08, wantNext}) // pushbyte 8; <cmp/branch>
				pb := pat.Bytes()
				for off := 0; ; {
					idx := bytes.Index(code[off:], pb)
					if idx < 0 {
						break
					}
					hits++
					patchPos = off + idx + len(pb) - 2
					off += idx + 1
				}
			}
		}
		if hits != 1 || patchPos < 0 {
			return fmt.Errorf("unexpected limit opcode match count %d in method %d", hits, midx)
		}
		patchedCode := append([]byte(nil), code...)
		patchedCode[patchPos] = loaderManagerTargetConcurrency
		a.bodies[bi].code = patchedCode
		return nil
	}
	if err := patchLimitOp(startIdx, 0xB0); err != nil { // lessthan
		return nil, err
	}
	if err := patchLimitOp(tryIdx, 0x0C); err != nil { // ifnlt
		return nil, err
	}

	// Update static ALLOW_MUTI_LOAD_COUNT constant pool entry when unambiguously int == 8.
	cb := a.classesRaw
	cp := 0
	for i := uint32(0); i < cc; i++ {
		if _, cp, err = abcReadU30(cb, cp); err != nil {
			break
		}
		tc, pNext, tErr := abcReadU30(cb, cp)
		if tErr != nil {
			break
		}
		cp = pNext
		for t := uint32(0); t < tc; t++ {
			mnIdx, p2, e1 := abcReadU30(cb, cp)
			if e1 != nil || p2 >= len(cb) {
				cp = len(cb)
				break
			}
			k := cb[p2]
			cp = p2 + 1
			kt := k & 0x0F
			if kt == 0 || kt == 6 {
				_, cp, _ = abcReadU30(cb, cp)
				_, cp, _ = abcReadU30(cb, cp)
				var vi uint32
				vi, cp, _ = abcReadU30(cb, cp)
				if vi != 0 && cp < len(cb) {
					vk := cb[cp]
					cp++
					if i == targetClassIdx && vk == 0x03 && mnIdx > 0 && int(mnIdx) <= len(a.mns) &&
						a.resolveMultinameName(a.mns[mnIdx-1]) == "ALLOW_MUTI_LOAD_COUNT" &&
						int(vi) <= len(a.ints) && a.ints[vi-1] == 8 {
						a.ints[vi-1] = uint32(loaderManagerTargetConcurrency)
					}
				}
			} else if kt <= 5 {
				_, cp, _ = abcReadU30(cb, cp)
				_, cp, _ = abcReadU30(cb, cp)
			}
			if k&0x40 != 0 {
				mc, p3, _ := abcReadU30(cb, cp)
				cp = p3
				for j := uint32(0); j < mc; j++ {
					_, cp, _ = abcReadU30(cb, cp)
				}
			}
		}
	}

	encoded := a.encode()
	if _, err := parseABC(encoded); err != nil {
		return nil, fmt.Errorf("self-verify LoaderManager ABC: %w", err)
	}
	return encoded, nil
}

// ---------------- Patch 3: Boot Loading/DDT_Loading ScaleMode Lock ----------------

// patchBootStageScaleABC rewrites the startup `stage.align = "TL"` -> `""` and
// `stage.scaleMode = "exactFit"|"noScale"` -> `"showAll"` string constants inside the root
// `Loading` / `DDT_Loading` DoABC tags (only when strictly unused by any namespace/multiname and
// proven to feed `setproperty align` / `setproperty scaleMode`), preventing Flash from flashing
// a brief exactFit/TL frame before ScaleGuard restores ShowAll.
func patchBootStageScaleABC(rawABC []byte) ([]byte, error) {
	a, err := parseABC(rawABC)
	if err != nil {
		return nil, err
	}
	mnAlign := a.findQNameByName("align")
	mnScaleMode := a.findQNameByName("scaleMode")
	if mnAlign == 0 && mnScaleMode == 0 {
		return nil, errors.New("no align/scaleMode multinames")
	}

	usedMetaStr := make(map[uint32]bool, len(a.nss)+len(a.mns))
	for _, ns := range a.nss {
		if ns.name > 0 {
			usedMetaStr[ns.name] = true
		}
	}
	for _, mn := range a.mns {
		if mn.nameIdx > 0 {
			usedMetaStr[mn.nameIdx] = true
		}
	}

	matchPushSet := func(strIdx, propMN uint32) bool {
		if propMN == 0 {
			return false
		}
		var pat bytes.Buffer
		pat.WriteByte(0x2C) // pushstring
		abcWriteU30(&pat, strIdx)
		pat.WriteByte(0x61) // setproperty
		abcWriteU30(&pat, propMN)
		pb := pat.Bytes()
		for _, mb := range a.bodies {
			if bytes.Contains(mb.code, pb) {
				return true
			}
		}
		return false
	}

	changed := false
	for i, s := range a.strs {
		strIdx := uint32(i + 1)
		if usedMetaStr[strIdx] {
			continue
		}
		switch s {
		case "TL":
			if matchPushSet(strIdx, mnAlign) {
				a.strs[i] = ""
				changed = true
			}
		case "exactFit", "noScale":
			if matchPushSet(strIdx, mnScaleMode) {
				a.strs[i] = "showAll"
				changed = true
			}
		}
	}
	if !changed {
		return nil, errors.New("no boot stage scaleMode/align constants matched")
	}
	encoded := a.encode()
	if _, err := parseABC(encoded); err != nil {
		return nil, fmt.Errorf("self-verify patched boot scale ABC: %w", err)
	}
	return encoded, nil
}

// Install the listener once in DDT_Loading.init, when the stage is available.
// Prepending after pushscope keeps all original relative branches intact.
// Skip unfamiliar loaders and exception tables with absolute code offsets.
func patchMailFocusABC(raw []byte) ([]byte, bool) {
	a, err := parseABC(raw)
	if err != nil || a.findQNameByName("stage") == 0 || a.findQNameByName("MailFocus") != 0 {
		return nil, false
	}
	_, _, methods, found, err := a.findInstanceClassIndex("", "DDT_Loading")
	init, ok := methods[abcTraitKey{name: "init", kind: 1}]
	if err != nil || !found || !ok {
		return nil, false
	}
	for i := range a.bodies {
		body := &a.bodies[i]
		if body.methodIdx != init {
			continue
		}
		if !bytes.HasPrefix(body.code, []byte{0xd0, 0x30}) || !bytes.Equal(body.exceptionsRaw, []byte{0}) {
			return nil, false
		}
		g := newABCAsm()
		g.Raw(body.code[:2])
		g.OpU30(0x60, a.addPublicQName("ddthub", "MailFocus"))
		g.OpU30(0x60, a.addPublicQName("", "stage"))
		g.OpU30Arg(0x4f, a.addPublicQName("", "install"), 1)
		g.Raw(body.code[2:])
		body.code, err = g.Build()
		if err != nil {
			return nil, false
		}
		body.maxStack = max(body.maxStack, 2)
		return a.encode(), true
	}
	return nil, false
}

// ---------------- Patch 4: StageReferance (1000x600 Lock) ----------------

// patchStageReferanceABC locks `com.pickgliss.toplevel::StageReferance.stageWidth = 1000` and
// `stageHeight = 600` in `__onNextFrame` and `__onResize` so Flash UI layout never drifts when the
// native host window is larger than 1000x600 (eliminating the 150ms NoScale shrink / DWM cloak blink).
func patchStageReferanceABC(rawABC []byte) ([]byte, error) {
	a, err := parseABC(rawABC)
	if err != nil {
		return nil, err
	}
	targetClassIdx, cc, _, foundClass, err := a.findInstanceClassIndex("com.pickgliss.toplevel", "StageReferance")
	if err != nil || !foundClass {
		return nil, errors.New("com.pickgliss.toplevel::StageReferance class not found in ABC")
	}

	staticMethods, staticMNs, err := a.collectClassStaticTraits(cc, targetClassIdx)
	if err != nil {
		return nil, err
	}
	nextIdx, okNext := staticMethods[abcTraitKey{name: "__onNextFrame", kind: 1}]
	resizeIdx, okResize := staticMethods[abcTraitKey{name: "__onResize", kind: 1}]
	if !okNext || !okResize {
		return nil, errors.New("StageReferance __onNextFrame/__onResize traits missing")
	}
	mnStage := staticMNs["_stage"]
	mnStageW := staticMNs["stageWidth"]
	mnStageH := staticMNs["stageHeight"]
	mnOnNextFrame := staticMNs["__onNextFrame"]
	mnRemoveListener := a.addPublicQName("", "removeEventListener")
	strExitFrame := a.addString("exitFrame")
	if mnStage == 0 || mnStageW == 0 || mnStageH == 0 || mnOnNextFrame == 0 {
		return nil, errors.New("StageReferance required multinames missing")
	}

	bodyByMethod := make(map[uint32]int, len(a.bodies))
	for i := range a.bodies {
		bodyByMethod[a.bodies[i].methodIdx] = i
	}
	biNext, ok1 := bodyByMethod[nextIdx]
	biResize, ok2 := bodyByMethod[resizeIdx]
	if !ok1 || !ok2 {
		return nil, errors.New("StageReferance method bodies missing")
	}

	// __onNextFrame(event:Event):void
	gNext := newABCAsm()
	gNext.Op(0xD0, 0x30) // getlocal_0; pushscope
	gNext.OpU30(0x60, mnStage)
	gNext.Op(0x20) // pushnull
	gNext.Jump(0x13, "set_dims")
	gNext.OpU30(0x60, mnStage)
	gNext.OpU30(0x2C, strExitFrame)
	gNext.OpU30(0x60, mnOnNextFrame)
	gNext.OpU30Arg(0x4F, mnRemoveListener, 2)
	gNext.Label("set_dims")
	gNext.OpU30(0x5E, mnStageW)
	gNext.OpU30(0x25, 1000) // pushshort 1000
	gNext.OpU30(0x61, mnStageW)
	gNext.OpU30(0x5E, mnStageH)
	gNext.OpU30(0x25, 600) // pushshort 600
	gNext.OpU30(0x61, mnStageH)
	gNext.Op(0x47) // returnvoid
	nextCode, err := gNext.Build()
	if err != nil {
		return nil, err
	}

	// __onResize(event:Event):void
	gRes := newABCAsm()
	gRes.Op(0xD0, 0x30) // getlocal_0; pushscope
	gRes.OpU30(0x5E, mnStageW)
	gRes.OpU30(0x25, 1000)
	gRes.OpU30(0x61, mnStageW)
	gRes.OpU30(0x5E, mnStageH)
	gRes.OpU30(0x25, 600)
	gRes.OpU30(0x61, mnStageH)
	gRes.Op(0x47)
	resCode, err := gRes.Build()
	if err != nil {
		return nil, err
	}

	applyBody := func(bi int, code []byte, minStack uint32) {
		a.bodies[bi].code = code
		if a.bodies[bi].maxStack < minStack {
			a.bodies[bi].maxStack = minStack
		}
		if a.bodies[bi].maxScopeDepth < a.bodies[bi].initScopeDepth+1 {
			a.bodies[bi].maxScopeDepth = a.bodies[bi].initScopeDepth + 1
		}
		a.bodies[bi].exceptionsRaw = []byte{0x00}
		a.bodies[bi].traitsRaw = []byte{0x00}
	}
	applyBody(biNext, nextCode, 4)
	applyBody(biResize, resCode, 3)

	encoded := a.encode()
	if _, err := parseABC(encoded); err != nil {
		return nil, fmt.Errorf("self-verify patched StageReferance ABC: %w", err)
	}
	return encoded, nil
}

// collectClassStaticTraits walks classesRaw to extract static method/getter trait indices and exact
// trait multiname indices (preserving exact PrivateNs entries) for targetClassIdx.
func (a *abcParsed) collectClassStaticTraits(cc, targetClassIdx uint32) (map[abcTraitKey]uint32, map[string]uint32, error) {
	staticMethods := make(map[abcTraitKey]uint32, 32)
	staticMNs := make(map[string]uint32, 32)
	b := a.classesRaw
	p := 0
	var err error
	for i := uint32(0); i < cc; i++ {
		if _, p, err = abcReadU30(b, p); err != nil {
			return nil, nil, err
		}
		var tc uint32
		if tc, p, err = abcReadU30(b, p); err != nil {
			return nil, nil, err
		}
		record := i == targetClassIdx
		for t := uint32(0); t < tc; t++ {
			var mnIdx uint32
			if mnIdx, p, err = abcReadU30(b, p); err != nil {
				return nil, nil, err
			}
			if p >= len(b) {
				return nil, nil, errors.New("static trait kind eof")
			}
			k := b[p]
			p++
			kt := k & 0x0F
			switch kt {
			case 0, 6: // Slot, Const
				if _, p, err = abcReadU30(b, p); err != nil {
					return nil, nil, err
				}
				if _, p, err = abcReadU30(b, p); err != nil {
					return nil, nil, err
				}
				var vi uint32
				if vi, p, err = abcReadU30(b, p); err != nil {
					return nil, nil, err
				}
				if vi != 0 {
					if p >= len(b) {
						return nil, nil, errors.New("static trait vkind eof")
					}
					p++
				}
				if record && mnIdx > 0 && int(mnIdx) <= len(a.mns) {
					mn := a.mns[mnIdx-1]
					if nm := a.resolveMultinameName(mn); nm != "" && (mn.kind == 0x07 || mn.kind == 0x0D) {
						staticMNs[nm] = mnIdx
					}
				}
			case 1, 2, 3, 4, 5: // Method, Getter, Setter, Class, Function
				if _, p, err = abcReadU30(b, p); err != nil {
					return nil, nil, err
				}
				var idx uint32
				if idx, p, err = abcReadU30(b, p); err != nil {
					return nil, nil, err
				}
				if record && mnIdx > 0 && int(mnIdx) <= len(a.mns) {
					mn := a.mns[mnIdx-1]
					if nm := a.resolveMultinameName(mn); nm != "" && (mn.kind == 0x07 || mn.kind == 0x0D) {
						if kt == 1 || kt == 2 {
							staticMethods[abcTraitKey{name: nm, kind: kt}] = idx
						}
						if kt == 1 {
							staticMNs[nm] = mnIdx
						}
					}
				}
			default:
				return nil, nil, fmt.Errorf("unknown static trait kind %d", kt)
			}
			if k&0x40 != 0 {
				var mc uint32
				if mc, p, err = abcReadU30(b, p); err != nil {
					return nil, nil, err
				}
				for j := uint32(0); j < mc; j++ {
					if _, p, err = abcReadU30(b, p); err != nil {
						return nil, nil, err
					}
				}
			}
		}
	}
	return staticMethods, staticMNs, nil
}

// ---------------- Patch 4: LoaderSavingManager (Zero-SOL Pure-RAM Icon Pack) ----------------

// patchLoaderSavingManagerABC neutralizes all `.sol` SharedObject disk I/O on
// `com.pickgliss.loader::LoaderSavingManager` (keeping `sol[r=0.0 w=0.0]` and reporting
// `cacheAble == true` to suppress Hall's Flash local-storage prompt).
//
// On full game SWFs (Loading.swf / DDT_Loading.swf) that expose `_files`, `_isSaving`, `getPath`,
// `loadFilesInLocal`, and `save(Event)`, it upgrades LoaderSavingManager into a pure-RAM `/image/`
// icon cache preloaded once per VM boot via a single `GET /__ddthub_icon_pack` binary bundle so
// Bag/Warehouse BitmapLoaders hit `LoaderSavingManager.loadCachedFile` -> synchronous
// `loader.loadFromBytes(ba)` (1-frame ~34ms decode, zero URLLoader HTTP queue, zero spinner).
//
// Fails closed if the target class or any of the 4 core static traits are missing or fail self-verification.
func patchLoaderSavingManagerABC(rawABC []byte) ([]byte, error) {
	a, err := parseABC(rawABC)
	if err != nil {
		return nil, err
	}
	targetClassIdx, cc, _, foundClass, err := a.findInstanceClassIndex("com.pickgliss.loader", "LoaderSavingManager")
	if err != nil {
		return nil, err
	}
	if !foundClass {
		return nil, errors.New("com.pickgliss.loader::LoaderSavingManager class not found in ABC")
	}

	staticMethods, staticMNs, err := a.collectClassStaticTraits(cc, targetClassIdx)
	if err != nil {
		return nil, err
	}

	bodyByMethod := make(map[uint32]int, len(a.bodies))
	for i := range a.bodies {
		bodyByMethod[a.bodies[i].methodIdx] = i
	}

	type patchedBodyExpect struct {
		code          []byte
		allowNonEmpty bool
	}
	patchedIndices := make(map[uint32]patchedBodyExpect, 16)
	patchBodyFull := func(name string, kind byte, code []byte, minStack, minLocals uint32, excRaw []byte) bool {
		midx, ok := staticMethods[abcTraitKey{name: name, kind: kind}]
		if !ok {
			return false
		}
		bi, ok := bodyByMethod[midx]
		if !ok {
			return false
		}
		a.bodies[bi].code = append([]byte(nil), code...)
		if a.bodies[bi].maxStack < minStack {
			a.bodies[bi].maxStack = minStack
		}
		if a.bodies[bi].localCount < minLocals {
			a.bodies[bi].localCount = minLocals
		}
		if a.bodies[bi].maxScopeDepth < a.bodies[bi].initScopeDepth+1 {
			a.bodies[bi].maxScopeDepth = a.bodies[bi].initScopeDepth + 1
		}
		if len(excRaw) > 0 {
			a.bodies[bi].exceptionsRaw = append([]byte(nil), excRaw...)
			patchedIndices[midx] = patchedBodyExpect{code: code, allowNonEmpty: true}
		} else {
			a.bodies[bi].exceptionsRaw = []byte{0x00}
			patchedIndices[midx] = patchedBodyExpect{code: code}
		}
		a.bodies[bi].traitsRaw = []byte{0x00}
		return true
	}
	patchBody := func(name string, kind byte, code []byte) bool {
		return patchBodyFull(name, kind, code, 1, 0, nil)
	}

	// Verify required 4 traits exist first (fail-closed contract).
	_, hasCache := staticMethods[abcTraitKey{name: "cacheFile", kind: 1}]
	_, hasSaveLocal := staticMethods[abcTraitKey{name: "saveFilesToLocal", kind: 1}]
	_, hasLoadCached := staticMethods[abcTraitKey{name: "loadCachedFile", kind: 1}]
	_, hasFileToSave := staticMethods[abcTraitKey{name: "hasFileToSave", kind: 2}]
	if !hasCache || !hasSaveLocal || !hasLoadCached || !hasFileToSave {
		return nil, fmt.Errorf(
			"LoaderSavingManager expected traits missing (cacheFile=%v saveFilesToLocal=%v loadCachedFile=%v hasFileToSave=%v)",
			hasCache, hasSaveLocal, hasLoadCached, hasFileToSave,
		)
	}

	// Check whether full game LoaderSavingManager slots & helpers exist for the pure-RAM icon pack fast path.
	mnFiles := staticMNs["_files"]
	mnIsSaving := staticMNs["_isSaving"]
	mnGetPath := staticMNs["getPath"]
	mnSave := staticMNs["save"]
	_, hasLoadFilesInLocal := staticMethods[abcTraitKey{name: "loadFilesInLocal", kind: 1}]
	fullRAMPack := mnFiles != 0 && mnIsSaving != 0 && mnGetPath != 0 && mnSave != 0 && hasLoadFilesInLocal

	// Always neutralize disk-touching SOL methods and suppress the Hall local-storage modal.
	patchedSaveLocal := patchBody("saveFilesToLocal", 1, []byte{0x47})  // returnvoid
	patchedHas := patchBody("hasFileToSave", 2, []byte{0x27, 0x48})     // pushfalse; returnvalue
	if !patchedSaveLocal || !patchedHas {
		return nil, errors.New("LoaderSavingManager core body missing")
	}
	for _, opt := range []struct {
		name string
		kind byte
		code []byte
	}{
		{"cacheAble", 2, []byte{0x26, 0x48}}, // get cacheAble -> pushtrue; returnvalue
		{"applyUpdate", 1, []byte{0x47}},
		{"clearFiles", 1, []byte{0x47}},
		{"clearAllCache", 1, []byte{0x47}},
		{"__netStatus", 1, []byte{0x47}},
		{"hasUpdate", 1, []byte{0x27, 0x48}},
		{"findInSave", 1, []byte{0x20, 0x48}},
	} {
		patchBody(opt.name, opt.kind, opt.code)
	}

	if !fullRAMPack {
		// Minimal synthetic ABC fallback (unit tests without full game class slots).
		if !patchBody("cacheFile", 1, []byte{0x47}) || !patchBody("loadCachedFile", 1, []byte{0x20, 0x48}) {
			return nil, errors.New("LoaderSavingManager fallback body missing")
		}
		patchBody("loadFilesInLocal", 1, []byte{0x47})
		patchBody("save", 1, []byte{0x47})
	} else {
		// Full game LoaderSavingManager: pure-RAM `/image/` icon cache preloaded from `/__ddthub_icon_pack`.
		mnURLLoader := a.addPublicQName("flash.net", "URLLoader")
		mnURLRequest := a.addPublicQName("flash.net", "URLRequest")
		mnByteArray := a.addPublicQName("flash.utils", "ByteArray")
		mnDataFormat := a.addPublicQName("", "dataFormat")
		mnAddEventListener := a.addPublicQName("", "addEventListener")
		mnLoad := a.addPublicQName("", "load")
		mnType := a.addPublicQName("", "type")
		mnTarget := a.addPublicQName("", "target")
		mnData := a.addPublicQName("", "data")
		mnPosition := a.addPublicQName("", "position")
		mnBytesAvailable := a.addPublicQName("", "bytesAvailable")
		mnReadUTF := a.addPublicQName("", "readUTF")
		mnReadUnsignedInt := a.addPublicQName("", "readUnsignedInt")
		mnReadBytes := a.addPublicQName("", "readBytes")
		mnLength := a.addPublicQName("", "length")
		mnToLowerCase := a.addPublicQName("", "toLowerCase")
		mnIndexOf := a.addPublicQName("", "indexOf")
		mnSubstring := a.addPublicQName("", "substring")
		mnMNL := a.addMultinameL()

		strEmpty := a.addString("")
		strImgPrefix := a.addString("/image/")
		strQMark := a.addString("?")
		strSWF := a.addString(".swf")
		strPNG := a.addString(".png")
		strJPG := a.addString(".jpg")
		strJPEG := a.addString(".jpeg")
		strGIF := a.addString(".gif")
		strBinary := a.addString("binary")
		strComplete := a.addString("complete")
		strIOError := a.addString("ioError")
		strSecError := a.addString("securityError")
		strPackURL := a.addString("/__ddthub_icon_pack")
		strPackKey := a.addString("__pack")
		idx65536 := a.addInt(65536)

		// 1) getPath(url:String):String -> canonical lowercase "/image/..." without query for PNG/JPG/JPEG/GIF (rejecting .swf), else ""
		gPath := newABCAsm()
		gPath.Op(0xD0, 0x30) // getlocal_0; pushscope
		gPath.GetLocal(1)
		gPath.Op(0x20) // pushnull
		gPath.Jump(0x13, "ret_empty")
		gPath.GetLocal(1)
		gPath.OpU30Arg(0x46, mnToLowerCase, 0)
		gPath.Op(0x85) // coerce_s
		gPath.SetLocal(2)
		gPath.GetLocal(2)
		gPath.OpU30(0x2C, strImgPrefix)
		gPath.OpU30Arg(0x46, mnIndexOf, 1)
		gPath.Op(0x73) // convert_i
		gPath.SetLocal(3)
		gPath.GetLocal(3)
		gPath.Op(0x24, 0)
		gPath.Jump(0x15, "ret_empty") // iflt
		gPath.GetLocal(2)
		gPath.GetLocal(3)
		gPath.OpU30Arg(0x46, mnSubstring, 1)
		gPath.Op(0x85)
		gPath.SetLocal(2)
		gPath.GetLocal(2)
		gPath.OpU30(0x2C, strQMark)
		gPath.OpU30Arg(0x46, mnIndexOf, 1)
		gPath.Op(0x73)
		gPath.SetLocal(4)
		gPath.GetLocal(4)
		gPath.Op(0x24, 0)
		gPath.Jump(0x15, "check_ext")
		gPath.GetLocal(2)
		gPath.Op(0x24, 0)
		gPath.GetLocal(4)
		gPath.OpU30Arg(0x46, mnSubstring, 2)
		gPath.Op(0x85)
		gPath.SetLocal(2)
		gPath.Label("check_ext")
		gPath.GetLocal(2)
		gPath.OpU30(0x2C, strSWF)
		gPath.OpU30Arg(0x46, mnIndexOf, 1)
		gPath.Op(0x24, 0)
		gPath.Jump(0x18, "ret_empty") // ifge -> reject .swf
		for _, extIdx := range []uint32{strPNG, strJPG, strJPEG, strGIF} {
			gPath.GetLocal(2)
			gPath.OpU30(0x2C, extIdx)
			gPath.OpU30Arg(0x46, mnIndexOf, 1)
			gPath.Op(0x24, 0)
			gPath.Jump(0x18, "ret_s") // ifge
		}
		gPath.Label("ret_empty")
		gPath.OpU30(0x2C, strEmpty)
		gPath.Op(0x48) // returnvalue
		gPath.Label("ret_s")
		gPath.GetLocal(2)
		gPath.Op(0x48)
		pathCode, err := gPath.Build()
		if err != nil {
			return nil, fmt.Errorf("build LSM.getPath: %w", err)
		}

		// 2) loadFilesInLocal():void -> init _files = {}, guard once via _isSaving, fetch /__ddthub_icon_pack -> save(Event)
		gBoot := newABCAsm()
		gBoot.Op(0xD0, 0x30)
		gBoot.OpU30(0x60, mnFiles)
		gBoot.Op(0x20)
		gBoot.Jump(0x14, "files_ok") // ifne
		gBoot.OpU30(0x5E, mnFiles)
		gBoot.OpU30(0x55, 0) // newobject 0
		gBoot.OpU30(0x61, mnFiles)
		gBoot.Label("files_ok")
		gBoot.OpU30(0x60, mnIsSaving)
		gBoot.Jump(0x11, "already_loaded") // iftrue
		gBoot.OpU30(0x5E, mnIsSaving)
		gBoot.Op(0x26) // pushtrue
		gBoot.OpU30(0x61, mnIsSaving)
		gBoot.Label("try_start")
		gBoot.OpU30(0x5D, mnURLLoader)
		gBoot.OpU30Arg(0x4A, mnURLLoader, 0)
		gBoot.SetLocal(1)
		gBoot.GetLocal(1)
		gBoot.OpU30(0x2C, strBinary)
		gBoot.OpU30(0x61, mnDataFormat)
		for _, evStr := range []uint32{strComplete, strIOError, strSecError} {
			gBoot.GetLocal(1)
			gBoot.OpU30(0x2C, evStr)
			gBoot.OpU30(0x60, mnSave)
			gBoot.OpU30Arg(0x4F, mnAddEventListener, 2)
		}
		// Keep a temporary strong ref on _files["__pack"] until save(Event) completes.
		gBoot.OpU30(0x60, mnFiles)
		gBoot.OpU30(0x2C, strPackKey)
		gBoot.GetLocal(1)
		gBoot.OpU30(0x61, mnMNL)
		gBoot.OpU30(0x5D, mnURLRequest)
		gBoot.OpU30(0x2C, strPackURL)
		gBoot.OpU30Arg(0x4A, mnURLRequest, 1)
		gBoot.SetLocal(2)
		gBoot.GetLocal(1)
		gBoot.GetLocal(2)
		gBoot.OpU30Arg(0x4F, mnLoad, 1)
		gBoot.Op(0x47)
		gBoot.Label("try_end")
		gBoot.Label("catch_handler")
		gBoot.Op(0x29) // pop exception
		gBoot.Op(0x47) // returnvoid
		gBoot.Label("already_loaded")
		gBoot.Op(0x47)
		bootCode, err := gBoot.Build()
		if err != nil {
			return nil, fmt.Errorf("build LSM.loadFilesInLocal: %w", err)
		}
		var bootExc bytes.Buffer
		abcWriteU30(&bootExc, 1)
		abcWriteU30(&bootExc, uint32(gBoot.labels["try_start"]))
		abcWriteU30(&bootExc, uint32(gBoot.labels["try_end"]))
		abcWriteU30(&bootExc, uint32(gBoot.labels["catch_handler"]))
		abcWriteU30(&bootExc, 0)
		abcWriteU30(&bootExc, 0)

		// 3) save(e:Event):void -> unpack [u16 BE len][utf8 key][u32 BE len][bytes] into _files[key] = chunk
		gSave := newABCAsm()
		gSave.Op(0xD0, 0x30)
		gSave.Label("try_start")
		gSave.OpU30(0x60, mnFiles)
		gSave.SetLocal(4)
		gSave.GetLocal(4)
		gSave.Op(0x20)
		gSave.Jump(0x13, "skip_clear")
		gSave.GetLocal(4)
		gSave.OpU30(0x2C, strPackKey)
		gSave.Op(0x20)
		gSave.OpU30(0x61, mnMNL)
		gSave.Label("skip_clear")
		gSave.GetLocal(1)
		gSave.Op(0x20)
		gSave.Jump(0x13, "ret_ok")
		gSave.GetLocal(1)
		gSave.OpU30(0x66, mnType)
		gSave.OpU30(0x2C, strComplete)
		gSave.Jump(0x14, "ret_ok") // ifne
		gSave.GetLocal(1)
		gSave.OpU30(0x66, mnTarget)
		gSave.OpU30(0x86, mnURLLoader) // astype URLLoader
		gSave.SetLocal(2)
		gSave.GetLocal(2)
		gSave.Op(0x20)
		gSave.Jump(0x13, "ret_ok")
		gSave.GetLocal(2)
		gSave.OpU30(0x66, mnData)
		gSave.OpU30(0x86, mnByteArray) // astype ByteArray
		gSave.SetLocal(3)
		gSave.GetLocal(3)
		gSave.Op(0x20)
		gSave.Jump(0x13, "ret_ok")
		gSave.GetLocal(4)
		gSave.Op(0x20)
		gSave.Jump(0x14, "have_files")
		gSave.OpU30(0x55, 0)
		gSave.SetLocal(4)
		gSave.OpU30(0x5E, mnFiles)
		gSave.GetLocal(4)
		gSave.OpU30(0x61, mnFiles)
		gSave.Label("have_files")
		gSave.GetLocal(3)
		gSave.Op(0x24, 0)
		gSave.OpU30(0x61, mnPosition)
		gSave.Label("loop_head")
		gSave.Op(0x09) // OP_label required for backward jump target
		gSave.GetLocal(3)
		gSave.OpU30(0x66, mnBytesAvailable)
		gSave.Op(0x24, 6)
		gSave.Jump(0x15, "ret_ok") // iflt
		gSave.GetLocal(3)
		gSave.OpU30Arg(0x46, mnReadUTF, 0)
		gSave.Op(0x85) // coerce_s
		gSave.SetLocal(5)
		gSave.GetLocal(3)
		gSave.OpU30(0x66, mnBytesAvailable)
		gSave.Op(0x24, 4)
		gSave.Jump(0x15, "ret_ok")
		gSave.GetLocal(3)
		gSave.OpU30Arg(0x46, mnReadUnsignedInt, 0)
		gSave.Op(0x74) // convert_u
		gSave.SetLocal(6)
		gSave.GetLocal(6)
		gSave.Op(0x24, 0)
		gSave.Jump(0x16, "ret_ok") // ifle
		gSave.GetLocal(6)
		gSave.GetLocal(3)
		gSave.OpU30(0x66, mnBytesAvailable)
		gSave.Jump(0x17, "ret_ok") // ifgt
		gSave.OpU30(0x5D, mnByteArray)
		gSave.OpU30Arg(0x4A, mnByteArray, 0)
		gSave.SetLocal(7)
		gSave.GetLocal(3)
		gSave.GetLocal(7)
		gSave.Op(0x24, 0)
		gSave.GetLocal(6)
		gSave.OpU30Arg(0x4F, mnReadBytes, 3)
		gSave.GetLocal(4)
		gSave.GetLocal(5)
		gSave.GetLocal(7)
		gSave.OpU30(0x61, mnMNL)
		gSave.Jump(0x10, "loop_head")
		gSave.Label("ret_ok")
		gSave.Op(0x47)
		gSave.Label("try_end")
		gSave.Label("catch_handler")
		gSave.Op(0x29)
		gSave.Op(0x47)
		saveCode, err := gSave.Build()
		if err != nil {
			return nil, fmt.Errorf("build LSM.save: %w", err)
		}
		var saveExc bytes.Buffer
		abcWriteU30(&saveExc, 1)
		abcWriteU30(&saveExc, uint32(gSave.labels["try_start"]))
		abcWriteU30(&saveExc, uint32(gSave.labels["try_end"]))
		abcWriteU30(&saveExc, uint32(gSave.labels["catch_handler"]))
		abcWriteU30(&saveExc, 0)
		abcWriteU30(&saveExc, 0)

		// 4) loadCachedFile(url:String, checkVer:Boolean):ByteArray -> O(1) RAM hit with ba.position = 0
		gLoad := newABCAsm()
		gLoad.Op(0xD0, 0x30)
		gLoad.OpU30(0x60, mnFiles)
		gLoad.SetLocal(3)
		gLoad.GetLocal(3)
		gLoad.Op(0x20)
		gLoad.Jump(0x13, "ret_null")
		gLoad.GetLocal(0)
		gLoad.GetLocal(1)
		gLoad.OpU30Arg(0x46, mnGetPath, 1)
		gLoad.Op(0x85)
		gLoad.SetLocal(4)
		gLoad.GetLocal(4)
		gLoad.Op(0x20)
		gLoad.Jump(0x13, "ret_null")
		gLoad.GetLocal(4)
		gLoad.OpU30(0x66, mnLength)
		gLoad.Op(0x24, 0)
		gLoad.Jump(0x16, "ret_null") // ifle
		gLoad.GetLocal(3)
		gLoad.GetLocal(4)
		gLoad.OpU30(0x66, mnMNL)
		gLoad.OpU30(0x86, mnByteArray) // astype ByteArray
		gLoad.SetLocal(5)
		gLoad.GetLocal(5)
		gLoad.Op(0x20)
		gLoad.Jump(0x13, "ret_null")
		gLoad.GetLocal(5)
		gLoad.Op(0x24, 0)
		gLoad.OpU30(0x61, mnPosition)
		gLoad.GetLocal(5)
		gLoad.Op(0x48)
		gLoad.Label("ret_null")
		gLoad.Op(0x20)
		gLoad.Op(0x48)
		loadCode, err := gLoad.Build()
		if err != nil {
			return nil, fmt.Errorf("build LSM.loadCachedFile: %w", err)
		}

		// 5) cacheFile(url:String, data:ByteArray, ...):void -> store small /image/ icons (<=64 KiB) in RAM _files
		gCache := newABCAsm()
		gCache.Op(0xD0, 0x30)
		gCache.GetLocal(2)
		gCache.Op(0x20)
		gCache.Jump(0x13, "ret_void")
		gCache.GetLocal(2)
		gCache.OpU30(0x66, mnLength)
		gCache.Op(0x24, 0)
		gCache.Jump(0x16, "ret_void")
		gCache.GetLocal(2)
		gCache.OpU30(0x66, mnLength)
		gCache.OpU30(0x2D, idx65536) // pushint 65536
		gCache.Jump(0x17, "ret_void") // ifgt
		gCache.GetLocal(0)
		gCache.GetLocal(1)
		gCache.OpU30Arg(0x46, mnGetPath, 1)
		gCache.Op(0x85)
		gCache.SetLocal(4)
		gCache.GetLocal(4)
		gCache.Op(0x20)
		gCache.Jump(0x13, "ret_void")
		gCache.GetLocal(4)
		gCache.OpU30(0x66, mnLength)
		gCache.Op(0x24, 0)
		gCache.Jump(0x16, "ret_void")
		gCache.OpU30(0x60, mnFiles)
		gCache.SetLocal(5)
		gCache.GetLocal(5)
		gCache.Op(0x20)
		gCache.Jump(0x14, "have_files")
		gCache.OpU30(0x55, 0)
		gCache.SetLocal(5)
		gCache.OpU30(0x5E, mnFiles)
		gCache.GetLocal(5)
		gCache.OpU30(0x61, mnFiles)
		gCache.Label("have_files")
		gCache.GetLocal(5)
		gCache.GetLocal(4)
		gCache.GetLocal(2)
		gCache.OpU30(0x61, mnMNL)
		gCache.Label("ret_void")
		gCache.Op(0x47)
		cacheCode, err := gCache.Build()
		if err != nil {
			return nil, fmt.Errorf("build LSM.cacheFile: %w", err)
		}

		if !patchBodyFull("getPath", 1, pathCode, 6, 5, nil) ||
			!patchBodyFull("loadFilesInLocal", 1, bootCode, 6, 4, bootExc.Bytes()) ||
			!patchBodyFull("save", 1, saveCode, 8, 9, saveExc.Bytes()) ||
			!patchBodyFull("loadCachedFile", 1, loadCode, 6, 7, nil) ||
			!patchBodyFull("cacheFile", 1, cacheCode, 6, 6, nil) {
			return nil, errors.New("LoaderSavingManager RAM icon-pack body patch failed")
		}
	}

	encoded := a.encode()
	verified, err := parseABC(encoded)
	if err != nil {
		return nil, fmt.Errorf("self-verify patched LoaderSavingManager ABC: %w", err)
	}
	vMap := make(map[uint32]abcMethodBody, len(verified.bodies))
	for _, mb := range verified.bodies {
		vMap[mb.methodIdx] = mb
	}
	for midx, want := range patchedIndices {
		got, ok := vMap[midx]
		if !ok || !bytes.Equal(got.code, want.code) {
			return nil, fmt.Errorf("self-verify failed on LoaderSavingManager method %d", midx)
		}
		if !want.allowNonEmpty && !bytes.Equal(got.exceptionsRaw, []byte{0x00}) {
			return nil, fmt.Errorf("self-verify exceptions not cleared on LoaderSavingManager method %d", midx)
		}
	}
	return encoded, nil
}
