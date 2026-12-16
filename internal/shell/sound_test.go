//go:build windows

package shell

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ddt-hub/internal/account"
)

func buildSyntheticRoadSOLAMF3(soundVol float64, asDouble bool, allowSound bool) []byte {
	var body bytes.Buffer
	writeAMF3Str := func(s string) {
		body.WriteByte(byte((len(s) << 1) | 1))
		body.WriteString(s)
	}

	// Leading Flash Player 10+ Dictionary (0x11) + Object (0x0A) + traits ref, mirroring real DDTank road.sol.
	writeAMF3Str("deleteMail")
	body.Write([]byte{0x11, 0x01, 0x00, 0x00})

	writeAMF3Str("AuctionIDs")
	body.Write([]byte{0x0A, 0x0B, 0x01, 0x01, 0x00})

	writeAMF3Str("StoreBuyInfo")
	body.Write([]byte{0x0A, 0x01, 0x01, 0x00})

	writeAMF3Str("allowSound")
	if allowSound {
		body.WriteByte(0x03)
	} else {
		body.WriteByte(0x02)
	}
	body.WriteByte(0x00)

	writeAMF3Str("soundVolumn")
	if asDouble {
		body.WriteByte(0x05)
		_ = binary.Write(&body, binary.BigEndian, math.Float64bits(soundVol))
	} else {
		body.WriteByte(0x04)
		body.WriteByte(byte(int(soundVol) & 0x7F))
	}
	body.WriteByte(0x00)

	var sol bytes.Buffer
	sol.Write([]byte{0x00, 0xBF})
	// Body length includes TCSO(4)+tag(6)+nameLen(2)+"road"(4)+encoding(4)+props
	bodyLen := uint32(4 + 6 + 2 + 4 + 4 + body.Len())
	_ = binary.Write(&sol, binary.BigEndian, bodyLen)
	sol.WriteString("TCSO")
	sol.Write([]byte{0x00, 0x04, 0x00, 0x00, 0x00, 0x00})
	_ = binary.Write(&sol, binary.BigEndian, uint16(4))
	sol.WriteString("road")
	_ = binary.Write(&sol, binary.BigEndian, uint32(3)) // AMF3
	sol.Write(body.Bytes())
	return sol.Bytes()
}

func buildSyntheticRoadSOLAMF0(soundVol float64, allowSound bool) []byte {
	var body bytes.Buffer
	writeUTF8 := func(s string) {
		_ = binary.Write(&body, binary.BigEndian, uint16(len(s)))
		body.WriteString(s)
	}
	writeUTF8("allowSound")
	body.WriteByte(0x01)
	if allowSound {
		body.WriteByte(1)
	} else {
		body.WriteByte(0)
	}
	body.WriteByte(0x00)

	writeUTF8("soundVolumn")
	body.WriteByte(0x00)
	_ = binary.Write(&body, binary.BigEndian, math.Float64bits(soundVol))
	body.WriteByte(0x00)

	var sol bytes.Buffer
	sol.Write([]byte{0x00, 0xBF})
	bodyLen := uint32(4 + 6 + 2 + 4 + 4 + body.Len())
	_ = binary.Write(&sol, binary.BigEndian, bodyLen)
	sol.WriteString("TCSO")
	sol.Write([]byte{0x00, 0x04, 0x00, 0x00, 0x00, 0x00})
	_ = binary.Write(&sol, binary.BigEndian, uint16(4))
	sol.WriteString("road")
	_ = binary.Write(&sol, binary.BigEndian, uint32(0)) // AMF0
	sol.Write(body.Bytes())
	return sol.Bytes()
}

func TestParseRoadSOLAMF3AndAMF0(t *testing.T) {
	// 1. AMF3 integer (9%, allowSound=true)
	st, err := parseRoadSOL(buildSyntheticRoadSOLAMF3(9, false, true))
	if err != nil {
		t.Fatalf("parseRoadSOL AMF3 int: %v", err)
	}
	if !st.HasSoundVolume || st.SoundVolume != 9 || !st.HasAllowSound || !st.AllowSound {
		t.Fatalf("unexpected AMF3 int settings: %+v", st)
	}

	// 2. AMF3 double (37.5%, allowSound=false)
	st, err = parseRoadSOL(buildSyntheticRoadSOLAMF3(37.5, true, false))
	if err != nil {
		t.Fatalf("parseRoadSOL AMF3 double: %v", err)
	}
	if !st.HasSoundVolume || math.Abs(st.SoundVolume-37.5) > 1e-6 || !st.HasAllowSound || st.AllowSound {
		t.Fatalf("unexpected AMF3 double settings: %+v", st)
	}

	// 3. AMF0 number (64%, allowSound=true)
	st, err = parseRoadSOL(buildSyntheticRoadSOLAMF0(64, true))
	if err != nil {
		t.Fatalf("parseRoadSOL AMF0: %v", err)
	}
	if !st.HasSoundVolume || st.SoundVolume != 64 || !st.AllowSound {
		t.Fatalf("unexpected AMF0 settings: %+v", st)
	}
}

