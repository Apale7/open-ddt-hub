//go:build windows

package main

import "ddt-hub/internal/shell"

type proMainFlags struct{}

func registerProMainFlags() proMainFlags {
	return proMainFlags{}
}

func maybeHandleProMode(f proMainFlags, storePath string) {}

func startupFailureHandler() func(string) { return nil }

func beginStartup(proMainFlags, string, string, string) startupGuard { return nil }

func startProServices(mgr *shell.Manager, storePath string) {}

func finishProOnExit(mgr *shell.Manager, storePath string) {}
