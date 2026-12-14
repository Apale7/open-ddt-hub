//go:build windows

package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"ddt-hub/internal/webview2/edge"

	"ddt-hub/internal/protocol"
)

// ChannelBrowserRequest carries parameters for opening an isolated right-stage WebView2 login/server-selection view.
type ChannelBrowserRequest struct {
	SessionID  string
	AccountID  string
	Channel    string
	EntryURL   string
	ProfileDir string
	Username   string
	Password   string // Optional transient credential for whitelisted ptlogin2 prefill; never logged or persisted here
	Active     bool
}

type browserFlashBridgeMsg struct {
	Type      string `json:"type"`
	PageURL   string `json:"page_url"`
	MovieURL  string `json:"movie_url"`
	FlashVars string `json:"flash_vars"`
	BaseURL   string `json:"base_url"`
	WMode     string `json:"wmode"`
	BGColor   string `json:"bgcolor"`
	PageHTML  string `json:"page_html"`
	// Redacted diagnostic fields (never carries passwords, cookies, or query values on disk)
	IsTop    bool                   `json:"is_top,omitempty"`
	Title    string                 `json:"title,omitempty"`
	Iframes  []browserDiagIframe    `json:"iframes,omitempty"`
	Objects  []browserDiagObject    `json:"objects,omitempty"`
	Embeds   []browserDiagEmbed     `json:"embeds,omitempty"`
	Keywords []string               `json:"keywords,omitempty"`
	Errors   []string               `json:"errors,omitempty"`
	HasSWF   bool                   `json:"has_swf,omitempty"`
	SWFHints []string               `json:"swf_hints,omitempty"`
}

type browserDiagIframe struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
	Src  string `json:"src,omitempty"`
	W    int    `json:"w,omitempty"`
	H    int    `json:"h,omitempty"`
}

type browserDiagObject struct {
	Data      string   `json:"data,omitempty"`
	ClassID   string   `json:"classid,omitempty"`
	Movie     string   `json:"movie,omitempty"`
	ParamKeys []string `json:"param_keys,omitempty"`
	FlashVars string   `json:"flash_vars,omitempty"`
}

type browserDiagEmbed struct {
	Src       string `json:"src,omitempty"`
	Type      string `json:"type,omitempty"`
	FlashVars string `json:"flash_vars,omitempty"`
}

type channelBrowserView struct {
	win        *Window
	sessionID  string
	accountID  string
	channel    string
	entryURL   string
	profileDir string

	hostHWND uintptr
	cr       *edge.Chromium
	wv       uintptr
	wv2      uintptr

	creating           bool
	destroyed          bool
	handoffStarted     bool
	gameFrameResolving bool
	pendingSWF         *protocol.GameLaunchParams
	pendingTimer       *time.Timer

	releaseHandlers []func()

	hdrMu       sync.Mutex
	seenCookies map[string]string // host -> Cookie header seen on committed requests
	lastReferer string
	diagPath    string
}

var diagLogMu sync.Mutex

func redactDiagURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid-url>"
	}
	base := u.Scheme + "://" + u.Host + u.Path
	if u.Scheme == "" && u.Host == "" {
		base = u.Path
	}
	if u.RawQuery == "" {
		return base
	}
	keys := extractQueryKeyNames(u.RawQuery)
	if len(keys) == 0 {
		return base + "?<query>"
	}
	return base + "?keys=[" + strings.Join(keys, ",") + "]"
}

func extractQueryKeyNames(rawQuery string) []string {
	rawQuery = strings.TrimSpace(rawQuery)
	if rawQuery == "" {
		return nil
	}
	seen := make(map[string]bool)
	var keys []string
	for _, seg := range strings.Split(rawQuery, "&") {
		if seg == "" {
			continue
		}
		k := seg
		if eq := strings.IndexByte(seg, '='); eq >= 0 {
			k = seg[:eq]
		}
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		keys = append(keys, k)
		if len(keys) >= 24 {
			break
		}
	}
	return keys
}

func appendChannelDiagLog(diagPath, sessionID, channel, tag, detail string) {
	if diagPath == "" {
		return
	}
	line := fmt.Sprintf("%s [ch_diag] sess=%s ch=%s %s %s\n", time.Now().Format("15:04:05.000"), sessionID, channel, tag, detail)
	log.Print(line)
	diagLogMu.Lock()
	defer diagLogMu.Unlock()
	if st, err := os.Stat(diagPath); err == nil && st.Size() > 256*1024 {
		_ = os.WriteFile(diagPath, nil, 0o600)
	}
	f, err := os.OpenFile(diagPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}

var (
	chBrowserClassOnce sync.Once
	chBrowserWndProcCB uintptr
)

func ensureChannelBrowserClassRegistered() {
	chBrowserClassOnce.Do(func() {
		chBrowserWndProcCB = syscall.NewCallback(channelBrowserContainerWndProc)
		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("DDTHubChannelBrowserHost")
		curArrow, _, _ := procLoadCursorW.Call(0, idcArrow)
		bgCanvas, _, _ := procCreateSolidBrush.Call(0x00FAFAFA)
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			Style:         csHRedraw | csVRedraw,
			LpfnWndProc:   chBrowserWndProcCB,
			HInstance:     hInst,
			HCursor:       curArrow,
			HbrBackground: bgCanvas,
			LpszClassName: clsName,
		}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	})
}

func channelBrowserContainerWndProc(hwnd, m, wParam, lParam uintptr) uintptr {
	if m == wmEraseBkgnd {
		return 1
	}
	r, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return r
}

// ChannelProfileDir returns the isolated per-account WebView2 user data directory:
// <DataDir>/channel_profiles/<account_id>
func ChannelProfileDir(dataDir, accountID string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(accountID) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	safe := b.String()
	if safe == "" {
		safe = "default"
	}
	return filepath.Join(dataDir, "channel_profiles", safe)
}

// buildChannelInitScript constructs the pre-document WebView2 initialization script injected into
// both the top document and all child iframes before any page JavaScript executes.
func buildChannelInitScript(channel, prefillUser, prefillPwd string) string {
	return buildChannelInitScriptWithDebug(channel, prefillUser, prefillPwd, false)
}

