//go:build windows

package shell

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"ddt-hub/internal/account"
	"ddt-hub/internal/diaglog"
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/loading"
	"ddt-hub/internal/protocol"
	appruntime "ddt-hub/internal/runtime"
	"ddt-hub/internal/theme"
	"ddt-hub/internal/version"
	"ddt-hub/internal/worker"
)

const createNoWindowFlag = 0x08000000

// ErrSessionNotFound is returned when an operation targets a session ID that is no longer active.
var ErrSessionNotFound = errors.New("会话不存在")

// SessionView is the UI-facing snapshot of one running multi-account worker or channel browser-login instance.
type SessionView struct {
	TeamID               string `json:"team_id,omitempty"`
	Detached             bool   `json:"detached"`
	LoadingAccelMode     string `json:"loading_accel_mode,omitempty"` // fixed for the lifetime of the worker
	ID                   string `json:"id"`
	AccountID            string `json:"account_id"`
	Channel              string `json:"channel"`
	Username             string `json:"username"`
	Remark               string `json:"remark"`
	HasSecondaryPassword bool   `json:"has_secondary_password,omitempty"`
	ServerKey            string `json:"server_key"`
	ServerName           string `json:"server_name"`
	ServerShort          string `json:"server_short"`
	Stage                string `json:"stage"` // "browser_login" | "logging_in" | "resolving" | "loading" | "online" | "error"
	Error                string `json:"error,omitempty"`
	ErrorCode            string `json:"error_code,omitempty"`
	Muted                bool   `json:"muted"`
	Active               bool   `json:"active"`
	RoleNick             string `json:"role_nick,omitempty"`
	RoleGrade            int    `json:"role_grade,omitempty"`
	RoleFightPower       int64  `json:"role_fight_power,omitempty"`
	TCPKeyReady          bool   `json:"tcp_key_ready"`
	ChannelNo            int    `json:"channel_no,omitempty"`
	ChannelName          string `json:"channel_name,omitempty"`
	InRoom               bool   `json:"in_room"`
	InBattle             bool   `json:"in_battle"`
	RoomNo               int    `json:"room_no,omitempty"`
	DungeonName          string `json:"dungeon_name,omitempty"`
	Difficulty           string `json:"difficulty,omitempty"`
	RoomStarted          bool   `json:"room_started,omitempty"`
	ProSessionView
	StreamerSessionView
	Attention       string                   `json:"attention,omitempty"`        // "" | "my_turn"
	TurnCountdown   int                      `json:"turn_countdown,omitempty"`   // initial seconds for current turn
	TurnDeadlineMs  int64                    `json:"turn_deadline_ms,omitempty"` // unix ms when current turn expires
	SpeedEnabled    bool                     `json:"speed_enabled"`
	SpeedMultiplier float64                  `json:"speed_multiplier"`
	EffectiveSpeed  float64                  `json:"effective_speed"`
	Labyrinth       *protocol.LabyrinthState `json:"labyrinth,omitempty"`
	UnreadChatCount int                      `json:"unread_chat_count,omitempty"`
	UnreadChats     []protocol.ChatMessage   `json:"unread_chats,omitempty"`
}

type managedSession struct {
	detachedLayout   StageLayoutInfo
	view             SessionView
	roleID           string
	manualMuted      bool // preserved per-session mute preference when GlobalMute overrides audio
	speedEnabled     bool
	speedTarget      float64
	movieHost        string
	movieProxyPrefix string
	room             protocol.RoomState
	publicProfile    *protocol.PlayerProfileSummary
	mailSummary      *protocol.MailSummaryState
	publicUpdatedAt  time.Time
	unreadChats      []protocol.ChatMessage
	perf             *worker.WorkerPerfSnapshot
	shm              *worker.FrameChannel
	cmd              *exec.Cmd
	proSessionFields
	streamerSessionFields
	playmodSessionFields
}

func (ms *managedSession) clearLivePublicDataLocked(now time.Time) {
	if ms == nil {
		return
	}
	ms.publicProfile = nil
	ms.mailSummary = nil
	ms.view.Labyrinth = nil
	ms.view.TCPKeyReady = false
	ms.clearRoomFieldsLocked()
	ms.publicUpdatedAt = now.UTC()
}

func (ms *managedSession) clearRoomFieldsLocked() {
	if ms == nil {
		return
	}
	ms.room = protocol.RoomState{}
	ms.view.ChannelNo = 0
	ms.view.ChannelName = ""
	ms.view.InRoom = false
	ms.view.InBattle = false
	ms.view.RoomNo = 0
	ms.view.DungeonName = ""
	ms.view.Difficulty = ""
	ms.view.RoomStarted = false
	ms.view.Attention = ""
	ms.view.TurnCountdown = 0
	ms.view.TurnDeadlineMs = 0
}

// AppState is the single unified state payload pushed over SSE and returned by GET /api/state.
type AppState struct {
	Teams                  []account.Team                  `json:"teams"`
	AppVersion             string                          `json:"app_version,omitempty"`
	StateRev               uint64                          `json:"state_rev,omitempty"`
	CatalogRev             uint64                          `json:"catalog_rev"`
	Groups                 []account.Group                 `json:"groups"`
	Accounts               []account.AccountView           `json:"accounts"`
	Servers                []protocol.ClassicServerOption  `json:"servers"`
	Channels               []protocol.ChannelOption        `json:"channels"`
	Preferences            account.Preferences             `json:"preferences"`
	Runtime                appruntime.Status               `json:"runtime"`
	Sessions               []SessionView                   `json:"sessions"`
	ActiveSessionID        string                          `json:"active_session_id"`
	SessionOrderCustomized bool                            `json:"session_order_customized"`
	Theme                  theme.State                     `json:"theme"`
	LiveCapture            LiveCaptureStatus               `json:"live_capture"`
	PluginAPI              PluginAPIStatus                 `json:"plugin_api"`
	PostSetupNotice        *PostSetupNotice                `json:"post_setup_notice,omitempty"`
	PostMigrationNotice    *appruntime.PostMigrationStatus `json:"post_migration_notice,omitempty"`
	ProAppState
	StreamerAppState
}

// PostSetupNotice holds a one-time welcome banner shown after first-run cross-directory placement.
type PostSetupNotice struct {
	InstallDir string `json:"install_dir"`
	DataDir    string `json:"data_dir"`
}

// LiveCaptureStatus reports isolated live capture capability, fixed-size canvas status, and target state.
type LiveCaptureStatus struct {
	Supported       bool   `json:"supported"`
	Borderless      bool   `json:"borderless"`
	Running         bool   `json:"running"`
	Backend         string `json:"backend,omitempty"`
	CanvasReady     bool   `json:"canvas_ready"`
	CanvasTitle     string `json:"canvas_title,omitempty"`
	CanvasWidth     int    `json:"canvas_width,omitempty"`
	CanvasHeight    int    `json:"canvas_height,omitempty"`
	CursorActive    bool   `json:"cursor_active"`
	TargetSessionID string `json:"target_session_id,omitempty"`
	TargetLabel     string `json:"target_label,omitempty"`
	LockedSessionID string `json:"locked_session_id,omitempty"`
	CompatMode      bool   `json:"compat_mode"`
	CompatOverride  bool   `json:"compat_override,omitempty"`
	LastError       string `json:"last_error,omitempty"`
}

// AppStateLite is the compact SSE delta/lite projection that omits large groups/accounts slices
// when the catalog revision has not changed (or for auxiliary windows like Settings / PowerTable).
type AppStateLite struct {
	AppVersion             string                          `json:"app_version,omitempty"`
	StateRev               uint64                          `json:"state_rev,omitempty"`
	CatalogRev             uint64                          `json:"catalog_rev"`
	CatalogUnchanged       bool                            `json:"catalog_unchanged"`
	Servers                []protocol.ClassicServerOption  `json:"servers"`
	Channels               []protocol.ChannelOption        `json:"channels"`
	Preferences            account.Preferences             `json:"preferences"`
	Runtime                appruntime.Status               `json:"runtime"`
	Sessions               []SessionView                   `json:"sessions"`
	ActiveSessionID        string                          `json:"active_session_id"`
	SessionOrderCustomized bool                            `json:"session_order_customized"`
	Theme                  theme.State                     `json:"theme"`
	LiveCapture            LiveCaptureStatus               `json:"live_capture"`
	PluginAPI              PluginAPIStatus                 `json:"plugin_api"`
	PostSetupNotice        *PostSetupNotice                `json:"post_setup_notice,omitempty"`
	PostMigrationNotice    *appruntime.PostMigrationStatus `json:"post_migration_notice,omitempty"`
	ProAppState
	StreamerAppState
}

// Lite returns a compact copy of AppState without Groups and Accounts for high-frequency SSE updates.
func (st AppState) Lite() AppStateLite {
	return AppStateLite{
		AppVersion:             st.AppVersion,
		StateRev:               st.StateRev,
		CatalogRev:             st.CatalogRev,
		CatalogUnchanged:       true,
		Servers:                st.Servers,
		Channels:               st.Channels,
		Preferences:            st.Preferences,
		Runtime:                st.Runtime,
		Sessions:               st.Sessions,
		ActiveSessionID:        st.ActiveSessionID,
		SessionOrderCustomized: st.SessionOrderCustomized,
		Theme:                  st.Theme,
		LiveCapture:            st.LiveCapture,
		PluginAPI:              st.PluginAPI,
		PostSetupNotice:        st.PostSetupNotice,
		PostMigrationNotice:    st.PostMigrationNotice,
		ProAppState:            st.ProAppState,
		StreamerAppState:       st.StreamerAppState,
	}
}

// StageLayoutInfo holds physical screen geometry of mainHWND and the centered 5:3 game stage.
type StageLayoutInfo struct {
	MainHWND    uintptr
	HostVisible bool
	MainLeft    int32
	MainTop     int32
	MainRight   int32
	MainBottom  int32
	StageX      int32
	StageY      int32
	StageW      int32
	StageH      int32
}

// ShellHooks bridges the Manager to the native Win32/WebView2 host window.
type ShellHooks interface {
	OnActiveChannelChanged(ch *worker.FrameChannel, activeView *SessionView, focusStage bool)
	OnSessionStateUpdated()
	OnSidebarLayoutChanged(widthDIP int, collapsed bool)
	OnVisualPrefsChanged()
	OnThemeChanged(st theme.State)
	OnLiveCaptureFrame()
	OnLiveCaptureConfigChanged()
	ApplyWindowPreset(preset string)
	OpenSettingsWindow(tab string)
	PickOCXFile() (string, error)
	PickWallpaperFile() (string, error)
	PickThemeCSSFile() (string, error)
	PickTangoConfigFile() (string, error)
	PickDataDirFolder(initialDir string) (string, error)
	SaveErrorLogFile(defaultName string) (string, error)
	StageScreenLayout() StageLayoutInfo
	RequestCloseWindow()
	MinimizeToTray()
	ForceCloseWindow()
	CancelCloseConfirm()
	OpenChannelBrowser(req ChannelBrowserRequest)
	ReloadChannelBrowser(sessionID, entryURL string)
	CloseChannelBrowser(sessionID string)
	CloseChannelBrowserSync(sessionID string, clearCookies bool)
	OpenRechargeWindow(req RechargeWindowRequest)
}

// ErrSpeedDisclaimerRequired is returned when an API call attempts to enable
// manual speed control before the user has acknowledged the compliance notice.
var ErrSpeedDisclaimerRequired = errors.New("首次使用变速功能前，请先阅读并确认风险提示")

// speedDisclaimerHook is an optional hook implemented by native desktop hosts
// to prompt the user when speed is triggered from a native hotkey or detached titlebar.
type speedDisclaimerHook interface {
	ConfirmSpeedDisclaimer(sessionID string) bool
}

var procShowWindowAsyncShell = modUser32.NewProc("ShowWindowAsync")

func wakeWorkerHost(ch *worker.FrameChannel) {
	if ch == nil {
		return
	}
	if hostHWND := ch.FlashHostHWND(); hostHWND != 0 {
		procPostMessageW.Call(hostHWND, flashhost.WmHostSyncLayout, 0, 0)
	}
}

func hideWorkerHostAsync(ch *worker.FrameChannel) {
	if ch == nil {
		return
	}
	if hostHWND := ch.FlashHostHWND(); hostHWND != 0 {
		procShowWindowAsyncShell.Call(hostHWND, swHide)
	}
}

// BeginShutdown asynchronously hides all visible Flash worker windows and the tucked live-canvas
// window and broadcasts shutdown to every worker in parallel. Safe to call directly on mainHWND's
// WM_CLOSE UI thread so the main window, Flash stages, and live canvas vanish together in 1 frame.
func (m *Manager) BeginShutdown() {
	if m == nil {
		return
	}
	m.TryBeginExitAction(ExitActionClosing)
	m.mu.RLock()
	list := append([]*managedSession(nil), m.sessions...)
	m.mu.RUnlock()

	for _, ms := range list {
		if ms != nil && ms.shm != nil {
			ms.shm.SetHoldVisible(false)
			ms.shm.RequestShutdown()
			hideWorkerHostAsync(ms.shm)
			wakeWorkerHost(ms.shm)
		}
	}
	if m.liveCanvas != nil {
		if ch := m.liveCanvas.Channel(); ch != nil {
			ch.RequestShutdown()
		}
	}
}

// Manager coordinates the account store, multi-process Flash workers, and live SSE state fan-out.
type Manager struct {
	teamLaunchMu sync.Mutex
	desktop      atomic.Pointer[Window]
	store        *account.Store
	job          *worker.ProcessJob
	authToken    string
	uiAuthToken  string
	exePath      string
	turnSound    *turnSoundPlayer
	themeMgr     *theme.Manager
	chatAlert    *chatAlertState
	proManagerFields
	playmodManagerFields

	mu                         sync.RWMutex
	reportURL                  string
	assetCache                 *protocol.SharedAssetCache
	assetCacheBaseURL          string
	rtStatus                   appruntime.Status
	sessions                   []*managedSession
	sessionsManualOrder        bool
	manualAccountOrder         []string
	launchingAccounts          map[string]chan struct{}
	activeSessionID            string // focused account (including independent windows)
	dockedSessionID            string // account occupying the main stage
	recentlyClosedAccounts     []string
	liveCaptureLockedSessionID string
	liveCaptureCompatOverride  *bool
	lastStageLayout            StageLayoutInfo
	liveCanvas                 *liveCanvasHost
	labyrinthSiteURL           string
	postSetupNotice            *PostSetupNotice
	postMigrationNotice        *appruntime.PostMigrationStatus
	hooks                      ShellHooks

	broadcastMu        sync.Mutex
	stateRev           atomic.Uint64
	publicRev          atomic.Uint64
	pluginControlMu    sync.Mutex // serialize listener changes and discovery file writes
	pluginAPI          *pluginAPIServer
	pluginAPIErr       string
	shellPerf          shellPerfTracker
	cliStoreOverride   string
	exitAction         atomic.Int32
	cleaningOldDataDir atomic.Bool

	sseStaticMu         sync.Mutex
	sseStaticCatalogRev uint64
	sseStaticSrvCount   int
	sseStaticChCount    int
	sseServersJSON      json.RawMessage
	sseChannelsJSON     json.RawMessage
	turboCacheOnce      sync.Once
	cacheInitWG         sync.WaitGroup
	closing             bool

	subMu       sync.RWMutex
	subscribers map[chan *StateBroadcast]struct{}
}

func NewManager(store *account.Store) (*Manager, error) {
	job, err := worker.NewProcessJob()
	if err != nil {
		log.Printf("[shell] WARN CreateJobObject failed (workers will still be cleaned on normal exit): %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("resolve executable path: %w", err)
	}
	var tokBytes [32]byte
	_, _ = rand.Read(tokBytes[:])
	var uiTokBytes [32]byte
	_, _ = rand.Read(uiTokBytes[:])

	rt := appruntime.EnsureRuntimeWithPreference(store.Preferences().FlashOCXPath)
	m := &Manager{
		store:             store,
		job:               job,
		authToken:         hex.EncodeToString(tokBytes[:]),
		uiAuthToken:       hex.EncodeToString(uiTokBytes[:]),
		exePath:           exe,
		rtStatus:          rt,
		sessions:          make([]*managedSession, 0),
		launchingAccounts: make(map[string]chan struct{}),
		subscribers:       make(map[chan *StateBroadcast]struct{}),
	}
	m.stateRev.Store(1)
	m.publicRev.Store(1)
	m.shellPerf.InitBaseline()
	m.liveCanvas = newLiveCanvasHost(m.BroadcastState)
	if strings.TrimSpace(os.Getenv("DDTHUB_DISABLE_ASSET_CACHE")) != "1" {
		cacheRoot := filepath.Join(filepath.Dir(store.Path()), "cache")
		m.assetCache = protocol.NewSharedAssetCacheWithOptions(protocol.SharedAssetCacheOptions{
			DiskDir: filepath.Join(cacheRoot, "game_assets"), DeferDiskInit: true,
		})
		m.assetCache.SetTraceEnabled(store.Preferences().PerfTelemetryEnabled)
	}
	m.turnSound = newTurnSoundPlayer(filepath.Join(filepath.Dir(store.Path()), "cache"))
	m.chatAlert = newChatAlertState()
	themesDir := filepath.Join(filepath.Dir(store.Path()), "themes")
	m.themeMgr = theme.NewManager(themesDir, store.Preferences().ThemeID, nil, nil)
	if activeID := m.themeMgr.State().ActiveID; activeID != store.Preferences().ThemeID {
		_, _ = store.UpdatePreferences(func(p *account.Preferences) {
			p.ThemeID = activeID
		})
	}
	m.themeMgr.SetCallbacks(func(themeID string) {
		_, _ = m.store.UpdatePreferences(func(p *account.Preferences) {
			p.ThemeID = themeID
		})
	}, func() {
		m.notifyThemeChanged()
	})
	m.initPro(rt)
	m.initPlaymodManager()
	m.initPluginAPI()
	return m, nil
}

func (m *Manager) SetHooks(h ShellHooks) {
	m.mu.Lock()
	m.hooks = h
	w, _ := h.(*Window)
	m.desktop.Store(w)
	m.mu.Unlock()
}

func (m *Manager) SetReportURL(u string) {
	m.mu.Lock()
	m.reportURL = u
	m.mu.Unlock()
}

func (m *Manager) AssetCache() *protocol.SharedAssetCache {
	if m == nil {
		return nil
	}
	return m.assetCache
}

func cacheInUseOrSelected(sessions []SessionView, mode string) bool {
	if loading.For(mode).LoginXML {
		return true
	}
	for _, s := range sessions {
		if s.LoadingAccelMode != "" && loading.For(s.LoadingAccelMode).LoginXML {
			return true
		}
	}
	return false
}

func (m *Manager) SetAssetCacheBaseURL(u string) {
	m.mu.Lock()
	m.assetCacheBaseURL = strings.TrimRight(strings.TrimSpace(u), "/")
	m.mu.Unlock()
}

func (m *Manager) workerCacheURL(mode string) string {
	p := loading.For(mode)
	if !p.LoginXML || m.assetCache == nil {
		return ""
	}
	m.mu.RLock()
	if m.closing || m.assetCacheBaseURL == "" {
		m.mu.RUnlock()
		return ""
	}
	prefix := m.assetCacheBaseURL
	m.cacheInitWG.Add(1)
	m.mu.RUnlock()
	defer m.cacheInitWG.Done()
	// Creating the disk index and reading the capability file must not
	// hold the manager lock while other accounts are playing.
	url := prefix + "/" + m.assetCache.Token()
	if p.GameAssets {
		m.turboCacheOnce.Do(func() {
			m.cacheInitWG.Add(1)
			go func() {
				defer m.cacheInitWG.Done()
				m.assetCache.WarmDisplayImages()
				cacheRoot := filepath.Join(filepath.Dir(m.store.Path()), "cache")
				removed, failed, freed, skipped := protocol.RunLegacyLoopbackSOLGCOnce(
					defaultFlashSharedObjectsRoot(), filepath.Join(cacheRoot, ".sol_gc_v1"),
				)
				if !skipped && (removed > 0 || failed > 0) {
					recordDiagEvent("[cache] legacy loopback SOL GC removed=%d failed=%d freed=%.2fMB", removed, failed, float64(freed)/1024/1024)
				}
				if n := purgeLoopbackWinINetAssetCache(url); n > 0 {
					recordDiagEvent("[cache] purged %d stale WinINet loopback asset cache entries", n)
				}
			}()
		})
	}
	return url
}

func (m *Manager) AuthToken() string { return m.authToken }

func (m *Manager) UIAuthToken() string { return m.uiAuthToken }

func (m *Manager) Store() *account.Store { return m.store }

func (m *Manager) SessionCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.sessions)
}

