//go:build windows

package worker

import "ddt-hub/internal/protocol"

type ProWorkerReport struct{}

type workerExtObserver struct{}

func startWorkerExtObserver(_ bool, _ *protocol.ClassicBridge, _ string, _ func(WorkerReport)) *workerExtObserver {
	return nil
}

func (o *workerExtObserver) OnlineReport() ProWorkerReport  { return ProWorkerReport{} }
func (o *workerExtObserver) URL() string                    { return "" }
func (o *workerExtObserver) Close()                         {}
func (o *workerExtObserver) SetActive(_ bool)               {}
func (o *workerExtObserver) Observe(_ protocol.StreamEvent) {}