func buildChannelInitScriptWithDebug(channel, prefillUser, prefillPwd string, debugDiag bool) string {
	ch := protocol.NormalizeChannelID(channel)
	allowPrefill := (ch == protocol.Channel7RoadClassic || ch == protocol.ChannelQQGameClassic || ch == protocol.Channel4399Classic) && prefillPwd != ""
	is4399Channel := ch == protocol.Channel4399Classic
	prefillChJSON, _ := json.Marshal(ch)
	userJSON, _ := json.Marshal(prefillUser)
	pwdJSON, _ := json.Marshal(prefillPwd)
	if !allowPrefill {
		prefillChJSON = []byte(`""`)
		userJSON = []byte(`""`)
		pwdJSON = []byte(`""`)
	}

	return fmt.Sprintf(`(function(){
'use strict';
if (window.__ddthubChInitDone) return;
window.__ddthubChInitDone = true;

// 1. Spoof Flash Player 19.0 r0 environment before qqgame_app_frame4.js checkFlashEnvironment() runs.
try {
  var fakeMime = {
    type: 'application/x-shockwave-flash',
    suffixes: 'swf',
    description: 'Shockwave Flash',
    enabledPlugin: null
  };
  var fakePlugin = {
    0: fakeMime,
    length: 1,
    name: 'Shockwave Flash',
    filename: 'NPSWF64_19_0_0_162.dll',
    description: 'Shockwave Flash 19.0 r0',
    version: '19.0.0.162',
    item: function(i){ return i === 0 ? fakeMime : null; },
    namedItem: function(n){ return n === 'application/x-shockwave-flash' ? fakeMime : null; }
  };
  fakeMime.enabledPlugin = fakePlugin;

  var pluginList = [];
  try {
    var origP = navigator.plugins;
    if (origP && origP.length) {
      for (var i = 0; i < origP.length; i++) {
        if (origP[i] && origP[i].name !== 'Shockwave Flash') pluginList.push(origP[i]);
      }
    }
  } catch (e) {}
  pluginList.push(fakePlugin);

  var fakePlugins = {
    length: pluginList.length,
    item: function(idx){ return pluginList[idx] || null; },
    namedItem: function(name){
      if (name === 'Shockwave Flash') return fakePlugin;
      for (var j = 0; j < pluginList.length; j++) {
        if (pluginList[j] && pluginList[j].name === name) return pluginList[j];
      }
      return null;
    },
    refresh: function(){}
  };
  for (var pi = 0; pi < pluginList.length; pi++) {
    fakePlugins[pi] = pluginList[pi];
    if (pluginList[pi] && pluginList[pi].name) fakePlugins[pluginList[pi].name] = pluginList[pi];
  }
  fakePlugins['Shockwave Flash'] = fakePlugin;
  if (typeof Symbol !== 'undefined' && Symbol.iterator) {
    fakePlugins[Symbol.iterator] = function(){
      var k = 0;
      return { next: function(){ return k < pluginList.length ? { value: pluginList[k++], done: false } : { done: true }; } };
    };
  }

  var mimeList = [];
  try {
    var origM = navigator.mimeTypes;
    if (origM && origM.length) {
      for (var m = 0; m < origM.length; m++) {
        if (origM[m] && origM[m].type !== 'application/x-shockwave-flash') mimeList.push(origM[m]);
      }
    }
  } catch (e) {}
  mimeList.push(fakeMime);

  var fakeMimeTypes = {
    length: mimeList.length,
    item: function(idx){ return mimeList[idx] || null; },
    namedItem: function(name){
      if (name === 'application/x-shockwave-flash') return fakeMime;
      for (var j = 0; j < mimeList.length; j++) {
        if (mimeList[j] && mimeList[j].type === name) return mimeList[j];
      }
      return null;
    }
  };
  for (var mi = 0; mi < mimeList.length; mi++) {
    fakeMimeTypes[mi] = mimeList[mi];
    if (mimeList[mi] && mimeList[mi].type) fakeMimeTypes[mimeList[mi].type] = mimeList[mi];
  }
  fakeMimeTypes['application/x-shockwave-flash'] = fakeMime;
  if (typeof Symbol !== 'undefined' && Symbol.iterator) {
    fakeMimeTypes[Symbol.iterator] = function(){
      var k = 0;
      return { next: function(){ return k < mimeList.length ? { value: mimeList[k++], done: false } : { done: true }; } };
    };
  }

  Object.defineProperty(navigator, 'plugins', { get: function(){ return fakePlugins; }, configurable: true });
  Object.defineProperty(navigator, 'mimeTypes', { get: function(){ return fakeMimeTypes; }, configurable: true });
} catch (e) {}

// 2. Host messaging bridge (cross-origin child iframes relay through window.top to chrome.webview.postMessage).
function sendToHost(payload) {
  try {
    if (window === window.top) {
      if (window.chrome && window.chrome.webview && window.chrome.webview.postMessage) {
        window.chrome.webview.postMessage(JSON.stringify(payload));
      }
    } else if (window.top && window.top.postMessage) {
      window.top.postMessage({ __ddthub_ch_bridge: 1, payload: payload }, '*');
    }
  } catch (e) {}
}

if (window === window.top) {
  window.addEventListener('message', function(ev) {
    try {
      if (ev && ev.data && ev.data.__ddthub_ch_bridge === 1 && ev.data.payload) {
        var p = ev.data.payload;
        if (p && (p.type === 'flash_launch' || p.type === 'flash_html' || p.type === 'game_frame_url' || p.type === 'diag')) {
          sendToHost(p);
        }
      }
    } catch (e) {}
  });
}

// 3. Intercept window.open & target="_blank" to keep server-entry navigation inside this WebView2.
try {
  window.open = function(u) {
    try {
      if (typeof u === 'string' && u && !/^javascript:/i.test(u) && u !== 'about:blank') {
        location.href = new URL(u, location.href).href;
      }
    } catch (e) {}
    return window;
  };
} catch (e) {}

try {
  document.addEventListener('click', function(ev) {
    try {
      var el = ev.target;
      while (el && el.tagName !== 'A') el = el.parentElement;
      if (el && el.tagName === 'A' && el.target && el.target.toLowerCase() === '_blank') {
        el.target = '_self';
      }
    } catch (e) {}
  }, true);
  document.addEventListener('submit', function(ev) {
    try {
      var f = ev.target;
      if (f && f.target && f.target.toLowerCase() === '_blank') {
        f.target = '_self';
      }
    } catch (e) {}
  }, true);
} catch (e) {}

// 4. Whitelisted channel credential prefill (never auto-submits any login form).
(function(){
  var doPrefill = %t;
  var prefillChannel = %s;
  var is4399Channel = %t;
  var uVal = %s;
  var pVal = %s;
  var host = (location.hostname || '').toLowerCase();

  var nativeSetter = null;
  try {
    var desc = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value');
    if (desc && typeof desc.set === 'function') nativeSetter = desc.set;
  } catch (e) {}

  function setInputValue(el, val) {
    if (!el) return;
    if (nativeSetter) {
      nativeSetter.call(el, val);
    } else {
      el.value = val;
    }
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
  }

  // 4a. QQ ptlogin2 prefill (strictly xui.ptlogin2.qq.com only, never auto-submits).
  if (doPrefill && prefillChannel === 'qqgame_classic' && host === 'xui.ptlogin2.qq.com' && pVal) {
    var switched = false;
    var filled = false;
    var tries = 0;

    function tryQQPrefill() {
      if (filled) return true;
      tries++;
      var uEl = document.getElementById('u');
      var pEl = document.getElementById('p');
      var swEl = document.getElementById('switcher_plogin');
      var formVisible = !!(uEl && pEl && uEl.offsetParent !== null && pEl.offsetParent !== null);

      if (!formVisible && swEl && !switched) {
        switched = true;
        try { swEl.click(); } catch (e) {}
        return false;
      }
      if (uEl && pEl && uEl.offsetParent !== null && pEl.offsetParent !== null) {
        if (uVal && uEl.value !== uVal) setInputValue(uEl, uVal);
        if (pVal && !pEl.value) setInputValue(pEl, pVal);
        filled = true;
        return true;
      }
      return tries > 100;
    }

    var qqTimer = setInterval(function(){
      if (tryQQPrefill()) clearInterval(qqTimer);
    }, 250);
    document.addEventListener('DOMContentLoaded', tryQQPrefill);
    window.addEventListener('load', tryQQPrefill);
  }

  // 4b. 4399 login_game.php & ptlogin.4399.com prefill (strictly web.4399.com / ptlogin.4399.com only, never auto-submits).
  if (is4399Channel && (host === 'web.4399.com' || host === 'ptlogin.4399.com')) {
    var autoLoginDone = false;
    var userEdited = false;
    var guardBound = false;
    var filledAt = 0;
    var codeFocused = false;
    var tries4399 = 0;

    function hideTip4399(el) {
      if (!el) return;
      try {
        el.style.fontWeight = 'bold';
        var parent = el.parentElement;
        if (parent) {
          var tips = parent.querySelectorAll('.input_tip');
          for (var i = 0; i < tips.length; i++) {
            tips[i].style.display = 'none';
          }
        }
      } catch (e) {}
    }

    function setInput4399(el, val) {
      if (!el) return;
      if (nativeSetter) {
        nativeSetter.call(el, val);
      } else {
        el.value = val;
      }
      el.dispatchEvent(new Event('focus', { bubbles: true }));
      el.dispatchEvent(new Event('input', { bubbles: true }));
      el.dispatchEvent(new Event('change', { bubbles: true }));
      el.dispatchEvent(new Event('keyup', { bubbles: true }));
      hideTip4399(el);
    }

    function ensureAutoLoginChecked() {
      if (autoLoginDone) return;
      var autoEl = document.getElementById('auto_login') || document.querySelector('input[name="autologin"]');
      if (!autoEl) return;
      autoLoginDone = true;
      try {
        if (!autoEl.checked) {
          autoEl.checked = true;
          autoEl.dispatchEvent(new Event('change', { bubbles: true }));
        }
        var boxLabel = document.querySelector('label.fui_checkbox[for="auto_login"]');
        if (boxLabel && boxLabel.classList && !boxLabel.classList.contains('fui_checkbox_checked')) {
          boxLabel.classList.add('fui_checkbox_checked');
        }
      } catch (e) {}
    }

    function find4399Fields() {
      if (host === 'web.4399.com') {
        return {
          uEl: document.getElementById('s_user') || document.querySelector('.loginbox input[name="username"]'),
          pEl: document.getElementById('s_password') || document.querySelector('.loginbox input[name="password"]'),
          submitEl: document.querySelector('.loginbox input.submit, .loginbox input[type="submit"]'),
          codeEl: document.getElementById('s_imgcode') || document.querySelector('.loginbox input[name="code"]')
        };
      }
      return {
        uEl: document.getElementById('username') || document.querySelector('input[name="username"]'),
        pEl: document.getElementById('j-password') || document.getElementById('password') || document.querySelector('input[name="password"]'),
        submitEl: document.querySelector('input[type="submit"], button[type="submit"]'),
        codeEl: document.querySelector('input[name="code"], input[name="inputCaptcha"]')
      };
    }

    function bindUserEditGuard(uEl, pEl) {
      if (guardBound) return;
      guardBound = true;
      var onEdit = function(){ userEdited = true; };
      try {
        if (uEl) {
          uEl.addEventListener('keydown', onEdit, true);
          uEl.addEventListener('paste', onEdit, true);
        }
        if (pEl) {
          pEl.addEventListener('keydown', onEdit, true);
          pEl.addEventListener('paste', onEdit, true);
        }
      } catch (e) {}
    }

    function tryFocus4399Code(codeEl) {
      if (codeFocused || userEdited || !codeEl) return;
      if (codeEl.offsetParent !== null && !codeEl.disabled) {
        codeFocused = true;
        try { codeEl.focus(); } catch (e) {}
      }
    }

    function try4399Step() {
      tries4399++;
      var f = find4399Fields();
      var uEl = f.uEl;
      var pEl = f.pEl;
      var submitEl = f.submitEl;
      var codeEl = f.codeEl;

      var ready = !!(
        uEl && pEl &&
        uEl.offsetParent !== null && pEl.offsetParent !== null &&
        uEl.value !== '加载中...' &&
        !uEl.disabled && !pEl.disabled &&
        (!submitEl || !submitEl.disabled)
      );
      if (!ready) {
        return tries4399 > 120;
      }

      ensureAutoLoginChecked();
      if (!doPrefill || prefillChannel !== '4399_classic' || !pVal) {
        return true;
      }

      bindUserEditGuard(uEl, pEl);
      var now = Date.now();
      if (!filledAt) {
        if (uVal) setInput4399(uEl, uVal);
        if (pVal) setInput4399(pEl, pVal);
        try { uEl.dispatchEvent(new Event('blur', { bubbles: true })); } catch (e) {}
        filledAt = now;
        tryFocus4399Code(codeEl);
        return false;
      }

      // Guard window (~2.5s) against late 4399 init scripts clearing the inputs, and auto-focus captcha once shown.
      if (!userEdited) {
        if (uVal && (uEl.value === '' || uEl.value === '加载中...')) {
          setInput4399(uEl, uVal);
        } else if (uEl.value) {
          hideTip4399(uEl);
        }
        if (pVal && !pEl.value) {
          setInput4399(pEl, pVal);
        } else if (pEl.value) {
          hideTip4399(pEl);
        }
        tryFocus4399Code(codeEl);
      }
      return userEdited || (now - filledAt > 2500);
    }

    var t4399 = setInterval(function(){
      if (try4399Step()) clearInterval(t4399);
    }, 200);
    document.addEventListener('DOMContentLoaded', try4399Step);
    window.addEventListener('load', try4399Step);
  }

  // 4c. 7road wan.com login prefill (strictly *.wan.com only, never auto-submits).
  if (doPrefill && prefillChannel === '7road_classic' && (host === 'www.wan.com' || host === 'wan.com' || host === 'ddt.wan.com') && pVal) {
    var wanFilled = false;
    var wanUserEdited = false;
    var wanGuardBound = false;
    var wanTries = 0;

    function tryWanPrefill() {
      if (wanUserEdited) return true;
      wanTries++;
      var uEl = document.getElementById('cn') || document.querySelector('input[name="cn"], input[name="username"], input[name="account"]');
      var pEl = document.getElementById('pwd') || document.querySelector('input[name="pwd"], input[name="password"]');
      if (!uEl || !pEl || uEl.offsetParent === null || pEl.offsetParent === null || uEl.disabled || pEl.disabled) {
        return wanTries > 120;
      }
      if (!wanGuardBound) {
        wanGuardBound = true;
        var markEdited = function(){ wanUserEdited = true; };
        try {
          uEl.addEventListener('keydown', markEdited, true);
          uEl.addEventListener('paste', markEdited, true);
          pEl.addEventListener('keydown', markEdited, true);
          pEl.addEventListener('paste', markEdited, true);
        } catch (e) {}
      }
      if (!wanFilled || (!uEl.value && uVal) || (!pEl.value && pVal)) {
        if (uVal && !uEl.value) setInputValue(uEl, uVal);
        if (pVal && !pEl.value) setInputValue(pEl, pVal);
        wanFilled = true;
      }
      return wanTries > 20;
    }

    var tWan = setInterval(function(){
      if (tryWanPrefill()) clearInterval(tWan);
    }, 200);
    document.addEventListener('DOMContentLoaded', tryWanPrefill);
    window.addEventListener('load', tryWanPrefill);
  }
})();

// 5. Flash launch parameter capture (swfobject.embedSWF + AC_FL_RunContent + MutationObserver on <object>/<embed>).
var launchSent = false;
var htmlFallbackSent = false;
var gameBoxNavigated = false;
var ignoredSWFs = ['begingame.swf', 'expressinstall.swf', 'clipboard.swf', 'zeroclipboard', 'zero.swf'];

function isIgnoredSWF(u) {
  var low = String(u || '').toLowerCase();
  for (var i = 0; i < ignoredSWFs.length; i++) {
    if (low.indexOf(ignoredSWFs[i]) >= 0) return true;
  }
  return false;
}

function resolveAbs(raw) {
  if (!raw) return '';
  try { return new URL(String(raw).trim(), location.href).href; } catch (e) { return String(raw).trim(); }
}

function serializeFV(fv) {
  if (!fv) return '';
  if (typeof fv === 'string') return fv;
  if (typeof fv === 'object') {
    var parts = [];
    for (var k in fv) {
      if (Object.prototype.hasOwnProperty.call(fv, k) && fv[k] !== undefined && fv[k] !== null) {
        parts.push(encodeURIComponent(k) + '=' + encodeURIComponent(String(fv[k])));
      }
    }
    return parts.join('&');
  }
  return '';
}

function looksLikeDDTLaunch(movie, fv) {
  var m = String(movie || '').trim();
  if (!m || isIgnoredSWF(m)) return false;
  var lowM = m.toLowerCase();
  var lowFV = String(fv || '').toLowerCase();
  if (lowM.indexOf('loading.swf') >= 0) return true;
  if (lowM.indexOf('config=') >= 0 || lowFV.indexOf('config=') >= 0) return true;
  if (lowM.indexOf('.swf') >= 0 && (lowM.indexOf('user=') >= 0 || lowFV.indexOf('user=') >= 0) && (lowM.indexOf('key=') >= 0 || lowFV.indexOf('key=') >= 0)) {
    return true;
  }
  return false;
}

function emitLaunch(movie, fv, base, wmode, bgcolor) {
  if (launchSent) return;
  if (!looksLikeDDTLaunch(movie, fv)) return;
  launchSent = true;
  sendToHost({
    type: 'flash_launch',
    page_url: location.href,
    movie_url: resolveAbs(movie),
    flash_vars: String(fv || ''),
    base_url: base ? resolveAbs(base) : '',
    wmode: String(wmode || ''),
    bgcolor: String(bgcolor || '')
  });
}

// 5a. Hook swfobject.embedSWF
(function(){
  function wrapSWFObject(obj) {
    if (!obj || typeof obj !== 'object' || obj.__ddthubWrapped) return obj;
    try {
      if (typeof obj.embedSWF === 'function') {
        var orig = obj.embedSWF;
        obj.embedSWF = function(swfUrl, id, w, h, ver, xi, fv, par, att, cb) {
          try {
            var fvStr = serializeFV(fv);
            if (!fvStr && par) fvStr = serializeFV(par.flashvars || par.FlashVars);
            emitLaunch(swfUrl, fvStr, par && par.base, par && par.wmode, par && par.bgcolor);
          } catch (e) {}
          return orig.apply(this, arguments);
        };
      }
      obj.__ddthubWrapped = true;
    } catch (e) {}
    return obj;
  }
  try {
    var _swfObj = window.swfobject;
    if (_swfObj) wrapSWFObject(_swfObj);
    Object.defineProperty(window, 'swfobject', {
      configurable: true,
      get: function(){ return _swfObj; },
      set: function(v){ _swfObj = wrapSWFObject(v); }
    });
  } catch (e) {}
})();

// 5b. Hook AC_FL_RunContent
(function(){
  function wrapACFL(fn) {
    if (typeof fn !== 'function' || fn.__ddthubWrapped) return fn;
    var wrapped = function() {
      try {
        var props = {};
        for (var i = 0; i + 1 < arguments.length; i += 2) {
          var k = String(arguments[i] || '').toLowerCase();
          if (k) props[k] = String(arguments[i + 1] || '');
        }
        var mv = props.movie || props.src || '';
        if (mv && mv.toLowerCase().indexOf('.swf') < 0) {
          var q = mv.indexOf('?');
          mv = q >= 0 ? (mv.slice(0, q) + '.swf' + mv.slice(q)) : (mv + '.swf');
        }
        emitLaunch(mv, props.flashvars || '', props.base || '', props.wmode || '', props.bgcolor || '');
      } catch (e) {}
      return fn.apply(this, arguments);
    };
    wrapped.__ddthubWrapped = true;
    return wrapped;
  }
  try {
    var _acfl = window.AC_FL_RunContent;
    if (_acfl) _acfl = wrapACFL(_acfl);
    Object.defineProperty(window, 'AC_FL_RunContent', {
      configurable: true,
      get: function(){ return _acfl; },
      set: function(v){ _acfl = wrapACFL(v); }
    });
  } catch (e) {}
})();

// 5c. Scan DOM <object>/<embed> and fallback HTML on game entry frames.
function tryBreakout4399MixedGameBox() {
  if (gameBoxNavigated || launchSent) return false;
  if (!%t || window !== window.top) return false;
  try {
    var host = (location.hostname || '').toLowerCase();
    var pth = (location.pathname || '').toLowerCase();
    if (host !== 'web.4399.com' || pth.indexOf('/stat/togame.php') !== 0) {
      return false;
    }
    var targetSrc = '';
    var gFrame = document.getElementById('game_box') || document.querySelector('iframe[name="game_box"]');
    if (gFrame) {
      var s = (gFrame.getAttribute('src') || '').trim();
      if (/^https?:\/\//i.test(s)) targetSrc = s;
    }
    if (!targetSrc) {
      var frames = document.querySelectorAll('iframe');
      for (var i = 0; i < frames.length; i++) {
        var fs = (frames[i].getAttribute('src') || '').trim();
        if (/^https?:\/\//i.test(fs) && !/^https?:\/\/(?:web|record|apps)\.4399\.com\//i.test(fs)) {
          targetSrc = fs;
          break;
        }
      }
    }
    if (!targetSrc) return false;
    gameBoxNavigated = true;
    // Hand the game_box Auth URL directly to the Go host for pure-Go HTTP resolution
    // so Chromium CSP upgrade-insecure-requests / Mixed Content never rewrites http:// into https://.
    sendToHost({
      type: 'game_frame_url',
      page_url: location.href,
      movie_url: targetSrc
    });
    return true;
  } catch (e) {}
  return false;
}

function scanDOM() {
  if (launchSent) return;
  if (tryBreakout4399MixedGameBox()) return;
  try {
    var objs = document.querySelectorAll('object');
    for (var i = 0; i < objs.length; i++) {
      var o = objs[i];
      var props = {};
      var dataAttr = o.getAttribute('data');
      if (dataAttr) props.movie = dataAttr;
      var params = o.querySelectorAll('param');
      for (var j = 0; j < params.length; j++) {
        var pn = (params[j].getAttribute('name') || '').toLowerCase();
        var pv = params[j].getAttribute('value') || '';
        if (pn && pv) props[pn] = pv;
      }
      var nested = o.querySelector('embed');
      if (nested) {
        if (!props.movie && nested.getAttribute('src')) props.movie = nested.getAttribute('src');
        if (!props.flashvars && nested.getAttribute('flashvars')) props.flashvars = nested.getAttribute('flashvars');
        if (!props.base && nested.getAttribute('base')) props.base = nested.getAttribute('base');
        if (!props.wmode && nested.getAttribute('wmode')) props.wmode = nested.getAttribute('wmode');
        if (!props.bgcolor && nested.getAttribute('bgcolor')) props.bgcolor = nested.getAttribute('bgcolor');
      }
      emitLaunch(props.movie || props.src || '', props.flashvars || '', props.base || '', props.wmode || '', props.bgcolor || '');
      if (launchSent) return;
    }

    var embeds = document.querySelectorAll('embed');
    for (var e = 0; e < embeds.length; e++) {
      var em = embeds[e];
      emitLaunch(
        em.getAttribute('src') || '',
        em.getAttribute('flashvars') || '',
        em.getAttribute('base') || '',
        em.getAttribute('wmode') || '',
        em.getAttribute('bgcolor') || ''
      );
      if (launchSent) return;
    }

    // Fallback: if this frame's raw HTML contains Loading.swf (e.g. inside inline script), let Go parse it.
    // Track htmlFallbackSent separately so a non-matching template never blocks later <object>/<embed>/swfobject hooks.
    var h = location.hostname.toLowerCase();
    var pth = (location.pathname || '').toLowerCase();
    var isLoginHost =
      h === 'xui.ptlogin2.qq.com' ||
      h === 'minigame.qq.com' ||
      h === 'ptlogin.4399.com' ||
      h === 'extlogin.4399.com' ||
      (h === 'web.4399.com' && pth.indexOf('/user/') === 0);
    if (!htmlFallbackSent && h && !isLoginHost && document.documentElement) {
      var html = document.documentElement.outerHTML || '';
      if (html.length > 0 && html.length <= 262144 && /loading\.swf/i.test(html)) {
        htmlFallbackSent = true;
        sendToHost({
          type: 'flash_html',
          page_url: location.href,
          page_html: html
        });
      }
    }
  } catch (err) {}
}

try {
  var mo = new MutationObserver(function(){ scanDOM(); });
  var startObserve = function() {
    if (document.documentElement) {
      mo.observe(document.documentElement, { childList: true, subtree: true, attributes: true, attributeFilter: ['src', 'data', 'value', 'flashvars'] });
    }
    scanDOM();
  };
  if (document.documentElement) {
    startObserve();
  } else {
    document.addEventListener('DOMContentLoaded', startObserve);
  }
  document.addEventListener('DOMContentLoaded', scanDOM);
  window.addEventListener('load', scanDOM);
} catch (e) {}

// 6. Lightweight structural diagnostics (active only when --debug-ui is enabled; Go redacts all query values).
(function(){
  if (!%t) return;
  var jsErrors = [];
  try {
    window.addEventListener('error', function(ev) {
      try {
        if (jsErrors.length < 5 && ev && ev.message) {
          jsErrors.push(String(ev.message).slice(0, 120));
        }
      } catch (e) {}
    }, true);
  } catch (e) {}

  function sendDiagSnapshot() {
    if (launchSent) return;
    try {
      var h = (location.hostname || '').toLowerCase();
      var pth = (location.pathname || '').toLowerCase();
      if (h === 'xui.ptlogin2.qq.com' || h === 'ptlogin.4399.com' || (h === 'web.4399.com' && pth.indexOf('/user/') === 0)) {
        return;
      }
      var iframes = [];
      var frEls = document.querySelectorAll('iframe, frame');
      for (var i = 0; i < frEls.length && iframes.length < 10; i++) {
        var fr = frEls[i];
        var rc = fr.getBoundingClientRect ? fr.getBoundingClientRect() : { width: 0, height: 0 };
        iframes.push({
          id: fr.id || '',
          name: fr.name || '',
          src: resolveAbs(fr.getAttribute('src') || ''),
          w: Math.round(rc.width || 0),
          h: Math.round(rc.height || 0)
        });
      }
      var objects = [];
      var objEls = document.querySelectorAll('object');
      for (var oi = 0; oi < objEls.length && objects.length < 8; oi++) {
        var o = objEls[oi];
        var pKeys = [];
        var mv = '';
        var fv = '';
        var ps = o.querySelectorAll('param');
        for (var pi = 0; pi < ps.length; pi++) {
          var pn = (ps[pi].getAttribute('name') || '').toLowerCase();
          var pv = ps[pi].getAttribute('value') || '';
          if (pn) pKeys.push(pn);
          if ((pn === 'movie' || pn === 'src') && !mv) mv = resolveAbs(pv);
          if (pn === 'flashvars' && !fv) fv = pv;
        }
        objects.push({
          data: resolveAbs(o.getAttribute('data') || ''),
          classid: o.getAttribute('classid') || '',
          movie: mv,
          param_keys: pKeys,
          flash_vars: fv
        });
      }
      var embeds = [];
      var emEls = document.querySelectorAll('embed');
      for (var ei = 0; ei < emEls.length && embeds.length < 8; ei++) {
        var em = emEls[ei];
        embeds.push({
          src: resolveAbs(em.getAttribute('src') || ''),
          type: em.getAttribute('type') || '',
          flash_vars: em.getAttribute('flashvars') || ''
        });
      }
      var html = document.documentElement ? (document.documentElement.outerHTML || '') : '';
      var hasSWF = /\.swf/i.test(html);
      var swfHints = [];
      if (hasSWF) {
        var re = /(?:https?:)?\/\/[^"'\s<>\\]+\.swf(?:\?[^"'\s<>\\]*)?|[a-zA-Z0-9_./-]+\.swf(?:\?[^"'\s<>\\]*)?/gi;
        var m;
        while ((m = re.exec(html)) !== null && swfHints.length < 6) {
          swfHints.push(resolveAbs(m[0]));
        }
      }
      var kwList = ['flash', '插件', '登录器', '微端', '实名', '防沉迷', '维护', '加载', '不支持', '屏蔽', '拦截', '错误'];
      var bodyTxt = (document.body && document.body.innerText ? document.body.innerText : '').toLowerCase();
      var foundKw = [];
      for (var ki = 0; ki < kwList.length; ki++) {
        if (bodyTxt.indexOf(kwList[ki]) >= 0) foundKw.push(kwList[ki]);
      }
      sendToHost({
        type: 'diag',
        is_top: window === window.top,
        page_url: location.href,
        title: String(document.title || '').slice(0, 60),
        iframes: iframes,
        objects: objects,
        embeds: embeds,
        has_swf: hasSWF,
        swf_hints: swfHints,
        keywords: foundKw,
        errors: jsErrors.slice(0, 5)
      });
    } catch (e) {}
  }

  setTimeout(sendDiagSnapshot, 700);
  setTimeout(sendDiagSnapshot, 2500);
  setTimeout(sendDiagSnapshot, 5000);
})();
})();`, allowPrefill, string(prefillChJSON), is4399Channel, string(userJSON), string(pwdJSON), is4399Channel, debugDiag)
}

