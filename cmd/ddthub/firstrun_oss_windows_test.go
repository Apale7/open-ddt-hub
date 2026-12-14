//go:build windows

package main

import "testing"

func TestFirstRunConfigOSS(t *testing.T) {
	cfg := firstRunConfig()
	if cfg.ExeFileName != "OpenDDTHub.exe" {
		t.Fatalf("ExeFileName=%q, want OpenDDTHub.exe", cfg.ExeFileName)
	}
	if cfg.InstallDirName != "OpenDDTHub" {
		t.Fatalf("InstallDirName=%q, want OpenDDTHub", cfg.InstallDirName)
	}
	if cfg.ShortcutName != "Open DDT Hub" {
		t.Fatalf("ShortcutName=%q, want Open DDT Hub", cfg.ShortcutName)
	}
}
