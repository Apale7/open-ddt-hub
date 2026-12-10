//go:build windows

package worker

import "runtime/debug"

const (
	workerGoGCPercent   = 150
	workerGoMemoryLimit = 256 << 20 // 256 MiB soft safety ceiling
)

// TuneWorkerRuntimeMemory keeps the Go runtime GC relaxed inside Flash worker processes
// (GOGC=150 with a 256MiB soft safety ceiling) to minimize STW pauses against Flash OCX's
// high-frequency IAT callbacks (QPC/timers/paint). Flash's native C++ heaps account for
// ~97% of worker RAM while Go's live heap is only ~5-15MiB; physical page reclamation is
// left to the Windows Memory Manager rather than forced HeapCompact / WorkingSet evictions.
func TuneWorkerRuntimeMemory() {
	debug.SetGCPercent(workerGoGCPercent)
	debug.SetMemoryLimit(workerGoMemoryLimit)
}
