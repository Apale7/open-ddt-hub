//go:build windows

package shell

import (
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"

	"ddt-hub/internal/protocol"
)

const (
	rechargeDefaultWDIP = 1080
	rechargeDefaultHDIP = 760
	rechargeMinWDIP     = 860
	rechargeMinHDIP     = 620
)

var (
	rechargeCBOnce    sync.Once
	rechargeWndProcCB uintptr
	gRechargeWindows  sync.Map // hwnd -> *rechargeWindow
)

// RechargeWindowRequest carries isolated WebView2 recharge popup parameters for a running game session.
type RechargeWindowRequest struct {
	SessionID        string
	AccountID        string
	Channel          string
	ServerKey        string
	ServerName       string
	ServerShort      string
	Username         string
	Password         string // Transient credential for optional login fallback only; never logged or persisted
	RoleID           string
	RoleNick         string
	TargetURL        string
	ProfileDir       string
	DefaultAmount    int
	Cookies          []protocol.SessionCookie
	ServerCandidates []protocol.SevenRoadPayServer
}

type rechargeWindow struct {
	win        *Window
	key        string
	accountID  string
	sessionID  string
	profileDir string
	targetURL  string

	hwnd      uintptr
	cr        *edge.Chromium
	wv        uintptr
	wv2       uintptr
	creating  bool
	destroyed bool
}

type rechargeBridgeMsg struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

