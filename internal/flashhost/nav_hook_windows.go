//go:build windows

package flashhost

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

// In-process URL navigation interception & Flash 32/34 ActiveX compatibility layer:
//  1. Intercepts URL-opening Win32 IAT entries inside the loaded Flash ActiveX OCX:
//     - urlmon.dll: HlinkSimpleNavigateToMoniker, HlinkSimpleNavigateToString, HlinkNavigateString
//     - shell32.dll: ShellExecuteW, ShellExecuteA, ShellExecuteExW, ShellExecuteExA
//     Only valid http/https navigations are surfaced as EventNavigateURL; all other calls pass through.
//  2. Virtualizes read-only probes/opens of Macromed\Flash\mms.cfg (via kernel32.dll & API-set IAT
//     CreateFileW/A, GetFileAttributesW/A, GetFileAttributesExW/A) to ensure
//     `EnableInsecureActiveXNavigateToURL=1` is visible to Flash 32.0.0.255+ / 34.x ActiveX controls
//     without requiring Administrator rights or modifying system files on disk, while preserving every
//     existing user directive in mms.cfg verbatim.
//
// Patching ONLY these OCX-private IAT slots keeps Flash's COM site contract, security sandbox, and
// ExternalInterface dispatch untouched across Flash 11, 19, 24, 29, 32, and 34.x builds.

const (
	navGenericWrite   = 0x40000000
	navGenericAll     = 0x10000000
	navFileWriteData  = 0x0002
	navFileAppendData = 0x0004
	navOpenExisting   = 3

	navShellExecSuccess = 42 // MSDN: ShellExecute returns > 32 on success
)

// shellExecuteInfo matches Windows x64 SHELLEXECUTEINFOW / SHELLEXECUTEINFOA (112 bytes).
type shellExecuteInfo struct {
	CbSize       uint32
	FMask        uint32
	Hwnd         uintptr
	LpVerb       uintptr
	LpFile       uintptr
	LpParameters uintptr
	LpDirectory  uintptr
	NShow        int32
	_            uint32
	HInstApp     uintptr
	LpIDList     uintptr
	LpClass      uintptr
	HkeyClass    uintptr
	DwHotKey     uint32
	_            uint32
	HIcon        uintptr
	HProcess     uintptr
}

type mmsCompatEntry struct {
	path  string
	utf16 []uint16
}

