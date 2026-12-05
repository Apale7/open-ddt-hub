//go:build !windows

package diaglog

import "sync/atomic"

var breadcrumbVal atomic.Value

func SetBreadcrumb(stage string) {
	breadcrumbVal.Store(stage)
}

func CurrentBreadcrumb() string {
	if v, ok := breadcrumbVal.Load().(string); ok && v != "" {
		return v
	}
	return "unknown"
}

func installNativeCrashFallback(crashPath, role string) {}

func QueryRecentWindowsCrashEvents(maxMatches int) []string {
	return nil
}