func (m *Manager) HasSession(sessionID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ms := range m.sessions {
		if ms.view.ID == sessionID {
			return true
		}
	}
	return false
}

func (m *Manager) ActiveSessionSummary() (sessionID, stage string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ms := range m.sessions {
		if ms.view.ID == m.activeSessionID {
			return ms.view.ID, ms.view.Stage
		}
	}
	return "", ""
}

func (m *Manager) RuntimeStatus() appruntime.Status {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.rtStatus
}

func (m *Manager) RefreshRuntime() appruntime.Status {
	st := appruntime.EnsureRuntimeWithPreference(m.store.Preferences().FlashOCXPath)
	m.mu.Lock()
	m.rtStatus = st
	m.mu.Unlock()
	m.BroadcastState()
	return st
}

func (m *Manager) bumpPublicRev() {
	if m == nil {
		return
	}
	m.publicRev.Add(1)
}

// Close shuts down all worker processes cleanly and releases shared memory & Job Object.
func (m *Manager) Close() {
	m.TryBeginExitAction(ExitActionClosing)
	m.closePlaymodManager()
	m.mu.Lock()
	m.closing = true
	list := append([]*managedSession(nil), m.sessions...)
	m.sessions = nil
	m.sessionsManualOrder = false
	m.manualAccountOrder = nil
	m.activeSessionID = ""
	m.liveCaptureLockedSessionID = ""
	hooks := m.hooks
	m.mu.Unlock()
	m.bumpPublicRev()
	m.pluginControlMu.Lock()
	m.stopPluginAPI()
	m.pluginControlMu.Unlock()

	if m.liveCanvas != nil {
		m.liveCanvas.Stop()
	}

	if m.turnSound != nil {
		m.turnSound.Close()
	}
	if m.chatAlert != nil {
		m.chatAlert.close()
	}
	if m.themeMgr != nil {
		m.themeMgr.Close()
	}
	m.closeProBeforeWorkers()
	if hooks != nil {
		hooks.OnActiveChannelChanged(nil, nil, false)
	}
	if len(list) > 0 {
		var wg sync.WaitGroup
		wg.Add(len(list))
		for _, ms := range list {
			go func(sess *managedSession) {
				defer wg.Done()
				terminateSession(sess)
			}(ms)
		}
		wg.Wait()
	}
	m.cacheInitWG.Wait()
	if m.assetCache != nil {
		m.assetCache.FlushDiskWrites()
	}
	if m.job != nil {
		m.job.Close()
	}
	m.closeProAfterWorkers()
}

func terminateSession(ms *managedSession) {
	if ms == nil {
		return
	}
	if ms.shm != nil {
		ms.shm.SetHoldVisible(false)
		ms.shm.RequestShutdown()
		hideWorkerHostAsync(ms.shm)
		wakeWorkerHost(ms.shm)
	}
	if ms.cmd != nil && ms.cmd.Process != nil {
		done := make(chan struct{})
		go func() {
			_ = ms.cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(1200 * time.Millisecond):
			_ = ms.cmd.Process.Kill()
			<-done
		}
	}
	if ms.shm != nil {
		ms.shm.Close()
		ms.shm = nil
	}
}

// BackdropSessionInfo is a zero-allocation snapshot of the active session's stage/status
// used by mainHWND WM_PAINT without cloning accounts, groups, or full AppState.
type BackdropSessionInfo struct {
	HasActive   bool
	Remark      string
	RoleNick    string
	Username    string
	ServerShort string
	Stage       string
	Error       string
	ErrorCode   string
}

func backdropDisplayLabel(info BackdropSessionInfo) string {
	if s := strings.TrimSpace(info.Remark); s != "" {
		return s
	}
	if s := strings.TrimSpace(info.RoleNick); s != "" {
		return s
	}
	return strings.TrimSpace(info.Username)
}

func (m *Manager) ActiveBackdropInfo() BackdropSessionInfo {
	m.mu.RLock()
	activeID := m.dockedIDLocked()
	if activeID != "" {
		for _, ms := range m.sessions {
			if ms.view.ID == activeID {
				info := BackdropSessionInfo{
					HasActive:   true,
					Remark:      ms.view.Remark,
					RoleNick:    ms.view.RoleNick,
					Username:    ms.view.Username,
					ServerShort: ms.view.ServerShort,
					Stage:       ms.view.Stage,
					Error:       ms.view.Error,
					ErrorCode:   ms.view.ErrorCode,
				}
				m.mu.RUnlock()
				return info
			}
		}
	}
	m.mu.RUnlock()
	return BackdropSessionInfo{}
}

func (m *Manager) snapshotSessionsLocked() (appruntime.Status, string, bool, []SessionView) {
	rt := m.rtStatus
	activeID := m.activeSessionID
	orderCustomized := m.sessionsManualOrder
	nowMs := time.Now().UnixMilli()
	sessViews := make([]SessionView, len(m.sessions))
	for i, ms := range m.sessions {
		v := ms.view
		if ms.view.Labyrinth != nil {
			cpLab := ms.view.Labyrinth.Clone()
			v.Labyrinth = &cpLab
		}
		if len(ms.unreadChats) > 0 {
			v.UnreadChats = append([]protocol.ChatMessage(nil), ms.unreadChats...)
		}
		cloneStreamerSessionView(&ms.view, &v)
		v.Active = (v.ID == activeID)
		if v.Attention == "my_turn" && v.TurnDeadlineMs > 0 && nowMs > v.TurnDeadlineMs+3000 {
			v.Attention = ""
			v.TurnCountdown = 0
			v.TurnDeadlineMs = 0
		}
		sessViews[i] = v
	}
	return rt, activeID, orderCustomized, sessViews
}

// State builds a thread-safe full snapshot for REST and initial/catalog-changed SSE consumers.
func (m *Manager) State() AppState {
	rev := m.stateRev.Load()
	snap := m.store.Snapshot()
	m.mu.RLock()
	rt, activeID, orderCustomized, sessViews := m.snapshotSessionsLocked()
	var setupNotice *PostSetupNotice
	if m.postSetupNotice != nil {
		cp := *m.postSetupNotice
		setupNotice = &cp
	}
	var migrationNotice *appruntime.PostMigrationStatus
	if m.postMigrationNotice != nil {
		cp := *m.postMigrationNotice
		migrationNotice = &cp
	}
	m.mu.RUnlock()

	st := AppState{
		AppVersion:             version.Current(),
		StateRev:               rev,
		CatalogRev:             snap.CatalogRev,
		Groups:                 snap.Groups,
		Teams:                  snap.Teams,
		Accounts:               snap.Accounts,
		Servers:                snap.Servers,
		Channels:               snap.Channels,
		Preferences:            snap.Preferences,
		Runtime:                rt,
		Sessions:               sessViews,
		ActiveSessionID:        activeID,
		SessionOrderCustomized: orderCustomized,
		Theme:                  m.themeMgr.State(),
		LiveCapture:            m.LiveCaptureState(),
		PluginAPI:              m.PluginAPIStatus(),
		PostSetupNotice:        setupNotice,
		PostMigrationNotice:    migrationNotice,
	}
	m.fillProAppState(&st.ProAppState, st.Runtime.HasBuiltinOCX, len(st.Accounts), len(st.Groups))
	m.fillStreamerAppState(&st.StreamerAppState)
	return st
}

// StateLite builds a compact AppStateLite without cloning or sorting Groups/Accounts.
func (m *Manager) StateLite() AppStateLite {
	rev := m.stateRev.Load()
	snap := m.store.LiteSnapshot()
	m.mu.RLock()
	rt, activeID, orderCustomized, sessViews := m.snapshotSessionsLocked()
	var setupNotice *PostSetupNotice
	if m.postSetupNotice != nil {
		cp := *m.postSetupNotice
		setupNotice = &cp
	}
	var migrationNotice *appruntime.PostMigrationStatus
	if m.postMigrationNotice != nil {
		cp := *m.postMigrationNotice
		migrationNotice = &cp
	}
	m.mu.RUnlock()

	st := AppStateLite{
		AppVersion:             version.Current(),
		StateRev:               rev,
		CatalogRev:             snap.CatalogRev,
		CatalogUnchanged:       true,
		Servers:                snap.Servers,
		Channels:               snap.Channels,
		Preferences:            snap.Preferences,
		Runtime:                rt,
		Sessions:               sessViews,
		ActiveSessionID:        activeID,
		SessionOrderCustomized: orderCustomized,
		Theme:                  m.themeMgr.State(),
		LiveCapture:            m.LiveCaptureState(),
		PluginAPI:              m.PluginAPIStatus(),
		PostSetupNotice:        setupNotice,
		PostMigrationNotice:    migrationNotice,
	}
	m.fillProAppState(&st.ProAppState, st.Runtime.HasBuiltinOCX, snap.AccountCount, snap.GroupCount)
	m.fillStreamerAppState(&st.StreamerAppState)
	return st
}

// StateBroadcast shares a single lazy JSON serialization across all concurrent SSE subscribers.
type StateBroadcast struct {
	mgr        *Manager
	StateRev   uint64
	CatalogRev uint64
	lite       AppStateLite

	liteOnce  sync.Once
	liteFrame []byte
	fullOnce  sync.Once
	fullFrame []byte
}

func marshalSSEStateFrame(payload any) []byte {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil
	}
	const prefix = "event: state\ndata: "
	const suffix = "\n\n"
	buf := make([]byte, 0, len(prefix)+len(raw)+len(suffix))
	buf = append(buf, prefix...)
	buf = append(buf, raw...)
	buf = append(buf, suffix...)
	return buf
}

type appStateLiteWire struct {
	AppVersion             string                          `json:"app_version,omitempty"`
	StateRev               uint64                          `json:"state_rev,omitempty"`
	CatalogRev             uint64                          `json:"catalog_rev"`
	CatalogUnchanged       bool                            `json:"catalog_unchanged"`
	Servers                json.RawMessage                 `json:"servers"`
	Channels               json.RawMessage                 `json:"channels"`
	Preferences            account.Preferences             `json:"preferences"`
	Runtime                appruntime.Status               `json:"runtime"`
	Sessions               []SessionView                   `json:"sessions"`
	ActiveSessionID        string                          `json:"active_session_id"`
	SessionOrderCustomized bool                            `json:"session_order_customized"`
	Theme                  theme.State                     `json:"theme"`
	LiveCapture            LiveCaptureStatus               `json:"live_capture"`
	PluginAPI              PluginAPIStatus                 `json:"plugin_api"`
	PostSetupNotice        *PostSetupNotice                `json:"post_setup_notice,omitempty"`
	PostMigrationNotice    *appruntime.PostMigrationStatus `json:"post_migration_notice,omitempty"`
	ProAppState
	StreamerAppState
}

func (m *Manager) cachedStaticSSEArrays(catalogRev uint64, servers []protocol.ClassicServerOption, channels []protocol.ChannelOption) (json.RawMessage, json.RawMessage) {
	if m == nil {
		return nil, nil
	}
	m.sseStaticMu.Lock()
	defer m.sseStaticMu.Unlock()
	if m.sseServersJSON != nil && m.sseChannelsJSON != nil &&
		m.sseStaticCatalogRev == catalogRev &&
		m.sseStaticSrvCount == len(servers) &&
		m.sseStaticChCount == len(channels) {
		return m.sseServersJSON, m.sseChannelsJSON
	}
	srvRaw, err1 := json.Marshal(servers)
	chRaw, err2 := json.Marshal(channels)
	if err1 != nil || err2 != nil {
		return nil, nil
	}
	m.sseStaticCatalogRev = catalogRev
	m.sseStaticSrvCount = len(servers)
	m.sseStaticChCount = len(channels)
	m.sseServersJSON = json.RawMessage(srvRaw)
	m.sseChannelsJSON = json.RawMessage(chRaw)
	return m.sseServersJSON, m.sseChannelsJSON
}

// LiteSSEFrame returns the shared pre-formatted SSE frame for lite/delta-unchanged subscribers,
// reusing pre-marshaled JSON slices for static Servers and Channels to avoid per-broadcast reflection.
func (b *StateBroadcast) LiteSSEFrame() []byte {
	b.liteOnce.Do(func() {
		if b.mgr != nil {
			if srvRaw, chRaw := b.mgr.cachedStaticSSEArrays(b.lite.CatalogRev, b.lite.Servers, b.lite.Channels); srvRaw != nil && chRaw != nil {
				wire := appStateLiteWire{
					AppVersion:             b.lite.AppVersion,
					StateRev:               b.lite.StateRev,
					CatalogRev:             b.lite.CatalogRev,
					CatalogUnchanged:       b.lite.CatalogUnchanged,
					Servers:                srvRaw,
					Channels:               chRaw,
					Preferences:            b.lite.Preferences,
					Runtime:                b.lite.Runtime,
					Sessions:               b.lite.Sessions,
					ActiveSessionID:        b.lite.ActiveSessionID,
					SessionOrderCustomized: b.lite.SessionOrderCustomized,
					Theme:                  b.lite.Theme,
					LiveCapture:            b.lite.LiveCapture,
					PluginAPI:              b.lite.PluginAPI,
					PostSetupNotice:        b.lite.PostSetupNotice,
					PostMigrationNotice:    b.lite.PostMigrationNotice,
					ProAppState:            b.lite.ProAppState,
					StreamerAppState:       b.lite.StreamerAppState,
				}
				b.liteFrame = marshalSSEStateFrame(wire)
				return
			}
		}
		b.liteFrame = marshalSSEStateFrame(b.lite)
	})
	return b.liteFrame
}

// FullSSEFrame lazily builds and caches the full SSE frame only when a subscriber requires
// updated Groups/Accounts due to a CatalogRev change.
func (b *StateBroadcast) FullSSEFrame() []byte {
	b.fullOnce.Do(func() {
		if b.mgr != nil {
			st := b.mgr.State()
			if st.StateRev < b.StateRev {
				st.StateRev = b.StateRev
			}
			b.fullFrame = marshalSSEStateFrame(st)
		}
	})
	return b.fullFrame
}

// CurrentStateRev returns the latest monotonic state revision stamped on broadcasts.
func (m *Manager) CurrentStateRev() uint64 {
	return m.stateRev.Load()
}

func (m *Manager) Subscribe() (<-chan *StateBroadcast, func()) {
	ch := make(chan *StateBroadcast, 16)
	m.subMu.Lock()
	m.subscribers[ch] = struct{}{}
	m.subMu.Unlock()
	return ch, func() {
		m.subMu.Lock()
		delete(m.subscribers, ch)
		m.subMu.Unlock()
		close(ch)
	}
}

func (m *Manager) BroadcastState() {
	m.shellPerf.IncSSEBroadcast()
	m.queueDetachedRefresh()
	m.broadcastMu.Lock()
	m.subMu.RLock()
	hasSubs := len(m.subscribers) > 0
	m.subMu.RUnlock()
	if !hasSubs {
		m.stateRev.Add(1)
		m.broadcastMu.Unlock()
		m.notifyExtPro()
		return
	}

	lite := m.StateLite()
	rev := m.stateRev.Add(1)
	lite.StateRev = rev
	frame := &StateBroadcast{
		mgr:        m,
		StateRev:   rev,
		CatalogRev: lite.CatalogRev,
		lite:       lite,
	}
	m.subMu.RLock()
	for ch := range m.subscribers {
		select {
		case ch <- frame:
		default:
			// Drop stale frame if consumer is behind, push latest
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- frame:
			default:
			}
		}
	}
	m.subMu.RUnlock()
	m.broadcastMu.Unlock()
	m.notifyExtPro()
}

// LaunchAccount starts a new isolated worker process or browser-login view for accountID, or activates it if already running.
func (m *Manager) LaunchAccount(accountID string, focus bool) (*SessionView, error) {
	return m.launchAccount(accountID, focus, nil, "", nil)
}

// A mode change requires a new worker. Carry only user controls across this
// boundary, never a previous worker's effective boost or gameplay state.
type reloadControls struct {
	detached     bool
	manualMuted  bool
	speedEnabled bool
	speedTarget  float64
	teamID       string
}

type launchOutcome struct {
	existing    bool
	transferred bool
}

func (m *Manager) launchAccount(accountID string, focus bool, previous *reloadControls, teamID string, outcome *launchOutcome) (*SessionView, error) {
	if previous != nil && previous.teamID != "" {
		// Keep restart ownership synchronized with team membership edits.
		m.teamLaunchMu.Lock()
		defer m.teamLaunchMu.Unlock()
		for _, team := range m.store.Teams() {
			if team.ID == previous.teamID {
				for _, id := range team.AccountIDs {
					if id == accountID {
						teamID = previous.teamID
						break
					}
				}
				break
			}
		}
	}
	if err := m.checkLaunchAllowedPro(); err != nil {
		return nil, err
	}
	// Prevent duplicate or concurrent overlapping launches of the same account.
	for {
		m.mu.Lock()
		for _, ms := range m.sessions {
			if ms.view.AccountID == accountID && ms.view.Stage != "error" {
				sid := ms.view.ID
				// A delayed single login (including an online check) or a
				// restart must not reclaim a session a newer group has started.
				changed := outcome != nil && teamID != "" && ms.view.TeamID != teamID
				if outcome != nil {
					outcome.existing = true
					outcome.transferred = changed
				}
				if changed {
					ms.view.TeamID = teamID
				}
				v := ms.view
				m.mu.Unlock()
				if changed {
					m.BroadcastState()
				}
				if focus {
					_ = m.ActivateSession(sid)
				}
				return &v, nil
			}
		}
		if inflight, busy := m.launchingAccounts[accountID]; busy {
			m.mu.Unlock()
			<-inflight
			continue
		}
		doneCh := make(chan struct{})
		m.launchingAccounts[accountID] = doneCh
		rt := m.rtStatus
		m.mu.Unlock()

		defer func() {
			m.mu.Lock()
			delete(m.launchingAccounts, accountID)
			m.mu.Unlock()
			close(doneCh)
		}()

		if !rt.OCXReady || rt.OCXPath == "" {
			rt = m.RefreshRuntime()
		}
		if !rt.OCXReady || rt.OCXPath == "" {
			var rtErr error
			rt, rtErr = m.ensureLaunchRuntimeEdition(rt)
			if rtErr != nil {
				return nil, rtErr
			}
		}
		break
	}
	m.mu.RLock()
	reportURL := m.reportURL
	hooks := m.hooks
	m.mu.RUnlock()

	resolved, err := m.store.ResolveLaunchCredentials(accountID)
	if err != nil {
		return nil, err
	}
	accView := resolved.Account
	prefs := m.store.Preferences()

	var idBytes [5]byte
	_, _ = rand.Read(idBytes[:])
	sessID := "sess_" + hex.EncodeToString(idBytes[:])

	manualMuted := prefs.AudioFollow && !focus
	sessSpeedTarget := account.NormalizeSpeedValue(prefs.SpeedMultiplier)
	sessSpeedEnabled := prefs.SpeedEnabled && prefs.SpeedScope != "active"
	if previous != nil {
		if previous.detached {
			prefs.HomeLayout = "launchpad"
		}
		if !prefs.AudioFollow {
			manualMuted = previous.manualMuted
		}
		if prefs.SpeedScope == "active" && previous.speedTarget > 0 {
			sessSpeedEnabled, sessSpeedTarget = previous.speedEnabled, previous.speedTarget
		}
	}
	initialMuted := prefs.GlobalMute || manualMuted
	effSpeed := 1.0
	if sessSpeedEnabled {
		effSpeed = sessSpeedTarget
	}

	// Browser-login channel path (e.g. Tencent QQ Game Hall Classic):
	// embed isolated per-account WebView2 on the right stage first, then seamlessly hand off to native Flash 19.
	if resolved.Channel.AuthMode == protocol.AuthModeBrowserLogin {
		ms := &managedSession{
			view: SessionView{
				TeamID:               teamID,
				ID:                   sessID,
				Detached:             prefs.HomeLayout == "launchpad",
				AccountID:            accView.ID,
				Channel:              resolved.Channel.ID,
				Username:             accView.Username,
				Remark:               accView.Remark,
				HasSecondaryPassword: accView.HasSecondaryPassword,
				ServerKey:            resolved.ServerKey,
				ServerName:           resolved.ServerName,
				ServerShort:          resolved.ServerShort,
				Stage:                "browser_login",
				Muted:                initialMuted,
				Active:               focus,
				RoleNick:             accView.RoleNick,
				RoleGrade:            accView.RoleGrade,
				RoleFightPower:       accView.RoleFightPower,
				SpeedEnabled:         sessSpeedEnabled,
				SpeedMultiplier:      sessSpeedTarget,
				EffectiveSpeed:       effSpeed,
			},
			manualMuted:  manualMuted,
			speedEnabled: sessSpeedEnabled,
			speedTarget:  sessSpeedTarget,
		}
		ms.markLaunchedNowPro()

		rank := buildAccountOrderRank(m.store.Snapshot())
		m.mu.Lock()
		kept := m.sessions[:0]
		for _, old := range m.sessions {
			if old.view.AccountID == accountID && old.view.Stage == "error" {
				oldID := old.view.ID
				if hooks != nil {
					hooks.CloseChannelBrowser(oldID)
				}
				go terminateSession(old)
				continue
			}
			kept = append(kept, old)
		}
		m.sessions = append(kept, ms)
		m.sortSessionsLocked(rank)
		ms.publicUpdatedAt = time.Now().UTC()
		becomesActive := focus || m.activeSessionID == ""
		if becomesActive {
			m.activeSessionID = sessID
			m.syncActiveAndAudioLocked(prefs.GlobalMute, prefs.AudioFollow, focus)
		}
		v := ms.view
		m.mu.Unlock()
		m.bumpPublicRev()

		req := m.buildChannelBrowserRequest(sessID, resolved, becomesActive)
		resolved.Password = ""

		m.syncEditionSessionContext()
		m.notifyActiveHooks(becomesActive)
		m.BroadcastState()
		if hooks != nil {
			hooks.OpenChannelBrowser(req)
		}
		return &v, nil
	}

	return m.launchDirectSessionPro(
		accountID,
		accView,
		resolved,
		prefs,
		sessID,
		reportURL,
		teamID,
		hooks,
		focus,
		manualMuted,
		initialMuted,
		sessSpeedEnabled,
		sessSpeedTarget,
		effSpeed,
	)
}

