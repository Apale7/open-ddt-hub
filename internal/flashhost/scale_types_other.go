//go:build !windows

package flashhost

const (
	DefaultDesignWidth  = 1000
	DefaultDesignHeight = 600

	ScaleModeShowAll  = 0
	ScaleModeNoBorder = 1
	ScaleModeExactFit = 2
	ScaleModeNoScale  = 3
)

// ScalePreset defines the supported logical-DPI window tiers (all strictly 5:3 for the game stage).
type ScalePreset string

const (
	PresetStandard  ScalePreset = "standard"  // 1000x600 logical DIP (1.0x), zero black bars
	PresetMedium    ScalePreset = "medium"    // 1250x750 logical DIP (1.25x), zero black bars
	PresetLarge     ScalePreset = "large"     // 1500x900 logical DIP (1.5x, clamped to work area at exact 5:3), zero black bars
	PresetMaximized ScalePreset = "maximized" // Full work-area height, centered strict 5:3 stage (side wings reserved for shell)
)

// PresetLogicalSize returns the logical DIP width and height for a windowed preset.
func PresetLogicalSize(p ScalePreset) (w, h int, ok bool) {
	switch p {
	case PresetStandard:
		return 1000, 600, true
	case PresetMedium:
		return 1250, 750, true
	case PresetLarge:
		return 1500, 900, true
	default:
		return 0, 0, false
	}
}
