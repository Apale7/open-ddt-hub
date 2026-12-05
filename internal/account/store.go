package account

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"ddt-hub/internal/protocol"
	appruntime "ddt-hub/internal/runtime"
)

// Group organizes accounts sharing the same channel and server endpoint.
type Group struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Channel   string `json:"channel,omitempty"` // "7road_classic" | "qqgame_classic" | "4399_classic" | future channels
	ServerKey string `json:"server_key"`        // e.g. "classic_1_3" | "classic_4" | "classic_5" | "qqgame_classic" | "4399_s1" | "4399_s3"
	Collapsed bool   `json:"collapsed"`
	SortOrder int    `json:"sort_order"`
}

// AccountRecord is persisted on disk with DPAPI-encrypted password (optional for browser-login channels).
type AccountRecord struct {
	ID                string    `json:"id"`
	GroupID           string    `json:"group_id"`
	Channel           string    `json:"channel,omitempty"`
	Username          string    `json:"username"`
	EncryptedPassword string    `json:"enc_password,omitempty"`
	Remark            string    `json:"remark,omitempty"`
	RoleNick          string    `json:"role_nick,omitempty"`
	RoleGrade         int       `json:"role_grade,omitempty"`
	RoleFightPower    int64     `json:"role_fight_power,omitempty"`
	LastLoginAt       time.Time `json:"last_login_at,omitempty"`
	SortOrder         int       `json:"sort_order"`
}

// AccountView is the safe JSON projection exposed to the frontend (never includes password or ciphertext).
type AccountView struct {
	ID             string    `json:"id"`
	GroupID        string    `json:"group_id"`
	Channel        string    `json:"channel"`
	Username       string    `json:"username"`
	HasPassword    bool      `json:"has_password"`
	Remark         string    `json:"remark"`
	RoleNick       string    `json:"role_nick,omitempty"`
	RoleGrade      int       `json:"role_grade,omitempty"`
	RoleFightPower int64     `json:"role_fight_power,omitempty"`
	LastLoginAt    time.Time `json:"last_login_at,omitempty"`
	SortOrder      int       `json:"sort_order"`
}

// ResolvedCredentials contains decrypted launch credentials and resolved channel/server metadata.
type ResolvedCredentials struct {
	Account     AccountView
	Channel     protocol.ChannelOption
	Password    string
	ServerKey   string
	ServerName  string
	ServerShort string
	EndpointID  string
	PlayURL     string
}

// Preferences stores persisted desktop shell layout & visual choices.
type Preferences struct {
	FlashQuality       string `json:"flash_quality"`          // "low" | "medium" | "high" | "best"
	FlashOCXPath       string `json:"flash_ocx_path,omitempty"` // "" / "auto" = automatic priority, or explicit OCX file path
	BackgroundSyncMode string `json:"background_sync_mode"` // "off" (default, boot loading guard only) | "smart" (room/battle) | "always"
	FontEnhance        bool   `json:"font_enhance"`         // true = Microsoft YaHei UI + AA (default), false = native SimSun
	WindowPreset       string `json:"window_preset"`        // "compact" | "medium" | "large" | "maximized" | "custom"
	WindowWidth        int    `json:"window_width"`         // Logical DIP width
	WindowHeight       int    `json:"window_height"`        // Logical DIP height
	WindowMaximized    bool   `json:"window_maximized"`
	SidebarWidth       int    `json:"sidebar_width"`        // Logical DIP (175..380)
	SidebarCollapsed   bool   `json:"sidebar_collapsed"`    // True = 54 DIP 2x2 stamp rail
	ActivePaneHeight   int    `json:"active_pane_height"`
	SecActiveOpen      bool   `json:"sec_active_open"`
	SecExplorerOpen    bool   `json:"sec_explorer_open"`
	GlobalMute         bool   `json:"global_mute"`          // L1 master mute: silences all sessions & turn alert sound
	AudioFollow        bool   `json:"audio_follow"`
	TurnAlertEnabled   bool   `json:"turn_alert_enabled"`   // Highlight background accounts when it's their battle turn
	TurnAlertSound     bool   `json:"turn_alert_sound"`     // Play original game chime when background account is muted by audio_follow
	RulerEnabled          bool   `json:"ruler_enabled"`
	GuidesEnabled         bool   `json:"guides_enabled"`
	GuidesShowLabels      bool   `json:"guides_show_labels"`
	GuidesColor           string `json:"guides_color"`            // "#RRGGBB", e.g. "#00E5FF"
	GuidesOpacity         int    `json:"guides_opacity"`          // 15..95
	HotkeyToggleGuides    string `json:"hotkey_toggle_guides"`    // e.g. "Alt+G" or ""
	HeightGuidesEnabled    bool     `json:"height_guides_enabled"`   // Vertical height-difference horizontal dashed lines
	HeightGuidesDivisions  int      `json:"height_guides_divisions"` // 3 | 4 | 5 | 6 equal vertical divisions
	PowerTableEnabled      bool     `json:"power_table_enabled"`
	PowerTableMode         string   `json:"power_table_mode"`          // "dock" | "float"
	PowerTableMethods      []string `json:"power_table_methods"`       // Ordered subset of valid method IDs
	PowerTableShowNotes    bool     `json:"power_table_show_notes"`    // Show <=10-char wind-angle notes
	PowerTableFloatTopmost bool     `json:"power_table_float_topmost"` // Keep floating power table always on top
	PowerTableFloatLayout  string   `json:"power_table_float_layout"`  // "split" | "wide"
	PowerTableFloatX       int      `json:"power_table_float_x,omitempty"`
	PowerTableFloatY       int      `json:"power_table_float_y,omitempty"`
	PowerTableFloatW       int      `json:"power_table_float_w,omitempty"`
	PowerTableFloatH       int      `json:"power_table_float_h,omitempty"`
	PowerTableFloatHasPos  bool     `json:"power_table_float_has_pos,omitempty"`
	HotkeyTogglePowerTable string   `json:"hotkey_toggle_power_table"` // e.g. "Alt+T" or ""
	SpeedEnabled       bool      `json:"speed_enabled"`        // Master toggle for Flash speed control (starts false on cold launch)
	SpeedMultiplier    float64   `json:"speed_multiplier"`     // Target multiplier 0.01..256.0 (<1: 0.01 step; >=1: 0.1 step)
	SpeedScope         string    `json:"speed_scope"`          // "all" (sync all accounts) | "active" (independent per account)
	SpeedPresets       []float64 `json:"speed_presets"`        // User-customizable quick/snap speed gears
	SecSpeedOpen       bool      `json:"sec_speed_open"`       // Expand/collapse speed slider & presets body in sidebar
	HotkeyToggleSpeed  string    `json:"hotkey_toggle_speed"`  // e.g. "Alt+S" or ""
	HotkeyPrevSession  string    `json:"hotkey_prev_session"`  // Optional extra shortcut for previous logged-in account
	HotkeyNextSession  string    `json:"hotkey_next_session"`  // Optional extra shortcut for next logged-in account
	ThemeID             string `json:"theme_id"`              // "light" (default) | "dark" | "custom:<slug>"
	ThemeWallpaperScope string `json:"theme_wallpaper_scope"` // "global" | "sidebar"
	ThemeWallpaperBlur  int    `json:"theme_wallpaper_blur"`  // 0..24 px
	ThemeWallpaperDim   int    `json:"theme_wallpaper_dim"`   // 0..85 %
	ThemeSurfaceOpacity int    `json:"theme_surface_opacity"` // 35..100 % (when wallpaper is active)
	ProPreferences
}