func (m *Manager) buildChannelBrowserRequest(sessionID string, resolved account.ResolvedCredentials, active bool) ChannelBrowserRequest {
	return ChannelBrowserRequest{
		SessionID:  sessionID,
		AccountID:  resolved.Account.ID,
		Channel:    resolved.Channel.ID,
		EntryURL:   resolved.PlayURL,
		ProfileDir: ChannelProfileDir(filepath.Dir(m.store.Path()), resolved.Account.ID),
		Username:   resolved.Account.Username,
		Password:   resolved.Password,
		Active:     active,
	}
}

func (m *Manager) startWorkerSubprocess(
	sessID, reportURL string,
	prefs account.Preferences,
	hooks ShellHooks,
	active bool,
	initialMuted bool,
	effSpeed float64,
	payload worker.LaunchPayload,
) (*worker.FrameChannel, *exec.Cmd, *workerOutputCapture, error) {
	shmName := fmt.Sprintf("Local\\DDTHub_%d_%s", os.Getpid(), sessID)
	fc, err := worker.CreateFrameChannel(shmName)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("创建共享内存失败: %w", err)
	}

	fc.SetActive(active && prefs.HomeLayout != "launchpad")
	fc.SetFlashQuality(worker.FlashQualityCode(prefs.FlashQuality))
	fc.SetBackgroundSyncMode(worker.BackgroundSyncCode(prefs.BackgroundSyncMode))
	fc.SetSpeedBattleSync(prefs.SpeedBattleSync)
	m.mu.RLock()
	effBgCap := m.effectiveSessionBgCaptureLocked(sessID, prefs)
	m.mu.RUnlock()
	fc.SetBackgroundCapture(effBgCap)
	payload.SharedAssetCacheURL = m.workerCacheURL(payload.LoadingAccelMode)
	fc.SetMuted(initialMuted)
	fc.SetSpeedCenti(flashhost.SpeedToCenti(effSpeed))
	fc.SetPerfTelemetry(prefs.PerfTelemetryEnabled)
	fc.SetIncidentCapture(m.incidentCaptureEnabledPro(prefs))
	fc.SetExtObserverActive(m.isExtObserverDemandedPro())
	fc.SetPlaymodActive(m.isPlaymodDemanded())
	fc.SetHotkeyBindings(packHotkeyBindings(prefs))
	if active {
		fc.BumpFocus()
	}
	var ownerHWND uintptr
	if hooks != nil {
		lay := hooks.StageScreenLayout()
		if dst, detached := m.hostStageFor(sessID); detached {
			lay = dst
		} else if prefs.HomeLayout == "launchpad" {
			// During direct login the frame only exists after successful spawn.
			lay.HostVisible = false
		}
		ownerHWND = lay.MainHWND
		fc.SetStageLayout(lay.MainHWND, lay.HostVisible, lay.StageX, lay.StageY, lay.StageW, lay.StageH)
	}
	payload.OwnerHWND = uint64(ownerHWND)
	payload.AuthToken = m.authToken
	payload.EnableExtObserver = m.isExtBridgeEnabledPro()

	exePath, err := m.resolveWorkerExePath()
	if err != nil {
		fc.Close()
		return nil, nil, nil, err
	}

	cmd, stdin, outR, err := startWorkerCmd(exePath, shmName, reportURL)
	if err != nil {
		fc.Close()
		recordDiagEvent("[worker] spawn failed (%s): %v", payload.ServerKey, err)
		return nil, nil, nil, err
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	outCap := startWorkerOutputCapture(sessID, payload.ServerKey, pid, outR)
	recordDiagEvent("[worker] spawned pid=%d ch=%s srv=%s ocx=%s", pid, payload.Channel, payload.ServerKey, filepath.Base(payload.OCXPath))

	if m.job != nil && cmd.Process != nil {
		if assignErr := m.job.AssignPID(cmd.Process.Pid); assignErr != nil {
			recordDiagEvent("[worker] job assign warn pid=%d: %v", pid, assignErr)
		}
	}
	if active && cmd.Process != nil {
		allowForegroundForPID(uint32(cmd.Process.Pid))
	}

	rawPayload, _ := json.Marshal(payload)
	if _, wErr := stdin.Write(append(rawPayload, '\n')); wErr != nil {
		recordDiagEvent("[worker] stdin write warn pid=%d: %v", pid, wErr)
	}
	_ = stdin.Close()
	// Wipe sensitive buffers (passwords / session cookies) ASAP.
	for i := range rawPayload {
		rawPayload[i] = 0
	}
	return fc, cmd, outCap, nil
}

// CompleteBrowserLogin seamlessly hands off a browser_login session to an isolated native Flash 19 worker
// using the pre-resolved GameLaunchParams and captured domain cookies.
func (m *Manager) CompleteBrowserLogin(sessionID string, launch *protocol.GameLaunchParams, cookieMap map[string]string, referer string) {
	if launch == nil || strings.TrimSpace(launch.MovieURL) == "" {
		m.FailBrowserLogin(sessionID, "未捕获到有效的 Flash 进服参数")
		return
	}

	prefs := m.store.Preferences()
	m.mu.Lock()
	var target *managedSession
	for _, ms := range m.sessions {
		if ms.view.ID == sessionID {
			target = ms
			break
		}
	}
	if target == nil || target.view.Stage != "browser_login" {
		m.mu.Unlock()
		return
	}
	rt := m.rtStatus
	reportURL := m.reportURL
	hooks := m.hooks
	isAct := target.view.ID == m.activeSessionID
	accID := target.view.AccountID
	chID := target.view.Channel
	user := target.view.Username
	srvKey := target.view.ServerKey
	srvName := target.view.ServerName
	muted := target.view.Muted
	effSpeed := target.view.EffectiveSpeed
	if effSpeed <= 0 {
		effSpeed = 1.0
	}
	target.view.Stage = "loading"
	target.view.LoadingAccelMode = account.NormalizeLoadingAccelMode(prefs.LoadingAccelMode)
	target.view.Error = ""
	target.view.ErrorCode = ""
	target.clearLivePublicDataLocked(time.Now())
	target.markLaunchedNowPro()
	m.mu.Unlock()
	m.bumpPublicRev()

	if !rt.OCXReady || rt.OCXPath == "" {
		rt = m.RefreshRuntime()
	}
	if !rt.OCXReady || rt.OCXPath == "" {
		var rtErr error
		rt, rtErr = m.ensureLaunchRuntimeEdition(rt)
		if rtErr != nil {
			m.FailBrowserLogin(sessionID, rtErr.Error())
			return
		}
	}

	payload := worker.LaunchPayload{
		SessionID:          sessionID,
		AccountID:          accID,
		Channel:            chID,
		Username:           user,
		ServerKey:          srvKey,
		ServerName:         srvName,
		PreResolvedLaunch:  launch,
		CookieMap:          cookieMap,
		Referer:            referer,
		OCXPath:            rt.OCXPath,
		InitialMuted:       muted,
		FlashQuality:       prefs.FlashQuality,
		LoadingAccelMode:   account.NormalizeLoadingAccelMode(prefs.LoadingAccelMode),
		BackgroundSyncMode: prefs.BackgroundSyncMode,
		BackgroundCapture:  prefs.BackgroundCapture,
		FontEnhance:        prefs.FontEnhance,
		InitialSpeed:       effSpeed,
	}

	fc, cmd, outCap, err := m.startWorkerSubprocess(sessionID, reportURL, prefs, hooks, isAct, muted, effSpeed, payload)
	if err != nil {
		m.FailBrowserLogin(sessionID, err.Error())
		return
	}

	m.mu.Lock()
	stillPresent := false
	stillActive := false
	for _, ms := range m.sessions {
		if ms.view.ID == sessionID {
			stillPresent = true
			ms.shm = fc
			if ms.view.Detached {
				setWorkerLayout(fc, ms.detachedLayout)
			}
			ms.cmd = cmd
			stillActive = (sessionID == m.activeSessionID)
			break
		}
	}
	if stillPresent {
		m.syncActiveAndAudioLocked(prefs.GlobalMute, prefs.AudioFollow, stillActive)
	}
	m.mu.Unlock()

	if !stillPresent {
		go terminateSession(&managedSession{shm: fc, cmd: cmd})
		return
	}

	go m.watchWorkerExit(sessionID, cmd, outCap)
	m.syncEditionSessionContext()
	m.notifyActiveHooks(stillActive)
	m.nudgeLiveCapture()
	m.BroadcastState()
}

// FailBrowserLogin marks a browser_login session as errored and refreshes UI state.
func (m *Manager) FailBrowserLogin(sessionID, msg string) {
	cleanMsg := diaglog.SanitizeLine(msg, 0)
	if cleanMsg == "" {
		cleanMsg = "连接异常，请稍后重试"
	}
	m.mu.Lock()
	var hooks ShellHooks
	updated := false
	for _, ms := range m.sessions {
		if ms.view.ID == sessionID {
			ms.view.Stage = "error"
			ms.view.Error = cleanMsg
			ms.view.ErrorCode = "browser_login_failed"
			ms.clearLivePublicDataLocked(time.Now())
			updated = true
			hooks = m.hooks
			break
		}
	}
	m.mu.Unlock()
	if updated {
		m.bumpPublicRev()
		recordDiagEvent("[browser_login] error: %s", cleanMsg)
		if hooks != nil {
			hooks.OnSessionStateUpdated()
		}
		m.BroadcastState()
	}
}

func (m *Manager) watchWorkerExit(sessID string, cmd *exec.Cmd, outCap *workerOutputCapture) {
	err := cmd.Wait()
	if m.assetCache != nil {
		m.assetCache.SetSessionBootCritical(sessID, false)
	}
	if outCap != nil {
		outCap.Wait(350 * time.Millisecond)
	}
	tailSummary := ""
	if outCap != nil {
		tailSummary = outCap.LastSummary()
	}
	m.mu.Lock()
	var target *managedSession
	for _, ms := range m.sessions {
		if ms.view.ID == sessID {
			target = ms
			break
		}
	}
	if target == nil || target.cmd != cmd {
		m.mu.Unlock()
		return
	}
	if target.shm != nil && target.shm.ShutdownRequested() {
		m.mu.Unlock()
		return
	}
	var unexpectedExit bool
	var exitSrvKey string
	var exitElapsedMs int64
	var reportMissingFunnel bool
	if target.view.Stage != "error" {
		target.view.Stage = "error"
		target.clearLivePublicDataLocked(time.Now())
		unexpectedExit = true
		exitSrvKey = target.view.ServerKey
		exitElapsedMs, reportMissingFunnel = target.recordSessionExitPro()
		if err != nil {
			target.view.Error = "进程已意外退出"
			target.view.ErrorCode = "worker_crashed"
			exitDesc := formatWorkerExitError(err)
			if tailSummary != "" {
				recordDiagEvent("[worker] unexpected exit (%s, %dms): %s | last=%s", exitSrvKey, exitElapsedMs, exitDesc, tailSummary)
			} else {
				recordDiagEvent("[worker] unexpected exit (%s, %dms): %s", exitSrvKey, exitElapsedMs, exitDesc)
			}
		} else {
			target.view.Error = "游戏连接已关闭"
			target.view.ErrorCode = "worker_closed"
			recordDiagEvent("[worker] closed (%s, %dms)", exitSrvKey, exitElapsedMs)
		}
	}
	hooks := m.hooks
	m.mu.Unlock()
	m.bumpPublicRev()
	m.trackWorkerExitPro(unexpectedExit, exitSrvKey, exitElapsedMs, reportMissingFunnel, err)
	if hooks != nil {
		hooks.OnSessionStateUpdated()
	}
	m.BroadcastState()
}

// BatchLaunchResult summarizes a multi-account batch launch operation.
type BatchLaunchResult struct {
	Started        int `json:"started"`
	Skipped        int `json:"skipped"`
	SkippedGuarded int `json:"skipped_guarded,omitempty"`
	Transferred    int `json:"transferred"`
	Failed         int `json:"failed"`
}

// GroupLaunchResult summarizes a group launch operation.
type GroupLaunchResult struct {
	Started        int `json:"started"`
	SkippedGuarded int `json:"skipped_guarded,omitempty"`
}

// LaunchAccountsBatch launches the specified accounts in caller order, skipping accounts that are
// already running (non-error). When focusFirst is true, the first launched account (or the first
// already-running account if all selected accounts are online) is focused.
func (m *Manager) LaunchAccountsBatch(accountIDs []string, focusFirst bool) (BatchLaunchResult, error) {
	return m.LaunchAccountsBatchForTeam(accountIDs, focusFirst, "")
}

func (m *Manager) LaunchAccountsBatchForTeam(accountIDs []string, focusFirst bool, teamID string) (BatchLaunchResult, error) {
	if teamID != "" {
		m.teamLaunchMu.Lock()
		defer m.teamLaunchMu.Unlock()
	}
	if err := m.checkLaunchAllowedPro(); err != nil {
		return BatchLaunchResult{}, err
	}
	snap := m.store.Snapshot()
	known := make(map[string]bool, len(snap.Accounts))
	for _, a := range snap.Accounts {
		known[a.ID] = true
	}

	var member map[string]bool
	if teamID != "" {
		member = make(map[string]bool)
		found := false
		for _, team := range snap.Teams {
			if team.ID == teamID {
				found = true
				for _, id := range team.AccountIDs {
					member[id] = true
				}
				break
			}
		}
		if !found {
			return BatchLaunchResult{}, errors.New("分组不存在")
		}
		for _, id := range accountIDs {
			if !member[strings.TrimSpace(id)] {
				return BatchLaunchResult{}, errors.New("账号不属于指定分组")
			}
		}
	}
	seen := make(map[string]bool, len(accountIDs))
	valid := make([]string, 0, len(accountIDs))
	for _, raw := range accountIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] || !known[id] {
			continue
		}
		seen[id] = true
		valid = append(valid, id)
	}
	if len(valid) == 0 {
		return BatchLaunchResult{}, errors.New("请先选择至少一个有效账号")
	}

	m.mu.Lock()
	running := make(map[string]bool, len(m.sessions))
	selected := make(map[string]bool, len(valid))
	for _, id := range valid {
		selected[id] = true
	}
	transferred := 0
	for _, ms := range m.sessions {
		if ms.view.Stage != "error" {
			running[ms.view.AccountID] = true
			if teamID != "" && selected[ms.view.AccountID] && ms.view.TeamID != teamID {
				ms.view.TeamID = teamID
				transferred++
			}
		}
	}
	m.mu.Unlock()
	if transferred > 0 {
		m.BroadcastState()
	}

	var pending []string
	var online []string
	skippedGuarded := 0
	for _, id := range valid {
		if running[id] {
			online = append(online, id)
		} else if m.isAccountOnlineGuardedPro(id) {
			skippedGuarded++
		} else {
			pending = append(pending, id)
		}
	}

	res := BatchLaunchResult{
		Skipped:        len(online),
		Transferred:    transferred,
		SkippedGuarded: skippedGuarded,
	}
	if len(pending) == 0 {
		if focusFirst && len(online) > 0 {
			_, _ = m.LaunchAccount(online[0], true)
		}
		return res, nil
	}

	var firstErr error
	for i, accID := range pending {
		focus := focusFirst && i == 0
		var outcome launchOutcome
		if _, err := m.launchAccount(accID, focus, nil, teamID, &outcome); err != nil {
			res.Failed++
			if firstErr == nil {
				firstErr = err
			}
		} else if outcome.existing {
			res.Skipped++
			if outcome.transferred {
				res.Transferred++
			}
		} else {
			res.Started++
		}
	}
	if res.Started == 0 && res.Transferred == 0 && firstErr != nil {
		return res, firstErr
	}
	return res, nil
}

// LaunchGroup starts all non-running accounts in the specified group.
func (m *Manager) LaunchGroup(groupID string) (int, error) {
	return m.LaunchGroupWithLimit(groupID, 0)
}

// LaunchGroupWithLimit starts up to limit non-running accounts in the specified group (limit <= 0 starts all).
func (m *Manager) LaunchGroupWithLimit(groupID string, limit int) (int, error) {
	res, err := m.LaunchGroupDetailed(groupID, limit)
	return res.Started, err
}

// LaunchGroupDetailed starts up to limit non-running accounts in the specified group while safely
// skipping accounts with explicit pre-login anti-kick protection (so shared accounts are never kicked blindly).
func (m *Manager) LaunchGroupDetailed(groupID string, limit int) (GroupLaunchResult, error) {
	snap := m.store.Snapshot()
	m.mu.RLock()
	running := make(map[string]bool, len(m.sessions))
	for _, ms := range m.sessions {
		if ms.view.Stage != "error" {
			running[ms.view.AccountID] = true
		}
	}
	m.mu.RUnlock()

	var allInGroup []string
	var pending []string
	skippedGuarded := 0
	for _, a := range snap.Accounts {
		if a.GroupID == groupID {
			allInGroup = append(allInGroup, a.ID)
			if !running[a.ID] {
				if m.isAccountOnlineGuardedPro(a.ID) {
					skippedGuarded++
				} else {
					pending = append(pending, a.ID)
				}
			}
		}
	}
	if len(allInGroup) == 0 {
		return GroupLaunchResult{}, errors.New("该分组下暂无账号")
	}
	if len(pending) == 0 && skippedGuarded > 0 {
		return GroupLaunchResult{Started: 0, SkippedGuarded: skippedGuarded}, nil
	}
	targets := pending
	if len(targets) == 0 {
		targets = allInGroup
	}
	if limit > 0 && len(targets) > limit {
		targets = targets[:limit]
	}
	started := 0
	for i, accID := range targets {
		if _, err := m.LaunchAccount(accID, i == 0); err == nil {
			started++
		}
	}
	return GroupLaunchResult{Started: started, SkippedGuarded: skippedGuarded}, nil
}

// buildAccountOrderRank maps each AccountID to its visual 0-based position in the Explorer tree
// (ordered by group SortOrder, then account SortOrder within each group).
func buildAccountOrderRank(snap account.Snapshot) map[string]int {
	byGroup := make(map[string][]string, len(snap.Groups))
	groupKnown := make(map[string]bool, len(snap.Groups))
	for _, g := range snap.Groups {
		groupKnown[g.ID] = true
	}
	var orphans []string
	for _, a := range snap.Accounts {
		if groupKnown[a.GroupID] {
			byGroup[a.GroupID] = append(byGroup[a.GroupID], a.ID)
		} else {
			orphans = append(orphans, a.ID)
		}
	}
	rank := make(map[string]int, len(snap.Accounts))
	idx := 0
	for _, g := range snap.Groups {
		for _, accID := range byGroup[g.ID] {
			rank[accID] = idx
			idx++
		}
	}
	for _, accID := range orphans {
		rank[accID] = idx
		idx++
	}
	return rank
}

