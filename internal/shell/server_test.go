//go:build windows

package shell

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ddt-hub/internal/account"
	"ddt-hub/internal/diaglog"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/protocol"
	"ddt-hub/internal/theme"
	"ddt-hub/internal/worker"
	"ddt-hub/web"
)

func TestShellServerAPIEndToEnd(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	uiFS, err := web.DistFS()
	if err != nil {
		t.Fatalf("DistFS: %v", err)
	}
	srv, err := StartServer(mgr, uiFS)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	// 1. Embedded Vue index.html served cleanly
	resp, err := http.Get(srv.URL() + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	htmlBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(htmlBody), `<div id="app">`) {
		t.Fatalf("unexpected index.html response status=%d", resp.StatusCode)
	}

	// 2. GET /api/state verifies 3 merged classic servers
	resp, err = cli.Get(srv.URL() + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state: %v", err)
	}
	var st AppState
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	_ = resp.Body.Close()
	if len(st.Servers) != 3 {
		t.Fatalf("expected 3 merged classic servers, got %d", len(st.Servers))
	}
	if st.Servers[0].EndpointID != "4048" || st.Servers[1].EndpointID != "11141" || st.Servers[2].EndpointID != "11309" {
		t.Fatalf("unexpected merged classic server endpoints: %+v", st.Servers)
	}
	if len(st.Groups) != 6 {
		t.Fatalf("expected 6 seeded default groups on initial state, got %d", len(st.Groups))
	}
	if st.Groups[3].Name != "QQ游戏大厅" || st.Groups[3].Channel != protocol.ChannelQQGameClassic {
		t.Fatalf("expected 4th default group to be QQ游戏大厅, got %+v", st.Groups[3])
	}
	if st.Groups[4].Name != "4399 1-2服" || st.Groups[4].Channel != protocol.Channel4399Classic || st.Groups[4].ServerKey != "4399_s1" {
		t.Fatalf("expected 5th default group to be 4399 1-2服, got %+v", st.Groups[4])
	}
	if st.Groups[5].Name != "4399 3服" || st.Groups[5].Channel != protocol.Channel4399Classic || st.Groups[5].ServerKey != "4399_s3" {
		t.Fatalf("expected 6th default group to be 4399 3服, got %+v", st.Groups[5])
	}

	// 2b. POST /api/accounts/batch imports multiple accounts atomically
	bResp, err := cli.Post(srv.URL()+"/api/accounts/batch", "application/json",
		bytes.NewBufferString(`{"group_id":"`+st.Groups[1].ID+`","accounts":[{"username":"batch_a","password":"pa","remark":"A"},{"username":"batch_b","password":"pb","remark":"B"}]}`))
	if err != nil || bResp.StatusCode != 200 {
		t.Fatalf("POST /api/accounts/batch failed: err=%v status=%v", err, bResp)
	}
	var batchPayload struct {
		Imported int                   `json:"imported"`
		Accounts []account.AccountView `json:"accounts"`
	}
	_ = json.NewDecoder(bResp.Body).Decode(&batchPayload)
	_ = bResp.Body.Close()

	// 2c. Reorder groups and accounts via HTTP and verify GET /api/state reflects new order
	rgResp, err := cli.Post(srv.URL()+"/api/groups/reorder", "application/json",
		bytes.NewBufferString(`{"ids":["`+st.Groups[2].ID+`","`+st.Groups[0].ID+`","`+st.Groups[1].ID+`"]}`))
	if err != nil || rgResp.StatusCode != 200 {
		t.Fatalf("POST /api/groups/reorder failed: err=%v status=%v", err, rgResp)
	}
	_ = rgResp.Body.Close()

	raResp, err := cli.Post(srv.URL()+"/api/accounts/reorder", "application/json",
		bytes.NewBufferString(`{"group_id":"`+st.Groups[1].ID+`","ids":["`+batchPayload.Accounts[1].ID+`","`+batchPayload.Accounts[0].ID+`"]}`))
	if err != nil || raResp.StatusCode != 200 {
		t.Fatalf("POST /api/accounts/reorder failed: err=%v status=%v", err, raResp)
	}
	_ = raResp.Body.Close()

	stAfterReorderResp, err := cli.Get(srv.URL() + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state after reorder: %v", err)
	}
	var stReordered AppState
	_ = json.NewDecoder(stAfterReorderResp.Body).Decode(&stReordered)
	_ = stAfterReorderResp.Body.Close()
	if len(stReordered.Groups) < 3 || stReordered.Groups[0].ID != st.Groups[2].ID || stReordered.Groups[1].ID != st.Groups[0].ID {
		t.Fatalf("expected reordered groups in /api/state, got %+v", stReordered.Groups)
	}
	if len(stReordered.Accounts) < 2 || stReordered.Accounts[0].ID != batchPayload.Accounts[1].ID || stReordered.Accounts[1].ID != batchPayload.Accounts[0].ID {
		t.Fatalf("expected reordered accounts in /api/state, got %+v", stReordered.Accounts)
	}

	// 3. Create group + account via HTTP and verify password is never exposed in GET /api/state
	gResp, err := cli.Post(srv.URL()+"/api/groups", "application/json",
		bytes.NewBufferString(`{"name":"一至三区主力","server_key":"classic_1_3"}`))
	if err != nil || gResp.StatusCode != 200 {
		t.Fatalf("POST /api/groups failed: err=%v status=%v", err, gResp)
	}
	var grp account.Group
	_ = json.NewDecoder(gResp.Body).Decode(&grp)
	_ = gResp.Body.Close()

	secret := "MyTopSecretPass_99"
	aResp, err := cli.Post(srv.URL()+"/api/accounts", "application/json",
		bytes.NewBufferString(`{"group_id":"`+grp.ID+`","username":"testuser01","password":"`+secret+`","remark":"大号烈火"}`))
	if err != nil || aResp.StatusCode != 200 {
		t.Fatalf("POST /api/accounts failed: err=%v status=%v", err, aResp)
	}
	_ = aResp.Body.Close()

	rawResp, _ := cli.Get(srv.URL() + "/api/state")
	rawBytes, _ := io.ReadAll(rawResp.Body)
	_ = rawResp.Body.Close()
	if strings.Contains(string(rawBytes), secret) || strings.Contains(string(rawBytes), "enc_password") {
		t.Fatalf("sensitive password leaked in /api/state response!")
	}

	// 4. Verify Flash quality hot-switch & FontEnhance settings persistence
	if st.Preferences.FlashQuality != "high" || !st.Preferences.FontEnhance {
		t.Fatalf("expected default flash_quality='high' font_enhance=true, got %+v", st.Preferences)
	}
	pResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"flash_quality":"low","font_enhance":false}`))
	if err != nil || pResp.StatusCode != 200 {
		t.Fatalf("POST /api/preferences failed: err=%v status=%v", err, pResp)
	}
	var updatedPref account.Preferences
	_ = json.NewDecoder(pResp.Body).Decode(&updatedPref)
	_ = pResp.Body.Close()
	if updatedPref.FlashQuality != "low" || updatedPref.FontEnhance {
		t.Fatalf("unexpected updated preferences: %+v", updatedPref)
	}
	if !updatedPref.TurnAlertEnabled || !updatedPref.TurnAlertSound {
		t.Fatalf("expected default turn alert preferences true, got %+v", updatedPref)
	}

	// 5. Verify GlobalMute & TurnAlert preferences update & persistence
	if updatedPref.GlobalMute {
		t.Fatalf("expected default global_mute=false, got true")
	}
	tResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"global_mute":true,"turn_alert_enabled":false,"turn_alert_sound":false}`))
	if err != nil || tResp.StatusCode != 200 {
		t.Fatalf("POST /api/preferences (audio/turn alert) failed: err=%v status=%v", err, tResp)
	}
	var turnPref account.Preferences
	_ = json.NewDecoder(tResp.Body).Decode(&turnPref)
	_ = tResp.Body.Close()
	if !turnPref.GlobalMute || turnPref.TurnAlertEnabled || turnPref.TurnAlertSound {
		t.Fatalf("expected global_mute=true and turn alert prefs false, got %+v", turnPref)
	}

	verifyEditionPreferencesHooks(t, srv, turnPref)
}

type countingHooks struct {
	mu                  sync.Mutex
	sessionUpdatedCount int
	trayCalls           int
	forceCloseCalls     int
	cancelCloseCalls    int
	focusStageCount     int
	visualChangedCount  int
	openedBrowsers      []ChannelBrowserRequest
	reloadedBrowsers    []string
	closedBrowsers      []string
	syncClosedBrowsers  []string
	openedRecharges     []RechargeWindowRequest
	rechargeCh          chan RechargeWindowRequest
	saveLogPath         string
}

func (h *countingHooks) OnActiveChannelChanged(_ *worker.FrameChannel, _ *SessionView, focusStage bool) {
	if focusStage {
		h.focusStageCount++
	}
}
func (h *countingHooks) OnSessionStateUpdated()                   { h.sessionUpdatedCount++ }
func (h *countingHooks) OnSidebarLayoutChanged(int, bool)         {}
func (h *countingHooks) OnVisualPrefsChanged()                    { h.visualChangedCount++ }
func (h *countingHooks) OnThemeChanged(theme.State)               {}
func (h *countingHooks) OnLiveCaptureFrame()                      {}
func (h *countingHooks) OnLiveCaptureConfigChanged()              {}
func (h *countingHooks) ApplyWindowPreset(string)                 {}
func (h *countingHooks) OpenSettingsWindow(string)                {}
func (h *countingHooks) PickOCXFile() (string, error)             { return "", nil }
func (h *countingHooks) PickWallpaperFile() (string, error)       { return "", nil }
func (h *countingHooks) PickThemeCSSFile() (string, error)        { return "", nil }
func (h *countingHooks) PickTangoConfigFile() (string, error)     { return "", nil }
func (h *countingHooks) PickDataDirFolder(string) (string, error) { return "", nil }
func (h *countingHooks) SaveErrorLogFile(string) (string, error)  { return h.saveLogPath, nil }
func (h *countingHooks) StageScreenLayout() StageLayoutInfo       { return StageLayoutInfo{} }
func (h *countingHooks) RequestCloseWindow()                      {}
func (h *countingHooks) MinimizeToTray() {
	h.mu.Lock()
	h.trayCalls++
	h.mu.Unlock()
}
func (h *countingHooks) ForceCloseWindow() {
	h.mu.Lock()
	h.forceCloseCalls++
	h.mu.Unlock()
}
func (h *countingHooks) CancelCloseConfirm() {
	h.mu.Lock()
	h.cancelCloseCalls++
	h.mu.Unlock()
}
func (h *countingHooks) OpenChannelBrowser(req ChannelBrowserRequest) {
	h.openedBrowsers = append(h.openedBrowsers, req)
}
func (h *countingHooks) ReloadChannelBrowser(sessionID, _ string) {
	h.reloadedBrowsers = append(h.reloadedBrowsers, sessionID)
}
func (h *countingHooks) CloseChannelBrowser(sessionID string) {
	h.closedBrowsers = append(h.closedBrowsers, sessionID)
}
func (h *countingHooks) CloseChannelBrowserSync(sessionID string, _ bool) {
	h.syncClosedBrowsers = append(h.syncClosedBrowsers, sessionID)
}
func (h *countingHooks) OpenRechargeWindow(req RechargeWindowRequest) {
	h.mu.Lock()
	h.openedRecharges = append(h.openedRecharges, req)
	ch := h.rechargeCh
	h.mu.Unlock()
	if ch != nil {
		select {
		case ch <- req:
		default:
		}
	}
}

func TestManagerTurnAlertReportPreservationAndExpiry(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	// Disable audio playback in automated unit tests
	_, _ = store.UpdatePreferences(func(p *account.Preferences) {
		p.TurnAlertSound = false
	})

	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	hooks := &countingHooks{}
	mgr.SetHooks(hooks)

	mgr.mu.Lock()
	mgr.activeSessionID = "sess_active"
	mgr.sessions = []*managedSession{
		{view: SessionView{ID: "sess_active", Stage: "online", Active: true}},
		{view: SessionView{ID: "sess_bg", Stage: "online", InBattle: true}},
	}
	mgr.mu.Unlock()

	futureDeadline := time.Now().Add(10 * time.Second).UnixMilli()
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID: "sess_bg",
		Stage:     "online",
		Room: &protocol.RoomState{
			InRoom:         true,
			InBattle:       true,
			MyTurn:         true,
			TurnIndex:      5,
			TurnDuration:   10,
			TurnDeadlineMs: futureDeadline,
		},
	})
	// Stage and InBattle did not change -> OnSessionStateUpdated must NOT fire on turn-only updates!
	if hooks.sessionUpdatedCount != 0 {
		t.Fatalf("expected 0 stage redraw hooks on turn-only change, got %d", hooks.sessionUpdatedCount)
	}

	// Subsequent report with Room==nil (e.g. online heartbeat) MUST NOT clobber active turn state
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID: "sess_bg",
		Stage:     "online",
	})

	st := mgr.State()
	if len(st.Sessions) != 2 || st.Sessions[1].Attention != "my_turn" || st.Sessions[1].TurnDeadlineMs != futureDeadline {
		t.Fatalf("expected background session to keep my_turn state, got %+v", st.Sessions)
	}

	// Expired deadline (>3s past) must auto-clear in State() snapshot
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID: "sess_bg",
		Stage:     "online",
		Room: &protocol.RoomState{
			InRoom:         true,
			InBattle:       true,
			MyTurn:         true,
			TurnIndex:      6,
			TurnDuration:   10,
			TurnDeadlineMs: time.Now().Add(-5 * time.Second).UnixMilli(),
		},
	})
	st = mgr.State()
	if st.Sessions[1].Attention != "" || st.Sessions[1].TurnDeadlineMs != 0 {
		t.Fatalf("expected expired turn deadline to auto-clear in State(), got %+v", st.Sessions[1])
	}

	// Verify fallback synthesized WAV header sanity
	wav := buildFallbackTurnAlertWAV()
	if !isValidWAV(wav) {
		t.Fatalf("invalid synthesized WAV header (len=%d)", len(wav))
	}
}

func buildSyntheticAudioSWF(t *testing.T, symbol string, nellyBlocks int) []byte {
	t.Helper()
	var body bytes.Buffer
	// Minimal 1-byte RECT (nbits=0) + FrameRate(2) + FrameCount(2)
	body.Write([]byte{0x00, 0x00, 0x18, 0x01, 0x00})

	// Tag 14: DefineSound (id=42, fmt=6 Nellymoser, rate=3 44100Hz, 16-bit mono)
	nellyPayload := make([]byte, nellyBlocks*64)
	for i := range nellyPayload {
		nellyPayload[i] = byte((i*37 + 19) & 0xFF)
	}
	var ds bytes.Buffer
	_ = binary.Write(&ds, binary.LittleEndian, uint16(42))
	ds.WriteByte((6 << 4) | (3 << 2) | (1 << 1)) // Nellymoser | 44100Hz | 16-bit | mono
	_ = binary.Write(&ds, binary.LittleEndian, uint32(nellyBlocks*256-12))
	ds.Write(nellyPayload)

	writeTag := func(tagType uint16, data []byte) {
		if len(data) < 0x3F {
			_ = binary.Write(&body, binary.LittleEndian, uint16((tagType<<6)|uint16(len(data))))
		} else {
			_ = binary.Write(&body, binary.LittleEndian, uint16((tagType<<6)|0x3F))
			_ = binary.Write(&body, binary.LittleEndian, uint32(len(data)))
		}
		body.Write(data)
	}
	writeTag(14, ds.Bytes())

	// Tag 76: SymbolClass (1 entry: 42 -> symbol)
	var sc bytes.Buffer
	_ = binary.Write(&sc, binary.LittleEndian, uint16(1))
	_ = binary.Write(&sc, binary.LittleEndian, uint16(42))
	sc.WriteString(symbol)
	sc.WriteByte(0)
	writeTag(76, sc.Bytes())

	// Tag 0: End
	writeTag(0, nil)

	var comp bytes.Buffer
	zw := zlib.NewWriter(&comp)
	_, _ = zw.Write(body.Bytes())
	_ = zw.Close()

	var swf bytes.Buffer
	swf.WriteString("CWS")
	swf.WriteByte(10)
	_ = binary.Write(&swf, binary.LittleEndian, uint32(8+body.Len()))
	swf.Write(comp.Bytes())
	return swf.Bytes()
}

func TestSWFNellymoserExtractAndCache(t *testing.T) {
	swf := buildSyntheticAudioSWF(t, turnAlertSymbolName, 4)
	wav, err := extractSWFSoundWAV(swf, turnAlertSymbolName)
	if err != nil {
		t.Fatalf("extractSWFSoundWAV: %v", err)
	}
	if !isValidWAV(wav) {
		t.Fatalf("extracted output is not a valid WAV (len=%d)", len(wav))
	}
	// Expected trimmed sample count = 4*256 - 12 = 1012 samples -> 44 + 2024 bytes
	if want := 44 + 1012*2; len(wav) != want {
		t.Fatalf("expected WAV length %d, got %d", want, len(wav))
	}
	if rate := binary.LittleEndian.Uint32(wav[24:28]); rate != 44100 {
		t.Fatalf("expected 44100Hz sample rate, got %d", rate)
	}
	nonZero := false
	for i := 44; i < len(wav); i++ {
		if wav[i] != 0 {
			nonZero = true
			break
		}
	}
	if !nonZero {
		t.Fatalf("expected non-zero decoded PCM samples")
	}

	// Verify HTTP fetch -> disk cache -> cold-start disk cache hit (zero network)
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/audio.swf" {
			hits.Add(1)
			_, _ = w.Write(swf)
			return
		}
		http.NotFound(w, r)
	}))
	defer ts.Close()

	cacheDir := filepath.Join(t.TempDir(), "cache")
	p1 := newTurnSoundPlayer(cacheDir)
	p1.playHook = func(string, []byte, int, string) {}
	if _, src := p1.currentWAV(); src != "fallback" {
		t.Fatalf("expected fallback before warm, got %q", src)
	}
	p1.WarmAsync(ts.URL + "/")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, src := p1.currentWAV(); src == "game" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, src := p1.currentWAV(); src != "game" {
		t.Fatalf("expected game source after WarmAsync, got %q", src)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 audio.swf fetch, got %d", hits.Load())
	}
	cacheFile := filepath.Join(cacheDir, turnAlertCacheFilename)
	if _, err := os.Stat(cacheFile); err != nil {
		t.Fatalf("expected cached WAV file at %s: %v", cacheFile, err)
	}

	// Second player instance loads directly from disk cache with zero HTTP calls
	p2 := newTurnSoundPlayer(cacheDir)
	p2.playHook = func(string, []byte, int, string) {}
	if _, src := p2.currentWAV(); src != "game" {
		t.Fatalf("expected immediate disk cache hit on new player, got %q", src)
	}
	p2.WarmAsync(ts.URL + "/")
	time.Sleep(30 * time.Millisecond)
	if hits.Load() != 1 {
		t.Fatalf("expected zero extra HTTP calls after disk cache hit, got %d", hits.Load())
	}
}

