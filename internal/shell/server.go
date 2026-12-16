//go:build windows

package shell

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"ddt-hub/internal/account"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/protocol"
	appruntime "ddt-hub/internal/runtime"
	"ddt-hub/internal/worker"
)

const (
	uiAuthCookieName = "ddthub_ui_auth"
	uiAuthHeaderName = "X-DDTHub-UI-Token"
)

// Server serves the embedded Vue 3 SPA and local REST + SSE control APIs on 127.0.0.1.
type Server struct {
	mgr         *Manager
	ln          net.Listener
	srv         *http.Server
	url         string
	uiFS        fs.FS
	devMu       sync.RWMutex
	devUIOrigin string
}

func StartServer(mgr *Manager, uiFS fs.FS) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen shell http server: %w", err)
	}
	s := &Server{
		mgr:  mgr,
		ln:   ln,
		url:  "http://" + ln.Addr().String(),
		uiFS: uiFS,
	}
	mgr.SetReportURL(s.url + "/internal/worker/report")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/state", s.handleState)
	mux.HandleFunc("/api/events", s.handleSSE)
	mux.HandleFunc("/api/teams", s.handleTeams)
	mux.HandleFunc("/api/windows", s.handleWindows)
	mux.HandleFunc("/api/groups", s.handleGroups)
	mux.HandleFunc("/api/groups/reorder", s.handleReorderGroups)
	mux.HandleFunc("/api/groups/collapse-all", s.handleCollapseAllGroups)
	mux.HandleFunc("/api/groups/", s.handleGroupByID)
	mux.HandleFunc("/api/accounts", s.handleAccounts)
	mux.HandleFunc("/api/accounts/batch", s.handleBatchAccounts)
	mux.HandleFunc("/api/accounts/import-channel", s.handleImportChannelAccounts)
	mux.HandleFunc("/api/accounts/reorder", s.handleReorderAccounts)
	mux.HandleFunc("/api/accounts/", s.handleAccountByID)
	mux.HandleFunc("/api/import/tango/detect", s.handleTangoDetect)
	mux.HandleFunc("/api/import/tango/pick", s.handleTangoPick)
	mux.HandleFunc("/api/import/tango/preview", s.handleTangoPreview)
	mux.HandleFunc("/api/import/tango/commit", s.handleTangoCommit)
	mux.HandleFunc("/api/sessions/launch", s.handleLaunchAccount)
	mux.HandleFunc("/api/sessions/launch-batch", s.handleLaunchBatch)
	mux.HandleFunc("/api/sessions/launch-group", s.handleLaunchGroup)
	mux.HandleFunc("/api/sessions/reorder", s.handleReorderSessions)
	mux.HandleFunc("/api/sessions/reset-order", s.handleResetSessionOrder)
	mux.HandleFunc("/api/sessions/cycle", s.handleCycleSession)
	mux.HandleFunc("/api/sessions/", s.handleSessionAction)
	mux.HandleFunc("/api/speed", s.handleSpeed)
	mux.HandleFunc("/api/live-capture/lock", s.handleLiveCaptureLock)
	mux.HandleFunc("/api/preferences", s.handlePreferences)
	mux.HandleFunc("/api/window/preset", s.handleWindowPreset)
	mux.HandleFunc("/api/window/settings", s.handleWindowSettings)
	mux.HandleFunc("/api/window/popup-menu", s.handleWindowPopupMenu)
	mux.HandleFunc("/api/window/close-decision", s.handleWindowCloseDecision)
	mux.HandleFunc("/api/dialog/pick-ocx", s.handlePickOCX)
	mux.HandleFunc("/api/dialog/pick-datadir", s.handlePickDataDir)
	mux.HandleFunc("/api/runtime/datadir/inspect", s.handleInspectDataDir)
	mux.HandleFunc("/api/runtime/datadir/migrate", s.handleMigrateDataDir)
	mux.HandleFunc("/api/runtime/datadir/cleanup-old", s.handleCleanupOldDataDir)
	mux.HandleFunc("/api/runtime/datadir/dismiss-migration-notice", s.handleDismissMigrationNotice)
	mux.HandleFunc("/api/actions/open-datadir", s.handleOpenDataDir)
	mux.HandleFunc("/api/actions/open-installdir", s.handleOpenInstallDir)
	mux.HandleFunc("/api/actions/dismiss-setup-notice", s.handleDismissSetupNotice)
	mux.HandleFunc("/api/actions/clear-cache", s.handleClearCache)
	mux.HandleFunc("/api/actions/open-url", s.handleOpenURL)
	mux.HandleFunc("/api/actions/test-turn-sound", s.handleTestTurnSound)
	mux.HandleFunc("/api/chat-alert/state", s.handleChatAlertState)
	mux.HandleFunc("/api/chat-alert/anchors", s.handleChatAlertAnchors)
	mux.HandleFunc("/api/chat-alert/hover", s.handleChatAlertHover)
	mux.HandleFunc("/api/chat-alert/dismiss", s.handleChatAlertDismiss)
	mux.HandleFunc("/api/chat-alert/clear", s.handleChatAlertClear)
	mux.HandleFunc("/api/chat-alert/test", s.handleChatAlertTest)
	mux.HandleFunc("/api/chat-alert/custom-css", s.handleChatAlertCustomCSS)
	mux.HandleFunc("/api/diagnostics", s.handleDiagnostics)
	mux.HandleFunc("/api/diagnostics/report", s.handleDiagnosticsReport)
	mux.HandleFunc("/api/diagnostics/export", s.handleExportErrorLog)
	mux.HandleFunc("/api/perf", s.handlePerf)
	mux.HandleFunc("/api/perf/reset", s.handlePerfReset)
	mux.HandleFunc("/api/plugin-api/rotate-token", s.handlePluginAPIRotateToken)
	mux.HandleFunc("/api/runtime/import-ocx", s.handleImportOCX)
	mux.HandleFunc("/api/runtime/refresh", s.handleRefreshRuntime)
	mux.HandleFunc("/api/theme", s.handleThemeState)
	mux.HandleFunc("/api/theme/css", s.handleThemeActiveCSS)
	mux.HandleFunc("/api/theme/source/", s.handleThemeSourceCSS)
	mux.HandleFunc("/api/theme/select", s.handleThemeSelect)
	mux.HandleFunc("/api/theme/confirm", s.handleThemeConfirm)
	mux.HandleFunc("/api/theme/cancel", s.handleThemeCancel)
	mux.HandleFunc("/api/theme/reset", s.handleThemeReset)
	mux.HandleFunc("/api/theme/import", s.handleThemeImport)
	mux.HandleFunc("/api/theme/delete", s.handleThemeDelete)
	mux.HandleFunc("/api/theme/reload", s.handleThemeReload)
	mux.HandleFunc("/api/theme/open-dir", s.handleThemeOpenDir)
	mux.HandleFunc("/api/theme/pick-css", s.handleThemePickCSS)
	mux.HandleFunc("/api/theme/wallpaper", s.handleThemeWallpaper)
	mux.HandleFunc("/api/theme/wallpaper/pick", s.handleThemePickWallpaper)
	mux.HandleFunc("/api/theme/wallpaper/upload", s.handleThemeUploadWallpaper)
	mux.HandleFunc("/api/labyrinth/icon/", s.handleLabyrinthIcon)
	s.registerProRoutes(mux)
	s.registerStreamerRoutes(mux)
	mux.HandleFunc("/internal/worker/report", s.handleWorkerReport)
	mux.HandleFunc("/internal/worker/navigate", s.handleWorkerNavigate)
	mux.HandleFunc("/internal/worker/perf", s.handleWorkerPerf)
	mux.HandleFunc("/crossdomain.xml", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = w.Write([]byte(protocol.FlashCrossDomainPolicyXML))
	})
	if ac := mgr.AssetCache(); ac != nil {
		mux.Handle("/asset-cache/", ac.Handler("/asset-cache", mgr.AuthToken()))
		mgr.SetAssetCacheBaseURL(s.url + "/asset-cache")
	}

	if uiFS != nil {
		fileSrv := http.FileServer(http.FS(uiFS))
		mux.HandleFunc("/", newEmbeddedUIHandler(uiFS, fileSrv))
	}

	s.srv = &http.Server{Handler: s.withSecurity(mux)}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

