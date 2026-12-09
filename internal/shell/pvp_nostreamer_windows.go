//go:build windows

package shell

import (
	"net/http"

	"ddt-hub/internal/account"
	"ddt-hub/internal/worker"
)

type StreamerSessionView struct{}
type StreamerAppState struct{}
type streamerSessionFields struct{}
type streamerPreferencesPatch struct{}

func cloneStreamerSessionView(src, dst *SessionView) {}
func (m *Manager) fillStreamerAppState(_ *StreamerAppState) {}
func hasStreamerWorkerReport(rep worker.WorkerReport) bool {
	return false
}
func (ms *managedSession) applyStreamerReportLocked(rep worker.WorkerReport, isActive bool) (bool, bool) {
	return false, false
}
func (m *Manager) handleStreamerPostReport(pvpChanged, isActive, autoOpenTrigger bool) {}
func (m *Manager) syncLiveCanvasPVPHUD()                             {}
func (m *Manager) syncLiveCanvasPVPHUDToChannel(ch *liveCanvasChannel) {}

func hasStreamerPreferencesPatch(p streamerPreferencesPatch) bool               { return false }
func isStreamerVisualPatch(p streamerPreferencesPatch) bool                     { return false }
func applyStreamerPreferencesPatch(dst *account.Preferences, p streamerPreferencesPatch) {}
func afterStreamerPreferencesUpdate(mgr *Manager, patch streamerPreferencesPatch)        {}
func (s *Server) registerStreamerRoutes(mux *http.ServeMux)                              {}
