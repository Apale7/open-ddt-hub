//go:build windows

package shell

import (
	"net/http"

	"ddt-hub/internal/account"
)

type proPreferencesPatch struct{}

func (s *Server) registerProRoutes(mux *http.ServeMux) {}

func hasProPreferencesPatch(patch proPreferencesPatch) bool {
	return false
}

func applyProPreferencesPatch(p *account.Preferences, patch proPreferencesPatch) {}

func afterProPreferencesUpdate(mgr *Manager, prev account.Preferences, patch proPreferencesPatch) {}
