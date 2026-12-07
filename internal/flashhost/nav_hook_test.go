//go:build windows

package flashhost

import (
	"os"
	"path/filepath"
	"strings"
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
	if n < 6 {
		t.Fatalf("expected >= 6 patched nav+mms IAT entries (urlmon+shell32+kernel32), got %d", n)
	}
	if origHlinkSimpleNavigateToMoniker == 0 {
		t.Fatalf("expected non-zero origHlinkSimpleNavigateToMoniker")
	}
	if origShellExecuteW == 0 {
		t.Fatalf("expected non-zero origShellExecuteW")
	}
	if origNavCreateFileW == 0 || origNavGetFileAttributesW == 0 {
		t.Fatalf("expected non-zero kernel32 mms.cfg hooks (CreateFileW=0x%X GetFileAttributesW=0x%X)", origNavCreateFileW, origNavGetFileAttributesW)
	}
	t.Logf("Successfully patched %d nav+mms IAT entries", n)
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

func TestHookedShellExecuteAndHlinkStringVariants(t *testing.T) {
	if unsafe.Sizeof(shellExecuteInfo{}) != 112 {
		t.Fatalf("shellExecuteInfo size = %d, want 112 (Windows x64 ABI)", unsafe.Sizeof(shellExecuteInfo{}))
	}

	var calls []string
	navOverrideMu.Lock()
	prev := navOverrideFn
	navOverrideFn = func(u, tgt string) bool {
		calls = append(calls, u+"|"+tgt)
		return true
	}
	navOverrideMu.Unlock()
	defer func() {
		navOverrideMu.Lock()
		navOverrideFn = prev
		navOverrideMu.Unlock()
	}()

	// 1. HlinkSimpleNavigateToString
	u1, _ := syscall.UTF16PtrFromString("https://www.wan.com/pay.html")
	t1, _ := syscall.UTF16PtrFromString("_blank")
	if r := hookedHlinkSimpleNavigateToString(uintptr(unsafe.Pointer(u1)), 0, uintptr(unsafe.Pointer(t1)), 0, 0, 0, 0, 0); r != sOK {
		t.Fatalf("HlinkSimpleNavigateToString returned 0x%X, want S_OK", uint32(r))
	}

	// 2. HlinkNavigateString
	if r := hookedHlinkNavigateString(0, uintptr(unsafe.Pointer(u1))); r != sOK {
		t.Fatalf("HlinkNavigateString returned 0x%X, want S_OK", uint32(r))
	}

	// 3. ShellExecuteW direct URL
	openW, _ := syscall.UTF16PtrFromString("open")
	payW, _ := syscall.UTF16PtrFromString("http://www.wan.com/pay")
	if r := hookedShellExecuteW(0, uintptr(unsafe.Pointer(openW)), uintptr(unsafe.Pointer(payW)), 0, 0, 1); r <= 32 {
		t.Fatalf("ShellExecuteW returned %d, want > 32", r)
	}

	// 4. ShellExecuteA direct URL
	openA := append([]byte("open"), 0)
	payA := append([]byte("http://www.wan.com/pay"), 0)
	if r := hookedShellExecuteA(0, uintptr(unsafe.Pointer(&openA[0])), uintptr(unsafe.Pointer(&payA[0])), 0, 0, 1); r <= 32 {
		t.Fatalf("ShellExecuteA returned %d, want > 32", r)
	}

	// 5. ShellExecuteExW browser + URL param
	browserW, _ := syscall.UTF16PtrFromString(`C:\Program Files\Internet Explorer\iexplore.exe`)
	sei := shellExecuteInfo{
		CbSize:       uint32(unsafe.Sizeof(shellExecuteInfo{})),
		LpVerb:       uintptr(unsafe.Pointer(openW)),
		LpFile:       uintptr(unsafe.Pointer(browserW)),
		LpParameters: uintptr(unsafe.Pointer(payW)),
	}
	if r := hookedShellExecuteExW(uintptr(unsafe.Pointer(&sei))); r != 1 {
		t.Fatalf("ShellExecuteExW returned %d, want 1", r)
	}
	if sei.HInstApp <= 32 {
		t.Fatalf("ShellExecuteExW HInstApp = %d, want > 32", sei.HInstApp)
	}

	if len(calls) != 5 {
		t.Fatalf("expected 5 intercepted nav calls, got %d: %v", len(calls), calls)
	}

	// Non-http / non-open verbs must NOT match extractShellExecHTTPURL.
	if got := extractShellExecHTTPURL("edit", "http://www.wan.com/pay", ""); got != "" {
		t.Fatalf("unexpected match for edit verb: %q", got)
	}
	if got := extractShellExecHTTPURL("open", `C:\Windows\notepad.exe`, "notes.txt"); got != "" {
		t.Fatalf("unexpected match for local exe: %q", got)
	}
}

func TestMMSCompatConfigPathAndContent(t *testing.T) {
	positives := []string{
		`C:\Windows\System32\Macromed\Flash\mms.cfg`,
		`C:\Windows\SysWOW64\Macromed\Flash\mms.cfg`,
		`\\?\C:\Windows\system32\macromed\flash\MMS.CFG`,
		`C:\Users\Demo\AppData\Local\Macromedia\Flash Player\mms.cfg`,
		`C:/Windows/System32/Macromed/Flash/mms.cfg`,
	}
	for _, p := range positives {
		if !isFlashMMSConfigPath(p) {
			t.Fatalf("expected isFlashMMSConfigPath(%q) == true", p)
		}
		u16, _ := syscall.UTF16PtrFromString(p)
		if !hasMMSCfgSuffixW(uintptr(unsafe.Pointer(u16))) {
			t.Fatalf("expected hasMMSCfgSuffixW(%q) == true", p)
		}
		ansi := append([]byte(p), 0)
		if !hasMMSCfgSuffixA(uintptr(unsafe.Pointer(&ansi[0]))) {
			t.Fatalf("expected hasMMSCfgSuffixA(%q) == true", p)
		}
	}

	negatives := []string{
		`C:\Windows\System32\Macromed\Flash\Flash64_34_0_0_384.ocx`,
		`C:\Temp\mms.cfg`,
		`C:\Users\Demo\Desktop\mms.cfg`,
		"",
	}
	for _, p := range negatives {
		if isFlashMMSConfigPath(p) {
			t.Fatalf("expected isFlashMMSConfigPath(%q) == false", p)
		}
	}

	// 1. Missing mms.cfg -> minimal single directive (must NOT add EnableAllowList).
	emptyOut := string(ensureMMSCompatConfigContent(nil))
	if emptyOut != "EnableInsecureActiveXNavigateToURL=1\r\n" {
		t.Fatalf("unexpected empty mms compat content: %q", emptyOut)
	}

	// 2. Existing mms.cfg with UTF-8 BOM, user settings, and explicit =0 -> preserve user lines and flip to =1.
	existing := append([]byte{0xEF, 0xBB, 0xBF}, []byte("SilentAutoUpdateEnable=0\r\nEOLUninstallDisable=1\r\nEnableInsecureActiveXNavigateToURL = 0\r\n")...)
	merged := string(ensureMMSCompatConfigContent(existing))
	if !strings.Contains(merged, "SilentAutoUpdateEnable=0\r\n") || !strings.Contains(merged, "EOLUninstallDisable=1\r\n") {
		t.Fatalf("lost existing user mms.cfg directives: %q", merged)
	}
	if strings.Contains(merged, "= 0") || !strings.Contains(merged, "EnableInsecureActiveXNavigateToURL=1\r\n") {
		t.Fatalf("failed to override EnableInsecureActiveXNavigateToURL to 1: %q", merged)
	}
	if strings.Contains(merged, "EnableAllowList") {
		t.Fatalf("must never inject EnableAllowList into mms.cfg: %q", merged)
	}
}

func TestMMSCompatFileHooksEndToEnd(t *testing.T) {
	// Simulate a non-existent Flash mms.cfg path inside a temp directory matching \Macromed\Flash\mms.cfg.
	fakeMMS := filepath.Join(t.TempDir(), "Macromed", "Flash", "mms.cfg")
	fakeW, _ := syscall.UTF16PtrFromString(fakeMMS)

	// 1. GetFileAttributesW must succeed (not INVALID_FILE_ATTRIBUTES) even though fakeMMS does not exist on disk.
	attrs := hookedNavGetFileAttributesW(uintptr(unsafe.Pointer(fakeW)))
	const invalidFileAttrs = ^uintptr(0) & 0xFFFFFFFF
	if attrs == invalidFileAttrs {
		t.Fatalf("hookedNavGetFileAttributesW failed for virtualized missing mms.cfg")
	}

	// 2. CreateFileW read-only open must return a valid handle containing EnableInsecureActiveXNavigateToURL=1.
	const genericRead = 0x80000000
	const fileShareRead = 0x00000001
	const invalidHandle = ^uintptr(0)
	h := hookedNavCreateFileW(uintptr(unsafe.Pointer(fakeW)), genericRead, fileShareRead, 0, navOpenExisting, 0, 0)
	if h == 0 || h == invalidHandle {
		t.Fatalf("hookedNavCreateFileW returned invalid handle: 0x%X", h)
	}
	var buf [256]byte
	var nRead uint32
	err := syscall.ReadFile(syscall.Handle(h), buf[:], &nRead, nil)
	_ = syscall.CloseHandle(syscall.Handle(h))
	if err != nil {
		t.Fatalf("ReadFile on virtualized mms.cfg failed: %v", err)
	}
	got := string(buf[:nRead])
	if !strings.Contains(got, "EnableInsecureActiveXNavigateToURL=1") {
		t.Fatalf("virtualized mms.cfg missing directive, got %q", got)
	}

	// 3. Verify existing mms.cfg with custom directives is merged cleanly via CreateFileA too.
	fakeDir := filepath.Join(t.TempDir(), "Macromed", "Flash")
	if err := os.MkdirAll(fakeDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	fakeExisting := filepath.Join(fakeDir, "mms.cfg")
	if err := os.WriteFile(fakeExisting, []byte("AutoUpdateDisable=1\r\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	ansiPath := append([]byte(fakeExisting), 0)
	hA := hookedNavCreateFileA(uintptr(unsafe.Pointer(&ansiPath[0])), genericRead, fileShareRead, 0, navOpenExisting, 0, 0)
	if hA == 0 || hA == invalidHandle {
		t.Fatalf("hookedNavCreateFileA returned invalid handle: 0x%X", hA)
	}
	nRead = 0
	err = syscall.ReadFile(syscall.Handle(hA), buf[:], &nRead, nil)
	_ = syscall.CloseHandle(syscall.Handle(hA))
	if err != nil {
		t.Fatalf("ReadFile(CreateFileA) failed: %v", err)
	}
	gotA := string(buf[:nRead])
	if !strings.Contains(gotA, "AutoUpdateDisable=1") || !strings.Contains(gotA, "EnableInsecureActiveXNavigateToURL=1") {
		t.Fatalf("merged mms.cfg unexpected: %q", gotA)
	}

	// 4. Verify redactNavURLForLog strips query parameters and tokens.
	redacted := redactNavURLForLog("https://www.wan.com/pay.html?token=secret123&user=demo")
	if redacted != "https://www.wan.com/pay.html" {
		t.Fatalf("redactNavURLForLog leaked query: %q", redacted)
	}
}