func ensureRechargeClassRegistered() {
	rechargeCBOnce.Do(func() {
		rechargeWndProcCB = syscall.NewCallback(rechargeWndProc)
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("DDTHubRechargeWindow")
		curArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
		bgLight, _, _ := procCreateSolidBrush.Call(0x00F5F6F8)
		hIconBig, hIconSm := loadEmbeddedAppIcons(getDPI(0))
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			Style:         csHRedraw | csVRedraw,
			LpfnWndProc:   rechargeWndProcCB,
			HInstance:     hInst,
			HIcon:         hIconBig,
			HCursor:       curArrow,
			HbrBackground: bgLight,
			LpszClassName: clsName,
			HIconSm:       hIconSm,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func formatRechargeWindowTitle(req RechargeWindowRequest) string {
	srv := strings.TrimSpace(req.ServerShort)
	if srv == "" {
		srv = strings.TrimSpace(req.ServerName)
	}
	who := strings.TrimSpace(req.RoleNick)
	if who == "" {
		who = strings.TrimSpace(req.Username)
	}
	switch {
	case srv != "" && who != "":
		return fmt.Sprintf("游戏充值 - [%s] %s - DDT Hub", srv, who)
	case who != "":
		return fmt.Sprintf("游戏充值 - %s - DDT Hub", who)
	case srv != "":
		return fmt.Sprintf("游戏充值 - [%s] - DDT Hub", srv)
	default:
		return "游戏充值 - DDT Hub"
	}
}

func rechargeWindowKey(req RechargeWindowRequest) string {
	if k := strings.TrimSpace(req.AccountID); k != "" {
		return k
	}
	if k := strings.TrimSpace(req.SessionID); k != "" {
		return k
	}
	return "default"
}

// OpenRechargeWindow opens or focuses an isolated per-account WebView2 recharge popup on the UI thread.
func (w *Window) OpenRechargeWindow(req RechargeWindowRequest) {
	w.runOnUI(func() {
		w.openRechargeWindowOnUI(req)
	})
}

func (w *Window) openRechargeWindowOnUI(req RechargeWindowRequest) {
	defer func() {
		req.Password = ""
	}()
	if w.mainHWND == 0 || w.closingMain {
		return
	}
	targetURL := strings.TrimSpace(req.TargetURL)
	if targetURL == "" {
		targetURL = protocol.SevenRoadPayURL
	}
	if w.rechargeWindows == nil {
		w.rechargeWindows = make(map[string]*rechargeWindow)
	}

	// Ensure owner mainHWND is non-iconic and directly behind the recharge popup.
	if iconic, _, _ := procIsIconic.Call(w.mainHWND); iconic != 0 {
		procShowWindow.Call(w.mainHWND, swRestore)
	}
	procSetWindowPos.Call(w.mainHWND, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)

	key := rechargeWindowKey(req)
	if existing, ok := w.rechargeWindows[key]; ok && existing != nil && !existing.destroyed {
		if existing.creating {
			return
		}
		if existing.hwnd != 0 {
			if p, err := syscall.UTF16PtrFromString(formatRechargeWindowTitle(req)); err == nil {
				procSetWindowTextW.Call(existing.hwnd, uintptr(unsafe.Pointer(p)))
			}
			if iconic, _, _ := procIsIconic.Call(existing.hwnd); iconic != 0 {
				procShowWindow.Call(existing.hwnd, swRestore)
			} else {
				procShowWindow.Call(existing.hwnd, swShow)
			}
			procBringWindowToTop.Call(existing.hwnd)
			procSetForegroundWin.Call(existing.hwnd)
			if existing.cr != nil {
				existing.cr.Resize()
				existing.cr.Focus()
			}
			return
		}
	}

	ensureRechargeClassRegistered()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsName, _ := syscall.UTF16PtrFromString("DDTHubRechargeWindow")
	titlePtr, _ := syscall.UTF16PtrFromString(formatRechargeWindowTitle(req))

	dpi := getDPI(w.mainHWND)
	style := uintptr(wsOverlappedWindow | wsClipChildren | wsClipSiblings)
	wantCW := scaleDIP(rechargeDefaultWDIP, dpi)
	wantCH := scaleDIP(rechargeDefaultHDIP, dpi)
	maxCW, maxCH := maxClientArea(w.mainHWND, style, 0, dpi)
	if maxCW > 0 && wantCW > maxCW {
		wantCW = maxCW
	}
	if maxCH > 0 && wantCH > maxCH {
		wantCH = maxCH
	}
	rc := rect{Right: int32(wantCW), Bottom: int32(wantCH)}
	adjustRectForDPI(&rc, style, 0, dpi)
	winW := int(rc.Right - rc.Left)
	winH := int(rc.Bottom - rc.Top)
	winX, winY := w.computeCenteredOverMain(winW, winH)

	hwnd, _, lastErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsName)),
		uintptr(unsafe.Pointer(titlePtr)),
		style,
		uintptr(int32(winX)),
		uintptr(int32(winY)),
		uintptr(winW),
		uintptr(winH),
		w.mainHWND, // Owned top-level window: stays cleanly above mainHWND & DirectNative Flash
		0,
		hInst,
		0,
	)
	if hwnd == 0 {
		log.Printf("[shell] CreateWindowExW(recharge) failed: %v", lastErr)
		go w.mgr.OpenExternalURL(targetURL)
		return
	}

	rw := &rechargeWindow{
		win:        w,
		key:        key,
		accountID:  req.AccountID,
		sessionID:  req.SessionID,
		profileDir: req.ProfileDir,
		targetURL:  targetURL,
		hwnd:       hwnd,
		creating:   true,
	}
	w.rechargeWindows[key] = rw
	gRechargeWindows.Store(hwnd, rw)
	applyWindowDarkTitlebar(hwnd, w.nativeTheme.DarkTitlebar)

	procShowWindow.Call(hwnd, swShow)
	procUpdateWindow.Call(hwnd)
	procSetForegroundWin.Call(hwnd)

	if req.ProfileDir != "" {
		_ = os.MkdirAll(req.ProfileDir, 0o755)
	}
	cr := edge.NewChromium()
	cr.DataPath = req.ProfileDir
	cr.AcceleratorKeyCallback = nil
	cr.MessageCallback = func(raw string) {
		rw.onJSMessageOnUI(raw)
	}

	// NOTE: cr.Embed pumps a nested Win32 message loop until WebView2 is ready.
	ok := cr.Embed(hwnd)
	rw.creating = false

	if !ok || rw.destroyed || w.closingMain {
		if ok {
			wv2CloseController(cr.GetController())
		}
		if rw.hwnd != 0 {
			h := rw.hwnd
			rw.hwnd = 0
			gRechargeWindows.Delete(h)
			procDestroyWindow.Call(h)
		}
		rw.destroyed = true
		if w.rechargeWindows[key] == rw {
			delete(w.rechargeWindows, key)
		}
		if !ok && !w.closingMain {
			log.Printf("[shell] recharge WebView2 init failed for account=%s; falling back to external browser", req.AccountID)
			go w.mgr.OpenExternalURL(targetURL)
		}
		return
	}

	rw.cr = cr
	if settings, err := cr.GetSettings(); err == nil && settings != nil {
		_ = settings.PutAreDefaultContextMenusEnabled(true)
		_ = settings.PutAreDevToolsEnabled(w.debugUI)
		_ = settings.PutIsStatusBarEnabled(true)
		_ = settings.PutIsZoomControlEnabled(true)
	}

	// Attach pre-document autofill & UX enhancement script before navigation.
	initScript := buildSevenRoadRechargeInitScript(req)
	req.Password = ""
	if initScript != "" {
		cr.Init(initScript)
	}

	// Obtain ICoreWebView2_2 to inject fresh session cookies before navigating.
	// Deliberately do NOT intercept NewWindowRequested: 7road's final checkout uses
	// <form id="form1" method="post" target="_blank" action="https://www.wan.com/pay/begin_pay">,
	// so letting WebView2 open its native same-Environment popup preserves POST payload & cookies.
	ctrl := cr.GetController()
	rw.wv = wv2GetCoreWebView2(ctrl)
	if rw.wv != 0 {
		rw.wv2 = wv2QueryWebView2_2(rw.wv)
		if rw.wv2 != 0 && len(req.Cookies) > 0 {
			n := wv2SetCookies(rw.wv2, "https://www.wan.com/", req.Cookies)
			log.Printf("[shell] recharge popup injected %d/%d session cookies for account=%s", n, len(req.Cookies), req.AccountID)
		}
	}

	cr.Resize()
	cr.Navigate(targetURL)
}

