//go:build windows

package worker

import "ddt-hub/internal/protocol"

type StreamerWorkerReport struct{}

type workerPVPBridge struct{}

func startWorkerPVPBridge(sendReport func(WorkerReport)) *workerPVPBridge { return nil }
func (b *workerPVPBridge) Close()                                         {}
func (b *workerPVPBridge) Observe(ev protocol.StreamEvent)                {}
func needsStreamerCatalogTap() bool                                       { return false }