func (m *Manager) sortSessionsLocked(rank map[string]int) {
	if len(m.sessions) == 0 {
		return
	}
	rankOf := func(accID string) int {
		if r, ok := rank[accID]; ok {
			return r
		}
		return int(^uint(0) >> 1)
	}
	if !m.sessionsManualOrder {
		sort.SliceStable(m.sessions, func(i, j int) bool {
			ri, rj := rankOf(m.sessions[i].view.AccountID), rankOf(m.sessions[j].view.AccountID)
			if ri != rj {
				return ri < rj
			}
			return m.sessions[i].view.AccountID < m.sessions[j].view.AccountID
		})
		return
	}

	manualIdx := make(map[string]int, len(m.manualAccountOrder))
	for i, accID := range m.manualAccountOrder {
		if _, exists := manualIdx[accID]; !exists {
			manualIdx[accID] = i
		}
	}
	sort.SliceStable(m.sessions, func(i, j int) bool {
		ai, aj := m.sessions[i].view.AccountID, m.sessions[j].view.AccountID
		mi, oki := manualIdx[ai]
		mj, okj := manualIdx[aj]
		if oki && okj {
			return mi < mj
		}
		if oki != okj {
			return oki
		}
		ri, rj := rankOf(ai), rankOf(aj)
		if ri != rj {
			return ri < rj
		}
		return ai < aj
	})
	for _, ms := range m.sessions {
		if _, ok := manualIdx[ms.view.AccountID]; !ok {
			manualIdx[ms.view.AccountID] = len(m.manualAccountOrder)
			m.manualAccountOrder = append(m.manualAccountOrder, ms.view.AccountID)
		}
	}
}

// SyncSessionsToAccountOrder re-aligns running sessions to the Explorer account order
// unless the user has temporarily customized the running list order via drag-and-drop.
func (m *Manager) SyncSessionsToAccountOrder() {
	rank := buildAccountOrderRank(m.store.Snapshot())
	m.mu.Lock()
	if m.sessionsManualOrder || len(m.sessions) <= 1 {
		m.mu.Unlock()
		return
	}
	m.sortSessionsLocked(rank)
	m.bumpPublicRev()
	hooks := m.hooks
	m.mu.Unlock()
	if hooks != nil {
		hooks.OnSessionStateUpdated()
	}
}

// ReorderSessions applies a temporary drag-and-drop ordering to active sessions
// without modifying the persisted Explorer group/account order.
func (m *Manager) ReorderSessions(orderedIDs []string) error {
	if len(orderedIDs) == 0 {
		return errors.New("会话排序列表不能为空")
	}
	rank := buildAccountOrderRank(m.store.Snapshot())

	m.mu.Lock()
	byID := make(map[string]*managedSession, len(m.sessions))
	for _, ms := range m.sessions {
		byID[ms.view.ID] = ms
	}
	next := make([]*managedSession, 0, len(m.sessions))
	seen := make(map[string]bool, len(m.sessions))
	for _, id := range orderedIDs {
		if seen[id] {
			continue
		}
		if ms, ok := byID[id]; ok {
			next = append(next, ms)
			seen[id] = true
		}
	}
	var tail []*managedSession
	for _, ms := range m.sessions {
		if !seen[ms.view.ID] {
			tail = append(tail, ms)
		}
	}
	sort.SliceStable(tail, func(i, j int) bool {
		ri, ok1 := rank[tail[i].view.AccountID]
		rj, ok2 := rank[tail[j].view.AccountID]
		if ok1 && ok2 && ri != rj {
			return ri < rj
		}
		if ok1 != ok2 {
			return ok1
		}
		return tail[i].view.AccountID < tail[j].view.AccountID
	})
	next = append(next, tail...)
	m.sessions = next
	m.sessionsManualOrder = true
	m.manualAccountOrder = make([]string, len(next))
	for i, ms := range next {
		m.manualAccountOrder[i] = ms.view.AccountID
	}
	hooks := m.hooks
	m.mu.Unlock()
	m.bumpPublicRev()

	if hooks != nil {
		hooks.OnSessionStateUpdated()
	}
	m.BroadcastState()
	return nil
}

// ResetSessionOrder clears temporary session drag ordering and snaps back to Explorer account order.
func (m *Manager) ResetSessionOrder() {
	rank := buildAccountOrderRank(m.store.Snapshot())
	m.mu.Lock()
	m.sessionsManualOrder = false
	m.manualAccountOrder = nil
	m.sortSessionsLocked(rank)
	hooks := m.hooks
	m.mu.Unlock()
	m.bumpPublicRev()

	if hooks != nil {
		hooks.OnSessionStateUpdated()
	}
	m.BroadcastState()
}

// ActivateSession switches the foreground D3D11 viewport to sessionID (<1ms pointer swap, zero HWND flicker).
func (m *Manager) ActivateSession(sessionID string) error {
	prefs := m.store.Preferences()
	m.mu.Lock()
	var activated *managedSession
	for _, ms := range m.sessions {
		if ms.view.ID == sessionID {
			activated = ms
			break
		}
	}
	if activated == nil {
		m.mu.Unlock()
		m.BroadcastState()
		return ErrSessionNotFound
	}
	m.activeSessionID = sessionID
	chatCleared := m.clearSessionChatsLocked(activated)
	m.syncActiveAndAudioLocked(prefs.GlobalMute, prefs.AudioFollow, true)
	m.syncWorkersBackgroundCaptureLocked(prefs)
	m.mu.Unlock()
	m.bumpPublicRev()

	m.syncEditionSessionContext()
	m.notifyActiveHooks(true)
	if chatCleared {
		m.notifyChatBubbleHooks()
	}
	m.pushLiveCanvasMetadata()
	m.nudgeLiveCapture()
	m.BroadcastState()
	return nil
}

// ActivateSessionByIndex activates the 1-based Nth running session (for Ctrl+1..9 shortcuts).
func (m *Manager) ActivateSessionByIndex(index1Based int) {
	if index1Based < 1 {
		return
	}
	m.mu.RLock()
	if index1Based > len(m.sessions) {
		m.mu.RUnlock()
		return
	}
	sid := m.sessions[index1Based-1].view.ID
	m.mu.RUnlock()
	_ = m.ActivateSession(sid)
}

// ActivateRelativeSession cycles to the next (+1) or previous (-1) logged-in session with browser-style wrap-around.
func (m *Manager) ActivateRelativeSession(delta int) {
	if delta == 0 {
		return
	}
	m.mu.RLock()
	n := len(m.sessions)
	if n == 0 {
		m.mu.RUnlock()
		return
	}
	curIdx := -1
	for i, ms := range m.sessions {
		if ms.view.ID == m.activeSessionID {
			curIdx = i
			break
		}
	}
	var nextIdx int
	if curIdx < 0 {
		if delta > 0 {
			nextIdx = 0
		} else {
			nextIdx = n - 1
		}
	} else {
		step := 1
		if delta < 0 {
			step = -1
		}
		nextIdx = (curIdx + step + n) % n
	}
	sid := m.sessions[nextIdx].view.ID
	m.mu.RUnlock()
	_ = m.ActivateSession(sid)
}

func (m *Manager) syncActiveAndAudioLocked(globalMute bool, audioFollow bool, bumpFocus bool) {
	// Update all shared-memory flags first, then wake & focus the NEW active worker BEFORE hiding
	// inactive workers so OS foreground and DWM frames transfer seamlessly without exposing the backdrop.
	m.selectDockedLocked()
	var activeCh *worker.FrameChannel
	var inactiveChs []*worker.FrameChannel
	for _, ms := range m.sessions {
		if ms.view.ID == m.activeSessionID && ms.shm != nil {
			activeCh = ms.shm
			break
		}
	}
	seamlessHandoff := m.activeSessionID == m.dockedSessionID && bumpFocus && activeCh != nil && activeCh.FlashHostHWND() != 0

	for _, ms := range m.sessions {
		isAct := ms.view.ID == m.activeSessionID
		ms.view.Active = isAct
		// A detach, close or mode change can reveal a tab without activating it.
		visible := !ms.view.isBackgroundTab(m.dockedSessionID)
		if visible && ms.view.UnreadChatCount > 0 {
			m.clearSessionChatsLocked(ms)
		}
		if ms.shm != nil {
			if visible {
				ms.shm.SetHoldVisible(false)
				ms.shm.SetActive(true)
			} else {
				// Set HoldVisible BEFORE clearing Active so a concurrent worker ticker or bgCapture
				// wakeup can never race ahead of the incoming worker and hide the outgoing frame early.
				ms.shm.SetHoldVisible(seamlessHandoff)
				ms.shm.SetActive(false)
				inactiveChs = append(inactiveChs, ms.shm)
			}
		}
		var effectiveMuted bool
		switch {
		case globalMute:
			// L1 Global Mute silences every session without losing each session's manualMuted state.
			effectiveMuted = true
		case audioFollow:
			// L2 Audio Follow mutes background sessions and unmutes the foreground session.
			effectiveMuted = !isAct
			ms.manualMuted = !isAct
		default:
			// Independent per-session mode restores each session's saved manualMuted flag.
			effectiveMuted = ms.manualMuted
		}
		if ov := ms.playmodMuteOverrideLocked(); ov != nil {
			effectiveMuted = *ov
		}
		ms.view.Muted = effectiveMuted
		if ms.shm != nil {
			ms.shm.SetMuted(effectiveMuted)
		}
	}
	if activeCh != nil {
		if bumpFocus {
			activeCh.BumpFocus()
		}
		wakeWorkerHost(activeCh)
	}
	// When switching focus to an online activeCh, defer waking inactiveChs until activeCh has painted,
	// uncloaked above the outgoing window, and committed to DWM (via WakeInactiveWorkers).
	if !seamlessHandoff {
		for _, ch := range inactiveChs {
			wakeWorkerHost(ch)
		}
	}
}

// WakeInactiveWorkers releases HoldVisible and wakes all non-active worker processes so they
// execute HideOwned() silently behind the newly presented active worker window.
func (m *Manager) WakeInactiveWorkers() {
	m.mu.RLock()
	var inactiveChs []*worker.FrameChannel
	for _, ms := range m.sessions {
		if !ms.view.Detached && ms.view.ID != m.dockedSessionID && ms.shm != nil {
			ms.shm.SetHoldVisible(false)
			inactiveChs = append(inactiveChs, ms.shm)
		}
	}
	m.mu.RUnlock()
	for _, ch := range inactiveChs {
		wakeWorkerHost(ch)
	}
}

// HasWorkerHostHWND reports whether hwnd belongs to any managed Flash worker session.
func (m *Manager) HasWorkerHostHWND(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ms := range m.sessions {
		if ms.shm != nil && ms.shm.FlashHostHWND() == hwnd {
			return true
		}
	}
	return false
}

func (m *Manager) notifyActiveHooks(focusStage bool) {
	m.mu.RLock()
	hooks := m.hooks
	var ch *worker.FrameChannel
	var viewCopy *SessionView
	for _, ms := range m.sessions {
		if ms.view.ID == m.activeSessionID {
			ch = ms.shm
			v := ms.view
			viewCopy = &v
			break
		}
	}
	m.mu.RUnlock()
	if hooks != nil {
		hooks.OnActiveChannelChanged(ch, viewCopy, focusStage)
	}
}

// SyncLiveCanvasLayout updates mainHWND outer bounds for the tucked --live-canvas subprocess
// (also invoked in 0-session Launchpad mode so the capture canvas stays hidden behind mainHWND).
func (m *Manager) SyncLiveCanvasLayout(info StageLayoutInfo) {
	m.mu.Lock()
	m.lastStageLayout = info
	m.mu.Unlock()
	if liveCap, _ := m.store.CaptureFlags(); liveCap {
		_ = m.syncLiveCanvasHost(m.store.Preferences())
	}
}

// SyncStageLayout broadcasts main window visibility and exact 5:3 stage rect to all workers,
// waking the active foreground worker immediately via WmHostSyncLayout for lag-free drag/resize tracking
// (or waking all workers when host visibility drops, e.g. minimize).
func (m *Manager) SyncStageLayout(info StageLayoutInfo) {
	liveCap, bgCap := m.store.CaptureFlags()
	m.mu.Lock()
	layoutChanged := m.lastStageLayout != info
	m.lastStageLayout = info
	activeID := m.dockedIDLocked()
	lockedID := m.liveCaptureLockedSessionID
	var activeCh *worker.FrameChannel
	var extraWake []*worker.FrameChannel
	for _, ms := range m.sessions {
		if ms.shm != nil && !ms.view.Detached {
			if !info.HostVisible {
				ms.shm.SetHoldVisible(false)
			}
			ms.shm.SetStageLayout(info.MainHWND, info.HostVisible, info.StageX, info.StageY, info.StageW, info.StageH)
			if ms.view.ID == activeID {
				activeCh = ms.shm
			} else if !info.HostVisible || bgCap || (liveCap && lockedID != "" && ms.view.ID == lockedID) {
				extraWake = append(extraWake, ms.shm)
			}
		}
	}
	m.mu.Unlock()

	// Wake the visible docked foreground worker FIRST before any background/live-capture bookkeeping.
	if activeCh != nil {
		wakeWorkerHost(activeCh)
	}
	for _, ch := range extraWake {
		wakeWorkerHost(ch)
	}
	if liveCap {
		_ = m.syncLiveCanvasHost(m.store.Preferences())
		m.nudgeLiveCapture()
	} else if m.liveCanvas != nil && m.liveCanvas.Channel() != nil {
		m.nudgeLiveCapture()
	}
	if layoutChanged {
		m.notifyExtPro()
	}
}

func (m *Manager) SetSessionMuted(sessionID string, muted bool) error {
	m.mu.RLock()
	exists := false
	for _, ms := range m.sessions {
		if ms.view.ID == sessionID {
			exists = true
			break
		}
	}
	m.mu.RUnlock()
	if !exists {
		m.BroadcastState()
		return ErrSessionNotFound
	}

	curPrefs := m.store.Preferences()
	exitingGlobalMute := curPrefs.GlobalMute && !muted

	// Manual mute toggle turns off automatic audio-follow mode so user keeps explicit control.
	// Explicitly unmuting one session while Global Mute is active exits Global Mute for only that session.
	p, _ := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.AudioFollow = false
		if exitingGlobalMute {
			pref.GlobalMute = false
		}
	})

	m.mu.Lock()
	found := false
	if exitingGlobalMute {
		for _, ms := range m.sessions {
			ms.manualMuted = true
		}
	}
	for _, ms := range m.sessions {
		if ms.view.ID == sessionID {
			ms.manualMuted = muted
			found = true
			break
		}
	}
	if found {
		for _, ms := range m.sessions {
			eff := ms.manualMuted
			if p.GlobalMute {
				eff = true
			}
			if ov := ms.playmodMuteOverrideLocked(); ov != nil {
				eff = *ov
			}
			ms.view.Muted = eff
			if ms.shm != nil {
				ms.shm.SetMuted(eff)
			}
		}
	}
	m.mu.Unlock()
	if !found {
		m.BroadcastState()
		return ErrSessionNotFound
	}
	m.BroadcastState()
	return nil
}

func (m *Manager) SetGlobalMute(enabled bool) {
	p, _ := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.GlobalMute = enabled
	})
	if enabled && m.turnSound != nil {
		m.turnSound.Stop()
	}
	m.mu.Lock()
	m.syncActiveAndAudioLocked(p.GlobalMute, p.AudioFollow, false)
	m.mu.Unlock()
	if w := m.desktop.Load(); w != nil {
		w.runOnUI(w.redrawTitlebarOnUI)
	}
	m.BroadcastState()
}

func (m *Manager) SetAudioFollow(enabled bool) {
	p, _ := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.AudioFollow = enabled
	})
	m.mu.Lock()
	m.syncActiveAndAudioLocked(p.GlobalMute, p.AudioFollow, false)
	m.mu.Unlock()
	if w := m.desktop.Load(); w != nil {
		w.runOnUI(w.redrawTitlebarOnUI)
	}
	m.BroadcastState()
}

// WarmTurnAlertSound asynchronously caches the official Classic turn-start SFX (Sound016).
func (m *Manager) WarmTurnAlertSound(flashSite string) {
	if m.turnSound != nil {
		m.turnSound.WarmAsync(flashSite)
	}
}

// TestTurnAlertSound plays the turn alert preview immediately using the active game's
// in-game SFX volume (road.sol) and returns audio source and resolved volume details.
func (m *Manager) TestTurnAlertSound(ctx context.Context) TurnSoundResult {
	if m.turnSound == nil {
		return TurnSoundResult{
			Source:       "fallback",
			Volume:       int(defaultGameSFXVolume),
			VolumeSource: "default",
		}
	}
	m.mu.RLock()
	activeHost := ""
	activePrefix := ""
	for _, ms := range m.sessions {
		if ms.view.ID == m.activeSessionID {
			activeHost = ms.movieHost
			activePrefix = ms.movieProxyPrefix
			break
		}
	}
	m.mu.RUnlock()
	return m.turnSound.PlayTest(ctx, activeHost, activePrefix)
}

func (m *Manager) ReloadSession(sessionID string) error {
	return m.reloadSession(sessionID, false)
}

// RestartSession always reopens the account, e.g. to apply a new font mode.
func (m *Manager) RestartSession(sessionID string) error {
	return m.reloadSession(sessionID, true)
}

func (m *Manager) reloadSession(sessionID string, forceRestart bool) error {
	selectedMode := m.store.Preferences().LoadingAccelMode
	m.mu.Lock()
	var target *managedSession
	hooks := m.hooks
	for _, ms := range m.sessions {
		if ms.view.ID == sessionID || (sessionID == "" && ms.view.ID == m.activeSessionID) {
			target = ms
			break
		}
	}
	if target == nil {
		m.mu.Unlock()
		return errors.New("暂无可刷新的运行中账号")
	}

	view := target.view
	if !forceRestart && view.Stage == "browser_login" {
		m.mu.Unlock()
		if hooks != nil {
			hooks.ReloadChannelBrowser(view.ID, protocol.ResolveChannelEntryURL(view.Channel, view.ServerKey))
		}
		return nil
	}

	// A different policy needs a fresh process: a movie reload cannot undo
	// WinINet settings, virtual clocks, or a previously loaded SWF. Browser
	// channels already require a fresh launch for their one-time tickets.
	chOpt, _ := protocol.ResolveChannel(view.Channel)
	modeChanged := view.LoadingAccelMode != "" && view.LoadingAccelMode != selectedMode
	if !forceRestart && !modeChanged && chOpt.AuthMode != protocol.AuthModeBrowserLogin && view.Stage != "error" {
		// Keep the live host visible. An in-process movie reload is not a
		// new window and should not display the startup placeholder again.
		if target.shm != nil {
			target.movieProxyPrefix = ""
			target.clearLivePublicDataLocked(time.Now())
			if m.assetCache != nil && view.LoadingAccelMode != loading.Standard {
				m.assetCache.SetSessionBootCritical(view.ID, true)
			}
			target.shm.RequestReload()
		}
		m.mu.Unlock()
		m.bumpPublicRev()
		return nil
	}
	focus := forceRestart || view.ID == m.activeSessionID
	wasLocked := m.liveCaptureLockedSessionID == view.ID
	controls := reloadControls{detached: view.Detached, manualMuted: target.manualMuted, speedEnabled: target.speedEnabled, speedTarget: target.speedTarget, teamID: view.TeamID}
	m.mu.Unlock()
	if err := m.closeSessionInternal(view.ID, false); err != nil {
		return err
	}
	sv, err := m.launchAccount(view.AccountID, focus, &controls, "", nil)
	if err == nil && wasLocked && sv != nil && sv.ID != "" {
		_ = m.SetLiveCaptureLock(sv.ID)
	}
	return err
}

func (m *Manager) CloseSession(sessionID string) error {
	return m.closeSessionInternal(sessionID, true)
}

