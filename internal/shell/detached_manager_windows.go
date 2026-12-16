//go:build windows

package shell

import (
	"ddt-hub/internal/account"
	"ddt-hub/internal/worker"
)

// The focused account drives audio, hotkeys and live capture. A different
// account may remain visible on the main stage while a popup has focus.
func (m *Manager) dockedIDLocked() string {
	for _, s := range m.sessions {
		if s.view.ID == m.activeSessionID && !s.view.Detached {
			return s.view.ID
		}
	}
	for _, s := range m.sessions {
		if s.view.ID == m.dockedSessionID && !s.view.Detached {
			return s.view.ID
		}
	}
	return m.nearestDockedLocked(0)
}

func (m *Manager) nearestDockedLocked(index int) string {
	for i := index; i < len(m.sessions); i++ {
		if !m.sessions[i].view.Detached {
			return m.sessions[i].view.ID
		}
	}
	for i := min(index, len(m.sessions)) - 1; i >= 0; i-- {
		if !m.sessions[i].view.Detached {
			return m.sessions[i].view.ID
		}
	}
	return ""
}

func (m *Manager) selectDockedLocked() { m.dockedSessionID = m.dockedIDLocked() }

func (m *Manager) DockedSessionID() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.dockedIDLocked()
}

func (m *Manager) sessionViewByID(id string) (SessionView, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ms := range m.sessions {
		if ms.view.ID == id {
			return ms.view, true
		}
	}
	return SessionView{}, false
}

func (m *Manager) SessionHostHWND(id string) uintptr {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ms := range m.sessions {
		if ms.view.ID == id && ms.shm != nil {
			return ms.shm.FlashHostHWND()
		}
	}
	return 0
}

func (m *Manager) SessionFrameChannel(id string) *worker.FrameChannel {
	if m == nil || id == "" {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ms := range m.sessions {
		if ms.view.ID == id {
			return ms.shm
		}
	}
	return nil
}

func (m *Manager) SessionWorkerPID(id string) uint32 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ms := range m.sessions {
		if ms.view.ID == id && ms.shm != nil {
			return ms.shm.WorkerPID()
		}
	}
	return 0
}

func setWorkerLayout(ch *worker.FrameChannel, l StageLayoutInfo) {
	ch.SetStageLayout(l.MainHWND, l.HostVisible, l.StageX, l.StageY, l.StageW, l.StageH)
}

func (m *Manager) setDetachedStage(id string, l StageLayoutInfo) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ms := range m.sessions {
		if ms.view.ID != id || !ms.view.Detached {
			continue
		}
		if ms.detachedLayout == l {
			return false
		}
		ms.detachedLayout = l
		if ms.shm != nil {
			setWorkerLayout(ms.shm, l)
			ms.shm.SetActive(true)
			ms.shm.SetHoldVisible(false)
			wakeWorkerHost(ms.shm)
		}
		return true
	}
	return false
}

// Only touch selected live sessions. Never initiate a login, reorder tabs or
// replace a worker. Set its new geometry before waking it with the new flags.
func (m *Manager) changeWindowOwners(layouts map[string]StageLayoutInfo, detach bool, main StageLayoutInfo, focus string) {
	p := m.store.Preferences()
	m.mu.Lock()
	first := -1
	for i, ms := range m.sessions {
		l, ok := layouts[ms.view.ID]
		if !ok || ms.view.Detached == detach {
			continue
		}
		if ms.view.ID == m.dockedSessionID || ms.view.ID == m.activeSessionID {
			first = i
		}
		ms.view.Detached = detach
		if !detach {
			ms.detachedLayout = StageLayoutInfo{}
			l = main
		} else {
			ms.detachedLayout = l
		}
		if ms.shm != nil {
			setWorkerLayout(ms.shm, l)
			ms.shm.SetHoldVisible(false)
		}
	}
	if detach && first >= 0 {
		m.dockedSessionID = m.nearestDockedLocked(first)
	}
	if focus != "" && focus != m.activeSessionID {
		for _, ms := range m.sessions {
			if ms.view.ID == focus {
				m.activeSessionID = focus
				m.bumpPublicRev()
				break
			}
		}
	}
	m.syncActiveAndAudioLocked(p.GlobalMute, p.AudioFollow, false)
	m.syncWorkersBackgroundCaptureLocked(p)
	for _, ms := range m.sessions {
		if _, ok := layouts[ms.view.ID]; ok && ms.shm != nil {
			wakeWorkerHost(ms.shm)
		}
	}
	m.mu.Unlock()
	m.syncEditionSessionContext()
	m.notifyActiveHooks(false)
	m.pushLiveCanvasMetadata()
	m.nudgeLiveCapture()
	m.BroadcastState()
}

