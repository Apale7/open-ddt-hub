//go:build windows

package runtime

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const GlobalMigrationMutexName = "Local\\DDTHubDataMigrationMutex"

var (
	modKernel32DD = syscall.NewLazyDLL("kernel32.dll")
	modUser32DD   = syscall.NewLazyDLL("user32.dll")
	modOle32DD    = syscall.NewLazyDLL("ole32.dll")
	modShell32DD  = syscall.NewLazyDLL("shell32.dll")

	procOpenProcessDD         = modKernel32DD.NewProc("OpenProcess")
	procWaitForSingleObjectDD = modKernel32DD.NewProc("WaitForSingleObject")
	procCloseHandleDD         = modKernel32DD.NewProc("CloseHandle")

	procMessageBoxWDD            = modUser32DD.NewProc("MessageBoxW")
	procCoInitializeExDD         = modOle32DD.NewProc("CoInitializeEx")
	procCoUninitializeDD         = modOle32DD.NewProc("CoUninitialize")
	procCoCreateInstanceDD       = modOle32DD.NewProc("CoCreateInstance")
	procCoTaskMemFreeDD          = modOle32DD.NewProc("CoTaskMemFree")
	procSHCreateItemFromParseWDD = modShell32DD.NewProc("SHCreateItemFromParsingName")
)

type comGUIDDD struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

// Explicit typed COM vtable definitions matching ShObjIdl_core.h so interface->vtbl dereferencing
// is always exact (interface pointer -> pointer to vtable -> method pointer).
type iFileDialogVtblDD struct {
	QueryInterface      uintptr // 0
	AddRef              uintptr // 1
	Release             uintptr // 2
	Show                uintptr // 3
	SetFileTypes        uintptr // 4
	SetFileTypeIndex    uintptr // 5
	GetFileTypeIndex    uintptr // 6
	Advise              uintptr // 7
	Unadvise            uintptr // 8
	SetOptions          uintptr // 9
	GetOptions          uintptr // 10
	SetDefaultFolder    uintptr // 11
	SetFolder           uintptr // 12
	GetFolder           uintptr // 13
	GetCurrentSelection uintptr // 14
	SetFileName         uintptr // 15
	GetFileName         uintptr // 16
	SetTitle            uintptr // 17
	SetOkButtonLabel    uintptr // 18
	SetFileNameLabel    uintptr // 19
	GetResult           uintptr // 20
	AddPlace            uintptr // 21
	SetDefaultExtension uintptr // 22
	Close               uintptr // 23
	SetClientGuid       uintptr // 24
	ClearClientData     uintptr // 25
	SetFilter           uintptr // 26
}

type iFileDialogDD struct {
	vtbl *iFileDialogVtblDD
}

type iShellItemVtblDD struct {
	QueryInterface uintptr // 0
	AddRef         uintptr // 1
	Release        uintptr // 2
	BindToHandler  uintptr // 3
	GetParent      uintptr // 4
	GetDisplayName uintptr // 5
	GetAttributes  uintptr // 6
	Compare        uintptr // 7
}

type iShellItemDD struct {
	vtbl *iShellItemVtblDD
}

var (
	clsidFileOpenDialogDD = comGUIDDD{0xDC1C5A9C, 0xE88A, 0x4DDE, [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7}}
	iidIFileDialogDD      = comGUIDDD{0x42F85136, 0xDB7E, 0x439C, [8]byte{0x85, 0xF1, 0xE4, 0x07, 0x5D, 0x13, 0x5F, 0xC8}}
	iidIShellItemDD       = comGUIDDD{0x43826D1E, 0xE718, 0x42EE, [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE}}
)