func (m *Manager) closeSessionInternal(sessionID string, recordClosed bool) error {
	prefs := m.store.Preferences()
	m.mu.Lock()
	idx := -1
	for i, ms := range m.sessions {
		if ms.view.ID == sessionID {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		m.BroadcastState()
		return ErrSessionNotFound
	}
	closing := m.sessions[idx]
	if w := m.desktop.Load(); w != nil && !recordClosed && closing.view.Detached {
		w.restartingFrames.Store(closing.view.AccountID, &frameRestart{oldID: closing.view.ID})
	}
	hooks := m.hooks
	m.sessions = append(m.sessions[:idx], m.sessions[idx+1:]...)
	closing.clearLivePublicDataLocked(time.Now())
	m.bumpPublicRev()
	if m.assetCache != nil {
		m.assetCache.SetSessionBootCritical(sessionID, false)
	}
	m.clearSessionChatsLocked(closing)

	if recordClosed && closing.view.AccountID != "" {
		accID := closing.view.AccountID
		filtered := m.recentlyClosedAccounts[:0]
		for _, id := range m.recentlyClosedAccounts {
			if id != accID {
				filtered = append(filtered, id)
			}
		}
		filtered = append(filtered, accID)
		if len(filtered) > 16 {
			filtered = filtered[len(filtered)-16:]
		}
		m.recentlyClosedAccounts = filtered
	}

	if m.liveCaptureLockedSessionID == sessionID {
		m.liveCaptureLockedSessionID = ""
		m.syncWorkersBackgroundCaptureLocked(prefs)
	}
	wasActive := m.activeSessionID == sessionID
	hasOtherSessions := len(m.sessions) > 0
	if !hasOtherSessions {
		m.activeSessionID = ""
		m.sessionsManualOrder = false
		m.manualAccountOrder = nil
	} else if m.activeSessionID == sessionID {
		nextIdx := idx
		if nextIdx >= len(m.sessions) {
			nextIdx = len(m.sessions) - 1
		}
		m.activeSessionID = m.sessions[nextIdx].view.ID
		if !closing.view.Detached {
			if next := m.nearestDockedLocked(nextIdx); next != "" {
				m.activeSessionID = next
			}
		}
		m.syncActiveAndAudioLocked(prefs.GlobalMute, prefs.AudioFollow, true)
		m.syncWorkersBackgroundCaptureLocked(prefs)
	}
	if closing.view.ID == m.dockedSessionID && !wasActive {
		m.dockedSessionID = m.nearestDockedLocked(idx)
		m.syncActiveAndAudioLocked(prefs.GlobalMute, prefs.AudioFollow, false)
	}
	m.mu.Unlock()

	if hooks != nil {
		hooks.CloseChannelBrowser(closing.view.ID)
	}

	// Detach foreground renderer from closing shared memory BEFORE unmapping it!
	m.syncEditionSessionContext()
	m.notifyActiveHooks(wasActive && hasOtherSessions && !closing.view.Detached)
	m.pushLiveCanvasMetadata()
	m.nudgeLiveCapture()
	go terminateSession(closing)
	m.BroadcastState()
	return nil
}

// ClearAccountLoginCache clears the isolated WebView2 profile cache for accountID (closing any open browser_login
// view first so WebView2 releases directory locks) and optionally relaunches a fresh login flow.
func (m *Manager) ClearAccountLoginCache(accountID string, relaunch bool) error {
	accountID = strings.TrimSpace(accountID)
	if accountID == "" {
		return errors.New("缺少账号 ID")
	}

	var previous *reloadControls
	m.mu.RLock()
	hooks := m.hooks
	var matchingSessions []struct {
		id    string
		stage string
	}
	for _, ms := range m.sessions {
		if ms.view.AccountID == accountID {
			if relaunch {
				previous = &reloadControls{detached: ms.view.Detached, manualMuted: ms.manualMuted, speedEnabled: ms.speedEnabled, speedTarget: ms.speedTarget, teamID: ms.view.TeamID}
			}
			matchingSessions = append(matchingSessions, struct {
				id    string
				stage string
			}{id: ms.view.ID, stage: ms.view.Stage})
		}
	}
	m.mu.RUnlock()

	for _, s := range matchingSessions {
		if hooks != nil && s.stage == "browser_login" {
			hooks.CloseChannelBrowserSync(s.id, true)
		}
		if relaunch || s.stage == "browser_login" {
			_ = m.closeSessionInternal(s.id, !relaunch)
		}
	}

	profileDir := ChannelProfileDir(filepath.Dir(m.store.Path()), accountID)
	var lastErr error
	for attempt := 0; attempt < 8; attempt++ {
		err := os.RemoveAll(profileDir)
		if err == nil || errors.Is(err, os.ErrNotExist) {
			lastErr = nil
			break
		}
		lastErr = err
		time.Sleep(150 * time.Millisecond)
	}
	if lastErr != nil {
		return fmt.Errorf("清理渠道登录缓存失败（请稍后重试）: %w", lastErr)
	}
	if relaunch {
		_, err := m.launchAccount(accountID, true, previous, "", nil)
		return err
	}
	return nil
}

// ClearSessionLoginAndRelaunch clears the WebView2 login cache of sessionID's account and restarts login cleanly.
func (m *Manager) ClearSessionLoginAndRelaunch(sessionID string) error {
	m.mu.RLock()
	var accID string
	for _, ms := range m.sessions {
		if ms.view.ID == sessionID {
			accID = ms.view.AccountID
			break
		}
	}
	m.mu.RUnlock()
	if accID == "" {
		m.BroadcastState()
		return ErrSessionNotFound
	}
	return m.ClearAccountLoginCache(accID, true)
}

func (m *Manager) LabyrinthSiteURL() string {
	m.mu.RLock()
	site := strings.TrimSpace(m.labyrinthSiteURL)
	m.mu.RUnlock()
	if site != "" {
		return site
	}
	return "http://ddts-cdnres.aiykj.com/"
}

func normalizeLabyrinthSiteFromFlashSite(flashSite string) string {
	s := strings.TrimSpace(flashSite)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	if strings.HasSuffix(low, "/flash/") {
		return s[:len(s)-len("flash/")]
	}
	if strings.HasSuffix(low, "/flash") {
		return s[:len(s)-len("flash")]
	}
	return ""
}

// SessionPerfEntry associates a running session's sanitized metadata with its latest live perf snapshot.
type SessionPerfEntry struct {
	LoadingAccelMode string                     `json:"loading_accel_mode,omitempty"`
	Index            int                        `json:"index"`
	SessionID        string                     `json:"session_id"`
	Channel          string                     `json:"channel"`
	ServerKey        string                     `json:"server_key"`
	Stage            string                     `json:"stage"`
	Active           bool                       `json:"active"`
	InRoom           bool                       `json:"in_room"`
	InBattle         bool                       `json:"in_battle"`
	Perf             *worker.WorkerPerfSnapshot `json:"perf,omitempty"`
}

// LiveCanvasPerfView exposes --live-canvas GPU presentation cadence & latency in /api/perf.
type LiveCanvasPerfView struct {
	PresentFPS     float64 `json:"present_fps"`
	PresentCount   uint64  `json:"present_count"`
	WGCFrameCount  uint64  `json:"wgc_frame_count"`
	CoalescedCount uint64  `json:"coalesced_count"`
	AvgPresentUs   uint32  `json:"avg_present_us"`
	MaxPresentUs   uint32  `json:"max_present_us"`
}

// PerfOverview aggregates live performance telemetry across all running worker processes.
type PerfOverview struct {
	Enabled           bool                            `json:"enabled"`
	TimestampMs       int64                           `json:"timestamp_ms"`
	LogicalCPUs       int                             `json:"logical_cpus"`
	TotalRAMMB        uint64                          `json:"total_ram_mb,omitempty"`
	AvailRAMMB        uint64                          `json:"avail_ram_mb,omitempty"`
	TotalWorkerCPUPct float64                         `json:"total_worker_cpu_pct"`
	TotalWorkerWSMB   float64                         `json:"total_worker_ws_mb"`
	TotalWorkerPrivMB float64                         `json:"total_worker_private_mb"`
	SpeedEnabled      bool                            `json:"speed_enabled"`
	SpeedMultiplier   float64                         `json:"speed_multiplier"`
	SpeedScope        string                          `json:"speed_scope"`
	LiveCanvas        *LiveCanvasPerfView             `json:"live_canvas,omitempty"`
	Shell             *ShellRuntimePerf               `json:"shell,omitempty"`
	AssetCache        *protocol.AssetCacheStats       `json:"asset_cache,omitempty"`
	AssetCacheTrace   *protocol.AssetCacheTraceReport `json:"asset_cache_trace,omitempty"`
	Sessions          []SessionPerfEntry              `json:"sessions"`
}

// HandleWorkerPerf stores the latest periodic performance sample for a worker without triggering SSE broadcasts.
// Ignored when opt-in performance telemetry is disabled.
func (m *Manager) HandleWorkerPerf(snap worker.WorkerPerfSnapshot) {
	if strings.TrimSpace(snap.SessionID) == "" || !m.store.Preferences().PerfTelemetryEnabled {
		return
	}
	m.mu.Lock()
	for _, ms := range m.sessions {
		if ms.view.ID == snap.SessionID {
			cp := snap
			ms.perf = &cp
			break
		}
	}
	m.mu.Unlock()
}

// PerfSnapshot returns an aggregate, privacy-free view of live performance metrics across all workers.
func (m *Manager) PerfSnapshot() PerfOverview {
	prefs := m.store.Preferences()
	totalRAM, availRAM := collectHostMemoryMB()
	m.mu.RLock()
	activeID := m.activeSessionID
	out := PerfOverview{
		Enabled:         prefs.PerfTelemetryEnabled,
		TimestampMs:     time.Now().UnixMilli(),
		LogicalCPUs:     runtime.NumCPU(),
		TotalRAMMB:      totalRAM,
		AvailRAMMB:      availRAM,
		SpeedEnabled:    prefs.SpeedEnabled,
		SpeedMultiplier: prefs.SpeedMultiplier,
		SpeedScope:      prefs.SpeedScope,
		Sessions:        make([]SessionPerfEntry, 0, len(m.sessions)),
	}
	ac := m.assetCache
	canvas := m.liveCanvas
	cacheEnabled := loading.For(prefs.LoadingAccelMode).LoginXML
	var totalCPU, totalWS, totalPriv float64
	for i, ms := range m.sessions {
		if ms.view.LoadingAccelMode != "" && loading.For(ms.view.LoadingAccelMode).LoginXML {
			cacheEnabled = true
		}
		entry := SessionPerfEntry{
			LoadingAccelMode: ms.view.LoadingAccelMode,
			Index:            i + 1,
			SessionID:        ms.view.ID,
			Channel:          ms.view.Channel,
			ServerKey:        ms.view.ServerKey,
			Stage:            ms.view.Stage,
			Active:           ms.view.ID == activeID,
			InRoom:           ms.view.InRoom,
			InBattle:         ms.view.InBattle,
		}
		if ms.perf != nil {
			cp := *ms.perf
			entry.Perf = &cp
			totalCPU += cp.CPUPct
			totalWS += cp.WorkingSetMB
			totalPriv += cp.PrivateMB
		}
		out.Sessions = append(out.Sessions, entry)
	}
	m.mu.RUnlock()
	// Canvas startup takes its host lock before reading Manager state.
	// Never wait for the host while holding even a read lock on Manager.
	if canvas != nil {
		if lcp := canvas.PerfStats(); lcp.PresentCount > 0 || lcp.WGCFrameCount > 0 {
			out.LiveCanvas = &LiveCanvasPerfView{
				PresentFPS:     lcp.PresentFPS,
				PresentCount:   lcp.PresentCount,
				WGCFrameCount:  lcp.WGCFrameCount,
				CoalescedCount: lcp.CoalescedCount,
				AvgPresentUs:   lcp.AvgPresentUs,
				MaxPresentUs:   lcp.MaxPresentUs,
			}
		}
	}
	// Sample shared asset cache metrics outside m.mu.RLock() so 3s UI perf polling never contends with Manager writers.
	if ac != nil && cacheEnabled {
		acs := ac.Stats()
		out.AssetCache = &acs
		act := ac.TraceReport()
		out.AssetCacheTrace = &act
	}
	m.subMu.RLock()
	sseClients := len(m.subscribers)
	m.subMu.RUnlock()
	out.Shell = m.shellPerf.Sample(sseClients)
	out.TotalWorkerCPUPct = float64(int64(totalCPU*100+0.5)) / 100
	out.TotalWorkerWSMB = float64(int64(totalWS*10+0.5)) / 10
	out.TotalWorkerPrivMB = float64(int64(totalPriv*10+0.5)) / 10
	return out
}

// ResetPerfTelemetry clears accumulated local perf traces, latency histograms, stall rings, and peaks
// across the main shell, shared asset cache, and all running workers without evicting cached assets.
func (m *Manager) ResetPerfTelemetry() PerfOverview {
	m.shellPerf.Reset()
	if m.assetCache != nil {
		m.assetCache.ResetTrace()
	}
	m.mu.Lock()
	sessions := append([]*managedSession(nil), m.sessions...)
	for _, ms := range m.sessions {
		ms.perf = nil
	}
	m.mu.Unlock()
	for _, ms := range sessions {
		if ms.shm != nil {
			ms.shm.BumpPerfReset()
			wakeWorkerHost(ms.shm)
		}
	}
	recordDiagEvent("[perf] telemetry counters & traces reset")
	return m.PerfSnapshot()
}

func (m *Manager) HandleWorkerReport(rep worker.WorkerReport) {
	m.shellPerf.IncWorkerReport()
	if rep.FlashSite != "" {
		m.WarmTurnAlertSound(rep.FlashSite)
		if derivedSite := normalizeLabyrinthSiteFromFlashSite(rep.FlashSite); derivedSite != "" {
			m.mu.Lock()
			if m.labyrinthSiteURL == "" {
				m.labyrinthSiteURL = derivedSite
			}
			m.mu.Unlock()
		}
		if rep.MovieHost == "" && rep.Stage == "" && rep.Error == "" && rep.RoleNick == "" && rep.RoleGrade == 0 &&
			rep.RoleFightPower == 0 && rep.Profile == nil && rep.MailSummary == nil && !rep.TCPKeyReady && !rep.TCPDisconnected &&
			rep.Room == nil && rep.Labyrinth == nil && rep.Chat == nil &&
			!hasStreamerWorkerReport(rep) &&
			rep.Attention == "" && rep.TurnDeadlineMs == 0 {
			return
		}
	}

	if m.tryFallbackDirectLoginPro(rep) {
		return
	}

	isAct := false
	becameActiveOnline := false
	var activeOnlinePID uint32
	stageOrBattleChanged := false
	labyrinthAutoOpenTrigger := false
	pvpChanged := false
	pvpAutoOpenTrigger := false
	bgMutedNewTurn := false
	bgMovieHost := ""
	bgMovieProxyPrefix := ""
	chatAlertTriggered := false
	var funnelEvent any
	m.mu.Lock()
	var found *managedSession
	for _, ms := range m.sessions {
		if ms.view.ID == rep.SessionID {
			found = ms
			break
		}
	}
	if found != nil {
		onlyPlaymod, pmPushURL, pmPushInput := m.ingestPlaymodWorkerReportLocked(found, rep)
		if onlyPlaymod {
			m.mu.Unlock()
			if pmPushURL != "" && pmPushInput != nil {
				go m.pushPlaymodInputToWorker(pmPushURL, *pmPushInput)
			}
			return
		}
		if pmPushURL != "" && pmPushInput != nil {
			go m.pushPlaymodInputToWorker(pmPushURL, *pmPushInput)
		}

		prevStage := found.view.Stage
		prevErr := found.view.Error
		prevInBattle := found.view.InBattle
		prevInRoom := found.view.InRoom
		prevRoomNo := found.view.RoomNo
		prevRoomType := found.room.RoomType
		prevRoomStarted := found.view.RoomStarted
		prevChannelNo := found.view.ChannelNo
		prevChannelName := found.view.ChannelName
		prevDungeon := found.view.DungeonName
		prevDifficulty := found.view.Difficulty
		prevTCPKeyReady := found.view.TCPKeyReady
		prevRoleNick := found.view.RoleNick
		prevAttention := found.view.Attention
		prevDeadline := found.view.TurnDeadlineMs
		publicChanged := false
		nowUTC := time.Now().UTC()
		var prevLabAutoSeq uint64
		if found.view.Labyrinth != nil {
			prevLabAutoSeq = found.view.Labyrinth.AutoOpenSeq
		}

		isAct = found.view.ID == m.activeSessionID
		if isAct && rep.Stage == "online" && found.view.Stage != "online" && found.shm != nil {
			becameActiveOnline = true
			activeOnlinePID = found.shm.WorkerPID()
		}
		if fe := found.buildFunnelEventPro(rep); fe != nil {
			funnelEvent = fe
		}
		if rep.Stage != "" {
			found.view.Stage = rep.Stage
		}
		if m.assetCache != nil && found.view.LoadingAccelMode != loading.Standard {
			// The first "online" only means the window is ready. Do not
			// release the startup gate until the game has actually logged in.
			switch {
			case rep.Stage == "closed" || rep.Stage == "error" || rep.RoleID != "" || rep.TCPKeyReady:
				m.assetCache.SetSessionBootCritical(found.view.ID, false)
			case rep.Stage == "logging_in" || rep.Stage == "loading":
				m.assetCache.SetSessionBootCritical(found.view.ID, true)
			}
		}
		if rep.MovieHost != "" {
			found.movieHost = normalizeMovieHost(rep.MovieHost)
		}
		if rep.MovieProxyPrefix != "" || rep.Stage == "loading" {
			found.movieProxyPrefix = rep.MovieProxyPrefix
		}
		if rep.Error != "" {
			found.view.Error = diaglog.SanitizeLine(rep.Error, 0)
			found.view.ErrorCode = rep.ErrorCode
		} else if rep.Stage != "" && rep.Stage != "error" {
			found.view.Error = ""
			found.view.ErrorCode = ""
		}
		if rep.Stage == "error" && (prevStage != "error" || prevErr != found.view.Error) {
			recordDiagEvent("[worker] error [%s/%s] code=%s err=%s", found.view.Channel, found.view.ServerKey, rep.ErrorCode, found.view.Error)
		}
		if rep.RoleID != "" {
			found.roleID = rep.RoleID
		}
		if rep.Profile != nil {
			cpProf := *rep.Profile
			if found.publicProfile != nil && found.publicProfile.RoleID != "" && cpProf.RoleID != "" && found.publicProfile.RoleID != cpProf.RoleID {
				// Character changed within the same session: invalidate old character's derived data.
				found.view.Labyrinth = nil
				found.mailSummary = nil
				found.clearRoomFieldsLocked()
			}
			found.publicProfile = &cpProf
			if cpProf.RoleID != "" {
				found.roleID = cpProf.RoleID
			}
			if cpProf.NickName != "" {
				found.view.RoleNick = cpProf.NickName
			}
			if cpProf.Grade > 0 {
				found.view.RoleGrade = cpProf.Grade
			}
			if cpProf.FightPower > 0 {
				found.view.RoleFightPower = cpProf.FightPower
			}
			publicChanged = true
		}
		if rep.RoleNick != "" {
			found.view.RoleNick = rep.RoleNick
		}
		if rep.RoleGrade > 0 {
			found.view.RoleGrade = rep.RoleGrade
		}
		if rep.RoleFightPower > 0 {
			found.view.RoleFightPower = rep.RoleFightPower
		}
		if rep.MailSummary != nil {
			cpMail := *rep.MailSummary
			found.mailSummary = &cpMail
			publicChanged = true
		}
		if rep.TCPDisconnected {
			found.view.TCPKeyReady = false
			found.clearRoomFieldsLocked()
			publicChanged = true
		}
		if rep.TCPKeyReady {
			found.view.TCPKeyReady = true
		}
		if rep.Stage == "error" || rep.Stage == "closed" {
			found.clearLivePublicDataLocked(nowUTC)
			publicChanged = true
		}
		if rep.Labyrinth != nil {
			cpLab := rep.Labyrinth.Clone()
			if cpLab.SiteURL != "" {
				m.labyrinthSiteURL = cpLab.SiteURL
			}
			if cpLab.HasData {
				found.view.Labyrinth = &cpLab
				publicChanged = true
				if isAct && cpLab.AutoOpenSeq > prevLabAutoSeq {
					labyrinthAutoOpenTrigger = true
				}
			}
		}
		pvpChanged, pvpAutoOpenTrigger = found.applyStreamerReportLocked(rep, isAct)
		extChanged := found.applyExtReportPro(rep)
		if rep.Room != nil {
			found.room = *rep.Room
			found.view.ChannelNo = rep.Room.ChannelNo
			found.view.ChannelName = rep.Room.ChannelName
			found.view.InRoom = rep.Room.InRoom
			found.view.InBattle = rep.Room.InBattle
			found.view.RoomNo = rep.Room.RoomNo
			found.view.DungeonName = rep.Room.DungeonName
			found.view.Difficulty = rep.Room.Difficulty
			found.view.RoomStarted = rep.Room.Started
			found.applyRoomPro(rep.Room)
			if rep.Room.MyTurn {
				found.view.Attention = "my_turn"
				found.view.TurnCountdown = rep.Room.TurnDuration
				found.view.TurnDeadlineMs = rep.Room.TurnDeadlineMs
			} else {
				found.view.Attention = ""
				found.view.TurnCountdown = 0
				found.view.TurnDeadlineMs = 0
			}
		} else if rep.AttentionExplicit {
			found.view.Attention = rep.Attention
			found.view.TurnCountdown = rep.TurnCountdown
			found.view.TurnDeadlineMs = rep.TurnDeadlineMs
		} else if rep.Attention != "" || rep.TurnDeadlineMs > 0 {
			found.view.Attention = rep.Attention
			found.view.TurnCountdown = rep.TurnCountdown
			found.view.TurnDeadlineMs = rep.TurnDeadlineMs
		}

		stageOrBattleChanged = found.view.Stage != prevStage ||
			found.view.Error != prevErr ||
			found.view.InBattle != prevInBattle ||
			found.view.RoleNick != prevRoleNick
		if publicChanged ||
			found.view.Stage != prevStage ||
			found.view.TCPKeyReady != prevTCPKeyReady ||
			found.view.InRoom != prevInRoom ||
			found.view.InBattle != prevInBattle ||
			found.view.RoomNo != prevRoomNo ||
			found.room.RoomType != prevRoomType ||
			found.view.RoomStarted != prevRoomStarted ||
			found.view.ChannelNo != prevChannelNo ||
			found.view.ChannelName != prevChannelName ||
			found.view.DungeonName != prevDungeon ||
			found.view.Difficulty != prevDifficulty {
			found.publicUpdatedAt = nowUTC
			m.bumpPublicRev()
		}
		becameNewTurn := found.view.Attention == "my_turn" &&
			(prevAttention != "my_turn" || (found.view.TurnDeadlineMs > 0 && found.view.TurnDeadlineMs != prevDeadline))
		if !isAct && found.view.Muted && becameNewTurn {
			bgMutedNewTurn = true
			bgMovieHost = found.movieHost
			bgMovieProxyPrefix = found.movieProxyPrefix
		}
		if rep.Chat != nil {
			chatAlertTriggered = m.ingestChatMessageLocked(found, *rep.Chat)
		}
		if extChanged && !stageOrBattleChanged && !publicChanged && !pvpChanged && !chatAlertTriggered && rep.Stage == "" && rep.Room == nil && rep.Labyrinth == nil && rep.Chat == nil {
			m.mu.Unlock()
			m.notifyExtPro()
			return
		}
	}
	m.mu.Unlock()

	if labyrinthAutoOpenTrigger {
		prefs := m.store.Preferences()
		if prefs.LabyrinthAutoOpen && !prefs.LabyrinthEnabled {
			if _, err := m.store.UpdatePreferences(func(p *account.Preferences) {
				p.LabyrinthEnabled = true
			}); err == nil {
				m.mu.RLock()
				hooks := m.hooks
				m.mu.RUnlock()
				if hooks != nil {
					hooks.OnVisualPrefsChanged()
				}
			}
		}
	}
	m.handleStreamerPostReport(pvpChanged, isAct, pvpAutoOpenTrigger)

	if activeOnlinePID != 0 {
		allowForegroundForPID(activeOnlinePID)
	}
	if becameActiveOnline {
		m.notifyActiveHooks(true)
	}
	if rep.RoleID != "" || rep.RoleNick != "" || rep.RoleGrade > 0 {
		m.store.UpdateAccountProfile(rep.AccountID, rep.RoleID, rep.RoleNick, rep.RoleGrade, rep.RoleFightPower)
	}
	if isAct && rep.Room != nil {
		m.syncEditionSessionContext()
	}
	if bgMutedNewTurn && m.turnSound != nil {
		prefs := m.store.Preferences()
		// Strict 4-tier audio priority:
		// L1 GlobalMute: silences all game audio AND turn alert sound.
		// L2 AudioFollow: only play alert when background session is muted by AudioFollow
		//    (prevents duplicating native game audio and respects explicit manual mute).
		// L3 TurnAlertEnabled: master switch for turn alerts.
		// L4 TurnAlertSound: independent audio toggle.
		if !prefs.GlobalMute && prefs.AudioFollow && prefs.TurnAlertEnabled && prefs.TurnAlertSound {
			m.turnSound.Play(bgMovieHost, bgMovieProxyPrefix)
		}
	}
	if stageOrBattleChanged {
		m.mu.RLock()
		hooks := m.hooks
		m.mu.RUnlock()
		if hooks != nil {
			hooks.OnSessionStateUpdated()
		}
		m.nudgeLiveCapture()
	}
	if chatAlertTriggered {
		m.shellPerf.IncChatAlert()
		m.notifyChatBubbleHooks()
	}
	m.flushFunnelEventPro(funnelEvent)
	m.BroadcastState()
}

// RefreshAccountLabels updates running session display remarks/usernames when user edits an account.
func (m *Manager) RefreshAccountLabels() {
	snap := m.store.Snapshot()
	accMap := make(map[string]account.AccountView, len(snap.Accounts))
	for _, a := range snap.Accounts {
		accMap[a.ID] = a
	}
	grpMap := make(map[string]account.Group, len(snap.Groups))
	for _, g := range snap.Groups {
		grpMap[g.ID] = g
	}
	m.mu.Lock()
	changed := false
	for _, ms := range m.sessions {
		if a, ok := accMap[ms.view.AccountID]; ok {
			prevUser, prevRemark := ms.view.Username, ms.view.Remark
			prevSrvName, prevSrvShort := ms.view.ServerName, ms.view.ServerShort
			ms.view.Username = a.Username
			ms.view.Remark = a.Remark
			ms.view.HasSecondaryPassword = a.HasSecondaryPassword
			ms.view.Channel = a.Channel
			if g, gok := grpMap[a.GroupID]; gok {
				ms.view.Channel = protocol.NormalizeChannelID(g.Channel)
				ms.view.ServerKey = g.ServerKey
				ms.view.ServerName, ms.view.ServerShort = protocol.ResolveChannelServerDisplay(g.Channel, g.ServerKey)
			}
			if ms.view.Username != prevUser || ms.view.Remark != prevRemark ||
				ms.view.ServerName != prevSrvName || ms.view.ServerShort != prevSrvShort {
				changed = true
			}
		}
	}
	hooks := m.hooks
	m.mu.Unlock()
	if changed {
		if hooks != nil {
			hooks.OnSessionStateUpdated()
		}
		m.pushLiveCanvasMetadata()
	}
}

// SetFlashQuality persists Flash Quality2 ("low"|"medium"|"high"|"best") and hot-switches all running workers live!
func (m *Manager) SetFlashQuality(quality string) (account.Preferences, error) {
	q := strings.ToLower(strings.TrimSpace(quality))
	switch q {
	case "low", "medium", "high", "best":
	default:
		return m.store.Preferences(), fmt.Errorf("无效 Flash 画质档位: %q", quality)
	}
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.FlashQuality = q
	})
	if err != nil {
		return p, err
	}

	code := worker.FlashQualityCode(q)
	m.mu.RLock()
	sessions := append([]*managedSession(nil), m.sessions...)
	m.mu.RUnlock()

	for _, ms := range sessions {
		if ms.shm != nil {
			ms.shm.SetFlashQuality(code)
			wakeWorkerHost(ms.shm)
		}
	}

	m.BroadcastState()
	return p, nil
}