func isValidChannelLaunchParams(p *protocol.GameLaunchParams) bool {
	if p == nil {
		return false
	}
	movie := strings.TrimSpace(p.MovieURL)
	if movie == "" {
		return false
	}
	u, err := url.Parse(movie)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	lowMovie := strings.ToLower(movie)
	for _, ig := range []string{"begingame.swf", "expressinstall.swf", "clipboard.swf", "zero.swf", "zeroclipboard"} {
		if strings.Contains(lowMovie, ig) {
			return false
		}
	}
	lowFV := strings.ToLower(p.FlashVars)
	if strings.Contains(lowMovie, "loading.swf") {
		return true
	}
	if strings.Contains(lowMovie, "config=") || strings.Contains(lowFV, "config=") {
		return true
	}
	if strings.Contains(lowMovie, ".swf") &&
		(strings.Contains(lowMovie, "user=") || strings.Contains(lowFV, "user=")) &&
		(strings.Contains(lowMovie, "key=") || strings.Contains(lowFV, "key=")) {
		return true
	}
	return false
}

func normalizeChannelLaunchParams(p *protocol.GameLaunchParams) *protocol.GameLaunchParams {
	if p == nil {
		return nil
	}
	cp := *p
	cp.MovieURL = strings.TrimSpace(cp.MovieURL)
	cp.FlashVars = strings.TrimSpace(cp.FlashVars)
	cp.PageURL = strings.TrimSpace(cp.PageURL)
	cp.BaseURL = strings.TrimSpace(cp.BaseURL)
	if cp.BaseURL == "" {
		ref := cp.PageURL
		if ref == "" {
			ref = cp.MovieURL
		}
		if u, err := url.Parse(ref); err == nil && u.Host != "" {
			u.RawQuery = ""
			u.Fragment = ""
			if idx := strings.LastIndex(u.Path, "/"); idx >= 0 {
				u.Path = u.Path[:idx+1]
			} else {
				u.Path = "/"
			}
			cp.BaseURL = u.String()
		}
	}
	cp.WMode = "Direct"
	bg := strings.TrimPrefix(strings.TrimSpace(cp.BGColor), "#")
	if bg == "" {
		bg = "000000"
	}
	cp.BGColor = bg
	return &cp
}

