//go:build windows

package shell

import (
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strings"
	"syscall"
	"unsafe"
)

var procEndMenu = modUser32.NewProc("EndMenu")

const (
	maxPopupMenuItems       = 64
	maxPopupMenuLabelRunes  = 80
	maxPopupMenuHintRunes   = 24
	maxPopupMenuBodyBytes   = 64 << 10
	mfPopupGrayed           = 0x0001
	mfPopupDisabled         = 0x0002
	mfPopupChecked          = 0x0008
	tpmPopupReturnCmd       = 0x0100
)

type popupMenuItem struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Checked   bool   `json:"checked,omitempty"`
	Disabled  bool   `json:"disabled,omitempty"`
	Separator bool   `json:"separator,omitempty"`
}

type popupMenuRequest struct {
	Items     []popupMenuItem `json:"items"`
	ClientX   *float64        `json:"client_x,omitempty"`
	ClientY   *float64        `json:"client_y,omitempty"`
	UseCursor bool            `json:"use_cursor,omitempty"`
}

type popupMenuResult struct {
	selected string
}

// escapeWin32MenuLabel normalizes a single Win32 popup menu label, escaping '&'
// so literal ampersands never become underlined mnemonics, and preserving a single
// tab-separated shortcut hint (e.g. "退出账号\t中键").
func escapeWin32MenuLabel(raw string) string {
	clean := strings.ReplaceAll(raw, "\r", " ")
	clean = strings.ReplaceAll(clean, "\n", " ")
	mainPart, hintPart, hasTab := strings.Cut(clean, "\t")
	mainPart = strings.TrimSpace(mainPart)
	if mainPart == "" {
		return ""
	}
	mainPart = truncateRunesWithEllipsis(mainPart, maxPopupMenuLabelRunes)
	mainPart = strings.ReplaceAll(mainPart, "&", "&&")
	if !hasTab {
		return mainPart
	}
	hintPart = strings.TrimSpace(strings.ReplaceAll(hintPart, "\t", " "))
	if hintPart == "" {
		return mainPart
	}
	hintPart = truncateRunesWithEllipsis(hintPart, maxPopupMenuHintRunes)
	hintPart = strings.ReplaceAll(hintPart, "&", "&&")
	return mainPart + "\t" + hintPart
}

func truncateRunesWithEllipsis(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

// sanitizePopupMenuItems cleans raw menu items, collapsing redundant separators,
// escaping Win32 mnemonics, and verifying that at least one selectable action exists.
func sanitizePopupMenuItems(raw []popupMenuItem) ([]popupMenuItem, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	if len(raw) > maxPopupMenuItems {
		raw = raw[:maxPopupMenuItems]
	}
	out := make([]popupMenuItem, 0, len(raw))
	selectable := 0
	for _, it := range raw {
		if it.Separator {
			if len(out) == 0 || out[len(out)-1].Separator {
				continue
			}
			out = append(out, popupMenuItem{Separator: true})
			continue
		}
		label := escapeWin32MenuLabel(it.Label)
		if label == "" {
			continue
		}
		id := strings.TrimSpace(it.ID)
		disabled := it.Disabled || id == ""
		if !disabled {
			selectable++
		}
		out = append(out, popupMenuItem{
			ID:       id,
			Label:    label,
			Checked:  it.Checked && !disabled,
			Disabled: disabled,
		})
	}
	for len(out) > 0 && out[len(out)-1].Separator {
		out = out[:len(out)-1]
	}
	if selectable == 0 {
		return nil, false
	}
	return out, true
}

func computePopupAnchorPx(clientX, clientY float64, dpi uint32, bounds rect) point {
	if dpi == 0 {
		dpi = 96
	}
	px := int32(math.Round(clientX * float64(dpi) / 96.0))
	py := int32(math.Round(clientY * float64(dpi) / 96.0))
	if bounds.Right > bounds.Left {
		if px < bounds.Left {
			px = bounds.Left
		} else if px > bounds.Right {
			px = bounds.Right
		}
	}
	if bounds.Bottom > bounds.Top {
		if py < bounds.Top {
			py = bounds.Top
		} else if py > bounds.Bottom {
			py = bounds.Bottom
		}
	}
	return point{X: px, Y: py}
}

func (s *Server) handleWindowPopupMenu(out http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(out, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req popupMenuRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxPopupMenuBodyBytes)).Decode(&req); err != nil {
		writeErr(out, http.StatusBadRequest, "无效的菜单请求")
		return
	}
	items, ok := sanitizePopupMenuItems(req.Items)
	if !ok {
		writeErr(out, http.StatusBadRequest, "菜单缺少可选项")
		return
	}
	// Snapshot cursor position immediately so brief dispatch latency does not drift the anchor.
	var cursorPt point
	var anchor *point
	if res, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&cursorPt))); res != 0 {
		anchor = &cursorPt
	}
	w := s.mgr.desktop.Load()
	if w == nil || w.closed.Load() {
		writeErr(out, http.StatusServiceUnavailable, "工作台尚未就绪")
		return
	}
	done := make(chan popupMenuResult, 1)
	if !w.tryRunOnUI(func() {
		if r.Context().Err() != nil {
			done <- popupMenuResult{}
			return
		}
		sel := w.showNativePopupMenuOnUI(items, anchor, req.ClientX, req.ClientY, req.UseCursor)
		done <- popupMenuResult{selected: sel}
	}) {
		writeErr(out, http.StatusServiceUnavailable, "工作台尚未就绪")
		return
	}
	select {
	case res := <-done:
		writeJSON(out, http.StatusOK, map[string]string{"selected": res.selected})
	case <-w.doneCh:
		writeJSON(out, http.StatusOK, map[string]string{"selected": ""})
	case <-r.Context().Done():
		w.runOnUI(func() {
			if w.popupMenuOpen {
				procEndMenu.Call()
			}
		})
	}
}

