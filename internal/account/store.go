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
	goruntime "runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"ddt-hub/internal/loading"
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

// ChannelCredential stores one DPAPI-encrypted password per (channel, username),
// shared across all servers and groups within that channel.
type ChannelCredential struct {
	Channel           string `json:"channel"`
	Username          string `json:"username"`
	EncryptedPassword string `json:"enc_password,omitempty"`
}

// AccountRecord is persisted on disk. Passwords live once per (channel, username) in Store.Credentials;
// EncryptedPassword is retained with omitempty solely for automatic migration from legacy v1 store.json files.
// EncryptedSecondaryPassword is per-character/server (DPAPI-encrypted) and never exposed in UI snapshots.
type AccountRecord struct {
	ID                         string    `json:"id"`
	GroupID                    string    `json:"group_id"`
	Channel                    string    `json:"channel,omitempty"`
	Username                   string    `json:"username"`
	EncryptedPassword          string    `json:"enc_password,omitempty"`
	EncryptedSecondaryPassword string    `json:"enc_secondary_password,omitempty"`
	Remark                     string    `json:"remark,omitempty"`
	RoleID                     string    `json:"role_id,omitempty"`
	RoleNick                   string    `json:"role_nick,omitempty"`
	RoleGrade                  int       `json:"role_grade,omitempty"`
	RoleFightPower             int64     `json:"role_fight_power,omitempty"`
	LastLoginAt                time.Time `json:"last_login_at,omitempty"`
	SortOrder                  int       `json:"sort_order"`
}

// AccountView is the safe JSON projection exposed to the frontend (never includes password or ciphertext).
type AccountView struct {
	ID                   string    `json:"id"`
	GroupID              string    `json:"group_id"`
	Channel              string    `json:"channel"`
	Username             string    `json:"username"`
	HasPassword          bool      `json:"has_password"`
	HasSecondaryPassword bool      `json:"has_secondary_password,omitempty"`
	Remark               string    `json:"remark"`
	RoleID               string    `json:"role_id,omitempty"`
	RoleNick             string    `json:"role_nick,omitempty"`
	RoleGrade            int       `json:"role_grade,omitempty"`
	RoleFightPower       int64     `json:"role_fight_power,omitempty"`
	LastLoginAt          time.Time `json:"last_login_at,omitempty"`
	SortOrder            int       `json:"sort_order"`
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
	FlashQuality             string                       `json:"flash_quality"`                     // "low" | "medium" | "high" | "best"
	FlashOCXPath             string                       `json:"flash_ocx_path,omitempty"`          // "" / "auto" = automatic priority, or explicit OCX file path
	LoadingAccelMode         string                       `json:"loading_accel_mode,omitempty"`      // standard (baseline), fast (login only), turbo (experimental)
	BackgroundSyncMode       string                       `json:"background_sync_mode"`              // "off" (boot loading guard only) | "smart" (default, room/battle) | "always"
	SpeedBattleSync          bool                         `json:"speed_battle_sync"`                 // Keep hidden rooms/battles in sync during manual speedup, independent of the 1x policy.
	BackgroundCapture        bool                         `json:"background_capture"`                // Keep background & minimized Flash workers WS_VISIBLE (parked behind shell / off-screen) for external WGC capture
	LiveCaptureEnabled       bool                         `json:"live_capture_enabled"`              // Enable out-of-band WGC live capture onto tucked fixed-size canvas ("直播画布")
	LiveCaptureResolution    string                       `json:"live_capture_resolution,omitempty"` // Fixed 5:3 canvas pixels: "1000x600" (default) | "1250x750" | "1500x900"
	LiveCaptureCursor        bool                         `json:"live_capture_cursor"`               // Draw live mouse cursor on capture canvas (auto-hidden when locked in background)
	LiveCaptureBackdrop      bool                         `json:"live_capture_backdrop"`             // Optional fallback: also mirror frames onto main stage backdrop
	LiveCaptureCompat        bool                         `json:"live_capture_compat"`               // Compatibility capture mode: use D3D11 DXGI_SWAP_EFFECT_DISCARD (BufferCount=1) for BitBlt capture
	FontEnhance              bool                         `json:"font_enhance"`                      // true = enhanced device fonts + AA (default), false = native SimSun
	WindowPreset             string                       `json:"window_preset"`                     // "compact" | "medium" | "large" | "maximized" | "custom"
	WindowWidth              int                          `json:"window_width"`                      // Logical DIP width
	WindowHeight             int                          `json:"window_height"`                     // Logical DIP height
	WindowMaximized          bool                         `json:"window_maximized"`
	LockStageAspect          bool                         `json:"lock_stage_aspect"` // Force zero margins in aggregated sidebar mode by locking exact 5:3 stage geometry
	SidebarWidth             int                          `json:"sidebar_width"`     // Logical DIP (175..380)
	SidebarCollapsed         bool                         `json:"sidebar_collapsed"` // True = 54 DIP 2x2 stamp rail
	HomeLayout               string                       `json:"home_layout"`       // "sidebar" (single stage) | "launchpad" (independent windows on Windows)
	AccountViewMode          string                       `json:"account_view_mode"` // "all" (server catalog) | "teams" (saved collections)
	DetachedPowerInherit     bool                         `json:"detached_power_inherit"`
	CloseAction              string                       `json:"close_action"` // "ask" (default) | "tray" | "exit"
	ActivePaneHeight         int                          `json:"active_pane_height"`
	SecActiveOpen            bool                         `json:"sec_active_open"`
	SecExplorerOpen          bool                         `json:"sec_explorer_open"`
	GlobalMute               bool                         `json:"global_mute"` // L1 master mute: silences all sessions & turn alert sound
	AudioFollow              bool                         `json:"audio_follow"`
	TurnAlertEnabled         bool                         `json:"turn_alert_enabled"`                 // Highlight background accounts when it's their battle turn
	TurnAlertSound           bool                         `json:"turn_alert_sound"`                   // Play original game chime when background account is muted by audio_follow
	ChatAlertEnabled         bool                         `json:"chat_alert_enabled"`                 // Master switch for multi-account chat red-dot + bubble alerts (default true)
	ChatAlertDirection       string                       `json:"chat_alert_direction,omitempty"`     // "auto" (prefer left outside window, fallback right over top-left) | "right" | "left"
	ChatAlertStyle           string                       `json:"chat_alert_style,omitempty"`         // "native" | "graphite" | "slim" | "fluent"
	ChatAlertWidth           int                          `json:"chat_alert_width,omitempty"`         // Bubble width in logical DIP (180..360, default 236)
	ChatAlertOpacity         int                          `json:"chat_alert_opacity,omitempty"`       // Idle opacity 45..100 (hover raises to 100, default 92)
	ChatAlertBlur            int                          `json:"chat_alert_blur,omitempty"`          // Backdrop blur 0..18 px (default 12)
	ChatAlertContrast        int                          `json:"chat_alert_contrast,omitempty"`      // Visual contrast percentage 90..130 (default 100)
	ChatAlertDurationSec     int                          `json:"chat_alert_duration_sec"`            // Auto-collapse bubble to red dot in seconds (0 = stay open, default 7)
	ChatAlertClickMode       string                       `json:"chat_alert_click_mode,omitempty"`    // "switch" (click bubble to focus session) | "passthrough" (mouse click-through)
	ChatAlertIncludeRoom     bool                         `json:"chat_alert_include_room,omitempty"`  // Also alert on in-room/team chat
	ChatAlertIncludeGuild    bool                         `json:"chat_alert_include_guild,omitempty"` // Also alert on guild chat
	ChatAlertCustomCSS       string                       `json:"chat_alert_custom_css,omitempty"`    // Optional AI/user single-file CSS skin overriding bubble tokens
	RulerEnabled             bool                         `json:"ruler_enabled"`
	GuidesEnabled            bool                         `json:"guides_enabled"`
	GuidesShowLabels         bool                         `json:"guides_show_labels"`
	GuidesColor              string                       `json:"guides_color"`            // "#RRGGBB", e.g. "#00E5FF"
	GuidesOpacity            int                          `json:"guides_opacity"`          // 15..95
	HotkeyToggleGuides       string                       `json:"hotkey_toggle_guides"`    // e.g. "Alt+G" or ""
	HeightGuidesEnabled      bool                         `json:"height_guides_enabled"`   // Vertical height-difference horizontal dashed lines
	HeightGuidesDivisions    int                          `json:"height_guides_divisions"` // 3 | 4 | 5 | 6 equal vertical divisions
	PowerTableEnabled        bool                         `json:"power_table_enabled"`
	PowerTableMode           string                       `json:"power_table_mode"`                      // "dock" | "float"
	PowerTableMethods        []string                     `json:"power_table_methods"`                   // Ordered subset of visible method IDs (built-in + custom)
	PowerTableOverrides      map[string]PowerMethodConfig `json:"power_table_overrides,omitempty"`       // Built-in ID -> user-edited values
	PowerTableCustomMethods  []PowerMethodConfig          `json:"power_table_custom_methods,omitempty"`  // User-created custom methods
	PowerTableHiddenBuiltins []string                     `json:"power_table_hidden_builtins,omitempty"` // Soft-deleted (UI-hidden) built-in method IDs
	PowerTableShowNotes      bool                         `json:"power_table_show_notes"`                // Show wind-angle notes
	PowerTableFloatTopmost   bool                         `json:"power_table_float_topmost"`             // Keep floating power table always on top
	PowerTableFloatLayout    string                       `json:"power_table_float_layout"`              // "split" | "wide"
	PowerTableFloatX         int                          `json:"power_table_float_x,omitempty"`
	PowerTableFloatY         int                          `json:"power_table_float_y,omitempty"`
	PowerTableFloatW         int                          `json:"power_table_float_w,omitempty"`
	PowerTableFloatH         int                          `json:"power_table_float_h,omitempty"`
	PowerTableFloatHasPos    bool                         `json:"power_table_float_has_pos,omitempty"`
	HotkeyTogglePowerTable   string                       `json:"hotkey_toggle_power_table"` // e.g. "Alt+T" or ""
	LabyrinthEnabled         bool                         `json:"labyrinth_enabled"`
	LabyrinthFloatTopmost    bool                         `json:"labyrinth_float_topmost"` // Keep floating labyrinth assistant always on top
	LabyrinthAutoOpen        bool                         `json:"labyrinth_auto_open"`     // Optional: auto-open float window on entering labyrinth / buff selection
	LabyrinthFloatX          int                          `json:"labyrinth_float_x,omitempty"`
	LabyrinthFloatY          int                          `json:"labyrinth_float_y,omitempty"`
	LabyrinthFloatW          int                          `json:"labyrinth_float_w,omitempty"`
	LabyrinthFloatH          int                          `json:"labyrinth_float_h,omitempty"`
	LabyrinthFloatHasPos     bool                         `json:"labyrinth_float_has_pos,omitempty"`
	SpeedDisclaimerAccepted  bool                         `json:"speed_disclaimer_accepted,omitempty"` // User acknowledged risk notice before enabling speed
	SpeedEnabled             bool                         `json:"speed_enabled"`                       // Master toggle for Flash speed control (starts false on cold launch)
	SpeedMultiplier          float64                      `json:"speed_multiplier"`                    // Target multiplier 0.01..256.0 (<1: 0.01 step; >=1: 0.1 step)
	SpeedScope               string                       `json:"speed_scope"`                         // "all" (sync all accounts) | "active" (independent per account)
	SpeedPresets             []float64                    `json:"speed_presets"`                       // User-customizable quick/snap speed gears (ordered by user)
	SpeedPresetHotkeys       bool                         `json:"speed_preset_hotkeys"`                // Enable Alt+1..9 direct speed-preset hotkeys
	SecSpeedOpen             bool                         `json:"sec_speed_open"`                      // Expand/collapse speed slider & presets body in sidebar
	PerfTelemetryEnabled     bool                         `json:"perf_telemetry_enabled"`              // Opt-in troubleshooting performance telemetry (default false)
	PluginAPIEnabled         bool                         `json:"plugin_api_enabled"`                  // Opt-in local read-only Plugin API v1 (default false)
	HotkeyToggleSpeed        string                       `json:"hotkey_toggle_speed"`                 // e.g. "Alt+S" or ""
	HotkeyPrevSession        string                       `json:"hotkey_prev_session"`                 // Optional extra shortcut for previous logged-in account
	HotkeyNextSession        string                       `json:"hotkey_next_session"`                 // Optional extra shortcut for next logged-in account
	ThemeID                  string                       `json:"theme_id"`                            // "light" (default) | "dark" | "custom:<slug>"
	ThemeWallpaperScope      string                       `json:"theme_wallpaper_scope"`               // "global" | "sidebar"
	ThemeWallpaperBlur       int                          `json:"theme_wallpaper_blur"`                // 0..24 px
	ThemeWallpaperDim        int                          `json:"theme_wallpaper_dim"`                 // 0..85 %
	ThemeSurfaceOpacity      int                          `json:"theme_surface_opacity"`               // 35..100 % (when wallpaper is active)
	SidebarModules           map[string]bool              `json:"sidebar_modules,omitempty"`           // Per-module visibility overrides for optional sidebar/toolbar modules
	ProPreferences
	StreamerPreferences
}

