package shell

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"ddt-hub/internal/account"
	"ddt-hub/internal/protocol"
	"ddt-hub/internal/worker"
)

func TestLabyrinthIconProxyAndCache(t *testing.T) {
	fakePNG := append(append([]byte(nil), pngMagicHeader...), []byte("FAKE_PNG_BODY_123456")...)
	hits := 0
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/image/labyrinth/buff/19.png" {
			hits++
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(fakePNG)
			return
		}
		http.NotFound(w, r)
	}))
	defer cdn.Close()

	st, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(st)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	mgr.mu.Lock()
	mgr.labyrinthSiteURL = cdn.URL + "/"
	mgr.mu.Unlock()

	// Clear mem cache for id 19 so we test cold fetch -> disk + mem cache hit.
	labyrinthIconMu.Lock()
	delete(labyrinthIconMemCache, 19)
	labyrinthIconMu.Unlock()

	srv := &Server{mgr: mgr}

	// Reject invalid IDs cleanly.
	recBad := httptest.NewRecorder()
	srv.handleLabyrinthIcon(recBad, httptest.NewRequest(http.MethodGet, "/api/labyrinth/icon/..%2Fetc", nil))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bad id, got %d", recBad.Code)
	}

	// First request fetches from CDN and writes disk + mem cache.
	rec1 := httptest.NewRecorder()
	srv.handleLabyrinthIcon(rec1, httptest.NewRequest(http.MethodGet, "/api/labyrinth/icon/19.png", nil))
	if rec1.Code != http.StatusOK || !bytes.Equal(rec1.Body.Bytes(), fakePNG) {
		t.Fatalf("first fetch failed: code=%d len=%d", rec1.Code, rec1.Body.Len())
	}
	if hits != 1 {
		t.Fatalf("expected 1 CDN hit, got %d", hits)
	}

	// Second request hits memory cache (zero additional CDN hits).
	rec2 := httptest.NewRecorder()
	srv.handleLabyrinthIcon(rec2, httptest.NewRequest(http.MethodGet, "/api/labyrinth/icon/19", nil))
	if rec2.Code != http.StatusOK || !bytes.Equal(rec2.Body.Bytes(), fakePNG) || hits != 1 {
		t.Fatalf("mem cache hit failed: code=%d hits=%d", rec2.Code, hits)
	}

	// Disk cache should exist under <dataDir>/cache/labyrinth_icons/19.png
	diskPath := filepath.Join(filepath.Dir(st.Path()), "cache", "labyrinth_icons", "19.png")
	if _, err := os.Stat(diskPath); err != nil {
		t.Fatalf("expected disk icon cache at %s: %v", diskPath, err)
	}
}

func TestLabyrinthPreferencesAndWorkerReport(t *testing.T) {
	st, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(st)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()

	// Patch Labyrinth preferences via REST API.
	cli := newShellAuthClient(srv)
	body := `{"labyrinth_enabled":true,"labyrinth_float_topmost":false,"labyrinth_auto_open":true}`
	req, _ := http.NewRequest(http.MethodPatch, srv.URL()+"/api/preferences", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("PATCH preferences: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var gotPrefs account.Preferences
	if err := json.NewDecoder(resp.Body).Decode(&gotPrefs); err != nil {
		t.Fatalf("decode prefs: %v", err)
	}
	if !gotPrefs.LabyrinthEnabled || gotPrefs.LabyrinthFloatTopmost || !gotPrefs.LabyrinthAutoOpen {
		t.Fatalf("unexpected labyrinth prefs: %+v", gotPrefs)
	}

	// Verify HandleWorkerReport stores Labyrinth snapshot and triggers auto-open when closed.
	_, _ = st.UpdatePreferences(func(p *account.Preferences) {
		p.LabyrinthEnabled = false
		p.LabyrinthAutoOpen = true
	})
	mgr.mu.Lock()
	mgr.sessions = append(mgr.sessions, &managedSession{
		view: SessionView{ID: "sess_lab", AccountID: "acc_lab", Stage: "online"},
	})
	mgr.activeSessionID = "sess_lab"
	mgr.mu.Unlock()

	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID: "sess_lab",
		AccountID: "acc_lab",
		Stage:     "online",
		Labyrinth: &protocol.LabyrinthState{
			HasData:         true,
			HasBuffData:     true,
			CurFloor:        54,
			SuitCounts:      [3]int{10, 29, 15},
			SuitCountSource: "exact_deduced",
			PickedTotal:     54,
			RemainingPicks:  5,
			AutoOpenSeq:     1,
		},
	})

	final := mgr.State()
	if !final.Preferences.LabyrinthEnabled {
		t.Fatalf("expected auto-open to enable labyrinth float window")
	}
	if len(final.Sessions) != 1 || final.Sessions[0].Labyrinth == nil || final.Sessions[0].Labyrinth.SuitCounts != [3]int{10, 29, 15} {
		t.Fatalf("expected labyrinth snapshot in SessionView, got %+v", final.Sessions)
	}
}
