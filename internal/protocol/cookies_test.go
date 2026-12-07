package protocol

import "testing"

func TestSevenRoadPayURLHelpers(t *testing.T) {
	yes := []string{
		"http://www.wan.com/pay",
		"https://www.wan.com/pay",
		"https://www.wan.com/pay/",
		"https://www.wan.com/pay.html",
		"http://pay.wan.com/pay/index.html",
	}
	for _, u := range yes {
		if !IsSevenRoadPayURL(u) {
			t.Errorf("expected IsSevenRoadPayURL(%q)=true", u)
		}
	}
	no := []string{
		"https://pay.4399.com/?gamename=ddts",
		"https://pay.qq.com/",
		"https://www.wan.com/game/play/id/11141.html",
		"javascript:window.open('https://www.wan.com/pay')",
	}
	for _, u := range no {
		if IsSevenRoadPayURL(u) {
			t.Errorf("expected IsSevenRoadPayURL(%q)=false", u)
		}
	}

	if got := NormalizeSevenRoadPayURL("http://www.wan.com/pay"); got != "https://www.wan.com/pay.html" {
		t.Fatalf("NormalizeSevenRoadPayURL = %q", got)
	}
	if got := NormalizeSevenRoadPayURL("http://www.wan.com/pay?foo=1"); got != "https://www.wan.com/pay.html?foo=1" {
		t.Fatalf("NormalizeSevenRoadPayURL with query = %q", got)
	}
}

func TestSevenRoadPayServerCandidates(t *testing.T) {
	c4 := SevenRoadPayServerCandidates("classic_4")
	if len(c4) != 1 || c4[0].SID != "11141" || c4[0].Name != "官网经典版4区" {
		t.Fatalf("unexpected classic_4 candidates: %+v", c4)
	}
	c5 := SevenRoadPayServerCandidates("classic_5")
	if len(c5) != 1 || c5[0].SID != "11309" || c5[0].Name != "官网经典版5区" {
		t.Fatalf("unexpected classic_5 candidates: %+v", c5)
	}
	c13 := SevenRoadPayServerCandidates("classic_1_3")
	if len(c13) != 3 || c13[0].SID != "4048" || c13[1].SID != "6659" || c13[2].SID != "8665" {
		t.Fatalf("unexpected classic_1_3 candidates: %+v", c13)
	}
}

func TestParseServerConfigXMLCapturesFillPath(t *testing.T) {
	raw := []byte(`<?xml version="1.0" encoding="utf-8"?><root><config><REQUEST_PATH value="http://quest2000.ddt.7road.net/" /><FILL_PATH value="http://www.wan.com/pay" /></config></root>`)
	cfg, err := ParseServerConfigXML("http://s2000.ddt.7road.net/config.xml", raw)
	if err != nil {
		t.Fatalf("ParseServerConfigXML: %v", err)
	}
	if cfg.FillPath != "http://www.wan.com/pay" {
		t.Fatalf("FillPath = %q, want http://www.wan.com/pay", cfg.FillPath)
	}
}
