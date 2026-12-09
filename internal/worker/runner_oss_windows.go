//go:build windows

package worker

import "ddt-hub/internal/protocol"

func resolveDirectWorkerLaunch(payload *LaunchPayload, _, _ string, sendReport func(WorkerReport)) (*protocol.GameLaunchParams, []protocol.SessionCookie, bool) {
	payload.Password = ""
	sendReport(WorkerReport{
		Stage:     "error",
		ErrorCode: "browser_login_required",
		Error:     "请通过内嵌浏览器完成登录后进入游戏",
	})
	return nil, nil, false
}
