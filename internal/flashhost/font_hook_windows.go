//go:build windows

package flashhost

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

// Mac-style font rendering enhancement for Flash64_19_0_0_162.ocx (0ms latency, zero SWF modification):
// Flash 19 requests GBK "宋体" via ANSI GDI32.dll!CreateFontIndirectA with PROOF_QUALITY (2),
// which hits Windows' legacy 1998 1-bit bitmap simsun.ttc and causes jagged / broken strokes under
// Classic DDTank's GlowFilter outlines. Intercepting CreateFontIndirectA/W in-process via PE64 IAT
// and remapping legacy CJK/sans faces to "Microsoft YaHei UI" with ANTIALIASED_QUALITY (4) +
// OUT_TT_ONLY_PRECIS (7) delivers crisp Retina-like vector text at 0.0ms input latency without
// ClearType RGB fringing or layout truncation.
//
// When disabled (FontEnhance=false in Settings), no GDI IAT patch is installed at all, preserving
// 100% original Windows SimSun pixel output for third-party color/pixel-matching utilities.

const (
	lfFaceSize          = 32
	defaultCharset      = 1
	outTTOnlyPrecis     = 7
	antialiasedQuality  = 4
	pageReadWrite       = 0x04
	replacementFontName = "Microsoft YaHei UI"
)

type logFontA struct {
	Height         int32
	Width          int32
	Escapement     int32
	Orientation    int32
	Weight         int32
	Italic         byte
	Underline      byte
	StrikeOut      byte
	CharSet        byte
	OutPrecision   byte
	ClipPrecision  byte
	Quality        byte
	PitchAndFamily byte
	FaceName       [lfFaceSize]byte
}

type logFontW struct {
	Height         int32
	Width          int32
	Escapement     int32
	Orientation    int32
	Weight         int32
	Italic         byte
	Underline      byte
	StrikeOut      byte
	CharSet        byte
	OutPrecision   byte
	ClipPrecision  byte
	Quality        byte
	PitchAndFamily byte
	FaceName       [lfFaceSize]uint16
}

var (
	modGdi32FH              = syscall.NewLazyDLL("gdi32.dll")
	procVirtualProtect      = modKernel32.NewProc("VirtualProtect")
	procCreateFontIndirectA = modGdi32FH.NewProc("CreateFontIndirectA")
	procCreateFontIndirectW = modGdi32FH.NewProc("CreateFontIndirectW")

	fontEnhanceEnabled atomic.Bool
	fontInstallOnce    sync.Once

	origCreateFontIndirectA uintptr
	origCreateFontIndirectW uintptr
	cbCreateFontIndirectA   uintptr
	cbCreateFontIndirectW   uintptr

	// GBK & UTF-8 / UTF-16 sequences for legacy Chinese bitmap fonts requested by Classic DDTank
	gbkSongTi     = []byte{0xCB, 0xCE, 0xCC, 0xE5}                                     // GBK 宋体
	gbkXinSongTi  = []byte{0xD0, 0xC2, 0xCB, 0xCE, 0xCC, 0xE5}                         // GBK 新宋体
	utf8SongTi    = []byte{0xE5, 0xAE, 0x8B, 0xE4, 0xBD, 0x93}                         // UTF-8 宋体
	utf8XinSongTi = []byte{0xE6, 0x96, 0xB0, 0xE5, 0xAE, 0x8B, 0xE4, 0xBD, 0x93}       // UTF-8 新宋体
	wideSongTi    = [2]uint16{0x5B8B, 0x4F53}                                          // UTF-16 宋体
	wideXinSongTi = [3]uint16{0x65B0, 0x5B8B, 0x4F53}                                  // UTF-16 新宋体
)

func init() {
	fontEnhanceEnabled.Store(true)
}

// SetFontEnhanceEnabled toggles the in-process Flash 19 Mac-style vector font enhancement.
func SetFontEnhanceEnabled(enabled bool) {
	fontEnhanceEnabled.Store(enabled)
}

func isASCIISpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

func equalFoldASCIIBytes(b []byte, lowerLiteral string) bool {
	if len(b) != len(lowerLiteral) {
		return false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerLiteral[i] {
			return false
		}
	}
	return true
}

func equalFoldASCIIWide(w []uint16, lowerLiteral string) bool {
	if len(w) != len(lowerLiteral) {
		return false
	}
	for i := 0; i < len(w); i++ {
		c := w[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != uint16(lowerLiteral[i]) {
			return false
		}
	}
	return true
}

func shouldRemapAnsiFace(raw []byte) bool {
	end := len(raw)
	for i, c := range raw {
		if c == 0 {
			end = i
			break
		}
	}
	raw = raw[:end]
	start := 0
	for start < len(raw) && isASCIISpaceByte(raw[start]) {
		start++
	}
	for end = len(raw); end > start && isASCIISpaceByte(raw[end-1]); end-- {
	}
	raw = raw[start:end]
	switch len(raw) {
	case 0:
		return false
	case 4:
		return bytes.Equal(raw, gbkSongTi)
	case 5:
		return equalFoldASCIIBytes(raw, "_sans") || equalFoldASCIIBytes(raw, "arial")
	case 6:
		return bytes.Equal(raw, gbkXinSongTi) || bytes.Equal(raw, utf8SongTi) ||
			equalFoldASCIIBytes(raw, "simsun") || equalFoldASCIIBytes(raw, "songti")
	case 7:
		return equalFoldASCIIBytes(raw, "nsimsun")
	case 9:
		return bytes.Equal(raw, utf8XinSongTi)
	default:
		return false
	}
}

func shouldRemapWideFace(raw []uint16) bool {
	end := len(raw)
	for i, c := range raw {
		if c == 0 {
			end = i
			break
		}
	}
	raw = raw[:end]
	start := 0
	for start < len(raw) && raw[start] <= 0x7F && isASCIISpaceByte(byte(raw[start])) {
		start++
	}
	for end = len(raw); end > start && raw[end-1] <= 0x7F && isASCIISpaceByte(byte(raw[end-1])); end-- {
	}
	raw = raw[start:end]
	switch len(raw) {
	case 0:
		return false
	case 2:
		return raw[0] == wideSongTi[0] && raw[1] == wideSongTi[1]
	case 3:
		return raw[0] == wideXinSongTi[0] && raw[1] == wideXinSongTi[1] && raw[2] == wideXinSongTi[2]
	case 5:
		return equalFoldASCIIWide(raw, "_sans") || equalFoldASCIIWide(raw, "arial")
	case 6:
		return equalFoldASCIIWide(raw, "simsun") || equalFoldASCIIWide(raw, "songti")
	case 7:
		return equalFoldASCIIWide(raw, "nsimsun")
	default:
		return false
	}
}

func hookedCreateFontIndirectA(lpLogFont uintptr) uintptr {
	callOrig := func(ptr uintptr) uintptr {
		if origCreateFontIndirectA != 0 {
			r, _, _ := syscall.SyscallN(origCreateFontIndirectA, ptr)
			return r
		}
		r, _, _ := procCreateFontIndirectA.Call(ptr)
		return r
	}
	if lpLogFont == 0 || !fontEnhanceEnabled.Load() {
		return callOrig(lpLogFont)
	}
	lf := *(*logFontA)(nativePtr(lpLogFont))
	lf.Quality = antialiasedQuality
	lf.OutPrecision = outTTOnlyPrecis
	if shouldRemapAnsiFace(lf.FaceName[:]) {
		for i := range lf.FaceName {
			lf.FaceName[i] = 0
		}
		copy(lf.FaceName[:lfFaceSize-1], replacementFontName)
		lf.CharSet = defaultCharset
	}
	return callOrig(uintptr(unsafe.Pointer(&lf)))
}

func hookedCreateFontIndirectW(lpLogFont uintptr) uintptr {
	callOrig := func(ptr uintptr) uintptr {
		if origCreateFontIndirectW != 0 {
			r, _, _ := syscall.SyscallN(origCreateFontIndirectW, ptr)
			return r
		}
		r, _, _ := procCreateFontIndirectW.Call(ptr)
		return r
	}
	if lpLogFont == 0 || !fontEnhanceEnabled.Load() {
		return callOrig(lpLogFont)
	}
	lf := *(*logFontW)(nativePtr(lpLogFont))
	lf.Quality = antialiasedQuality
	lf.OutPrecision = outTTOnlyPrecis
	if shouldRemapWideFace(lf.FaceName[:]) {
		for i := range lf.FaceName {
			lf.FaceName[i] = 0
		}
		for i := 0; i < len(replacementFontName) && i < lfFaceSize-1; i++ {
			lf.FaceName[i] = uint16(replacementFontName[i])
		}
		lf.CharSet = defaultCharset
	}
	return callOrig(uintptr(unsafe.Pointer(&lf)))
}

// InstallFlashFontIATHook patches ONLY the in-process PE64 IAT of Flash64_19_0_0_162.ocx for
// GDI32.dll!CreateFontIndirectA and CreateFontIndirectW to upgrade legacy bitmap SimSun fonts
// into smooth vector Microsoft YaHei UI with grayscale anti-aliasing (zero ClearType fringing).
func InstallFlashFontIATHook(ocxModuleHandle uintptr) (int, error) {
	if ocxModuleHandle == 0 {
		return 0, errors.New("nil OCX module handle")
	}

	fontInstallOnce.Do(func() {
		cbCreateFontIndirectA = syscall.NewCallback(hookedCreateFontIndirectA)
		cbCreateFontIndirectW = syscall.NewCallback(hookedCreateFontIndirectW)
	})

	count, err := patchModuleIAT(ocxModuleHandle, "gdi32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"CreateFontIndirectA": {hook: cbCreateFontIndirectA, orig: &origCreateFontIndirectA},
		"CreateFontIndirectW": {hook: cbCreateFontIndirectW, orig: &origCreateFontIndirectW},
	})
	if err != nil {
		return count, err
	}
	return count, nil
}

