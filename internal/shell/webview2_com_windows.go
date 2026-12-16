//go:build windows

package shell

import (
	"bytes"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"ddt-hub/internal/webview2/edge"
	"golang.org/x/sys/windows"

	"ddt-hub/internal/protocol"
)

// Verified Microsoft WebView2 COM interface IDs and vtable slot offsets (matching WebView2.h ABI).
const (
	// IUnknown
	vtblIUnknownQueryInterface = 0
	vtblIUnknownAddRef         = 1
	vtblIUnknownRelease        = 2

	// ICoreWebView2Controller (matching edge/ICoreWebView2Controller.go)
	vtblControllerAddAcceleratorKeyPressed    = 19
	vtblControllerRemoveAcceleratorKeyPressed = 20
	vtblControllerClose                       = 24
	vtblControllerGetCoreWebView2             = 25

	// ICoreWebView2AcceleratorKeyPressedEventArgs (matching WebView2.h ABI)
	vtblAccelKeyArgsGetKeyEventKind      = 3
	vtblAccelKeyArgsGetVirtualKey        = 4
	vtblAccelKeyArgsGetPhysicalKeyStatus = 6
	vtblAccelKeyArgsPutHandled           = 8

	// ICoreWebView2Controller2 (IID {C979903E-D4CA-4228-92EB-47EE3FA96EAB})
	vtblController2PutDefaultBackgroundColor = 27

	// ICoreWebView2 (matching edge/corewebview2.go)
	vtblWebViewNavigate              = 5
	vtblWebViewAddNewWindowRequested = 44

	// ICoreWebView2_2 (IID {9E8F0CF8-E670-4B5E-B2BC-73E061E3184C}, matching edge/ICoreWebView2_2.go)
	vtblWebView2AddWebResourceResponseReceived = 61
	vtblWebView2GetCookieManager               = 66

	// ICoreWebView2NewWindowRequestedEventArgs
	vtblNewWindowArgsGetUri     = 3
	vtblNewWindowArgsPutHandled = 6

	// ICoreWebView2WebResourceRequest (matching edge/ICoreWebView2WebResourceRequest.go)
	vtblWebResourceRequestGetUri     = 3
	vtblWebResourceRequestGetHeaders = 9

	// ICoreWebView2HttpRequestHeaders
	vtblHttpReqHeadersGetHeader = 3

	// ICoreWebView2WebResourceResponseReceivedEventArgs
	vtblRespReceivedArgsGetRequest  = 3
	vtblRespReceivedArgsGetResponse = 4

	// ICoreWebView2WebResourceResponseView
	vtblRespViewGetStatusCode = 4
	vtblRespViewGetContent    = 6

	// ISequentialStream / IStream
	vtblStreamRead = 3

	// ICoreWebView2CookieManager
	vtblCookieMgrCreateCookie      = 3
	vtblCookieMgrGetCookies        = 5
	vtblCookieMgrAddOrUpdateCookie = 6
	vtblCookieMgrDeleteCookies     = 8
	vtblCookieMgrDeleteAllCookies  = 10

	// ICoreWebView2CookieList
	vtblCookieListGetCount        = 3
	vtblCookieListGetValueAtIndex = 4

	// ICoreWebView2Cookie
	vtblCookieGetName       = 3
	vtblCookieGetValue      = 4
	vtblCookieGetDomain     = 6
	vtblCookieGetPath       = 7
	vtblCookiePutIsHttpOnly = 11
	vtblCookiePutIsSecure   = 15
)

var (
	iidICoreWebView2_2          = edge.NewGUID("{9E8F0CF8-E670-4B5E-B2BC-73E061E3184C}")
	iidICoreWebView2Controller2 = edge.NewGUID("{C979903E-D4CA-4228-92EB-47EE3FA96EAB}")
)

// wv2CookieEntry represents a single cookie retrieved from WebView2's ICoreWebView2CookieManager (including HttpOnly).
type wv2CookieEntry struct {
	Name   string
	Value  string
	Domain string
	Path   string
}

func comVtblFn(obj uintptr, slot uintptr) uintptr {
	vtbl := *(*uintptr)(unsafe.Pointer(obj))
	return *(*uintptr)(unsafe.Pointer(vtbl + slot*unsafe.Sizeof(uintptr(0))))
}

func comRelease(obj uintptr) {
	if obj == 0 {
		return
	}
	_, _, _ = syscall.SyscallN(comVtblFn(obj, vtblIUnknownRelease), obj)
}