func TestFindAndReadGameSoundSettingsHostPriority(t *testing.T) {
	root := t.TempDir()

	// Empty directory -> default fallback (50%)
	def := findAndReadGameSoundSettings(root, "s2000.ddt.7road.net")
	if def.Source != "default" || def.SoundVolume != defaultGameSFXVolume {
		t.Fatalf("expected default %v, got %+v", defaultGameSFXVolume, def)
	}

	p2000 := filepath.Join(root, "SALT1234", "s2000.ddt.7road.net", "DDT_Loading.swf", "road.sol")
	p3000 := filepath.Join(root, "SALT1234", "s3000.ddt.7road.net", "DDT_Loading.swf", "road.sol")
	if err := os.MkdirAll(filepath.Dir(p2000), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p3000), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2000, buildSyntheticRoadSOLAMF3(12, false, true), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p3000, buildSyntheticRoadSOLAMF3(78, false, true), 0o644); err != nil {
		t.Fatal(err)
	}
	// Make s3000 newer than s2000
	older := time.Now().Add(-10 * time.Minute)
	newer := time.Now()
	_ = os.Chtimes(p2000, older, older)
	_ = os.Chtimes(p3000, newer, newer)

	// Host-specific query must prefer s2000 even though s3000 is newer
	st2000 := findAndReadGameSoundSettings(root, "http://s2000.ddt.7road.net/DDT_Loading.swf")
	if st2000.Source != "game" || st2000.SoundVolume != 12 {
		t.Fatalf("expected s2000 volume=12, got %+v", st2000)
	}

	// Unspecified host falls back to the newest road.sol (s3000 = 78)
	stAny := findAndReadGameSoundSettings(root, "")
	if stAny.Source != "game" || stAny.SoundVolume != 78 {
		t.Fatalf("expected newest volume=78, got %+v", stAny)
	}

	// Hostless legacy 127.0.0.1/movie/DDT_Loading.swf/road.sol MUST NOT hijack s2000 even if newer!
	pLegacyMovie := filepath.Join(root, "SALT1234", "127.0.0.1", "movie", "DDT_Loading.swf", "road.sol")
	if err := os.MkdirAll(filepath.Dir(pLegacyMovie), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pLegacyMovie, buildSyntheticRoadSOLAMF3(99, false, true), 0o644); err != nil {
		t.Fatal(err)
	}
	future1 := time.Now().Add(2 * time.Minute)
	_ = os.Chtimes(pLegacyMovie, future1, future1)
	st2000Still := findAndReadGameSoundSettings(root, "s2000.ddt.7road.net")
	if st2000Still.Source != "game" || st2000Still.SoundVolume != 12 {
		t.Fatalf("legacy /movie/ road.sol must not hijack s2000; got %+v", st2000Still)
	}

	// Per-host proxied path 127.0.0.1/m/s2000.ddt.7road.net/DDT_Loading.swf/road.sol wins for s2000 (both explicit prefix & newest hostMatch)!
	pProxied2000 := filepath.Join(root, "SALT1234", "127.0.0.1", "m", "s2000.ddt.7road.net", "DDT_Loading.swf", "road.sol")
	if err := os.MkdirAll(filepath.Dir(pProxied2000), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pProxied2000, buildSyntheticRoadSOLAMF3(33, false, true), 0o644); err != nil {
		t.Fatal(err)
	}
	future2 := time.Now().Add(4 * time.Minute)
	_ = os.Chtimes(pProxied2000, future2, future2)
	stProxied := findAndReadGameSoundSettingsWithPrefix(root, "s2000.ddt.7road.net", "/m/s2000.ddt.7road.net/")
	if stProxied.Source != "game" || stProxied.SoundVolume != 33 {
		t.Fatalf("expected active proxied s2000 volume=33, got %+v", stProxied)
	}
	// s3000 must remain unaffected at 78!
	st3000 := findAndReadGameSoundSettings(root, "s3000.ddt.7road.net")
	if st3000.Source != "game" || st3000.SoundVolume != 78 {
		t.Fatalf("expected s3000 volume=78 isolated from s2000 proxied road.sol, got %+v", st3000)
	}
}

