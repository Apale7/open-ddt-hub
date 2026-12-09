//go:build windows

package shell

import (
	"fmt"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/internal/protocol"
)

func setupBenchD3D11Renderer(b *testing.B, canvasW, canvasH int, compat bool) (*d3d11CanvasRenderer, *liveCursorDrawer, gpuCursorState, func()) {
	b.Helper()
	if procD3D11CreateDevice.Find() != nil {
		b.Skip("d3d11.dll unavailable")
	}
	hwnd, cleanupWin := createSolidTestWindowForBench(b, fmt.Sprintf("BenchD3D_%v", compat), 0x80000000, 0x00000080|0x08000000, 0, -32000, -32000, canvasW, canvasH)
	levels := [3]uint32{d3dFeatureLevel110, d3dFeatureLevel101, d3dFeatureLevel100}
	var gotLevel uint32
	var dev, ctx uintptr
	for _, drv := range []uintptr{d3dDriverTypeHardware, d3dDriverTypeWarp} {
		hr, _, _ := procD3D11CreateDevice.Call(
			0, drv, 0, d3d11CreateDevBGRA,
			uintptr(unsafe.Pointer(&levels[0])), uintptr(len(levels)),
			d3d11SDKVersion,
			uintptr(unsafe.Pointer(&dev)), uintptr(unsafe.Pointer(&gotLevel)), uintptr(unsafe.Pointer(&ctx)),
		)
		if wgcHRSucceeded(hr) && dev != 0 && ctx != 0 {
			break
		}
		wgcRelease(ctx)
		wgcRelease(dev)
		dev, ctx = 0, 0
	}
	if dev == 0 || ctx == 0 {
		cleanupWin()
		b.Skip("no D3D11 device available")
	}
	renderer, err := newD3D11CanvasRenderer(dev, ctx, hwnd, canvasW, canvasH, compat)
	if err != nil {
		wgcRelease(ctx)
		wgcRelease(dev)
		cleanupWin()
		b.Fatalf("newD3D11CanvasRenderer: %v", err)
	}

	// Upload a single 1250x750 game texture once to mirror steady-state streaming.
	pix := make([]byte, canvasW*canvasH*4)
	for i := 0; i < len(pix); i += 4 {
		pix[i+0], pix[i+1], pix[i+2], pix[i+3] = 40, 120, 200, 255
	}
	srcDesc := d3d11Texture2DDesc{
		Width:      uint32(canvasW),
		Height:     uint32(canvasH),
		MipLevels:  1,
		ArraySize:  1,
		Format:     dxgiFormatB8G8R8A8Unorm,
		SampleDesc: dxgiSampleDesc{Count: 1, Quality: 0},
		Usage:      d3d11UsageDefault,
		BindFlags:  d3d11BindShaderResource,
	}
	var srcTex uintptr
	if hr := wgcComCall(dev, 5, uintptr(unsafe.Pointer(&srcDesc)), 0, uintptr(unsafe.Pointer(&srcTex))); !wgcHRSucceeded(hr) || srcTex == 0 {
		renderer.Close()
		wgcRelease(ctx)
		wgcRelease(dev)
		cleanupWin()
		b.Fatalf("CreateTexture2D failed: 0x%08X", uint32(hr))
	}
	wgcComCall(ctx, 48, srcTex, 0, 0, uintptr(unsafe.Pointer(&pix[0])), uintptr(uint32(canvasW*4)), 0)
	if err := renderer.UpdateGameTexture(srcTex, uint32(canvasW), uint32(canvasH), canvasW, canvasH); err != nil {
		wgcRelease(srcTex)
		renderer.Close()
		wgcRelease(ctx)
		wgcRelease(dev)
		cleanupWin()
		b.Fatalf("UpdateGameTexture: %v", err)
	}
	wgcRelease(srcTex)

	hArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
	cur := gpuCursorState{Shown: true, TipX: canvasW / 2, TipY: canvasH / 2, HCursor: hArrow, Scale: 1.0}
	drawer := newLiveCursorDrawer()
	// Warm up cursor texture once.
	_ = renderer.RenderAndPresent(canvasW, canvasH, "", gpuOverlayFrame{}, gpuOverlayFrame{}, cur, drawer)

	return renderer, drawer, cur, func() {
		renderer.Close()
		wgcRelease(ctx)
		wgcRelease(dev)
		cleanupWin()
	}
}

func createSolidTestWindowForBench(b *testing.B, clsSuffix string, style, exStyle, owner uintptr, x, y, w, h int) (uintptr, func()) {
	b.Helper()
	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsName, _ := syscall.UTF16PtrFromString("DDTHubBench_" + clsSuffix)
	wc := wndClassExW{
		CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		LpfnWndProc:   procDefWindowProcW.Addr(),
		HInstance:     hInst,
		LpszClassName: clsName,
	}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	hw, _, _ := procCreateWindowExW.Call(
		exStyle,
		uintptr(unsafe.Pointer(clsName)),
		0,
		style,
		uintptr(int32(x)), uintptr(int32(y)), uintptr(w), uintptr(h),
		owner, 0, hInst, 0,
	)
	if hw == 0 {
		b.Fatalf("CreateWindowExW failed")
	}
	return hw, func() {
		procDestroyWindow.Call(hw)
	}
}

