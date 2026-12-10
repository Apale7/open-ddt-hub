package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
)

// TurboAMF3Magic prefixes Go-precompiled AMF3 responses served to the patched CompressTextLoader
// when LoadingAccelMode == "turbo". It never collides with zlib (0x78), XML ('<'), or UTF-8 BOM.
var TurboAMF3Magic = []byte{'D', 'D', 'T', '3'}

const (
	amf3Undefined byte = 0x00
	amf3Null      byte = 0x01
	amf3False     byte = 0x02
	amf3True      byte = 0x03
	amf3Integer   byte = 0x04
	amf3Double    byte = 0x05
	amf3String    byte = 0x06
	amf3Array     byte = 0x09
	amf3Object    byte = 0x0A
	amf3ByteArray byte = 0x0C

	amf3IntMin = -268435456 // -2^28
	amf3IntMax = 268435455  //  2^28 - 1
)

// amf3Writer implements Adobe's AMF3 binary serialization spec with string & trait reference tables.
type amf3Writer struct {
	buf     bytes.Buffer
	strRef  map[string]int
	nextStr int
	nextTr  int
}

func newAMF3Writer(capHint int) *amf3Writer {
	w := &amf3Writer{
		strRef: make(map[string]int, 1024),
	}
	if capHint > 0 {
		w.buf.Grow(capHint)
	}
	return w
}

func (w *amf3Writer) Bytes() []byte { return w.buf.Bytes() }

func (w *amf3Writer) writeU29(v uint32) {
	v &= 0x1FFFFFFF
	switch {
	case v < 0x80:
		w.buf.WriteByte(byte(v))
	case v < 0x4000:
		w.buf.WriteByte(byte((v>>7)&0x7F | 0x80))
		w.buf.WriteByte(byte(v & 0x7F))
	case v < 0x200000:
		w.buf.WriteByte(byte((v>>14)&0x7F | 0x80))
		w.buf.WriteByte(byte((v>>7)&0x7F | 0x80))
		w.buf.WriteByte(byte(v & 0x7F))
	default:
		w.buf.WriteByte(byte((v>>22)&0x7F | 0x80))
		w.buf.WriteByte(byte((v>>15)&0x7F | 0x80))
		w.buf.WriteByte(byte((v>>8)&0x7F | 0x80))
		w.buf.WriteByte(byte(v & 0xFF))
	}
}

func (w *amf3Writer) writeUTF8VRBytes(b []byte) {
	if len(b) == 0 {
		w.buf.WriteByte(0x01) // empty string is never stored in reference table
		return
	}
	if idx, ok := w.strRef[bytesAsTempString(b)]; ok {
		w.writeU29(uint32(idx << 1))
		return
	}
	s := string(b)
	w.strRef[s] = w.nextStr
	w.nextStr++
	w.writeU29(uint32(len(s)<<1) | 1)
	w.buf.WriteString(s)
}

func (w *amf3Writer) WriteUndefined() { w.buf.WriteByte(amf3Undefined) }
func (w *amf3Writer) WriteNull()      { w.buf.WriteByte(amf3Null) }
func (w *amf3Writer) WriteBool(v bool) {
	if v {
		w.buf.WriteByte(amf3True)
	} else {
		w.buf.WriteByte(amf3False)
	}
}

func (w *amf3Writer) WriteInt(v int) {
	if v >= amf3IntMin && v <= amf3IntMax {
		w.buf.WriteByte(amf3Integer)
		w.writeU29(uint32(v))
		return
	}
	w.WriteDouble(float64(v))
}

func (w *amf3Writer) WriteDouble(v float64) {
	w.buf.WriteByte(amf3Double)
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], math.Float64bits(v))
	w.buf.Write(b[:])
}

func (w *amf3Writer) writeUTF8VR(s string) {
	w.writeUTF8VRBytes([]byte(s))
}

func (w *amf3Writer) WriteString(s string) {
	w.buf.WriteByte(amf3String)
	w.writeUTF8VR(s)
}