func (w *Window) resolvePopupMenuPointOnUI(anchor *point, clientX, clientY *float64, useCursor bool) point {
	if !useCursor && clientX != nil && clientY != nil && w.sideHWND != 0 {
		var rc rect
		procGetClientRect.Call(w.sideHWND, uintptr(unsafe.Pointer(&rc)))
		dpi := getDPI(w.sideHWND)
		pt := computePopupAnchorPx(*clientX, *clientY, dpi, rc)
		if ok, _, _ := procClientToScreen.Call(w.sideHWND, uintptr(unsafe.Pointer(&pt))); ok != 0 {
			return pt
		}
	}
	if anchor != nil {
		return *anchor
	}
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	return pt
}

func populateNativePopupMenu(menu uintptr, items []popupMenuItem) []string {
	keys := make([]string, 0, len(items))
	for _, it := range items {
		if it.Separator {
			procAppendMenuW.Call(menu, mfSeparator, 0, 0)
			continue
		}
		str, err := syscall.UTF16PtrFromString(it.Label)
		if err != nil {
			continue
		}
		flags := uintptr(mfString)
		if it.Checked {
			flags |= mfPopupChecked
		}
		var cmd uintptr
		if it.Disabled || it.ID == "" {
			flags |= mfPopupDisabled | mfPopupGrayed
		} else {
			keys = append(keys, it.ID)
			cmd = uintptr(len(keys))
		}
		procAppendMenuW.Call(menu, flags, cmd, uintptr(unsafe.Pointer(str)))
	}
	return keys
}

func shouldRestoreFocusAfterNativePopupMenu(selected string) bool {
	return selected == ""
}

func (w *Window) showNativePopupMenuOnUI(items []popupMenuItem, anchor *point, clientX, clientY *float64, useCursor bool) string {
	if w == nil || w.mainHWND == 0 || w.closingMain || w.popupMenuOpen {
		return ""
	}
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return ""
	}
	defer procDestroyMenu.Call(menu)

	keys := populateNativePopupMenu(menu, items)
	if len(keys) == 0 {
		return ""
	}

	pt := w.resolvePopupMenuPointOnUI(anchor, clientX, clientY, useCursor)
	w.popupMenuOpen = true
	defer func() { w.popupMenuOpen = false }()

	prevFG, _, _ := procGetForegroundWindow.Call()
	procSetForegroundWin.Call(w.mainHWND)
	cmdID, _, _ := procTrackPopupMenu.Call(menu, tpmRightBtn|tpmPopupReturnCmd, uintptr(pt.X), uintptr(pt.Y), 0, w.mainHWND, 0)
	if w.mainHWND == 0 || w.closingMain {
		return ""
	}
	procPostMessageW.Call(w.mainHWND, wmNull, 0, 0)
	selected := ""
	if cmdID > 0 && cmdID <= uintptr(len(keys)) {
		selected = keys[cmdID-1]
	}
	// Only restore focus back to the previous window / main stage when the user
	// cancelled the menu. When a command was selected (e.g. detach), keep the
	// shell process as OS foreground so the upcoming window action cannot lose
	// the Foreground Lock or race with a worker focus transfer.
	if shouldRestoreFocusAfterNativePopupMenu(selected) {
		w.restoreFocusAfterMenuCancelOnUI(prevFG)
	}
	return selected
}
