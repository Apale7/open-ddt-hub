//go:build windows

package shell

import (
	"os"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func testCommitWinINetCacheEntry(t *testing.T, urlStr string) {
	t.Helper()
	urlPtr, err := windows.UTF16PtrFromString(urlStr)
	if err != nil {
		t.Fatalf("UTF16 url: %v", err)
	}
	extPtr, _ := windows.UTF16PtrFromString("png")
	fileBuf := make([]uint16, windows.MAX_PATH+1)
	r, _, callErr := procCreateUrlCacheEntryW.Call(
		uintptr(unsafe.Pointer(urlPtr)),
		4,
		uintptr(unsafe.Pointer(extPtr)),
		uintptr(unsafe.Pointer(&fileBuf[0])),
		0,
	)
	if r == 0 {
		t.Skipf("WinINet CreateUrlCacheEntryW unavailable in current environment: %v", callErr)
	}
	localPath := windows.UTF16ToString(fileBuf)
	if err := os.WriteFile(localPath, []byte("PNG!"), 0o644); err != nil {
		t.Fatalf("write cache file %s: %v", localPath, err)
	}
	filePtr, _ := windows.UTF16PtrFromString(localPath)
	now := wininetFileTime{LowDateTime: 0, HighDateTime: 0}
	expUnix := time.Now().Add(time.Hour).UnixNano()/100 + 116444736000000000
	exp := wininetFileTime{
		LowDateTime:  uint32(expUnix),
		HighDateTime: uint32(expUnix >> 32),
	}
	hdrPtr, _ := windows.UTF16PtrFromString("HTTP/1.1 200 OK\r\nCache-Control: public, max-age=86400\r\n\r\n")
	r2, _, err2 := procCommitUrlCacheEntryW.Call(
		uintptr(unsafe.Pointer(urlPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		*(*uintptr)(unsafe.Pointer(&exp)),
		*(*uintptr)(unsafe.Pointer(&now)),
		1, // NORMAL_CACHE_ENTRY
		uintptr(unsafe.Pointer(hdrPtr)),
		0,
		0,
		uintptr(unsafe.Pointer(urlPtr)),
	)
	if r2 == 0 {
		t.Skipf("WinINet CommitUrlCacheEntryW skipped: %v", err2)
	}
}

func testWinINetEntryExists(t *testing.T, urlStr string) bool {
	t.Helper()
	// Use Retrieve/GetUrlCacheEntryInfoExW? Even simpler: DeleteUrlCacheEntryW returns 1 only when found;
	// instead check via enum so check is non-destructive!
	urlLow := urlStr
	buf := make([]byte, 8192)
	allocEntry := func() *internetCacheEntryInfoW {
		entry := (*internetCacheEntryInfoW)(unsafe.Pointer(&buf[0]))
		entry.StructSize = uint32(unsafe.Sizeof(internetCacheEntryInfoW{}))
		return entry
	}
	cb := uint32(len(buf))
	entry := allocEntry()
	hEnum, _, err := procFindFirstUrlCacheEntryW.Call(0, uintptr(unsafe.Pointer(entry)), uintptr(unsafe.Pointer(&cb)))
	if hEnum == 0 {
		if errno, ok := err.(interface{ Error() string }); ok {
			_ = errno
		}
		if cb > uint32(len(buf)) {
			buf = make([]byte, cb)
			entry = allocEntry()
			hEnum, _, _ = procFindFirstUrlCacheEntryW.Call(0, uintptr(unsafe.Pointer(entry)), uintptr(unsafe.Pointer(&cb)))
		}
	}
	if hEnum == 0 {
		return false
	}
	defer procFindCloseUrlCache.Call(hEnum)

	matchEntry := func(e *internetCacheEntryInfoW) bool {
		if e == nil || e.SourceUrlName == nil {
			return false
		}
		return windows.UTF16PtrToString(e.SourceUrlName) == urlLow
	}
	if matchEntry(entry) {
		return true
	}
	for {
		cb = uint32(len(buf))
		entry = allocEntry()
		r, _, _ := procFindNextUrlCacheEntryW.Call(hEnum, uintptr(unsafe.Pointer(entry)), uintptr(unsafe.Pointer(&cb)))
		if r == 0 && cb > uint32(len(buf)) {
			buf = make([]byte, cb)
			entry = allocEntry()
			r, _, _ = procFindNextUrlCacheEntryW.Call(hEnum, uintptr(unsafe.Pointer(entry)), uintptr(unsafe.Pointer(&cb)))
		}
		if r == 0 {
			break
		}
		if matchEntry(entry) {
			return true
		}
	}
	return false
}

func TestWinINetLoopbackAssetCachePurge(t *testing.T) {
	if got := unsafe.Sizeof(internetCacheEntryInfoW{}); got != 112 {
		t.Fatalf("unexpected internetCacheEntryInfoW size %d (want 112 for Win32 amd64)", got)
	}

	staleURL := "http://127.0.0.1:59991/asset-cache/testtok/proxy/h-test/image/goods/icon.png?lv=854"
	keepURL := "http://127.0.0.1:59992/asset-cache/testtok/proxy/h-test/image/goods/icon.png?lv=854"
	thirdPartyURL := "http://ddthub-test-nonloopback.invalid/image/keep.png"

	t.Cleanup(func() {
		for _, u := range []string{staleURL, keepURL, thirdPartyURL} {
			if ptr, err := windows.UTF16PtrFromString(u); err == nil {
				_, _, _ = procDeleteUrlCacheEntryW.Call(uintptr(unsafe.Pointer(ptr)))
			}
		}
	})

	testCommitWinINetCacheEntry(t, staleURL)
	testCommitWinINetCacheEntry(t, keepURL)
	testCommitWinINetCacheEntry(t, thirdPartyURL)

	if !testWinINetEntryExists(t, staleURL) || !testWinINetEntryExists(t, keepURL) || !testWinINetEntryExists(t, thirdPartyURL) {
		t.Fatalf("expected committed test WinINet entries to be enumerable")
	}

	// 1. Startup GC with keepPrefix removes old port 59991 while preserving active 59992 and third-party URLs.
	removed := purgeLoopbackWinINetAssetCache("http://127.0.0.1:59992/asset-cache/testtok")
	if removed < 1 {
		t.Fatalf("expected >=1 removed stale loopback entry, got %d", removed)
	}
	if testWinINetEntryExists(t, staleURL) {
		t.Fatalf("expected stale port entry %s to be deleted", staleURL)
	}
	if !testWinINetEntryExists(t, keepURL) {
		t.Fatalf("expected active port entry %s to be preserved", keepURL)
	}
	if !testWinINetEntryExists(t, thirdPartyURL) {
		t.Fatalf("expected third-party WinINet entry to remain untouched")
	}

	// 2. Full clear (keepPrefix=="") deletes active loopback entry too, while still leaving third-party untouched.
	removed2 := purgeLoopbackWinINetAssetCache("")
	if removed2 < 1 {
		t.Fatalf("expected >=1 removed active loopback entry on Clear, got %d", removed2)
	}
	if testWinINetEntryExists(t, keepURL) {
		t.Fatalf("expected active entry %s to be deleted on full clear", keepURL)
	}
	if !testWinINetEntryExists(t, thirdPartyURL) {
		t.Fatalf("expected third-party WinINet entry to remain untouched after full clear")
	}
}
