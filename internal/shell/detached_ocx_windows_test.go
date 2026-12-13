//go:build windows

package shell

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/theme"
)

// Exercise the actual owned-popup path with a local one-frame AS3 movie.
// Both owners live on separate UI threads from the OCX. No account is used.
func TestDetachedFlashOwnerRoundTrip(t *testing.T) {
	ocx, err := filepath.Abs(filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(ocx); err != nil {
		t.Skip("private Flash runtime not present")
	}
	data := []byte{'F', 'W', 'S', 10, 0, 0, 0, 0, 0x30, 0x0A, 0, 0xA0, 0, 1, 0, 24, 1, 0, 0x44, 0x11, 8, 0, 0, 0, 0x43, 2, 0x29, 0x61, 0x64, 0x40, 0, 0, 0}
	data[4] = byte(len(data))
	path := filepath.Join(t.TempDir(), "local.swf")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	main, closeMain := createSolidTestWindow(t, "DetachedMain", wsPopupShell, wsExToolWindowShell, 0, -15000, -15000, 1000, 600, 0)
	defer closeMain()
	type setup struct {
		stage StageLayoutInfo
		err   error
	}
	ready := make(chan setup, 1)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)
		w := &Window{nativeTheme: theme.DefaultLightNative()}
		f, e := newDetachedFrame(w, "local-ocx")
		if e != nil {
			ready <- setup{err: e}
			return
		}
		defer f.destroy()
		x, y := int32(-12500), int32(-12500)
		procSetWindowPos.Call(f.hwnd, 0, uintptr(x), uintptr(y), 804, 506, swpNoActivate|swpNoZOrder)
		f.show(false)
		ready <- setup{stage: f.stage()}
		peek := modUser32.NewProc("PeekMessageW")
		var msg msg
		for {
			select {
			case <-stop:
				return
			default:
			}
			if ok, _, _ := peek.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0, 1); ok != 0 {
				procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
				procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
			} else {
				time.Sleep(time.Millisecond)
			}
		}
	}()
	popup := <-ready
	if popup.err != nil {
		t.Fatal(popup.err)
	}
	destroy := func() {
		select {
		case <-stop:
			return
		default:
			close(stop)
			<-done
		}
	}
	defer destroy()
	h, err := flashhost.Start(flashhost.Config{OCXPath: ocx, Title: "DDT Hub local owner test", Movie: path, WMode: "Direct", Scale: "ShowAll", Quality: "High", BorderlessPopup: true, StartHidden: true, OwnerHWND: main, Width: 1000, Height: 600})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	host := h.HWND()
	docked := StageLayoutInfo{MainHWND: main, StageX: -15000, StageY: -15000, StageW: 1000, StageH: 600}
	for _, stage := range []StageLayoutInfo{docked, popup.stage, docked, popup.stage, docked} {
		h.ApplyDirectNativeRect(stage.MainHWND, int(stage.StageX), int(stage.StageY), int(stage.StageW), int(stage.StageH), false)
		if owner, _, _ := procGetWindowShell.Call(host, gwOwnerShell); owner != stage.MainHWND || host != h.HWND() {
			t.Fatalf("owner=%x expected=%x", owner, stage.MainHWND)
		}
		var r rect
		procGetClientRect.Call(host, uintptr(unsafe.Pointer(&r)))
		if r.Right != stage.StageW || r.Bottom != stage.StageH {
			t.Fatalf("got %v, want %dx%d", r, stage.StageW, stage.StageH)
		}
	}
	destroy()
	if q, err := h.GetQuality2(); err != nil || q != "High" {
		t.Fatalf("Flash lost after docking: %q %v", q, err)
	}
}
