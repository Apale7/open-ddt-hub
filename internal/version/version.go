package version

import (
	"strconv"
	"strings"
)

// Build-time injectable release variables (-ldflags "-X ddt-hub/internal/version.Version=0.1.0 ...").
var Version = "0.12.0"

// Current returns the normalized semantic version without a leading "v" (e.g. "0.1.0").
func Current() string {
	v := Normalize(Version)
	if v == "" {
		return "0.1.0"
	}
	return v
}

// Display returns the human-facing version label prefixed with "v" (e.g. "v0.1.0").
func Display() string {
	return "v" + Current()
}

// DisplayWithChannel returns the display version with channel tag when running a dedicated channel build.
func DisplayWithChannel() string {
	if StreamerEdition {
		return Display() + " · 主播版"
	}
	return Display()
}

// EditionName returns the stable edition identifier ("streamer" or "pro").
func EditionName() string {
	if StreamerEdition {
		return "streamer"
	}
	return "pro"
}

// NormalizeChannel canonicalizes release channel names.
// Empty string, "pro", or "default" maps to "" (the standard Pro channel).
func NormalizeChannel(raw string) string {
	switch s := strings.ToLower(strings.TrimSpace(raw)); s {
	case "", "pro", "default":
		return ""
	default:
		return s
	}
}

// Normalize strips surrounding whitespace and an optional leading "v"/"V".
func Normalize(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

type parsedSemVer struct {
	nums [3]int
	pre  string
}

func parse(raw string) (parsedSemVer, bool) {
	s := Normalize(raw)
	if s == "" {
		return parsedSemVer{}, false
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return parsedSemVer{}, false
	}
	var out parsedSemVer
	out.pre = pre
	for i := 0; i < 3 && i < len(parts); i++ {
		if parts[i] == "" {
			return parsedSemVer{}, false
		}
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return parsedSemVer{}, false
		}
		out.nums[i] = n
	}
	return out, true
}

// IsValid reports whether raw parses as a clean numeric semantic version.
func IsValid(raw string) bool {
	_, ok := parse(raw)
	return ok
}

// Compare compares two semantic version strings (with or without leading "v"):
//
//	-1 if a < b
//	 0 if a == b
//	+1 if a > b
func Compare(a, b string) int {
	pa, oka := parse(a)
	pb, okb := parse(b)
	if !oka && !okb {
		return strings.Compare(Normalize(a), Normalize(b))
	}
	if !oka {
		return -1
	}
	if !okb {
		return 1
	}
	for i := 0; i < 3; i++ {
		if pa.nums[i] < pb.nums[i] {
			return -1
		}
		if pa.nums[i] > pb.nums[i] {
			return 1
		}
	}
	// Release > pre-release (e.g. 0.1.0 > 0.1.0-rc.1)
	if pa.pre == "" && pb.pre != "" {
		return 1
	}
	if pa.pre != "" && pb.pre == "" {
		return -1
	}
	return strings.Compare(pa.pre, pb.pre)
}

// WindowsQuad returns [major, minor, patch, 0] for PE VS_VERSION_INFO resources.
func WindowsQuad(raw string) [4]uint16 {
	p, ok := parse(raw)
	if !ok {
		return [4]uint16{0, 1, 0, 0}
	}
	clamp := func(v int) uint16 {
		if v < 0 {
			return 0
		}
		if v > 65535 {
			return 65535
		}
		return uint16(v)
	}
	return [4]uint16{clamp(p.nums[0]), clamp(p.nums[1]), clamp(p.nums[2]), 0}
}