func (s *Server) URL() string { return s.url }

func (s *Server) UIAuthToken() string {
	if s == nil || s.mgr == nil {
		return ""
	}
	return s.mgr.UIAuthToken()
}

// SetDevUIOrigin allows an explicit loopback Vite dev server origin (--dev-ui) to access /api/*.
func (s *Server) SetDevUIOrigin(rawURL string) {
	if s == nil {
		return
	}
	origin := normalizeLoopbackOrigin(rawURL)
	s.devMu.Lock()
	s.devUIOrigin = origin
	s.devMu.Unlock()
}

func (s *Server) devOrigin() string {
	s.devMu.RLock()
	defer s.devMu.RUnlock()
	return s.devUIOrigin
}

func normalizeLoopbackOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func newEmbeddedUIHandler(uiFS fs.FS, fallback http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if p == "" || p == "." {
			p = "index.html"
		}
		if _, err := fs.Stat(uiFS, p+".gz"); err == nil {
			servePrecompressedUIFile(w, r, uiFS, p, p+".gz")
			return
		}
		if _, err := fs.Stat(uiFS, p); err != nil {
			if _, gzErr := fs.Stat(uiFS, "index.html.gz"); gzErr == nil {
				servePrecompressedUIFile(w, r, uiFS, "index.html", "index.html.gz")
				return
			}
			r.URL.Path = "/"
		}
		fallback.ServeHTTP(w, r)
	}
}

func servePrecompressedUIFile(w http.ResponseWriter, r *http.Request, uiFS fs.FS, logicalPath, gzPath string) {
	raw, err := fs.ReadFile(uiFS, gzPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if ct := mime.TypeByExtension(path.Ext(logicalPath)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if strings.HasPrefix(logicalPath, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	w.Header().Add("Vary", "Accept-Encoding")
	if strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(raw)
		}
		return
	}
	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		http.Error(w, "invalid compressed asset", http.StatusInternalServerError)
		return
	}
	defer gr.Close()
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.Copy(w, gr)
	}
}

func (s *Server) Close() error {
	if s.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return s.srv.Shutdown(ctx)
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.mgr.State())
}

// sseHeartbeatInterval controls keepalive comment frames for /api/events.
// Exported as a package var so unit tests can shorten it deterministically.
var sseHeartbeatInterval = 15 * time.Second

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	q := r.URL.Query()
	liteMode := q.Get("lite") == "1"
	deltaMode := q.Get("delta") == "1"
	var lastCatalogRev uint64
	var lastStateRev uint64

	writeRawFrame := func(raw []byte) bool {
		if len(raw) == 0 {
			return true
		}
		if _, err := w.Write(raw); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	ch, unsub := s.mgr.Subscribe()
	defer unsub()

	// Send initial state immediately
	if liteMode {
		st := s.mgr.StateLite()
		lastStateRev = st.StateRev
		if !writeRawFrame(marshalSSEStateFrame(st)) {
			return
		}
	} else {
		st := s.mgr.State()
		lastStateRev = st.StateRev
		if deltaMode {
			lastCatalogRev = st.CatalogRev
		}
		if !writeRawFrame(marshalSSEStateFrame(st)) {
			return
		}
	}

	hbInterval := sseHeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = 15 * time.Second
	}
	heartbeat := time.NewTicker(hbInterval)
	defer heartbeat.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if _, err := fmt.Fprintf(w, "event: ping\ndata: {\"state_rev\":%d}\n\n", s.mgr.CurrentStateRev()); err != nil {
				return
			}
			flusher.Flush()
		case frame, ok := <-ch:
			if !ok {
				return
			}
			if frame.StateRev > 0 && frame.StateRev < lastStateRev {
				continue
			}
			if frame.StateRev > lastStateRev {
				lastStateRev = frame.StateRev
			}
			if liteMode || (deltaMode && lastCatalogRev != 0 && frame.CatalogRev == lastCatalogRev) {
				if !writeRawFrame(frame.LiteSSEFrame()) {
					return
				}
			} else {
				if deltaMode {
					lastCatalogRev = frame.CatalogRev
				}
				if !writeRawFrame(frame.FullSSEFrame()) {
					return
				}
			}
		}
	}
}

func (s *Server) handleGroups(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Name      string `json:"name"`
		Channel   string `json:"channel"`
		ServerKey string `json:"server_key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	grp, err := s.mgr.Store().CreateGroupWithChannel(req.Name, req.Channel, req.ServerKey)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.BroadcastState()
	writeJSON(w, http.StatusOK, grp)
}

func (s *Server) handleGroupByID(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/groups/")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "missing group id")
		return
	}
	switch r.Method {
	case http.MethodPut, http.MethodPatch:
		var req struct {
			Name      string `json:"name"`
			Channel   string `json:"channel"`
			ServerKey string `json:"server_key"`
			Collapsed *bool  `json:"collapsed"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		grp, err := s.mgr.Store().UpdateGroupWithChannel(id, req.Name, req.Channel, req.ServerKey, req.Collapsed)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.mgr.RefreshAccountLabels()
		s.mgr.SyncSessionsToAccountOrder()
		s.mgr.BroadcastState()
		writeJSON(w, http.StatusOK, grp)

	case http.MethodDelete:
		s.mgr.teamLaunchMu.Lock()
		err := s.mgr.Store().DeleteGroup(id)
		if err == nil {
			s.mgr.pruneRuntimeTeamAssignments()
		}
		s.mgr.teamLaunchMu.Unlock()
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.mgr.BroadcastState()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})

	default:
		writeErr(w, http.StatusMethodNotAllowed, "PUT/DELETE required")
	}
}

