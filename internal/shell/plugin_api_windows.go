//go:build windows

package shell

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ddt-hub/internal/account"
	"ddt-hub/internal/protocol"
	"ddt-hub/internal/version"
)

const (
	pluginAPISchemaVersion     = 1
	pluginAPIVersion           = "v1"
	pluginAPIPrefix            = "/api/v1"
	pluginAPIDiscoveryFilename = "plugin_api.json"
	pluginAPIRecPollIntervalMs = 2000
)

// PluginAPIStatus summarizes the local read-only Plugin API state for the desktop Settings UI.
// It intentionally never exposes the active bearer token.
type PluginAPIStatus struct {
	Enabled       bool   `json:"enabled"`
	Running       bool   `json:"running"`
	APIVersion    string `json:"api_version"`
	BaseURL       string `json:"base_url,omitempty"`
	DiscoveryPath string `json:"discovery_path,omitempty"`
	StartedAt     string `json:"started_at,omitempty"`
	LastError     string `json:"last_error,omitempty"`
}

// PluginAPIDiscovery is written atomically to <dataDir>/plugin_api.json when enabled.
type PluginAPIDiscovery struct {
	SchemaVersion int    `json:"schema_version"`
	APIVersion    string `json:"api_version"`
	AppName       string `json:"app_name"`
	AppVersion    string `json:"app_version"`
	Edition       string `json:"edition"`
	PID           int    `json:"pid"`
	BaseURL       string `json:"base_url"`
	APIPrefix     string `json:"api_prefix"`
	Token         string `json:"token"`
	StartedAt     string `json:"started_at"`
}

// PluginAPIErrorDetail describes a structured public API v1 error.
type PluginAPIErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// PluginAPIErrorResponse is the uniform JSON error envelope returned by all /api/v1 endpoints.
type PluginAPIErrorResponse struct {
	APIVersion string               `json:"api_version"`
	Error      PluginAPIErrorDetail `json:"error"`
}

// PluginAPIInfoResponse is returned by GET /api/v1/info.
type PluginAPIInfoResponse struct {
	APIVersion                string   `json:"api_version"`
	AppName                   string   `json:"app_name"`
	AppVersion                string   `json:"app_version"`
	Edition                   string   `json:"edition"`
	PID                       int      `json:"pid"`
	ReadOnly                  bool     `json:"read_only"`
	StartedAt                 string   `json:"started_at"`
	RecommendedPollIntervalMs int      `json:"recommended_poll_interval_ms"`
	Capabilities              []string `json:"capabilities"`
	Endpoints                 []string `json:"endpoints"`
}

// PluginAPIRoomSummary exposes coarse-grained room and dungeon status without turn/control fields.
type PluginAPIRoomSummary struct {
	RoomNo      int    `json:"room_no"`
	RoomType    int    `json:"room_type"`
	Mode        string `json:"mode"`
	DungeonName string `json:"dungeon_name"`
	Difficulty  string `json:"difficulty"`
	Started     bool   `json:"started"`
}

// PluginAPISessionDataStatus explicitly reports readiness for each data domain.
type PluginAPISessionDataStatus struct {
	Profile   string `json:"profile"`
	Room      string `json:"room"`
	Labyrinth string `json:"labyrinth"`
	Mail      string `json:"mail"`
}

// PluginAPISessionOverview is the whitelisted public projection for one active session in GET /api/v1/sessions.
type PluginAPISessionOverview struct {
	SessionID   string                     `json:"session_id"`
	Active      bool                       `json:"active"`
	Channel     string                     `json:"channel"`
	ServerKey   string                     `json:"server_key"`
	ServerName  string                     `json:"server_name"`
	ServerShort string                     `json:"server_short"`
	Status      string                     `json:"status"`
	RoleID      string                     `json:"role_id"`
	RoleNick    string                     `json:"role_nick"`
	Grade       *int                       `json:"grade"`
	FightPower  *int64                     `json:"fight_power"`
	ChannelNo   *int                       `json:"channel_no"`
	ChannelName string                     `json:"channel_name"`
	Room        *PluginAPIRoomSummary      `json:"room"`
	DataStatus  PluginAPISessionDataStatus `json:"data_status"`
	UpdatedAt   *string                    `json:"updated_at"`
}