func DefaultSpeedPresets() []float64 {
	return []float64{0.25, 0.5, 2, 5, 10, 256}
}

var canonicalPowerMethodOrder = []string{
	"high_lob", "half_lob", "75", "70", "65", "60", "55", "50", "40", "30", "20", "15", "10",
}

func DefaultPowerTableMethods() []string {
	return []string{"70", "65", "60", "50", "30", "20"}
}

// NormalizePowerTableMethods validates and orders user-selected shooting method IDs.
// Nil input seeds DefaultPowerTableMethods(); an explicit empty slice []string{} is preserved.
func NormalizePowerTableMethods(in []string) []string {
	if in == nil {
		return DefaultPowerTableMethods()
	}
	want := make(map[string]struct{}, len(in))
	for _, raw := range in {
		k := strings.ToLower(strings.TrimSpace(raw))
		if k != "" {
			want[k] = struct{}{}
		}
	}
	out := make([]string, 0, len(want))
	for _, id := range canonicalPowerMethodOrder {
		if _, ok := want[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

func DefaultPreferences() Preferences {
	return Preferences{
		FlashQuality:       "best",
		BackgroundSyncMode: "off",
		FontEnhance:        true,
		WindowPreset:       "medium",
		WindowWidth:        1498,
		WindowHeight:       750,
		WindowMaximized:    false,
		SidebarWidth:       244,
		SidebarCollapsed:   false,
		ActivePaneHeight:   164,
		SecActiveOpen:      true,
		SecExplorerOpen:    true,
		GlobalMute:         false,
		AudioFollow:        true,
		TurnAlertEnabled:   true,
		TurnAlertSound:     true,
		RulerEnabled:          false,
		GuidesEnabled:         false,
		GuidesShowLabels:      true,
		GuidesColor:           "#00E5FF",
		GuidesOpacity:         65,
		HotkeyToggleGuides:    "Alt+G",
		HeightGuidesEnabled:    false,
		HeightGuidesDivisions:  3,
		PowerTableEnabled:      false,
		PowerTableMode:         "dock",
		PowerTableMethods:      DefaultPowerTableMethods(),
		PowerTableShowNotes:    true,
		PowerTableFloatTopmost: true,
		PowerTableFloatLayout:  "split",
		HotkeyTogglePowerTable: "Alt+T",
		SpeedEnabled:       false,
		SpeedMultiplier:    2.0,
		SpeedScope:         "all",
		SpeedPresets:       DefaultSpeedPresets(),
		SecSpeedOpen:       true,
		HotkeyToggleSpeed:  "Alt+S",
		HotkeyPrevSession:  "",
		HotkeyNextSession:  "",
		ThemeID:             "light",
		ThemeWallpaperScope: "global",
		ThemeWallpaperBlur:  0,
		ThemeWallpaperDim:   25,
		ThemeSurfaceOpacity: 86,
		ProPreferences:     defaultProPreferences(),
	}
}

type storeFile struct {
	Version             int             `json:"version"`
	DefaultGroupsSeeded bool            `json:"default_groups_seeded,omitempty"`
	SeededChannels      []string        `json:"seeded_channels,omitempty"`
	GuidesHotkeyMask    int             `json:"guides_hotkey_mask,omitempty"` // bit 1 = horizontal distance, bit 2 = vertical height
	Groups              []Group         `json:"groups"`
	Accounts            []AccountRecord `json:"accounts"`
	Preferences         Preferences     `json:"preferences"`
	ProStoreFields
}

// BatchAccountInput represents a single account row submitted in a batch import request.
type BatchAccountInput struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Remark   string `json:"remark"`
}

func buildDefaultQQGameGroup(sortOrder int) Group {
	name := "QQ游戏大厅"
	if ch, ok := protocol.ResolveChannel(protocol.ChannelQQGameClassic); ok && strings.TrimSpace(ch.Name) != "" {
		name = ch.Name
	}
	return Group{
		ID:        newID("grp"),
		Name:      name,
		Channel:   protocol.ChannelQQGameClassic,
		ServerKey: protocol.QQGameClassicServerKey,
		Collapsed: false,
		SortOrder: sortOrder,
	}
}

func buildDefault4399Groups(startSortOrder int) []Group {
	srvs := protocol.Default4399ClassicServers()
	groups := make([]Group, 0, len(srvs))
	for i, srv := range srvs {
		name := strings.TrimSpace(srv.ShortName)
		if name == "" {
			name = "4399 " + srv.EndpointID
		}
		groups = append(groups, Group{
			ID:        newID("grp"),
			Name:      name,
			Channel:   protocol.Channel4399Classic,
			ServerKey: srv.Key,
			Collapsed: false,
			SortOrder: startSortOrder + i,
		})
	}
	return groups
}

func buildDefaultGroups() []Group {
	srvs := protocol.MergedClassicServers()
	srvs4399 := protocol.Default4399ClassicServers()
	groups := make([]Group, 0, len(srvs)+1+len(srvs4399))
	for i, srv := range srvs {
		groups = append(groups, Group{
			ID:        newID("grp"),
			Name:      srv.Name,
			Channel:   protocol.Channel7RoadClassic,
			ServerKey: srv.Key,
			Collapsed: false,
			SortOrder: i + 1,
		})
	}
	groups = append(groups, buildDefaultQQGameGroup(len(groups)+1))
	groups = append(groups, buildDefault4399Groups(len(groups)+1)...)
	return groups
}

func hasSeededChannel(list []string, ch string) bool {
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), ch) {
			return true
		}
	}
	return false
}

func appendSeededChannel(list []string, ch string) []string {
	if hasSeededChannel(list, ch) {
		return list
	}
	return append(list, ch)
}

// Snapshot is the safe read model returned to the UI.
type Snapshot struct {
	Groups      []Group                        `json:"groups"`
	Accounts    []AccountView                  `json:"accounts"`
	Servers     []protocol.ClassicServerOption `json:"servers"`
	Channels    []protocol.ChannelOption       `json:"channels"`
	Preferences Preferences                    `json:"preferences"`
}