// PowerMethodConfig stores either a user-defined shooting method or a user override of a built-in method.
type PowerMethodConfig struct {
	ID       string     `json:"id"`
	Label    string     `json:"label"`
	WindNote string     `json:"wind_note,omitempty"`
	Powers   []*float64 `json:"powers"` // Always length 20 (distances 1..20); nil = inapplicable ("—")
}

func DefaultSpeedPresets() []float64 {
	return []float64{2, 5, 10, 256, 0.5, 0.25}
}

var canonicalPowerMethodOrder = []string{
	"high_lob", "half_lob", "75", "70", "65", "60", "55", "50", "40", "30", "20", "15", "10",
}

var builtinPowerMethodSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(canonicalPowerMethodOrder))
	for _, id := range canonicalPowerMethodOrder {
		m[id] = struct{}{}
	}
	return m
}()

func IsBuiltinPowerMethodID(id string) bool {
	_, ok := builtinPowerMethodSet[strings.ToLower(strings.TrimSpace(id))]
	return ok
}

func DefaultPowerTableMethods() []string {
	return []string{"70", "65", "60", "50", "30", "20"}
}

func truncateRunes(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	return strings.TrimSpace(string(runes[:maxLen]))
}

func sanitizeCustomPowerMethodID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	cleaned := b.String()
	if cleaned == "" {
		return ""
	}
	if !strings.HasPrefix(cleaned, "custom_") {
		cleaned = "custom_" + cleaned
	}
	if len(cleaned) > 40 {
		cleaned = cleaned[:40]
	}
	if IsBuiltinPowerMethodID(cleaned) {
		return ""
	}
	return cleaned
}

func normalizePowerValues(in []*float64) []*float64 {
	out := make([]*float64, 20)
	for i := 0; i < 20 && i < len(in); i++ {
		if in[i] == nil {
			continue
		}
		v := *in[i]
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 100 {
			continue
		}
		r := math.Round(v*100.0) / 100.0
		out[i] = &r
	}
	return out
}

func clonePowerMethodConfig(c PowerMethodConfig) PowerMethodConfig {
	out := PowerMethodConfig{
		ID:       c.ID,
		Label:    c.Label,
		WindNote: c.WindNote,
		Powers:   make([]*float64, len(c.Powers)),
	}
	for i, p := range c.Powers {
		if p != nil {
			v := *p
			out.Powers[i] = &v
		}
	}
	return out
}

