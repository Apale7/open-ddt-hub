//go:build windows

package flashhost

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func TestSpeedMultiplierNormalizationAndCentiEncoding(t *testing.T) {
	cases := []struct {
		in      float64
		wantUI  float64
		wantEff float64
		centi   uint32
	}{
		{0.001, 0.01, 0.01, 1},
		{0.01, 0.01, 0.01, 1},
		{0.126, 0.13, 0.13, 13},
		{0.25, 0.25, 0.25, 25},
		{0.994, 0.99, 0.99, 99},
		{0.996, 1.0, 1.0, 100},
		{1.0, 1.0, 1.0, 100},
		{1.26, 1.3, 1.3, 130}, // >= 1 supports 1 decimal place only!
		{2.0, 2.0, 2.0, 200},
		{15.84, 15.8, 15.8, 1580},
		{40.0, 40.0, 40.0, 4000},
		{100.0, 100.0, 40.0, 10000}, // > 40 silently caps engine at 40.0x
		{256.0, 256.0, 40.0, 25600},
		{999.9, 256.0, 40.0, 25600},
	}

	for _, tc := range cases {
		gotUI := NormalizeSpeedMultiplier(tc.in)
		if math.Abs(gotUI-tc.wantUI) > 1e-6 {
			t.Fatalf("NormalizeSpeedMultiplier(%v) = %v, want %v", tc.in, gotUI, tc.wantUI)
		}
		gotEff := EffectiveEngineMultiplier(tc.in)
		if math.Abs(gotEff-tc.wantEff) > 1e-6 {
			t.Fatalf("EffectiveEngineMultiplier(%v) = %v, want %v", tc.in, gotEff, tc.wantEff)
		}
		gotCenti := SpeedToCenti(tc.in)
		if gotCenti != tc.centi {
			t.Fatalf("SpeedToCenti(%v) = %d, want %d", tc.in, gotCenti, tc.centi)
		}
		roundtrip := SpeedFromCenti(gotCenti)
		if math.Abs(roundtrip-tc.wantUI) > 1e-6 {
			t.Fatalf("SpeedFromCenti(%d) = %v, want %v", gotCenti, roundtrip, tc.wantUI)
		}
	}
}

func TestHotkeyExtensionsAndBuiltinTabCycle(t *testing.T) {
	canon, packed, err := NormalizeHotkey(" alt + s ")
	if err != nil || canon != "Alt+S" || packed == 0 {
		t.Fatalf("expected Alt+S valid, got canon=%q packed=0x%X err=%v", canon, packed, err)
	}
	if !MatchPackedHotkey(packed, 'S', false, true, false) {
		t.Fatalf("expected Alt+S to match VK 'S' with Alt")
	}

	canonNav, packedNav, err := NormalizeHotkey("Alt+Left")
	if err != nil || canonNav != "Alt+Left" || packedNav == 0 {
		t.Fatalf("expected Alt+Left valid, got canon=%q err=%v", canonNav, err)
	}

	// Built-in browser tab shortcuts must be recognized and reserved
	if d, ok := IsBuiltinCycleSessionKey(vkTabKey, true, false, false); !ok || d != 1 {
		t.Fatalf("expected Ctrl+Tab -> +1, got %d %v", d, ok)
	}
	if d, ok := IsBuiltinCycleSessionKey(vkTabKey, true, false, true); !ok || d != -1 {
		t.Fatalf("expected Ctrl+Shift+Tab -> -1, got %d %v", d, ok)
	}
	if d, ok := IsBuiltinCycleSessionKey(vkNextKey, true, false, false); !ok || d != 1 {
		t.Fatalf("expected Ctrl+PageDown -> +1, got %d %v", d, ok)
	}
	if d, ok := IsBuiltinCycleSessionKey(vkPriorKey, true, false, false); !ok || d != -1 {
		t.Fatalf("expected Ctrl+PageUp -> -1, got %d %v", d, ok)
	}
	for _, reserved := range []string{"Ctrl+Tab", "Ctrl+Shift+Tab", "Ctrl+PageUp", "Ctrl+PageDown", "Ctrl+1"} {
		if _, _, err := NormalizeHotkey(reserved); err == nil {
			t.Fatalf("expected reserved shortcut %q to be rejected for custom rebinding", reserved)
		}
	}

	// Speed preset Alt+1..9 bitmask matching (main digits only, never numpad or extra modifiers)
	mask := uint32((1 << 0) | (1 << 2) | (1 << 8)) // Alt+1, Alt+3, Alt+9
	if slot, ok := MatchSpeedPresetHotkey(mask, '1', false, true, false); !ok || slot != 0 {
		t.Fatalf("expected Alt+1 -> slot 0, got slot=%d ok=%v", slot, ok)
	}
	if slot, ok := MatchSpeedPresetHotkey(mask, '3', false, true, false); !ok || slot != 2 {
		t.Fatalf("expected Alt+3 -> slot 2, got slot=%d ok=%v", slot, ok)
	}
	if slot, ok := MatchSpeedPresetHotkey(mask, '9', false, true, false); !ok || slot != 8 {
		t.Fatalf("expected Alt+9 -> slot 8, got slot=%d ok=%v", slot, ok)
	}
	if _, ok := MatchSpeedPresetHotkey(mask, '2', false, true, false); ok {
		t.Fatalf("expected masked-out Alt+2 not to match")
	}
	if _, ok := MatchSpeedPresetHotkey(mask, '1', true, true, false); ok {
		t.Fatalf("expected Ctrl+Alt+1 not to match speed preset")
	}
	if _, ok := MatchSpeedPresetHotkey(mask, '1', false, true, true); ok {
		t.Fatalf("expected Alt+Shift+1 not to match speed preset")
	}
	if _, ok := MatchSpeedPresetHotkey(mask, 0x61, false, true, false); ok { // VK_NUMPAD1
		t.Fatalf("expected Alt+Numpad1 not to match speed preset")
	}
}

