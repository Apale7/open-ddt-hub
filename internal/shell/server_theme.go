//go:build windows

package shell

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"ddt-hub/internal/theme"
)

func (s *Server) handleThemeState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	writeJSON(w, http.StatusOK, s.mgr.Theme().State())
}

func (s *Server) handleThemeActiveCSS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(s.mgr.Theme().ActiveWrappedCSS()))
}

func (s *Server) handleThemeSourceCSS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	rawID := strings.TrimPrefix(r.URL.Path, "/api/theme/source/")
	id, err := url.PathUnescape(rawID)
	if err != nil {
		id = rawID
	}
	css, filename, err := s.mgr.Theme().ThemeSourceCSS(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"id":       id,
		"filename": filename,
		"css":      css,
	})
}

func (s *Server) handleThemeSelect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		ID      string `json:"id"`
		Preview bool   `json:"preview"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	st, err := s.mgr.Theme().Select(req.ID, req.Preview)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleThemeConfirm(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	st, err := s.mgr.Theme().ConfirmPreview()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleThemeCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	st, _ := s.mgr.Theme().CancelPreview()
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleThemeReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	writeJSON(w, http.StatusOK, s.mgr.Theme().ResetToLight())
}

func (s *Server) handleThemeImport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Name     string `json:"name"`
		Text     string `json:"text"`
		TargetID string `json:"target_id"`
		Apply    *bool  `json:"apply"`
		Preview  *bool  `json:"preview"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, theme.MaxCSSBytes+64*1024)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	apply := true
	if req.Apply != nil {
		apply = *req.Apply
	}
	preview := true
	if req.Preview != nil {
		preview = *req.Preview
	}
	info, st, err := s.mgr.Theme().ImportCSS(req.Name, req.Text, req.TargetID, apply, preview)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"theme": info,
		"state": st,
	})
}

func (s *Server) handleThemeDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete {
		writeErr(w, http.StatusMethodNotAllowed, "POST or DELETE required")
		return
	}
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	st, err := s.mgr.Theme().DeleteCustom(req.ID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleThemeReload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	writeJSON(w, http.StatusOK, s.mgr.Theme().Reload())
}

func (s *Server) handleThemeOpenDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if err := s.mgr.OpenThemesDir(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleThemePickCSS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	chosen, err := s.mgr.PickThemeCSSFile()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if chosen == "" {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	raw, err := os.ReadFile(chosen)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "读取 CSS 文件失败: "+err.Error())
		return
	}
	rawCSS := string(raw)
	nameHint := ""
	if parsed, pErr := theme.ValidateAndParseCSS(rawCSS); pErr == nil && strings.TrimSpace(parsed.Name) == "" {
		nameHint = strings.TrimSuffix(filepath.Base(chosen), filepath.Ext(chosen))
	}
	info, st, err := s.mgr.Theme().ImportCSS(nameHint, rawCSS, "", true, true)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cancelled": false,
		"theme":     info,
		"state":     st,
	})
}

func (s *Server) handleThemeWallpaper(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		p, mime, ok := s.mgr.Theme().WallpaperFile()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", mime)
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFile(w, r, p)
	case http.MethodDelete, http.MethodPost:
		writeJSON(w, http.StatusOK, s.mgr.Theme().ClearWallpaper())
	default:
		writeErr(w, http.StatusMethodNotAllowed, "GET or DELETE required")
	}
}

func (s *Server) handleThemePickWallpaper(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	chosen, err := s.mgr.PickWallpaperFile()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if chosen == "" {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	wInfo, st, err := s.mgr.Theme().SaveWallpaperFromFile(chosen)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cancelled": false,
		"wallpaper": wInfo,
		"state":     st,
	})
}

func (s *Server) handleThemeUploadWallpaper(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, theme.MaxWallpaperBytes+1024*1024)
	if err := r.ParseMultipartForm(theme.MaxWallpaperBytes + 512*1024); err != nil {
		writeErr(w, http.StatusBadRequest, "解析上传图片失败或图片过大: "+err.Error())
		return
	}
	f, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "缺少图片文件字段")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, theme.MaxWallpaperBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	wInfo, st, err := s.mgr.Theme().SaveWallpaper(hdr.Filename, data)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"wallpaper": wInfo,
		"state":     st,
	})
}
