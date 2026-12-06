package theme

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	BuiltinLightID    = "light"
	BuiltinDarkID     = "dark"
	CustomIDPrefix    = "custom:"
	MaxWallpaperBytes = 12 * 1024 * 1024
	previewTimeout    = 15 * time.Second
)

// NativeTheme describes Win32 shell colors synchronized with the active theme.
type NativeTheme struct {
	SashColor        string `json:"sash_color"`
	SashHotColor     string `json:"sash_hot_color"`
	StageBgColor     string `json:"stage_bg_color"`
	StageTitleColor  string `json:"stage_title_color"`
	StageSubColor    string `json:"stage_sub_color"`
	RulerBgColor     string `json:"ruler_bg_color"`
	RulerBorderColor string `json:"ruler_border_color"`
	RulerTickColor   string `json:"ruler_tick_color"`
	RulerTextColor   string `json:"ruler_text_color"`
	RulerCenterColor string `json:"ruler_center_color"`
	DarkTitlebar     bool   `json:"dark_titlebar"`
}

func DefaultLightNative() NativeTheme {
	return NativeTheme{
		SashColor:        "#DCDCDC",
		SashHotColor:     "#0066B8",
		StageBgColor:     "#FAFAFA",
		StageTitleColor:  "#C2C9D0",
		StageSubColor:    "#969EA6",
		RulerBgColor:     "#FFFFFF",
		RulerBorderColor: "#64748B",
		RulerTickColor:   "#1D4ED8",
		RulerTextColor:   "#090D16",
		RulerCenterColor: "#DC2626",
		DarkTitlebar:     false,
	}
}

func DefaultDarkNative() NativeTheme {
	return NativeTheme{
		SashColor:        "#272D3A",
		SashHotColor:     "#3B82F6",
		StageBgColor:     "#0D1017",
		StageTitleColor:  "#2A3344",
		StageSubColor:    "#748196",
		RulerBgColor:     "#070A10",
		RulerBorderColor: "#334155",
		RulerTickColor:   "#22D3EE",
		RulerTextColor:   "#F8FAFC",
		RulerCenterColor: "#FACC15",
		DarkTitlebar:     true,
	}
}

// ThemeInfo describes an available built-in or user-imported CSS theme.
type ThemeInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Author      string `json:"author,omitempty"`
	Description string `json:"description,omitempty"`
	Builtin     bool   `json:"builtin"`
	Mode        string `json:"mode"` // "light" | "dark"
	Filename    string `json:"filename,omitempty"`
	UpdatedAt   int64  `json:"updated_at,omitempty"`
}

