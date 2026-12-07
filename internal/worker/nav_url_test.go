package worker

import (
	"testing"
	"time"
)

func TestParseFlashCallNavigateURL(t *testing.T) {
	// Must ignore startup/UI ExternalInterface calls that contain URLs.
	ignored := []string{
		`<invoke name="isSafeFlash" returntype="xml"><arguments><string>19,0,0,162</string></arguments></invoke>`,
		`<invoke name="setFavorite" returntype="xml"><arguments><string>https://ddts.wan.com/index/guide</string><string>经典弹弹堂</string><string>2</string></arguments></invoke>`,
		`<invoke name="testConsole" returntype="xml"><arguments><string>https://ddts.wan.com/index/guide</string></arguments></invoke>`,
		`<invoke name="alterBackgroundImg" returntype="xml"><arguments><string>images/bg/2.jpg</string></arguments></invoke>`,
		`<invoke name="setTitle" returntype="xml"><arguments><string>轮到你出手了</string></arguments></invoke>`,
	}
	for _, xmlStr := range ignored {
		if got, _ := parseFlashCallNavigateURL(xmlStr, "http://www.wan.com/pay"); got != "" {
			t.Fatalf("expected ignored FlashCall %s, got %q", xmlStr, got)
		}
	}

	// Must capture window.open
	got, isRec := parseFlashCallNavigateURL(
		`<invoke name="window.open" returntype="xml"><arguments><string>http://www.wan.com/pay</string><string>_blank</string></arguments></invoke>`,
		"",
	)
	if got != "http://www.wan.com/pay" || !isRec {
		t.Fatalf("window.open = (%q, %v), want (http://www.wan.com/pay, true)", got, isRec)
	}

	// Must capture anonymous JS wrapper window.open
	got2, isRec2 := parseFlashCallNavigateURL(
		`<invoke name="function(){window.open('https://www.wan.com/pay.html','_blank');}" returntype="xml"><arguments></arguments></invoke>`,
		"",
	)
	if got2 != "https://www.wan.com/pay.html" || !isRec2 {
		t.Fatalf("anon window.open = (%q, %v)", got2, isRec2)
	}

	// Must capture FILL_JS_COMMAND with fallback config.xml FILL_PATH
	got3, isRec3 := parseFlashCallNavigateURL(
		`<invoke name="sandaFillHandler" returntype="xml"><arguments></arguments></invoke>`,
		"http://www.wan.com/pay",
	)
	if got3 != "http://www.wan.com/pay" || !isRec3 {
		t.Fatalf("sandaFillHandler = (%q, %v)", got3, isRec3)
	}
}

func TestNavDebouncer(t *testing.T) {
	d := newNavDebouncer(500 * time.Millisecond)
	t0 := time.Now()
	if !d.Allow("http://www.wan.com/pay", t0) {
		t.Fatal("first Allow should succeed")
	}
	if d.Allow("http://www.wan.com/pay", t0.Add(200*time.Millisecond)) {
		t.Fatal("duplicate within window should be suppressed")
	}
	if !d.Allow("http://www.wan.com/pay", t0.Add(600*time.Millisecond)) {
		t.Fatal("call after window should succeed")
	}
	if !d.Allow("https://ddt.wan.com/", t0.Add(650*time.Millisecond)) {
		t.Fatal("different URL should succeed immediately")
	}
}
