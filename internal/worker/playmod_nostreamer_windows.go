//go:build windows

package worker

import (
	"ddt-hub/internal/flashhost"
	"ddt-hub/internal/protocol"
)

type PlaymodWorkerReport struct{}

type workerPlaymodBridge struct{}

func startWorkerPlaymodBridge(_, _ string, _ func(WorkerReport)) *workerPlaymodBridge {
	return nil
}

func (*workerPlaymodBridge) Close()                         {}
func (*workerPlaymodBridge) SetActive(bool)                 {}
func (*workerPlaymodBridge) ObserveProtocol(protocol.StreamEvent) {}
func (*workerPlaymodBridge) AttachHost(*flashhost.Host)     {}
func (*workerPlaymodBridge) OnlineReport() PlaymodWorkerReport {
	return PlaymodWorkerReport{}
}
