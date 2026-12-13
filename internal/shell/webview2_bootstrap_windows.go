//go:build windows

package shell

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2/webviewloader"
)

const (
	imageIcon          = 1
	lrDefaultColor     = 0x0000
	lrShared           = 0x8000
	mbYesNoQuestion    = 0x00000004 | 0x00000020
	mbIconErr          = 0x00000010
	idYesBtn           = 6
	webview2Bootstrap  = "https://go.microsoft.com/fwlink/p/?LinkId=2124703"
)

var (
	procLoadImageW      = modUser32.NewProc("LoadImageW")
	procMessageBoxShell = modUser32.NewProc("MessageBoxW")
)

// loadEmbeddedAppIcons loads RT_GROUP_ICON resource ID 1 embedded via rsrc_windows_amd64.syso
// at crisp DPI-matched large (32 DIP) and small (16 DIP) sizes.
func loadEmbeddedAppIcons(dpi uint32) (bigIcon, smallIcon uintptr) {
	if dpi < 48 {
		dpi = 96
	}
	hInst, _, _ := procGetModuleHandleW.Call(0)
	if hInst == 0 {
		return 0, 0
	}
	bigPx := scaleDIP(32, dpi)
	smallPx := scaleDIP(16, dpi)
	bigIcon, _, _ = procLoadImageW.Call(hInst, 1, imageIcon, uintptr(bigPx), uintptr(bigPx), lrDefaultColor|lrShared)
	smallIcon, _, _ = procLoadImageW.Call(hInst, 1, imageIcon, uintptr(smallPx), uintptr(smallPx), lrDefaultColor|lrShared)
	return bigIcon, smallIcon
}

// EnsureWebView2Runtime verifies that Microsoft Edge WebView2 Evergreen Runtime is installed.
// If absent (e.g. stripped Win10 system), it prompts the user via a native Win32 dialog and
// automatically downloads + installs the official 1.8 MB Microsoft bootstrapper.
func EnsureWebView2Runtime(showError func(string)) error {
	if showError == nil {
		showError = showNativeErrorBox
	}
	if ver, err := webviewloader.GetInstalledVersion(); err == nil && ver != "" {
		return nil
	}

	titlePtr, _ := syscall.UTF16PtrFromString("DDT Hub 环境初始化")
	promptPtr, _ := syscall.UTF16PtrFromString(
		"检测到当前系统缺少 Microsoft Edge WebView2 运行库（界面渲染必需组件）。\n\n是否立即自动下载并安装微软官方引导组件（约 1.8 MB）？",
	)
	ans, _, _ := procMessageBoxShell.Call(0, uintptr(unsafe.Pointer(promptPtr)), uintptr(unsafe.Pointer(titlePtr)), mbYesNoQuestion)
	if ans != idYesBtn {
		return fmt.Errorf("未安装 WebView2 Runtime")
	}

	installerPath := filepath.Join(os.TempDir(), fmt.Sprintf("MicrosoftEdgeWebview2Setup_%d.exe", os.Getpid()))
	defer os.Remove(installerPath)

	hc := &http.Client{Timeout: 2 * time.Minute}
	resp, err := hc.Get(webview2Bootstrap)
	if err != nil {
		showError("下载 WebView2 官方引导程序失败：" + err.Error())
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("下载引导程序返回 HTTP %d", resp.StatusCode)
		showError(err.Error())
		return err
	}

	out, err := os.OpenFile(installerPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		showError("保存引导程序失败：" + err.Error())
		return err
	}
	_, copyErr := io.Copy(out, resp.Body)
	_ = out.Close()
	if copyErr != nil {
		showError("读取引导程序失败：" + copyErr.Error())
		return copyErr
	}

	// Run standard official installer (shows compact official progress UI & handles elevation cleanly)
	if err := exec.Command(installerPath, "/install").Run(); err != nil {
		showError("安装 WebView2 未完成：" + err.Error())
		return err
	}

	if ver, err := webviewloader.GetInstalledVersion(); err == nil && ver != "" {
		return nil
	}
	err = fmt.Errorf("未检测到安装完成后的 WebView2 运行库")
	showError(err.Error())
	return err
}

func showNativeErrorBox(text string) {
	titlePtr, _ := syscall.UTF16PtrFromString("DDT Hub")
	msgPtr, _ := syscall.UTF16PtrFromString(text)
	procMessageBoxShell.Call(0, uintptr(unsafe.Pointer(msgPtr)), uintptr(unsafe.Pointer(titlePtr)), mbIconErr)
}
