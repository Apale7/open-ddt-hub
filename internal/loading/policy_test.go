package loading

import "testing"

func TestPolicyBoundaries(t *testing.T) {
	// Keep the baseline exhaustive: new opt-ins must leave the zero values
	// alone. The paint limit protects explicitly requested high speeds.
	if got := For(" STANDARD "); got != (Policy{Mode: Standard, DirectPaintThrough: 2.4}) {
		t.Fatalf("unexpected baseline optimization: %+v", got)
	}
	fast := For(Fast)
	if fast.Mode != Fast || !fast.PreloadOCX || !fast.LoginPool || !fast.LoginXML ||
		!fast.LoadBoost || !fast.StartupSync || !fast.TuneWorker || fast.DirectPaintThrough != 2.4 ||
		fast.GameAssets || fast.TurboAMF3 || fast.ExtendedWinINet {
		t.Fatalf("recommended profile: %+v", fast)
	}
	if For("") != fast || For(" FAST ") != fast || For("obsolete") != fast {
		t.Fatal("legacy preferences must use the recommended profile")
	}
	turbo := For(" Turbo ")
	if turbo.Mode != Turbo || !turbo.PreloadOCX || !turbo.LoginXML || !turbo.LoadBoost ||
		!turbo.LoginPool || !turbo.GameAssets || !turbo.TurboAMF3 || !turbo.ExtendedWinINet ||
		turbo.DirectPaintThrough != 1.2 {
		t.Fatalf("experimental profile: %+v", turbo)
	}
}