func parseBrowserFlashMessage(rawMsg string) (*protocol.GameLaunchParams, bool) {
	rawMsg = strings.TrimSpace(rawMsg)
	if rawMsg == "" || !strings.HasPrefix(rawMsg, "{") {
		return nil, false
	}
	var m browserFlashBridgeMsg
	if err := json.Unmarshal([]byte(rawMsg), &m); err != nil {
		return nil, false
	}
	switch m.Type {
	case "flash_launch":
		p := normalizeChannelLaunchParams(&protocol.GameLaunchParams{
			PageURL:   m.PageURL,
			MovieURL:  m.MovieURL,
			FlashVars: m.FlashVars,
			BaseURL:   m.BaseURL,
			WMode:     m.WMode,
			BGColor:   m.BGColor,
		})
		if isValidChannelLaunchParams(p) {
			return p, true
		}
	case "flash_html":
		if strings.TrimSpace(m.PageHTML) == "" || strings.TrimSpace(m.PageURL) == "" {
			return nil, false
		}
		if p, ok := protocol.ExtractFlashLaunchParams(m.PageHTML, m.PageURL); ok {
			p = normalizeChannelLaunchParams(p)
			if isValidChannelLaunchParams(p) {
				return p, true
			}
		}
	}
	return nil, false
}

