//go:build windows

package shell

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	coinitMultithreaded                  = 0x0
	rpcEChangedMode                      = 0x80010106
	clsctxAllAudio                       = 0x17
	audclntSharemodeShared               = 0
	audclntStreamflagsAutoconvertPCM     = 0x80000000
	audclntStreamflagsSrcDefaultQuality  = 0x08000000
	waveFormatPCM                        = 1
	waveFormatIEEEFloat                  = 3
	waveFormatExtensible                 = 0xFFFE
	wasapiBufferDurationHNS              = 200 * 10000 // 200ms in 100ns units
)

type audioGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type waveFormatEx struct {
	WFormatTag      uint16
	NChannels       uint16
	NSamplesPerSec  uint32
	NAvgBytesPerSec uint32
	NBlockAlign     uint16
	WBitsPerSample  uint16
	CbSize          uint16
}

var (
	procCoInitializeExAudio   = modOle32.NewProc("CoInitializeEx")
	procCoUninitializeAudio   = modOle32.NewProc("CoUninitialize")
	procCoCreateInstanceAudio = modOle32.NewProc("CoCreateInstance")
	procCoTaskMemFreeAudio    = modOle32.NewProc("CoTaskMemFree")

	clsidMMDeviceEnumeratorAudio = audioGUID{0xBCDE0395, 0xE52F, 0x467C, [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumeratorAudio  = audioGUID{0xA95664D2, 0x9614, 0x4F35, [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioClientAudio         = audioGUID{0x1CB9AD4C, 0xDBFA, 0x4C32, [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidIAudioRenderClientAudio   = audioGUID{0xF294ACFC, 0x3146, 0x4483, [8]byte{0xA7, 0xBF, 0xAD, 0xDC, 0xA7, 0xC2, 0x60, 0xE2}}
	iidISimpleAudioVolumeAudio   = audioGUID{0x87CE5498, 0x68D6, 0x44E5, [8]byte{0x92, 0x15, 0x6D, 0xA4, 0x7E, 0xF8, 0x83, 0xD8}}

	ksSubFormatIEEEFloat = audioGUID{0x00000003, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	ksSubFormatPCM       = audioGUID{0x00000001, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}

	// Dedicated WASAPI AudioSessionGuid for DDT Hub's turn-alert chime.
	// Completely isolated from the default GUID_NULL session whose persisted Windows
	// Audio PolicyConfig is muted to 0% whenever a background Flash --worker mutes itself.
	guidTurnAlertAudioSession = audioGUID{
		0x6D8C4E2B, 0x91A4, 0x4F3D,
		[8]byte{0xB7, 0x2E, 0x8A, 0x51, 0xC4, 0x93, 0x0F, 0x16},
	}
)

// TurnSoundResult describes the audio source and resolved in-game SFX volume used for playback.
type TurnSoundResult struct {
	Source         string `json:"source"`                     // "game" | "fallback"
	Volume         int    `json:"volume"`                     // 0..100 synchronized from game road.sol (or default 50)
	VolumeSource   string `json:"volume_source"`              // "game" | "default"
	GameSoundMuted bool   `json:"game_sound_muted,omitempty"` // true when in-game allowSound checkbox is off
}

// turnSoundPlayer manages playback and local caching of Classic DDTank's authentic
// turn-start SFX (Sound016 from audio.swf), with an instant in-memory synthesized
// chime fallback if the cached WAV is not yet fetched.
//
// Playback runs on a dedicated WASAPI AudioSessionGuid so background --worker mutes
// (which share the same ddthub.exe path and mutate GUID_NULL's PolicyConfig) can never
// silence the main shell's turn alert chime. Volume automatically mirrors Classic DDTank's
// in-game SFX volume (soundVolumn in Flash road.sol).
type turnSoundPlayer struct {
	cacheDir          string
	sharedObjectsRoot string
	httpClient        *http.Client

	mu           sync.Mutex
	fallbackWAV  []byte
	officialWAV  []byte
	lastPlayAt   time.Time
	fetching     bool
	fetchDone    chan struct{}
	lastFailAt   time.Time
	lastURL      string
	activeCancel context.CancelFunc
	activeDone   chan struct{}

	// Optional test hook replacing actual Win32 WASAPI output.
	playHook func(source string, wav []byte, volume int, volumeSource string)
}

func newTurnSoundPlayer(cacheDir string) *turnSoundPlayer {
	p := &turnSoundPlayer{
		cacheDir:          cacheDir,
		sharedObjectsRoot: defaultFlashSharedObjectsRoot(),
		httpClient:        &http.Client{Timeout: 12 * time.Second},
		fallbackWAV:       buildFallbackTurnAlertWAV(),
	}
	p.loadFromDiskCache()
	return p
}

func (p *turnSoundPlayer) cacheFilePath() string {
	if p.cacheDir == "" {
		return ""
	}
	return filepath.Join(p.cacheDir, turnAlertCacheFilename)
}

func (p *turnSoundPlayer) loadFromDiskCache() bool {
	path := p.cacheFilePath()
	if path == "" {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil || !isValidWAV(raw) {
		return false
	}
	p.mu.Lock()
	if len(p.officialWAV) == 0 {
		p.officialWAV = raw
	}
	p.mu.Unlock()
	return true
}

func (p *turnSoundPlayer) saveToDiskCache(wav []byte) {
	path := p.cacheFilePath()
	if path == "" || !isValidWAV(wav) {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, wav, 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(path)
		if err2 := os.Rename(tmp, path); err2 != nil {
			_ = os.Remove(tmp)
		}
	}
}

// WarmAsync ensures the original game Sound016 WAV is cached locally without blocking the caller.
func (p *turnSoundPlayer) WarmAsync(flashSite string) {
	targetURL := buildAudioSWFURL(flashSite)
	p.mu.Lock()
	if len(p.officialWAV) > 0 || p.fetching {
		p.mu.Unlock()
		return
	}
	// Back off repeated failures to the exact same URL for 5 minutes; a new FlashSite URL retries immediately.
	if !p.lastFailAt.IsZero() && p.lastURL == targetURL && time.Since(p.lastFailAt) < 5*time.Minute {
		p.mu.Unlock()
		return
	}
	p.fetching = true
	p.lastURL = targetURL
	done := make(chan struct{})
	p.fetchDone = done
	p.mu.Unlock()

	go func() {
		defer func() {
			p.mu.Lock()
			p.fetching = false
			close(done)
			p.mu.Unlock()
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		wav, err := p.fetchAndExtract(ctx, targetURL)
		if err != nil {
			log.Printf("[shell] turn sound warm failed (%s): %v", targetURL, err)
			p.mu.Lock()
			p.lastFailAt = time.Now()
			p.mu.Unlock()
			return
		}
		p.saveToDiskCache(wav)
		p.mu.Lock()
		if len(p.officialWAV) == 0 {
			p.officialWAV = wav
		}
		p.lastFailAt = time.Time{}
		p.mu.Unlock()
		log.Printf("[shell] turn sound %s ready (%d bytes, cached)", turnAlertSymbolName, len(wav))
	}()
}

func (p *turnSoundPlayer) fetchAndExtract(ctx context.Context, audioSWFURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, audioSWFURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64)")
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAudioSWFBytes))
	if err != nil {
		return nil, err
	}
	return extractSWFSoundWAV(raw, turnAlertSymbolName)
}

func (p *turnSoundPlayer) currentWAV() (wav []byte, source string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.officialWAV) > 0 {
		return p.officialWAV, "game"
	}
	return p.fallbackWAV, "fallback"
}

func (p *turnSoundPlayer) resolveVolume(movieHost, proxyPrefix string) gameSoundSettings {
	p.mu.Lock()
	root := p.sharedObjectsRoot
	p.mu.Unlock()
	return findAndReadGameSoundSettingsWithPrefix(root, movieHost, proxyPrefix)
}

func (p *turnSoundPlayer) play(movieHost, proxyPrefix string, bypassCooldown bool) TurnSoundResult {
	wav, source := p.currentWAV()
	volSettings := p.resolveVolume(movieHost, proxyPrefix)
	volInt := int(math.Round(clampSoundVolume(volSettings.SoundVolume)))
	res := TurnSoundResult{
		Source:         source,
		Volume:         volInt,
		VolumeSource:   volSettings.Source,
		GameSoundMuted: volSettings.HasAllowSound && !volSettings.AllowSound,
	}
	if len(wav) == 0 {
		return res
	}

	now := time.Now()
	p.mu.Lock()
	if !bypassCooldown && !p.lastPlayAt.IsZero() && now.Sub(p.lastPlayAt) < 450*time.Millisecond {
		p.mu.Unlock()
		return res
	}
	p.lastPlayAt = now
	hook := p.playHook
	p.mu.Unlock()

	if hook != nil {
		hook(source, wav, volInt, volSettings.Source)
		return res
	}

	if volSettings.SoundVolume <= 0 {
		p.Stop()
		return res
	}

	sampleRate, rawPCM, ok := parseMono16WAV(wav)
	if !ok || len(rawPCM) < 2 {
		return res
	}
	scaledPCM := scaleMono16PCM(rawPCM, volSettings.SoundVolume)

	// Cancel any in-flight preview/alert playback cleanly before starting the new stream.
	p.mu.Lock()
	prevCancel := p.activeCancel
	prevDone := p.activeDone
	playCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	p.activeCancel = cancel
	p.activeDone = done
	p.mu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}

	go func() {
		defer close(done)
		defer cancel()
		if prevDone != nil {
			select {
			case <-prevDone:
			case <-time.After(150 * time.Millisecond):
			case <-playCtx.Done():
				return
			}
		}
		if playCtx.Err() != nil {
			return
		}
		if err := playWASAPIMono16(playCtx, sampleRate, scaledPCM); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("[shell] WASAPI turn alert playback failed: %v", err)
		}
	}()

	return res
}

// Play asynchronously plays the turn alert sound with anti-spam cooldown, synchronized to the
// triggering session's in-game SFX volume.
func (p *turnSoundPlayer) Play(movieHost string, proxyPrefix ...string) TurnSoundResult {
	pref := ""
	if len(proxyPrefix) > 0 {
		pref = proxyPrefix[0]
	}
	return p.play(movieHost, pref, false)
}

// PlayTest plays the turn alert immediately for the Settings preview button.
// If the official game sound hasn't finished caching yet, it briefly waits for
// an in-flight/triggered fetch so first-time users hear the real Classic sound.
func (p *turnSoundPlayer) PlayTest(ctx context.Context, movieHost string, proxyPrefix ...string) TurnSoundResult {
	pref := ""
	if len(proxyPrefix) > 0 {
		pref = proxyPrefix[0]
	}
	p.mu.Lock()
	hasOfficial := len(p.officialWAV) > 0
	p.mu.Unlock()

	if !hasOfficial {
		p.WarmAsync("")
		p.mu.Lock()
		done := p.fetchDone
		p.mu.Unlock()
		if done != nil {
			waitCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			select {
			case <-done:
			case <-waitCtx.Done():
			}
			cancel()
		}
	}
	return p.play(movieHost, pref, true)
}

// Stop halts any currently playing async WASAPI turn alert sound.
func (p *turnSoundPlayer) Stop() {
	p.mu.Lock()
	cancel := p.activeCancel
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Close halts any active async WASAPI playback and waits briefly for COM teardown.
func (p *turnSoundPlayer) Close() {
	p.mu.Lock()
	cancel := p.activeCancel
	done := p.activeDone
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(300 * time.Millisecond):
		}
	}
}

// --- WAV Parsing & Linear Gain Scaling (matching Flash SoundTransform.volume) ---

func parseMono16WAV(wav []byte) (sampleRate int, pcm []byte, ok bool) {
	if len(wav) < 44 || string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		return 0, nil, false
	}
	pos := 12
	var gotFmt bool
	for pos+8 <= len(wav) {
		chunkID := string(wav[pos : pos+4])
		chunkSize := int(binary.LittleEndian.Uint32(wav[pos+4 : pos+8]))
		pos += 8
		if chunkSize < 0 || pos+chunkSize > len(wav) {
			break
		}
		chunk := wav[pos : pos+chunkSize]
		switch chunkID {
		case "fmt ":
			if len(chunk) < 16 {
				return 0, nil, false
			}
			audioFmt := binary.LittleEndian.Uint16(chunk[0:2])
			channels := binary.LittleEndian.Uint16(chunk[2:4])
			rate := binary.LittleEndian.Uint32(chunk[4:8])
			bits := binary.LittleEndian.Uint16(chunk[14:16])
			if audioFmt != waveFormatPCM || channels != 1 || bits != 16 || rate == 0 {
				return 0, nil, false
			}
			sampleRate = int(rate)
			gotFmt = true
		case "data":
			pcm = chunk[:len(chunk)&^1]
		}
		pos += chunkSize
		if (chunkSize & 1) != 0 {
			pos++
		}
	}
	return sampleRate, pcm, gotFmt && len(pcm) >= 2
}

// scaleMono16PCM applies linear amplitude scaling (volumePct / 100.0) matching Flash Player's
// SoundTransform.volume so the turn chime matches the exact acoustic loudness of in-game SFX.
func scaleMono16PCM(pcm []byte, volumePct float64) []byte {
	n := len(pcm) &^ 1
	out := make([]byte, n)
	gain := clampSoundVolume(volumePct) / 100.0
	if gain <= 0 {
		return out
	}
	if gain >= 0.9999 {
		copy(out, pcm[:n])
		return out
	}
	for i := 0; i < n; i += 2 {
		s := int16(binary.LittleEndian.Uint16(pcm[i : i+2]))
		scaled := int32(math.Round(float64(s) * gain))
		if scaled > 32767 {
			scaled = 32767
		} else if scaled < -32768 {
			scaled = -32768
		}
		binary.LittleEndian.PutUint16(out[i:i+2], uint16(int16(scaled)))
	}
	return out
}

// --- Pure Go Win32 WASAPI Isolated-Session Renderer ---

func audioHRSucceeded(hr uintptr) bool {
	return int32(uint32(hr)) >= 0
}

// WASAPI writes through output pointers passed as uintptr. Keep their storage
// stable even if this wrapper grows the goroutine stack before SyscallN.
//
//go:uintptrescapes
func audioComCall(obj uintptr, methodIdx int, args ...uintptr) uintptr {
	vtable := *(*uintptr)(unsafe.Pointer(obj))
	fn := *(*uintptr)(unsafe.Pointer(vtable + uintptr(methodIdx)*unsafe.Sizeof(uintptr(0))))
	callArgs := make([]uintptr, 0, len(args)+1)
	callArgs = append(callArgs, obj)
	callArgs = append(callArgs, args...)
	r, _, _ := syscall.SyscallN(fn, callArgs...)
	return r
}

func audioComRelease(obj uintptr) {
	if obj != 0 {
		audioComCall(obj, 2)
	}
}

func playWASAPIMono16(ctx context.Context, sampleRate int, pcmMono16 []byte) error {
	if len(pcmMono16) < 2 || sampleRate <= 0 {
		return nil
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := procCoInitializeExAudio.Call(0, coinitMultithreaded)
	if hr == 0 || hr == 1 { // S_OK or S_FALSE
		defer procCoUninitializeAudio.Call()
	} else if uint32(hr) != rpcEChangedMode {
		return fmt.Errorf("CoInitializeEx failed: 0x%08X", uint32(hr))
	}

	var pEnum uintptr
	hr, _, _ = procCoCreateInstanceAudio.Call(
		uintptr(unsafe.Pointer(&clsidMMDeviceEnumeratorAudio)),
		0,
		clsctxAllAudio,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumeratorAudio)),
		uintptr(unsafe.Pointer(&pEnum)),
	)
	if !audioHRSucceeded(hr) || pEnum == 0 {
		return fmt.Errorf("CoCreateInstance(MMDeviceEnumerator) failed: 0x%08X", uint32(hr))
	}
	defer audioComRelease(pEnum)

	var pDevice uintptr
	// Try eRender(0) + eMultimedia(1), fall back to eConsole(0).
	hr = audioComCall(pEnum, 4, 0, 1, uintptr(unsafe.Pointer(&pDevice)))
	if !audioHRSucceeded(hr) || pDevice == 0 {
		hr = audioComCall(pEnum, 4, 0, 0, uintptr(unsafe.Pointer(&pDevice)))
	}
	if !audioHRSucceeded(hr) || pDevice == 0 {
		return fmt.Errorf("GetDefaultAudioEndpoint failed: 0x%08X", uint32(hr))
	}
	defer audioComRelease(pDevice)

	var pClient uintptr
	hr = audioComCall(
		pDevice, 3,
		uintptr(unsafe.Pointer(&iidIAudioClientAudio)),
		clsctxAllAudio,
		0,
		uintptr(unsafe.Pointer(&pClient)),
	)
	if !audioHRSucceeded(hr) || pClient == 0 {
		return fmt.Errorf("IMMDevice::Activate(IAudioClient) failed: 0x%08X", uint32(hr))
	}

	wfx := waveFormatEx{
		WFormatTag:      waveFormatPCM,
		NChannels:       1,
		NSamplesPerSec:  uint32(sampleRate),
		NAvgBytesPerSec: uint32(sampleRate * 2),
		NBlockAlign:     2,
		WBitsPerSample:  16,
		CbSize:          0,
	}

	renderPCM := pcmMono16
	frameBytes := 2

	// Primary path: shared mode + AUTOCONVERTPCM + dedicated AudioSessionGuid.
	hr = audioComCall(
		pClient, 3, // IAudioClient::Initialize
		audclntSharemodeShared,
		audclntStreamflagsAutoconvertPCM|audclntStreamflagsSrcDefaultQuality,
		wasapiBufferDurationHNS,
		0,
		uintptr(unsafe.Pointer(&wfx)),
		uintptr(unsafe.Pointer(&guidTurnAlertAudioSession)),
	)
	if !audioHRSucceeded(hr) {
		// Fallback path: query the endpoint's native mix format and resample in Go.
		audioComRelease(pClient)
		pClient = 0
		hr2 := audioComCall(
			pDevice, 3,
			uintptr(unsafe.Pointer(&iidIAudioClientAudio)),
			clsctxAllAudio,
			0,
			uintptr(unsafe.Pointer(&pClient)),
		)
		if !audioHRSucceeded(hr2) || pClient == 0 {
			return fmt.Errorf("IAudioClient::Initialize failed (0x%08X) and re-activate failed (0x%08X)", uint32(hr), uint32(hr2))
		}
		var mixFmtPtr uintptr
		hr2 = audioComCall(pClient, 8, uintptr(unsafe.Pointer(&mixFmtPtr))) // GetMixFormat
		if !audioHRSucceeded(hr2) || mixFmtPtr == 0 {
			audioComRelease(pClient)
			return fmt.Errorf("IAudioClient::GetMixFormat failed: 0x%08X", uint32(hr2))
		}
		convPCM, convBlockAlign, convErr := convertMono16ToMixFormat(sampleRate, pcmMono16, mixFmtPtr)
		if convErr != nil {
			procCoTaskMemFreeAudio.Call(mixFmtPtr)
			audioComRelease(pClient)
			return fmt.Errorf("convert to mix format: %w", convErr)
		}
		hr2 = audioComCall(
			pClient, 3,
			audclntSharemodeShared,
			0,
			wasapiBufferDurationHNS,
			0,
			mixFmtPtr,
			uintptr(unsafe.Pointer(&guidTurnAlertAudioSession)),
		)
		procCoTaskMemFreeAudio.Call(mixFmtPtr)
		if !audioHRSucceeded(hr2) {
			audioComRelease(pClient)
			return fmt.Errorf("IAudioClient::Initialize(mixFormat) failed: 0x%08X", uint32(hr2))
		}
		renderPCM = convPCM
		frameBytes = convBlockAlign
	}
	defer audioComRelease(pClient)

	// Belt-and-suspenders: explicitly ensure our dedicated session is not muted (integer-only COM call).
	var pVol uintptr
	if audioHRSucceeded(audioComCall(pClient, 14, uintptr(unsafe.Pointer(&iidISimpleAudioVolumeAudio)), uintptr(unsafe.Pointer(&pVol)))) && pVol != 0 {
		audioComCall(pVol, 5, 0, 0) // ISimpleAudioVolume::SetMute(FALSE, NULL)
		audioComRelease(pVol)
	}

	var bufFrames uint32
	hr = audioComCall(pClient, 4, uintptr(unsafe.Pointer(&bufFrames))) // GetBufferSize
	if !audioHRSucceeded(hr) || bufFrames == 0 {
		return fmt.Errorf("IAudioClient::GetBufferSize failed: 0x%08X", uint32(hr))
	}

	var pRender uintptr
	hr = audioComCall(pClient, 14, uintptr(unsafe.Pointer(&iidIAudioRenderClientAudio)), uintptr(unsafe.Pointer(&pRender)))
	if !audioHRSucceeded(hr) || pRender == 0 {
		return fmt.Errorf("IAudioClient::GetService(IAudioRenderClient) failed: 0x%08X", uint32(hr))
	}
	defer audioComRelease(pRender)

	totalFrames := uint32(len(renderPCM) / frameBytes)
	if totalFrames == 0 {
		return nil
	}

	writeChunk := func(offsetFrames, maxFrames uint32) (uint32, error) {
		rem := totalFrames - offsetFrames
		toWrite := maxFrames
		if rem < toWrite {
			toWrite = rem
		}
		if toWrite == 0 {
			return 0, nil
		}
		var pData uintptr
		hr := audioComCall(pRender, 3, uintptr(toWrite), uintptr(unsafe.Pointer(&pData))) // GetBuffer
		if !audioHRSucceeded(hr) || pData == 0 {
			return 0, fmt.Errorf("IAudioRenderClient::GetBuffer failed: 0x%08X", uint32(hr))
		}
		byteCount := int(toWrite) * frameBytes
		srcStart := int(offsetFrames) * frameBytes
		dst := unsafe.Slice((*byte)(unsafe.Pointer(pData)), byteCount)
		copy(dst, renderPCM[srcStart:srcStart+byteCount])
		hr = audioComCall(pRender, 4, uintptr(toWrite), 0) // ReleaseBuffer
		if !audioHRSucceeded(hr) {
			return 0, fmt.Errorf("IAudioRenderClient::ReleaseBuffer failed: 0x%08X", uint32(hr))
		}
		return toWrite, nil
	}

	// Pre-fill initial buffer before starting the audio clock.
	written, err := writeChunk(0, bufFrames)
	if err != nil {
		return err
	}
	framePos := written

	hr = audioComCall(pClient, 10) // Start
	if !audioHRSucceeded(hr) {
		return fmt.Errorf("IAudioClient::Start failed: 0x%08X", uint32(hr))
	}
	defer audioComCall(pClient, 11) // Stop

	sleepCtx := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}

	for framePos < totalFrames {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var padding uint32
		if !audioHRSucceeded(audioComCall(pClient, 6, uintptr(unsafe.Pointer(&padding)))) { // GetCurrentPadding
			break
		}
		if padding >= bufFrames {
			if !sleepCtx(10 * time.Millisecond) {
				return ctx.Err()
			}
			continue
		}
		avail := bufFrames - padding
		n, err := writeChunk(framePos, avail)
		if err != nil {
			return err
		}
		framePos += n
		if framePos < totalFrames {
			if !sleepCtx(10 * time.Millisecond) {
				return ctx.Err()
			}
		}
	}

	// Drain until the audio engine finishes playing all queued frames so the tail is never clipped.
	drainDeadline := time.Now().Add(600 * time.Millisecond)
	for time.Now().Before(drainDeadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var padding uint32
		if !audioHRSucceeded(audioComCall(pClient, 6, uintptr(unsafe.Pointer(&padding)))) || padding == 0 {
			_ = sleepCtx(25 * time.Millisecond)
			break
		}
		if !sleepCtx(10 * time.Millisecond) {
			return ctx.Err()
		}
	}
	return nil
}