func TestManagerGlobalMuteAndFourTierAudioPriority(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	var playCount atomic.Int32
	mgr.turnSound.playHook = func(string, []byte, int, string) {
		playCount.Add(1)
	}

	mgr.mu.Lock()
	mgr.activeSessionID = "sess_fg"
	mgr.sessions = []*managedSession{
		{view: SessionView{ID: "sess_fg", Stage: "online", Active: true, Muted: false, InBattle: true}, manualMuted: false},
		{view: SessionView{ID: "sess_bg", Stage: "online", Active: false, Muted: true, InBattle: true}, manualMuted: true},
	}
	mgr.mu.Unlock()

	turnIdx := 1
	sendTurn := func(sessionID string) {
		turnIdx++
		// Reset cooldown so rapid test assertions are deterministic
		mgr.turnSound.mu.Lock()
		mgr.turnSound.lastPlayAt = time.Time{}
		mgr.turnSound.mu.Unlock()

		mgr.HandleWorkerReport(worker.WorkerReport{
			SessionID: sessionID,
			Stage:     "online",
			Room: &protocol.RoomState{
				InRoom:         true,
				InBattle:       true,
				MyTurn:         true,
				TurnIndex:      turnIdx,
				TurnDuration:   10,
				TurnDeadlineMs: time.Now().Add(time.Duration(10+turnIdx) * time.Second).UnixMilli(),
			},
		})
	}

	// 1. Default (GlobalMute=false, AudioFollow=true, TurnAlertEnabled=true, TurnAlertSound=true):
	// Foreground turn must NOT chime (game itself plays native audio)
	sendTurn("sess_fg")
	if got := playCount.Load(); got != 0 {
		t.Fatalf("foreground session should not chime, got %d", got)
	}
	// Background muted session under AudioFollow MUST chime
	sendTurn("sess_bg")
	if got := playCount.Load(); got != 1 {
		t.Fatalf("background session muted by AudioFollow should chime once, got %d", got)
	}

	// 2. L1 GlobalMute=true suppresses all sessions and blocks turn alert sound
	mgr.SetGlobalMute(true)
	st := mgr.State()
	if !st.Sessions[0].Muted || !st.Sessions[1].Muted {
		t.Fatalf("GlobalMute=true must mute all sessions, got %+v", st.Sessions)
	}
	sendTurn("sess_bg")
	if got := playCount.Load(); got != 1 {
		t.Fatalf("L1 GlobalMute must suppress turn alert sound, got %d", got)
	}

	// Turning GlobalMute OFF restores AudioFollow state (fg unmuted, bg muted) and resumes alert sound
	mgr.SetGlobalMute(false)
	st = mgr.State()
	if st.Sessions[0].Muted || !st.Sessions[1].Muted {
		t.Fatalf("GlobalMute=false should restore AudioFollow mutes, got %+v", st.Sessions)
	}
	sendTurn("sess_bg")
	if got := playCount.Load(); got != 2 {
		t.Fatalf("expected chime to resume after lifting GlobalMute, got %d", got)
	}

	// 3. L2 AudioFollow=false (independent mode): never chimes (avoids duplicating native sound
	//    when bg is unmuted, and respects user's explicit mute when bg is manually muted)
	mgr.SetAudioFollow(false)
	sendTurn("sess_bg") // bg is manually muted
	if got := playCount.Load(); got != 2 {
		t.Fatalf("AudioFollow=false with manually muted bg must not chime, got %d", got)
	}
	if err := mgr.SetSessionMuted("sess_bg", false); err != nil {
		t.Fatalf("SetSessionMuted(bg, false): %v", err)
	}
	sendTurn("sess_bg") // bg is unmuted -> game plays native sound
	if got := playCount.Load(); got != 2 {
		t.Fatalf("AudioFollow=false with unmuted bg must not duplicate native sound, got %d", got)
	}

	// Manual per-session mutes survive GlobalMute ON -> OFF roundtrip!
	if err := mgr.SetSessionMuted("sess_fg", true); err != nil {
		t.Fatalf("SetSessionMuted(fg, true): %v", err)
	}
	// Now fg=muted, bg=unmuted
	mgr.SetGlobalMute(true)
	st = mgr.State()
	if !st.Sessions[0].Muted || !st.Sessions[1].Muted {
		t.Fatalf("expected both muted under GlobalMute, got %+v", st.Sessions)
	}
	mgr.SetGlobalMute(false)
	st = mgr.State()
	if !st.Sessions[0].Muted || st.Sessions[1].Muted {
		t.Fatalf("expected independent manual mutes (fg=true, bg=false) restored, got %+v", st.Sessions)
	}

	// Unmuting one session directly while GlobalMute=true exits GlobalMute for ONLY that session
	mgr.SetGlobalMute(true)
	if err := mgr.SetSessionMuted("sess_fg", false); err != nil {
		t.Fatalf("SetSessionMuted(fg, false) while global mute: %v", err)
	}
	st = mgr.State()
	if st.Preferences.GlobalMute || st.Sessions[0].Muted || !st.Sessions[1].Muted {
		t.Fatalf("expected unmuting fg from GlobalMute to lift GlobalMute only for fg, got prefs=%+v sessions=%+v", st.Preferences, st.Sessions)
	}

	// 4. L3 TurnAlertEnabled=false & L4 TurnAlertSound=false suppress chime even under AudioFollow=true
	mgr.SetAudioFollow(true)
	_, _ = store.UpdatePreferences(func(p *account.Preferences) {
		p.TurnAlertEnabled = false
		p.TurnAlertSound = true
	})
	sendTurn("sess_bg")
	if got := playCount.Load(); got != 2 {
		t.Fatalf("L3 TurnAlertEnabled=false must suppress chime, got %d", got)
	}
	_, _ = store.UpdatePreferences(func(p *account.Preferences) {
		p.TurnAlertEnabled = true
		p.TurnAlertSound = false
	})
	sendTurn("sess_bg")
	if got := playCount.Load(); got != 2 {
		t.Fatalf("L4 TurnAlertSound=false must suppress chime, got %d", got)
	}
}

func TestManagerSpeedControlTabCyclingAndHotkeyConflicts(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	// Seed 3 running sessions to verify browser-like wrap-around tab cycling & global/per-session speed isolation
	mgr.mu.Lock()
	mgr.activeSessionID = "sess_1"
	mgr.sessions = []*managedSession{
		{view: SessionView{ID: "sess_1", Stage: "online", Active: true, SpeedMultiplier: 2.0, EffectiveSpeed: 1.0}, speedTarget: 2.0},
		{view: SessionView{ID: "sess_2", Stage: "online", Active: false, SpeedMultiplier: 2.0, EffectiveSpeed: 1.0}, speedTarget: 2.0},
		{view: SessionView{ID: "sess_3", Stage: "online", Active: false, SpeedMultiplier: 2.0, EffectiveSpeed: 1.0}, speedTarget: 2.0},
	}
	mgr.mu.Unlock()

	// 1. Browser tab cycling (+1 next with wrap-around, -1 prev with wrap-around)
	postCycle := func(delta int) {
		r, err := cli.Post(srv.URL()+"/api/sessions/cycle", "application/json",
			bytes.NewBufferString(`{"delta":`+func() string {
				if delta < 0 {
					return "-1"
				}
				return "1"
			}()+`}`))
		if err != nil || r.StatusCode != 200 {
			t.Fatalf("POST /api/sessions/cycle(%d) failed: err=%v status=%v", delta, err, r)
		}
		_ = r.Body.Close()
	}

	postCycle(1) // sess_1 -> sess_2
	if got := mgr.State().ActiveSessionID; got != "sess_2" {
		t.Fatalf("expected sess_2, got %s", got)
	}
	postCycle(1) // sess_2 -> sess_3
	postCycle(1) // sess_3 -> sess_1 (wrap-around!)
	if got := mgr.State().ActiveSessionID; got != "sess_1" {
		t.Fatalf("expected wrap-around to sess_1, got %s", got)
	}
	postCycle(-1) // sess_1 -> sess_3 (reverse wrap-around!)
	if got := mgr.State().ActiveSessionID; got != "sess_3" {
		t.Fatalf("expected reverse wrap-around to sess_3, got %s", got)
	}

	// 2. Speed disclaimer gate: enabling speed before acknowledging notice returns 409 speed_disclaimer_required
	blockedResp, err := cli.Post(srv.URL()+"/api/speed", "application/json",
		bytes.NewBufferString(`{"enabled":true,"multiplier":5.56,"scope":"all"}`))
	if err != nil {
		t.Fatalf("POST /api/speed blocked check failed: %v", err)
	}
	var blockedBody map[string]string
	_ = json.NewDecoder(blockedResp.Body).Decode(&blockedBody)
	_ = blockedResp.Body.Close()
	if blockedResp.StatusCode != http.StatusConflict || blockedBody["code"] != "speed_disclaimer_required" {
		t.Fatalf("expected 409 speed_disclaimer_required before acceptance, got status=%d body=%v", blockedResp.StatusCode, blockedBody)
	}

	// Global speed mode ("all"): accepting disclaimer and enabling 5.56x normalizes to 5.6x and updates all 3 sessions
	spResp, err := cli.Post(srv.URL()+"/api/speed", "application/json",
		bytes.NewBufferString(`{"enabled":true,"multiplier":5.56,"scope":"all","accept_disclaimer":true}`))
	if err != nil || spResp.StatusCode != 200 {
		t.Fatalf("POST /api/speed failed: err=%v status=%v", err, spResp)
	}
	_ = spResp.Body.Close()

	st := mgr.State()
	for _, s := range st.Sessions {
		if !s.SpeedEnabled || s.SpeedMultiplier != 5.6 || s.EffectiveSpeed != 5.6 {
			t.Fatalf("expected global 5.6x on session %s, got %+v", s.ID, s)
		}
	}

	// 3. Per-session independent mode ("active"): changing active sess_3 to 0.25x keeps sess_1 & sess_2 at 5.6x!
	spResp2, err := cli.Post(srv.URL()+"/api/speed", "application/json",
		bytes.NewBufferString(`{"enabled":true,"multiplier":0.25,"scope":"active"}`))
	if err != nil || spResp2.StatusCode != 200 {
		t.Fatalf("POST /api/speed (active scope) failed: err=%v status=%v", err, spResp2)
	}
	_ = spResp2.Body.Close()

	st = mgr.State()
	if st.Sessions[0].EffectiveSpeed != 5.6 || st.Sessions[1].EffectiveSpeed != 5.6 || st.Sessions[2].EffectiveSpeed != 0.25 {
		t.Fatalf("expected independent speeds [5.6, 5.6, 0.25], got [%v, %v, %v]",
			st.Sessions[0].EffectiveSpeed, st.Sessions[1].EffectiveSpeed, st.Sessions[2].EffectiveSpeed)
	}

	// Toggle off on active sess_3 via Alt+S handler -> sess_3 returns to 1.0x while sess_1 & sess_2 stay at 5.6x
	mgr.ToggleSpeedHotkey()
	st = mgr.State()
	if st.Sessions[2].SpeedEnabled || st.Sessions[2].EffectiveSpeed != 1.0 || st.Sessions[0].EffectiveSpeed != 5.6 {
		t.Fatalf("expected toggle off only on active sess_3, got %+v", st.Sessions)
	}

	// 3b. Unified Switch-or-Toggle for preset chips (POST /api/speed toggle_multiplier) and Alt+1..9 hotkeys
	// Set custom ordered presets [3, 8, 0.5] and verify order is preserved (not force-sorted)
	orderResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"speed_presets":[3,8,0.5],"speed_preset_hotkeys":true}`))
	if err != nil || orderResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences speed_presets order failed: err=%v resp=%v", err, orderResp)
	}
	_ = orderResp.Body.Close()

	// Still in "active" scope (active session is sess_3, currently disabled):
	// Alt+1 (slot 0 = 3x) enables 3.0x on sess_3 only
	mgr.ToggleSpeedPresetByIndex(0)
	st = mgr.State()
	if !st.Sessions[2].SpeedEnabled || st.Sessions[2].EffectiveSpeed != 3.0 || st.Sessions[0].EffectiveSpeed != 5.6 {
		t.Fatalf("expected Alt+1 -> 3.0x on active sess_3 only, got %+v", st.Sessions)
	}
	// Alt+2 (slot 1 = 8x) switches immediately from 3.0x -> 8.0x without turning off
	mgr.ToggleSpeedPresetByIndex(1)
	st = mgr.State()
	if !st.Sessions[2].SpeedEnabled || st.Sessions[2].EffectiveSpeed != 8.0 {
		t.Fatalf("expected Alt+2 -> 8.0x switch, got %+v", st.Sessions[2])
	}
	// Repeating Alt+2 on already-active 8.0x turns speed OFF (1.0x) while remembering 8.0x for Alt+S!
	mgr.ToggleSpeedPresetByIndex(1)
	st = mgr.State()
	if st.Sessions[2].SpeedEnabled || st.Sessions[2].EffectiveSpeed != 1.0 || st.Sessions[2].SpeedMultiplier != 8.0 {
		t.Fatalf("expected repeat Alt+2 to turn off speed while preserving target 8.0x, got %+v", st.Sessions[2])
	}
	// Alt+S resumes remembered 8.0x
	mgr.ToggleSpeedHotkey()
	st = mgr.State()
	if !st.Sessions[2].SpeedEnabled || st.Sessions[2].EffectiveSpeed != 8.0 {
		t.Fatalf("expected Alt+S to resume remembered 8.0x, got %+v", st.Sessions[2])
	}
	// Clicking same preset chip via POST /api/speed {toggle_multiplier: 8} also turns speed OFF
	tmResp, err := cli.Post(srv.URL()+"/api/speed", "application/json",
		bytes.NewBufferString(`{"toggle_multiplier":8}`))
	if err != nil || tmResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/speed toggle_multiplier=8 failed: err=%v resp=%v", err, tmResp)
	}
	_ = tmResp.Body.Close()
	st = mgr.State()
	if st.Sessions[2].SpeedEnabled || st.Sessions[2].EffectiveSpeed != 1.0 {
		t.Fatalf("expected toggle_multiplier=8 on active 8x to turn speed off, got %+v", st.Sessions[2])
	}
	// Clicking a different chip (toggle_multiplier=0.5) enables 0.5x
	tmResp2, err := cli.Post(srv.URL()+"/api/speed", "application/json",
		bytes.NewBufferString(`{"toggle_multiplier":0.5}`))
	if err != nil || tmResp2.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/speed toggle_multiplier=0.5 failed: err=%v resp=%v", err, tmResp2)
	}
	_ = tmResp2.Body.Close()
	st = mgr.State()
	if !st.Sessions[2].SpeedEnabled || st.Sessions[2].EffectiveSpeed != 0.5 {
		t.Fatalf("expected toggle_multiplier=0.5 to enable 0.5x, got %+v", st.Sessions[2])
	}

	// 3c. Verify packHotkeyBindings SpeedPresetMask and automatic conflict yielding to explicit hotkeys
	prefsMask := store.Preferences()
	bindingsAll := packHotkeyBindings(prefsMask)
	if bindingsAll.SpeedPresetMask != 0b111 {
		t.Fatalf("expected mask 0b111 for 3 presets, got 0b%b", bindingsAll.SpeedPresetMask)
	}
	prefsMask.HotkeyPrevSession = "Alt+2"
	bindingsYield := packHotkeyBindings(prefsMask)
	if bindingsYield.SpeedPresetMask != 0b101 {
		t.Fatalf("expected Alt+2 explicit binding to yield slot 1 -> mask 0b101, got 0b%b", bindingsYield.SpeedPresetMask)
	}
	prefsMask.SpeedPresetHotkeys = false
	if got := packHotkeyBindings(prefsMask).SpeedPresetMask; got != 0 {
		t.Fatalf("expected mask 0 when SpeedPresetHotkeys=false, got 0b%b", got)
	}
	// Disabling SpeedPresetHotkeys via API prevents ToggleSpeedPresetByIndex from mutating speed
	offHKResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"speed_preset_hotkeys":false}`))
	if err != nil || offHKResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences speed_preset_hotkeys=false failed: err=%v resp=%v", err, offHKResp)
	}
	_ = offHKResp.Body.Close()
	mgr.ToggleSpeedPresetByIndex(0) // would have switched 0.5x -> 3.0x if enabled
	if got := mgr.State().Sessions[2].EffectiveSpeed; got != 0.5 {
		t.Fatalf("expected disabled preset hotkeys to ignore Alt+1, got %v", got)
	}

	// 4. Duplicate hotkey conflict check (e.g. binding speed toggle to Alt+G when guides already uses Alt+G)
	conflictResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"hotkey_toggle_speed":"Alt+G"}`))
	if err != nil {
		t.Fatalf("POST /api/preferences conflict check: %v", err)
	}
	_ = conflictResp.Body.Close()
	if conflictResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 BadRequest on conflicting hotkey Alt+G, got %d", conflictResp.StatusCode)
	}

	verifyEditionSessionHooks(t, srv, mgr)

	// 6. Height-difference guide preferences: valid 3/4/5/6 modes, invalid mode rejection, unified hotkey toggle
	for _, divs := range []int{3, 4, 5, 6} {
		body := `{"height_guides_enabled":true,"height_guides_divisions":` + string(rune('0'+divs)) + `}`
		hResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(body))
		if err != nil || hResp.StatusCode != http.StatusOK {
			t.Fatalf("POST /api/preferences height guides div=%d failed: err=%v resp=%v", divs, err, hResp)
		}
		var hp account.Preferences
		_ = json.NewDecoder(hResp.Body).Decode(&hp)
		_ = hResp.Body.Close()
		if !hp.HeightGuidesEnabled || hp.HeightGuidesDivisions != divs {
			t.Fatalf("expected height_guides_enabled=true div=%d, got %+v", divs, hp)
		}
	}

	badDivResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"height_guides_divisions":7}`))
	if err != nil {
		t.Fatalf("POST /api/preferences invalid height_guides_divisions: %v", err)
	}
	_ = badDivResp.Body.Close()
	if badDivResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 BadRequest for invalid height_guides_divisions=7, got %d", badDivResp.StatusCode)
	}

	// Unified ToggleGuidesHotkey turns active guides off and restores the exact active subset (height-only here)
	mgr.ToggleGuidesHotkey()
	stAfterOff := mgr.State().Preferences
	if stAfterOff.GuidesEnabled || stAfterOff.HeightGuidesEnabled {
		t.Fatalf("expected ToggleGuidesHotkey to turn off all active guides, got %+v", stAfterOff)
	}
	mgr.ToggleGuidesHotkey()
	stAfterOn := mgr.State().Preferences
	if stAfterOn.GuidesEnabled || !stAfterOn.HeightGuidesEnabled {
		t.Fatalf("expected ToggleGuidesHotkey to restore height-only guide, got %+v", stAfterOn)
	}
}

