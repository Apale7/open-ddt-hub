//go:build windows

package shell

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"time"
	"unsafe"

	"ddt-hub/internal/account"
	"golang.org/x/sys/windows"
)

type windowRequest struct {
	Action     string   `json:"action"`
	AccountIDs []string `json:"account_ids"`
	TeamID     string   `json:"team_id"`
	AtCursor   bool     `json:"at_cursor"`
	drop       *point   // snapshot the release location before queuing the UI operation
}

func (s *Server) handleWindows(out http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(out, 405, "POST required")
		return
	}
	var req windowRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.AccountIDs) == 0 {
		writeErr(out, 400, "请选择账号")
		return
	}
	if req.AtCursor {
		if len(req.AccountIDs) != 1 || (req.Action != "detach" && req.Action != "show") {
			writeErr(out, 400, "拖出操作仅支持单个账号")
			return
		}
		var pt point
		if ok, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); ok != 0 {
			req.drop = &pt
		}
	}
	w := s.mgr.desktop.Load()
	if w == nil {
		writeErr(out, 503, "工作台尚未就绪")
		return
	}
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	w.runOnUI(func() {
		if ctx.Err() != nil {
			return
		}
		n, err := w.applyWindowActionOnUI(req)
		done <- result{n, err}
	})
	select {
	case v := <-done:
		if v.err != nil {
			writeErr(out, 400, v.err.Error())
			return
		}
		writeJSON(out, 200, map[string]any{"ok": true, "count": v.n, "skipped": skippedAccounts(req.AccountIDs, v.n)})
	case <-ctx.Done():
		writeErr(out, 503, "工作台暂时未响应")
	}
}

func skippedAccounts(ids []string, count int) int {
	unique := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			unique[id] = true
		}
	}
	return max(0, len(unique)-count)
}

func preferredDockFocus(views []SessionView) string {
	for _, v := range views {
		if v.Active {
			return v.ID
		}
	}
	if len(views) != 0 {
		return views[0].ID
	}
	return ""
}

func selectedWindows(views []SessionView, ids []string, onlyDetached bool) []SessionView {
	byID := make(map[string]SessionView, len(views))
	for _, v := range views {
		if !onlyDetached || v.Detached {
			byID[v.AccountID] = v
		}
	}
	var out []SessionView
	for _, id := range ids {
		if v, ok := byID[id]; ok {
			out = append(out, v)
			delete(byID, id)
		}
	}
	return out
}

