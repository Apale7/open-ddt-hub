//go:build windows

package flashhost

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"
)

func TestFlashOCXIATFontPatch(t *testing.T) {
	ocxPath := filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx")
	if _, err := os.Stat(ocxPath); err != nil {
		t.Skipf("local Flash OCX not present at %s: %v", ocxPath, err)
	}
	abs, _ := filepath.Abs(ocxPath)
	ptr, _ := syscall.UTF16PtrFromString(abs)
	mod, _, err := procLoadLibraryW.Call(uintptr(unsafe.Pointer(ptr)))
	if mod == 0 {
		t.Fatalf("LoadLibraryW(%s) failed: %v", abs, err)
	}
	defer procFreeLibrary.Call(mod)

	nf, patchErr := InstallFlashFontIATHook(mod)
	if patchErr != nil {
		t.Fatalf("InstallFlashFontIATHook: %v", patchErr)
	}
	if nf < 1 {
		t.Fatalf("expected >= 1 patched GDI32 font IAT entries, got %d", nf)
	}
	if !shouldRemapAnsiFace(gbkSongTi) || !shouldRemapAnsiFace(gbkXinSongTi) ||
		!shouldRemapAnsiFace([]byte("SimSun\x00")) || !shouldRemapAnsiFace([]byte("Arial\x00")) ||
		!shouldRemapAnsiFace([]byte("_sans\x00")) {
		t.Fatalf("expected GBK SongTi/XinSongTi/SimSun/Arial/_sans to remap")
	}
	if shouldRemapAnsiFace([]byte("Microsoft YaHei UI\x00")) {
		t.Fatalf("unexpected remap of Microsoft YaHei UI")
	}
	t.Logf("Successfully patched %d GDI32 font IAT entries (origCreateFontIndirectA=0x%X origCreateFontIndirectW=0x%X)",
		nf, origCreateFontIndirectA, origCreateFontIndirectW)
}