func (rw *rechargeWindow) onJSMessageOnUI(raw string) {
	if rw == nil || rw.destroyed || rw.win == nil || rw.win.mgr == nil {
		return
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || !strings.HasPrefix(raw, "{") {
		return
	}
	var m rechargeBridgeMsg
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return
	}
	switch m.Type {
	case "open_external":
		target := strings.TrimSpace(m.URL)
		if target == "" {
			target = rw.targetURL
		}
		u, err := url.Parse(target)
		if err != nil || u.Host == "" || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) {
			return
		}
		go rw.win.mgr.OpenExternalURL(u.String())
	}
}

func (rw *rechargeWindow) destroyResourcesOnUI() {
	if rw == nil {
		return
	}
	rw.destroyed = true
	if rw.cr != nil {
		wv2CloseController(rw.cr.GetController())
		rw.cr = nil
	}
	if rw.wv2 != 0 {
		comRelease(rw.wv2)
		rw.wv2 = 0
	}
	if rw.wv != 0 {
		comRelease(rw.wv)
		rw.wv = 0
	}
	if rw.win != nil && rw.win.rechargeWindows != nil && rw.win.rechargeWindows[rw.key] == rw {
		delete(rw.win.rechargeWindows, rw.key)
	}
}

func (w *Window) closeRechargeWindowOnUI(rw *rechargeWindow) {
	if w == nil || rw == nil {
		return
	}
	if rw.creating {
		rw.destroyed = true
		return
	}
	hwnd := rw.hwnd
	fg, _, _ := procGetForegroundWindow.Call()
	reclaimed := false
	if hwnd != 0 && !w.closingMain {
		reclaimed = w.restoreMainBeforeHidingOwnedOnUI(hwnd, fg)
	}
	rw.destroyResourcesOnUI()
	if hwnd != 0 {
		rw.hwnd = 0
		gRechargeWindows.Delete(hwnd)
		procDestroyWindow.Call(hwnd)
	}
	w.transferringFocus = false
	if reclaimed && !w.closingMain {
		w.finishReclaimMainFocusAfterOwnedHideOnUI()
	}
}

func (w *Window) closeAllRechargeWindowsOnUI() {
	if w == nil || len(w.rechargeWindows) == 0 {
		return
	}
	list := make([]*rechargeWindow, 0, len(w.rechargeWindows))
	for _, rw := range w.rechargeWindows {
		if rw != nil {
			list = append(list, rw)
		}
	}
	for _, rw := range list {
		hwnd := rw.hwnd
		rw.hwnd = 0
		rw.destroyResourcesOnUI()
		if hwnd != 0 {
			gRechargeWindows.Delete(hwnd)
			procDestroyWindow.Call(hwnd)
		}
	}
	w.rechargeWindows = nil
}

func (w *Window) isRechargeWindowHWNDOnUI(hwnd uintptr) bool {
	if w == nil || hwnd == 0 || len(w.rechargeWindows) == 0 {
		return false
	}
	for _, rw := range w.rechargeWindows {
		if rw != nil && !rw.destroyed && rw.hwnd == hwnd {
			return true
		}
	}
	return false
}

func (w *Window) isRechargeWindowForegroundOnUI(fg uintptr) bool {
	if w == nil || fg == 0 || w.closingMain || len(w.rechargeWindows) == 0 {
		return false
	}
	for _, rw := range w.rechargeWindows {
		if rw == nil || rw.destroyed || rw.hwnd == 0 {
			continue
		}
		if vis, _, _ := procIsWindowVisible.Call(rw.hwnd); vis == 0 {
			continue
		}
		if fg == rw.hwnd {
			return true
		}
		if owner, _, _ := procGetWindowShell.Call(fg, gwOwnerShell); owner == rw.hwnd {
			return true
		}
	}
	return false
}

// keepRechargeWindowsAboveStageOnUI keeps any open owned recharge popups strictly above
// the DirectNative Flash stage and battle overlays without activating them.
func (w *Window) keepRechargeWindowsAboveStageOnUI() {
	if w == nil || w.closingMain || len(w.rechargeWindows) == 0 {
		return
	}
	for _, rw := range w.rechargeWindows {
		if rw == nil || rw.destroyed || rw.hwnd == 0 {
			continue
		}
		if vis, _, _ := procIsWindowVisible.Call(rw.hwnd); vis == 0 {
			continue
		}
		procSetWindowPos.Call(rw.hwnd, 0, 0, 0, 0, 0, swpNoMove|swpNoSizeShell|swpNoActivate)
	}
}

func (w *Window) applyRechargeDarkTitlebarOnUI(dark bool) {
	if w == nil || len(w.rechargeWindows) == 0 {
		return
	}
	for _, rw := range w.rechargeWindows {
		if rw != nil && !rw.destroyed && rw.hwnd != 0 {
			applyWindowDarkTitlebar(rw.hwnd, dark)
		}
	}
}

func rechargeWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	var rw *rechargeWindow
	if raw, ok := gRechargeWindows.Load(hwnd); ok {
		rw = raw.(*rechargeWindow)
	}

	switch m {
	case wmGetMinMaxInfo:
		if lParam != 0 {
			mmi := (*minMaxInfo)(*(*unsafe.Pointer)(unsafe.Pointer(&lParam)))
			dpi := getDPI(hwnd)
			style, _, _ := procGetWindowLongW.Call(hwnd, gwlStyle)
			exStyle, _, _ := procGetWindowLongW.Call(hwnd, gwlExStyle)
			rc := rect{
				Right:  int32(scaleDIP(rechargeMinWDIP, dpi)),
				Bottom: int32(scaleDIP(rechargeMinHDIP, dpi)),
			}
			adjustRectForDPI(&rc, style, exStyle, dpi)
			mmi.PtMinTrackSize.X = rc.Right - rc.Left
			mmi.PtMinTrackSize.Y = rc.Bottom - rc.Top
			return 0
		}

	case wmSize:
		if rw != nil && rw.cr != nil {
			rw.cr.Resize()
		}
		return 0

	case wmMove:
		if rw != nil && rw.cr != nil {
			_ = rw.cr.NotifyParentWindowPositionChanged()
		}
		return 0

	case wmDpiChanged:
		if rw != nil && rw.cr != nil {
			rw.cr.Resize()
		}
		return 0

	case wmClose:
		if rw != nil && rw.win != nil {
			rw.win.closeRechargeWindowOnUI(rw)
			return 0
		}
		procDestroyWindow.Call(hwnd)
		return 0

	case wmDestroy:
		gRechargeWindows.Delete(hwnd)
		if rw != nil {
			rw.hwnd = 0
			rw.destroyResourcesOnUI()
		}
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}

type rechargeScriptServer struct {
	Name string `json:"name"`
	SID  string `json:"sid"`
}

type rechargeScriptConfig struct {
	GameName         string                 `json:"gameName"`
	GameID           string                 `json:"gameId"`
	GamePayTo        string                 `json:"gamePayTo"`
	DefaultAmount    int                    `json:"defaultAmount"`
	Username         string                 `json:"username"`
	Password         string                 `json:"password"`
	RoleID           string                 `json:"roleId"`
	RoleNick         string                 `json:"roleNick"`
	ServerShort      string                 `json:"serverShort"`
	ServerCandidates []rechargeScriptServer `json:"serverCandidates"`
	TargetURL        string                 `json:"targetUrl"`
}