// SetLoadingAccelMode persists the 3-tier login loading acceleration mode ("standard" | "fast" | "turbo").
// Running sessions keep their policy until an explicit refresh or new login.
func (m *Manager) SetLoadingAccelMode(mode string) (account.Preferences, error) {
	norm := strings.ToLower(strings.TrimSpace(mode))
	switch norm {
	case loading.Standard, loading.Fast, loading.Turbo:
	default:
		return m.store.Preferences(), fmt.Errorf("无效加载加速模式: %q", mode)
	}
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.LoadingAccelMode = norm
	})
	if err != nil {
		return p, err
	}
	m.BroadcastState()
	return p, nil
}

// Keep the normal-speed policy and the optional manual speedup guard independent.
func (m *Manager) SetBackgroundSyncPreferences(mode *string, speedBattleSync *bool) (account.Preferences, error) {
	var norm string
	if mode != nil {
		norm = strings.ToLower(strings.TrimSpace(*mode))
		switch norm {
		case "off", "smart", "always":
		default:
			return m.store.Preferences(), fmt.Errorf("无效后台同步模式: %q", *mode)
		}
	}
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		if mode != nil {
			pref.BackgroundSyncMode = norm
		}
		if speedBattleSync != nil {
			pref.SpeedBattleSync = *speedBattleSync
		}
	})
	if err != nil {
		return p, err
	}

	code := worker.BackgroundSyncCode(p.BackgroundSyncMode)
	m.mu.RLock()
	for _, ms := range m.sessions {
		if ms.shm != nil {
			ms.shm.SetBackgroundSyncMode(code)
			ms.shm.SetSpeedBattleSync(p.SpeedBattleSync)
			wakeWorkerHost(ms.shm)
		}
	}
	m.mu.RUnlock()

	m.BroadcastState()
	return p, nil
}

// SetPerfTelemetryEnabled toggles opt-in worker performance telemetry live without restarting accounts.
// When disabled, all workers stop sampling immediately and cached perf snapshots are cleared.
func (m *Manager) SetPerfTelemetryEnabled(enabled bool) (account.Preferences, error) {
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.PerfTelemetryEnabled = enabled
	})
	if err != nil {
		return p, err
	}

	if m.assetCache != nil {
		m.assetCache.SetTraceEnabled(enabled)
	}
	if enabled {
		m.shellPerf.Reset()
	}

	m.mu.Lock()
	sessions := append([]*managedSession(nil), m.sessions...)
	if !enabled {
		for _, ms := range m.sessions {
			ms.perf = nil
		}
	}
	m.mu.Unlock()

	for _, ms := range sessions {
		if ms.shm != nil {
			ms.shm.SetPerfTelemetry(enabled)
			wakeWorkerHost(ms.shm)
		}
	}

	m.BroadcastState()
	return p, nil
}

// SetBackgroundCapture toggles live capturable background / pseudo-minimize mode across all running
// Flash workers without restarting or re-logging in accounts.
func (m *Manager) SetBackgroundCapture(enabled bool) (account.Preferences, error) {
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.BackgroundCapture = enabled
	})
	if err != nil {
		return p, err
	}

	m.mu.RLock()
	m.syncWorkersBackgroundCaptureLocked(p)
	m.mu.RUnlock()

	m.BroadcastState()
	return p, nil
}

func (m *Manager) effectiveSessionBgCaptureLocked(sessID string, prefs account.Preferences) bool {
	if prefs.BackgroundCapture {
		return true
	}
	if !prefs.LiveCaptureEnabled {
		return false
	}
	if m.liveCaptureLockedSessionID != "" {
		return m.liveCaptureLockedSessionID == sessID
	}
	return m.activeSessionID != "" && m.activeSessionID == sessID
}

func (m *Manager) syncWorkersBackgroundCaptureLocked(prefs account.Preferences) {
	for _, ms := range m.sessions {
		if ms.shm == nil {
			continue
		}
		want := m.effectiveSessionBgCaptureLocked(ms.view.ID, prefs)
		if ms.shm.BackgroundCapture() != want {
			ms.shm.SetBackgroundCapture(want)
			if !ms.shm.HoldVisible() {
				wakeWorkerHost(ms.shm)
			}
		}
	}
}

// HasAnyCapturableBackgroundSession reports whether global background capture or active live capture
// requires workers to park off-screen rather than hide when mainHWND minimizes.
func (m *Manager) HasAnyCapturableBackgroundSession() bool {
	prefs := m.store.Preferences()
	return prefs.BackgroundCapture || prefs.LiveCaptureEnabled
}

func (m *Manager) applyLiveCanvasStateToChannel(c *liveCanvasChannel) {
	if c == nil {
		return
	}
	prefs := m.store.Preferences()
	lay, cw, chPx, dark, curOn, hasTgt, locked, status := m.buildLiveCanvasSnapshot(prefs)
	c.SetLayoutAndOptions(
		lay.MainHWND,
		lay.HostVisible,
		lay.MainLeft, lay.MainTop, lay.MainRight, lay.MainBottom,
		lay.StageX, lay.StageY, lay.StageX+lay.StageW, lay.StageY+lay.StageH,
		cw, chPx,
		dark,
		curOn,
		hasTgt,
		locked,
		status,
	)
	compat, _ := m.EffectiveLiveCaptureCompat(prefs)
	c.SetCompatCapture(compat)
	tgt := m.resolveLiveMirrorTarget()
	mode := liveCaptureModeWGCHW
	if m.liveCanvas != nil {
		mode = m.liveCanvas.DesiredMode()
	}
	c.SetCaptureTarget(tgt.HWND, tgt.SessionID, mode)
	m.syncLiveCanvasPVPHUDToChannel(c)
	m.syncLiveCanvasPlaymodToChannel(c)
}

func (m *Manager) buildLiveCanvasSnapshot(prefs account.Preferences) (
	lay StageLayoutInfo,
	canvasW, canvasH int,
	darkTitlebar bool,
	cursorEnabled bool,
	hasTarget bool,
	isLocked bool,
	statusText string,
) {
	canvasW, canvasH = ParseLiveCaptureResolution(prefs.LiveCaptureResolution)
	if m.themeMgr != nil {
		darkTitlebar = m.themeMgr.State().Native.DarkTitlebar
	}
	m.mu.RLock()
	lay = m.lastStageLayout
	// The canvas parks behind the workbench. Only its cursor transform
	// follows the captured account, which may live on another monitor.
	stage := lay
	lockedID := m.liveCaptureLockedSessionID
	activeID := m.activeSessionID
	targetID := lockedID
	if targetID == "" {
		targetID = activeID
	}
	var targetLabel string
	for _, ms := range m.sessions {
		if ms.view.ID == targetID {
			if ms.view.Detached {
				stage = ms.detachedLayout
			}
			targetLabel = sessionDisplayLabel(ms.view)
			break
		}
	}
	m.mu.RUnlock()

	lay.StageX, lay.StageY = stage.StageX, stage.StageY
	lay.StageW, lay.StageH = stage.StageW, stage.StageH
	if !stage.HostVisible {
		// An empty stage disables cursor tracking without changing the
		// capture target or requiring an extra shared-memory flag.
		lay.StageW, lay.StageH = 0, 0
	}
	hasTarget = targetID != ""
	isLocked = lockedID != ""
	targetIsActive := targetID != "" && targetID == activeID
	cursorEnabled = prefs.LiveCaptureCursor && targetIsActive

	if isLocked && targetLabel != "" {
		statusText = fmt.Sprintf("等待已锁定账号画面：%s", targetLabel)
	} else if targetLabel != "" {
		statusText = fmt.Sprintf("正在连接账号画面：%s", targetLabel)
	} else {
		statusText = "等待登录游戏账号 · 请在抖音直播伴侣或 OBS 中「窗口采集」此窗口"
	}
	return
}

func (m *Manager) syncLiveCanvasHost(prefs account.Preferences) error {
	if m.liveCanvas == nil {
		return nil
	}
	if !prefs.LiveCaptureEnabled || !ProbeWGCCapabilities().Supported {
		m.liveCanvas.Stop()
		return nil
	}
	exePath, err := m.resolveWorkerExePath()
	if err != nil {
		exePath = m.exePath
	}
	return m.liveCanvas.EnsureRunning(exePath, m.job, m.applyLiveCanvasStateToChannel)
}

func (m *Manager) pushLiveCanvasMetadata() {
	if m.liveCanvas == nil {
		return
	}
	ch := m.liveCanvas.Channel()
	if ch == nil {
		return
	}
	m.applyLiveCanvasStateToChannel(ch)
}

func (m *Manager) nudgeLiveCapture() {
	if m.liveCanvas == nil {
		return
	}
	ch := m.liveCanvas.Channel()
	if ch == nil {
		return
	}
	prefs := m.store.Preferences()
	if !prefs.LiveCaptureEnabled {
		ch.SetCaptureTarget(0, "", m.liveCanvas.DesiredMode())
		return
	}
	tgt := m.resolveLiveMirrorTarget()
	ch.SetCaptureTarget(tgt.HWND, tgt.SessionID, m.liveCanvas.DesiredMode())
}

func (m *Manager) notifyLiveCaptureConfigChanged() {
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks != nil {
		hooks.OnLiveCaptureConfigChanged()
	}
}

func (m *Manager) resolveLiveMirrorTarget() liveMirrorTarget {
	prefs := m.store.Preferences()
	if !prefs.LiveCaptureEnabled {
		return liveMirrorTarget{Enabled: false}
	}

	m.mu.RLock()
	defer m.mu.RUnlock()

	targetID := m.liveCaptureLockedSessionID
	if targetID == "" {
		targetID = m.activeSessionID
	}
	if targetID == "" {
		return liveMirrorTarget{Enabled: true}
	}
	for _, ms := range m.sessions {
		if ms.view.ID != targetID {
			continue
		}
		lbl := sessionDisplayLabel(ms.view)
		if ms.shm == nil || ms.view.Stage == "browser_login" || ms.view.Stage == "error" {
			return liveMirrorTarget{
				Enabled:   true,
				SessionID: ms.view.ID,
				Label:     lbl,
			}
		}
		return liveMirrorTarget{
			Enabled:   true,
			SessionID: ms.view.ID,
			Label:     lbl,
			HWND:      ms.shm.FlashHostHWND(),
		}
	}
	return liveMirrorTarget{Enabled: true}
}

func (m *Manager) LiveCaptureState() LiveCaptureStatus {
	caps := ProbeWGCCapabilities()
	var info liveCanvasInfo
	if m.liveCanvas != nil {
		info = m.liveCanvas.Info()
	}
	prefs := m.store.Preferences()
	cw, ch := ParseLiveCaptureResolution(prefs.LiveCaptureResolution)

	m.mu.RLock()
	lockedID := m.liveCaptureLockedSessionID
	activeID := m.activeSessionID
	var targetID, targetLabel string
	if prefs.LiveCaptureEnabled {
		wantID := lockedID
		if wantID == "" {
			wantID = activeID
		}
		for _, ms := range m.sessions {
			if ms.view.ID == wantID {
				targetID = ms.view.ID
				targetLabel = sessionDisplayLabel(ms.view)
				break
			}
		}
	}
	m.mu.RUnlock()

	borderless := caps.Borderless
	if info.CaptureRunning {
		borderless = info.CaptureBorderless
	}
	backendName := liveCaptureBackendName(info.CaptureBackend)
	if backendName == "" && prefs.LiveCaptureEnabled && m.liveCanvas != nil {
		backendName = liveCaptureModeName(m.liveCanvas.DesiredMode())
	}
	targetIsActive := targetID != "" && targetID == activeID
	compatMode, compatOverride := m.EffectiveLiveCaptureCompat(prefs)
	return LiveCaptureStatus{
		Supported:       caps.Supported,
		Borderless:      borderless,
		Running:         info.Active && info.CaptureRunning,
		Backend:         backendName,
		CanvasReady:     info.Active && info.Ready,
		CanvasTitle:     liveCanvasWindowTitle,
		CanvasWidth:     cw,
		CanvasHeight:    ch,
		CursorActive:    prefs.LiveCaptureEnabled && prefs.LiveCaptureCursor && targetIsActive,
		TargetSessionID: targetID,
		TargetLabel:     targetLabel,
		LockedSessionID: lockedID,
		CompatMode:      compatMode,
		CompatOverride:  compatOverride,
		LastError:       info.LastError,
	}
}

// SetLiveCaptureEnabled toggles out-of-band WGC live capture onto the tucked fixed-size canvas
// ("直播画布") without restarting or touching any Flash worker process.
func (m *Manager) SetLiveCaptureEnabled(enabled bool) (account.Preferences, error) {
	if enabled && !ProbeWGCCapabilities().Supported {
		return m.store.Preferences(), errors.New("当前 Windows 版本不支持窗口采集（需要 Windows 10 1903 及以上版本）")
	}
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.LiveCaptureEnabled = enabled
		if !enabled {
			pref.LiveCaptureBackdrop = false
		}
	})
	if err != nil {
		return p, err
	}

	m.mu.Lock()
	if !enabled {
		m.liveCaptureLockedSessionID = ""
	}
	m.syncWorkersBackgroundCaptureLocked(p)
	m.mu.Unlock()

	if err := m.syncLiveCanvasHost(p); err != nil && enabled {
		log.Printf("[live-capture] live canvas launch error: %v", err)
	}

	m.nudgeLiveCapture()
	m.notifyLiveCaptureConfigChanged()
	m.BroadcastState()
	return p, nil
}