const (
	createNoWindowDD   = 0x08000000
	processSyncDD      = 0x00100000
	waitParentMsDD     = 25000
	waitObject0DD      = 0x00000000
	waitAbandonedDD    = 0x00000080
	waitTimeoutDD      = 0x00000102
	coInitApartmentDD  = 0x2
	clsCtxInprocDD     = 0x1
	fosNoChangeDirDD   = 0x00000008
	fosPickFoldersDD   = 0x00000020
	fosForceFSysDD     = 0x00000040
	fosPathMustExistDD = 0x00000800
	sigdnFileSysPathDD = 0x80058000
	hrErrCancelledDD   = 0x800704C7
	hrRPCChangedModeDD = 0x80010106

	mbOKDD          = 0x00000000
	mbYesNoCancelDD = 0x00000003
	mbIconErrorDD   = 0x00000010
	mbIconWarningDD = 0x00000030
	idYesDD         = 6
	idNoDD          = 7
)

func atomicReplaceFile(tmp, dst string) error {
	srcPtr, err := windows.UTF16PtrFromString(tmp)
	if err != nil {
		return err
	}
	dstPtr, err := windows.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	// Single atomic Win32 replacement: if tmp is missing or replacement fails, dst is NEVER removed!
	return windows.MoveFileEx(srcPtr, dstPtr, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}

func isReparsePointPath(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	ptr, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return false
	}
	attrs, err := windows.GetFileAttributes(ptr)
	if err != nil || attrs == windows.INVALID_FILE_ATTRIBUTES {
		return false
	}
	return attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func hasReparseComponentUnder(root, candidate string) bool {
	cur := cleanAbsPath(candidate)
	for cur != "" {
		if isReparsePointPath(cur) {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return false
}

func finalPathByHandle(existingPath string) (string, error) {
	ptr, err := windows.UTF16PtrFromString(existingPath)
	if err != nil {
		return "", err
	}
	h, err := windows.CreateFile(
		ptr,
		0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)

	buf := make([]uint16, 512)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			return stripWin32DevicePrefix(windows.UTF16ToString(buf[:n])), nil
		}
		buf = make([]uint16, int(n)+1)
	}
}

func stripWin32DevicePrefix(p string) string {
	switch {
	case strings.HasPrefix(p, `\\?\UNC\`):
		return `\\` + p[len(`\\?\UNC\`):]
	case strings.HasPrefix(p, `\\?\`):
		return p[len(`\\?\`):]
	default:
		return filepath.Clean(p)
	}
}

// resolvePhysicalPath resolves p to its real normalized Windows filesystem path via
// GetFinalPathNameByHandleW (resolving NTFS junctions, symlinks, short 8.3 names, and SUBST drives).
// If p does not exist yet, resolves its nearest existing ancestor and appends the trailing segments.
func resolvePhysicalPath(p string) (string, error) {
	clean := cleanAbsPath(p)
	if clean == "" {
		return "", errors.New("空路径")
	}
	if resolved, err := finalPathByHandle(clean); err == nil {
		return filepath.Clean(resolved), nil
	}
	var tail []string
	cur := clean
	for {
		if _, err := os.Stat(cur); err == nil {
			basePhys, fErr := finalPathByHandle(cur)
			if fErr != nil {
				return "", fErr
			}
			for i := len(tail) - 1; i >= 0; i-- {
				basePhys = filepath.Join(basePhys, tail[i])
			}
			return filepath.Clean(basePhys), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", fmt.Errorf("磁盘或上级目录不存在: %s", clean)
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func diskFreeBytes(path string) (uint64, error) {
	anc, err := nearestExistingDir(path)
	if err != nil {
		return 0, err
	}
	ptr, err := windows.UTF16PtrFromString(anc)
	if err != nil {
		return 0, err
	}
	var freeAvail, totalBytes, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeAvail, &totalBytes, &totalFree); err != nil {
		return 0, err
	}
	return freeAvail, nil
}

func isProtectedSystemPath(path string) bool {
	clean := cleanAbsPath(path)
	if clean == "" {
		return false
	}
	phys, _ := resolvePhysicalPath(clean)
	checkRoots := []string{
		os.Getenv("SystemRoot"),
		os.Getenv("WINDIR"),
		os.Getenv("ProgramFiles"),
		os.Getenv("ProgramFiles(x86)"),
		os.Getenv("ProgramW6432"),
		os.Getenv("ProgramData"),
	}
	for _, root := range checkRoots {
		root = cleanAbsPath(root)
		if root == "" {
			continue
		}
		if samePath(clean, root) || isSubPath(root, clean) {
			return true
		}
		if phys != "" {
			if physRoot, err := resolvePhysicalPath(root); err == nil && (samePath(phys, physRoot) || isSubPath(physRoot, phys)) {
				return true
			}
		}
	}
	return false
}

// AcquireMigrationMutex exclusively acquires a named Windows mutex handle by verifying
// ERROR_ALREADY_EXISTS (matching shell.AcquireSingleInstance so Go goroutine thread migration
// never causes ERROR_NOT_OWNER). Retries up to waitMs milliseconds before returning (nil, false, nil).
func AcquireMigrationMutex(name string, waitMs uint32) (func(), bool, error) {
	ptr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	deadline := time.Now().Add(time.Duration(waitMs) * time.Millisecond)
	for {
		h, createErr := windows.CreateMutex(nil, false, ptr)
		if h == 0 {
			return nil, false, createErr
		}
		if createErr == nil {
			// Sole creator and owner of the kernel mutex object; holding the handle keeps it alive
			// regardless of which OS thread executes release().
			release := sync.OnceFunc(func() {
				_ = windows.CloseHandle(h)
			})
			return release, true, nil
		}
		_ = windows.CloseHandle(h)
		if !errors.Is(createErr, windows.ERROR_ALREADY_EXISTS) {
			return nil, false, createErr
		}
		if waitMs == 0 || !time.Now().Before(deadline) {
			return nil, false, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// IsDataDirMigrationInProgress checks (non-blocking, read-only) whether a `--migrate-data` helper is active.
func IsDataDirMigrationInProgress() bool {
	ptr, err := windows.UTF16PtrFromString(GlobalMigrationMutexName)
	if err != nil {
		return false
	}
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, ptr)
	if err != nil || h == 0 {
		return false
	}
	_ = windows.CloseHandle(h)
	return true
}

// ShowMigrationInProgressNotice informs the user when they double-click the app while migration is running.
func ShowMigrationInProgressNotice() {
	showMigrationMessageBox(
		"DDT Hub — 正在迁移数据目录",
		"DDT Hub 正在后台迁移数据目录，完成后会自动重新启动。\n\n请稍候片刻，勿重复启动或强行断电。",
		false,
	)
}

func openAndConfigureFileDialogCOM(title, initialDir string) (*iFileDialogDD, func(), error) {
	runtime.LockOSThread()
	unlock := func() { runtime.UnlockOSThread() }

	hrInit, _, _ := procCoInitializeExDD.Call(0, coInitApartmentDD)
	var uninitCOM bool
	switch uint32(hrInit) {
	case 0, 1: // S_OK, S_FALSE
		uninitCOM = true
	case hrRPCChangedModeDD:
		unlock()
		return nil, nil, errors.New("当前线程 COM 套件不兼容（非 STA 线程）")
	default:
		unlock()
		return nil, nil, fmt.Errorf("COM 初始化失败 (0x%08x)", uint32(hrInit))
	}

	cleanupThread := func() {
		if uninitCOM {
			procCoUninitializeDD.Call()
		}
		unlock()
	}

	var dialog *iFileDialogDD
	hr, _, _ := procCoCreateInstanceDD.Call(
		uintptr(unsafe.Pointer(&clsidFileOpenDialogDD)),
		0,
		clsCtxInprocDD,
		uintptr(unsafe.Pointer(&iidIFileDialogDD)),
		uintptr(unsafe.Pointer(&dialog)),
	)
	if int32(hr) < 0 || dialog == nil || dialog.vtbl == nil {
		cleanupThread()
		return nil, nil, fmt.Errorf("打开系统目录选择器失败 (0x%08x)", uint32(hr))
	}

	cleanupAll := func() {
		syscall.SyscallN(dialog.vtbl.Release, uintptr(unsafe.Pointer(dialog)))
		cleanupThread()
	}

	var opts uint32
	hrGet, _, _ := syscall.SyscallN(dialog.vtbl.GetOptions, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&opts)))
	if int32(hrGet) < 0 {
		cleanupAll()
		return nil, nil, fmt.Errorf("读取目录选择器选项失败 (0x%08x)", uint32(hrGet))
	}
	opts |= fosPickFoldersDD | fosForceFSysDD | fosPathMustExistDD | fosNoChangeDirDD
	hrSet, _, _ := syscall.SyscallN(dialog.vtbl.SetOptions, uintptr(unsafe.Pointer(dialog)), uintptr(opts))
	if int32(hrSet) < 0 {
		cleanupAll()
		return nil, nil, fmt.Errorf("配置目录选择器模式失败 (0x%08x)", uint32(hrSet))
	}

	if strings.TrimSpace(title) != "" {
		if tPtr, err := syscall.UTF16PtrFromString(title); err == nil {
			hrTitle, _, _ := syscall.SyscallN(dialog.vtbl.SetTitle, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(tPtr)))
			if int32(hrTitle) < 0 {
				cleanupAll()
				return nil, nil, fmt.Errorf("设置目录选择器标题失败 (0x%08x)", uint32(hrTitle))
			}
		}
	}

	if initDir := cleanAbsPath(initialDir); initDir != "" {
		if anc, err := nearestExistingDir(initDir); err == nil {
			if pPtr, err := syscall.UTF16PtrFromString(anc); err == nil {
				var shellItem *iShellItemDD
				hrItem, _, _ := procSHCreateItemFromParseWDD.Call(
					uintptr(unsafe.Pointer(pPtr)),
					0,
					uintptr(unsafe.Pointer(&iidIShellItemDD)),
					uintptr(unsafe.Pointer(&shellItem)),
				)
				if int32(hrItem) >= 0 && shellItem != nil && shellItem.vtbl != nil {
					_, _, _ = syscall.SyscallN(dialog.vtbl.SetFolder, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(shellItem)))
					syscall.SyscallN(shellItem.vtbl.Release, uintptr(unsafe.Pointer(shellItem)))
				}
			}
		}
	}

	return dialog, cleanupAll, nil
}

// PickFolderNative displays the modern Windows Explorer folder picker (COM IFileOpenDialog + FOS_PICKFOLDERS).
// Returns ("", nil) when the user cancels the dialog.
func PickFolderNative(ownerHWND uintptr, title, initialDir string) (string, error) {
	dialog, cleanup, err := openAndConfigureFileDialogCOM(title, initialDir)
	if err != nil {
		return "", err
	}
	defer cleanup()

	hrShow, _, _ := syscall.SyscallN(dialog.vtbl.Show, uintptr(unsafe.Pointer(dialog)), ownerHWND)
	if uint32(hrShow) == hrErrCancelledDD {
		return "", nil
	}
	if int32(hrShow) < 0 {
		return "", fmt.Errorf("目录选择未完成 (0x%08x)", uint32(hrShow))
	}

	var resultItem *iShellItemDD
	hrRes, _, _ := syscall.SyscallN(dialog.vtbl.GetResult, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&resultItem)))
	if int32(hrRes) < 0 || resultItem == nil || resultItem.vtbl == nil {
		return "", fmt.Errorf("获取所选目录项失败 (0x%08x)", uint32(hrRes))
	}
	defer syscall.SyscallN(resultItem.vtbl.Release, uintptr(unsafe.Pointer(resultItem)))

	var namePtr *uint16
	hrName, _, _ := syscall.SyscallN(resultItem.vtbl.GetDisplayName, uintptr(unsafe.Pointer(resultItem)), sigdnFileSysPathDD, uintptr(unsafe.Pointer(&namePtr)))
	if int32(hrName) < 0 || namePtr == nil {
		return "", fmt.Errorf("无法读取所选目录路径 (0x%08x)", uint32(hrName))
	}
	defer procCoTaskMemFreeDD.Call(uintptr(unsafe.Pointer(namePtr)))

	return filepath.Clean(windows.UTF16PtrToString(namePtr)), nil
}

// EnsureDataDirReadyAtStartup strictly verifies a redirected custom data directory (and pointer
// integrity) before opening the store. If the pointer is corrupt/unreadable or the custom directory
// is missing, renamed, disconnected, or corrupt, it prompts the user to choose another folder,
// restore the default C: directory, or exit safely.
func EnsureDataDirReadyAtStartup() (activeDir string, shouldExit bool) {
	for {
		res := ResolveDataDirDetail()
		if res.Portable {
			return res.DataDir, false
		}
		var err error
		if res.PointerState == PointerStateInvalid || res.PointerState == PointerStateUnreadable {
			err = fmt.Errorf("目录定位文件 data_dir.json 异常（%s）: %s", res.PointerState, res.PointerError)
		} else if !res.Custom {
			return res.DataDir, false
		} else {
			err = ValidateExistingCustomDataDir(res.DataDir)
		}
		if err == nil {
			return res.DataDir, false
		}
		displayDir := res.DataDir
		if res.PointerState == PointerStateInvalid || res.PointerState == PointerStateUnreadable {
			displayDir = res.PointerPath
		}
		title, _ := syscall.UTF16PtrFromString("DDT Hub — 数据目录不可访问")
		body, _ := syscall.UTF16PtrFromString(fmt.Sprintf(
			"当前配置的自定义数据目录无法正常访问：\n%s\n\n原因：%v\n\n"+
				"• 点击「是」：重新选择数据目录\n"+
				"• 点击「否」：恢复使用默认目录（不会删除原目录中的文件）\n"+
				"• 点击「取消」：退出程序，待磁盘恢复后再启动",
			displayDir, err,
		))
		ans, _, _ := procMessageBoxWDD.Call(0, uintptr(unsafe.Pointer(body)), uintptr(unsafe.Pointer(title)), mbYesNoCancelDD|mbIconWarningDD)
		switch ans {
		case idYesDD:
			picked, pickErr := PickFolderNative(0, "重新选择 DDT Hub 数据目录", "")
			if pickErr != nil {
				showMigrationMessageBox("DDT Hub", fmt.Sprintf("打开目录选择器失败：%v", pickErr), true)
				continue
			}
			if picked == "" {
				continue
			}
			target, _, normErr := NormalizeCustomDataDirTarget(picked)
			if normErr != nil || CheckMigrationTargetWritable(target) != nil || isProtectedSystemPath(target) || samePath(target, res.PortableDir) || isSubPath(res.PortableDir, target) {
				showMigrationMessageBox("DDT Hub", "所选目录无效或不可写，请重新选择其他位置。", true)
				continue
			}
			if hasStoreFile(target) {
				if _, _, valErr := ValidateStoreFile(filepath.Join(target, "store.json")); valErr != nil {
					showMigrationMessageBox("DDT Hub", fmt.Sprintf("所选目录中的 store.json 无效或已损坏：%v\n\n请重新选择其他目录。", valErr), true)
					continue
				}
			}
			if err := os.MkdirAll(target, 0o755); err != nil {
				showMigrationMessageBox("DDT Hub", fmt.Sprintf("创建目标目录失败：%v", err), true)
				continue
			}
			if samePath(target, res.DefaultDir) {
				if rmErr := RemoveDataDirPointer(res.PointerPath); rmErr != nil {
					showMigrationMessageBox("DDT Hub", fmt.Sprintf("移除目录指针失败：%v", rmErr), true)
					continue
				}
			} else {
				if wrErr := WriteDataDirPointer(res.PointerPath, target); wrErr != nil {
					showMigrationMessageBox("DDT Hub", fmt.Sprintf("保存新目录指针失败：%v", wrErr), true)
					continue
				}
			}
			verified := ResolveDataDirDetail()
			if samePath(verified.DataDir, target) {
				return verified.DataDir, false
			}
			showMigrationMessageBox("DDT Hub", "新目录未能生效（可能当前处于便携模式），请检查程序目录后重试。", true)
		case idNoDD:
			if rmErr := RemoveDataDirPointer(res.PointerPath); rmErr != nil {
				showMigrationMessageBox("DDT Hub", fmt.Sprintf("无法恢复默认目录（删除指针文件失败）：%v\n\n请手动检查 %s 后重试。", rmErr, res.PointerPath), true)
				continue
			}
			verified := ResolveDataDirDetail()
			if verified.Custom {
				showMigrationMessageBox("DDT Hub", "目录指针仍然存在，未能恢复默认目录，请检查文件权限后重试。", true)
				continue
			}
			return verified.DataDir, false
		default:
			return "", true
		}
	}
}

// SpawnDataDirMigrationHelper launches the current executable in `--migrate-data` mode so it can
// wait for the main shell + WebView2 + workers to fully exit before safely migrating files.
func SpawnDataDirMigrationHelper(opts DataDirMigrationOptions) error {
	selfExe := strings.TrimSpace(opts.TargetExe)
	if selfExe == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("定位当前程序失败: %w", err)
		}
		selfExe = exe
	}
	selfExe = cleanAbsPath(selfExe)
	args := []string{
		"--migrate-data",
		"--migrate-from", cleanAbsPath(opts.FromDir),
		"--migrate-to", cleanAbsPath(opts.ToDir),
		"--migrate-mode", opts.TargetMode,
		"--migrate-action", opts.Action,
		"--migrate-wait-pid", strconv.Itoa(os.Getpid()),
	}
	if opts.KeepOld {
		args = append(args, "--migrate-keep-old")
	}
	if opts.ExpectedExistingSHA256 != "" {
		args = append(args, "--migrate-expected-sha", opts.ExpectedExistingSHA256)
	}
	if opts.AllowOverwriteExisting {
		args = append(args, "--migrate-allow-overwrite")
	}

	cmd := exec.Command(selfExe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindowDD}
	cmd.Dir = filepath.Dir(selfExe)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动数据迁移进程失败: %w", err)
	}
	_ = cmd.Process.Release()
	return nil
}

// RunDataDirMigrationHelper runs inside `DDTHub.exe --migrate-data ...` after the main shell closes.
func RunDataDirMigrationHelper(opts DataDirMigrationOptions) int {
	selfExe := strings.TrimSpace(opts.TargetExe)
	if selfExe == "" {
		if exe, err := os.Executable(); err == nil {
			selfExe = exe
		}
	}
	selfExe = cleanAbsPath(selfExe)
	opts.TargetExe = selfExe
	opts.Relaunch = true

	// Cross-process guard: ensure only one migration runs at a time and block concurrent main launches.
	releaseGlobal, acquired, lockErr := AcquireMigrationMutex(GlobalMigrationMutexName, 0)
	if lockErr != nil || !acquired {
		showMigrationMessageBox("DDT Hub — 数据目录迁移", "已有另一项数据迁移正在进行中，请等待其完成。", false)
		return 1
	}
	defer releaseGlobal()

	updateStatus, stopProgress := showMigrationProgressWindow("正在等待主程序安全退出，请勿断电或强行关机…")
	defer stopProgress()

	if opts.WaitPID > 0 && opts.WaitPID != os.Getpid() {
		if err := waitForParentExitStrict(opts.WaitPID, waitParentMsDD); err != nil {
			stopProgress()
			showMigrationMessageBox(
				"DDT Hub — 数据目录迁移已取消",
				fmt.Sprintf("未能确认原程序完全退出，为保护账号安全已取消本次迁移（原数据完好未改动）：\n\n%v", err),
				true,
			)
			return 1
		}
	}

	// Acquire both source and target per-DataDir single-instance mutexes to guarantee that the old
	// main shell has completely released its store/WebView2/locks and no new instance can open either dir.
	releaseFrom, okFrom, errFrom := AcquireMigrationMutex(MutexNameForDataDir(opts.FromDir), 15000)
	if errFrom != nil || !okFrom {
		stopProgress()
		showMigrationMessageBox(
			"DDT Hub — 数据目录迁移已取消",
			"原数据目录仍被正在运行的 DDT Hub 实例占用，为保护账号安全已取消迁移。请关闭所有窗口后重试。",
			true,
		)
		return 1
	}
	defer releaseFrom()

	var releaseTo func()
	if !samePath(opts.FromDir, opts.ToDir) {
		var okTo bool
		var errTo error
		releaseTo, okTo, errTo = AcquireMigrationMutex(MutexNameForDataDir(opts.ToDir), 5000)
		if errTo != nil || !okTo {
			stopProgress()
			showMigrationMessageBox(
				"DDT Hub — 数据目录迁移已取消",
				"目标数据目录正被另一个 DDT Hub 实例占用，为避免数据冲突已取消迁移。",
				true,
			)
			return 1
		}
		defer releaseTo()
	}

	// Brief grace period for detached msedgewebview2.exe child processes to flush SQLite/cache files.
	time.Sleep(400 * time.Millisecond)

	updateStatus("正在迁移账号、配置与缓存数据…")
	lastPct := -1
	_, err := ExecuteDataDirMigration(opts, func(done, total int, label string) {
		if total <= 0 {
			return
		}
		pct := done * 100 / total
		if pct > 100 {
			pct = 100
		}
		if pct != lastPct {
			lastPct = pct
			updateStatus(fmt.Sprintf("正在迁移数据（%d%%）\r\n%s", pct, label))
		}
	})
	if err != nil {
		stopProgress()
		if releaseTo != nil {
			releaseTo()
		}
		releaseFrom()
		releaseGlobal()
		showMigrationMessageBox(
			"DDT Hub — 数据目录迁移未完成",
			fmt.Sprintf("迁移未能完成，原数据目录保持完好未被改动：\n\n%v\n\n程序将使用原目录重新启动。", err),
			true,
		)
		relaunchSelfDD(selfExe)
		return 1
	}

	updateStatus("迁移完成，正在重新启动 DDT Hub…")
	time.Sleep(150 * time.Millisecond)
	stopProgress()
	if releaseTo != nil {
		releaseTo()
	}
	releaseFrom()
	releaseGlobal()
	relaunchSelfDD(selfExe)
	return 0
}

func waitForParentExitStrict(pid int, timeoutMs uint32) error {
	h, _, openErr := procOpenProcessDD.Call(processSyncDD, 0, uintptr(pid))
	if h == 0 {
		// ERROR_INVALID_PARAMETER (87) means the PID already terminated and vanished from the process table.
		if errno, ok := openErr.(syscall.Errno); ok && errno == windows.ERROR_INVALID_PARAMETER {
			return nil
		}
		return fmt.Errorf("无法监视原进程 (PID %d): %v", pid, openErr)
	}
	defer procCloseHandleDD.Call(h)
	r, _, waitErr := procWaitForSingleObjectDD.Call(h, uintptr(timeoutMs))
	switch uint32(r) {
	case waitObject0DD:
		return nil
	case waitTimeoutDD:
		return fmt.Errorf("等待原进程 (PID %d) 退出超时（超过 %d 秒）", pid, timeoutMs/1000)
	default:
		return fmt.Errorf("等待原进程退出失败 (code=0x%x): %v", uint32(r), waitErr)
	}
}

func relaunchSelfDD(exePath string) {
	if strings.TrimSpace(exePath) == "" {
		return
	}
	cmd := exec.Command(exePath)
	cmd.Dir = filepath.Dir(exePath)
	if err := cmd.Start(); err == nil {
		_ = cmd.Process.Release()
	}
}

func showMigrationMessageBox(title, body string, isError bool) {
	tPtr, _ := syscall.UTF16PtrFromString(title)
	bPtr, _ := syscall.UTF16PtrFromString(body)
	flags := uintptr(mbOKDD)
	if isError {
		flags |= mbIconErrorDD
	}
	procMessageBoxWDD.Call(0, uintptr(unsafe.Pointer(bPtr)), uintptr(unsafe.Pointer(tPtr)), flags)
}

func showMigrationProgressWindow(initialStatus string) (setText func(string), closeWin func()) {
	stop := make(chan struct{})
	done := make(chan struct{})
	textCh := make(chan string, 4)

	format := func(s string) string {
		return "\r\n\r\nDDT Hub 正在更改数据目录\r\n\r\n" + s
	}

	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		u := windows.NewLazySystemDLL("user32.dll")
		g := windows.NewLazySystemDLL("gdi32.dll")
		metric := u.NewProc("GetSystemMetrics")
		sw, _, _ := metric.Call(0)
		sh, _, _ := metric.Call(1)
		class, _ := syscall.UTF16PtrFromString("STATIC")
		text, _ := syscall.UTF16PtrFromString(format(initialStatus))
		const (
			winW = 440
			winH = 156
		)
		x := uintptr(0)
		y := uintptr(0)
		if sw > winW {
			x = (sw - winW) / 2
		}
		if sh > winH {
			y = (sh - winH) / 2
		}
		h, _, _ := u.NewProc("CreateWindowExW").Call(
			0x88, // WS_EX_TOOLWINDOW | WS_EX_TOPMOST
			uintptr(unsafe.Pointer(class)),
			uintptr(unsafe.Pointer(text)),
			0x80800001, // WS_POPUP | WS_BORDER | SS_CENTER
			x, y, winW, winH, 0, 0, 0, 0,
		)
		if h == 0 {
			return
		}
		defer u.NewProc("DestroyWindow").Call(h)

		font, _, _ := g.NewProc("GetStockObject").Call(17) // DEFAULT_GUI_FONT
		u.NewProc("SendMessageW").Call(h, 0x30, font, 1)
		u.NewProc("ShowWindow").Call(h, 4) // SW_SHOWNOACTIVATE
		u.NewProc("UpdateWindow").Call(h)

		setWinText := u.NewProc("SetWindowTextW")
		peek := u.NewProc("PeekMessageW")
		dispatch := u.NewProc("DispatchMessageW")
		tick := time.NewTicker(40 * time.Millisecond)
		defer tick.Stop()

		for {
			select {
			case <-stop:
				return
			case next := <-textCh:
				if ptr, err := syscall.UTF16PtrFromString(format(next)); err == nil {
					setWinText.Call(h, uintptr(unsafe.Pointer(ptr)))
				}
			case <-tick.C:
				var m [8]uintptr
				for {
					if n, _, _ := peek.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); n == 0 {
						break
					}
					dispatch.Call(uintptr(unsafe.Pointer(&m)))
				}
			}
		}
	}()

	setText = func(s string) {
		select {
		case textCh <- s:
		default:
			select {
			case <-textCh:
			default:
			}
			select {
			case textCh <- s:
			default:
			}
		}
	}
	closeWin = sync.OnceFunc(func() {
		close(stop)
		<-done
	})
	return setText, closeWin
}
