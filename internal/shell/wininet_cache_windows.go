//go:build windows

package shell

import (
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modWininet                   = windows.NewLazySystemDLL("wininet.dll")
	procFindFirstUrlCacheEntryW  = modWininet.NewProc("FindFirstUrlCacheEntryW")
	procFindNextUrlCacheEntryW   = modWininet.NewProc("FindNextUrlCacheEntryW")
	procFindCloseUrlCache        = modWininet.NewProc("FindCloseUrlCache")
	procDeleteUrlCacheEntryW     = modWininet.NewProc("DeleteUrlCacheEntryW")
	procCreateUrlCacheEntryW     = modWininet.NewProc("CreateUrlCacheEntryW")
	procCommitUrlCacheEntryW     = modWininet.NewProc("CommitUrlCacheEntryW")
)

const (
	wininetErrInsufficientBuffer = syscall.Errno(122)
	wininetErrNoMoreItems        = syscall.Errno(259)
)

type wininetFileTime struct {
	LowDateTime  uint32
	HighDateTime uint32
}

// internetCacheEntryInfoW matches Win32 INTERNET_CACHE_ENTRY_INFOW on amd64.
type internetCacheEntryInfoW struct {
	StructSize     uint32
	SourceUrlName  *uint16
	LocalFileName  *uint16
	CacheEntryType uint32
	UseCount       uint32
	HitRate        uint32
	SizeLow        uint32
	SizeHigh       uint32
	LastModified   wininetFileTime
	ExpireTime     wininetFileTime
	LastAccessTime wininetFileTime
	LastSyncTime   wininetFileTime
	HeaderInfo     *uint16
	HeaderInfoSize uint32
	FileExtension  *uint16
	ExemptDelta    uint32
}

func isLoopbackAssetCacheURL(rawURL string) bool {
	low := strings.ToLower(strings.TrimSpace(rawURL))
	return strings.HasPrefix(low, "http://127.0.0.1:") && strings.Contains(low, "/asset-cache/")
}

// purgeLoopbackWinINetAssetCache deletes DDT Hub loopback `/asset-cache/` entries from Windows
// WinINet INetCache. When keepPrefix is non-empty (e.g. active shell base URL), entries matching
// keepPrefix are preserved and only dead prior-port entries are removed.
func purgeLoopbackWinINetAssetCache(keepPrefix string) int {
	if modWininet.Load() != nil {
		return 0
	}
	keepLow := strings.ToLower(strings.TrimRight(strings.TrimSpace(keepPrefix), "/"))
	if keepLow != "" {
		keepLow += "/"
	}

	buf := make([]byte, 8192)
	allocEntry := func() *internetCacheEntryInfoW {
		entry := (*internetCacheEntryInfoW)(unsafe.Pointer(&buf[0]))
		entry.StructSize = uint32(unsafe.Sizeof(internetCacheEntryInfoW{}))
		return entry
	}
	growBuf := func(need uint32) {
		n := int(need)
		if n < len(buf)*2 {
			n = len(buf) * 2
		}
		if n < 16384 {
			n = 16384
		}
		buf = make([]byte, n)
	}

	var cb uint32 = uint32(len(buf))
	entry := allocEntry()
	hEnum, _, err := procFindFirstUrlCacheEntryW.Call(
		0,
		uintptr(unsafe.Pointer(entry)),
		uintptr(unsafe.Pointer(&cb)),
	)
	if hEnum == 0 {
		if errno, ok := err.(syscall.Errno); ok && errno == wininetErrInsufficientBuffer && cb > uint32(len(buf)) {
			growBuf(cb)
			entry = allocEntry()
			cb = uint32(len(buf))
			hEnum, _, err = procFindFirstUrlCacheEntryW.Call(
				0,
				uintptr(unsafe.Pointer(entry)),
				uintptr(unsafe.Pointer(&cb)),
			)
		}
	}
	if hEnum == 0 {
		return 0
	}
	defer func() {
		_, _, _ = procFindCloseUrlCache.Call(hEnum)
	}()

	var targets []string
	collect := func(e *internetCacheEntryInfoW) {
		if e == nil || e.SourceUrlName == nil {
			return
		}
		u := windows.UTF16PtrToString(e.SourceUrlName)
		if !isLoopbackAssetCacheURL(u) {
			return
		}
		if keepLow != "" && strings.HasPrefix(strings.ToLower(u), keepLow) {
			return
		}
		targets = append(targets, u)
	}
	collect(entry)

	for {
		cb = uint32(len(buf))
		entry = allocEntry()
		r, _, nextErr := procFindNextUrlCacheEntryW.Call(
			hEnum,
			uintptr(unsafe.Pointer(entry)),
			uintptr(unsafe.Pointer(&cb)),
		)
		if r == 0 {
			if errno, ok := nextErr.(syscall.Errno); ok && errno == wininetErrInsufficientBuffer && cb > uint32(len(buf)) {
				growBuf(cb)
				entry = allocEntry()
				cb = uint32(len(buf))
				r, _, _ = procFindNextUrlCacheEntryW.Call(
					hEnum,
					uintptr(unsafe.Pointer(entry)),
					uintptr(unsafe.Pointer(&cb)),
				)
			}
		}
		if r == 0 {
			break
		}
		collect(entry)
	}

	removed := 0
	for _, u := range targets {
		if ptr, convErr := windows.UTF16PtrFromString(u); convErr == nil {
			if r, _, _ := procDeleteUrlCacheEntryW.Call(uintptr(unsafe.Pointer(ptr))); r != 0 {
				removed++
			}
		}
	}
	return removed
}