func (w *amf3Writer) WriteStringBytes(b []byte) {
	w.buf.WriteByte(amf3String)
	w.writeUTF8VRBytes(b)
}

func (w *amf3Writer) WriteByteArray(raw []byte) {
	w.buf.WriteByte(amf3ByteArray)
	w.writeU29(uint32(len(raw)<<1) | 1)
	w.buf.Write(raw)
}

func (w *amf3Writer) BeginDenseArray(n int) {
	w.buf.WriteByte(amf3Array)
	w.writeU29(uint32(n<<1) | 1)
	w.buf.WriteByte(0x01) // empty associative portion
}

// BeginDynamicObject starts an anonymous dynamic AMF3 object (write key via writeUTF8VR, then value; finish with EndDynamicObject).
func (w *amf3Writer) BeginDynamicObject() {
	w.buf.WriteByte(amf3Object)
	w.buf.WriteByte(0x0B) // inline object (bit0=1), inline traits (bit1=1), non-externalizable (bit2=0), dynamic (bit3=1), 0 sealed props
	w.buf.WriteByte(0x01) // empty class name
}

func (w *amf3Writer) EndDynamicObject() {
	w.buf.WriteByte(0x01) // empty string terminates dynamic properties
}

func (w *amf3Writer) BeginTypedSealedObjectRef(alias string, fields []string) int {
	w.buf.WriteByte(amf3Object)
	idx := w.nextTr
	w.nextTr++
	// inline object (bit0=1), inline traits (bit1=1), non-ext (bit2=0), non-dynamic (bit3=0), count in bits 4..28
	w.writeU29(uint32(len(fields)<<4) | 0x03)
	w.writeUTF8VR(alias)
	for _, f := range fields {
		w.writeUTF8VR(f)
	}
	return idx
}

func (w *amf3Writer) WriteTypedSealedObjectByTraitIdx(idx int) {
	w.buf.WriteByte(amf3Object)
	w.writeU29(uint32(idx<<2) | 0x01)
}

// writeXMLAttrValueBytes preserves 100% exact AS3 ObjectUtils.copyPorpertiesByXML semantics
// without heap string allocations for booleans or canonical integers:
//   - "false" -> AMF3 false
//   - "true"  -> AMF3 true
//   - Boolean-prefixed attrs ("Is*", "Can*") keep non-"true"/"false" strings (e.g. IsVouch="0") as String
//     so AS3 Boolean("0") == true matches stock ObjectUtils behavior bit-for-bit!
//   - Canonical decimal integers (no leading zeros, within signed 29-bit AMF3 int) -> AMF3 int (zero atoi in Flash).
//   - Everything else -> AMF3 String (deduplicated via AMF3 string table).
func (w *amf3Writer) writeXMLAttrValueBytes(isBoolPrefix bool, val []byte) {
	if bytes.Equal(val, []byte("false")) {
		w.WriteBool(false)
		return
	}
	if bytes.Equal(val, []byte("true")) {
		w.WriteBool(true)
		return
	}
	if !isBoolPrefix {
		if n, ok := parseCanonicalAMF3Int(val); ok {
			w.WriteInt(n)
			return
		}
	}
	w.WriteStringBytes(val)
}

func parseCanonicalAMF3Int(b []byte) (int, bool) {
	if len(b) == 0 || len(b) > 10 {
		return 0, false
	}
	neg := false
	i := 0
	if b[0] == '-' {
		if len(b) == 1 {
			return 0, false
		}
		neg = true
		i = 1
	}
	if b[i] == '0' && len(b) > i+1 {
		// Preserve leading-zero strings like "01" or "001" as String!
		return 0, false
	}
	var v int64
	for ; i < len(b); i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int64(c-'0')
	}
	if neg {
		v = -v
	}
	if v < amf3IntMin || v > amf3IntMax {
		return 0, false
	}
	return int(v), true
}

type turboAttrDef struct {
	name         string
	isBoolPrefix bool
}

