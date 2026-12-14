//go:build windows

package shell

import (
	"unsafe"
)

const (
	dwmwaForceIconicRepresentation   = 7
	dwmwaHasIconicBitmap             = 10
	wmDwmSendIconicThumbnail         = 0x0323
	wmDwmSendIconicLivePreviewBitmap = 0x0326

	detachedPreviewTimerID        = 1
	detachedPreviewTTLMs          = 2000
	detachedPreviewRetryMs        = 500
	detachedPreviewSnapMaxW       = 480
	detachedPreviewSnapMaxH       = 288
	detachedPreviewLiveMaxW       = 1920
	detachedPreviewLiveMaxH       = 1200
	detachedPreviewHalftoneMode   = 4
	detachedSizeMinimized         = 1
	detachedSCMinimize            = 0xF020
)

var (
	procDwmSetIconicThumbnail   = modDwmapi.NewProc("DwmSetIconicThumbnail")
	procDwmSetIconicLivePreview = modDwmapi.NewProc("DwmSetIconicLivePreviewBitmap")
	procDwmInvalidateIconic     = modDwmapi.NewProc("DwmInvalidateIconicBitmaps")
	procStretchBltDetached      = modGdi32.NewProc("StretchBlt")
	procStretchDIBitsDetached   = modGdi32.NewProc("StretchDIBits")
	procSetStretchModeDetached  = modGdi32.NewProc("SetStretchBltMode")
	procSetBrushOrgExDetached   = modGdi32.NewProc("SetBrushOrgEx")
)

type detachedPreviewSnapshot struct {
	w, h int
	pix  []byte // 32-bit BGRA top-down pixels
}

type detachedPreviewState struct {
	enabled     bool
	timerArmed  bool
	lastClientW int
	lastClientH int
	cachedGame  *detachedPreviewSnapshot
}

// fitPreviewSize scales srcW x srcH proportionally to fit strictly within
// maxW x maxH (as required by DwmSetIconicThumbnail).
func fitPreviewSize(srcW, srcH, maxW, maxH int) (int, int) {
	if maxW <= 0 || maxH <= 0 {
		return 0, 0
	}
	if srcW <= 0 || srcH <= 0 {
		srcW, srcH = 1004, 626
	}
	if srcW <= maxW && srcH <= maxH {
		return srcW, srcH
	}
	if int64(maxW)*int64(srcH) <= int64(maxH)*int64(srcW) {
		tw := maxW
		th := int((int64(maxW)*int64(srcH) + int64(srcW)/2) / int64(srcW))
		return max(1, tw), max(1, min(maxH, th))
	}
	th := maxH
	tw := int((int64(maxH)*int64(srcW) + int64(srcH)/2) / int64(srcH))
	return max(1, min(maxW, tw)), max(1, th)
}

