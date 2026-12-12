//go:build windows

package flashhost

import (
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// Flash 19 uses a 500 ms one-shot with 250 ms tolerance while a settled
// window is asleep. Changing visibility or clock speed alone cannot wake a
// wait already in progress. Match only this observed, callback-free idle wait.
// Leave the periodic audio timers and the 1 s maintenance timer alone.
func isHiddenFrameWait(due int64, period int32, completion, arg, wakeCtx uintptr, tolerance uint32) bool {
	return due == -5_000_000 && tolerance == 250 && period == 0 &&
		completion == 0 && arg == 0 && wakeCtx == 0
}

type hiddenFrameWait struct {
	mu       sync.Mutex
	source   atomic.Uintptr
	owned    syscall.Handle
	deadline time.Time
	closed   bool
}

// Only a single-host worker can attribute a wait to a particular window.
// Keep the lock across the original SetWaitableTimerEx call so a concurrent
// switch to full-rate sync cannot miss the registration.
func (h *Host) beginHiddenWait(timer uintptr) *hiddenFrameWait {
	w := &h.hiddenWait
	w.mu.Lock()
	if w.closed || !h.movieSettled.Load() || !h.paintHidden.Load() || h.bgSync.Load() {
		w.mu.Unlock()
		return nil
	}
	w.clearLocked()
	w.source.Store(timer)
	return w
}

func (w *hiddenFrameWait) finishRegistration(ok bool, due int64) {
	defer w.mu.Unlock()
	if ok && due < 0 {
		proc, err := syscall.GetCurrentProcess()
		var copyHandle syscall.Handle
		if err == nil && syscall.DuplicateHandle(proc, syscall.Handle(w.source.Load()), proc, &copyHandle, 0, false, syscall.DUPLICATE_SAME_ACCESS) == nil {
			w.owned = copyHandle
			w.deadline = time.Now().Add(time.Duration(-due) * 100)
			return
		}
	}
	w.clearLocked()
}

func (w *hiddenFrameWait) clearLocked() {
	w.source.Store(0)
	if w.owned != 0 {
		syscall.CloseHandle(w.owned)
		w.owned = 0
	}
	w.deadline = time.Time{}
}

// A new use of the same timer supersedes the idle request. Do not acquire
// any locks for unrelated timers during normal animation.
func (w *hiddenFrameWait) forgetIfReused(timer uintptr) {
	if timer != 0 && w.source.Load() == timer {
		w.mu.Lock()
		if w.source.Load() == timer {
			w.clearLocked()
		}
		w.mu.Unlock()
	}
}

func (w *hiddenFrameWait) release(wake bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if wake && !w.closed && w.owned != 0 && time.Until(w.deadline) > time.Millisecond && addrSpeedSetWaitableTimer != 0 {
		// Only the duplicate is used. Flash may already have closed its own
		// handle and Windows may have recycled that handle value.
		due := minFastRealWait100ns
		syscall.SyscallN(addrSpeedSetWaitableTimer, uintptr(w.owned), uintptr(unsafe.Pointer(&due)), 0, 0, 0, 0)
	}
	w.clearLocked()
}

func (w *hiddenFrameWait) close() {
	w.mu.Lock()
	w.closed = true
	w.clearLocked()
	w.mu.Unlock()
}
