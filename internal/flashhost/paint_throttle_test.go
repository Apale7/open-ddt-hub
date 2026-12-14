//go:build windows

package flashhost

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func buildAnimatedDirtyVectorSWF(fps uint8) []byte {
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

	var ef bytes.Buffer
	// _root.fc = _root.fc + 1
	ef.Write(pushStr("_root"))
	ef.WriteByte(0x1C)
	ef.Write(pushStr("fc"))
	ef.Write(pushStr("_root"))
	ef.WriteByte(0x1C)
	ef.Write(pushStr("fc"))
	ef.WriteByte(0x4E)
	ef.Write(pushInt(1))
	ef.WriteByte(0x47)
	ef.WriteByte(0x4F)

	// _root.ox = (_root.fc % 200)
	ef.Write(pushStr("_root"))
	ef.WriteByte(0x1C)
	ef.Write(pushStr("ox"))
	ef.Write(pushStr("_root"))
	ef.WriteByte(0x1C)
	ef.Write(pushStr("fc"))
	ef.WriteByte(0x4E)
	ef.Write(pushInt(200))
	ef.WriteByte(0x3F)
	ef.WriteByte(0x4F)

	// _root.clear()
	ef.Write(pushInt(0))
	ef.Write(pushStr("_root"))
	ef.WriteByte(0x1C)
	ef.Write(pushStr("clear"))
	ef.WriteByte(0x52)
	ef.WriteByte(0x17)

	pushOxPlus := func(base int32) []byte {
		var b bytes.Buffer
		b.Write(pushStr("_root"))
		b.WriteByte(0x1C)
		b.Write(pushStr("ox"))
		b.WriteByte(0x4E)
		b.Write(pushInt(base))
		b.WriteByte(0x47)
		return b.Bytes()
	}

	for i := 0; i < 20; i++ {
		x0 := int32((i * 37) % 450)
		y0 := int32((i * 29) % 280)
		col := int32(0x1850B0 + i*0x090503)

		ef.Write(pushInt(35))
		ef.Write(pushInt(col))
		ef.Write(pushInt(2))
		ef.Write(pushStr("_root"))
		ef.WriteByte(0x1C)
		ef.Write(pushStr("beginFill"))
		ef.WriteByte(0x52)
		ef.WriteByte(0x17)

		ef.Write(pushInt(y0))
		ef.Write(pushOxPlus(x0))
		ef.Write(pushInt(2))
		ef.Write(pushStr("_root"))
		ef.WriteByte(0x1C)
		ef.Write(pushStr("moveTo"))
		ef.WriteByte(0x52)
		ef.WriteByte(0x17)

		ef.Write(pushInt(y0 + 50))
		ef.Write(pushOxPlus(x0 + 360))
		ef.Write(pushInt(2))
		ef.Write(pushStr("_root"))
		ef.WriteByte(0x1C)
		ef.Write(pushStr("lineTo"))
		ef.WriteByte(0x52)
		ef.WriteByte(0x17)

		ef.Write(pushInt(y0 + 260))
		ef.Write(pushOxPlus(x0 + 310))
		ef.Write(pushInt(2))
		ef.Write(pushStr("_root"))
		ef.WriteByte(0x1C)
		ef.Write(pushStr("lineTo"))
		ef.WriteByte(0x52)
		ef.WriteByte(0x17)

		ef.Write(pushInt(y0 + 230))
		ef.Write(pushOxPlus(x0 + 15))
		ef.Write(pushInt(2))
		ef.Write(pushStr("_root"))
		ef.WriteByte(0x1C)
		ef.Write(pushStr("lineTo"))
		ef.WriteByte(0x52)
		ef.WriteByte(0x17)

		ef.Write(pushInt(0))
		ef.Write(pushStr("_root"))
		ef.WriteByte(0x1C)
		ef.Write(pushStr("endFill"))
		ef.WriteByte(0x52)
		ef.WriteByte(0x17)
	}

	var action bytes.Buffer
	action.Write(pushStr("_root"))
	action.WriteByte(0x1C)
	action.Write(pushStr("fc"))
	action.Write(pushInt(0))
	action.WriteByte(0x4F)

	action.Write(pushStr("_root"))
	action.WriteByte(0x1C)
	action.Write(pushStr("onEnterFrame"))
	action.Write(defineFn(ef.Bytes()))
	action.WriteByte(0x4F)

	var clickBody bytes.Buffer
	clickBody.Write(pushStr("FSCommand:stat"))
	clickBody.Write(pushStr("_root"))
	clickBody.WriteByte(0x1C)
	clickBody.Write(pushStr("fc"))
	clickBody.WriteByte(0x4E)
	clickBody.Write(pushStr("|"))
	clickBody.WriteByte(0x47)
	clickBody.WriteByte(0x34)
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

	// SWF RECT is bit-packed: nBits=16 then 0, 20000, 0, 12000 twips.
	// Match the 1000x600 stage used by the host and the click probes.
	rectBytes := []byte{0x80, 0x00, 0x02, 0x71, 0x00, 0x00, 0x01, 0x77, 0x00}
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

var procGetProcessTimesPT = modKernel32.NewProc("GetProcessTimes")

func readProcessCPUmsPT() float64 {
	var c, e, k, u syscall.Filetime
	h, _, _ := procGetCurrentProcess.Call()
	procGetProcessTimesPT.Call(h, uintptr(unsafe.Pointer(&c)), uintptr(unsafe.Pointer(&e)), uintptr(unsafe.Pointer(&k)), uintptr(unsafe.Pointer(&u)))
	ku := (uint64(k.HighDateTime)<<32 | uint64(k.LowDateTime)) + (uint64(u.HighDateTime)<<32 | uint64(u.LowDateTime))
	return float64(ku) / 10000.0
}

func TestPaintThrottleUnionRect(t *testing.T) {
	u := unionRect(rect{Left: 10, Top: 20, Right: 100, Bottom: 80}, rect{Left: 5, Top: 30, Right: 150, Bottom: 60})
	if u != (rect{Left: 5, Top: 20, Right: 150, Bottom: 80}) {
		t.Fatalf("unexpected unionRect: %+v", u)
	}
}

func TestPaintThrottleRatePolicyAndMultiRectUpdateWindow(t *testing.T) {
	if got := paintThrottleIntervalForRate(1.0); got != 0 {
		t.Fatalf("expected 1.0x direct pass-through (0), got %d", got)
	}
	if got := paintThrottleIntervalForRate(1.2); got != 0 {
		t.Fatalf("expected 1.2x direct pass-through (0), got %d", got)
	}
	if got := paintThrottleIntervalForRate(1.5); got != paintThrottleSpeedupIntervalNs {
		t.Fatalf("expected 1.5x speedup interval %d, got %d", paintThrottleSpeedupIntervalNs, got)
	}
	if got := paintThrottleIntervalForRate(2.0); got != paintThrottleSpeedupIntervalNs {
		t.Fatalf("expected 2.0x speedup interval %d, got %d", paintThrottleSpeedupIntervalNs, got)
	}
	if got := paintThrottleIntervalForRate(2.4); got != paintThrottleSpeedupIntervalNs {
		t.Fatalf("expected 2.4x speedup interval %d, got %d", paintThrottleSpeedupIntervalNs, got)
	}
	if got := paintThrottleIntervalForRate(5.0); got != paintThrottleSpeedupIntervalNs {
		t.Fatalf("expected 5.0x speedup interval %d, got %d", paintThrottleSpeedupIntervalNs, got)
	}
	if got := paintThrottleIntervalForRate(10.0); got != paintThrottleSpeedupIntervalNs {
		t.Fatalf("expected 10.0x speedup interval %d, got %d", paintThrottleSpeedupIntervalNs, got)
	}

	// Verify multi-rect frames at >1.2x emit ALL InvalidateRect calls before UpdateWindow commits lastPaintNs.
	prevInv := origPaintInvalidateRect
	prevUpd := origPaintUpdateWindow
	defer func() {
		origPaintInvalidateRect = prevInv
		origPaintUpdateWindow = prevUpd
		SetSpeedMultiplier(1.0)
	}()

	var invCalls, updCalls atomic.Int32
	origPaintInvalidateRect = syscall.NewCallback(func(hwnd, lpRect, bErase uintptr) uintptr {
		invCalls.Add(1)
		return 1
	})
	initPaintCallbacks()
	origPaintUpdateWindow = syscall.NewCallback(func(hwnd uintptr) uintptr {
		updCalls.Add(1)
		return hwnd // Verify both the argument and result survive the native forwarding path.
	})

	SetSpeedMultiplier(10.0)
	gPaintState.mu.Lock()
	gPaintState.hasPending = false
	gPaintState.lastPaintNs = 0
	gPaintHasPending.Store(false)
	gPaintState.mu.Unlock()

	rc1 := rect{Left: 0, Top: 0, Right: 100, Bottom: 100}
	rc2 := rect{Left: 400, Top: 300, Right: 500, Bottom: 400}
	hookedPaintInvalidateRect(0x1234, uintptr(unsafe.Pointer(&rc1)), 0)
	hookedPaintInvalidateRect(0x1234, uintptr(unsafe.Pointer(&rc2)), 0)
	if got, _, _ := syscall.SyscallN(cbPaintUpdateWindow, 0x1234); got != 0x1234 {
		t.Fatalf("forwarded UpdateWindow returned %#x", got)
	}
	if invCalls.Load() != 2 || updCalls.Load() != 1 {
		t.Fatalf("expected multi-rect paintable frame to pass 2 InvalidateRect + 1 UpdateWindow, got inv=%d upd=%d",
			invCalls.Load(), updCalls.Load())
	}

	// Immediately following frame within the 12ms window must coalesce InvalidateRect and suppress UpdateWindow.
	hookedPaintInvalidateRect(0x1234, uintptr(unsafe.Pointer(&rc1)), 0)
	if got, _, _ := syscall.SyscallN(cbPaintUpdateWindow, 0x1234); got != 1 {
		t.Fatalf("suppressed UpdateWindow returned %#x", got)
	}
	if invCalls.Load() != 2 || updCalls.Load() != 1 {
		t.Fatalf("expected immediate follow-up frame within 12ms to be throttled, got inv=%d upd=%d",
			invCalls.Load(), updCalls.Load())
	}
	gPaintState.mu.Lock()
	gPaintState.hasPending = false
	gPaintState.pendingHWND = 0
	gPaintHasPending.Store(false)
	gPaintState.mu.Unlock()
}

func TestPaintThrottlePerHostIsolation(t *testing.T) {
	h1 := &Host{}
	h2 := &Host{}
	h1.hwndAtomic.Store(0x1111)
	h2.hwndAtomic.Store(0x2222)
	gHwndHost.Store(uintptr(0x1111), h1)
	gHwndHost.Store(uintptr(0x2222), h2)
	defer func() {
		h1.SetPaintHidden(false)
		h2.SetPaintHidden(false)
		gHwndHost.Delete(uintptr(0x1111))
		gHwndHost.Delete(uintptr(0x2222))
	}()

	h1.SetPaintHidden(true)
	if !isPaintHiddenWindow(0x1111) {
		t.Fatalf("expected h1 to be paint-hidden")
	}
	if isPaintHiddenWindow(0x2222) {
		t.Fatalf("expected visible sibling h2 NOT to be paint-hidden")
	}
	h2.SetPaintHidden(true)
	if !isPaintHiddenWindow(0x1111) || !isPaintHiddenWindow(0x2222) {
		t.Fatalf("expected both h1 and h2 to be paint-hidden")
	}
	h1.SetPaintHidden(false)
	if isPaintHiddenWindow(0x1111) {
		t.Fatalf("expected h1 to be visible after SetPaintHidden(false)")
	}
	if !isPaintHiddenWindow(0x2222) {
		t.Fatalf("expected h2 to stay paint-hidden while h1 is unhidden")
	}
}

func TestPaintThrottleLiveFlashOCX(t *testing.T) {
	ocxPath := locateTestFlashOCX()
	if ocxPath == "" {
		t.Skip("Flash OCX not present")
	}
	defer SetSpeedMultiplier(1.0)
	useAcceleratedWorkerTiming(t)

	swfPath := filepath.Join(t.TempDir(), "anim_vec_pt.swf")
	if err := os.WriteFile(swfPath, buildAnimatedDirtyVectorSWF(25), 0o600); err != nil {
		t.Fatal(err)
	}

	statCh := make(chan string, 8)
	host, err := Start(Config{
		OCXPath:         ocxPath,
		Title:           "Paint Throttle Live Verify",
		Movie:           swfPath,
		WMode:           "Window",
		Scale:           "ShowAll",
		Quality:         "Best",
		InitialSpeed:    1.0,
		InitialBgSync:   true,
		Width:           1500,
		Height:          900,
		BorderlessPopup: true,
		StartHidden:     false,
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
		t.Fatal(err)
	}
	defer func() {
		host.SetBackgroundSyncActive(false)
		host.Close()
		host.Wait()
	}()

	host.ocxMu.Lock()
	hOcx := host.hOcx
	host.ocxMu.Unlock()

	var cntBP, cntBlt atomic.Uint64
	var origBP, origBlt uintptr
	cbBP := syscall.NewCallback(func(hwnd, lp uintptr) uintptr {
		cntBP.Add(1)
		r, _, _ := syscall.SyscallN(origBP, hwnd, lp)
		return r
	})
	cbBlt := syscall.NewCallback(func(a1, a2, a3, a4, a5, a6, a7, a8, a9 uintptr) uintptr {
		cntBlt.Add(1)
		r, _, _ := syscall.SyscallN(origBlt, a1, a2, a3, a4, a5, a6, a7, a8, a9)
		return r
	})
	_, _ = patchModuleIAT(hOcx, "USER32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{"BeginPaint": {hook: cbBP, orig: &origBP}})
	_, _ = patchModuleIAT(hOcx, "GDI32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{"BitBlt": {hook: cbBlt, orig: &origBlt}})
	defer func() {
		restoreModuleIAT(hOcx, "USER32.dll", map[string]struct {
			hook uintptr
			orig *uintptr
		}{"BeginPaint": {hook: cbBP, orig: &origBP}})
		restoreModuleIAT(hOcx, "GDI32.dll", map[string]struct {
			hook uintptr
			orig *uintptr
		}{"BitBlt": {hook: cbBlt, orig: &origBlt}})
	}()

	readStat := func() (fc, gt int) {
		for len(statCh) > 0 {
			<-statCh
		}
		_ = host.ClickStage(200, 150)
		select {
		case raw := <-statCh:
			parts := strings.Split(raw, "|")
			fc, _ = strconv.Atoi(parts[0])
			gt, _ = strconv.Atoi(parts[1])
			return fc, gt
		case <-time.After(2 * time.Second):
			return -1, -1
		}
	}

	type sampleRes struct {
		fps float64
		dt  int
		thr float64
		bp  float64
		blt float64
		qpc float64
		swt float64
	}
	sample := func(label string, speed float64, quality string) sampleRes {
		_ = host.SetQuality2(quality)
		host.SetSpeedMultiplier(speed)
		time.Sleep(150 * time.Millisecond)
		cntBP.Store(0)
		cntBlt.Store(0)
		p0 := ReadPerfCounters(false)
		f0, t0 := readStat()
		c0 := readProcessCPUmsPT()
		dur := 600 * time.Millisecond
		time.Sleep(dur)
		c1 := readProcessCPUmsPT()
		f1, t1 := readStat()
		p1 := ReadPerfCounters(false)
		sec := dur.Seconds()
		res := sampleRes{
			fps: float64(f1-f0) / sec,
			dt:  t1 - t0,
			thr: (c1 - c0) / (sec * 1000.0),
			bp:  float64(cntBP.Load()) / sec,
			blt: float64(cntBlt.Load()) / sec,
			qpc: float64(p1.QPC-p0.QPC) / sec,
			swt: float64(p1.SwtCalls-p0.SwtCalls) / sec,
		}
		t.Logf("%-30s | fps=%6.1f dt=%5dms | thr=%.3f | bp=%5.1f/s blt=%5.1f/s | qpc=%7.0f/s swt=%6.0f/s",
			label, res.fps, res.dt, res.thr, res.bp, res.blt, res.qpc, res.swt)
		return res
	}

	host.ApplyDirectNativeRect(0, 100, 100, 1500, 900, false)
	time.Sleep(200 * time.Millisecond)

	SetPerfTelemetryEnabled(true)
	defer SetPerfTelemetryEnabled(false)

	r1Best := sample("FG Best  1x", 1.0, "Best")
	_ = sample("FG High  1x", 1.0, "High")
	r2Best := sample("FG Best  2x", 2.0, "Best")
	r10Best := sample("FG Best 10x", 10.0, "Best")
	_ = sample("FG High 10x", 10.0, "High")
	r40Best := sample("FG Best 40x", 40.0, "Best")
	r40High := sample("FG High 40x", 40.0, "High")

	if r1Best.fps < 18 || r1Best.fps > 35 {
		t.Fatalf("FG 1x fps out of range: %.1f", r1Best.fps)
	}
	if r2Best.fps < 38 || r2Best.fps > 65 {
		t.Fatalf("FG 2x fps out of range: %.1f", r2Best.fps)
	}
	if r2Best.bp > 90 {
		t.Fatalf("FG 2x BeginPaint exceeded native ~75Hz cap: %.1f/s", r2Best.bp)
	}
	if r10Best.fps < 150 {
		t.Fatalf("FG 10x fps regressed: %.1f", r10Best.fps)
	}
	if r10Best.bp > 95 {
		t.Fatalf("FG 10x BeginPaint not capped near ~75Hz: %.1f/s", r10Best.bp)
	}
	if r40Best.fps < 200 || r40High.fps < 200 {
		t.Fatalf("FG 40x fps regressed: best=%.1f high=%.1f", r40Best.fps, r40High.fps)
	}
	if r40Best.bp > 95 || r40High.bp > 95 {
		t.Fatalf("FG 40x BeginPaint not capped near ~75Hz: best=%.1f/s high=%.1f/s", r40Best.bp, r40High.bp)
	}

	host.SetMovieSettled(true)
	host.HideOwned()
	host.SetBackgroundSyncActive(true)
	host.CompactHiddenStage()

	bg1 := sample("BG 1000x600 Low  1x", 1.0, "Low")
	bg10 := sample("BG 1000x600 Low 10x", 10.0, "Low")
	bg40 := sample("BG 1000x600 Low 40x", 40.0, "Low")

	if bg1.fps < 18 || bg1.bp > 2 {
		t.Fatalf("BG 1x expected >=18fps and 0 paint, got fps=%.1f bp=%.1f", bg1.fps, bg1.bp)
	}
	if bg10.fps < 150 || bg10.bp > 2 {
		t.Fatalf("BG 10x expected >=150fps and 0 paint, got fps=%.1f bp=%.1f", bg10.fps, bg10.bp)
	}
	if bg40.fps < 200 || bg40.bp > 2 {
		t.Fatalf("BG 40x expected >=200fps and 0 paint, got fps=%.1f bp=%.1f", bg40.fps, bg40.bp)
	}

	// Verify switching back to foreground immediately resumes painting cleanly!
	host.ApplyDirectNativeRect(0, 100, 100, 1500, 900, false)
	fgBack := sample("FG Resume Best 1x", 1.0, "Best")
	if fgBack.bp < 15 {
		t.Fatalf("FG resume failed to paint after returning from hidden: bp=%.1f/s", fgBack.bp)
	}
	host.SetSpeedMultiplier(1.0)
}

func TestPaintThrottleLiveFlashOCXHighTick2x(t *testing.T) {
	ocxPath := locateTestFlashOCX()
	if ocxPath == "" {
		t.Skip("Flash OCX not present")
	}
	defer SetSpeedMultiplier(1.0)
	useAcceleratedWorkerTiming(t)

	// Simulate real Classic DDTank's ~75Hz invalidation cadence -> ~150Hz at 2.0x speed.
	swfPath := filepath.Join(t.TempDir(), "anim_vec_75fps.swf")
	if err := os.WriteFile(swfPath, buildAnimatedDirtyVectorSWF(75), 0o600); err != nil {
		t.Fatal(err)
	}

	statCh := make(chan string, 8)
	host, err := Start(Config{
		OCXPath:         ocxPath,
		Title:           "Paint Throttle 75Hz 2x Verify",
		Movie:           swfPath,
		WMode:           "Window",
		Scale:           "ShowAll",
		Quality:         "High",
		InitialSpeed:    1.0,
		InitialBgSync:   true,
		Width:           1000,
		Height:          600,
		BorderlessPopup: true,
		StartHidden:     false,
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
		t.Fatal(err)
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
		_ = host.ClickStage(200, 150)
		select {
		case raw := <-statCh:
			parts := strings.Split(raw, "|")
			fc, _ = strconv.Atoi(parts[0])
			gt, _ = strconv.Atoi(parts[1])
			return fc, gt
		case <-time.After(2 * time.Second):
			return -1, -1
		}
	}

	host.ApplyDirectNativeRect(0, 100, 100, 1000, 600, false)
	time.Sleep(150 * time.Millisecond)

	SetPerfTelemetryEnabled(true)
	defer SetPerfTelemetryEnabled(false)

	host.SetSpeedMultiplier(2.0)
	time.Sleep(150 * time.Millisecond)

	p0 := ReadPerfCounters(true)
	f0, t0 := readStat()
	dur := 600 * time.Millisecond
	time.Sleep(dur)
	f1, t1 := readStat()
	p1 := ReadPerfCounters(true)

	sec := dur.Seconds()
	fps := float64(f1-f0) / sec
	bp := float64(p1.PaintCount-p0.PaintCount) / sec
	inv := float64(p1.InvalTotal-p0.InvalTotal) / sec
	thr := float64(p1.InvalThrottled-p0.InvalThrottled) / sec
	t.Logf("75fps SWF @ 2.0x | avmFps=%.1f dt=%dms | bp=%.1f/s inv=%.1f/s thr=%.1f/s", fps, t1-t0, bp, inv, thr)

	if fps < 90 {
		t.Fatalf("expected 75fps SWF @ 2x AVM2 timeline >= 90fps, got %.1f", fps)
	}
	if bp > 90 || bp < 45 {
		t.Fatalf("expected 75fps SWF @ 2x BeginPaint capped near native ~70-75Hz ([45..90]/s), got %.1f/s", bp)
	}
	if thr < 30 {
		t.Fatalf("expected 75fps SWF @ 2x to coalesce excess invalidations, got thr=%.1f/s", thr)
	}
}

func TestBackgroundCapturePaintCapPolicy(t *testing.T) {
	const fakeHWND uintptr = 0x55AA1234
	h := &Host{}
	h.hwndAtomic.Store(fakeHWND)
	gHwndHost.Store(fakeHWND, h)
	defer gHwndHost.Delete(fakeHWND)

	// Foreground (uncapped): <=1.2x stays direct pass-through (0); all >1.2x speedups use uniform ~75Hz cap.
	if got := paintThrottleIntervalForWindow(fakeHWND, 1.0); got != 0 {
		t.Fatalf("foreground 1.0x expected 0, got %d", got)
	}
	if got := paintThrottleIntervalForWindow(fakeHWND, 2.0); got != paintThrottleSpeedupIntervalNs {
		t.Fatalf("foreground 2.0x expected %d, got %d", paintThrottleSpeedupIntervalNs, got)
	}
	if got := paintThrottleIntervalForWindow(fakeHWND, 2.4); got != paintThrottleSpeedupIntervalNs {
		t.Fatalf("foreground 2.4x expected %d, got %d", paintThrottleSpeedupIntervalNs, got)
	}

	// Background-parked capturable window: capped at 33ms (~30Hz) even at 1.0x-2.4x.
	h.SetBackgroundCapturePaintCap(true)
	defer h.SetBackgroundCapturePaintCap(false)
	if got := paintThrottleIntervalForWindow(fakeHWND, 1.0); got != paintThrottleBgCaptureIntervalNs {
		t.Fatalf("bg-parked 1.0x expected %d, got %d", paintThrottleBgCaptureIntervalNs, got)
	}
	if got := paintThrottleIntervalForWindow(fakeHWND, 2.0); got != paintThrottleBgCaptureIntervalNs {
		t.Fatalf("bg-parked 2.0x expected %d, got %d", paintThrottleBgCaptureIntervalNs, got)
	}
	if got := paintThrottleIntervalForWindow(fakeHWND, 5.0); got != paintThrottleBgCaptureIntervalNs {
		t.Fatalf("bg-parked 5.0x expected %d (strictest cap), got %d", paintThrottleBgCaptureIntervalNs, got)
	}

	// Returning to foreground clears bg cap cleanly back to foreground rate policy.
	h.SetBackgroundCapturePaintCap(false)
	if got := paintThrottleIntervalForWindow(fakeHWND, 1.0); got != 0 {
		t.Fatalf("restored foreground 1.0x expected 0, got %d", got)
	}
	if got := paintThrottleIntervalForWindow(fakeHWND, 2.0); got != paintThrottleSpeedupIntervalNs {
		t.Fatalf("restored foreground 2.0x expected %d, got %d", paintThrottleSpeedupIntervalNs, got)
	}
}

func TestFontHookZeroAllocRemapMatches(t *testing.T) {
	ansiYes := [][]byte{
		append([]byte("SimSun"), 0),
		append([]byte("  NSimSun "), 0),
		append([]byte("_sans"), 0),
		append([]byte("ARIAL"), 0),
		append([]byte("SongTi"), 0),
		append([]byte{0xCB, 0xCE, 0xCC, 0xE5}, 0),             // GBK 宋体
		append([]byte{0xD0, 0xC2, 0xCB, 0xCE, 0xCC, 0xE5}, 0), // GBK 新宋体
		append([]byte("宋体"), 0),
		append([]byte("新宋体"), 0),
	}
	for _, tc := range ansiYes {
		if !shouldRemapAnsiFace(tc) {
			t.Fatalf("expected ANSI remap for %x (%q)", tc, string(tc))
		}
	}
	ansiNo := [][]byte{
		{0},
		append([]byte("Microsoft YaHei UI"), 0),
		append([]byte("Tahoma"), 0),
	}
	for _, tc := range ansiNo {
		if shouldRemapAnsiFace(tc) {
			t.Fatalf("unexpected ANSI remap for %q", string(tc))
		}
	}
	for _, s := range []string{"宋体", "新宋体", "SimSun", " NSimSun ", "_sans", "Arial", "SongTi"} {
		u, _ := syscall.UTF16FromString(s)
		if !shouldRemapWideFace(u) {
			t.Fatalf("expected Wide remap for %q", s)
		}
	}
	for _, s := range []string{"", "   ", "Microsoft YaHei UI", "Tahoma"} {
		u, _ := syscall.UTF16FromString(s)
		if shouldRemapWideFace(u) {
			t.Fatalf("unexpected Wide remap for %q", s)
		}
	}
}

func TestCallOrigInvalidateRectPtrAndPerfStateFlags(t *testing.T) {
	prevInv := origPaintInvalidateRect
	defer func() {
		origPaintInvalidateRect = prevInv
		gPaintHasPending.Store(false)
	}()

	var (
		gotHWND  uintptr
		gotLP    uintptr
		gotRect  rect
		gotErase uintptr
	)
	origPaintInvalidateRect = syscall.NewCallback(func(hwnd, lpRect, bErase uintptr) uintptr {
		gotHWND = hwnd
		gotLP = lpRect
		gotErase = bErase
		if lpRect != 0 {
			gotRect = *(*rect)(nativePtr(lpRect))
		}
		return 1
	})

	in := rect{Left: 12, Top: 34, Right: 560, Bottom: 380}
	if r := callOrigInvalidateRectPtr(0x2222, &in, 1); r != 1 {
		t.Fatalf("callOrigInvalidateRectPtr non-nil returned %d, want 1", r)
	}
	if gotHWND != 0x2222 || gotLP == 0 || gotRect != in || gotErase != 1 {
		t.Fatalf("unexpected non-nil dispatch: hwnd=0x%X lp=0x%X rect=%+v erase=%d", gotHWND, gotLP, gotRect, gotErase)
	}

	gotLP = 0xDEAD
	if r := callOrigInvalidateRectPtr(0x3333, nil, 0); r != 1 {
		t.Fatalf("callOrigInvalidateRectPtr nil returned %d, want 1", r)
	}
	if gotHWND != 0x3333 || gotLP != 0 || gotErase != 0 {
		t.Fatalf("unexpected nil dispatch: hwnd=0x%X lp=0x%X erase=%d", gotHWND, gotLP, gotErase)
	}

	gPaintHasPending.Store(true)
	st := (*Host)(nil).PerfStateSnapshot()
	if !st.PaintPending {
		t.Fatalf("expected PerfStateSnapshot().PaintPending=true when gPaintHasPending is set")
	}
}

func TestNormalizeFlashQualityDefaultsToHigh(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"", "High"},
		{"unknown", "High"},
		{"high", "High"},
		{"HIGH", "High"},
		{"best", "Best"},
		{"BEST", "Best"},
		{"medium", "Medium"},
		{"med", "Medium"},
		{"low", "Low"},
	} {
		if got := NormalizeFlashQuality(tc.in); got != tc.want {
			t.Fatalf("NormalizeFlashQuality(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