// Store manages thread-safe persisted groups, encrypted accounts, and user preferences.
type Store struct {
	path string
	mu   sync.RWMutex
	data storeFile
}

// DefaultStorePath returns <ActiveDataDir>\store.json (%AppData%\ddt-hub\store.json by default,
// or <exeDir>\ddthub-data\store.json in Portable Mode).
func DefaultStorePath() string {
	return filepath.Join(appruntime.DefaultDataDir(), "store.json")
}

// OpenStore loads or initializes the persisted account store.
func OpenStore(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultStorePath()
	}
	s := &Store{path: path}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Path() string { return s.path }

func (s *Store) load() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.data = storeFile{
				Version:             1,
				DefaultGroupsSeeded: true,
				SeededChannels:      []string{protocol.Channel7RoadClassic, protocol.ChannelQQGameClassic, protocol.Channel4399Classic},
				Groups:              buildDefaultGroups(),
				Accounts:            []AccountRecord{},
				Preferences:         DefaultPreferences(),
			}
			return s.saveLocked()
		}
		return fmt.Errorf("read store: %w", err)
	}

	// Pre-populate defaults so existing store.json files missing new boolean keys (e.g. font_enhance)
	// cleanly inherit their intended defaults (font_enhance=true, flash_quality="best").
	f := storeFile{Preferences: DefaultPreferences()}
	if err := json.Unmarshal(raw, &f); err != nil {
		return fmt.Errorf("parse store json: %w", err)
	}
	if f.Version == 0 {
		f.Version = 1
	}
	f.Preferences = normalizePreferences(f.Preferences)
	if mask := guideMask(f.Preferences); mask != 0 {
		f.GuidesHotkeyMask = mask
	}
	// Always start a cold client launch at 1.0x normal speed while retaining saved target multiplier & presets.
	f.Preferences.SpeedEnabled = false
	// Migrate legacy store.json cleanly:
	// - Groups/accounts without a channel field default to 7road_classic;
	// - Only normalize 7road_classic server_keys against the 3 merged 7road realms;
	// - Never overwrite server_key for qqgame_classic or unknown future channels!
	grpChannels := make(map[string]string, len(f.Groups))
	for i := range f.Groups {
		ch := protocol.NormalizeChannelID(f.Groups[i].Channel)
		f.Groups[i].Channel = ch
		grpChannels[f.Groups[i].ID] = ch
		switch ch {
		case protocol.Channel7RoadClassic:
			if srv, ok := protocol.ResolveClassicServer(f.Groups[i].ServerKey); ok {
				f.Groups[i].ServerKey = srv.Key
			} else {
				f.Groups[i].ServerKey = "classic_4"
			}
		case protocol.ChannelQQGameClassic:
			if strings.TrimSpace(f.Groups[i].ServerKey) == "" {
				f.Groups[i].ServerKey = protocol.QQGameClassicServerKey
			}
		case protocol.Channel4399Classic:
			sk := strings.TrimSpace(f.Groups[i].ServerKey)
			if sk == "" {
				f.Groups[i].ServerKey = protocol.Default4399ClassicServerKey
			} else if srv, ok := protocol.Resolve4399ClassicServer(sk); ok {
				f.Groups[i].ServerKey = srv.Key
			}
			// Preserve any unrecognized custom server_key verbatim without mutating it.
		default:
			// Preserve unknown/future channel server_key verbatim.
		}
	}
	if f.Groups == nil {
		f.Groups = []Group{}
	}
	if f.Accounts == nil {
		f.Accounts = []AccountRecord{}
	}
	for i := range f.Accounts {
		if gCh, ok := grpChannels[f.Accounts[i].GroupID]; ok {
			f.Accounts[i].Channel = gCh
		} else {
			f.Accounts[i].Channel = protocol.NormalizeChannelID(f.Accounts[i].Channel)
		}
	}
	seededNow := false
	if !f.DefaultGroupsSeeded {
		f.DefaultGroupsSeeded = true
		f.SeededChannels = appendSeededChannel(f.SeededChannels, protocol.Channel7RoadClassic)
		if len(f.Groups) == 0 {
			f.Groups = buildDefaultGroups()
			f.SeededChannels = appendSeededChannel(f.SeededChannels, protocol.ChannelQQGameClassic)
			f.SeededChannels = appendSeededChannel(f.SeededChannels, protocol.Channel4399Classic)
			seededNow = true
		}
	}
	// One-time default group migration for existing users upgrading to multi-channel support:
	// automatically append the default "QQ游戏大厅" group once if no QQ group exists yet,
	// while respecting future user deletions via SeededChannels.
	if !hasSeededChannel(f.SeededChannels, protocol.ChannelQQGameClassic) {
		f.SeededChannels = appendSeededChannel(f.SeededChannels, protocol.Channel7RoadClassic)
		f.SeededChannels = appendSeededChannel(f.SeededChannels, protocol.ChannelQQGameClassic)
		hasQQGroup := false
		maxOrd := 0
		for _, g := range f.Groups {
			if g.SortOrder > maxOrd {
				maxOrd = g.SortOrder
			}
			if protocol.NormalizeChannelID(g.Channel) == protocol.ChannelQQGameClassic {
				hasQQGroup = true
			}
		}
		if !hasQQGroup {
			f.Groups = append(f.Groups, buildDefaultQQGameGroup(maxOrd+1))
		}
		seededNow = true
	}
	// One-time default group migration for 4399 Classic (ddts):
	// automatically append the 4399 Classic default realm groups once if no 4399 group exists yet,
	// while respecting future user deletions via SeededChannels.
	if !hasSeededChannel(f.SeededChannels, protocol.Channel4399Classic) {
		f.SeededChannels = appendSeededChannel(f.SeededChannels, protocol.Channel7RoadClassic)
		f.SeededChannels = appendSeededChannel(f.SeededChannels, protocol.Channel4399Classic)
		has4399Group := false
		maxOrd := 0
		for _, g := range f.Groups {
			if g.SortOrder > maxOrd {
				maxOrd = g.SortOrder
			}
			if protocol.NormalizeChannelID(g.Channel) == protocol.Channel4399Classic {
				has4399Group = true
			}
		}
		if !has4399Group {
			f.Groups = append(f.Groups, buildDefault4399Groups(maxOrd+1)...)
		}
		seededNow = true
	}
	s.data = f
	if seededNow {
		return s.saveLocked()
	}
	return nil
}

