//go:build windows

package shell

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"
)

func TestWV2PhysicalKeyStatusABI(t *testing.T) {
	var s wv2PhysicalKeyStatus
	if got := unsafe.Sizeof(s); got != 24 {
		t.Fatalf("sizeof(wv2PhysicalKeyStatus) = %d, want 24 (6 x 4-byte Win32 scalars)", got)
	}
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"RepeatCount", unsafe.Offsetof(s.RepeatCount), 0},
		{"ScanCode", unsafe.Offsetof(s.ScanCode), 4},
		{"IsExtendedKey", unsafe.Offsetof(s.IsExtendedKey), 8},
		{"IsMenuKeyDown", unsafe.Offsetof(s.IsMenuKeyDown), 12},
		{"WasKeyDown", unsafe.Offsetof(s.WasKeyDown), 16},
		{"IsKeyReleased", unsafe.Offsetof(s.IsKeyReleased), 20},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Fatalf("offsetof(%s) = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestWV2AddAcceleratorKeyPressedSafeCOM(t *testing.T) {
	// Mock ICoreWebView2Controller vtable (slots 0..25)
	var ctrlVtbl [26]uintptr
	var registeredHandler uintptr
	var capturedToken int64

	addAccelCB := syscall.NewCallback(func(this, handler, tokenPtr uintptr) uintptr {
		registeredHandler = handler
		if handler != 0 {
			_, _, _ = syscall.SyscallN(comVtblFn(handler, vtblIUnknownAddRef), handler)
		}
		if tokenPtr != 0 {
			*(*int64)(unsafe.Pointer(tokenPtr)) = 0x12345678
			capturedToken = *(*int64)(unsafe.Pointer(tokenPtr))
		}
		return 0 // S_OK
	})
	ctrlVtbl[vtblControllerAddAcceleratorKeyPressed] = addAccelCB

	type mockCOMObj struct {
		vtbl uintptr
	}
	ctrlObj := mockCOMObj{vtbl: uintptr(unsafe.Pointer(&ctrlVtbl[0]))}

	// Mock ICoreWebView2AcceleratorKeyPressedEventArgs (slots 0..8)
	var (
		mockKind    uint32
		mockVK      uint32
		mockStatus  wv2PhysicalKeyStatus
		handledSet  []int32
		argsVtbl    [9]uintptr
		argsObj     mockCOMObj
	)
	argsVtbl[vtblAccelKeyArgsGetKeyEventKind] = syscall.NewCallback(func(this, outPtr uintptr) uintptr {
		*(*uint32)(unsafe.Pointer(outPtr)) = mockKind
		return 0
	})
	argsVtbl[vtblAccelKeyArgsGetVirtualKey] = syscall.NewCallback(func(this, outPtr uintptr) uintptr {
		*(*uint32)(unsafe.Pointer(outPtr)) = mockVK
		return 0
	})
	argsVtbl[vtblAccelKeyArgsGetPhysicalKeyStatus] = syscall.NewCallback(func(this, outPtr uintptr) uintptr {
		// Write all 24 bytes exactly as WebView2 C++ does.
		*(*wv2PhysicalKeyStatus)(unsafe.Pointer(outPtr)) = mockStatus
		return 0
	})
	argsVtbl[vtblAccelKeyArgsPutHandled] = syscall.NewCallback(func(this, val uintptr) uintptr {
		handledSet = append(handledSet, int32(val))
		return 0
	})
	argsObj.vtbl = uintptr(unsafe.Pointer(&argsVtbl[0]))

	var gotVKs []uint
	shouldHandle := true
	rel := wv2AddAcceleratorKeyPressedRaw(uintptr(unsafe.Pointer(&ctrlObj)), func(vk uint) bool {
		gotVKs = append(gotVKs, vk)
		return shouldHandle
	})
	if registeredHandler == 0 {
		t.Fatalf("AddAcceleratorKeyPressed did not register a handler")
	}
	if capturedToken != 0x12345678 {
		t.Fatalf("capturedToken = %#x, want 0x12345678", capturedToken)
	}

	invoke := func() {
		_, _, _ = syscall.SyscallN(
			comVtblFn(registeredHandler, 3), // Invoke slot
			registeredHandler,
			uintptr(unsafe.Pointer(&ctrlObj)),
			uintptr(unsafe.Pointer(&argsObj)),
		)
	}

	// 1. Initial KEY_DOWN (WasKeyDown=0, handled=true) -> invokes callback and calls PutHandled(1)
	mockKind = uint32(edge.COREWEBVIEW2_KEY_EVENT_KIND_KEY_DOWN)
	mockVK = 'F'
	mockStatus = wv2PhysicalKeyStatus{RepeatCount: 1, ScanCode: 33, WasKeyDown: 0, IsKeyReleased: 0}
	shouldHandle = true
	invoke()
	if len(gotVKs) != 1 || gotVKs[0] != 'F' {
		t.Fatalf("gotVKs = %v, want ['F']", gotVKs)
	}
	if len(handledSet) != 1 || handledSet[0] != 1 {
		t.Fatalf("handledSet = %v, want [1]", handledSet)
	}

	// 2. Repeated KEY_DOWN (WasKeyDown=1) -> must NOT invoke callback, must NOT corrupt adjacent 16-byte strings
	canaries := make([]string, 256)
	for i := range canaries {
		canaries[i] = string([]byte{'u', 's', 'e', 'r', '0' + byte(i%10), 'a', 'b', 'c', 'd', 'e'})
	}
	mockStatus = wv2PhysicalKeyStatus{RepeatCount: 1, ScanCode: 33, WasKeyDown: 1, IsKeyReleased: 0}
	for i := 0; i < 64; i++ {
		invoke()
	}
	if len(gotVKs) != 1 {
		t.Fatalf("repeated keydown unexpectedly invoked callback: gotVKs = %v", gotVKs)
	}
	for i, s := range canaries {
		want := string([]byte{'u', 's', 'e', 'r', '0' + byte(i%10), 'a', 'b', 'c', 'd', 'e'})
		if s != want {
			t.Fatalf("canary[%d] corrupted: got %x, want %x", i, []byte(s), []byte(want))
		}
	}

	// 3. SYSTEM_KEY_DOWN (WasKeyDown=0, handled=false) -> invokes callback, does NOT call PutHandled(1)
	mockKind = uint32(edge.COREWEBVIEW2_KEY_EVENT_KIND_SYSTEM_KEY_DOWN)
	mockVK = 'S'
	mockStatus = wv2PhysicalKeyStatus{RepeatCount: 1, ScanCode: 31, IsMenuKeyDown: 1, WasKeyDown: 0, IsKeyReleased: 0}
	shouldHandle = false
	invoke()
	if len(gotVKs) != 2 || gotVKs[1] != 'S' {
		t.Fatalf("gotVKs = %v, want ['F', 'S']", gotVKs)
	}
	if len(handledSet) != 1 {
		t.Fatalf("unhandled key unexpectedly called PutHandled: %v", handledSet)
	}

	// 4. KEY_UP -> must not invoke callback
	mockKind = uint32(edge.COREWEBVIEW2_KEY_EVENT_KIND_KEY_UP)
	mockVK = 'S'
	mockStatus = wv2PhysicalKeyStatus{RepeatCount: 1, ScanCode: 31, WasKeyDown: 1, IsKeyReleased: 1}
	invoke()
	if len(gotVKs) != 2 {
		t.Fatalf("KEY_UP unexpectedly invoked callback: gotVKs = %v", gotVKs)
	}

	// 5. Release both WebView2's COM ref and our local ref -> handler cleanly unpinned and removed from store
	h := (*wv2TwoArgHandler)(unsafe.Pointer(registeredHandler))
	id := h.id
	comRelease(registeredHandler)
	rel()
	if _, stillPresent := wv2HandlerStore.Load(id); stillPresent {
		t.Fatalf("handler id %d still present in wv2HandlerStore after release", id)
	}
	runtime.KeepAlive(&ctrlObj)
	runtime.KeepAlive(&argsObj)
	runtime.KeepAlive(&ctrlVtbl)
	runtime.KeepAlive(&argsVtbl)
}

func TestNoUpstreamAcceleratorKeyCallbackInShell(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(".", name))
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", name, err)
		}
		for idx, line := range strings.Split(string(raw), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			if strings.Contains(trimmed, "AcceleratorKeyCallback") && strings.Contains(trimmed, "=") && !strings.Contains(trimmed, "= nil") {
				t.Errorf("%s:%d assigns non-nil AcceleratorKeyCallback (%q); use wv2AddAcceleratorKeyPressed instead to avoid upstream go-webview2 12-vs-24-byte heap overflow", name, idx+1, trimmed)
			}
		}
	}
}
