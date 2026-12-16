package flashhost

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

const (
	wmKillFocus = 0x0008
	focusMerge  = 60 * time.Millisecond
	focusRefill = 3 * time.Second
	focusBurst  = 6
)

// Only the UI thread observes transitions. A short, fixed batch combines
// related host/child messages without losing their order or sampling later.
type focusTrace struct {
	hostState, childState string
	request               focusRequest

	mu      sync.Mutex
	next    time.Time
	dropped int
	batch   focusBatch
	writing bool
}

type focusRequest struct {
	at     time.Time
	name   string
	target uintptr
	pid    uint32
}

type focusSample struct {
	at              time.Time
	event           string
	fg, focus, peer uintptr
	fgPID, peerPID  uint32
	request         focusRequest
}

type focusBatch struct {
	host, child, owner uintptr
	ownerPID           uint32
	n, dropped         int
	samples            [4]focusSample // two full transitions within the 800-character worker line limit
}

// Requests alone never produce output. A recent request is context, not
// proof that it caused a subsequent WM_ACTIVATE or WM_KILLFOCUS.
func (h *Host) noteFocusRequestOnUI(name string, target uintptr, pid uint32) {
	h.focusLog.request = focusRequest{at: time.Now(), name: name, target: target, pid: pid}
}

func traceFlashFocus(hwnd, msg, peer uintptr) uintptr {
	if h := hostForFlashWindow(hwnd); h != nil {
		h.traceFocusOnUI(msg, msg == wmSetFocus, peer)
	}
	return 0
}

func focusWindowPID(hwnd uintptr) uint32 {
	var pid uint32
	if hwnd != 0 {
		_, _ = windows.GetWindowThreadProcessId(windows.HWND(hwnd), &pid)
	}
	return pid
}

func (t *focusTrace) transition(msg uintptr, active bool) string {
	state, event := &t.childState, "blur"
	if msg == wmActivate {
		state, event = &t.hostState, "inactive"
		if active {
			event = "active"
		}
	} else if active {
		event = "focus"
	}
	if *state == event {
		return ""
	}
	*state = event
	return event
}

// Permit a burst of switches, then replenish one line every three seconds.
// Check before querying Windows. No polling or idle timer.
func (t *focusTrace) admit(now time.Time) bool {
	if t.writing || t.batch.n == len(t.batch.samples) {
		t.dropped++
		return false
	}
	if t.batch.n != 0 {
		return true
	}
	if t.next.After(now.Add((focusBurst - 1) * focusRefill)) {
		t.dropped++
		return false
	}
	if t.next.Before(now) {
		t.next = now
	}
	t.next = t.next.Add(focusRefill)
	return true
}

func (h *Host) traceFocusOnUI(msg uintptr, active bool, peer uintptr) {
	t := &h.focusLog
	event := t.transition(msg, active)
	if event == "" {
		return
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.admit(now) {
		return
	}
	b := &t.batch
	if b.n == 0 {
		b.host, b.child, b.owner = h.hwnd, h.cachedChildHWND, h.ownerHWND
		b.ownerPID = focusWindowPID(b.owner)
		time.AfterFunc(focusMerge, t.flush)
	}
	fg, _, _ := procGetForegroundWindowFH.Call()
	focus, _, _ := procGetFocusFH.Call()
	s := focusSample{at: now, event: event, fg: fg, fgPID: focusWindowPID(fg),
		focus: focus, peer: peer, peerPID: focusWindowPID(peer)}
	if !t.request.at.IsZero() && now.Sub(t.request.at) <= 500*time.Millisecond {
		s.request = t.request
	}
	b.samples[b.n] = s
	b.n++
}

func (t *focusTrace) flush() {
	t.mu.Lock()
	b := t.batch
	b.dropped = t.dropped
	t.batch, t.dropped, t.writing = focusBatch{}, 0, true
	t.mu.Unlock()

	// Never hold the lock or block the Flash thread on the worker stderr pipe.
	log.Print(b.line())
	t.mu.Lock()
	t.writing = false
	t.mu.Unlock()
}

func (b *focusBatch) line() string {
	var out strings.Builder
	start := b.samples[0].at
	fmt.Fprintf(&out, "[focus] at=%s host=%X child=%X owner=%X/%d", start.Format("15:04:05.000"), b.host, b.child, b.owner, b.ownerPID)
	if b.dropped != 0 {
		fmt.Fprintf(&out, " skipped=%d", b.dropped)
	}
	var prev focusRequest
	for _, s := range b.samples[:b.n] {
		if r := s.request; r.name != "" && r != prev {
			fmt.Fprintf(&out, " req=%s(-%dms)", r.name, s.at.Sub(r.at).Milliseconds())
			if r.pid != 0 || r.target != 0 {
				fmt.Fprintf(&out, " target=%X/%d", r.target, r.pid)
			}
			prev = r
		}
		fmt.Fprintf(&out, " +%dms:%s fg=%X/%d focus=%X peer=%X/%d", s.at.Sub(start).Milliseconds(), s.event, s.fg, s.fgPID, s.focus, s.peer, s.peerPID)
	}
	return out.String()
}