// buildSevenRoadRechargeInitScript constructs the pre-document WebView2 initialization script
// for https://www.wan.com/pay.html. It automatically selects 弹弹堂 (gid=26, payto=100), matches
// the active account's server and role, pre-fills the daily 20 CNY default (2000 元宝), preserves
// selected amounts across Alipay/WeChat switches, and NEVER submits or triggers payment automatically.
func buildSevenRoadRechargeInitScript(req RechargeWindowRequest) string {
	amount := req.DefaultAmount
	if amount < 5 || amount > 100000 {
		amount = 20
	}
	cands := make([]rechargeScriptServer, 0, len(req.ServerCandidates))
	for _, s := range req.ServerCandidates {
		if strings.TrimSpace(s.Name) != "" && strings.TrimSpace(s.SID) != "" {
			cands = append(cands, rechargeScriptServer{
				Name: strings.TrimSpace(s.Name),
				SID:  strings.TrimSpace(s.SID),
			})
		}
	}
	targetURL := strings.TrimSpace(req.TargetURL)
	if targetURL == "" {
		targetURL = protocol.SevenRoadPayURL
	}
	cfg := rechargeScriptConfig{
		GameName:         "弹弹堂",
		GameID:           "26",
		GamePayTo:        "100",
		DefaultAmount:    amount,
		Username:         strings.TrimSpace(req.Username),
		Password:         req.Password,
		RoleID:           strings.TrimSpace(req.RoleID),
		RoleNick:         strings.TrimSpace(req.RoleNick),
		ServerShort:      strings.TrimSpace(req.ServerShort),
		ServerCandidates: cands,
		TargetURL:        targetURL,
	}
	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		return ""
	}
	// Escape '<' so "</script>" can never prematurely terminate if ever embedded or inspected.
	cfgJSON := strings.ReplaceAll(string(cfgBytes), "<", `\u003c`)

	return fmt.Sprintf(`(function(){
'use strict';
if (window !== window.top) return;
if (window.__ddthubRechargeInitDone) return;
window.__ddthubRechargeInitDone = true;

var CFG = %s;

function isWanPayHost() {
  try {
    var h = (location.hostname || '').toLowerCase();
    return h === 'www.wan.com' || h === 'wan.com' || h === 'pay.wan.com' || h.endsWith('.wan.com') || h.endsWith('.7road.com');
  } catch (e) {
    return false;
  }
}

function postBridge(obj) {
  try {
    if (window.chrome && window.chrome.webview && typeof window.chrome.webview.postMessage === 'function') {
      window.chrome.webview.postMessage(JSON.stringify(obj));
    }
  } catch (e) {}
}

var barEl = null;
var barTextEl = null;
var barDotEl = null;

function ensureStatusBar() {
  if (barEl && document.body && document.body.contains(barEl)) return barEl;
  if (!document.body) return null;
  var existing = document.getElementById('__ddthub_pay_bar');
  if (existing) {
    barEl = existing;
    barTextEl = document.getElementById('__ddthub_pay_bar_text');
    barDotEl = document.getElementById('__ddthub_pay_bar_dot');
    return barEl;
  }
  var bar = document.createElement('div');
  bar.id = '__ddthub_pay_bar';
  bar.style.cssText = 'position:sticky;top:0;z-index:999999;display:flex;align-items:center;justify-content:space-between;gap:12px;padding:7px 14px;background:#f8fafc;border-bottom:1px solid #e2e8f0;font-family:"Microsoft YaHei UI","Segoe UI",sans-serif;font-size:12px;color:#1e293b;box-sizing:border-box;line-height:1.4;';

  var left = document.createElement('div');
  left.style.cssText = 'display:flex;align-items:center;gap:8px;min-width:0;flex:1;';

  var dot = document.createElement('span');
  dot.id = '__ddthub_pay_bar_dot';
  dot.style.cssText = 'width:8px;height:8px;border-radius:50%%;background:#3b82f6;flex-shrink:0;';

  var txt = document.createElement('span');
  txt.id = '__ddthub_pay_bar_text';
  txt.style.cssText = 'overflow:hidden;text-overflow:ellipsis;white-space:nowrap;';
  txt.textContent = 'DDT Hub 正在为您自动匹配区服、角色与默认充值金额...';

  left.appendChild(dot);
  left.appendChild(txt);

  var btn = document.createElement('button');
  btn.type = 'button';
  btn.textContent = '在系统浏览器打开';
  btn.style.cssText = 'flex-shrink:0;padding:4px 10px;border:1px solid #cbd5e1;border-radius:6px;background:#ffffff;color:#334155;font-size:12px;cursor:pointer;font-family:inherit;';
  btn.onmouseenter = function(){ btn.style.background = '#f1f5f9'; };
  btn.onmouseleave = function(){ btn.style.background = '#ffffff'; };
  btn.onclick = function(){
    postBridge({ type: 'open_external', url: location.href || CFG.targetUrl });
  };

  bar.appendChild(left);
  bar.appendChild(btn);
  document.body.insertBefore(bar, document.body.firstChild);
  barEl = bar;
  barTextEl = txt;
  barDotEl = dot;
  return bar;
}

function setBarStatus(kind, message) {
  ensureStatusBar();
  if (!barEl || !barTextEl || !barDotEl) return;
  barTextEl.textContent = message;
  if (kind === 'ok') {
    barEl.style.background = '#f0fdf4';
    barEl.style.borderBottomColor = '#bbf7d0';
    barEl.style.color = '#166534';
    barDotEl.style.background = '#16a34a';
  } else if (kind === 'warn') {
    barEl.style.background = '#fffbeb';
    barEl.style.borderBottomColor = '#fde68a';
    barEl.style.color = '#92400e';
    barDotEl.style.background = '#d97706';
  } else {
    barEl.style.background = '#f8fafc';
    barEl.style.borderBottomColor = '#e2e8f0';
    barEl.style.color = '#1e293b';
    barDotEl.style.background = '#3b82f6';
  }
}

function setInputValue(el, val) {
  if (!el) return;
  try {
    var proto = el.tagName === 'TEXTAREA' ? window.HTMLTextAreaElement.prototype : window.HTMLInputElement.prototype;
    var desc = Object.getOwnPropertyDescriptor(proto, 'value');
    if (desc && desc.set) desc.set.call(el, val);
    else el.value = val;
  } catch (e) {
    el.value = val;
  }
  try {
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
  } catch (e) {}
}

function applyAmount(amountStr) {
  var amt = String(amountStr || '').replace(/[^\d]/g, '');
  if (!amt) return false;
  var otherInput = document.getElementById('othermoney');
  var otherRadio = document.getElementById('payohterje');

  // Check if there is an exact matching preset radio first when custom box is hidden (card modes).
  var radios = document.querySelectorAll('input[type="radio"][name="pay_amount"]');
  var matchedPreset = null;
  for (var i = 0; i < radios.length; i++) {
    if (radios[i].value === amt && radios[i].id !== 'payohterje') {
      matchedPreset = radios[i];
      break;
    }
  }
  var otherVisible = !!(otherInput && otherInput.style.display !== 'none' && otherRadio);

  if (matchedPreset) {
    matchedPreset.checked = true;
    try {
      if (typeof window.ylsu2 === 'function') window.ylsu2(Number(amt));
    } catch (e) {}
    return true;
  }

  if (otherVisible) {
    for (var j = 0; j < radios.length; j++) {
      radios[j].checked = false;
    }
    otherRadio.checked = true;
    try {
      if (typeof window.selorder === 'function') window.selorder();
    } catch (e) {}
    otherInput.value = amt;
    try {
      if (typeof window.ylsu === 'function') window.ylsu(otherInput);
    } catch (e) {}
    return true;
  }
  return false;
}

function readCurrentAmount() {
  var otherInput = document.getElementById('othermoney');
  if (otherInput && otherInput.style.display !== 'none') {
    var v = String(otherInput.value || '').replace(/[^\d]/g, '');
    if (v) return { mode: 'custom', value: v };
  }
  var checked = document.querySelector('input[type="radio"][name="pay_amount"]:checked');
  if (checked && checked.value) {
    var rv = String(checked.value || '').replace(/[^\d]/g, '');
    if (rv) return { mode: 'preset', value: rv };
  }
  return null;
}

function wrapPayTypeChange() {
  if (window.__ddthubWrappedPayTypeChange) return;
  if (typeof window.on_pay_type_change !== 'function') return;
  window.__ddthubWrappedPayTypeChange = true;
  var orig = window.on_pay_type_change;
  window.on_pay_type_change = function() {
    var prev = readCurrentAmount();
    var res = orig.apply(this, arguments);
    try {
      var payType = arguments.length >= 2 ? String(arguments[1] || '') : '';
      if (prev && prev.value && (payType === 'alipay' || payType === 'wechat' || payType === 'yeepay')) {
        if (prev.mode === 'custom') {
          var otherInput = document.getElementById('othermoney');
          var otherRadio = document.getElementById('payohterje');
          if (otherInput && otherRadio && otherInput.style.display !== 'none') {
            var radios = document.querySelectorAll('input[type="radio"][name="pay_amount"]');
            for (var i = 0; i < radios.length; i++) radios[i].checked = false;
            otherRadio.checked = true;
            if (typeof window.selorder === 'function') window.selorder();
            otherInput.value = prev.value;
            if (typeof window.ylsu === 'function') window.ylsu(otherInput);
          }
        } else {
          applyAmount(prev.value);
        }
      }
    } catch (e) {}
    return res;
  };
}

function setupLoginFallbackPrefill() {
  var cn = document.getElementById('cn');
  var pwd = document.getElementById('pwd');
  if (!cn || !pwd) return false;
  var form1 = document.getElementById('form1');
  if (form1 && document.getElementById('selectList')) return false;

  setBarStatus('warn', '官网登录态未生效或已过期，请先登录账号（登录成功后将自动进入充值页）');
  var touched = false;
  var markTouched = function(ev) { if (ev && ev.isTrusted) touched = true; };
  cn.addEventListener('input', markTouched, true);
  pwd.addEventListener('input', markTouched, true);

  if (!touched && CFG.username && !cn.value) {
    setInputValue(cn, CFG.username);
  }
  if (!touched && CFG.password && !pwd.value) {
    setInputValue(pwd, CFG.password);
  }
  return true;
}

function sleep(ms) {
  return new Promise(function(resolve){ setTimeout(resolve, ms); });
}

function isRoleListBusy() {
  var tj = document.getElementById('tjButton');
  if (tj && tj.classList && tj.classList.contains('tjBtn-no')) return true;
  var sel = document.getElementById('selectList');
  if (!sel) return false;
  for (var i = 0; i < sel.options.length; i++) {
    var t = (sel.options[i].text || '').trim();
    if (t.indexOf('正在加载') !== -1) return true;
  }
  return false;
}

function collectRealRoles() {
  var sel = document.getElementById('selectList');
  var roles = [];
  if (!sel) return roles;
  for (var i = 0; i < sel.options.length; i++) {
    var opt = sel.options[i];
    var val = String(opt.value || '').trim();
    var text = String(opt.text || '').trim();
    if (!val || val === '0') continue;
    if (text.indexOf('请选择') !== -1 || text.indexOf('正在加载') !== -1 || text.indexOf('还没有创建') !== -1) continue;
    var parts = val.split(',');
    roles.push({
      index: i,
      value: val,
      uid: String(parts[0] || '').trim(),
      roleKey: String(parts[1] || '').trim(),
      nick: text
    });
  }
  return roles;
}

function pickBestRole(roles, wantNick, wantID) {
  if (!roles || roles.length === 0) return null;
  var wn = String(wantNick || '').trim();
  var wid = String(wantID || '').trim();
  var i;
  if (wn) {
    for (i = 0; i < roles.length; i++) {
      if (roles[i].nick === wn) return roles[i];
    }
  }
  if (wid) {
    for (i = 0; i < roles.length; i++) {
      if (roles[i].uid === wid) return roles[i];
    }
  }
  if (wn) {
    var wnl = wn.toLowerCase();
    for (i = 0; i < roles.length; i++) {
      if (roles[i].nick.toLowerCase() === wnl) return roles[i];
    }
  }
  return null;
}

function selectRoleOption(role) {
  var sel = document.getElementById('selectList');
  if (!sel || !role) return false;
  sel.value = role.value;
  if (sel.selectedIndex !== role.index) {
    sel.selectedIndex = role.index;
  }
  try {
    if (window.jQuery) {
      window.jQuery('#selectList').trigger('change');
    } else {
      sel.dispatchEvent(new Event('change', { bubbles: true }));
    }
  } catch (e) {}
  // Ensure hidden role_id and role_key are strictly synchronized with the chosen option.
  var rid = document.getElementById('role_id');
  var rkey = document.getElementById('role_key');
  if (rid) rid.value = role.uid || '';
  if (rkey) rkey.value = role.roleKey || '';
  return true;
}

async function waitForRoleListSettled(timeoutMs) {
  var deadline = Date.now() + (timeoutMs || 6500);
  // Allow getserver -> memberNameBlur to enter loading state first.
  await sleep(120);
  while (Date.now() < deadline) {
    if (!isRoleListBusy()) {
      await sleep(80);
      if (!isRoleListBusy()) return true;
    }
    await sleep(120);
  }
  return !isRoleListBusy();
}

function ensureMemberNameRestored() {
  var m = document.getElementById('member_name');
  var rm = document.getElementById('re_member_name');
  if (!m) return '';
  var cur = String(m.value || '').trim();
  if (!cur && m.defaultValue && String(m.defaultValue).trim()) {
    cur = String(m.defaultValue).trim();
    m.value = cur;
    if (rm) rm.value = cur;
  }
  return cur;
}

async function runPayPageAutofill() {
  ensureStatusBar();

  var userTouchedTarget = false;
  var userTouchedAmount = false;

  document.addEventListener('click', function(ev) {
    if (!ev || !ev.isTrusted || !ev.target) return;
    var el = ev.target;
    if (el.closest && el.closest('#je_set')) {
      userTouchedAmount = true;
    }
    if (el.closest && (el.closest('#gameSet') || el.closest('#cz_select_game') || el.closest('#qfSet') || el.closest('#cz_select_server') || el.closest('#selectList') || el.closest('#czwhere'))) {
      userTouchedTarget = true;
    }
  }, true);

  document.addEventListener('input', function(ev) {
    if (!ev || !ev.isTrusted || !ev.target) return;
    if (ev.target.id === 'othermoney') userTouchedAmount = true;
  }, true);

  document.addEventListener('change', function(ev) {
    if (!ev || !ev.isTrusted || !ev.target) return;
    if (ev.target.id === 'selectList') userTouchedTarget = true;
    if (ev.target.name === 'pay_amount' || ev.target.id === 'othermoney') userTouchedAmount = true;
  }, true);

  // Wait briefly for external payJs.js helpers in case of slow network.
  var fnDeadline = Date.now() + 5000;
  while (Date.now() < fnDeadline) {
    if (typeof window.focusserver === 'function' && typeof window.getserver === 'function' && typeof window.on_pay_type_change === 'function') {
      break;
    }
    await sleep(100);
  }

  wrapPayTypeChange();

  var memberName = ensureMemberNameRestored();
  if (!memberName) {
    setBarStatus('warn', '当前未检测到官网登录态，请先登录账号，或点击右侧「在系统浏览器打开」');
    return;
  }

  // Step 1: Select game = 弹弹堂 (gid=26, payto=100) and hide server dropdown modal.
  if (!userTouchedTarget && typeof window.focusserver === 'function') {
    try {
      window.focusserver(CFG.gameName || '弹弹堂', CFG.gameId || '26', CFG.gamePayTo || '100');
      var srvPopup = document.getElementById('cz_select_server');
      if (srvPopup) srvPopup.style.display = 'none';
      var gamePopup = document.getElementById('cz_select_game');
      if (gamePopup) gamePopup.style.display = 'none';
    } catch (e) {}
  }

  // Step 2: Apply default daily recharge amount (20 CNY -> 2000 元宝) right after focusserver
  // (focusserver calls ylsu2 which wipes #othermoney).
  if (!userTouchedAmount && CFG.defaultAmount >= 5) {
    applyAmount(String(CFG.defaultAmount));
  }

  // Step 3: Resolve server & role across ServerCandidates (e.g. classic_4 -> 11141; classic_1_3 -> 4048/6659/8665).
  var cands = Array.isArray(CFG.serverCandidates) ? CFG.serverCandidates : [];
  if (cands.length === 0) {
    setBarStatus('warn', '已自动选择《弹弹堂》并预填 ' + CFG.defaultAmount + ' 元，请手动选择对应区服与角色');
    return;
  }

  var matchedServer = null;
  var matchedRole = null;
  var firstWithRoles = null;
  var firstWithRolesList = null;

  for (var idx = 0; idx < cands.length; idx++) {
    if (userTouchedTarget) return;
    var cand = cands[idx];
    if (!cand || !cand.name || !cand.sid) continue;

    setBarStatus('info', '正在匹配区服与角色：' + cand.name + '...');
    try {
      if (typeof window.getserver === 'function') {
        window.getserver(cand.name, cand.sid);
      }
      var popS = document.getElementById('cz_select_server');
      if (popS) popS.style.display = 'none';
    } catch (e) {}

    await waitForRoleListSettled(6500);
    if (userTouchedTarget) return;

    var roles = collectRealRoles();
    if (roles.length > 0 && !firstWithRoles) {
      firstWithRoles = cand;
      firstWithRolesList = roles;
    }

    var exact = pickBestRole(roles, CFG.roleNick, CFG.roleId);
    if (exact) {
      matchedServer = cand;
      matchedRole = exact;
      break;
    }
    // If role identity wasn't known yet and this candidate server has exactly 1 role, pick it cleanly.
    if (!CFG.roleNick && !CFG.roleId && roles.length === 1) {
      matchedServer = cand;
      matchedRole = roles[0];
      break;
    }
  }

  if (userTouchedTarget) return;

  if (matchedServer && matchedRole) {
    selectRoleOption(matchedRole);
    if (!userTouchedAmount && CFG.defaultAmount >= 5) {
      applyAmount(String(CFG.defaultAmount));
    }
    var coinEl = document.getElementById('dyyl');
    var coinTxt = coinEl ? String(coinEl.textContent || '').trim() : '';
    var amtSuffix = CFG.defaultAmount + '元' + (coinTxt ? '（' + coinTxt + '元宝）' : '');
    setBarStatus('ok', '已自动选好：弹弹堂 · ' + matchedServer.name + ' · ' + matchedRole.nick + ' · ' + amtSuffix + ' — 请核对信息后点击下方「确认充值」');
  } else {
    // Restore the best server candidate (first one that has roles, else candidate[0]) without guessing a wrong role.
    var restore = firstWithRoles || cands[0];
    if (restore && cands.length > 1 && restore.sid !== cands[cands.length - 1].sid && typeof window.getserver === 'function') {
      try {
        window.getserver(restore.name, restore.sid);
        var popS2 = document.getElementById('cz_select_server');
        if (popS2) popS2.style.display = 'none';
      } catch (e) {}
      await waitForRoleListSettled(5000);
      if (userTouchedTarget) return;
    }
    if (firstWithRolesList && firstWithRolesList.length === 1 && cands.length === 1) {
      var curRoles = collectRealRoles();
      if (curRoles.length === 1) {
        selectRoleOption(curRoles[0]);
        if (!userTouchedAmount && CFG.defaultAmount >= 5) {
          applyAmount(String(CFG.defaultAmount));
        }
        var coinEl2 = document.getElementById('dyyl');
        var coinTxt2 = coinEl2 ? String(coinEl2.textContent || '').trim() : '';
        setBarStatus('ok', '已自动选好：弹弹堂 · ' + restore.name + ' · ' + curRoles[0].nick + ' · ' + CFG.defaultAmount + '元' + (coinTxt2 ? '（' + coinTxt2 + '元宝）' : '') + ' — 请核对信息后点击下方「确认充值」');
        scrollPayFormIntoView();
        return;
      }
    }
    if (!userTouchedAmount && CFG.defaultAmount >= 5) {
      applyAmount(String(CFG.defaultAmount));
    }
    setBarStatus('warn', '已选好《弹弹堂》并预填 ' + CFG.defaultAmount + ' 元，未能精确匹配角色，请手动核对区服与角色');
  }

  scrollPayFormIntoView();
}

function scrollPayFormIntoView() {
  try {
    var box = document.getElementById('neiye_pay_left_infor');
    if (box && typeof box.scrollIntoView === 'function') {
      box.scrollIntoView({ behavior: 'smooth', block: 'start' });
    }
  } catch (e) {}
}

function boot() {
  if (!isWanPayHost()) return;
  if (document.getElementById('form1') && document.getElementById('selectList') && document.getElementById('je_set')) {
    var schedule = function() {
      setTimeout(function() {
        runPayPageAutofill();
      }, 120);
    };
    if (window.jQuery) {
      window.jQuery(document).ready(schedule);
    } else {
      schedule();
    }
    return;
  }
  if (!setupLoginFallbackPrefill()) {
    ensureStatusBar();
    setBarStatus('info', '正在浏览七道官网充值相关页面，可随时点击右侧「在系统浏览器打开」');
  }
}

if (document.readyState === 'complete' || document.readyState === 'interactive') {
  boot();
} else {
  document.addEventListener('DOMContentLoaded', boot, { once: true });
}
})();`, cfgJSON)
}