// convertMono16ToMixFormat resamples mono 16-bit PCM to the endpoint's native WASAPI mix format
// (IEEE float32 or 16-bit PCM, N channels) as a fallback when AUTOCONVERTPCM is unavailable.
func convertMono16ToMixFormat(srcRate int, pcmMono16 []byte, mixFmtPtr uintptr) ([]byte, int, error) {
	wfx := *(*waveFormatEx)(unsafe.Pointer(mixFmtPtr))
	channels := int(wfx.NChannels)
	dstRate := int(wfx.NSamplesPerSec)
	bits := int(wfx.WBitsPerSample)
	blockAlign := int(wfx.NBlockAlign)
	if channels <= 0 || dstRate <= 0 || blockAlign <= 0 {
		return nil, 0, errors.New("invalid mix format")
	}

	isFloat := false
	isPCM16 := false
	switch wfx.WFormatTag {
	case waveFormatIEEEFloat:
		isFloat = bits == 32
	case waveFormatPCM:
		isPCM16 = bits == 16
	case waveFormatExtensible:
		if wfx.CbSize >= 22 {
			subFmt := *(*audioGUID)(unsafe.Pointer(mixFmtPtr + 24))
			if subFmt == ksSubFormatIEEEFloat && bits == 32 {
				isFloat = true
			} else if subFmt == ksSubFormatPCM && bits == 16 {
				isPCM16 = true
			}
		}
	}
	if !isFloat && !isPCM16 {
		return nil, 0, fmt.Errorf("unsupported mix format tag=0x%X bits=%d", wfx.WFormatTag, bits)
	}

	srcSamples := len(pcmMono16) / 2
	if srcSamples == 0 {
		return nil, blockAlign, nil
	}
	dstFrames := int(math.Round(float64(srcSamples) * float64(dstRate) / float64(srcRate)))
	if dstFrames <= 0 {
		dstFrames = 1
	}

	sampleAt := func(idx int) float64 {
		if idx < 0 {
			idx = 0
		} else if idx >= srcSamples {
			idx = srcSamples - 1
		}
		return float64(int16(binary.LittleEndian.Uint16(pcmMono16[idx*2 : idx*2+2])))
	}

	out := make([]byte, dstFrames*blockAlign)
	ratio := float64(srcRate) / float64(dstRate)
	for f := 0; f < dstFrames; f++ {
		srcPos := float64(f) * ratio
		i0 := int(srcPos)
		frac := srcPos - float64(i0)
		s := sampleAt(i0)*(1.0-frac) + sampleAt(i0+1)*frac

		frameOff := f * blockAlign
		if isFloat {
			fv := math.Float32bits(float32(s / 32768.0))
			for c := 0; c < channels; c++ {
				binary.LittleEndian.PutUint32(out[frameOff+c*4:frameOff+c*4+4], fv)
			}
		} else {
			iv := int32(math.Round(s))
			if iv > 32767 {
				iv = 32767
			} else if iv < -32768 {
				iv = -32768
			}
			u16 := uint16(int16(iv))
			for c := 0; c < channels; c++ {
				binary.LittleEndian.PutUint16(out[frameOff+c*2:frameOff+c*2+2], u16)
			}
		}
	}
	return out, blockAlign, nil
}

