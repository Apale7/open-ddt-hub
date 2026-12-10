package shell

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ddt-hub/internal/protocol"
)

const (
	defaultGameSFXVolume = 50.0
	maxRoadSOLBytes      = 512 << 10 // 512 KiB safety limit
)

// gameSoundSettings represents the audio settings parsed from Classic DDTank's
// Flash Local SharedObject (road.sol).
type gameSoundSettings struct {
	SoundVolume    float64 // 0..100, matching Classic DDTank's soundVolumn
	HasSoundVolume bool
	AllowSound     bool
	HasAllowSound  bool
	Source         string // "game" | "default"
	FilePath       string
}

func defaultFlashSharedObjectsRoot() string {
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

func normalizeMovieHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	if h, _, ok := strings.Cut(s, ":"); ok && !strings.Contains(s, "/") {
		s = h
	}
	return strings.ToLower(strings.Trim(s, "/"))
}

// findAndReadGameSoundSettings locates the active/most-recent DDTank road.sol inside Flash's
// #SharedObjects directory and parses its in-game SFX volume (soundVolumn, 0..100).
// If movieHost is provided (e.g. "s2000.ddt.7road.net"), road.sol files belonging to that host take priority.
func findAndReadGameSoundSettings(sharedObjectsRoot, movieHost string) gameSoundSettings {
	return findAndReadGameSoundSettingsWithPrefix(sharedObjectsRoot, movieHost, "")
}