func (w *Window) applyWindowActionOnUI(req windowRequest) (int, error) {
	if w.closingMain || w.mgr == nil {
		return 0, errors.New("工作台已关闭")
	}
	p := w.mgr.Store().Preferences()
	action := req.Action
	switch action {
	case "detach", "show", "minimize", "tile", "corners", "save", "restore":
	case "dock":
		if p.HomeLayout == "launchpad" {
			return 0, errors.New("网格模式下游戏在独立窗口运行")
		}
	default:
		return 0, errors.New("未知窗口操作")
	}
	var team account.Team
	if req.TeamID != "" {
		for _, t := range w.mgr.Store().Teams() {
			if t.ID == req.TeamID {
				team = t
				break
			}
		}
		if team.ID == "" {
			return 0, errors.New("分组不存在")
		}
		selected := make(map[string]bool)
		for _, id := range req.AccountIDs {
			selected[id] = true
		}
		req.AccountIDs = nil
		for _, id := range team.AccountIDs {
			if selected[id] {
				req.AccountIDs = append(req.AccountIDs, id)
			}
		}
	}
	if (action == "save" || action == "restore") && team.ID == "" {
		return 0, errors.New("请选择要操作的分组")
	}
	views := selectedWindows(w.sessionViews(), req.AccountIDs, action == "show" || action == "minimize" || action == "save" || action == "dock")
	if team.ID != "" {
		views = filterTeamWindows(views, team.ID)
	}
	if len(views) == 0 {
		return 0, nil
	}
	if req.AtCursor && req.drop == nil && len(views) == 1 && (action == "detach" || action == "show") {
		var pt point
		if ok, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); ok != 0 {
			req.drop = &pt
		}
	}
	if action == "dock" {
		layouts := make(map[string]StageLayoutInfo)
		for _, v := range views {
			layouts[v.ID] = StageLayoutInfo{}
		}
		if visible, _, _ := procIsWindowVisible.Call(w.mainHWND); visible == 0 {
			w.restoreFromTrayOnUI()
		}
		if iconic, _, _ := procIsIconic.Call(w.mainHWND); iconic != 0 {
			procShowWindow.Call(w.mainHWND, swRestore)
		}
		w.syncSessionLayoutModeOnUI()
		w.mgr.changeWindowOwners(layouts, false, w.computeStageLayoutOnUI(), preferredDockFocus(views))
		w.reconcileFramesOnUI()
		w.syncChannelBrowserVisibilityOnUI()
		procSetForegroundWin.Call(w.mainHWND)
		w.mgr.notifyActiveHooks(true)
		return len(views), nil
	}
	positions := make(map[string]account.Placement)
	for _, pos := range team.Placements {
		if pos.W > 0 && pos.H > 0 {
			positions[pos.AccountID] = pos
		}
	}
	var list []*gameWindow
	newlyDetached := make(map[string]bool)
	for _, v := range views {
		if action == "restore" {
			if _, ok := positions[v.AccountID]; !ok {
				continue
			}
		}
		// Saving must never construct a default frame for an unavailable window.
		if action == "save" && w.frames[v.ID] == nil {
			continue
		}
		g, err := w.createFrame(v, p)
		if err != nil {
			for _, old := range list {
				if newlyDetached[old.view.ID] {
					w.retireFrame(old)
				}
			}
			return 0, err
		}
		list = append(list, g)
		if !v.Detached {
			newlyDetached[v.ID] = true
		}
	}
	if len(list) == 0 {
		return 0, nil
	}
	switch action {
	case "save":
		// Keep existing slots (including Z) for offline or unreadable windows.
		rank := frameRanks(list)
		count := 0
		var saved []account.Placement
		for _, g := range list {
			pos := capturePlacement(g)
			if pos.AccountID == "" {
				continue
			}
			pos.Z = rank[g.frame.hwnd]
			positions[g.view.AccountID] = pos
			count++
		}
		if count == 0 {
			return 0, nil
		}
		for _, id := range team.AccountIDs {
			if pos, ok := positions[id]; ok {
				saved = append(saved, pos)
			}
		}
		if err := w.mgr.Store().SaveTeamLayout(team.ID, "custom", saved); err != nil {
			return 0, err
		}
		w.mgr.BroadcastState()
		return count, nil
	case "minimize":
		for _, g := range list {
			g.frame.captureMinimizeSnapshot()
			procShowWindow.Call(g.frame.hwnd, 7)
		} // SW_SHOWMINNOACTIVE
		return len(list), nil
	case "show":
		rank := frameRanks(list)
		sort.SliceStable(list, func(i, j int) bool { return rank[list[i].frame.hwnd] < rank[list[j].frame.hwnd] })
	case "restore":
		sort.SliceStable(list, func(i, j int) bool { return positions[list[i].view.AccountID].Z < positions[list[j].view.AccountID].Z })
	}
	mi, _ := detachedMonitorInfo(w.mainHWND)
	dpi := getDPI(w.mainHWND)
	if req.drop != nil {
		if target, mon := placementMonitor(*req.drop, monitorDefaultNear); mon != 0 {
			mi, dpi = target, placementDPI(w.mainHWND, mon)
		}
	}
	// Size every tile against the same dock and ruler heights, otherwise a mixed
	// set of windows with / without strips could select different grids.
	maxDock := 0
	maxRuler := false
	for _, g := range list {
		maxDock = max(maxDock, g.frame.dockDIP)
		if g.frame.showRuler() {
			maxRuler = true
		}
	}
	// Cancel any in-flight main-stage focus retry timers before revealing detached frames.
	w.focusGen++
	created := make(map[string]StageLayoutInfo, len(newlyDetached))
	for i := len(list) - 1; i >= 0; i-- {
		g := list[i]
		f := g.frame
		hwnd := f.hwnd
		if action == "restore" || action == "tile" || action == "corners" || req.drop != nil {
			// A single SetWindowPos uses the destination DPI, even across monitors.
			// Suppress intermediate WM_DPICHANGED / WM_SIZE stage updates.
			f.placing = true
			iconic, _, _ := procIsIconic.Call(hwnd)
			zoom, _, _ := procIsZoomed.Call(hwnd)
			if iconic != 0 || zoom != 0 {
				procShowWindow.Call(hwnd, swShowNoActivate)
			}
			var pos rect
			if action == "restore" {
				pos = restorePlacement(hwnd, positions[g.view.AccountID], mi)
			} else {
				var current rect
				procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&current)))
				current = sizeAtDPI(current, getDPI(hwnd), dpi)
				if req.drop != nil {
					pos = cursorPlacement(f, mi.RcWork, current, dpi, *req.drop)
				} else {
					pos = arrangeGameWithDockAndRuler(mi.RcWork, current, dpi, len(list), i, action == "corners", maxDock, f.dockDIP, maxRuler, f.showRuler())
				}
			}
			// Use the frame's normal first-show path so pinned frames are put in
			// their own band only after becoming visible at the final position.
			procSetWindowPos.Call(hwnd, 0, uintptr(pos.Left), uintptr(pos.Top), uintptr(pos.Right-pos.Left), uintptr(pos.Bottom-pos.Top), swpNoActivate)
			f.show(false)
			f.placing = false
			if f.showNoMargin() {
				f.snapToNoMargin(0)
			}
			procInvalidateRect.Call(hwnd, 0, 0)
		} else {
			f.placing = true
			f.show(false)
			procSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)
			f.placing = false
		}
		if newlyDetached[g.view.ID] {
			// Capture the final visible stage AFTER ShowWindow so changeWindowOwners
			// transfers the worker directly to the visible detached frame without an
			// intermediate HostVisible=false HideOwned() bounce back to mainHWND.
			created[g.view.ID] = f.stage()
		}
	}
	if len(created) > 0 {
		w.mgr.changeWindowOwners(created, true, StageLayoutInfo{}, list[0].view.ID)
		for _, g := range list {
			if _, ok := created[g.view.ID]; ok {
				g.view.Detached = true
			}
		}
	}
	for i := len(list) - 1; i >= 0; i-- {
		w.syncFrameStage(list[i])
	}
	if len(created) > 0 {
		w.syncChannelBrowserVisibilityOnUI()
	}
	list[0].frame.show(true)
	if (action == "tile" || action == "corners") && team.ID != "" {
		if err := w.mgr.Store().SaveTeamLayout(team.ID, action, nil); err != nil {
			return 0, err
		}
		w.mgr.BroadcastState()
	}
	return len(list), nil
}