type turboAttrValRef struct {
	inArena bool
	start   int
	end     int
}

type turboItemSchema struct {
	rawIDs       []uint16
	sortedOrder  []uint16
	sortedFields []string
	sortedBool   []bool
	traitIdx     int
}

type turboAttrDict struct {
	byName map[string]uint16
	defs   []turboAttrDef
}

func newTurboAttrDict() *turboAttrDict {
	return &turboAttrDict{
		byName: make(map[string]uint16, 48),
		defs:   make([]turboAttrDef, 0, 48),
	}
}

func (d *turboAttrDict) intern(keyLocal []byte) uint16 {
	if id, ok := d.byName[bytesAsTempString(keyLocal)]; ok {
		return id
	}
	name := string(keyLocal)
	id := uint16(len(d.defs))
	d.defs = append(d.defs, turboAttrDef{
		name:         name,
		isBoolPrefix: strings.HasPrefix(name, "Is") || strings.HasPrefix(name, "Can"),
	})
	d.byName[name] = id
	return id
}

func scanTurboItemSpans(raw []byte) (xmlBytes []byte, spans []xmlTagSpan, compressedFallback []byte, err error) {
	xmlBytes, wasZlib, err := DecodeDDTXML(raw)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(xmlBytes) == 0 {
		return nil, nil, nil, errors.New("empty xml payload")
	}
	if wasZlib {
		compressedFallback = raw
	} else {
		compressedFallback = EncodeDDTZlib(xmlBytes)
	}

	spans = make([]xmlTagSpan, 0, max(len(xmlBytes)/360, 32))
	rootValid := false
	var unescScratch []byte
	scanErr := scanDDTItemTags(xmlBytes, func(_ []byte, attrBytes []byte) {
		forEachXMLAttr(attrBytes, func(k, v []byte) bool {
			if asciiEqualFoldBytes(k, "value") {
				val := v
				if needsXMLAttrUnescape(v) {
					unescScratch = unescapeXMLAttrAppend(v, unescScratch[:0])
					val = unescScratch
				}
				if asciiEqualFoldBytes(val, "true") {
					rootValid = true
				}
			}
			return true
		})
	}, func(sp xmlTagSpan) error {
		spans = append(spans, sp)
		return nil
	})
	if scanErr != nil {
		return nil, nil, nil, fmt.Errorf("parse turbo xml: %w", scanErr)
	}
	if !rootValid || len(spans) == 0 {
		return nil, nil, nil, errors.New("xml root not value=true or no Item rows")
	}
	return xmlBytes, spans, compressedFallback, nil
}

func makeAttrValRef(xmlBytes []byte, v []byte, rowArena *[]byte) turboAttrValRef {
	if len(v) == 0 {
		return turboAttrValRef{}
	}
	if needsXMLAttrUnescape(v) {
		start := len(*rowArena)
		*rowArena = unescapeXMLAttrAppend(v, *rowArena)
		return turboAttrValRef{inArena: true, start: start, end: len(*rowArena)}
	}
	start := sliceByteOffset(xmlBytes, v)
	return turboAttrValRef{inArena: false, start: start, end: start + len(v)}
}

func (ref turboAttrValRef) bytes(xmlBytes, rowArena []byte) []byte {
	if ref.end <= ref.start {
		return nil
	}
	if ref.inArena {
		return rowArena[ref.start:ref.end]
	}
	return xmlBytes[ref.start:ref.end]
}

