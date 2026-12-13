//go:build windows

package shell

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"ddt-hub/internal/webview2/edge"
)

func TestWorkbenchRecovery(t *testing.T) {
	const key = "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS"
	for _, tc := range []struct {
		name              string
		succeed, attempts int
		quit              bool
	}{
		{"normal", 1, 1, false}, {"isolated", 2, 2, false}, {"software", 3, 3, false},
		{"bounded", 0, 3, false}, {"shutdown", 0, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(key, "--disable-background-networking")
			var tried []*edge.Chromium
			failure := errors.New("controller unavailable")
			view, err := openWorkbench("profile", func(cr *edge.Chromium) error {
				if len(tried) >= 3 {
					t.Fatal("unbounded retry")
				}
				want := []string{"profile", "profile-recovery", "profile-software"}[len(tried)]
				if cr.DataPath != want {
					t.Fatalf("profile %s, want %s", cr.DataPath, want)
				}
				for _, old := range tried {
					if old == cr {
						t.Fatal("reused failed controller")
					}
				}
				tried = append(tried, cr)
				if tc.quit {
					return edge.ErrQuit
				}
				if len(tried) == tc.succeed {
					return nil
				}
				return failure
			})
			if len(tried) != tc.attempts {
				t.Fatalf("attempts %d", len(tried))
			}
			if tc.succeed != 0 {
				if err != nil || view != tried[tc.succeed-1] {
					t.Fatalf("result: %v %v", view, err)
				}
			} else if view != nil || (tc.quit && err != edge.ErrQuit) || (!tc.quit && err != failure) {
				t.Fatalf("failure: %v", err)
			}
			if args := os.Getenv(key); !strings.HasPrefix(args, "--disable-background-networking") || strings.Contains(args, "--disable-gpu") != (tc.attempts == 3) {
				t.Fatalf("args: %s", args)
			}
		})
	}
}

// Optional Windows integration check. Use a hidden native window, an isolated
// data directory and a real renderer. A file blocks the primary profile.
func TestWorkbenchNativeRecovery(t *testing.T) {
	if os.Getenv("DDTHUB_TEST_WEBVIEW2") != "1" {
		t.Skip("requires installed WebView2")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	procOleInitialize.Call(0)
	defer procOleUninitialize.Call()
	cls, _ := syscall.UTF16PtrFromString("STATIC")
	hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), 0, 0, 0, 0, 480, 320, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer procDestroyWindow.Call(hwnd)
	root, err := os.MkdirTemp("", "ddthub-wv2-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for i := 0; i < 50; i++ {
			if os.RemoveAll(root) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Errorf("profile still busy: %s", root)
	}()
	primary := filepath.Join(root, "webview2")
	if err := os.WriteFile(primary, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	w := Window{webViewDir: primary}
	cr, err := w.startMainWebView(hwnd)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.KeepAlive(cr)
	defer wv2CloseController(cr.GetController())
	if cr.DataPath != primary+"-recovery" || w.shellWebViewDir() != cr.DataPath {
		t.Fatal("recovery not shared by workbench")
	}
	if original, _ := os.ReadFile(primary); string(original) != "keep" {
		t.Fatal("modified old profile")
	}
	got := ""
	cr.MessageCallback = func(text string) { got = text }
	cr.NavigateToString(`<script>window.chrome.webview.postMessage("ready")</script>`)
	timer := time.AfterFunc(10*time.Second, func() { procPostMessageW.Call(hwnd, wmApp+455, 0, 0) })
	defer timer.Stop()
	for got == "" {
		var m msg
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 || m.Message == wmApp+455 {
			t.Fatal("no WebView2 JS message")
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
	if got != "ready" {
		t.Fatal(got)
	}
}
