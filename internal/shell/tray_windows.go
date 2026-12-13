//go:build windows

package shell

import (
	"syscall"
	"unsafe"
)

var (
	modShell32                 = syscall.NewLazyDLL("shell32.dll")
	procShellNotifyIcon        = modShell32.NewProc("Shell_NotifyIconW")
	procCreatePopupMenu        = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW            = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu         = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu            = modUser32.NewProc("DestroyMenu")
	procGetCursorPos           = modUser32.NewProc("GetCursorPos")
	procRegisterWindowMessageW = modUser32.NewProc("RegisterWindowMessageW")

	wmTaskbarCreatedMsg uint32
)

func initTaskbarCreatedMsg() {
	if wmTaskbarCreatedMsg != 0 {
		return
	}
	if name, err := syscall.UTF16PtrFromString("TaskbarCreated"); err == nil {
		if id, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(name))); id != 0 {
			wmTaskbarCreatedMsg = uint32(id)
		}
	}
}

const (
	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	wmTrayCallback = 0x8000 + 101 // WM_APP + 101
	wmTrayRestore  = 0x8000 + 102 // WM_APP + 102 (also used by single-instance restore)
	wmCommand      = 0x0111
	wmNull         = 0x0000

	mfString    = 0x00000000
	mfSeparator = 0x00000800
	tpmRightBtn = 0x0002
	tpmBottom   = 0x0020

	trayIconID        = 1
	trayMenuRestoreID = 1001
	trayMenuExitID    = 1002
)

// notifyIconDataW matches the exact 64-bit Windows NOTIFYICONDATAW struct (976 bytes).
type notifyIconDataW struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

func (w *Window) ensureTrayIconOnUI() {
	if w == nil || w.mainHWND == 0 || w.trayAdded {
		return
	}
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = w.mainHWND
	nid.UID = trayIconID
	nid.UFlags = nifMessage | nifIcon | nifTip
	nid.UCallbackMessage = wmTrayCallback
	if w.trayIcon == 0 {
		dpi := getDPI(w.mainHWND)
		_, hIconSm := loadEmbeddedAppIcons(dpi)
		w.trayIcon = hIconSm
	}
	nid.HIcon = w.trayIcon
	if tip, err := syscall.UTF16FromString("DDT Hub"); err == nil {
		copy(nid.SzTip[:], tip)
	}
	ok, _, _ := procShellNotifyIcon.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	if ok != 0 {
		w.trayAdded = true
	}
}

func (w *Window) readdTrayIconOnUI() {
	if w == nil || w.mainHWND == 0 || w.closingMain {
		return
	}
	w.trayAdded = false
	w.ensureTrayIconOnUI()
}

// Once per run. Failure to register the tray icon must not leave the user
// with an invisible manager and no way back from the Windows taskbar.
func (w *Window) notifyManagerHiddenOnUI() {
	if !w.trayAdded {
		procShowWindow.Call(w.mainHWND, 7) // SW_SHOWMINNOACTIVE
		return
	}
	if w.trayHintShown {
		return
	}
	const nifInfo = 0x10
	n := notifyIconDataW{HWnd: w.mainHWND, UID: trayIconID, UFlags: nifInfo, DwInfoFlags: 0x11} // NIIF_INFO | NIIF_NOSOUND
	n.CbSize = uint32(unsafe.Sizeof(n))
	title, _ := syscall.UTF16FromString("DDT Hub 已隐藏到托盘")
	tip, _ := syscall.UTF16FromString("游戏窗口仍在运行。点击托盘图标恢复账号管理器，右键可退出程序。")
	copy(n.SzInfoTitle[:], title)
	copy(n.SzInfo[:], tip)
	ok, _, _ := procShellNotifyIcon.Call(nimModify, uintptr(unsafe.Pointer(&n)))
	w.trayHintShown = ok != 0
}

func (w *Window) removeTrayIconOnUI() {
	if w == nil || w.mainHWND == 0 || !w.trayAdded {
		return
	}
	var nid notifyIconDataW
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	nid.HWnd = w.mainHWND
	nid.UID = trayIconID
	procShellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	w.trayAdded = false
}

func (w *Window) showTrayContextMenuOnUI() {
	if w == nil || w.mainHWND == 0 {
		return
	}
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	restoreLabel, _ := syscall.UTF16PtrFromString("显示主窗口")
	exitLabel, _ := syscall.UTF16PtrFromString("退出程序")
	procAppendMenuW.Call(menu, mfString, trayMenuRestoreID, uintptr(unsafe.Pointer(restoreLabel)))
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	procAppendMenuW.Call(menu, mfString, trayMenuExitID, uintptr(unsafe.Pointer(exitLabel)))

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(w.mainHWND)
	procTrackPopupMenu.Call(menu, tpmRightBtn|tpmBottom, uintptr(pt.X), uintptr(pt.Y), 0, w.mainHWND, 0)
	procPostMessageW.Call(w.mainHWND, wmNull, 0, 0)
}

func (w *Window) minimizeToTrayOnUI() {
	if w == nil || w.mainHWND == 0 || w.closingMain {
		return
	}
	w.closeCloseConfirmOnUI()
	w.ensureTrayIconOnUI()
	if !w.launchpadMode && w.mgr != nil && w.mgr.HasAnyCapturableBackgroundSession() {
		lay := w.computeStageLayoutOnUI()
		lay.HostVisible = false
		w.mgr.SyncStageLayout(lay)
	}
	if w.overlayHWND != 0 {
		procShowWindow.Call(w.overlayHWND, swHide)
	}
	procShowWindow.Call(w.mainHWND, swHide)
	w.syncAnchorOnUI()
}

func (w *Window) restoreFromTrayOnUI() {
	if w == nil || w.mainHWND == 0 || w.closingMain {
		return
	}
	procShowWindow.Call(w.mainHWND, swShow)
	if iconic, _, _ := procIsIconic.Call(w.mainHWND); iconic != 0 {
		procShowWindow.Call(w.mainHWND, swRestore)
	}
	procSetForegroundWindow.Call(w.mainHWND)
	w.ensureTrayIconOnUI()
	w.syncAnchorOnUI()
	if w.mgr != nil {
		go w.mgr.BroadcastState()
	}
}

func (w *Window) MinimizeToTray() {
	w.runOnUI(func() {
		w.minimizeToTrayOnUI()
	})
}

func (w *Window) ForceCloseWindow() {
	w.runOnUI(func() {
		if w.mainHWND != 0 {
			w.forceClosing = true
			procPostMessageW.Call(w.mainHWND, wmClose, 0, 0)
		}
	})
}

func (w *Window) CancelCloseConfirm() {
	w.runOnUI(func() {
		w.closeCloseConfirmOnUI()
	})
}