// EncodeTurboTemplateAllList compiles TemplateAllList.xml into a DDT3 Mode-1 AMF3 package
// (native Flash C++ registerClassAlias + ByteArray.readObject -> Array<ItemTemplateInfo>).
func EncodeTurboTemplateAllList(raw []byte) ([]byte, error) {
	xmlBytes, spans, fbZlib, err := scanTurboItemSpans(raw)
	if err != nil {
		return nil, err
	}

	dict := newTurboAttrDict()
	tplAttrID := dict.intern([]byte("TemplateID"))

	inner := newAMF3Writer(len(spans) * 128)
	inner.BeginDenseArray(len(spans))

	rowIDs := make([]uint16, 0, 48)
	rowVals := make([]turboAttrValRef, 0, 48)
	seenGen := make([]uint32, 64)
	slotByAttr := make([]uint16, 64)
	rowArena := make([]byte, 0, 4096)

	var lastSchema *turboItemSchema
	var schemas []*turboItemSchema
	var rowGen uint32

	for _, sp := range spans {
		rowGen++
		rowIDs = rowIDs[:0]
		rowVals = rowVals[:0]
		rowArena = rowArena[:0]
		hasTplID := false

		forEachXMLAttr(xmlBytes[sp.attrStart:sp.attrEnd], func(k, v []byte) bool {
			id := dict.intern(k)
			if int(id) >= len(seenGen) {
				grow := int(id) + 16
				newSeen := make([]uint32, grow)
				copy(newSeen, seenGen)
				seenGen = newSeen
				newSlot := make([]uint16, grow)
				copy(newSlot, slotByAttr)
				slotByAttr = newSlot
			}
			ref := makeAttrValRef(xmlBytes, v, &rowArena)
			if id == tplAttrID {
				hasTplID = ref.end > ref.start
			}
			if seenGen[id] == rowGen {
				rowVals[slotByAttr[id]] = ref
				return true
			}
			seenGen[id] = rowGen
			slotByAttr[id] = uint16(len(rowIDs))
			rowIDs = append(rowIDs, id)
			rowVals = append(rowVals, ref)
			return true
		})

		if !hasTplID {
			return nil, errors.New("TemplateAllList row missing TemplateID")
		}

		schema := lastSchema
		if schema == nil || !slices.Equal(schema.rawIDs, rowIDs) {
			schema = nil
			for _, candidate := range schemas {
				if slices.Equal(candidate.rawIDs, rowIDs) {
					schema = candidate
					break
				}
			}
			if schema == nil {
				nCols := len(rowIDs)
				order := make([]uint16, nCols)
				for i := 0; i < nCols; i++ {
					order[i] = uint16(i)
				}
				sort.Slice(order, func(i, j int) bool {
					return dict.defs[rowIDs[order[i]]].name < dict.defs[rowIDs[order[j]]].name
				})
				fields := make([]string, nCols)
				boolFlags := make([]bool, nCols)
				for i, pos := range order {
					def := dict.defs[rowIDs[pos]]
					fields[i] = def.name
					boolFlags[i] = def.isBoolPrefix
				}
				schema = &turboItemSchema{
					rawIDs:       append([]uint16(nil), rowIDs...),
					sortedOrder:  order,
					sortedFields: fields,
					sortedBool:   boolFlags,
					traitIdx:     inner.BeginTypedSealedObjectRef("DDTHubT1", fields),
				}
				schemas = append(schemas, schema)
				lastSchema = schema
			} else {
				lastSchema = schema
				inner.WriteTypedSealedObjectByTraitIdx(schema.traitIdx)
			}
		} else {
			inner.WriteTypedSealedObjectByTraitIdx(schema.traitIdx)
		}

		for i, pos := range schema.sortedOrder {
			inner.writeXMLAttrValueBytes(schema.sortedBool[i], rowVals[pos].bytes(xmlBytes, rowArena))
		}
	}
	innerBytes := inner.Bytes()

	outer := newAMF3Writer(len(innerBytes) + len(fbZlib) + 512)
	outer.buf.Write(TurboAMF3Magic)
	outer.BeginDynamicObject()
	outer.writeUTF8VR("m")
	outer.WriteInt(1)
	outer.writeUTF8VR("ac")
	outer.WriteString("ddt.data.analyze::ItemTempleteAnalyzer")
	outer.writeUTF8VR("ic")
	outer.WriteString("ddt.data.goods.ItemTemplateInfo")
	outer.writeUTF8VR("dc")
	outer.WriteString("road7th.data.DictionaryData")
	outer.writeUTF8VR("df")
	outer.WriteString("list")
	outer.writeUTF8VR("al")
	outer.WriteString("DDTHubT1")
	outer.writeUTF8VR("kf")
	outer.WriteString("TemplateID")
	outer.writeUTF8VR("ib")
	outer.WriteByteArray(innerBytes)
	outer.writeUTF8VR("fb")
	outer.WriteByteArray(fbZlib)
	outer.EndDynamicObject()
	return outer.Bytes(), nil
}