func TestMatchBuiltinBrowserHotkey(t *testing.T) {
	cases := []struct {
		name      string
		vk        uint32
		ctrl      bool
		alt       bool
		shift     bool
		wantAct   uintptr
		wantMatch bool
	}{
		{"Ctrl+W closes active", 'W', true, false, false, HotkeyActionCloseActiveSession, true},
		{"Ctrl+F4 closes active", vkF4Key, true, false, false, HotkeyActionCloseActiveSession, true},
		{"Ctrl+Shift+T reopens closed", 'T', true, false, true, HotkeyActionReopenClosedSession, true},
		{"Ctrl+R reloads active", 'R', true, false, false, HotkeyActionReloadActiveSession, true},
		{"F5 reloads active", vkF5Key, false, false, false, HotkeyActionReloadActiveSession, true},
		{"Ctrl+Shift+R restarts active", 'R', true, false, true, HotkeyActionRestartActiveSession, true},
		{"Ctrl+F5 restarts active", vkF5Key, true, false, false, HotkeyActionRestartActiveSession, true},
		{"Ctrl+M toggles mute", 'M', true, false, false, HotkeyActionToggleMuteActiveSession, true},
		{"Ctrl+B toggles sidebar", 'B', true, false, false, HotkeyActionToggleSidebar, true},
		{"Ctrl+Alt+Shift+R stays emergency theme reset", 'R', true, true, true, 0, false},
		{"Alt+W ignored", 'W', false, true, false, 0, false},
		{"Plain W ignored", 'W', false, false, false, 0, false},
		{"Plain R ignored", 'R', false, false, false, 0, false},
		{"Ctrl+T ignored", 'T', true, false, false, 0, false},
	}
	for _, tc := range cases {
		act, ok := MatchBuiltinBrowserHotkey(tc.vk, tc.ctrl, tc.alt, tc.shift)
		if ok != tc.wantMatch || act != tc.wantAct {
			t.Fatalf("%s: got (act=%d, ok=%v), want (act=%d, ok=%v)", tc.name, act, ok, tc.wantAct, tc.wantMatch)
		}
	}
}