func TestQQGameChannelLifecycle(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(tmpDir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	_, _ = store.UpdatePreferences(func(p *account.Preferences) {
		p.TurnAlertSound = false
	})
	prepareEditionTestStore(store)

	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	// Point OCX path to a dummy existing file so LaunchAccount passes OCX readiness check in unit test.
	dummyOCX := filepath.Join(tmpDir, "Flash64_19_0_0_162.ocx")
	if err := os.WriteFile(dummyOCX, []byte("dummy"), 0o600); err != nil {
		t.Fatalf("write dummy ocx: %v", err)
	}
	mgr.mu.Lock()
	mgr.rtStatus.OCXReady = true
	mgr.rtStatus.OCXPath = dummyOCX
	mgr.mu.Unlock()

	hooks := &countingHooks{}
	mgr.SetHooks(hooks)

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	// 1. GET /api/state exposes all 3 channels (7road_classic + qqgame_classic + 4399_classic)
	stResp, err := cli.Get(srv.URL() + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state: %v", err)
	}
	var st0 AppState
	_ = json.NewDecoder(stResp.Body).Decode(&st0)
	_ = stResp.Body.Close()
	if len(st0.Channels) != 3 || st0.Channels[1].ID != protocol.ChannelQQGameClassic || st0.Channels[2].ID != protocol.Channel4399Classic {
		t.Fatalf("unexpected channels in /api/state: %+v", st0.Channels)
	}
	if len(st0.Channels[2].Servers) < 2 {
		t.Fatalf("expected 4399_classic channel servers populated in /api/state: %+v", st0.Channels[2])
	}

	// 2. Create QQ group & passwordless account + password-prefill account via REST API
	gResp, err := cli.Post(srv.URL()+"/api/groups", "application/json",
		bytes.NewBufferString(`{"name":"腾讯大厅组","channel":"qqgame_classic"}`))
	if err != nil || gResp.StatusCode != 200 {
		t.Fatalf("POST /api/groups (qqgame) failed: err=%v resp=%v", err, gResp)
	}
	var qqGrp account.Group
	_ = json.NewDecoder(gResp.Body).Decode(&qqGrp)
	_ = gResp.Body.Close()
	if qqGrp.Channel != protocol.ChannelQQGameClassic {
		t.Fatalf("expected qqgame_classic group, got %+v", qqGrp)
	}

	qqSecret := "QQPrefillPass!2026"
	a1Resp, err := cli.Post(srv.URL()+"/api/accounts", "application/json",
		bytes.NewBufferString(`{"group_id":"`+qqGrp.ID+`","channel":"qqgame_classic","username":"123456789","password":"","remark":"腾讯扫码号"}`))
	if err != nil || a1Resp.StatusCode != 200 {
		t.Fatalf("POST /api/accounts (qq passwordless) failed: err=%v resp=%v", err, a1Resp)
	}
	var qqAcc1 account.AccountView
	_ = json.NewDecoder(a1Resp.Body).Decode(&qqAcc1)
	_ = a1Resp.Body.Close()
	if qqAcc1.HasPassword || qqAcc1.Channel != protocol.ChannelQQGameClassic {
		t.Fatalf("unexpected passwordless qq account: %+v", qqAcc1)
	}

	a2Resp, err := cli.Post(srv.URL()+"/api/accounts", "application/json",
		bytes.NewBufferString(`{"group_id":"`+qqGrp.ID+`","channel":"qqgame_classic","username":"987654321","password":"`+qqSecret+`","remark":"腾讯预填号"}`))
	if err != nil || a2Resp.StatusCode != 200 {
		t.Fatalf("POST /api/accounts (qq password) failed: err=%v resp=%v", err, a2Resp)
	}
	var qqAcc2 account.AccountView
	_ = json.NewDecoder(a2Resp.Body).Decode(&qqAcc2)
	_ = a2Resp.Body.Close()

	// Ensure password never leaks in /api/state
	rawStResp, _ := cli.Get(srv.URL() + "/api/state")
	rawStBytes, _ := io.ReadAll(rawStResp.Body)
	_ = rawStResp.Body.Close()
	if strings.Contains(string(rawStBytes), qqSecret) {
		t.Fatalf("QQ password leaked in /api/state!")
	}

	// 3. Launch both QQ accounts -> enters browser_login with isolated per-account ProfileDir
	l1Resp, err := cli.Post(srv.URL()+"/api/sessions/launch", "application/json",
		bytes.NewBufferString(`{"account_id":"`+qqAcc1.ID+`","focus":true}`))
	if err != nil || l1Resp.StatusCode != 200 {
		t.Fatalf("launch qqAcc1 failed: err=%v resp=%v", err, l1Resp)
	}
	var s1 SessionView
	_ = json.NewDecoder(l1Resp.Body).Decode(&s1)
	_ = l1Resp.Body.Close()

	l2Resp, err := cli.Post(srv.URL()+"/api/sessions/launch", "application/json",
		bytes.NewBufferString(`{"account_id":"`+qqAcc2.ID+`","focus":true}`))
	if err != nil || l2Resp.StatusCode != 200 {
		t.Fatalf("launch qqAcc2 failed: err=%v resp=%v", err, l2Resp)
	}
	var s2 SessionView
	_ = json.NewDecoder(l2Resp.Body).Decode(&s2)
	_ = l2Resp.Body.Close()

	if s1.Stage != "browser_login" || s2.Stage != "browser_login" {
		t.Fatalf("expected browser_login stage for QQ sessions, got s1=%q s2=%q", s1.Stage, s2.Stage)
	}
	if len(hooks.openedBrowsers) != 2 {
		t.Fatalf("expected 2 OpenChannelBrowser calls, got %d", len(hooks.openedBrowsers))
	}
	if hooks.openedBrowsers[0].ProfileDir == hooks.openedBrowsers[1].ProfileDir {
		t.Fatalf("expected isolated per-account ProfileDirs, got identical %q", hooks.openedBrowsers[0].ProfileDir)
	}
	if hooks.openedBrowsers[0].EntryURL != protocol.QQGameClassicEntryURL || hooks.openedBrowsers[0].Password != "" {
		t.Fatalf("unexpected open request for passwordless QQ: %+v", hooks.openedBrowsers[0])
	}
	if hooks.openedBrowsers[1].Password != qqSecret {
		t.Fatalf("expected decrypted prefill password passed to OpenChannelBrowser for qqAcc2")
	}

	verifyEditionChannelIsolation(t, mgr, "QQ", "req_qq_blocked")

	// 5. ReloadSession in browser_login triggers ReloadChannelBrowser
	if err := mgr.ReloadSession(s1.ID); err != nil {
		t.Fatalf("ReloadSession(browser_login): %v", err)
	}
	if len(hooks.reloadedBrowsers) != 1 || hooks.reloadedBrowsers[0] != s1.ID {
		t.Fatalf("expected ReloadChannelBrowser(%s), got %v", s1.ID, hooks.reloadedBrowsers)
	}

	// 6. ReloadSession when QQ session is online re-enters browser_login and reopens WebView2
	mgr.mu.Lock()
	mgr.sessions[0].view.Stage = "online"
	mgr.mu.Unlock()
	if err := mgr.ReloadSession(s1.ID); err != nil {
		t.Fatalf("ReloadSession(online QQ): %v", err)
	}
	if len(hooks.openedBrowsers) != 3 {
		t.Fatalf("expected QQ online reload to re-open browser login (3rd call), got %d", len(hooks.openedBrowsers))
	}

	// 7. FlashCall fallback explicit attention report sets and clears my_turn cleanly
	findSessionByAccount := func(accID string) SessionView {
		for _, s := range mgr.State().Sessions {
			if s.AccountID == accID {
				return s
			}
		}
		t.Fatalf("session for account %s not found", accID)
		return SessionView{}
	}
	reloadedS1 := findSessionByAccount(qqAcc1.ID)
	if reloadedS1.Stage != "browser_login" {
		t.Fatalf("expected reloaded QQ session in browser_login stage, got %+v", reloadedS1)
	}
	mgr.mu.Lock()
	for _, ms := range mgr.sessions {
		if ms.view.ID == reloadedS1.ID {
			ms.view.Stage = "online"
			ms.view.Active = false
		}
	}
	mgr.mu.Unlock()
	dl := time.Now().Add(10 * time.Second).UnixMilli()
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID:         reloadedS1.ID,
		Stage:             "online",
		AttentionExplicit: true,
		Attention:         "my_turn",
		TurnCountdown:     10,
		TurnDeadlineMs:    dl,
	})
	gotAtt := findSessionByAccount(qqAcc1.ID)
	if gotAtt.Attention != "my_turn" || gotAtt.TurnDeadlineMs != dl {
		t.Fatalf("expected AttentionExplicit my_turn reflected, got %+v", gotAtt)
	}
	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID:         reloadedS1.ID,
		Stage:             "online",
		AttentionExplicit: true,
		Attention:         "",
	})
	if got := findSessionByAccount(qqAcc1.ID).Attention; got != "" {
		t.Fatalf("expected AttentionExplicit clear, got %q", got)
	}

	// 8. Clear-profile & Clear-login endpoints remove isolated profile dir safely
	mgr.mu.Lock()
	for _, ms := range mgr.sessions {
		if ms.view.ID == reloadedS1.ID {
			ms.view.Stage = "browser_login"
		}
	}
	mgr.mu.Unlock()
	profDir1 := ChannelProfileDir(filepath.Dir(store.Path()), qqAcc1.ID)
	if err := os.MkdirAll(profDir1, 0o700); err != nil {
		t.Fatalf("mkdir fake profile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(profDir1, "Cookies"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write fake cookie file: %v", err)
	}
	clrResp, err := cli.Post(srv.URL()+"/api/sessions/"+reloadedS1.ID+"/clear-login", "application/json", nil)
	if err != nil || clrResp.StatusCode != 200 {
		t.Fatalf("POST /api/sessions/{id}/clear-login failed: err=%v resp=%v", err, clrResp)
	}
	_ = clrResp.Body.Close()
	if _, err := os.Stat(profDir1); !os.IsNotExist(err) {
		t.Fatalf("expected profile dir removed by clear-login, stat err=%v", err)
	}
	if len(hooks.syncClosedBrowsers) == 0 || len(hooks.openedBrowsers) != 4 {
		t.Fatalf("expected sync close + reopen browser on clear-login, got syncClosed=%v opened=%d", hooks.syncClosedBrowsers, len(hooks.openedBrowsers))
	}

	// Also verify POST /api/accounts/{id}/clear-profile wipes profile dir cleanly
	profDir2 := ChannelProfileDir(filepath.Dir(store.Path()), qqAcc2.ID)
	if err := os.MkdirAll(profDir2, 0o700); err != nil {
		t.Fatalf("mkdir fake profile 2: %v", err)
	}
	clrAccResp, err := cli.Post(srv.URL()+"/api/accounts/"+qqAcc2.ID+"/clear-profile", "application/json", nil)
	if err != nil || clrAccResp.StatusCode != 200 {
		t.Fatalf("POST /api/accounts/{id}/clear-profile failed: err=%v resp=%v", err, clrAccResp)
	}
	_ = clrAccResp.Body.Close()
	if _, err := os.Stat(profDir2); !os.IsNotExist(err) {
		t.Fatalf("expected profile dir 2 removed by clear-profile, stat err=%v", err)
	}
}

func TestChannelBrowserInitScriptAndCookieHelpers(t *testing.T) {
	// 1. Passwordless script: spoofs Flash 19.0 r0, whitelists xui.ptlogin2.qq.com, embeds NO credentials
	sNoPwd := buildChannelInitScript(protocol.ChannelQQGameClassic, "10001", "")
	for _, want := range []string{
		"Shockwave Flash 19.0 r0",
		"application/x-shockwave-flash",
		"xui.ptlogin2.qq.com",
		"var doPrefill = false;",
		"swfobject",
		"AC_FL_RunContent",
	} {
		if !strings.Contains(sNoPwd, want) {
			t.Fatalf("init script missing %q", want)
		}
	}
	if strings.Contains(sNoPwd, `"10001"`) {
		t.Fatalf("passwordless init script should not embed username for prefill")
	}

	// 2. Password prefill script: embeds credentials for xui.ptlogin2.qq.com only and never auto-clicks login button
	sPwd := buildChannelInitScript(protocol.ChannelQQGameClassic, "10001", "Pass#123")
	if !strings.Contains(sPwd, "var doPrefill = true;") || !strings.Contains(sPwd, "switcher_plogin") {
		t.Fatalf("prefill init script missing expected prefill hooks")
	}
	if strings.Contains(sPwd, "login_button") {
		t.Fatalf("init script must NEVER auto-click login_button")
	}

	// 3. parseBrowserFlashMessage handles direct flash_launch and ignores helper SWFs
	pLaunch, ok := parseBrowserFlashMessage(`{"type":"flash_launch","page_url":"https://app1105673153.qqopenapp.com/Default.aspx?s=1","movie_url":"https://app1105673153.qqopenapp.com/Loading.swf?user=u1&key=k1&config=https://app1105673153.qqopenapp.com/config.xml","flash_vars":"user=u1&key=k1"}`)
	if !ok || pLaunch == nil || !strings.Contains(pLaunch.MovieURL, "Loading.swf") || pLaunch.BaseURL != "https://app1105673153.qqopenapp.com/" {
		t.Fatalf("unexpected parsed flash_launch: ok=%v params=%+v", ok, pLaunch)
	}
	if _, badOK := parseBrowserFlashMessage(`{"type":"flash_launch","movie_url":"https://app1105673153.qqopenapp.com/expressinstall.swf"}`); badOK {
		t.Fatalf("expected expressinstall.swf to be ignored")
	}

	// 4. parseBrowserFlashMessage handles flash_html fallback via ExtractFlashLaunchParams
	htmlMsg, _ := json.Marshal(browserFlashBridgeMsg{
		Type:     "flash_html",
		PageURL:  "https://app1105673153.qqopenapp.com/Default.aspx",
		PageHTML: `<html><body><object><param name="movie" value="Loading.swf?user=u2&key=k2&config=https://app1105673153.qqopenapp.com/config.xml"/><param name="FlashVars" value="user=u2&key=k2"/></object></body></html>`,
	})
	pHTML, ok := parseBrowserFlashMessage(string(htmlMsg))
	if !ok || pHTML == nil || !strings.Contains(pHTML.MovieURL, "https://app1105673153.qqopenapp.com/Loading.swf") {
		t.Fatalf("unexpected parsed flash_html: ok=%v params=%+v", ok, pHTML)
	}

	// 5. buildCookieMapFromEntries preserves HttpOnly CookieManager cookies + fallback headers + parent domain index
	entries := []wv2CookieEntry{
		{Name: "uin", Value: "o10001", Domain: ".qqopenapp.com", Path: "/"},
		{Name: "skey", Value: "@httpOnlyKey", Domain: ".app1105673153.qqopenapp.com", Path: "/"},
		{Name: "other", Value: "ignored", Domain: ".example.com", Path: "/"},
	}
	targets := []string{
		"https://app1105673153.qqopenapp.com/Default.aspx",
		"https://quest.qqopenapp.com/config.xml",
	}
	fb := map[string]string{
		"app1105673153.qqopenapp.com": "extra=1; skey=should_not_override",
	}
	ckMap := buildCookieMapFromEntries(entries, targets, fb)
	gotMain := ckMap["https://app1105673153.qqopenapp.com/"]
	if !strings.Contains(gotMain, "uin=o10001") || !strings.Contains(gotMain, "skey=@httpOnlyKey") || !strings.Contains(gotMain, "extra=1") {
		t.Fatalf("unexpected main origin cookie map entry: %q", gotMain)
	}
	if strings.Contains(gotMain, "ignored") || strings.Contains(gotMain, "should_not_override") {
		t.Fatalf("unexpected leaked or overridden cookie in %q", gotMain)
	}
	if gotParent := ckMap["qqopenapp.com"]; !strings.Contains(gotParent, "uin=o10001") {
		t.Fatalf("expected parent domain cookie bucket for sibling subdomains, got %q", gotParent)
	}

	// 6. 4399 init script whitelist, "加载中..." guard, optional password & never auto-submit
	s4399NoPwd := buildChannelInitScript(protocol.Channel4399Classic, "u4399", "")
	for _, want := range []string{
		"Shockwave Flash 19.0 r0",
		"web.4399.com",
		"ptlogin.4399.com",
		"var doPrefill = false;",
		"var is4399Channel = true;",
		"加载中...",
		"auto_login",
		"game_box",
		"tryBreakout4399MixedGameBox",
	} {
		if !strings.Contains(s4399NoPwd, want) {
			t.Fatalf("4399 passwordless init script missing %q", want)
		}
	}
	if strings.Contains(s4399NoPwd, `"u4399"`) {
		t.Fatalf("4399 passwordless init script must not embed username")
	}

	s4399Pwd := buildChannelInitScript(protocol.Channel4399Classic, "u4399", "Pwd#4399")
	for _, want := range []string{
		"var doPrefill = true;",
		`var prefillChannel = "4399_classic";`,
		"s_user",
		"s_password",
		"s_imgcode",
		"input_tip",
		"加载中...",
	} {
		if !strings.Contains(s4399Pwd, want) {
			t.Fatalf("4399 prefill init script missing %q", want)
		}
	}
	if strings.Contains(s4399Pwd, "submitEl.click") || strings.Contains(s4399Pwd, ".submit()") {
		t.Fatalf("4399 init script must NEVER auto-submit login form")
	}

	// 7. isCandidateLaunchPageURL excludes 4399 login/static pages and accepts game launch pages
	for _, rejectURL := range []string{
		"https://web.4399.com/user/login_game.php?game_src=ddts&server_id=S3",
		"https://ptlogin.4399.com/ptlogin/loginFrame.do?appId=web",
		"https://extlogin.4399.com/qzone/redirectToAuthorize.do",
		"https://web.4399.com/games.php?page=1&totalPage=1&game=ddts&jsoncallback=cb",
		"https://web.4399.com/index.php?_a=jump&url=abc",
		"https://web.4399.com/message/?_c=msg",
		"https://web.4399.com/vip/?a=info",
		"https://record.4399.com/a.php?u=1",
		"https://apps.4399.com/online/heartbeat?uid=1",
		"https://pic.my4399.com/re/cms/web/js/gb_login.js",
		"https://xui.ptlogin2.qq.com/cgi-bin/xlogin",
		"https://minigame.qq.com/plat/social_hall/app_frame/index_v4.html?appid=10985",
	} {
		if isCandidateLaunchPageURL(rejectURL) {
			t.Fatalf("expected isCandidateLaunchPageURL(%q) == false", rejectURL)
		}
	}
	for _, acceptURL := range []string{
		"https://web.4399.com/stat/togame.php?target=ddts&server_id=S3",
		"http://login.ddts.aiykj.com/4399/Auth?username=u1&time=1&flag=abc&cm=1&server=S1",
		"https://s3.ddts.4399.com/Default.aspx?user=u1",
		"https://ddts.4399.com/play.php?sid=S1",
		"https://s1.ddt.7road.net/Default.aspx",
		"https://app1105673153.qqopenapp.com/Default.aspx",
	} {
		if !isCandidateLaunchPageURL(acceptURL) {
			t.Fatalf("expected isCandidateLaunchPageURL(%q) == true", acceptURL)
		}
	}

	// 8. 4399 cookie collection captures .4399.com HttpOnly cookies alongside game domain cookies
	entries4399 := []wv2CookieEntry{
		{Name: "Pauth", Value: "secret4399auth", Domain: ".4399.com", Path: "/"},
		{Name: "Uauth", Value: "uauth_token", Domain: ".4399.com", Path: "/"},
		{Name: "game_sid", Value: "sid123", Domain: "s3.ddts.4399.com", Path: "/"},
		{Name: "unrelated", Value: "skip", Domain: ".other.example", Path: "/"},
	}
	targets4399 := []string{
		"https://s3.ddts.4399.com/Default.aspx",
		"https://s3.ddts.4399.com/config.xml",
		"https://web.4399.com/stat/togame.php?target=ddts&server_id=S3",
		"https://web.4399.com/",
		"http://web.4399.com/",
	}
	ck4399 := buildCookieMapFromEntries(entries4399, targets4399, nil)
	if !strings.Contains(ck4399["https://web.4399.com/"], "Pauth=secret4399auth") || !strings.Contains(ck4399["4399.com"], "Uauth=uauth_token") {
		t.Fatalf("expected .4399.com HttpOnly cookies captured, got %+v", ck4399)
	}
	if !strings.Contains(ck4399["https://s3.ddts.4399.com/"], "game_sid=sid123") || !strings.Contains(ck4399["https://s3.ddts.4399.com/"], "Pauth=secret4399auth") {
		t.Fatalf("expected s3.ddts.4399.com cookies merged with .4399.com, got %+v", ck4399)
	}
	if strings.Contains(ck4399["https://s3.ddts.4399.com/"], "unrelated") {
		t.Fatalf("unexpected unrelated domain cookie leaked into 4399 cookie map")
	}
}

