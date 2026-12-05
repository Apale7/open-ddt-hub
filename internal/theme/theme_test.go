package theme

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExtractAndValidateCSS(t *testing.T) {
	aiReply := "好的，已为你定制赛博风格：\n\n```css\n/*\n * @name 赛博霓虹\n * @author DeepSeek\n * @mode dark\n */\n:root {\n  --ddt-accent: #ff2e93;\n  --ddt-native-sash: #1e2230;\n  --ddt-native-dark-titlebar: 1;\n}\n[data-ddt-part=\"account-card\"] {\n  border-radius: 10px;\n}\n```\n\n直接导入即可使用！"

	parsed, err := ValidateAndParseCSS(aiReply)
	if err != nil {
		t.Fatalf("ValidateAndParseCSS failed: %v", err)
	}
	if parsed.Name != "赛博霓虹" || parsed.Author != "DeepSeek" || parsed.Mode != "dark" {
		t.Fatalf("unexpected parsed metadata: %+v", parsed)
	}
	if parsed.Native.SashColor != "#1E2230" || !parsed.Native.DarkTitlebar {
		t.Fatalf("unexpected native theme extraction: %+v", parsed.Native)
	}
	if !strings.HasPrefix(parsed.WrappedCSS, "@layer user-theme {") {
		t.Fatalf("expected wrapped @layer user-theme, got %q", parsed.WrappedCSS)
	}
}

func TestValidateCSSRejectsBrokenBracesAndRemoteURLs(t *testing.T) {
	cases := []struct {
		name string
		css  string
	}{
		{"unclosed_brace", `:root { --ddt-accent: #fff;`},
		{"unclosed_comment", `/* unfinished :root {}`},
		{"remote_url", `[data-ddt-layer="wallpaper"] { background: url(https://evil.com/bg.jpg); }`},
		{"import_rule", `@import url("https://evil.com/a.css");`},
		{"svg_script", `body { background: url("data:image/svg+xml,<svg><script>alert(1)</script></svg>"); }`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ValidateAndParseCSS(tc.css); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestThemeManagerPreviewConfirmCancelAndWallpaper(t *testing.T) {
	dir := t.TempDir()
	var persisted string
	var changes int

	mgr := NewManager(dir, BuiltinLightID, func(id string) {
		persisted = id
	}, func() {
		changes++
	})
	defer mgr.Close()

	// Import with explicit name overriding BuiltinDarkCSS's embedded @name
	info, st, err := mgr.ImportCSS("测试暗黑", BuiltinDarkCSS, "", true, true)
	if err != nil {
		t.Fatalf("ImportCSS failed: %v", err)
	}
	if info.Name != "测试暗黑" || st.ActiveName != "测试暗黑" {
		t.Fatalf("expected explicit name to override @name and survive Select scanLocked, got info=%q active=%q", info.Name, st.ActiveName)
	}
	if !st.Previewing || st.ActiveID != info.ID || st.PreviousID != BuiltinLightID {
		t.Fatalf("expected preview state, got %+v", st)
	}
	if persisted != "" {
		t.Fatalf("preview must not overwrite persisted theme ID, got %q", persisted)
	}

	// Reload from disk and verify custom @name persisted cleanly inside the .css file
	stReload := mgr.Reload()
	if stReload.ActiveName != "测试暗黑" {
		t.Fatalf("expected Reload to preserve overridden @name 测试暗黑, got %q", stReload.ActiveName)
	}

	// Cancel preview restores light
	stAfterCancel, cancelled := mgr.CancelPreview()
	if !cancelled || stAfterCancel.ActiveID != BuiltinLightID || stAfterCancel.Previewing {
		t.Fatalf("CancelPreview failed: %+v", stAfterCancel)
	}

	// Select dark persistently
	stDark, err := mgr.Select(BuiltinDarkID, false)
	if err != nil || stDark.ActiveID != BuiltinDarkID || stDark.ActiveMode != "dark" || persisted != BuiltinDarkID {
		t.Fatalf("Select dark failed: err=%v persisted=%q st=%+v", err, persisted, stDark)
	}

	// Save and verify PNG wallpaper
	pngStub := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	wInfo, wState, err := mgr.SaveWallpaper("bg.png", pngStub)
	if err != nil {
		t.Fatalf("SaveWallpaper failed: %v", err)
	}
	if !wInfo.Exists || !wState.Wallpaper.Exists {
		t.Fatalf("expected wallpaper to exist")
	}
	p, mime, ok := mgr.WallpaperFile()
	if !ok || mime != "image/png" {
		t.Fatalf("unexpected WallpaperFile: ok=%v mime=%q", ok, mime)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("wallpaper missing on disk: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, info.Filename)); err != nil {
		t.Fatalf("custom CSS file missing on disk: %v", err)
	}

	// Delete custom theme
	if _, err := mgr.DeleteCustom(info.ID); err != nil {
		t.Fatalf("DeleteCustom failed: %v", err)
	}
	if changes == 0 {
		t.Fatalf("expected onChange callbacks")
	}
}