// RestoreFlashFontIATHook reverts the GDI32 font IAT entries patched on ocxModuleHandle.
func RestoreFlashFontIATHook(ocxModuleHandle uintptr) int {
	if ocxModuleHandle == 0 {
		return 0
	}
	return restoreModuleIAT(ocxModuleHandle, "gdi32.dll", map[string]struct {
		hook uintptr
		orig *uintptr
	}{
		"CreateFontIndirectA": {hook: cbCreateFontIndirectA, orig: &origCreateFontIndirectA},
		"CreateFontIndirectW": {hook: cbCreateFontIndirectW, orig: &origCreateFontIndirectW},
	})
}

// RestoreAllFlashIATHooks reverts every in-process IAT hook installed on Flash OCX before unload
// or process exit so DllMain(DLL_PROCESS_DETACH) cannot jump back into Go syscall callbacks.
func RestoreAllFlashIATHooks(ocxModuleHandle uintptr) int {
	if ocxModuleHandle == 0 {
		return 0
	}
	total := 0
	total += RestoreFlashFontIATHook(ocxModuleHandle)
	total += RestoreFlashNavIATHook(ocxModuleHandle)
	total += RestoreFlashPaintIATHook(ocxModuleHandle)
	total += RestoreFlashBgSyncIATHook(ocxModuleHandle)
	total += RestoreFlashSpeedIATHook(ocxModuleHandle)
	return total
}

// --- Pure Go PE64 In-Memory Import Table Parser & IAT Patcher ---

type imageImportDescriptor struct {
	OriginalFirstThunk uint32
	TimeDateStamp      uint32
	ForwarderChain     uint32
	Name               uint32
	FirstThunk         uint32
}

