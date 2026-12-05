package winres

import (
	"image"
	"image/color"
	"testing"
)

func TestBuildMultiSizeICOAndSyso(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 512, 512))
	for y := 0; y < 512; y++ {
		for x := 0; x < 512; x++ {
			src.SetNRGBA(x, y, color.NRGBA{R: 0, G: 102, B: 184, A: 255})
		}
	}
	ico, png256, err := BuildMultiSizeICO(src)
	if err != nil {
		t.Fatalf("BuildMultiSizeICO failed: %v", err)
	}
	if len(ico) < 1024 || len(png256) < 256 {
		t.Fatalf("unexpectedly small outputs: ico=%d png256=%d", len(ico), len(png256))
	}
	syso, err := BuildAMD64Syso(ico, "0.1.0")
	if err != nil {
		t.Fatalf("BuildAMD64Syso failed: %v", err)
	}
	if len(syso) <= len(ico) {
		t.Fatalf("syso size %d should exceed ico size %d", len(syso), len(ico))
	}
}