func comReadCoTaskString(ptr *uint16) string {
	if ptr == nil {
		return ""
	}
	s := windows.UTF16PtrToString(ptr)
	windows.CoTaskMemFree(unsafe.Pointer(ptr))
	return s
}

// Generic reusable COM 2-argument event/completion handler (allocates syscall callbacks only once per process).
type wv2TwoArgVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
	Invoke         uintptr
}

type wv2TwoArgHandler struct {
	vtbl     *wv2TwoArgVtbl
	id       uintptr
	refCount atomic.Int32
}

type wv2HandlerEntry struct {
	handler *wv2TwoArgHandler
	pinner  runtime.Pinner
	fn      func(arg1, arg2 uintptr) uintptr
}

var (
	wv2VtblOnce      sync.Once
	wv2SharedVtbl    wv2TwoArgVtbl
	wv2HandlerNextID atomic.Uintptr
	wv2HandlerStore  sync.Map // id -> *wv2HandlerEntry
)

func initWV2SharedVtbl() {
	wv2VtblOnce.Do(func() {
		wv2SharedVtbl = wv2TwoArgVtbl{
			QueryInterface: syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
				if ppv != 0 {
					*(*uintptr)(unsafe.Pointer(ppv)) = this
				}
				if this != 0 {
					h := (*wv2TwoArgHandler)(unsafe.Pointer(this))
					h.refCount.Add(1)
				}
				return 0 // S_OK
			}),
			AddRef: syscall.NewCallback(func(this uintptr) uintptr {
				if this == 0 {
					return 1
				}
				h := (*wv2TwoArgHandler)(unsafe.Pointer(this))
				return uintptr(h.refCount.Add(1))
			}),
			Release: syscall.NewCallback(func(this uintptr) uintptr {
				if this == 0 {
					return 0
				}
				h := (*wv2TwoArgHandler)(unsafe.Pointer(this))
				rem := h.refCount.Add(-1)
				if rem <= 0 {
					if raw, ok := wv2HandlerStore.LoadAndDelete(h.id); ok {
						entry := raw.(*wv2HandlerEntry)
						entry.pinner.Unpin()
					}
					return 0
				}
				return uintptr(rem)
			}),
			Invoke: syscall.NewCallback(func(this, arg1, arg2 uintptr) uintptr {
				if this == 0 {
					return 0
				}
				h := (*wv2TwoArgHandler)(unsafe.Pointer(this))
				if raw, ok := wv2HandlerStore.Load(h.id); ok {
					entry := raw.(*wv2HandlerEntry)
					if entry.fn != nil {
						return entry.fn(arg1, arg2)
					}
				}
				return 0
			}),
		}
	})
}

func newWV2TwoArgHandler(fn func(arg1, arg2 uintptr) uintptr) (ptr uintptr, release func()) {
	initWV2SharedVtbl()
	id := wv2HandlerNextID.Add(1)
	h := &wv2TwoArgHandler{
		vtbl: &wv2SharedVtbl,
		id:   id,
	}
	h.refCount.Store(1)
	entry := &wv2HandlerEntry{
		handler: h,
		fn:      fn,
	}
	entry.pinner.Pin(h)
	entry.pinner.Pin(&wv2SharedVtbl)
	wv2HandlerStore.Store(id, entry)

	var once sync.Once
	rel := func() {
		once.Do(func() {
			rem := h.refCount.Add(-1)
			if rem <= 0 {
				if raw, ok := wv2HandlerStore.LoadAndDelete(id); ok {
					e := raw.(*wv2HandlerEntry)
					e.pinner.Unpin()
				}
			}
		})
	}
	return uintptr(unsafe.Pointer(h)), rel
}

// wv2PhysicalKeyStatus matches Microsoft WebView2.h COREWEBVIEW2_PHYSICAL_KEY_STATUS (24 bytes).
// Upstream github.com/jchv/go-webview2 declares the four Win32 BOOL fields as 1-byte Go bools
// (12 bytes total -> 16-byte Go noscan heap slot), causing GetPhysicalKeyStatus to overflow 8 bytes
// (WasKeyDown + IsKeyReleased) into the next adjacent 16-byte Go heap noscan object on every keystroke.
type wv2PhysicalKeyStatus struct {
	RepeatCount   uint32
	ScanCode      uint32
	IsExtendedKey int32
	IsMenuKeyDown int32
	WasKeyDown    int32
	IsKeyReleased int32
}

