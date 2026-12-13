//go:build windows

package shell

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"ddt-hub/internal/webview2/edge"
	"github.com/jchv/go-webview2/webviewloader"
)

// Only the workbench and its auxiliary windows share this profile. Account
// browsers and payment windows always keep their own explicitly selected paths.
func (w *Window) shellWebViewDir() string {
	if w.webViewDir != "" {
		return w.webViewDir
	}
	return filepath.Join(filepath.Dir(w.mgr.Store().Path()), "webview2")
}

func (w *Window) startMainWebView(hwnd uintptr) (*edge.Chromium, error) {
	primary := w.shellWebViewDir()
	if w.startup.Safe {
		primary += "-safe"
		disableWorkbenchGPU()
	}
	return openWorkbench(primary, func(cr *edge.Chromium) error {
		if w.startup.Ready != nil {
			cr.MessageCallback = func(msg string) {
				if msg == "ddthub:workbench-ready" && !w.closingMain {
					w.startup.Ready()
				}
			}
		}
		if w.closingMain {
			return edge.ErrQuit
		}
		if err := os.MkdirAll(cr.DataPath, 0700); err != nil {
			return fmt.Errorf("WebView2 profile: %w", errors.Unwrap(err))
		}
		err := cr.EmbedWithError(hwnd)
		if w.closingMain {
			return edge.ErrQuit
		}
		if err == nil {
			w.webViewDir = cr.DataPath
		}
		return err
	})
}

func disableWorkbenchGPU() {
	const key = "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS"
	args := os.Getenv(key)
	if !strings.Contains(args, "--disable-gpu") {
		_ = os.Setenv(key, strings.TrimSpace(args+" --disable-gpu"))
	}
}

// Never rename or erase an existing profile. A different directory also
// avoids rejoining a browser whose environment options are incompatible.
func openWorkbench(primary string, embed func(*edge.Chromium) error) (*edge.Chromium, error) {
	var lastErr error
	for i, suffix := range []string{"", "-recovery", "-software"} {
		if suffix == "-software" {
			// Last resort only. Keep the same arguments for auxiliary views
			// sharing this browser in the current process.
			disableWorkbenchGPU()
		}
		cr := edge.NewChromium()
		cr.DataPath = primary + suffix
		cr.SetPermission(edge.CoreWebView2PermissionKindClipboardRead, edge.CoreWebView2PermissionStateAllow)
		// Use only our ABI-safe accelerator handler, installed after Embed.
		err := embed(cr)
		if err == nil {
			if i > 0 {
				log.Printf("[webview2] recovered workbench attempt=%d", i+1)
			}
			return cr, nil
		}
		if errors.Is(err, edge.ErrQuit) {
			return nil, edge.ErrQuit
		}
		ver, _ := webviewloader.GetInstalledVersion()
		log.Printf("[webview2] workbench attempt=%d runtime=%s error=%v", i+1, ver, err)
		lastErr = err
	}
	return nil, lastErr
}
