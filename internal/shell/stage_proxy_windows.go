//go:build windows

package shell

import (
	"time"
	"unsafe"

	"ddt-hub/internal/worker"
)

const (
	stageProxyTimerID            = 77
	stageProxyTimerIntervalMs    = 33                     // ~30Hz live animation refresh while moving or paused mid-drag
	stageProxyCaptureMinInterval = 16 * time.Millisecond  // ~60Hz max cross-process GDI capture during high-rate mouse drag
	stageProxySharpenPause       = 85 * time.Millisecond  // Mid-drag stationary threshold before requesting background crisp vector resize
	stageProxyCloakWaitMax       = 6 * time.Millisecond   // Bounded Frame-0 DWM cloak handshake budget on WM_ENTERSIZEMOVE / sash down
	stageProxyHandoffTimeout     = 260 * time.Millisecond // Safety timeout to release proxy if worker reloads/exits mid-handoff

	gdiAlphaBlendOpaque = uintptr(0x00FF0000) // AC_SRC_OVER(0) | Flags(0) | SourceConstantAlpha(255<<16) | AlphaFormat(0)
)

var (
	procGdiAlphaBlendProxy   = modGdi32.NewProc("GdiAlphaBlend")
	procSetViewportOrgExPrx  = modGdi32.NewProc("SetViewportOrgEx")
)

type stageProxySlot struct {
	memDC  uintptr
	bmp    uintptr
	oldBmp uintptr
	w      int
	h      int
}

func (s *stageProxySlot) ensure(refDC uintptr, w, h int) bool {
	if refDC == 0 || w <= 0 || h <= 0 {
		return false
	}
	if s.memDC != 0 && s.bmp != 0 && s.w == w && s.h == h {
		return true
	}
	s.release()
	dc, _, _ := procCreateCompatibleDC.Call(refDC)
	if dc == 0 {
		return false
	}
	bmp, _, _ := procCreateCompatibleBitmap.Call(refDC, uintptr(w), uintptr(h))
	if bmp == 0 {
		procDeleteDC.Call(dc)
		return false
	}
	old, _, _ := procSelectObject.Call(dc, bmp)
	s.memDC = dc
	s.bmp = bmp
	s.oldBmp = old
	s.w = w
	s.h = h
	return true
}

func (s *stageProxySlot) release() {
	if s.memDC != 0 {
		if s.oldBmp != 0 {
			procSelectObject.Call(s.memDC, s.oldBmp)
			s.oldBmp = 0
		}
		procDeleteDC.Call(s.memDC)
		s.memDC = 0
	}
	if s.bmp != 0 {
		procDeleteObject.Call(s.bmp)
		s.bmp = 0
	}
	s.w = 0
	s.h = 0
}

// stageProxyController composites the cross-process Flash child surface directly inside the outer
// Win32 shell's double-buffered WM_PAINT during interactive resize/move gestures while the worker
// popup is DWM-cloaked. Owned exclusively by the shell UI thread.
type stageProxyController struct {
	front          stageProxySlot
	back           stageProxySlot
	hasData        bool
	active         bool
	handoff        bool
	timerArmed     bool
	sessionID      string
	channel        *worker.FrameChannel
	lastCaptureAt  time.Time
	lastResizeAt   time.Time
	handoffStartAt time.Time
	lastWorkerSeq  uint32
	lastSharpenW   int32
	lastSharpenH   int32
}

func (c *stageProxyController) isActive() bool {
	return c != nil && c.active && c.hasData && c.front.memDC != 0
}

func (c *stageProxyController) hostHWND() uintptr {
	if c == nil || c.channel == nil {
		return 0
	}
	return c.channel.FlashHostHWND()
}