// wv2AddAcceleratorKeyPressed registers a safe, ABI-accurate AcceleratorKeyPressed handler directly on
// ICoreWebView2Controller. Callers MUST leave cr.AcceleratorKeyCallback = nil so go-webview2's buggy
// GetPhysicalKeyStatus wrapper is never invoked.
func wv2AddAcceleratorKeyPressed(ctrl *edge.ICoreWebView2Controller, onKey func(vk uint) bool) (release func()) {
	if ctrl == nil || onKey == nil {
		return func() {}
	}
	obj := uintptr(unsafe.Pointer(ctrl))
	return wv2AddAcceleratorKeyPressedRaw(obj, onKey)
}

func wv2AddAcceleratorKeyPressedRaw(ctrlObj uintptr, onKey func(vk uint) bool) (release func()) {
	if ctrlObj == 0 || onKey == nil {
		return func() {}
	}
	hPtr, rel := newWV2TwoArgHandler(func(_, args uintptr) uintptr {
		if args == 0 {
			return 0
		}
		var eventKind uint32
		hr, _, _ := syscall.SyscallN(comVtblFn(args, vtblAccelKeyArgsGetKeyEventKind), args, uintptr(unsafe.Pointer(&eventKind)))
		if int32(hr) < 0 {
			return 0
		}
		if eventKind == uint32(edge.COREWEBVIEW2_KEY_EVENT_KIND_KEY_DOWN) ||
			eventKind == uint32(edge.COREWEBVIEW2_KEY_EVENT_KIND_SYSTEM_KEY_DOWN) {
			var vk uint32
			hrVK, _, _ := syscall.SyscallN(comVtblFn(args, vtblAccelKeyArgsGetVirtualKey), args, uintptr(unsafe.Pointer(&vk)))
			if int32(hrVK) < 0 {
				return 0
			}
			var status wv2PhysicalKeyStatus
			hrSt, _, _ := syscall.SyscallN(comVtblFn(args, vtblAccelKeyArgsGetPhysicalKeyStatus), args, uintptr(unsafe.Pointer(&status)))
			if int32(hrSt) < 0 {
				return 0
			}
			if status.WasKeyDown == 0 && onKey(uint(vk)) {
				_, _, _ = syscall.SyscallN(comVtblFn(args, vtblAccelKeyArgsPutHandled), args, 1)
			}
		}
		return 0
	})
	var token int64
	hr, _, _ := syscall.SyscallN(
		comVtblFn(ctrlObj, vtblControllerAddAcceleratorKeyPressed),
		ctrlObj,
		hPtr,
		uintptr(unsafe.Pointer(&token)),
	)
	if int32(hr) < 0 {
		rel()
		return func() {}
	}
	return rel
}

// wv2CloseController calls ICoreWebView2Controller::Close so WebView2 terminates its renderer
// and releases all file locks on the isolated channel profile directory.
func wv2CloseController(ctrl *edge.ICoreWebView2Controller) {
	if ctrl == nil {
		return
	}
	obj := uintptr(unsafe.Pointer(ctrl))
	_, _, _ = syscall.SyscallN(comVtblFn(obj, vtblControllerClose), obj)
}

// wv2SetDefaultBackgroundColor sets ICoreWebView2Controller2::DefaultBackgroundColor to an
// opaque theme-matched RGB color so cold opens, mode transitions, and resizes never flash white.
func wv2SetDefaultBackgroundColor(ctrl *edge.ICoreWebView2Controller, r, g, b uint8) {
	wv2SetDefaultBackgroundColorRGBA(ctrl, 255, r, g, b)
}

// wv2SetDefaultBackgroundColorRGBA sets ICoreWebView2Controller2::DefaultBackgroundColor with
// explicit alpha (pass a=0 over a DWM-extended glass WS_POPUP for true per-pixel transparency).
func wv2SetDefaultBackgroundColorRGBA(ctrl *edge.ICoreWebView2Controller, a, r, g, b uint8) {
	if ctrl == nil || iidICoreWebView2Controller2 == nil {
		return
	}
	obj := uintptr(unsafe.Pointer(ctrl))
	var ctrl2 uintptr
	hr, _, _ := syscall.SyscallN(
		comVtblFn(obj, vtblIUnknownQueryInterface),
		obj,
		uintptr(unsafe.Pointer(iidICoreWebView2Controller2)),
		uintptr(unsafe.Pointer(&ctrl2)),
	)
	if int32(hr) < 0 || ctrl2 == 0 {
		return
	}
	defer comRelease(ctrl2)
	c := edge.COREWEBVIEW2_COLOR{A: a, R: r, G: g, B: b}
	col := *(*uint32)(unsafe.Pointer(&c))
	_, _, _ = syscall.SyscallN(comVtblFn(ctrl2, vtblController2PutDefaultBackgroundColor), ctrl2, uintptr(col))
}

