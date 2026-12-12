//go:build windows

package flashhost

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestEnhancedFontRequest(t *testing.T) {
	for _, tc := range []struct{ height, width, weight int32 }{{-12, 0, 700}, {-16, 0, 400}, {-25, 0, 0}, {-18, 8, 700}, {12, 0, 400}} {
		a := logFontA{Height: tc.height, Width: tc.width, Weight: tc.weight, Italic: 1, CharSet: 134}
		w := logFontW{Height: tc.height, Width: tc.width, Weight: tc.weight, Italic: 1, CharSet: 134}
		copy(a.FaceName[:], gbkSongTi)
		copy(w.FaceName[:], wideXinSongTi[:])
		enhanceFontA(&a)
		enhanceFontW(&w)
		if a.Height != tc.height || w.Height != tc.height || a.Weight != tc.weight || w.Weight != tc.weight ||
			a.Italic != 1 || w.Italic != 1 || a.Width != tc.width || w.Width != tc.width ||
			a.CharSet != defaultCharset || w.CharSet != defaultCharset || a.Quality != antialiasedQuality || w.Quality != antialiasedQuality ||
			strings.TrimRight(string(a.FaceName[:]), "\x00") != compactFace || syscall.UTF16ToString(w.FaceName[:]) != compactFace {
			t.Errorf("request %+v: A=%+v W=%+v", tc, a, w)
		}
	}
	untouched := logFontA{Height: -12, Weight: 700, CharSet: 134}
	copy(untouched.FaceName[:], "Tahoma")
	got := untouched
	enhanceFontA(&got)
	untouched.Quality, untouched.OutPrecision = antialiasedQuality, outTTOnlyPrecis
	if got != untouched {
		t.Errorf("unexpected change to unrelated face: %+v", got)
	}
}

func BenchmarkEnhancedFontRequest(b *testing.B) {
	src := logFontA{Height: -12, Weight: 700}
	copy(src.FaceName[:], gbkSongTi)
	b.ReportAllocs()
	for b.Loop() {
		lf := src
		enhanceFontA(&lf)
	}
}

// FontLayout.swf is compiled from the adjacent .as. It contains only synthetic
// labels and reports the visible last line as well as the total line count.
func TestEnhancedFontLayoutLive(t *testing.T) {
	ocx := filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx")
	if _, err := os.Stat(ocx); os.IsNotExist(err) {
		t.Skip("local Flash OCX unavailable")
	}
	movie, err := filepath.Abs(filepath.Join("testdata", "FontLayout.swf"))
	if err != nil {
		t.Fatal(err)
	}
	samples := make(chan string, 16)
	enabled := true
	host, err := Start(Config{
		OCXPath: ocx, Movie: movie, WMode: "Window", Scale: "ShowAll", Quality: "High",
		FontEnhance: &enabled, Width: 1000, Height: 600, DesignWidth: 1000, DesignHeight: 600,
		BorderlessPopup: true, StartHidden: true, InitialMuted: true, InitialBgSync: true,
		OnEvent: func(_ *Host, e Event) {
			if e.Type == EventFSCommand && e.Arg1 == "font" {
				select {
				case samples <- e.Arg2:
				default:
				}
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { host.Close(); host.Wait() }()
	host.SetMovieSettled(true)
	if fontInstallErr != nil {
		t.Fatal(fontInstallErr)
	}
	// Force an off-screen paint after resizing. An occluded window can keep
	// the old TextField layout until the next paint even if StageRect changed.
	buf := make([]byte, 2180*1308*4)
	var reference string
	check := func(phase string, wantW int) {
		t.Helper()
		if wantW > 0 {
			w, h, err := host.CaptureBGRA(buf)
			if err != nil || w != wantW || h != wantW*3/5 {
				t.Fatalf("%s capture %dx%d: %v", phase, w, h, err)
			}
		}
		time.Sleep(240 * time.Millisecond)
		for len(samples) > 0 {
			<-samples
		}
		var rows []string
		select {
		case data := <-samples:
			rows = strings.Fields(data)
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: no layout sample", phase)
		}
		if len(rows) != 79 {
			t.Fatalf("%s: got %d rows", phase, len(rows))
		}
		if wantW == 1000 {
			reference = rows[0]
		}
		if wantW == 2090 && rows[0] == reference {
			t.Errorf("%s: still seeing 1x layout after resize", phase)
		}
		// 0,2..4: material slots; 48..50: wrapped text; 52..61: increasing
		// counter lengths; 75..76: explicit leading; 78: the same field repeatedly assigned new values.
		for i, row := range rows {
			var lines, first, visible, scroll, length int
			var height, width float64
			if _, err := fmt.Sscanf(row, "%d/%d/%f/%f/%d/%d/%d", &lines, &first, &height, &width, &visible, &scroll, &length); err != nil {
				t.Fatal(err)
			}
			single := i == 0 || (i >= 2 && i <= 4) || (i >= 52 && i <= 56) || i == 78
			if single && (lines != 1 || first != length || height > 19 || width <= 0 || width > 74 || scroll != 0) {
				t.Errorf("%s: counter %d does not fit: %s", phase, i, rows[i])
			}
			if visible != lines || scroll != 0 || ((i >= 48 && i <= 50 || i == 76) && lines != 2) {
				t.Errorf("%s: unexpected wrap or invisible line %d: %s", phase, i, rows[i])
			}
		}
		t.Logf("%s: material=%s, long=%s, description=%s", phase, rows[0], rows[61], rows[48])
	}
	for _, width := range []int{1000, 1250, 1295, 1500, 2000, 2090, 2180} {
		host.ApplyDirectNativeRect(0, -4000, 0, width, width*3/5, false)
		check(fmt.Sprint(width), width)
	}
	host.HideOwned()
	host.SetBackgroundSyncActive(true)
	if !host.CompactHiddenStage() {
		t.Fatal("compact failed")
	}
	check("compact", 0)
	host.ApplyDirectNativeRect(0, -4000, 0, 2090, 1254, false)
	check("restored", 2090)
}

func TestEmbeddedFontCache(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fonts")
	done := make(chan error, 4)
	for range cap(done) {
		go func() { done <- ensureFonts(dir) }()
	}
	for range cap(done) {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for i, spec := range fontFiles {
		if !fontFileValid(dir, i) {
			t.Fatalf("missing or invalid %s", spec.name)
		}
	}
	regular := filepath.Join(dir, fontFiles[0].name)
	before, err := os.Stat(regular)
	if err != nil {
		t.Fatal(err)
	}
	bold := filepath.Join(dir, fontFiles[1].name)
	if err := os.WriteFile(bold, []byte("truncated"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ensureFonts(dir); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(regular)
	if err != nil || !os.SameFile(before, after) || !fontFileValid(dir, 1) {
		t.Fatal("repair must replace only the damaged font")
	}
	if err := writeBundledFont(dir, 0, strings.NewReader("bad")); err == nil || !fontFileValid(dir, 0) {
		t.Fatal("partial write replaced valid font")
	}
}
