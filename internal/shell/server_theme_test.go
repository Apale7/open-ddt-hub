//go:build windows

package shell

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"ddt-hub/internal/account"
	"ddt-hub/internal/theme"
	"ddt-hub/internal/worker"
	"ddt-hub/web"
)

type themeTestHooks struct {
	themeChanges atomic.Int32
	lastActiveID atomic.Value
	pickedCSS    string
	pickedBG     string
}

func (h *themeTestHooks) OnActiveChannelChanged(*worker.FrameChannel, *SessionView, bool) {}
func (h *themeTestHooks) OnSessionStateUpdated()                                          {}
func (h *themeTestHooks) OnSidebarLayoutChanged(int, bool)                                {}
func (h *themeTestHooks) OnVisualPrefsChanged()                                           {}
func (h *themeTestHooks) OnThemeChanged(st theme.State) {
	h.themeChanges.Add(1)
	h.lastActiveID.Store(st.ActiveID)
}
func (h *themeTestHooks) OnLiveCaptureFrame()                      {}
func (h *themeTestHooks) OnLiveCaptureConfigChanged()              {}
func (h *themeTestHooks) ApplyWindowPreset(string)                 {}
func (h *themeTestHooks) OpenSettingsWindow(string)                {}
func (h *themeTestHooks) PickOCXFile() (string, error)             { return "", nil }
func (h *themeTestHooks) PickWallpaperFile() (string, error)       { return h.pickedBG, nil }
func (h *themeTestHooks) PickThemeCSSFile() (string, error)        { return h.pickedCSS, nil }
func (h *themeTestHooks) PickTangoConfigFile() (string, error)     { return "", nil }
func (h *themeTestHooks) PickDataDirFolder(string) (string, error) { return "", nil }
func (h *themeTestHooks) SaveErrorLogFile(string) (string, error)  { return "", nil }
func (h *themeTestHooks) StageScreenLayout() StageLayoutInfo       { return StageLayoutInfo{} }
func (h *themeTestHooks) RequestCloseWindow()                      {}
func (h *themeTestHooks) MinimizeToTray()                          {}
func (h *themeTestHooks) ForceCloseWindow()                        {}
func (h *themeTestHooks) CancelCloseConfirm()                      {}
func (h *themeTestHooks) OpenChannelBrowser(ChannelBrowserRequest) {}
func (h *themeTestHooks) ReloadChannelBrowser(string, string)      {}
func (h *themeTestHooks) CloseChannelBrowser(string)               {}
func (h *themeTestHooks) CloseChannelBrowserSync(string, bool)     {}
func (h *themeTestHooks) OpenRechargeWindow(RechargeWindowRequest) {}

func startThemeTestServer(t *testing.T) (*account.Store, *Manager, *Server, *themeTestHooks) {
	t.Helper()
	tmpDir := t.TempDir()
	store, err := account.OpenStore(filepath.Join(tmpDir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore failed: %v", err)
	}
	mgr, err := NewManager(store)
	if err != nil {
		t.Fatalf("NewManager failed: %v", err)
	}
	hooks := &themeTestHooks{}
	mgr.SetHooks(hooks)

	uiFS, err := web.DistFS()
	if err != nil {
		mgr.Close()
		t.Fatalf("DistFS failed: %v", err)
	}
	srv, err := StartServer(mgr, uiFS)
	if err != nil {
		mgr.Close()
		t.Fatalf("StartServer failed: %v", err)
	}
	t.Cleanup(func() {
		_ = srv.Close()
		mgr.Close()
	})
	return store, mgr, srv, hooks
}

func doJSONReq(t *testing.T, cli *http.Client, method, target string, payload any, out any) (int, []byte) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload failed: %v", err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, target, body)
	if err != nil {
		t.Fatalf("NewRequest(%s %s) failed: %v", method, target, err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("HTTP %s %s failed: %v", method, target, err)
	}
	defer resp.Body.Close()
	rawResp, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll failed: %v", err)
	}
	if out != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if err := json.Unmarshal(rawResp, out); err != nil {
			t.Fatalf("unmarshal %s %s response failed: %v (body=%s)", method, target, err, string(rawResp))
		}
	}
	return resp.StatusCode, rawResp
}

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 15, G: 23, B: 42, A: 255})
	img.Set(1, 0, color.RGBA{R: 59, G: 130, B: 246, A: 255})
	img.Set(0, 1, color.RGBA{R: 30, G: 41, B: 59, A: 255})
	img.Set(1, 1, color.RGBA{R: 96, G: 165, B: 250, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode failed: %v", err)
	}
	return buf.Bytes()
}