func (s *Server) handleAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		GroupID           string `json:"group_id"`
		Channel           string `json:"channel"`
		ServerKey         string `json:"server_key"`
		Username          string `json:"username"`
		Password          string `json:"password"`
		Remark            string `json:"remark"`
		SecondaryPassword string `json:"secondary_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	acc, err := s.mgr.Store().CreateAccountFull(req.GroupID, req.Channel, req.ServerKey, req.Username, req.Password, req.Remark, req.SecondaryPassword)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.BroadcastState()
	writeJSON(w, http.StatusOK, acc)
}

func (s *Server) handleBatchAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		GroupID   string                      `json:"group_id"`
		Channel   string                      `json:"channel"`
		ServerKey string                      `json:"server_key"`
		Accounts  []account.BatchAccountInput `json:"accounts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.mgr.Store().BatchCreateAccountsWithChannel(req.GroupID, req.Channel, req.ServerKey, req.Accounts)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.BroadcastState()
	writeJSON(w, http.StatusOK, map[string]any{
		"imported": len(created),
		"accounts": created,
	})
}

func (s *Server) handleCollapseAllGroups(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Collapsed bool `json:"collapsed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.mgr.Store().SetAllGroupsCollapsed(req.Collapsed); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.BroadcastState()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleImportChannelAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		GroupID      string                      `json:"group_id"`
		Channel      string                      `json:"channel"`
		ServerKey    string                      `json:"server_key"`
		Items        []account.ChannelImportItem `json:"items"`
		SkipExisting *bool                       `json:"skip_existing"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	skipExisting := true
	if req.SkipExisting != nil {
		skipExisting = *req.SkipExisting
	}
	res, err := s.mgr.Store().ImportAccountsFromChannel(req.GroupID, req.Channel, req.ServerKey, req.Items, skipExisting)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.BroadcastState()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleTangoDetect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	writeJSON(w, http.StatusOK, account.DetectTangoConfig())
}