// findAndReadGameSoundSettingsWithPrefix resolves the active session's road.sol with strict precedence:
//  1. Active proxied movie path under 127.0.0.1 (when activeProxyPrefix is set, e.g. "/m/s2000.ddt.7road.net/" or "/movie/");
//  2. Per-host exact matches: `<targetHost>/.../road.sol` and `127.0.0.1/m/<targetHost>/DDT_Loading.swf/road.sol` (newest wins;
//     hostless `127.0.0.1/movie/road.sol` is NEVER mixed into per-host matches so server A cannot overwrite server B);
//  3. Most recent valid road.sol across all hosts as fallback.
func findAndReadGameSoundSettingsWithPrefix(sharedObjectsRoot, movieHost, activeProxyPrefix string) gameSoundSettings {
	fallback := gameSoundSettings{
		SoundVolume: defaultGameSFXVolume,
		AllowSound:  true,
		Source:      "default",
	}
	root := strings.TrimSpace(sharedObjectsRoot)
	if root == "" {
		return fallback
	}
	targetHost := normalizeMovieHost(movieHost)
	activeSegs, hasActivePrefix := protocol.MoviePrefixRelSegments(activeProxyPrefix)

	type solCandidate struct {
		path    string
		modTime time.Time
	}
	var bestActive *solCandidate
	var bestHostMatch *solCandidate
	var bestAny *solCandidate

	pickNewer := func(dst **solCandidate, cand solCandidate) {
		if *dst == nil || cand.modTime.After((*dst).modTime) {
			cp := cand
			*dst = &cp
		}
	}
	consider := func(solPath string, isActive, isHostMatch bool) {
		info, err := os.Stat(solPath)
		if err != nil || info.IsDir() || info.Size() <= 16 || info.Size() > maxRoadSOLBytes {
			return
		}
		cand := solCandidate{
			path:    solPath,
			modTime: info.ModTime(),
		}
		if isActive {
			pickNewer(&bestActive, cand)
		}
		if isHostMatch {
			pickNewer(&bestHostMatch, cand)
		}
		pickNewer(&bestAny, cand)
	}

	// Flash layout: #SharedObjects/<8-char-salt>/<host>/<swf-or-path>/road.sol
	// Only walk subdirectories (skipping hundreds of flat asset-cache-*.sol / http---*.sol files).
	saltDirs, err := os.ReadDir(root)
	if err != nil {
		return fallback
	}
	for _, salt := range saltDirs {
		if !salt.IsDir() {
			continue
		}
		saltPath := filepath.Join(root, salt.Name())

		// Priority 1: Exact active proxied session path under 127.0.0.1
		if hasActivePrefix {
			parts := append([]string{saltPath, "127.0.0.1"}, activeSegs...)
			parts = append(parts, "DDT_Loading.swf", "road.sol")
			consider(filepath.Join(parts...), true, targetHost != "" && len(activeSegs) == 2 && activeSegs[0] == "m" && strings.EqualFold(activeSegs[1], targetHost))
		}
		// Priority 2a: Per-host proxied path `127.0.0.1/m/<targetHost>/DDT_Loading.swf/road.sol`
		if targetHost != "" {
			perHostProxied := filepath.Join(saltPath, "127.0.0.1", "m", targetHost, "DDT_Loading.swf", "road.sol")
			consider(perHostProxied, false, true)
		}

		hostDirs, err := os.ReadDir(saltPath)
		if err != nil {
			continue
		}
		for _, hostEntry := range hostDirs {
			if !hostEntry.IsDir() {
				continue
			}
			hostName := strings.ToLower(hostEntry.Name())
			hostMatch := targetHost != "" && hostName == targetHost
			hostPath := filepath.Join(saltPath, hostEntry.Name())

			// Depth 0 inside host dir
			consider(filepath.Join(hostPath, "road.sol"), false, hostMatch)

			// Depth 1 inside host dir (e.g. DDT_Loading.swf/road.sol)
			sub1Entries, err := os.ReadDir(hostPath)
			if err != nil {
				continue
			}
			for _, sub1 := range sub1Entries {
				if !sub1.IsDir() {
					continue
				}
				sub1Path := filepath.Join(hostPath, sub1.Name())
				consider(filepath.Join(sub1Path, "road.sol"), false, hostMatch)

				// Depth 2 inside host dir (e.g. flash/DDT_Loading.swf/road.sol, movie/DDT_Loading.swf/road.sol)
				sub2Entries, err := os.ReadDir(sub1Path)
				if err != nil {
					continue
				}
				for _, sub2 := range sub2Entries {
					if !sub2.IsDir() {
						continue
					}
					sub2Path := filepath.Join(sub1Path, sub2.Name())
					consider(filepath.Join(sub2Path, "road.sol"), false, hostMatch)
					// Depth 3 under 127.0.0.1/m/<host>/DDT_Loading.swf/road.sol for fallback discovery
					if hostName == "127.0.0.1" && strings.EqualFold(sub1.Name(), "m") {
						isProxiedTarget := targetHost != "" && strings.EqualFold(sub2.Name(), targetHost)
						consider(filepath.Join(sub2Path, "DDT_Loading.swf", "road.sol"), false, isProxiedTarget)
					}
				}
			}
		}
	}

	tryRead := func(c *solCandidate) (gameSoundSettings, bool) {
		if c == nil {
			return gameSoundSettings{}, false
		}
		raw, err := os.ReadFile(c.path)
		if err != nil {
			return gameSoundSettings{}, false
		}
		parsed, err := parseRoadSOL(raw)
		if err != nil || !parsed.HasSoundVolume {
			return gameSoundSettings{}, false
		}
		parsed.Source = "game"
		parsed.FilePath = c.path
		if !parsed.HasAllowSound {
			parsed.AllowSound = true
		}
		return parsed, true
	}

	for _, cand := range []*solCandidate{bestActive, bestHostMatch, bestAny} {
		if st, ok := tryRead(cand); ok {
			return st
		}
	}
	return fallback
}

