//go:build windows

package shell

import (
	"testing"

	"ddt-hub/internal/account"
	"ddt-hub/internal/flashhost"
)

func TestStageAndRulerStrictAspectAndAlignment(t *testing.T) {
	cases := []struct {
		name     string
		availW   int
		availH   int
		dpi      uint32
		rulerOn  bool
	}{
		{"compact_96dpi_ruler", 1000, 624, 96, true},
		{"medium_96dpi_ruler", 1250, 774, 96, true},
		{"maximized_1080p_ruler", 1860, 1010, 96, true},
		{"maximized_4k_200_ruler", 3400, 2040, 192, true},
		{"free_resize_odd_aspect", 1337, 845, 120, true},
		{"no_ruler_standard", 1250, 750, 96, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gameRC, rulerRC, hasRuler := ComputeStageAndRulerInWorkspace(tc.availW, tc.availH, tc.dpi, tc.rulerOn)
			gw := int(gameRC.Right - gameRC.Left)
			gh := int(gameRC.Bottom - gameRC.Top)
			if gw <= 0 || gh <= 0 {
				t.Fatalf("empty game rect: %+v", gameRC)
			}
			// Game stage must ALWAYS preserve exact 5:3!
			if gw*3 != gh*5 {
				t.Fatalf("game stage %dx%d broke 5:3 aspect ratio!", gw, gh)
			}
			if tc.rulerOn != hasRuler {
				t.Fatalf("hasRuler=%v, want %v", hasRuler, tc.rulerOn)
			}
			if hasRuler {
				if rulerRC.Left != gameRC.Left || rulerRC.Right != gameRC.Right {
					t.Fatalf("ruler horizontal bounds [%d, %d] do not match game stage [%d, %d]!",
						rulerRC.Left, rulerRC.Right, gameRC.Left, gameRC.Right)
				}
				if rulerRC.Top != gameRC.Bottom {
					t.Fatalf("ruler top %d not flush against game bottom %d", rulerRC.Top, gameRC.Bottom)
				}
				if int(rulerRC.Bottom) > tc.availH {
					t.Fatalf("ruler bottom %d overflowed workspace height %d", rulerRC.Bottom, tc.availH)
				}
				// Verify monotonic 0..10 tick distribution
				prev := -1
				for i := 0; i <= 10; i++ {
					tx := StageTickX(gw, i)
					if tx <= prev || tx >= gw {
						t.Fatalf("invalid tick %d at gw=%d: tx=%d prev=%d", i, gw, tx, prev)
					}
					prev = tx
				}
			}
		})
	}
}

func TestHotkeyValidationAndMatching(t *testing.T) {
	canon, packed, err := flashhost.NormalizeHotkey("alt+g")
	if err != nil || canon != "Alt+G" || packed == 0 {
		t.Fatalf("NormalizeHotkey(alt+g) failed: canon=%q packed=%d err=%v", canon, packed, err)
	}
	if !flashhost.MatchPackedHotkey(packed, 'G', false, true, false) {
		t.Fatalf("expected Alt+G to match")
	}
	if flashhost.MatchPackedHotkey(packed, 'G', true, true, false) {
		t.Fatalf("expected Ctrl+Alt+G NOT to match Alt+G")
	}

	// Function keys allowed standalone
	canonF, _, err := flashhost.NormalizeHotkey("f9")
	if err != nil || canonF != "F9" {
		t.Fatalf("expected F9 valid, got %q err=%v", canonF, err)
	}

	// Plain letters and reserved Ctrl+1..9 must be rejected
	if _, _, err := flashhost.NormalizeHotkey("G"); err == nil {
		t.Fatalf("expected bare letter G without modifier to be rejected")
	}
	if _, _, err := flashhost.NormalizeHotkey("Ctrl+2"); err == nil {
		t.Fatalf("expected reserved Ctrl+2 to be rejected")
	}
}

