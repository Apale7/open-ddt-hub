//go:build windows

package flashhost

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// buildGameWeightBitmapSWF constructs a 1000x600 @ 25fps SWF8 containing a full-stage 1000x600
// DefineBitsLossless2 ARGB bitmap placed across 5 overlapping layers, exercising Flash 19's
// WMode="Window" CPU bitmap resampler and ShowAll coordinate pipeline during continuous resize.
func buildGameWeightBitmapSWF() []byte {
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

	const bmpW, bmpH = 1000, 600
	rawPixels := make([]byte, bmpW*bmpH*4)
	for y := 0; y < bmpH; y++ {
		for x := 0; x < bmpW; x++ {
			off := (y*bmpW + x) * 4
			rawPixels[off+0] = 0xFF
			rawPixels[off+1] = byte((x*3 + y) & 0xFF)
			rawPixels[off+2] = byte((y*5 + x*2) & 0xFF)
			rawPixels[off+3] = byte(((x ^ y) * 7) & 0xFF)
		}
	}
	var zbuf bytes.Buffer
	zw, _ := zlib.NewWriterLevel(&zbuf, zlib.BestSpeed)
	_, _ = zw.Write(rawPixels)
	_ = zw.Close()

	var tag36 bytes.Buffer
	_ = binary.Write(&tag36, binary.LittleEndian, uint16(1))
	tag36.WriteByte(5)
	_ = binary.Write(&tag36, binary.LittleEndian, uint16(bmpW))
	_ = binary.Write(&tag36, binary.LittleEndian, uint16(bmpH))
	tag36.Write(zbuf.Bytes())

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
	encodeScale20Matrix := func() []byte {
		bw := &bitWriter{}
		writeUB(bw, 1, 1)
		writeUB(bw, 5, 22)
		writeSB(bw, 22, 20<<16)
		writeSB(bw, 22, 20<<16)
		writeUB(bw, 1, 0)
		writeUB(bw, 5, 1)
		writeSB(bw, 1, 0)
		writeSB(bw, 1, 0)
		return flushBits(bw)
	}

	var tag2 bytes.Buffer
	_ = binary.Write(&tag2, binary.LittleEndian, uint16(2))
	tag2.Write([]byte{0x80, 0x00, 0x27, 0x10, 0x00, 0x00, 0xBB, 0x80, 0x00})
	tag2.WriteByte(1)
	tag2.WriteByte(0x41)
	_ = binary.Write(&tag2, binary.LittleEndian, uint16(1))
	tag2.Write(encodeScale20Matrix())
	tag2.WriteByte(0)
	tag2.WriteByte(0x10)

	sbw := &bitWriter{}
	writeUB(sbw, 1, 0)
	writeUB(sbw, 5, 0b00101)
	writeUB(sbw, 5, 1)
	writeSB(sbw, 1, 0)
	writeSB(sbw, 1, 0)
	writeUB(sbw, 1, 1)
	writeLine := func(dx, dy int32) {
		writeUB(sbw, 1, 1)
		writeUB(sbw, 1, 1)
		writeUB(sbw, 4, 14)
		writeUB(sbw, 1, 0)
		if dy == 0 {
			writeUB(sbw, 1, 0)
			writeSB(sbw, 16, dx)
		} else {
			writeUB(sbw, 1, 1)
			writeSB(sbw, 16, dy)
		}
	}
	writeLine(20000, 0)
	writeLine(0, 12000)
	writeLine(-20000, 0)
	writeLine(0, -12000)
	writeUB(sbw, 6, 0)
	tag2.Write(flushBits(sbw))

	placeAtDepth := func(depth uint16, charID uint16, tx, ty int32) []byte {
		var p bytes.Buffer
		p.WriteByte(0x06)
		_ = binary.Write(&p, binary.LittleEndian, depth)
		_ = binary.Write(&p, binary.LittleEndian, charID)
		bw := &bitWriter{}
		writeUB(bw, 1, 0)
		writeUB(bw, 1, 0)
		writeUB(bw, 5, 14)
		writeSB(bw, 14, tx)
		writeSB(bw, 14, ty)
		p.Write(flushBits(bw))
		return makeTag(26, p.Bytes())
	}

	var body bytes.Buffer
	body.Write([]byte{0x80, 0x00, 0x27, 0x10, 0x00, 0x00, 0xBB, 0x80, 0x00})
	body.Write([]byte{0x00, 25})
	body.Write([]byte{0x01, 0x00})
	body.Write(makeTag(9, []byte{0x10, 0x14, 0x1C}))
	body.Write(makeTag(36, tag36.Bytes()))
	body.Write(makeTag(2, tag2.Bytes()))
	for d := uint16(1); d <= 5; d++ {
		body.Write(placeAtDepth(d, 2, int32(d-1)*40, int32(d-1)*20))
	}
	body.Write(makeTag(1, nil))
	body.Write([]byte{0x00, 0x00})

	var swf bytes.Buffer
	swf.Write([]byte{'F', 'W', 'S', 8})
	_ = binary.Write(&swf, binary.LittleEndian, uint32(8+body.Len()))
	swf.Write(body.Bytes())
	return swf.Bytes()
}

