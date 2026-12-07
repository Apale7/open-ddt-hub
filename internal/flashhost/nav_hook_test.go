//go:build windows

package flashhost

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"
)

func TestFlashOCXIATNavPatch(t *testing.T) {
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

	n, patchErr := InstallFlashNavIATHook(mod)
	if patchErr != nil {
		t.Fatalf("InstallFlashNavIATHook: %v", patchErr)
	}
	if n < 1 {
		t.Fatalf("expected >= 1 patched urlmon IAT entries, got %d", n)
	}
	if origHlinkSimpleNavigateToMoniker == 0 {
		t.Fatalf("expected non-zero origHlinkSimpleNavigateToMoniker")
	}
	t.Logf("Successfully patched %d urlmon nav IAT entry (orig=0x%X)", n, origHlinkSimpleNavigateToMoniker)
}

func TestHookedHlinkSimpleNavigateToMonikerExtractsURL(t *testing.T) {
	procCreateURLMoniker := modUrlmon.NewProc("CreateURLMoniker")
	if err := procCreateURLMoniker.Find(); err != nil {
		t.Skipf("CreateURLMoniker unavailable: %v", err)
	}

	rawPtr, _ := syscall.UTF16PtrFromString("http://www.wan.com/pay")
	var pmk uintptr
	hr, _, _ := procCreateURLMoniker.Call(0, uintptr(unsafe.Pointer(rawPtr)), uintptr(unsafe.Pointer(&pmk)))
	if !hrSucceeded(hr) || pmk == 0 {
		t.Fatalf("CreateURLMoniker failed: 0x%08X", uint32(hr))
	}
	defer comRelease(pmk)

	var gotURL, gotTarget string
	navOverrideMu.Lock()
	prev := navOverrideFn
	navOverrideFn = func(u, tgt string) bool {
		gotURL = u
		gotTarget = tgt
		return true
	}
	navOverrideMu.Unlock()
	defer func() {
		navOverrideMu.Lock()
		navOverrideFn = prev
		navOverrideMu.Unlock()
	}()

	locPtr, _ := syscall.UTF16PtrFromString("top")
	tgtPtr, _ := syscall.UTF16PtrFromString("_blank")
	res := hookedHlinkSimpleNavigateToMoniker(
		pmk,
		uintptr(unsafe.Pointer(locPtr)),
		uintptr(unsafe.Pointer(tgtPtr)),
		0, 0, 0, 0, 0,
	)
	if res != sOK {
		t.Fatalf("expected S_OK, got 0x%08X", uint32(res))
	}
	if gotURL != "http://www.wan.com/pay#top" {
		t.Fatalf("unexpected extracted URL: %q", gotURL)
	}
	if gotTarget != "_blank" {
		t.Fatalf("unexpected target: %q", gotTarget)
	}

	if isInterceptableNavURL("javascript:alert(1)") {
		t.Fatalf("javascript: URL must not be interceptable")
	}
	if isInterceptableNavURL("file:///C:/Windows/win.ini") {
		t.Fatalf("file: URL must not be interceptable")
	}
	if !isInterceptableNavURL("https://www.wan.com/pay.html") {
		t.Fatalf("https URL should be interceptable")
	}
}
