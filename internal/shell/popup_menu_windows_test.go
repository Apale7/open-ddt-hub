//go:build windows

package shell

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"ddt-hub/internal/account"
)

func TestEscapeWin32MenuLabel(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"弹出独立窗口", "弹出独立窗口"},
		{"A&B · 经典4区", "A&&B · 经典4区"},
		{"退出账号\t中键", "退出账号\t中键"},
		{"R&D\tCtrl&W", "R&&D\tCtrl&&W"},
		{"\r\n  静音此号 \n", "静音此号"},
		{"   \t  ", ""},
	}
	for _, tc := range cases {
		if got := escapeWin32MenuLabel(tc.in); got != tc.want {
			t.Fatalf("escapeWin32MenuLabel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	longMain := strings.Repeat("弹", maxPopupMenuLabelRunes+10) + "\t中键"
	got := escapeWin32MenuLabel(longMain)
	mainPart, hintPart, ok := strings.Cut(got, "\t")
	if !ok || hintPart != "中键" {
		t.Fatalf("expected shortcut hint preserved, got %q", got)
	}
	if len([]rune(mainPart)) != maxPopupMenuLabelRunes || !strings.HasSuffix(mainPart, "…") {
		t.Fatalf("expected truncated label with ellipsis, got %q (len=%d)", mainPart, len([]rune(mainPart)))
	}
}

func TestSanitizePopupMenuItems(t *testing.T) {
	if _, ok := sanitizePopupMenuItems(nil); ok {
		t.Fatal("expected empty items to fail")
	}
	if _, ok := sanitizePopupMenuItems([]popupMenuItem{{Separator: true}, {Label: "仅标题", Disabled: true}}); ok {
		t.Fatal("expected menu with no selectable items to fail")
	}

	items, ok := sanitizePopupMenuItems([]popupMenuItem{
		{Separator: true},
		{Label: "A&B · 经典4区", Checked: true}, // empty ID => disabled header, checked stripped
		{Separator: true},
		{Separator: true},
		{ID: "detach", Label: "弹出独立窗口"},
		{ID: "empty_label", Label: "   "},
		{Separator: true},
		{ID: "close", Label: "退出账号\t中键"},
		{Separator: true},
	})
	if !ok {
		t.Fatal("expected sanitized items to succeed")
	}
	if len(items) != 5 {
		t.Fatalf("unexpected item count: got %d (%+v), want 5", len(items), items)
	}
	if !items[0].Disabled || items[0].Checked || items[0].Label != "A&&B · 经典4区" {
		t.Fatalf("unexpected header item: %+v", items[0])
	}
	if !items[1].Separator || items[2].ID != "detach" || !items[3].Separator || items[4].ID != "close" || items[4].Label != "退出账号\t中键" {
		t.Fatalf("unexpected menu structure: %+v", items)
	}
}

func TestComputePopupAnchorPx(t *testing.T) {
	bounds := rect{Left: 0, Top: 0, Right: 81, Bottom: 900}
	pt := computePopupAnchorPx(54, 100, 144, bounds)
	if pt.X != 81 || pt.Y != 150 {
		t.Fatalf("expected (81,150) at 150%% DPI, got (%d,%d)", pt.X, pt.Y)
	}
	clamped := computePopupAnchorPx(-10, 9999, 96, bounds)
	if clamped.X != 0 || clamped.Y != 900 {
		t.Fatalf("expected clamped (0,900), got (%d,%d)", clamped.X, clamped.Y)
	}
}

func TestHandleWindowPopupMenuValidationAndUnavailable(t *testing.T) {
	store, err := account.OpenStore(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{mgr: &Manager{store: store}}

	rec := httptest.NewRecorder()
	srv.handleWindowPopupMenu(rec, httptest.NewRequest(http.MethodGet, "/api/window/popup-menu", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", rec.Code)
	}

	rec = httptest.NewRecorder()
	srv.handleWindowPopupMenu(rec, httptest.NewRequest(http.MethodPost, "/api/window/popup-menu", strings.NewReader("{bad")))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json status = %d, want 400", rec.Code)
	}

	rec = httptest.NewRecorder()
	srv.handleWindowPopupMenu(rec, httptest.NewRequest(http.MethodPost, "/api/window/popup-menu", strings.NewReader(`{"items":[{"separator":true}]}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty menu status = %d, want 400", rec.Code)
	}

	body := bytes.NewBufferString(`{"items":[{"id":"mute","label":"静音此号"}],"use_cursor":true}`)
	rec = httptest.NewRecorder()
	srv.handleWindowPopupMenu(rec, httptest.NewRequest(http.MethodPost, "/api/window/popup-menu", body))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("desktop nil status = %d, want 503", rec.Code)
	}

	// Non-nil Window whose UI post fails (invalid HWND) must return 503 immediately instead of hanging.
	srv.mgr.desktop.Store(&Window{mainHWND: 0xDEAD, doneCh: make(chan struct{})})
	rec = httptest.NewRecorder()
	srv.handleWindowPopupMenu(rec, httptest.NewRequest(http.MethodPost, "/api/window/popup-menu", strings.NewReader(`{"items":[{"id":"mute","label":"静音此号"}],"use_cursor":true}`)))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("failed tryRunOnUI status = %d, want 503", rec.Code)
	}
}

func TestPopulateNativePopupMenuWin32(t *testing.T) {
	items, ok := sanitizePopupMenuItems([]popupMenuItem{
		{Label: "幸运&豌豆 · 经典4区", Disabled: true},
		{Separator: true},
		{ID: "detach", Label: "弹出独立窗口"},
		{ID: "mute", Label: "静音此号", Checked: true},
		{Separator: true},
		{ID: "close", Label: "退出账号\t中键"},
	})
	if !ok {
		t.Fatal("sanitizePopupMenuItems failed")
	}
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		t.Fatal("CreatePopupMenu failed")
	}
	defer procDestroyMenu.Call(menu)

	keys := populateNativePopupMenu(menu, items)
	wantKeys := []string{"detach", "mute", "close"}
	if len(keys) != len(wantKeys) {
		t.Fatalf("keys = %v, want %v", keys, wantKeys)
	}
	for i, k := range wantKeys {
		if keys[i] != k {
			t.Fatalf("keys[%d] = %q, want %q", i, keys[i], k)
		}
	}

	procGetMenuItemCount := modUser32.NewProc("GetMenuItemCount")
	procGetMenuState := modUser32.NewProc("GetMenuState")
	procGetMenuStringW := modUser32.NewProc("GetMenuStringW")
	const mfByPosition = 0x0400

	count, _, _ := procGetMenuItemCount.Call(menu)
	if int(count) != len(items) {
		t.Fatalf("GetMenuItemCount = %d, want %d", count, len(items))
	}
	headerState, _, _ := procGetMenuState.Call(menu, 0, mfByPosition)
	if headerState&(mfPopupDisabled|mfPopupGrayed) == 0 {
		t.Fatalf("expected header item disabled/grayed, state=0x%x", headerState)
	}
	sepState, _, _ := procGetMenuState.Call(menu, 1, mfByPosition)
	if sepState&mfSeparator == 0 {
		t.Fatalf("expected separator at pos 1, state=0x%x", sepState)
	}
	muteState, _, _ := procGetMenuState.Call(menu, 3, mfByPosition)
	if muteState&mfPopupChecked == 0 {
		t.Fatalf("expected mute item checked at pos 3, state=0x%x", muteState)
	}

	buf := make([]uint16, 128)
	n, _, _ := procGetMenuStringW.Call(menu, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), mfByPosition)
	if got := syscall.UTF16ToString(buf[:n]); got != "幸运&&豌豆 · 经典4区" {
		t.Fatalf("header label = %q, want %q", got, "幸运&&豌豆 · 经典4区")
	}
	n, _, _ = procGetMenuStringW.Call(menu, 5, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), mfByPosition)
	if got := syscall.UTF16ToString(buf[:n]); got != "退出账号\t中键" {
		t.Fatalf("close label = %q, want %q", got, "退出账号\t中键")
	}

	// Re-entrancy and closing guards must return immediately without invoking TrackPopupMenu.
	busyWin := &Window{mainHWND: 1, popupMenuOpen: true}
	if got := busyWin.showNativePopupMenuOnUI(items, nil, nil, nil, true); got != "" {
		t.Fatalf("busy window returned %q, want empty", got)
	}
	closingWin := &Window{mainHWND: 1, closingMain: true}
	if got := closingWin.showNativePopupMenuOnUI(items, nil, nil, nil, true); got != "" {
		t.Fatalf("closing window returned %q, want empty", got)
	}
}

func TestShouldRestoreFocusAfterNativePopupMenu(t *testing.T) {
	if !shouldRestoreFocusAfterNativePopupMenu("") {
		t.Fatal("menu cancel must restore previous focus")
	}
	for _, action := range []string{"detach", "dock", "minimize", "mute", "close", "reload"} {
		if shouldRestoreFocusAfterNativePopupMenu(action) {
			t.Fatalf("selected action %q must not prematurely restore main-stage focus before action executes", action)
		}
	}
}
