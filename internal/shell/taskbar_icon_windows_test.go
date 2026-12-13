//go:build windows

package shell

import (
	"bytes"
	"testing"
	"unsafe"
)

func TestTaskbarGameIconRendering(t *testing.T) {
	for _, size := range []int{16, 24, 32, 48} {
		plain := renderTaskbarGameIcon(0, size)
		group := renderTaskbarGameIcon(1, size)
		if plain.Bounds().Dx() != size || plain.Bounds().Dy() != size {
			t.Fatalf("size %d: unexpected bounds %v", size, plain.Bounds())
		}
		if plain.NRGBAAt(0, 0).A != 0 || plain.NRGBAAt(size/2, size/2).A != 255 {
			t.Fatalf("size %d: background transparency or controller is incorrect", size)
		}
		if bytes.Equal(plain.Pix, group.Pix) || bytes.Equal(group.Pix, renderTaskbarGameIcon(2, size).Pix) {
			t.Fatalf("size %d: group icons are indistinguishable", size)
		}
		if !bytes.Equal(group.Pix, renderTaskbarGameIcon(1, size).Pix) {
			t.Fatalf("size %d: icon changes between renders", size)
		}
	}
}

func TestTaskbarGameIconNativeHandle(t *testing.T) {
	if newTaskbarGameIcon(1, 0) != 0 || newTaskbarGameIcon(1, 257) != 0 {
		t.Fatal("out-of-range sizes must fail")
	}
	icon := newTaskbarGameIcon(1, 32)
	if icon == 0 {
		t.Fatal("CreateIconFromResourceEx failed for generated PNG")
	}
	defer modUser32.NewProc("DestroyIcon").Call(icon)
	// GetIconInfo allocates bitmaps owned by the caller.
	var info struct {
		Icon, HotspotX, HotspotY uint32
		Mask, Color              uintptr
	}
	ok, _, err := modUser32.NewProc("GetIconInfo").Call(icon, uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		t.Fatalf("GetIconInfo failed: %v", err)
	}
	if info.Mask != 0 {
		defer procDeleteObject.Call(info.Mask)
	}
	if info.Color != 0 {
		defer procDeleteObject.Call(info.Color)
	}
	if info.Icon == 0 || info.Color == 0 || info.Mask == 0 {
		t.Fatalf("invalid icon info: %+v", info)
	}
}
