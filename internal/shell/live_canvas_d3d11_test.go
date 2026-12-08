//go:build windows

package shell

import (
	"testing"
	"unsafe"
)

type d3d11MappedSubresourceTest struct {
	PData      uintptr
	RowPitch   uint32
	DepthPitch uint32
}

// TestD3D11CanvasRendererFullQuadCoverage verifies that d3d11CanvasRenderer draws BOTH triangles
// of the fullscreen quad (D3D11_PRIMITIVE_TOPOLOGY_TRIANGLESTRIP = 5) by uploading a 4-quadrant
// color-coded texture, rendering into a live SwapChain backbuffer, and reading back all 4 corners
// (including bottom-right, which would be left blank if TRIANGLELIST=4 were ever used).
func TestD3D11CanvasRendererFullQuadCoverage(t *testing.T) {
	if procD3D11CreateDevice.Find() != nil {
		t.Skip("d3d11.dll unavailable")
	}

	const (
		canvasW = 200
		canvasH = 120
	)
	hwnd, cleanupWin := createSolidTestWindow(t, "D3D11Quad", 0x80000000, 0x00000080|0x08000000, 0, -32000, -32000, canvasW, canvasH, 0x000000)
	if hwnd == 0 {
		t.Fatal("failed to create test HWND")
	}
	defer cleanupWin()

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
		t.Skip("no D3D11 hardware or WARP adapter available")
	}
	defer func() {
		wgcRelease(ctx)
		wgcRelease(dev)
	}()

	renderer, err := newD3D11CanvasRenderer(dev, ctx, hwnd, canvasW, canvasH)
	if err != nil {
		t.Fatalf("newD3D11CanvasRenderer: %v", err)
	}
	defer renderer.Close()

	// Build a 4-quadrant source texture (BGRA):
	//   TL = red   (B=20,  G=40,  R=230)
	//   TR = green (B=40,  G=220, R=30)
	//   BL = blue  (B=230, G=60,  R=20)
	//   BR = amber (B=30,  G=190, R=240) <-- specifically guards against missing 2nd triangle!
	pix := make([]byte, canvasW*canvasH*4)
	for y := 0; y < canvasH; y++ {
		for x := 0; x < canvasW; x++ {
			off := (y*canvasW + x) * 4
			switch {
			case y < canvasH/2 && x < canvasW/2:
				pix[off+0], pix[off+1], pix[off+2], pix[off+3] = 20, 40, 230, 255
			case y < canvasH/2 && x >= canvasW/2:
				pix[off+0], pix[off+1], pix[off+2], pix[off+3] = 40, 220, 30, 255
			case y >= canvasH/2 && x < canvasW/2:
				pix[off+0], pix[off+1], pix[off+2], pix[off+3] = 230, 60, 20, 255
			default:
				pix[off+0], pix[off+1], pix[off+2], pix[off+3] = 30, 190, 240, 255
			}
		}
	}

	srcDesc := d3d11Texture2DDesc{
		Width:      canvasW,
		Height:     canvasH,
		MipLevels:  1,
		ArraySize:  1,
		Format:     dxgiFormatB8G8R8A8Unorm,
		SampleDesc: dxgiSampleDesc{Count: 1, Quality: 0},
		Usage:      d3d11UsageDefault,
		BindFlags:  d3d11BindShaderResource,
	}
	var srcTex uintptr
	if hr := wgcComCall(dev, 5, uintptr(unsafe.Pointer(&srcDesc)), 0, uintptr(unsafe.Pointer(&srcTex))); !wgcHRSucceeded(hr) || srcTex == 0 {
		t.Fatalf("CreateTexture2D(src) failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(srcTex)
	wgcComCall(ctx, 48, srcTex, 0, 0, uintptr(unsafe.Pointer(&pix[0])), uintptr(uint32(canvasW*4)), 0)

	if err := renderer.UpdateGameTexture(srcTex, canvasW, canvasH, canvasW, canvasH); err != nil {
		t.Fatalf("UpdateGameTexture: %v", err)
	}

	// Render into the SwapChain backbuffer (do NOT skip Present — verify backbuffer right before Present
	// by also rendering once and reading back buffer 0).
	if err := renderer.RenderAndPresent(canvasW, canvasH, "", gpuOverlayFrame{}, gpuOverlayFrame{}, gpuCursorState{}, nil); err != nil {
		t.Fatalf("RenderAndPresent: %v", err)
	}

	// Render a second frame into backbuffer 0 and copy it to a staging texture BEFORE Present discards it
	// (FlipDiscard swapchains invalidate buffer 0 contents after Present).
	vp := d3d11Viewport{Width: float32(canvasW), Height: float32(canvasH), MinDepth: 0, MaxDepth: 1}
	clearCol := [4]float32{18.0 / 255.0, 18.0 / 255.0, 20.0 / 255.0, 1.0}
	wgcComCall(ctx, 33, 1, uintptr(unsafe.Pointer(&renderer.rtv)), 0)
	wgcComCall(ctx, 44, 1, uintptr(unsafe.Pointer(&vp)))
	wgcComCall(ctx, 50, renderer.rtv, uintptr(unsafe.Pointer(&clearCol[0])))
	wgcComCall(ctx, 17, 0)
	wgcComCall(ctx, 24, d3d11PrimitiveTriStrip)
	wgcComCall(ctx, 43, renderer.rasterizer)
	wgcComCall(ctx, 11, renderer.vs, 0, 0)
	wgcComCall(ctx, 7, 0, 1, uintptr(unsafe.Pointer(&renderer.cbQuad)))
	wgcComCall(ctx, 10, 0, 1, uintptr(unsafe.Pointer(&renderer.sampler)))
	renderer.drawQuad(renderer.gameSRV, renderer.psOpaque, 0, canvasW, canvasH, 0, 0, float32(canvasW), float32(canvasH), 0, 0, 1, 1)

	var backBuf uintptr
	if hr := wgcComCall(renderer.swapChain, 9, 0, uintptr(unsafe.Pointer(&iidID3D11Texture2D)), uintptr(unsafe.Pointer(&backBuf))); !wgcHRSucceeded(hr) || backBuf == 0 {
		t.Fatalf("GetBuffer(0) failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(backBuf)

	stagingDesc := d3d11Texture2DDesc{
		Width:          canvasW,
		Height:         canvasH,
		MipLevels:      1,
		ArraySize:      1,
		Format:         dxgiFormatB8G8R8A8Unorm,
		SampleDesc:     dxgiSampleDesc{Count: 1, Quality: 0},
		Usage:          3,       // D3D11_USAGE_STAGING
		CPUAccessFlags: 0x20000, // D3D11_CPU_ACCESS_READ
	}
	var staging uintptr
	if hr := wgcComCall(dev, 5, uintptr(unsafe.Pointer(&stagingDesc)), 0, uintptr(unsafe.Pointer(&staging))); !wgcHRSucceeded(hr) || staging == 0 {
		t.Fatalf("CreateTexture2D(staging) failed: 0x%08X", uint32(hr))
	}
	defer wgcRelease(staging)

	wgcComCall(ctx, 47, staging, backBuf) // CopyResource
	var mapped d3d11MappedSubresourceTest
	if hr := wgcComCall(ctx, 14, staging, 0, 1, 0, uintptr(unsafe.Pointer(&mapped))); !wgcHRSucceeded(hr) || mapped.PData == 0 {
		t.Fatalf("Map(staging) failed: 0x%08X", uint32(hr))
	}
	defer wgcComCall(ctx, 15, staging, 0) // Unmap

	rowPitch := int(mapped.RowPitch)
	raw := unsafe.Slice((*byte)(wgcNativePtr(mapped.PData)), rowPitch*canvasH)
	sample := func(x, y int) (b, g, r, a byte) {
		off := y*rowPitch + x*4
		return raw[off+0], raw[off+1], raw[off+2], raw[off+3]
	}
	near := func(got, want byte) bool {
		d := int(got) - int(want)
		return d >= -4 && d <= 4
	}
	checks := []struct {
		name         string
		x, y         int
		b, g, r, a   byte
	}{
		{"TL", canvasW / 4, canvasH / 4, 20, 40, 230, 255},
		{"TR", canvasW * 3 / 4, canvasH / 4, 40, 220, 30, 255},
		{"BL", canvasW / 4, canvasH * 3 / 4, 230, 60, 20, 255},
		{"BR", canvasW * 3 / 4, canvasH * 3 / 4, 30, 190, 240, 255},
	}
	for _, c := range checks {
		b, g, r, a := sample(c.x, c.y)
		if !near(b, c.b) || !near(g, c.g) || !near(r, c.r) || !near(a, c.a) {
			t.Fatalf("quadrant %s (%d,%d) mismatch: got BGRA=(%d,%d,%d,%d), want (%d,%d,%d,%d)",
				c.name, c.x, c.y, b, g, r, a, c.b, c.g, c.r, c.a)
		}
	}
}