func normalizePreferences(p Preferences) Preferences {
	def := DefaultPreferences()
	switch strings.ToLower(strings.TrimSpace(p.FlashQuality)) {
	case "low", "medium", "high", "best":
		p.FlashQuality = strings.ToLower(strings.TrimSpace(p.FlashQuality))
	default:
		p.FlashQuality = def.FlashQuality
	}
	p.BackgroundSyncMode = NormalizeBackgroundSyncMode(p.BackgroundSyncMode)
	p.FlashOCXPath = strings.TrimSpace(p.FlashOCXPath)
	if strings.EqualFold(p.FlashOCXPath, "auto") {
		p.FlashOCXPath = ""
	}
	if p.WindowPreset == "" {
		p.WindowPreset = def.WindowPreset
	}
	if p.WindowWidth < 1054 {
		p.WindowWidth = def.WindowWidth
	}
	if p.WindowHeight < 600 {
		p.WindowHeight = def.WindowHeight
	}
	if p.SidebarWidth < 175 || p.SidebarWidth > 420 {
		p.SidebarWidth = def.SidebarWidth
	}
	if p.ActivePaneHeight < 60 || p.ActivePaneHeight > 600 {
		p.ActivePaneHeight = def.ActivePaneHeight
	}
	p.GuidesColor = normalizeHexColor(p.GuidesColor, def.GuidesColor)
	if p.GuidesOpacity < 15 || p.GuidesOpacity > 95 {
		p.GuidesOpacity = def.GuidesOpacity
	}
	p.HeightGuidesDivisions = NormalizeHeightGuidesDivisions(p.HeightGuidesDivisions)
	switch strings.ToLower(strings.TrimSpace(p.PowerTableMode)) {
	case "float":
		p.PowerTableMode = "float"
	default:
		p.PowerTableMode = "dock"
	}
	switch strings.ToLower(strings.TrimSpace(p.PowerTableFloatLayout)) {
	case "wide":
		p.PowerTableFloatLayout = "wide"
	default:
		p.PowerTableFloatLayout = "split"
	}
	p.PowerTableMethods = NormalizePowerTableMethods(p.PowerTableMethods)
	if p.HotkeyTogglePowerTable != "" {
		for _, other := range []string{p.HotkeyToggleGuides, p.HotkeyToggleSpeed, p.HotkeyPrevSession, p.HotkeyNextSession} {
			if other != "" && strings.EqualFold(strings.TrimSpace(p.HotkeyTogglePowerTable), strings.TrimSpace(other)) {
				p.HotkeyTogglePowerTable = ""
				break
			}
		}
	}
	p.SpeedMultiplier = NormalizeSpeedValue(p.SpeedMultiplier)
	switch strings.ToLower(strings.TrimSpace(p.SpeedScope)) {
	case "active":
		p.SpeedScope = "active"
	default:
		p.SpeedScope = "all"
	}
	p.SpeedPresets = NormalizeSpeedPresets(p.SpeedPresets)
	p.ThemeID = strings.TrimSpace(p.ThemeID)
	if p.ThemeID == "" {
		p.ThemeID = def.ThemeID
	}
	switch strings.ToLower(strings.TrimSpace(p.ThemeWallpaperScope)) {
	case "sidebar":
		p.ThemeWallpaperScope = "sidebar"
	default:
		p.ThemeWallpaperScope = "global"
	}
	if p.ThemeWallpaperBlur < 0 {
		p.ThemeWallpaperBlur = 0
	} else if p.ThemeWallpaperBlur > 24 {
		p.ThemeWallpaperBlur = 24
	}
	if p.ThemeWallpaperDim < 0 {
		p.ThemeWallpaperDim = 0
	} else if p.ThemeWallpaperDim > 85 {
		p.ThemeWallpaperDim = 85
	}
	if p.ThemeSurfaceOpacity <= 0 {
		p.ThemeSurfaceOpacity = def.ThemeSurfaceOpacity
	} else if p.ThemeSurfaceOpacity < 35 {
		p.ThemeSurfaceOpacity = 35
	} else if p.ThemeSurfaceOpacity > 100 {
		p.ThemeSurfaceOpacity = 100
	}
	return normalizeProPreferences(p)
}

// NormalizeBackgroundSyncMode normalizes the 3-tier background sync mode ("off" | "smart" | "always").
func NormalizeBackgroundSyncMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "smart":
		return "smart"
	case "always":
		return "always"
	default:
		return "off"
	}
}

// NormalizeHeightGuidesDivisions clamps vertical height-guide division mode to 3, 4, 5, or 6.
func NormalizeHeightGuidesDivisions(v int) int {
	switch v {
	case 3, 4, 5, 6:
		return v
	default:
		return 3
	}
}

// NormalizeSpeedValue enforces [0.01, 256.0] with 0.01 precision below 1.0 and 0.1 precision at/above 1.0.
func NormalizeSpeedValue(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
		return 2.0
	}
	if v < 0.01 {
		return 0.01
	}
	if v > 256.0 {
		return 256.0
	}
	if v < 1.0 {
		r := math.Round(v*100.0) / 100.0
		if r >= 1.0 {
			return 1.0
		}
		if r < 0.01 {
			return 0.01
		}
		return r
	}
	r := math.Round(v*10.0) / 10.0
	if r > 256.0 {
		return 256.0
	}
	return r
}

// NormalizeSpeedPresets cleans, deduplicates, sorts, and bounds user custom speed presets (1..9 items).
func NormalizeSpeedPresets(in []float64) []float64 {
	if len(in) == 0 {
		return DefaultSpeedPresets()
	}
	seen := make(map[int]struct{}, len(in))
	out := make([]float64, 0, len(in))
	for _, raw := range in {
		if math.IsNaN(raw) || math.IsInf(raw, 0) || raw <= 0 {
			continue
		}
		v := NormalizeSpeedValue(raw)
		key := int(math.Round(v * 100.0))
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, v)
		if len(out) >= 9 {
			break
		}
	}
	if len(out) == 0 {
		return DefaultSpeedPresets()
	}
	sort.Float64s(out)
	return out
}

func normalizeHexColor(raw, fallback string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if len(s) == 7 && s[0] == '#' {
		valid := true
		for i := 1; i < 7; i++ {
			c := s[i]
			if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'F')) {
				valid = false
				break
			}
		}
		if valid {
			return s
		}
	}
	return fallback
}

func (s *Store) saveLocked() error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("mkdir store dir: %w", err)
	}
	buf, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal store: %w", err)
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o600); err != nil {
		return fmt.Errorf("write store tmp: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		// Windows fallback if destination exists under race
		_ = os.Remove(s.path)
		if err2 := os.Rename(tmp, s.path); err2 != nil {
			return fmt.Errorf("commit store: %w", err2)
		}
	}
	return nil
}

