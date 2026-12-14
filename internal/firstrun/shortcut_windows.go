//go:build windows

package firstrun

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ShortcutSpec describes a Windows Shell Link (.lnk) file.
type ShortcutSpec struct {
	LinkPath    string
	TargetPath  string
	WorkingDir  string
	Description string
	IconPath    string
	IconIndex   int32
}

type comGUIDFR struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type iShellLinkWVtbl struct {
	QueryInterface      uintptr // 0
	AddRef              uintptr // 1
	Release             uintptr // 2
	GetPath             uintptr // 3
	GetIDList           uintptr // 4
	SetIDList           uintptr // 5
	GetDescription      uintptr // 6
	SetDescription      uintptr // 7
	GetWorkingDirectory uintptr // 8
	SetWorkingDirectory uintptr // 9
	GetArguments        uintptr // 10
	SetArguments        uintptr // 11
	GetHotkey           uintptr // 12
	SetHotkey           uintptr // 13
	GetShowCmd          uintptr // 14
	SetShowCmd          uintptr // 15
	GetIconLocation     uintptr // 16
	SetIconLocation     uintptr // 17
	SetRelativePath     uintptr // 18
	Resolve             uintptr // 19
	SetPath             uintptr // 20
}

type iShellLinkW struct {
	vtbl *iShellLinkWVtbl
}

type iPersistFileVtbl struct {
	QueryInterface uintptr // 0
	AddRef         uintptr // 1
	Release        uintptr // 2
	GetClassID     uintptr // 3
	IsDirty        uintptr // 4
	Load           uintptr // 5
	Save           uintptr // 6
	SaveCompleted  uintptr // 7
	GetCurFile     uintptr // 8
}

type iPersistFile struct {
	vtbl *iPersistFileVtbl
}

var (
	procCoInitializeExFR   = modOle32FR.NewProc("CoInitializeEx")
	procCoUninitializeFR   = modOle32FR.NewProc("CoUninitialize")
	procCoCreateInstanceFR = modOle32FR.NewProc("CoCreateInstance")

	clsidShellLink  = comGUIDFR{0x00021401, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIShellLinkW  = comGUIDFR{0x000214F9, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
	iidIPersistFile = comGUIDFR{0x0000010B, 0x0000, 0x0000, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}
)

const (
	coInitApartmentFR  = 0x2
	clsCtxInprocFR     = 0x1
	hrRPCChangedModeFR = 0x80010106
)

func runOnSTAThread(fn func() error) error {
	errCh := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		hr, _, _ := procCoInitializeExFR.Call(0, coInitApartmentFR)
		switch uint32(hr) {
		case 0, 1: // S_OK, S_FALSE
			defer procCoUninitializeFR.Call()
		case hrRPCChangedModeFR:
			errCh <- errors.New("COM STA 初始化冲突")
			return
		default:
			errCh <- fmt.Errorf("COM 初始化失败 (0x%08x)", uint32(hr))
			return
		}
		errCh <- fn()
	}()
	return <-errCh
}

// CreateShortcut creates a standard Windows .lnk file using pure Go COM IShellLinkW + IPersistFile
// with zero external scripting/shell subprocesses.
func CreateShortcut(spec ShortcutSpec) error {
	linkPath := strings.TrimSpace(spec.LinkPath)
	targetPath := strings.TrimSpace(spec.TargetPath)
	if linkPath == "" || targetPath == "" {
		return errors.New("快捷方式路径或目标程序路径不能为空")
	}
	if err := os.MkdirAll(filepath.Dir(linkPath), 0o755); err != nil {
		return fmt.Errorf("创建快捷方式目录失败: %w", err)
	}
	workDir := strings.TrimSpace(spec.WorkingDir)
	if workDir == "" {
		workDir = filepath.Dir(targetPath)
	}
	iconPath := strings.TrimSpace(spec.IconPath)
	if iconPath == "" {
		iconPath = targetPath
	}

	return runOnSTAThread(func() error {
		var link *iShellLinkW
		hr, _, _ := procCoCreateInstanceFR.Call(
			uintptr(unsafe.Pointer(&clsidShellLink)),
			0,
			clsCtxInprocFR,
			uintptr(unsafe.Pointer(&iidIShellLinkW)),
			uintptr(unsafe.Pointer(&link)),
		)
		if int32(hr) < 0 || link == nil || link.vtbl == nil {
			return fmt.Errorf("创建 ShellLink 实例失败 (0x%08x)", uint32(hr))
		}
		defer syscall.SyscallN(link.vtbl.Release, uintptr(unsafe.Pointer(link)))

		tPtr, err := windows.UTF16PtrFromString(targetPath)
		if err != nil {
			return err
		}
		if hr, _, _ := syscall.SyscallN(link.vtbl.SetPath, uintptr(unsafe.Pointer(link)), uintptr(unsafe.Pointer(tPtr))); int32(hr) < 0 {
			return fmt.Errorf("设置快捷方式目标失败 (0x%08x)", uint32(hr))
		}

		wPtr, err := windows.UTF16PtrFromString(workDir)
		if err != nil {
			return err
		}
		if hr, _, _ := syscall.SyscallN(link.vtbl.SetWorkingDirectory, uintptr(unsafe.Pointer(link)), uintptr(unsafe.Pointer(wPtr))); int32(hr) < 0 {
			return fmt.Errorf("设置快捷方式工作目录失败 (0x%08x)", uint32(hr))
		}

		iPtr, err := windows.UTF16PtrFromString(iconPath)
		if err != nil {
			return err
		}
		if hr, _, _ := syscall.SyscallN(link.vtbl.SetIconLocation, uintptr(unsafe.Pointer(link)), uintptr(unsafe.Pointer(iPtr)), uintptr(spec.IconIndex)); int32(hr) < 0 {
			return fmt.Errorf("设置快捷方式图标失败 (0x%08x)", uint32(hr))
		}

		if desc := strings.TrimSpace(spec.Description); desc != "" {
			if dPtr, dErr := windows.UTF16PtrFromString(desc); dErr == nil {
				_, _, _ = syscall.SyscallN(link.vtbl.SetDescription, uintptr(unsafe.Pointer(link)), uintptr(unsafe.Pointer(dPtr)))
			}
		}

		var pf *iPersistFile
		hr, _, _ = syscall.SyscallN(
			link.vtbl.QueryInterface,
			uintptr(unsafe.Pointer(link)),
			uintptr(unsafe.Pointer(&iidIPersistFile)),
			uintptr(unsafe.Pointer(&pf)),
		)
		if int32(hr) < 0 || pf == nil || pf.vtbl == nil {
			return fmt.Errorf("获取 IPersistFile 失败 (0x%08x)", uint32(hr))
		}
		defer syscall.SyscallN(pf.vtbl.Release, uintptr(unsafe.Pointer(pf)))

		lPtr, err := windows.UTF16PtrFromString(linkPath)
		if err != nil {
			return err
		}
		hr, _, _ = syscall.SyscallN(pf.vtbl.Save, uintptr(unsafe.Pointer(pf)), uintptr(unsafe.Pointer(lPtr)), 1)
		if int32(hr) < 0 {
			return fmt.Errorf("保存快捷方式失败 (0x%08x)", uint32(hr))
		}
		return nil
	})
}