// SetLiveCaptureResolution updates the fixed 5:3 output resolution of "直播画布".
func (m *Manager) SetLiveCaptureResolution(preset string) (account.Preferences, error) {
	norm := strings.ToLower(strings.TrimSpace(preset))
	switch norm {
	case "1000x600", "1250x750", "1500x900":
	default:
		return m.store.Preferences(), errors.New("不支持的直播画布分辨率预设")
	}
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.LiveCaptureResolution = norm
	})
	if err != nil {
		return p, err
	}
	m.pushLiveCanvasMetadata()
	m.BroadcastState()
	return p, nil
}

// SetLiveCaptureBackdrop is retained only for API backward compatibility; live canvas now uses a
// pure GPU zero-readback SwapChain pipeline and never copies full frames back into SHM/mainHWND.
func (m *Manager) SetLiveCaptureBackdrop(_ bool) (account.Preferences, error) {
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.LiveCaptureBackdrop = false
	})
	if err != nil {
		return p, err
	}
	m.BroadcastState()
	return p, nil
}

// SetLiveCaptureCompatOverride applies a process-lifetime CLI override (e.g. --compat-capture)
// without modifying persisted store.json preferences.
func (m *Manager) SetLiveCaptureCompatOverride(enabled bool) {
	m.mu.Lock()
	v := enabled
	m.liveCaptureCompatOverride = &v
	m.mu.Unlock()
	m.pushLiveCanvasMetadata()
	m.BroadcastState()
}

// EffectiveLiveCaptureCompat returns whether BitBlt compatibility SwapChain mode
// (DXGI_SWAP_EFFECT_DISCARD, BufferCount=1) is active, and whether it comes from a CLI override.
func (m *Manager) EffectiveLiveCaptureCompat(prefs account.Preferences) (enabled bool, overridden bool) {
	m.mu.RLock()
	ov := m.liveCaptureCompatOverride
	m.mu.RUnlock()
	if ov != nil {
		return *ov, true
	}
	return prefs.LiveCaptureCompat, false
}

// SetLiveCaptureCompat toggles BitBlt compatibility SwapChain mode in persisted preferences
// and hot-reconfigures any running "直播画布" subprocess without restarting it.
func (m *Manager) SetLiveCaptureCompat(enabled bool) (account.Preferences, error) {
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.LiveCaptureCompat = enabled
	})
	if err != nil {
		return p, err
	}
	m.pushLiveCanvasMetadata()
	m.BroadcastState()
	return p, nil
}

// SetLiveCaptureCursor toggles live mouse cursor rendering on "直播画布".
func (m *Manager) SetLiveCaptureCursor(enabled bool) (account.Preferences, error) {
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.LiveCaptureCursor = enabled
	})
	if err != nil {
		return p, err
	}
	m.pushLiveCanvasMetadata()
	m.BroadcastState()
	return p, nil
}

// SetLiveCaptureLock locks live capture output to a specific running session (or clears lock when sessionID=="").
// Locking a session automatically enables LiveCaptureEnabled and keeps only that session parked/capturable when in background.
func (m *Manager) SetLiveCaptureLock(sessionID string) error {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID != "" && !ProbeWGCCapabilities().Supported {
		return errors.New("当前 Windows 版本不支持窗口采集（需要 Windows 10 1903 及以上版本）")
	}
	m.mu.RLock()
	if sessionID != "" {
		found := false
		for _, ms := range m.sessions {
			if ms.view.ID == sessionID {
				found = true
				break
			}
		}
		if !found {
			m.mu.RUnlock()
			return errors.New("目标账号会话不存在或已退出")
		}
	}
	m.mu.RUnlock()

	prefs := m.store.Preferences()
	if sessionID != "" && !prefs.LiveCaptureEnabled {
		updated, err := m.store.UpdatePreferences(func(p *account.Preferences) {
			p.LiveCaptureEnabled = true
		})
		if err != nil {
			return err
		}
		prefs = updated
	}

	m.mu.Lock()
	m.liveCaptureLockedSessionID = sessionID
	m.syncWorkersBackgroundCaptureLocked(prefs)
	m.mu.Unlock()

	_ = m.syncLiveCanvasHost(prefs)
	m.pushLiveCanvasMetadata()
	m.nudgeLiveCapture()
	m.notifyLiveCaptureConfigChanged()
	m.BroadcastState()
	return nil
}

// SetFontEnhance persists whether newly launched Flash worker processes enhance legacy device fonts.
func (m *Manager) SetFontEnhance(enabled bool) (account.Preferences, error) {
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.FontEnhance = enabled
	})
	if err != nil {
		return p, err
	}
	m.BroadcastState()
	return p, nil
}

func (m *Manager) SetSidebarLayout(widthDIP int, collapsed bool, notifyWindow bool) (account.Preferences, error) {
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		if widthDIP >= 175 && widthDIP <= 420 {
			pref.SidebarWidth = widthDIP
		}
		pref.SidebarCollapsed = collapsed
	})
	if err != nil {
		return p, err
	}
	if notifyWindow {
		m.mu.RLock()
		hooks := m.hooks
		m.mu.RUnlock()
		if hooks != nil {
			hooks.OnSidebarLayoutChanged(p.SidebarWidth, p.SidebarCollapsed)
		}
	}
	m.BroadcastState()
	return p, nil
}

func (m *Manager) ApplyWindowPreset(preset string) error {
	p, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
		pref.WindowPreset = preset
		pref.WindowMaximized = (preset == "maximized")
	})
	if err != nil {
		return err
	}
	_ = p
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks != nil {
		hooks.ApplyWindowPreset(preset)
	}
	m.trackFeaturePro("window_preset", preset)
	m.BroadcastState()
	return nil
}

// HandleCloseDecision processes the user's choice from the close confirmation modal:
// "cancel" dismisses the modal; "tray" minimizes to system tray; "exit" terminates the app.
// When remember is true for "tray" or "exit", it persists CloseAction so future clicks skip the prompt.
func (m *Manager) HandleCloseDecision(action string, remember bool) error {
	norm := strings.ToLower(strings.TrimSpace(action))
	switch norm {
	case "cancel", "tray", "exit":
	default:
		return fmt.Errorf("无效的关闭操作: %s", action)
	}
	if remember && (norm == "tray" || norm == "exit") {
		if _, err := m.store.UpdatePreferences(func(pref *account.Preferences) {
			pref.CloseAction = norm
		}); err != nil {
			return err
		}
		m.BroadcastState()
	}
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks != nil {
		switch norm {
		case "cancel":
			hooks.CancelCloseConfirm()
		case "tray":
			hooks.MinimizeToTray()
		case "exit":
			hooks.ForceCloseWindow()
		}
	}
	return nil
}

func (m *Manager) ActiveFlashHostHWND() uintptr {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ms := range m.sessions {
		if ms.view.ID == m.activeSessionID && ms.shm != nil {
			return ms.shm.FlashHostHWND()
		}
	}
	return 0
}

func (m *Manager) ActiveFrameChannel() *worker.FrameChannel {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ms := range m.sessions {
		if ms.view.ID == m.activeSessionID && !ms.view.Detached {
			return ms.shm
		}
	}
	return nil
}

func (m *Manager) MarkWindowPresetIfChanged(preset string) {
	cur := m.store.Preferences()
	if cur.WindowPreset == preset {
		return
	}
	_, err := m.store.UpdatePreferences(func(p *account.Preferences) {
		p.WindowPreset = preset
		p.WindowMaximized = (preset == "maximized")
	})
	if err == nil {
		m.BroadcastState()
	}
}

func packHotkeyBindings(prefs account.Preferences) flashhost.HotkeyBindings {
	_, hkGuides, _ := flashhost.NormalizeHotkey(prefs.HotkeyToggleGuides)
	_, hkSpeed, _ := flashhost.NormalizeHotkey(prefs.HotkeyToggleSpeed)
	_, hkPrev, _ := flashhost.NormalizeHotkey(prefs.HotkeyPrevSession)
	_, hkNext, _ := flashhost.NormalizeHotkey(prefs.HotkeyNextSession)
	_, hkPower, _ := flashhost.NormalizeHotkey(prefs.HotkeyTogglePowerTable)

	var presetMask uint32
	if prefs.SpeedPresetHotkeys {
		explicit := [5]uint32{hkGuides, hkSpeed, hkPrev, hkNext, hkPower}
		n := len(prefs.SpeedPresets)
		if n > 9 {
			n = 9
		}
		for i := 0; i < n; i++ {
			slotPacked := flashhost.HotkeyModAlt | uint32('1'+i)
			conflict := false
			for _, ex := range explicit {
				if ex != 0 && ex == slotPacked {
					conflict = true
					break
				}
			}
			if !conflict {
				presetMask |= 1 << uint(i)
			}
		}
	}

	return flashhost.HotkeyBindings{
		ToggleGuides:     hkGuides,
		ToggleSpeed:      hkSpeed,
		PrevSession:      hkPrev,
		NextSession:      hkNext,
		TogglePowerTable: hkPower,
		SpeedPresetMask:  presetMask,
	}
}

func applySessionSpeedLocked(ms *managedSession) {
	eff := 1.0
	if ms.speedEnabled {
		eff = ms.speedTarget
	}
	if ov, ok := ms.playmodSpeedOverrideLocked(); ok {
		eff = ov
	}
	ms.view.SpeedEnabled = ms.speedEnabled
	ms.view.SpeedMultiplier = ms.speedTarget
	ms.view.EffectiveSpeed = eff
	if ms.shm != nil {
		ms.shm.SetSpeedCenti(flashhost.SpeedToCenti(eff))
		wakeWorkerHost(ms.shm)
	}
}

// SetSpeedDisclaimerAccepted persists the user's speed compliance notice status.
// Revoking acceptance immediately turns off active manual speed on all sessions.
func (m *Manager) SetSpeedDisclaimerAccepted(accepted bool) (account.Preferences, error) {
	if !accepted {
		m.mu.Lock()
		for _, ms := range m.sessions {
			if ms.speedEnabled {
				ms.speedEnabled = false
				applySessionSpeedLocked(ms)
			}
		}
		m.mu.Unlock()
	}
	updated, err := m.store.UpdatePreferences(func(p *account.Preferences) {
		p.SpeedDisclaimerAccepted = accepted
		if !accepted {
			p.SpeedEnabled = false
		}
	})
	if err != nil {
		return updated, err
	}
	m.BroadcastState()
	return updated, nil
}

// PromptSpeedDisclaimerNative invokes the native desktop confirmation dialog if available.
// It returns (accepted, prompted): prompted=false indicates no native hook is attached.
func (m *Manager) PromptSpeedDisclaimerNative(sessionID string) (accepted bool, prompted bool) {
	if m.store.Preferences().SpeedDisclaimerAccepted {
		return true, false
	}
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	dh, ok := hooks.(speedDisclaimerHook)
	if !ok || dh == nil {
		return false, false
	}
	if !dh.ConfirmSpeedDisclaimer(sessionID) {
		return false, true
	}
	_, err := m.SetSpeedDisclaimerAccepted(true)
	return err == nil, true
}

func (m *Manager) ensureSpeedDisclaimerConfirmed(sessionID string) bool {
	accepted, _ := m.PromptSpeedDisclaimerNative(sessionID)
	return accepted
}

// UpdateSpeedState updates global or per-session speed state, persists preferences, and hot-switches workers immediately.
func (m *Manager) UpdateSpeedState(enabled *bool, multiplier *float64, scope *string) (account.Preferences, error) {
	curPrefs := m.store.Preferences()
	if enabled != nil && *enabled && !curPrefs.SpeedDisclaimerAccepted {
		return curPrefs, ErrSpeedDisclaimerRequired
	}
	nextScope := curPrefs.SpeedScope
	if scope != nil {
		if strings.EqualFold(strings.TrimSpace(*scope), "active") {
			nextScope = "active"
		} else {
			nextScope = "all"
		}
	}

	var normMult float64
	if multiplier != nil {
		normMult = account.NormalizeSpeedValue(*multiplier)
	}

	m.mu.Lock()
	var activeSess *managedSession
	for _, ms := range m.sessions {
		if ms.view.ID == m.activeSessionID {
			activeSess = ms
			break
		}
	}

	nextPrefEnabled := curPrefs.SpeedEnabled
	nextPrefMult := curPrefs.SpeedMultiplier
	if multiplier != nil {
		nextPrefMult = normMult
	}
	if enabled != nil {
		nextPrefEnabled = *enabled
	}

	if nextScope == "active" {
		if activeSess != nil {
			if multiplier != nil {
				activeSess.speedTarget = normMult
			} else if activeSess.speedTarget <= 0 {
				activeSess.speedTarget = nextPrefMult
			}
			if enabled != nil {
				activeSess.speedEnabled = *enabled
			}
			applySessionSpeedLocked(activeSess)
			nextPrefEnabled = activeSess.speedEnabled
			nextPrefMult = activeSess.speedTarget
		}
	} else {
		// Scope == "all": synchronize every running session to the unified speed state.
		if scope != nil && curPrefs.SpeedScope == "active" && activeSess != nil && enabled == nil && multiplier == nil {
			// Adopting global scope from per-session mode inherits the currently active session's state.
			nextPrefEnabled = activeSess.speedEnabled
			nextPrefMult = activeSess.speedTarget
		}
		for _, ms := range m.sessions {
			ms.speedEnabled = nextPrefEnabled
			ms.speedTarget = nextPrefMult
			applySessionSpeedLocked(ms)
		}
	}
	m.mu.Unlock()

	updated, err := m.store.UpdatePreferences(func(p *account.Preferences) {
		p.SpeedScope = nextScope
		p.SpeedEnabled = nextPrefEnabled
		p.SpeedMultiplier = nextPrefMult
	})
	if err != nil {
		return updated, err
	}
	m.BroadcastState()
	return updated, nil
}

// ToggleSpeedState toggles manual speed on/off for the active scope and returns
// ErrSpeedDisclaimerRequired if turning speed on before the user confirms the notice.
func (m *Manager) ToggleSpeedState() (account.Preferences, bool, error) {
	if m.isActiveManualSpeedLockedOff() {
		return m.store.Preferences(), false, nil
	}
	prefs := m.store.Preferences()
	m.mu.RLock()
	var curEnabled bool
	foundActive := false
	if prefs.SpeedScope == "active" {
		for _, ms := range m.sessions {
			if ms.view.ID == m.activeSessionID {
				curEnabled = ms.speedEnabled
				foundActive = true
				break
			}
		}
	}
	m.mu.RUnlock()
	if !foundActive {
		curEnabled = prefs.SpeedEnabled
	}
	next := !curEnabled
	updated, err := m.UpdateSpeedState(&next, nil, nil)
	return updated, next, err
}

func (m *Manager) ToggleSpeedHotkey() {
	if m.isActiveManualSpeedLockedOff() {
		return
	}
	updated, next, err := m.ToggleSpeedState()
	if errors.Is(err, ErrSpeedDisclaimerRequired) {
		if !m.ensureSpeedDisclaimerConfirmed("") {
			return
		}
		updated, next, err = m.ToggleSpeedState()
	}
	if err != nil {
		return
	}
	res := "disabled"
	if next {
		res = fmt.Sprintf("enabled_%.2fx", updated.SpeedMultiplier)
	}
	m.trackFeaturePro("speed_toggle", res)
}

// ToggleSpeedPresetValue implements unified switch-or-toggle semantics for preset chips and Alt+1..9 hotkeys:
//   - If speed is already enabled at the same target multiplier, turn speed OFF (back to 1.0x) while remembering target;
//   - Otherwise, switch immediately to target multiplier and enable speed (or turn OFF when target is 1.0x).
func (m *Manager) ToggleSpeedPresetValue(mult float64) (account.Preferences, bool, error) {
	if m.isActiveManualSpeedLockedOff() {
		return m.store.Preferences(), false, nil
	}
	target := account.NormalizeSpeedValue(mult)
	if target == 1.0 {
		off := false
		updated, err := m.UpdateSpeedState(&off, nil, nil)
		return updated, false, err
	}

	prefs := m.store.Preferences()
	m.mu.RLock()
	var curEnabled bool
	var curMult float64
	foundActive := false
	if prefs.SpeedScope == "active" {
		for _, ms := range m.sessions {
			if ms.view.ID == m.activeSessionID {
				curEnabled = ms.speedEnabled
				curMult = ms.speedTarget
				foundActive = true
				break
			}
		}
	}
	m.mu.RUnlock()
	if !foundActive {
		curEnabled = prefs.SpeedEnabled
		curMult = prefs.SpeedMultiplier
	}

	if curEnabled && flashhost.SpeedToCenti(curMult) == flashhost.SpeedToCenti(target) {
		off := false
		updated, err := m.UpdateSpeedState(&off, nil, nil)
		return updated, false, err
	}
	on := true
	updated, err := m.UpdateSpeedState(&on, &target, nil)
	return updated, true, err
}

// ToggleSpeedPresetByIndex triggers preset slot (0..8) via Alt+1..9 or UI index.
func (m *Manager) ToggleSpeedPresetByIndex(slot int) {
	prefs := m.store.Preferences()
	if !prefs.SpeedPresetHotkeys || slot < 0 || slot >= len(prefs.SpeedPresets) {
		return
	}
	target := prefs.SpeedPresets[slot]
	updated, enabledNow, err := m.ToggleSpeedPresetValue(target)
	if errors.Is(err, ErrSpeedDisclaimerRequired) {
		if !m.ensureSpeedDisclaimerConfirmed("") {
			return
		}
		updated, enabledNow, err = m.ToggleSpeedPresetValue(target)
	}
	if err != nil {
		return
	}
	res := fmt.Sprintf("slot%d_disabled", slot+1)
	if enabledNow {
		res = fmt.Sprintf("slot%d_%.2fx", slot+1, updated.SpeedMultiplier)
	}
	m.trackFeaturePro("speed_preset", res)
}

func (m *Manager) ToggleGuidesHotkey() {
	next, err := m.store.ToggleGuidesByHotkey()
	if err != nil {
		return
	}
	res := "disabled"
	if next.GuidesEnabled || next.HeightGuidesEnabled {
		res = "enabled"
	}
	m.trackFeaturePro("guides_toggle", res)
	m.NotifyVisualPrefsChanged()
	m.BroadcastState()
}

// CloseActiveSession closes the currently active session (browser-style Ctrl+W / Ctrl+F4).
func (m *Manager) CloseActiveSession() {
	m.mu.RLock()
	sid := m.activeSessionID
	m.mu.RUnlock()
	if sid == "" {
		return
	}
	_ = m.CloseSession(sid)
}

// HasRecentlyClosedAccount reports whether at least one recently closed account can be reopened.
func (m *Manager) HasRecentlyClosedAccount() bool {
	m.mu.RLock()
	has := len(m.recentlyClosedAccounts) > 0
	m.mu.RUnlock()
	return has
}

// ReopenLastClosedSession relaunches the most recently closed account that still exists
// and is not already running (browser-style Ctrl+Shift+T).
func (m *Manager) ReopenLastClosedSession() {
	snap := m.store.Snapshot()
	known := make(map[string]bool, len(snap.Accounts))
	for _, a := range snap.Accounts {
		known[a.ID] = true
	}

	m.mu.Lock()
	running := make(map[string]bool, len(m.sessions))
	for _, ms := range m.sessions {
		if ms.view.Stage != "error" {
			running[ms.view.AccountID] = true
		}
	}
	var targetAccID string
	for len(m.recentlyClosedAccounts) > 0 {
		n := len(m.recentlyClosedAccounts)
		cand := m.recentlyClosedAccounts[n-1]
		m.recentlyClosedAccounts = m.recentlyClosedAccounts[:n-1]
		if known[cand] && !running[cand] {
			targetAccID = cand
			break
		}
	}
	m.mu.Unlock()

	if targetAccID == "" {
		return
	}
	_, _ = m.LaunchAccount(targetAccID, true)
}