func TestChannel4399ClassicAPIBrowserFlow(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(tmpDir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	dummyOCX := filepath.Join(tmpDir, "Flash64_19_0_0_162.ocx")
	if err := os.WriteFile(dummyOCX, []byte("dummy"), 0o600); err != nil {
		t.Fatalf("write dummy ocx: %v", err)
	}
	mgr.mu.Lock()
	mgr.rtStatus.OCXReady = true
	mgr.rtStatus.OCXPath = dummyOCX
	mgr.mu.Unlock()

	hooks := &countingHooks{}
	mgr.SetHooks(hooks)

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	// Create 4399 S1 and S3 groups and accounts (one QR/SMS passwordless, one password-prefill)
	g1Resp, err := cli.Post(srv.URL()+"/api/groups", "application/json",
		bytes.NewBufferString(`{"name":"4399一二服组","channel":"4399_classic","server_key":"4399_s1"}`))
	if err != nil || g1Resp.StatusCode != 200 {
		t.Fatalf("POST /api/groups (4399 S1) failed: err=%v resp=%v", err, g1Resp)
	}
	var g1 account.Group
	_ = json.NewDecoder(g1Resp.Body).Decode(&g1)
	_ = g1Resp.Body.Close()

	g3Resp, err := cli.Post(srv.URL()+"/api/groups", "application/json",
		bytes.NewBufferString(`{"name":"4399三服组","channel":"4399_classic","server_key":"4399_s3"}`))
	if err != nil || g3Resp.StatusCode != 200 {
		t.Fatalf("POST /api/groups (4399 S3) failed: err=%v resp=%v", err, g3Resp)
	}
	var g3 account.Group
	_ = json.NewDecoder(g3Resp.Body).Decode(&g3)
	_ = g3Resp.Body.Close()

	secret4399 := "4399Pass#Secret77"
	a1Resp, err := cli.Post(srv.URL()+"/api/accounts", "application/json",
		bytes.NewBufferString(`{"group_id":"`+g1.ID+`","channel":"4399_classic","username":"p4399_s1","password":"","remark":"4399一服扫码"}`))
	if err != nil || a1Resp.StatusCode != 200 {
		t.Fatalf("POST /api/accounts (4399 S1) failed: err=%v resp=%v", err, a1Resp)
	}
	var acc1 account.AccountView
	_ = json.NewDecoder(a1Resp.Body).Decode(&acc1)
	_ = a1Resp.Body.Close()

	a3Resp, err := cli.Post(srv.URL()+"/api/accounts", "application/json",
		bytes.NewBufferString(`{"group_id":"`+g3.ID+`","channel":"4399_classic","username":"p4399_s3","password":"`+secret4399+`","remark":"4399三服预填"}`))
	if err != nil || a3Resp.StatusCode != 200 {
		t.Fatalf("POST /api/accounts (4399 S3) failed: err=%v resp=%v", err, a3Resp)
	}
	var acc3 account.AccountView
	_ = json.NewDecoder(a3Resp.Body).Decode(&acc3)
	_ = a3Resp.Body.Close()

	// Password must never leak in /api/state
	rawStResp, _ := cli.Get(srv.URL() + "/api/state")
	rawStBytes, _ := io.ReadAll(rawStResp.Body)
	_ = rawStResp.Body.Close()
	if strings.Contains(string(rawStBytes), secret4399) {
		t.Fatalf("4399 password leaked in /api/state!")
	}

	// Launch both 4399 accounts -> enters browser_login with exact server_id EntryURL and isolated ProfileDirs
	s1, err := mgr.LaunchAccount(acc1.ID, true)
	if err != nil || s1.Stage != "browser_login" || s1.ServerKey != "4399_s1" {
		t.Fatalf("LaunchAccount 4399 S1 failed: err=%v view=%+v", err, s1)
	}
	s3, err := mgr.LaunchAccount(acc3.ID, true)
	if err != nil || s3.Stage != "browser_login" || s3.ServerKey != "4399_s3" {
		t.Fatalf("LaunchAccount 4399 S3 failed: err=%v view=%+v", err, s3)
	}
	if len(hooks.openedBrowsers) != 2 {
		t.Fatalf("expected 2 OpenChannelBrowser calls, got %d", len(hooks.openedBrowsers))
	}
	if hooks.openedBrowsers[0].EntryURL != "https://web.4399.com/stat/togame.php?target=ddts&server_id=S1" || hooks.openedBrowsers[0].Password != "" {
		t.Fatalf("unexpected 4399 S1 open request: %+v", hooks.openedBrowsers[0])
	}
	if hooks.openedBrowsers[1].EntryURL != "https://web.4399.com/stat/togame.php?target=ddts&server_id=S3" || hooks.openedBrowsers[1].Password != secret4399 {
		t.Fatalf("unexpected 4399 S3 open request: %+v", hooks.openedBrowsers[1])
	}
	if hooks.openedBrowsers[0].ProfileDir == hooks.openedBrowsers[1].ProfileDir {
		t.Fatalf("expected isolated per-account ProfileDirs for 4399 multi-boxing")
	}

	verifyEditionChannelIsolation(t, mgr, "4399", "req_4399_blocked")

	// Reload in browser_login reloads the 4399 browser; Reload/Restart when online re-opens WebView2
	if err := mgr.ReloadSession(s3.ID); err != nil {
		t.Fatalf("ReloadSession(4399 browser_login): %v", err)
	}
	if len(hooks.reloadedBrowsers) != 1 || hooks.reloadedBrowsers[0] != s3.ID {
		t.Fatalf("expected ReloadChannelBrowser(%s), got %v", s3.ID, hooks.reloadedBrowsers)
	}
	mgr.mu.Lock()
	for _, ms := range mgr.sessions {
		if ms.view.ID == s3.ID {
			ms.view.Stage = "online"
		}
	}
	mgr.mu.Unlock()
	if err := mgr.ReloadSession(s3.ID); err != nil {
		t.Fatalf("ReloadSession(4399 online): %v", err)
	}
	if len(hooks.openedBrowsers) != 3 || hooks.openedBrowsers[2].EntryURL != "https://web.4399.com/stat/togame.php?target=ddts&server_id=S3" {
		t.Fatalf("expected online ReloadSession to re-open 4399 S3 WebView2, got %+v", hooks.openedBrowsers)
	}

	// RestartSession on 4399 also re-opens WebView2 cleanly
	var activeS3ID string
	for _, sv := range mgr.State().Sessions {
		if sv.AccountID == acc3.ID {
			activeS3ID = sv.ID
		}
	}
	if err := mgr.RestartSession(activeS3ID); err != nil {
		t.Fatalf("RestartSession(4399): %v", err)
	}
	if len(hooks.openedBrowsers) != 4 || hooks.openedBrowsers[3].EntryURL != "https://web.4399.com/stat/togame.php?target=ddts&server_id=S3" {
		t.Fatalf("expected RestartSession to re-open 4399 S3 WebView2, got %+v", hooks.openedBrowsers)
	}
}

func Test7RoadBrowserPrefillInitScript(t *testing.T) {
	// Init script must enable wan.com prefill for 7road_classic without auto-submit.
	initJS := buildChannelInitScript(protocol.Channel7RoadClassic, "wan_tester", "WanSecret#99")
	if !strings.Contains(initJS, "var doPrefill = true;") || !strings.Contains(initJS, "prefillChannel === '7road_classic'") {
		t.Fatalf("expected 7road_classic prefill enabled in init script")
	}
}

func TestSessionOrderingConcurrentLaunchAndGroup(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	hooks := &countingHooks{}
	mgr.SetHooks(hooks)
	mgr.mu.Lock()
	mgr.rtStatus.OCXReady = true
	mgr.rtStatus.OCXPath = "dummy_flash.ocx"
	mgr.mu.Unlock()

	grpA, err := store.CreateGroupWithChannel("A组", protocol.ChannelQQGameClassic, protocol.QQGameClassicServerKey)
	if err != nil {
		t.Fatalf("CreateGroupWithChannel A: %v", err)
	}
	grpB, err := store.CreateGroupWithChannel("B组", protocol.Channel4399Classic, "4399_s1")
	if err != nil {
		t.Fatalf("CreateGroupWithChannel B: %v", err)
	}

	a1, _ := store.CreateAccountWithChannel(grpA.ID, protocol.ChannelQQGameClassic, "", "1001", "", "一号位")
	a2, _ := store.CreateAccountWithChannel(grpA.ID, protocol.ChannelQQGameClassic, "", "1002", "", "二号位")
	a3, _ := store.CreateAccountWithChannel(grpA.ID, protocol.ChannelQQGameClassic, "", "1003", "", "三号位")
	b1, _ := store.CreateAccountWithChannel(grpB.ID, protocol.Channel4399Classic, "4399_s1", "4399_1", "", "四号位")

	// Launch concurrently in reverse order across goroutines to exercise race resistance.
	targets := []string{b1.ID, a3.ID, a2.ID, a1.ID}
	errCh := make(chan error, len(targets))
	for i, accID := range targets {
		go func(id string, focus bool) {
			_, lerr := mgr.LaunchAccount(id, focus)
			errCh <- lerr
		}(accID, i == len(targets)-1)
	}
	for range targets {
		if lerr := <-errCh; lerr != nil {
			t.Fatalf("concurrent LaunchAccount failed: %v", lerr)
		}
	}

	gotIDs := func() []string {
		st := mgr.State()
		out := make([]string, len(st.Sessions))
		for i, s := range st.Sessions {
			out[i] = s.AccountID
		}
		return out
	}
	want := []string{a1.ID, a2.ID, a3.ID, b1.ID}
	got := gotIDs()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("expected Explorer order %v after concurrent launches, got %v", want, got)
	}

	// Reordering accounts in Explorer must immediately sync running sessions when not manually customized.
	if err := store.ReorderGroupAccounts(grpA.ID, []string{a3.ID, a1.ID, a2.ID}); err != nil {
		t.Fatalf("ReorderGroupAccounts: %v", err)
	}
	mgr.SyncSessionsToAccountOrder()
	wantReordered := []string{a3.ID, a1.ID, a2.ID, b1.ID}
	if got = gotIDs(); strings.Join(got, ",") != strings.Join(wantReordered, ",") {
		t.Fatalf("expected synced order %v after Explorer reorder, got %v", wantReordered, got)
	}

	// Reordering groups must also sync running sessions.
	snap := store.Snapshot()
	var gids []string
	for _, g := range snap.Groups {
		if g.ID != grpA.ID && g.ID != grpB.ID {
			gids = append(gids, g.ID)
		}
	}
	gids = append(gids, grpB.ID, grpA.ID)
	if err := store.ReorderGroups(gids); err != nil {
		t.Fatalf("ReorderGroups: %v", err)
	}
	mgr.SyncSessionsToAccountOrder()
	wantGroupSwapped := []string{b1.ID, a3.ID, a1.ID, a2.ID}
	if got = gotIDs(); strings.Join(got, ",") != strings.Join(wantGroupSwapped, ",") {
		t.Fatalf("expected synced order %v after group reorder, got %v", wantGroupSwapped, got)
	}
}

func TestSessionTemporaryDragReorderAndResetAPI(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	hooks := &countingHooks{}
	mgr.SetHooks(hooks)
	mgr.mu.Lock()
	mgr.rtStatus.OCXReady = true
	mgr.rtStatus.OCXPath = "dummy_flash.ocx"
	mgr.mu.Unlock()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	grp, err := store.CreateGroupWithChannel("固定队", protocol.ChannelQQGameClassic, protocol.QQGameClassicServerKey)
	if err != nil {
		t.Fatalf("CreateGroupWithChannel: %v", err)
	}
	a1, _ := store.CreateAccountWithChannel(grp.ID, protocol.ChannelQQGameClassic, "", "2001", "", "1速")
	a2, _ := store.CreateAccountWithChannel(grp.ID, protocol.ChannelQQGameClassic, "", "2002", "", "2速")
	a3, _ := store.CreateAccountWithChannel(grp.ID, protocol.ChannelQQGameClassic, "", "2003", "", "3速")
	a4, _ := store.CreateAccountWithChannel(grp.ID, protocol.ChannelQQGameClassic, "", "2004", "", "4速")

	if n, err := mgr.LaunchGroup(grp.ID); err != nil || n != 4 {
		t.Fatalf("LaunchGroup: n=%d err=%v", n, err)
	}
	st := mgr.State()
	if st.SessionOrderCustomized {
		t.Fatalf("expected SessionOrderCustomized=false initially")
	}

	// Temporarily drag-reorder sessions: [a3, a1, a4, a2]
	sessByAcc := make(map[string]string)
	for _, s := range st.Sessions {
		sessByAcc[s.AccountID] = s.ID
	}
	reorderedSessIDs := []string{sessByAcc[a3.ID], sessByAcc[a1.ID], sessByAcc[a4.ID], sessByAcc[a2.ID]}
	body, _ := json.Marshal(map[string][]string{"ids": reorderedSessIDs})
	resp, err := cli.Post(srv.URL()+"/api/sessions/reorder", "application/json", bytes.NewReader(body))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("POST /api/sessions/reorder failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()

	st = mgr.State()
	if !st.SessionOrderCustomized {
		t.Fatalf("expected SessionOrderCustomized=true after drag reorder")
	}
	gotAcc := []string{st.Sessions[0].AccountID, st.Sessions[1].AccountID, st.Sessions[2].AccountID, st.Sessions[3].AccountID}
	wantCustom := []string{a3.ID, a1.ID, a4.ID, a2.ID}
	if strings.Join(gotAcc, ",") != strings.Join(wantCustom, ",") {
		t.Fatalf("expected customized order %v, got %v", wantCustom, gotAcc)
	}

	// Explorer account order must remain untouched.
	snap := store.Snapshot()
	var grpAccs []string
	for _, a := range snap.Accounts {
		if a.GroupID == grp.ID {
			grpAccs = append(grpAccs, a.ID)
		}
	}
	wantExplorer := []string{a1.ID, a2.ID, a3.ID, a4.ID}
	if strings.Join(grpAccs, ",") != strings.Join(wantExplorer, ",") {
		t.Fatalf("expected Explorer order %v preserved, got %v", wantExplorer, grpAccs)
	}

	// Reloading/re-launching a customized account preserves its temporary slot.
	if err := mgr.ReloadSession(sessByAcc[a1.ID]); err != nil {
		t.Fatalf("ReloadSession(a1): %v", err)
	}
	// ReloadSession while in browser_login reloads in place; test Close+Launch explicitly too:
	if err := mgr.CloseSession(sessByAcc[a1.ID]); err != nil {
		t.Fatalf("CloseSession(a1): %v", err)
	}
	if _, err := mgr.LaunchAccount(a1.ID, true); err != nil {
		t.Fatalf("LaunchAccount(a1): %v", err)
	}
	st = mgr.State()
	gotAcc = []string{st.Sessions[0].AccountID, st.Sessions[1].AccountID, st.Sessions[2].AccountID, st.Sessions[3].AccountID}
	if strings.Join(gotAcc, ",") != strings.Join(wantCustom, ",") {
		t.Fatalf("expected relaunched account to keep manual slot %v, got %v", wantCustom, gotAcc)
	}

	// Reset via HTTP snaps back to Explorer order and clears SessionOrderCustomized.
	rResp, err := cli.Post(srv.URL()+"/api/sessions/reset-order", "application/json", nil)
	if err != nil || rResp.StatusCode != 200 {
		t.Fatalf("POST /api/sessions/reset-order failed: err=%v resp=%v", err, rResp)
	}
	_ = rResp.Body.Close()

	st = mgr.State()
	if st.SessionOrderCustomized {
		t.Fatalf("expected SessionOrderCustomized=false after reset")
	}
	gotAcc = []string{st.Sessions[0].AccountID, st.Sessions[1].AccountID, st.Sessions[2].AccountID, st.Sessions[3].AccountID}
	if strings.Join(gotAcc, ",") != strings.Join(wantExplorer, ",") {
		t.Fatalf("expected reset order %v, got %v", wantExplorer, gotAcc)
	}

	// Re-customize then close all sessions: SessionOrderCustomized must auto-reset when empty.
	reorderedSessIDs = []string{st.Sessions[2].ID, st.Sessions[0].ID, st.Sessions[1].ID, st.Sessions[3].ID}
	if err := mgr.ReorderSessions(reorderedSessIDs); err != nil {
		t.Fatalf("ReorderSessions: %v", err)
	}
	for _, s := range mgr.State().Sessions {
		if err := mgr.CloseSession(s.ID); err != nil {
			t.Fatalf("CloseSession(%s): %v", s.ID, err)
		}
	}
	if mgr.State().SessionOrderCustomized {
		t.Fatalf("expected SessionOrderCustomized=false when all sessions are closed")
	}
}

func TestDiagnosticsSanitizationAndEndpoint(t *testing.T) {
	// 1. Verify path & credential sanitization
	raw := "failed loading C:\\Users\\SecretUser\\AppData\\Local\\test?pwd=MySecretPwd&key=tok123&ticket=abc\nnext line"
	clean := sanitizeDiagText(raw)
	if strings.Contains(clean, "SecretUser") || strings.Contains(clean, "MySecretPwd") || strings.Contains(clean, "tok123") || strings.Contains(clean, "abc") {
		t.Fatalf("sanitizeDiagText leaked sensitive info: %q", clean)
	}
	if !strings.Contains(clean, "%UserProfile%") || !strings.Contains(clean, "pwd=***") || !strings.Contains(clean, "key=***") {
		t.Fatalf("expected sanitized placeholders, got %q", clean)
	}

	// 2. Verify bounded ring buffer keeps only latest entries
	ring := newDiagRingBuffer(3)
	for i := 1; i <= 5; i++ {
		ring.Record(fmt.Sprintf("event-%d", i))
	}
	snapLogs := ring.Snapshot()
	if len(snapLogs) != 3 || !strings.HasSuffix(snapLogs[0], "event-3") || !strings.HasSuffix(snapLogs[2], "event-5") {
		t.Fatalf("unexpected ring buffer snapshot: %+v", snapLogs)
	}

	// 3. Verify GET /api/diagnostics endpoint and absence of account secrets
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	grp, _ := store.CreateGroupWithChannel("测试区", protocol.Channel7RoadClassic, "classic_4")
	acc, _ := store.CreateAccount(grp.ID, "private_user_999", "TopSecretPwd!88", "私密大号备注")
	mgr.mu.Lock()
	mgr.sessions = append(mgr.sessions, &managedSession{
		view: SessionView{
			ID:        "sess_diag_1",
			AccountID: acc.ID,
			Channel:   protocol.Channel7RoadClassic,
			Username:  acc.Username,
			Remark:    acc.Remark,
			RoleNick:  "角色隐私昵称",
			ServerKey: "classic_4",
			Stage:     "error",
			Error:     "连接失败 C:\\Users\\Alice\\test.ocx?token=xyz999",
		},
	})
	mgr.mu.Unlock()
	recordDiagEvent("[test] worker error for %s?pwd=hidden", "C:\\Users\\Alice\\app.log")

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	resp, err := cli.Get(srv.URL() + "/api/diagnostics")
	if err != nil {
		t.Fatalf("GET /api/diagnostics: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
	}
	var payload struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	for _, forbidden := range []string{"private_user_999", "TopSecretPwd!88", "私密大号备注", "角色隐私昵称", "Alice", "xyz999", "hidden"} {
		if strings.Contains(payload.Text, forbidden) {
			t.Fatalf("diagnostics leaked forbidden string %q in:\n%s", forbidden, payload.Text)
		}
	}
	for _, expected := range []string{"[DDT Hub 诊断信息]", "WebView2", "Flash OCX", "7road_classic/classic_4", "stage=error"} {
		if !strings.Contains(payload.Text, expected) {
			t.Fatalf("diagnostics missing expected section %q in:\n%s", expected, payload.Text)
		}
	}

	// 4. Verify full error log report & POST /api/diagnostics/export endpoint
	logDataDir := filepath.Dir(store.Path())
	diaglog.ConfigureLogDir(logDataDir)
	defer diaglog.ConfigureLogDir("")
	diaglog.RecordWorkerLine("sess_diag_1", "classic_4", 9999, "[worker] LoadLibraryW ok pwd=secret_worker_pwd")
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	capture := startWorkerOutputCapture("sess_diag_1", "classic_4", 9999, outR)
	const focusLine = "[focus] at=12:00:01.234 host=ABC +0ms:blur fg=DEF/42 focus=0"
	fmt.Fprintln(outW, focusLine)
	outW.Close()
	capture.Wait(time.Second)
	if got := capture.LastSummary(); got != "" {
		t.Fatalf("focus events leaked into worker exit summary: %s", got)
	}
	diaglog.AppendCrashEntry(logDataDir, "worker", "panic: test crash", "C:\\Users\\Alice\\crash.go:42 token=secret_tok")

	outPath := filepath.Join(t.TempDir(), "exported-log.txt")
	hooks := &countingHooks{saveLogPath: outPath}
	mgr.SetHooks(hooks)

	expResp, err := cli.Post(srv.URL()+"/api/diagnostics/export", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/diagnostics/export: %v", err)
	}
	defer expResp.Body.Close()
	if expResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 OK from export, got %d", expResp.StatusCode)
	}
	var expPayload struct {
		Cancelled bool   `json:"cancelled"`
		Path      string `json:"path"`
		Size      int    `json:"size"`
	}
	if err := json.NewDecoder(expResp.Body).Decode(&expPayload); err != nil {
		t.Fatalf("decode export response: %v", err)
	}
	if expPayload.Cancelled || expPayload.Path != outPath || expPayload.Size == 0 {
		t.Fatalf("unexpected export payload: %+v", expPayload)
	}
	rawExported, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read exported log: %v", err)
	}
	exported := string(rawExported)
	for _, forbidden := range []string{"private_user_999", "TopSecretPwd!88", "secret_worker_pwd", "secret_tok", "Alice"} {
		if strings.Contains(exported, forbidden) {
			t.Fatalf("exported log leaked %q", forbidden)
		}
	}
	for _, expected := range []string{"worker.log", "crash.log", "LoadLibraryW ok", focusLine, "panic: test crash", "EventID 1000/1001"} {
		if !strings.Contains(exported, expected) {
			t.Fatalf("exported log missing %q:\n%s", expected, exported)
		}
	}
}