// isCandidateLaunchPageURL filters HTTP responses worth inspecting for embedded Flash launch HTML.
func isCandidateLaunchPageURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "xui.ptlogin2.qq.com", "ssl.ptlogin2.qq.com", "ptlogin2.qq.com", "minigame.qq.com",
		"ptlogin.4399.com", "ptlogin2.4399.com", "extlogin.4399.com",
		"pic.my4399.com", "a.img4399.com", "my.4399.com",
		"record.4399.com", "apps.4399.com", "gprp.4399api.net":
		return false
	}
	lowPath := strings.ToLower(u.Path)
	if host == "web.4399.com" {
		for _, skip := range []string{"/user/", "/util/", "/games.php", "/index.php", "/hall.php", "/kefu/", "/gift/", "/local/", "/message/", "/vip/"} {
			if strings.HasPrefix(lowPath, skip) {
				return false
			}
		}
	}
	for _, ext := range []string{".js", ".css", ".png", ".jpg", ".jpeg", ".gif", ".ico", ".svg", ".woff", ".woff2", ".ttf", ".mp3", ".swf", ".xml", ".json", ".ashx"} {
		if strings.HasSuffix(lowPath, ext) {
			return false
		}
	}
	if strings.Contains(lowPath, "default.aspx") ||
		strings.Contains(lowPath, "play") ||
		strings.Contains(lowPath, "game") ||
		strings.Contains(lowPath, "login") ||
		strings.Contains(lowPath, "auth") ||
		strings.Contains(lowPath, "start") ||
		strings.Contains(lowPath, "client") ||
		strings.Contains(lowPath, "flash") ||
		strings.Contains(host, "qqopenapp.com") ||
		strings.Contains(host, "4399.com") ||
		strings.Contains(host, "aiykj.com") ||
		strings.Contains(host, "7road.net") ||
		strings.Contains(host, "ddt") {
		return true
	}
	return false
}

// --- Window ShellHooks for embedded channel WebView2 login views ---

func (w *Window) OpenChannelBrowser(req ChannelBrowserRequest) {
	w.runOnUI(func() {
		w.openChannelBrowserOnUI(req)
	})
}

func (w *Window) ReloadChannelBrowser(sessionID, entryURL string) {
	w.runOnUI(func() {
		if w.browserViews == nil {
			return
		}
		bv := w.browserViews[sessionID]
		if bv == nil || bv.destroyed || bv.cr == nil {
			return
		}
		bv.handoffStarted = false
		bv.gameFrameResolving = false
		if entryURL != "" {
			bv.entryURL = entryURL
			bv.cr.Navigate(entryURL)
		} else if bv.entryURL != "" {
			bv.cr.Navigate(bv.entryURL)
		}
	})
}

func (w *Window) CloseChannelBrowser(sessionID string) {
	w.runOnUI(func() {
		w.destroyChannelBrowserOnUI(sessionID, false)
	})
}

func (w *Window) CloseChannelBrowserSync(sessionID string, clearCookies bool) {
	if w.mainHWND == 0 {
		return
	}
	done := make(chan struct{})
	w.runOnUI(func() {
		w.destroyChannelBrowserOnUI(sessionID, clearCookies)
		close(done)
	})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
}