func TestServerThemeLifecycleAndAIImport(t *testing.T) {
	store, _, srv, hooks := startThemeTestServer(t)
	cli := newShellAuthClient(srv)
	base := srv.URL()

	// 1. Default state should start on light with only 2 built-in themes.
	var st theme.State
	code, _ := doJSONReq(t, cli, http.MethodGet, base+"/api/theme", nil, &st)
	if code != http.StatusOK {
		t.Fatalf("GET /api/theme status = %d", code)
	}
	if st.ActiveID != theme.BuiltinLightID || st.ActiveMode != "light" {
		t.Fatalf("unexpected initial theme: %+v", st)
	}
	if len(st.Themes) != 2 {
		t.Fatalf("expected 2 builtin themes, got %d", len(st.Themes))
	}

	// 2. Select built-in dark theme directly (preview=false).
	code, _ = doJSONReq(t, cli, http.MethodPost, base+"/api/theme/select", map[string]any{
		"id":      theme.BuiltinDarkID,
		"preview": false,
	}, &st)
	if code != http.StatusOK {
		t.Fatalf("POST /api/theme/select dark status = %d", code)
	}
	if st.ActiveID != theme.BuiltinDarkID || st.ActiveMode != "dark" || !st.Native.DarkTitlebar || st.Previewing {
		t.Fatalf("dark theme state mismatch: %+v", st)
	}
	if hooks.themeChanges.Load() == 0 {
		t.Fatalf("expected OnThemeChanged hook to fire")
	}

	// 3. Reject remote @import or external URLs on import.
	code, raw := doJSONReq(t, cli, http.MethodPost, base+"/api/theme/import", map[string]any{
		"name": "evil",
		"text": "@import url(\"https://evil.example/steal.css\");\n:root { --ddt-accent: red; }",
	}, nil)
	if code != http.StatusBadRequest {
		t.Fatalf("expected 400 on unsafe CSS import, got %d (%s)", code, string(raw))
	}

	// 4. Import AI Markdown reply containing prose + fenced CSS block in preview mode.
	aiReply := strings.Join([]string{
		"好的，下面是为你生成的赛博霓虹单文件主题：",
		"```css",
		"/* @name 霓虹赛博 */",
		"/* @author AI助手 */",
		"/* @mode dark */",
		":root {",
		"  --ddt-native-sash: #112233;",
		"  --ddt-accent: #38bdf8;",
		"}",
		`[data-ddt-part="topbar"] {`,
		"  border-bottom-color: #38bdf8;",
		"}",
		"```",
		"复制以上内容直接导入即可。",
	}, "\n")

	var importResp struct {
		Theme theme.ThemeInfo `json:"theme"`
		State theme.State     `json:"state"`
	}
	code, raw = doJSONReq(t, cli, http.MethodPost, base+"/api/theme/import", map[string]any{
		"name":    "",
		"text":    aiReply,
		"apply":   true,
		"preview": true,
	}, &importResp)
	if code != http.StatusOK {
		t.Fatalf("POST /api/theme/import failed: %d (%s)", code, string(raw))
	}
	customID := importResp.Theme.ID
	if !strings.HasPrefix(customID, theme.CustomIDPrefix) {
		t.Fatalf("expected custom theme prefix, got %q", customID)
	}
	if importResp.Theme.Name != "霓虹赛博" || importResp.Theme.Mode != "dark" {
		t.Fatalf("unexpected imported theme metadata: %+v", importResp.Theme)
	}
	if !importResp.State.Previewing || importResp.State.PreviousID != theme.BuiltinDarkID {
		t.Fatalf("expected previewing state reverting to dark, got %+v", importResp.State)
	}
	if !strings.EqualFold(importResp.State.Native.SashColor, "#112233") {
		t.Fatalf("expected native sash color #112233, got %q", importResp.State.Native.SashColor)
	}

	// Check wrapped /api/theme/css and raw /api/theme/source/<id>.
	cssResp, err := cli.Get(base + "/api/theme/css")
	if err != nil {
		t.Fatalf("GET /api/theme/css failed: %v", err)
	}
	cssBody, _ := io.ReadAll(cssResp.Body)
	_ = cssResp.Body.Close()
	if cssResp.StatusCode != http.StatusOK || !strings.Contains(cssResp.Header.Get("Content-Type"), "text/css") {
		t.Fatalf("unexpected /api/theme/css headers/status: %d %v", cssResp.StatusCode, cssResp.Header)
	}
	if !strings.Contains(string(cssBody), "@layer user-theme") || !strings.Contains(string(cssBody), `[data-ddt-part="topbar"]`) {
		t.Fatalf("wrapped CSS missing expected layer/selector: %s", string(cssBody))
	}

	var srcResp struct {
		ID       string `json:"id"`
		Filename string `json:"filename"`
		CSS      string `json:"css"`
	}
	code, _ = doJSONReq(t, cli, http.MethodGet, base+"/api/theme/source/"+url.PathEscape(customID), nil, &srcResp)
	if code != http.StatusOK || !strings.Contains(srcResp.CSS, "霓虹赛博") {
		t.Fatalf("GET /api/theme/source failed: %d %+v", code, srcResp)
	}

	// 5. Cancel preview should roll back to dark and leave persisted pref untouched.
	code, _ = doJSONReq(t, cli, http.MethodPost, base+"/api/theme/cancel", map[string]any{}, &st)
	if code != http.StatusOK || st.ActiveID != theme.BuiltinDarkID || st.Previewing {
		t.Fatalf("POST /api/theme/cancel mismatch: %d %+v", code, st)
	}
	if snap := store.Snapshot(); snap.Preferences.ThemeID != theme.BuiltinDarkID {
		t.Fatalf("expected persisted preference to remain dark before confirm, got %q", snap.Preferences.ThemeID)
	}

	// 6. Select custom theme in preview mode and confirm -> persists to store.
	code, _ = doJSONReq(t, cli, http.MethodPost, base+"/api/theme/select", map[string]any{
		"id":      customID,
		"preview": true,
	}, &st)
	if code != http.StatusOK || !st.Previewing || st.ActiveID != customID {
		t.Fatalf("preview select failed: %d %+v", code, st)
	}
	code, _ = doJSONReq(t, cli, http.MethodPost, base+"/api/theme/confirm", map[string]any{}, &st)
	if code != http.StatusOK || st.Previewing || st.ActiveID != customID {
		t.Fatalf("confirm failed: %d %+v", code, st)
	}
	if snap := store.Snapshot(); snap.Preferences.ThemeID != customID {
		t.Fatalf("expected persisted ThemeID=%q after confirm, got %q", customID, snap.Preferences.ThemeID)
	}

	// Verify explicit name override updates existing @name header on disk and persists across reload.
	var renameResp struct {
		Theme theme.ThemeInfo `json:"theme"`
		State theme.State     `json:"state"`
	}
	code, raw = doJSONReq(t, cli, http.MethodPost, base+"/api/theme/import", map[string]any{
		"name":      "黑金赛博改版",
		"text":      aiReply,
		"target_id": customID,
		"apply":     true,
		"preview":   true,
	}, &renameResp)
	if code != http.StatusOK || renameResp.Theme.Name != "黑金赛博改版" || renameResp.State.ActiveName != "黑金赛博改版" {
		t.Fatalf("explicit rename on import failed: %d (%s)", code, string(raw))
	}
	code, _ = doJSONReq(t, cli, http.MethodPost, base+"/api/theme/reload", map[string]any{}, &st)
	if code != http.StatusOK || st.ActiveName != "黑金赛博改版" {
		t.Fatalf("expected Reload to preserve renamed theme, got %d %+v", code, st)
	}

	// 7. Pick CSS via hook path preserves internal @name if present & Reset back to light.
	cssPath := filepath.Join(t.TempDir(), "picked-light.css")
	if err := os.WriteFile(cssPath, []byte("/* @name 浅蓝微光 */\n/* @mode light */\n:root { --ddt-accent: #0284c7; }"), 0o644); err != nil {
		t.Fatalf("write temp css failed: %v", err)
	}
	hooks.pickedCSS = cssPath
	var pickResp struct {
		Cancelled bool            `json:"cancelled"`
		Theme     theme.ThemeInfo `json:"theme"`
		State     theme.State     `json:"state"`
	}
	code, raw = doJSONReq(t, cli, http.MethodPost, base+"/api/theme/pick-css", map[string]any{}, &pickResp)
	if code != http.StatusOK || pickResp.Cancelled || pickResp.Theme.Name != "浅蓝微光" || pickResp.Theme.Mode != "light" {
		t.Fatalf("POST /api/theme/pick-css failed: %d (%s)", code, string(raw))
	}

	code, _ = doJSONReq(t, cli, http.MethodPost, base+"/api/theme/reset", map[string]any{}, &st)
	if code != http.StatusOK || st.ActiveID != theme.BuiltinLightID || st.Previewing {
		t.Fatalf("POST /api/theme/reset failed: %d %+v", code, st)
	}

	// Delete the imported custom theme and check reload.
	code, _ = doJSONReq(t, cli, http.MethodPost, base+"/api/theme/delete", map[string]any{"id": customID}, &st)
	if code != http.StatusOK {
		t.Fatalf("POST /api/theme/delete failed: %d", code)
	}
}