func TestSessionSwitchAndOnlineTransitionFocusHooks(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	hooks := &countingHooks{}
	mgr.SetHooks(hooks)

	pid := os.Getpid()
	fc1, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHub_FocusTest_%d_1", pid))
	if err != nil {
		t.Fatalf("CreateFrameChannel 1: %v", err)
	}
	defer fc1.Close()
	fc2, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHub_FocusTest_%d_2", pid))
	if err != nil {
		t.Fatalf("CreateFrameChannel 2: %v", err)
	}
	defer fc2.Close()

	fc1.SetActive(true)
	fc2.SetActive(false)

	mgr.mu.Lock()
	mgr.activeSessionID = "sess_1"
	mgr.sessions = []*managedSession{
		{
			view: SessionView{ID: "sess_1", AccountID: "acc_1", Username: "u1", ServerKey: "classic_4", Stage: "online", Active: true},
			shm:  fc1,
		},
		{
			view: SessionView{ID: "sess_2", AccountID: "acc_2", Username: "u2", ServerKey: "classic_4", Stage: "loading", Active: false},
			shm:  fc2,
		},
	}
	mgr.mu.Unlock()

	// 1. Background session transitioning loading -> online must NOT request stage focus steal!
	mgr.HandleWorkerReport(worker.WorkerReport{SessionID: "sess_2", AccountID: "acc_2", Stage: "online"})
	if hooks.focusStageCount != 0 {
		t.Fatalf("background session becoming online must NOT request stage focus; got focusStageCount=%d", hooks.focusStageCount)
	}
	if !fc1.IsActive() || fc2.IsActive() {
		t.Fatalf("expected strictly only sess_1 active in shm; got fc1=%v fc2=%v", fc1.IsActive(), fc2.IsActive())
	}

	// 2. Explicit switch via ActivateSession (list click) -> strictly sess_2 active, FocusSeq bumped, focusStage=true
	seq1Before := fc1.FocusSeq()
	seq2Before := fc2.FocusSeq()
	if err := mgr.ActivateSession("sess_2"); err != nil {
		t.Fatalf("ActivateSession(sess_2): %v", err)
	}
	if fc1.IsActive() || !fc2.IsActive() {
		t.Fatalf("expected strictly only sess_2 active after switch; got fc1=%v fc2=%v", fc1.IsActive(), fc2.IsActive())
	}
	if fc2.FocusSeq() != seq2Before+1 || fc1.FocusSeq() != seq1Before {
		t.Fatalf("expected only target session FocusSeq to increment; fc1=%d->%d fc2=%d->%d",
			seq1Before, fc1.FocusSeq(), seq2Before, fc2.FocusSeq())
	}
	if hooks.focusStageCount != 1 {
		t.Fatalf("expected focusStageCount=1 after ActivateSession, got %d", hooks.focusStageCount)
	}

	// 3. Cycle button / Ctrl+Tab switch via ActivateRelativeSession(+1) -> wraps back to sess_1 with focusStage=true
	mgr.ActivateRelativeSession(1)
	if !fc1.IsActive() || fc2.IsActive() {
		t.Fatalf("expected strictly only sess_1 active after cycle; got fc1=%v fc2=%v", fc1.IsActive(), fc2.IsActive())
	}
	if fc1.FocusSeq() != seq1Before+1 {
		t.Fatalf("expected fc1 FocusSeq incremented on cycle; got %d", fc1.FocusSeq())
	}
	if hooks.focusStageCount != 2 {
		t.Fatalf("expected focusStageCount=2 after cycle, got %d", hooks.focusStageCount)
	}

	// 4. Ctrl+2 shortcut switch via ActivateSessionByIndex(2) while sess_2 is loading -> then online transition re-focuses!
	mgr.mu.Lock()
	mgr.sessions[1].view.Stage = "loading"
	mgr.mu.Unlock()
	mgr.ActivateSessionByIndex(2)
	if hooks.focusStageCount != 3 || !fc2.IsActive() || fc1.IsActive() {
		t.Fatalf("expected ActivateSessionByIndex(2) to activate sess_2 exclusively")
	}
	mgr.HandleWorkerReport(worker.WorkerReport{SessionID: "sess_2", AccountID: "acc_2", Stage: "online"})
	if hooks.focusStageCount != 4 {
		t.Fatalf("expected active session transitioning loading -> online to trigger stage focus handoff; got %d", hooks.focusStageCount)
	}
}

func TestBackgroundSyncModePreferencesAndSHMHotSwitch(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	uiFS, err := web.DistFS()
	if err != nil {
		t.Fatalf("DistFS: %v", err)
	}
	srv, err := StartServer(mgr, uiFS)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	// Background sync defaults to "smart" (room/battle sync) alongside speed_battle_sync=true.
	if !store.Preferences().SpeedBattleSync {
		t.Fatal("manual speedup guard should default on")
	}
	if got := store.Preferences().BackgroundSyncMode; got != "smart" {
		t.Fatalf("expected default background_sync_mode='smart', got %q", got)
	}

	fc, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHubTestBgSync_%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("CreateFrameChannel: %v", err)
	}
	defer fc.Close()

	mgr.mu.Lock()
	mgr.sessions = []*managedSession{{
		view: SessionView{ID: "sess_bg_1", AccountID: "acc_bg_1", Stage: "online"},
		shm:  fc,
	}}
	mgr.mu.Unlock()

	for _, tc := range []struct {
		mode string
		code int32
	}{
		{"smart", worker.BackgroundSyncSmart},
		{"always", worker.BackgroundSyncAlways},
		{"off", worker.BackgroundSyncOff},
	} {
		resp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
			bytes.NewBufferString(`{"background_sync_mode":"`+tc.mode+`"}`))
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("POST /api/preferences (%s) failed: err=%v resp=%v", tc.mode, err, resp)
		}
		var pref account.Preferences
		_ = json.NewDecoder(resp.Body).Decode(&pref)
		_ = resp.Body.Close()
		if pref.BackgroundSyncMode != tc.mode {
			t.Fatalf("expected persisted mode=%q, got %q", tc.mode, pref.BackgroundSyncMode)
		}
		if fc.BackgroundSyncMode() != tc.code {
			t.Fatalf("expected live SHM code=%d for mode=%q, got %d", tc.code, tc.mode, fc.BackgroundSyncMode())
		}
	}

	badResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"background_sync_mode":"invalid_tier"}`))
	if err != nil {
		t.Fatalf("POST invalid background_sync_mode: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid background_sync_mode, got %d", badResp.StatusCode)
	}

	for _, tc := range []struct {
		body string
		mode string
		want bool
	}{
		{`{"speed_battle_sync":false}`, "off", false},
		{`{"background_sync_mode":"smart"}`, "smart", false},
		{`{"speed_battle_sync":true}`, "smart", true},
		{`{"background_sync_mode":"always","speed_battle_sync":false}`, "always", false},
		{`{"background_sync_mode":"off","speed_battle_sync":true}`, "off", true},
	} {
		resp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		var got account.Preferences
		err = json.NewDecoder(resp.Body).Decode(&got)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || got.BackgroundSyncMode != tc.mode || got.SpeedBattleSync != tc.want {
			t.Fatalf("patch %s: status=%d err=%v mode=%s guard=%t", tc.body, resp.StatusCode, err, got.BackgroundSyncMode, got.SpeedBattleSync)
		}
		if fc.SpeedBattleSync() != tc.want || fc.BackgroundSyncMode() != worker.BackgroundSyncCode(tc.mode) {
			t.Fatalf("patch %s not applied to running worker", tc.body)
		}
	}
}

func TestLoadingAccelModePreferencesAPI(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	uiFS, err := web.DistFS()
	if err != nil {
		t.Fatalf("DistFS: %v", err)
	}
	srv, err := StartServer(mgr, uiFS)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	if got := store.Preferences().LoadingAccelMode; got != "fast" {
		t.Fatalf("expected default loading_accel_mode='fast', got %q", got)
	}

	for _, mode := range []string{"standard", "turbo", "fast"} {
		resp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
			bytes.NewBufferString(`{"loading_accel_mode":"`+mode+`"}`))
		if err != nil {
			t.Fatalf("POST loading_accel_mode=%s: %v", mode, err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 for loading_accel_mode=%s, got %d", mode, resp.StatusCode)
		}
		var pref account.Preferences
		_ = json.NewDecoder(resp.Body).Decode(&pref)
		_ = resp.Body.Close()
		if pref.LoadingAccelMode != mode {
			t.Fatalf("expected persisted loading_accel_mode=%q, got %q", mode, pref.LoadingAccelMode)
		}
	}

	badResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"loading_accel_mode":"warp_speed"}`))
	if err != nil {
		t.Fatalf("POST invalid loading_accel_mode: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid loading_accel_mode, got %d", badResp.StatusCode)
	}
}

func TestPerfTelemetryPreferencesAndSHMHotSwitch(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	uiFS, err := web.DistFS()
	if err != nil {
		t.Fatalf("DistFS: %v", err)
	}
	srv, err := StartServer(mgr, uiFS)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	if store.Preferences().PerfTelemetryEnabled {
		t.Fatalf("expected perf_telemetry_enabled default false")
	}

	fc, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHub_TestPerfTelemetry_%d", os.Getpid()))
	if err != nil {
		t.Fatalf("CreateFrameChannel: %v", err)
	}
	defer fc.Close()

	mgr.mu.Lock()
	mgr.sessions = append(mgr.sessions, &managedSession{
		view: SessionView{ID: "sess_perf_toggle_1", Stage: "online"},
		shm:  fc,
	})
	mgr.mu.Unlock()

	if fc.PerfTelemetry() {
		t.Fatalf("expected SHM perf telemetry default false")
	}

	r1, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"perf_telemetry_enabled":true}`))
	if err != nil {
		t.Fatalf("POST /api/preferences perf_telemetry_enabled=true: %v", err)
	}
	var p1 account.Preferences
	_ = json.NewDecoder(r1.Body).Decode(&p1)
	_ = r1.Body.Close()
	if r1.StatusCode != http.StatusOK || !p1.PerfTelemetryEnabled || !fc.PerfTelemetry() {
		t.Fatalf("expected opt-in perf telemetry hot-enable, status=%d pref=%v shm=%v", r1.StatusCode, p1.PerfTelemetryEnabled, fc.PerfTelemetry())
	}

	r2, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"perf_telemetry_enabled":false}`))
	if err != nil {
		t.Fatalf("POST /api/preferences perf_telemetry_enabled=false: %v", err)
	}
	var p2 account.Preferences
	_ = json.NewDecoder(r2.Body).Decode(&p2)
	_ = r2.Body.Close()
	if r2.StatusCode != http.StatusOK || p2.PerfTelemetryEnabled || fc.PerfTelemetry() {
		t.Fatalf("expected perf telemetry hot-disable, status=%d pref=%v shm=%v", r2.StatusCode, p2.PerfTelemetryEnabled, fc.PerfTelemetry())
	}
}

func TestWorkerPerfTelemetryEndpointAndDiagnostics(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	uiFS, err := web.DistFS()
	if err != nil {
		t.Fatalf("DistFS: %v", err)
	}
	srv, err := StartServer(mgr, uiFS)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	mgr.mu.Lock()
	mgr.activeSessionID = "sess_perf_1"
	mgr.sessions = append(mgr.sessions,
		&managedSession{view: SessionView{ID: "sess_perf_1", Channel: "7road_classic", ServerKey: "classic_1_3", Stage: "online", Active: true}},
		&managedSession{view: SessionView{ID: "sess_perf_2", Channel: "7road_classic", ServerKey: "classic_1_3", Stage: "online"}},
	)
	mgr.mu.Unlock()

	// Unauthenticated POST to /internal/worker/perf must be rejected.
	unauth, err := http.Post(srv.URL()+"/internal/worker/perf", "application/json", bytes.NewBufferString(`{"session_id":"sess_perf_1"}`))
	if err != nil {
		t.Fatalf("unauth POST /internal/worker/perf: %v", err)
	}
	_ = unauth.Body.Close()
	if unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauth.StatusCode)
	}

	postPerf := func(snap worker.WorkerPerfSnapshot) {
		raw, _ := json.Marshal(snap)
		req, _ := http.NewRequest(http.MethodPost, srv.URL()+"/internal/worker/perf", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-DDTHub-Token", mgr.AuthToken())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST /internal/worker/perf: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("expected 204 from /internal/worker/perf, got %d", resp.StatusCode)
		}
	}

	// While default OFF, incoming samples are ignored and diagnostics stay clean.
	postPerf(worker.WorkerPerfSnapshot{
		SessionID: "sess_perf_1", PID: 1001, CPUPct: 1.5, WorkingSetMB: 260, PrivateMB: 230,
	})
	if diagOff := mgr.BuildDiagnosticsText(); strings.Contains(diagOff, "性能采集快照") {
		t.Fatalf("expected diagnostics text to omit perf snapshot when telemetry is disabled, got:\n%s", diagOff)
	}

	// Opt in and verify samples aggregate in /api/perf and BuildDiagnosticsText().
	if _, err := mgr.SetPerfTelemetryEnabled(true); err != nil {
		t.Fatalf("SetPerfTelemetryEnabled(true): %v", err)
	}
	postPerf(worker.WorkerPerfSnapshot{
		SessionID: "sess_perf_1", PID: 1001, Foreground: true, PresentMode: "fg", Visible: true,
		StageW: 2500, StageH: 1500, Quality: "High", SpeedUI: 10,
		CPUPct: 1.5, WorkingSetMB: 260, PrivateMB: 230, SwtPerS: 240.0, PaintPerS: 29.8,
	})
	postPerf(worker.WorkerPerfSnapshot{
		SessionID: "sess_perf_2", PID: 1002, Foreground: false, PresentMode: "hidden", Compacted: true, PaintHidden: true, BgSync: true,
		StageW: 80, StageH: 48, Quality: "Low", SpeedUI: 10,
		CPUPct: 0.7, WorkingSetMB: 210, PrivateMB: 190, SwtPerS: 220.0, PaintPerS: 0,
	})

	resp, err := cli.Get(srv.URL() + "/api/perf")
	if err != nil {
		t.Fatalf("GET /api/perf: %v", err)
	}
	var ov PerfOverview
	_ = json.NewDecoder(resp.Body).Decode(&ov)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !ov.Enabled || len(ov.Sessions) != 2 {
		t.Fatalf("unexpected /api/perf response status=%d enabled=%v sessions=%d", resp.StatusCode, ov.Enabled, len(ov.Sessions))
	}
	if ov.TotalWorkerCPUPct != 2.2 || ov.TotalWorkerWSMB != 470.0 {
		t.Fatalf("unexpected aggregate perf totals: cpu=%.2f ws=%.1f", ov.TotalWorkerCPUPct, ov.TotalWorkerWSMB)
	}

	diagText := mgr.BuildDiagnosticsText()
	if !strings.Contains(diagText, "性能采集快照(实时") || !strings.Contains(diagText, "pid=1001") || !strings.Contains(diagText, "pid=1002") {
		t.Fatalf("expected diagnostics text to include live perf snapshot for both workers, got:\n%s", diagText)
	}

	// Turning OFF immediately clears cached snapshots.
	if _, err := mgr.SetPerfTelemetryEnabled(false); err != nil {
		t.Fatalf("SetPerfTelemetryEnabled(false): %v", err)
	}
	if diagCleared := mgr.BuildDiagnosticsText(); strings.Contains(diagCleared, "性能采集快照") {
		t.Fatalf("expected diagnostics text to clear perf snapshot after disabling telemetry, got:\n%s", diagCleared)
	}
}

func TestBackgroundCapturePreferencesAndSHMHotSwitch(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	uiFS, err := web.DistFS()
	if err != nil {
		t.Fatalf("DistFS: %v", err)
	}
	srv, err := StartServer(mgr, uiFS)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	if got := store.Preferences().BackgroundCapture; got {
		t.Fatalf("expected default background_capture=false, got true")
	}

	fc1, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHubTestBgCap1_%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("CreateFrameChannel 1: %v", err)
	}
	defer fc1.Close()
	fc2, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHubTestBgCap2_%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("CreateFrameChannel 2: %v", err)
	}
	defer fc2.Close()

	mgr.mu.Lock()
	mgr.activeSessionID = "sess_bgcap_1"
	mgr.sessions = []*managedSession{
		{view: SessionView{ID: "sess_bgcap_1", AccountID: "acc_bgcap_1", Stage: "online", Active: true}, shm: fc1},
		{view: SessionView{ID: "sess_bgcap_2", AccountID: "acc_bgcap_2", Stage: "online", Active: false}, shm: fc2},
	}
	mgr.mu.Unlock()

	for _, want := range []bool{true, false, true} {
		body := `{"background_capture":false}`
		if want {
			body = `{"background_capture":true}`
		}
		resp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(body))
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /api/preferences (background_capture=%v) failed: err=%v resp=%v", want, err, resp)
		}
		var pref account.Preferences
		_ = json.NewDecoder(resp.Body).Decode(&pref)
		_ = resp.Body.Close()
		if pref.BackgroundCapture != want {
			t.Fatalf("expected persisted background_capture=%v, got %v", want, pref.BackgroundCapture)
		}
		if fc1.BackgroundCapture() != want || fc2.BackgroundCapture() != want {
			t.Fatalf("expected live SHM background_capture=%v on all workers, got fc1=%v fc2=%v",
				want, fc1.BackgroundCapture(), fc2.BackgroundCapture())
		}
	}
}

