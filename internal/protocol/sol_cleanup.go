package protocol

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const maxSeedRoadSOLBytes = 512 << 10 // 512 KiB safety bound matching sound_sol.go

var reLegacyAssetCacheSOL = regexp.MustCompile(`(?i)^asset-cache-[0-9a-f]{16,64}-proxy-.*\.sol$`)

// DefaultFlashSharedObjectsRoot returns the current user's Adobe Flash #SharedObjects directory.
func DefaultFlashSharedObjectsRoot() string {
	appData := strings.TrimSpace(os.Getenv("APPDATA"))
	if appData == "" {
		if cfgDir, err := os.UserConfigDir(); err == nil {
			appData = cfgDir
		}
	}
	if appData == "" {
		return ""
	}
	return filepath.Join(appData, "Macromedia", "Flash Player", "#SharedObjects")
}

// GCLegacyLoopbackAssetSOLs removes ONLY flat resource-cache SOL files positively attributable to
// DDT Hub's legacy localhost proxy (`asset-cache-<hex>-proxy-*.sol`) under `#SharedObjects/<salt>/127.0.0.1/`.
// It NEVER deletes unknown `.sol` files, `##*` hash directories, `http---*.sol`, `road.sol`,
// other host directories, or Flash `settings.sol`.
func GCLegacyLoopbackAssetSOLs(sharedObjectsRoot string) (removed, failed int, bytesFreed int64) {
	root := strings.TrimSpace(sharedObjectsRoot)
	if root == "" {
		return 0, 0, 0
	}
	saltDirs, err := os.ReadDir(root)
	if err != nil {
		return 0, 0, 0
	}
	for _, salt := range saltDirs {
		if !salt.IsDir() {
			continue
		}
		loopDir := filepath.Join(root, salt.Name(), "127.0.0.1")
		entries, err := os.ReadDir(loopDir)
		if err != nil {
			continue
		}
		for _, de := range entries {
			if de.IsDir() {
				continue
			}
			name := de.Name()
			if !reLegacyAssetCacheSOL.MatchString(name) {
				continue
			}
			fullPath := filepath.Join(loopDir, name)
			var sz int64
			if info, statErr := de.Info(); statErr == nil {
				sz = info.Size()
			}
			if rmErr := os.Remove(fullPath); rmErr != nil {
				if !os.IsNotExist(rmErr) {
					failed++
				}
				continue
			}
			removed++
			bytesFreed += sz
		}
	}
	return removed, failed, bytesFreed
}

// RunLegacyLoopbackSOLGCOnce runs GCLegacyLoopbackAssetSOLs once and writes markerPath ONLY when
// zero retryable deletion failures occurred (so locked files automatically retry on next launch).
func RunLegacyLoopbackSOLGCOnce(sharedObjectsRoot, markerPath string) (removed, failed int, bytesFreed int64, skipped bool) {
	markerPath = strings.TrimSpace(markerPath)
	if markerPath != "" {
		if _, err := os.Stat(markerPath); err == nil {
			return 0, 0, 0, true
		}
	}
	removed, failed, bytesFreed = GCLegacyLoopbackAssetSOLs(sharedObjectsRoot)
	if failed == 0 && markerPath != "" {
		_ = os.MkdirAll(filepath.Dir(markerPath), 0o755)
		_ = os.WriteFile(markerPath, []byte("ok\n"), 0o644)
	}
	return removed, failed, bytesFreed, false
}

// MoviePrefixRelSegments turns a validated bridge movie prefix ("/movie/" or "/m/<host>/")
// into safe relative path segments for Flash #SharedObjects under 127.0.0.1.
func MoviePrefixRelSegments(moviePrefix string) ([]string, bool) {
	p := strings.TrimSpace(moviePrefix)
	if p == "/movie/" {
		return []string{"movie"}, true
	}
	if strings.HasPrefix(p, "/m/") && strings.HasSuffix(p, "/") {
		host := strings.TrimSuffix(strings.TrimPrefix(p, "/m/"), "/")
		if clean := sanitizeMovieHostSegment(host); clean != "" && clean == host {
			return []string{"m", clean}, true
		}
	}
	return nil, false
}

// SeedProxiedRoadSOL performs a one-time atomic (O_CREATE|O_EXCL) copy of a player's existing
// in-game settings (`road.sol`) into the proxied 127.0.0.1 movie path so enabling MovieProxy
// never resets audio/display preferences. Safe under concurrent multi-account launches.
func SeedProxiedRoadSOL(sharedObjectsRoot, origHost, moviePrefix string) (seeded bool, dstPath string) {
	root := strings.TrimSpace(sharedObjectsRoot)
	host := sanitizeMovieHostSegment(origHost)
	segs, ok := MoviePrefixRelSegments(moviePrefix)
	if root == "" || host == "" || !ok {
		return false, ""
	}
	saltDirs, err := os.ReadDir(root)
	if err != nil {
		return false, ""
	}
	for _, salt := range saltDirs {
		if !salt.IsDir() {
			continue
		}
		saltPath := filepath.Join(root, salt.Name())
		dstParts := append([]string{saltPath, "127.0.0.1"}, segs...)
		dstParts = append(dstParts, "DDT_Loading.swf", "road.sol")
		target := filepath.Join(dstParts...)

		if info, stErr := os.Stat(target); stErr == nil && !info.IsDir() && info.Size() > 16 {
			return false, target
		}

		// Candidate sources:
		//  1. Original server host road.sol (standard / legacy fast mode)
		//  2. Legacy shared /movie/road.sol (only when migrating to per-host /m/<host>/ and #1 absent)
		candidates := []string{
			filepath.Join(saltPath, host, "DDT_Loading.swf", "road.sol"),
		}
		if len(segs) == 2 && segs[0] == "m" {
			candidates = append(candidates, filepath.Join(saltPath, "127.0.0.1", "movie", "DDT_Loading.swf", "road.sol"))
		}

		var srcBytes []byte
		for _, cand := range candidates {
			info, err := os.Stat(cand)
			if err != nil || info.IsDir() || info.Size() <= 16 || info.Size() > maxSeedRoadSOLBytes {
				continue
			}
			raw, rErr := os.ReadFile(cand)
			if rErr == nil && len(raw) > 16 && raw[0] == 0x00 && raw[1] == 0xBF {
				srcBytes = raw
				break
			}
		}
		if len(srcBytes) == 0 {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			continue
		}
		// Atomic create-only write: if two same-server workers race, only one succeeds and neither truncates.
		f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			if os.IsExist(err) {
				return false, target
			}
			continue
		}
		_, wErr := f.Write(srcBytes)
		cErr := f.Close()
		if wErr != nil || cErr != nil {
			_ = os.Remove(target)
			continue
		}
		return true, target
	}
	return false, ""
}