// wv2GetCoreWebView2 extracts an AddRef'd ICoreWebView2* from ICoreWebView2Controller.
// Caller must comRelease the returned pointer.
func wv2GetCoreWebView2(ctrl *edge.ICoreWebView2Controller) uintptr {
	if ctrl == nil {
		return 0
	}
	obj := uintptr(unsafe.Pointer(ctrl))
	var wv uintptr
	hr, _, _ := syscall.SyscallN(comVtblFn(obj, vtblControllerGetCoreWebView2), obj, uintptr(unsafe.Pointer(&wv)))
	if int32(hr) < 0 {
		return 0
	}
	return wv
}

// wv2QueryWebView2_2 queries ICoreWebView2_2* from ICoreWebView2*.
// Caller must comRelease the returned pointer.
func wv2QueryWebView2_2(wv uintptr) uintptr {
	if wv == 0 || iidICoreWebView2_2 == nil {
		return 0
	}
	var wv2 uintptr
	hr, _, _ := syscall.SyscallN(
		comVtblFn(wv, vtblIUnknownQueryInterface),
		wv,
		uintptr(unsafe.Pointer(iidICoreWebView2_2)),
		uintptr(unsafe.Pointer(&wv2)),
	)
	if int32(hr) < 0 {
		return 0
	}
	return wv2
}

// wv2Navigate navigates an ICoreWebView2* directly.
func wv2Navigate(wv uintptr, targetURL string) {
	if wv == 0 || targetURL == "" {
		return
	}
	u16, err := windows.UTF16PtrFromString(targetURL)
	if err != nil {
		return
	}
	_, _, _ = syscall.SyscallN(comVtblFn(wv, vtblWebViewNavigate), wv, uintptr(unsafe.Pointer(u16)))
}

// wv2ReadRequestHeader extracts a single HTTP request header (e.g. "Cookie" or "Referer") from ICoreWebView2WebResourceRequest.
func wv2ReadRequestHeader(reqObj uintptr, name string) string {
	if reqObj == 0 || name == "" {
		return ""
	}
	var hdrs uintptr
	hr, _, _ := syscall.SyscallN(comVtblFn(reqObj, vtblWebResourceRequestGetHeaders), reqObj, uintptr(unsafe.Pointer(&hdrs)))
	if int32(hr) < 0 || hdrs == 0 {
		return ""
	}
	defer comRelease(hdrs)

	n16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return ""
	}
	var valPtr *uint16
	hr, _, _ = syscall.SyscallN(comVtblFn(hdrs, vtblHttpReqHeadersGetHeader), hdrs, uintptr(unsafe.Pointer(n16)), uintptr(unsafe.Pointer(&valPtr)))
	if int32(hr) < 0 || valPtr == nil {
		return ""
	}
	return comReadCoTaskString(valPtr)
}

func wv2ReadRequestURI(reqObj uintptr) string {
	if reqObj == 0 {
		return ""
	}
	var uriPtr *uint16
	hr, _, _ := syscall.SyscallN(comVtblFn(reqObj, vtblWebResourceRequestGetUri), reqObj, uintptr(unsafe.Pointer(&uriPtr)))
	if int32(hr) < 0 || uriPtr == nil {
		return ""
	}
	return comReadCoTaskString(uriPtr)
}