func TestLiveCaptureAPIAndSelectiveBackgroundKeepAlive(t *testing.T) {
	if !ProbeWGCCapabilities().Supported {
		t.Skip("WGC not supported on this host")
	}

	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	hooks := &countingHooks{}
	mgr.SetHooks(hooks)

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	if p := store.Preferences(); p.LiveCaptureEnabled || p.LiveCaptureBackdrop || p.LiveCaptureCompat || !p.LiveCaptureCursor || p.LiveCaptureResolution != "1000x600" {
		t.Fatalf("unexpected live_capture defaults: enabled=%v backdrop=%v compat=%v cursor=%v res=%q",
			p.LiveCaptureEnabled, p.LiveCaptureBackdrop, p.LiveCaptureCompat, p.LiveCaptureCursor, p.LiveCaptureResolution)
	}

	fc1, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHubTestLive1_%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("CreateFrameChannel 1: %v", err)
	}
	defer fc1.Close()
	fc2, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHubTestLive2_%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("CreateFrameChannel 2: %v", err)
	}
	defer fc2.Close()

	mgr.mu.Lock()
	mgr.activeSessionID = "sess_live_1"
	mgr.sessions = []*managedSession{
		{view: SessionView{ID: "sess_live_1", AccountID: "acc_live_1", Username: "main_acc", Remark: "大号", Stage: "online", Active: true}, shm: fc1},
		{view: SessionView{ID: "sess_live_2", AccountID: "acc_live_2", Username: "alt_acc", Remark: "小号", Stage: "online", Active: false}, shm: fc2},
	}
	mgr.mu.Unlock()

	// 1. Locking a session automatically enables live_capture_enabled, creates the shared-memory canvas channel,
	//    sets CursorEnabled=1 while locked session is active, and keeps ONLY locked sess_live_1 capturable.
	lockResp, err := cli.Post(srv.URL()+"/api/live-capture/lock", "application/json", bytes.NewBufferString(`{"session_id":"sess_live_1"}`))
	if err != nil || lockResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/live-capture/lock failed: err=%v resp=%v", err, lockResp)
	}
	var lockRes struct {
		OK          bool              `json:"ok"`
		LiveCapture LiveCaptureStatus `json:"live_capture"`
	}
	_ = json.NewDecoder(lockResp.Body).Decode(&lockRes)
	_ = lockResp.Body.Close()
	if !lockRes.OK || lockRes.LiveCapture.LockedSessionID != "sess_live_1" || !lockRes.LiveCapture.CursorActive || lockRes.LiveCapture.CanvasWidth != 1000 {
		t.Fatalf("unexpected lock result: %+v", lockRes)
	}
	if !store.Preferences().LiveCaptureEnabled {
		t.Fatalf("expected locking a session to auto-enable live_capture_enabled")
	}
	if !fc1.BackgroundCapture() || fc2.BackgroundCapture() {
		t.Fatalf("expected selective background keep-alive only on locked sess_live_1, got fc1=%v fc2=%v",
			fc1.BackgroundCapture(), fc2.BackgroundCapture())
	}
	if ch := mgr.liveCanvas.Channel(); ch == nil || atomic.LoadInt32(&ch.hdr.CursorEnabled) != 1 {
		t.Fatalf("expected shared memory canvas active with CursorEnabled=1")
	}

	// 2. Switching active session to sess_live_2 keeps sess_live_1 locked AND flips CursorEnabled=0 so alt mouse never bleeds!
	if err := mgr.ActivateSession("sess_live_2"); err != nil {
		t.Fatalf("ActivateSession: %v", err)
	}
	tgt := mgr.resolveLiveMirrorTarget()
	if !tgt.Enabled || tgt.SessionID != "sess_live_1" || tgt.Label != "大号" {
		t.Fatalf("expected locked mirror target sess_live_1 (大号), got %+v", tgt)
	}
	if ch := mgr.liveCanvas.Channel(); ch == nil || atomic.LoadInt32(&ch.hdr.CursorEnabled) != 0 {
		t.Fatalf("expected CursorEnabled=0 while locked sess_live_1 is in background")
	}
	if mgr.LiveCaptureState().CursorActive {
		t.Fatalf("expected LiveCaptureState.CursorActive=false while locked session is in background")
	}

	// 3. Changing fixed resolution preset updates shared memory CanvasW/CanvasH cleanly without resizing mainHWND.
	resResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"live_capture_resolution":"1250x750"}`))
	if err != nil || resResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences (live_capture_resolution) failed: err=%v resp=%v", err, resResp)
	}
	_ = resResp.Body.Close()
	if ch := mgr.liveCanvas.Channel(); ch == nil || atomic.LoadInt32(&ch.hdr.CanvasW) != 1250 || atomic.LoadInt32(&ch.hdr.CanvasH) != 750 {
		t.Fatalf("expected shared memory canvas updated to 1250x750")
	}

	// 4. Clearing lock reverts to follow-active (sess_live_2) and restores CursorEnabled=1!
	unlockResp, err := cli.Post(srv.URL()+"/api/live-capture/lock", "application/json", bytes.NewBufferString(`{"session_id":""}`))
	if err != nil || unlockResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/live-capture/lock clear failed: err=%v resp=%v", err, unlockResp)
	}
	_ = unlockResp.Body.Close()
	tgt = mgr.resolveLiveMirrorTarget()
	if !tgt.Enabled || tgt.SessionID != "sess_live_2" || tgt.Label != "小号" {
		t.Fatalf("expected follow-active target sess_live_2 (小号), got %+v", tgt)
	}
	if ch := mgr.liveCanvas.Channel(); ch == nil || atomic.LoadInt32(&ch.hdr.CursorEnabled) != 1 {
		t.Fatalf("expected CursorEnabled=1 after unlocking onto active sess_live_2")
	}
	if fc1.BackgroundCapture() || !fc2.BackgroundCapture() {
		t.Fatalf("expected only active sess_live_2 kept capturable while unlocked, got fc1=%v fc2=%v",
			fc1.BackgroundCapture(), fc2.BackgroundCapture())
	}

	// 5. Disabling live_capture_cursor turns CursorEnabled=0 in shared memory even while active.
	curResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"live_capture_cursor":false}`))
	if err != nil || curResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences (live_capture_cursor=false) failed: err=%v resp=%v", err, curResp)
	}
	_ = curResp.Body.Close()
	if ch := mgr.liveCanvas.Channel(); ch == nil || atomic.LoadInt32(&ch.hdr.CursorEnabled) != 0 {
		t.Fatalf("expected CursorEnabled=0 when live_capture_cursor=false")
	}

	// 6. Legacy live_capture_backdrop field is deprecated under pure GPU zero-readback canvas and stays false.
	bdResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"live_capture_backdrop":true}`))
	if err != nil || bdResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences (live_capture_backdrop=true) failed: err=%v resp=%v", err, bdResp)
	}
	_ = bdResp.Body.Close()
	if store.Preferences().LiveCaptureBackdrop {
		t.Fatalf("expected deprecated live_capture_backdrop to remain false")
	}

	// 6a. Toggling live_capture_compat updates SHM CompatCapture & LiveCaptureState, while CLI override takes precedence without mutating store.json.
	compatResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"live_capture_compat":true}`))
	if err != nil || compatResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences (live_capture_compat=true) failed: err=%v resp=%v", err, compatResp)
	}
	_ = compatResp.Body.Close()
	if !store.Preferences().LiveCaptureCompat {
		t.Fatalf("expected persisted LiveCaptureCompat=true")
	}
	if ch := mgr.liveCanvas.Channel(); ch == nil || !ch.CompatCapture() {
		t.Fatalf("expected SHM CompatCapture=true")
	}
	if st := mgr.LiveCaptureState(); !st.CompatMode || st.CompatOverride {
		t.Fatalf("expected LiveCaptureState CompatMode=true CompatOverride=false, got %+v", st)
	}
	mgr.SetLiveCaptureCompatOverride(false)
	if st := mgr.LiveCaptureState(); st.CompatMode || !st.CompatOverride {
		t.Fatalf("expected CLI override false to take precedence over persisted true, got %+v", st)
	}
	if !store.Preferences().LiveCaptureCompat {
		t.Fatalf("CLI override must not mutate persisted store.json LiveCaptureCompat")
	}
	if ch := mgr.liveCanvas.Channel(); ch == nil || ch.CompatCapture() {
		t.Fatalf("expected SHM CompatCapture=false under CLI override")
	}

	// 7. Disabling live_capture_enabled tears down canvas channel, clears lock, backdrop, and keep-alive flags.
	offResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"live_capture_enabled":false}`))
	if err != nil || offResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences (live_capture_enabled=false) failed: err=%v resp=%v", err, offResp)
	}
	_ = offResp.Body.Close()
	p := store.Preferences()
	if p.LiveCaptureEnabled || p.LiveCaptureBackdrop {
		t.Fatalf("expected disabling live_capture_enabled to also disable live_capture_backdrop, got %+v", p)
	}
	if mgr.liveCanvas.Channel() != nil {
		t.Fatalf("expected live canvas shared memory torn down when disabled")
	}
	if fc1.BackgroundCapture() || fc2.BackgroundCapture() {
		t.Fatalf("expected all selective keep-alive flags cleared, got fc1=%v fc2=%v", fc1.BackgroundCapture(), fc2.BackgroundCapture())
	}

	// 8. Invalid session ID and invalid resolution return 400.
	badResp, err := cli.Post(srv.URL()+"/api/live-capture/lock", "application/json", bytes.NewBufferString(`{"session_id":"sess_nonexistent"}`))
	if err != nil {
		t.Fatalf("POST invalid lock: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid lock session_id, got %d", badResp.StatusCode)
	}
	badResResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"live_capture_resolution":"999x999"}`))
	if err != nil {
		t.Fatalf("POST invalid resolution: %v", err)
	}
	_ = badResResp.Body.Close()
	if badResResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid live_capture_resolution, got %d", badResResp.StatusCode)
	}
}

func TestRuntimeRefreshAndFlashOCXPreferenceAPI(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	refResp, err := cli.Post(srv.URL()+"/api/runtime/refresh", "application/json", nil)
	if err != nil || refResp.StatusCode != 200 {
		t.Fatalf("POST /api/runtime/refresh failed: err=%v resp=%v", err, refResp)
	}
	_ = refResp.Body.Close()

	setResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"flash_ocx_path":"C:\\Windows\\System32\\Macromed\\Flash\\Flash64_34_0_0_323.ocx"}`))
	if err != nil || setResp.StatusCode != 200 {
		t.Fatalf("POST /api/preferences flash_ocx_path failed: err=%v resp=%v", err, setResp)
	}
	var p account.Preferences
	_ = json.NewDecoder(setResp.Body).Decode(&p)
	_ = setResp.Body.Close()
	if p.FlashOCXPath != `C:\Windows\System32\Macromed\Flash\Flash64_34_0_0_323.ocx` {
		t.Fatalf("expected saved flash_ocx_path, got %q", p.FlashOCXPath)
	}

	autoResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"flash_ocx_path":"auto"}`))
	if err != nil || autoResp.StatusCode != 200 {
		t.Fatalf("POST /api/preferences auto failed: err=%v resp=%v", err, autoResp)
	}
	var pAuto account.Preferences
	_ = json.NewDecoder(autoResp.Body).Decode(&pAuto)
	_ = autoResp.Body.Close()
	if pAuto.FlashOCXPath != "" {
		t.Fatalf("expected 'auto' normalized to empty string, got %q", pAuto.FlashOCXPath)
	}
}