// WallpaperInfo describes the active local custom wallpaper image (if any).
type WallpaperInfo struct {
	Exists   bool   `json:"exists"`
	Filename string `json:"filename,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Version  int64  `json:"version,omitempty"`
}

// State is the JSON snapshot exposed to the frontend via /api/theme and AppState.
type State struct {
	ActiveID        string        `json:"active_id"`
	ActiveName      string        `json:"active_name"`
	ActiveMode      string        `json:"active_mode"` // "light" | "dark"
	Revision        int64         `json:"revision"`
	ThemesDir       string        `json:"themes_dir"`
	Native          NativeTheme   `json:"native"`
	Wallpaper       WallpaperInfo `json:"wallpaper"`
	Themes          []ThemeInfo   `json:"themes"`
	Previewing      bool          `json:"previewing"`
	PreviousID      string        `json:"previous_id,omitempty"`
	PreviewExpireMs int64         `json:"preview_expire_ms,omitempty"`
}

type loadedCustom struct {
	info   ThemeInfo
	parsed *ParsedCSS
}

// Manager manages built-in themes, single-file user CSS themes, local wallpaper images,
// and temporary auto-rollback previews.
type Manager struct {
	dir           string
	onChange      func()
	persistActive func(themeID string)

	mu            sync.RWMutex
	activeID      string
	confirmedID   string
	revision      int64
	darkParsed    *ParsedCSS
	customs       map[string]loadedCustom
	wallpaperPath string
	wallpaperInfo WallpaperInfo

	previewing      bool
	previousID      string
	previewExpireMs int64
	previewTimer    *time.Timer
}

// NewManager initializes the theme manager in themesDir, loading existing custom *.css files and wallpaper.
func NewManager(themesDir, initialThemeID string, persistActive func(string), onChange func()) *Manager {
	_ = os.MkdirAll(themesDir, 0o755)
	darkParsed, _ := ValidateAndParseCSS(BuiltinDarkCSS)
	m := &Manager{
		dir:           themesDir,
		persistActive: persistActive,
		onChange:      onChange,
		darkParsed:    darkParsed,
		customs:       make(map[string]loadedCustom),
		activeID:      BuiltinLightID,
		confirmedID:   BuiltinLightID,
		revision:      1,
	}
	m.scanLocked()
	if m.themeExistsLocked(initialThemeID) {
		m.activeID = initialThemeID
		m.confirmedID = initialThemeID
	}
	return m
}

func (m *Manager) ThemesDir() string { return m.dir }

func (m *Manager) SetCallbacks(persistActive func(string), onChange func()) {
	m.mu.Lock()
	m.persistActive = persistActive
	m.onChange = onChange
	m.mu.Unlock()
}

func (m *Manager) Close() {
	m.mu.Lock()
	if m.previewTimer != nil {
		m.previewTimer.Stop()
		m.previewTimer = nil
	}
	m.mu.Unlock()
}

// State returns a read-only snapshot of available themes, active theme metadata, and wallpaper state.
func (m *Manager) State() State {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.buildStateLocked()
}

func (m *Manager) buildStateLocked() State {
	themes := make([]ThemeInfo, 0, 2+len(m.customs))
	themes = append(themes,
		ThemeInfo{
			ID:          BuiltinLightID,
			Name:        "经典浅灰",
			Author:      "DDT Hub",
			Description: "默认高对比浅色工作台",
			Builtin:     true,
			Mode:        "light",
		},
		ThemeInfo{
			ID:          BuiltinDarkID,
			Name:        "深空暗夜",
			Author:      "DDT Hub",
			Description: "高对比深色主题，适配壁纸毛玻璃与深色标题栏",
			Builtin:     true,
			Mode:        "dark",
		},
	)

	customList := make([]ThemeInfo, 0, len(m.customs))
	for _, c := range m.customs {
		customList = append(customList, c.info)
	}
	sort.Slice(customList, func(i, j int) bool {
		if customList[i].UpdatedAt != customList[j].UpdatedAt {
			return customList[i].UpdatedAt > customList[j].UpdatedAt
		}
		return customList[i].Name < customList[j].Name
	})
	themes = append(themes, customList...)

	activeName := "经典浅灰"
	activeMode := "light"
	native := DefaultLightNative()
	switch m.activeID {
	case BuiltinLightID:
	case BuiltinDarkID:
		activeName = "深空暗夜"
		activeMode = "dark"
		if m.darkParsed != nil {
			native = m.darkParsed.Native
		} else {
			native = DefaultDarkNative()
		}
	default:
		if c, ok := m.customs[m.activeID]; ok {
			activeName = c.info.Name
			activeMode = c.info.Mode
			native = c.parsed.Native
		}
	}

	return State{
		ActiveID:        m.activeID,
		ActiveName:      activeName,
		ActiveMode:      activeMode,
		Revision:        m.revision,
		ThemesDir:       m.dir,
		Native:          native,
		Wallpaper:       m.wallpaperInfo,
		Themes:          themes,
		Previewing:      m.previewing,
		PreviousID:      m.previousID,
		PreviewExpireMs: m.previewExpireMs,
	}
}

// ActiveWrappedCSS returns the active stylesheet wrapped inside @layer user-theme { ... }.
// Returns "" for the built-in light theme.
func (m *Manager) ActiveWrappedCSS() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	switch m.activeID {
	case BuiltinLightID:
		return ""
	case BuiltinDarkID:
		if m.darkParsed != nil {
			return m.darkParsed.WrappedCSS
		}
		return ""
	default:
		if c, ok := m.customs[m.activeID]; ok {
			return c.parsed.WrappedCSS
		}
		return ""
	}
}

// ThemeSourceCSS returns the raw un-wrapped CSS for inspecting, editing, or exporting.
func (m *Manager) ThemeSourceCSS(id string) (string, string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	switch id {
	case "", BuiltinLightID:
		return BuiltinLightReferenceCSS, "ddthub-light.css", nil
	case BuiltinDarkID:
		return BuiltinDarkCSS, "ddthub-dark.css", nil
	default:
		c, ok := m.customs[id]
		if !ok {
			return "", "", errors.New("未找到指定主题")
		}
		fn := c.info.Filename
		if fn == "" {
			fn = "custom-theme.css"
		}
		return c.parsed.RawCSS, fn, nil
	}
}

// Select activates a theme either persistently (preview=false) or as a temporary 15s preview (preview=true).
func (m *Manager) Select(id string, preview bool) (State, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		id = BuiltinLightID
	}

	var persistFn func(string)
	var changeFn func()

	m.mu.Lock()
	m.scanLocked()
	if !m.themeExistsLocked(id) {
		m.mu.Unlock()
		return m.State(), errors.New("目标主题不存在或已损坏")
	}

	if preview && id != m.confirmedID {
		m.stopPreviewTimerLocked()
		m.previousID = m.confirmedID
		m.activeID = id
		m.previewing = true
		m.previewExpireMs = time.Now().Add(previewTimeout).UnixMilli()
		m.revision++
		m.previewTimer = time.AfterFunc(previewTimeout, func() {
			_, _ = m.CancelPreview()
		})
	} else {
		m.stopPreviewTimerLocked()
		m.previewing = false
		m.previousID = ""
		m.previewExpireMs = 0
		m.activeID = id
		m.confirmedID = id
		m.revision++
		persistFn = m.persistActive
	}
	st := m.buildStateLocked()
	changeFn = m.onChange
	m.mu.Unlock()

	if persistFn != nil {
		persistFn(id)
	}
	if changeFn != nil {
		changeFn()
	}
	return st, nil
}

// ConfirmPreview locks in the currently previewed theme and persists it.
func (m *Manager) ConfirmPreview() (State, error) {
	m.mu.Lock()
	m.stopPreviewTimerLocked()
	if m.previewing {
		m.confirmedID = m.activeID
		m.previewing = false
		m.previousID = ""
		m.previewExpireMs = 0
		m.revision++
	}
	id := m.confirmedID
	persistFn := m.persistActive
	changeFn := m.onChange
	st := m.buildStateLocked()
	m.mu.Unlock()

	if persistFn != nil {
		persistFn(id)
	}
	if changeFn != nil {
		changeFn()
	}
	return st, nil
}

// CancelPreview immediately reverts an unconfirmed preview back to the last confirmed theme.
func (m *Manager) CancelPreview() (State, bool) {
	m.mu.Lock()
	m.stopPreviewTimerLocked()
	if !m.previewing {
		st := m.buildStateLocked()
		m.mu.Unlock()
		return st, false
	}
	prev := m.previousID
	if prev == "" || !m.themeExistsLocked(prev) {
		prev = BuiltinLightID
	}
	m.activeID = prev
	m.confirmedID = prev
	m.previewing = false
	m.previousID = ""
	m.previewExpireMs = 0
	m.revision++
	changeFn := m.onChange
	st := m.buildStateLocked()
	m.mu.Unlock()

	if changeFn != nil {
		changeFn()
	}
	return st, true
}

// ResetToLight immediately switches back to the safe built-in light theme.
func (m *Manager) ResetToLight() State {
	st, _ := m.Select(BuiltinLightID, false)
	return st
}

// ImportCSS validates single-file CSS (or extracts CSS from an AI chat response), writes it under themesDir,
// and optionally activates it (with preview=true by default when apply=true).
func (m *Manager) ImportCSS(nameHint, rawInput, targetID string, apply, preview bool) (ThemeInfo, State, error) {
	parsed, err := ValidateAndParseCSS(rawInput)
	if err != nil {
		return ThemeInfo{}, m.State(), err
	}

	explicitName := strings.TrimSpace(nameHint)
	displayName := explicitName
	if displayName == "" {
		displayName = strings.TrimSpace(parsed.Name)
	}
	if displayName == "" {
		displayName = "AI 自定义主题"
	}
	displayName = truncateRunes(displayName, 36)

	// Persist explicit @name header whenever caller supplies a theme name or CSS lacks one,
	// so subsequent disk scans (Select/Reload/startup) never revert back to an old @name.
	outCSS := parsed.RawCSS
	if explicitName != "" || strings.TrimSpace(parsed.Name) == "" {
		outCSS = upsertCSSNameMetadata(outCSS, displayName)
		if reparsed, rErr := ValidateAndParseCSS(outCSS); rErr == nil {
			parsed = reparsed
		}
	}

	m.mu.Lock()
	slug := ""
	if strings.HasPrefix(targetID, CustomIDPrefix) {
		cand := sanitizeSlug(strings.TrimPrefix(targetID, CustomIDPrefix))
		if cand != "" {
			slug = cand
		}
	}
	if slug == "" {
		slug = m.allocateSlugLocked(displayName)
	}
	filePath := filepath.Join(m.dir, slug+".css")
	_ = os.MkdirAll(m.dir, 0o755)
	if err := os.WriteFile(filePath, []byte(outCSS), 0o644); err != nil {
		m.mu.Unlock()
		return ThemeInfo{}, m.State(), fmt.Errorf("保存主题文件失败: %w", err)
	}

	id := CustomIDPrefix + slug
	info := ThemeInfo{
		ID:          id,
		Name:        displayName,
		Author:      parsed.Author,
		Description: parsed.Description,
		Builtin:     false,
		Mode:        parsed.Mode,
		Filename:    slug + ".css",
		UpdatedAt:   time.Now().UnixMilli(),
	}
	m.customs[id] = loadedCustom{info: info, parsed: parsed}
	m.revision++
	m.mu.Unlock()

	if apply {
		st, selErr := m.Select(id, preview)
		return info, st, selErr
	}
	m.notifyChange()
	return info, m.State(), nil
}

// DeleteCustom deletes a user CSS theme file and falls back to BuiltinLightID if it was active.
func (m *Manager) DeleteCustom(id string) (State, error) {
	if !strings.HasPrefix(id, CustomIDPrefix) {
		return m.State(), errors.New("内置主题不可删除")
	}

	var persistFn func(string)
	var changeFn func()

	m.mu.Lock()
	c, ok := m.customs[id]
	if !ok {
		m.mu.Unlock()
		return m.State(), errors.New("未找到要删除的主题")
	}
	if c.info.Filename != "" {
		_ = os.Remove(filepath.Join(m.dir, c.info.Filename))
	}
	delete(m.customs, id)

	needPersist := false
	if m.activeID == id {
		m.stopPreviewTimerLocked()
		m.previewing = false
		m.previousID = ""
		m.previewExpireMs = 0
		m.activeID = BuiltinLightID
		m.confirmedID = BuiltinLightID
		needPersist = true
	} else if m.confirmedID == id {
		m.confirmedID = BuiltinLightID
		needPersist = true
	}
	if m.previousID == id {
		m.previousID = BuiltinLightID
	}
	m.revision++
	if needPersist {
		persistFn = m.persistActive
	}
	changeFn = m.onChange
	st := m.buildStateLocked()
	m.mu.Unlock()

	if persistFn != nil {
		persistFn(BuiltinLightID)
	}
	if changeFn != nil {
		changeFn()
	}
	return st, nil
}

// Reload re-scans themesDir for any external edits to *.css or wallpaper files.
func (m *Manager) Reload() State {
	var persistFn func(string)
	m.mu.Lock()
	m.scanLocked()
	if !m.themeExistsLocked(m.activeID) {
		m.stopPreviewTimerLocked()
		m.previewing = false
		m.previousID = ""
		m.previewExpireMs = 0
		m.activeID = BuiltinLightID
		m.confirmedID = BuiltinLightID
		persistFn = m.persistActive
	}
	m.revision++
	st := m.buildStateLocked()
	changeFn := m.onChange
	m.mu.Unlock()

	if persistFn != nil {
		persistFn(BuiltinLightID)
	}
	if changeFn != nil {
		changeFn()
	}
	return st
}

// SaveWallpaper validates and saves an uploaded/picked local image as the active wallpaper.
func (m *Manager) SaveWallpaper(origFilename string, data []byte) (WallpaperInfo, State, error) {
	if len(data) == 0 {
		return WallpaperInfo{}, m.State(), errors.New("壁纸文件为空")
	}
	if len(data) > MaxWallpaperBytes {
		return WallpaperInfo{}, m.State(), fmt.Errorf("壁纸图片体积过大（最大支持 %d MB）", MaxWallpaperBytes/(1024*1024))
	}
	ext, ok := detectWallpaperExt(origFilename, data)
	if !ok {
		return WallpaperInfo{}, m.State(), errors.New("仅支持 PNG、JPG、WEBP 或 GIF 图片格式")
	}

	m.mu.Lock()
	_ = os.MkdirAll(m.dir, 0o755)
	m.removeWallpaperFilesLocked()
	name := "wallpaper" + ext
	dst := filepath.Join(m.dir, name)
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		m.mu.Unlock()
		return WallpaperInfo{}, m.State(), fmt.Errorf("写入壁纸失败: %w", err)
	}
	m.wallpaperPath = dst
	m.wallpaperInfo = WallpaperInfo{
		Exists:   true,
		Filename: name,
		Size:     int64(len(data)),
		Version:  time.Now().UnixNano(),
	}
	m.revision++
	info := m.wallpaperInfo
	st := m.buildStateLocked()
	changeFn := m.onChange
	m.mu.Unlock()

	if changeFn != nil {
		changeFn()
	}
	return info, st, nil
}

// SaveWallpaperFromFile reads a local image file path and installs it as wallpaper.
func (m *Manager) SaveWallpaperFromFile(srcPath string) (WallpaperInfo, State, error) {
	srcPath = strings.TrimSpace(srcPath)
	if srcPath == "" {
		return WallpaperInfo{}, m.State(), errors.New("未选择壁纸文件")
	}
	st, err := os.Stat(srcPath)
	if err != nil {
		return WallpaperInfo{}, m.State(), fmt.Errorf("无法读取文件: %w", err)
	}
	if st.IsDir() {
		return WallpaperInfo{}, m.State(), errors.New("请选择图片文件而不是文件夹")
	}
	if st.Size() > MaxWallpaperBytes {
		return WallpaperInfo{}, m.State(), fmt.Errorf("壁纸图片体积过大（最大支持 %d MB）", MaxWallpaperBytes/(1024*1024))
	}
	data, err := os.ReadFile(srcPath)
	if err != nil {
		return WallpaperInfo{}, m.State(), fmt.Errorf("读取图片失败: %w", err)
	}
	return m.SaveWallpaper(filepath.Base(srcPath), data)
}

// ClearWallpaper removes any saved wallpaper file.
func (m *Manager) ClearWallpaper() State {
	m.mu.Lock()
	m.removeWallpaperFilesLocked()
	m.wallpaperPath = ""
	m.wallpaperInfo = WallpaperInfo{}
	m.revision++
	st := m.buildStateLocked()
	changeFn := m.onChange
	m.mu.Unlock()

	if changeFn != nil {
		changeFn()
	}
	return st
}

// WallpaperFile returns the current wallpaper disk path and MIME type if present.
func (m *Manager) WallpaperFile() (path string, contentType string, ok bool) {
	m.mu.RLock()
	p := m.wallpaperPath
	exists := m.wallpaperInfo.Exists
	m.mu.RUnlock()
	if !exists || p == "" {
		return "", "", false
	}
	if _, err := os.Stat(p); err != nil {
		return "", "", false
	}
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png":
		return p, "image/png", true
	case ".webp":
		return p, "image/webp", true
	case ".gif":
		return p, "image/gif", true
	default:
		return p, "image/jpeg", true
	}
}

func (m *Manager) notifyChange() {
	m.mu.RLock()
	fn := m.onChange
	m.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

func (m *Manager) stopPreviewTimerLocked() {
	if m.previewTimer != nil {
		m.previewTimer.Stop()
		m.previewTimer = nil
	}
}

func (m *Manager) themeExistsLocked(id string) bool {
	if id == BuiltinLightID || id == BuiltinDarkID {
		return true
	}
	_, ok := m.customs[id]
	return ok
}

func (m *Manager) scanLocked() {
	m.customs = make(map[string]loadedCustom)
	m.wallpaperPath = ""
	m.wallpaperInfo = WallpaperInfo{}

	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}

	var bestWall string
	var bestWallSize int64
	var bestWallTime int64

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		lower := strings.ToLower(name)
		full := filepath.Join(m.dir, name)
		info, statErr := e.Info()
		if statErr != nil {
			continue
		}

		if strings.HasPrefix(lower, "wallpaper.") {
			ext := filepath.Ext(lower)
			if ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".webp" || ext == ".gif" {
				if info.Size() > 0 && info.Size() <= MaxWallpaperBytes && info.ModTime().UnixNano() >= bestWallTime {
					bestWall = full
					bestWallSize = info.Size()
					bestWallTime = info.ModTime().UnixNano()
				}
			}
			continue
		}

		if !strings.HasSuffix(lower, ".css") || info.Size() <= 0 || info.Size() > MaxCSSBytes {
			continue
		}
		raw, err := os.ReadFile(full)
		if err != nil {
			continue
		}
		parsed, err := ValidateAndParseCSS(string(raw))
		if err != nil {
			continue
		}
		base := strings.TrimSuffix(name, filepath.Ext(name))
		id := CustomIDPrefix + base
		title := parsed.Name
		if title == "" {
			title = base
		}
		m.customs[id] = loadedCustom{
			info: ThemeInfo{
				ID:          id,
				Name:        title,
				Author:      parsed.Author,
				Description: parsed.Description,
				Builtin:     false,
				Mode:        parsed.Mode,
				Filename:    name,
				UpdatedAt:   info.ModTime().UnixMilli(),
			},
			parsed: parsed,
		}
	}

	if bestWall != "" {
		m.wallpaperPath = bestWall
		m.wallpaperInfo = WallpaperInfo{
			Exists:   true,
			Filename: filepath.Base(bestWall),
			Size:     bestWallSize,
			Version:  bestWallTime,
		}
	}
}

func (m *Manager) removeWallpaperFilesLocked() {
	for _, ext := range []string{".png", ".jpg", ".jpeg", ".webp", ".gif"} {
		_ = os.Remove(filepath.Join(m.dir, "wallpaper"+ext))
	}
}

func (m *Manager) allocateSlugLocked(displayName string) string {
	base := sanitizeSlug(displayName)
	if base == "" {
		sum := sha1.Sum([]byte(fmt.Sprintf("%s-%d", displayName, time.Now().UnixNano())))
		base = "ai-" + hex.EncodeToString(sum[:4])
	}
	cand := base
	for i := 2; i < 1000; i++ {
		if _, exists := m.customs[CustomIDPrefix+cand]; !exists {
			if _, statErr := os.Stat(filepath.Join(m.dir, cand+".css")); os.IsNotExist(statErr) {
				return cand
			}
		}
		cand = fmt.Sprintf("%s-%d", base, i)
	}
	return fmt.Sprintf("theme-%d", time.Now().Unix())
}

func sanitizeSlug(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if (r == '-' || r == '_' || r == ' ') && b.Len() > 0 && !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 32 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

func detectWallpaperExt(filename string, data []byte) (string, bool) {
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return ".webp", true
	}
	if len(data) >= 8 && bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return ".png", true
	}
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return ".jpg", true
	}
	if len(data) >= 6 && (string(data[:6]) == "GIF87a" || string(data[:6]) == "GIF89a") {
		return ".gif", true
	}
	sniff := http.DetectContentType(data)
	switch sniff {
	case "image/png":
		return ".png", true
	case "image/jpeg":
		return ".jpg", true
	case "image/webp":
		return ".webp", true
	case "image/gif":
		return ".gif", true
	}
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".png":
		return ".png", true
	case ".jpg", ".jpeg":
		return ".jpg", true
	case ".webp":
		return ".webp", true
	case ".gif":
		return ".gif", true
	}
	return "", false
}