// PluginAPISessionsResponse is returned by GET /api/v1/sessions.
type PluginAPISessionsResponse struct {
	APIVersion      string                     `json:"api_version"`
	StateRevision   uint64                     `json:"state_revision"`
	UpdatedAt       string                     `json:"updated_at"`
	ActiveSessionID string                     `json:"active_session_id"`
	SessionCount    int                        `json:"session_count"`
	Sessions        []PluginAPISessionOverview `json:"sessions"`
}

// PluginAPIProfileAttributes holds core character combat attributes from Login.ashx.
type PluginAPIProfileAttributes struct {
	Attack  int `json:"attack"`
	Defence int `json:"defence"`
	Agility int `json:"agility"`
	Luck    int `json:"luck"`
	HP      int `json:"hp"`
}

// PluginAPIProfileAssets holds passively observed character currencies from Login.ashx.
type PluginAPIProfileAssets struct {
	Gold      int64 `json:"gold"`
	Money     int64 `json:"money"`
	GiftToken int64 `json:"gift_token"`
}

// PluginAPIProfileGuild holds character guild identity.
type PluginAPIProfileGuild struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// PluginAPIProfileCombatRecord holds cumulative win/total battle counts.
type PluginAPIProfileCombatRecord struct {
	Wins  int `json:"wins"`
	Total int `json:"total"`
}

// PluginAPIProfileData holds the whitelisted character profile snapshot.
type PluginAPIProfileData struct {
	RoleID       string                       `json:"role_id"`
	Nickname     string                       `json:"nickname"`
	Grade        int                          `json:"grade"`
	FightPower   int64                        `json:"fight_power"`
	Exp          int64                        `json:"exp"`
	VIPLevel     int                          `json:"vip_level"`
	Attributes   PluginAPIProfileAttributes   `json:"attributes"`
	Assets       PluginAPIProfileAssets       `json:"assets"`
	Guild        PluginAPIProfileGuild        `json:"guild"`
	CombatRecord PluginAPIProfileCombatRecord `json:"combat_record"`
}

// PluginAPIMailSummary exposes mailbox counts without private titles, senders, or message IDs.
type PluginAPIMailSummary struct {
	Status          string  `json:"status"`
	CapturedAt      *string `json:"captured_at"`
	Total           *int    `json:"total"`
	Unread          *int    `json:"unread"`
	WithAttachments *int    `json:"with_attachments"`
	HasNewNotify    bool    `json:"has_new_notify"`
}

// PluginAPIProfileResponse is returned by GET /api/v1/sessions/{session_id}/profile.
type PluginAPIProfileResponse struct {
	APIVersion  string                `json:"api_version"`
	SessionID   string                `json:"session_id"`
	Status      string                `json:"status"`
	Source      string                `json:"source"`
	CapturedAt  *string               `json:"captured_at"`
	Profile     *PluginAPIProfileData `json:"profile"`
	MailSummary PluginAPIMailSummary  `json:"mail_summary"`
}

// PluginAPILabyrinthSuitCounts maps the three 秘境 synergy suit pick counts.
type PluginAPILabyrinthSuitCounts struct {
	StrongBody  int `json:"strong_body"`
	Frenzy      int `json:"frenzy"`
	BloodBattle int `json:"blood_battle"`
}

// PluginAPILabyrinthTotals exposes accumulated 秘境 stat bonuses.
type PluginAPILabyrinthTotals struct {
	AttackFlat          int `json:"attack_flat"`
	DefenceFlat         int `json:"defence_flat"`
	AgilityFlat         int `json:"agility_flat"`
	LuckFlat            int `json:"luck_flat"`
	AttackRate          int `json:"attack_rate"`
	DefenceRate         int `json:"defence_rate"`
	AgilityRate         int `json:"agility_rate"`
	LuckRate            int `json:"luck_rate"`
	ReduceDamageRate    int `json:"reduce_damage_rate"`
	DamageFlat          int `json:"damage_flat"`
	DamageRate          int `json:"damage_rate"`
	CritRate            int `json:"crit_rate"`
	CritDamage          int `json:"crit_damage"`
	ArmorFlat           int `json:"armor_flat"`
	ArmorRate           int `json:"armor_rate"`
	HPFlat              int `json:"hp_flat"`
	HPRate              int `json:"hp_rate"`
	TurnRecoverPermille int `json:"turn_recover_permille"`
	VampirePermille     int `json:"vampire_permille"`
	AddDamageRate       int `json:"add_damage_rate"`
}