func TestParseAndScaleMono16PCM(t *testing.T) {
	wav := buildFallbackTurnAlertWAV()
	rate, pcm, ok := parseMono16WAV(wav)
	if !ok || rate != 22050 || len(pcm) == 0 {
		t.Fatalf("parseMono16WAV failed: ok=%v rate=%d len=%d", ok, rate, len(pcm))
	}

	src := make([]byte, 4)
	posVal := int16(10000)
	negVal := int16(-20000)
	binary.LittleEndian.PutUint16(src[0:2], uint16(posVal))
	binary.LittleEndian.PutUint16(src[2:4], uint16(negVal))

	scaled9 := scaleMono16PCM(src, 9)
	if got := int16(binary.LittleEndian.Uint16(scaled9[0:2])); got != 900 {
		t.Fatalf("expected 900 at 9%%, got %d", got)
	}
	if got := int16(binary.LittleEndian.Uint16(scaled9[2:4])); got != -1800 {
		t.Fatalf("expected -1800 at 9%%, got %d", got)
	}

	scaled0 := scaleMono16PCM(src, 0)
	if int16(binary.LittleEndian.Uint16(scaled0[0:2])) != 0 || int16(binary.LittleEndian.Uint16(scaled0[2:4])) != 0 {
		t.Fatalf("expected silence at 0%%")
	}

	scaled100 := scaleMono16PCM(src, 100)
	if !bytes.Equal(scaled100, src) {
		t.Fatalf("expected identical PCM at 100%%")
	}
}

func TestHandleTestTurnSoundReturnsSyncedVolume(t *testing.T) {
	tmp := t.TempDir()
	store, err := account.OpenStore(filepath.Join(tmp, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	solRoot := filepath.Join(tmp, "shared_objects")
	solPath := filepath.Join(solRoot, "ABCD1234", "s2000.ddt.7road.net", "DDT_Loading.swf", "road.sol")
	if err := os.MkdirAll(filepath.Dir(solPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(solPath, buildSyntheticRoadSOLAMF3(18, false, true), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr.turnSound.sharedObjectsRoot = solRoot
	mgr.turnSound.officialWAV = buildFallbackTurnAlertWAV()
	var gotVol int
	var gotVolSrc string
	mgr.turnSound.playHook = func(src string, wav []byte, vol int, volSrc string) {
		gotVol = vol
		gotVolSrc = volSrc
	}

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()

	cli := newShellAuthClient(srv)
	resp, err := cli.Post(srv.URL()+"/api/actions/test-turn-sound", "application/json", nil)
	if err != nil {
		t.Fatalf("POST test-turn-sound: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unexpected status %d", resp.StatusCode)
	}
	var payload struct {
		OK           bool   `json:"ok"`
		Source       string `json:"source"`
		Volume       int    `json:"volume"`
		VolumeSource string `json:"volume_source"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !payload.OK || payload.Source != "game" || payload.Volume != 18 || payload.VolumeSource != "game" {
		t.Fatalf("unexpected response payload: %+v", payload)
	}
	if gotVol != 18 || gotVolSrc != "game" {
		t.Fatalf("playHook got vol=%d src=%q, want 18/'game'", gotVol, gotVolSrc)
	}
}

func TestWASAPIIsolatedSessionSilentSmoke(t *testing.T) {
	// 80ms of all-zero 44.1kHz mono 16-bit PCM: exercises the real Windows WASAPI
	// dedicated-session pipeline with zero audible output.
	silentPCM := make([]byte, (44100*80/1000)*2)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := playWASAPIMono16(ctx, 44100, silentPCM); err != nil {
		if strings.Contains(err.Error(), "0x80070490") && os.Getenv("CI") != "" {
			t.Skipf("no audio output endpoint on CI runner: %v", err)
		}
		t.Fatalf("playWASAPIMono16 failed: %v", err)
	}
}

func TestRealHostRoadSOLIfPresent(t *testing.T) {
	root := defaultFlashSharedObjectsRoot()
	if root == "" {
		t.Skip("no Flash #SharedObjects root")
	}
	st := findAndReadGameSoundSettings(root, "")
	if st.Source != "game" || st.FilePath == "" {
		t.Skip("no road.sol present on host")
	}
	raw, err := os.ReadFile(st.FilePath)
	if err != nil {
		t.Fatalf("read real road.sol: %v", err)
	}
	// Verify strict structured parse succeeds without errors on real Flash road.sol
	parsed, err := parseRoadSOL(raw)
	if err != nil {
		t.Fatalf("parseRoadSOL(%s) returned error: %v", st.FilePath, err)
	}
	if !parsed.HasSoundVolume {
		t.Fatalf("expected soundVolumn in %s, got %+v", st.FilePath, parsed)
	}
	t.Logf("Real road.sol parsed cleanly: path=%s soundVolumn=%.1f%% allowSound=%v", st.FilePath, parsed.SoundVolume, parsed.AllowSound)
}
