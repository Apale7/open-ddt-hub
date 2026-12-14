//go:build windows

package shell

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/theme"
	"ddt-hub/internal/worker"
)

func TestFitPreviewSize(t *testing.T) {
	for _, tc := range []struct {
		sw, sh, mw, mh int
		wantW, wantH   int
	}{
		{1004, 626, 200, 150, 200, 125},
		{1004, 626, 300, 100, 160, 100},
		{200, 120, 400, 300, 200, 120},
		{1004, 626, 1004, 626, 1004, 626},
		{0, 0, 200, 200, 200, 125},
		{1004, 626, 0, 200, 0, 0},
	} {
		w, h := fitPreviewSize(tc.sw, tc.sh, tc.mw, tc.mh)
		if w != tc.wantW || h != tc.wantH {
			t.Fatalf("fitPreviewSize(%d,%d,%d,%d) = (%d,%d), want (%d,%d)", tc.sw, tc.sh, tc.mw, tc.mh, w, h, tc.wantW, tc.wantH)
		}
		if tc.mw > 0 && tc.mh > 0 && (w < 1 || w > tc.mw || h < 1 || h > tc.mh) {
			t.Fatalf("bounds exceeded: (%d,%d) > (%d,%d)", w, h, tc.mw, tc.mh)
		}
	}
}

func readTopDownDIBPixels(t *testing.T, hbmp uintptr, w, h int) []byte {
	t.Helper()
	dc, _, _ := procGetDC.Call(0)
	if dc == 0 {
		t.Fatal("GetDC(0) failed")
	}
	defer procReleaseDC.Call(0, dc)
	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = int32(w)
	bmi.BmiHeader.BiHeight = -int32(h)
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB
	pix := make([]byte, w*h*4)
	getDIBits := modGdi32.NewProc("GetDIBits")
	rows, _, _ := getDIBits.Call(dc, hbmp, 0, uintptr(h), uintptr(unsafe.Pointer(&pix[0])), uintptr(unsafe.Pointer(&bmi)), dibRGBColors)
	if rows == 0 {
		t.Fatal("GetDIBits failed")
	}
	return pix
}

