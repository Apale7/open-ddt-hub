package protocol

import "testing"

func TestExtractACFLRunContent(t *testing.T) {
	htmlPage := `<html><body><script>
		AC_FL_RunContent('width','1000','height','600','src','Loading?v=54','FlashVars','user=demo&key=sec123&config=config.xml','wmode','opaque','bgcolor','#000000');
	</script></body></html>`
	p, ok := ExtractFlashLaunchParams(htmlPage, "http://s4.ddt.example/game/Default.aspx")
	if !ok {
		t.Fatal("expected AC_FL_RunContent to be extracted")
	}
	if p.MovieURL != "http://s4.ddt.example/game/Loading.swf?v=54" {
		t.Fatalf("MovieURL = %q", p.MovieURL)
	}
	if p.FlashVars != "user=demo&key=sec123&config=config.xml" {
		t.Fatalf("FlashVars = %q", p.FlashVars)
	}
	if p.WMode != "Direct" {
		t.Fatalf("WMode = %q", p.WMode)
	}
}