func (s *Server) handleTangoPick(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	chosen, err := s.mgr.PickTangoConfigFile()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if chosen == "" {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": false, "path": chosen})
}

func (s *Server) handleTangoPreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	preview, err := s.mgr.Store().PreviewTangoConfig(req.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

func (s *Server) handleTangoCommit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req account.TangoImportCommitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.mgr.Store().CommitTangoImport(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.BroadcastState()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleReorderGroups(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.mgr.Store().ReorderGroups(req.IDs); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.SyncSessionsToAccountOrder()
	s.mgr.BroadcastState()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleReorderAccounts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		GroupID string   `json:"group_id"`
		IDs     []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.mgr.Store().ReorderGroupAccounts(req.GroupID, req.IDs); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.SyncSessionsToAccountOrder()
	s.mgr.BroadcastState()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAccountByID(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/accounts/")
	if rest == "" {
		writeErr(w, http.StatusBadRequest, "missing account id")
		return
	}
	// Sub-actions under /api/accounts/{id}/...
	if parts := strings.Split(rest, "/"); len(parts) == 2 {
		switch parts[1] {
		case "clear-profile":
			if r.Method != http.MethodPost {
				writeErr(w, http.StatusMethodNotAllowed, "POST required")
				return
			}
			if err := s.mgr.ClearAccountLoginCache(parts[0], false); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		case "copy-secondary-password":
			if r.Method != http.MethodPost {
				writeErr(w, http.StatusMethodNotAllowed, "POST required")
				return
			}
			if err := s.mgr.CopyAccountSecondaryPassword(parts[0]); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
	}

	id := rest
	switch r.Method {
	case http.MethodPut, http.MethodPatch:
		var req struct {
			GroupID                string `json:"group_id"`
			Username               string `json:"username"`
			Password               string `json:"password"`
			Remark                 string `json:"remark"`
			ClearRemark            bool   `json:"clear_remark"`
			ClearPassword          bool   `json:"clear_password"`
			SecondaryPassword      string `json:"secondary_password"`
			ClearSecondaryPassword bool   `json:"clear_secondary_password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		acc, err := s.mgr.Store().UpdateAccountFull(
			id,
			req.GroupID,
			req.Username,
			req.Password,
			req.Remark,
			req.ClearRemark,
			req.ClearPassword,
			req.SecondaryPassword,
			req.ClearSecondaryPassword,
		)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		s.mgr.RefreshAccountLabels()
		s.mgr.SyncSessionsToAccountOrder()
		s.mgr.BroadcastState()
		writeJSON(w, http.StatusOK, acc)

	case http.MethodDelete:
		s.mgr.teamLaunchMu.Lock()
		err := s.mgr.Store().DeleteAccount(id)
		if err == nil {
			s.mgr.pruneRuntimeTeamAssignments()
		}
		s.mgr.teamLaunchMu.Unlock()
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		go func(accID string) { _ = s.mgr.ClearAccountLoginCache(accID, false) }(id)
		s.mgr.BroadcastState()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})

	default:
		writeErr(w, http.StatusMethodNotAllowed, "PUT/DELETE required")
	}
}

func (s *Server) handleLaunchAccount(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		AccountID string `json:"account_id"`
		TeamID    string `json:"team_id"`
		Focus     *bool  `json:"focus"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	focus := true
	if req.Focus != nil {
		focus = *req.Focus
	}
	sv, err := s.mgr.launchFromSection(req.AccountID, focus, req.TeamID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, sv)
}

func (s *Server) handleLaunchBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		AccountIDs []string `json:"account_ids"`
		TeamID     string   `json:"team_id"`
		FocusFirst *bool    `json:"focus_first"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	focusFirst := true
	if req.FocusFirst != nil {
		focusFirst = *req.FocusFirst
	}
	res, err := s.mgr.LaunchAccountsBatchForTeam(req.AccountIDs, focusFirst, req.TeamID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleLaunchGroup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		GroupID string `json:"group_id"`
		Limit   int    `json:"limit"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.mgr.LaunchGroupDetailed(req.GroupID, req.Limit)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleReorderSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		IDs []string `json:"ids"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.mgr.ReorderSessions(req.IDs); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleResetSessionOrder(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	s.mgr.ResetSessionOrder()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleCycleSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Delta int `json:"delta"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Delta == 0 {
		req.Delta = 1
	}
	s.mgr.ActivateRelativeSession(req.Delta)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleSpeed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPatch {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Enabled          *bool    `json:"enabled"`
		Multiplier       *float64 `json:"multiplier"`
		Scope            *string  `json:"scope"`
		Toggle           bool     `json:"toggle"`
		ToggleMultiplier *float64 `json:"toggle_multiplier"`
		PresetIndex      *int     `json:"preset_index"`
		AcceptDisclaimer bool     `json:"accept_disclaimer"`
		PromptNative     bool     `json:"prompt_native"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.AcceptDisclaimer {
		if _, err := s.mgr.SetSpeedDisclaimerAccepted(true); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	writeSpeedErr := func(err error) {
		if errors.Is(err, ErrSpeedDisclaimerRequired) {
			writeJSON(w, http.StatusConflict, map[string]string{
				"error": err.Error(),
				"code":  "speed_disclaimer_required",
			})
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
	}
	tryNativeDisclaimer := func(err error) bool {
		if !req.PromptNative || !errors.Is(err, ErrSpeedDisclaimerRequired) {
			return false
		}
		accepted, prompted := s.mgr.PromptSpeedDisclaimerNative("")
		if accepted {
			return true
		}
		if prompted {
			// User saw the native notice and declined; return current unchanged preferences silently.
			writeJSON(w, http.StatusOK, s.mgr.Store().Preferences())
			return false
		}
		writeSpeedErr(err)
		return false
	}
	if req.Toggle {
		prefs, _, err := s.mgr.ToggleSpeedState()
		if err != nil {
			if req.PromptNative && errors.Is(err, ErrSpeedDisclaimerRequired) {
				if !tryNativeDisclaimer(err) {
					return
				}
				prefs, _, err = s.mgr.ToggleSpeedState()
			}
			if err != nil {
				writeSpeedErr(err)
				return
			}
		}
		writeJSON(w, http.StatusOK, prefs)
		return
	}
	if req.PresetIndex != nil {
		curPrefs := s.mgr.Store().Preferences()
		idx := *req.PresetIndex
		if idx < 0 || idx >= len(curPrefs.SpeedPresets) {
			writeErr(w, http.StatusBadRequest, "无效的变速档位索引")
			return
		}
		target := curPrefs.SpeedPresets[idx]
		prefs, _, err := s.mgr.ToggleSpeedPresetValue(target)
		if err != nil {
			if req.PromptNative && errors.Is(err, ErrSpeedDisclaimerRequired) {
				if !tryNativeDisclaimer(err) {
					return
				}
				prefs, _, err = s.mgr.ToggleSpeedPresetValue(target)
			}
			if err != nil {
				writeSpeedErr(err)
				return
			}
		}
		writeJSON(w, http.StatusOK, prefs)
		return
	}
	if req.ToggleMultiplier != nil {
		prefs, _, err := s.mgr.ToggleSpeedPresetValue(*req.ToggleMultiplier)
		if err != nil {
			if req.PromptNative && errors.Is(err, ErrSpeedDisclaimerRequired) {
				if !tryNativeDisclaimer(err) {
					return
				}
				prefs, _, err = s.mgr.ToggleSpeedPresetValue(*req.ToggleMultiplier)
			}
			if err != nil {
				writeSpeedErr(err)
				return
			}
		}
		writeJSON(w, http.StatusOK, prefs)
		return
	}
	prefs, err := s.mgr.UpdateSpeedState(req.Enabled, req.Multiplier, req.Scope)
	if err != nil {
		if req.PromptNative && errors.Is(err, ErrSpeedDisclaimerRequired) {
			if !tryNativeDisclaimer(err) {
				return
			}
			prefs, err = s.mgr.UpdateSpeedState(req.Enabled, req.Multiplier, req.Scope)
		}
		if err != nil {
			writeSpeedErr(err)
			return
		}
	}
	writeJSON(w, http.StatusOK, prefs)
}

func (s *Server) handleSessionAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/sessions/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		writeErr(w, http.StatusBadRequest, "invalid session path")
		return
	}
	sid, action := parts[0], parts[1]
	switch action {
	case "activate":
		if err := s.mgr.ActivateSession(sid); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case "mute":
		var req struct {
			Muted bool `json:"muted"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if err := s.mgr.SetSessionMuted(sid, req.Muted); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case "reload":
		if err := s.mgr.ReloadSession(sid); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case "restart":
		if err := s.mgr.RestartSession(sid); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case "clear-login":
		if err := s.mgr.ClearSessionLoginAndRelaunch(sid); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case "copy-secondary-password":
		if err := s.mgr.CopySessionSecondaryPassword(sid); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case "close":
		if err := s.mgr.CloseSession(sid); err != nil {
			if errors.Is(err, ErrSessionNotFound) {
				writeJSON(w, http.StatusOK, map[string]any{"ok": true, "already_closed": true})
				return
			}
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	default:
		writeErr(w, http.StatusNotFound, "unknown session action")
	}
}

func (s *Server) handleLiveCaptureLock(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		SessionID string `json:"session_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.mgr.SetLiveCaptureLock(req.SessionID); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"live_capture": s.mgr.LiveCaptureState(),
	})
}

func (s *Server) handlePreferences(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodPatch {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		FlashQuality             *string                               `json:"flash_quality"`
		FlashOCXPath             *string                               `json:"flash_ocx_path"`
		LoadingAccelMode         *string                               `json:"loading_accel_mode"`
		BackgroundSyncMode       *string                               `json:"background_sync_mode"`
		SpeedBattleSync          *bool                                 `json:"speed_battle_sync"`
		BackgroundCapture        *bool                                 `json:"background_capture"`
		LiveCaptureEnabled       *bool                                 `json:"live_capture_enabled"`
		LiveCaptureResolution    *string                               `json:"live_capture_resolution"`
		LiveCaptureCursor        *bool                                 `json:"live_capture_cursor"`
		LiveCaptureBackdrop      *bool                                 `json:"live_capture_backdrop"`
		LiveCaptureCompat        *bool                                 `json:"live_capture_compat"`
		FontEnhance              *bool                                 `json:"font_enhance"`
		SidebarWidth             *int                                  `json:"sidebar_width"`
		SidebarCollapsed         *bool                                 `json:"sidebar_collapsed"`
		LockStageAspect          *bool                                 `json:"lock_stage_aspect"`
		AccountViewMode          *string                               `json:"account_view_mode"`
		DetachedPowerInherit     *bool                                 `json:"detached_power_inherit"`
		HomeLayout               *string                               `json:"home_layout"`
		CloseAction              *string                               `json:"close_action"`
		ActivePaneHeight         *int                                  `json:"active_pane_height"`
		SecActiveOpen            *bool                                 `json:"sec_active_open"`
		SecExplorerOpen          *bool                                 `json:"sec_explorer_open"`
		GlobalMute               *bool                                 `json:"global_mute"`
		AudioFollow              *bool                                 `json:"audio_follow"`
		TurnAlertEnabled         *bool                                 `json:"turn_alert_enabled"`
		TurnAlertSound           *bool                                 `json:"turn_alert_sound"`
		ChatAlertEnabled         *bool                                 `json:"chat_alert_enabled"`
		ChatAlertDirection       *string                               `json:"chat_alert_direction"`
		ChatAlertStyle           *string                               `json:"chat_alert_style"`
		ChatAlertWidth           *int                                  `json:"chat_alert_width"`
		ChatAlertOpacity         *int                                  `json:"chat_alert_opacity"`
		ChatAlertBlur            *int                                  `json:"chat_alert_blur"`
		ChatAlertContrast        *int                                  `json:"chat_alert_contrast"`
		ChatAlertDurationSec     *int                                  `json:"chat_alert_duration_sec"`
		ChatAlertClickMode       *string                               `json:"chat_alert_click_mode"`
		ChatAlertIncludeRoom     *bool                                 `json:"chat_alert_include_room"`
		ChatAlertIncludeGuild    *bool                                 `json:"chat_alert_include_guild"`
		ChatAlertCustomCSS       *string                               `json:"chat_alert_custom_css"`
		RulerEnabled             *bool                                 `json:"ruler_enabled"`
		GuidesEnabled            *bool                                 `json:"guides_enabled"`
		GuidesShowLabels         *bool                                 `json:"guides_show_labels"`
		GuidesColor              *string                               `json:"guides_color"`
		GuidesOpacity            *int                                  `json:"guides_opacity"`
		HotkeyToggleGuides       *string                               `json:"hotkey_toggle_guides"`
		HeightGuidesEnabled      *bool                                 `json:"height_guides_enabled"`
		HeightGuidesDivisions    *int                                  `json:"height_guides_divisions"`
		PowerTableEnabled        *bool                                 `json:"power_table_enabled"`
		PowerTableMode           *string                               `json:"power_table_mode"`
		PowerTableMethods        *[]string                             `json:"power_table_methods"`
		PowerTableOverrides      *map[string]account.PowerMethodConfig `json:"power_table_overrides"`
		PowerTableCustomMethods  *[]account.PowerMethodConfig          `json:"power_table_custom_methods"`
		PowerTableHiddenBuiltins *[]string                             `json:"power_table_hidden_builtins"`
		PowerTableShowNotes      *bool                                 `json:"power_table_show_notes"`
		PowerTableFloatTopmost   *bool                                 `json:"power_table_float_topmost"`
		PowerTableFloatLayout    *string                               `json:"power_table_float_layout"`
		HotkeyTogglePowerTable   *string                               `json:"hotkey_toggle_power_table"`
		LabyrinthEnabled         *bool                                 `json:"labyrinth_enabled"`
		LabyrinthFloatTopmost    *bool                                 `json:"labyrinth_float_topmost"`
		LabyrinthAutoOpen        *bool                                 `json:"labyrinth_auto_open"`
		SpeedDisclaimerAccepted  *bool                                 `json:"speed_disclaimer_accepted"`
		SpeedEnabled             *bool                                 `json:"speed_enabled"`
		SpeedMultiplier          *float64                              `json:"speed_multiplier"`
		SpeedScope               *string                               `json:"speed_scope"`
		SpeedPresets             *[]float64                            `json:"speed_presets"`
		SpeedPresetHotkeys       *bool                                 `json:"speed_preset_hotkeys"`
		SecSpeedOpen             *bool                                 `json:"sec_speed_open"`
		PerfTelemetryEnabled     *bool                                 `json:"perf_telemetry_enabled"`
		PluginAPIEnabled         *bool                                 `json:"plugin_api_enabled"`
		HotkeyToggleSpeed        *string                               `json:"hotkey_toggle_speed"`
		HotkeyPrevSession        *string                               `json:"hotkey_prev_session"`
		HotkeyNextSession        *string                               `json:"hotkey_next_session"`
		ThemeWallpaperScope      *string                               `json:"theme_wallpaper_scope"`
		ThemeWallpaperBlur       *int                                  `json:"theme_wallpaper_blur"`
		ThemeWallpaperDim        *int                                  `json:"theme_wallpaper_dim"`
		ThemeSurfaceOpacity      *int                                  `json:"theme_surface_opacity"`
		SidebarModules           *map[string]bool                      `json:"sidebar_modules"`
		proPreferencesPatch
		streamerPreferencesPatch
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	if req.HeightGuidesDivisions != nil {
		switch *req.HeightGuidesDivisions {
		case 3, 4, 5, 6:
		default:
			writeErr(w, http.StatusBadRequest, "高差辅助线分割模式仅支持 3、4、5、6 等分")
			return
		}
	}
	if req.AccountViewMode != nil && *req.AccountViewMode != "all" && *req.AccountViewMode != "teams" {
		writeErr(w, http.StatusBadRequest, "无效的账号视角")
		return
	}
	if req.HomeLayout != nil {
		switch strings.ToLower(strings.TrimSpace(*req.HomeLayout)) {
		case "launchpad", "sidebar":
		default:
			writeErr(w, http.StatusBadRequest, "主页样式仅支持 launchpad（网格主页）或 sidebar（经典侧栏）")
			return
		}
	}
	if req.CloseAction != nil {
		switch strings.ToLower(strings.TrimSpace(*req.CloseAction)) {
		case "ask", "tray", "exit":
		default:
			writeErr(w, http.StatusBadRequest, "关闭按钮行为仅支持 ask（每次询问）、tray（最小化到托盘）或 exit（直接退出）")
			return
		}
	}

	cur := s.mgr.Store().Preferences()
	nextHKGuides := cur.HotkeyToggleGuides
	nextHKSpeed := cur.HotkeyToggleSpeed
	nextHKPrev := cur.HotkeyPrevSession
	nextHKNext := cur.HotkeyNextSession
	nextHKPower := cur.HotkeyTogglePowerTable

	if req.HotkeyToggleGuides != nil {
		canon, _, err := flashhost.NormalizeHotkey(*req.HotkeyToggleGuides)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		nextHKGuides = canon
	}
	if req.HotkeyToggleSpeed != nil {
		canon, _, err := flashhost.NormalizeHotkey(*req.HotkeyToggleSpeed)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		nextHKSpeed = canon
	}
	if req.HotkeyPrevSession != nil {
		canon, _, err := flashhost.NormalizeHotkey(*req.HotkeyPrevSession)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		nextHKPrev = canon
	}
	if req.HotkeyNextSession != nil {
		canon, _, err := flashhost.NormalizeHotkey(*req.HotkeyNextSession)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		nextHKNext = canon
	}
	if req.HotkeyTogglePowerTable != nil {
		canon, _, err := flashhost.NormalizeHotkey(*req.HotkeyTogglePowerTable)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		nextHKPower = canon
	}

	// Prevent duplicate hotkey bindings across features
	type hkEntry struct {
		label string
		canon string
	}
	hkCheck := []hkEntry{
		{"辅助线开关", nextHKGuides},
		{"开启/关闭变速", nextHKSpeed},
		{"上一个账号", nextHKPrev},
		{"下一个账号", nextHKNext},
		{"开启/关闭力度表", nextHKPower},
	}
	for i := 0; i < len(hkCheck); i++ {
		if hkCheck[i].canon == "" {
			continue
		}
		for j := i + 1; j < len(hkCheck); j++ {
			if hkCheck[j].canon != "" && strings.EqualFold(hkCheck[i].canon, hkCheck[j].canon) {
				writeErr(w, http.StatusBadRequest, fmt.Sprintf("快捷键 %s 已绑定给「%s」，请更换按键", hkCheck[i].canon, hkCheck[i].label))
				return
			}
		}
	}

	if req.SpeedDisclaimerAccepted != nil {
		if _, err := s.mgr.SetSpeedDisclaimerAccepted(*req.SpeedDisclaimerAccepted); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.SpeedEnabled != nil || req.SpeedMultiplier != nil || req.SpeedScope != nil {
		if _, err := s.mgr.UpdateSpeedState(req.SpeedEnabled, req.SpeedMultiplier, req.SpeedScope); err != nil {
			if errors.Is(err, ErrSpeedDisclaimerRequired) {
				writeJSON(w, http.StatusConflict, map[string]string{
					"error": err.Error(),
					"code":  "speed_disclaimer_required",
				})
				return
			}
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.PerfTelemetryEnabled != nil {
		if _, err := s.mgr.SetPerfTelemetryEnabled(*req.PerfTelemetryEnabled); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.PluginAPIEnabled != nil {
		if _, err := s.mgr.SetPluginAPIEnabled(*req.PluginAPIEnabled); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	if req.FlashQuality != nil {
		if _, err := s.mgr.SetFlashQuality(*req.FlashQuality); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.LoadingAccelMode != nil {
		if _, err := s.mgr.SetLoadingAccelMode(*req.LoadingAccelMode); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.BackgroundSyncMode != nil || req.SpeedBattleSync != nil {
		if _, err := s.mgr.SetBackgroundSyncPreferences(req.BackgroundSyncMode, req.SpeedBattleSync); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.BackgroundCapture != nil {
		if _, err := s.mgr.SetBackgroundCapture(*req.BackgroundCapture); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.LiveCaptureEnabled != nil {
		if _, err := s.mgr.SetLiveCaptureEnabled(*req.LiveCaptureEnabled); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.LiveCaptureResolution != nil {
		if _, err := s.mgr.SetLiveCaptureResolution(*req.LiveCaptureResolution); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.LiveCaptureCursor != nil {
		if _, err := s.mgr.SetLiveCaptureCursor(*req.LiveCaptureCursor); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.LiveCaptureBackdrop != nil {
		if _, err := s.mgr.SetLiveCaptureBackdrop(*req.LiveCaptureBackdrop); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.LiveCaptureCompat != nil {
		if _, err := s.mgr.SetLiveCaptureCompat(*req.LiveCaptureCompat); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.FontEnhance != nil {
		if _, err := s.mgr.SetFontEnhance(*req.FontEnhance); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	if req.GlobalMute != nil {
		s.mgr.SetGlobalMute(*req.GlobalMute)
	}
	if req.AudioFollow != nil {
		s.mgr.SetAudioFollow(*req.AudioFollow)
	}
	if req.SidebarWidth != nil || req.SidebarCollapsed != nil {
		curPref := s.mgr.Store().Preferences()
		wVal := curPref.SidebarWidth
		cVal := curPref.SidebarCollapsed
		if req.SidebarWidth != nil {
			wVal = *req.SidebarWidth
		}
		if req.SidebarCollapsed != nil {
			cVal = *req.SidebarCollapsed
		}
		if _, err := s.mgr.SetSidebarLayout(wVal, cVal, true); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	chatAlertChanged := req.ChatAlertEnabled != nil || req.ChatAlertDirection != nil || req.ChatAlertStyle != nil ||
		req.ChatAlertWidth != nil || req.ChatAlertOpacity != nil || req.ChatAlertBlur != nil ||
		req.ChatAlertContrast != nil || req.ChatAlertDurationSec != nil || req.ChatAlertClickMode != nil ||
		req.ChatAlertIncludeRoom != nil || req.ChatAlertIncludeGuild != nil
	if req.ChatAlertCustomCSS != nil {
		if _, err := s.mgr.SetChatAlertCustomCSS(*req.ChatAlertCustomCSS); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	visualChanged := req.HomeLayout != nil ||
		req.LockStageAspect != nil ||
		req.RulerEnabled != nil || req.GuidesEnabled != nil || req.GuidesShowLabels != nil || req.GuidesColor != nil || req.GuidesOpacity != nil ||
		req.HeightGuidesEnabled != nil || req.HeightGuidesDivisions != nil ||
		req.PowerTableEnabled != nil || req.PowerTableMode != nil || req.PowerTableMethods != nil ||
		req.PowerTableOverrides != nil || req.PowerTableCustomMethods != nil || req.PowerTableHiddenBuiltins != nil ||
		req.PowerTableShowNotes != nil || req.PowerTableFloatTopmost != nil || req.PowerTableFloatLayout != nil ||
		req.LabyrinthEnabled != nil || req.LabyrinthFloatTopmost != nil || req.LabyrinthAutoOpen != nil ||
		isStreamerVisualPatch(req.streamerPreferencesPatch)
	hotkeysChanged := req.HotkeyToggleGuides != nil || req.HotkeyToggleSpeed != nil || req.HotkeyPrevSession != nil || req.HotkeyNextSession != nil || req.HotkeyTogglePowerTable != nil ||
		req.SpeedPresets != nil || req.SpeedPresetHotkeys != nil
	miscChanged := req.AccountViewMode != nil || req.DetachedPowerInherit != nil || req.FlashOCXPath != nil || req.CloseAction != nil || req.ActivePaneHeight != nil || req.SecActiveOpen != nil || req.SecExplorerOpen != nil ||
		req.TurnAlertEnabled != nil || req.TurnAlertSound != nil ||
		chatAlertChanged ||
		req.SpeedPresets != nil || req.SpeedPresetHotkeys != nil || req.SecSpeedOpen != nil ||
		req.ThemeWallpaperScope != nil || req.ThemeWallpaperBlur != nil || req.ThemeWallpaperDim != nil || req.ThemeSurfaceOpacity != nil ||
		req.SidebarModules != nil ||
		visualChanged || hotkeysChanged ||
		hasProPreferencesPatch(req.proPreferencesPatch) ||
		hasStreamerPreferencesPatch(req.streamerPreferencesPatch)

	if miscChanged {
		_, err := s.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
			if req.FlashOCXPath != nil {
				v := strings.TrimSpace(*req.FlashOCXPath)
				if strings.EqualFold(v, "auto") {
					v = ""
				}
				p.FlashOCXPath = v
			}
			if req.ActivePaneHeight != nil {
				p.ActivePaneHeight = *req.ActivePaneHeight
			}
			if req.AccountViewMode != nil {
				p.AccountViewMode = *req.AccountViewMode
			}
			if req.DetachedPowerInherit != nil {
				p.DetachedPowerInherit = *req.DetachedPowerInherit
			}
			if req.HomeLayout != nil {
				p.HomeLayout = account.NormalizeHomeLayout(*req.HomeLayout)
			}
			if req.LockStageAspect != nil {
				p.LockStageAspect = *req.LockStageAspect
			}
			if req.CloseAction != nil {
				p.CloseAction = account.NormalizeCloseAction(*req.CloseAction)
			}
			if req.SecActiveOpen != nil {
				p.SecActiveOpen = *req.SecActiveOpen
			}
			if req.SecExplorerOpen != nil {
				p.SecExplorerOpen = *req.SecExplorerOpen
			}
			if req.TurnAlertEnabled != nil {
				p.TurnAlertEnabled = *req.TurnAlertEnabled
			}
			if req.TurnAlertSound != nil {
				p.TurnAlertSound = *req.TurnAlertSound
			}
			if req.ChatAlertEnabled != nil {
				p.ChatAlertEnabled = *req.ChatAlertEnabled
			}
			if req.ChatAlertDirection != nil {
				p.ChatAlertDirection = *req.ChatAlertDirection
			}
			if req.ChatAlertStyle != nil {
				p.ChatAlertStyle = *req.ChatAlertStyle
			}
			if req.ChatAlertWidth != nil {
				p.ChatAlertWidth = *req.ChatAlertWidth
			}
			if req.ChatAlertOpacity != nil {
				p.ChatAlertOpacity = *req.ChatAlertOpacity
			}
			if req.ChatAlertBlur != nil {
				p.ChatAlertBlur = *req.ChatAlertBlur
			}
			if req.ChatAlertContrast != nil {
				p.ChatAlertContrast = *req.ChatAlertContrast
			}
			if req.ChatAlertDurationSec != nil {
				p.ChatAlertDurationSec = *req.ChatAlertDurationSec
			}
			if req.ChatAlertClickMode != nil {
				p.ChatAlertClickMode = *req.ChatAlertClickMode
			}
			if req.ChatAlertIncludeRoom != nil {
				p.ChatAlertIncludeRoom = *req.ChatAlertIncludeRoom
			}
			if req.ChatAlertIncludeGuild != nil {
				p.ChatAlertIncludeGuild = *req.ChatAlertIncludeGuild
			}
			if req.RulerEnabled != nil {
				p.RulerEnabled = *req.RulerEnabled
			}
			if req.GuidesEnabled != nil {
				p.GuidesEnabled = *req.GuidesEnabled
			}
			if req.GuidesShowLabels != nil {
				p.GuidesShowLabels = *req.GuidesShowLabels
			}
			if req.GuidesColor != nil {
				p.GuidesColor = *req.GuidesColor
			}
			if req.GuidesOpacity != nil {
				p.GuidesOpacity = *req.GuidesOpacity
			}
			if req.HotkeyToggleGuides != nil {
				p.HotkeyToggleGuides = nextHKGuides
			}
			if req.HeightGuidesEnabled != nil {
				p.HeightGuidesEnabled = *req.HeightGuidesEnabled
			}
			if req.HeightGuidesDivisions != nil {
				p.HeightGuidesDivisions = *req.HeightGuidesDivisions
			}
			if req.PowerTableEnabled != nil {
				p.PowerTableEnabled = *req.PowerTableEnabled
			}
			if req.PowerTableMode != nil {
				p.PowerTableMode = *req.PowerTableMode
			}
			if req.PowerTableMethods != nil {
				p.PowerTableMethods = slices.Clone(*req.PowerTableMethods)
			}
			if req.PowerTableOverrides != nil {
				p.PowerTableOverrides = *req.PowerTableOverrides
			}
			if req.PowerTableCustomMethods != nil {
				p.PowerTableCustomMethods = *req.PowerTableCustomMethods
			}
			if req.PowerTableHiddenBuiltins != nil {
				p.PowerTableHiddenBuiltins = append([]string(nil), (*req.PowerTableHiddenBuiltins)...)
			}
			if req.PowerTableShowNotes != nil {
				p.PowerTableShowNotes = *req.PowerTableShowNotes
			}
			if req.PowerTableFloatTopmost != nil {
				p.PowerTableFloatTopmost = *req.PowerTableFloatTopmost
			}
			if req.PowerTableFloatLayout != nil {
				p.PowerTableFloatLayout = *req.PowerTableFloatLayout
			}
			if req.HotkeyTogglePowerTable != nil {
				p.HotkeyTogglePowerTable = nextHKPower
			}
			if req.LabyrinthEnabled != nil {
				p.LabyrinthEnabled = *req.LabyrinthEnabled
			}
			if req.LabyrinthFloatTopmost != nil {
				p.LabyrinthFloatTopmost = *req.LabyrinthFloatTopmost
			}
			if req.LabyrinthAutoOpen != nil {
				p.LabyrinthAutoOpen = *req.LabyrinthAutoOpen
			}
			if req.SpeedPresets != nil {
				p.SpeedPresets = *req.SpeedPresets
			}
			if req.SpeedPresetHotkeys != nil {
				p.SpeedPresetHotkeys = *req.SpeedPresetHotkeys
			}
			if req.SecSpeedOpen != nil {
				p.SecSpeedOpen = *req.SecSpeedOpen
			}
			if req.HotkeyToggleSpeed != nil {
				p.HotkeyToggleSpeed = nextHKSpeed
			}
			if req.HotkeyPrevSession != nil {
				p.HotkeyPrevSession = nextHKPrev
			}
			if req.HotkeyNextSession != nil {
				p.HotkeyNextSession = nextHKNext
			}
			if req.ThemeWallpaperScope != nil {
				p.ThemeWallpaperScope = *req.ThemeWallpaperScope
			}
			if req.ThemeWallpaperBlur != nil {
				p.ThemeWallpaperBlur = *req.ThemeWallpaperBlur
			}
			if req.ThemeWallpaperDim != nil {
				p.ThemeWallpaperDim = *req.ThemeWallpaperDim
			}
			if req.ThemeSurfaceOpacity != nil {
				p.ThemeSurfaceOpacity = *req.ThemeSurfaceOpacity
			}
			if req.SidebarModules != nil {
				if p.SidebarModules == nil {
					p.SidebarModules = make(map[string]bool, len(*req.SidebarModules))
				}
				for k, v := range *req.SidebarModules {
					p.SidebarModules[k] = v
				}
			}
			applyProPreferencesPatch(p, req.proPreferencesPatch)
			applyStreamerPreferencesPatch(p, req.streamerPreferencesPatch)
		})
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if hotkeysChanged {
			s.mgr.SyncWorkerHotkeys()
		}
		if req.HomeLayout != nil && account.NormalizeHomeLayout(*req.HomeLayout) != cur.HomeLayout {
			s.mgr.changeHomeMode(account.NormalizeHomeLayout(*req.HomeLayout))
		}
		if visualChanged {
			s.mgr.NotifyVisualPrefsChanged()
		}
		if chatAlertChanged {
			if req.ChatAlertEnabled != nil && !*req.ChatAlertEnabled {
				s.mgr.DismissChatBubble("")
			}
			s.mgr.notifyChatBubbleHooks()
		}
		afterProPreferencesUpdate(s.mgr, cur, req.proPreferencesPatch)
		afterStreamerPreferencesUpdate(s.mgr, req.streamerPreferencesPatch)
		if req.FlashOCXPath != nil {
			s.mgr.RefreshRuntime()
		} else {
			s.mgr.BroadcastState()
		}
	}
	writeJSON(w, http.StatusOK, s.mgr.Store().Preferences())
}

func (s *Server) handleWindowPreset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Preset string `json:"preset"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.mgr.ApplyWindowPreset(req.Preset); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleWindowCloseDecision(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Action   string `json:"action"`
		Remember bool   `json:"remember"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.mgr.HandleCloseDecision(req.Action, req.Remember); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleClearCache(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	n, err := s.mgr.ClearFlashCache()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"removed": n})
}

func (s *Server) handleImportOCX(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	dst, err := appruntime.ImportOCX(req.Path)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
		p.FlashOCXPath = dst
	})
	st := s.mgr.RefreshRuntime()
	writeJSON(w, http.StatusOK, map[string]any{"path": dst, "runtime": st})
}

func (s *Server) handleRefreshRuntime(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "POST or GET required")
		return
	}
	st := s.mgr.RefreshRuntime()
	s.mgr.afterRuntimeRefreshEdition(st)
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleWorkerReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-DDTHub-Token")), []byte(s.mgr.AuthToken())) != 1 {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var rep worker.WorkerReport
	if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if rep.PerfIncident != nil {
		s.mgr.trackPerfIncidentPro(rep.SessionID, *rep.PerfIncident)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	s.mgr.HandleWorkerReport(rep)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleWorkerNavigate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-DDTHub-Token")), []byte(s.mgr.AuthToken())) != 1 {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var ev worker.WorkerNavigateEvent
	if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.HandleWorkerNavigate(ev)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleWorkerPerf(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-DDTHub-Token")), []byte(s.mgr.AuthToken())) != 1 {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var snap worker.WorkerPerfSnapshot
	if err := json.NewDecoder(r.Body).Decode(&snap); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.HandleWorkerPerf(snap)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePerf(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	writeJSON(w, http.StatusOK, s.mgr.PerfSnapshot())
}

func (s *Server) handlePerfReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	writeJSON(w, http.StatusOK, s.mgr.ResetPerfTelemetry())
}

func (s *Server) handlePluginAPIRotateToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	st, err := s.mgr.RotatePluginAPIToken()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"plugin_api": st,
	})
}

func (s *Server) handleWindowSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Tab string `json:"tab"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	s.mgr.OpenSettingsWindow(req.Tab)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handlePickOCX(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	chosen, err := s.mgr.PickOCXFile()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if chosen == "" {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	dst, err := appruntime.ImportOCX(chosen)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	_, _ = s.mgr.Store().UpdatePreferences(func(p *account.Preferences) {
		p.FlashOCXPath = dst
	})
	st := s.mgr.RefreshRuntime()
	writeJSON(w, http.StatusOK, map[string]any{"cancelled": false, "path": dst, "runtime": st})
}

func (s *Server) handlePickDataDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	chosen, err := s.mgr.PickDataDirFolder()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if chosen == "" {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	ins := s.mgr.InspectDataDirChange(chosen, appruntime.DataDirModeCustom)
	writeJSON(w, http.StatusOK, map[string]any{
		"cancelled":  false,
		"inspection": ins,
	})
}

func (s *Server) handleInspectDataDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		TargetDir  string `json:"target_dir"`
		TargetMode string `json:"target_mode"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	ins := s.mgr.InspectDataDirChange(req.TargetDir, req.TargetMode)
	writeJSON(w, http.StatusOK, ins)
}

func (s *Server) handleMigrateDataDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req DataDirMigrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.mgr.StartDataDirMigration(req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCleanupOldDataDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	res, err := s.mgr.CleanupOldDataDir()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDismissMigrationNotice(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Scope string `json:"scope"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if err := s.mgr.DismissPostMigrationNotice(req.Scope); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleOpenURL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := s.mgr.OpenExternalURL(req.URL); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleTestTurnSound(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	res := s.mgr.TestTurnAlertSound(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"source":           res.Source,
		"volume":           res.Volume,
		"volume_source":    res.VolumeSource,
		"game_sound_muted": res.GameSoundMuted,
	})
}

func (s *Server) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"text": s.mgr.BuildDiagnosticsText(),
	})
}

func (s *Server) handleDiagnosticsReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"text": s.mgr.BuildErrorLogReport(),
	})
}

func (s *Server) handleExportErrorLog(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	dst, size, cancelled, err := s.mgr.ExportErrorLog()
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if cancelled {
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"cancelled": false,
		"path":      dst,
		"size":      size,
	})
}

func (s *Server) handleOpenDataDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if err := s.mgr.OpenDataDir(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleOpenInstallDir(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	if err := s.mgr.OpenInstallDir(); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleDismissSetupNotice(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	s.mgr.DismissPostSetupNotice()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleChatAlertState(w http.ResponseWriter, r *http.Request) {
	side := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("side")))
	writeJSON(w, http.StatusOK, s.mgr.ChatBubbleState(side))
}

func (s *Server) handleChatAlertAnchors(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		Collapsed bool             `json:"collapsed"`
		Anchors   []ChatAnchorRect `json:"anchors"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.UpdateChatAnchors(req.Collapsed, req.Anchors)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleChatAlertHover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		SessionID  string `json:"session_id"`
		FromBubble bool   `json:"from_bubble"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.SetChatHover(req.SessionID, req.FromBubble)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleChatAlertDismiss(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		SessionID string `json:"session_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	s.mgr.DismissChatBubble(req.SessionID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleChatAlertClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		SessionID string `json:"session_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	s.mgr.ClearChatUnread(req.SessionID)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleChatAlertTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		SessionID string `json:"session_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	item := s.mgr.TriggerTestChatAlert(req.SessionID)
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleChatAlertCustomCSS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req struct {
		CSS string `json:"css"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	prefs, err := s.mgr.SetChatAlertCustomCSS(req.CSS)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"preferences": prefs,
	})
}

func (s *Server) isAllowedUIOrigin(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return true
	}
	if strings.EqualFold(origin, s.url) {
		return true
	}
	if dev := s.devOrigin(); dev != "" && strings.EqualFold(origin, dev) {
		return true
	}
	return false
}

func (s *Server) hasValidUIAuth(r *http.Request) bool {
	expected := s.UIAuthToken()
	if expected == "" {
		return false
	}
	if hdr := strings.TrimSpace(r.Header.Get(uiAuthHeaderName)); hdr != "" {
		if subtle.ConstantTimeCompare([]byte(hdr), []byte(expected)) == 1 {
			return true
		}
	}
	if ck, err := r.Cookie(uiAuthCookieName); err == nil && ck != nil && ck.Value != "" {
		if subtle.ConstantTimeCompare([]byte(ck.Value), []byte(expected)) == 1 {
			return true
		}
	}
	return false
}

func (s *Server) withSecurity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		// Flash policy, worker IPC, and capability-gated asset cache never emit browser CORS.
		if strings.HasPrefix(p, "/asset-cache/") || strings.HasPrefix(p, "/internal/") || p == "/crossdomain.xml" {
			next.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(p, "/api/") {
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			if !s.isAllowedUIOrigin(origin) {
				writeErr(w, http.StatusForbidden, "forbidden origin")
				return
			}
			if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
				writeErr(w, http.StatusForbidden, "cross-site request rejected")
				return
			}
			if dev := s.devOrigin(); dev != "" && origin != "" && strings.EqualFold(origin, dev) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, "+uiAuthHeaderName)
				w.Header().Add("Vary", "Origin")
				if r.Method == http.MethodOptions {
					w.WriteHeader(http.StatusNoContent)
					return
				}
			} else if r.Method == http.MethodOptions {
				writeErr(w, http.StatusMethodNotAllowed, "preflight disabled")
				return
			}
			if !s.hasValidUIAuth(r) {
				writeErr(w, http.StatusUnauthorized, "unauthorized")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
