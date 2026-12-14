//go:build !windows

package firstrun

// MaybeRun is a no-op on non-Windows platforms.
func MaybeRun(cfg Config) RunResult {
	return RunResult{Outcome: OutcomeSkipped}
}

// DetectKnownUserDirs returns an empty struct on non-Windows platforms.
func DetectKnownUserDirs() KnownUserDirs {
	return KnownUserDirs{}
}
