//go:build windows

package flashhost

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestPresetPhysicalSizingAcrossMainstreamMonitors(t *testing.T) {
	cases := []struct {
		name           string
		preset         ScalePreset
		dpi            uint32
		maxCW, maxCH   int
		wantW, wantH   int
	}{
		// 1080p @ 100% (96 DPI, ~1904x993 max client area)
		{"1080p_100_standard", PresetStandard, 96, 1904, 993, 1000, 600},
		{"1080p_100_medium", PresetMedium, 96, 1904, 993, 1250, 750},
		{"1080p_100_large", PresetLarge, 96, 1904, 993, 1500, 900},

		// 2160p (4K) @ 200% (192 DPI, ~3808x1986 max client area)
		{"4k_200_standard", PresetStandard, 192, 3808, 1986, 2000, 1200},
		{"4k_200_medium", PresetMedium, 192, 3808, 1986, 2500, 1500},
		{"4k_200_large", PresetLarge, 192, 3808, 1986, 3000, 1800},

		// 1440p (2K) @ 150% (144 DPI, ~2536x1310 max client area)
		// Large wants 1500*1.5=2250 x 1350 -> height exceeds 1310, so clamps strictly to exact 5:3 (2180x1308, zero black bars!)
		{"1440p_150_standard", PresetStandard, 144, 2536, 1310, 1500, 900},
		{"1440p_150_medium", PresetMedium, 144, 2536, 1310, 1875, 1125},
		{"1440p_150_large_clamped", PresetLarge, 144, 2536, 1310, 2180, 1308},

		// 1440p (2K) @ 175% (168 DPI, ~2532x1295 max client area)
		{"1440p_175_standard", PresetStandard, 168, 2532, 1295, 1750, 1050},
		{"1440p_175_medium_clamped", PresetMedium, 168, 2532, 1295, 2155, 1293},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, h := ComputePresetPhysicalSize(tc.preset, tc.dpi, tc.maxCW, tc.maxCH, DefaultDesignWidth, DefaultDesignHeight)
			if w != tc.wantW || h != tc.wantH {
				t.Fatalf("got %dx%d, want %dx%d", w, h, tc.wantW, tc.wantH)
			}
			if w*3 != h*5 {
				t.Fatalf("not exact 5:3! got %dx%d", w, h)
			}
			if w > tc.maxCW || h > tc.maxCH {
				t.Fatalf("exceeded work area %dx%d: got %dx%d", tc.maxCW, tc.maxCH, w, h)
			}
		})
	}
}

func TestMaximizedProportionalCentering(t *testing.T) {
	l, top, r, b := ComputeProportionalRect(1920, 1032, DefaultDesignWidth, DefaultDesignHeight)
	w, h := r-l, b-top
	if w*3 != h*5 {
		t.Fatalf("maximized stage not exact 5:3: %dx%d", w, h)
	}
	if h != 1032 || w != 1720 || l != 100 || top != 0 {
		t.Fatalf("got (%d,%d,%d,%d), want (100,0,1820,1032)", l, top, r, b)
	}
}

// buildSilentStageReferanceCalibSWF generates a tiny 100% silent 1000x600 SWF that mimics DDTank's StageReferance:
// - Sets Stage.align="TL"; Stage.scaleMode="noScale";
// - Caches cachedW/cachedH from Stage.width/Stage.height initially and updates them on Stage.onResize
// - Reports Stage.scaleMode | Stage.width x Stage.height | cachedW x cachedH | _xmouse,_ymouse on every click.
func buildSilentStageReferanceCalibSWF() []byte {
	return buildSilentStageReferanceCalibSWFDelay(0)
}