func (w *Window) openChannelBrowserOnUI(req ChannelBrowserRequest) {
	if w.mainHWND == 0 || w.closingMain {
		return
	}
	if w.browserViews == nil {
		w.browserViews = make(map[string]*channelBrowserView)
	}
	if existing, ok := w.browserViews[req.SessionID]; ok && existing != nil && !existing.destroyed {
		w.syncChannelBrowserVisibilityOnUI()
		return
	}

	ensureChannelBrowserClassRegistered()

	// Ensure layout exits launchpad before computing stage bounds.
	w.syncSessionLayoutModeOnUI()
	w.layoutMu.RLock()
	sx, sy, sw, sh := w.stageX, w.stageY, w.stageW, w.stageH
	w.layoutMu.RUnlock()
	if sw < 100 {
		sw = 100
	}
	if sh < 100 {
		sh = 100
	}

	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsName, _ := syscall.UTF16PtrFromString("DDTHubChannelBrowserHost")
	style := uintptr(wsChild | wsClipChildren | wsClipSiblings)
	if req.Active && !w.launchpadMode {
		style |= wsVisible
	}
	hostHWND, _, errCreate := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsName)),
		0,
		style,
		uintptr(sx), uintptr(sy), uintptr(sw), uintptr(sh),
		w.mainHWND,
		0,
		hInst,
		0,
	)
	if hostHWND == 0 {
		log.Printf("[shell] CreateWindowExW(channelBrowser) failed: %v", errCreate)
		go w.mgr.FailBrowserLogin(req.SessionID, "创建渠道登录窗口失败")
		return
	}

	diagPath := ""
	if w.debugUI && req.ProfileDir != "" {
		diagPath = filepath.Join(filepath.Dir(filepath.Dir(req.ProfileDir)), "channel_diag.log")
	}
	bv := &channelBrowserView{
		win:         w,
		sessionID:   req.SessionID,
		accountID:   req.AccountID,
		channel:     req.Channel,
		entryURL:    req.EntryURL,
		profileDir:  req.ProfileDir,
		hostHWND:    hostHWND,
		creating:    true,
		seenCookies: make(map[string]string),
		diagPath:    diagPath,
	}
	appendChannelDiagLog(diagPath, req.SessionID, req.Channel, "OPEN", "entry="+redactDiagURL(req.EntryURL))
	w.browserViews[req.SessionID] = bv

	_ = os.MkdirAll(req.ProfileDir, 0o755)
	cr := edge.NewChromium()
	cr.DataPath = req.ProfileDir
	cr.AcceleratorKeyCallback = nil
	cr.MessageCallback = func(raw string) {
		bv.onJSMessageOnUI(raw)
	}
	cr.WebResourceRequestedCallback = func(request *edge.ICoreWebView2WebResourceRequest, args *edge.ICoreWebView2WebResourceRequestedEventArgs) {
		bv.onWebResourceRequestedOnUI(request, args)
	}

	// NOTE: cr.Embed pumps a nested Win32 message loop until WebView2 environment & controller are ready.
	ok := cr.Embed(hostHWND)
	bv.creating = false

	// Check if session/window was closed while Embed was spinning.
	if !ok || bv.destroyed || w.closingMain || !w.mgr.HasSession(req.SessionID) {
		if ok {
			wv2CloseController(cr.GetController())
		}
		procDestroyWindow.Call(hostHWND)
		bv.hostHWND = 0
		bv.destroyed = true
		delete(w.browserViews, req.SessionID)
		if !ok && !w.closingMain && w.mgr.HasSession(req.SessionID) {
			go w.mgr.FailBrowserLogin(req.SessionID, "初始化渠道 WebView2 登录组件失败，请确认系统 WebView2 Runtime 正常")
		}
		return
	}

	bv.cr = cr
	if settings, err := cr.GetSettings(); err == nil && settings != nil {
		_ = settings.PutAreDefaultContextMenusEnabled(w.debugUI)
		_ = settings.PutAreDevToolsEnabled(w.debugUI)
		_ = settings.PutIsStatusBarEnabled(false)
		_ = settings.PutIsZoomControlEnabled(false)
	}

	// Inject pre-document script covering top frame and all child iframes (Flash spoof, whitelisted prefill, popup block, launch capture).
	initScript := buildChannelInitScriptWithDebug(req.Channel, req.Username, req.Password, w.debugUI)
	req.Password = ""
	cr.Init(initScript)

	// Register lightweight WebResourceRequested filters (documents + SWF files only).
	cr.AddWebResourceRequestedFilter("*", edge.COREWEBVIEW2_WEB_RESOURCE_CONTEXT_DOCUMENT)
	cr.AddWebResourceRequestedFilter("*.swf*", edge.COREWEBVIEW2_WEB_RESOURCE_CONTEXT_ALL)
	cr.AddWebResourceRequestedFilter("*.SWF*", edge.COREWEBVIEW2_WEB_RESOURCE_CONTEXT_ALL)

	// Attach native COM hooks for accelerator keys, popup suppression, committed HTML response inspection, and CookieManager access.
	ctrl := cr.GetController()
	bv.releaseHandlers = append(bv.releaseHandlers, wv2AddAcceleratorKeyPressed(ctrl, func(vk uint) bool {
		if w.frames[bv.sessionID] != nil {
			return w.detachedAcceleratorOnUI(bv.sessionID, vk)
		}
		return w.handleAppAcceleratorKey(vk)
	}))
	bv.wv = wv2GetCoreWebView2(ctrl)
	if bv.wv != 0 {
		bv.releaseHandlers = append(bv.releaseHandlers, wv2AddNewWindowRequested(bv.wv, func(popupURI string) {
			if bv.destroyed {
				return
			}
			low := strings.ToLower(strings.TrimSpace(popupURI))
			if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
				wv2Navigate(bv.wv, popupURI)
			}
		}))
		bv.wv2 = wv2QueryWebView2_2(bv.wv)
		if bv.wv2 != 0 {
			bv.releaseHandlers = append(bv.releaseHandlers, wv2AddWebResourceResponseReceived(bv.wv2, func(uri string, status int, cookieHdr, refererHdr string, respView uintptr) {
				bv.onWebResourceResponseOnUI(uri, status, cookieHdr, refererHdr, respView)
			}))
		}
	}

	w.syncChannelBrowserVisibilityOnUI()
	cr.Navigate(req.EntryURL)
}

func (bv *channelBrowserView) recordHeaders(rawURL, cookieHdr, refererHdr string) {
	if cookieHdr == "" && refererHdr == "" {
		return
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return
	}
	host := strings.ToLower(u.Hostname())
	bv.hdrMu.Lock()
	if cookieHdr != "" {
		bv.seenCookies[host] = cookieHdr
	}
	if refererHdr != "" && isCandidateLaunchPageURL(rawURL) {
		bv.lastReferer = refererHdr
	}
	bv.hdrMu.Unlock()
}

func (bv *channelBrowserView) onJSMessageOnUI(raw string) {
	if bv.destroyed || bv.handoffStarted {
		return
	}
	var peek browserFlashBridgeMsg
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &peek); err == nil {
		if peek.Type == "diag" {
			bv.logJSDiag(peek)
			return
		}
		if peek.Type == "game_frame_url" && bv.channel == protocol.Channel4399Classic {
			bv.triggerGameFrameResolveOnUI(peek.PageURL, peek.MovieURL)
			return
		}
	}
	params, ok := parseBrowserFlashMessage(raw)
	if !ok {
		if peek.Type == "flash_launch" || peek.Type == "flash_html" {
			appendChannelDiagLog(bv.diagPath, bv.sessionID, bv.channel, "JS_MSG_REJECT",
				fmt.Sprintf("type=%s page=%s movie=%s fv_keys=%v html_len=%d",
					peek.Type, redactDiagURL(peek.PageURL), redactDiagURL(peek.MovieURL), extractQueryKeyNames(peek.FlashVars), len(peek.PageHTML)))
		}
		return
	}
	appendChannelDiagLog(bv.diagPath, bv.sessionID, bv.channel, "DOM_CAPTURE", params.RedactedSummary())
	bv.triggerHandoffOnUI(params)
}

// triggerGameFrameResolveOnUI resolves a 4399 togame.php #game_box URL (e.g. http://login.ddts.aiykj.com/4399/Auth?...)
// directly via Go HTTP (immune to Chromium CSP upgrade-insecure-requests / Mixed Content) and hands off to Flash 19.
func (bv *channelBrowserView) triggerGameFrameResolveOnUI(shellPageURL, gameFrameURL string) {
	if bv.destroyed || bv.handoffStarted || bv.gameFrameResolving {
		return
	}
	gameFrameURL = strings.TrimSpace(gameFrameURL)
	if !strings.HasPrefix(strings.ToLower(gameFrameURL), "http://") && !strings.HasPrefix(strings.ToLower(gameFrameURL), "https://") {
		return
	}
	bv.gameFrameResolving = true
	appendChannelDiagLog(bv.diagPath, bv.sessionID, bv.channel, "GAMEBOX_RESOLVE_START",
		fmt.Sprintf("shell=%s target=%s", redactDiagURL(shellPageURL), redactDiagURL(gameFrameURL)))

	targetURLs := []string{
		shellPageURL,
		gameFrameURL,
		bv.entryURL,
		"https://web.4399.com/",
		"http://web.4399.com/",
	}

	var runOnce sync.Once
	runResolve := func(entries []wv2CookieEntry) {
		runOnce.Do(func() {
			bv.hdrMu.Lock()
			fbCopy := make(map[string]string, len(bv.seenCookies))
			for k, v := range bv.seenCookies {
				fbCopy[k] = v
			}
			bv.hdrMu.Unlock()

			seedCookies := buildCookieMapFromEntries(entries, targetURLs, fbCopy)
			diagPath := bv.diagPath
			sid := bv.sessionID
			ch := bv.channel
			win := bv.win

			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				params, mergedCookies, trace, finalURL, err := protocol.ResolveExternalGameLaunch(ctx, gameFrameURL, shellPageURL, seedCookies)
				appendChannelDiagLog(diagPath, sid, ch, "GAMEBOX_TRACE",
					fmt.Sprintf("err=%v final=%s hops=%d trace=%q", err, redactDiagURL(finalURL), len(trace), strings.Join(trace, " | ")))
				if err == nil && params != nil {
					params = normalizeChannelLaunchParams(params)
					if isValidChannelLaunchParams(params) {
						ref := strings.TrimSpace(params.PageURL)
						if ref == "" {
							ref = shellPageURL
						}
						appendChannelDiagLog(diagPath, sid, ch, "GAMEBOX_HANDOFF", params.RedactedSummary())
						win.runOnUI(func() {
							if bv.destroyed || bv.handoffStarted {
								return
							}
							bv.handoffStarted = true
							if bv.pendingTimer != nil {
								bv.pendingTimer.Stop()
								bv.pendingTimer = nil
							}
							win.destroyChannelBrowserOnUI(sid, false)
							go win.mgr.CompleteBrowserLogin(sid, params, mergedCookies, ref)
						})
						return
					}
					appendChannelDiagLog(diagPath, sid, ch, "GAMEBOX_INVALID_PARAMS", params.RedactedSummary())
				}

				// Fallback: if the resolved page requires interactive browser UI (e.g. anti-addiction or role prompt),
				// navigate WebView2 directly at browser level (outside 4399 shell's CSP document context).
				win.runOnUI(func() {
					if bv.destroyed || bv.handoffStarted {
						return
					}
					navTarget := strings.TrimSpace(finalURL)
					if navTarget == "" {
						navTarget = gameFrameURL
					}
					if bv.wv != 0 && (strings.HasPrefix(strings.ToLower(navTarget), "http://") || strings.HasPrefix(strings.ToLower(navTarget), "https://")) {
						appendChannelDiagLog(diagPath, sid, ch, "GAMEBOX_FALLBACK_NAV", "url="+redactDiagURL(navTarget))
						wv2Navigate(bv.wv, navTarget)
					}
				})
			}()
		})
	}

	if bv.wv2 != 0 {
		timer := time.AfterFunc(1500*time.Millisecond, func() {
			runResolve(nil)
		})
		wv2GetAllCookiesAsync(bv.wv2, func(entries []wv2CookieEntry, ok bool) {
			timer.Stop()
			runResolve(entries)
		})
		return
	}
	runResolve(nil)
}

