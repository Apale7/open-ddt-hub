//go:build windows

package worker

import (
	"strings"
	"testing"
	"time"

	"ddt-hub/internal/loading"
)

func TestWorkerBridgeProfiles(t *testing.T) {
	for _, mode := range []string{loading.Standard, loading.Fast, loading.Turbo} {
		for _, url := range []string{"", "  ", "http://127.0.0.1:18081/asset-cache/test"} {
			opts := workerBridgeOptions(loading.For(mode), url, "test")
			cached := mode != loading.Standard && strings.TrimSpace(url) != ""
			experimental := cached && mode == loading.Turbo
			if !opts.EnableTCPRelay || !opts.BindPolicyPort843 || opts.EnableStreamerCatalogTap != needsStreamerCatalogTap() {
				t.Fatalf("%s: observers lost", mode)
			}
			if (opts.SharedAssetCacheURL != "") != cached || (opts.SharedAssetCacheToken != "") != cached ||
				opts.LoginXMLOnly != (cached && mode == loading.Fast) {
				t.Fatalf("%s: wrong login cache selection (cache available: %v)", mode, strings.TrimSpace(url) != "")
			}
			if opts.EnableFlashSiteCache != experimental || opts.EnableMovieProxy != experimental ||
				opts.EnableSOLDisable != experimental || opts.EnableTurboAMF3 != experimental ||
				opts.UsePerHostMoviePath != experimental {
				t.Fatalf("%s: experimental capabilities not isolated", mode)
			}
		}
	}
}

func TestBaselinePreservesManualSyncAndSpeed(t *testing.T) {
	now := time.Now()
	p := loading.For(loading.Standard)
	bg := newBgSyncPolicy(now)
	bg.skipLoadingGuard = !p.StartupSync
	for _, reload := range []bool{false, true} {
		if reload {
			bg.ResetLoading(now)
		}
		if bg.ShouldSync(now, BackgroundSyncOff) || bg.ShouldSync(now, BackgroundSyncSmart) || !bg.ShouldSync(now, BackgroundSyncAlways) {
			t.Fatalf("unexpected baseline startup sync on reload=%v", reload)
		}
		bg.MarkLoadSettled(now)
		if bg.ShouldSync(now, BackgroundSyncOff) {
			t.Fatal("standard should not force a post-login grace period")
		}
	}
	bg.UpdateRoom(now, true, true)
	if !bg.ShouldSync(now, BackgroundSyncSmart) || bg.ShouldSync(now, BackgroundSyncOff) {
		t.Fatal("smart battle sync must still follow the manual setting")
	}
	boost := newLoadBoostPolicy(p.LoadBoost)
	if boost.OnLoadHint(now) {
		t.Fatal("standard auto-boosted")
	}
	if speed, active := boost.EffectiveSpeed(now, 1.5); speed != 1.5 || active {
		t.Fatalf("manual speed changed: %g, boost=%t", speed, active)
	}
}
