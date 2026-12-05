//go:build windows

package runtime

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows/registry"
)

const shockwaveFlashInprocSubkey = `SOFTWARE\Classes\CLSID\{D27CDB6E-AE6D-11cf-96B8-444553540000}\InprocServer32`

var (
	modVersion                 = syscall.NewLazyDLL("version.dll")
	procGetFileVersionInfoSize = modVersion.NewProc("GetFileVersionInfoSizeW")
	procGetFileVersionInfo     = modVersion.NewProc("GetFileVersionInfoW")
	procVerQueryValue          = modVersion.NewProc("VerQueryValueW")
)

func readOCXVersion(path string) string {
	if ver := readPEFixedFileVersion(path); ver != "" {
		return ver
	}
	return parseVersionFromFilename(path)
}

func readPEFixedFileVersion(path string) string {
	p16, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return ""
	}
	var handle uint32
	sz, _, _ := procGetFileVersionInfoSize.Call(uintptr(unsafe.Pointer(p16)), uintptr(unsafe.Pointer(&handle)))
	if sz == 0 || sz > 2*1024*1024 {
		return ""
	}
	buf := make([]byte, sz)
	r, _, _ := procGetFileVersionInfo.Call(uintptr(unsafe.Pointer(p16)), 0, sz, uintptr(unsafe.Pointer(&buf[0])))
	if r == 0 {
		return ""
	}
	sub, _ := syscall.UTF16PtrFromString(`\`)
	var infoPtr uintptr
	var infoLen uint32
	r, _, _ = procVerQueryValue.Call(
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(sub)),
		uintptr(unsafe.Pointer(&infoPtr)),
		uintptr(unsafe.Pointer(&infoLen)),
	)
	if r == 0 || infoPtr == 0 || infoLen < 52 {
		return ""
	}
	fixed := unsafe.Slice((*byte)(unsafe.Pointer(infoPtr)), 52)
	sig := binary.LittleEndian.Uint32(fixed[0:4])
	if sig != 0xFEEF04BD {
		return ""
	}
	ms := binary.LittleEndian.Uint32(fixed[8:12])
	ls := binary.LittleEndian.Uint32(fixed[12:16])
	return fmt.Sprintf("%d.%d.%d.%d", ms>>16, ms&0xFFFF, ls>>16, ls&0xFFFF)
}

func discoverSystemOCXCandidates() []OCXCandidate {
	type sysItem struct {
		path      string
		ver       string
		isRegDef  bool
	}
	seen := make(map[string]int)
	var items []sysItem

	addCandidate := func(rawPath string, isRegDef bool) {
		p := cleanExistingPath(rawPath)
		if p == "" {
			return
		}
		if err := ValidateOCXFile(p); err != nil {
			return
		}
		key := strings.ToLower(p)
		if idx, exists := seen[key]; exists {
			if isRegDef {
				items[idx].isRegDef = true
			}
			return
		}
		seen[key] = len(items)
		items = append(items, sysItem{
			path:     p,
			ver:      readOCXVersion(p),
			isRegDef: isRegDef,
		})
	}

	// 1. Check 64-bit Windows COM CLSID registration (HKCU overrides HKLM).
	for _, root := range []registry.Key{registry.CURRENT_USER, registry.LOCAL_MACHINE} {
		k, err := registry.OpenKey(root, shockwaveFlashInprocSubkey, registry.QUERY_VALUE|registry.WOW64_64KEY)
		if err != nil {
			continue
		}
		val, _, err := k.GetStringValue("")
		_ = k.Close()
		if err == nil {
			if expanded, exErr := registry.ExpandString(val); exErr == nil && strings.TrimSpace(expanded) != "" {
				val = expanded
			}
			addCandidate(val, true)
		}
	}

	// 2. Scan native 64-bit %SystemRoot%\System32\Macromed\Flash\*.ocx.
	winDir := strings.TrimSpace(os.Getenv("SystemRoot"))
	if winDir == "" {
		winDir = strings.TrimSpace(os.Getenv("WINDIR"))
	}
	if winDir != "" {
		flashDir := filepath.Join(winDir, "System32", "Macromed", "Flash")
		if entries, err := os.ReadDir(flashDir); err == nil {
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				if strings.HasSuffix(strings.ToLower(ent.Name()), ".ocx") {
					addCandidate(filepath.Join(flashDir, ent.Name()), false)
				}
			}
		}
	}

	sort.SliceStable(items, func(i, j int) bool {
		if items[i].isRegDef != items[j].isRegDef {
			return items[i].isRegDef
		}
		if c := compareVersionQuad(items[i].ver, items[j].ver); c != 0 {
			return c > 0
		}
		return strings.ToLower(items[i].path) < strings.ToLower(items[j].path)
	})

	out := make([]OCXCandidate, 0, len(items))
	for _, it := range items {
		labelVer := it.ver
		if labelVer == "" {
			labelVer = filepath.Base(it.path)
		} else {
			labelVer = "Flash " + labelVer
		}
		suffix := "系统目录"
		if it.isRegDef {
			suffix = "系统默认"
		}
		out = append(out, OCXCandidate{
			ID:      "system:" + strings.ToLower(it.path),
			Source:  "system",
			Label:   fmt.Sprintf("系统级 %s（%s）", labelVer, suffix),
			Path:    it.path,
			Version: it.ver,
		})
	}
	return out
}

func cleanExistingPath(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.Trim(s, `"'`)
	if s == "" {
		return ""
	}
	if abs, err := filepath.Abs(s); err == nil {
		s = abs
	}
	return filepath.Clean(s)
}