func buildSpeedVerifySWF(fps uint8) []byte {
	pushStr := func(s string) []byte {
		var buf bytes.Buffer
		buf.WriteByte(0x96)
		_ = binary.Write(&buf, binary.LittleEndian, uint16(len(s)+2))
		buf.WriteByte(0x00)
		buf.WriteString(s)
		buf.WriteByte(0x00)
		return buf.Bytes()
	}
	pushInt := func(v int32) []byte {
		var buf bytes.Buffer
		buf.WriteByte(0x96)
		_ = binary.Write(&buf, binary.LittleEndian, uint16(5))
		buf.WriteByte(0x07)
		_ = binary.Write(&buf, binary.LittleEndian, v)
		return buf.Bytes()
	}
	defineFn := func(body []byte) []byte {
		body = append(body, 0x00)
		var hdr bytes.Buffer
		hdr.WriteByte(0x00)
		_ = binary.Write(&hdr, binary.LittleEndian, uint16(0))
		_ = binary.Write(&hdr, binary.LittleEndian, uint16(len(body)))
		var out bytes.Buffer
		out.WriteByte(0x9B)
		_ = binary.Write(&out, binary.LittleEndian, uint16(hdr.Len()))
		out.Write(hdr.Bytes())
		out.Write(body)
		return out.Bytes()
	}
	makeTag := func(code uint16, payload []byte) []byte {
		var buf bytes.Buffer
		if len(payload) < 0x3F {
			_ = binary.Write(&buf, binary.LittleEndian, (code<<6)|uint16(len(payload)))
		} else {
			_ = binary.Write(&buf, binary.LittleEndian, (code<<6)|0x3F)
			_ = binary.Write(&buf, binary.LittleEndian, uint32(len(payload)))
		}
		buf.Write(payload)
		return buf.Bytes()
	}

	var action bytes.Buffer
	action.Write(pushStr("_root"))
	action.WriteByte(0x1C)
	action.Write(pushStr("fc"))
	action.Write(pushInt(0))
	action.WriteByte(0x4F)

	var efBody bytes.Buffer
	efBody.Write(pushStr("_root"))
	efBody.WriteByte(0x1C)
	efBody.Write(pushStr("fc"))
	efBody.Write(pushStr("_root"))
	efBody.WriteByte(0x1C)
	efBody.Write(pushStr("fc"))
	efBody.WriteByte(0x4E)
	efBody.Write(pushInt(1))
	efBody.WriteByte(0x47)
	efBody.WriteByte(0x4F)

	action.Write(pushStr("_root"))
	action.WriteByte(0x1C)
	action.Write(pushStr("onEnterFrame"))
	action.Write(defineFn(efBody.Bytes()))
	action.WriteByte(0x4F)

	var clickBody bytes.Buffer
	clickBody.Write(pushStr("FSCommand:stat"))
	clickBody.Write(pushStr("_root"))
	clickBody.WriteByte(0x1C)
	clickBody.Write(pushStr("fc"))
	clickBody.WriteByte(0x4E)
	clickBody.Write(pushStr("|"))
	clickBody.WriteByte(0x47)
	clickBody.WriteByte(0x34) // getTimer()
	clickBody.WriteByte(0x47)
	clickBody.Write([]byte{0x9A, 0x01, 0x00, 0x00})

	action.Write(pushStr("_root"))
	action.WriteByte(0x1C)
	action.Write(pushStr("onMouseDown"))
	action.Write(defineFn(clickBody.Bytes()))
	action.WriteByte(0x4F)
	action.Write([]byte{0x07, 0x00})

	var tags bytes.Buffer
	tags.Write(makeTag(9, []byte{0x11, 0x22, 0x33}))
	tags.Write(makeTag(12, action.Bytes()))
	tags.Write(makeTag(1, nil))
	tags.Write(makeTag(0, nil))

	rectBytes := []byte{0x78, 0x00, 0x04, 0xE2, 0x00, 0x00, 0x02, 0xEE, 0x00}
	var body bytes.Buffer
	body.Write(rectBytes)
	_ = binary.Write(&body, binary.LittleEndian, uint16(fps)<<8)
	_ = binary.Write(&body, binary.LittleEndian, uint16(1))
	body.Write(tags.Bytes())

	var swf bytes.Buffer
	swf.WriteString("FWS")
	swf.WriteByte(8)
	_ = binary.Write(&swf, binary.LittleEndian, uint32(8+body.Len()))
	swf.Write(body.Bytes())
	return swf.Bytes()
}