func makeTopDownDIB32(dc uintptr, w, h int) (uintptr, []byte) {
	if w <= 0 || h <= 0 {
		return 0, nil
	}
	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = int32(w)
	bmi.BmiHeader.BiHeight = -int32(h)
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB
	var bits unsafe.Pointer
	hbmp, _, _ := procCreateDIBSection.Call(dc, uintptr(unsafe.Pointer(&bmi)), dibRGBColors, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if hbmp == 0 || bits == nil {
		if hbmp != 0 {
			procDeleteObject.Call(hbmp)
		}
		return 0, nil
	}
	return hbmp, unsafe.Slice((*byte)(bits), w*h*4)
}

func forceOpaqueAlpha(pix []byte) {
	for i := 3; i < len(pix); i += 4 {
		pix[i] = 0xFF
	}
}

func scalePreviewRect(src rect, srcW, srcH, dstW, dstH int) rect {
	if srcW <= 0 || srcH <= 0 || dstW <= 0 || dstH <= 0 {
		return rect{}
	}
	sx := func(v int32) int32 {
		return int32((int64(v)*int64(dstW) + int64(srcW)/2) / int64(srcW))
	}
	sy := func(v int32) int32 {
		return int32((int64(v)*int64(dstH) + int64(srcH)/2) / int64(srcH))
	}
	r := rect{
		Left:   max(int32(0), min(int32(dstW), sx(src.Left))),
		Top:    max(int32(0), min(int32(dstH), sy(src.Top))),
		Right:  max(int32(0), min(int32(dstW), sx(src.Right))),
		Bottom: max(int32(0), min(int32(dstH), sy(src.Bottom))),
	}
	if r.Right <= r.Left || r.Bottom <= r.Top {
		return rect{}
	}
	return r
}

func setHalftoneStretch(dc uintptr) {
	procSetStretchModeDetached.Call(dc, detachedPreviewHalftoneMode)
	procSetBrushOrgExDetached.Call(dc, 0, 0, 0)
}

func blitHostWindowToDC(dstDC uintptr, dst rect, host uintptr) bool {
	dw, dh := int(dst.Right-dst.Left), int(dst.Bottom-dst.Top)
	if dstDC == 0 || host == 0 || dw <= 0 || dh <= 0 {
		return false
	}
	if ok, _, _ := procDetachedIsWindow.Call(host); ok == 0 {
		return false
	}
	if vis, _, _ := procIsWindowVisible.Call(host); vis == 0 {
		return false
	}
	if isWindowCloakedForWGC(host) {
		return false
	}
	var srcRC rect
	if ok, _, _ := procGetClientRect.Call(host, uintptr(unsafe.Pointer(&srcRC))); ok == 0 {
		return false
	}
	sw, sh := int(srcRC.Right-srcRC.Left), int(srcRC.Bottom-srcRC.Top)
	if sw <= 0 || sh <= 0 {
		return false
	}
	srcDC, _, _ := procGetDC.Call(host)
	if srcDC == 0 {
		return false
	}
	defer procReleaseDC.Call(host, srcDC)
	setHalftoneStretch(dstDC)
	ok, _, _ := procStretchBltDetached.Call(
		dstDC,
		uintptr(dst.Left), uintptr(dst.Top), uintptr(dw), uintptr(dh),
		srcDC,
		0, 0, uintptr(sw), uintptr(sh),
		srcCopy,
	)
	return ok != 0
}

func blitSnapshotToDC(dstDC uintptr, dst rect, snap *detachedPreviewSnapshot) bool {
	dw, dh := int(dst.Right-dst.Left), int(dst.Bottom-dst.Top)
	if dstDC == 0 || snap == nil || snap.w <= 0 || snap.h <= 0 || len(snap.pix) < snap.w*snap.h*4 || dw <= 0 || dh <= 0 {
		return false
	}
	var bmi bitmapInfo
	bmi.BmiHeader.BiSize = uint32(unsafe.Sizeof(bmi.BmiHeader))
	bmi.BmiHeader.BiWidth = int32(snap.w)
	bmi.BmiHeader.BiHeight = -int32(snap.h)
	bmi.BmiHeader.BiPlanes = 1
	bmi.BmiHeader.BiBitCount = 32
	bmi.BmiHeader.BiCompression = biRGB
	setHalftoneStretch(dstDC)
	res, _, _ := procStretchDIBitsDetached.Call(
		dstDC,
		uintptr(dst.Left), uintptr(dst.Top), uintptr(dw), uintptr(dh),
		0, 0, uintptr(snap.w), uintptr(snap.h),
		uintptr(unsafe.Pointer(&snap.pix[0])),
		uintptr(unsafe.Pointer(&bmi)),
		dibRGBColors,
		srcCopy,
	)
	return res != 0
}

func (f *detachedFrame) previewHostHWND() uintptr {
	if f.hwnd == 0 || f.owner == nil || f.owner.mgr == nil {
		return 0
	}
	host := f.owner.mgr.SessionHostHWND(f.sessionID)
	if host == 0 {
		return 0
	}
	if owner, _, _ := procGetWindowShell.Call(host, gwOwnerShell); owner != f.hwnd {
		return 0
	}
	return host
}

func (f *detachedFrame) previewClientSize() (int, int) {
	if f.hwnd == 0 {
		return 1004, 626
	}
	if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic == 0 {
		var rc rect
		if ok, _, _ := procGetClientRect.Call(f.hwnd, uintptr(unsafe.Pointer(&rc))); ok != 0 && rc.Right > 0 && rc.Bottom > 0 {
			f.preview.lastClientW, f.preview.lastClientH = int(rc.Right), int(rc.Bottom)
			return int(rc.Right), int(rc.Bottom)
		}
	}
	if f.preview.lastClientW > 0 && f.preview.lastClientH > 0 {
		return f.preview.lastClientW, f.preview.lastClientH
	}
	wp := framePlacement{Length: uint32(unsafe.Sizeof(framePlacement{}))}
	if ok, _, _ := procFramePlacement.Call(f.hwnd, uintptr(unsafe.Pointer(&wp))); ok != 0 {
		w := int(wp.Normal.Right - wp.Normal.Left)
		h := int(wp.Normal.Bottom - wp.Normal.Top)
		if w > 0 && h > 0 {
			return w, h
		}
	}
	return 1004, 626
}

func (f *detachedFrame) setIconicPreviewEnabled(enabled bool) {
	if f.hwnd == 0 || f.preview.enabled == enabled {
		return
	}
	if procDwmSetWindowAttrib.Find() != nil || procDwmSetIconicThumbnail.Find() != nil {
		return
	}
	var val uint32
	if enabled {
		val = 1
	}
	hr1, _, _ := procDwmSetWindowAttrib.Call(f.hwnd, dwmwaHasIconicBitmap, uintptr(unsafe.Pointer(&val)), unsafe.Sizeof(val))
	hr2, _, _ := procDwmSetWindowAttrib.Call(f.hwnd, dwmwaForceIconicRepresentation, uintptr(unsafe.Pointer(&val)), unsafe.Sizeof(val))
	if enabled && (!wgcHRSucceeded(hr1) || !wgcHRSucceeded(hr2)) {
		zero := uint32(0)
		procDwmSetWindowAttrib.Call(f.hwnd, dwmwaForceIconicRepresentation, uintptr(unsafe.Pointer(&zero)), unsafe.Sizeof(zero))
		procDwmSetWindowAttrib.Call(f.hwnd, dwmwaHasIconicBitmap, uintptr(unsafe.Pointer(&zero)), unsafe.Sizeof(zero))
		return
	}
	f.preview.enabled = enabled
	if !enabled {
		f.stopPreviewTimer()
	}
}

func (f *detachedFrame) stopPreviewTimer() {
	if f.preview.timerArmed && f.hwnd != 0 {
		procKillTimerLC.Call(f.hwnd, detachedPreviewTimerID)
	}
	f.preview.timerArmed = false
}

func (f *detachedFrame) armPreviewTimer(delayMs uintptr) {
	if f.hwnd == 0 || !f.preview.enabled {
		return
	}
	if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic != 0 {
		f.stopPreviewTimer()
		return
	}
	procSetTimerLC.Call(f.hwnd, detachedPreviewTimerID, delayMs, 0)
	f.preview.timerArmed = true
}

func (f *detachedFrame) invalidateIconicPreview() {
	if f.hwnd == 0 || !f.preview.enabled {
		return
	}
	f.stopPreviewTimer()
	if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic != 0 {
		return
	}
	if procDwmInvalidateIconic.Find() == nil {
		procDwmInvalidateIconic.Call(f.hwnd)
	}
}

func (f *detachedFrame) clearIconicPreview() {
	f.stopPreviewTimer()
	f.preview.cachedGame = nil
	if f.hwnd != 0 && f.preview.enabled {
		f.setIconicPreviewEnabled(false)
	} else {
		f.preview.enabled = false
	}
}

func (f *detachedFrame) syncIconicPreview(v SessionView, host uintptr) {
	if f.hwnd == 0 {
		return
	}
	if v.Stage == "browser_login" || v.Stage == "error" {
		f.preview.cachedGame = nil
		f.setIconicPreviewEnabled(false)
		return
	}
	owned := host != 0
	if owned {
		if owner, _, _ := procGetWindowShell.Call(host, gwOwnerShell); owner != f.hwnd {
			owned = false
		}
	}
	if owned {
		wasEnabled := f.preview.enabled
		f.setIconicPreviewEnabled(true)
		if !wasEnabled {
			f.invalidateIconicPreview()
		} else if f.preview.cachedGame != nil {
			if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic == 0 {
				if vis, _, _ := procIsWindowVisible.Call(host); vis != 0 && !isWindowCloakedForWGC(host) {
					f.preview.cachedGame = nil
					f.invalidateIconicPreview()
				}
			}
		}
	} else if f.preview.cachedGame == nil {
		if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic == 0 {
			f.setIconicPreviewEnabled(false)
		}
	}
}

func (f *detachedFrame) onWorkerPresentedPreview() {
	if f.hwnd == 0 {
		return
	}
	f.preview.cachedGame = nil
	if host := f.previewHostHWND(); host != 0 {
		f.setIconicPreviewEnabled(true)
		f.invalidateIconicPreview()
	}
}

// captureMinimizeSnapshot saves a compact BGRA copy of the cross-process game
// surface right before minimizing so Alt+Tab and taskbar hover keep showing
// the last game frame while the Worker is hidden.
func (f *detachedFrame) captureMinimizeSnapshot() {
	if f.hwnd == 0 {
		return
	}
	f.previewClientSize()
	host := f.previewHostHWND()
	if host == 0 {
		return
	}
	var srcRC rect
	if ok, _, _ := procGetClientRect.Call(host, uintptr(unsafe.Pointer(&srcRC))); ok == 0 {
		return
	}
	gw, gh := int(srcRC.Right-srcRC.Left), int(srcRC.Bottom-srcRC.Top)
	sw, sh := fitPreviewSize(gw, gh, detachedPreviewSnapMaxW, detachedPreviewSnapMaxH)
	if sw <= 0 || sh <= 0 {
		return
	}
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return
	}
	defer procReleaseDC.Call(0, screenDC)
	memDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if memDC == 0 {
		return
	}
	defer procDeleteDC.Call(memDC)
	hbmp, pix := makeTopDownDIB32(memDC, sw, sh)
	if hbmp == 0 {
		return
	}
	defer procDeleteObject.Call(hbmp)
	old, _, _ := procSelectObject.Call(memDC, hbmp)
	defer procSelectObject.Call(memDC, old)
	if !blitHostWindowToDC(memDC, rect{0, 0, int32(sw), int32(sh)}, host) {
		return
	}
	forceOpaqueAlpha(pix)
	copied := make([]byte, len(pix))
	copy(copied, pix)
	f.preview.cachedGame = &detachedPreviewSnapshot{w: sw, h: sh, pix: copied}
	f.setIconicPreviewEnabled(true)
	f.stopPreviewTimer()
	if f.preview.enabled && procDwmInvalidateIconic.Find() == nil {
		procDwmInvalidateIconic.Call(f.hwnd)
	}
}