// captureOnce snapshots the worker's live GDI redirection surface into a tear-free offscreen slot
// guarded by the worker's WorkerResizeSeq seqlock so half-resized unpainted frames are never sampled.
func (c *stageProxyController) captureOnce(ch *worker.FrameChannel, force bool) bool {
	if c == nil || ch == nil {
		return false
	}
	hostHWND := ch.FlashHostHWND()
	if hostHWND == 0 {
		return false
	}
	if ok, _, _ := procDetachedIsWindow.Call(hostHWND); ok == 0 {
		return false
	}
	if vis, _, _ := procIsWindowVisible.Call(hostHWND); vis == 0 {
		return false
	}
	// Reject ScaleHeal / pre-reveal cloaked surfaces, while allowing our own InteractiveCloaked popup.
	if isWindowCloakedForWGC(hostHWND) && !ch.InteractiveCloaked() {
		return false
	}

	seq1 := ch.WorkerResizeSeq()
	if (seq1 & 1) != 0 {
		return false
	}
	now := time.Now()
	if !force && c.hasData && seq1 == c.lastWorkerSeq && now.Sub(c.lastCaptureAt) < stageProxyCaptureMinInterval {
		return false
	}

	target := ch.FlashChildHWND()
	if target != 0 {
		if ok, _, _ := procDetachedIsWindow.Call(target); ok == 0 {
			target = 0
		}
	}
	if target == 0 {
		target = hostHWND
	}

	var srcRC rect
	if ok, _, _ := procGetClientRect.Call(target, uintptr(unsafe.Pointer(&srcRC))); ok == 0 {
		return false
	}
	sw := int(srcRC.Right - srcRC.Left)
	sh := int(srcRC.Bottom - srcRC.Top)
	if sw <= 8 || sh <= 8 {
		return false
	}
	if ch.WorkerResizing() {
		return false
	}

	srcDC, _, _ := procGetDC.Call(target)
	if srcDC == 0 {
		return false
	}
	if !c.back.ensure(srcDC, sw, sh) {
		procReleaseDC.Call(target, srcDC)
		return false
	}
	okBlt, _, _ := procBitBlt.Call(c.back.memDC, 0, 0, uintptr(sw), uintptr(sh), srcDC, 0, 0, srcCopy)
	procReleaseDC.Call(target, srcDC)
	if okBlt == 0 {
		return false
	}

	seq2 := ch.WorkerResizeSeq()
	if seq1 != seq2 || (seq2&1) != 0 {
		return false
	}

	c.front, c.back = c.back, c.front
	c.hasData = true
	c.lastCaptureAt = now
	c.lastWorkerSeq = seq2
	return true
}

func (c *stageProxyController) paintTo(dstDC uintptr, dstRC rect) bool {
	if !c.isActive() || dstDC == 0 {
		return false
	}
	dw := int(dstRC.Right - dstRC.Left)
	dh := int(dstRC.Bottom - dstRC.Top)
	if dw <= 0 || dh <= 0 {
		return false
	}
	sw, sh := c.front.w, c.front.h
	if sw <= 0 || sh <= 0 {
		return false
	}
	if dw == sw && dh == sh {
		ok, _, _ := procBitBlt.Call(
			dstDC,
			uintptr(dstRC.Left), uintptr(dstRC.Top), uintptr(dw), uintptr(dh),
			c.front.memDC,
			0, 0,
			srcCopy,
		)
		return ok != 0
	}
	ok, _, _ := procGdiAlphaBlendProxy.Call(
		dstDC,
		uintptr(dstRC.Left), uintptr(dstRC.Top), uintptr(dw), uintptr(dh),
		c.front.memDC,
		0, 0, uintptr(sw), uintptr(sh),
		gdiAlphaBlendOpaque,
	)
	if ok != 0 {
		return true
	}
	procSetStretchModeDetached.Call(dstDC, 3) // COLORONCOLOR fallback
	ok2, _, _ := procStretchBltDetached.Call(
		dstDC,
		uintptr(dstRC.Left), uintptr(dstRC.Top), uintptr(dw), uintptr(dh),
		c.front.memDC,
		0, 0, uintptr(sw), uintptr(sh),
		srcCopy,
	)
	return ok2 != 0
}

func (c *stageProxyController) begin(
	ownerHWND uintptr,
	sessionID string,
	ch *worker.FrameChannel,
	curStageW, curStageH int32,
	allowCloak bool,
	paintImmediate func(),
) bool {
	if c == nil || ownerHWND == 0 || ch == nil || !allowCloak {
		return false
	}
	if c.active && !c.handoff && c.channel == ch {
		c.lastResizeAt = time.Now()
		return true
	}
	if c.channel != nil && c.channel != ch {
		c.completeHandoff(ownerHWND)
	}
	// If WM_ENTERSIZEMOVE arrives in the 1-3ms tail of an in-flight worker resize pass,
	// wait briefly for EndWorkerResize so the seqlock-guarded initial snapshot succeeds cleanly.
	if !c.hasData && ch.WorkerResizing() {
		waitDeadline := time.Now().Add(25 * time.Millisecond)
		for ch.WorkerResizing() && time.Now().Before(waitDeadline) {
			time.Sleep(400 * time.Microsecond)
		}
	}
	if !c.captureOnce(ch, true) && !c.hasData {
		return false
	}
	now := time.Now()
	c.active = true
	c.handoff = false
	c.sessionID = sessionID
	c.channel = ch
	c.lastResizeAt = now
	c.lastSharpenW = curStageW
	c.lastSharpenH = curStageH

	// 1. Synchronously commit the 1:1 game surface onto ownerHWND BEFORE asking the worker to cloak
	//    so the pixels underneath the worker popup are 100% identical on Frame 0.
	if paintImmediate != nil {
		paintImmediate()
	}

	// 2. Cloak the cross-process worker popup during interactive drag (skipped when external WGC
	//    live-capture / background-capture is enabled so WGC streams stay uninterrupted).
	if allowCloak {
		ch.SetInteractiveProxy(true)
		wakeWorkerHost(ch)
		deadline := time.Now().Add(stageProxyCloakWaitMax)
		for !ch.InteractiveCloaked() && time.Now().Before(deadline) {
			time.Sleep(400 * time.Microsecond)
		}
	}

	if !c.timerArmed {
		procSetTimerLC.Call(ownerHWND, stageProxyTimerID, stageProxyTimerIntervalMs, 0)
		c.timerArmed = true
	}
	return true
}