func TestFlashOCXLiveSpeedControlAndInstantSlowdownWakeup(t *testing.T) {
	ocxPath := filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx")
	if _, err := os.Stat(ocxPath); err != nil {
		t.Skipf("local Flash OCX not present at %s: %v", ocxPath, err)
	}
	defer SetSpeedMultiplier(1.0)

	swfPath := filepath.Join(t.TempDir(), "speed_verify.swf")
	if err := os.WriteFile(swfPath, buildSpeedVerifySWF(25), 0o600); err != nil {
		t.Fatalf("write swf: %v", err)
	}

	SetHighResTimer(true)
	defer SetHighResTimer(false)

	statCh := make(chan string, 8)
	host, err := Start(Config{
		OCXPath:         ocxPath,
		Title:           "Speed Hook Live Test",
		Movie:           swfPath,
		WMode:           "Direct",
		Scale:           "ShowAll",
		InitialSpeed:    1.0,
		Width:           1000,
		Height:          600,
		BorderlessPopup: true,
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
		SetSpeedMultiplier(1.0)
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
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for Flash click response")
			return 0, 0
		}
	}

	measureRate := func(rate float64) (fps float64, dTimer int) {
		host.SetSpeedMultiplier(rate)
		time.Sleep(60 * time.Millisecond)
		f0, t0 := readStat()
		time.Sleep(400 * time.Millisecond)
		f1, t1 := readStat()
		return float64(f1-f0) / 0.4, t1 - t0
	}

	time.Sleep(150 * time.Millisecond)

	fps1, dt1 := measureRate(1.0)
	t.Logf("1.00x -> %.1f fps, dTimer=%dms", fps1, dt1)
	if fps1 < 18 || fps1 > 33 {
		t.Fatalf("expected ~25fps at 1.0x, got %.1f fps", fps1)
	}

	fpsSlow, dtSlow := measureRate(0.25)
	t.Logf("0.25x -> %.1f fps, dTimer=%dms", fpsSlow, dtSlow)
	if fpsSlow > 11 || dtSlow > 180 {
		t.Fatalf("expected ~6.25fps & ~100ms virtual delta at 0.25x, got %.1f fps / %dms", fpsSlow, dtSlow)
	}

	// Verify extreme 0.01x slowdown followed by Alt+S toggle back to 1.0x wakes up in <150ms (NOT 4s!)
	host.SetSpeedMultiplier(0.01)
	time.Sleep(120 * time.Millisecond)
	wakeStart := time.Now()
	host.SetSpeedMultiplier(1.0)
	_, _ = readStat()
	wakeElapsed := time.Since(wakeStart)
	t.Logf("0.01x -> 1.0x wakeup latency = %v", wakeElapsed)
	if wakeElapsed > 250*time.Millisecond {
		t.Fatalf("0.01x -> 1.0x wakeup took too long (%v); waitable timer immediate signal failed!", wakeElapsed)
	}

	fps5, dt5 := measureRate(5.0)
	t.Logf("5.00x -> %.1f fps, dTimer=%dms", fps5, dt5)
	if fps5 < 80 || fps5 > 165 {
		t.Fatalf("expected ~125fps at 5.0x, got %.1f fps", fps5)
	}

	fps40, dt40 := measureRate(40.0)
	fps256, dt256 := measureRate(256.0)
	t.Logf("40.0x -> %.1f fps (dTimer=%dms) | 256.0x -> %.1f fps (dTimer=%dms)",
		fps40, dt40, fps256, dt256)
	if fps40 < 220 || fps256 < 220 {
		t.Fatalf("expected uncapped >=220fps at 40x/256x, got %.1f / %.1f", fps40, fps256)
	}
	if dt256 > 22000 || dt256 < 12000 {
		t.Fatalf("expected 256.0x virtual timer to match 40x ceiling (~16000ms), got %dms", dt256)
	}
}

func TestScaleWaitableTimerArgsFloorsAndOptInTelemetry(t *testing.T) {
	defer func() {
		SetSpeedMultiplier(1.0)
		SetPerfTelemetryEnabled(false)
	}()

	SetSpeedMultiplier(1.0)
	due40ms := int64(-400_000)
	due1ms := int64(-10_000)
	if sd, _, _, _ := scaleWaitableTimerArgs(uintptr(unsafe.Pointer(&due40ms)), 0, 16); sd != due40ms {
		t.Fatalf("1.0x must pass through due40ms unchanged, got %d", sd)
	}
	SetSpeedMultiplier(40.0)
	// One-shot timeline timer (lPeriod == 0) MUST scale down to the 1ms floor with coalescing disabled.
	if sd, _, sp, st := scaleWaitableTimerArgs(uintptr(unsafe.Pointer(&due40ms)), 0, 16); sd != minFastRealWait100ns || sp != 0 || st != 0 {
		t.Fatalf("40x one-shot due40ms expected (%d, 0, 0), got (%d, %d, %d)", minFastRealWait100ns, sd, sp, st)
	}
	// Periodic audio timer (lPeriod > 0) MUST pass through completely untouched so it never gets stuck at 1ms after 1.0x restore!
	if sd, _, sp, st := scaleWaitableTimerArgs(uintptr(unsafe.Pointer(&due40ms)), 30, 16); sd != due40ms || sp != 30 || st != 16 {
		t.Fatalf("40x periodic timer (lPeriod=30) must pass through untouched, got (%d, %d, %d)", sd, sp, st)
	}
	if sd, _, _, _ := scaleWaitableTimerArgs(uintptr(unsafe.Pointer(&due1ms)), 0, 0); sd != minFastRealWait100ns {
		t.Fatalf("40x short catch-up due1ms must obey 1ms floor, got %d", sd)
	}

	// Verify opt-in telemetry counters stay frozen when disabled and increment when enabled.
	SetPerfTelemetryEnabled(false)
	c0 := ReadPerfCounters(false).QPC
	var qpc int64
	hookedSpeedQPC(uintptr(unsafe.Pointer(&qpc)))
	if ReadPerfCounters(false).QPC != c0 {
		t.Fatalf("expected QPC perf counter frozen while telemetry disabled")
	}
	SetPerfTelemetryEnabled(true)
	hookedSpeedQPC(uintptr(unsafe.Pointer(&qpc)))
	if ReadPerfCounters(false).QPC != c0+1 {
		t.Fatalf("expected QPC perf counter +1 while telemetry enabled")
	}
}