func TestTangoImportChannelReuseCollapseAllAndSSEDeltaAPI(t *testing.T) {
	dir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	// 1. Write synthetic UTF-8 Tango file and preview + selectively commit via HTTP
	tangoPath := filepath.Join(dir, "accouts2.dat")
	tangoData := "encry=\r\nversion=0\r\n\r\n" +
		"[GAMEFORM]\r\nname=四区测试团\r\nplatform=wan.com\r\nurl={http://www.wan.com/game/play/id/11140.html}\r\nusername=t_user1\r\npwd=cGFzczEyMzQ=\r\npagenote=大号\r\n\r\n" +
		"[GAMEFORM]\r\nname=四区测试团\r\nplatform=wan.com\r\nurl={http://www.wan.com/game/play/id/11140.html}\r\nusername=t_user2\r\npwd=cGFzczU2Nzg=\r\npagenote=副号\r\n"
	if err := os.WriteFile(tangoPath, []byte(tangoData), 0o600); err != nil {
		t.Fatalf("write tango file: %v", err)
	}

	prevBody, _ := json.Marshal(map[string]string{"path": tangoPath})
	prevResp, err := cli.Post(srv.URL()+"/api/import/tango/preview", "application/json", bytes.NewReader(prevBody))
	if err != nil || prevResp.StatusCode != 200 {
		t.Fatalf("tango preview failed: err=%v resp=%v", err, prevResp)
	}
	var prev account.TangoPreviewResponse
	_ = json.NewDecoder(prevResp.Body).Decode(&prev)
	_ = prevResp.Body.Close()
	if len(prev.Groups) != 1 || len(prev.Groups[0].Accounts) != 2 {
		t.Fatalf("unexpected tango preview: %+v", prev)
	}

	// Commit only the first account
	commitBody, _ := json.Marshal(account.TangoImportCommitRequest{
		PreviewID:              prev.PreviewID,
		SelectedAccountKeys:    []string{prev.Groups[0].Accounts[0].Key},
		MergeExistingGroups:    true,
		SkipExistingInGroup:    true,
		UpdateExistingPassword: true,
		CollapseImportedGroups: false,
	})
	commitResp, err := cli.Post(srv.URL()+"/api/import/tango/commit", "application/json", bytes.NewReader(commitBody))
	if err != nil || commitResp.StatusCode != 200 {
		t.Fatalf("tango commit failed: err=%v resp=%v", err, commitResp)
	}
	var cRes account.TangoImportResult
	_ = json.NewDecoder(commitResp.Body).Decode(&cRes)
	_ = commitResp.Body.Close()
	if cRes.AccountsImported != 1 || cRes.GroupsCreated != 1 {
		t.Fatalf("unexpected tango commit result: %+v", cRes)
	}

	// 2. Import same-channel account t_user1 into classic_5 without password
	grp5, err := store.CreateGroup("五区新团", "classic_5")
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	impBody, _ := json.Marshal(map[string]any{
		"group_id": grp5.ID,
		"items":    []map[string]string{{"username": "t_user1", "remark": "跨区复用"}},
	})
	impResp, err := cli.Post(srv.URL()+"/api/accounts/import-channel", "application/json", bytes.NewReader(impBody))
	if err != nil || impResp.StatusCode != 200 {
		t.Fatalf("import-channel failed: err=%v resp=%v", err, impResp)
	}
	var impRes account.ChannelImportResult
	_ = json.NewDecoder(impResp.Body).Decode(&impRes)
	_ = impResp.Body.Close()
	if impRes.Imported != 1 || len(impRes.Accounts) != 1 || !impRes.Accounts[0].HasPassword {
		t.Fatalf("unexpected import-channel result: %+v", impRes)
	}

	// 3. Atomic collapse-all endpoint
	colResp, err := cli.Post(srv.URL()+"/api/groups/collapse-all", "application/json", bytes.NewBufferString(`{"collapsed":true}`))
	if err != nil || colResp.StatusCode != 200 {
		t.Fatalf("collapse-all failed: err=%v resp=%v", err, colResp)
	}
	_ = colResp.Body.Close()
	for _, g := range store.Snapshot().Groups {
		if !g.Collapsed {
			t.Fatalf("expected all groups collapsed, got %+v", g)
		}
	}

	// 4. Verify SSE ?lite=1 omits groups/accounts on initial frame
	liteCtx, liteCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer liteCancel()
	liteReq, _ := http.NewRequestWithContext(liteCtx, http.MethodGet, srv.URL()+"/api/events?lite=1", nil)
	liteResp, err := cli.Do(liteReq)
	if err != nil {
		t.Fatalf("SSE lite connect: %v", err)
	}
	defer liteResp.Body.Close()
	liteData := readNextSSEDataLine(t, liteResp.Body)
	if !strings.Contains(liteData, `"catalog_unchanged":true`) || strings.Contains(liteData, `"accounts":`) {
		t.Fatalf("expected ?lite=1 frame to omit accounts and mark catalog_unchanged=true, got: %s", liteData)
	}

	// 5. Verify SSE ?delta=1 sends full catalog first, omits catalog on preference-only change, and sends full again on catalog change
	deltaCtx, deltaCancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer deltaCancel()
	deltaReq, _ := http.NewRequestWithContext(deltaCtx, http.MethodGet, srv.URL()+"/api/events?delta=1", nil)
	deltaResp, err := cli.Do(deltaReq)
	if err != nil {
		t.Fatalf("SSE delta connect: %v", err)
	}
	defer deltaResp.Body.Close()
	br := bufio.NewReader(deltaResp.Body)

	frame1 := readNextSSEDataFromReader(t, br)
	if !strings.Contains(frame1, `"accounts":[`) || strings.Contains(frame1, `"catalog_unchanged":true`) {
		t.Fatalf("expected ?delta=1 initial frame to contain full catalog, got: %s", frame1)
	}

	// Trigger preference-only update (catalogRev unchanged)
	_, _ = cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"global_mute":true}`))
	frame2 := readNextSSEDataFromReader(t, br)
	if !strings.Contains(frame2, `"catalog_unchanged":true`) || strings.Contains(frame2, `"accounts":`) {
		t.Fatalf("expected ?delta=1 preference frame to omit accounts, got: %s", frame2)
	}

	// Trigger catalog update (collapse-all false bumps catalogRev)
	_, _ = cli.Post(srv.URL()+"/api/groups/collapse-all", "application/json", bytes.NewBufferString(`{"collapsed":false}`))
	frame3 := readNextSSEDataFromReader(t, br)
	if !strings.Contains(frame3, `"accounts":[`) || strings.Contains(frame3, `"catalog_unchanged":true`) {
		t.Fatalf("expected ?delta=1 catalog-change frame to include full accounts, got: %s", frame3)
	}
}

func readNextSSEDataLine(t *testing.T, r io.Reader) string {
	t.Helper()
	return readNextSSEDataFromReader(t, bufio.NewReader(r))
}

func readNextSSEDataFromReader(t *testing.T, br *bufio.Reader) string {
	t.Helper()
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE line failed: %v", err)
		}
		if strings.HasPrefix(line, "data: ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "data: "))
		}
	}
}

func TestSecondaryPasswordHTTPAndClipboardAPI(t *testing.T) {
	dir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	origWriteClip := writeClipboardText
	var copied []string
	writeClipboardText = func(text string) error {
		copied = append(copied, text)
		return nil
	}
	defer func() { writeClipboardText = origWriteClip }()

	grp, err := store.CreateGroup("测试分组", "classic_4")
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	secInitial := "Pin2nd#1122"
	createBody, _ := json.Marshal(map[string]any{
		"group_id":           grp.ID,
		"channel":            "7road_classic",
		"username":           "friend_acc",
		"password":           "Login#999",
		"remark":             "好友共享号",
		"secondary_password": secInitial,
	})
	resp, err := cli.Post(srv.URL()+"/api/accounts", "application/json", bytes.NewReader(createBody))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/accounts failed: err=%v resp=%v", err, resp)
	}
	createRaw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if strings.Contains(string(createRaw), secInitial) {
		t.Fatalf("create response leaked plaintext secondary password!")
	}
	var created account.AccountView
	if err := json.Unmarshal(createRaw, &created); err != nil {
		t.Fatalf("decode created account: %v", err)
	}
	if !created.HasSecondaryPassword {
		t.Fatalf("expected created account HasSecondaryPassword=true")
	}

	// GET /api/state must expose only boolean flag, never plaintext
	stResp, err := cli.Get(srv.URL() + "/api/state")
	if err != nil || stResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/state failed: err=%v resp=%v", err, stResp)
	}
	stRaw, _ := io.ReadAll(stResp.Body)
	_ = stResp.Body.Close()
	if strings.Contains(string(stRaw), secInitial) {
		t.Fatalf("GET /api/state leaked plaintext secondary password!")
	}

	// Copy from account list endpoint
	copyAccResp, err := cli.Post(srv.URL()+"/api/accounts/"+created.ID+"/copy-secondary-password", "application/json", nil)
	if err != nil || copyAccResp.StatusCode != http.StatusOK {
		t.Fatalf("POST copy account secondary password failed: err=%v resp=%v", err, copyAccResp)
	}
	copyAccRaw, _ := io.ReadAll(copyAccResp.Body)
	_ = copyAccResp.Body.Close()
	if strings.Contains(string(copyAccRaw), secInitial) {
		t.Fatalf("copy-secondary-password HTTP body leaked plaintext!")
	}
	if len(copied) != 1 || copied[0] != secInitial {
		t.Fatalf("expected clipboard hook to receive initial secondary password, got len=%d match=%v",
			len(copied), len(copied) == 1 && copied[0] == secInitial)
	}

	// Attach a running session and verify RefreshAccountLabels + session copy endpoint
	mgr.mu.Lock()
	mgr.sessions = []*managedSession{{
		view: SessionView{
			ID:        "sess_sec_1",
			AccountID: created.ID,
			Username:  created.Username,
			Remark:    created.Remark,
			Stage:     "online",
		},
	}}
	mgr.mu.Unlock()
	mgr.RefreshAccountLabels()

	if snap := mgr.State(); len(snap.Sessions) != 1 || !snap.Sessions[0].HasSecondaryPassword {
		t.Fatalf("expected RefreshAccountLabels to sync SessionView.HasSecondaryPassword=true, got %+v", snap.Sessions)
	}

	copySessResp, err := cli.Post(srv.URL()+"/api/sessions/sess_sec_1/copy-secondary-password", "application/json", nil)
	if err != nil || copySessResp.StatusCode != http.StatusOK {
		t.Fatalf("POST copy session secondary password failed: err=%v resp=%v", err, copySessResp)
	}
	copySessRaw, _ := io.ReadAll(copySessResp.Body)
	_ = copySessResp.Body.Close()
	if strings.Contains(string(copySessRaw), secInitial) {
		t.Fatalf("session copy-secondary-password HTTP body leaked plaintext!")
	}
	if len(copied) != 2 || copied[1] != secInitial {
		t.Fatalf("expected clipboard hook to receive session secondary password")
	}

	// Update secondary password via PUT and verify session copy returns updated value
	secUpdated := "Pin2nd#8899"
	updBody, _ := json.Marshal(map[string]any{"secondary_password": secUpdated})
	updReq, _ := http.NewRequest(http.MethodPut, srv.URL()+"/api/accounts/"+created.ID, bytes.NewReader(updBody))
	updReq.Header.Set("Content-Type", "application/json")
	updResp, err := cli.Do(updReq)
	if err != nil || updResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/accounts update secondary password failed: err=%v resp=%v", err, updResp)
	}
	updRaw, _ := io.ReadAll(updResp.Body)
	_ = updResp.Body.Close()
	if strings.Contains(string(updRaw), secUpdated) {
		t.Fatalf("PUT response leaked plaintext secondary password!")
	}

	copySess2, err := cli.Post(srv.URL()+"/api/sessions/sess_sec_1/copy-secondary-password", "application/json", nil)
	if err != nil || copySess2.StatusCode != http.StatusOK {
		t.Fatalf("POST copy updated session secondary password failed: err=%v resp=%v", err, copySess2)
	}
	_ = copySess2.Body.Close()
	if len(copied) != 3 || copied[2] != secUpdated {
		t.Fatalf("expected clipboard hook to receive updated secondary password")
	}

	// Clear secondary password via PUT -> SessionView.HasSecondaryPassword becomes false and copy fails with 400
	clrBody, _ := json.Marshal(map[string]any{"clear_secondary_password": true})
	clrReq, _ := http.NewRequest(http.MethodPut, srv.URL()+"/api/accounts/"+created.ID, bytes.NewReader(clrBody))
	clrReq.Header.Set("Content-Type", "application/json")
	clrResp, err := cli.Do(clrReq)
	if err != nil || clrResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT clear_secondary_password failed: err=%v resp=%v", err, clrResp)
	}
	_ = clrResp.Body.Close()

	if snap := mgr.State(); len(snap.Sessions) != 1 || snap.Sessions[0].HasSecondaryPassword {
		t.Fatalf("expected SessionView.HasSecondaryPassword=false after clearing, got %+v", snap.Sessions)
	}
	failResp, err := cli.Post(srv.URL()+"/api/accounts/"+created.ID+"/copy-secondary-password", "application/json", nil)
	if err != nil {
		t.Fatalf("POST copy cleared secondary password: %v", err)
	}
	_ = failResp.Body.Close()
	if failResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when copying cleared secondary password, got %d", failResp.StatusCode)
	}
}

func TestSessionErrorSanitizesSensitiveQueryParams(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	mgr.mu.Lock()
	mgr.sessions = append(mgr.sessions, &managedSession{
		view: SessionView{
			ID:        "sess_err_redact",
			AccountID: "acc_err_redact",
			Channel:   protocol.Channel7RoadClassic,
			ServerKey: "classic_5",
			Stage:     "resolving",
		},
	})
	mgr.mu.Unlock()

	mgr.HandleWorkerReport(worker.WorkerReport{
		SessionID: "sess_err_redact",
		Stage:     "error",
		ErrorCode: "resolve_timeout",
		Error:     `Get "http://s3000.ddt.7road.net/Default.aspx?user=10023423133&key={5EDC90DA-D3FE-4200-7D8B-3594EE70B9B6}&site=7road_1004": timeout`,
	})

	snap := mgr.State()
	if len(snap.Sessions) != 1 || snap.Sessions[0].Stage != "error" || snap.Sessions[0].ErrorCode != "resolve_timeout" {
		t.Fatalf("unexpected session state: %+v", snap.Sessions)
	}
	gotErr := snap.Sessions[0].Error
	if strings.Contains(gotErr, "5EDC90DA") {
		t.Fatalf("SessionView.Error leaked sensitive key: %s", gotErr)
	}
	if !strings.Contains(gotErr, "key=***") {
		t.Fatalf("expected redacted key=*** in SessionView.Error, got: %s", gotErr)
	}

	mgr.FailBrowserLogin("sess_err_redact", "failed token=super_secret_tok_777 C:\\Users\\Bob\\file.txt")
	snap = mgr.State()
	gotBrowserErr := snap.Sessions[0].Error
	if strings.Contains(gotBrowserErr, "super_secret_tok_777") || strings.Contains(gotBrowserErr, "Bob") {
		t.Fatalf("FailBrowserLogin leaked sensitive info: %s", gotBrowserErr)
	}
}

func TestSidebarModulesPreferencesMergePatch(t *testing.T) {
	dir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	// 1. Hide speed and labyrinth modules.
	resp1, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"sidebar_modules":{"speed":false,"labyrinth":false}}`))
	if err != nil || resp1.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences #1 failed: err=%v resp=%v", err, resp1)
	}
	var prefs1 account.Preferences
	_ = json.NewDecoder(resp1.Body).Decode(&prefs1)
	_ = resp1.Body.Close()
	if prefs1.SidebarModules["speed"] != false || prefs1.SidebarModules["labyrinth"] != false {
		t.Fatalf("unexpected sidebar_modules after patch #1: %+v", prefs1.SidebarModules)
	}

	// 2. Patch a different module key (flash_quality) — previous overrides must be preserved (merge patch).
	resp2, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"sidebar_modules":{"flash_quality":false,"speed":true}}`))
	if err != nil || resp2.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences #2 failed: err=%v resp=%v", err, resp2)
	}
	var prefs2 account.Preferences
	_ = json.NewDecoder(resp2.Body).Decode(&prefs2)
	_ = resp2.Body.Close()
	if !prefs2.SidebarModules["speed"] || prefs2.SidebarModules["labyrinth"] != false || prefs2.SidebarModules["flash_quality"] != false {
		t.Fatalf("expected merge patch to preserve labyrinth=false while updating speed/flash_quality, got: %+v", prefs2.SidebarModules)
	}

	// 3. Verify GET /api/state reflects merged preferences.
	stResp, err := cli.Get(srv.URL() + "/api/state")
	if err != nil || stResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/state failed: err=%v resp=%v", err, stResp)
	}
	var state AppState
	_ = json.NewDecoder(stResp.Body).Decode(&state)
	_ = stResp.Body.Close()
	if state.Preferences.SidebarModules["labyrinth"] != false || state.Preferences.SidebarModules["flash_quality"] != false || !state.Preferences.SidebarModules["speed"] {
		t.Fatalf("GET /api/state sidebar_modules mismatch: %+v", state.Preferences.SidebarModules)
	}
}

func TestHomeLayoutPreferencesAPIAndWindowDecision(t *testing.T) {
	dir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	hooks := &countingHooks{}
	mgr.SetHooks(hooks)

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	w := &Window{mgr: mgr}
	if w.shouldUseLaunchpad() {
		t.Fatalf("default workbench should keep single-window login")
	}

	// Switch to classic sidebar layout when 0 sessions are running.
	resp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"home_layout":"sidebar"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences sidebar failed: err=%v resp=%v", err, resp)
	}
	var got account.Preferences
	_ = json.NewDecoder(resp.Body).Decode(&got)
	_ = resp.Body.Close()
	if got.HomeLayout != "sidebar" {
		t.Fatalf("expected home_layout=sidebar, got %q", got.HomeLayout)
	}
	if hooks.visualChangedCount == 0 {
		t.Fatalf("expected updating home_layout to notify visual prefs change immediately")
	}
	if w.shouldUseLaunchpad() {
		t.Fatalf("expected 0-session shouldUseLaunchpad=false when home_layout=sidebar")
	}

	// Reject invalid values.
	badResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"home_layout":"invalid"}`))
	if err != nil {
		t.Fatalf("POST invalid home_layout error: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid home_layout, got %d", badResp.StatusCode)
	}

	// Switch back to launchpad.
	resp2, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"home_layout":"launchpad"}`))
	if err != nil || resp2.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/preferences launchpad failed: err=%v resp=%v", err, resp2)
	}
	_ = resp2.Body.Close()
	mgr.sessions = append(mgr.sessions, &managedSession{view: SessionView{ID: "detached", Detached: true}})
	if !w.shouldUseLaunchpad() {
		t.Fatalf("expected grid to remain visible with active sessions")
	}
}

func TestLaunchBatchAPIAndSkipOnline(t *testing.T) {
	dir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	// Seed OCXReady so browser-login channel accounts can launch cleanly in unit tests without spawning Flash.
	mgr.mu.Lock()
	mgr.rtStatus.OCXReady = true
	mgr.rtStatus.OCXPath = filepath.Join(dir, "dummy.ocx")
	mgr.mu.Unlock()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	// 1. Empty or invalid account_ids -> 400
	badResp, err := cli.Post(srv.URL()+"/api/sessions/launch-batch", "application/json", bytes.NewBufferString(`{"account_ids":[]}`))
	if err != nil {
		t.Fatalf("POST empty launch-batch: %v", err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty account_ids, got %d", badResp.StatusCode)
	}

	// Create 3 browser-login accounts (4399_classic) to test batch launch, deduplication, and skip-online behavior.
	snap := store.Snapshot()
	var g4399 string
	for _, g := range snap.Groups {
		if g.Channel == protocol.Channel4399Classic {
			g4399 = g.ID
			break
		}
	}
	if g4399 == "" {
		t.Fatalf("missing default 4399 group")
	}
	a1, err := store.CreateAccountFull(g4399, protocol.Channel4399Classic, "4399_s1", "u1", "", "一号", "")
	if err != nil {
		t.Fatalf("CreateAccountFull a1: %v", err)
	}
	a2, err := store.CreateAccountFull(g4399, protocol.Channel4399Classic, "4399_s1", "u2", "", "二号", "")
	if err != nil {
		t.Fatalf("CreateAccountFull a2: %v", err)
	}
	a3, err := store.CreateAccountFull(g4399, protocol.Channel4399Classic, "4399_s1", "u3", "", "三号", "")
	if err != nil {
		t.Fatalf("CreateAccountFull a3: %v", err)
	}

	// 2. Launch [a1, a2, a1(dup), missing] with focus_first=true -> starts 2, focuses a1.
	body1, _ := json.Marshal(map[string]any{
		"account_ids": []string{a1.ID, a2.ID, a1.ID, "nonexistent"},
		"focus_first": true,
	})
	resp1, err := cli.Post(srv.URL()+"/api/sessions/launch-batch", "application/json", bytes.NewReader(body1))
	if err != nil || resp1.StatusCode != http.StatusOK {
		t.Fatalf("POST launch-batch #1 failed: err=%v resp=%v", err, resp1)
	}
	var res1 BatchLaunchResult
	_ = json.NewDecoder(resp1.Body).Decode(&res1)
	_ = resp1.Body.Close()
	if res1.Started != 2 || res1.Skipped != 0 || res1.Failed != 0 {
		t.Fatalf("unexpected res1: %+v", res1)
	}
	st1 := mgr.State()
	if len(st1.Sessions) != 2 {
		t.Fatalf("expected 2 sessions after batch #1, got %d", len(st1.Sessions))
	}
	var activeAccID string
	for _, sv := range st1.Sessions {
		if sv.Active {
			activeAccID = sv.AccountID
		}
	}
	if activeAccID != a1.ID {
		t.Fatalf("expected active session to be a1 (%s), got %s", a1.ID, activeAccID)
	}

	// 3. Launch [a2(already online), a3(offline)] with focus_first=false (silent) -> skips a2, starts a3, keeps a1 active!
	body2, _ := json.Marshal(map[string]any{
		"account_ids": []string{a2.ID, a3.ID},
		"focus_first": false,
	})
	resp2, err := cli.Post(srv.URL()+"/api/sessions/launch-batch", "application/json", bytes.NewReader(body2))
	if err != nil || resp2.StatusCode != http.StatusOK {
		t.Fatalf("POST launch-batch #2 failed: err=%v resp=%v", err, resp2)
	}
	var res2 BatchLaunchResult
	_ = json.NewDecoder(resp2.Body).Decode(&res2)
	_ = resp2.Body.Close()
	if res2.Started != 1 || res2.Skipped != 1 || res2.Failed != 0 {
		t.Fatalf("unexpected res2: %+v", res2)
	}
	st2 := mgr.State()
	if len(st2.Sessions) != 3 {
		t.Fatalf("expected 3 sessions after batch #2, got %d", len(st2.Sessions))
	}
	for _, sv := range st2.Sessions {
		if sv.Active && sv.AccountID != a1.ID {
			t.Fatalf("silent batch launch should keep a1 active, got %s", sv.AccountID)
		}
	}

	// 4. Launch [a2, a3] (all online) with focus_first=true -> skipped=2, switches focus to a2.
	body3, _ := json.Marshal(map[string]any{
		"account_ids": []string{a2.ID, a3.ID},
		"focus_first": true,
	})
	resp3, err := cli.Post(srv.URL()+"/api/sessions/launch-batch", "application/json", bytes.NewReader(body3))
	if err != nil || resp3.StatusCode != http.StatusOK {
		t.Fatalf("POST launch-batch #3 failed: err=%v resp=%v", err, resp3)
	}
	var res3 BatchLaunchResult
	_ = json.NewDecoder(resp3.Body).Decode(&res3)
	_ = resp3.Body.Close()
	if res3.Started != 0 || res3.Skipped != 2 || res3.Failed != 0 {
		t.Fatalf("unexpected res3: %+v", res3)
	}
	st3 := mgr.State()
	for _, sv := range st3.Sessions {
		if sv.Active && sv.AccountID != a2.ID {
			t.Fatalf("expected focus switch to a2 (%s), got %s", a2.ID, sv.AccountID)
		}
	}
}

func TestBrowserShortcutsCloseReopenMuteAndSidebar(t *testing.T) {
	dir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	mgr.mu.Lock()
	mgr.rtStatus.OCXReady = true
	mgr.rtStatus.OCXPath = filepath.Join(dir, "dummy.ocx")
	mgr.mu.Unlock()

	snap := store.Snapshot()
	var g4399 string
	for _, g := range snap.Groups {
		if g.Channel == protocol.Channel4399Classic {
			g4399 = g.ID
			break
		}
	}
	a1, err := store.CreateAccountFull(g4399, protocol.Channel4399Classic, "4399_s1", "u1", "", "一号", "")
	if err != nil {
		t.Fatalf("CreateAccountFull a1: %v", err)
	}
	a2, err := store.CreateAccountFull(g4399, protocol.Channel4399Classic, "4399_s1", "u2", "", "二号", "")
	if err != nil {
		t.Fatalf("CreateAccountFull a2: %v", err)
	}

	if _, err := mgr.LaunchAccountsBatch([]string{a1.ID, a2.ID}, true); err != nil {
		t.Fatalf("LaunchAccountsBatch: %v", err)
	}

	// Ctrl+M toggles mute on active session (a1).
	mgr.ToggleMuteActiveSession()
	st := mgr.State()
	var a1Muted bool
	for _, sv := range st.Sessions {
		if sv.AccountID == a1.ID {
			a1Muted = sv.Muted
		}
	}
	if !a1Muted {
		t.Fatalf("expected active session a1 to become muted after ToggleMuteActiveSession")
	}
	mgr.ToggleMuteActiveSession()
	st = mgr.State()
	for _, sv := range st.Sessions {
		if sv.AccountID == a1.ID && sv.Muted {
			t.Fatalf("expected active session a1 to unmute on second ToggleMuteActiveSession")
		}
	}

	// Ctrl+W closes active session a1, then closes a2 -> stack holds [a1, a2].
	mgr.CloseActiveSession()
	if mgr.SessionCount() != 1 {
		t.Fatalf("expected 1 session after first Ctrl+W, got %d", mgr.SessionCount())
	}
	mgr.CloseActiveSession()
	if mgr.SessionCount() != 0 {
		t.Fatalf("expected 0 sessions after second Ctrl+W, got %d", mgr.SessionCount())
	}
	if !mgr.HasRecentlyClosedAccount() {
		t.Fatalf("expected HasRecentlyClosedAccount=true after closing sessions")
	}

	// Ctrl+Shift+T reopens a2 first (LIFO), then a1 on second press.
	mgr.ReopenLastClosedSession()
	st = mgr.State()
	if len(st.Sessions) != 1 || st.Sessions[0].AccountID != a2.ID {
		t.Fatalf("expected first Ctrl+Shift+T to reopen a2, got %+v", st.Sessions)
	}
	mgr.ReopenLastClosedSession()
	st = mgr.State()
	if len(st.Sessions) != 2 {
		t.Fatalf("expected second Ctrl+Shift+T to reopen a1 as well, got %d sessions", len(st.Sessions))
	}

	// Ctrl+B toggles sidebar_collapsed preference.
	beforeCollapsed := store.Preferences().SidebarCollapsed
	mgr.ToggleSidebarCollapsedHotkey()
	if store.Preferences().SidebarCollapsed == beforeCollapsed {
		t.Fatalf("expected ToggleSidebarCollapsedHotkey to flip SidebarCollapsed")
	}
}

func TestCloseActionPreferencesAndDecisionAPI(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	hooks := &countingHooks{}
	mgr.SetHooks(hooks)

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	if got := store.Preferences().CloseAction; got != "ask" {
		t.Fatalf("expected default close_action=ask, got %q", got)
	}

	resp, err := cli.Post(srv.URL()+"/api/window/close-decision", "application/json", bytes.NewBufferString(`{"action":"cancel","remember":true}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel close-decision failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()
	if hooks.cancelCloseCalls != 1 {
		t.Fatalf("expected cancelCloseCalls=1, got %d", hooks.cancelCloseCalls)
	}
	if got := store.Preferences().CloseAction; got != "ask" {
		t.Fatalf("cancel must not mutate close_action, got %q", got)
	}

	resp, err = cli.Post(srv.URL()+"/api/window/close-decision", "application/json", bytes.NewBufferString(`{"action":"tray","remember":false}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("tray close-decision failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()
	if hooks.trayCalls != 1 {
		t.Fatalf("expected trayCalls=1, got %d", hooks.trayCalls)
	}
	if got := store.Preferences().CloseAction; got != "ask" {
		t.Fatalf("expected close_action=ask when remember=false, got %q", got)
	}

	resp, err = cli.Post(srv.URL()+"/api/window/close-decision", "application/json", bytes.NewBufferString(`{"action":"tray","remember":true}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("tray remember close-decision failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()
	if hooks.trayCalls != 2 {
		t.Fatalf("expected trayCalls=2, got %d", hooks.trayCalls)
	}
	if got := store.Preferences().CloseAction; got != "tray" {
		t.Fatalf("expected persisted close_action=tray, got %q", got)
	}

	resp, err = cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"close_action":"exit"}`))
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH close_action=exit failed: err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()
	if got := store.Preferences().CloseAction; got != "exit" {
		t.Fatalf("expected close_action=exit, got %q", got)
	}

	resp, err = cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"close_action":"invalid"}`))
	if err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid close_action, got err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()
}

func TestShellAssetCacheRoutesNoCORSAndDiagnostics(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	// 1. /crossdomain.xml serves Flash policy WITHOUT browser CORS headers
	cdResp, err := http.Get(srv.URL() + "/crossdomain.xml")
	if err != nil || cdResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /crossdomain.xml failed: err=%v resp=%v", err, cdResp)
	}
	cdBody, _ := io.ReadAll(cdResp.Body)
	_ = cdResp.Body.Close()
	if !strings.Contains(string(cdBody), `secure="false"`) {
		t.Fatalf("expected secure=false in /crossdomain.xml, got %q", string(cdBody))
	}
	if cdResp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("/crossdomain.xml must not expose CORS header, got %q", cdResp.Header.Get("Access-Control-Allow-Origin"))
	}

	// 2. /asset-cache/ must reject invalid token AND never emit CORS headers
	acResp, err := http.Get(srv.URL() + "/asset-cache/badtoken/proxy/abc/test.swf")
	if err != nil || acResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on bad /asset-cache/ token, got err=%v resp=%v", err, acResp)
	}
	_ = acResp.Body.Close()
	if acResp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("/asset-cache/ must not expose CORS header, got %q", acResp.Header.Get("Access-Control-Allow-Origin"))
	}

	// 3. /api/perf exposes asset_cache.enabled=true and diagnostics includes 资源缓存 line
	perfResp, err := cli.Get(srv.URL() + "/api/perf")
	if err != nil || perfResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/perf failed: err=%v resp=%v", err, perfResp)
	}
	var ov PerfOverview
	_ = json.NewDecoder(perfResp.Body).Decode(&ov)
	_ = perfResp.Body.Close()
	if ov.AssetCache == nil || !ov.AssetCache.Enabled {
		t.Fatalf("expected enabled asset_cache in /api/perf, got %+v", ov.AssetCache)
	}
	if diag := mgr.BuildDiagnosticsText(); !strings.Contains(diag, "资源缓存: 启用") {
		t.Fatalf("expected diagnostics text to include 资源缓存 summary, got:\n%s", diag)
	}
}

type failingSSEWriter struct {
	header     http.Header
	writesLeft int
	writeErr   error
	flushed    int
	writtenBuf bytes.Buffer
}

func (w *failingSSEWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *failingSSEWriter) Write(p []byte) (int, error) {
	if w.writesLeft <= 0 {
		return 0, w.writeErr
	}
	w.writesLeft--
	return w.writtenBuf.Write(p)
}

func (w *failingSSEWriter) WriteHeader(int) {}
func (w *failingSSEWriter) Flush()          { w.flushed++ }