// wv2AddNewWindowRequested registers a handler that cancels external popups and passes the target URI to onPopup.
func wv2AddNewWindowRequested(wv uintptr, onPopup func(uri string)) (release func()) {
	if wv == 0 {
		return func() {}
	}
	hPtr, rel := newWV2TwoArgHandler(func(_, args uintptr) uintptr {
		if args == 0 {
			return 0
		}
		var uriPtr *uint16
		hr, _, _ := syscall.SyscallN(comVtblFn(args, vtblNewWindowArgsGetUri), args, uintptr(unsafe.Pointer(&uriPtr)))
		uri := ""
		if int32(hr) >= 0 && uriPtr != nil {
			uri = comReadCoTaskString(uriPtr)
		}
		// Always block external browser popups; keep navigation inside our controlled WebView2.
		_, _, _ = syscall.SyscallN(comVtblFn(args, vtblNewWindowArgsPutHandled), args, 1)
		if onPopup != nil && uri != "" {
			onPopup(uri)
		}
		return 0
	})
	var token int64
	hr, _, _ := syscall.SyscallN(comVtblFn(wv, vtblWebViewAddNewWindowRequested), wv, hPtr, uintptr(unsafe.Pointer(&token)))
	if int32(hr) < 0 {
		rel()
		return func() {}
	}
	return rel
}

// wv2AddWebResourceResponseReceived inspects committed HTTP responses (including Default.aspx HTML)
// without re-fetching one-time auth URLs.
func wv2AddWebResourceResponseReceived(wv2 uintptr, onResponse func(uri string, status int, cookieHdr, refererHdr string, respView uintptr)) (release func()) {
	if wv2 == 0 {
		return func() {}
	}
	hPtr, rel := newWV2TwoArgHandler(func(_, args uintptr) uintptr {
		if args == 0 || onResponse == nil {
			return 0
		}
		var reqObj uintptr
		hr, _, _ := syscall.SyscallN(comVtblFn(args, vtblRespReceivedArgsGetRequest), args, uintptr(unsafe.Pointer(&reqObj)))
		if int32(hr) < 0 || reqObj == 0 {
			return 0
		}
		defer comRelease(reqObj)

		uri := wv2ReadRequestURI(reqObj)
		if uri == "" {
			return 0
		}
		var respView uintptr
		hr, _, _ = syscall.SyscallN(comVtblFn(args, vtblRespReceivedArgsGetResponse), args, uintptr(unsafe.Pointer(&respView)))
		if int32(hr) < 0 || respView == 0 {
			return 0
		}
		defer comRelease(respView)

		var status int32
		_, _, _ = syscall.SyscallN(comVtblFn(respView, vtblRespViewGetStatusCode), respView, uintptr(unsafe.Pointer(&status)))
		ck := wv2ReadRequestHeader(reqObj, "Cookie")
		ref := wv2ReadRequestHeader(reqObj, "Referer")
		onResponse(uri, int(status), ck, ref, respView)
		return 0
	})
	var token int64
	hr, _, _ := syscall.SyscallN(comVtblFn(wv2, vtblWebView2AddWebResourceResponseReceived), wv2, hPtr, uintptr(unsafe.Pointer(&token)))
	if int32(hr) < 0 {
		rel()
		return func() {}
	}
	return rel
}

// wv2ReadResponseContentAsync reads up to maxBytes of the committed response body from ICoreWebView2WebResourceResponseView.
func wv2ReadResponseContentAsync(respView uintptr, maxBytes int, done func(body []byte)) {
	if respView == 0 || done == nil {
		return
	}
	if maxBytes <= 0 {
		maxBytes = 512 * 1024
	}
	var rel func()
	var hPtr uintptr
	hPtr, rel = newWV2TwoArgHandler(func(errCode, stream uintptr) uintptr {
		time.AfterFunc(2*time.Second, rel)
		if int32(errCode) < 0 || stream == 0 {
			return 0
		}
		data := readCOMStream(stream, maxBytes)
		if len(data) > 0 {
			done(data)
		}
		return 0
	})
	hr, _, _ := syscall.SyscallN(comVtblFn(respView, vtblRespViewGetContent), respView, hPtr)
	if int32(hr) < 0 {
		rel()
	}
}

func readCOMStream(stream uintptr, maxBytes int) []byte {
	if stream == 0 || maxBytes <= 0 {
		return nil
	}
	var out bytes.Buffer
	buf := make([]byte, 8192)
	for out.Len() < maxBytes {
		toRead := len(buf)
		if rem := maxBytes - out.Len(); rem < toRead {
			toRead = rem
		}
		var nRead uint32
		hr, _, _ := syscall.SyscallN(
			comVtblFn(stream, vtblStreamRead),
			stream,
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(toRead),
			uintptr(unsafe.Pointer(&nRead)),
		)
		if int32(hr) < 0 || nRead == 0 {
			break
		}
		out.Write(buf[:nRead])
		if nRead < uint32(toRead) {
			break
		}
	}
	return out.Bytes()
}