// Child process used by TestDetachedPreviewCrossProcessOCXAndMinimize.
func TestDetachedPreviewWorkerHelper(t *testing.T) {
	name := os.Getenv("DDTHUB_PREVIEW_OCX_CHANNEL")
	if name == "" {
		t.Skip("child only")
	}
	ch, err := worker.OpenFrameChannel(name)
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Close()
	owner, _, x, y, width, height := ch.StageLayout()
	ocx, _ := filepath.Abs(filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx"))
	movie := filepath.Join(t.TempDir(), "green.swf")
	// Minimal valid SWF10 with FileAttributes(AS3) + SetBackgroundColor RGB=(0x22, 0xC5, 0x5E) -> BGR=(0x5E, 0xC5, 0x22).
	data := []byte{
		'F', 'W', 'S', 10,
		0, 0, 0, 0,
		0x30, 0x0A, 0x00, 0xA0, 0x00, 0x01,
		0x00, 0x18,
		0x01, 0x00,
		0x44, 0x11, 0x08, 0x00, 0x00, 0x00,
		0x43, 0x02, 0x22, 0xC5, 0x5E,
		0x40, 0x00,
		0x00, 0x00,
	}
	data[4] = byte(len(data))
	if err := os.WriteFile(movie, data, 0600); err != nil {
		t.Fatal(err)
	}
	h, err := flashhost.Start(flashhost.Config{
		OCXPath: ocx, Movie: movie, Title: "Preview OCX test",
		WMode: "Window", Scale: "ShowAll", Quality: "High", BGColor: "22C55E",
		StartHidden: true, BorderlessPopup: true, OwnerHWND: owner,
		Width: 1000, Height: 600,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ch.SetWorkerHandles(uint32(os.Getpid()), h.HWND(), h.FlashChildHWND())
	h.ApplyDirectNativeRect(owner, int(x), int(y), int(width), int(height), false)
	visible := true
	for {
		next, show, nx, ny, nw, nh := ch.StageLayout()
		if next == 0 {
			return
		}
		if show != visible {
			if show {
				h.ApplyDirectNativeRect(next, int(nx), int(ny), int(nw), int(nh), false)
			} else {
				h.HideOwned()
			}
			visible = show
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func pumpPreviewUntil(t *testing.T, timeout time.Duration, ready func() bool) {
	t.Helper()
	until := time.Now().Add(timeout)
	peek := modUser32.NewProc("PeekMessageW")
	for time.Now().Before(until) {
		var m msg
		for {
			if ok, _, _ := peek.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); ok == 0 {
				break
			}
			procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
			procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
		}
		if ready() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("preview test condition timed out")
}

func TestDetachedPreviewCrossProcessOCXAndMinimize(t *testing.T) {
	ocx, err := filepath.Abs(filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(ocx); err != nil {
		t.Skip("private Flash runtime not present")
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	procOleInitialize.Call(0)
	defer procOleUninitialize.Call()

	ch, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDT_DetachedPreview_%d_%d", os.Getpid(), time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	defer ch.Close()

	storePath := filepath.Join(t.TempDir(), "store.json")
	store, err := account.OpenStore(storePath)
	if err != nil {
		t.Fatal(err)
	}
	v := SessionView{ID: "s1", AccountID: "a1", Remark: "预览号", ServerShort: "经典4区", Detached: true, Stage: "online"}
	m := &Manager{store: store, sessions: []*managedSession{{view: v, shm: ch}}}
	w := &Window{mgr: m, nativeTheme: theme.DefaultLightNative()}
	defer func() {
		w.closingMain = true
		w.destroyFramesOnUI()
	}()

	g, err := w.createFrame(v, account.Preferences{})
	if err != nil {
		t.Fatal(err)
	}
	f := g.frame
	// Place on-screen briefly at a fixed size so DWM maintains a live redirected surface.
	procSetWindowPos.Call(f.hwnd, 0, 80, 80, 604, 386, swpNoActivate|swpNoZOrder)
	f.show(false)
	stage := f.stage()
	ch.SetStageLayout(stage.MainHWND, true, stage.StageX, stage.StageY, stage.StageW, stage.StageH)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDetachedPreviewWorkerHelper$")
	cmd.Env = append(os.Environ(), "DDTHUB_PREVIEW_OCX_CHANNEL="+ch.Name())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ch.SetStageLayout(0, false, 0, 0, 0, 0)
		_ = cmd.Wait()
	}()

	pumpPreviewUntil(t, 12*time.Second, func() bool {
		host := ch.FlashHostHWND()
		if host == 0 {
			return false
		}
		if owner, _, _ := procGetWindowShell.Call(host, gwOwnerShell); owner != f.hwnd {
			return false
		}
		if vis, _, _ := procIsWindowVisible.Call(host); vis == 0 || isWindowCloakedForWGC(host) {
			return false
		}
		f.syncIconicPreview(v, host)
		return f.preview.enabled
	})

	// Cover the game window completely with an opaque blue occluder to verify
	// DWM-redirected GDI capture still reads the underlying Flash frame cleanly.
	occluder, closeOccluder := createSolidTestWindow(t, "PreviewOccluder", wsPopupShell|wsVisible, wsExToolWindowShell|wsExNoActivateShell, 0, 60, 60, 700, 460, 0x00FF0000)
	defer closeOccluder()
	procSetWindowPos.Call(occluder, hwndTopMost, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)

	// Allow one paint turn for Flash ActiveX to commit its initial frame.
	pumpPreviewUntil(t, 4*time.Second, func() bool {
		hbmp, live := f.buildPreviewDIB(160, 102)
		if hbmp == 0 {
			return false
		}
		defer procDeleteObject.Call(hbmp)
		if !live {
			return false
		}
		pix := readTopDownDIBPixels(t, hbmp, 160, 102)
		off := (51*160 + 80) * 4
		return pix[off+1] > 0xA0 && pix[off+0] < 0x80 && pix[off+2] < 0x50
	})

	checkGreenThumbnail := func(label string, wantLive bool) {
		t.Helper()
		cw, chPx := f.previewClientSize()
		tw, th := fitPreviewSize(cw, chPx, 160, 100)
		hbmp, live := f.buildPreviewDIB(tw, th)
		if hbmp == 0 {
			t.Fatalf("%s: buildPreviewDIB returned 0", label)
		}
		defer procDeleteObject.Call(hbmp)
		if live != wantLive {
			t.Fatalf("%s: live=%v, want %v", label, live, wantLive)
		}
		pix := readTopDownDIBPixels(t, hbmp, tw, th)
		// Top caption strip (y=1) should stay light theme background, proving top-down orientation.
		topOff := (1*tw + tw/2) * 4
		if pix[topOff+3] != 0xFF || pix[topOff+0] < 0xC0 || pix[topOff+1] < 0xC0 || pix[topOff+2] < 0xC0 {
			t.Fatalf("%s: caption pixel BGRA=(%02x,%02x,%02x,%02x), expected opaque light caption", label, pix[topOff+0], pix[topOff+1], pix[topOff+2], pix[topOff+3])
		}
		// Sample center pixel (inside the 5:3 game stage).
		off := ((th/2)*tw + tw/2) * 4
		b, gr, r, a := pix[off+0], pix[off+1], pix[off+2], pix[off+3]
		if a != 0xFF {
			t.Fatalf("%s: expected opaque alpha 0xFF, got 0x%02X", label, a)
		}
		// SWF SetBackgroundColor / BGColor RGB=(0x22, 0xC5, 0x5E) -> BGR=(0x5E, 0xC5, 0x22).
		// Must not be occluded blue (0xFF, 0x00, 0x00) or blank stage (#FAFAFA).
		diff := func(x, y byte) int {
			if x > y {
				return int(x - y)
			}
			return int(y - x)
		}
		if diff(b, 0x5E) > 12 || diff(gr, 0xC5) > 12 || diff(r, 0x22) > 12 {
			t.Fatalf("%s: center pixel BGR=(%02x,%02x,%02x), want near (5e,c5,22)", label, b, gr, r)
		}
		// Submit to real DWM APIs to verify the DIB format satisfies Windows DWM contracts.
		if procDwmSetIconicThumbnail.Find() == nil {
			hr, _, _ := procDwmSetIconicThumbnail.Call(f.hwnd, hbmp, 0)
			if !wgcHRSucceeded(hr) {
				t.Fatalf("%s: DwmSetIconicThumbnail failed hr=%#x", label, uint32(hr))
			}
		}
	}

	checkGreenThumbnail("occluded live", true)

	// Exercise the actual window-procedure handlers end-to-end.
	procSendMessageW.Call(f.hwnd, wmDwmSendIconicThumbnail, 0, (160<<16)|100)
	if !f.preview.timerArmed {
		t.Fatal("expected lazy TTL invalidation timer armed after live thumbnail response")
	}
	procSendMessageW.Call(f.hwnd, wmDwmSendIconicLivePreviewBitmap, 0, 0)

	// Verify live preview (Aero Peek) DIB submission as well.
	cw, chPx := f.previewClientSize()
	if liveBmp, live := f.buildPreviewDIB(cw, chPx); liveBmp == 0 || !live {
		if liveBmp != 0 {
			procDeleteObject.Call(liveBmp)
		}
		t.Fatalf("live preview build failed: bmp=%x live=%v", liveBmp, live)
	} else {
		defer procDeleteObject.Call(liveBmp)
		if procDwmSetIconicLivePreview.Find() == nil {
			hr, _, _ := procDwmSetIconicLivePreview.Call(f.hwnd, liveBmp, 0, 0)
			if !wgcHRSucceeded(hr) {
				t.Fatalf("DwmSetIconicLivePreviewBitmap failed hr=%#x", uint32(hr))
			}
		}
	}

	// Capture minimize snapshot, hide the Worker (simulating minimized state),
	// and verify the cached snapshot continues serving the exact game frame.
	f.captureMinimizeSnapshot()
	if f.preview.cachedGame == nil {
		t.Fatal("captureMinimizeSnapshot did not cache game pixels")
	}
	if f.preview.timerArmed {
		t.Fatal("minimize snapshot should stop lazy refresh timer")
	}
	ch.SetStageLayout(stage.MainHWND, false, stage.StageX, stage.StageY, stage.StageW, stage.StageH)
	pumpPreviewUntil(t, 4*time.Second, func() bool {
		vis, _, _ := procIsWindowVisible.Call(ch.FlashHostHWND())
		return vis == 0
	})
	checkGreenThumbnail("minimized cached", false)
}