func TestShellSSEHeartbeatWriteErrorAndMonotonicStateRev(t *testing.T) {
	origInterval := sseHeartbeatInterval
	sseHeartbeatInterval = 25 * time.Millisecond
	t.Cleanup(func() { sseHeartbeatInterval = origInterval })

	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	// 1. Live SSE stream delivers initial state_rev, periodic event: ping heartbeats,
	//    and monotonically non-decreasing state_rev under concurrent BroadcastState() load.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL()+"/api/events?delta=1", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("GET /api/events: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /api/events, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("expected X-Accel-Buffering=no, got %q", got)
	}

	type sseMsg struct {
		event string
		data  string
	}
	msgCh := make(chan sseMsg, 64)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
		var curEvent, curData string
		for sc.Scan() {
			line := sc.Text()
			if line == "" {
				if curEvent != "" || curData != "" {
					msgCh <- sseMsg{event: curEvent, data: curData}
					curEvent, curData = "", ""
				}
				continue
			}
			if strings.HasPrefix(line, "event: ") {
				curEvent = strings.TrimPrefix(line, "event: ")
			} else if strings.HasPrefix(line, "data: ") {
				curData = strings.TrimPrefix(line, "data: ")
			}
		}
		close(msgCh)
	}()

	// Initial state frame
	var lastRev uint64
	select {
	case msg, ok := <-msgCh:
		if !ok || msg.event != "state" {
			t.Fatalf("expected initial state event, got ok=%v msg=%+v", ok, msg)
		}
		var st AppState
		if err := json.Unmarshal([]byte(msg.data), &st); err != nil {
			t.Fatalf("unmarshal initial state: %v", err)
		}
		if st.StateRev == 0 {
			t.Fatalf("expected positive initial state_rev, got 0")
		}
		lastRev = st.StateRev
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for initial state frame")
	}

	// Wait for heartbeat event: ping
	sawPing := false
	pingDeadline := time.After(2 * time.Second)
	for !sawPing {
		select {
		case msg, ok := <-msgCh:
			if !ok {
				t.Fatalf("SSE stream closed before receiving heartbeat ping")
			}
			if msg.event == "ping" {
				var p struct {
					StateRev uint64 `json:"state_rev"`
				}
				if err := json.Unmarshal([]byte(msg.data), &p); err != nil {
					t.Fatalf("unmarshal ping payload %q: %v", msg.data, err)
				}
				if p.StateRev < lastRev {
					t.Fatalf("ping state_rev regressed: got %d < %d", p.StateRev, lastRev)
				}
				sawPing = true
			}
		case <-pingDeadline:
			t.Fatalf("timed out waiting for SSE ping heartbeat")
		}
	}

	// Burst concurrent BroadcastState calls and confirm monotonic state_rev on the subscriber
	const burst = 20
	startRev := mgr.CurrentStateRev()
	var wg sync.WaitGroup
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mgr.BroadcastState()
		}()
	}
	wg.Wait()
	targetRev := startRev + burst
	if cur := mgr.CurrentStateRev(); cur < targetRev {
		t.Fatalf("expected CurrentStateRev >= %d after %d broadcasts, got %d", targetRev, burst, cur)
	}

	revDeadline := time.After(2 * time.Second)
	for lastRev < targetRev {
		select {
		case msg, ok := <-msgCh:
			if !ok {
				t.Fatalf("SSE stream closed early at rev=%d (want %d)", lastRev, targetRev)
			}
			if msg.event != "state" {
				continue
			}
			var st AppStateLite
			if err := json.Unmarshal([]byte(msg.data), &st); err != nil {
				t.Fatalf("unmarshal state frame: %v", err)
			}
			if st.StateRev < lastRev {
				t.Fatalf("out-of-order SSE state_rev: got %d after %d", st.StateRev, lastRev)
			}
			lastRev = st.StateRev
		case <-revDeadline:
			t.Fatalf("timed out waiting for SSE to catch up to rev=%d (stuck at %d)", targetRev, lastRev)
		}
	}
	cancel()

	// 2. Dead SSE socket (failing Write on heartbeat) exits and unsubscribes immediately.
	fw := &failingSSEWriter{
		writesLeft: 1, // allow initial state frame, fail on subsequent heartbeat write
		writeErr:   io.ErrClosedPipe,
	}
	reqDead := httptest.NewRequest(http.MethodGet, "/api/events?lite=1", nil)
	done := make(chan struct{})
	go func() {
		srv.handleSSE(fw, reqDead)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("handleSSE did not terminate after write error on heartbeat")
	}
	mgr.subMu.Lock()
	remainingSubs := len(mgr.subscribers)
	mgr.subMu.Unlock()
	if remainingSubs != 0 {
		t.Fatalf("expected 0 remaining SSE subscribers after write failure, got %d", remainingSubs)
	}
}

func TestShellSessionNotFoundIdempotentCloseAndReconcileBroadcast(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	ch, unsub := mgr.Subscribe()
	defer unsub()

	// 1. Closing a non-existent (already exited) session is idempotent (HTTP 200 already_closed=true)
	//    and broadcasts fresh state so stale UI clients reconcile.
	revBeforeClose := mgr.CurrentStateRev()
	closeResp, err := cli.Post(srv.URL()+"/api/sessions/stale_session_999/close", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/sessions/.../close: %v", err)
	}
	var closeBody struct {
		OK            bool `json:"ok"`
		AlreadyClosed bool `json:"already_closed"`
	}
	if err := json.NewDecoder(closeResp.Body).Decode(&closeBody); err != nil {
		t.Fatalf("decode close response: %v", err)
	}
	_ = closeResp.Body.Close()
	if closeResp.StatusCode != http.StatusOK || !closeBody.OK || !closeBody.AlreadyClosed {
		t.Fatalf("expected HTTP 200 {ok:true, already_closed:true}, got status=%d body=%+v", closeResp.StatusCode, closeBody)
	}
	select {
	case b := <-ch:
		if b.StateRev <= revBeforeClose {
			t.Fatalf("expected reconcile broadcast rev > %d, got %d", revBeforeClose, b.StateRev)
		}
	case <-time.After(time.Second):
		t.Fatalf("expected state broadcast after idempotent close of missing session")
	}

	// 2. Activating a non-existent session still returns 400 "会话不存在" AND broadcasts fresh state.
	revBeforeAct := mgr.CurrentStateRev()
	actResp, err := cli.Post(srv.URL()+"/api/sessions/stale_session_999/activate", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/sessions/.../activate: %v", err)
	}
	var actBody struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(actResp.Body).Decode(&actBody)
	_ = actResp.Body.Close()
	if actResp.StatusCode != http.StatusBadRequest || !strings.Contains(actBody.Error, "会话不存在") {
		t.Fatalf("expected 400 会话不存在, got status=%d body=%+v", actResp.StatusCode, actBody)
	}
	select {
	case b := <-ch:
		if b.StateRev <= revBeforeAct {
			t.Fatalf("expected reconcile broadcast rev > %d, got %d", revBeforeAct, b.StateRev)
		}
	case <-time.After(time.Second):
		t.Fatalf("expected state broadcast after missing-session activate error")
	}
}

func TestShellPerfResetAndDeepDiagnosticsReport(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	fc, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHub_TestPerfReset_%d", os.Getpid()))
	if err != nil {
		t.Fatalf("CreateFrameChannel: %v", err)
	}
	defer fc.Close()

	mgr.mu.Lock()
	mgr.activeSessionID = "sess_deep_1"
	mgr.sessions = append(mgr.sessions, &managedSession{
		view: SessionView{ID: "sess_deep_1", Channel: "7road_classic", ServerKey: "classic_1_3", Stage: "online", Active: true, InBattle: true},
		shm:  fc,
	})
	mgr.mu.Unlock()

	if _, err := mgr.SetPerfTelemetryEnabled(true); err != nil {
		t.Fatalf("SetPerfTelemetryEnabled(true): %v", err)
	}
	if !mgr.AssetCache().TraceReport().TraceEnabled {
		t.Fatalf("expected AssetCache trace to follow SetPerfTelemetryEnabled(true)")
	}

	mgr.HandleWorkerPerf(worker.WorkerPerfSnapshot{
		SessionID:   "sess_deep_1",
		PID:         4242,
		CPUPct:      3.2,
		PresentMode: "fg",
		TopThreads: []worker.WorkerThreadHotspot{
			{TID: 9001, Label: "UI", UserMsPerS: 180.5, KernMsPerS: 25.0},
		},
		Waterfall: &worker.WorkerLoginWaterfall{
			DirectLoginMs: 120,
			FlashReadyMs:  450,
			TCPKeyReadyMs: 980,
		},
		RecentStalls: []flashhost.UIStallEvent{
			{TimestampMs: time.Now().UnixMilli(), Msg: 0x0401, MsgName: "WM_FLASH_TICK", DurMs: 145.5, PaintMs: 110.0},
		},
		UICadence: []flashhost.UICadenceSample{
			{StartMs: time.Now().Truncate(time.Second).UnixMilli(), Paints: 32, PaintGapUs: 57000, PaintGapEndMs: time.Now().UnixMilli(), Dispatch16Ms: 1, DispatchUs: 24800, DispatchMsg: 0x0465, DispatchEndMs: time.Now().UnixMilli()},
		},
		BridgeSlowReqs: []protocol.BridgeSlowReq{
			{TimestampMs: time.Now().UnixMilli(), Path: "/image/bomb/bullet.swf", DurMs: 88.2, Status: 200, Cache: "MISS", Bytes: 24576},
		},
		IconPack: &protocol.BridgeIconPackSample{StartedMs: time.Now().UnixMilli(), Result: "ok", Icons: 128, Bytes: 98304, HeadersMs: 2, TotalMs: 8},
	})

	resp, err := cli.Get(srv.URL() + "/api/perf")
	if err != nil {
		t.Fatalf("GET /api/perf: %v", err)
	}
	var ov PerfOverview
	_ = json.NewDecoder(resp.Body).Decode(&ov)
	_ = resp.Body.Close()
	if ov.Shell == nil || ov.Shell.PID == 0 {
		t.Fatalf("expected /api/perf to populate Shell runtime perf, got %+v", ov.Shell)
	}
	if ov.AssetCacheTrace == nil || !ov.AssetCacheTrace.TraceEnabled {
		t.Fatalf("expected /api/perf to populate enabled AssetCacheTrace, got %+v", ov.AssetCacheTrace)
	}

	report := mgr.BuildErrorLogReport()
	for _, want := range []string{
		"主进程运行时与多开调度快照 (Shell Runtime)",
		"共享资源缓存耗时分布与慢请求明细 (AssetCache Trace)",
		"各会话登录瀑布、线程热点、UI卡顿与桥接慢请求明细 (Worker Deep Perf)",
		"WM_FLASH_TICK",
		"nonPaint=",
		"Flash UI 逐秒采样",
		"paints=32 gap=",
		"max=24.8ms(URLMON_HTTP end=",
		"图标包请求",
		"128 张 / 96.0KB",
		"/image/bomb/bullet.swf",
		"UI#9001",
		"tcpKey=980",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("expected BuildErrorLogReport to contain %q, got:\n%s", want, report)
		}
	}

	seqBefore := fc.PerfResetSeq()
	resetResp, err := cli.Post(srv.URL()+"/api/perf/reset", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /api/perf/reset: %v", err)
	}
	var after PerfOverview
	_ = json.NewDecoder(resetResp.Body).Decode(&after)
	_ = resetResp.Body.Close()
	if resetResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from POST /api/perf/reset, got %d", resetResp.StatusCode)
	}
	if fc.PerfResetSeq() != seqBefore+1 {
		t.Fatalf("expected SHM PerfResetSeq to increment (%d -> %d), got %d", seqBefore, seqBefore+1, fc.PerfResetSeq())
	}
	if len(after.Sessions) != 1 || after.Sessions[0].Perf != nil {
		t.Fatalf("expected cached worker perf snapshot cleared on reset, got %+v", after.Sessions)
	}
}

func TestSeamlessHandoffHoldVisibleLifecycle(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	fcA, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHubSeamlessA_%d", time.Now().UnixNano()))
	if err != nil {
		t.Fatalf("CreateFrameChannel A: %v", err)
	}
	defer fcA.Close()
	fcB, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHubSeamlessB_%d", time.Now().UnixNano()+1))
	if err != nil {
		t.Fatalf("CreateFrameChannel B: %v", err)
	}
	defer fcB.Close()
	fcC, err := worker.CreateFrameChannel(fmt.Sprintf("Local\\DDTHubSeamlessC_%d", time.Now().UnixNano()+2))
	if err != nil {
		t.Fatalf("CreateFrameChannel C: %v", err)
	}
	defer fcC.Close()

	fcA.SetWorkerHandles(1001, 0xA001, 0xA002)
	fcB.SetWorkerHandles(1002, 0xB001, 0xB002)
	// Session C is still loading (no FlashHostHWND yet)

	mgr.mu.Lock()
	mgr.sessions = []*managedSession{
		{view: SessionView{ID: "sess_a", Stage: "online", Active: true}, shm: fcA},
		{view: SessionView{ID: "sess_b", Stage: "online", Active: false}, shm: fcB},
		{view: SessionView{ID: "sess_c", Stage: "loading", Active: false}, shm: fcC},
	}
	mgr.activeSessionID = "sess_a"
	mgr.mu.Unlock()

	// 1. Switching A -> B (both online) must hold outgoing A visible until WakeInactiveWorkers() releases it.
	if err := mgr.ActivateSession("sess_b"); err != nil {
		t.Fatalf("ActivateSession(sess_b): %v", err)
	}
	if !fcB.IsActive() || fcB.HoldVisible() {
		t.Fatalf("expected incoming B active=true hold=false, got active=%v hold=%v", fcB.IsActive(), fcB.HoldVisible())
	}
	if fcA.IsActive() || !fcA.HoldVisible() {
		t.Fatalf("expected outgoing A active=false hold=true during seamless handoff, got active=%v hold=%v", fcA.IsActive(), fcA.HoldVisible())
	}

	// 2. WakeInactiveWorkers releases HoldVisible on all non-active sessions.
	mgr.WakeInactiveWorkers()
	if fcA.HoldVisible() || fcB.HoldVisible() || fcC.HoldVisible() {
		t.Fatalf("expected WakeInactiveWorkers to clear HoldVisible on all sessions, got A=%v B=%v C=%v",
			fcA.HoldVisible(), fcB.HoldVisible(), fcC.HoldVisible())
	}

	// 3. Switching B -> C (loading session with FlashHostHWND == 0) must NOT hold B visible.
	if err := mgr.ActivateSession("sess_c"); err != nil {
		t.Fatalf("ActivateSession(sess_c): %v", err)
	}
	if fcB.HoldVisible() {
		t.Fatalf("expected outgoing B hold=false when switching to loading session without HWND")
	}

	// 4. Minimizing main shell (HostVisible=false) must immediately clear any active HoldVisible.
	if err := mgr.ActivateSession("sess_a"); err != nil {
		t.Fatalf("ActivateSession(sess_a): %v", err)
	}
	if !fcB.HoldVisible() {
		t.Fatalf("expected B hold=true during seamless switch to online A")
	}
	mgr.SyncStageLayout(StageLayoutInfo{MainHWND: 0x1234, HostVisible: false})
	if fcA.HoldVisible() || fcB.HoldVisible() || fcC.HoldVisible() {
		t.Fatalf("expected minimize (HostVisible=false) to clear HoldVisible immediately")
	}

	// 5. BeginShutdown must clear HoldVisible and broadcast ShutdownRequested to all sessions at once.
	fcA.SetHoldVisible(true)
	fcB.SetHoldVisible(true)
	mgr.BeginShutdown()
	for name, ch := range map[string]*worker.FrameChannel{"A": fcA, "B": fcB, "C": fcC} {
		if ch.HoldVisible() {
			t.Fatalf("expected BeginShutdown to clear HoldVisible on %s", name)
		}
		if !ch.ShutdownRequested() {
			t.Fatalf("expected BeginShutdown to mark ShutdownRequested on %s", name)
		}
	}
}

type mockDisclaimerHooks struct {
	countingHooks
	allow  bool
	called int
}

func (h *mockDisclaimerHooks) ConfirmSpeedDisclaimer(_ string) bool {
	h.called++
	return h.allow
}

func TestSpeedDisclaimerNativePromptAndPowerTableCustomAPI(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	srv, err := StartServer(mgr, nil)
	if err != nil {
		t.Fatalf("StartServer: %v", err)
	}
	defer srv.Close()
	cli := newShellAuthClient(srv)

	// 1. Without native hook, prompt_native falls back to 409 speed_disclaimer_required so Web UI modal can prompt.
	resp, err := cli.Post(srv.URL()+"/api/speed", "application/json",
		bytes.NewBufferString(`{"toggle":true,"prompt_native":true}`))
	if err != nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 without native hook, got err=%v resp=%v", err, resp)
	}
	_ = resp.Body.Close()

	// 2. With native hook returning false (user declined), returns 200 OK silently without enabling speed.
	hooks := &mockDisclaimerHooks{allow: false}
	mgr.SetHooks(hooks)
	resp2, err := cli.Post(srv.URL()+"/api/speed", "application/json",
		bytes.NewBufferString(`{"toggle":true,"prompt_native":true}`))
	if err != nil || resp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on declined native prompt, got err=%v resp=%v", err, resp2)
	}
	var pDeclined account.Preferences
	_ = json.NewDecoder(resp2.Body).Decode(&pDeclined)
	_ = resp2.Body.Close()
	if hooks.called != 1 || pDeclined.SpeedEnabled || pDeclined.SpeedDisclaimerAccepted {
		t.Fatalf("expected declined prompt to stay disabled, called=%d prefs=%+v", hooks.called, pDeclined)
	}

	// 3. With native hook returning true (user accepted), persists acceptance and enables speed immediately.
	hooks.allow = true
	resp3, err := cli.Post(srv.URL()+"/api/speed", "application/json",
		bytes.NewBufferString(`{"toggle":true,"prompt_native":true}`))
	if err != nil || resp3.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on accepted native prompt, got err=%v resp=%v", err, resp3)
	}
	var pAccepted account.Preferences
	_ = json.NewDecoder(resp3.Body).Decode(&pAccepted)
	_ = resp3.Body.Close()
	if hooks.called != 2 || !pAccepted.SpeedEnabled || !pAccepted.SpeedDisclaimerAccepted {
		t.Fatalf("expected accepted prompt to enable speed, called=%d prefs=%+v", hooks.called, pAccepted)
	}

	// 4. Revoking speed_disclaimer_accepted via /api/preferences immediately stops active speed.
	resp4, err := cli.Post(srv.URL()+"/api/preferences", "application/json",
		bytes.NewBufferString(`{"speed_disclaimer_accepted":false}`))
	if err != nil || resp4.StatusCode != http.StatusOK {
		t.Fatalf("revoke disclaimer failed: err=%v resp=%v", err, resp4)
	}
	var pRevoked account.Preferences
	_ = json.NewDecoder(resp4.Body).Decode(&pRevoked)
	_ = resp4.Body.Close()
	if pRevoked.SpeedDisclaimerAccepted || pRevoked.SpeedEnabled {
		t.Fatalf("expected revoke to disable speed, got %+v", pRevoked)
	}

	// 5. Power table customization via /api/preferences (override + custom + soft-hide + visual notify).
	beforeVisual := hooks.visualChangedCount
	ptResp, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{
		"power_table_overrides":{"65":{"id":"65","label":"65°自改","wind_note":"顺+逆-","powers":[16,23,29,34,39]}},
		"power_table_custom_methods":[{"id":"custom_demo","label":"定力45°","wind_note":"测试","powers":[12,20,28]}],
		"power_table_hidden_builtins":["70"],
		"power_table_methods":["70","65","custom_demo"]
	}`))
	if err != nil || ptResp.StatusCode != http.StatusOK {
		t.Fatalf("power table custom PATCH failed: err=%v resp=%v", err, ptResp)
	}
	var ptPrefs account.Preferences
	_ = json.NewDecoder(ptResp.Body).Decode(&ptPrefs)
	_ = ptResp.Body.Close()
	if hooks.visualChangedCount <= beforeVisual {
		t.Fatalf("expected visual prefs notification on power table customization")
	}
	if ptPrefs.PowerTableOverrides["65"].Label != "65°自改" || len(ptPrefs.PowerTableCustomMethods) != 1 {
		t.Fatalf("unexpected custom power table prefs: %+v", ptPrefs)
	}
	if len(ptPrefs.PowerTableHiddenBuiltins) != 1 || ptPrefs.PowerTableHiddenBuiltins[0] != "70" {
		t.Fatalf("unexpected hidden builtins: %+v", ptPrefs.PowerTableHiddenBuiltins)
	}
	if len(ptPrefs.PowerTableMethods) != 2 || ptPrefs.PowerTableMethods[0] != "65" || ptPrefs.PowerTableMethods[1] != "custom_demo" {
		t.Fatalf("hidden built-in 70 should be stripped from methods: %+v", ptPrefs.PowerTableMethods)
	}
	empty, err := cli.Post(srv.URL()+"/api/preferences", "application/json", bytes.NewBufferString(`{"power_table_methods":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	defer empty.Body.Close()
	if err := json.NewDecoder(empty.Body).Decode(&ptPrefs); err != nil || ptPrefs.PowerTableMethods == nil || len(ptPrefs.PowerTableMethods) != 0 {
		t.Fatalf("empty selection response: %v %v", ptPrefs.PowerTableMethods, err)
	}
	reopened, err := account.OpenStore(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Preferences().PowerTableMethods; got == nil || len(got) != 0 {
		t.Fatalf("empty selection lost after restart: %#v", got)
	}
}
