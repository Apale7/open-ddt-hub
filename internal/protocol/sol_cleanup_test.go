package protocol

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func TestGCLegacyLoopbackAssetSOLsPositiveAttributionOnly(t *testing.T) {
	root := t.TempDir()
	salt := filepath.Join(root, "ABCD1234")
	loopDir := filepath.Join(salt, "127.0.0.1")
	otherHostDir := filepath.Join(salt, "s2000.ddt.7road.net")
	hashSubDir := filepath.Join(loopDir, "##07DEB87574428BBC")
	roadDir := filepath.Join(loopDir, "movie", "DDT_Loading.swf")
	sevenRoadDir := filepath.Join(loopDir, "#7road")

	for _, d := range []string{loopDir, otherHostDir, hashSubDir, roadDir, sevenRoadDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Positively attributable legacy DDT Hub proxy asset SOLs (MUST be removed)
	legacy1 := filepath.Join(loopDir, "asset-cache-fbbf192ef4f912e7-proxy-h-ddts-cdnres-aiykj-com-flash-2_v3_6_2_u81-png.sol")
	legacy2 := filepath.Join(loopDir, "asset-cache-2643c0ab8fac9975a1cde4f15b1072df-proxy-68747470-foo.sol")
	// Files that MUST NEVER be deleted by auto-GC
	unknownRoot := filepath.Join(loopDir, "other_local_flash_app.sol")
	httpGeneric := filepath.Join(loopDir, "http---example-com-a.sol")
	hashFile := filepath.Join(hashSubDir, "00000001.sol")
	roadSOL := filepath.Join(roadDir, "road.sol")
	otherHostAsset := filepath.Join(otherHostDir, "asset-cache-fbbf192ef4f912e7-proxy-h-ddts-cdnres-foo.sol")
	filesSOL := filepath.Join(sevenRoadDir, "files.sol")

	for _, p := range []string{legacy1, legacy2, unknownRoot, httpGeneric, hashFile, roadSOL, otherHostAsset, filesSOL} {
		if err := os.WriteFile(p, bytes.Repeat([]byte("X"), 128), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	marker := filepath.Join(t.TempDir(), ".sol_gc_v1")
	removed, failed, freed, skipped := RunLegacyLoopbackSOLGCOnce(root, marker)
	if skipped || failed != 0 || removed != 2 || freed != 256 {
		t.Fatalf("unexpected GC result: removed=%d failed=%d freed=%d skipped=%v", removed, failed, freed, skipped)
	}
	for _, gone := range []string{legacy1, legacy2} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected legacy asset SOL %s to be removed", filepath.Base(gone))
		}
	}
	for _, kept := range []string{unknownRoot, httpGeneric, hashFile, roadSOL, otherHostAsset, filesSOL} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("non-legacy file %s MUST be preserved, got err=%v", kept, err)
		}
	}

	// Second run must skip cleanly via marker
	_, _, _, skipped2 := RunLegacyLoopbackSOLGCOnce(root, marker)
	if !skipped2 {
		t.Fatalf("expected second RunLegacyLoopbackSOLGCOnce to skip via marker")
	}
}

func TestSeedProxiedRoadSOLAtomicAndNoOverwrite(t *testing.T) {
	root := t.TempDir()
	salt := filepath.Join(root, "SALT9999")
	origPath := filepath.Join(salt, "s2000.ddt.7road.net", "DDT_Loading.swf", "road.sol")
	if err := os.MkdirAll(filepath.Dir(origPath), 0o755); err != nil {
		t.Fatal(err)
	}
	origPayload := append([]byte{0x00, 0xBF, 0x00, 0x00, 0x00, 0x20}, bytes.Repeat([]byte("A"), 32)...)
	if err := os.WriteFile(origPath, origPayload, 0o644); err != nil {
		t.Fatal(err)
	}

	// Concurrent multi-account race on same server: exactly 1 goroutine seeds, all see intact file.
	var seededCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, _ := SeedProxiedRoadSOL(root, "s2000.ddt.7road.net", "/m/s2000.ddt.7road.net/"); ok {
				seededCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if seededCount.Load() != 1 {
		t.Fatalf("expected exactly 1 atomic seed winner, got %d", seededCount.Load())
	}

	dst := filepath.Join(salt, "127.0.0.1", "m", "s2000.ddt.7road.net", "DDT_Loading.swf", "road.sol")
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, origPayload) {
		t.Fatalf("seeded road.sol mismatch: err=%v len=%d", err, len(got))
	}

	// Modify destination (user changed volume in proxied mode) -> subsequent seed MUST NOT overwrite!
	userModified := append([]byte{0x00, 0xBF, 0x00, 0x00, 0x00, 0x20}, bytes.Repeat([]byte("Z"), 32)...)
	if err := os.WriteFile(dst, userModified, 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, _ := SeedProxiedRoadSOL(root, "s2000.ddt.7road.net", "/m/s2000.ddt.7road.net/"); ok {
		t.Fatalf("SeedProxiedRoadSOL must not overwrite existing target road.sol")
	}
	got2, _ := os.ReadFile(dst)
	if !bytes.Equal(got2, userModified) {
		t.Fatalf("existing destination road.sol was overwritten!")
	}
}
