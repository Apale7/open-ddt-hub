//go:build windows

package shell

import "ddt-hub/internal/account"

func configureOverlayWindowAffinity(hwnd uintptr, prefs account.Preferences) {}

func setOverlayCaptureExclude(hwnd uintptr, exclude bool) {}
