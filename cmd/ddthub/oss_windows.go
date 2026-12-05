//go:build windows

package main

import "ddt-hub/internal/shell"

type proMainFlags struct{}

func registerProMainFlags() proMainFlags {
	return proMainFlags{}
}

func maybeHandleProMode(f proMainFlags, storePath string) {}

func startProServices(mgr *shell.Manager, storePath string) {}

func finishProOnExit(mgr *shell.Manager, storePath string) {}