// Snapshot returns a safe copy of groups, password-redacted accounts, 3 classic servers, and preferences.
func (s *Store) Snapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()

	groups := make([]Group, len(s.data.Groups))
	copy(groups, s.data.Groups)
	grpCh := make(map[string]string, len(groups))
	for i := range groups {
		groups[i].Channel = protocol.NormalizeChannelID(groups[i].Channel)
		grpCh[groups[i].ID] = groups[i].Channel
	}
	sort.SliceStable(groups, func(i, j int) bool {
		return groups[i].SortOrder < groups[i].SortOrder
	})

	accs := make([]AccountView, len(s.data.Accounts))
	for i, a := range s.data.Accounts {
		ch := protocol.NormalizeChannelID(a.Channel)
		if gc, ok := grpCh[a.GroupID]; ok {
			ch = gc
		}
		accs[i] = AccountView{
			ID:             a.ID,
			GroupID:        a.GroupID,
			Channel:        ch,
			Username:       a.Username,
			HasPassword:    a.EncryptedPassword != "",
			Remark:         a.Remark,
			RoleNick:       a.RoleNick,
			RoleGrade:      a.RoleGrade,
			RoleFightPower: a.RoleFightPower,
			LastLoginAt:    a.LastLoginAt,
			SortOrder:      a.SortOrder,
		}
	}
	sort.SliceStable(accs, func(i, j int) bool {
		return accs[i].SortOrder < accs[j].SortOrder
	})

	prefsCopy := s.data.Preferences
	prefsCopy.SpeedPresets = append([]float64(nil), s.data.Preferences.SpeedPresets...)
	prefsCopy.PowerTableMethods = append([]string(nil), s.data.Preferences.PowerTableMethods...)

	return Snapshot{
		Groups:      groups,
		Accounts:    accs,
		Servers:     protocol.MergedClassicServers(),
		Channels:    protocol.SupportedChannels(),
		Preferences: prefsCopy,
	}
}

func (s *Store) Preferences() Preferences {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p := s.data.Preferences
	p.SpeedPresets = append([]float64(nil), s.data.Preferences.SpeedPresets...)
	p.PowerTableMethods = append([]string(nil), s.data.Preferences.PowerTableMethods...)
	return p
}

func guideMask(p Preferences) int {
	mask := 0
	if p.GuidesEnabled {
		mask |= 1
	}
	if p.HeightGuidesEnabled {
		mask |= 2
	}
	return mask
}

func (s *Store) UpdatePreferences(fn func(p *Preferences)) (Preferences, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.data.Preferences
	fn(&p)
	p = normalizePreferences(p)
	s.data.Preferences = p
	if mask := guideMask(p); mask != 0 {
		s.data.GuidesHotkeyMask = mask
	}
	if err := s.saveLocked(); err != nil {
		return p, err
	}
	return p, nil
}

// ToggleGuidesByHotkey acts as a master switch for all battle guide overlays (horizontal distance and/or
// vertical height-difference guides): if any guide type is enabled, it remembers the active combination and
// hides all guides; if all are off, it restores the remembered combination (defaulting to horizontal guides).
func (s *Store) ToggleGuidesByHotkey() (Preferences, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.data.Preferences
	if mask := guideMask(p); mask != 0 {
		s.data.GuidesHotkeyMask = mask
		p.GuidesEnabled = false
		p.HeightGuidesEnabled = false
	} else {
		restore := s.data.GuidesHotkeyMask
		if restore == 0 {
			restore = 1
		}
		p.GuidesEnabled = (restore & 1) != 0
		p.HeightGuidesEnabled = (restore & 2) != 0
	}
	p = normalizePreferences(p)
	s.data.Preferences = p
	if err := s.saveLocked(); err != nil {
		return p, err
	}
	return p, nil
}

func normalizeGroupServerKey(chOpt protocol.ChannelOption, serverKey string) (string, error) {
	serverKey = strings.TrimSpace(serverKey)
	if chOpt.RequiresServer {
		if serverKey == "" {
			serverKey = chOpt.DefaultServerKey
		}
		srv, ok := protocol.ResolveChannelServer(chOpt.ID, serverKey)
		if !ok {
			return "", fmt.Errorf("无效的%s区服: %q", chOpt.Name, serverKey)
		}
		return srv.Key, nil
	}
	if serverKey == "" {
		return chOpt.DefaultServerKey, nil
	}
	return serverKey, nil
}

func (s *Store) CreateGroup(name, serverKey string) (Group, error) {
	return s.CreateGroupWithChannel(name, protocol.Channel7RoadClassic, serverKey)
}

func (s *Store) CreateGroupWithChannel(name, channel, serverKey string) (Group, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Group{}, errors.New("分组名称不能为空")
	}
	chOpt, ok := protocol.ResolveChannel(channel)
	if !ok {
		return Group{}, fmt.Errorf("不支持的渠道: %q", channel)
	}
	resolvedKey, err := normalizeGroupServerKey(chOpt, serverKey)
	if err != nil {
		return Group{}, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	maxOrd := 0
	for _, g := range s.data.Groups {
		if g.SortOrder > maxOrd {
			maxOrd = g.SortOrder
		}
	}
	grp := Group{
		ID:        newID("grp"),
		Name:      name,
		Channel:   chOpt.ID,
		ServerKey: resolvedKey,
		Collapsed: false,
		SortOrder: maxOrd + 1,
	}
	s.data.Groups = append(s.data.Groups, grp)
	if err := s.saveLocked(); err != nil {
		return Group{}, err
	}
	return grp, nil
}

func (s *Store) UpdateGroup(id, name, serverKey string, collapsed *bool) (Group, error) {
	return s.UpdateGroupWithChannel(id, name, "", serverKey, collapsed)
}

func (s *Store) UpdateGroupWithChannel(id, name, channel, serverKey string, collapsed *bool) (Group, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Groups {
		if s.data.Groups[i].ID != id {
			continue
		}
		targetChannel := protocol.NormalizeChannelID(s.data.Groups[i].Channel)
		channelChanged := false
		if strings.TrimSpace(channel) != "" {
			chOpt, ok := protocol.ResolveChannel(channel)
			if !ok {
				return Group{}, fmt.Errorf("不支持的渠道: %q", channel)
			}
			if chOpt.ID != targetChannel {
				if !chOpt.PasswordOptional {
					for _, a := range s.data.Accounts {
						if a.GroupID == id && a.EncryptedPassword == "" {
							return Group{}, errors.New("该分组内存在未保存密码的账号，无法切换到需要密码直登的渠道")
						}
					}
				}
				targetChannel = chOpt.ID
				channelChanged = true
			}
		}

		if strings.TrimSpace(name) != "" {
			s.data.Groups[i].Name = strings.TrimSpace(name)
		}
		if channelChanged {
			s.data.Groups[i].Channel = targetChannel
			for j := range s.data.Accounts {
				if s.data.Accounts[j].GroupID == id {
					s.data.Accounts[j].Channel = targetChannel
				}
			}
		}
		if strings.TrimSpace(serverKey) != "" || channelChanged {
			if chOpt, ok := protocol.ResolveChannel(targetChannel); ok {
				sk := strings.TrimSpace(serverKey)
				if sk == "" && channelChanged {
					sk = chOpt.DefaultServerKey
				}
				if sk != "" {
					resolvedKey, err := normalizeGroupServerKey(chOpt, sk)
					if err != nil {
						return Group{}, err
					}
					s.data.Groups[i].ServerKey = resolvedKey
				}
			} else if strings.TrimSpace(serverKey) != "" {
				s.data.Groups[i].ServerKey = strings.TrimSpace(serverKey)
			}
		}
		if collapsed != nil {
			s.data.Groups[i].Collapsed = *collapsed
		}
		if err := s.saveLocked(); err != nil {
			return Group{}, err
		}
		return s.data.Groups[i], nil
	}
	return Group{}, errors.New("分组不存在")
}