// NormalizePowerTableHiddenBuiltins validates and orders soft-deleted built-in method IDs.
func NormalizePowerTableHiddenBuiltins(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	want := make(map[string]struct{}, len(in))
	for _, raw := range in {
		k := strings.ToLower(strings.TrimSpace(raw))
		if IsBuiltinPowerMethodID(k) {
			want[k] = struct{}{}
		}
	}
	if len(want) == 0 {
		return nil
	}
	out := make([]string, 0, len(want))
	for _, id := range canonicalPowerMethodOrder {
		if _, ok := want[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

// NormalizePowerTableOverrides sanitizes user overrides for built-in shooting methods.
func NormalizePowerTableOverrides(in map[string]PowerMethodConfig) map[string]PowerMethodConfig {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]PowerMethodConfig, len(in))
	for rawKey, cfg := range in {
		id := strings.ToLower(strings.TrimSpace(rawKey))
		if id == "" {
			id = strings.ToLower(strings.TrimSpace(cfg.ID))
		}
		if !IsBuiltinPowerMethodID(id) {
			continue
		}
		label := truncateRunes(cfg.Label, 12)
		if label == "" {
			label = id
		}
		out[id] = PowerMethodConfig{
			ID:       id,
			Label:    label,
			WindNote: truncateRunes(cfg.WindNote, 24),
			Powers:   normalizePowerValues(cfg.Powers),
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// NormalizePowerTableCustomMethods validates, deduplicates, and caps user-created custom methods.
func NormalizePowerTableCustomMethods(in []PowerMethodConfig) []PowerMethodConfig {
	if len(in) == 0 {
		return nil
	}
	const maxCustom = 30
	seen := make(map[string]struct{}, len(in))
	out := make([]PowerMethodConfig, 0, min(len(in), maxCustom))
	for idx, cfg := range in {
		if len(out) >= maxCustom {
			break
		}
		id := sanitizeCustomPowerMethodID(cfg.ID)
		if id == "" {
			id = fmt.Sprintf("custom_%d", idx+1)
		}
		if _, dup := seen[id]; dup {
			continue
		}
		label := truncateRunes(cfg.Label, 12)
		if label == "" {
			label = fmt.Sprintf("自定义%d", len(out)+1)
		}
		seen[id] = struct{}{}
		out = append(out, PowerMethodConfig{
			ID:       id,
			Label:    label,
			WindNote: truncateRunes(cfg.WindNote, 24),
			Powers:   normalizePowerValues(cfg.Powers),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// NormalizePowerTableMethodsWithCatalog validates and orders user-selected shooting method IDs
// against visible built-in methods (excluding hiddenBuiltins) plus customMethods.
// Nil input seeds DefaultPowerTableMethods() minus hidden built-ins; an explicit empty slice []string{} is preserved.
func NormalizePowerTableMethodsWithCatalog(in, hiddenBuiltins []string, customMethods []PowerMethodConfig) []string {
	hiddenSet := make(map[string]struct{}, len(hiddenBuiltins))
	for _, id := range hiddenBuiltins {
		hiddenSet[id] = struct{}{}
	}
	if in == nil {
		out := make([]string, 0, len(DefaultPowerTableMethods()))
		for _, id := range DefaultPowerTableMethods() {
			if _, hidden := hiddenSet[id]; !hidden {
				out = append(out, id)
			}
		}
		return out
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
		if _, hidden := hiddenSet[id]; hidden {
			continue
		}
		if _, ok := want[id]; ok {
			out = append(out, id)
		}
	}
	for _, cm := range customMethods {
		if _, ok := want[cm.ID]; ok {
			out = append(out, cm.ID)
		}
	}
	return out
}

// NormalizePowerTableMethods validates and orders user-selected built-in shooting method IDs.
// Nil input seeds DefaultPowerTableMethods(); an explicit empty slice []string{} is preserved.
func NormalizePowerTableMethods(in []string) []string {
	return NormalizePowerTableMethodsWithCatalog(in, nil, nil)
}

func DefaultPreferences() Preferences {
	home := "sidebar"
	if goruntime.GOOS == "darwin" {
		home = "launchpad" // macOS still uses the pre-login grid and a shared stage.
	}
	return Preferences{
		FlashQuality:           "high",
		LoadingAccelMode:       "fast",
		BackgroundSyncMode:     "smart",
		SpeedBattleSync:        true,
		BackgroundCapture:      false,
		LiveCaptureEnabled:     false,
		LiveCaptureResolution:  "1000x600",
		LiveCaptureCursor:      true,
		LiveCaptureBackdrop:    false,
		LiveCaptureCompat:      false,
		FontEnhance:            true,
		WindowPreset:           "medium",
		WindowWidth:            1498,
		WindowHeight:           750,
		WindowMaximized:        false,
		LockStageAspect:        false,
		SidebarWidth:           244,
		SidebarCollapsed:       false,
		HomeLayout:             home,
		AccountViewMode:        "all",
		CloseAction:            "ask",
		ActivePaneHeight:       164,
		SecActiveOpen:          true,
		SecExplorerOpen:        true,
		GlobalMute:             false,
		AudioFollow:            true,
		TurnAlertEnabled:       true,
		TurnAlertSound:         true,
		ChatAlertEnabled:       true,
		ChatAlertDirection:     "auto",
		ChatAlertStyle:         "native",
		ChatAlertWidth:         236,
		ChatAlertOpacity:       92,
		ChatAlertBlur:          12,
		ChatAlertContrast:      100,
		ChatAlertDurationSec:   7,
		ChatAlertClickMode:     "switch",
		ChatAlertIncludeRoom:   false,
		ChatAlertIncludeGuild:  false,
		ChatAlertCustomCSS:     "",
		RulerEnabled:           false,
		GuidesEnabled:          false,
		GuidesShowLabels:       true,
		GuidesColor:            "#00E5FF",
		GuidesOpacity:          65,
		HotkeyToggleGuides:     "Alt+G",
		HeightGuidesEnabled:    false,
		HeightGuidesDivisions:  3,
		PowerTableEnabled:      false,
		PowerTableMode:         "dock",
		PowerTableMethods:      DefaultPowerTableMethods(),
		PowerTableShowNotes:    true,
		PowerTableFloatTopmost: true,
		PowerTableFloatLayout:  "split",
		HotkeyTogglePowerTable: "Alt+T",
		LabyrinthEnabled:       false,
		LabyrinthFloatTopmost:  true,
		LabyrinthAutoOpen:      false,
		SpeedEnabled:           false,
		SpeedMultiplier:        2.0,
		SpeedScope:             "all",
		SpeedPresets:           DefaultSpeedPresets(),
		SpeedPresetHotkeys:     true,
		SecSpeedOpen:           true,
		PerfTelemetryEnabled:   false,
		HotkeyToggleSpeed:      "Alt+S",
		HotkeyPrevSession:      "",
		HotkeyNextSession:      "",
		ThemeID:                "light",
		ThemeWallpaperScope:    "global",
		ThemeWallpaperBlur:     0,
		ThemeWallpaperDim:      25,
		ThemeSurfaceOpacity:    86,
		ProPreferences:         defaultProPreferences(),
		StreamerPreferences:    defaultStreamerPreferences(),
	}
}

type storeFile struct {
	Version               int                 `json:"version"`
	WorkbenchModes        bool                `json:"workbench_modes,omitempty"`
	BgSyncDefaultMigrated bool                `json:"bg_sync_default_migrated,omitempty"`
	DefaultGroupsSeeded   bool                `json:"default_groups_seeded,omitempty"`
	SeededChannels        []string            `json:"seeded_channels,omitempty"`
	GuidesHotkeyMask      int                 `json:"guides_hotkey_mask,omitempty"` // bit 1 = horizontal distance, bit 2 = vertical height
	Groups                []Group             `json:"groups"`
	Teams                 []Team              `json:"teams"`
	Credentials           []ChannelCredential `json:"credentials,omitempty"`
	Accounts              []AccountRecord     `json:"accounts"`
	Preferences           Preferences         `json:"preferences"`
	ProStoreFields
}

// BatchAccountInput represents a single account row submitted in a batch import request.
type BatchAccountInput struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Remark   string `json:"remark"`
}

// ChannelImportItem represents an existing same-channel account to link into another group/server.
type ChannelImportItem struct {
	Username string `json:"username"`
	Remark   string `json:"remark"`
}

// ChannelImportResult reports how many same-channel accounts were linked vs skipped.
type ChannelImportResult struct {
	GroupID  string        `json:"group_id"`
	Imported int           `json:"imported"`
	Skipped  int           `json:"skipped"`
	Accounts []AccountView `json:"accounts"`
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
	CatalogRev  uint64                         `json:"catalog_rev"`
	Groups      []Group                        `json:"groups"`
	Teams       []Team                         `json:"teams"`
	Accounts    []AccountView                  `json:"accounts"`
	Servers     []protocol.ClassicServerOption `json:"servers"`
	Channels    []protocol.ChannelOption       `json:"channels"`
	Preferences Preferences                    `json:"preferences"`
}

// Store manages thread-safe persisted groups, shared per-channel encrypted credentials, accounts, and user preferences.
type Store struct {
	path       string
	mu         sync.RWMutex
	data       storeFile
	unknown    unknownStoreFields
	credByKey  map[string]string // credKey(channel, username) -> DPAPI base64 ciphertext
	catalogRev uint64
}

func credKey(channel, username string) string {
	return protocol.NormalizeChannelID(channel) + "\x00" + strings.ToLower(strings.TrimSpace(username))
}

// encryptSecretsConcurrent encrypts unique plaintext passwords via Windows DPAPI outside the store mutex.
func encryptSecretsConcurrent(plainByKey map[string]string) (map[string]string, error) {
	if len(plainByKey) == 0 {
		return nil, nil
	}
	type job struct {
		key   string
		plain string
	}
	jobs := make([]job, 0, len(plainByKey))
	for k, p := range plainByKey {
		if p != "" {
			jobs = append(jobs, job{key: k, plain: p})
		}
	}
	if len(jobs) == 0 {
		return nil, nil
	}
	if len(jobs) == 1 {
		enc, err := ProtectSecret(jobs[0].plain)
		if err != nil {
			return nil, err
		}
		return map[string]string{jobs[0].key: enc}, nil
	}

	workers := goruntime.NumCPU()
	if workers < 2 {
		workers = 2
	}
	if workers > 8 {
		workers = 8
	}
	if workers > len(jobs) {
		workers = len(jobs)
	}

	jobCh := make(chan job, len(jobs))
	for _, j := range jobs {
		jobCh <- j
	}
	close(jobCh)

	var (
		resMu    sync.Mutex
		firstErr error
		out      = make(map[string]string, len(jobs))
		wg       sync.WaitGroup
	)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				resMu.Lock()
				hasErr := firstErr != nil
				resMu.Unlock()
				if hasErr {
					return
				}
				enc, err := ProtectSecret(j.plain)
				resMu.Lock()
				if err != nil {
					if firstErr == nil {
						firstErr = err
					}
				} else {
					out[j.key] = enc
				}
				resMu.Unlock()
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return out, nil
}

const currentStoreVersion = 4

func init() {
	appruntime.RegisterStoreValidator(ValidateStoreBytes)
}

// ValidateStoreBytes performs a strict read-only validation using the exact same storeFile schema
// that OpenStore decodes, without ever mutating disk or triggering version migration saves.
func ValidateStoreBytes(raw []byte) error {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return fmt.Errorf("JSON 格式损坏: %w", err)
	}
	if top == nil {
		return errors.New("JSON 顶层不能为空值")
	}
	// Reject explicit JSON null on structural collection/object fields so files like {"accounts":null}
	// cannot be mistaken for a valid store and silently rewritten by OpenStore.
	for _, key := range []string{"groups", "accounts", "teams", "credentials", "preferences"} {
		if v, ok := top[key]; ok && strings.TrimSpace(string(v)) == "null" {
			return fmt.Errorf("%s 字段不能为 null", key)
		}
	}
	hasCoreField := false
	for _, key := range []string{"accounts", "groups", "preferences"} {
		if _, ok := top[key]; ok {
			hasCoreField = true
			break
		}
	}
	if !hasCoreField {
		return errors.New("缺少 DDT Hub 核心账号或配置字段")
	}
	if _, hasVersion := top["version"]; !hasVersion {
		return errors.New("缺少 DDT Hub 账号配置版本字段 (version)")
	}
	f := storeFile{Preferences: DefaultPreferences()}
	if err := json.Unmarshal(raw, &f); err != nil {
		return fmt.Errorf("账号配置结构不兼容: %w", err)
	}
	if f.Version < 1 || f.Version > currentStoreVersion {
		return fmt.Errorf("不支持的账号配置版本 v%d（当前支持 v1–v%d）", f.Version, currentStoreVersion)
	}
	return nil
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
	s := &Store{
		path:       path,
		credByKey:  make(map[string]string),
		catalogRev: 1,
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) Path() string { return s.path }

// CatalogRev changes when server groups, teams or accounts change.
func (s *Store) CatalogRev() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.catalogRev
}

func (s *Store) load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.credByKey = make(map[string]string)

	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.data = storeFile{
				Version:               4,
				WorkbenchModes:        goruntime.GOOS != "darwin",
				BgSyncDefaultMigrated: true,
				DefaultGroupsSeeded:   true,
				SeededChannels:        []string{protocol.Channel7RoadClassic, protocol.ChannelQQGameClassic, protocol.Channel4399Classic},
				Groups:                buildDefaultGroups(),
				Teams:                 []Team{},
				Credentials:           []ChannelCredential{},
				Accounts:              []AccountRecord{},
				Preferences:           DefaultPreferences(),
			}
			s.catalogRev = 1
			return s.saveLocked()
		}
		return fmt.Errorf("read store: %w", err)
	}

	// Pre-populate defaults so existing store.json files missing new boolean keys (e.g. font_enhance)
	// cleanly inherit their intended defaults (font_enhance=true, flash_quality="high").
	f := storeFile{Preferences: DefaultPreferences()}
	if err := json.Unmarshal(raw, &f); err != nil {
		return fmt.Errorf("parse store json: %w", err)
	}
	s.unknown = captureUnknownStoreFields(raw)
	needsMigrationSave := false
	if f.Version < 4 {
		// One-time v4 performance migration: migrate existing "best" configs (forced per-frame animated
		// bitmap resampling, heavy CPU with negligible visual gain on bitmap-based assets) to "high"
		// (4x4 vector AA + static bitmap smoothing). Users who explicitly re-select "best" after v4
		// keep their choice permanently.
		if strings.EqualFold(strings.TrimSpace(f.Preferences.FlashQuality), "best") {
			f.Preferences.FlashQuality = "high"
		}
		f.Version = 4
		needsMigrationSave = true
	}
	if !f.WorkbenchModes && goruntime.GOOS != "darwin" {
		// The old "launchpad" selected the pre-login screen only. Both legacy
		// modes shared a single game stage once logged in. Keep that behavior
		// unless the user explicitly selects independent windows after upgrade.
		f.Preferences.HomeLayout = "sidebar"
		f.WorkbenchModes = true
		needsMigrationSave = true
	}
	if !f.BgSyncDefaultMigrated {
		// One-time default promotion: legacy installs inherited background_sync_mode="off",
		// causing multi-account background sessions to stall during rooms/battles.
		// Promote legacy "off" to "smart" once; users who explicitly switch back to "off" afterwards keep it.
		if strings.EqualFold(strings.TrimSpace(f.Preferences.BackgroundSyncMode), "off") {
			f.Preferences.BackgroundSyncMode = "smart"
		}
		f.BgSyncDefaultMigrated = true
		needsMigrationSave = true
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
	if f.Teams == nil {
		f.Teams = []Team{}
	}
	if pruneTeamMembers(f.Teams, f.Accounts) {
		// An older build may have removed accounts while preserving teams as
		// unknown fields. Repair dangling references before sending a snapshot.
		needsMigrationSave = true
	}
	for _, c := range f.Credentials {
		if strings.TrimSpace(c.Username) == "" || c.EncryptedPassword == "" {
			continue
		}
		s.credByKey[credKey(c.Channel, c.Username)] = c.EncryptedPassword
	}
	for i := range f.Accounts {
		if gCh, ok := grpChannels[f.Accounts[i].GroupID]; ok {
			f.Accounts[i].Channel = gCh
		} else {
			f.Accounts[i].Channel = protocol.NormalizeChannelID(f.Accounts[i].Channel)
		}
		if f.Accounts[i].EncryptedPassword != "" {
			k := credKey(f.Accounts[i].Channel, f.Accounts[i].Username)
			if s.credByKey[k] == "" {
				s.credByKey[k] = f.Accounts[i].EncryptedPassword
			}
			f.Accounts[i].EncryptedPassword = ""
			needsMigrationSave = true
		}
	}
	seededNow := needsMigrationSave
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
	s.syncCredentialsSliceLocked()
	s.catalogRev = 1
	if seededNow {
		return s.saveLocked()
	}
	return nil
}

// syncCredentialsSliceLocked garbage-collects unreferenced channel credentials and materializes
// a deterministic sorted slice in s.data.Credentials for atomic JSON persistence.
func (s *Store) syncCredentialsSliceLocked() {
	type credMeta struct {
		channel  string
		username string
	}
	active := make(map[string]credMeta, len(s.data.Accounts))
	for _, a := range s.data.Accounts {
		u := strings.TrimSpace(a.Username)
		if u == "" {
			continue
		}
		ch := protocol.NormalizeChannelID(a.Channel)
		k := credKey(ch, u)
		if _, exists := active[k]; !exists {
			active[k] = credMeta{channel: ch, username: u}
		}
	}
	for k := range s.credByKey {
		if _, ok := active[k]; !ok {
			delete(s.credByKey, k)
		}
	}
	creds := make([]ChannelCredential, 0, len(s.credByKey))
	for k, enc := range s.credByKey {
		if enc == "" {
			continue
		}
		meta := active[k]
		creds = append(creds, ChannelCredential{
			Channel:           meta.channel,
			Username:          meta.username,
			EncryptedPassword: enc,
		})
	}
	sort.Slice(creds, func(i, j int) bool {
		if creds[i].Channel != creds[j].Channel {
			return creds[i].Channel < creds[j].Channel
		}
		return strings.ToLower(creds[i].Username) < strings.ToLower(creds[j].Username)
	})
	s.data.Credentials = creds
}

func (s *Store) hasPasswordLocked(channel, username string) bool {
	return s.credByKey[credKey(channel, username)] != ""
}

const (
	// MinSavedWindowWidthDIP and MinSavedWindowHeightDIP guard persisted logical DIP bounds
	// against corrupt/zero values while allowing compact shrunk main windows to be restored.
	MinSavedWindowWidthDIP  = 360
	MinSavedWindowHeightDIP = 192
)

func normalizePreferences(p Preferences) Preferences {
	def := DefaultPreferences()
	switch strings.ToLower(strings.TrimSpace(p.FlashQuality)) {
	case "low", "medium", "high", "best":
		p.FlashQuality = strings.ToLower(strings.TrimSpace(p.FlashQuality))
	default:
		p.FlashQuality = def.FlashQuality
	}
	p.LoadingAccelMode = NormalizeLoadingAccelMode(p.LoadingAccelMode)
	p.BackgroundSyncMode = NormalizeBackgroundSyncMode(p.BackgroundSyncMode)
	switch strings.ToLower(strings.TrimSpace(p.LiveCaptureResolution)) {
	case "1000x600", "1250x750", "1500x900":
		p.LiveCaptureResolution = strings.ToLower(strings.TrimSpace(p.LiveCaptureResolution))
	default:
		p.LiveCaptureResolution = def.LiveCaptureResolution
	}
	p.FlashOCXPath = strings.TrimSpace(p.FlashOCXPath)
	if strings.EqualFold(p.FlashOCXPath, "auto") {
		p.FlashOCXPath = ""
	}
	if p.WindowPreset == "" {
		p.WindowPreset = def.WindowPreset
	}
	if p.WindowWidth < MinSavedWindowWidthDIP {
		p.WindowWidth = def.WindowWidth
	}
	if p.WindowHeight < MinSavedWindowHeightDIP {
		p.WindowHeight = def.WindowHeight
	}
	if p.SidebarWidth < 175 || p.SidebarWidth > 420 {
		p.SidebarWidth = def.SidebarWidth
	}
	p.HomeLayout = NormalizeHomeLayout(p.HomeLayout)
	p.AccountViewMode = NormalizeAccountViewMode(p.AccountViewMode)
	p.CloseAction = NormalizeCloseAction(p.CloseAction)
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
	p.PowerTableHiddenBuiltins = NormalizePowerTableHiddenBuiltins(p.PowerTableHiddenBuiltins)
	p.PowerTableOverrides = NormalizePowerTableOverrides(p.PowerTableOverrides)
	p.PowerTableCustomMethods = NormalizePowerTableCustomMethods(p.PowerTableCustomMethods)
	p.PowerTableMethods = NormalizePowerTableMethodsWithCatalog(p.PowerTableMethods, p.PowerTableHiddenBuiltins, p.PowerTableCustomMethods)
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
	p.SidebarModules = NormalizeSidebarModules(p.SidebarModules)
	p = normalizeChatAlertPreferences(p, def)
	return normalizeStreamerPreferences(normalizeProPreferences(p))
}

func normalizeChatAlertPreferences(p, def Preferences) Preferences {
	switch strings.ToLower(strings.TrimSpace(p.ChatAlertDirection)) {
	case "auto", "right", "left":
		p.ChatAlertDirection = strings.ToLower(strings.TrimSpace(p.ChatAlertDirection))
	default:
		p.ChatAlertDirection = def.ChatAlertDirection
	}
	switch strings.ToLower(strings.TrimSpace(p.ChatAlertStyle)) {
	case "native", "graphite", "slim", "fluent":
		p.ChatAlertStyle = strings.ToLower(strings.TrimSpace(p.ChatAlertStyle))
	default:
		p.ChatAlertStyle = def.ChatAlertStyle
	}
	if p.ChatAlertWidth <= 0 {
		p.ChatAlertWidth = def.ChatAlertWidth
	} else if p.ChatAlertWidth < 180 {
		p.ChatAlertWidth = 180
	} else if p.ChatAlertWidth > 360 {
		p.ChatAlertWidth = 360
	}
	if p.ChatAlertOpacity <= 0 {
		p.ChatAlertOpacity = def.ChatAlertOpacity
	} else if p.ChatAlertOpacity < 45 {
		p.ChatAlertOpacity = 45
	} else if p.ChatAlertOpacity > 100 {
		p.ChatAlertOpacity = 100
	}
	if p.ChatAlertBlur < 0 {
		p.ChatAlertBlur = 0
	} else if p.ChatAlertBlur > 18 {
		p.ChatAlertBlur = 18
	}
	if p.ChatAlertContrast <= 0 {
		p.ChatAlertContrast = def.ChatAlertContrast
	} else if p.ChatAlertContrast < 90 {
		p.ChatAlertContrast = 90
	} else if p.ChatAlertContrast > 130 {
		p.ChatAlertContrast = 130
	}
	if p.ChatAlertDurationSec < 0 {
		p.ChatAlertDurationSec = 0
	} else if p.ChatAlertDurationSec > 0 && p.ChatAlertDurationSec < 3 {
		p.ChatAlertDurationSec = 3
	} else if p.ChatAlertDurationSec > 30 {
		p.ChatAlertDurationSec = 30
	}
	switch strings.ToLower(strings.TrimSpace(p.ChatAlertClickMode)) {
	case "passthrough":
		p.ChatAlertClickMode = "passthrough"
	default:
		p.ChatAlertClickMode = "switch"
	}
	p.ChatAlertCustomCSS = strings.TrimSpace(p.ChatAlertCustomCSS)
	if len(p.ChatAlertCustomCSS) > 64*1024 {
		p.ChatAlertCustomCSS = p.ChatAlertCustomCSS[:64*1024]
	}
	return p
}

// NormalizeSidebarModules cleans and bounds the optional workbench module visibility map.
// Only lowercase ASCII identifier keys ([a-z0-9_-], max 40 chars, up to 64 entries) are kept.
func NormalizeSidebarModules(in map[string]bool) map[string]bool {
	if len(in) == 0 {
		return nil
	}
	const maxEntries = 64
	keys := make([]string, 0, len(in))
	cleaned := make(map[string]bool, len(in))
	for rawKey, val := range in {
		k := strings.ToLower(strings.TrimSpace(rawKey))
		if !isValidSidebarModuleKey(k) {
			continue
		}
		if _, dup := cleaned[k]; !dup {
			keys = append(keys, k)
		}
		cleaned[k] = val
	}
	if len(cleaned) == 0 {
		return nil
	}
	if len(keys) <= maxEntries {
		return cleaned
	}
	sort.Strings(keys)
	bounded := make(map[string]bool, maxEntries)
	for _, k := range keys[:maxEntries] {
		bounded[k] = cleaned[k]
	}
	return bounded
}

func isValidSidebarModuleKey(k string) bool {
	if len(k) == 0 || len(k) > 40 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func clonePreferences(p Preferences) Preferences {
	p.SpeedPresets = append([]float64(nil), p.SpeedPresets...)
	p.PowerTableMethods = slices.Clone(p.PowerTableMethods)
	if len(p.PowerTableHiddenBuiltins) > 0 {
		p.PowerTableHiddenBuiltins = append([]string(nil), p.PowerTableHiddenBuiltins...)
	} else {
		p.PowerTableHiddenBuiltins = nil
	}
	if len(p.PowerTableOverrides) > 0 {
		cp := make(map[string]PowerMethodConfig, len(p.PowerTableOverrides))
		for k, v := range p.PowerTableOverrides {
			cp[k] = clonePowerMethodConfig(v)
		}
		p.PowerTableOverrides = cp
	} else {
		p.PowerTableOverrides = nil
	}
	if len(p.PowerTableCustomMethods) > 0 {
		cp := make([]PowerMethodConfig, len(p.PowerTableCustomMethods))
		for i, v := range p.PowerTableCustomMethods {
			cp[i] = clonePowerMethodConfig(v)
		}
		p.PowerTableCustomMethods = cp
	} else {
		p.PowerTableCustomMethods = nil
	}
	if len(p.SidebarModules) > 0 {
		cp := make(map[string]bool, len(p.SidebarModules))
		for k, v := range p.SidebarModules {
			cp[k] = v
		}
		p.SidebarModules = cp
	} else {
		p.SidebarModules = nil
	}
	return cloneStreamerPreferences(cloneProPreferences(p))
}

// NormalizeHomeLayout normalizes the persistent workbench mode.
func NormalizeHomeLayout(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), "launchpad") {
		return "launchpad"
	}
	return "sidebar"
}

func NormalizeAccountViewMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), "teams") {
		return "teams"
	}
	return "all"
}

