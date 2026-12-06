//go:build windows

package diaglog

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	exceptionContinueSearch           = 0
	getModuleHandleExFlagUnchangedRef = 0x00000002
	getModuleHandleExFlagFromAddress  = 0x00000004
	fileAppendData                    = 0x00000004
	fileShareRead                     = 0x00000001
	fileShareWrite                    = 0x00000002
	fileShareDelete                   = 0x00000004
	openAlways                        = 4
	fileAttributeNormal               = 0x00000080
	stdErrorHandleDL                  = ^uintptr(11) // -12 (STD_ERROR_HANDLE)
)

type exceptionPointers struct {
	ExceptionRecord *exceptionRecord
	ContextRecord   uintptr
}

type exceptionRecord struct {
	ExceptionCode        uint32
	ExceptionFlags       uint32
	ExceptionRecord      *exceptionRecord
	ExceptionAddress     uintptr
	NumberParameters     uint32
	_                    uint32
	ExceptionInformation [15]uintptr
}

var (
	modKernel32DL                 = syscall.NewLazyDLL("kernel32.dll")
	procSetUnhandledExceptionFilt = modKernel32DL.NewProc("SetUnhandledExceptionFilter")
	procGetStdHandleDL            = modKernel32DL.NewProc("GetStdHandle")
	procSetStdHandleDL            = modKernel32DL.NewProc("SetStdHandle")
	procGetHandleInformationDL    = modKernel32DL.NewProc("GetHandleInformation")
	procGetFileTypeDL             = modKernel32DL.NewProc("GetFileType")
	procGetModuleHandleExW        = modKernel32DL.NewProc("GetModuleHandleExW")
	procGetModuleFileNameW        = modKernel32DL.NewProc("GetModuleFileNameW")
	procCreateFileW               = modKernel32DL.NewProc("CreateFileW")
	procWriteFile                 = modKernel32DL.NewProc("WriteFile")
	procCloseHandleDL             = modKernel32DL.NewProc("CloseHandle")

	breadcrumbVal atomic.Value

	sehOnce     sync.Once
	sehCrashPtr *uint16
	sehRole     string
	sehCallback uintptr
	sehHandling atomic.Bool
)

// SetBreadcrumb records the most recent execution milestone for crash attribution.
func SetBreadcrumb(stage string) {
	breadcrumbVal.Store(stage)
}

// CurrentBreadcrumb returns the most recent recorded execution milestone.
func CurrentBreadcrumb() string {
	if v, ok := breadcrumbVal.Load().(string); ok && v != "" {
		return v
	}
	return "unknown"
}

func isValidWinHandle(h uintptr) bool {
	if h == 0 || h == ^uintptr(0) {
		return false
	}
	var flags uint32
	if r, _, _ := procGetHandleInformationDL.Call(h, uintptr(unsafe.Pointer(&flags))); r == 0 {
		return false
	}
	ft, _, _ := procGetFileTypeDL.Call(h)
	return ft != 0
}

// bindInvalidStdErrToCrashFile redirects Windows STD_ERROR_HANDLE to crashPath ONLY when the process
// has no valid stderr handle (the normal case for -H=windowsgui executables launched from Explorer).
// Go's runtime.winthrow() writes native Windows DLL crash traces (Exception 0x..., PC, goroutine stacks,
// and registers) via write1(2) -> GetStdHandle(STD_ERROR_HANDLE) while skipping debug.SetCrashOutput's
// crashFD because winthrow does not increment g0.m.dying. Binding STD_ERROR_HANDLE to a non-inheritable
// append handle on crash.log ensures those native crash dumps are captured with zero callback overhead.
func bindInvalidStdErrToCrashFile(crashPtr *uint16) {
	if crashPtr == nil {
		return
	}
	cur, _, _ := procGetStdHandleDL.Call(stdErrorHandleDL)
	if isValidWinHandle(cur) {
		return
	}
	hFile, _, _ := procCreateFileW.Call(
		uintptr(unsafe.Pointer(crashPtr)),
		fileAppendData,
		fileShareRead|fileShareWrite|fileShareDelete,
		0, // lpSecurityAttributes=NULL => bInheritHandle=FALSE (never leaked to child processes)
		openAlways,
		fileAttributeNormal,
		0,
	)
	if hFile == 0 || hFile == ^uintptr(0) {
		return
	}
	if ok, _, _ := procSetStdHandleDL.Call(stdErrorHandleDL, hFile); ok == 0 {
		_, _, _ = procCloseHandleDL.Call(hFile)
	}
}

