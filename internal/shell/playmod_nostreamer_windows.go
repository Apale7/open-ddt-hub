//go:build windows

package shell

import (
	"ddt-hub/internal/account"
	"ddt-hub/internal/worker"
)

type playmodManagerFields struct{}

type playmodSessionFields struct{}

type playmodWindowFields struct{}

type liveCanvasPlaymodState struct{}

type playmodNoopInput struct{}

func (*managedSession) playmodSpeedOverrideLocked() (float64, bool) { return 0, false }
func (*managedSession) playmodMuteOverrideLocked() *bool            { return nil }

func (*Manager) initPlaymodManager()                                   {}
func (*Manager) closePlaymodManager()                                  {}
func (*Manager) syncLiveCanvasPlaymod()                                {}
func (*Manager) syncLiveCanvasPlaymodToChannel(_ *liveCanvasChannel)   {}
func (m *Manager) EffectivePreferencesForActive() account.Preferences {
	return m.store.Preferences()
}
func (*Manager) isActiveManualSpeedLockedOff() bool { return false }
func (*managedSession) playmodManualSpeedLockedOffLocked() bool { return false }
func (*Manager) isPlaymodDemanded() bool            { return false }
func (*Manager) EmergencyResetAllPlaymod()          {}
func (*Manager) ingestPlaymodWorkerReportLocked(_ *managedSession, _ worker.WorkerReport) (bool, string, *playmodNoopInput) {
	return false, "", nil
}
func (*Manager) pushPlaymodInputToWorker(_ string, _ playmodNoopInput) {}

func (*Window) hidePlaymodOverlayOnUI()                  {}
func (*Window) syncPlaymodOverlayOnUI(_ StageLayoutInfo) {}
func (*Window) destroyPlaymodOverlayOnUI()               {}

func (*liveCanvasApp) pollPlaymodOverlay() bool                     { return false }
func (*liveCanvasApp) snapshotPlaymodOverlayBGRA(_, _ int) gpuOverlayFrame { return gpuOverlayFrame{} }
func (*liveCanvasApp) closePlaymodOverlay()                         {}