func clampSoundVolume(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// parseRoadSOL parses a Flash Local SharedObject (.sol, AMF3 or AMF0) and extracts
// DDTank's soundVolumn (0..100) and allowSound settings.
func parseRoadSOL(data []byte) (gameSoundSettings, error) {
	if len(data) < 20 {
		return gameSoundSettings{}, errors.New("sol too short")
	}
	if data[0] != 0x00 || data[1] != 0xBF {
		return gameSoundSettings{}, errors.New("invalid sol header magic")
	}
	if string(data[6:10]) != "TCSO" {
		return gameSoundSettings{}, errors.New("missing TCSO signature")
	}
	// Header: 2(magic) + 4(bodyLen) + 4("TCSO") + 6(tag) + 2(nameLen)
	nameLen := int(binary.BigEndian.Uint16(data[16:18]))
	pos := 18 + nameLen
	if pos+4 > len(data) {
		return gameSoundSettings{}, errors.New("sol name exceeds buffer")
	}
	encoding := binary.BigEndian.Uint32(data[pos : pos+4])
	pos += 4

	var out gameSoundSettings
	var parseErr error
	switch encoding {
	case 3:
		out, parseErr = parseRoadSOLAMF3(data[pos:])
	case 0:
		out, parseErr = parseRoadSOLAMF0(data[pos:])
	default:
		parseErr = fmt.Errorf("unsupported sol encoding %d", encoding)
	}
	if parseErr == nil && out.HasSoundVolume {
		return out, nil
	}

	// Targeted fallback scan if an opaque custom externalizable object preceded soundVolumn.
	if fallback, ok := scanRoadSOLAMF3Fallback(data[pos:]); ok {
		if !out.HasSoundVolume && fallback.HasSoundVolume {
			out.SoundVolume = fallback.SoundVolume
			out.HasSoundVolume = true
		}
		if !out.HasAllowSound && fallback.HasAllowSound {
			out.AllowSound = fallback.AllowSound
			out.HasAllowSound = true
		}
		return out, nil
	}
	return out, parseErr
}

// --- AMF3 SharedObject Parser ---

type amf3Traits struct {
	externalizable bool
	dynamic        bool
	sealedMembers  []string
}

type amf3Reader struct {
	data        []byte
	pos         int
	strings     []string
	objects     []any
	traitsTable []amf3Traits
}

func (r *amf3Reader) readByte() (byte, error) {
	if r.pos >= len(r.data) {
		return 0, errors.New("amf3 unexpected eof")
	}
	b := r.data[r.pos]
	r.pos++
	return b, nil
}

func (r *amf3Reader) readBytes(n int) ([]byte, error) {
	if n < 0 || r.pos+n > len(r.data) {
		return nil, errors.New("amf3 unexpected eof")
	}
	b := r.data[r.pos : r.pos+n]
	r.pos += n
	return b, nil
}

func (r *amf3Reader) readU29() (uint32, error) {
	var result uint32
	for i := 0; i < 3; i++ {
		b, err := r.readByte()
		if err != nil {
			return 0, err
		}
		if (b & 0x80) == 0 {
			return (result << 7) | uint32(b), nil
		}
		result = (result << 7) | uint32(b&0x7F)
	}
	b, err := r.readByte()
	if err != nil {
		return 0, err
	}
	return (result << 8) | uint32(b), nil
}

func (r *amf3Reader) readString() (string, error) {
	u, err := r.readU29()
	if err != nil {
		return "", err
	}
	if (u & 1) == 0 {
		idx := int(u >> 1)
		if idx < 0 || idx >= len(r.strings) {
			return "", fmt.Errorf("amf3 string ref %d out of range", idx)
		}
		return r.strings[idx], nil
	}
	n := int(u >> 1)
	if n == 0 {
		return "", nil
	}
	raw, err := r.readBytes(n)
	if err != nil {
		return "", err
	}
	s := string(raw)
	r.strings = append(r.strings, s)
	return s, nil
}

func (r *amf3Reader) readValue(depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("amf3 nesting too deep")
	}
	marker, err := r.readByte()
	if err != nil {
		return nil, err
	}
	switch marker {
	case 0x00, 0x01: // Undefined, Null
		return nil, nil
	case 0x02: // False
		return false, nil
	case 0x03: // True
		return true, nil
	case 0x04: // Integer (signed 29-bit)
		u, err := r.readU29()
		if err != nil {
			return nil, err
		}
		if (u & 0x10000000) != 0 {
			u |= 0xE0000000
		}
		return float64(int32(u)), nil
	case 0x05: // Double
		b, err := r.readBytes(8)
		if err != nil {
			return nil, err
		}
		return math.Float64frombits(binary.BigEndian.Uint64(b)), nil
	case 0x06: // String
		return r.readString()
	case 0x07, 0x0B, 0x0C: // XMLDoc, XML, ByteArray
		u, err := r.readU29()
		if err != nil {
			return nil, err
		}
		if (u & 1) == 0 {
			return nil, nil
		}
		n := int(u >> 1)
		if _, err := r.readBytes(n); err != nil {
			return nil, err
		}
		r.objects = append(r.objects, nil)
		return nil, nil
	case 0x08: // Date
		u, err := r.readU29()
		if err != nil {
			return nil, err
		}
		if (u & 1) == 0 {
			return nil, nil
		}
		if _, err := r.readBytes(8); err != nil {
			return nil, err
		}
		r.objects = append(r.objects, nil)
		return nil, nil
	case 0x09: // Array
		u, err := r.readU29()
		if err != nil {
			return nil, err
		}
		if (u & 1) == 0 {
			return nil, nil
		}
		denseLen := int(u >> 1)
		r.objects = append(r.objects, nil)
		for {
			k, err := r.readString()
			if err != nil {
				return nil, err
			}
			if k == "" {
				break
			}
			if _, err := r.readValue(depth + 1); err != nil {
				return nil, err
			}
		}
		for i := 0; i < denseLen; i++ {
			if _, err := r.readValue(depth + 1); err != nil {
				return nil, err
			}
		}
		return nil, nil
	case 0x0A: // Object
		u, err := r.readU29()
		if err != nil {
			return nil, err
		}
		if (u & 1) == 0 {
			return nil, nil
		}
		r.objects = append(r.objects, nil)
		var tr amf3Traits
		if (u & 2) == 0 {
			tIdx := int(u >> 2)
			if tIdx < 0 || tIdx >= len(r.traitsTable) {
				return nil, fmt.Errorf("amf3 traits ref %d out of range", tIdx)
			}
			tr = r.traitsTable[tIdx]
		} else {
			tr.externalizable = (u & 4) != 0
			tr.dynamic = (u & 8) != 0
			sealedCount := int(u >> 4)
			if _, err := r.readString(); err != nil { // class name
				return nil, err
			}
			tr.sealedMembers = make([]string, sealedCount)
			for i := 0; i < sealedCount; i++ {
				name, err := r.readString()
				if err != nil {
					return nil, err
				}
				tr.sealedMembers[i] = name
			}
			r.traitsTable = append(r.traitsTable, tr)
		}
		if tr.externalizable {
			return nil, errors.New("amf3 externalizable object unsupported")
		}
		for range tr.sealedMembers {
			if _, err := r.readValue(depth + 1); err != nil {
				return nil, err
			}
		}
		if tr.dynamic {
			for {
				k, err := r.readString()
				if err != nil {
					return nil, err
				}
				if k == "" {
					break
				}
				if _, err := r.readValue(depth + 1); err != nil {
					return nil, err
				}
			}
		}
		return nil, nil
	case 0x0D, 0x0E: // Vector.<int>, Vector.<uint>
		u, err := r.readU29()
		if err != nil {
			return nil, err
		}
		if (u & 1) == 0 {
			return nil, nil
		}
		count := int(u >> 1)
		r.objects = append(r.objects, nil)
		if _, err := r.readByte(); err != nil { // fixed flag
			return nil, err
		}
		if _, err := r.readBytes(count * 4); err != nil {
			return nil, err
		}
		return nil, nil
	case 0x0F: // Vector.<Number>
		u, err := r.readU29()
		if err != nil {
			return nil, err
		}
		if (u & 1) == 0 {
			return nil, nil
		}
		count := int(u >> 1)
		r.objects = append(r.objects, nil)
		if _, err := r.readByte(); err != nil { // fixed flag
			return nil, err
		}
		if _, err := r.readBytes(count * 8); err != nil {
			return nil, err
		}
		return nil, nil
	case 0x10: // Vector.<Object>
		u, err := r.readU29()
		if err != nil {
			return nil, err
		}
		if (u & 1) == 0 {
			return nil, nil
		}
		count := int(u >> 1)
		r.objects = append(r.objects, nil)
		if _, err := r.readByte(); err != nil { // fixed flag
			return nil, err
		}
		if _, err := r.readString(); err != nil { // type name
			return nil, err
		}
		for i := 0; i < count; i++ {
			if _, err := r.readValue(depth + 1); err != nil {
				return nil, err
			}
		}
		return nil, nil
	case 0x11: // Dictionary (Flash Player 10+)
		u, err := r.readU29()
		if err != nil {
			return nil, err
		}
		if (u & 1) == 0 {
			return nil, nil
		}
		count := int(u >> 1)
		r.objects = append(r.objects, nil)
		if _, err := r.readByte(); err != nil { // weakKeys flag
			return nil, err
		}
		for i := 0; i < count; i++ {
			if _, err := r.readValue(depth + 1); err != nil {
				return nil, err
			}
			if _, err := r.readValue(depth + 1); err != nil {
				return nil, err
			}
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("unknown amf3 marker 0x%02X", marker)
	}
}

func parseRoadSOLAMF3(body []byte) (gameSoundSettings, error) {
	r := &amf3Reader{data: body}
	var out gameSoundSettings
	for r.pos < len(r.data) {
		key, err := r.readString()
		if err != nil {
			return out, err
		}
		val, err := r.readValue(0)
		if err != nil {
			return out, err
		}
		// Each root SharedObject property ends with a 0x00 terminator byte.
		if _, err := r.readByte(); err != nil {
			return out, err
		}
		switch key {
		case "soundVolumn", "soundVolume":
			if f, ok := val.(float64); ok {
				out.SoundVolume = clampSoundVolume(f)
				out.HasSoundVolume = true
			}
		case "allowSound":
			if b, ok := val.(bool); ok {
				out.AllowSound = b
				out.HasAllowSound = true
			}
		}
	}
	return out, nil
}

// scanRoadSOLAMF3Fallback locates inline AMF3 property entries for soundVolumn/allowSound
// directly in raw bytes if an opaque externalizable object appeared earlier in the stream.
func scanRoadSOLAMF3Fallback(body []byte) (gameSoundSettings, bool) {
	var out gameSoundSettings
	// AMF3 inline string "soundVolumn" = (11<<1)|1 = 0x17 followed by ASCII "soundVolumn"
	volTag := append([]byte{byte((len("soundVolumn") << 1) | 1)}, []byte("soundVolumn")...)
	if idx := bytes.Index(body, volTag); idx >= 0 {
		sub := &amf3Reader{data: body[idx+len(volTag):]}
		if val, err := sub.readValue(0); err == nil {
			if f, ok := val.(float64); ok {
				out.SoundVolume = clampSoundVolume(f)
				out.HasSoundVolume = true
			}
		}
	}
	allowTag := append([]byte{byte((len("allowSound") << 1) | 1)}, []byte("allowSound")...)
	if idx := bytes.Index(body, allowTag); idx >= 0 {
		sub := &amf3Reader{data: body[idx+len(allowTag):]}
		if val, err := sub.readValue(0); err == nil {
			if b, ok := val.(bool); ok {
				out.AllowSound = b
				out.HasAllowSound = true
			}
		}
	}
	return out, out.HasSoundVolume
}

// --- AMF0 SharedObject Parser (legacy compatibility) ---

type amf0Reader struct {
	data []byte
	pos  int
}

func (r *amf0Reader) readByte() (byte, error) {
	if r.pos >= len(r.data) {
		return 0, errors.New("amf0 unexpected eof")
	}
	b := r.data[r.pos]
	r.pos++
	return b, nil
}

func (r *amf0Reader) readBytes(n int) ([]byte, error) {
	if n < 0 || r.pos+n > len(r.data) {
		return nil, errors.New("amf0 unexpected eof")
	}
	b := r.data[r.pos : r.pos+n]
	r.pos += n
	return b, nil
}

func (r *amf0Reader) readUTF8() (string, error) {
	b, err := r.readBytes(2)
	if err != nil {
		return "", err
	}
	n := int(binary.BigEndian.Uint16(b))
	raw, err := r.readBytes(n)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func (r *amf0Reader) readValue(depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("amf0 nesting too deep")
	}
	marker, err := r.readByte()
	if err != nil {
		return nil, err
	}
	switch marker {
	case 0x00: // Number (float64 BE)
		b, err := r.readBytes(8)
		if err != nil {
			return nil, err
		}
		return math.Float64frombits(binary.BigEndian.Uint64(b)), nil
	case 0x01: // Boolean
		b, err := r.readByte()
		if err != nil {
			return nil, err
		}
		return b != 0, nil
	case 0x02: // String
		return r.readUTF8()
	case 0x03, 0x08: // Object, ECMAArray
		if marker == 0x08 {
			if _, err := r.readBytes(4); err != nil { // associative count
				return nil, err
			}
		}
		for {
			k, err := r.readUTF8()
			if err != nil {
				return nil, err
			}
			if k == "" {
				endMarker, err := r.readByte()
				if err != nil {
					return nil, err
				}
				if endMarker != 0x09 {
					return nil, fmt.Errorf("amf0 expected object-end 0x09, got 0x%02X", endMarker)
				}
				break
			}
			if _, err := r.readValue(depth + 1); err != nil {
				return nil, err
			}
		}
		return nil, nil
	case 0x05, 0x06: // Null, Undefined
		return nil, nil
	case 0x07: // Reference
		_, err := r.readBytes(2)
		return nil, err
	case 0x0A: // StrictArray
		b, err := r.readBytes(4)
		if err != nil {
			return nil, err
		}
		cnt := int(binary.BigEndian.Uint32(b))
		for i := 0; i < cnt; i++ {
			if _, err := r.readValue(depth + 1); err != nil {
				return nil, err
			}
		}
		return nil, nil
	case 0x0B: // Date
		_, err := r.readBytes(10)
		return nil, err
	case 0x0C: // LongString
		b, err := r.readBytes(4)
		if err != nil {
			return nil, err
		}
		n := int(binary.BigEndian.Uint32(b))
		_, err = r.readBytes(n)
		return nil, err
	case 0x11: // AVMPlus (AMF3 switch)
		sub := &amf3Reader{data: r.data[r.pos:]}
		v, err := sub.readValue(depth + 1)
		if err != nil {
			return nil, err
		}
		r.pos += sub.pos
		return v, nil
	default:
		return nil, fmt.Errorf("unknown amf0 marker 0x%02X", marker)
	}
}

func parseRoadSOLAMF0(body []byte) (gameSoundSettings, error) {
	r := &amf0Reader{data: body}
	var out gameSoundSettings
	for r.pos < len(r.data) {
		key, err := r.readUTF8()
		if err != nil {
			return out, err
		}
		val, err := r.readValue(0)
		if err != nil {
			return out, err
		}
		if _, err := r.readByte(); err != nil {
			return out, err
		}
		switch key {
		case "soundVolumn", "soundVolume":
			if f, ok := val.(float64); ok {
				out.SoundVolume = clampSoundVolume(f)
				out.HasSoundVolume = true
			}
		case "allowSound":
			if b, ok := val.(bool); ok {
				out.AllowSound = b
				out.HasAllowSound = true
			}
		}
	}
	return out, nil
}