// EncodeTurboShopItemList compiles ShopItemList.xml into a DDT3 Mode-2 AMF3 package
// (constructor-safe flat AMF3 rows calling real `new ShopItemInfo(ID, TemplateID)`).
func EncodeTurboShopItemList(raw []byte) ([]byte, error) {
	xmlBytes, spans, fbZlib, err := scanTurboItemSpans(raw)
	if err != nil {
		return nil, err
	}

	dict := newTurboAttrDict()
	idAttr := dict.intern([]byte("ID"))
	tplAttr := dict.intern([]byte("TemplateID"))
	for _, sp := range spans {
		forEachXMLAttr(xmlBytes[sp.attrStart:sp.attrEnd], func(k, _ []byte) bool {
			dict.intern(k)
			return true
		})
	}

	// Constructor takes (ID, TemplateID); remaining attributes are assigned via pre-filtered sorted field table.
	keys := make([]string, 0, len(dict.defs))
	boolFlags := make([]bool, 0, len(dict.defs))
	colIdxByName := make([]int, 0, len(dict.defs))
	for i := range dict.defs {
		if uint16(i) == idAttr || uint16(i) == tplAttr {
			continue
		}
		colIdxByName = append(colIdxByName, i)
	}
	sort.Slice(colIdxByName, func(i, j int) bool {
		return dict.defs[colIdxByName[i]].name < dict.defs[colIdxByName[j]].name
	})
	attrToCol := make([]int, len(dict.defs))
	for i := range attrToCol {
		attrToCol[i] = -1
	}
	for colPos, defIdx := range colIdxByName {
		def := dict.defs[defIdx]
		keys = append(keys, def.name)
		boolFlags = append(boolFlags, def.isBoolPrefix)
		attrToCol[defIdx] = colPos
	}

	outer := newAMF3Writer(len(spans)*96 + len(fbZlib) + 512)
	outer.buf.Write(TurboAMF3Magic)
	outer.BeginDynamicObject()
	outer.writeUTF8VR("m")
	outer.WriteInt(2)
	outer.writeUTF8VR("ac")
	outer.WriteString("ddt.data.analyze::ShopItemAnalyzer")
	outer.writeUTF8VR("ic")
	outer.WriteString("ddt.data.goods.ShopItemInfo")
	outer.writeUTF8VR("dc")
	outer.WriteString("road7th.data.DictionaryData")
	outer.writeUTF8VR("df")
	outer.WriteString("shopinfolist")
	outer.writeUTF8VR("ks")
	outer.BeginDenseArray(len(keys))
	for _, k := range keys {
		outer.WriteString(k)
	}
	outer.writeUTF8VR("rs")
	outer.BeginDenseArray(len(spans))

	colGen := make([]uint32, len(keys))
	colVals := make([]turboAttrValRef, len(keys))
	rowArena := make([]byte, 0, 2048)
	var rowGen uint32

	for _, sp := range spans {
		rowGen++
		rowArena = rowArena[:0]
		var idRef, tplRef turboAttrValRef
		hasID, hasTpl := false, false

		forEachXMLAttr(xmlBytes[sp.attrStart:sp.attrEnd], func(k, v []byte) bool {
			id := dict.intern(k)
			ref := makeAttrValRef(xmlBytes, v, &rowArena)
			switch id {
			case idAttr:
				idRef = ref
				hasID = true
			case tplAttr:
				tplRef = ref
				hasTpl = true
			default:
				if col := attrToCol[id]; col >= 0 {
					colGen[col] = rowGen
					colVals[col] = ref
				}
			}
			return true
		})

		idBytes := bytes.TrimSpace(idRef.bytes(xmlBytes, rowArena))
		tplBytes := bytes.TrimSpace(tplRef.bytes(xmlBytes, rowArena))
		idVal, ok1 := parseShopDecimalInt(idBytes)
		tplVal, ok2 := parseShopDecimalInt(tplBytes)
		if !hasID || !hasTpl || !ok1 || !ok2 {
			return nil, fmt.Errorf("ShopItemList invalid ID/TemplateID: %q/%q", string(idBytes), string(tplBytes))
		}
		outer.BeginDenseArray(2 + len(keys))
		outer.WriteInt(idVal)
		outer.WriteInt(tplVal)
		for col := 0; col < len(keys); col++ {
			if colGen[col] == rowGen {
				outer.writeXMLAttrValueBytes(boolFlags[col], colVals[col].bytes(xmlBytes, rowArena))
			} else {
				outer.WriteUndefined()
			}
		}
	}
	outer.writeUTF8VR("fb")
	outer.WriteByteArray(fbZlib)
	outer.EndDynamicObject()
	return outer.Bytes(), nil
}