func TestServerWallpaperUploadFetchClearAndPrefs(t *testing.T) {
	_, _, srv, _ := startThemeTestServer(t)
	cli := newShellAuthClient(srv)
	base := srv.URL()
	pngBytes := makeTestPNG(t)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("file", "wallpaper.png")
	if err != nil {
		t.Fatalf("CreateFormFile failed: %v", err)
	}
	if _, err := fw.Write(pngBytes); err != nil {
		t.Fatalf("write png part failed: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("multipart close failed: %v", err)
	}

	req, err := http.NewRequest(http.MethodPost, base+"/api/theme/wallpaper/upload", &body)
	if err != nil {
		t.Fatalf("NewRequest upload failed: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("upload wallpaper HTTP failed: %v", err)
	}
	rawUpload, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload wallpaper status = %d (%s)", resp.StatusCode, string(rawUpload))
	}
	var uploadResp struct {
		Wallpaper theme.WallpaperInfo `json:"wallpaper"`
		State     theme.State         `json:"state"`
	}
	if err := json.Unmarshal(rawUpload, &uploadResp); err != nil {
		t.Fatalf("unmarshal upload response: %v", err)
	}
	if !uploadResp.Wallpaper.Exists || !uploadResp.State.Wallpaper.Exists {
		t.Fatalf("expected wallpaper to exist after upload: %+v", uploadResp)
	}

	// Verify wallpaper binary serving.
	getResp, err := cli.Get(base + "/api/theme/wallpaper")
	if err != nil {
		t.Fatalf("GET /api/theme/wallpaper failed: %v", err)
	}
	gotBytes, _ := io.ReadAll(getResp.Body)
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK || !strings.Contains(getResp.Header.Get("Content-Type"), "image/png") {
		t.Fatalf("GET wallpaper unexpected status/content-type: %d %v", getResp.StatusCode, getResp.Header)
	}
	if !bytes.Equal(gotBytes, pngBytes) {
		t.Fatalf("GET wallpaper bytes mismatch: got %d want %d", len(gotBytes), len(pngBytes))
	}

	// Update scope / blur / dim / surface_opacity preferences and verify clamping + persistence in /api/state.
	code, rawPref := doJSONReq(t, cli, http.MethodPatch, base+"/api/preferences", map[string]any{
		"theme_wallpaper_scope": "sidebar",
		"theme_wallpaper_blur":  14,
		"theme_wallpaper_dim":   50,
		"theme_surface_opacity": 72,
	}, nil)
	if code != http.StatusOK {
		t.Fatalf("PATCH /api/preferences failed: %d (%s)", code, string(rawPref))
	}

	var appSt AppState
	code, _ = doJSONReq(t, cli, http.MethodGet, base+"/api/state", nil, &appSt)
	if code != http.StatusOK {
		t.Fatalf("GET /api/state failed: %d", code)
	}
	if appSt.Preferences.ThemeWallpaperScope != "sidebar" || appSt.Preferences.ThemeWallpaperBlur != 14 || appSt.Preferences.ThemeWallpaperDim != 50 || appSt.Preferences.ThemeSurfaceOpacity != 72 {
		t.Fatalf("unexpected theme wallpaper preferences: %+v", appSt.Preferences)
	}

	// Unknown scope falls back to global.
	code, _ = doJSONReq(t, cli, http.MethodPatch, base+"/api/preferences", map[string]any{
		"theme_wallpaper_scope": "weird",
	}, nil)
	if code != http.StatusOK {
		t.Fatalf("PATCH invalid scope failed: %d", code)
	}
	code, _ = doJSONReq(t, cli, http.MethodGet, base+"/api/state", nil, &appSt)
	if code != http.StatusOK || appSt.Preferences.ThemeWallpaperScope != "global" {
		t.Fatalf("expected invalid scope to normalize to global, got %q", appSt.Preferences.ThemeWallpaperScope)
	}

	// Clear wallpaper -> 404 on subsequent GET.
	var cleared theme.State
	code, _ = doJSONReq(t, cli, http.MethodDelete, base+"/api/theme/wallpaper", nil, &cleared)
	if code != http.StatusOK || cleared.Wallpaper.Exists {
		t.Fatalf("DELETE /api/theme/wallpaper failed: %d %+v", code, cleared)
	}
	afterDelResp, err := cli.Get(base + "/api/theme/wallpaper")
	if err != nil {
		t.Fatalf("GET wallpaper after delete failed: %v", err)
	}
	_ = afterDelResp.Body.Close()
	if afterDelResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 after wallpaper delete, got %d", afterDelResp.StatusCode)
	}
}
