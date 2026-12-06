package shell

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	labyrinthIconMu         sync.RWMutex
	labyrinthIconMemCache   = make(map[int][]byte)
	labyrinthIconHTTPClient = &http.Client{Timeout: 8 * time.Second}
	pngMagicHeader          = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'}
)

const defaultLabyrinthCDNBase = "http://ddts-cdnres.aiykj.com/"

// handleLabyrinthIcon serves official in-game WarriorFam buff icons (image/labyrinth/buff/<id>.png)
// with in-memory + persistent local disk caching so icons load instantly without bundling copyrighted art.
func (s *Server) handleLabyrinthIcon(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	rawID := strings.TrimPrefix(r.URL.Path, "/api/labyrinth/icon/")
	rawID = strings.TrimSuffix(rawID, ".png")
	id, err := strconv.Atoi(strings.TrimSpace(rawID))
	if err != nil || id <= 0 || id > 999 {
		writeErr(w, http.StatusBadRequest, "invalid icon id")
		return
	}

	// 1. Fast path: in-memory cache
	labyrinthIconMu.RLock()
	cached := labyrinthIconMemCache[id]
	labyrinthIconMu.RUnlock()
	if len(cached) > 0 {
		writeLabyrinthPNG(w, cached)
		return
	}

	// 2. Local disk cache (<dataDir>/cache/labyrinth_icons/<id>.png)
	cacheDir := ""
	if s.mgr != nil && s.mgr.Store() != nil && s.mgr.Store().Path() != "" {
		cacheDir = filepath.Join(filepath.Dir(s.mgr.Store().Path()), "cache", "labyrinth_icons")
	}
	cachePath := ""
	if cacheDir != "" {
		cachePath = filepath.Join(cacheDir, fmt.Sprintf("%d.png", id))
		if data, rErr := os.ReadFile(cachePath); rErr == nil && isValidPNG(data) {
			labyrinthIconMu.Lock()
			labyrinthIconMemCache[id] = data
			labyrinthIconMu.Unlock()
			writeLabyrinthPNG(w, data)
			return
		}
	}

	// 3. Fetch from active session's official game CDN (falling back to classic CDN)
	var bases []string
	if s.mgr != nil {
		if b := strings.TrimSpace(s.mgr.LabyrinthSiteURL()); b != "" {
			bases = append(bases, ensureTrailingSlash(b))
		}
	}
	if len(bases) == 0 || !strings.EqualFold(bases[0], defaultLabyrinthCDNBase) {
		bases = append(bases, defaultLabyrinthCDNBase)
	}

	var data []byte
	for _, base := range bases {
		url := fmt.Sprintf("%simage/labyrinth/buff/%d.png", base, id)
		req, reqErr := http.NewRequestWithContext(r.Context(), http.MethodGet, url, nil)
		if reqErr != nil {
			continue
		}
		resp, doErr := labyrinthIconHTTPClient.Do(req)
		if doErr != nil {
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
		_ = resp.Body.Close()
		if readErr == nil && resp.StatusCode == http.StatusOK && isValidPNG(body) {
			data = body
			break
		}
	}
	if len(data) == 0 {
		http.NotFound(w, r)
		return
	}

	labyrinthIconMu.Lock()
	labyrinthIconMemCache[id] = data
	labyrinthIconMu.Unlock()
	if cachePath != "" {
		_ = os.MkdirAll(cacheDir, 0o755)
		_ = os.WriteFile(cachePath, data, 0o644)
	}
	writeLabyrinthPNG(w, data)
}

func writeLabyrinthPNG(w http.ResponseWriter, data []byte) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func isValidPNG(data []byte) bool {
	return len(data) > len(pngMagicHeader) && bytes.HasPrefix(data, pngMagicHeader)
}

func ensureTrailingSlash(s string) string {
	if strings.HasSuffix(s, "/") {
		return s
	}
	return s + "/"
}