func buildSilentStageReferanceCalibSWFDelay(delayFrames int) []byte {
	type bitWriter struct{ bits []byte }
	writeUB := func(bw *bitWriter, n int, val uint32) {
		for i := n - 1; i >= 0; i-- {
			bw.bits = append(bw.bits, byte((val>>uint(i))&1))
		}
	}
	writeSB := func(bw *bitWriter, n int, val int32) {
		writeUB(bw, n, uint32(val)&((uint32(1)<<uint(n))-1))
	}
	flushBits := func(bw *bitWriter) []byte {
		for len(bw.bits)%8 != 0 {
			bw.bits = append(bw.bits, 0)
		}
		out := make([]byte, len(bw.bits)/8)
		for i := range out {
			var b byte
			for j := 0; j < 8; j++ {
				b = (b << 1) | bw.bits[i*8+j]
			}
			out[i] = b
		}
		return out
	}
	sbBits := func(vals ...int32) int {
		var m uint32
		for _, v := range vals {
			uv := uint32(v)
			if v < 0 {
				uv = uint32(-v)
			}
			if uv > m {
				m = uv
			}
		}
		if m == 0 {
			return 1
		}
		n := 1
		for m > 0 {
			n++
			m >>= 1
		}
		return n
	}
	encodeRect := func(xmin, xmax, ymin, ymax int32) []byte {
		bw := &bitWriter{}
		n := sbBits(xmin, xmax, ymin, ymax)
		writeUB(bw, 5, uint32(n))
		writeSB(bw, n, xmin)
		writeSB(bw, n, xmax)
		writeSB(bw, n, ymin)
		writeSB(bw, n, ymax)
		return flushBits(bw)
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
	emitFSState := func(cmd string) []byte {
		var a bytes.Buffer
		a.Write(pushStr("FSCommand:" + cmd))
		a.Write(pushStr("Stage"))
		a.WriteByte(0x1C)
		a.Write(pushStr("scaleMode"))
		a.WriteByte(0x4E)
		a.Write(pushStr("|"))
		a.WriteByte(0x47)
		a.Write(pushStr("Stage"))
		a.WriteByte(0x1C)
		a.Write(pushStr("width"))
		a.WriteByte(0x4E)
		a.WriteByte(0x47)
		a.Write(pushStr("x"))
		a.WriteByte(0x47)
		a.Write(pushStr("Stage"))
		a.WriteByte(0x1C)
		a.Write(pushStr("height"))
		a.WriteByte(0x4E)
		a.WriteByte(0x47)
		a.Write(pushStr("|"))
		a.WriteByte(0x47)
		a.Write(pushStr("_root"))
		a.WriteByte(0x1C)
		a.Write(pushStr("cw"))
		a.WriteByte(0x4E)
		a.WriteByte(0x47)
		a.Write(pushStr("x"))
		a.WriteByte(0x47)
		a.Write(pushStr("_root"))
		a.WriteByte(0x1C)
		a.Write(pushStr("ch"))
		a.WriteByte(0x4E)
		a.WriteByte(0x47)
		a.Write(pushStr("|"))
		a.WriteByte(0x47)
		a.Write(pushStr("_xmouse"))
		a.WriteByte(0x1C)
		a.WriteByte(0x47)
		a.Write(pushStr(","))
		a.WriteByte(0x47)
		a.Write(pushStr("_ymouse"))
		a.WriteByte(0x1C)
		a.WriteByte(0x47)
		a.Write([]byte{0x9A, 0x01, 0x00, 0x00})
		return a.Bytes()
	}
	captureCached := func() []byte {
		var a bytes.Buffer
		// _root.cw = Stage.width; _root.ch = Stage.height;
		a.Write(pushStr("_root"))
		a.WriteByte(0x1C)
		a.Write(pushStr("cw"))
		a.Write(pushStr("Stage"))
		a.WriteByte(0x1C)
		a.Write(pushStr("width"))
		a.WriteByte(0x4E)
		a.WriteByte(0x4F)

		a.Write(pushStr("_root"))
		a.WriteByte(0x1C)
		a.Write(pushStr("ch"))
		a.Write(pushStr("Stage"))
		a.WriteByte(0x1C)
		a.Write(pushStr("height"))
		a.WriteByte(0x4E)
		a.WriteByte(0x4F)
		return a.Bytes()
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

	var action bytes.Buffer
	// Stage.align = "TL"; Stage.scaleMode = "noScale";
	action.Write(pushStr("Stage"))
	action.WriteByte(0x1C)
	action.Write(pushStr("align"))
	action.Write(pushStr("TL"))
	action.WriteByte(0x4F)

	action.Write(pushStr("Stage"))
	action.WriteByte(0x1C)
	action.Write(pushStr("scaleMode"))
	action.Write(pushStr("noScale"))
	action.WriteByte(0x4F)

	// Capture initial StageReferance-like cached size (will be 1250x750 initially!)
	action.Write(captureCached())
	action.Write(emitFSState("init"))

	// _root.onResize = function() { _root.cw = Stage.width; _root.ch = Stage.height; fscommand("resize", ...); }
	// Stage.addListener(_root);
	var resizeBody bytes.Buffer
	resizeBody.Write(captureCached())
	resizeBody.Write(emitFSState("resize"))
	action.Write(pushStr("_root"))
	action.WriteByte(0x1C)
	action.Write(pushStr("onResize"))
	action.Write(defineFn(resizeBody.Bytes()))
	action.WriteByte(0x4F)

	// CallMethod: Stage.addListener(_root)
	action.Write(pushStr("_root"))
	action.WriteByte(0x1C)
	action.Write(pushInt(1))
	action.Write(pushStr("Stage"))
	action.WriteByte(0x1C)
	action.Write(pushStr("addListener"))
	action.WriteByte(0x52) // CallMethod
	action.WriteByte(0x17) // Pop

	// _root.onMouseDown = function() { fscommand("click", ...); }
	action.Write(pushStr("_root"))
	action.WriteByte(0x1C)
	action.Write(pushStr("onMouseDown"))
	action.Write(defineFn(emitFSState("click")))
	action.WriteByte(0x4F)

	action.Write([]byte{0x07, 0x00})

	var tags bytes.Buffer
	tags.Write(makeTag(9, []byte{0x22, 0xC5, 0x5E})) // Vivid green stage background (#22C55E) for capture verification
	for i := 0; i < delayFrames; i++ {
		tags.Write(makeTag(1, nil))
	}
	tags.Write(makeTag(12, action.Bytes()))
	tags.Write(makeTag(1, nil))
	tags.Write(makeTag(0, nil))

	var body bytes.Buffer
	body.Write(encodeRect(0, 1000*20, 0, 600*20))
	_ = binary.Write(&body, binary.LittleEndian, uint16(25<<8))
	_ = binary.Write(&body, binary.LittleEndian, uint16(delayFrames+1))
	body.Write(tags.Bytes())

	var swf bytes.Buffer
	swf.WriteString("FWS")
	swf.WriteByte(8)
	_ = binary.Write(&swf, binary.LittleEndian, uint32(8+body.Len()))
	swf.Write(body.Bytes())
	return swf.Bytes()
}

func parseStageEvent(raw string) (mode string, sw, sh, cw, ch int, mx, my float64, err error) {
	parts := strings.Split(raw, "|")
	if len(parts) != 4 {
		return "", 0, 0, 0, 0, 0, 0, fmt.Errorf("unexpected format %q", raw)
	}
	mode = parts[0]
	parseDims := func(s string) (int, int, error) {
		d := strings.Split(s, "x")
		if len(d) != 2 {
			return 0, 0, fmt.Errorf("bad dims %q", s)
		}
		a, e1 := strconv.Atoi(d[0])
		b, e2 := strconv.Atoi(d[1])
		if e1 != nil || e2 != nil {
			return 0, 0, fmt.Errorf("bad dims %q", s)
		}
		return a, b, nil
	}
	if sw, sh, err = parseDims(parts[1]); err != nil {
		return
	}
	if cw, ch, err = parseDims(parts[2]); err != nil {
		return
	}
	coords := strings.Split(parts[3], ",")
	if len(coords) != 2 {
		return "", 0, 0, 0, 0, 0, 0, fmt.Errorf("bad coords %q", parts[3])
	}
	mx, err = strconv.ParseFloat(coords[0], 64)
	if err != nil {
		return
	}
	my, err = strconv.ParseFloat(coords[1], 64)
	return
}

func TestTwoPhaseSelfHealingAndPresetsLive(t *testing.T) {
	ocxPath := filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx")
	if _, err := os.Stat(ocxPath); err != nil {
		t.Skipf("local Flash OCX not present at %s: %v", ocxPath, err)
	}

	swfPath := filepath.Join(t.TempDir(), "calib_stageref.swf")
	if err := os.WriteFile(swfPath, buildSilentStageReferanceCalibSWF(), 0o600); err != nil {
		t.Fatalf("write calib swf: %v", err)
	}

	initCh := make(chan string, 4)
	resizeCh := make(chan string, 16)
	clickCh := make(chan string, 16)

	host, err := Start(Config{
		OCXPath:           ocxPath,
		Title:             "Preset & StageReferance Self-Heal Test",
		Movie:             swfPath,
		WMode:             "Direct",
		Scale:             "ShowAll",
		Preset:            PresetMedium, // 1250x750 logical DIP -> starts != 1000x600!
		DesignWidth:       1000,
		DesignHeight:      600,
		ProportionalScale: true,
		InitialMuted:      true,
		OnEvent: func(h *Host, ev Event) {
			if ev.Type == EventFSCommand {
				switch ev.Arg1 {
				case "init":
					select {
					case initCh <- ev.Arg2:
					default:
					}
				case "resize":
					select {
					case resizeCh <- ev.Arg2:
					default:
					}
				case "click":
					select {
					case clickCh <- ev.Arg2:
					default:
					}
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() {
		host.Close()
		host.Wait()
	}()

	select {
	case msg := <-initCh:
		t.Logf("SWF init (forced noScale at medium window): %s", msg)
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for SWF init")
	}

	// Wait for two-phase self-heal (1000x600 NoScale reset -> ShowAll full stage)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if m, err := host.GetScaleMode(); err == nil && m == ScaleModeShowAll {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)

	// Verify presets & exact 5:3 stage rect + StageReferance cached 1000x600 + 0px mouse error!
	for _, preset := range []ScalePreset{PresetMedium, PresetStandard, PresetLarge, PresetMaximized} {
		if err := host.SetPreset(preset); err != nil {
			t.Fatalf("SetPreset(%s): %v", preset, err)
		}
		time.Sleep(180 * time.Millisecond)

		l, top, r, b := host.StageRect()
		sw, sh := r-l, b-top
		if sw <= 0 || sh <= 0 || sw*3 != sh*5 {
			t.Fatalf("preset=%s stage rect (%d,%d,%d,%d) => %dx%d is not exact 5:3!", preset, l, top, r, b, sw, sh)
		}
		if preset != PresetMaximized && (l != 0 || top != 0) {
			t.Fatalf("preset=%s expected zero black bars (l=0,top=0), got (%d,%d,%d,%d)", preset, l, top, r, b)
		}

		for len(clickCh) > 0 {
			<-clickCh
		}
		if err := host.ClickStage(sw/2, sh/2); err != nil {
			t.Fatalf("preset=%s ClickStage: %v", preset, err)
		}
		select {
		case raw := <-clickCh:
			sm, stW, stH, cachedW, cachedH, mx, my, err := parseStageEvent(raw)
			if err != nil {
				t.Fatalf("preset=%s parse %q: %v", preset, raw, err)
			}
			t.Logf("preset=%-9s stageRect=(%d,%d,%d,%d) [%dx%d] -> mode=%s stage=%dx%d StageRefCached=%dx%d mouse=(%.1f,%.1f)",
				preset, l, top, r, b, sw, sh, sm, stW, stH, cachedW, cachedH, mx, my)
			if !strings.EqualFold(sm, "showAll") {
				t.Fatalf("preset=%s expected showAll, got %s", preset, sm)
			}
			if stW != 1000 || stH != 600 {
				t.Fatalf("preset=%s expected logical stage 1000x600, got %dx%d", preset, stW, stH)
			}
			if cachedW != 1000 || cachedH != 600 {
				t.Fatalf("preset=%s StageReferance cached size was NOT healed to 1000x600! got %dx%d", preset, cachedW, cachedH)
			}
			if math.Abs(mx-500) > 2.0 || math.Abs(my-300) > 2.0 {
				t.Fatalf("preset=%s mouse center mismatch: (%.1f, %.1f)", preset, mx, my)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("preset=%s timed out waiting for click", preset)
		}
	}
}

func TestOffscreenCaptureBGRAAndInputLive(t *testing.T) {
	ocxPath := filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx")
	if _, err := os.Stat(ocxPath); err != nil {
		t.Skipf("local Flash OCX not present at %s: %v", ocxPath, err)
	}
	swfPath := filepath.Join(t.TempDir(), "calib_offscreen.swf")
	if err := os.WriteFile(swfPath, buildSilentStageReferanceCalibSWF(), 0o600); err != nil {
		t.Fatalf("write swf: %v", err)
	}

	for _, wmode := range []string{"Window", "Direct"} {
		t.Run("Offscreen_"+wmode, func(t *testing.T) {
			clickCh := make(chan string, 4)
			host, err := Start(Config{
				OCXPath:      ocxPath,
				Title:        "Offscreen Source (" + wmode + ")",
				Movie:        swfPath,
				WMode:        wmode,
				Scale:        "NoScale",
				BGColor:      "22C55E",
				Offscreen:    true,
				DesignWidth:  1000,
				DesignHeight: 600,
				InitialMuted: true,
				OnEvent: func(h *Host, ev Event) {
					if ev.Type == EventFSCommand && ev.Arg1 == "click" {
						select {
						case clickCh <- ev.Arg2:
						default:
						}
					}
				},
			})
			if err != nil {
				t.Fatalf("Start offscreen: %v", err)
			}
			defer func() {
				host.Close()
				host.Wait()
			}()

			time.Sleep(350 * time.Millisecond)

			buf := make([]byte, 1000*600*4)
			t0 := time.Now()
			var w, h int
			for i := 0; i < 10; i++ {
				w, h, err = host.CaptureBGRA(buf)
				if err != nil {
					t.Fatalf("CaptureBGRA: %v", err)
				}
			}
			avg := time.Since(t0) / 10
			// Sample center pixel (500, 300) -> should be #22C55E (B=0x5E=94, G=0xC5=197, R=0x22=34)
			off := (300*1000 + 500) * 4
			b, g, r := buf[off+0], buf[off+1], buf[off+2]
			t.Logf("[%s] Offscreen CaptureBGRA %dx%d avg=%v centerRGB=(%d,%d,%d)", wmode, w, h, avg, r, g, b)
			if w != 1000 || h != 600 {
				t.Fatalf("expected 1000x600, got %dx%d", w, h)
			}
			if g < 160 || r > 80 {
				t.Fatalf("[%s] offscreen capture did NOT capture green Flash frame! got RGB=(%d,%d,%d)", wmode, r, g, b)
			}

			// Verify synthetic mouse click on offscreen Flash window
			if err := host.ClickStage(500, 300); err != nil {
				t.Fatalf("ClickStage offscreen: %v", err)
			}
			select {
			case raw := <-clickCh:
				t.Logf("[%s] Offscreen click reported: %s", wmode, raw)
				if !strings.Contains(raw, "|500,300") {
					t.Fatalf("expected 500,300 click, got %q", raw)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("[%s] timed out waiting for offscreen click", wmode)
			}
		})
	}
}

func TestDirectNativeScaleGuardEdgeCasesLive(t *testing.T) {
	ocxPath := filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx")
	if _, err := os.Stat(ocxPath); err != nil {
		t.Skipf("local Flash OCX not present at %s: %v", ocxPath, err)
	}

	swfData := buildSilentStageReferanceCalibSWF()
	tmpDir := t.TempDir()
	swfPath1 := filepath.Join(tmpDir, "calib_worker_1.swf")
	swfPath2 := filepath.Join(tmpDir, "calib_worker_2.swf")
	swfPath3 := filepath.Join(tmpDir, "calib_worker_3.swf")
	for _, p := range []string{swfPath1, swfPath2, swfPath3} {
		if err := os.WriteFile(p, swfData, 0o600); err != nil {
			t.Fatalf("write swf %s: %v", p, err)
		}
	}

	mainReady := make(chan uintptr, 1)
	mainStop := make(chan struct{})
	mainDone := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(mainDone)

		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("STATIC")
		hwnd, _, _ := procCreateWindowExW.Call(
			0, uintptr(unsafe.Pointer(clsName)), 0,
			uintptr(wsOverlappedWindow|wsVisible),
			60, 60, 1600, 960,
			0, 0, hInst, 0,
		)
		mainReady <- hwnd
		if hwnd == 0 {
			return
		}
		var m msgStruct
		for {
			select {
			case <-mainStop:
				procDestroyWindow.Call(hwnd)
				return
			default:
			}
			if r, _, _ := procPeekMessageWTest.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); r != 0 {
				procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
			} else {
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()

	mainHWND := <-mainReady
	if mainHWND == 0 {
		t.Fatalf("failed to create dummy mainHWND")
	}
	defer func() {
		close(mainStop)
		<-mainDone
	}()
	defer SetSpeedMultiplier(1.0)

	initCh := make(chan string, 8)
	resizeCh := make(chan string, 32)
	clickCh := make(chan string, 16)

	host, err := Start(Config{
		OCXPath:         ocxPath,
		Title:           "Worker ScaleGuard Edge-Case Test",
		Movie:           swfPath1,
		WMode:           "Direct",
		Scale:           "ShowAll",
		Width:           1000,
		Height:          600,
		DesignWidth:     1000,
		DesignHeight:    600,
		BorderlessPopup: true,
		StartHidden:     true,
		OwnerHWND:       mainHWND,
		InitialMuted:    true,
		OnEvent: func(h *Host, ev Event) {
			if ev.Type == EventFSCommand {
				switch ev.Arg1 {
				case "init":
					select {
					case initCh <- ev.Arg2:
					default:
					}
				case "resize":
					select {
					case resizeCh <- ev.Arg2:
					default:
					}
				case "click":
					select {
					case clickCh <- ev.Arg2:
					default:
					}
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("Start worker host: %v", err)
	}
	defer func() {
		host.Close()
		host.Wait()
	}()

	assertStageHealthyAt1500x900 := func(label string) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			var healing bool
			host.runOnUI(func() { healing = host.scaleHealing })
			if m, err := host.GetScaleMode(); err == nil && m == ScaleModeShowAll && !healing {
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		time.Sleep(80 * time.Millisecond)
		for len(clickCh) > 0 {
			<-clickCh
		}
		if err := host.ClickStage(750, 450); err != nil {
			t.Fatalf("[%s] ClickStage: %v", label, err)
		}
		select {
		case raw := <-clickCh:
			sm, stW, stH, cachedW, cachedH, mx, my, err := parseStageEvent(raw)
			if err != nil {
				t.Fatalf("[%s] parse %q: %v", label, raw, err)
			}
			t.Logf("[%s] mode=%s stage=%dx%d StageRefCached=%dx%d mouse=(%.1f,%.1f)",
				label, sm, stW, stH, cachedW, cachedH, mx, my)
			if !strings.EqualFold(sm, "showAll") {
				t.Fatalf("[%s] expected showAll, got %s", label, sm)
			}
			if stW != 1000 || stH != 600 {
				t.Fatalf("[%s] expected stage 1000x600, got %dx%d", label, stW, stH)
			}
			if cachedW != 1000 || cachedH != 600 {
				t.Fatalf("[%s] StageReferance cached wrong size %dx%d (want 1000x600)!", label, cachedW, cachedH)
			}
			if math.Abs(mx-500) > 2.0 || math.Abs(my-300) > 2.0 {
				t.Fatalf("[%s] mouse center mismatch: (%.1f, %.1f)", label, mx, my)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("[%s] timed out waiting for click", label)
		}
	}

	// 1. Background boot at 1000x600 -> switch to foreground 1500x900:
	//    Must flip to ShowAll BEFORE SetObjectRects(1500x900), never polluting StageReferance with 1500x900!
	select {
	case msg := <-initCh:
		t.Logf("[BackgroundBoot] SWF init while hidden: %s", msg)
	case <-time.After(4 * time.Second):
		t.Fatal("[BackgroundBoot] timed out waiting for SWF init")
	}
	for len(resizeCh) > 0 {
		<-resizeCh
	}
	host.ApplyDirectNativeRect(mainHWND, 100, 80, 1500, 900, false)
	assertStageHealthyAt1500x900("BackgroundBootThenForegroundShow")
	for len(resizeCh) > 0 {
		ev := <-resizeCh
		if strings.Contains(ev, "1500x900") {
			t.Fatalf("[BackgroundBoot] leaked 1500x900 NoScale resize event to SWF: %s", ev)
		}
	}

	// 2. Foreground 1500x900 -> HideOwned() -> SWF loads & sets noScale while hidden -> foreground 1500x900:
	//    Simulates multi-account tab switch while 2.png finishes loading in background.
	host.HideOwned()
	for len(initCh) > 0 {
		<-initCh
	}
	if err := host.LoadMovie(swfPath2, "", ""); err != nil {
		t.Fatalf("[HiddenReload] LoadMovie: %v", err)
	}
	select {
	case msg := <-initCh:
		t.Logf("[HiddenReload] SWF init while parked hidden: %s", msg)
		if !strings.Contains(msg, "1000x600|1000x600") {
			t.Fatalf("[HiddenReload] expected parked 1000x600 init while hidden, got %s", msg)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("[HiddenReload] timed out waiting for hidden SWF init")
	}
	host.SetMovieSettled(true)
	host.PrepareHiddenStageSize(100, 80, 1500, 900)
	host.ApplyDirectNativeRect(mainHWND, 100, 80, 1500, 900, false)
	assertStageHealthyAt1500x900("ForegroundThenHiddenReloadInBackground")

	// 3. Slowdown (0.5x) + heavy 140ms STA UI-thread stall (> legacy 80ms timer) during foreground NoScale heal:
	//    Simulates 2.png XML/asset parsing spike on slower CPUs.
	SetSpeedMultiplier(0.5)
	for len(initCh) > 0 {
		<-initCh
	}
	if err := host.LoadMovie(swfPath3, "", ""); err != nil {
		t.Fatalf("[StallAndSlowdown] LoadMovie: %v", err)
	}
	select {
	case msg := <-initCh:
		t.Logf("[StallAndSlowdown] SWF init at 1500x900: %s", msg)
	case <-time.After(4 * time.Second):
		t.Fatal("[StallAndSlowdown] timed out waiting for SWF init")
	}
	// Inject a 140ms synchronous block on the Flash STA thread right during ScaleGuard healing
	host.runOnUI(func() {
		time.Sleep(140 * time.Millisecond)
	})
	assertStageHealthyAt1500x900("HeavyUIStallAndSlowdownDuringScaleHeal")
	SetSpeedMultiplier(1.0)
}

func TestCompactHiddenStageNoScaleGuardAndRestoreWindowLive(t *testing.T) {
	ocxPath := filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx")
	if _, err := os.Stat(ocxPath); err != nil {
		t.Skipf("local Flash OCX not present at %s: %v", ocxPath, err)
	}

	swfPath := filepath.Join(t.TempDir(), "delayed_noscale.swf")
	if err := os.WriteFile(swfPath, buildSilentStageReferanceCalibSWFDelay(6), 0o600); err != nil {
		t.Fatalf("write swf: %v", err)
	}

	initCh := make(chan string, 4)
	clickCh := make(chan string, 4)
	host, err := Start(Config{
		OCXPath:         ocxPath,
		Title:           "Compact NoScale Guard Test",
		Movie:           swfPath,
		WMode:           "Window",
		Scale:           "ShowAll",
		Quality:         "High",
		Width:           1000,
		Height:          600,
		DesignWidth:     1000,
		DesignHeight:    600,
		BorderlessPopup: true,
		StartHidden:     true,
		InitialMuted:    true,
		OnEvent: func(h *Host, ev Event) {
			if ev.Type != EventFSCommand {
				return
			}
			switch ev.Arg1 {
			case "init":
				select {
				case initCh <- ev.Arg2:
				default:
				}
			case "click":
				select {
				case clickCh <- ev.Arg2:
				default:
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		host.Close()
		host.Wait()
	}()

	// Simulate premature settle + CompactHiddenStage(1000x600, ScaleGuard=0Hz) BEFORE Frame 7 flips NoScale.
	host.SetMovieSettled(true)
	if !host.CompactHiddenStage() {
		t.Fatalf("expected CompactHiddenStage() to compact hidden host")
	}

	select {
	case <-initCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for delayed frame init")
	}

	// Verify 0x0401 immediate guard caught NoScale while hiddenOwned & snapped ObjectRects back to 1000x600.
	deadline := time.Now().Add(2 * time.Second)
	var snappedObjRC rect
	for time.Now().Before(deadline) {
		host.runOnUI(func() { snappedObjRC = host.lastObjRect })
		if snappedObjRC.Right-snappedObjRC.Left == 1000 && snappedObjRC.Bottom-snappedObjRC.Top == 600 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if snappedObjRC.Right-snappedObjRC.Left != 1000 || snappedObjRC.Bottom-snappedObjRC.Top != 600 {
		t.Fatalf("expected 0x0401 guard to snap ObjectRects back to 1000x600 while compacted, got %+v", snappedObjRC)
	}

	// Restore to 1500x900 and verify ScaleHeal finishes cleanly (ShowAll, StageReferance=1000x600, accurate mouse hit-test).
	host.ApplyDirectNativeRect(0, 100, 80, 1500, 900, false)
	restoreDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(restoreDeadline) {
		var healing bool
		host.runOnUI(func() { healing = host.scaleHealing })
		if m, err := host.GetScaleMode(); err == nil && m == ScaleModeShowAll && !healing {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)
	for len(clickCh) > 0 {
		<-clickCh
	}
	if err := host.ClickStage(750, 450); err != nil {
		t.Fatalf("ClickStage: %v", err)
	}
	select {
	case raw := <-clickCh:
		sm, stW, stH, cachedW, cachedH, mx, my, err := parseStageEvent(raw)
		if err != nil {
			t.Fatalf("parse %q: %v", raw, err)
		}
		if !strings.EqualFold(sm, "showAll") || stW != 1000 || stH != 600 || cachedW != 1000 || cachedH != 600 {
			t.Fatalf("expected clean ShowAll 1000x600 StageReferance after compact->NoScale->restore, got mode=%s stage=%dx%d cached=%dx%d",
				sm, stW, stH, cachedW, cachedH)
		}
		if math.Abs(mx-500) > 2.0 || math.Abs(my-300) > 2.0 {
			t.Fatalf("mouse center mismatch after compact restore: (%.1f, %.1f)", mx, my)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for click verification after compact restore")
	}
}

// buildTextFieldLayoutRegressionSWF builds a silent 1000x600 SWF that recreates two fresh
// GDI TextFields on every frame loop (a 14pt bold 6-char VIP nickname and a 12pt word-wrapped
// NPC chat bubble) and reports their Flash textWidth/textHeight via FSCommand("tf_metrics", ...).
func buildTextFieldLayoutRegressionSWF() []byte {
	type bitWriter struct{ bits []byte }
	writeUB := func(bw *bitWriter, n int, val uint32) {
		for i := n - 1; i >= 0; i-- {
			bw.bits = append(bw.bits, byte((val>>uint(i))&1))
		}
	}
	writeSB := func(bw *bitWriter, n int, val int32) {
		writeUB(bw, n, uint32(val)&((uint32(1)<<uint(n))-1))
	}
	flushBits := func(bw *bitWriter) []byte {
		for len(bw.bits)%8 != 0 {
			bw.bits = append(bw.bits, 0)
		}
		out := make([]byte, len(bw.bits)/8)
		for i := range out {
			var b byte
			for j := 0; j < 8; j++ {
				b = (b << 1) | bw.bits[i*8+j]
			}
			out[i] = b
		}
		return out
	}
	sbBits := func(vals ...int32) int {
		var m uint32
		for _, v := range vals {
			uv := uint32(v)
			if v < 0 {
				uv = uint32(-v)
			}
			if uv > m {
				m = uv
			}
		}
		if m == 0 {
			return 1
		}
		n := 1
		for m > 0 {
			n++
			m >>= 1
		}
		return n
	}
	encodeRect := func(xmin, xmax, ymin, ymax int32) []byte {
		bw := &bitWriter{}
		n := sbBits(xmin, xmax, ymin, ymax)
		writeUB(bw, 5, uint32(n))
		writeSB(bw, n, xmin)
		writeSB(bw, n, xmax)
		writeSB(bw, n, ymin)
		writeSB(bw, n, ymax)
		return flushBits(bw)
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
	pushBool := func(b bool) []byte {
		var buf bytes.Buffer
		buf.WriteByte(0x96)
		_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
		buf.WriteByte(0x05)
		if b {
			buf.WriteByte(1)
		} else {
			buf.WriteByte(0)
		}
		return buf.Bytes()
	}

	// Frame 1: create TextFormats (14pt bold VIP name + 12pt NPC speech bubble)
	var a1 bytes.Buffer
	a1.Write(pushStr("fmtName"))
	a1.Write(pushBool(true))
	a1.Write(pushInt(0xFFFFFF))
	a1.Write(pushInt(14))
	a1.Write(pushStr("宋体"))
	a1.Write(pushInt(4))
	a1.Write(pushStr("TextFormat"))
	a1.WriteByte(0x40)
	a1.WriteByte(0x1D)

	a1.Write(pushStr("fmtChat"))
	a1.Write(pushBool(false))
	a1.Write(pushInt(0x000000))
	a1.Write(pushInt(12))
	a1.Write(pushStr("SimSun"))
	a1.Write(pushInt(4))
	a1.Write(pushStr("TextFormat"))
	a1.WriteByte(0x40)
	a1.WriteByte(0x1D)
	a1.WriteByte(0x00)

	// Frame 2: recreate both TextFields fresh each tick so GDI measures at current stage scale
	var a2 bytes.Buffer
	createTF := func(name string, depth, w, h int32, wrap bool, fmtVar, text string) {
		a2.Write(pushInt(h))
		a2.Write(pushInt(w))
		a2.Write(pushInt(0))
		a2.Write(pushInt(0))
		a2.Write(pushInt(depth))
		a2.Write(pushStr(name))
		a2.Write(pushInt(6))
		a2.Write(pushStr("_root"))
		a2.WriteByte(0x1C)
		a2.Write(pushStr("createTextField"))
		a2.WriteByte(0x52)
		a2.WriteByte(0x17)

		a2.Write(pushStr(name))
		a2.WriteByte(0x1C)
		a2.Write(pushStr("autoSize"))
		a2.Write(pushStr("left"))
		a2.WriteByte(0x4F)

		if wrap {
			a2.Write(pushStr(name))
			a2.WriteByte(0x1C)
			a2.Write(pushStr("wordWrap"))
			a2.Write(pushBool(true))
			a2.WriteByte(0x4F)

			a2.Write(pushStr(name))
			a2.WriteByte(0x1C)
			a2.Write(pushStr("multiline"))
			a2.Write(pushBool(true))
			a2.WriteByte(0x4F)
		}

		a2.Write(pushStr(fmtVar))
		a2.WriteByte(0x1C)
		a2.Write(pushInt(1))
		a2.Write(pushStr(name))
		a2.WriteByte(0x1C)
		a2.Write(pushStr("setNewTextFormat"))
		a2.WriteByte(0x52)
		a2.WriteByte(0x17)

		a2.Write(pushStr(name))
		a2.WriteByte(0x1C)
		a2.Write(pushStr("text"))
		a2.Write(pushStr(text))
		a2.WriteByte(0x4F)
	}
	createTF("tfName", 1, 100, 22, false, "fmtName", "聪明勇敢有力")
	createTF("tfChat", 2, 140, 22, true, "fmtChat", "愚蠢的入侵者，接受图腾的惩罚吧！")

	a2.Write(pushStr("FSCommand:tf_metrics"))
	a2.Write(pushStr(""))
	fields := [][2]string{
		{"tfName", "textWidth"},
		{"tfName", "textHeight"},
		{"tfChat", "textWidth"},
		{"tfChat", "textHeight"},
	}
	for i, f := range fields {
		a2.Write(pushStr(f[0]))
		a2.WriteByte(0x1C)
		a2.Write(pushStr(f[1]))
		a2.WriteByte(0x4E)
		a2.WriteByte(0x47)
		if i < len(fields)-1 {
			a2.Write(pushStr(","))
			a2.WriteByte(0x47)
		}
	}
	a2.WriteByte(0x9A)
	_ = binary.Write(&a2, binary.LittleEndian, uint16(1))
	a2.WriteByte(0x00)
	a2.WriteByte(0x00)

	var a3 bytes.Buffer
	a3.WriteByte(0x81)
	_ = binary.Write(&a3, binary.LittleEndian, uint16(2))
	_ = binary.Write(&a3, binary.LittleEndian, uint16(1))
	a3.WriteByte(0x06)
	a3.WriteByte(0x00)

	var body bytes.Buffer
	body.Write(encodeRect(0, 1000*20, 0, 600*20))
	body.Write([]byte{0x00, 0x19})
	_ = binary.Write(&body, binary.LittleEndian, uint16(3))
	body.Write(makeTag(9, []byte{0x10, 0x10, 0x10}))
	body.Write(makeTag(12, a1.Bytes()))
	body.Write(makeTag(1, nil))
	body.Write(makeTag(12, a2.Bytes()))
	body.Write(makeTag(1, nil))
	body.Write(makeTag(12, a3.Bytes()))
	body.Write(makeTag(1, nil))
	body.Write(makeTag(0, nil))

	var swf bytes.Buffer
	swf.WriteString("FWS")
	swf.WriteByte(8)
	_ = binary.Write(&swf, binary.LittleEndian, uint32(8+body.Len()))
	swf.Write(body.Bytes())
	return swf.Bytes()
}

// TestCompactHiddenStagePreservesTextFieldMetricsLive guards against GDI TextField metric
// inflation when a settled session transitions to hidden background compaction (regression test
// for 80x48 compacting inflating VIP nickname widths 2x-2.5x and NPC ChatBall heights 4.4x).
func TestCompactHiddenStagePreservesTextFieldMetricsLive(t *testing.T) {
	ocxPath := filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx")
	if _, err := os.Stat(ocxPath); err != nil {
		t.Skipf("local Flash OCX not present at %s: %v", ocxPath, err)
	}
	swfPath := filepath.Join(t.TempDir(), "tf_compact_guard.swf")
	if err := os.WriteFile(swfPath, buildTextFieldLayoutRegressionSWF(), 0o600); err != nil {
		t.Fatalf("write swf: %v", err)
	}

	parse4 := func(raw string) (nw, nh, bw, bh float64, err error) {
		parts := strings.Split(strings.TrimSpace(raw), ",")
		if len(parts) != 4 {
			return 0, 0, 0, 0, fmt.Errorf("unexpected metrics %q", raw)
		}
		if nw, err = strconv.ParseFloat(parts[0], 64); err != nil {
			return
		}
		if nh, err = strconv.ParseFloat(parts[1], 64); err != nil {
			return
		}
		if bw, err = strconv.ParseFloat(parts[2], 64); err != nil {
			return
		}
		bh, err = strconv.ParseFloat(parts[3], 64)
		return
	}

	for _, enhance := range []bool{false, true} {
		en := enhance
		t.Run(fmt.Sprintf("fontEnhance=%v", en), func(t *testing.T) {
			metricsCh := make(chan string, 64)
			host, err := Start(Config{
				OCXPath:         ocxPath,
				Title:           "Compact TextField Regression",
				Movie:           swfPath,
				WMode:           "Window",
				Scale:           "ShowAll",
				Quality:         "High",
				FontEnhance:     &en,
				Width:           1000,
				Height:          600,
				DesignWidth:     1000,
				DesignHeight:    600,
				BorderlessPopup: true,
				StartHidden:     true,
				InitialMuted:    true,
				InitialBgSync:   true,
				OnEvent: func(h *Host, ev Event) {
					if ev.Type == EventFSCommand && ev.Arg1 == "tf_metrics" {
						select {
						case metricsCh <- ev.Arg2:
						default:
						}
					}
				},
			})
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer func() {
				SetPerfTelemetryEnabled(false)
				host.Close()
				host.Wait()
			}()

			readMetrics := func() (nw, nh, bw, bh float64) {
				time.Sleep(140 * time.Millisecond)
				var last string
				for len(metricsCh) > 0 {
					last = <-metricsCh
				}
				if last == "" {
					select {
					case last = <-metricsCh:
					case <-time.After(2 * time.Second):
						t.Fatal("timed out waiting for tf_metrics")
					}
				}
				var err error
				nw, nh, bw, bh, err = parse4(last)
				if err != nil {
					t.Fatal(err)
				}
				return
			}

			host.SetMovieSettled(true)
			host.ApplyDirectNativeRect(0, 100, 100, 1295, 777, false)
			fgNW, fgNH, fgBW, fgBH := readMetrics()

			// Hide and compact settled background host, then verify both zero-paint AND exact 1:1 TextField metrics.
			host.HideOwned()
			host.SetBackgroundSyncActive(true)
			if !host.CompactHiddenStage() {
				t.Fatalf("expected CompactHiddenStage() to succeed")
			}

			SetPerfTelemetryEnabled(true)
			p0 := ReadPerfCounters(false)
			bgNW, bgNH, bgBW, bgBH := readMetrics()
			p1 := ReadPerfCounters(false)
			SetPerfTelemetryEnabled(false)

			t.Logf("[enh=%v] fg(1295x777): name=%.0fx%.0f chat=%.0fx%.0f | bgCompact: name=%.0fx%.0f chat=%.0fx%.0f | bgPaint=%d",
				en, fgNW, fgNH, fgBW, fgBH, bgNW, bgNH, bgBW, bgBH, p1.PaintCount-p0.PaintCount)

			if p1.PaintCount != p0.PaintCount {
				t.Fatalf("expected 0 BeginPaint while hidden-compacted, got %d", p1.PaintCount-p0.PaintCount)
			}
			if bgNW > fgNW+12 || bgNW > 110 {
				t.Fatalf("background 6-char bold nickname width inflated: bg=%.1f vs fg=%.1f", bgNW, fgNW)
			}
			if bgNH > fgNH+6 || bgNH > 28 {
				t.Fatalf("background 6-char bold nickname height inflated: bg=%.1f vs fg=%.1f", bgNH, fgNH)
			}
			if bgBH > fgBH+10 || bgBH > 48 {
				t.Fatalf("background wrapped NPC chat bubble height inflated: bg=%.1f vs fg=%.1f", bgBH, fgBH)
			}
		})
	}
}

