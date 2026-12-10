//go:build windows

package worker

import (
	"fmt"
	"os"
	"runtime/debug"
	"testing"
	"unsafe"
)

func TestTuneWorkerRuntimeMemory(t *testing.T) {
	prevGC := debug.SetGCPercent(-1)
	prevLimit := debug.SetMemoryLimit(-1)
	defer func() {
		debug.SetGCPercent(prevGC)
		debug.SetMemoryLimit(prevLimit)
	}()

	TuneWorkerRuntimeMemory()

	gotGC := debug.SetGCPercent(-1)
	gotLimit := debug.SetMemoryLimit(-1)
	if gotGC != workerGoGCPercent {
		t.Fatalf("expected GOGC=%d, got %d", workerGoGCPercent, gotGC)
	}
	if gotLimit != workerGoMemoryLimit {
		t.Fatalf("expected GOMEMLIMIT=%d, got %d", workerGoMemoryLimit, gotLimit)
	}
}

func TestFrameChannelHoldVisibleAndHeaderSize(t *testing.T) {
	if sz := unsafe.Sizeof(ShmHeader{}); sz > ShmHeaderSize {
		t.Fatalf("ShmHeader size %d exceeds ShmHeaderSize %d", sz, ShmHeaderSize)
	}
	name := fmt.Sprintf("Local\\DDTHubHoldVisTest_%d", os.Getpid())
	fc, err := CreateFrameChannel(name)
	if err != nil {
		t.Fatalf("CreateFrameChannel: %v", err)
	}
	defer fc.Close()

	if fc.HoldVisible() {
		t.Fatalf("expected HoldVisible=false initially")
	}
	fc.SetHoldVisible(true)
	if !fc.HoldVisible() {
		t.Fatalf("expected HoldVisible=true after SetHoldVisible(true)")
	}
	fc.SetHoldVisible(false)
	if fc.HoldVisible() {
		t.Fatalf("expected HoldVisible=false after SetHoldVisible(false)")
	}
}
