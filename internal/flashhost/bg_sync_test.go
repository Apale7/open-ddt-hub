//go:build windows

package flashhost

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func locateTestFlashOCX() string {
	candidates := []string{
		filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx"),
		filepath.Join("..", "..", "ddthub-data", "runtime", "flash", "Flash64_19_0_0_162.ocx"),
	}
	if appData := os.Getenv("APPDATA"); appData != "" {
		candidates = append(candidates, filepath.Join(appData, "ddt-hub", "runtime", "flash", "Flash64_19_0_0_162.ocx"))
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

func TestProcessPowerThrottlingToggle(t *testing.T) {
	_ = SetProcessPowerThrottlingDisabled(true)
	_ = SetProcessPowerThrottlingDisabled(false)
}

func TestFlashOCXBackgroundSyncHiddenFrameRate(t *testing.T) {
	ocxPath := locateTestFlashOCX()
	if ocxPath == "" {
		t.Skip("local Flash64_19_0_0_162.ocx not present")
	}
	defer SetSpeedMultiplier(1.0)

	swfPath := filepath.Join(t.TempDir(), "bg_sync_probe.swf")
	if err := os.WriteFile(swfPath, buildSpeedVerifySWF(25), 0o600); err != nil {
		t.Fatalf("write swf: %v", err)
	}

	SetHighResTimer(true)
	defer SetHighResTimer(false)
	SetProcessPowerThrottlingDisabled(true)
	defer SetProcessPowerThrottlingDisabled(false)

	statCh := make(chan string, 8)
	host, err := Start(Config{
		OCXPath:         ocxPath,
		Title:           "BgSync Live Probe",
		Movie:           swfPath,
		WMode:           "Direct",
		Scale:           "ShowAll",
		Quality:         "Low",
		InitialSpeed:    1.0,
		InitialBgSync:   true,
		Width:           1000,
		Height:          600,
		BorderlessPopup: true,
		StartHidden:     true,
		InitialMuted:    true,
		OnEvent: func(h *Host, ev Event) {
			if ev.Type == EventFSCommand && ev.Arg1 == "stat" {
				select {
				case statCh <- ev.Arg2:
				default:
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		host.SetBackgroundSyncActive(false)
		host.Close()
		host.Wait()
	}()

	readStat := func() (fc, gt int) {
		for len(statCh) > 0 {
			<-statCh
		}
		if err := host.ClickStage(200, 150); err != nil {
			t.Fatalf("ClickStage: %v", err)
		}
		select {
		case raw := <-statCh:
			parts := strings.Split(raw, "|")
			fc, _ = strconv.Atoi(parts[0])
			gt, _ = strconv.Atoi(parts[1])
			return fc, gt
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for Flash click response")
			return 0, 0
		}
	}

	measureFPS := func(dur time.Duration) (fps float64, dFrames, dTimer int) {
		f0, t0 := readStat()
		time.Sleep(dur)
		f1, t1 := readStat()
		return float64(f1-f0) / dur.Seconds(), f1 - f0, t1 - t0
	}

	time.Sleep(200 * time.Millisecond)

	// Confirm OS window stays genuinely hidden (SW_HIDE)
	if vis, _, _ := procIsWindowVisibleTest.Call(host.HWND()); vis != 0 {
		t.Fatalf("expected host HWND to stay genuinely SW_HIDE (OS IsWindowVisible=0)")
	}

	// 1. StartHidden + InitialBgSync=true -> immediate full ~25fps on cold hidden startup!
	fpsBootOn, dfBoot, dtBoot := measureFPS(600 * time.Millisecond)
	t.Logf("StartHidden + InitialBgSync=true:  %.2f fps (dFrames=%d, dTimer=%dms)", fpsBootOn, dfBoot, dtBoot)
	if fpsBootOn < 20.0 {
		t.Fatalf("expected StartHidden + InitialBgSync=true >= 20fps, got %.2f fps", fpsBootOn)
	}

	// 2. Disable bgSync while hidden -> drops cleanly to idle sleep (< 8fps) to save CPU
	host.SetBackgroundSyncActive(false)
	time.Sleep(450 * time.Millisecond)
	fpsHiddenOff, dfOff, dtOff := measureFPS(850 * time.Millisecond)
	t.Logf("StartHidden + bgSync=false:        %.2f fps (dFrames=%d, dTimer=%dms)", fpsHiddenOff, dfOff, dtOff)
	if fpsHiddenOff > 8.0 {
		t.Fatalf("expected hidden idle sleep <= 8fps when bgSync=false, got %.2f fps", fpsHiddenOff)
	}

	// 3. Re-enable bgSync while hidden -> immediately recovers to full ~25fps with OS window still SW_HIDE
	host.SetBackgroundSyncActive(true)
	time.Sleep(400 * time.Millisecond)
	fpsHiddenOn, dfOn, dtOn := measureFPS(600 * time.Millisecond)
	t.Logf("StartHidden + bgSync=true again:   %.2f fps (dFrames=%d, dTimer=%dms)", fpsHiddenOn, dfOn, dtOn)
	if fpsHiddenOn < 20.0 {
		t.Fatalf("expected StartHidden + bgSync=true >= 20fps, got %.2f fps", fpsHiddenOn)
	}
	if vis, _, _ := procIsWindowVisibleTest.Call(host.HWND()); vis != 0 {
		t.Fatalf("OS IsWindowVisible must remain 0 while bgSync=true")
	}

	// 4. Foreground -> HideOwned() transition: verify both sleep (false) and 0-drift sync (true)
	host.ApplyDirectNativeRect(0, 120, 120, 1000, 600, false)
	time.Sleep(150 * time.Millisecond)
	fpsVis, dfVis, dtVis := measureFPS(500 * time.Millisecond)
	t.Logf("Visible foreground:                %.2f fps (dFrames=%d, dTimer=%dms)", fpsVis, dfVis, dtVis)

	host.SetBackgroundSyncActive(false)
	host.HideOwned()
	time.Sleep(450 * time.Millisecond)
	fpsAfterHideOff, dfAHOff, dtAHOff := measureFPS(850 * time.Millisecond)
	t.Logf("After HideOwned bgSync=false:      %.2f fps (dFrames=%d, dTimer=%dms)", fpsAfterHideOff, dfAHOff, dtAHOff)
	if fpsAfterHideOff > 8.0 {
		t.Fatalf("expected HideOwned + bgSync=false <= 8fps, got %.2f fps", fpsAfterHideOff)
	}

	host.SetBackgroundSyncActive(true)
	time.Sleep(400 * time.Millisecond)
	fpsAfterHideOn, dfAHOn, dtAHOn := measureFPS(600 * time.Millisecond)
	t.Logf("After HideOwned bgSync=true:       %.2f fps (dFrames=%d, dTimer=%dms)", fpsAfterHideOn, dfAHOn, dtAHOn)
	if fpsAfterHideOn < 20.0 {
		t.Fatalf("expected HideOwned + bgSync=true >= 20fps, got %.2f fps", fpsAfterHideOn)
	}

	// 5. CompactHiddenStage (1000x600 zero-paint ShowAll) must preserve full 1x and 5x ActionScript sync while hidden,
	//    and restore cleanly to 1500x900 when returning to foreground.
	host.SetMovieSettled(true)
	if !host.CompactHiddenStage() {
		t.Fatalf("expected CompactHiddenStage() to compact settled hidden host")
	}
	var compactRC rect
	host.runOnUI(func() {
		procGetClientRect.Call(host.HWND(), uintptr(unsafe.Pointer(&compactRC)))
	})
	if compactRC.Right != BgCompactWidth || compactRC.Bottom != BgCompactHeight {
		t.Fatalf("expected compacted hidden stage %dx%d, got %dx%d",
			BgCompactWidth, BgCompactHeight, compactRC.Right, compactRC.Bottom)
	}
	fpsCompact1x, dfC1, dtC1 := measureFPS(500 * time.Millisecond)
	t.Logf("Compact 1000x600 bgSync 1.0x:      %.2f fps (dFrames=%d, dTimer=%dms)", fpsCompact1x, dfC1, dtC1)
	if fpsCompact1x < 20.0 {
		t.Fatalf("expected CompactHiddenStage 1.0x >= 20fps, got %.2f fps", fpsCompact1x)
	}

	host.SetSpeedMultiplier(5.0)
	time.Sleep(100 * time.Millisecond)
	fpsCompact5x, dfC5, dtC5 := measureFPS(400 * time.Millisecond)
	t.Logf("Compact 1000x600 bgSync 5.0x:      %.2f fps (dFrames=%d, dTimer=%dms)", fpsCompact5x, dfC5, dtC5)
	host.SetSpeedMultiplier(1.0)
	if fpsCompact5x < 90.0 {
		t.Fatalf("expected CompactHiddenStage 5.0x >= 90fps (full dungeon speed sync!), got %.2f fps", fpsCompact5x)
	}

	host.ApplyDirectNativeRect(0, 120, 120, 1500, 900, false)
	var restoredRC rect
	host.runOnUI(func() {
		procGetClientRect.Call(host.HWND(), uintptr(unsafe.Pointer(&restoredRC)))
	})
	if restoredRC.Right != 1500 || restoredRC.Bottom != 900 {
		t.Fatalf("expected ApplyDirectNativeRect to restore 1500x900 after compact, got %dx%d",
			restoredRC.Right, restoredRC.Bottom)
	}
}