// NormalizeCloseAction normalizes the main window close button behavior ("ask" | "tray" | "exit").
func NormalizeCloseAction(action string) string {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "tray":
		return "tray"
	case "exit":
		return "exit"
	default:
		return "ask"
	}
}

// NormalizeLoadingAccelMode normalizes the 3-tier login loading acceleration mode ("standard" | "fast" | "turbo").
func NormalizeLoadingAccelMode(mode string) string {
	return loading.For(mode).Mode
}

// NormalizeBackgroundSyncMode normalizes the 3-tier background sync mode ("off" | "smart" | "always").
func NormalizeBackgroundSyncMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "off":
		return "off"
	case "always":
		return "always"
	default:
		return "smart"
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

// NormalizeSpeedPresets cleans, deduplicates (keeping first-seen user order), and bounds user custom speed presets (1..9 items).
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
	buf, err := marshalStoreFileWithUnknown(s.data, s.unknown, len(s.data.Accounts) >= 200)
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
			ID:                   a.ID,
			GroupID:              a.GroupID,
			Channel:              ch,
			Username:             a.Username,
			HasPassword:          s.hasPasswordLocked(ch, a.Username),
			HasSecondaryPassword: a.EncryptedSecondaryPassword != "",
			Remark:               a.Remark,
			RoleID:               a.RoleID,
			RoleNick:             a.RoleNick,
			RoleGrade:            a.RoleGrade,
			RoleFightPower:       a.RoleFightPower,
			LastLoginAt:          a.LastLoginAt,
			SortOrder:            a.SortOrder,
		}
	}
	sort.SliceStable(accs, func(i, j int) bool {
		return accs[i].SortOrder < accs[j].SortOrder
	})

	prefsCopy := clonePreferences(s.data.Preferences)

	return Snapshot{
		CatalogRev:  s.catalogRev,
		Groups:      groups,
		Teams:       cloneTeams(s.data.Teams),
		Accounts:    accs,
		Servers:     protocol.MergedClassicServers(),
		Channels:    protocol.SupportedChannels(),
		Preferences: prefsCopy,
	}
}

