//go:build windows

package shell

import (
	"ddt-hub/internal/account"
	"ddt-hub/internal/worker"
)

type playmodSessionFields struct{}

type playmodWindowFields struct{}

type playmodNoopInput struct{}

func (*managedSession) playmodSpeedOverrideLocked() (float64, bool) { return 0, false }
func (*managedSession) playmodMuteOverrideLocked() *bool            { return nil }

func (m *Manager) EffectivePreferencesForActive() account.Preferences {
	return m.store.Preferences()
}
func (*Manager) isActiveManualSpeedLockedOff() bool { return false }
func (*Manager) EmergencyResetAllPlaymod()          {}
func (*Manager) ingestPlaymodWorkerReportLocked(_ *managedSession, _ worker.WorkerReport) (bool, string, *playmodNoopInput) {
	return false, "", nil
}
func (*Manager) pushPlaymodInputToWorker(_ string, _ playmodNoopInput) {}

func (*Window) hidePlaymodOverlayOnUI()                  {}
func (*Window) syncPlaymodOverlayOnUI(_ StageLayoutInfo) {}
func (*Window) destroyPlaymodOverlayOnUI()               {}
