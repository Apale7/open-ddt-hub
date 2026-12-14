//go:build windows

package shell

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/theme"
)

func TestFourCornerFlashIntersection(t *testing.T) {
	for _, desktop := range [][3]int{{1920, 1032, 96}, {3840, 2064, 192}, {2560, 1392, 96}, {3840, 2112, 96}, {1536, 816, 96}, {1366, 720, 96}, {1024, 720, 96}} {
		a := rect{-int32(desktop[0]), -56, 0, int32(desktop[1]) - 56}
		dpi := uint32(desktop[2])
		for _, docks := range [][]int{{0, 0, 0, 0}, {112, 112, 0, 0}, {0, 112, 112, 112}} {
			cross := a
			for i, dock := range docks {
				pos := arrangeGameWithDock(a, rect{0, 0, 530, 370}, dpi, 4, i, true, 112, dock)
				if pos.Left < a.Left || pos.Right > a.Right || pos.Top < a.Top || pos.Bottom > a.Bottom {
					t.Fatal("outside work area", pos, a)
				}
				w, h := int(pos.Right-pos.Left), int(pos.Bottom-pos.Top)
				dr := detachedDockRect(w, h, dpi, dock)
				g := detachedGameRect(w, h-int(dr.Bottom-dr.Top), dpi)
				if desktop[1] >= 816 && desktop[0] >= 1536 && absInt(unscaleDIP(int(g.Right-g.Left), dpi)-1000) > 5 {
					t.Fatalf("unexpected game dimensions %v %+v", desktop, g)
				}
				cross.Left = max(cross.Left, pos.Left+g.Left)
				cross.Top = max(cross.Top, pos.Top+g.Top)
				cross.Right = min(cross.Right, pos.Left+g.Right)
				cross.Bottom = min(cross.Bottom, pos.Top+g.Bottom)
			}
			if cross.Right <= cross.Left || cross.Bottom <= cross.Top {
				t.Fatalf("no common Flash area for %v %v: %+v", desktop, docks, cross)
			}
		}
	}
}