// PluginAPILabyrinthData exposes 秘境 progress and stat summary without live choice offers or battle HP.
type PluginAPILabyrinthData struct {
	InLabyrinth       bool                         `json:"in_labyrinth"`
	CurFloor          int                          `json:"cur_floor"`
	MaxFloor          int                          `json:"max_floor"`
	MaxFloorTurnCount int                          `json:"max_floor_turn_count"`
	FightCount        int                          `json:"fight_count"`
	ContinueUsed      int                          `json:"continue_used"`
	MyRank            *int                         `json:"my_rank"`
	SuitCounts        PluginAPILabyrinthSuitCounts `json:"suit_counts"`
	PickedTotal       int                          `json:"picked_total"`
	RemainingPicks    int                          `json:"remaining_picks"`
	ActiveSuitIDs     []int                        `json:"active_suit_ids"`
	HasBuffData       bool                         `json:"has_buff_data"`
	Totals            *PluginAPILabyrinthTotals    `json:"totals"`
}

// PluginAPILabyrinthResponse is returned by GET /api/v1/sessions/{session_id}/labyrinth.
type PluginAPILabyrinthResponse struct {
	APIVersion string                  `json:"api_version"`
	SessionID  string                  `json:"session_id"`
	Status     string                  `json:"status"`
	UpdatedAt  *string                 `json:"updated_at"`
	Labyrinth  *PluginAPILabyrinthData `json:"labyrinth"`
}

type pluginAPIServer struct {
	mgr           *Manager
	dataDir       string
	discoveryPath string
	ln            net.Listener
	srv           *http.Server
	baseURL       string
	startedAt     time.Time

	tokMu sync.RWMutex
	token string

	cacheMu          sync.RWMutex
	cachedRev        uint64
	cachedSessionsJS []byte
}

func generatePluginAPIToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func startPluginAPIServer(mgr *Manager, dataDir string) (*pluginAPIServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &pluginAPIServer{
		mgr:           mgr,
		dataDir:       dataDir,
		discoveryPath: filepath.Join(dataDir, pluginAPIDiscoveryFilename),
		ln:            ln,
		baseURL:       "http://" + ln.Addr().String(),
		startedAt:     time.Now().UTC(),
		token:         generatePluginAPIToken(),
	}

	mux := http.NewServeMux()
	mux.HandleFunc(pluginAPIPrefix+"/info", s.guard(s.handleInfo))
	mux.HandleFunc(pluginAPIPrefix+"/sessions", s.guard(s.handleSessions))
	mux.HandleFunc(pluginAPIPrefix+"/sessions/", s.guard(s.handleSessionSubresource))
	mux.HandleFunc("/", s.guard(func(w http.ResponseWriter, r *http.Request) {
		writePluginAPIError(w, http.StatusNotFound, "not_found", "unknown endpoint")
	}))

	s.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 3 * time.Second,
	}
	if err := s.writeDiscoveryFile(); err != nil {
		_ = ln.Close()
		return nil, err
	}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

func (s *pluginAPIServer) currentToken() string {
	s.tokMu.RLock()
	defer s.tokMu.RUnlock()
	return s.token
}

func (s *pluginAPIServer) RotateToken() error {
	if s == nil {
		return errors.New("plugin API is not running")
	}
	next := generatePluginAPIToken()
	s.tokMu.Lock()
	prev := s.token
	s.token = next
	s.tokMu.Unlock()
	if err := s.writeDiscoveryFile(); err != nil {
		s.tokMu.Lock()
		s.token = prev
		s.tokMu.Unlock()
		return err
	}
	return nil
}