// wv2GetAllCookiesAsync queries ICoreWebView2CookieManager::GetCookies("") to capture all cookies
// (including HttpOnly & Secure cookies) from this WebView2's isolated profile.
func wv2GetAllCookiesAsync(wv2 uintptr, done func(cookies []wv2CookieEntry, ok bool)) {
	if wv2 == 0 {
		if done != nil {
			done(nil, false)
		}
		return
	}
	var mgr uintptr
	hr, _, _ := syscall.SyscallN(comVtblFn(wv2, vtblWebView2GetCookieManager), wv2, uintptr(unsafe.Pointer(&mgr)))
	if int32(hr) < 0 || mgr == 0 {
		if done != nil {
			done(nil, false)
		}
		return
	}
	defer comRelease(mgr)

	emptyURI, _ := windows.UTF16PtrFromString("")
	var rel func()
	var hPtr uintptr
	hPtr, rel = newWV2TwoArgHandler(func(errCode, list uintptr) uintptr {
		time.AfterFunc(2*time.Second, rel)
		if int32(errCode) < 0 || list == 0 {
			if done != nil {
				done(nil, false)
			}
			return 0
		}
		var count uint32
		_, _, _ = syscall.SyscallN(comVtblFn(list, vtblCookieListGetCount), list, uintptr(unsafe.Pointer(&count)))
		entries := make([]wv2CookieEntry, 0, count)
		for i := uint32(0); i < count; i++ {
			var ck uintptr
			hr2, _, _ := syscall.SyscallN(comVtblFn(list, vtblCookieListGetValueAtIndex), list, uintptr(i), uintptr(unsafe.Pointer(&ck)))
			if int32(hr2) < 0 || ck == 0 {
				continue
			}
			var nameP, valP, domP, pathP *uint16
			_, _, _ = syscall.SyscallN(comVtblFn(ck, vtblCookieGetName), ck, uintptr(unsafe.Pointer(&nameP)))
			_, _, _ = syscall.SyscallN(comVtblFn(ck, vtblCookieGetValue), ck, uintptr(unsafe.Pointer(&valP)))
			_, _, _ = syscall.SyscallN(comVtblFn(ck, vtblCookieGetDomain), ck, uintptr(unsafe.Pointer(&domP)))
			_, _, _ = syscall.SyscallN(comVtblFn(ck, vtblCookieGetPath), ck, uintptr(unsafe.Pointer(&pathP)))
			comRelease(ck)

			name := comReadCoTaskString(nameP)
			val := comReadCoTaskString(valP)
			dom := comReadCoTaskString(domP)
			pth := comReadCoTaskString(pathP)
			if name != "" {
				entries = append(entries, wv2CookieEntry{
					Name:   name,
					Value:  val,
					Domain: dom,
					Path:   pth,
				})
			}
		}
		if done != nil {
			done(entries, true)
		}
		return 0
	})

	hr, _, _ = syscall.SyscallN(comVtblFn(mgr, vtblCookieMgrGetCookies), mgr, uintptr(unsafe.Pointer(emptyURI)), hPtr)
	if int32(hr) < 0 {
		rel()
		if done != nil {
			done(nil, false)
		}
	}
}

// wv2DeleteAllCookies clears all cookies via ICoreWebView2CookieManager::DeleteAllCookies (best-effort).
func wv2DeleteAllCookies(wv2 uintptr) {
	if wv2 == 0 {
		return
	}
	var mgr uintptr
	hr, _, _ := syscall.SyscallN(comVtblFn(wv2, vtblWebView2GetCookieManager), wv2, uintptr(unsafe.Pointer(&mgr)))
	if int32(hr) < 0 || mgr == 0 {
		return
	}
	defer comRelease(mgr)
	_, _, _ = syscall.SyscallN(comVtblFn(mgr, vtblCookieMgrDeleteAllCookies), mgr)
}