func readCStringAt(addr uintptr, maxLen int) string {
	b := unsafe.Slice((*byte)(nativePtr(addr)), maxLen)
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

func patchModuleIAT(base uintptr, targetDLL string, replacements map[string]struct {
	hook uintptr
	orig *uintptr
}) (int, error) {
	if *(*uint16)(nativePtr(base)) != 0x5A4D {
		return 0, errors.New("invalid PE DOS signature")
	}
	eLfanew := *(*int32)(nativePtr(base + 0x3C))
	if eLfanew <= 0 || eLfanew > 0x100000 {
		return 0, fmt.Errorf("invalid PE e_lfanew %d", eLfanew)
	}
	ntHdr := base + uintptr(eLfanew)
	if *(*uint32)(nativePtr(ntHdr)) != 0x00004550 {
		return 0, errors.New("invalid PE NT signature")
	}
	optHdr := ntHdr + 24
	magic := *(*uint16)(nativePtr(optHdr))
	if magic != 0x20B {
		return 0, fmt.Errorf("unsupported PE optional header magic 0x%X (need PE64)", magic)
	}

	sizeOfImage := uintptr(*(*uint32)(nativePtr(optHdr + 56)))
	if sizeOfImage < 0x1000 {
		return 0, fmt.Errorf("invalid PE SizeOfImage 0x%X", sizeOfImage)
	}

	importRVA := uintptr(*(*uint32)(nativePtr(optHdr + 120)))
	importSize := uintptr(*(*uint32)(nativePtr(optHdr + 124)))
	if importRVA == 0 || importSize == 0 {
		return 0, errors.New("PE module has no import directory")
	}
	if importRVA >= sizeOfImage {
		return 0, fmt.Errorf("import directory RVA 0x%X outside image size 0x%X", importRVA, sizeOfImage)
	}

	patched := 0
	descSize := unsafe.Sizeof(imageImportDescriptor{})
	for off := uintptr(0); off+descSize <= importSize && importRVA+off+descSize <= sizeOfImage; off += descSize {
		desc := (*imageImportDescriptor)(nativePtr(base + importRVA + off))
		if desc.Name == 0 || desc.FirstThunk == 0 {
			break
		}
		if uintptr(desc.Name) >= sizeOfImage || uintptr(desc.FirstThunk) >= sizeOfImage {
			continue
		}
		dllName := readCStringAt(base+uintptr(desc.Name), 256)
		if !strings.EqualFold(dllName, targetDLL) {
			continue
		}

		// After LoadLibraryW resolves imports, FirstThunk holds 64-bit absolute function addresses, NOT RVAs.
		// Never fall back to FirstThunk when OriginalFirstThunk == 0, or dereferencing base+VA will AV-crash.
		origThunkRVA := uintptr(desc.OriginalFirstThunk)
		if origThunkRVA == 0 || origThunkRVA >= sizeOfImage {
			continue
		}
		firstThunkRVA := uintptr(desc.FirstThunk)

		for idx := uintptr(0); origThunkRVA+idx+8 <= sizeOfImage && firstThunkRVA+idx+8 <= sizeOfImage; idx += 8 {
			intVal := *(*uint64)(nativePtr(base + origThunkRVA + idx))
			iatSlot := base + firstThunkRVA + idx
			if intVal == 0 {
				break
			}
			if (intVal & (1 << 63)) != 0 {
				continue
			}
			if intVal+2 >= uint64(sizeOfImage) {
				continue
			}
			fnName := readCStringAt(base+uintptr(intVal)+2, 256)
			rep, ok := replacements[fnName]
			if !ok {
				continue
			}

			currentFn := *(*uintptr)(nativePtr(iatSlot))
			if currentFn == rep.hook {
				patched++
				continue
			}
			var oldProt uint32
			r, _, lastErr := procVirtualProtect.Call(iatSlot, 8, pageReadWrite, uintptr(unsafe.Pointer(&oldProt)))
			if r == 0 {
				return patched, fmt.Errorf("VirtualProtect(%s) failed: %v", fnName, lastErr)
			}
			if rep.orig != nil && *rep.orig == 0 {
				*rep.orig = currentFn
			}
			*(*uintptr)(nativePtr(iatSlot)) = rep.hook
			var dummy uint32
			procVirtualProtect.Call(iatSlot, 8, uintptr(oldProt), uintptr(unsafe.Pointer(&dummy)))
			patched++
		}
	}
	return patched, nil
}

func restoreModuleIAT(base uintptr, targetDLL string, replacements map[string]struct {
	hook uintptr
	orig *uintptr
}) int {
	if base == 0 || *(*uint16)(nativePtr(base)) != 0x5A4D {
		return 0
	}
	eLfanew := *(*int32)(nativePtr(base + 0x3C))
	if eLfanew <= 0 || eLfanew > 0x100000 {
		return 0
	}
	ntHdr := base + uintptr(eLfanew)
	if *(*uint32)(nativePtr(ntHdr)) != 0x00004550 {
		return 0
	}
	optHdr := ntHdr + 24
	if *(*uint16)(nativePtr(optHdr)) != 0x20B {
		return 0
	}
	sizeOfImage := uintptr(*(*uint32)(nativePtr(optHdr + 56)))
	if sizeOfImage < 0x1000 {
		return 0
	}
	importRVA := uintptr(*(*uint32)(nativePtr(optHdr + 120)))
	importSize := uintptr(*(*uint32)(nativePtr(optHdr + 124)))
	if importRVA == 0 || importSize == 0 || importRVA >= sizeOfImage {
		return 0
	}

	restored := 0
	descSize := unsafe.Sizeof(imageImportDescriptor{})
	for off := uintptr(0); off+descSize <= importSize && importRVA+off+descSize <= sizeOfImage; off += descSize {
		desc := (*imageImportDescriptor)(nativePtr(base + importRVA + off))
		if desc.Name == 0 || desc.FirstThunk == 0 {
			break
		}
		if uintptr(desc.Name) >= sizeOfImage || uintptr(desc.FirstThunk) >= sizeOfImage {
			continue
		}
		dllName := readCStringAt(base+uintptr(desc.Name), 256)
		if !strings.EqualFold(dllName, targetDLL) {
			continue
		}

		origThunkRVA := uintptr(desc.OriginalFirstThunk)
		if origThunkRVA == 0 || origThunkRVA >= sizeOfImage {
			continue
		}
		firstThunkRVA := uintptr(desc.FirstThunk)

		for idx := uintptr(0); origThunkRVA+idx+8 <= sizeOfImage && firstThunkRVA+idx+8 <= sizeOfImage; idx += 8 {
			intVal := *(*uint64)(nativePtr(base + origThunkRVA + idx))
			iatSlot := base + firstThunkRVA + idx
			if intVal == 0 {
				break
			}
			if (intVal & (1 << 63)) != 0 {
				continue
			}
			if intVal+2 >= uint64(sizeOfImage) {
				continue
			}
			fnName := readCStringAt(base+uintptr(intVal)+2, 256)
			rep, ok := replacements[fnName]
			if !ok || rep.hook == 0 || rep.orig == nil || *rep.orig == 0 {
				continue
			}

			currentFn := *(*uintptr)(nativePtr(iatSlot))
			if currentFn != rep.hook {
				continue
			}
			var oldProt uint32
			r, _, _ := procVirtualProtect.Call(iatSlot, 8, pageReadWrite, uintptr(unsafe.Pointer(&oldProt)))
			if r == 0 {
				continue
			}
			*(*uintptr)(nativePtr(iatSlot)) = *rep.orig
			var dummy uint32
			procVirtualProtect.Call(iatSlot, 8, uintptr(oldProt), uintptr(unsafe.Pointer(&dummy)))
			restored++
		}
	}
	return restored
}