func (s *Store) DeleteGroup(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i, g := range s.data.Groups {
		if g.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return errors.New("分组不存在")
	}
	s.data.Groups = append(s.data.Groups[:idx], s.data.Groups[idx+1:]...)
	// Also remove accounts belonging to the deleted group
	kept := s.data.Accounts[:0]
	for _, a := range s.data.Accounts {
		if a.GroupID != id {
			kept = append(kept, a)
		}
	}
	s.data.Accounts = kept
	return s.saveLocked()
}

// ReorderGroups persists the new display order for account groups.
// Unlisted existing groups are appended in their relative current order so partial lists never drop data.
func (s *Store) ReorderGroups(orderedIDs []string) error {
	if len(orderedIDs) == 0 {
		return errors.New("未提供分组排序列表")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.data.Groups) == 0 {
		return nil
	}

	sort.SliceStable(s.data.Groups, func(i, j int) bool {
		return s.data.Groups[i].SortOrder < s.data.Groups[j].SortOrder
	})

	byID := make(map[string]Group, len(s.data.Groups))
	for _, g := range s.data.Groups {
		byID[g.ID] = g
	}

	seen := make(map[string]bool, len(s.data.Groups))
	reordered := make([]Group, 0, len(s.data.Groups))
	for _, rawID := range orderedIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		g, ok := byID[id]
		if !ok {
			continue
		}
		seen[id] = true
		reordered = append(reordered, g)
	}
	if len(reordered) == 0 {
		return errors.New("未匹配到有效的分组 ID")
	}
	for _, g := range s.data.Groups {
		if !seen[g.ID] {
			reordered = append(reordered, g)
		}
	}
	for i := range reordered {
		reordered[i].SortOrder = i + 1
	}
	s.data.Groups = reordered
	return s.saveLocked()
}

// ReorderGroupAccounts persists the new display order for accounts within a specific group.
func (s *Store) ReorderGroupAccounts(groupID string, orderedIDs []string) error {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return errors.New("分组 ID 不能为空")
	}
	if len(orderedIDs) == 0 {
		return errors.New("未提供账号排序列表")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasGroupLocked(groupID) {
		return errors.New("所属分组不存在")
	}

	sort.SliceStable(s.data.Accounts, func(i, j int) bool {
		return s.data.Accounts[i].SortOrder < s.data.Accounts[j].SortOrder
	})

	groupByID := make(map[string]AccountRecord)
	var groupCurrent []AccountRecord
	var groupSlots []int
	for idx, a := range s.data.Accounts {
		if a.GroupID == groupID {
			groupByID[a.ID] = a
			groupCurrent = append(groupCurrent, a)
			groupSlots = append(groupSlots, idx)
		}
	}
	if len(groupSlots) == 0 {
		return nil
	}

	seen := make(map[string]bool, len(groupCurrent))
	reorderedGroup := make([]AccountRecord, 0, len(groupCurrent))
	for _, rawID := range orderedIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seen[id] {
			continue
		}
		a, ok := groupByID[id]
		if !ok {
			continue
		}
		seen[id] = true
		reorderedGroup = append(reorderedGroup, a)
	}
	if len(reorderedGroup) == 0 {
		return errors.New("未匹配到该分组下的有效账号 ID")
	}
	for _, a := range groupCurrent {
		if !seen[a.ID] {
			reorderedGroup = append(reorderedGroup, a)
		}
	}

	for i, slot := range groupSlots {
		s.data.Accounts[slot] = reorderedGroup[i]
	}
	for i := range s.data.Accounts {
		s.data.Accounts[i].SortOrder = i + 1
	}
	return s.saveLocked()
}

func (s *Store) findGroupLocked(groupID string) (Group, bool) {
	for _, g := range s.data.Groups {
		if g.ID == groupID {
			return g, true
		}
	}
	return Group{}, false
}

func (s *Store) ensureGroupLocked(groupID, channel, serverKey string) (resolvedGroupID, resolvedChannel string, err error) {
	groupID = strings.TrimSpace(groupID)
	if groupID != "" {
		g, ok := s.findGroupLocked(groupID)
		if !ok {
			return "", "", errors.New("所属分组不存在")
		}
		return g.ID, protocol.NormalizeChannelID(g.Channel), nil
	}

	chOpt, ok := protocol.ResolveChannel(channel)
	if !ok {
		return "", "", fmt.Errorf("不支持的渠道: %q", channel)
	}
	if chOpt.RequiresServer {
		serverKey = strings.TrimSpace(serverKey)
		if serverKey == "" {
			if chOpt.ID == protocol.Channel7RoadClassic {
				return "", "", errors.New("所属分组不存在")
			}
			serverKey = chOpt.DefaultServerKey
		}
		srv, ok := protocol.ResolveChannelServer(chOpt.ID, serverKey)
		if !ok {
			return "", "", fmt.Errorf("无效的%s区服: %q", chOpt.Name, serverKey)
		}
		for _, g := range s.data.Groups {
			if protocol.NormalizeChannelID(g.Channel) == chOpt.ID && g.ServerKey == srv.Key {
				return g.ID, chOpt.ID, nil
			}
		}
		maxOrd := 0
		for _, g := range s.data.Groups {
			if g.SortOrder > maxOrd {
				maxOrd = g.SortOrder
			}
		}
		groupName := srv.Name
		if chOpt.ID == protocol.Channel4399Classic && strings.TrimSpace(srv.ShortName) != "" {
			groupName = srv.ShortName
		}
		grp := Group{
			ID:        newID("grp"),
			Name:      groupName,
			Channel:   chOpt.ID,
			ServerKey: srv.Key,
			Collapsed: false,
			SortOrder: maxOrd + 1,
		}
		s.data.Groups = append(s.data.Groups, grp)
		return grp.ID, chOpt.ID, nil
	}

	resolvedKey, err := normalizeGroupServerKey(chOpt, serverKey)
	if err != nil {
		return "", "", err
	}
	for _, g := range s.data.Groups {
		if protocol.NormalizeChannelID(g.Channel) == chOpt.ID {
			return g.ID, chOpt.ID, nil
		}
	}
	maxOrd := 0
	for _, g := range s.data.Groups {
		if g.SortOrder > maxOrd {
			maxOrd = g.SortOrder
		}
	}
	grp := Group{
		ID:        newID("grp"),
		Name:      chOpt.Name,
		Channel:   chOpt.ID,
		ServerKey: resolvedKey,
		Collapsed: false,
		SortOrder: maxOrd + 1,
	}
	s.data.Groups = append(s.data.Groups, grp)
	return grp.ID, chOpt.ID, nil
}