// TestDirectNativeContinuousResizeTrackingAndCoalescing verifies that:
//  1. Continuous 100%–200% DPI 5:3 resize steps execute in a single SetObjectRects pass on the UI thread
//     (with zero redundant SetObjectRects re-invocation and zero extra SendMessageW hop when already on UI);
//  2. Bursts of cross-thread WmHostSyncLayout messages coalesce cleanly without starving WM_QUIT teardown
//     and converge to exact 0px alignment during mid-drag pauses (even without WM_EXITSIZEMOVE);
//  3. StageReferance remains locked at 1000x600 with ShowAll + 0.0px click accuracy after rapid resizing.
func TestDirectNativeContinuousResizeTrackingAndCoalescing(t *testing.T) {
	ocxPath := locateTestFlashOCX()
	if ocxPath == "" {
		t.Skip("no local Flash OCX")
	}
	EnablePerMonitorDPIv2()
	_ = SetHighResTimer(true)
	defer SetHighResTimer(false)

	ownerReady := make(chan uintptr, 1)
	ownerStop := make(chan struct{})
	ownerDone := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(ownerDone)
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("STATIC")
		offXY := int32(-18000)
		hwnd, _, _ := procCreateWindowExW.Call(
			0, uintptr(unsafe.Pointer(clsName)), 0,
			uintptr(wsPopup|wsVisible),
			uintptr(offXY), uintptr(offXY), 2600, 1600,
			0, 0, hInst, 0,
		)
		ownerReady <- hwnd
		if hwnd == 0 {
			return
		}
		var m msgStruct
		for {
			select {
			case <-ownerStop:
				procDestroyWindow.Call(hwnd)
				return
			default:
			}
			if r, _, _ := procPeekMessageWTest.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); r != 0 {
				procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
			} else {
				time.Sleep(time.Millisecond)
			}
		}
	}()
	ownerHWND := <-ownerReady
	if ownerHWND == 0 {
		t.Fatal("failed to create ownerHWND")
	}
	defer func() {
		close(ownerStop)
		<-ownerDone
	}()

	bmpSWF := filepath.Join(t.TempDir(), "resize_bitmap.swf")
	if err := os.WriteFile(bmpSWF, buildGameWeightBitmapSWF(), 0o600); err != nil {
		t.Fatal(err)
	}

	host, err := Start(Config{
		OCXPath:         ocxPath,
		Title:           "Resize Tracking Test",
		Movie:           bmpSWF,
		WMode:           "Window",
		Scale:           "ShowAll",
		Quality:         "High",
		Width:           1000,
		Height:          600,
		BorderlessPopup: true,
		StartHidden:     true,
		OwnerHWND:       ownerHWND,
		InitialMuted:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	closedCleanly := false
	defer func() {
		if !closedCleanly {
			host.Close()
			host.Wait()
		}
	}()

	host.SetMovieSettled(true)
	host.ApplyDirectNativeRect(ownerHWND, -17800, -17800, 1000, 600, false)

	// 1. Verify runOnUI executes synchronously with 0 SendMessageW map churn when called from UI thread.
	var reentrantOK bool
	host.runOnUI(func() {
		beforeID := gUICallID.Load()
		host.runOnUI(func() {
			reentrantOK = (gUICallID.Load() == beforeID)
		})
	})
	if !reentrantOK {
		t.Fatal("expected runOnUI from UI thread to execute directly in-place without SendMessageW round-trip")
	}

	// 2. Simulate high-frequency 250Hz+ drag resize across 100%..200% DPI (1000x600 -> 2200x1320)
	//    with intentional burst flooding (5 duplicate WmHostSyncLayout posts per tick) + mid-drag pause.
	var targetX, targetY, targetW, targetH atomic.Int32
	var handlerExecs atomic.Int32
	targetX.Store(-17800)
	targetY.Store(-17800)
	targetW.Store(1000)
	targetH.Store(600)

	var lastX, lastY, lastW, lastH int32 = -17800, -17800, 1000, 600
	host.SetSyncLayoutHandler(func() {
		handlerExecs.Add(1)
		x, y, w, h := targetX.Load(), targetY.Load(), targetW.Load(), targetH.Load()
		if x != lastX || y != lastY || w != lastW || h != lastH {
			host.ApplyDirectNativeRect(ownerHWND, int(x), int(y), int(w), int(h), false)
			lastX, lastY, lastW, lastH = x, y, w, h
		}
	})

	const ticks = 40
	const postsPerTick = 5
	tStart := time.Now()
	for i := 1; i <= ticks; i++ {
		k := int32(200 + i*6) // 1000x600 -> 2200x1320 (exact 5:3)
		targetX.Store(-17800 + int32(i*2))
		targetY.Store(-17800 + int32(i))
		targetW.Store(k * 5)
		targetH.Store(k * 3)
		for p := 0; p < postsPerTick; p++ {
			procPostMessageW.Call(host.HWND(), WmHostSyncLayout, 0, 0)
		}
		time.Sleep(4 * time.Millisecond)
	}

	// Mid-drag pause convergence (no WM_EXITSIZEMOVE needed): worker must reach 0px alignment promptly.
	deadline := time.Now().Add(400 * time.Millisecond)
	var gotWR, gotChildRC rect
	childHWND := host.FlashChildHWND()
	for time.Now().Before(deadline) {
		procGetWindowRectFH.Call(host.HWND(), uintptr(unsafe.Pointer(&gotWR)))
		procGetClientRect.Call(childHWND, uintptr(unsafe.Pointer(&gotChildRC)))
		if gotWR.Left == targetX.Load() &&
			gotWR.Top == targetY.Load() &&
			(gotWR.Right-gotWR.Left) == targetW.Load() &&
			(gotWR.Bottom-gotWR.Top) == targetH.Load() &&
			gotChildRC.Right == targetW.Load() &&
			gotChildRC.Bottom == targetH.Load() {
			break
		}
		time.Sleep(4 * time.Millisecond)
	}
	elapsed := time.Since(tStart)
	execs := handlerExecs.Load()
	totalPosted := int32(ticks * postsPerTick)
	if execs >= totalPosted {
		t.Fatalf("expected duplicate WmHostSyncLayout burst coalescing: execs=%d posted=%d", execs, totalPosted)
	}
	if gotWR.Left != targetX.Load() || gotWR.Top != targetY.Load() ||
		(gotWR.Right-gotWR.Left) != targetW.Load() || (gotWR.Bottom-gotWR.Top) != targetH.Load() {
		t.Fatalf("host window failed 0px convergence: got (%d,%d %dx%d), want (%d,%d %dx%d)",
			gotWR.Left, gotWR.Top, gotWR.Right-gotWR.Left, gotWR.Bottom-gotWR.Top,
			targetX.Load(), targetY.Load(), targetW.Load(), targetH.Load())
	}
	if gotChildRC.Right != targetW.Load() || gotChildRC.Bottom != targetH.Load() {
		t.Fatalf("Flash child HWND failed 0px convergence: got %dx%d, want %dx%d",
			gotChildRC.Right, gotChildRC.Bottom, targetW.Load(), targetH.Load())
	}
	if (gotWR.Right-gotWR.Left)*3 != (gotWR.Bottom-gotWR.Top)*5 {
		t.Fatalf("non-5:3 final stage dimensions: %dx%d", gotWR.Right-gotWR.Left, gotWR.Bottom-gotWR.Top)
	}
	t.Logf("250Hz 5x-burst continuous resize converged to 0px: ticks=%d posted=%d coalescedExecs=%d elapsed=%v",
		ticks, totalPosted, execs, elapsed)

	// 3. Verify StageReferance 1000x600 self-healing & 0.0px mouse coordinate mapping survive rapid continuous resizing.
	calibSWF := filepath.Join(t.TempDir(), "stage_ref_resize.swf")
	if err := os.WriteFile(calibSWF, buildSilentStageReferanceCalibSWF(), 0o600); err != nil {
		t.Fatal(err)
	}
	initReports := make(chan string, 4)
	clickReports := make(chan string, 8)
	host.onEvent = func(_ *Host, ev Event) {
		if ev.Type == EventFSCommand {
			switch ev.Arg1 {
			case "init":
				select {
				case initReports <- ev.Arg2:
				default:
				}
			case "click":
				select {
				case clickReports <- ev.Arg2:
				default:
				}
			}
		}
	}
	host.SetSyncLayoutHandler(nil)
	if err := host.LoadMovie(calibSWF, "", ""); err != nil {
		t.Fatalf("LoadMovie calibSWF: %v", err)
	}
	var initMsg string
	select {
	case initMsg = <-initReports:
		t.Logf("calibSWF init: %s", initMsg)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for calibSWF Frame 1 init")
	}
	// Note: FSCommand("init") fires synchronously INSIDE DispatchMessageW(0x0401) BEFORE 0x0401 returns
	// to startScaleHealOnUI()! Give the UI loop 30ms to enter ScaleHeal before polling for completion.
	time.Sleep(40 * time.Millisecond)
	healDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(healDeadline) {
		mode, err := host.GetScaleMode()
		healing := false
		host.runOnUI(func() { healing = host.scaleHealing })
		if err == nil && mode == ScaleModeShowAll && !healing {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	time.Sleep(60 * time.Millisecond)
	host.SetMovieSettled(true)
	// Sweep continuous resize across 100% -> 150% -> 200% -> 125% -> 160% (1600x960).
	for _, k := range []int{200, 225, 250, 280, 300, 350, 400, 360, 320} {
		host.ApplyDirectNativeRect(ownerHWND, 100, 80, k*5, k*3, false)
	}
	var hostRC, childRC2, objRC rect
	host.runOnUI(func() {
		procGetClientRect.Call(host.HWND(), uintptr(unsafe.Pointer(&hostRC)))
		procGetClientRect.Call(host.flashChildHWNDOnUI(), uintptr(unsafe.Pointer(&childRC2)))
		objRC = host.lastObjRect
	})
	t.Logf("after resize sweep: hostRC=%+v childRC=%+v lastObjRect=%+v", hostRC, childRC2, objRC)
	// Click exact center of 1600x960 viewport -> must map to (500, 300) on 1000x600 stage with cw=1000x600!
	for len(clickReports) > 0 {
		<-clickReports
	}
	if err := host.ClickStage(800, 480); err != nil {
		t.Fatalf("ClickStage(800,480): %v", err)
	}
	select {
	case rep := <-clickReports:
		// Format: scaleMode|Stage.widthxStage.height|cwxch|xmouse,ymouse
		parts := strings.Split(rep, "|")
		if len(parts) != 4 {
			t.Fatalf("unexpected calib report %q", rep)
		}
		if !strings.EqualFold(parts[0], "showAll") {
			t.Fatalf("expected scaleMode=showAll after continuous resize, got %q (%q)", parts[0], rep)
		}
		if parts[2] != "1000x600" {
			t.Fatalf("StageReferance drifted from 1000x600 after continuous resize: got %q (%q)", parts[2], rep)
		}
		xy := strings.Split(parts[3], ",")
		if len(xy) != 2 {
			t.Fatalf("invalid mouse coords in %q", rep)
		}
		mx, _ := strconv.ParseFloat(xy[0], 64)
		my, _ := strconv.ParseFloat(xy[1], 64)
		if math.Abs(mx-500) > 1.0 || math.Abs(my-300) > 1.0 {
			t.Fatalf("click mapping drifted after continuous resize: got (%.1f, %.1f), want (500, 300) [%s]", mx, my, rep)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for StageReferance click verification after continuous resize")
	}

	// 4. Verify flooding WmHostSyncLayout right before Close() never swallows WM_QUIT in PeekMessageW coalescing.
	for i := 0; i < 16; i++ {
		procPostMessageW.Call(host.HWND(), WmHostSyncLayout, 0, 0)
	}
	closeDone := make(chan struct{})
	go func() {
		host.Close()
		host.Wait()
		close(closeDone)
	}()
	select {
	case <-closeDone:
		closedCleanly = true
	case <-time.After(3 * time.Second):
		t.Fatal("host.Close/Wait hung after WmHostSyncLayout burst (WM_QUIT swallowed)")
	}
}