// Rank the selected HWNDs in their actual front-to-back order, independently
// of the team's ordering (which controls slot assignment).
func frameRanks(list []*gameWindow) map[uintptr]int {
	ranks := make(map[uintptr]int, len(list))
	for i, g := range list {
		ranks[g.frame.hwnd] = i + len(list)
	}
	hwnd, _, _ := modUser32.NewProc("GetTopWindow").Call(0)
	for n, steps := 0, 0; hwnd != 0 && n < len(list) && steps < 8192; steps++ {
		if _, ok := ranks[hwnd]; ok {
			ranks[hwnd] = n
			n++
		}
		hwnd, _, _ = procGetWindowShell.Call(hwnd, 2)
	}
	return ranks
}

var (
	procFramePlacement = modUser32.NewProc("GetWindowPlacement")
	procMonitorDPI     = windows.NewLazySystemDLL("shcore.dll").NewProc("GetDpiForMonitor")
)

type framePlacement struct {
	Length, Flags, ShowCmd   uint32
	MinPosition, MaxPosition point
	Normal                   rect
}

func capturePlacement(g *gameWindow) account.Placement {
	if g == nil || g.retired || g.frame == nil || g.frame.hwnd == 0 {
		return account.Placement{}
	}
	hwnd := g.frame.hwnd
	mi, ok := detachedMonitorInfo(hwnd)
	if !ok {
		return account.Placement{}
	}
	var rc rect
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		// GetWindowRect returns the minimized icon at (-32000,-32000).
		// The frame is a normal top-level (not WS_EX_TOOLWINDOW), so its
		// WINDOWPLACEMENT normal rectangle uses workspace coordinates.
		wp := framePlacement{Length: uint32(unsafe.Sizeof(framePlacement{}))}
		if ok, _, _ := procFramePlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp))); ok == 0 {
			return account.Placement{}
		}
		rc = normalScreenRect(wp.Normal, mi)
	} else if ok, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc))); ok == 0 {
		return account.Placement{}
	}
	if rc.Right <= rc.Left || rc.Bottom <= rc.Top {
		return account.Placement{}
	}
	dpi := getDPI(hwnd)
	return account.Placement{
		AccountID: g.view.AccountID, MonitorX: int(mi.RcMonitor.Left), MonitorY: int(mi.RcMonitor.Top),
		X: unscaleSigned(int(rc.Left-mi.RcWork.Left), dpi), Y: unscaleSigned(int(rc.Top-mi.RcWork.Top), dpi),
		W: unscaleDIP(int(rc.Right-rc.Left), dpi), H: unscaleDIP(int(rc.Bottom-rc.Top), dpi),
	}
}