// ToggleMuteActiveSession toggles mute on the currently active session (browser-style Ctrl+M).
func (m *Manager) ToggleMuteActiveSession() {
	m.mu.RLock()
	var sid string
	var muted bool
	for _, ms := range m.sessions {
		if ms.view.ID == m.activeSessionID {
			sid = ms.view.ID
			muted = ms.view.Muted
			break
		}
	}
	m.mu.RUnlock()
	if sid == "" {
		return
	}
	_ = m.SetSessionMuted(sid, !muted)
}

// ToggleSidebarCollapsedHotkey toggles the left sidebar rail/expanded state (browser-style Ctrl+B).
func (m *Manager) ToggleSidebarCollapsedHotkey() {
	prefs := m.store.Preferences()
	_, _ = m.SetSidebarLayout(prefs.SidebarWidth, !prefs.SidebarCollapsed, true)
}

func (m *Manager) TogglePowerTableHotkey() {
	next, err := m.store.UpdatePreferences(func(p *account.Preferences) {
		p.PowerTableEnabled = !p.PowerTableEnabled
	})
	if err != nil {
		return
	}
	res := "disabled"
	if next.PowerTableEnabled {
		res = next.PowerTableMode
	}
	m.trackFeaturePro("power_table_toggle", res)
	m.NotifyVisualPrefsChanged()
	m.BroadcastState()
}

func (m *Manager) NotifyVisualPrefsChanged() {
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks != nil {
		hooks.OnVisualPrefsChanged()
	}
	m.syncLiveCanvasPlaymod()
}

func (m *Manager) SyncWorkerHotkeys() {
	prefs := m.store.Preferences()
	bindings := packHotkeyBindings(prefs)
	m.mu.RLock()
	sessions := append([]*managedSession(nil), m.sessions...)
	m.mu.RUnlock()
	for _, ms := range sessions {
		if ms.shm != nil {
			ms.shm.SetHotkeyBindings(bindings)
			wakeWorkerHost(ms.shm)
		}
	}
}

func (m *Manager) OpenSettingsWindow(tab string) {
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks != nil {
		hooks.OpenSettingsWindow(tab)
	}
}

func (m *Manager) PickOCXFile() (string, error) {
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks == nil {
		return "", errors.New("主窗口尚未初始化")
	}
	return hooks.PickOCXFile()
}

func (m *Manager) Theme() *theme.Manager {
	return m.themeMgr
}

func (m *Manager) notifyThemeChanged() {
	if m.themeMgr == nil {
		return
	}
	st := m.themeMgr.State()
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks != nil {
		hooks.OnThemeChanged(st)
	}
	m.pushLiveCanvasMetadata()
	m.BroadcastState()
}

func (m *Manager) PickWallpaperFile() (string, error) {
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks == nil {
		return "", errors.New("主窗口尚未初始化")
	}
	return hooks.PickWallpaperFile()
}

func (m *Manager) PickThemeCSSFile() (string, error) {
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks == nil {
		return "", errors.New("主窗口尚未初始化")
	}
	return hooks.PickThemeCSSFile()
}

func (m *Manager) PickTangoConfigFile() (string, error) {
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks == nil {
		return "", errors.New("主窗口尚未初始化")
	}
	return hooks.PickTangoConfigFile()
}

func (m *Manager) SetCLIStoreOverride(path string) {
	m.mu.Lock()
	m.cliStoreOverride = strings.TrimSpace(path)
	m.mu.Unlock()
}

const (
	ExitActionIdle int32 = iota
	ExitActionMigrating
	ExitActionUpdating
	ExitActionClosing
)

func (m *Manager) ExitAction() int32 {
	if m == nil {
		return ExitActionIdle
	}
	return m.exitAction.Load()
}

func (m *Manager) TryBeginExitAction(action int32) bool {
	if m == nil {
		return false
	}
	return m.exitAction.CompareAndSwap(ExitActionIdle, action)
}

func (m *Manager) CancelExitAction(action int32) {
	if m == nil {
		return
	}
	m.exitAction.CompareAndSwap(action, ExitActionIdle)
}

func (m *Manager) ActiveSessionID() string {
	if m == nil {
		return ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.activeSessionID
}

func (m *Manager) IsDataDirMigrating() bool {
	return m != nil && m.exitAction.Load() == ExitActionMigrating
}

func (m *Manager) PickDataDirFolder() (string, error) {
	m.mu.RLock()
	hooks := m.hooks
	m.mu.RUnlock()
	if hooks == nil {
		return "", errors.New("主窗口尚未初始化")
	}
	curDir := filepath.Dir(m.store.Path())
	return hooks.PickDataDirFolder(curDir)
}

func (m *Manager) InspectDataDirChange(targetDir, targetMode string) appruntime.DataDirInspection {
	curDir := filepath.Dir(m.store.Path())
	ins := appruntime.InspectDataDirChange(curDir, targetDir, targetMode)
	ins.ActiveSessionCount = m.SessionCount()
	m.mu.RLock()
	hasCLIStore := m.cliStoreOverride != ""
	m.mu.RUnlock()
	if hasCLIStore && ins.Error == "" {
		ins.CanMigrate = false
		ins.CanOverwriteMigrate = false
		ins.CanUseExisting = false
		ins.Error = "当前使用命令行 --store 指定了配置文件，不支持在界面中迁移目录"
	}
	return ins
}

type DataDirMigrationRequest struct {
	TargetDir              string `json:"target_dir"`
	TargetMode             string `json:"target_mode"`
	Action                 string `json:"action"`
	KeepOld                bool   `json:"keep_old"`
	ExpectedTargetDir      string `json:"expected_target_dir,omitempty"`
	ExpectedExistingSHA256 string `json:"expected_existing_sha256,omitempty"`
	AllowOverwriteExisting bool   `json:"allow_overwrite_existing,omitempty"`
}

func (m *Manager) StartDataDirMigration(req DataDirMigrationRequest) error {
	m.mu.RLock()
	hooks := m.hooks
	hasCLIStore := m.cliStoreOverride != ""
	closing := m.closing
	m.mu.RUnlock()
	if hasCLIStore {
		return errors.New("当前使用命令行 --store 指定了配置文件，不支持在界面中迁移目录")
	}
	if closing {
		return errors.New("程序正在关闭，无法启动数据目录迁移")
	}
	if hooks == nil {
		return errors.New("主窗口尚未初始化")
	}
	if !m.TryBeginExitAction(ExitActionMigrating) {
		switch m.ExitAction() {
		case ExitActionMigrating:
			return errors.New("数据目录迁移已在进行中")
		case ExitActionUpdating:
			return errors.New("正在应用版本更新，请等待重启完成后再更改数据目录")
		default:
			return errors.New("程序正在退出，无法启动数据目录迁移")
		}
	}
	started := false
	defer func() {
		if !started {
			m.CancelExitAction(ExitActionMigrating)
		}
	}()

	ins := m.InspectDataDirChange(req.TargetDir, req.TargetMode)
	if !ins.CanMigrate {
		if ins.Error != "" {
			return errors.New(ins.Error)
		}
		return errors.New("目标目录不可用")
	}
	if expTarget := strings.TrimSpace(req.ExpectedTargetDir); expTarget != "" {
		if !strings.EqualFold(filepath.Clean(expTarget), filepath.Clean(ins.TargetDir)) {
			return errors.New("目标目录解析结果已发生变化，请重新选择并确认")
		}
	}
	act := strings.ToLower(strings.TrimSpace(req.Action))
	if act == "" {
		act = appruntime.DataDirActionMigrate
	}
	var allowOverwrite bool
	var expectedSHA string
	switch act {
	case appruntime.DataDirActionMigrate:
		if !ins.CanOverwriteMigrate {
			if ins.SpaceError != "" {
				return errors.New(ins.SpaceError)
			}
			return errors.New("目标目录暂不满足迁移条件")
		}
		if ins.HasExistingData {
			if !req.AllowOverwriteExisting {
				return errors.New("目标目录中检测到已有数据，请重新确认是否覆盖迁移")
			}
			expSHA := strings.TrimSpace(req.ExpectedExistingSHA256)
			if expSHA == "" || ins.ExistingStoreSHA256 == "" || !strings.EqualFold(expSHA, ins.ExistingStoreSHA256) {
				return errors.New("目标目录中的已有数据摘要缺失或在确认后发生变化，请重新检查后再操作")
			}
			allowOverwrite = true
			expectedSHA = expSHA
		} else {
			// Target had no store.json at confirmation time; reject if one appears before helper runs.
			if strings.TrimSpace(req.ExpectedExistingSHA256) != "" {
				return errors.New("目标目录状态已发生变化，请重新检查后再操作")
			}
			allowOverwrite = false
			expectedSHA = ""
		}
	case appruntime.DataDirActionUseExisting:
		if !ins.HasExistingData || !ins.CanUseExisting {
			if ins.ExistingError != "" {
				return errors.New(ins.ExistingError)
			}
			return errors.New("目标目录中不存在有效的 DDT Hub 账号库，无法直接切换")
		}
		if expSHA := strings.TrimSpace(req.ExpectedExistingSHA256); expSHA != "" && !strings.EqualFold(expSHA, ins.ExistingStoreSHA256) {
			return errors.New("目标目录中的账号库在确认后发生变化，请重新检查后再切换")
		}
		expectedSHA = ins.ExistingStoreSHA256
	default:
		return errors.New("不支持的迁移方式")
	}

	err := appruntime.SpawnDataDirMigrationHelper(appruntime.DataDirMigrationOptions{
		FromDir:                ins.CurrentDir,
		ToDir:                  ins.TargetDir,
		TargetMode:             ins.TargetMode,
		Action:                 act,
		TargetExe:              m.exePath,
		KeepOld:                req.KeepOld,
		ExpectedExistingSHA256: expectedSHA,
		AllowOverwriteExisting: allowOverwrite,
	})
	if err != nil {
		return err
	}
	started = true
	time.AfterFunc(120*time.Millisecond, func() {
		hooks.RequestCloseWindow()
	})
	return nil
}

func (m *Manager) OpenThemesDir() error {
	dir := filepath.Join(filepath.Dir(m.store.Path()), "themes")
	_ = os.MkdirAll(dir, 0o755)
	return exec.Command("explorer.exe", dir).Start()
}

func (m *Manager) EmergencyResetTheme() {
	if m.themeMgr != nil {
		m.themeMgr.ResetToLight()
	}
}

func (m *Manager) OpenExternalURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return errors.New("仅支持打开合法的 http/https 链接")
	}
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", u.String()).Start()
}

// HandleWorkerNavigate routes an http/https navigation intercepted from a running Flash worker.
// Phase 1: 7road Classic recharge links open in an isolated per-account WebView2 window with
// reused login session and automatic server/role/20-CNY pre-selection; all other external links
// open cleanly in the system default browser.
func (m *Manager) HandleWorkerNavigate(ev worker.WorkerNavigateEvent) {
	rawURL := strings.TrimSpace(ev.URL)
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) {
		return
	}

	m.mu.RLock()
	var sess *managedSession
	for _, ms := range m.sessions {
		if (ev.SessionID != "" && ms.view.ID == ev.SessionID) || (ev.SessionID == "" && ev.AccountID != "" && ms.view.AccountID == ev.AccountID) {
			sess = ms
			break
		}
	}
	var (
		sessID      string
		accID       string
		channel     string
		serverKey   string
		serverName  string
		serverShort string
		username    string
		roleID      string
		roleNick    string
	)
	if sess != nil {
		sessID = sess.view.ID
		accID = sess.view.AccountID
		channel = sess.view.Channel
		serverKey = sess.view.ServerKey
		serverName = sess.view.ServerName
		serverShort = sess.view.ServerShort
		username = sess.view.Username
		roleID = sess.roleID
		roleNick = sess.view.RoleNick
	}
	hooks := m.hooks
	m.mu.RUnlock()

	if sess == nil {
		_ = m.OpenExternalURL(rawURL)
		return
	}

	isSevenRoadRecharge := protocol.NormalizeChannelID(channel) == protocol.Channel7RoadClassic &&
		(ev.IsRecharge || protocol.IsSevenRoadPayURL(rawURL))

	if !isSevenRoadRecharge || hooks == nil {
		_ = m.OpenExternalURL(rawURL)
		return
	}

	targetURL := protocol.NormalizeSevenRoadPayURL(rawURL)
	dataDir := filepath.Dir(m.store.Path())
	profileDir := ChannelProfileDir(dataDir, accID)
	incomingCookies := append([]protocol.SessionCookie(nil), ev.Cookies...)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()

		cookies, prefillUser, prefillPwd := m.prepareSevenRoadRechargeSessionPro(ctx, sessID, accID, incomingCookies)
		if prefillUser == "" {
			prefillUser = username
		}
		req := RechargeWindowRequest{
			SessionID:        sessID,
			AccountID:        accID,
			Channel:          channel,
			ServerKey:        serverKey,
			ServerName:       serverName,
			ServerShort:      serverShort,
			Username:         prefillUser,
			Password:         prefillPwd,
			RoleID:           roleID,
			RoleNick:         roleNick,
			TargetURL:        targetURL,
			ProfileDir:       profileDir,
			DefaultAmount:    20,
			Cookies:          cookies,
			ServerCandidates: protocol.SevenRoadPayServerCandidates(serverKey),
		}
		hooks.OpenRechargeWindow(req)
	}()
}

// StartChannelRefresh asynchronously refreshes dynamic channel server lists (e.g. 4399 ddts)
// without blocking client startup, pushing updates to the UI via SSE when changed.
func (m *Manager) StartChannelRefresh() {
	protocol.Refresh4399ClassicServersAsync(m.BroadcastState)
}

func (m *Manager) OpenDataDir() error {
	dir := filepath.Dir(m.store.Path())
	_ = os.MkdirAll(dir, 0o755)
	return exec.Command("explorer.exe", dir).Start()
}

// SetPostSetupNotice attaches a one-time welcome banner describing where first-run placement
// placed the program so the user knows the original downloaded copy can be safely removed.
func (m *Manager) SetPostSetupNotice(installDir, dataDir string) {
	installDir = strings.TrimSpace(installDir)
	if installDir == "" {
		return
	}
	m.mu.Lock()
	m.postSetupNotice = &PostSetupNotice{
		InstallDir: filepath.Clean(installDir),
		DataDir:    filepath.Clean(strings.TrimSpace(dataDir)),
	}
	m.mu.Unlock()
}

// DismissPostSetupNotice clears the one-time first-run placement banner for this session.
func (m *Manager) DismissPostSetupNotice() {
	m.mu.Lock()
	changed := m.postSetupNotice != nil
	m.postSetupNotice = nil
	m.mu.Unlock()
	if changed {
		m.BroadcastState()
	}
}

// LoadPostMigrationNotice inspects <ActiveDataDir>/post_migration.json after the main shell
// opens its store cleanly. Persistent cleanup guidance remains on disk across restarts until
// cleaned or permanently dismissed; one-time completion notices are consumed on load.
func (m *Manager) LoadPostMigrationNotice() {
	m.mu.RLock()
	hasCLIStore := m.cliStoreOverride != ""
	m.mu.RUnlock()
	if hasCLIStore {
		return
	}
	dataDir := filepath.Dir(m.store.Path())
	st := appruntime.InspectPostMigration(dataDir)
	if st != nil && !st.CanCleanup {
		// One-time completion/switch notice: consume on load so future restarts do not repeat it.
		_ = appruntime.RemovePostMigrationRecord(dataDir)
	}
	m.mu.Lock()
	m.postMigrationNotice = st
	m.mu.Unlock()
}

// CleanupOldDataDir executes a verified, whitelist-scoped cleanup of the previous data
// directory recorded after migration, strictly preserving data_dir.json and non-app files.
func (m *Manager) CleanupOldDataDir() (appruntime.OldDataDirCleanupResult, error) {
	var zero appruntime.OldDataDirCleanupResult
	m.mu.RLock()
	hasCLIStore := m.cliStoreOverride != ""
	closing := m.closing
	m.mu.RUnlock()
	if hasCLIStore {
		return zero, errors.New("当前使用命令行 --store 指定了配置文件，不支持清理旧数据目录")
	}
	if closing || m.IsDataDirMigrating() {
		return zero, errors.New("程序正在退出或迁移数据目录，暂无法执行清理")
	}
	if !m.cleaningOldDataDir.CompareAndSwap(false, true) {
		return zero, errors.New("正在清理旧目录数据，请稍候")
	}
	defer m.cleaningOldDataDir.Store(false)

	dataDir := filepath.Dir(m.store.Path())
	res, err := appruntime.CleanupOldDataDir(dataDir)

	next := appruntime.InspectPostMigration(dataDir)
	if next != nil && !next.CanCleanup {
		_ = appruntime.RemovePostMigrationRecord(dataDir)
		next = nil
	}
	m.mu.Lock()
	m.postMigrationNotice = next
	m.mu.Unlock()
	m.BroadcastState()
	return res, err
}

// DismissPostMigrationNotice hides the main-window banner ("banner") while keeping the cleanup
// card in Settings, or permanently keeps the old backup and clears all reminders ("all").
func (m *Manager) DismissPostMigrationNotice(scope string) error {
	s := strings.ToLower(strings.TrimSpace(scope))
	if s == "" {
		s = "banner"
	}
	if s != "banner" && s != "all" {
		return errors.New("不支持的关闭范围")
	}

	dataDir := filepath.Dir(m.store.Path())
	m.mu.Lock()
	cur := m.postMigrationNotice
	if cur == nil {
		m.mu.Unlock()
		return nil
	}
	canCleanup := cur.CanCleanup
	m.mu.Unlock()

	if s == "all" || !canCleanup {
		if err := appruntime.RemovePostMigrationRecord(dataDir); err != nil {
			return fmt.Errorf("清除迁移提醒失败: %w", err)
		}
		m.mu.Lock()
		m.postMigrationNotice = nil
		m.mu.Unlock()
		m.BroadcastState()
		return nil
	}

	if err := appruntime.SetPostMigrationBannerDismissed(dataDir, true); err != nil {
		return fmt.Errorf("保存提醒状态失败: %w", err)
	}
	m.mu.Lock()
	if m.postMigrationNotice != nil {
		cp := *m.postMigrationNotice
		cp.BannerDismissed = true
		m.postMigrationNotice = &cp
	}
	m.mu.Unlock()
	m.BroadcastState()
	return nil
}

// OpenInstallDir opens the folder containing the running executable in Windows Explorer.
func (m *Manager) OpenInstallDir() error {
	m.mu.RLock()
	var dir string
	if m.postSetupNotice != nil && strings.TrimSpace(m.postSetupNotice.InstallDir) != "" {
		dir = m.postSetupNotice.InstallDir
	} else if strings.TrimSpace(m.exePath) != "" {
		dir = filepath.Dir(m.exePath)
	}
	m.mu.RUnlock()
	if dir == "" {
		dir = filepath.Dir(m.store.Path())
	}
	_ = os.MkdirAll(dir, 0o755)
	return exec.Command("explorer.exe", dir).Start()
}

// CopyAccountSecondaryPassword decrypts the account's saved secondary password and writes it directly
// to the Windows clipboard without ever exposing plaintext over HTTP or to the frontend JS runtime.
func (m *Manager) CopyAccountSecondaryPassword(accountID string) error {
	plain, err := m.store.ResolveSecondaryPassword(strings.TrimSpace(accountID))
	if err != nil {
		return err
	}
	return writeClipboardText(plain)
}

// CopySessionSecondaryPassword copies the saved secondary password of a running session's account to clipboard.
func (m *Manager) CopySessionSecondaryPassword(sessionID string) error {
	m.mu.RLock()
	var accID string
	for _, ms := range m.sessions {
		if ms.view.ID == sessionID {
			accID = ms.view.AccountID
			break
		}
	}
	m.mu.RUnlock()
	if accID == "" {
		m.BroadcastState()
		return ErrSessionNotFound
	}
	return m.CopyAccountSecondaryPassword(accID)
}

// ClearFlashCache clears DDT Hub's shared static game asset cache and any positively attributable
// legacy localhost proxy asset `.sol` files while strictly preserving user settings (`road.sol`),
// Flash permissions (`settings.sol`), and third-party SharedObjects.
func (m *Manager) ClearFlashCache() (int, error) {
	removed := 0
	solRemoved, _, _ := protocol.GCLegacyLoopbackAssetSOLs(defaultFlashSharedObjectsRoot())
	removed += solRemoved
	if m.assetCache != nil {
		if n, err := m.assetCache.Clear(); err == nil {
			removed += n
		}
	}
	removed += purgeLoopbackWinINetAssetCache("")
	return removed, nil
}
