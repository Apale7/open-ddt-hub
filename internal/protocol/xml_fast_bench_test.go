package protocol

import (
	"bytes"
	"fmt"
	"testing"
)

func buildBenchTemplateAllListXML(count int, compress bool) []byte {
	var b bytes.Buffer
	b.Grow(count * 380)
	b.WriteString(`<Result value="true" message="Success!"><ItemTemplate>`)
	for i := 0; i < count; i++ {
		id := 1000 + i
		if i%200 == 0 {
			id = -2500 - i
		}
		name := fmt.Sprintf("测试装备 #%d &amp; 强化", i)
		pic := fmt.Sprintf("prop%d", id)
		if i%10 == 0 {
			pic = "01"
		}
		fmt.Fprintf(&b, `<Item TemplateID="%d" Name="%s" CategoryID="%d" Description="描述文本 %d" Attack="%d" Defence="%d" Agility="%d" Luck="%d" Level="1" Pic="%s" AddTime="0" CanDrop="true" CanDelete="false" CanEquip="true" CanUse="false" NeedLevel="1" NeedSex="0" Price="1000" Property1="%d" Property2="0" Property3="0" Property4="0" Property5="0" Property6="0" Property7="2" Property8="0" Quality="3" RefineryLevel="-1" ReclaimType="0" ReclaimValue="0" Script="" SuitId="0" />`,
			id, name, (i%15)+1, i, (i%50)*3, (i%40)*2, i%30, i%25, pic, i%12)
	}
	b.WriteString(`</ItemTemplate></Result>`)
	if compress {
		return EncodeDDTZlib(b.Bytes())
	}
	return b.Bytes()
}

func buildBenchShopItemListXML(count int) []byte {
	var b bytes.Buffer
	b.Grow(count * 220)
	b.WriteString(`<Result value="true" message="Success!"><Store>`)
	for i := 0; i < count; i++ {
		fmt.Fprintf(&b, `<Item ID="%d" ShopID="1000" TemplateID="%d" BuyType="1" IsContinue="true" IsBind="1" IsCheap="false" IsVouch="0" Label="0" Beat="1.00" AUnit="1" APrice1="-1" AValue1="100" LimitCount="-1" StartDate="2000-01-01T00:00:00" EndDate="2099-01-01T00:00:00" />`,
			10000+i, 1000+i)
	}
	b.WriteString(`</Store></Result>`)
	return EncodeDDTZlib(b.Bytes())
}

func BenchmarkDecodeDDTXMLZlib(b *testing.B) {
	raw := buildBenchTemplateAllListXML(2000, true)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		xmlBytes, compressed, err := DecodeDDTXML(raw)
		if err != nil || !compressed || len(xmlBytes) == 0 {
			b.Fatalf("unexpected result: len=%d compressed=%v err=%v", len(xmlBytes), compressed, err)
		}
	}
}

func BenchmarkParseTemplateLightXML(b *testing.B) {
	raw := buildBenchTemplateAllListXML(2000, true)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := ParseTemplateLightXMLRecords("TemplateAllList.xml", raw)
		if err != nil || len(res.Items) != 2000 {
			b.Fatalf("unexpected result: items=%v err=%v", len(res.Items), err)
		}
	}
}

func BenchmarkEncodeTurboTemplateAllList(b *testing.B) {
	raw := buildBenchTemplateAllListXML(5700, true)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := EncodeTurboTemplateAllList(raw)
		if err != nil || len(out) == 0 {
			b.Fatalf("unexpected error: %v", err)
		}
	}
}

func BenchmarkEncodeTurboShopItemList(b *testing.B) {
	raw := buildBenchShopItemListXML(1500)
	b.SetBytes(int64(len(raw)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := EncodeTurboShopItemList(raw)
		if err != nil || len(out) == 0 {
			b.Fatalf("unexpected error: %v", err)
		}
	}
}