func (f *detachedFrame) buildPreviewDIB(targetW, targetH int) (hbmp uintptr, liveGame bool) {
	if f.hwnd == 0 || targetW <= 0 || targetH <= 0 {
		return 0, false
	}
	cw, ch := f.previewClientSize()
	dpi := getDPI(f.hwnd)
	bar := scaleDIP(detachedCaptionDIP, dpi)
	dock := detachedDockRect(cw, ch, dpi, f.dockDIP)
	game, rulerRC, hasRuler := detachedStageAndRulerRect(cw, ch, dpi, f.dockDIP, f.showRuler())

	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		return 0, false
	}
	defer procReleaseDC.Call(0, screenDC)
	outDC, _, _ := procCreateCompatibleDC.Call(screenDC)
	if outDC == 0 {
		return 0, false
	}
	defer procDeleteDC.Call(outDC)

	outBmp, outPix := makeTopDownDIB32(outDC, targetW, targetH)
	if outBmp == 0 {
		return 0, false
	}
	oldOut, _, _ := procSelectObject.Call(outDC, outBmp)

	t := f.title
	bg := parseHexColorBGR(t.palette.RulerBgColor, 0xFAFAFA)
	stageBg := parseHexColorBGR(t.palette.StageBgColor, bg)
	edge := parseHexColorBGR(t.palette.SashColor, 0xDCDCDC)
	if t.active {
		edge = parseHexColorBGR(t.palette.SashHotColor, 0xB86600)
	}

	host := f.previewHostHWND()
	if targetW == cw && targetH == ch {
		f.paintSurface(outDC, cw, ch, true, true)
		if host != 0 && blitHostWindowToDC(outDC, game, host) {
			liveGame = true
		} else {
			blitSnapshotToDC(outDC, game, f.preview.cachedGame)
		}
	} else {
		detachedFill(outDC, stageBg, 0, 0, targetW, targetH)
		if capDst := scalePreviewRect(rect{0, 0, int32(cw), int32(bar)}, cw, ch, targetW, targetH); capDst.Bottom > capDst.Top {
			if capDC, _, _ := procCreateCompatibleDC.Call(outDC); capDC != 0 {
				if capBmp, _, _ := procCreateCompatibleBitmap.Call(screenDC, uintptr(cw), uintptr(bar)); capBmp != 0 {
					oldCap, _, _ := procSelectObject.Call(capDC, capBmp)
					f.paintCaptionStrip(capDC, cw, bar, dpi)
					setHalftoneStretch(outDC)
					procStretchBltDetached.Call(
						outDC,
						uintptr(capDst.Left), uintptr(capDst.Top), uintptr(capDst.Right-capDst.Left), uintptr(capDst.Bottom-capDst.Top),
						capDC,
						0, 0, uintptr(cw), uintptr(bar),
						srcCopy,
					)
					procSelectObject.Call(capDC, oldCap)
					procDeleteObject.Call(capBmp)
				}
				procDeleteDC.Call(capDC)
			}
		}
		if hasRuler && rulerRC.Bottom > rulerRC.Top {
			rulerW, rulerH := int(rulerRC.Right-rulerRC.Left), int(rulerRC.Bottom-rulerRC.Top)
			if rulerDst := scalePreviewRect(rulerRC, cw, ch, targetW, targetH); rulerDst.Right > rulerDst.Left && rulerDst.Bottom > rulerDst.Top {
				if rulerDC, _, _ := procCreateCompatibleDC.Call(outDC); rulerDC != 0 {
					if rulerBmp, _, _ := procCreateCompatibleBitmap.Call(screenDC, uintptr(rulerW), uintptr(rulerH)); rulerBmp != 0 {
						oldRuler, _, _ := procSelectObject.Call(rulerDC, rulerBmp)
						f.paintRulerAt(rulerDC, rect{0, 0, int32(rulerW), int32(rulerH)}, dpi)
						setHalftoneStretch(outDC)
						procStretchBltDetached.Call(
							outDC,
							uintptr(rulerDst.Left), uintptr(rulerDst.Top), uintptr(rulerDst.Right-rulerDst.Left), uintptr(rulerDst.Bottom-rulerDst.Top),
							rulerDC,
							0, 0, uintptr(rulerW), uintptr(rulerH),
							srcCopy,
						)
						procSelectObject.Call(rulerDC, oldRuler)
						procDeleteObject.Call(rulerBmp)
					}
					procDeleteDC.Call(rulerDC)
				}
			}
		}
		if f.dockDIP > 0 && dock.Bottom > dock.Top {
			dockW, dockH := int(dock.Right-dock.Left), int(dock.Bottom-dock.Top)
			if dockDst := scalePreviewRect(dock, cw, ch, targetW, targetH); dockDst.Right > dockDst.Left && dockDst.Bottom > dockDst.Top {
				if dockDC, _, _ := procCreateCompatibleDC.Call(outDC); dockDC != 0 {
					if dockBmp, _, _ := procCreateCompatibleBitmap.Call(screenDC, uintptr(dockW), uintptr(dockH)); dockBmp != 0 {
						oldDock, _, _ := procSelectObject.Call(dockDC, dockBmp)
						f.paintPowerDockAt(dockDC, rect{0, 0, int32(dockW), int32(dockH)})
						setHalftoneStretch(outDC)
						procStretchBltDetached.Call(
							outDC,
							uintptr(dockDst.Left), uintptr(dockDst.Top), uintptr(dockDst.Right-dockDst.Left), uintptr(dockDst.Bottom-dockDst.Top),
							dockDC,
							0, 0, uintptr(dockW), uintptr(dockH),
							srcCopy,
						)
						procSelectObject.Call(dockDC, oldDock)
						procDeleteObject.Call(dockBmp)
					}
					procDeleteDC.Call(dockDC)
				}
			}
		}
		gameDst := scalePreviewRect(game, cw, ch, targetW, targetH)
		if host != 0 && blitHostWindowToDC(outDC, gameDst, host) {
			liveGame = true
		} else {
			blitSnapshotToDC(outDC, gameDst, f.preview.cachedGame)
		}
		detachedFill(outDC, edge, 0, 0, 1, targetH)
		detachedFill(outDC, edge, targetW-1, 0, 1, targetH)
		detachedFill(outDC, edge, 0, targetH-1, targetW, 1)
	}

	procSelectObject.Call(outDC, oldOut)
	forceOpaqueAlpha(outPix)
	return outBmp, liveGame
}