func normalScreenRect(r rect, mi monitorInfo) rect {
	dx, dy := mi.RcWork.Left-mi.RcMonitor.Left, mi.RcWork.Top-mi.RcMonitor.Top
	return rect{r.Left + dx, r.Top + dy, r.Right + dx, r.Bottom + dy}
}

func unscaleSigned(x int, dpi uint32) int {
	if x < 0 {
		return -unscaleDIP(-x, dpi)
	}
	return unscaleDIP(x, dpi)
}

func placementMonitor(pt point, flags uintptr) (monitorInfo, uintptr) {
	// POINT is two signed 32-bit coordinates, passed by value on Windows x64.
	packed := uintptr(uint32(pt.X)) | uintptr(uint64(uint32(pt.Y))<<32)
	if mon, _, _ := procMonitorFromPoint.Call(packed, flags); mon != 0 {
		target := monitorInfo{CbSize: uint32(unsafe.Sizeof(monitorInfo{}))}
		if ok, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&target))); ok != 0 {
			return target, mon
		}
	}
	return monitorInfo{}, 0
}

func placementDPI(hwnd, mon uintptr) uint32 {
	// Prefer per-window DPI for the current display. When moving to another
	// monitor there is no HWND there yet; query its effective DPI directly.
	if cur, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultNear); mon != 0 && cur != mon && procMonitorDPI.Find() == nil {
		var x, y uint32
		if hr, _, _ := procMonitorDPI.Call(mon, 0 /* MDT_EFFECTIVE_DPI */, uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&y))); hr == 0 && x >= 48 {
			return x
		}
	}
	return getDPI(hwnd)
}

func restorePlacement(hwnd uintptr, p account.Placement, mi monitorInfo) rect {
	target, mon := placementMonitor(point{int32(p.MonitorX), int32(p.MonitorY)}, 0)
	if mon != 0 && int(target.RcMonitor.Left) == p.MonitorX && int(target.RcMonitor.Top) == p.MonitorY {
		mi = target
	} else {
		// Display disconnected or moved. Use the workbench monitor's DPI too.
		_, mon = placementMonitor(point{mi.RcMonitor.Left, mi.RcMonitor.Top}, monitorDefaultNear)
	}
	return clampPlacement(mi.RcWork, p, placementDPI(hwnd, mon))
}

func sizeAtDPI(r rect, from, to uint32) rect {
	if from == 0 || from == to {
		return r
	}
	scale := func(n int32) int32 { return int32((int64(n)*int64(to) + int64(from)/2) / int64(from)) }
	return rect{Right: scale(r.Right - r.Left), Bottom: scale(r.Bottom - r.Top)}
}

func cursorPlacement(f *detachedFrame, area, current rect, dpi uint32, pt point) rect {
	w := min(int(area.Right-area.Left), max(int(current.Right-current.Left), scaleDIP(detachedMinWidthDIP, dpi)))
	h := min(int(area.Bottom-area.Top), max(int(current.Bottom-current.Top), scaleDIP(detachedMinHeightDIP, dpi)))
	// Buttons pack from the right; target the center of the remaining caption.
	buttons := f.buttons(w, dpi, false)
	dragEnd := buttons[len(buttons)-1].x
	x := max(int(area.Left), min(int(pt.X)-dragEnd/2, int(area.Right)-w))
	y := max(int(area.Top), min(int(pt.Y)-scaleDIP(detachedCaptionDIP, dpi)/2, int(area.Bottom)-h))
	return rect{int32(x), int32(y), int32(x + w), int32(y + h)}
}

func clampPlacement(area rect, p account.Placement, dpi uint32) rect {
	w := min(int(area.Right-area.Left), scaleDIP(max(p.W, detachedMinWidthDIP), dpi))
	h := min(int(area.Bottom-area.Top), scaleDIP(max(p.H, detachedMinHeightDIP), dpi))
	x := max(0, min(scaleDIP(p.X, dpi), int(area.Right-area.Left)-w))
	y := max(0, min(scaleDIP(p.Y, dpi), int(area.Bottom-area.Top)-h))
	return rect{area.Left + int32(x), area.Top + int32(y), area.Left + int32(x+w), area.Top + int32(y+h)}
}

// The standard four-corner layout is independent of the previous geometry.
// Use the normal game size even immediately after a compact tiling operation.
func fourCornerRect(area rect, dpi uint32, index, dockDIP int) rect {
	return fourCornerRectWithRuler(area, dpi, index, dockDIP, false)
}

