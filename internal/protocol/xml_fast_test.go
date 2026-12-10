package protocol

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func referenceParseLightXML(t *testing.T, xmlBytes []byte) *XMLRecordResult {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(xmlBytes))
	dec.Strict = false
	res := &XMLRecordResult{
		Compressed: true,
		Items:      make([]map[string]string, 0),
	}
	depth := 0
	for {
		tok, err := dec.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("ref xml error: %v", err)
		}
		switch el := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				res.RootTag = el.Name.Local
				if len(el.Attr) > 0 {
					res.RootAttrs = make(map[string]string, len(el.Attr))
					for _, a := range el.Attr {
						res.RootAttrs[a.Name.Local] = a.Value
					}
				}
			} else if strings.EqualFold(el.Name.Local, "Item") {
				var tid, cat, name, p7 string
				for _, a := range el.Attr {
					switch a.Name.Local {
					case "TemplateID":
						tid = a.Value
					case "CategoryID":
						cat = a.Value
					case "Name":
						name = a.Value
					case "Property7":
						p7 = a.Value
					}
				}
				if tid != "" {
					row := make(map[string]string, 4)
					row["TemplateID"] = tid
					if cat != "" {
						row["CategoryID"] = cat
					}
					if name != "" {
						row["Name"] = name
					}
					if p7 != "" {
						row["Property7"] = p7
					}
					res.Items = append(res.Items, row)
				}
			}
			depth++
		case xml.EndElement:
			depth--
		}
	}
	return res
}

func TestFastXMLScannerEdgeCasesAndParity(t *testing.T) {
	// Include BOM, XML PI, comments containing fake <Item/>, CDATA, single quotes,
	// XML entities, numeric char refs, attr whitespace normalization, namespace prefix,
	// duplicate attributes (last wins), and varying schemas across consecutive <Item> rows.
	xmlText := "\xEF\xBB\xBF<?xml version=\"1.0\" encoding=\"utf-8\"?>" +
		"<!-- <Item TemplateID=\"999999\" Name=\"CommentShouldBeIgnored\" /> -->" +
		`<ns:Result value='true' note="a&gt;b &amp; 'ok'">` +
		`<ItemTemplate>` +
		`<Item TemplateID="1001" Name="剑 &amp; &quot;盾&quot;&#x21;&#32;" CategoryID="7" Property7="3" Description="line1` + "\r\n\tline2" + `" CanDrop="true" CanDrop="false" Pic="01" />` +
		`<item TemplateID="-2500" Name='单引号 &apos;A&apos;' CategoryID="11" Attack="99" Extra="newcol"></item>` +
		`<Item TemplateID="" Name="MissingIDSkippedInLight" CategoryID="1" />` +
		`</ItemTemplate><![CDATA[<Item TemplateID="888888" />]]></ns:Result>`

	got, err := ParseTemplateLightXMLRecords("TemplateAllList.xml", []byte(xmlText))
	if err != nil {
		t.Fatalf("ParseTemplateLightXMLRecords: %v", err)
	}
	cleanBytes := bytes.TrimPrefix(bytes.TrimSpace([]byte(xmlText)), []byte{0xEF, 0xBB, 0xBF})
	want := referenceParseLightXML(t, cleanBytes)
	want.Compressed = false

	if got.RootTag != want.RootTag || !reflect.DeepEqual(got.RootAttrs, want.RootAttrs) {
		t.Fatalf("root mismatch:\ngot:  %q %#v\nwant: %q %#v", got.RootTag, got.RootAttrs, want.RootTag, want.RootAttrs)
	}
	if !reflect.DeepEqual(got.Items, want.Items) {
		t.Fatalf("items mismatch:\ngot:  %#v\nwant: %#v", got.Items, want.Items)
	}

	// Verify Turbo multi-schema + unescaping + duplicate attribute handling compiles cleanly.
	turboXML := `<?xml version="1.0"?><Result value="true"><ItemTemplate>` +
		`<Item TemplateID="1001" Name="A &amp; B" Attack="10" Attack="25" Pic="01" CanDrop="false" CanDelete="true" />` +
		`<Item TemplateID="1002" Name="C" CategoryID="5" ExtraField="yes" />` +
		`</ItemTemplate></Result>`
	out, err := EncodeTurboTemplateAllList(EncodeDDTZlib([]byte(turboXML)))
	if err != nil {
		t.Fatalf("EncodeTurboTemplateAllList multi-schema: %v", err)
	}
	if !bytes.HasPrefix(out, TurboAMF3Magic) || !bytes.Contains(out, []byte("A & B")) || !bytes.Contains(out, []byte("ExtraField")) {
		t.Fatalf("unexpected multi-schema Turbo output")
	}
	// Duplicate Attack="10" Attack="25": only 25 (AMF3 int 25) should appear in inner payload, not 10.
	if bytes.Contains(out, []byte{amf3String, 0x05, '2', '5'}) {
		t.Fatalf("Attack=25 should be AMF3 int, not string")
	}

	// Verify malformed/invalid inputs fail closed.
	badInputs := []string{
		`<Result value="false"><ItemTemplate><Item TemplateID="1" /></ItemTemplate></Result>`,
		`<Result value="true"><ItemTemplate></ItemTemplate></Result>`,
		`<Result value="true"><ItemTemplate><Item Name="NoID" /></ItemTemplate></Result>`,
		`<Result value="true"><Item TemplateID="1" Name="unclosed></Result>`,
	}
	for _, in := range badInputs {
		if _, err := EncodeTurboTemplateAllList([]byte(in)); err == nil {
			t.Fatalf("expected error for invalid input: %s", in)
		}
	}
}

func TestFastDecodeDDTXMLZlibPoolRoundTrip(t *testing.T) {
	src := `<Result value="true"><Item TemplateID="1" Name="测试" /></Result>`
	z := EncodeDDTZlib([]byte(src))
	for i := 0; i < 16; i++ {
		out, comp, err := DecodeDDTXML(z)
		if err != nil || !comp || string(out) != src {
			t.Fatalf("iter %d decode mismatch: err=%v comp=%v got=%q", i, err, comp, string(out))
		}
	}
	// Invalid zlib bytes should fall back to raw payload cleanly without panicking or poisoning pool.
	rawInvalid := []byte{0x78, 0x9c, 0xff, 0x00, 0x11, 0x22}
	out, comp, err := DecodeDDTXML(rawInvalid)
	if err != nil || comp || !bytes.Equal(out, rawInvalid) {
		t.Fatalf("invalid zlib fallback failed: err=%v comp=%v len=%d", err, comp, len(out))
	}
}