func (s *pluginAPIServer) writeDiscoveryFile() error {
	if s == nil || s.dataDir == "" {
		return errors.New("invalid plugin API data directory")
	}
	if err := os.MkdirAll(s.dataDir, 0o700); err != nil {
		return err
	}
	disc := PluginAPIDiscovery{
		SchemaVersion: pluginAPISchemaVersion,
		APIVersion:    pluginAPIVersion,
		AppName:       version.PublicAppName(),
		AppVersion:    version.Current(),
		Edition:       version.PublicEdition(),
		PID:           os.Getpid(),
		BaseURL:       s.baseURL,
		APIPrefix:     pluginAPIPrefix,
		Token:         s.currentToken(),
		StartedAt:     s.startedAt.Format(time.RFC3339),
	}
	raw, err := json.MarshalIndent(disc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := s.discoveryPath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.discoveryPath)
}

func (s *pluginAPIServer) removeDiscoveryFile() {
	if s == nil || s.discoveryPath == "" {
		return
	}
	raw, err := os.ReadFile(s.discoveryPath)
	if err != nil {
		return
	}
	var disc PluginAPIDiscovery
	if json.Unmarshal(raw, &disc) == nil && disc.PID != 0 && disc.PID != os.Getpid() {
		return
	}
	_ = os.Remove(s.discoveryPath)
}

func (s *pluginAPIServer) Close() {
	if s == nil {
		return
	}
	s.removeDiscoveryFile()
	if s.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		_ = s.srv.Shutdown(ctx)
	}
}

func (s *pluginAPIServer) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-DDTHub-API-Version", pluginAPIVersion)

		// Intentionally no CORS headers: reject browser cross-origin calls.
		if strings.TrimSpace(r.Header.Get("Origin")) != "" {
			writePluginAPIError(w, http.StatusForbidden, "forbidden_origin", "browser cross-origin requests are not allowed")
			return
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writePluginAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "only HTTP GET is supported")
			return
		}
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(auth, prefix) {
			writePluginAPIError(w, http.StatusUnauthorized, "unauthorized", "missing bearer token")
			return
		}
		got := strings.TrimSpace(auth[len(prefix):])
		tok := s.currentToken()
		if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
			writePluginAPIError(w, http.StatusUnauthorized, "unauthorized", "invalid bearer token")
			return
		}
		next(w, r)
	}
}

func (s *pluginAPIServer) handleInfo(w http.ResponseWriter, r *http.Request) {
	writePluginAPIJSON(w, http.StatusOK, PluginAPIInfoResponse{
		APIVersion:                pluginAPIVersion,
		AppName:                   version.PublicAppName(),
		AppVersion:                version.Current(),
		Edition:                   version.PublicEdition(),
		PID:                       os.Getpid(),
		ReadOnly:                  true,
		StartedAt:                 s.startedAt.Format(time.RFC3339),
		RecommendedPollIntervalMs: pluginAPIRecPollIntervalMs,
		Capabilities: []string{
			"sessions",
			"profile",
			"assets",
			"room_summary",
			"labyrinth_summary",
			"mail_summary",
		},
		Endpoints: []string{
			pluginAPIPrefix + "/info",
			pluginAPIPrefix + "/sessions",
			pluginAPIPrefix + "/sessions/{session_id}/profile",
			pluginAPIPrefix + "/sessions/{session_id}/labyrinth",
		},
	})
}

