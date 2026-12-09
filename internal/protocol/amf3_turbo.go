package protocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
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
	trRef   map[string]int
	nextTr  int
}

func newAMF3Writer(capHint int) *amf3Writer {
	w := &amf3Writer{
		strRef: make(map[string]int, 1024),
		trRef:  make(map[string]int, 8),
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

func (w *amf3Writer) writeUTF8VR(s string) {
	if s == "" {
		w.buf.WriteByte(0x01) // empty string is never stored in reference table
		return
	}
	if idx, ok := w.strRef[s]; ok {
		w.writeU29(uint32(idx << 1))
		return
	}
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

func (w *amf3Writer) WriteString(s string) {
	w.buf.WriteByte(amf3String)
	w.writeUTF8VR(s)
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

// BeginTypedSealedObject starts a typed non-dynamic AMF3 object with trait-reference reuse.
func (w *amf3Writer) BeginTypedSealedObject(alias string, fields []string, traitSig string) {
	w.buf.WriteByte(amf3Object)
	if idx, ok := w.trRef[traitSig]; ok {
		// inline object (bit0=1), traits-by-ref (bit1=0), ref index in bits 2..28
		w.writeU29(uint32(idx<<2) | 0x01)
		return
	}
	w.trRef[traitSig] = w.nextTr
	w.nextTr++
	// inline object (bit0=1), inline traits (bit1=1), non-ext (bit2=0), non-dynamic (bit3=0), count in bits 4..28
	w.writeU29(uint32(len(fields)<<4) | 0x03)
	w.writeUTF8VR(alias)
	for _, f := range fields {
		w.writeUTF8VR(f)
	}
}

// writeXMLAttrValue preserves 100% exact AS3 ObjectUtils.copyPorpertiesByXML semantics:
//   - "false" -> AMF3 false
//   - "true"  -> AMF3 true
//   - Boolean-prefixed attrs ("Is*", "Can*") keep non-"true"/"false" strings (e.g. IsVouch="0") as String
//     so AS3 Boolean("0") == true matches stock ObjectUtils behavior bit-for-bit!
//   - Canonical decimal integers (no leading zeros, within signed 29-bit AMF3 int) -> AMF3 int (zero atoi in Flash).
//   - Everything else -> AMF3 String (deduplicated via AMF3 string table).
func (w *amf3Writer) writeXMLAttrValue(attrName, val string) {
	if val == "false" {
		w.WriteBool(false)
		return
	}
	if val == "true" {
		w.WriteBool(true)
		return
	}
	if !strings.HasPrefix(attrName, "Is") && !strings.HasPrefix(attrName, "Can") && isCanonicalIntString(val) {
		if n, err := strconv.Atoi(val); err == nil && n >= amf3IntMin && n <= amf3IntMax {
			w.WriteInt(n)
			return
		}
	}
	w.WriteString(val)
}

func isCanonicalIntString(s string) bool {
	if len(s) == 0 || len(s) > 10 {
		return false
	}
	start := 0
	if s[0] == '-' {
		if len(s) == 1 {
			return false
		}
		start = 1
	}
	if s[start] == '0' && len(s) > start+1 {
		// Preserve leading-zero strings like "01" or "001" as String!
		return false
	}
	for i := start; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// turboXMLRow stores parsed XML <Item> attributes in deterministic order.
type turboXMLRow struct {
	attrs map[string]string
}

func parseTurboItemRows(raw []byte) (rows []turboXMLRow, attrOrder []string, compressedFallback []byte, err error) {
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

	dec := xml.NewDecoder(bytes.NewReader(xmlBytes))
	dec.Strict = false
	seenAttr := make(map[string]struct{}, 48)
	rootValid := false
	depth := 0
	for {
		tok, tErr := dec.RawToken()
		if errors.Is(tErr, io.EOF) {
			break
		}
		if tErr != nil {
			return nil, nil, nil, fmt.Errorf("parse turbo xml: %w", tErr)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				if strings.EqualFold(xmlAttrValue(t.Attr, "value"), "true") {
					rootValid = true
				}
			} else if strings.EqualFold(t.Name.Local, "Item") {
				m := make(map[string]string, len(t.Attr))
				for _, a := range t.Attr {
					k := a.Name.Local
					m[k] = a.Value
					if _, ok := seenAttr[k]; !ok {
						seenAttr[k] = struct{}{}
						attrOrder = append(attrOrder, k)
					}
				}
				rows = append(rows, turboXMLRow{attrs: m})
			}
			depth++
		case xml.EndElement:
			depth--
		}
	}
	if !rootValid || len(rows) == 0 {
		return nil, nil, nil, errors.New("xml root not value=true or no Item rows")
	}
	sort.Strings(attrOrder)
	return rows, attrOrder, compressedFallback, nil
}

// EncodeTurboTemplateAllList compiles TemplateAllList.xml into a DDT3 Mode-1 AMF3 package
// (native Flash C++ registerClassAlias + ByteArray.readObject -> Array<ItemTemplateInfo>).
func EncodeTurboTemplateAllList(raw []byte) ([]byte, error) {
	rows, _, fbZlib, err := parseTurboItemRows(raw)
	if err != nil {
		return nil, err
	}

	// Build inner AMF3 ByteArray containing dense Array of typed "DDTHubT1" ItemTemplateInfo objects.
	inner := newAMF3Writer(len(rows) * 128)
	inner.BeginDenseArray(len(rows))
	var sigBuf strings.Builder
	for _, r := range rows {
		if r.attrs["TemplateID"] == "" {
			return nil, errors.New("TemplateAllList row missing TemplateID")
		}
		keys := make([]string, 0, len(r.attrs))
		for k := range r.attrs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		sigBuf.Reset()
		for i, k := range keys {
			if i > 0 {
				sigBuf.WriteByte(',')
			}
			sigBuf.WriteString(k)
		}
		inner.BeginTypedSealedObject("DDTHubT1", keys, sigBuf.String())
		for _, k := range keys {
			inner.writeXMLAttrValue(k, r.attrs[k])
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
	rows, allAttrs, fbZlib, err := parseTurboItemRows(raw)
	if err != nil {
		return nil, err
	}

	// Constructor takes (ID, TemplateID); remaining attributes are assigned via pre-filtered field table.
	keys := make([]string, 0, len(allAttrs))
	for _, k := range allAttrs {
		if k == "ID" || k == "TemplateID" {
			continue
		}
		keys = append(keys, k)
	}

	outer := newAMF3Writer(len(rows)*96 + len(fbZlib) + 512)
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
	outer.BeginDenseArray(len(rows))
	for _, r := range rows {
		idVal, err1 := strconv.Atoi(strings.TrimSpace(r.attrs["ID"]))
		tplVal, err2 := strconv.Atoi(strings.TrimSpace(r.attrs["TemplateID"]))
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("ShopItemList invalid ID/TemplateID: %q/%q", r.attrs["ID"], r.attrs["TemplateID"])
		}
		outer.BeginDenseArray(2 + len(keys))
		outer.WriteInt(idVal)
		outer.WriteInt(tplVal)
		for _, k := range keys {
			if v, exists := r.attrs[k]; exists {
				outer.writeXMLAttrValue(k, v)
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