func fourCornerRectWithRuler(area rect, dpi uint32, index, dockDIP int, rulerOn bool) rect {
	aw, ah := int(area.Right-area.Left), int(area.Bottom-area.Top)
	// Keep part of the underlying windows reachable on very small screens.
	margin := scaleDIP(80, dpi)
	work := rect{Right: int32(max(aw-margin, min(aw, scaleDIP(detachedMinWidthDIP, dpi)))),
		Bottom: int32(max(ah-margin, min(ah, scaleDIP(detachedMinHeightDIP, dpi))))}
	w, h := detachedPresetSizeWithRuler(work, dpi, 1000, dockDIP, rulerOn)
	// Cap the distance between opposite corners on a large desktop. Measure
	// the overlap at the game edges, outside the caption and bottom strips.
	edge, bar := scaleDIP(detachedEdgeDIP, dpi), scaleDIP(detachedCaptionDIP, dpi)
	ruler := detachedRulerPx(dpi, rulerOn)
	dock := min(scaleDIP(dockDIP, dpi), h/3)
	spanW := min(aw, max(w, 2*w-2*edge-margin))
	spanH := min(ah, max(h, 2*h-2*max(bar, edge+ruler+dock)-margin))
	x, y := (aw-spanW)/2, (ah-spanH)/2
	if index%2 != 0 {
		x += spanW - w
	}
	if index >= 2 {
		y += spanH - h
	}
	return rect{area.Left + int32(x), area.Top + int32(y), area.Left + int32(x+w), area.Top + int32(y+h)}
}

// Fit the largest exact 5:3 game in a grid cell.
func arrangeGame(area, current rect, dpi uint32, n, index int, corners bool) rect {
	return arrangeGameWithDock(area, current, dpi, n, index, corners, 0, 0)
}

func arrangeGameWithDock(area, current rect, dpi uint32, n, index int, corners bool, maxDockDIP, dockDIP int) rect {
	return arrangeGameWithDockAndRuler(area, current, dpi, n, index, corners, maxDockDIP, dockDIP, false, false)
}

func arrangeGameWithDockAndRuler(area, current rect, dpi uint32, n, index int, corners bool, maxDockDIP, dockDIP int, maxRulerOn, rulerOn bool) rect {
	if corners && n == 4 {
		return fourCornerRectWithRuler(area, dpi, index, dockDIP, rulerOn)
	}
	aw, ah := int(area.Right-area.Left), int(area.Bottom-area.Top)
	edge, bar := scaleDIP(detachedEdgeDIP, dpi), scaleDIP(detachedCaptionDIP, dpi)
	maxDock := scaleDIP(max(maxDockDIP, dockDIP), dpi)
	maxRuler := detachedRulerPx(dpi, maxRulerOn || rulerOn)
	ruler := detachedRulerPx(dpi, rulerOn)
	cols, rows, best := 1, 1, -1
	if corners && n <= 4 {
		cols, rows = min(2, n), (n+1)/2
	} else {
		for c := 1; c <= n; c++ {
			r := (n + c - 1) / c
			score := min((aw/c-2*edge)/5, (ah/r-bar-edge-maxRuler-min(maxDock, ah/r/3))/3)
			if score > best {
				cols, rows, best = c, r, score
			}
		}
	}
	cw, ch := aw/cols, ah/rows
	w, h := fitExact5x3(cw-2*edge, ch-bar-edge-maxRuler-min(maxDock, ch/3))
	gameBaseH := h + bar + edge
	w, h = w+edge*2, gameBaseH+maxRuler
	baseH := h
	h += min(maxDock, baseH/2)
	if corners {
		w = int(current.Right - current.Left)
		h = int(current.Bottom - current.Top)
	}
	w = min(aw, max(scaleDIP(detachedMinWidthDIP, dpi), w))
	h = min(ah, max(scaleDIP(detachedMinHeightDIP, dpi), h))
	x, y := (aw-cols*w)/2+index%cols*w, (ah-rows*h)/2+index/cols*h
	if corners || w > cw || h > ch {
		x, y = 0, 0
		if cols > 1 {
			x = (aw - w) * (index % cols) / (cols - 1)
		}
		if rows > 1 {
			y = (ah - h) * (index / cols) / (rows - 1)
		}
	}
	if !corners {
		// Preserve common tile origins while trimming unused ruler/dock strips.
		ownBase := gameBaseH + ruler
		h = min(h, max(scaleDIP(detachedMinHeightDIP, dpi), ownBase+min(scaleDIP(dockDIP, dpi), ownBase/2)))
	}
	return rect{area.Left + int32(x), area.Top + int32(y), area.Left + int32(x+w), area.Top + int32(y+h)}
}