func (c *stageProxyController) onResizeStep(ch *worker.FrameChannel) {
	if c == nil || !c.active {
		return
	}
	c.lastResizeAt = time.Now()
	if ch != nil && ch == c.channel {
		c.captureOnce(ch, false)
	}
}

func (c *stageProxyController) onWorkerFrameReady(paintImmediate func()) {
	if c == nil || !c.active || c.channel == nil {
		return
	}
	if c.captureOnce(c.channel, true) && paintImmediate != nil {
		paintImmediate()
	}
}

func (c *stageProxyController) prepareHandoff() {
	if c == nil || !c.active {
		return
	}
	c.handoff = true
	c.handoffStartAt = time.Now()
	if c.channel != nil {
		c.channel.SetInteractiveProxy(false)
	}
}

func (c *stageProxyController) flushHandoffWake() {
	if c == nil || !c.active {
		return
	}
	if !c.handoff {
		c.handoff = true
		c.handoffStartAt = time.Now()
	}
	if c.channel != nil {
		c.channel.SetInteractiveProxy(false)
		wakeWorkerHost(c.channel)
	}
}

func (c *stageProxyController) completeHandoff(ownerHWND uintptr) {
	if c == nil {
		return
	}
	if c.channel != nil {
		c.channel.SetInteractiveProxy(false)
		wakeWorkerHost(c.channel)
	}
	c.hasData = false
	c.handoffStartAt = time.Time{}
	if c.timerArmed && ownerHWND != 0 {
		procKillTimerLC.Call(ownerHWND, stageProxyTimerID)
	}
	c.timerArmed = false
	c.active = false
	c.handoff = false
	c.channel = nil
	c.sessionID = ""
}

func (c *stageProxyController) release(ownerHWND uintptr) {
	if c == nil {
		return
	}
	c.completeHandoff(ownerHWND)
	c.front.release()
	c.back.release()
}

func (c *stageProxyController) onTimerTick(
	ownerHWND uintptr,
	stillDragging bool,
	curStageW, curStageH int32,
	invalidateGameRect func(),
) {
	if c == nil || !c.active {
		if c != nil && c.timerArmed && ownerHWND != 0 {
			procKillTimerLC.Call(ownerHWND, stageProxyTimerID)
			c.timerArmed = false
		}
		return
	}
	if !stillDragging && !c.handoff {
		// Capture loss can bypass the normal end-of-drag notification.
		c.flushHandoffWake()
	}
	if c.handoff {
		var hostHWND uintptr
		if c.channel != nil {
			hostHWND = c.channel.FlashHostHWND()
		}
		uncloaked := hostHWND == 0 || (c.channel != nil && !c.channel.InteractiveCloaked() && !isWindowCloakedForWGC(hostHWND))
		if uncloaked || (!c.handoffStartAt.IsZero() && time.Since(c.handoffStartAt) >= stageProxyHandoffTimeout) {
			c.completeHandoff(ownerHWND)
		}
		return
	}
	if c.channel == nil {
		return
	}
	if curStageW > 0 && curStageH > 0 &&
		(curStageW != c.lastSharpenW || curStageH != c.lastSharpenH) &&
		time.Since(c.lastResizeAt) >= stageProxySharpenPause {
		c.lastSharpenW = curStageW
		c.lastSharpenH = curStageH
		c.channel.RequestInteractiveSharpen()
		wakeWorkerHost(c.channel)
	}
	if c.captureOnce(c.channel, false) && invalidateGameRect != nil {
		invalidateGameRect()
	}
}