func TestStageTickYAndHeightGuidesBitmapRendering(t *testing.T) {
	heights := []int{600, 750, 900, 845}
	for _, h := range heights {
		for _, divs := range []int{3, 4, 5, 6} {
			prev := -1
			for i := 0; i <= divs; i++ {
				ty := StageTickY(h, i, divs)
				if ty <= prev || ty >= h {
					t.Fatalf("invalid StageTickY(h=%d, i=%d, divs=%d)=%d (prev=%d)", h, i, divs, ty, prev)
				}
				prev = ty
			}
		}
	}

	// Exact 600px stage expectations (standard 1000x600 5:3 Flash stage)
	want600 := map[int][]int{
		3: {200, 400},
		4: {150, 300, 450},
		5: {120, 240, 360, 480},
		6: {100, 200, 300, 400, 500},
	}
	for divs, wants := range want600 {
		for idx, want := range wants {
			if got := StageTickY(600, idx+1, divs); got != want {
				t.Fatalf("StageTickY(600, %d, %d) = %d, want %d", idx+1, divs, got, want)
			}
		}
	}

	// Verify pixel rendering for each division mode (horizontal lines + left pills + intersections)
	const w, h = 1000, 600
	for _, divs := range []int{3, 4, 5, 6} {
		pix := make([]byte, w*h*4)
		paintGuidesBitmap(pix, w, h, 96, GuidesRenderOptions{
			GuidesEnabled:       true,
			HeightGuidesEnabled: true,
			HeightDivisions:     divs,
			ColorHex:            "#00E5FF",
			OpacityPct:          65,
			ShowLabels:          true,
		})

		wantAlpha := uint8((65 * 255) / 100)
		for i := 1; i < divs; i++ {
			ty := StageTickY(h, i, divs)
			// Verify foreground dashed line pixels exist along row ty (right of left pill area)
			lineHits := 0
			for x := 40; x < w; x++ {
				off := (ty*w + x) * 4
				if pix[off+3] == wantAlpha && pix[off+0] > 0 {
					lineHits++
				}
			}
			if lineHits < 300 {
				t.Fatalf("divs=%d line %d at y=%d rendered too few foreground pixels (%d)", divs, i, ty, lineHits)
			}
			// Verify left-side label pill sits near x=4..22 vertically centered on ty
			pillOff := (ty*w + 10) * 4
			if pix[pillOff+3] == 0 {
				t.Fatalf("divs=%d expected left label pill around (10,%d) to be non-transparent", divs, ty)
			}
		}

		// Verify line crossings with vertical lines preserve full foreground alpha (no halo overwrite)
		tx5 := StageTickX(w, 5)
		tyMid := StageTickY(h, 1, divs)
		crossOff := (tyMid*w + tx5) * 4
		if pix[crossOff+3] != wantAlpha {
			t.Fatalf("divs=%d crossing (%d,%d) alpha=%d, want %d (halo must not clobber foreground line)",
				divs, tx5, tyMid, pix[crossOff+3], wantAlpha)
		}
	}

	// Verify ShowLabels=false suppresses left pills and starts horizontal lines at x=0
	pixNoLbl := make([]byte, w*h*4)
	paintGuidesBitmap(pixNoLbl, w, h, 96, GuidesRenderOptions{
		GuidesEnabled:       false,
		HeightGuidesEnabled: true,
		HeightDivisions:     4,
		ColorHex:            "#FFD600",
		OpacityPct:          80,
		ShowLabels:          false,
	})
	wantAlpha80 := uint8((80 * 255) / 100)
	if off := (150*w + 0) * 4; pixNoLbl[off+3] != wantAlpha80 {
		t.Fatalf("expected horizontal dash line to start at x=0 when ShowLabels=false, got alpha=%d", pixNoLbl[off+3])
	}
	if off := (144*w + 8) * 4; pixNoLbl[off+3] != 0 {
		t.Fatalf("expected no label pill pixels when ShowLabels=false, got alpha=%d", pixNoLbl[off+3])
	}
}

func TestPowerTableDockHeightAndWorkspaceAspect(t *testing.T) {
	p := account.DefaultPreferences()
	if got := PowerTableDockHeightDIP(p); got != 0 {
		t.Fatalf("disabled power table should have 0 dock height, got %d", got)
	}

	p.PowerTableEnabled = true
	p.PowerTableMode = "float"
	if got := PowerTableDockHeightDIP(p); got != 0 {
		t.Fatalf("floating power table should have 0 dock height, got %d", got)
	}

	p.PowerTableMode = "dock"
	dockH := PowerTableDockHeightDIP(p)
	if dockH != 55+6*23 {
		t.Fatalf("expected 6-method dock height %d, got %d", 55+6*23, dockH)
	}

	p.RulerEnabled = true
	extra := computeBottomExtraDIP(p)
	if extra != rulerDIPHeight+dockH {
		t.Fatalf("expected combined bottom extra %d, got %d", rulerDIPHeight+dockH, extra)
	}

	// Verify 5:3 game stage remains strictly 1250x750 when medium preset expands by extraBottomDIP
	stageWorkspaceH := 750 + rulerDIPHeight
	gameRC, rulerRC, hasRuler := ComputeStageAndRulerInWorkspace(1250, stageWorkspaceH, 96, true)
	if !hasRuler || (gameRC.Right-gameRC.Left) != 1250 || (gameRC.Bottom-gameRC.Top) != 750 {
		t.Fatalf("expected exact 1250x750 game stage above ruler & dock, got game=%+v ruler=%+v", gameRC, rulerRC)
	}

	if u := buildPowerTableURL("http://127.0.0.1:54321", "float"); u != "http://127.0.0.1:54321/?mode=float&view=powertable" {
		t.Fatalf("unexpected power table URL: %q", u)
	}
}
