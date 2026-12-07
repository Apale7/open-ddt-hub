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

func TestFlashOCXIATRestoreIdempotent(t *testing.T) {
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
	defer func() {
		RestoreAllFlashIATHooks(mod)
		procFreeLibrary.Call(mod)
	}()

	nFont, err := InstallFlashFontIATHook(mod)
	if err != nil {
		t.Fatalf("InstallFlashFontIATHook: %v", err)
	}
	nBg, err := InstallFlashBgSyncIATHook(mod)
	if err != nil {
		t.Fatalf("InstallFlashBgSyncIATHook: %v", err)
	}
	nSpd, err := InstallFlashSpeedIATHook(mod)
	if err != nil {
		t.Fatalf("InstallFlashSpeedIATHook: %v", err)
	}
	nNav, err := InstallFlashNavIATHook(mod)
	if err != nil {
		t.Fatalf("InstallFlashNavIATHook: %v", err)
	}
	wantTotal := nFont + nBg + nSpd + nNav
	if wantTotal < 10 {
		t.Fatalf("expected >=10 patched IAT entries, got %d (font=%d bg=%d spd=%d nav=%d)", wantTotal, nFont, nBg, nSpd, nNav)
	}

	restored := RestoreAllFlashIATHooks(mod)
	if restored != wantTotal {
		t.Fatalf("RestoreAllFlashIATHooks restored %d entries, want %d", restored, wantTotal)
	}
	if second := RestoreAllFlashIATHooks(mod); second != 0 {
		t.Fatalf("expected idempotent second RestoreAllFlashIATHooks to return 0, got %d", second)
	}
}