var (
	modUrlmon  = syscall.NewLazyDLL("urlmon.dll")
	modShell32 = syscall.NewLazyDLL("shell32.dll")

	procHlinkSimpleNavigateToMoniker = modUrlmon.NewProc("HlinkSimpleNavigateToMoniker")
	procHlinkSimpleNavigateToString  = modUrlmon.NewProc("HlinkSimpleNavigateToString")
	procHlinkNavigateString          = modUrlmon.NewProc("HlinkNavigateString")
	procShellExecuteW                = modShell32.NewProc("ShellExecuteW")
	procShellExecuteA                = modShell32.NewProc("ShellExecuteA")
	procShellExecuteExW              = modShell32.NewProc("ShellExecuteExW")
	procShellExecuteExA              = modShell32.NewProc("ShellExecuteExA")
	procNavCreateFileW               = modKernel32.NewProc("CreateFileW")
	procNavCreateFileA               = modKernel32.NewProc("CreateFileA")
	procNavGetFileAttributesW        = modKernel32.NewProc("GetFileAttributesW")
	procNavGetFileAttributesA        = modKernel32.NewProc("GetFileAttributesA")
	procNavGetFileAttributesExW      = modKernel32.NewProc("GetFileAttributesExW")
	procNavGetFileAttributesExA      = modKernel32.NewProc("GetFileAttributesExA")
	procCoTaskMemFree                = modOle32.NewProc("CoTaskMemFree")
	procCreateBindCtx                = modOle32.NewProc("CreateBindCtx")

	navHookInstallOnce sync.Once

	origHlinkSimpleNavigateToMoniker uintptr
	origHlinkSimpleNavigateToString  uintptr
	origHlinkNavigateString          uintptr
	origShellExecuteW                uintptr
	origShellExecuteA                uintptr
	origShellExecuteExW              uintptr
	origShellExecuteExA              uintptr
	origNavCreateFileW               uintptr
	origNavCreateFileA               uintptr
	origNavGetFileAttributesW        uintptr
	origNavGetFileAttributesA        uintptr
	origNavGetFileAttributesExW      uintptr
	origNavGetFileAttributesExA      uintptr

	cbHlinkSimpleNavigateToMoniker uintptr
	cbHlinkSimpleNavigateToString  uintptr
	cbHlinkNavigateString          uintptr
	cbShellExecuteW                uintptr
	cbShellExecuteA                uintptr
	cbShellExecuteExW              uintptr
	cbShellExecuteExA              uintptr
	cbNavCreateFileW               uintptr
	cbNavCreateFileA               uintptr
	cbNavGetFileAttributesW        uintptr
	cbNavGetFileAttributesA        uintptr
	cbNavGetFileAttributesExW      uintptr
	cbNavGetFileAttributesExA      uintptr

	navOverrideMu sync.RWMutex
	navOverrideFn func(rawURL, target string) bool

	mmsCompatMu    sync.Mutex
	mmsCompatCache = make(map[string]*mmsCompatEntry)
	mmsLogOnce     sync.Once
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

func readAnsiCString(ptr uintptr, maxBytes int) string {
	if ptr == 0 || maxBytes <= 0 {
		return ""
	}
	return readCStringAt(ptr, maxBytes)
}

func asciiLower(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

// hasMMSCfgSuffixW performs an allocation-free suffix check for "mms.cfg" on a UTF-16 path pointer.
func hasMMSCfgSuffixW(ptr uintptr) bool {
	if ptr == 0 {
		return false
	}
	const target = "mms.cfg"
	u16 := unsafe.Slice((*uint16)(nativePtr(ptr)), 1024)
	n := 0
	for n < len(u16) && u16[n] != 0 {
		n++
	}
	if n < len(target) {
		return false
	}
	start := n - len(target)
	for i := 0; i < len(target); i++ {
		c := u16[start+i]
		if c > 0x7F || asciiLower(byte(c)) != target[i] {
			return false
		}
	}
	return true
}

// hasSolSuffixW performs an allocation-free suffix check for ".sol" on a UTF-16 path pointer.
func hasSolSuffixW(ptr uintptr) bool {
	if ptr == 0 {
		return false
	}
	const target = ".sol"
	u16 := unsafe.Slice((*uint16)(nativePtr(ptr)), 1024)
	n := 0
	for n < len(u16) && u16[n] != 0 {
		n++
	}
	if n < len(target) {
		return false
	}
	start := n - len(target)
	for i := 0; i < len(target); i++ {
		c := u16[start+i]
		if c > 0x7F || asciiLower(byte(c)) != target[i] {
			return false
		}
	}
	return true
}

// extractSolDomain extracts ONLY the Flash SharedObject host segment under "#SharedObjects\<rand>\<host>\..."
// so perf logs never contain usernames or local filesystem paths.
func extractSolDomain(raw string) string {
	s := strings.ReplaceAll(raw, "/", `\`)
	low := strings.ToLower(s)
	idx := strings.Index(low, `\#sharedobjects\`)
	if idx < 0 {
		return ""
	}
	rest := s[idx+len(`\#sharedobjects\`):]
	// Skip random 8-char Flash SharedObject subdir
	slash1 := strings.IndexByte(rest, '\\')
	if slash1 <= 0 || slash1+1 >= len(rest) {
		return ""
	}
	rest = rest[slash1+1:]
	slash2 := strings.IndexByte(rest, '\\')
	if slash2 > 0 {
		rest = rest[:slash2]
	}
	rest = strings.TrimSpace(rest)
	if len(rest) > 64 {
		rest = rest[:64]
	}
	return rest
}

// hasMMSCfgSuffixA performs an allocation-free suffix check for "mms.cfg" on an ANSI path pointer.
func hasMMSCfgSuffixA(ptr uintptr) bool {
	if ptr == 0 {
		return false
	}
	const target = "mms.cfg"
	b := unsafe.Slice((*byte)(nativePtr(ptr)), 1024)
	n := 0
	for n < len(b) && b[n] != 0 {
		n++
	}
	if n < len(target) {
		return false
	}
	start := n - len(target)
	for i := 0; i < len(target); i++ {
		if asciiLower(b[start+i]) != target[i] {
			return false
		}
	}
	return true
}

// isFlashMMSConfigPath reports whether raw points to a Flash Player mms.cfg file
// (e.g. C:\Windows\System32\Macromed\Flash\mms.cfg, SysWOW64\Macromed\Flash\mms.cfg,
// or %LOCALAPPDATA%\Macromedia\Flash Player\mms.cfg).
func isFlashMMSConfigPath(raw string) bool {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return false
	}
	s = strings.ReplaceAll(s, "/", `\`)
	if !strings.HasSuffix(s, `\mms.cfg`) {
		return false
	}
	return strings.Contains(s, `\macromed\flash\`) || strings.Contains(s, `\macromedia\flash`)
}

// ensureMMSCompatConfigContent preserves all existing mms.cfg directives while ensuring
// EnableInsecureActiveXNavigateToURL=1 is enabled so Flash 32.0.0.255+ / 34.x ActiveX
// allows navigateToURL() to reach our in-process URL navigation hook.
func ensureMMSCompatConfigContent(existing []byte) []byte {
	const directiveKey = "enableinsecureactivexnavigatetourl"
	const directiveLine = "EnableInsecureActiveXNavigateToURL=1"

	existing = bytes.TrimPrefix(existing, []byte{0xEF, 0xBB, 0xBF})
	rawLines := strings.Split(string(existing), "\n")
	out := make([]string, 0, len(rawLines)+1)
	found := false

	for _, line := range rawLines {
		clean := strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(clean)
		if trimmed == "" {
			if len(out) > 0 {
				out = append(out, "")
			}
			continue
		}
		if !strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, ";") {
			if eq := strings.IndexByte(trimmed, '='); eq > 0 {
				k := strings.ToLower(strings.TrimSpace(trimmed[:eq]))
				if k == directiveKey {
					if !found {
						out = append(out, directiveLine)
						found = true
					}
					continue
				}
			}
		}
		out = append(out, clean)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	if !found {
		out = append(out, directiveLine)
	}
	return []byte(strings.Join(out, "\r\n") + "\r\n")
}

func prepareMMSCompatEntry(origPath string) *mmsCompatEntry {
	cleanOrig := strings.TrimPrefix(strings.TrimSpace(origPath), `\\?\`)
	cacheKey := strings.ToLower(strings.ReplaceAll(cleanOrig, "/", `\`))

	mmsCompatMu.Lock()
	if cached, ok := mmsCompatCache[cacheKey]; ok && cached != nil {
		if _, err := os.Stat(cached.path); err == nil {
			mmsCompatMu.Unlock()
			return cached
		}
	}
	mmsCompatMu.Unlock()

	existing, _ := os.ReadFile(cleanOrig)
	merged := ensureMMSCompatConfigContent(existing)
	sum := sha256.Sum256(merged)
	dstPath := filepath.Join(os.TempDir(), "ddthub-mms-compat-"+hex.EncodeToString(sum[:8])+".cfg")

	needWrite := true
	if st, err := os.Stat(dstPath); err == nil && st.Size() == int64(len(merged)) {
		if cur, rErr := os.ReadFile(dstPath); rErr == nil && bytes.Equal(cur, merged) {
			needWrite = false
		}
	}
	if needWrite {
		tmpPath := fmt.Sprintf("%s.%d.tmp", dstPath, os.Getpid())
		if err := os.WriteFile(tmpPath, merged, 0o644); err != nil {
			return nil
		}
		if err := os.Rename(tmpPath, dstPath); err != nil {
			_ = os.Remove(tmpPath)
			if _, stErr := os.Stat(dstPath); stErr != nil {
				if wErr := os.WriteFile(dstPath, merged, 0o644); wErr != nil {
					return nil
				}
			}
		}
	}

	u16, err := syscall.UTF16FromString(dstPath)
	if err != nil || len(u16) == 0 {
		return nil
	}
	entry := &mmsCompatEntry{
		path:  dstPath,
		utf16: u16,
	}

	mmsCompatMu.Lock()
	mmsCompatCache[cacheKey] = entry
	mmsCompatMu.Unlock()
	return entry
}

func noteMMSCompatServed(apiName string) {
	mmsLogOnce.Do(func() {
		log.Printf("[flashhost] mms.cfg compat override served via=%s (EnableInsecureActiveXNavigateToURL=1)", apiName)
	})
}

func callOrigCreateFileW(lpFileName, dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile uintptr) uintptr {
	if origNavCreateFileW != 0 {
		r, _, _ := syscall.SyscallN(
			origNavCreateFileW,
			lpFileName, dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile,
		)
		return r
	}
	r, _, _ := procNavCreateFileW.Call(
		lpFileName, dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile,
	)
	return r
}

func callOrigCreateFileA(lpFileName, dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile uintptr) uintptr {
	if origNavCreateFileA != 0 {
		r, _, _ := syscall.SyscallN(
			origNavCreateFileA,
			lpFileName, dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile,
		)
		return r
	}
	r, _, _ := procNavCreateFileA.Call(
		lpFileName, dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile,
	)
	return r
}

func callOrigGetFileAttributesW(lpFileName uintptr) uintptr {
	if origNavGetFileAttributesW != 0 {
		r, _, _ := syscall.SyscallN(origNavGetFileAttributesW, lpFileName)
		return r
	}
	r, _, _ := procNavGetFileAttributesW.Call(lpFileName)
	return r
}

func callOrigGetFileAttributesA(lpFileName uintptr) uintptr {
	if origNavGetFileAttributesA != 0 {
		r, _, _ := syscall.SyscallN(origNavGetFileAttributesA, lpFileName)
		return r
	}
	r, _, _ := procNavGetFileAttributesA.Call(lpFileName)
	return r
}

func callOrigGetFileAttributesExW(lpFileName, fInfoLevelId, lpFileInformation uintptr) uintptr {
	if origNavGetFileAttributesExW != 0 {
		r, _, _ := syscall.SyscallN(origNavGetFileAttributesExW, lpFileName, fInfoLevelId, lpFileInformation)
		return r
	}
	r, _, _ := procNavGetFileAttributesExW.Call(lpFileName, fInfoLevelId, lpFileInformation)
	return r
}

func callOrigGetFileAttributesExA(lpFileName, fInfoLevelId, lpFileInformation uintptr) uintptr {
	if origNavGetFileAttributesExA != 0 {
		r, _, _ := syscall.SyscallN(origNavGetFileAttributesExA, lpFileName, fInfoLevelId, lpFileInformation)
		return r
	}
	r, _, _ := procNavGetFileAttributesExA.Call(lpFileName, fInfoLevelId, lpFileInformation)
	return r
}

func isReadOnlyExistingOpen(dwDesiredAccess, dwCreationDisposition uintptr) bool {
	if dwCreationDisposition != navOpenExisting {
		return false
	}
	return (dwDesiredAccess & (navGenericWrite | navGenericAll | navFileWriteData | navFileAppendData)) == 0
}

func hookedNavCreateFileW(
	lpFileName, dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile uintptr,
) uintptr {
	if gPerfTelemetryEnabled.Load() {
		gPerfFileOpensTotal.Add(1)
		if hasSolSuffixW(lpFileName) {
			if isReadOnlyExistingOpen(dwDesiredAccess, dwCreationDisposition) {
				gPerfSolReadOpens.Add(1)
			} else {
				gPerfSolWriteOpens.Add(1)
			}
			if dom := extractSolDomain(readWideCString(lpFileName, 512)); dom != "" {
				gPerfLastSolDomain.Store(dom)
			}
		}
	}
	if isReadOnlyExistingOpen(dwDesiredAccess, dwCreationDisposition) && hasMMSCfgSuffixW(lpFileName) {
		origPath := readWideCString(lpFileName, 1024)
		if isFlashMMSConfigPath(origPath) {
			if entry := prepareMMSCompatEntry(origPath); entry != nil {
				noteMMSCompatServed("CreateFileW")
				return callOrigCreateFileW(
					uintptr(unsafe.Pointer(&entry.utf16[0])),
					dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile,
				)
			}
		}
	}
	return callOrigCreateFileW(
		lpFileName, dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile,
	)
}

func hookedNavCreateFileA(
	lpFileName, dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile uintptr,
) uintptr {
	if isReadOnlyExistingOpen(dwDesiredAccess, dwCreationDisposition) && hasMMSCfgSuffixA(lpFileName) {
		origPath := readAnsiCString(lpFileName, 1024)
		if isFlashMMSConfigPath(origPath) {
			if entry := prepareMMSCompatEntry(origPath); entry != nil {
				noteMMSCompatServed("CreateFileA")
				// Call CreateFileW directly so Unicode %TEMP% paths (e.g. Chinese usernames) never fail ANSI codepage translation.
				return callOrigCreateFileW(
					uintptr(unsafe.Pointer(&entry.utf16[0])),
					dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile,
				)
			}
		}
	}
	return callOrigCreateFileA(
		lpFileName, dwDesiredAccess, dwShareMode, lpSecurityAttributes, dwCreationDisposition, dwFlagsAndAttributes, hTemplateFile,
	)
}

func hookedNavGetFileAttributesW(lpFileName uintptr) uintptr {
	if hasMMSCfgSuffixW(lpFileName) {
		origPath := readWideCString(lpFileName, 1024)
		if isFlashMMSConfigPath(origPath) {
			if entry := prepareMMSCompatEntry(origPath); entry != nil {
				noteMMSCompatServed("GetFileAttributesW")
				return callOrigGetFileAttributesW(uintptr(unsafe.Pointer(&entry.utf16[0])))
			}
		}
	}
	return callOrigGetFileAttributesW(lpFileName)
}

func hookedNavGetFileAttributesA(lpFileName uintptr) uintptr {
	if hasMMSCfgSuffixA(lpFileName) {
		origPath := readAnsiCString(lpFileName, 1024)
		if isFlashMMSConfigPath(origPath) {
			if entry := prepareMMSCompatEntry(origPath); entry != nil {
				noteMMSCompatServed("GetFileAttributesA")
				return callOrigGetFileAttributesW(uintptr(unsafe.Pointer(&entry.utf16[0])))
			}
		}
	}
	return callOrigGetFileAttributesA(lpFileName)
}

func hookedNavGetFileAttributesExW(lpFileName, fInfoLevelId, lpFileInformation uintptr) uintptr {
	if hasMMSCfgSuffixW(lpFileName) {
		origPath := readWideCString(lpFileName, 1024)
		if isFlashMMSConfigPath(origPath) {
			if entry := prepareMMSCompatEntry(origPath); entry != nil {
				noteMMSCompatServed("GetFileAttributesExW")
				return callOrigGetFileAttributesExW(uintptr(unsafe.Pointer(&entry.utf16[0])), fInfoLevelId, lpFileInformation)
			}
		}
	}
	return callOrigGetFileAttributesExW(lpFileName, fInfoLevelId, lpFileInformation)
}

func hookedNavGetFileAttributesExA(lpFileName, fInfoLevelId, lpFileInformation uintptr) uintptr {
	if hasMMSCfgSuffixA(lpFileName) {
		origPath := readAnsiCString(lpFileName, 1024)
		if isFlashMMSConfigPath(origPath) {
			if entry := prepareMMSCompatEntry(origPath); entry != nil {
				noteMMSCompatServed("GetFileAttributesExA")
				return callOrigGetFileAttributesExW(uintptr(unsafe.Pointer(&entry.utf16[0])), fInfoLevelId, lpFileInformation)
			}
		}
	}
	return callOrigGetFileAttributesExA(lpFileName, fInfoLevelId, lpFileInformation)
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

func redactNavURLForLog(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "<empty>"
	}
	u, err := url.Parse(s)
	if err != nil {
		return "<invalid>"
	}
	if u.Host != "" && (strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
		p := u.Path
		if p == "" {
			p = "/"
		}
		return strings.ToLower(u.Scheme) + "://" + u.Host + p
	}
	if u.Scheme != "" {
		return "scheme:" + strings.ToLower(u.Scheme)
	}
	return "<non-http>"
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

func extractShellExecHTTPURL(verb, file, params string) string {
	v := strings.TrimSpace(verb)
	if v != "" && !strings.EqualFold(v, "open") {
		return ""
	}
	f := strings.Trim(strings.TrimSpace(file), `"`)
	if isInterceptableNavURL(f) {
		return f
	}
	lowBase := strings.ToLower(filepath.Base(strings.ReplaceAll(f, "/", `\`)))
	switch lowBase {
	case "iexplore.exe", "msedge.exe", "chrome.exe", "firefox.exe", "explorer.exe":
		p := strings.Trim(strings.TrimSpace(params), `"`)
		if !strings.ContainsAny(p, " \t\r\n") && isInterceptableNavURL(p) {
			return p
		}
	}
	return ""
}

func dispatchInterceptedNavURL(via, rawURL, target string) bool {
	log.Printf("[flashhost] nav intercepted via=%s dest=%s target=%s", via, redactNavURLForLog(rawURL), target)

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
	if isInterceptableNavURL(rawURL) && dispatchInterceptedNavURL("HlinkSimpleNavigateToMoniker", rawURL, target) {
		return sOK
	}
	log.Printf("[flashhost] nav passthrough via=HlinkSimpleNavigateToMoniker url=%s", redactNavURLForLog(rawURL))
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

func hookedHlinkSimpleNavigateToString(
	szTarget, szLocation, szTargetFrameName, pUnk, pbc, pbsc, grfHLNF, dwReserved uintptr,
) uintptr {
	rawURL := combineNavURLAndLocation(
		readWideCString(szTarget, 4096),
		readWideCString(szLocation, 1024),
	)
	target := strings.TrimSpace(readWideCString(szTargetFrameName, 128))
	if isInterceptableNavURL(rawURL) && dispatchInterceptedNavURL("HlinkSimpleNavigateToString", rawURL, target) {
		return sOK
	}
	log.Printf("[flashhost] nav passthrough via=HlinkSimpleNavigateToString url=%s", redactNavURLForLog(rawURL))
	if origHlinkSimpleNavigateToString != 0 {
		r, _, _ := syscall.SyscallN(
			origHlinkSimpleNavigateToString,
			szTarget, szLocation, szTargetFrameName, pUnk, pbc, pbsc, grfHLNF, dwReserved,
		)
		return r
	}
	if procHlinkSimpleNavigateToString.Find() == nil {
		r, _, _ := procHlinkSimpleNavigateToString.Call(
			szTarget, szLocation, szTargetFrameName, pUnk, pbc, pbsc, grfHLNF, dwReserved,
		)
		return r
	}
	return eNotImpl
}

func hookedHlinkNavigateString(pUnk, szTarget uintptr) uintptr {
	rawURL := strings.TrimSpace(readWideCString(szTarget, 4096))
	if isInterceptableNavURL(rawURL) && dispatchInterceptedNavURL("HlinkNavigateString", rawURL, "") {
		return sOK
	}
	log.Printf("[flashhost] nav passthrough via=HlinkNavigateString url=%s", redactNavURLForLog(rawURL))
	if origHlinkNavigateString != 0 {
		r, _, _ := syscall.SyscallN(origHlinkNavigateString, pUnk, szTarget)
		return r
	}
	if procHlinkNavigateString.Find() == nil {
		r, _, _ := procHlinkNavigateString.Call(pUnk, szTarget)
		return r
	}
	return eNotImpl
}

func hookedShellExecuteW(hwnd, lpOperation, lpFile, lpParameters, lpDirectory, nShowCmd uintptr) uintptr {
	verb := readWideCString(lpOperation, 64)
	file := readWideCString(lpFile, 4096)
	params := readWideCString(lpParameters, 4096)
	if rawURL := extractShellExecHTTPURL(verb, file, params); rawURL != "" {
		if dispatchInterceptedNavURL("ShellExecuteW", rawURL, "_blank") {
			return navShellExecSuccess
		}
	}
	if origShellExecuteW != 0 {
		r, _, _ := syscall.SyscallN(origShellExecuteW, hwnd, lpOperation, lpFile, lpParameters, lpDirectory, nShowCmd)
		return r
	}
	if procShellExecuteW.Find() == nil {
		r, _, _ := procShellExecuteW.Call(hwnd, lpOperation, lpFile, lpParameters, lpDirectory, nShowCmd)
		return r
	}
	return 0
}

func hookedShellExecuteA(hwnd, lpOperation, lpFile, lpParameters, lpDirectory, nShowCmd uintptr) uintptr {
	verb := readAnsiCString(lpOperation, 64)
	file := readAnsiCString(lpFile, 4096)
	params := readAnsiCString(lpParameters, 4096)
	if rawURL := extractShellExecHTTPURL(verb, file, params); rawURL != "" {
		if dispatchInterceptedNavURL("ShellExecuteA", rawURL, "_blank") {
			return navShellExecSuccess
		}
	}
	if origShellExecuteA != 0 {
		r, _, _ := syscall.SyscallN(origShellExecuteA, hwnd, lpOperation, lpFile, lpParameters, lpDirectory, nShowCmd)
		return r
	}
	if procShellExecuteA.Find() == nil {
		r, _, _ := procShellExecuteA.Call(hwnd, lpOperation, lpFile, lpParameters, lpDirectory, nShowCmd)
		return r
	}
	return 0
}

func hookedShellExecuteExW(lpExecInfo uintptr) uintptr {
	if lpExecInfo != 0 {
		info := (*shellExecuteInfo)(nativePtr(lpExecInfo))
		if info.CbSize >= uint32(unsafe.Offsetof(info.NShow)) {
			verb := readWideCString(info.LpVerb, 64)
			file := readWideCString(info.LpFile, 4096)
			params := readWideCString(info.LpParameters, 4096)
			if rawURL := extractShellExecHTTPURL(verb, file, params); rawURL != "" {
				if dispatchInterceptedNavURL("ShellExecuteExW", rawURL, "_blank") {
					if info.CbSize >= uint32(unsafe.Offsetof(info.LpIDList)) {
						info.HInstApp = navShellExecSuccess
					}
					if info.CbSize >= uint32(unsafe.Sizeof(*info)) {
						info.HProcess = 0
					}
					return 1
				}
			}
		}
	}
	if origShellExecuteExW != 0 {
		r, _, _ := syscall.SyscallN(origShellExecuteExW, lpExecInfo)
		return r
	}
	if procShellExecuteExW.Find() == nil {
		r, _, _ := procShellExecuteExW.Call(lpExecInfo)
		return r
	}
	return 0
}

func hookedShellExecuteExA(lpExecInfo uintptr) uintptr {
	if lpExecInfo != 0 {
		info := (*shellExecuteInfo)(nativePtr(lpExecInfo))
		if info.CbSize >= uint32(unsafe.Offsetof(info.NShow)) {
			verb := readAnsiCString(info.LpVerb, 64)
			file := readAnsiCString(info.LpFile, 4096)
			params := readAnsiCString(info.LpParameters, 4096)
			if rawURL := extractShellExecHTTPURL(verb, file, params); rawURL != "" {
				if dispatchInterceptedNavURL("ShellExecuteExA", rawURL, "_blank") {
					if info.CbSize >= uint32(unsafe.Offsetof(info.LpIDList)) {
						info.HInstApp = navShellExecSuccess
					}
					if info.CbSize >= uint32(unsafe.Sizeof(*info)) {
						info.HProcess = 0
					}
					return 1
				}
			}
		}
	}
	if origShellExecuteExA != 0 {
		r, _, _ := syscall.SyscallN(origShellExecuteExA, lpExecInfo)
		return r
	}
	if procShellExecuteExA.Find() == nil {
		r, _, _ := procShellExecuteExA.Call(lpExecInfo)
		return r
	}
	return 0
}

// InstallFlashNavIATHook patches ONLY the in-process PE64 IAT of the loaded Flash ActiveX OCX:
//   - urlmon.dll & shell32.dll URL navigation calls -> surfaced as EventNavigateURL
//   - kernel32.dll / API-set file APIs -> read-only mms.cfg virtualization injecting
//     EnableInsecureActiveXNavigateToURL=1 for Flash 32.0.0.255+ / 34.x ActiveX compatibility.
func InstallFlashNavIATHook(ocxModuleHandle uintptr) (int, error) {
	if ocxModuleHandle == 0 {
		return 0, errors.New("nil OCX module handle")
	}

	navHookInstallOnce.Do(func() {
		cbHlinkSimpleNavigateToMoniker = syscall.NewCallback(hookedHlinkSimpleNavigateToMoniker)
		cbHlinkSimpleNavigateToString = syscall.NewCallback(hookedHlinkSimpleNavigateToString)
		cbHlinkNavigateString = syscall.NewCallback(hookedHlinkNavigateString)
		cbShellExecuteW = syscall.NewCallback(hookedShellExecuteW)
		cbShellExecuteA = syscall.NewCallback(hookedShellExecuteA)
		cbShellExecuteExW = syscall.NewCallback(hookedShellExecuteExW)
		cbShellExecuteExA = syscall.NewCallback(hookedShellExecuteExA)
		cbNavCreateFileW = syscall.NewCallback(hookedNavCreateFileW)
		cbNavCreateFileA = syscall.NewCallback(hookedNavCreateFileA)
		cbNavGetFileAttributesW = syscall.NewCallback(hookedNavGetFileAttributesW)
		cbNavGetFileAttributesA = syscall.NewCallback(hookedNavGetFileAttributesA)
		cbNavGetFileAttributesExW = syscall.NewCallback(hookedNavGetFileAttributesExW)
		cbNavGetFileAttributesExA = syscall.NewCallback(hookedNavGetFileAttributesExA)
	})

	urlmonCount, err := patchModuleIAT(ocxModuleHandle, "urlmon.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"HlinkSimpleNavigateToMoniker": {hook: cbHlinkSimpleNavigateToMoniker, orig: &origHlinkSimpleNavigateToMoniker},
		"HlinkSimpleNavigateToString":  {hook: cbHlinkSimpleNavigateToString, orig: &origHlinkSimpleNavigateToString},
		"HlinkNavigateString":          {hook: cbHlinkNavigateString, orig: &origHlinkNavigateString},
	})
	if err != nil {
		return urlmonCount, err
	}

	shellCount, err := patchModuleIAT(ocxModuleHandle, "shell32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"ShellExecuteW":   {hook: cbShellExecuteW, orig: &origShellExecuteW},
		"ShellExecuteA":   {hook: cbShellExecuteA, orig: &origShellExecuteA},
		"ShellExecuteExW": {hook: cbShellExecuteExW, orig: &origShellExecuteExW},
		"ShellExecuteExA": {hook: cbShellExecuteExA, orig: &origShellExecuteExA},
	})
	if err != nil {
		return urlmonCount + shellCount, err
	}

	fileReplacements := map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"CreateFileW":          {hook: cbNavCreateFileW, orig: &origNavCreateFileW},
		"CreateFileA":          {hook: cbNavCreateFileA, orig: &origNavCreateFileA},
		"GetFileAttributesW":   {hook: cbNavGetFileAttributesW, orig: &origNavGetFileAttributesW},
		"GetFileAttributesA":   {hook: cbNavGetFileAttributesA, orig: &origNavGetFileAttributesA},
		"GetFileAttributesExW": {hook: cbNavGetFileAttributesExW, orig: &origNavGetFileAttributesExW},
		"GetFileAttributesExA": {hook: cbNavGetFileAttributesExA, orig: &origNavGetFileAttributesExA},
	}
	mmsCount := 0
	for _, dll := range []string{"kernel32.dll", "api-ms-win-core-file-l1-1-0.dll", "api-ms-win-core-file-l1-2-0.dll"} {
		n, fErr := patchModuleIAT(ocxModuleHandle, dll, fileReplacements)
		mmsCount += n
		if fErr != nil {
			return urlmonCount + shellCount + mmsCount, fErr
		}
	}

	total := urlmonCount + shellCount + mmsCount
	log.Printf("[flashhost] nav IAT hook detail: urlmon=%d shell32=%d mms=%d", urlmonCount, shellCount, mmsCount)
	return total, nil
}

// RestoreFlashNavIATHook reverts the urlmon/shell32/kernel32/file API-set IAT entries patched on ocxModuleHandle.
func RestoreFlashNavIATHook(ocxModuleHandle uintptr) int {
	if ocxModuleHandle == 0 {
		return 0
	}
	total := 0
	total += restoreModuleIAT(ocxModuleHandle, "urlmon.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"HlinkSimpleNavigateToMoniker": {hook: cbHlinkSimpleNavigateToMoniker, orig: &origHlinkSimpleNavigateToMoniker},
		"HlinkSimpleNavigateToString":  {hook: cbHlinkSimpleNavigateToString, orig: &origHlinkSimpleNavigateToString},
		"HlinkNavigateString":          {hook: cbHlinkNavigateString, orig: &origHlinkNavigateString},
	})
	total += restoreModuleIAT(ocxModuleHandle, "shell32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"ShellExecuteW":   {hook: cbShellExecuteW, orig: &origShellExecuteW},
		"ShellExecuteA":   {hook: cbShellExecuteA, orig: &origShellExecuteA},
		"ShellExecuteExW": {hook: cbShellExecuteExW, orig: &origShellExecuteExW},
		"ShellExecuteExA": {hook: cbShellExecuteExA, orig: &origShellExecuteExA},
	})
	fileReplacements := map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"CreateFileW":          {hook: cbNavCreateFileW, orig: &origNavCreateFileW},
		"CreateFileA":          {hook: cbNavCreateFileA, orig: &origNavCreateFileA},
		"GetFileAttributesW":   {hook: cbNavGetFileAttributesW, orig: &origNavGetFileAttributesW},
		"GetFileAttributesA":   {hook: cbNavGetFileAttributesA, orig: &origNavGetFileAttributesA},
		"GetFileAttributesExW": {hook: cbNavGetFileAttributesExW, orig: &origNavGetFileAttributesExW},
		"GetFileAttributesExA": {hook: cbNavGetFileAttributesExA, orig: &origNavGetFileAttributesExA},
	}
	for _, dll := range []string{"kernel32.dll", "api-ms-win-core-file-l1-1-0.dll", "api-ms-win-core-file-l1-2-0.dll"} {
		total += restoreModuleIAT(ocxModuleHandle, dll, fileReplacements)
	}
	return total
}