// buildFallbackTurnAlertWAV synthesizes a gentle, crisp two-tone ascending chime
// (A5 -> E6, ~185ms, 22050Hz 16-bit mono PCM WAV) used only when Classic audio.swf
// has not yet been fetched or cached.
func buildFallbackTurnAlertWAV() []byte {
	const (
		sampleRate = 22050
		totalMs    = 185
		numSamples = sampleRate * totalMs / 1000
		dataBytes  = numSamples * 2
	)
	buf := make([]byte, 44+dataBytes)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+dataBytes))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 1)
	binary.LittleEndian.PutUint32(buf[24:28], sampleRate)
	binary.LittleEndian.PutUint32(buf[28:32], sampleRate*2)
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(dataBytes))

	type noteSpec struct {
		startSec float64
		durSec   float64
		freqHz   float64
		gain     float64
	}
	notes := []noteSpec{
		{startSec: 0.000, durSec: 0.072, freqHz: 880.0, gain: 0.24},
		{startSec: 0.082, durSec: 0.100, freqHz: 1318.5, gain: 0.26},
	}

	for i := 0; i < numSamples; i++ {
		t := float64(i) / float64(sampleRate)
		var sample float64
		for _, n := range notes {
			lt := t - n.startSec
			if lt < 0 || lt > n.durSec {
				continue
			}
			env := math.Exp(-lt * 22.0)
			if lt < 0.005 {
				env *= lt / 0.005
			}
			if rem := n.durSec - lt; rem < 0.008 {
				env *= rem / 0.008
			}
			wave := math.Sin(2*math.Pi*n.freqHz*lt) + 0.18*math.Sin(2*math.Pi*n.freqHz*2*lt)
			sample += n.gain * env * wave
		}
		if sample > 0.95 {
			sample = 0.95
		} else if sample < -0.95 {
			sample = -0.95
		}
		binary.LittleEndian.PutUint16(buf[44+i*2:44+i*2+2], uint16(int16(sample*32767)))
	}
	return buf
}