func TestWinTimerReconcileAndRestoreOnSpeedChange(t *testing.T) {
	gWinTimerMu.Lock()
	gScaledWinTimers = make(map[winTimerKey]winTimerEntry)
	gScaledWinTimers[winTimerKey{hwnd: 0x1001, id: 1}] = winTimerEntry{
		origElapse:    40,
		appliedElapse: calcScaledWinTimerElapse(40, 16.0), // 10ms during 16x load boost
		lpTimerFunc:   0x2002,
	}
	gScaledWinTimers[winTimerKey{hwnd: 0xDEAD, id: 2}] = winTimerEntry{
		origElapse:    50,
		appliedElapse: 10,
	}
	gWinTimerMu.Unlock()
	defer func() {
		gWinTimerMu.Lock()
		gScaledWinTimers = make(map[winTimerKey]winTimerEntry)
		gWinTimerMu.Unlock()
	}()

	type appliedCall struct {
		hwnd, id, fn uintptr
		elapse       uint32
	}
	var calls []appliedCall
	reconcileTrackedWinTimers(1.0,
		func(hwnd uintptr) bool { return hwnd == 0x1001 },
		func(hwnd, id uintptr, elapse uint32, lpTimerFunc uintptr) bool {
			calls = append(calls, appliedCall{hwnd: hwnd, id: id, fn: lpTimerFunc, elapse: elapse})
			return true
		},
	)

	if len(calls) != 1 || calls[0].hwnd != 0x1001 || calls[0].id != 1 || calls[0].fn != 0x2002 || calls[0].elapse != 40 {
		t.Fatalf("expected 1 restore call to 40ms for live HWND 0x1001, got %+v", calls)
	}

	gWinTimerMu.Lock()
	defer gWinTimerMu.Unlock()
	if _, exists := gScaledWinTimers[winTimerKey{hwnd: 0xDEAD, id: 2}]; exists {
		t.Fatalf("expected dead HWND 0xDEAD to be pruned during reconcile")
	}
	ent := gScaledWinTimers[winTimerKey{hwnd: 0x1001, id: 1}]
	if ent.appliedElapse != 40 {
		t.Fatalf("expected tracked appliedElapse updated to 40, got %d", ent.appliedElapse)
	}
}

func TestQPCExactIntegerAdvanceAfterSpeedRestore(t *testing.T) {
	defer SetSpeedMultiplier(1.0)

	SetSpeedMultiplier(16.0)
	time.Sleep(15 * time.Millisecond)
	var qBefore int64
	hookedSpeedQPC(uintptr(unsafe.Pointer(&qBefore)))

	SetSpeedMultiplier(1.0)
	var q1, q2 int64
	hookedSpeedQPC(uintptr(unsafe.Pointer(&q1)))
	time.Sleep(20 * time.Millisecond)
	hookedSpeedQPC(uintptr(unsafe.Pointer(&q2)))

	if q1 < qBefore {
		t.Fatalf("QPC jumped backward on 16x -> 1x restore: before=%d after=%d", qBefore, q1)
	}
	if q2 <= q1 {
		t.Fatalf("QPC did not advance after restoring 1.0x: q1=%d q2=%d", q1, q2)
	}
	dtMs := float64(q2-q1) * gMsPerQPC
	if dtMs < 5 || dtMs > 200 {
		t.Fatalf("expected ~20ms QPC advance at 1.0x, got %.2fms", dtMs)
	}
}