func TestDetachedPowerDockAndRestart(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	st, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := st.Preferences()
	w := &Window{mgr: &Manager{store: st}, nativeTheme: theme.DefaultLightNative()}
	v := SessionView{ID: "first", AccountID: "one", Stage: "online", Detached: true}
	w.mgr.sessions = []*managedSession{{view: v}}
	g, err := w.createFrame(v, p)
	if err != nil {
		t.Fatal(err)
	}
	defer w.destroyFramesOnUI()
	f := g.frame
	mi, _ := detachedMonitorInfo(f.hwnd)
	dpi := getDPI(f.hwnd)
	procSetWindowPos.Call(f.hwnd, 0, uintptr(mi.RcWork.Left+20), uintptr(mi.RcWork.Top+20), uintptr(scaleDIP(804, dpi)), uintptr(scaleDIP(506, dpi)), swpNoActivate|swpNoZOrder)
	before := f.stage()
	w.detachedHotkeyOnUI(v.ID, flashhost.WmShellHotkey, flashhost.HotkeyActionTogglePowerTable, 0)
	after := f.stage()
	if !g.powerOn || !f.title.power || f.dockDIP != 112 || after.StageH >= before.StageH || after.StageW*3 != after.StageH*5 || after.StageY+after.StageH > after.MainTop+f.dockRect().Top {
		t.Fatalf("bad dock %+v %+v", before, after)
	}
	if st.Preferences().PowerTableEnabled != p.PowerTableEnabled {
		t.Fatal("main power preference changed")
	}
	if m := builtinPowerMethodsByID(); len(m) != 13 || m["65"].Powers[1] != "22" || m["75"].Powers[19] != "" {
		t.Fatal("native and web method data incomplete")
	}
	// Custom overrides, custom methods, and hidden built-ins reflect in the native dock.
	v42 := 42.5
	customPowers := make([]*float64, 20)
	customPowers[0] = &v42
	customPrefs := p
	customPrefs.PowerTableHiddenBuiltins = []string{"70"}
	customPrefs.PowerTableOverrides = map[string]account.PowerMethodConfig{
		"65": {ID: "65", Label: "65°改", WindNote: "微调", Powers: customPowers},
	}
	customPrefs.PowerTableCustomMethods = []account.PowerMethodConfig{
		{ID: "custom_lob", Label: "高抛2", WindNote: "自定义", Powers: customPowers},
	}
	customPrefs.PowerTableMethods = []string{"70", "65", "custom_lob"}
	resolved := resolveDetachedPowerMethods(customPrefs)
	if len(resolved) != 2 || resolved[0].Label != "65°改" || resolved[0].Powers[0] != "42.5" || resolved[1].ID != "custom_lob" {
		t.Fatalf("unexpected resolved detached methods: %+v", resolved)
	}
	testPowerDockPixels(t, f)
	w.detachedActionOnUI(v.ID, "power")
	if f.stage() != before || f.dockDIP != 0 {
		t.Fatal("closing strip changed bounds")
	}
	w.detachedActionOnUI(v.ID, "power")
	f.setPinned(true)
	saved := capturePlacement(g)
	w.restartingFrames.Store(v.AccountID, &frameRestart{oldID: v.ID})
	w.retireFrame(g)
	v.ID = "replacement"
	next, err := w.createFrame(v, p)
	if err != nil {
		t.Fatal(err)
	}
	if fresh := capturePlacement(next); !next.powerOn || !next.frame.pinned || fresh != saved || next.frame.dockDIP != 112 {
		t.Fatalf("lost replacement frame state %+v vs %+v", saved, fresh)
	}
	if _, ok := w.restartingFrames.Load(v.AccountID); ok {
		t.Fatal("consumed restart was not removed")
	}
	d := &next.power
	if grid := d.grid(360, 112, 96); grid.cols != 10 || grid.rows != 6 {
		t.Fatal(grid)
	}
	d.second = true
	if grid := d.grid(360, 64, 96); grid.first != 10 || grid.rows != 3 {
		t.Fatal(grid)
	}
	if grid := d.grid(800, 112, 96); grid.cols != 20 || grid.first != 0 {
		t.Fatal(grid)
	}
}

// Render the actual native strip offscreen. No game login or desktop capture.
func testPowerDockPixels(t *testing.T, f *detachedFrame) {
	t.Helper()
	r := f.dockRect()
	dc, _, _ := procGetDC.Call(0)
	defer procReleaseDC.Call(0, dc)
	mem, _, _ := procCreateCompatibleDC.Call(dc)
	defer procDeleteDC.Call(mem)
	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = r.Right
	bmi.BmiHeader.BiHeight = -r.Bottom
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	var pv uintptr
	bmp, _, _ := procCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&pv)), 0, 0)
	if bmp == 0 || pv == 0 {
		t.Fatal("create bitmap")
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(mem, bmp)
	defer procSelectObject.Call(mem, old)
	f.paintPowerDock(mem)
	modGdi32.NewProc("GdiFlush").Call()
	pix := unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&pv))), int(r.Right*r.Bottom)*4)
	im := image.NewRGBA(image.Rect(0, 0, int(r.Right-r.Left), int(r.Bottom-r.Top)))
	dark := 0
	for y := r.Top; y < r.Bottom; y++ {
		for x := r.Left; x < r.Right; x++ {
			i := 4 * int(y*r.Right+x)
			j := (int(y-r.Top) * im.Stride) + int(x-r.Left)*4
			im.Pix[j], im.Pix[j+1], im.Pix[j+2], im.Pix[j+3] = pix[i+2], pix[i+1], pix[i], 255
			if pix[i+1] < 120 {
				dark++
			}
		}
	}
	if dark < 100 || dark > len(im.Pix)/8 {
		t.Fatalf("empty or invalid native text: %d dark pixels", dark)
	}
	if path := os.Getenv("DDTHUB_TEST_DOCK_PREVIEW"); path != "" {
		file, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := png.Encode(file, im); err != nil {
			t.Fatal(err)
		}
	}
}
