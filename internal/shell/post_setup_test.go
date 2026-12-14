package shell

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"ddt-hub/internal/account"
)

func TestPostSetupNoticeStateAndDismiss(t *testing.T) {
	dir := t.TempDir()
	st, err := account.OpenStore(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	mgr, err := NewManager(st)
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	defer mgr.Close()

	installDir := filepath.Join(dir, "InstallRoot")
	mgr.SetPostSetupNotice(installDir, dir)

	full := mgr.State()
	if full.PostSetupNotice == nil || full.PostSetupNotice.InstallDir != filepath.Clean(installDir) {
		t.Fatalf("expected PostSetupNotice in State(), got %+v", full.PostSetupNotice)
	}
	lite := mgr.StateLite()
	if lite.PostSetupNotice == nil || lite.PostSetupNotice.InstallDir != filepath.Clean(installDir) {
		t.Fatalf("expected PostSetupNotice in StateLite(), got %+v", lite.PostSetupNotice)
	}
	frame := string((&StateBroadcast{mgr: mgr, lite: lite}).LiteSSEFrame())
	if !strings.Contains(frame, `"post_setup_notice"`) {
		t.Fatalf("expected LiteSSEFrame to contain post_setup_notice, got %s", frame)
	}

	srv := &Server{mgr: mgr}
	req := httptest.NewRequest(http.MethodPost, "/api/actions/dismiss-setup-notice", nil)
	rec := httptest.NewRecorder()
	srv.handleDismissSetupNotice(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]bool
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !body["ok"] {
		t.Fatalf("unexpected dismiss response: %s", rec.Body.String())
	}
	if after := mgr.State(); after.PostSetupNotice != nil {
		t.Fatalf("expected PostSetupNotice cleared after dismiss, got %+v", after.PostSetupNotice)
	}
}