func parseShopDecimalInt(b []byte) (int, bool) {
	if len(b) == 0 || len(b) > 12 {
		return 0, false
	}
	neg := false
	i := 0
	if b[0] == '+' {
		i = 1
	} else if b[0] == '-' {
		neg = true
		i = 1
	}
	if i >= len(b) {
		return 0, false
	}
	var v int64
	for ; i < len(b); i++ {
		if b[i] < '0' || b[i] > '9' {
			return 0, false
		}
		v = v*10 + int64(b[i]-'0')
	}
	if neg {
		v = -v
	}
	return int(v), true
}

// Process-wide memoization cache for compiled Turbo AMF3 payloads (bounded to 8 entries so multi-server
// workers share one 5ms compilation with 0ms hit on subsequent accounts).
var (
	turboCompileMu    sync.RWMutex
	turboCompileCache = make(map[[32]byte][]byte)
)

// CompileTurboXMLForEndpoint converts supported heavy Classic XML responses (TemplateAllList.xml &
// ShopItemList.xml) into DDT3 AMF3 binary packages, returning (amfBytes, true) on success or (nil, false)
// if unsupported or malformed (caller transparently serves original XML).
func CompileTurboXMLForEndpoint(relPath string, raw []byte) ([]byte, bool) {
	low := strings.ToLower(strings.TrimSpace(relPath))
	if idx := strings.IndexByte(low, '?'); idx >= 0 {
		low = low[:idx]
	}
	var kind byte
	switch {
	case strings.HasSuffix(low, "templatealllist.xml"):
		kind = 1
	case strings.HasSuffix(low, "shopitemlist.xml"):
		kind = 2
	default:
		return nil, false
	}
	if len(raw) == 0 {
		return nil, false
	}

	h := sha256.New()
	_, _ = h.Write([]byte{kind})
	_, _ = h.Write(raw)
	var sum [32]byte
	h.Sum(sum[:0])

	turboCompileMu.RLock()
	if cached, ok := turboCompileCache[sum]; ok {
		turboCompileMu.RUnlock()
		return cached, true
	}
	turboCompileMu.RUnlock()

	var (
		out []byte
		err error
	)
	if kind == 1 {
		out, err = EncodeTurboTemplateAllList(raw)
	} else {
		out, err = EncodeTurboShopItemList(raw)
	}
	if err != nil || len(out) == 0 {
		return nil, false
	}

	turboCompileMu.Lock()
	if len(turboCompileCache) >= 8 {
		clear(turboCompileCache)
	}
	turboCompileCache[sum] = out
	turboCompileMu.Unlock()
	return out, true
}
