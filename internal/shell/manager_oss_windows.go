//go:build windows

package shell

import (
	"context"
	"errors"

	"ddt-hub/internal/account"
	"ddt-hub/internal/protocol"
	appruntime "ddt-hub/internal/runtime"
	"ddt-hub/internal/worker"
)

type ProSessionView struct{}

type proSessionFields struct{}

type ProAppState struct{}

type proManagerFields struct{}

func (m *Manager) initPro(rt appruntime.Status) {}

func (m *Manager) closeProBeforeWorkers() {}

func (m *Manager) closeProAfterWorkers() {}

func (m *Manager) incidentCaptureEnabledPro(account.Preferences) bool { return false }

func (m *Manager) trackPerfIncidentPro(string, worker.PerfIncident) {}

func (m *Manager) fillProAppState(_ *ProAppState, _ bool, _, _ int) {}

func (m *Manager) checkLaunchAllowedPro() error {
	return nil
}

func (m *Manager) ensureLaunchRuntimeEdition(rt appruntime.Status) (appruntime.Status, error) {
	if !rt.OCXReady || rt.OCXPath == "" {
		return rt, errors.New("未检测到可用的 64 位 Flash 运行时，请先安装系统级 Flash 或在设置中导入本地 .ocx 文件")
	}
	return rt, nil
}

func (m *Manager) afterRuntimeRefreshEdition(_ appruntime.Status) {}

func (m *Manager) isAccountOnlineGuardedPro(_ string) bool {
	return false
}

func (m *Manager) launchDirectSessionPro(
	accountID string,
	accView account.AccountView,
	resolved account.ResolvedCredentials,
	prefs account.Preferences,
	sessID, reportURL, teamID string,
	hooks ShellHooks,
	focus, manualMuted, initialMuted, sessSpeedEnabled bool,
	sessSpeedTarget, effSpeed float64,
) (*SessionView, error) {
	return nil, errors.New("当前渠道需要使用内嵌浏览器完成登录")
}

func (m *Manager) tryFallbackDirectLoginPro(rep worker.WorkerReport) bool {
	return false
}

func (ms *managedSession) markLaunchedNowPro() {}

func (ms *managedSession) recordSessionExitPro() (int64, bool) {
	return 0, false
}

func (m *Manager) trackWorkerExitPro(unexpectedExit bool, exitSrvKey string, exitElapsedMs int64, reportMissingFunnel bool, err error) {
}

func (ms *managedSession) buildFunnelEventPro(rep worker.WorkerReport) any {
	return nil
}

func (ms *managedSession) applyRoomPro(room *protocol.RoomState) {}

func (m *Manager) flushFunnelEventPro(ev any) {}

func (m *Manager) trackFeaturePro(view, result string) {}

func (m *Manager) syncEditionSessionContext() {}

func (ms *managedSession) applyExtReportPro(rep worker.WorkerReport) bool { return false }

func (m *Manager) notifyExtPro() {}

func (m *Manager) isExtObserverDemandedPro() bool { return false }

func (m *Manager) isExtBridgeEnabledPro() bool { return false }

func (m *Manager) prepareSevenRoadRechargeSessionPro(
	_ context.Context,
	_, accountID string,
	_ []protocol.SessionCookie,
) ([]protocol.SessionCookie, string, string) {
	if resolved, err := m.store.ResolveLaunchCredentials(accountID); err == nil {
		return nil, resolved.Account.Username, resolved.Password
	}
	return nil, "", ""
}
