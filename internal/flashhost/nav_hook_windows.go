//go:build windows

package flashhost

import (
	"errors"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// In-process URL navigation interception for Flash64_19_0_0_162.ocx:
// When AS3 invokes navigateToURL(req, "_blank") inside a Reg-Free ActiveX container without
// IServiceProvider / IWebBrowser2, Flash 19 falls back to urlmon.dll!HlinkSimpleNavigateToMoniker.
// Patching ONLY that PE64 IAT slot leaves Flash's COM site contract, security sandbox, and
// ExternalInterface dispatch untouched while reliably surfacing http/https navigations to Go.

var (
	modUrlmon                        = syscall.NewLazyDLL("urlmon.dll")
	procHlinkSimpleNavigateToMoniker = modUrlmon.NewProc("HlinkSimpleNavigateToMoniker")
	procCoTaskMemFree                = modOle32.NewProc("CoTaskMemFree")
	procCreateBindCtx                = modOle32.NewProc("CreateBindCtx")

	navHookInstallOnce               sync.Once
	origHlinkSimpleNavigateToMoniker uintptr
	cbHlinkSimpleNavigateToMoniker   uintptr

	navOverrideMu sync.RWMutex
	navOverrideFn func(rawURL, target string) bool
)

func readWideCString(ptr uintptr, maxChars int) string {
	if ptr == 0 || maxChars <= 0 {
		return ""
	}
	u16 := unsafe.Slice((*uint16)(nativePtr(ptr)), maxChars)
	for i, ch := range u16 {
		if ch == 0 {
			return syscall.UTF16ToString(u16[:i])
		}
	}
	return syscall.UTF16ToString(u16)
}

func extractMonikerDisplayName(pmkTarget, pbc uintptr) string {
	if pmkTarget == 0 {
		return ""
	}
	tryGet := func(bindCtx uintptr) string {
		var pwz uintptr
		// IMoniker::GetDisplayName is vtable slot 20 (offset 0xA0 on x64).
		hr := comCall(pmkTarget, 20, bindCtx, 0, uintptr(unsafe.Pointer(&pwz)))
		if !hrSucceeded(hr) || pwz == 0 {
			return ""
		}
		defer procCoTaskMemFree.Call(pwz)
		return strings.TrimSpace(readWideCString(pwz, 4096))
	}

	if s := tryGet(pbc); s != "" {
		return s
	}
	if pbc == 0 {
		var localBC uintptr
		hr, _, _ := procCreateBindCtx.Call(0, uintptr(unsafe.Pointer(&localBC)))
		if hrSucceeded(hr) && localBC != 0 {
			defer comRelease(localBC)
			return tryGet(localBC)
		}
	}
	return ""
}

func isInterceptableNavURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
}

func combineNavURLAndLocation(baseURL, location string) string {
	baseURL = strings.TrimSpace(baseURL)
	location = strings.TrimSpace(location)
	if baseURL == "" || location == "" || strings.Contains(baseURL, "#") {
		return baseURL
	}
	location = strings.TrimPrefix(location, "#")
	if location == "" {
		return baseURL
	}
	return baseURL + "#" + location
}

func dispatchInterceptedNavURL(rawURL, target string) bool {
	navOverrideMu.RLock()
	ovr := navOverrideFn
	navOverrideMu.RUnlock()
	if ovr != nil {
		return ovr(rawURL, target)
	}

	dispatched := false
	gHosts.Range(func(_, v any) bool {
		h, _ := v.(*Host)
		if h == nil || h.onEvent == nil {
			return true
		}
		dispatched = true
		ev := Event{
			Type: EventNavigateURL,
			Arg1: rawURL,
			Arg2: target,
		}
		go h.onEvent(h, ev)
		return true
	})
	return dispatched
}

func hookedHlinkSimpleNavigateToMoniker(
	pmkTarget, szLocation, szTargetFrameName, pUnk, pbc, pbsc, grfHLNF, dwReserved uintptr,
) uintptr {
	rawURL := combineNavURLAndLocation(
		extractMonikerDisplayName(pmkTarget, pbc),
		readWideCString(szLocation, 1024),
	)
	target := strings.TrimSpace(readWideCString(szTargetFrameName, 128))
	if isInterceptableNavURL(rawURL) && dispatchInterceptedNavURL(rawURL, target) {
		return sOK
	}
	if origHlinkSimpleNavigateToMoniker != 0 {
		r, _, _ := syscall.SyscallN(
			origHlinkSimpleNavigateToMoniker,
			pmkTarget, szLocation, szTargetFrameName, pUnk, pbc, pbsc, grfHLNF, dwReserved,
		)
		return r
	}
	if procHlinkSimpleNavigateToMoniker.Find() == nil {
		r, _, _ := procHlinkSimpleNavigateToMoniker.Call(
			pmkTarget, szLocation, szTargetFrameName, pUnk, pbc, pbsc, grfHLNF, dwReserved,
		)
		return r
	}
	return eNotImpl
}

// InstallFlashNavIATHook patches ONLY the in-process PE64 IAT of Flash64_19_0_0_162.ocx for
// urlmon.dll!HlinkSimpleNavigateToMoniker so AS3 navigateToURL calls are surfaced as EventNavigateURL.
func InstallFlashNavIATHook(ocxModuleHandle uintptr) (int, error) {
	if ocxModuleHandle == 0 {
		return 0, errors.New("nil OCX module handle")
	}

	navHookInstallOnce.Do(func() {
		cbHlinkSimpleNavigateToMoniker = syscall.NewCallback(hookedHlinkSimpleNavigateToMoniker)
	})

	return patchModuleIAT(ocxModuleHandle, "urlmon.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"HlinkSimpleNavigateToMoniker": {
			hook: cbHlinkSimpleNavigateToMoniker,
			orig: &origHlinkSimpleNavigateToMoniker,
		},
	})
}