// A focus notification from Windows must not request focus back. Otherwise
// rapid clicks between two popups race queued SetForegroundWindow calls.
func (m *Manager) observeWindowFocus(id string) {
	if id == "" {
		return
	}
	p := m.store.Preferences()
	m.mu.Lock()
	if id == m.activeSessionID || m.closing {
		m.mu.Unlock()
		return
	}
	for _, ms := range m.sessions {
		if ms.view.ID != id || (!ms.view.Detached && id != m.dockedIDLocked()) {
			continue
		}
		m.activeSessionID = id
		m.bumpPublicRev()
		cleared := m.clearSessionChatsLocked(ms)
		m.syncActiveAndAudioLocked(p.GlobalMute, p.AudioFollow, false)
		m.syncWorkersBackgroundCaptureLocked(p)
		m.mu.Unlock()
		m.syncEditionSessionContext()
		if cleared {
			m.notifyChatBubbleHooks()
		}
		m.pushLiveCanvasMetadata()
		m.nudgeLiveCapture()
		if w := m.desktop.Load(); w != nil {
			w.runOnUI(func() {
				if !w.closingMain {
					w.syncFocusedOverlaysOnUI(w.computeStageLayoutOnUI())
				}
			})
		}
		m.BroadcastState()
		return
	}
	m.mu.Unlock()
}

func (m *Manager) queueDetachedRefresh() {
	w := m.desktop.Load()
	if w == nil || !w.hasFrames.Load() || !w.framesPending.CompareAndSwap(false, true) {
		return
	}
	w.runOnUI(func() {
		w.framesPending.Store(false)
		if len(w.frames) != 0 {
			w.reconcileFramesOnUI()
		}
	})
}

func (m *Manager) changeHomeMode(layout string) {
	if layout == "launchpad" {
		// Also dismiss standalone test previews, even with no sessions to move.
		m.ClearChatUnread("")
	}
	if w := m.desktop.Load(); w != nil {
		w.runOnUI(func() {
			if w.closingMain || m.store.Preferences().HomeLayout != layout {
				return
			}
			views := w.sessionViews()
			ids := make([]string, 0, len(views))
			for _, v := range views {
				ids = append(ids, v.AccountID)
			}
			action := "dock"
			if layout == "launchpad" {
				action = "detach"
			}
			if len(ids) > 0 {
				_, _ = w.applyWindowActionOnUI(windowRequest{Action: action, AccountIDs: ids})
			}
		})
	}
}

func (m *Manager) hostStageFor(id string) (StageLayoutInfo, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, ms := range m.sessions {
		if ms.view.ID == id && ms.view.Detached {
			return ms.detachedLayout, true
		}
	}
	return StageLayoutInfo{}, false
}

func (m *Manager) toggleLocalSpeed(id string, value float64) {
	if value > 0 {
		value = account.NormalizeSpeedValue(value)
	}
	m.mu.RLock()
	needConfirm := false
	for _, ms := range m.sessions {
		if ms.view.ID != id || !ms.view.Detached {
			continue
		}
		if ms.playmodManualSpeedLockedOffLocked() {
			m.mu.RUnlock()
			return
		}
		if value > 0 {
			needConfirm = value != 1 && (!ms.speedEnabled || ms.speedTarget != value)
		} else {
			needConfirm = !ms.speedEnabled
		}
		break
	}
	m.mu.RUnlock()

	if needConfirm && !m.ensureSpeedDisclaimerConfirmed(id) {
		return
	}

	m.mu.Lock()
	for _, ms := range m.sessions {
		if ms.view.ID != id || !ms.view.Detached {
			continue
		}
		if ms.playmodManualSpeedLockedOffLocked() {
			m.mu.Unlock()
			return
		}
		if value > 0 {
			ms.speedEnabled = value != 1 && (!ms.speedEnabled || ms.speedTarget != value)
			if value != 1 {
				ms.speedTarget = value
			}
		} else {
			ms.speedEnabled = !ms.speedEnabled
		}
		applySessionSpeedLocked(ms)
		break
	}
	m.mu.Unlock()
	m.BroadcastState()
}
