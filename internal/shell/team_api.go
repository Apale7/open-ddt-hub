//go:build windows

package shell

import (
	"encoding/json"
	"net/http"

	"ddt-hub/internal/account"
)

// handleTeams edits saved account collections only. Login, session order and
// detached window operations have separate entry points.
func (s *Server) handleTeams(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req account.TeamEdit
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.teamLaunchMu.Lock()
	defer s.mgr.teamLaunchMu.Unlock()
	result, err := s.mgr.Store().ApplyTeamEdit(req)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.mgr.pruneRuntimeTeamAssignments()
	s.mgr.BroadcastState()
	if result == nil {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return
	}
	writeJSON(w, http.StatusOK, result)
}
