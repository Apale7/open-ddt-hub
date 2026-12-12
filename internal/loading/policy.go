// Package loading defines the per-worker policy selected at launch. Manual
// controls and the protocol observers are independent of automatic acceleration.
package loading

import "strings"

const (
	Standard = "standard"
	Fast     = "fast"
	Turbo    = "turbo"
)

// Policy is a value snapshot, never shared mutable state between sessions.
// New capabilities must be explicitly opted into by each mode.
type Policy struct {
	Mode               string
	PreloadOCX         bool
	LoginPool          bool
	LoginXML           bool
	LoadBoost          bool
	StartupSync        bool
	TuneWorker         bool
	DirectPaintThrough float64 // Login and fallback when manual pacing is unavailable.
	// Only turbo may change the game's loader, cache and connection limits.
	GameAssets      bool
	TurboAMF3       bool
	ExtendedWinINet bool
}

func For(mode string) Policy {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case Standard:
		return Policy{Mode: Standard, DirectPaintThrough: 2.4}
	case Turbo:
		return Policy{
			Mode: Turbo, PreloadOCX: true, LoginPool: true, LoginXML: true,
			LoadBoost: true, StartupSync: true, TuneWorker: true, DirectPaintThrough: 1.2,
			GameAssets: true, TurboAMF3: true, ExtendedWinINet: true,
		}
	default: // Existing profiles without a mode use the recommended setting.
		return Policy{
			Mode: Fast, PreloadOCX: true, LoginPool: true, LoginXML: true,
			LoadBoost: true, StartupSync: true, TuneWorker: true, DirectPaintThrough: 2.4,
		}
	}
}