func (s *pluginAPIServer) handleSessions(w http.ResponseWriter, r *http.Request) {
	rev := s.mgr.publicRev.Load()
	s.cacheMu.RLock()
	if s.cachedRev == rev && len(s.cachedSessionsJS) > 0 {
		raw := s.cachedSessionsJS
		s.cacheMu.RUnlock()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
		return
	}
	s.cacheMu.RUnlock()

	payload := s.buildSessionsSnapshot(rev)
	raw, err := json.Marshal(payload)
	if err != nil {
		writePluginAPIError(w, http.StatusInternalServerError, "internal_error", "failed to encode sessions response")
		return
	}

	if s.mgr.publicRev.Load() == rev {
		s.cacheMu.Lock()
		if rev >= s.cachedRev {
			s.cachedRev = rev
			s.cachedSessionsJS = raw
		}
		s.cacheMu.Unlock()
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (s *pluginAPIServer) handleSessionSubresource(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, pluginAPIPrefix+"/sessions/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 || parts[0] == "" {
		writePluginAPIError(w, http.StatusNotFound, "not_found", "unknown session endpoint")
		return
	}
	sessID, resource := parts[0], parts[1]
	switch resource {
	case "profile":
		resp, ok := s.buildSessionProfile(sessID)
		if !ok {
			writePluginAPIError(w, http.StatusNotFound, "session_not_found", "session does not exist or has ended")
			return
		}
		writePluginAPIJSON(w, http.StatusOK, resp)
	case "labyrinth":
		resp, ok := s.buildSessionLabyrinth(sessID)
		if !ok {
			writePluginAPIError(w, http.StatusNotFound, "session_not_found", "session does not exist or has ended")
			return
		}
		writePluginAPIJSON(w, http.StatusOK, resp)
	default:
		writePluginAPIError(w, http.StatusNotFound, "not_found", "unknown session resource")
	}
}

func isPublicLiveSession(ms *managedSession) bool {
	if ms == nil {
		return false
	}
	switch ms.view.Stage {
	case "error", "closed", "":
		return false
	default:
		return true
	}
}

func coarsePublicSessionStatus(ms *managedSession) string {
	switch ms.view.Stage {
	case "browser_login", "logging_in", "resolving", "loading":
		return "connecting"
	case "online":
		if !ms.view.TCPKeyReady {
			return "unknown"
		}
		if ms.room.InBattle {
			return "in_battle"
		}
		if ms.room.InRoom {
			return "in_room"
		}
		return "online"
	default:
		return "unknown"
	}
}

func roomModeFromType(roomType int) string {
	switch roomType {
	case 4:
		return "pve"
	case protocol.LabyrinthRoomType:
		return "labyrinth"
	case 0, 1:
		return "pvp"
	default:
		return "other"
	}
}

func formatOptionalRFC3339(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func (s *pluginAPIServer) buildSessionsSnapshot(rev uint64) PluginAPISessionsResponse {
	s.mgr.mu.RLock()
	rawActive := s.mgr.activeSessionID
	items := make([]PluginAPISessionOverview, 0, len(s.mgr.sessions))
	activeVisible := ""
	var latestUpdate time.Time
	for _, ms := range s.mgr.sessions {
		if !isPublicLiveSession(ms) {
			continue
		}
		isAct := ms.view.ID == rawActive
		if isAct {
			activeVisible = ms.view.ID
		}
		if ms.publicUpdatedAt.After(latestUpdate) {
			latestUpdate = ms.publicUpdatedAt
		}

		profStatus := "pending"
		roleID := ""
		roleNick := ""
		var gradePtr *int
		var fpPtr *int64
		if ms.publicProfile != nil {
			profStatus = "ready"
			roleID = ms.publicProfile.RoleID
			roleNick = ms.publicProfile.NickName
			g := ms.publicProfile.Grade
			gradePtr = &g
			fp := ms.publicProfile.FightPower
			fpPtr = &fp
		}

		roomStatus := "pending"
		var chNoPtr *int
		chName := ""
		var roomSummary *PluginAPIRoomSummary
		if ms.view.Stage == "online" && ms.view.TCPKeyReady {
			roomStatus = "ready"
			if ms.room.ChannelNo > 0 {
				c := ms.room.ChannelNo
				chNoPtr = &c
			}
			chName = ms.room.ChannelName
			if ms.room.InRoom {
				roomSummary = &PluginAPIRoomSummary{
					RoomNo:      ms.room.RoomNo,
					RoomType:    ms.room.RoomType,
					Mode:        roomModeFromType(ms.room.RoomType),
					DungeonName: ms.room.DungeonName,
					Difficulty:  ms.room.Difficulty,
					Started:     ms.room.Started,
				}
			}
		}

		labStatus := "pending"
		if ms.view.Labyrinth != nil && ms.view.Labyrinth.HasData {
			labStatus = "ready"
		}
		mailStatus := "pending"
		if ms.mailSummary != nil && ms.mailSummary.HasData {
			mailStatus = "ready"
		}

		items = append(items, PluginAPISessionOverview{
			SessionID:   ms.view.ID,
			Active:      isAct,
			Channel:     ms.view.Channel,
			ServerKey:   ms.view.ServerKey,
			ServerName:  ms.view.ServerName,
			ServerShort: ms.view.ServerShort,
			Status:      coarsePublicSessionStatus(ms),
			RoleID:      roleID,
			RoleNick:    roleNick,
			Grade:       gradePtr,
			FightPower:  fpPtr,
			ChannelNo:   chNoPtr,
			ChannelName: chName,
			Room:        roomSummary,
			DataStatus: PluginAPISessionDataStatus{
				Profile:   profStatus,
				Room:      roomStatus,
				Labyrinth: labStatus,
				Mail:      mailStatus,
			},
			UpdatedAt: formatOptionalRFC3339(ms.publicUpdatedAt),
		})
	}
	s.mgr.mu.RUnlock()

	if latestUpdate.IsZero() {
		latestUpdate = s.startedAt
	}
	return PluginAPISessionsResponse{
		APIVersion:      pluginAPIVersion,
		StateRevision:   rev,
		UpdatedAt:       latestUpdate.UTC().Format(time.RFC3339),
		ActiveSessionID: activeVisible,
		SessionCount:    len(items),
		Sessions:        items,
	}
}

func (s *pluginAPIServer) buildSessionProfile(sessID string) (PluginAPIProfileResponse, bool) {
	s.mgr.mu.RLock()
	var target *managedSession
	for _, ms := range s.mgr.sessions {
		if ms.view.ID == sessID && isPublicLiveSession(ms) {
			target = ms
			break
		}
	}
	if target == nil {
		s.mgr.mu.RUnlock()
		return PluginAPIProfileResponse{}, false
	}
	var profCopy *protocol.PlayerProfileSummary
	if target.publicProfile != nil {
		cp := *target.publicProfile
		profCopy = &cp
	}
	var mailCopy *protocol.MailSummaryState
	if target.mailSummary != nil {
		cp := *target.mailSummary
		mailCopy = &cp
	}
	s.mgr.mu.RUnlock()

	resp := PluginAPIProfileResponse{
		APIVersion: pluginAPIVersion,
		SessionID:  sessID,
		Status:     "pending",
		Source:     "login_snapshot",
		MailSummary: PluginAPIMailSummary{
			Status: "pending",
		},
	}
	if profCopy != nil {
		resp.Status = "ready"
		resp.CapturedAt = formatOptionalRFC3339(profCopy.CapturedAt)
		resp.Profile = &PluginAPIProfileData{
			RoleID:     profCopy.RoleID,
			Nickname:   profCopy.NickName,
			Grade:      profCopy.Grade,
			FightPower: profCopy.FightPower,
			Exp:        profCopy.GP,
			VIPLevel:   profCopy.VIPLevel,
			Attributes: PluginAPIProfileAttributes{
				Attack:  profCopy.Attack,
				Defence: profCopy.Defence,
				Agility: profCopy.Agility,
				Luck:    profCopy.Luck,
				HP:      profCopy.HP,
			},
			Assets: PluginAPIProfileAssets{
				Gold:      profCopy.Gold,
				Money:     profCopy.Money,
				GiftToken: profCopy.GiftToken,
			},
			Guild: PluginAPIProfileGuild{
				ID:   profCopy.ConsortiaID,
				Name: profCopy.ConsortiaName,
			},
			CombatRecord: PluginAPIProfileCombatRecord{
				Wins:  profCopy.WinCount,
				Total: profCopy.TotalCount,
			},
		}
	}
	if mailCopy != nil {
		resp.MailSummary.HasNewNotify = mailCopy.HasNewNotify
		if mailCopy.HasData {
			total := mailCopy.Total
			unread := mailCopy.Unread
			withAtt := mailCopy.WithAttachments
			resp.MailSummary.Status = "ready"
			resp.MailSummary.CapturedAt = formatOptionalRFC3339(mailCopy.CapturedAt)
			resp.MailSummary.Total = &total
			resp.MailSummary.Unread = &unread
			resp.MailSummary.WithAttachments = &withAtt
		}
	}
	return resp, true
}

func (s *pluginAPIServer) buildSessionLabyrinth(sessID string) (PluginAPILabyrinthResponse, bool) {
	s.mgr.mu.RLock()
	var target *managedSession
	for _, ms := range s.mgr.sessions {
		if ms.view.ID == sessID && isPublicLiveSession(ms) {
			target = ms
			break
		}
	}
	if target == nil {
		s.mgr.mu.RUnlock()
		return PluginAPILabyrinthResponse{}, false
	}
	var labCopy *protocol.LabyrinthState
	if target.view.Labyrinth != nil && target.view.Labyrinth.HasData {
		cp := target.view.Labyrinth.Clone()
		labCopy = &cp
	}
	s.mgr.mu.RUnlock()

	resp := PluginAPILabyrinthResponse{
		APIVersion: pluginAPIVersion,
		SessionID:  sessID,
		Status:     "pending",
	}
	if labCopy == nil {
		return resp, true
	}

	resp.Status = "ready"
	if labCopy.UpdatedAtMs > 0 {
		ts := time.UnixMilli(labCopy.UpdatedAtMs).UTC().Format(time.RFC3339)
		resp.UpdatedAt = &ts
	}
	var rankPtr *int
	if labCopy.MyRank > 0 {
		r := labCopy.MyRank
		rankPtr = &r
	}
	activeSuits := labCopy.ActiveSuitIDs
	if activeSuits == nil {
		activeSuits = []int{}
	}
	var totalsPtr *PluginAPILabyrinthTotals
	if labCopy.HasBuffData {
		t := labCopy.Totals
		totalsPtr = &PluginAPILabyrinthTotals{
			AttackFlat:          t.AttackFlat,
			DefenceFlat:         t.DefenceFlat,
			AgilityFlat:         t.AgilityFlat,
			LuckFlat:            t.LuckFlat,
			AttackRate:          t.AttackRate,
			DefenceRate:         t.DefenceRate,
			AgilityRate:         t.AgilityRate,
			LuckRate:            t.LuckRate,
			ReduceDamageRate:    t.ReduceDamageRate,
			DamageFlat:          t.DamageFlat,
			DamageRate:          t.DamageRate,
			CritRate:            t.CritRate,
			CritDamage:          t.CritDamage,
			ArmorFlat:           t.ArmorFlat,
			ArmorRate:           t.ArmorRate,
			HPFlat:              t.HPFlat,
			HPRate:              t.HPRate,
			TurnRecoverPermille: t.TurnRecoverPermille,
			VampirePermille:     t.VampirePermille,
			AddDamageRate:       t.AddDamageRate,
		}
	}
	resp.Labyrinth = &PluginAPILabyrinthData{
		InLabyrinth:       labCopy.InLabyrinth,
		CurFloor:          labCopy.CurFloor,
		MaxFloor:          labCopy.MaxFloor,
		MaxFloorTurnCount: labCopy.MaxFloorTurnCount,
		FightCount:        labCopy.FightCount,
		ContinueUsed:      labCopy.ContinueUsed,
		MyRank:            rankPtr,
		SuitCounts: PluginAPILabyrinthSuitCounts{
			StrongBody:  labCopy.SuitCounts[0],
			Frenzy:      labCopy.SuitCounts[1],
			BloodBattle: labCopy.SuitCounts[2],
		},
		PickedTotal:    labCopy.PickedTotal,
		RemainingPicks: labCopy.RemainingPicks,
		ActiveSuitIDs:  activeSuits,
		HasBuffData:    labCopy.HasBuffData,
		Totals:         totalsPtr,
	}
	return resp, true
}

func writePluginAPIJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writePluginAPIError(w http.ResponseWriter, status int, code, msg string) {
	writePluginAPIJSON(w, status, PluginAPIErrorResponse{
		APIVersion: pluginAPIVersion,
		Error: PluginAPIErrorDetail{
			Code:    code,
			Message: msg,
		},
	})
}

func (m *Manager) initPluginAPI() {
	if m == nil || m.store == nil {
		return
	}
	if !m.store.Preferences().PluginAPIEnabled {
		return
	}
	_ = m.startPluginAPI()
}

func (m *Manager) startPluginAPI() error {
	if m == nil || m.store == nil {
		return nil
	}
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return errors.New("manager closing")
	}
	if m.pluginAPI != nil {
		m.mu.Unlock()
		return nil
	}
	dataDir := filepath.Dir(m.store.Path())
	m.mu.Unlock()

	srv, err := startPluginAPIServer(m, dataDir)
	if err != nil {
		m.mu.Lock()
		m.pluginAPIErr = err.Error()
		m.mu.Unlock()
		return err
	}
	m.mu.Lock()
	if m.closing || m.pluginAPI != nil {
		m.mu.Unlock()
		srv.Close()
		return nil
	}
	m.pluginAPI = srv
	m.pluginAPIErr = ""
	m.mu.Unlock()
	return nil
}

func (m *Manager) stopPluginAPI() {
	if m == nil {
		return
	}
	m.mu.Lock()
	srv := m.pluginAPI
	m.pluginAPI = nil
	m.pluginAPIErr = ""
	m.mu.Unlock()
	if srv != nil {
		srv.Close()
	}
}

// SetPluginAPIEnabled toggles the public local read-only Plugin API v1 live and persists the preference.
// It never starts or touches any internal/private bridge service.
func (m *Manager) SetPluginAPIEnabled(enabled bool) (account.Preferences, error) {
	m.pluginControlMu.Lock()
	if !enabled {
		// Revoking access must not depend on a successful preferences write.
		m.stopPluginAPI()
	}
	prefs, err := m.store.UpdatePreferences(func(p *account.Preferences) {
		p.PluginAPIEnabled = enabled
	})
	if enabled && err == nil {
		err = m.startPluginAPI()
	} else if !enabled && err != nil {
		err = errors.New("本次已关闭插件 API，但设置保存失败，重启后可能重新开启：" + err.Error())
	}
	m.pluginControlMu.Unlock()
	m.BroadcastState()
	return prefs, err
}

// RotatePluginAPIToken revokes the current public read-only token and writes a fresh one to plugin_api.json.
func (m *Manager) RotatePluginAPIToken() (PluginAPIStatus, error) {
	m.pluginControlMu.Lock()
	defer m.pluginControlMu.Unlock()
	m.mu.RLock()
	srv := m.pluginAPI
	m.mu.RUnlock()
	if srv == nil {
		return m.PluginAPIStatus(), errors.New("本地插件 API 未开启")
	}
	if err := srv.RotateToken(); err != nil {
		return m.PluginAPIStatus(), err
	}
	st := m.PluginAPIStatus()
	m.BroadcastState()
	return st, nil
}

// PluginAPIStatus returns the live read-only status of the public Plugin API for UI display.
func (m *Manager) PluginAPIStatus() PluginAPIStatus {
	if m == nil || m.store == nil {
		return PluginAPIStatus{APIVersion: pluginAPIVersion}
	}
	enabled := m.store.Preferences().PluginAPIEnabled
	dataDir := filepath.Dir(m.store.Path())
	m.mu.RLock()
	srv := m.pluginAPI
	lastErr := m.pluginAPIErr
	m.mu.RUnlock()

	st := PluginAPIStatus{
		Enabled:       enabled,
		Running:       srv != nil,
		APIVersion:    pluginAPIVersion,
		DiscoveryPath: filepath.Join(dataDir, pluginAPIDiscoveryFilename),
		LastError:     lastErr,
	}
	if srv != nil {
		st.BaseURL = srv.baseURL
		st.DiscoveryPath = srv.discoveryPath
		st.StartedAt = srv.startedAt.Format(time.RFC3339)
	}
	return st
}