// wv2SetCookies synchronously injects structured SessionCookies into this WebView2's isolated
// ICoreWebView2CookieManager before navigation, preserving real HttpOnly/Secure flags and clearing
// any stale cookies with the same name on deleteURI to avoid .wan.com vs www.wan.com shadowing.
// Note: put_Expires is intentionally not called (its double arg uses XMM1 on x64 ABI), so injected
// cookies cleanly act as session cookies for the lifetime of the WebView2 instance.
func wv2SetCookies(wv2 uintptr, deleteURI string, cookies []protocol.SessionCookie) int {
	if wv2 == 0 || len(cookies) == 0 {
		return 0
	}
	var mgr uintptr
	hr, _, _ := syscall.SyscallN(comVtblFn(wv2, vtblWebView2GetCookieManager), wv2, uintptr(unsafe.Pointer(&mgr)))
	if int32(hr) < 0 || mgr == 0 {
		return 0
	}
	defer comRelease(mgr)

	var delURIPtr *uint16
	if strings.TrimSpace(deleteURI) != "" {
		delURIPtr, _ = windows.UTF16PtrFromString(strings.TrimSpace(deleteURI))
	}
	cleared := make(map[string]bool, len(cookies))
	written := 0
	for _, ck := range cookies {
		name := strings.TrimSpace(ck.Name)
		val := ck.Value
		dom := strings.TrimSpace(ck.Domain)
		pth := strings.TrimSpace(ck.Path)
		if name == "" || val == "" || dom == "" {
			continue
		}
		if pth == "" {
			pth = "/"
		}
		namePtr, err1 := windows.UTF16PtrFromString(name)
		valPtr, err2 := windows.UTF16PtrFromString(val)
		domPtr, err3 := windows.UTF16PtrFromString(dom)
		pathPtr, err4 := windows.UTF16PtrFromString(pth)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			continue
		}
		if delURIPtr != nil && !cleared[name] {
			cleared[name] = true
			_, _, _ = syscall.SyscallN(
				comVtblFn(mgr, vtblCookieMgrDeleteCookies),
				mgr,
				uintptr(unsafe.Pointer(namePtr)),
				uintptr(unsafe.Pointer(delURIPtr)),
			)
		}
		var cookieObj uintptr
		hr2, _, _ := syscall.SyscallN(
			comVtblFn(mgr, vtblCookieMgrCreateCookie),
			mgr,
			uintptr(unsafe.Pointer(namePtr)),
			uintptr(unsafe.Pointer(valPtr)),
			uintptr(unsafe.Pointer(domPtr)),
			uintptr(unsafe.Pointer(pathPtr)),
			uintptr(unsafe.Pointer(&cookieObj)),
		)
		if int32(hr2) < 0 || cookieObj == 0 {
			continue
		}
		httpOnlyFlag := uintptr(0)
		if ck.HttpOnly {
			httpOnlyFlag = 1
		}
		secureFlag := uintptr(0)
		if ck.Secure {
			secureFlag = 1
		}
		_, _, _ = syscall.SyscallN(comVtblFn(cookieObj, vtblCookiePutIsHttpOnly), cookieObj, httpOnlyFlag)
		_, _, _ = syscall.SyscallN(comVtblFn(cookieObj, vtblCookiePutIsSecure), cookieObj, secureFlag)
		hrAdd, _, _ := syscall.SyscallN(comVtblFn(mgr, vtblCookieMgrAddOrUpdateCookie), mgr, cookieObj)
		comRelease(cookieObj)
		if int32(hrAdd) >= 0 {
			written++
		}
	}
	return written
}

