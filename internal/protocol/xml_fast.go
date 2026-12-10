package protocol

import (
	"bytes"
	"errors"
	"html"
	"unicode/utf8"
	"unsafe"
)

type xmlTagSpan struct {
	attrStart int
	attrEnd   int
}

func isXMLSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func xmlLocalNameBytes(b []byte) []byte {
	if idx := bytes.IndexByte(b, ':'); idx >= 0 {
		return b[idx+1:]
	}
	return b
}

func asciiEqualFoldBytes(b []byte, target string) bool {
	if len(b) != len(target) {
		return false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		t := target[i]
		if c == t {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if t >= 'A' && t <= 'Z' {
			t += 'a' - 'A'
		}
		if c != t {
			return false
		}
	}
	return true
}

func bytesAsTempString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(unsafe.SliceData(b), len(b))
}

func sliceByteOffset(base, sub []byte) int {
	if len(sub) == 0 {
		return 0
	}
	return int(uintptr(unsafe.Pointer(unsafe.SliceData(sub))) - uintptr(unsafe.Pointer(unsafe.SliceData(base))))
}

func needsXMLAttrUnescape(b []byte) bool {
	for _, c := range b {
		if c == '&' || c == '\r' || c == '\n' || c == '\t' {
			return true
		}
	}
	return false
}

// unescapeXMLAttrAppend normalizes XML attribute whitespace (\r\n/\r/\n/\t -> space) and
// decodes XML/HTML character entities, appending to dst only when needed.
func unescapeXMLAttrAppend(src, dst []byte) []byte {
	if !needsXMLAttrUnescape(src) {
		return append(dst, src...)
	}
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch c {
		case '\r':
			if i+1 < len(src) && src[i+1] == '\n' {
				i++
			}
			dst = append(dst, ' ')
		case '\n', '\t':
			dst = append(dst, ' ')
		case '&':
			semi := bytes.IndexByte(src[i+1:], ';')
			if semi < 0 || semi > 12 {
				dst = append(dst, c)
				continue
			}
			ent := src[i+1 : i+1+semi]
			handled := true
			switch string(ent) {
			case "amp":
				dst = append(dst, '&')
			case "lt":
				dst = append(dst, '<')
			case "gt":
				dst = append(dst, '>')
			case "quot":
				dst = append(dst, '"')
			case "apos":
				dst = append(dst, '\'')
			default:
				if len(ent) >= 2 && ent[0] == '#' {
					var r rune
					valid := true
					if ent[1] == 'x' || ent[1] == 'X' {
						if len(ent) < 3 {
							valid = false
						}
						for _, d := range ent[2:] {
							switch {
							case d >= '0' && d <= '9':
								r = (r << 4) | rune(d-'0')
							case d >= 'a' && d <= 'f':
								r = (r << 4) | rune(d-'a'+10)
							case d >= 'A' && d <= 'F':
								r = (r << 4) | rune(d-'A'+10)
							default:
								valid = false
							}
							if !valid || r > utf8.MaxRune {
								valid = false
								break
							}
						}
					} else {
						for _, d := range ent[1:] {
							if d < '0' || d > '9' {
								valid = false
								break
							}
							r = r*10 + rune(d-'0')
							if r > utf8.MaxRune {
								valid = false
								break
							}
						}
					}
					if valid && utf8.ValidRune(r) {
						dst = utf8.AppendRune(dst, r)
					} else {
						handled = false
					}
				} else {
					decoded := html.UnescapeString(string(src[i : i+2+semi]))
					dst = append(dst, decoded...)
				}
			}
			if handled {
				i += 1 + semi
			} else {
				dst = append(dst, c)
			}
		default:
			dst = append(dst, c)
		}
	}
	return dst
}

// forEachXMLAttr iterates valid attribute slices inside a start tag body (after tag name, before '>' or '/>').
func forEachXMLAttr(attrBytes []byte, fn func(keyLocal, valRaw []byte) bool) {
	pos := 0
	n := len(attrBytes)
	for pos < n {
		for pos < n && isXMLSpaceByte(attrBytes[pos]) {
			pos++
		}
		if pos >= n {
			return
		}
		kStart := pos
		for pos < n {
			c := attrBytes[pos]
			if c == '=' || isXMLSpaceByte(c) {
				break
			}
			pos++
		}
		kRaw := attrBytes[kStart:pos]
		for pos < n && isXMLSpaceByte(attrBytes[pos]) {
			pos++
		}
		if pos >= n || attrBytes[pos] != '=' {
			return
		}
		pos++
		for pos < n && isXMLSpaceByte(attrBytes[pos]) {
			pos++
		}
		if pos >= n {
			return
		}
		q := attrBytes[pos]
		if q != '"' && q != '\'' {
			return
		}
		pos++
		relEnd := bytes.IndexByte(attrBytes[pos:], q)
		if relEnd < 0 {
			return
		}
		vRaw := attrBytes[pos : pos+relEnd]
		pos += relEnd + 1
		if !fn(xmlLocalNameBytes(kRaw), vRaw) {
			return
		}
	}
}