func (s *Store) CreateAccount(groupID, username, password, remark string) (AccountView, error) {
	return s.CreateAccountWithChannel(groupID, "", "", username, password, remark)
}

func (s *Store) CreateAccountInServer(groupID, serverKey, username, password, remark string) (AccountView, error) {
	return s.CreateAccountWithChannel(groupID, "", serverKey, username, password, remark)
}

func (s *Store) CreateAccountWithChannel(groupID, channel, serverKey, username, password, remark string) (AccountView, error) {
	username = strings.TrimSpace(username)
	remark = strings.TrimSpace(remark)
	if username == "" {
		return AccountView{}, errors.New("账号不能为空")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	resolvedGroupID, resolvedChannel, err := s.ensureGroupLocked(groupID, channel, serverKey)
	if err != nil {
		return AccountView{}, err
	}
	chOpt, ok := protocol.ResolveChannel(resolvedChannel)
	if password == "" && (!ok || !chOpt.PasswordOptional) {
		return AccountView{}, errors.New("密码不能为空")
	}
	var enc string
	if password != "" {
		enc, err = ProtectSecret(password)
		if err != nil {
			return AccountView{}, fmt.Errorf("加密密码失败: %w", err)
		}
	}
	maxOrd := 0
	for _, a := range s.data.Accounts {
		if a.SortOrder > maxOrd {
			maxOrd = a.SortOrder
		}
	}
	rec := AccountRecord{
		ID:                newID("acc"),
		GroupID:           resolvedGroupID,
		Channel:           resolvedChannel,
		Username:          username,
		EncryptedPassword: enc,
		Remark:            remark,
		SortOrder:         maxOrd + 1,
	}
	s.data.Accounts = append(s.data.Accounts, rec)
	if err := s.saveLocked(); err != nil {
		return AccountView{}, err
	}
	return AccountView{
		ID:          rec.ID,
		GroupID:     rec.GroupID,
		Channel:     rec.Channel,
		Username:    rec.Username,
		HasPassword: rec.EncryptedPassword != "",
		Remark:      rec.Remark,
		SortOrder:   rec.SortOrder,
	}, nil
}

func (s *Store) BatchCreateAccounts(groupID, serverKey string, items []BatchAccountInput) ([]AccountView, error) {
	return s.BatchCreateAccountsWithChannel(groupID, "", serverKey, items)
}

func (s *Store) BatchCreateAccountsWithChannel(groupID, channel, serverKey string, items []BatchAccountInput) ([]AccountView, error) {
	if len(items) == 0 {
		return nil, errors.New("未提供待导入的账号")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	resolvedGroupID, resolvedChannel, err := s.ensureGroupLocked(groupID, channel, serverKey)
	if err != nil {
		return nil, err
	}
	chOpt, ok := protocol.ResolveChannel(resolvedChannel)
	pwdOptional := ok && chOpt.PasswordOptional

	type prepared struct {
		username string
		encPwd   string
		remark   string
	}
	prep := make([]prepared, 0, len(items))
	for i, it := range items {
		u := strings.TrimSpace(it.Username)
		r := strings.TrimSpace(it.Remark)
		if u == "" || (it.Password == "" && !pwdOptional) {
			if pwdOptional {
				label := strings.TrimSpace(chOpt.AccountLabel)
				if label == "" {
					label = "账号"
				}
				return nil, fmt.Errorf("第 %d 条账号缺少 %s", i+1, label)
			}
			return nil, fmt.Errorf("第 %d 条账号缺少用户名或密码", i+1)
		}
		var enc string
		if it.Password != "" {
			enc, err = ProtectSecret(it.Password)
			if err != nil {
				return nil, fmt.Errorf("第 %d 条密码加密失败: %w", i+1, err)
			}
		}
		prep = append(prep, prepared{username: u, encPwd: enc, remark: r})
	}

	maxOrd := 0
	for _, a := range s.data.Accounts {
		if a.SortOrder > maxOrd {
			maxOrd = a.SortOrder
		}
	}
	views := make([]AccountView, 0, len(prep))
	for _, p := range prep {
		maxOrd++
		rec := AccountRecord{
			ID:                newID("acc"),
			GroupID:           resolvedGroupID,
			Channel:           resolvedChannel,
			Username:          p.username,
			EncryptedPassword: p.encPwd,
			Remark:            p.remark,
			SortOrder:         maxOrd,
		}
		s.data.Accounts = append(s.data.Accounts, rec)
		views = append(views, AccountView{
			ID:          rec.ID,
			GroupID:     rec.GroupID,
			Channel:     rec.Channel,
			Username:    rec.Username,
			HasPassword: rec.EncryptedPassword != "",
			Remark:      rec.Remark,
			SortOrder:   rec.SortOrder,
		})
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return views, nil
}

func (s *Store) UpdateAccount(id, groupID, username, password, remark string, clearRemark bool) (AccountView, error) {
	return s.UpdateAccountWithOptions(id, groupID, username, password, remark, clearRemark, false)
}

func (s *Store) UpdateAccountWithOptions(id, groupID, username, password, remark string, clearRemark, clearPassword bool) (AccountView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Accounts {
		if s.data.Accounts[i].ID != id {
			continue
		}
		targetGroupID := s.data.Accounts[i].GroupID
		targetChannel := protocol.NormalizeChannelID(s.data.Accounts[i].Channel)
		if g, ok := s.findGroupLocked(targetGroupID); ok {
			targetChannel = protocol.NormalizeChannelID(g.Channel)
		}
		if groupID != "" && groupID != targetGroupID {
			g, ok := s.findGroupLocked(groupID)
			if !ok {
				return AccountView{}, errors.New("目标分组不存在")
			}
			targetGroupID = g.ID
			targetChannel = protocol.NormalizeChannelID(g.Channel)
		}

		chOpt, chKnown := protocol.ResolveChannel(targetChannel)
		pwdOptional := chKnown && chOpt.PasswordOptional

		nextEnc := s.data.Accounts[i].EncryptedPassword
		if clearPassword {
			if !pwdOptional {
				return AccountView{}, errors.New("当前渠道不支持清空密码")
			}
			nextEnc = ""
		} else if password != "" {
			enc, err := ProtectSecret(password)
			if err != nil {
				return AccountView{}, fmt.Errorf("加密密码失败: %w", err)
			}
			nextEnc = enc
		}
		if nextEnc == "" && !pwdOptional {
			return AccountView{}, errors.New("目标分组所属渠道需要填写密码")
		}

		s.data.Accounts[i].GroupID = targetGroupID
		s.data.Accounts[i].Channel = targetChannel
		s.data.Accounts[i].EncryptedPassword = nextEnc
		if strings.TrimSpace(username) != "" {
			s.data.Accounts[i].Username = strings.TrimSpace(username)
		}
		if clearRemark {
			s.data.Accounts[i].Remark = ""
		} else if remark != "" {
			s.data.Accounts[i].Remark = strings.TrimSpace(remark)
		}
		if err := s.saveLocked(); err != nil {
			return AccountView{}, err
		}
		a := s.data.Accounts[i]
		return AccountView{
			ID:             a.ID,
			GroupID:        a.GroupID,
			Channel:        a.Channel,
			Username:       a.Username,
			HasPassword:    a.EncryptedPassword != "",
			Remark:         a.Remark,
			RoleNick:       a.RoleNick,
			RoleGrade:      a.RoleGrade,
			RoleFightPower: a.RoleFightPower,
			LastLoginAt:    a.LastLoginAt,
			SortOrder:      a.SortOrder,
		}, nil
	}
	return AccountView{}, errors.New("账号不存在")
}

func (s *Store) DeleteAccount(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, a := range s.data.Accounts {
		if a.ID == id {
			s.data.Accounts = append(s.data.Accounts[:i], s.data.Accounts[i+1:]...)
			return s.saveLocked()
		}
	}
	return errors.New("账号不存在")
}

// ResolveLaunchCredentials returns decrypted credentials and resolved channel/server metadata for launching a session.
func (s *Store) ResolveLaunchCredentials(accountID string) (ResolvedCredentials, error) {
	s.mu.RLock()
	var rec *AccountRecord
	for i := range s.data.Accounts {
		if s.data.Accounts[i].ID == accountID {
			r := s.data.Accounts[i]
			rec = &r
			break
		}
	}
	var grp Group
	var hasGrp bool
	if rec != nil {
		for _, g := range s.data.Groups {
			if g.ID == rec.GroupID {
				grp = g
				hasGrp = true
				break
			}
		}
	}
	s.mu.RUnlock()

	if rec == nil {
		return ResolvedCredentials{}, errors.New("账号不存在")
	}

	chID := protocol.NormalizeChannelID(rec.Channel)
	srvKey := ""
	if hasGrp {
		chID = protocol.NormalizeChannelID(grp.Channel)
		srvKey = grp.ServerKey
	}
	chOpt, ok := protocol.ResolveChannel(chID)
	if !ok {
		return ResolvedCredentials{}, fmt.Errorf("当前客户端暂不支持该渠道: %q", chID)
	}

	var plainPwd string
	if rec.EncryptedPassword != "" {
		pwd, err := UnprotectSecret(rec.EncryptedPassword)
		if err != nil {
			return ResolvedCredentials{}, fmt.Errorf("解密本地密码失败: %w", err)
		}
		plainPwd = pwd
	} else if !chOpt.PasswordOptional {
		return ResolvedCredentials{}, errors.New("该账号未保存密码，请先编辑补充密码")
	}

	res := ResolvedCredentials{
		Account: AccountView{
			ID:             rec.ID,
			GroupID:        rec.GroupID,
			Channel:        chOpt.ID,
			Username:       rec.Username,
			HasPassword:    rec.EncryptedPassword != "",
			Remark:         rec.Remark,
			RoleNick:       rec.RoleNick,
			RoleGrade:      rec.RoleGrade,
			RoleFightPower: rec.RoleFightPower,
			LastLoginAt:    rec.LastLoginAt,
			SortOrder:      rec.SortOrder,
		},
		Channel: chOpt,
	}
	res.Password = plainPwd

	if chOpt.ID == protocol.Channel7RoadClassic {
		srv, ok := protocol.ResolveClassicServer(srvKey)
		if !ok {
			return ResolvedCredentials{}, errors.New("分组区服配置无效")
		}
		res.ServerKey = srv.Key
		res.ServerName = srv.Name
		res.ServerShort = srv.ShortName
		res.EndpointID = srv.EndpointID
		res.PlayURL = srv.PlayURL
	} else {
		srvKey = strings.TrimSpace(srvKey)
		if srvKey == "" {
			srvKey = chOpt.DefaultServerKey
		}
		if chOpt.RequiresServer {
			if srv, ok := protocol.ResolveChannelServer(chOpt.ID, srvKey); ok {
				srvKey = srv.Key
				res.EndpointID = srv.EndpointID
			}
		}
		res.ServerKey = srvKey
		res.ServerName, res.ServerShort = protocol.ResolveChannelServerDisplay(chOpt.ID, srvKey)
		res.PlayURL = protocol.ResolveChannelEntryURL(chOpt.ID, srvKey)
	}
	return res, nil
}

// ResolveCredentials returns decrypted credentials and the resolved 7road Classic server (legacy helper).
func (s *Store) ResolveCredentials(accountID string) (acc AccountView, password string, server protocol.ClassicServerOption, err error) {
	resolved, err := s.ResolveLaunchCredentials(accountID)
	if err != nil {
		return AccountView{}, "", protocol.ClassicServerOption{}, err
	}
	if resolved.Channel.ID != protocol.Channel7RoadClassic {
		return AccountView{}, "", protocol.ClassicServerOption{}, fmt.Errorf("账号所属渠道 %q 非第七大道经典服", resolved.Channel.ID)
	}
	srv, ok := protocol.ResolveClassicServer(resolved.ServerKey)
	if !ok {
		return AccountView{}, "", protocol.ClassicServerOption{}, errors.New("分组区服配置无效")
	}
	return resolved.Account, resolved.Password, srv, nil
}

// UpdateAccountProfile records character metadata captured passively from Login.ashx.
func (s *Store) UpdateAccountProfile(accountID, nick string, grade int, fightPower int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Accounts {
		if s.data.Accounts[i].ID == accountID {
			if nick != "" {
				s.data.Accounts[i].RoleNick = nick
			}
			if grade > 0 {
				s.data.Accounts[i].RoleGrade = grade
			}
			if fightPower > 0 {
				s.data.Accounts[i].RoleFightPower = fightPower
			}
			s.data.Accounts[i].LastLoginAt = time.Now()
			_ = s.saveLocked()
			return
		}
	}
}

func (s *Store) hasGroupLocked(groupID string) bool {
	for _, g := range s.data.Groups {
		if g.ID == groupID {
			return true
		}
	}
	return false
}

func newID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}
