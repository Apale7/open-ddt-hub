package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/protocol"
)

// WindowController abstracts the Flash host's 4-tier logical-DPI scaling controls
// so any external GUI shell (WebView2 / Electron / native) can control and inspect scaling via HTTP.
type WindowController interface {
	SetPreset(preset flashhost.ScalePreset) error
	CurrentPreset() flashhost.ScalePreset
	GetScaleMode() (int, error)
	StageRect() (left, top, right, bottom int)
}

// ShellEvent is the unified real-time event envelope streamed over SSE (GET /api/stream) to external shells.
type ShellEvent struct {
	Source    string    `json:"source"` // "tcp" | "http" | "flash" | "window"
	Type      string    `json:"type"`
	Endpoint  string    `json:"endpoint,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	Payload   any       `json:"payload"`
}

// StreamHub exposes a local JSON REST + SSE server bridging ClassicBridge (HTTP + bidirectional TCP stream)
// and WindowController (4-tier strict 5:3 scaling) to an external GUI shell.
type StreamHub struct {
	ln   net.Listener
	srv  *http.Server
	addr string

	mu            sync.RWMutex
	bridge        *protocol.ClassicBridge
	requestClient *protocol.RequestClient
	winCtrl       WindowController

	subMu       sync.RWMutex
	subscribers map[chan ShellEvent]struct{}
	unsubBridge func()
}

type HubOptions struct {
	ListenAddr    string // Defaults to "127.0.0.1:0"
	Bridge        *protocol.ClassicBridge
	RequestClient *protocol.RequestClient
	Window        WindowController
}

func StartStreamHub(opts HubOptions) (*StreamHub, error) {
	addr := strings.TrimSpace(opts.ListenAddr)
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen stream hub on %s: %w", addr, err)
	}

	h := &StreamHub{
		ln:            ln,
		addr:          "http://" + ln.Addr().String(),
		bridge:        opts.Bridge,
		requestClient: opts.RequestClient,
		winCtrl:       opts.Window,
		subscribers:   make(map[chan ShellEvent]struct{}),
	}

	if opts.Bridge != nil {
		ch, unsub := opts.Bridge.Subscribe()
		h.unsubBridge = unsub
		go func() {
			for ev := range ch {
				h.Broadcast(ShellEvent{
					Source:    ev.Source,
					Type:      ev.Type,
					Endpoint:  ev.Endpoint,
					Timestamp: ev.Timestamp,
					Payload:   ev.Payload,
				})
			}
		}()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/status", h.handleStatus)
	mux.HandleFunc("/api/stream", h.handleStreamSSE)
	mux.HandleFunc("/api/query", h.handleReadOnlyQuery)
	mux.HandleFunc("/api/window/preset", h.handleWindowPreset)

	h.srv = &http.Server{Handler: withLocalCORS(mux)}
	go func() { _ = h.srv.Serve(ln) }()
	return h, nil
}

func (h *StreamHub) URL() string { return h.addr }

func (h *StreamHub) Close() error {
	if h.unsubBridge != nil {
		h.unsubBridge()
	}
	if h.srv == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return h.srv.Shutdown(ctx)
}

func (h *StreamHub) Broadcast(ev ShellEvent) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now()
	}
	h.subMu.RLock()
	for ch := range h.subscribers {
		select {
		case ch <- ev:
		default:
		}
	}
	h.subMu.RUnlock()
}

func (h *StreamHub) activeRequestClient() *protocol.RequestClient {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.bridge != nil {
		if rc := h.bridge.ActiveClient(); rc != nil {
			return rc
		}
	}
	return h.requestClient
}

func (h *StreamHub) handleStatus(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{
		"api_url":   h.addr,
		"timestamp": time.Now(),
	}
	h.mu.RLock()
	bridge := h.bridge
	win := h.winCtrl
	h.mu.RUnlock()

	if bridge != nil {
		out["bridge"] = bridge.Snapshot()
	}
	if win != nil {
		l, top, rt, b := win.StageRect()
		mode, _ := win.GetScaleMode()
		out["window"] = map[string]any{
			"preset":     win.CurrentPreset(),
			"scale_mode": mode,
			"stage_rect": map[string]int{"left": l, "top": top, "right": rt, "bottom": b, "width": rt - l, "height": b - top},
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *StreamHub) handleReadOnlyQuery(w http.ResponseWriter, r *http.Request) {
	rc := h.activeRequestClient()
	if rc == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "request client not ready yet"})
		return
	}
	q := r.URL.Query()
	endpoint := strings.TrimSpace(q.Get("endpoint"))
	if endpoint == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing endpoint query parameter"})
		return
	}
	method := strings.ToUpper(strings.TrimSpace(q.Get("method")))
	if method == "" {
		method = http.MethodGet
	}
	params := url.Values{}
	for k, vals := range q {
		if k == "endpoint" || k == "method" {
			continue
		}
		for _, v := range vals {
			params.Add(k, v)
		}
	}
	res, err := rc.QueryEndpoint(r.Context(), method, endpoint, params)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (h *StreamHub) handleWindowPreset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "POST required"})
		return
	}
	h.mu.RLock()
	win := h.winCtrl
	h.mu.RUnlock()
	if win == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "no Flash window attached"})
		return
	}
	var req struct {
		Preset flashhost.ScalePreset `json:"preset"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := win.SetPreset(req.Preset); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	l, top, rt, b := win.StageRect()
	mode, _ := win.GetScaleMode()
	payload := map[string]any{
		"preset":     win.CurrentPreset(),
		"scale_mode": mode,
		"stage_rect": map[string]int{"left": l, "top": top, "right": rt, "bottom": b, "width": rt - l, "height": b - top},
	}
	h.Broadcast(ShellEvent{Source: "window", Type: "preset_changed", Payload: payload})
	writeJSON(w, http.StatusOK, payload)
}

// handleStreamSSE streams all decoded TCP packets, HTTP data, Flash callbacks, and window events over SSE.
// Optional query filters:
//   ?source=tcp,http,flash,window
//   ?codes=0x0044,0x005B (when filtering tcp_packet events)
func (h *StreamHub) handleStreamSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	sourceFilter := parseCSVSet(r.URL.Query().Get("source"))
	codeFilter := parseCSVSet(r.URL.Query().Get("codes"))

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan ShellEvent, 256)
	h.subMu.Lock()
	h.subscribers[ch] = struct{}{}
	h.subMu.Unlock()
	defer func() {
		h.subMu.Lock()
		delete(h.subscribers, ch)
		h.subMu.Unlock()
	}()

	_, _ = fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-ch:
			if len(sourceFilter) > 0 && !sourceFilter[strings.ToLower(ev.Source)] {
				continue
			}
			if len(codeFilter) > 0 && ev.Type == protocol.EventTCPPacket {
				if !codeFilter[strings.ToLower(ev.Endpoint)] {
					continue
				}
			}
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			flusher.Flush()
		}
	}
}

func parseCSVSet(raw string) map[string]bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	out := make(map[string]bool)
	for _, seg := range strings.Split(raw, ",") {
		seg = strings.ToLower(strings.TrimSpace(seg))
		if seg != "" {
			out[seg] = true
		}
	}
	return out
}

func withLocalCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