func (bv *channelBrowserView) logJSDiag(m browserFlashBridgeMsg) {
	var parts []string
	parts = append(parts, fmt.Sprintf("top=%t url=%s title=%q has_swf=%t", m.IsTop, redactDiagURL(m.PageURL), m.Title, m.HasSWF))
	if len(m.Iframes) > 0 {
		var fs []string
		for _, f := range m.Iframes {
			fs = append(fs, fmt.Sprintf("{id=%q name=%q src=%s %dx%d}", f.ID, f.Name, redactDiagURL(f.Src), f.W, f.H))
		}
		parts = append(parts, "iframes=["+strings.Join(fs, ", ")+"]")
	}
	if len(m.Objects) > 0 {
		var os []string
		for _, o := range m.Objects {
			os = append(os, fmt.Sprintf("{data=%s movie=%s classid=%q pkeys=%v fv_keys=%v}",
				redactDiagURL(o.Data), redactDiagURL(o.Movie), o.ClassID, o.ParamKeys, extractQueryKeyNames(o.FlashVars)))
		}
		parts = append(parts, "objects=["+strings.Join(os, ", ")+"]")
	}
	if len(m.Embeds) > 0 {
		var es []string
		for _, e := range m.Embeds {
			es = append(es, fmt.Sprintf("{src=%s type=%q fv_keys=%v}",
				redactDiagURL(e.Src), e.Type, extractQueryKeyNames(e.FlashVars)))
		}
		parts = append(parts, "embeds=["+strings.Join(es, ", ")+"]")
	}
	if len(m.SWFHints) > 0 {
		var hs []string
		for _, h := range m.SWFHints {
			hs = append(hs, redactDiagURL(h))
		}
		parts = append(parts, "swf_hints=["+strings.Join(hs, ", ")+"]")
	}
	if len(m.Keywords) > 0 {
		parts = append(parts, fmt.Sprintf("kw=%v", m.Keywords))
	}
	if len(m.Errors) > 0 {
		parts = append(parts, fmt.Sprintf("errs=%v", m.Errors))
	}
	appendChannelDiagLog(bv.diagPath, bv.sessionID, bv.channel, "JS_DIAG", strings.Join(parts, " "))
}

func (bv *channelBrowserView) onWebResourceRequestedOnUI(request *edge.ICoreWebView2WebResourceRequest, args *edge.ICoreWebView2WebResourceRequestedEventArgs) {
	if bv.destroyed || bv.handoffStarted || request == nil {
		return
	}
	uri, err := request.GetUri()
	if err != nil || uri == "" {
		return
	}
	reqPtr := uintptr(unsafe.Pointer(request))
	ck := wv2ReadRequestHeader(reqPtr, "Cookie")
	ref := wv2ReadRequestHeader(reqPtr, "Referer")
	bv.recordHeaders(uri, ck, ref)
	appendChannelDiagLog(bv.diagPath, bv.sessionID, bv.channel, "REQ", fmt.Sprintf("url=%s ref=%s", redactDiagURL(uri), redactDiagURL(ref)))

	lowURI := strings.ToLower(uri)
	if !strings.Contains(lowURI, ".swf") {
		return
	}
	// Intercept Loading.swf requests directly to suppress Chromium's file-download bar and provide a fallback capture path.
	if strings.Contains(lowURI, "loading.swf") {
		if bv.cr != nil && bv.cr.Environment() != nil && args != nil {
			if resp, rErr := bv.cr.Environment().CreateWebResourceResponse(nil, 204, "No Content", ""); rErr == nil && resp != nil {
				_ = args.PutResponse(resp)
			}
		}
		cand := normalizeChannelLaunchParams(&protocol.GameLaunchParams{
			PageURL:  ref,
			MovieURL: uri,
			WMode:    "Direct",
			BGColor:  "000000",
		})
		if cand.PageURL == "" {
			cand.PageURL = uri
		}
		if isValidChannelLaunchParams(cand) {
			// Give DOM/HTML capture ~120ms to supply complete FlashVars if present alongside MovieURL; otherwise hand off directly.
			if bv.pendingSWF == nil {
				bv.pendingSWF = cand
				bv.pendingTimer = time.AfterFunc(120*time.Millisecond, func() {
					bv.win.runOnUI(func() {
						if bv.destroyed || bv.handoffStarted || bv.pendingSWF == nil {
							return
						}
						log.Printf("[shell] channel browser WebResourceRequested captured SWF for session=%s: %s", bv.sessionID, bv.pendingSWF.RedactedSummary())
						bv.triggerHandoffOnUI(bv.pendingSWF)
					})
				})
			}
		}
	}
}

func (bv *channelBrowserView) onWebResourceResponseOnUI(uri string, status int, cookieHdr, refererHdr string, respView uintptr) {
	if bv.destroyed || bv.handoffStarted {
		return
	}
	bv.recordHeaders(uri, cookieHdr, refererHdr)
	cand := isCandidateLaunchPageURL(uri)
	if u, err := url.Parse(strings.TrimSpace(uri)); err == nil {
		lp := strings.ToLower(u.Path)
		isStatic := false
		for _, ext := range []string{".js", ".css", ".png", ".jpg", ".jpeg", ".gif", ".ico", ".svg", ".woff", ".woff2", ".ttf", ".mp3", ".webp"} {
			if strings.HasSuffix(lp, ext) {
				isStatic = true
				break
			}
		}
		if !isStatic {
			appendChannelDiagLog(bv.diagPath, bv.sessionID, bv.channel, "RESP", fmt.Sprintf("status=%d cand=%t url=%s", status, cand, redactDiagURL(uri)))
		}
	}
	if status != 200 || !cand {
		return
	}
	wv2ReadResponseContentAsync(respView, 512*1024, func(body []byte) {
		if len(body) == 0 {
			return
		}
		htmlStr := string(body)
		lowHTML := strings.ToLower(htmlStr)
		hasSWF := strings.Contains(lowHTML, ".swf")
		hasACFL := strings.Contains(lowHTML, "ac_fl_runcontent")
		hasSWFObj := strings.Contains(lowHTML, "swfobject")
		hasIframe := strings.Contains(lowHTML, "<iframe")
		appendChannelDiagLog(bv.diagPath, bv.sessionID, bv.channel, "RESP_HTML",
			fmt.Sprintf("url=%s bytes=%d swf=%t acfl=%t swfobj=%t iframe=%t", redactDiagURL(uri), len(body), hasSWF, hasACFL, hasSWFObj, hasIframe))
		// Fast path for 4399 togame.php shell HTML: extract #game_box Auth URL immediately before WebView2
		// evaluates CSP upgrade-insecure-requests on the HTTP game iframe.
		if bv.channel == protocol.Channel4399Classic && hasIframe && !hasSWF {
			if u, uErr := url.Parse(strings.TrimSpace(uri)); uErr == nil &&
				strings.EqualFold(u.Hostname(), "web.4399.com") &&
				strings.HasPrefix(strings.ToLower(u.Path), "/stat/togame.php") {
				if gameBoxURL := protocol.Extract4399GameBoxURL(htmlStr, uri); gameBoxURL != "" {
					bv.win.runOnUI(func() {
						bv.triggerGameFrameResolveOnUI(uri, gameBoxURL)
					})
					return
				}
			}
		}
		if !hasSWF && !hasACFL && !hasSWFObj {
			return
		}
		params, ok := protocol.ExtractFlashLaunchParams(htmlStr, uri)
		if !ok {
			appendChannelDiagLog(bv.diagPath, bv.sessionID, bv.channel, "RESP_EXTRACT_MISS", "url="+redactDiagURL(uri))
			return
		}
		params = normalizeChannelLaunchParams(params)
		if !isValidChannelLaunchParams(params) {
			appendChannelDiagLog(bv.diagPath, bv.sessionID, bv.channel, "RESP_INVALID", params.RedactedSummary())
			return
		}
		bv.win.runOnUI(func() {
			if bv.destroyed || bv.handoffStarted {
				return
			}
			appendChannelDiagLog(bv.diagPath, bv.sessionID, bv.channel, "HTML_CAPTURE", params.RedactedSummary())
			bv.triggerHandoffOnUI(params)
		})
	})
}