func installNativeCrashFallback(crashPath, role string) {
	if crashPath == "" {
		return
	}
	sehOnce.Do(func() {
		p16, err := syscall.UTF16PtrFromString(crashPath)
		if err != nil {
			return
		}
		sehCrashPtr = p16
		sehRole = role
		bindInvalidStdErrToCrashFile(p16)
		sehCallback = syscall.NewCallback(unhandledExceptionFilter)
		_, _, _ = procSetUnhandledExceptionFilt.Call(sehCallback)
	})
}

func moduleFromAddress(addr uintptr) uintptr {
	if addr == 0 {
		return 0
	}
	var hMod uintptr
	r, _, _ := procGetModuleHandleExW.Call(
		getModuleHandleExFlagUnchangedRef|getModuleHandleExFlagFromAddress,
		addr,
		uintptr(unsafe.Pointer(&hMod)),
	)
	if r == 0 {
		return 0
	}
	return hMod
}

func unhandledExceptionFilter(epPtr uintptr) uintptr {
	defer func() {
		_ = recover()
	}()
	if epPtr == 0 || sehCrashPtr == nil {
		return exceptionContinueSearch
	}
	ep := (*exceptionPointers)(unsafe.Pointer(epPtr))
	if ep == nil || ep.ExceptionRecord == nil {
		return exceptionContinueSearch
	}
	writeNativeCrashRecord("NATIVE_SEH_CRASH", ep)
	return exceptionContinueSearch
}

func writeNativeCrashRecord(kind string, ep *exceptionPointers) {
	if ep == nil || ep.ExceptionRecord == nil || sehCrashPtr == nil || !sehHandling.CompareAndSwap(false, true) {
		return
	}
	rec := ep.ExceptionRecord
	code := rec.ExceptionCode
	addr := rec.ExceptionAddress

	modName := "<unknown>"
	var modBase uintptr
	var rva uintptr
	if hMod := moduleFromAddress(addr); hMod != 0 {
		modBase = hMod
		if addr >= hMod {
			rva = addr - hMod
		}
		var pathBuf [512]uint16
		n, _, _ := procGetModuleFileNameW.Call(hMod, uintptr(unsafe.Pointer(&pathBuf[0])), uintptr(len(pathBuf)))
		if n > 0 && int(n) < len(pathBuf) {
			full := syscall.UTF16ToString(pathBuf[:n])
			modName = filepath.Base(full) + " (" + SanitizeLine(full, 200) + ")"
		}
	}

	var extra string
	if code == 0xC0000005 && rec.NumberParameters >= 2 {
		op := "read"
		switch rec.ExceptionInformation[0] {
		case 1:
			op = "write"
		case 8:
			op = "dep_exec"
		}
		extra = fmt.Sprintf(" access=%s target=0x%X", op, rec.ExceptionInformation[1])
	}

	msg := fmt.Sprintf(
		"=== [%s] %s role=%s pid=%d breadcrumb=%s ===\n"+
			"exception=0x%08X (%s) flags=0x%X addr=0x%X%s\n"+
			"module=%s base=0x%X rva=0x%X\n"+
			"=== END ===\n",
		time.Now().Format("2006-01-02 15:04:05.000"),
		kind, sehRole, os.Getpid(), CurrentBreadcrumb(),
		code, describeWinException(code), rec.ExceptionFlags, addr, extra,
		modName, modBase, rva,
	)

	hFile, _, _ := procCreateFileW.Call(
		uintptr(unsafe.Pointer(sehCrashPtr)),
		fileAppendData,
		fileShareRead|fileShareWrite,
		0,
		openAlways,
		fileAttributeNormal,
		0,
	)
	if hFile != 0 && hFile != ^uintptr(0) {
		raw := []byte(msg)
		var written uint32
		_, _, _ = procWriteFile.Call(
			hFile,
			uintptr(unsafe.Pointer(&raw[0])),
			uintptr(len(raw)),
			uintptr(unsafe.Pointer(&written)),
			0,
		)
		_, _, _ = procCloseHandleDL.Call(hFile)
	}
}

func describeWinException(code uint32) string {
	switch code {
	case 0xC0000005:
		return "ACCESS_VIOLATION"
	case 0xC000001D:
		return "ILLEGAL_INSTRUCTION"
	case 0xC0000094:
		return "INT_DIVIDE_BY_ZERO"
	case 0xC00000FD:
		return "STACK_OVERFLOW"
	case 0xC0000374:
		return "HEAP_CORRUPTION"
	case 0xC0000409:
		return "STACK_BUFFER_OVERRUN/FAST_FAIL"
	case 0xC000041D:
		return "FATAL_USER_CALLBACK_EXCEPTION"
	case 0xE06D7363:
		return "MSVC_CPP_EXCEPTION"
	default:
		return "WIN32_EXCEPTION"
	}
}
