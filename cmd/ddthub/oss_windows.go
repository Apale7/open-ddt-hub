//go:build windows

package main

import (
	"ddt-hub/internal/firstrun"
	"ddt-hub/internal/shell"
)

type proMainFlags struct{}

func registerProMainFlags() proMainFlags {
	return proMainFlags{}
}

func maybeHandleProMode(f proMainFlags, storePath string) {}

func skipFirstRunForPro(f proMainFlags) bool { return false }

func firstRunConfig() firstrun.Config {
	return firstrun.Config{
		AppName:        "Open DDT Hub",
		ExeFileName:    "OpenDDTHub.exe",
		ShortcutName:   "Open DDT Hub",
		Description:    "Open DDT Hub 弹弹堂经典服开源工作台",
		InstallDirName: "OpenDDTHub",
	}
}

func startupFailureHandler() func(string) { return nil }

func beginStartup(proMainFlags, string, string, string) startupGuard { return nil }

func startProServices(mgr *shell.Manager, _ proMainFlags, storePath string) {}

func finishProOnExit(mgr *shell.Manager, storePath string) {}