// LiteSnapshot holds the compact metadata needed for SSE delta/lite broadcasts without
// deep-copying or sorting all groups and accounts on every live session/battle tick.
type LiteSnapshot struct {
	CatalogRev   uint64
	GroupCount   int
	AccountCount int
	Servers      []protocol.ClassicServerOption
	Channels     []protocol.ChannelOption
	Preferences  Preferences
}

func (s *Store) LiteSnapshot() LiteSnapshot {
	s.mu.RLock()
	rev := s.catalogRev
	grpCnt := len(s.data.Groups)
	accCnt := len(s.data.Accounts)
	prefsCopy := clonePreferences(s.data.Preferences)
	s.mu.RUnlock()

	return LiteSnapshot{
		CatalogRev:   rev,
		GroupCount:   grpCnt,
		AccountCount: accCnt,
		Servers:      protocol.MergedClassicServers(),
		Channels:     protocol.SupportedChannels(),
		Preferences:  prefsCopy,
	}
}

func (s *Store) Preferences() Preferences {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return clonePreferences(s.data.Preferences)
}

// CaptureFlags returns LiveCaptureEnabled and BackgroundCapture under a read lock with zero heap allocations.
func (s *Store) CaptureFlags() (liveCapture, bgCapture bool) {
	s.mu.RLock()
	liveCapture = s.data.Preferences.LiveCaptureEnabled
	bgCapture = s.data.Preferences.BackgroundCapture
	s.mu.RUnlock()
	return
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
	p := clonePreferences(s.data.Preferences)
	fn(&p)
	p = normalizePreferences(p)
	s.data.Preferences = p
	if mask := guideMask(p); mask != 0 {
		s.data.GuidesHotkeyMask = mask
	}
	if err := s.saveLocked(); err != nil {
		return clonePreferences(p), err
	}
	return clonePreferences(p), nil
}