func (f *detachedFrame) handleDwmSendIconicThumbnail(lp uintptr) {
	if f.hwnd == 0 || procDwmSetIconicThumbnail.Find() != nil {
		return
	}
	maxW := int(uint16(lp >> 16))
	maxH := int(uint16(lp))
	cw, ch := f.previewClientSize()
	tw, th := fitPreviewSize(cw, ch, maxW, maxH)
	if tw <= 0 || th <= 0 {
		return
	}
	hbmp, live := f.buildPreviewDIB(tw, th)
	if hbmp == 0 {
		return
	}
	defer procDeleteObject.Call(hbmp)
	procDwmSetIconicThumbnail.Call(f.hwnd, hbmp, 0)
	if live {
		f.armPreviewTimer(detachedPreviewTTLMs)
	} else {
		f.armPreviewTimer(detachedPreviewRetryMs)
	}
}

func (f *detachedFrame) handleDwmSendIconicLivePreview() {
	if f.hwnd == 0 || procDwmSetIconicLivePreview.Find() != nil {
		return
	}
	cw, ch := f.previewClientSize()
	tw, th := cw, ch
	if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic != 0 {
		tw, th = fitPreviewSize(cw, ch, detachedPreviewLiveMaxW, detachedPreviewLiveMaxH)
	}
	hbmp, _ := f.buildPreviewDIB(tw, th)
	if hbmp == 0 {
		return
	}
	defer procDeleteObject.Call(hbmp)
	procDwmSetIconicLivePreview.Call(f.hwnd, hbmp, 0, 0)
}

func (f *detachedFrame) handlePreviewTimer() {
	f.stopPreviewTimer()
	if f.hwnd == 0 || !f.preview.enabled {
		return
	}
	if iconic, _, _ := procIsIconic.Call(f.hwnd); iconic != 0 {
		return
	}
	if procDwmInvalidateIconic.Find() == nil {
		procDwmInvalidateIconic.Call(f.hwnd)
	}
}