// scanDDTItemTags walks XML elements without reflection or heap allocations per attribute.
// When onRoot is non-nil it receives (rootTagLocal, rootAttrBytes); onItem receives (itemAttrBytes)
// for every <Item>/<item> element at depth >= 1.
func scanDDTItemTags(
	xmlBytes []byte,
	onRoot func(tagLocal, attrBytes []byte),
	onItem func(span xmlTagSpan) error,
) error {
	pos := 0
	n := len(xmlBytes)
	depth := 0
	for pos < n {
		lt := bytes.IndexByte(xmlBytes[pos:], '<')
		if lt < 0 {
			break
		}
		pos += lt + 1
		if pos >= n {
			return errors.New("xml unexpected EOF after '<'")
		}
		switch xmlBytes[pos] {
		case '?':
			end := bytes.Index(xmlBytes[pos+1:], []byte("?>"))
			if end < 0 {
				return errors.New("xml unclosed processing instruction")
			}
			pos += 1 + end + 2
			continue
		case '!':
			if pos+2 < n && xmlBytes[pos+1] == '-' && xmlBytes[pos+2] == '-' {
				end := bytes.Index(xmlBytes[pos+3:], []byte("-->"))
				if end < 0 {
					return errors.New("xml unclosed comment")
				}
				pos += 3 + end + 3
				continue
			}
			if bytes.HasPrefix(xmlBytes[pos+1:], []byte("[CDATA[")) {
				end := bytes.Index(xmlBytes[pos+8:], []byte("]]>"))
				if end < 0 {
					return errors.New("xml unclosed CDATA")
				}
				pos += 8 + end + 3
				continue
			}
			pos++
			var quote byte
			for pos < n {
				c := xmlBytes[pos]
				if quote != 0 {
					if c == quote {
						quote = 0
					}
				} else if c == '"' || c == '\'' {
					quote = c
				} else if c == '>' {
					pos++
					break
				}
				pos++
			}
			continue
		case '/':
			gt := bytes.IndexByte(xmlBytes[pos+1:], '>')
			if gt < 0 {
				return errors.New("xml unclosed end element")
			}
			pos += 1 + gt + 1
			if depth > 0 {
				depth--
			}
			continue
		}

		nameStart := pos
		for pos < n {
			c := xmlBytes[pos]
			if isXMLSpaceByte(c) || c == '/' || c == '>' {
				break
			}
			if c == '<' {
				return errors.New("xml unexpected '<' in tag name")
			}
			pos++
		}
		if pos == nameStart {
			return errors.New("xml empty tag name")
		}
		tagLocal := xmlLocalNameBytes(xmlBytes[nameStart:pos])
		attrStart := pos
		attrEnd := pos
		selfClose := false
		for {
			for pos < n && isXMLSpaceByte(xmlBytes[pos]) {
				pos++
			}
			if pos >= n {
				return errors.New("xml unclosed start tag")
			}
			c := xmlBytes[pos]
			if c == '>' {
				attrEnd = pos
				pos++
				break
			}
			if c == '/' {
				if pos+1 >= n || xmlBytes[pos+1] != '>' {
					return errors.New("xml unexpected '/' in start tag")
				}
				attrEnd = pos
				selfClose = true
				pos += 2
				break
			}
			kStart := pos
			for pos < n {
				kc := xmlBytes[pos]
				if kc == '=' || isXMLSpaceByte(kc) {
					break
				}
				if kc == '>' || kc == '<' || kc == '/' || kc == '"' || kc == '\'' {
					return errors.New("xml invalid attribute name")
				}
				pos++
			}
			if pos == kStart {
				return errors.New("xml empty attribute name")
			}
			for pos < n && isXMLSpaceByte(xmlBytes[pos]) {
				pos++
			}
			if pos >= n || xmlBytes[pos] != '=' {
				return errors.New("xml expected '=' after attribute")
			}
			pos++
			for pos < n && isXMLSpaceByte(xmlBytes[pos]) {
				pos++
			}
			if pos >= n || (xmlBytes[pos] != '"' && xmlBytes[pos] != '\'') {
				return errors.New("xml expected attribute quote")
			}
			q := xmlBytes[pos]
			pos++
			relEnd := bytes.IndexByte(xmlBytes[pos:], q)
			if relEnd < 0 {
				return errors.New("xml unclosed attribute quote")
			}
			pos += relEnd + 1
		}

		if depth == 0 && onRoot != nil {
			onRoot(tagLocal, xmlBytes[attrStart:attrEnd])
		} else if depth > 0 && asciiEqualFoldBytes(tagLocal, "Item") && onItem != nil {
			if err := onItem(xmlTagSpan{attrStart: attrStart, attrEnd: attrEnd}); err != nil {
				return err
			}
		}
		if !selfClose {
			depth++
		}
	}
	return nil
}