// ToggleGuidesByHotkey acts as a master switch for all battle guide overlays (horizontal distance and/or
// vertical height-difference guides): if any guide type is enabled, it remembers the active combination and
// hides all guides; if all are off, it restores the remembered combination (defaulting to horizontal guides).
func (s *Store) ToggleGuidesByHotkey() (Preferences, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := clonePreferences(s.data.Preferences)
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
		return clonePreferences(p), err
	}
	return clonePreferences(p), nil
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
	s.catalogRev++
	if err := s.saveLocked(); err != nil {
		return Group{}, err
	}
	return grp, nil
}

// SetAllGroupsCollapsed sets Collapsed on every group in a single atomic disk write.
func (s *Store) SetAllGroupsCollapsed(collapsed bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for i := range s.data.Groups {
		if s.data.Groups[i].Collapsed != collapsed {
			s.data.Groups[i].Collapsed = collapsed
			changed = true
		}
	}
	if !changed {
		return nil
	}
	s.catalogRev++
	return s.saveLocked()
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
		oldChannel := protocol.NormalizeChannelID(s.data.Groups[i].Channel)
		oldServerKey := s.data.Groups[i].ServerKey
		targetChannel := oldChannel
		channelChanged := false
		if strings.TrimSpace(channel) != "" {
			chOpt, ok := protocol.ResolveChannel(channel)
			if !ok {
				return Group{}, fmt.Errorf("不支持的渠道: %q", channel)
			}
			if chOpt.ID != targetChannel {
				if !chOpt.PasswordOptional {
					for _, a := range s.data.Accounts {
						if a.GroupID == id && !s.hasPasswordLocked(oldChannel, a.Username) && !s.hasPasswordLocked(chOpt.ID, a.Username) {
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
					u := s.data.Accounts[j].Username
					if !s.hasPasswordLocked(targetChannel, u) {
						if enc := s.credByKey[credKey(oldChannel, u)]; enc != "" {
							s.credByKey[credKey(targetChannel, u)] = enc
						}
					}
					s.data.Accounts[j].Channel = targetChannel
				}
			}
			s.syncCredentialsSliceLocked()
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
		if channelChanged || s.data.Groups[i].ServerKey != oldServerKey {
			var movedNon7Road []string
			for j := range s.data.Accounts {
				if s.data.Accounts[j].GroupID == id {
					s.data.Accounts[j].RoleID = ""
					s.data.Accounts[j].RoleNick = ""
					s.data.Accounts[j].RoleGrade = 0
					s.data.Accounts[j].RoleFightPower = 0
					if targetChannel != protocol.Channel7RoadClassic {
						movedNon7Road = append(movedNon7Road, s.data.Accounts[j].ID)
					}
				}
			}
			if len(movedNon7Road) > 0 {
				s.pruneRemovedAccountsProLocked(movedNon7Road...)
			}
		}
		s.catalogRev++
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
	var removedIDs []string
	for _, a := range s.data.Accounts {
		if a.GroupID != id {
			kept = append(kept, a)
		} else {
			removedIDs = append(removedIDs, a.ID)
		}
	}
	s.data.Accounts = kept
	if len(removedIDs) > 0 {
		pruneTeamMembers(s.data.Teams, s.data.Accounts)
		s.pruneRemovedAccountsProLocked(removedIDs...)
		s.unknown.pruneAccounts(removedIDs...)
	}
	s.unknown.pruneGroup(id)
	s.syncCredentialsSliceLocked()
	s.catalogRev++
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
	s.catalogRev++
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
	s.catalogRev++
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
	return s.CreateAccountFull(groupID, channel, serverKey, username, password, remark, "")
}

func (s *Store) CreateAccountFull(groupID, channel, serverKey, username, password, remark, secondaryPassword string) (AccountView, error) {
	username = strings.TrimSpace(username)
	remark = strings.TrimSpace(remark)
	secondaryPassword = strings.TrimSpace(secondaryPassword)
	if username == "" {
		return AccountView{}, errors.New("账号不能为空")
	}

	var enc string
	var encSec string
	var err error
	if password != "" {
		enc, err = ProtectSecret(password)
		if err != nil {
			return AccountView{}, fmt.Errorf("加密密码失败: %w", err)
		}
	}
	if secondaryPassword != "" {
		encSec, err = ProtectSecret(secondaryPassword)
		if err != nil {
			return AccountView{}, fmt.Errorf("加密二级密码失败: %w", err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	resolvedGroupID, resolvedChannel, err := s.ensureGroupLocked(groupID, channel, serverKey)
	if err != nil {
		return AccountView{}, err
	}
	chOpt, ok := protocol.ResolveChannel(resolvedChannel)
	k := credKey(resolvedChannel, username)
	if enc == "" && !s.hasPasswordLocked(resolvedChannel, username) && (!ok || !chOpt.PasswordOptional) {
		return AccountView{}, errors.New("密码不能为空")
	}
	if enc != "" {
		s.credByKey[k] = enc
	}
	maxOrd := 0
	for _, a := range s.data.Accounts {
		if a.SortOrder > maxOrd {
			maxOrd = a.SortOrder
		}
	}
	rec := AccountRecord{
		ID:                         newID("acc"),
		GroupID:                    resolvedGroupID,
		Channel:                    resolvedChannel,
		Username:                   username,
		EncryptedSecondaryPassword: encSec,
		Remark:                     remark,
		SortOrder:                  maxOrd + 1,
	}
	s.data.Accounts = append(s.data.Accounts, rec)
	s.syncCredentialsSliceLocked()
	s.catalogRev++
	if err := s.saveLocked(); err != nil {
		return AccountView{}, err
	}
	return AccountView{
		ID:                   rec.ID,
		GroupID:              rec.GroupID,
		Channel:              rec.Channel,
		Username:             rec.Username,
		HasPassword:          s.hasPasswordLocked(resolvedChannel, rec.Username),
		HasSecondaryPassword: rec.EncryptedSecondaryPassword != "",
		Remark:               rec.Remark,
		SortOrder:            rec.SortOrder,
	}, nil
}

func (s *Store) BatchCreateAccounts(groupID, serverKey string, items []BatchAccountInput) ([]AccountView, error) {
	return s.BatchCreateAccountsWithChannel(groupID, "", serverKey, items)
}

func (s *Store) BatchCreateAccountsWithChannel(groupID, channel, serverKey string, items []BatchAccountInput) ([]AccountView, error) {
	if len(items) == 0 {
		return nil, errors.New("未提供待导入的账号")
	}

	// Pre-validate basic shape and collect unique plaintext passwords to encrypt outside the store mutex.
	type cleanedItem struct {
		username string
		password string
		remark   string
	}
	cleaned := make([]cleanedItem, 0, len(items))
	uniquePlain := make(map[string]string, len(items))
	for i, it := range items {
		u := strings.TrimSpace(it.Username)
		r := strings.TrimSpace(it.Remark)
		if u == "" {
			return nil, fmt.Errorf("第 %d 条账号缺少用户名", i+1)
		}
		cleaned = append(cleaned, cleanedItem{username: u, password: it.Password, remark: r})
		if it.Password != "" {
			uniquePlain[strings.ToLower(u)] = it.Password
		}
	}

	encByLowerUser, err := encryptSecretsConcurrent(uniquePlain)
	if err != nil {
		return nil, fmt.Errorf("加密密码失败: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	resolvedGroupID, resolvedChannel, err := s.ensureGroupLocked(groupID, channel, serverKey)
	if err != nil {
		return nil, err
	}
	chOpt, ok := protocol.ResolveChannel(resolvedChannel)
	pwdOptional := ok && chOpt.PasswordOptional

	// Validate password presence (allowing reuse of already-stored same-channel credentials or earlier batch rows).
	for i, it := range cleaned {
		lu := strings.ToLower(it.username)
		hasPwd := encByLowerUser[lu] != "" || s.hasPasswordLocked(resolvedChannel, it.username)
		if !hasPwd && !pwdOptional {
			return nil, fmt.Errorf("第 %d 条账号缺少用户名或密码", i+1)
		}
	}

	for lu, enc := range encByLowerUser {
		if enc != "" {
			s.credByKey[credKey(resolvedChannel, lu)] = enc
		}
	}

	maxOrd := 0
	for _, a := range s.data.Accounts {
		if a.SortOrder > maxOrd {
			maxOrd = a.SortOrder
		}
	}
	views := make([]AccountView, 0, len(cleaned))
	for _, it := range cleaned {
		maxOrd++
		rec := AccountRecord{
			ID:        newID("acc"),
			GroupID:   resolvedGroupID,
			Channel:   resolvedChannel,
			Username:  it.username,
			Remark:    it.remark,
			SortOrder: maxOrd,
		}
		s.data.Accounts = append(s.data.Accounts, rec)
		views = append(views, AccountView{
			ID:          rec.ID,
			GroupID:     rec.GroupID,
			Channel:     rec.Channel,
			Username:    rec.Username,
			HasPassword: s.hasPasswordLocked(resolvedChannel, rec.Username),
			Remark:      rec.Remark,
			SortOrder:   rec.SortOrder,
		})
	}
	s.syncCredentialsSliceLocked()
	s.catalogRev++
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return views, nil
}

// ImportAccountsFromChannel links existing same-channel accounts into target group/server
// without re-entering or re-encrypting passwords, optionally skipping accounts already in target group.
func (s *Store) ImportAccountsFromChannel(groupID, channel, serverKey string, items []ChannelImportItem, skipExisting bool) (*ChannelImportResult, error) {
	if len(items) == 0 {
		return nil, errors.New("未选择要导入的同渠道账号")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	resolvedGroupID, resolvedChannel, err := s.ensureGroupLocked(groupID, channel, serverKey)
	if err != nil {
		return nil, err
	}
	chOpt, ok := protocol.ResolveChannel(resolvedChannel)
	pwdOptional := ok && chOpt.PasswordOptional

	// Index existing accounts in this channel (to verify membership) and in the target group (for dedup).
	knownInChannel := make(map[string]string)
	inTargetGroup := make(map[string]bool)
	maxOrd := 0
	for _, a := range s.data.Accounts {
		if a.SortOrder > maxOrd {
			maxOrd = a.SortOrder
		}
		aCh := protocol.NormalizeChannelID(a.Channel)
		if g, gok := s.findGroupLocked(a.GroupID); gok {
			aCh = protocol.NormalizeChannelID(g.Channel)
		}
		lu := strings.ToLower(strings.TrimSpace(a.Username))
		if aCh == resolvedChannel && lu != "" {
			if _, exists := knownInChannel[lu]; !exists {
				knownInChannel[lu] = a.Username
			}
		}
		if a.GroupID == resolvedGroupID && lu != "" {
			inTargetGroup[lu] = true
		}
	}

	seenInput := make(map[string]bool, len(items))
	views := make([]AccountView, 0, len(items))
	skipped := 0
	for _, it := range items {
		u := strings.TrimSpace(it.Username)
		if u == "" {
			skipped++
			continue
		}
		lu := strings.ToLower(u)
		if seenInput[lu] {
			skipped++
			continue
		}
		seenInput[lu] = true

		if skipExisting && inTargetGroup[lu] {
			skipped++
			continue
		}
		canonicalUser, existsInCh := knownInChannel[lu]
		if !existsInCh {
			return nil, fmt.Errorf("同渠道中不存在账号 %q", u)
		}
		if !pwdOptional && !s.hasPasswordLocked(resolvedChannel, canonicalUser) {
			return nil, fmt.Errorf("账号 %q 未保存密码，无法导入到当前渠道", canonicalUser)
		}

		maxOrd++
		rec := AccountRecord{
			ID:        newID("acc"),
			GroupID:   resolvedGroupID,
			Channel:   resolvedChannel,
			Username:  canonicalUser,
			Remark:    strings.TrimSpace(it.Remark),
			SortOrder: maxOrd,
		}
		s.data.Accounts = append(s.data.Accounts, rec)
		inTargetGroup[lu] = true
		views = append(views, AccountView{
			ID:          rec.ID,
			GroupID:     rec.GroupID,
			Channel:     rec.Channel,
			Username:    rec.Username,
			HasPassword: s.hasPasswordLocked(resolvedChannel, rec.Username),
			Remark:      rec.Remark,
			SortOrder:   rec.SortOrder,
		})
	}

	if len(views) > 0 {
		s.syncCredentialsSliceLocked()
		s.catalogRev++
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	}
	return &ChannelImportResult{
		GroupID:  resolvedGroupID,
		Imported: len(views),
		Skipped:  skipped,
		Accounts: views,
	}, nil
}

func (s *Store) UpdateAccount(id, groupID, username, password, remark string, clearRemark bool) (AccountView, error) {
	return s.UpdateAccountWithOptions(id, groupID, username, password, remark, clearRemark, false)
}

func (s *Store) UpdateAccountWithOptions(id, groupID, username, password, remark string, clearRemark, clearPassword bool) (AccountView, error) {
	return s.UpdateAccountFull(id, groupID, username, password, remark, clearRemark, clearPassword, "", false)
}

func (s *Store) UpdateAccountFull(id, groupID, username, password, remark string, clearRemark, clearPassword bool, secondaryPassword string, clearSecondaryPassword bool) (AccountView, error) {
	var newEnc string
	var newSecEnc string
	var err error
	if !clearPassword && password != "" {
		newEnc, err = ProtectSecret(password)
		if err != nil {
			return AccountView{}, fmt.Errorf("加密密码失败: %w", err)
		}
	}
	secondaryPassword = strings.TrimSpace(secondaryPassword)
	if !clearSecondaryPassword && secondaryPassword != "" {
		newSecEnc, err = ProtectSecret(secondaryPassword)
		if err != nil {
			return AccountView{}, fmt.Errorf("加密二级密码失败: %w", err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Accounts {
		if s.data.Accounts[i].ID != id {
			continue
		}
		oldGroupID := s.data.Accounts[i].GroupID
		oldChannel := protocol.NormalizeChannelID(s.data.Accounts[i].Channel)
		oldServerKey := ""
		if g, ok := s.findGroupLocked(oldGroupID); ok {
			oldChannel = protocol.NormalizeChannelID(g.Channel)
			oldServerKey = g.ServerKey
		}
		targetGroupID := oldGroupID
		targetChannel := oldChannel
		targetServerKey := oldServerKey
		if groupID != "" && groupID != oldGroupID {
			g, ok := s.findGroupLocked(groupID)
			if !ok {
				return AccountView{}, errors.New("目标分组不存在")
			}
			targetGroupID = g.ID
			targetChannel = protocol.NormalizeChannelID(g.Channel)
			targetServerKey = g.ServerKey
		}

		chOpt, chKnown := protocol.ResolveChannel(targetChannel)
		pwdOptional := chKnown && chOpt.PasswordOptional

		oldUsername := s.data.Accounts[i].Username
		newUsername := oldUsername
		if strings.TrimSpace(username) != "" {
			newUsername = strings.TrimSpace(username)
		}

		oldKey := credKey(oldChannel, oldUsername)
		newKey := credKey(targetChannel, newUsername)
		oldEnc := s.credByKey[oldKey]

		// Determine resulting encrypted password for newKey before mutating any state.
		var resolvedEnc string
		switch {
		case clearPassword:
			if !pwdOptional {
				return AccountView{}, errors.New("当前渠道不支持清空密码")
			}
			resolvedEnc = ""
		case newEnc != "":
			resolvedEnc = newEnc
		default:
			if existing := s.credByKey[newKey]; existing != "" {
				resolvedEnc = existing
			} else if newKey != oldKey && oldEnc != "" {
				resolvedEnc = oldEnc
			}
		}

		if resolvedEnc == "" && !pwdOptional {
			return AccountView{}, errors.New("目标分组所属渠道需要填写密码")
		}

		// Commit mutations atomically.
		if clearPassword {
			delete(s.credByKey, newKey)
		} else if resolvedEnc != "" {
			s.credByKey[newKey] = resolvedEnc
		}
		s.data.Accounts[i].GroupID = targetGroupID
		s.data.Accounts[i].Channel = targetChannel
		s.data.Accounts[i].Username = newUsername
		s.data.Accounts[i].EncryptedPassword = ""
		if targetChannel != oldChannel || targetServerKey != oldServerKey || !strings.EqualFold(newUsername, oldUsername) {
			s.data.Accounts[i].RoleID = ""
			s.data.Accounts[i].RoleNick = ""
			s.data.Accounts[i].RoleGrade = 0
			s.data.Accounts[i].RoleFightPower = 0
		}
		if targetChannel != protocol.Channel7RoadClassic {
			s.pruneRemovedAccountsProLocked(id)
		}
		if clearRemark {
			s.data.Accounts[i].Remark = ""
		} else if remark != "" {
			s.data.Accounts[i].Remark = strings.TrimSpace(remark)
		}
		if clearSecondaryPassword {
			s.data.Accounts[i].EncryptedSecondaryPassword = ""
		} else if newSecEnc != "" {
			s.data.Accounts[i].EncryptedSecondaryPassword = newSecEnc
		}
		s.syncCredentialsSliceLocked()
		s.catalogRev++
		if err := s.saveLocked(); err != nil {
			return AccountView{}, err
		}
		a := s.data.Accounts[i]
		return AccountView{
			ID:                   a.ID,
			GroupID:              a.GroupID,
			Channel:              a.Channel,
			Username:             a.Username,
			HasPassword:          s.hasPasswordLocked(a.Channel, a.Username),
			HasSecondaryPassword: a.EncryptedSecondaryPassword != "",
			Remark:               a.Remark,
			RoleID:               a.RoleID,
			RoleNick:             a.RoleNick,
			RoleGrade:            a.RoleGrade,
			RoleFightPower:       a.RoleFightPower,
			LastLoginAt:          a.LastLoginAt,
			SortOrder:            a.SortOrder,
		}, nil
	}
	return AccountView{}, errors.New("账号不存在")
}

// ResolveSecondaryPassword decrypts and returns the saved secondary password for an account.
// Intended solely for local one-click clipboard copy; never exposed in snapshots or logs.
func (s *Store) ResolveSecondaryPassword(accountID string) (string, error) {
	s.mu.RLock()
	var encSec string
	found := false
	for i := range s.data.Accounts {
		if s.data.Accounts[i].ID == accountID {
			encSec = s.data.Accounts[i].EncryptedSecondaryPassword
			found = true
			break
		}
	}
	s.mu.RUnlock()

	if !found {
		return "", errors.New("账号不存在")
	}
	if encSec == "" {
		return "", errors.New("该账号未设置二级密码")
	}
	plain, err := UnprotectSecret(encSec)
	if err != nil {
		return "", fmt.Errorf("解密二级密码失败: %w", err)
	}
	return plain, nil
}

func (s *Store) DeleteAccount(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, a := range s.data.Accounts {
		if a.ID == id {
			s.data.Accounts = append(s.data.Accounts[:i], s.data.Accounts[i+1:]...)
			pruneTeamMembers(s.data.Teams, s.data.Accounts)
			s.pruneRemovedAccountsProLocked(id)
			s.unknown.pruneAccounts(id)
			s.syncCredentialsSliceLocked()
			s.catalogRev++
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
	var encPwd string
	var chID string
	var srvKey string
	if rec != nil {
		chID = protocol.NormalizeChannelID(rec.Channel)
		if hasGrp {
			chID = protocol.NormalizeChannelID(grp.Channel)
			srvKey = grp.ServerKey
		}
		encPwd = s.credByKey[credKey(chID, rec.Username)]
	}
	s.mu.RUnlock()

	if rec == nil {
		return ResolvedCredentials{}, errors.New("账号不存在")
	}

	chOpt, ok := protocol.ResolveChannel(chID)
	if !ok {
		return ResolvedCredentials{}, fmt.Errorf("当前客户端暂不支持该渠道: %q", chID)
	}

	var plainPwd string
	if encPwd != "" {
		pwd, err := UnprotectSecret(encPwd)
		if err != nil {
			return ResolvedCredentials{}, fmt.Errorf("解密本地密码失败: %w", err)
		}
		plainPwd = pwd
	} else if !chOpt.PasswordOptional {
		return ResolvedCredentials{}, errors.New("该账号未保存密码，请先编辑补充密码")
	}

	res := ResolvedCredentials{
		Account: AccountView{
			ID:                   rec.ID,
			GroupID:              rec.GroupID,
			Channel:              chOpt.ID,
			Username:             rec.Username,
			HasPassword:          encPwd != "",
			HasSecondaryPassword: rec.EncryptedSecondaryPassword != "",
			Remark:               rec.Remark,
			RoleID:               rec.RoleID,
			RoleNick:             rec.RoleNick,
			RoleGrade:            rec.RoleGrade,
			RoleFightPower:       rec.RoleFightPower,
			LastLoginAt:          rec.LastLoginAt,
			SortOrder:            rec.SortOrder,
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
func (s *Store) UpdateAccountProfile(accountID, roleID, nick string, grade int, fightPower int64) {
	roleID = strings.TrimSpace(roleID)
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.data.Accounts {
		if s.data.Accounts[i].ID == accountID {
			if roleID != "" {
				s.data.Accounts[i].RoleID = roleID
			}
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
			s.catalogRev++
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