// wv2InjectUIAuthCookie writes the per-launch HttpOnly workbench auth cookie into WebView2's
// CookieManager before navigating to the local shell UI origin.
func wv2InjectUIAuthCookie(ctrl *edge.ICoreWebView2Controller, targetURL, token string) bool {
	if ctrl == nil || strings.TrimSpace(targetURL) == "" || strings.TrimSpace(token) == "" {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	wv := wv2GetCoreWebView2(ctrl)
	if wv == 0 {
		return false
	}
	defer comRelease(wv)
	wv2 := wv2QueryWebView2_2(wv)
	if wv2 == 0 {
		return false
	}
	defer comRelease(wv2)
	// The workbench and docked power table share a profile. A pending
	// DeleteCookies from either view can erase the other view's fresh cookie.
	// AddOrUpdateCookie already replaces this exact name/domain/path.
	written := wv2SetCookies(wv2, "", []protocol.SessionCookie{
		{
			Name:     uiAuthCookieName,
			Value:    token,
			Domain:   u.Hostname(),
			Path:     "/",
			HttpOnly: true,
		},
	})
	return written > 0
}

// buildCookieMapFromEntries constructs a URL/domain -> "k1=v1; k2=v2" map matching the target game launch URLs
// and their parent/sibling domains for WinINet synchronization and ClassicBridge upstream requests.
func buildCookieMapFromEntries(entries []wv2CookieEntry, targetURLs []string, fallbackHeaders map[string]string) map[string]string {
	out := make(map[string]string)

	// Collect unique normalized target URLs + their origins (both http and https schemes for WinINet & bridge).
	seenURLs := make(map[string]bool)
	expandedTargets := make([]string, 0, len(targetURLs)*3)
	relevantHosts := make(map[string]bool)

	addTarget := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" || seenURLs[raw] {
			return
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return
		}
		seenURLs[raw] = true
		expandedTargets = append(expandedTargets, raw)
		host := strings.ToLower(u.Hostname())
		relevantHosts[host] = true

		for _, scheme := range []string{u.Scheme, "https", "http"} {
			orig := scheme + "://" + u.Host + "/"
			if !seenURLs[orig] {
				seenURLs[orig] = true
				expandedTargets = append(expandedTargets, orig)
			}
		}
	}
	for _, raw := range targetURLs {
		addTarget(raw)
	}

	// Build per-target-URL Cookie header from CookieManager entries + fallback request headers.
	for _, raw := range expandedTargets {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		host := strings.ToLower(u.Hostname())
		reqPath := u.Path
		if reqPath == "" {
			reqPath = "/"
		}
		seenNames := make(map[string]bool)
		var pairs []string
		for _, ck := range entries {
			if !cookieDomainMatches(host, ck.Domain) || !cookiePathMatches(reqPath, ck.Path) {
				continue
			}
			if seenNames[ck.Name] {
				continue
			}
			seenNames[ck.Name] = true
			pairs = append(pairs, ck.Name+"="+ck.Value)
		}
		for fbHost, fbHdr := range fallbackHeaders {
			fbHost = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(fbHost), "."))
			if fbHost == "" || (host != fbHost && !strings.HasSuffix(host, "."+fbHost)) {
				continue
			}
			for _, seg := range strings.Split(fbHdr, ";") {
				seg = strings.TrimSpace(seg)
				eq := strings.IndexByte(seg, '=')
				if eq <= 0 {
					continue
				}
				n := strings.TrimSpace(seg[:eq])
				if n == "" || seenNames[n] {
					continue
				}
				seenNames[n] = true
				pairs = append(pairs, seg)
			}
		}
		if len(pairs) > 0 {
			out[raw] = strings.Join(pairs, "; ")
		}
	}

	// Also index domain-scoped cookies matching any relevant game/channel host so ClassicBridge
	// can forward cookies to sibling subdomains referenced in config.xml (e.g. quest*.qqopenapp.com).
	domainBuckets := make(map[string][]string)
	domainSeen := make(map[string]map[string]bool)
	for _, ck := range entries {
		dom := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ck.Domain), "."))
		if dom == "" {
			continue
		}
		matched := false
		for h := range relevantHosts {
			if cookieDomainMatches(h, ck.Domain) || strings.HasSuffix(dom, "."+h) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if domainSeen[dom] == nil {
			domainSeen[dom] = make(map[string]bool)
		}
		if domainSeen[dom][ck.Name] {
			continue
		}
		domainSeen[dom][ck.Name] = true
		domainBuckets[dom] = append(domainBuckets[dom], ck.Name+"="+ck.Value)
	}
	for dom, pairs := range domainBuckets {
		if len(pairs) > 0 && out[dom] == "" {
			out[dom] = strings.Join(pairs, "; ")
		}
	}

	return out
}

func cookieDomainMatches(reqHost, cookieDomain string) bool {
	reqHost = strings.ToLower(strings.TrimSpace(reqHost))
	dom := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(cookieDomain), "."))
	if reqHost == "" || dom == "" {
		return false
	}
	return reqHost == dom || strings.HasSuffix(reqHost, "."+dom)
}

func cookiePathMatches(reqPath, cookiePath string) bool {
	if cookiePath == "" || cookiePath == "/" {
		return true
	}
	if reqPath == "" {
		reqPath = "/"
	}
	if !strings.HasPrefix(reqPath, cookiePath) {
		return false
	}
	if len(reqPath) == len(cookiePath) || strings.HasSuffix(cookiePath, "/") {
		return true
	}
	return reqPath[len(cookiePath)] == '/'
}