func (bv *channelBrowserView) triggerHandoffOnUI(params *protocol.GameLaunchParams) {
	if bv.destroyed || bv.handoffStarted || params == nil {
		return
	}
	bv.handoffStarted = true
	if bv.pendingTimer != nil {
		bv.pendingTimer.Stop()
		bv.pendingTimer = nil
	}

	targetURLs := []string{
		params.PageURL,
		params.BaseURL,
		params.MovieURL,
		protocol.ExtractBridgeConfigURL(params),
	}
	if bv.channel == protocol.Channel4399Classic {
		if bv.entryURL != "" {
			targetURLs = append(targetURLs, bv.entryURL)
		}
		targetURLs = append(targetURLs, "https://web.4399.com/", "http://web.4399.com/")
	} else if bv.channel == protocol.Channel7RoadClassic {
		if bv.entryURL != "" {
			targetURLs = append(targetURLs, bv.entryURL)
		}
		targetURLs = append(targetURLs, "https://www.wan.com/", "http://www.wan.com/", "https://ddt.wan.com/", "http://ddt.wan.com/")
	}

	var finishOnce sync.Once
	finish := func(entries []wv2CookieEntry) {
		finishOnce.Do(func() {
			bv.hdrMu.Lock()
			fbCopy := make(map[string]string, len(bv.seenCookies))
			for k, v := range bv.seenCookies {
				fbCopy[k] = v
			}
			ref := strings.TrimSpace(params.PageURL)
			if ref == "" {
				ref = bv.lastReferer
			}
			bv.hdrMu.Unlock()

			cookieMap := buildCookieMapFromEntries(entries, targetURLs, fbCopy)
			sid := bv.sessionID
			win := bv.win

			// Immediately hide and tear down the embedded WebView2 before launching Flash 19 on the exact same right stage.
			win.runOnUI(func() {
				win.destroyChannelBrowserOnUI(sid, false)
			})
			go win.mgr.CompleteBrowserLogin(sid, params, cookieMap, ref)
		})
	}

	if bv.wv2 != 0 {
		// Safety timeout ensures handoff never stalls if CookieManager callback is delayed.
		timer := time.AfterFunc(1500*time.Millisecond, func() {
			finish(nil)
		})
		wv2GetAllCookiesAsync(bv.wv2, func(entries []wv2CookieEntry, ok bool) {
			timer.Stop()
			finish(entries)
		})
		return
	}
	finish(nil)
}

func (w *Window) destroyChannelBrowserOnUI(sessionID string, clearCookies bool) {
	if w.browserViews == nil {
		return
	}
	bv, ok := w.browserViews[sessionID]
	if !ok || bv == nil {
		return
	}
	delete(w.browserViews, sessionID)
	if bv.destroyed {
		return
	}
	bv.destroyed = true
	if bv.pendingTimer != nil {
		bv.pendingTimer.Stop()
		bv.pendingTimer = nil
	}
	if clearCookies && bv.wv2 != 0 {
		wv2DeleteAllCookies(bv.wv2)
	}
	if bv.cr != nil {
		_ = bv.cr.Hide()
		wv2CloseController(bv.cr.GetController())
		bv.cr = nil
	}
	if bv.wv2 != 0 {
		comRelease(bv.wv2)
		bv.wv2 = 0
	}
	if bv.wv != 0 {
		comRelease(bv.wv)
		bv.wv = 0
	}
	for _, rel := range bv.releaseHandlers {
		if rel != nil {
			rel()
		}
	}
	bv.releaseHandlers = nil
	if bv.hostHWND != 0 {
		procShowWindow.Call(bv.hostHWND, swHide)
		procDestroyWindow.Call(bv.hostHWND)
		bv.hostHWND = 0
	}
	if w.activeBrowserSessionID == sessionID {
		w.activeBrowserSessionID = ""
	}
	if w.mainHWND != 0 && !w.closingMain && !w.launchpadMode {
		w.layoutMu.RLock()
		sx, sy, sw, sh := w.stageX, w.stageY, w.stageW, w.stageH
		w.layoutMu.RUnlock()
		stageRC := rect{Left: int32(sx), Top: int32(sy), Right: int32(sx + sw), Bottom: int32(sy + sh)}
		procInvalidateRect.Call(w.mainHWND, uintptr(unsafe.Pointer(&stageRC)), 0)
	}
}

func (w *Window) closeAllChannelBrowsersOnUI() {
	if len(w.browserViews) == 0 {
		return
	}
	ids := make([]string, 0, len(w.browserViews))
	for id := range w.browserViews {
		ids = append(ids, id)
	}
	for _, id := range ids {
		w.destroyChannelBrowserOnUI(id, false)
	}
}

// syncChannelBrowserVisibilityOnUI shows ONLY the active session's embedded WebView2 when that session
// is in browser_login stage, and hides all other channel browser views cleanly.
func (w *Window) syncChannelBrowserVisibilityOnUI() {
	if w.mainHWND == 0 || w.mgr == nil || len(w.browserViews) == 0 {
		w.activeBrowserSessionID = ""
		return
	}
	activeID := w.mgr.DockedSessionID()
	activeView, _ := w.mgr.sessionViewByID(activeID)
	activeStage := activeView.Stage
	if w.launchpadMode || activeStage != "browser_login" {
		activeID = ""
	}
	w.activeBrowserSessionID = activeID

	w.layoutMu.RLock()
	sx, sy, sw, sh := w.stageX, w.stageY, w.stageW, w.stageH
	w.layoutMu.RUnlock()

	for sid, bv := range w.browserViews {
		if bv == nil || bv.destroyed || bv.hostHWND == 0 {
			continue
		}
		if game := w.frames[sid]; game != nil && !game.retired {
			w.layoutDetachedBrowser(game, bv)
			continue
		}
		if parent, _, _ := procBrowserParent.Call(bv.hostHWND); parent != w.mainHWND {
			procBrowserSetParent.Call(bv.hostHWND, w.mainHWND)
		}
		if sid == activeID {
			if sw > 0 && sh > 0 {
				procSetWindowPos.Call(
					bv.hostHWND, 0,
					uintptr(sx), uintptr(sy), uintptr(sw), uintptr(sh),
					swpNoZOrder|swpNoActivate|swpShowWindowShell,
				)
			} else {
				procShowWindow.Call(bv.hostHWND, swShow)
			}
			if bv.cr != nil {
				_ = bv.cr.Show()
				bv.cr.Resize()
			}
		} else {
			if bv.cr != nil {
				_ = bv.cr.Hide()
			}
			procShowWindow.Call(bv.hostHWND, swHide)
		}
	}
}

func (w *Window) layoutChannelBrowserOnUI() {
	if len(w.browserViews) == 0 {
		return
	}
	if w.launchpadMode || w.activeBrowserSessionID == "" {
		w.syncChannelBrowserVisibilityOnUI()
		return
	}
	bv := w.browserViews[w.activeBrowserSessionID]
	if bv == nil || bv.destroyed || bv.hostHWND == 0 {
		return
	}
	w.layoutMu.RLock()
	sx, sy, sw, sh := w.stageX, w.stageY, w.stageW, w.stageH
	w.layoutMu.RUnlock()
	if sw <= 0 || sh <= 0 {
		return
	}
	procSetWindowPos.Call(
		bv.hostHWND, 0,
		uintptr(sx), uintptr(sy), uintptr(sw), uintptr(sh),
		swpNoZOrder|swpNoActivate|swpShowWindowShell,
	)
	if bv.cr != nil {
		bv.cr.Resize()
	}
}

func (w *Window) notifyChannelBrowserMovedOnUI() {
	if w.activeBrowserSessionID == "" || w.browserViews == nil {
		return
	}
	if bv := w.browserViews[w.activeBrowserSessionID]; bv != nil && !bv.destroyed && bv.cr != nil {
		_ = bv.cr.NotifyParentWindowPositionChanged()
	}
}
