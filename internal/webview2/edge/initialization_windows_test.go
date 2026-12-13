//go:build windows

package edge

import (
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"ddt-hub/internal/webview2/internal/w32"
)

func TestWebViewFailureCallbacks(t *testing.T) {
	for _, tc := range []struct {
		stage    string
		code     string
		complete func(*Chromium)
	}{
		{"ControllerCompleted", "80070005", func(e *Chromium) {
			_ICoreWebView2CreateCoreWebView2ControllerCompletedHandlerInvoke(e.controllerCompleted, 0x80070005, nil)
		}},
		{"ControllerCompleted", "00000000", func(e *Chromium) {
			e.CreateCoreWebView2ControllerCompleted(0, nil)
		}},
		{"ControllerCompleted", "80004005", func(e *Chromium) {
			e.CreateCoreWebView2ControllerCompleted(0x80004005, &ICoreWebView2Controller{vtbl: &_ICoreWebView2ControllerVtbl{}})
		}},
		{"EnvironmentCompleted", "8007139F", func(e *Chromium) {
			e.EnvironmentCompleted(0x8007139f, nil)
		}},
		{"EnvironmentCompleted", "00000000", func(e *Chromium) {
			e.EnvironmentCompleted(0, nil)
		}},
		{"CreateController", "80070057", func(e *Chromium) {
			v := &iCoreWebView2EnvironmentVtbl{}
			v.AddRef = NewComProc(func(uintptr) uintptr { return 2 })
			v.CreateCoreWebView2Controller = NewComProc(func(uintptr, uintptr, uintptr) uintptr { return 0x80070057 })
			e.EnvironmentCompleted(0, &ICoreWebView2Environment{vtbl: v})
		}},
		{"GetCoreWebView2", "00000000", func(e *Chromium) {
			v := &_ICoreWebView2ControllerVtbl{}
			v.GetCoreWebView2 = NewComProc(func(uintptr, uintptr) uintptr { return 0 })
			v.Close = NewComProc(func(uintptr) uintptr { return 0 })
			e.CreateCoreWebView2ControllerCompleted(0, &ICoreWebView2Controller{vtbl: v})
		}},
	} {
		t.Run(tc.stage+tc.code, func(t *testing.T) {
			e := NewChromium()
			tc.complete(e)
			if e.inited == 0 || e.controller != nil || e.webview != nil {
				t.Fatal("callback did not finish cleanly")
			}
			err := e.waitForInit(time.Second)
			if err == nil || !strings.Contains(err.Error(), tc.stage+" failed (HRESULT=0x"+tc.code+")") {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}

func TestWebViewTimeoutAndLateCallback(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	e := NewChromium()
	if err := e.waitForInit(25 * time.Millisecond); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout: %v", err)
	}
	e.EnvironmentCompleted(0, nil)
	if _, ok := abandonedEmbeds.Load(e); ok || e.environment != nil {
		t.Fatal("late callback still live")
	}
}

func TestWebViewQuitIsPropagated(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	e := NewChromium()
	w32.User32PostQuitMessage.Call(11)
	if err := e.waitForInit(time.Second); !errors.Is(err, ErrQuit) {
		t.Fatalf("quit: %v", err)
	}
	e.CreateCoreWebView2ControllerCompleted(0, nil)
	// The outer pump must still receive WM_QUIT.
	next := NewChromium()
	if err := next.waitForInit(time.Second); !errors.Is(err, ErrQuit) {
		t.Fatalf("lost quit: %v", err)
	}
	next.EnvironmentCompleted(0, nil)
	var msg w32.Msg
	if r, _, _ := w32.User32GetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); r != 0 || msg.WParam != 11 {
		t.Fatal("lost quit code")
	}
}
