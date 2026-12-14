//go:build windows

package firstrun

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	appruntime "ddt-hub/internal/runtime"
	"golang.org/x/sys/windows"
)

const (
	driveFixed         = 3
	fileReadOnlyVolume = 0x00080000
)

var (
	modKernel32FR = syscall.NewLazyDLL("kernel32.dll")
	modOle32FR    = syscall.NewLazyDLL("ole32.dll")

	procGetLogicalDrivesFR = modKernel32FR.NewProc("GetLogicalDrives")
	procGetDriveTypeWFR    = modKernel32FR.NewProc("GetDriveTypeW")
	procGetVolumeInfoWFR   = modKernel32FR.NewProc("GetVolumeInformationW")
)

func resolveKnownFolder(id *windows.KNOWNFOLDERID) string {
	p, err := windows.KnownFolderPath(id, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return ""
	}
	return filepath.Clean(p)
}

// DetectKnownUserDirs queries Windows Known Folders without touching the filesystem.
func DetectKnownUserDirs() KnownUserDirs {
	localApp := resolveKnownFolder(windows.FOLDERID_LocalAppData)
	if localApp == "" {
		localApp = strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
	}
	return KnownUserDirs{
		Desktop:      resolveKnownFolder(windows.FOLDERID_Desktop),
		Downloads:    resolveKnownFolder(windows.FOLDERID_Downloads),
		Programs:     resolveKnownFolder(windows.FOLDERID_Programs),
		LocalAppData: localApp,
		Temp:         filepath.Clean(os.TempDir()),
	}
}

// EnumerateFixedDrives inspects all local fixed volumes strictly read-only (zero disk writes).
func EnumerateFixedDrives() []DriveCandidate {
	mask, _, _ := procGetLogicalDrivesFR.Call()
	if mask == 0 {
		return nil
	}
	sysDrive := strings.ToUpper(strings.TrimSpace(os.Getenv("SystemDrive")))
	if len(sysDrive) < 2 {
		sysDrive = "C:"
	} else {
		sysDrive = sysDrive[:2]
	}

	var out []DriveCandidate
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		letter := string(rune('A' + i))
		root := letter + `:\`
		rootPtr, err := windows.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		dt, _, _ := procGetDriveTypeWFR.Call(uintptr(unsafe.Pointer(rootPtr)))
		if dt != driveFixed {
			continue
		}
		free, freeErr := appruntime.DiskFreeBytes(root)
		if freeErr != nil {
			continue
		}
		writable := true
		var fsFlags uint32
		ok, _, _ := procGetVolumeInfoWFR.Call(
			uintptr(unsafe.Pointer(rootPtr)),
			0, 0, 0, 0,
			uintptr(unsafe.Pointer(&fsFlags)),
			0, 0,
		)
		if ok != 0 && fsFlags&fileReadOnlyVolume != 0 {
			writable = false
		}
		out = append(out, DriveCandidate{
			Root:      root,
			Letter:    letter,
			FreeBytes: free,
			IsSystem:  strings.EqualFold(letter+":", sysDrive),
			Writable:  writable,
		})
	}
	return out
}