func BenchmarkD3D11CanvasRenderAndPresentFlip1250x750(b *testing.B) {
	renderer, drawer, cur, cleanup := setupBenchD3D11Renderer(b, 1250, 750, false)
	defer cleanup()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cur.TipX = 200 + (i % 800)
		if err := renderer.RenderAndPresent(1250, 750, "", gpuOverlayFrame{}, gpuOverlayFrame{}, cur, drawer); err != nil {
			b.Fatalf("RenderAndPresent: %v", err)
		}
	}
}

func BenchmarkD3D11CanvasRenderAndPresentCompat1250x750(b *testing.B) {
	renderer, drawer, cur, cleanup := setupBenchD3D11Renderer(b, 1250, 750, true)
	defer cleanup()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cur.TipX = 200 + (i % 800)
		if err := renderer.RenderAndPresent(1250, 750, "", gpuOverlayFrame{}, gpuOverlayFrame{}, cur, drawer); err != nil {
			b.Fatalf("RenderAndPresent(compat): %v", err)
		}
	}
}

func setupBenchManager(b *testing.B, numAccounts, numSessions int) (*Manager, func()) {
	b.Helper()
	storePath := filepath.Join(b.TempDir(), "store.json")
	st, err := account.OpenStore(storePath)
	if err != nil {
		b.Fatalf("OpenStore: %v", err)
	}
	grp, err := st.CreateGroupWithChannel("经典4区", "7road_classic", "classic_4")
	if err != nil {
		b.Fatalf("CreateGroup: %v", err)
	}
	items := make([]account.BatchAccountInput, numAccounts)
	for i := 0; i < numAccounts; i++ {
		items[i] = account.BatchAccountInput{
			Username: fmt.Sprintf("bench_user_%03d", i),
			Password: "dummy_password_123",
			Remark:   fmt.Sprintf("角色%03d", i),
		}
	}
	if _, err := st.BatchCreateAccounts(grp.ID, "classic_4", items); err != nil {
		b.Fatalf("BatchCreateAccounts: %v", err)
	}

	mgr, err := NewManager(st)
	if err != nil {
		b.Fatalf("NewManager: %v", err)
	}
	mgr.mu.Lock()
	for i := 0; i < numSessions; i++ {
		sid := fmt.Sprintf("sess_%d", i+1)
		mgr.sessions = append(mgr.sessions, &managedSession{
			view: SessionView{
				ID:             sid,
				AccountID:      fmt.Sprintf("acc_%d", i+1),
				Channel:        "7road_classic",
				Username:       fmt.Sprintf("bench_user_%03d", i),
				Remark:         fmt.Sprintf("角色%03d", i),
				ServerKey:      "classic_4",
				ServerName:     "经典4区",
				ServerShort:    "经典4",
				Stage:          "online",
				Active:         i == 0,
				InRoom:         true,
				InBattle:       true,
				RoomNo:         108,
				EffectiveSpeed: 2.0,
				Labyrinth: &protocol.LabyrinthState{
					HasData:       true,
					HasBuffData:   true,
					CurFloor:      35,
					ActiveSuitIDs: []int{19, 20, 24},
					SingleCounts:  map[int]int{1: 4, 5: 3, 9: 5, 11: 4},
				},
			},
		})
	}
	mgr.activeSessionID = "sess_1"
	mgr.mu.Unlock()

	return mgr, func() {
		mgr.Close()
	}
}

func BenchmarkManagerBroadcastState4SSE(b *testing.B) {
	mgr, cleanup := setupBenchManager(b, 150, 4)
	defer cleanup()

	// Simulate 4 SSE subscribers (Main delta + Settings lite + PowerTable lite + Labyrinth lite)
	const nSubs = 4
	chs := make([]<-chan *StateBroadcast, nSubs)
	unsubs := make([]func(), nSubs)
	for i := 0; i < nSubs; i++ {
		chs[i], unsubs[i] = mgr.Subscribe()
	}
	defer func() {
		for _, u := range unsubs {
			u()
		}
	}()

	b.ReportAllocs()
	b.ResetTimer()
	var totalBytes int64
	for i := 0; i < b.N; i++ {
		mgr.BroadcastState()
		for s := 0; s < nSubs; s++ {
			frame := <-chs[s]
			raw := frame.LiteSSEFrame()
			if len(raw) == 0 {
				b.Fatal("empty SSE frame")
			}
			totalBytes += int64(len(raw))
		}
	}
	b.ReportMetric(float64(totalBytes)/float64(b.N), "sse_bytes/op")
}

func BenchmarkBackdropPaintStateQuery(b *testing.B) {
	mgr, cleanup := setupBenchManager(b, 150, 4)
	defer cleanup()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		info := mgr.ActiveBackdropInfo()
		if !info.HasActive || info.Stage != "online" {
			b.Fatal("unexpected active session")
		}
	}
}
