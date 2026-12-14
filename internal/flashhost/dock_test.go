//go:build windows

package flashhost

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

const (
	gwOwnerTest = 4
)

var (
	procIsWindowVisibleTest = modUser32.NewProc("IsWindowVisible")
	procPeekMessageWTest    = modUser32.NewProc("PeekMessageW")
	procSetActiveWindowTest = modUser32.NewProc("SetActiveWindow")
)

func TestDirectNativeOwnerAndLiveQualityHotSwitch(t *testing.T) {
	ocx := filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx")
	if _, err := os.Stat(ocx); err != nil {
		t.Skipf("OCX not present at %s: %v", ocx, err)
	}

	mainReady := make(chan uintptr, 1)
	mainStop := make(chan struct{})
	mainDone := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(mainDone)

		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("STATIC")
		hwnd, _, _ := procCreateWindowExW.Call(
			0, uintptr(unsafe.Pointer(clsName)), 0,
			uintptr(wsOverlappedWindow|wsVisible),
			80, 80, 1400, 860,
			0, 0, hInst, 0,
		)
		mainReady <- hwnd
		if hwnd == 0 {
			return
		}
		var m msgStruct
		for {
			select {
			case <-mainStop:
				procDestroyWindow.Call(hwnd)
				return
			default:
			}
			if r, _, _ := procPeekMessageWTest.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); r != 0 {
				procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
			} else {
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()

	mainHWND := <-mainReady
	if mainHWND == 0 {
		t.Fatalf("failed to create dummy mainHWND")
	}
	defer func() {
		close(mainStop)
		<-mainDone
	}()

	// Build minimal valid SWF10 with FileAttributes(ActionScript3=1) to verify AVM2 (AS3) behavior (like DDTank).
	as3SWF := []byte{
		'F', 'W', 'S', 10, // SWF10 uncompressed
		31, 0, 0, 0, // FileLength = 31 bytes
		0x30, 0x0A, 0x00, 0xA0, 0x00, 0x01, // Rect (0..20, 0..20)
		0x00, 0x18, // 24 fps
		0x01, 0x00, // 1 frame
		// Tag 69 (FileAttributes), len 4: (69<<6)|4 = 0x1144 -> 0x44, 0x11; flags = 0x08 (ActionScript3)
		0x44, 0x11, 0x08, 0x00, 0x00, 0x00,
		// Tag 9 (SetBackgroundColor), len 3: (9<<6)|3 = 0x0243 -> 0x43, 0x02
		0x43, 0x02, 0x00, 0x00, 0x00,
		// Tag 1 (ShowFrame), len 0: 0x40, 0x00 -> wait add End tag (0x00, 0x00) => update FileLength below!
	}
	as3SWF = append(as3SWF, 0x40, 0x00, 0x00, 0x00)
	as3SWF[4] = byte(len(as3SWF))
	swfPath := filepath.Join(t.TempDir(), "q_probe_as3.swf")
	if err := os.WriteFile(swfPath, as3SWF, 0o600); err != nil {
		t.Fatalf("write swf: %v", err)
	}

	if !SetHighResTimer(true) {
		t.Fatalf("SetHighResTimer(true) failed")
	}
	defer SetHighResTimer(false)

	host, err := Start(Config{
		OCXPath:         ocx,
		Title:           "DDT Hub DirectNative Test",
		Movie:           swfPath,
		WMode:           "Direct",
		Scale:           "ShowAll",
		Quality:         "Best",
		BGColor:         "22C55E",
		BorderlessPopup: true,
		StartHidden:     true,
		OwnerHWND:       mainHWND,
		Width:           1000,
		Height:          600,
	})
	if err != nil {
		t.Fatalf("flashhost.Start: %v", err)
	}
	defer host.Close()

	if wm, err := host.GetWMode(); err != nil || wm != "Direct" {
		t.Fatalf("expected BorderlessPopup WMode=Direct, got %q (err=%v)", wm, err)
	}

	// 1. Starts hidden
	if vis, _, _ := procIsWindowVisibleTest.Call(host.HWND()); vis != 0 {
		t.Fatalf("expected host to start hidden when StartHidden=true")
	}

	// 2. Present DirectNative Owned popup at 1250x750
	host.ApplyDirectNativeRect(mainHWND, 200, 120, 1250, 750, false)
	if vis, _, _ := procIsWindowVisibleTest.Call(host.HWND()); vis == 0 {
		t.Fatalf("expected host visible after ApplyDirectNativeRect")
	}
	owner, _, _ := procGetWindow.Call(host.HWND(), gwOwnerTest)
	if owner != mainHWND {
		t.Fatalf("expected DirectNative GW_OWNER=0x%X, got 0x%X", mainHWND, owner)
	}
	if isBehindInZOrder(host.HWND(), mainHWND) {
		t.Fatalf("DirectNative Owned window must sit ABOVE mainHWND")
	}

	// 3. Verify live bidirectional hot-switching across all 4 tiers (including Best -> High) without reload!
	time.Sleep(100 * time.Millisecond)
	if got, err := host.GetQuality2(); err != nil || got != "Best" {
		t.Fatalf("expected initial Quality2=Best, got %q (err=%v)", got, err)
	}
	for _, want := range []string{"High", "Medium", "Low", "Best", "High", "Best"} {
		if err := host.SetQuality2(want); err != nil {
			t.Fatalf("SetQuality2(%s): %v", want, err)
		}
		got, err := host.GetQuality2()
		if err != nil {
			t.Fatalf("GetQuality2 after %s: %v", want, err)
		}
		if got != want {
			t.Fatalf("expected live Quality2=%q, got %q", want, got)
		}
	}

	// 4. HideOwned (background account / minimized shell)
	host.HideOwned()
	if vis, _, _ := procIsWindowVisibleTest.Call(host.HWND()); vis != 0 {
		t.Fatalf("expected host hidden after HideOwned")
	}
	owner, _, _ = procGetWindow.Call(host.HWND(), gwOwnerTest)
	if owner != 0 {
		t.Fatalf("expected GW_OWNER=0 after HideOwned, got 0x%X", owner)
	}

	// 5. Re-show with activateFocus=false after mainHWND moved above the hidden host
	//    (simulates restore-from-minimize or re-attaching owner without focus steal).
	procSetWindowPos.Call(host.HWND(), hwndBottom, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
	if !isBehindInZOrder(host.HWND(), mainHWND) {
		t.Fatalf("precondition failed: expected hidden host to start behind mainHWND")
	}
	host.ApplyDirectNativeRect(mainHWND, 200, 120, 1250, 750, false)
	if vis, _, _ := procIsWindowVisibleTest.Call(host.HWND()); vis == 0 {
		t.Fatalf("expected host visible after restore ApplyDirectNativeRect")
	}
	if isBehindInZOrder(host.HWND(), mainHWND) {
		t.Fatalf("DirectNative window stayed BEHIND mainHWND after restore without focus!")
	}
	if host.NeedsDirectNativeRepair(mainHWND) {
		t.Fatalf("expected NeedsDirectNativeRepair=false when cleanly above mainHWND")
	}

	// 6. Verify NeedsDirectNativeRepair detects Z-order inversion and repairs without focus stealing.
	host.runOnUI(func() {
		procSetWindowPos.Call(host.HWND(), mainHWND, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpNoOwnerZOrder)
	})
	if !isBehindInZOrder(host.HWND(), mainHWND) {
		t.Fatalf("precondition failed: expected host forced behind mainHWND")
	}
	if !host.NeedsDirectNativeRepair(mainHWND) {
		t.Fatalf("expected NeedsDirectNativeRepair=true when host slipped behind mainHWND")
	}
	host.ApplyDirectNativeRect(mainHWND, 200, 120, 1250, 750, false)
	if isBehindInZOrder(host.HWND(), mainHWND) {
		t.Fatalf("expected ApplyDirectNativeRect to repair host back above mainHWND")
	}

	t.Logf("DirectNative Owner + Z-order self-healing + Live 4-tier Quality2 hot-switch verified")
}

func TestInsertAfterAboveOwnerPreservesExternalAndSettingsLayers(t *testing.T) {
	type winSet struct {
		mainHWND     uintptr
		otherHWND    uintptr
		settingsHWND uintptr
		workerHWND   uintptr
		stop         chan struct{}
		done         chan struct{}
	}
	ws := &winSet{stop: make(chan struct{}), done: make(chan struct{})}
	ready := make(chan struct{})

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(ws.done)

		hInst, _, _ := procGetModuleHandleW.Call(0)
		cls, _ := syscall.UTF16PtrFromString("STATIC")

		ws.mainHWND, _, _ = procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), 0,
			uintptr(wsOverlappedWindow|wsVisible), 80, 80, 900, 600, 0, 0, hInst, 0)
		ws.otherHWND, _, _ = procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), 0,
			uintptr(wsOverlappedWindow|wsVisible), 100, 100, 800, 500, 0, 0, hInst, 0)
		ws.settingsHWND, _, _ = procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), 0,
			uintptr(wsOverlappedWindow|wsVisible), 140, 140, 500, 350, ws.mainHWND, 0, hInst, 0)
		ws.workerHWND, _, _ = procCreateWindowExW.Call(uintptr(wsExToolWindow|wsExNoActivate),
			uintptr(unsafe.Pointer(cls)), 0, uintptr(wsPopup), 0, 0, 800, 480, 0, 0, hInst, 0)

		close(ready)
		var m msgStruct
		for {
			select {
			case <-ws.stop:
				for _, hw := range []uintptr{ws.workerHWND, ws.settingsHWND, ws.otherHWND, ws.mainHWND} {
					if hw != 0 {
						procDestroyWindow.Call(hw)
					}
				}
				return
			default:
			}
			if r, _, _ := procPeekMessageWTest.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); r != 0 {
				procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
			} else {
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()

	<-ready
	defer func() {
		close(ws.stop)
		<-ws.done
	}()
	if ws.mainHWND == 0 || ws.otherHWND == 0 || ws.settingsHWND == 0 || ws.workerHWND == 0 {
		t.Fatalf("failed to create test windows")
	}

	// Arrange stack: otherHWND -> settingsHWND -> mainHWND -> workerHWND (worker hidden at bottom)
	procSetWindowPos.Call(ws.otherHWND, hwndTop, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
	procSetWindowPos.Call(ws.settingsHWND, ws.otherHWND, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpNoOwnerZOrder)
	procSetWindowPos.Call(ws.mainHWND, ws.settingsHWND, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpNoOwnerZOrder)
	procSetWindowPos.Call(ws.workerHWND, hwndBottom, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)

	procSetWindowLongPtrW.Call(ws.workerHWND, gwlpHwndParent, ws.mainHWND)
	ins := insertAfterAboveOwner(ws.workerHWND, ws.mainHWND)
	procSetWindowPos.Call(ws.workerHWND, ins, 120, 120, 800, 480, swpShowWindow|swpNoActivate|swpNoOwnerZOrder|swpFrameChanged)

	if isBehindInZOrder(ws.workerHWND, ws.mainHWND) {
		t.Fatalf("workerHWND must sit ABOVE mainHWND")
	}
	if !isBehindInZOrder(ws.workerHWND, ws.settingsHWND) {
		t.Fatalf("workerHWND must stay BEHIND open settingsHWND")
	}
	if !isBehindInZOrder(ws.workerHWND, ws.otherHWND) {
		t.Fatalf("workerHWND must stay BEHIND external otherHWND")
	}
}

func TestInsertAfterAboveOwnerPlacesIncomingWorkerAboveOutgoingSibling(t *testing.T) {
	type winSet struct {
		mainHWND     uintptr
		otherHWND    uintptr
		settingsHWND uintptr
		outgoingHW   uintptr
		incomingHW   uintptr
		stop         chan struct{}
		done         chan struct{}
	}
	ws := &winSet{stop: make(chan struct{}), done: make(chan struct{})}
	ready := make(chan struct{})

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(ws.done)

		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsStatic, _ := syscall.UTF16PtrFromString("STATIC")
		clsFlash, _ := syscall.UTF16PtrFromString(flashHostWindowClass)
		procUnregisterClassW := modUser32.NewProc("UnregisterClassW")
		testDefCB := syscall.NewCallback(func(hw, msg, wp, lp uintptr) uintptr {
			r, _, _ := procDefWindowProcW.Call(hw, msg, wp, lp)
			return r
		})
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   testDefCB,
			HInstance:     hInst,
			LpszClassName: clsFlash,
		}
		regAtom, _, _ := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

		ws.mainHWND, _, _ = procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(clsStatic)), 0,
			uintptr(wsOverlappedWindow|wsVisible), 80, 80, 900, 600, 0, 0, hInst, 0)
		ws.otherHWND, _, _ = procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(clsStatic)), 0,
			uintptr(wsOverlappedWindow|wsVisible), 100, 100, 800, 500, 0, 0, hInst, 0)
		ws.settingsHWND, _, _ = procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(clsStatic)), 0,
			uintptr(wsOverlappedWindow|wsVisible), 140, 140, 500, 350, ws.mainHWND, 0, hInst, 0)
		ws.outgoingHW, _, _ = procCreateWindowExW.Call(uintptr(wsExToolWindow|wsExNoActivate),
			uintptr(unsafe.Pointer(clsFlash)), 0, uintptr(wsPopup|wsVisible), 120, 120, 800, 480, ws.mainHWND, 0, hInst, 0)
		ws.incomingHW, _, _ = procCreateWindowExW.Call(uintptr(wsExToolWindow|wsExNoActivate),
			uintptr(unsafe.Pointer(clsFlash)), 0, uintptr(wsPopup), 120, 120, 800, 480, 0, 0, hInst, 0)

		close(ready)
		var m msgStruct
		for {
			select {
			case <-ws.stop:
				for _, hw := range []uintptr{ws.incomingHW, ws.outgoingHW, ws.settingsHWND, ws.otherHWND, ws.mainHWND} {
					if hw != 0 {
						procDestroyWindow.Call(hw)
					}
				}
				if regAtom != 0 {
					procUnregisterClassW.Call(uintptr(unsafe.Pointer(clsFlash)), hInst)
				} else {
					// A prior OCX test registered the real host class. Its WM_DESTROY
					// posts WM_QUIT; drain it before Go reuses this thread.
					procPeekMessageWTest.Call(uintptr(unsafe.Pointer(&m)), 0, wmQuitFH, wmQuitFH, 1)
				}
				return
			default:
			}
			if r, _, _ := procPeekMessageWTest.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); r != 0 {
				procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
			} else {
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()

	<-ready
	defer func() {
		close(ws.stop)
		<-ws.done
	}()
	if ws.mainHWND == 0 || ws.otherHWND == 0 || ws.settingsHWND == 0 || ws.outgoingHW == 0 || ws.incomingHW == 0 {
		t.Fatalf("failed to create seamless handoff Z-order test windows")
	}

	// Arrange stack: otherHWND -> settingsHWND -> outgoingHW -> mainHWND -> incomingHW(hidden)
	procSetWindowPos.Call(ws.otherHWND, hwndTop, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
	procSetWindowPos.Call(ws.settingsHWND, ws.otherHWND, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpNoOwnerZOrder)
	procSetWindowPos.Call(ws.outgoingHW, ws.settingsHWND, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpNoOwnerZOrder)
	procSetWindowPos.Call(ws.mainHWND, ws.outgoingHW, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpNoOwnerZOrder)
	procSetWindowPos.Call(ws.incomingHW, hwndBottom, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)

	procSetWindowLongPtrW.Call(ws.incomingHW, gwlpHwndParent, ws.mainHWND)
	ins := insertAfterAboveOwner(ws.incomingHW, ws.mainHWND)
	procSetWindowPos.Call(ws.incomingHW, ins, 120, 120, 800, 480, swpShowWindow|swpNoActivate|swpNoOwnerZOrder|swpFrameChanged)

	if isBehindInZOrder(ws.incomingHW, ws.outgoingHW) {
		t.Fatalf("incomingHW must sit ABOVE outgoingHW during seamless tab handoff")
	}
	if isBehindInZOrder(ws.incomingHW, ws.mainHWND) {
		t.Fatalf("incomingHW must sit ABOVE mainHWND")
	}
	if !isBehindInZOrder(ws.incomingHW, ws.settingsHWND) {
		t.Fatalf("incomingHW must stay BEHIND open settingsHWND")
	}
	if !isBehindInZOrder(ws.incomingHW, ws.otherHWND) {
		t.Fatalf("incomingHW must stay BEHIND external otherHWND")
	}
}

// buildSilentKeyProbeSWF generates a minimal silent 1000x600 SWF8 movie that registers
// Key.addListener({ onKeyDown: function() { getURL("FSCommand:keydown", "" + Key.getCode()); } })
// so tests can prove Flash 19 ActiveX delivers keyboard input immediately upon focus activation
// without any prior mouse click.
func buildSilentKeyProbeSWF() []byte {
	makeTag := func(code uint16, payload []byte) []byte {
		var buf bytes.Buffer
		if len(payload) < 0x3F {
			_ = binary.Write(&buf, binary.LittleEndian, (code<<6)|uint16(len(payload)))
		} else {
			_ = binary.Write(&buf, binary.LittleEndian, (code<<6)|0x3F)
			_ = binary.Write(&buf, binary.LittleEndian, uint32(len(payload)))
		}
		buf.Write(payload)
		return buf.Bytes()
	}
	pushStr := func(s string) []byte {
		var buf bytes.Buffer
		buf.WriteByte(0x96)
		_ = binary.Write(&buf, binary.LittleEndian, uint16(len(s)+2))
		buf.WriteByte(0x00)
		buf.WriteString(s)
		buf.WriteByte(0x00)
		return buf.Bytes()
	}
	pushInt := func(v int32) []byte {
		var buf bytes.Buffer
		buf.WriteByte(0x96)
		_ = binary.Write(&buf, binary.LittleEndian, uint16(5))
		buf.WriteByte(0x07)
		_ = binary.Write(&buf, binary.LittleEndian, v)
		return buf.Bytes()
	}
	defineFn := func(body []byte) []byte {
		body = append(body, 0x00)
		var hdr bytes.Buffer
		hdr.WriteByte(0x00) // anonymous function
		_ = binary.Write(&hdr, binary.LittleEndian, uint16(0))
		_ = binary.Write(&hdr, binary.LittleEndian, uint16(len(body)))
		var out bytes.Buffer
		out.WriteByte(0x9B) // ActionDefineFunction
		_ = binary.Write(&out, binary.LittleEndian, uint16(hdr.Len()))
		out.Write(hdr.Bytes())
		out.Write(body)
		return out.Bytes()
	}

	// onKeyDown body: getURL("FSCommand:keydown", "" + Key.getCode());
	var fnBody bytes.Buffer
	fnBody.Write(pushStr("FSCommand:keydown"))
	fnBody.Write(pushStr(""))
	fnBody.Write(pushInt(0))
	fnBody.Write(pushStr("Key"))
	fnBody.WriteByte(0x1C) // GetVariable
	fnBody.Write(pushStr("getCode"))
	fnBody.WriteByte(0x52) // CallMethod
	fnBody.WriteByte(0x47) // Add2 ("" + code)
	fnBody.Write([]byte{0x9A, 0x01, 0x00, 0x00}) // GetURL2

	// Top-level action: Key.addListener({ onKeyDown: fn });
	var act bytes.Buffer
	act.Write(pushStr("onKeyDown"))
	act.Write(defineFn(fnBody.Bytes()))
	act.Write(pushInt(1))
	act.WriteByte(0x43) // InitObject
	act.Write(pushInt(1))
	act.Write(pushStr("Key"))
	act.WriteByte(0x1C) // GetVariable
	act.Write(pushStr("addListener"))
	act.WriteByte(0x52) // CallMethod
	act.WriteByte(0x17) // Pop
	act.WriteByte(0x00) // End action

	// Rect (0..20000 twips, 0..12000 twips = 1000x600)
	rectBytes := []byte{0x80, 0x00, 0x27, 0x10, 0x00, 0x00, 0xBB, 0x80, 0x00}
	var body bytes.Buffer
	body.Write(rectBytes)
	body.Write([]byte{0x00, 0x19}) // 25 fps
	body.Write([]byte{0x01, 0x00}) // 1 frame
	body.Write(makeTag(9, []byte{0x10, 0x20, 0x30}))
	body.Write(makeTag(12, act.Bytes()))
	body.Write(makeTag(1, nil))
	body.Write([]byte{0x00, 0x00})

	var swf bytes.Buffer
	swf.Write([]byte{'F', 'W', 'S', 8})
	_ = binary.Write(&swf, binary.LittleEndian, uint32(8+body.Len()))
	swf.Write(body.Bytes())
	return swf.Bytes()
}

func TestExclusiveSingleActiveFocusSwitchAndMouselessKeyInput(t *testing.T) {
	ocx := filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx")
	if _, err := os.Stat(ocx); err != nil {
		t.Skipf("OCX not present at %s: %v", ocx, err)
	}

	type shellRig struct {
		mainHWND uintptr
		sideHWND uintptr
		runCh    chan func()
		stop     chan struct{}
		done     chan struct{}
	}
	rig := &shellRig{
		runCh: make(chan func(), 8),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	ready := make(chan struct{})

	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(rig.done)

		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("STATIC")
		rig.mainHWND, _, _ = procCreateWindowExW.Call(
			0, uintptr(unsafe.Pointer(clsName)), 0,
			uintptr(wsOverlappedWindow|wsVisible|wsClipChildren),
			90, 90, 1280, 760,
			0, 0, hInst, 0,
		)
		if rig.mainHWND != 0 {
			rig.sideHWND, _, _ = procCreateWindowExW.Call(
				0, uintptr(unsafe.Pointer(clsName)), 0,
				uintptr(wsChild|wsVisible),
				0, 0, 240, 720,
				rig.mainHWND, 0, hInst, 0,
			)
			procSetForegroundWindowFH.Call(rig.mainHWND)
			procSetFocusFH.Call(rig.sideHWND)
		}
		close(ready)
		if rig.mainHWND == 0 {
			return
		}

		var m msgStruct
		for {
			select {
			case <-rig.stop:
				procDestroyWindow.Call(rig.mainHWND)
				return
			case fn := <-rig.runCh:
				fn()
			default:
			}
			if r, _, _ := procPeekMessageWTest.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1); r != 0 {
				procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
			} else {
				time.Sleep(4 * time.Millisecond)
			}
		}
	}()

	<-ready
	if rig.mainHWND == 0 || rig.sideHWND == 0 {
		t.Fatalf("failed to create test shell mainHWND/sideHWND")
	}
	defer func() {
		close(rig.stop)
		<-rig.done
	}()

	runOnMain := func(fn func()) {
		done := make(chan struct{})
		rig.runCh <- func() {
			fn()
			close(done)
		}
		<-done
	}

	swfPath := filepath.Join(t.TempDir(), "key_probe.swf")
	if err := os.WriteFile(swfPath, buildSilentKeyProbeSWF(), 0o600); err != nil {
		t.Fatalf("write key probe swf: %v", err)
	}

	var mu sync.Mutex
	keys1 := make([]string, 0, 4)
	keys2 := make([]string, 0, 4)

	host1, err := Start(Config{
		OCXPath:         ocx,
		Title:           "Worker 1",
		Movie:           swfPath,
		WMode:           "Direct",
		Scale:           "ShowAll",
		Quality:         "Best",
		BorderlessPopup: true,
		StartHidden:     true,
		OwnerHWND:       rig.mainHWND,
		InitialMuted:    true,
		Width:           1000,
		Height:          600,
		OnEvent: func(_ *Host, ev Event) {
			if ev.Type == EventFSCommand && ev.Arg1 == "keydown" {
				mu.Lock()
				keys1 = append(keys1, ev.Arg2)
				mu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatalf("Start host1: %v", err)
	}
	defer host1.Close()

	host2, err := Start(Config{
		OCXPath:         ocx,
		Title:           "Worker 2",
		Movie:           swfPath,
		WMode:           "Direct",
		Scale:           "ShowAll",
		Quality:         "Best",
		BorderlessPopup: true,
		StartHidden:     true,
		OwnerHWND:       rig.mainHWND,
		InitialMuted:    true,
		Width:           1000,
		Height:          600,
		OnEvent: func(_ *Host, ev Event) {
			if ev.Type == EventFSCommand && ev.Arg1 == "keydown" {
				mu.Lock()
				keys2 = append(keys2, ev.Arg2)
				mu.Unlock()
			}
		},
	})
	if err != nil {
		t.Fatalf("Start host2: %v", err)
	}
	defer host2.Close()

	// Wait briefly for local SWF ReadyState=4 on both hidden hosts
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if host1.ReadyState() == 4 && host2.ReadyState() == 4 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Both background hosts must start strictly inactive & unfocused.
	if host1.IsUIActive() || host1.FocusedHWND() != 0 {
		t.Fatalf("expected hidden host1 inactive before switch: uiActive=%v focus=0x%X", host1.IsUIActive(), host1.FocusedHWND())
	}
	if host2.IsUIActive() || host2.FocusedHWND() != 0 {
		t.Fatalf("expected hidden host2 inactive before switch: uiActive=%v focus=0x%X", host2.IsUIActive(), host2.FocusedHWND())
	}

	activateHostForTest := func(h *Host) {
		h.ApplyDirectNativeRect(rig.mainHWND, 340, 120, 1000, 600, true)
		if fgNow, _, _ := procGetForegroundWindowFH.Call(); fgNow != h.HWND() {
			// In headless / disconnected-RDP test runners where Windows has no interactive foreground
			// desktop (GetForegroundWindow == 0), drive thread-local SetActiveWindow(h.hwnd) on the
			// host UI thread so WM_ACTIVATE(WA_ACTIVE) -> uiActivateAndFocusChildOnUI() executes identically.
			h.runOnUI(func() {
				procSetActiveWindowTest.Call(h.HWND())
				h.uiActivateAndFocusChildOnUI()
			})
		}
	}

	// Simulate sidebar click in mainHWND/sideHWND -> switch to host1 (zero mouse clicks on Flash!).
	runOnMain(func() {
		procSetForegroundWindowFH.Call(rig.mainHWND)
		procSetFocusFH.Call(rig.sideHWND)
		procSetFocusFH.Call(rig.mainHWND)
	})

	activateHostForTest(host1)
	child1 := host1.FlashChildHWND()
	if !host1.IsUIActive() {
		t.Fatalf("expected host1 OLE UI-active after switching to foreground without mouse click")
	}
	if gotFocus := host1.FocusedHWND(); gotFocus != child1 {
		t.Fatalf("expected host1 Win32 focus on FlashChildHWND 0x%X, got 0x%X", child1, gotFocus)
	}
	if host2.IsUIActive() || host2.FocusedHWND() != 0 {
		t.Fatalf("expected host2 to remain strictly non-active while host1 is active")
	}

	// Post Space (VK_SPACE = 32) directly to whichever HWND holds focus on host1 (no mouse click!).
	procPostMessageW.Call(host1.FocusedHWND(), wmKeyDownFH, 0x20, 0x00390001)
	procPostMessageW.Call(host1.FocusedHWND(), 0x0101, 0x20, 0xC0390001) // WM_KEYUP
	waitKey := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(waitKey) {
		mu.Lock()
		n1 := len(keys1)
		mu.Unlock()
		if n1 > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if len(keys1) == 0 || keys1[0] != "32" || len(keys2) != 0 {
		t.Fatalf("expected immediate mouseless keydown '32' ONLY on host1; got host1=%v host2=%v", keys1, keys2)
	}
	mu.Unlock()

	// Switch from host1 -> host2: host2 becomes uniquely active, host1 MUST immediately drop to non-active!
	activateHostForTest(host2)
	host1.HideOwned()

	child2 := host2.FlashChildHWND()
	if !host2.IsUIActive() || host2.FocusedHWND() != child2 {
		t.Fatalf("expected host2 uniquely active & focused on child 0x%X; got uiActive=%v focus=0x%X",
			child2, host2.IsUIActive(), host2.FocusedHWND())
	}
	if host1.IsUIActive() || host1.FocusedHWND() != 0 {
		t.Fatalf("expected old host1 to immediately become non-active on switch! got uiActive=%v focus=0x%X",
			host1.IsUIActive(), host1.FocusedHWND())
	}

	// Post 'B' (0x42 = 66) to host2's focused HWND (still zero mouse clicks ever sent to host2!).
	procPostMessageW.Call(host2.FocusedHWND(), wmKeyDownFH, 0x42, 0x00300001)
	procPostMessageW.Call(host2.FocusedHWND(), 0x0101, 0x42, 0xC0300001)
	waitKey2 := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(waitKey2) {
		mu.Lock()
		n2 := len(keys2)
		mu.Unlock()
		if n2 > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if len(keys2) == 0 || keys2[0] != "66" || len(keys1) != 1 {
		t.Fatalf("expected mouseless keydown '66' ONLY on host2 (host1 untouched); got host1=%v host2=%v", keys1, keys2)
	}
	mu.Unlock()

	// Switch back host2 -> host1: verify host2 immediately deactivates and host1 re-activates cleanly.
	activateHostForTest(host1)
	host2.HideOwned()
	if !host1.IsUIActive() || host1.FocusedHWND() != host1.FlashChildHWND() {
		t.Fatalf("expected host1 re-activated on switch back; uiActive=%v focus=0x%X", host1.IsUIActive(), host1.FocusedHWND())
	}
	if host2.IsUIActive() || host2.FocusedHWND() != 0 {
		t.Fatalf("expected host2 deactivated after switching back to host1; uiActive=%v focus=0x%X", host2.IsUIActive(), host2.FocusedHWND())
	}

	// Verify SetMovieSettled(true) preserves full stage dimensions across HideOwned() (preventing 1000x600 top-left flash),
	// while LoadMovie resets movieSettled and parks hidden HWND back at 1000x600 for StageReferance safety.
	host1.ApplyDirectNativeRect(rig.mainHWND, 340, 120, 1500, 900, false)
	host1.SetMovieSettled(true)
	host1.HideOwned()
	var hiddenRC rect
	host1.runOnUI(func() {
		procGetClientRect.Call(host1.HWND(), uintptr(unsafe.Pointer(&hiddenRC)))
	})
	if hiddenRC.Right != 1500 || hiddenRC.Bottom != 900 {
		t.Fatalf("expected settled HideOwned to preserve 1500x900 (avoiding 1000x600 flash), got %dx%d", hiddenRC.Right, hiddenRC.Bottom)
	}
	if err := host1.LoadMovie(swfPath, "", ""); err != nil {
		t.Fatalf("LoadMovie on settled hidden host: %v", err)
	}
	host1.runOnUI(func() {
		procGetClientRect.Call(host1.HWND(), uintptr(unsafe.Pointer(&hiddenRC)))
	})
	if hiddenRC.Right != 1000 || hiddenRC.Bottom != 600 {
		t.Fatalf("expected LoadMovie while hidden to reset size back to 1000x600, got %dx%d", hiddenRC.Right, hiddenRC.Bottom)
	}
	// While movieSettled is false, PrepareHiddenStageSize must keep 1000x600 untouched;
	// once settled, PrepareHiddenStageSize pre-sizes hidden host to 1500x900 without showing or activating it.
	host1.PrepareHiddenStageSize(340, 120, 1500, 900)
	host1.runOnUI(func() {
		procGetClientRect.Call(host1.HWND(), uintptr(unsafe.Pointer(&hiddenRC)))
	})
	if hiddenRC.Right != 1000 || hiddenRC.Bottom != 600 {
		t.Fatalf("expected unsettled PrepareHiddenStageSize to stay 1000x600, got %dx%d", hiddenRC.Right, hiddenRC.Bottom)
	}
	host1.SetMovieSettled(true)
	host1.PrepareHiddenStageSize(340, 120, 1500, 900)
	host1.runOnUI(func() {
		procGetClientRect.Call(host1.HWND(), uintptr(unsafe.Pointer(&hiddenRC)))
	})
	if hiddenRC.Right != 1500 || hiddenRC.Bottom != 900 {
		t.Fatalf("expected settled PrepareHiddenStageSize to pre-size hidden host to 1500x900, got %dx%d", hiddenRC.Right, hiddenRC.Bottom)
	}
	if isWindowVisible(host1.HWND()) || host1.IsUIActive() || host1.FocusedHWND() != 0 {
		t.Fatalf("expected PrepareHiddenStageSize to keep host1 hidden and inactive")
	}
}

func TestParkCapturableBackgroundAndPseudoMinimize(t *testing.T) {
	ocx := filepath.Join("..", "..", "runtime", "flash", "Flash64_19_0_0_162.ocx")
	if _, err := os.Stat(ocx); err != nil {
		t.Skipf("OCX not present at %s: %v", ocx, err)
	}
	EnablePerMonitorDPIv2()

	as3SWF := []byte{
		'F', 'W', 'S', 10,
		0, 0, 0, 0,
		0x30, 0x0A, 0x00, 0xA0, 0x00, 0x01,
		0x00, 0x18,
		0x01, 0x00,
		0x44, 0x11, 0x08, 0x00, 0x00, 0x00,
		0x43, 0x02, 0x00, 0x00, 0x00,
		0x40, 0x00, 0x00, 0x00,
	}
	as3SWF[4] = byte(len(as3SWF))
	swfPath := filepath.Join(t.TempDir(), "park_bg.swf")
	if err := os.WriteFile(swfPath, as3SWF, 0o600); err != nil {
		t.Fatalf("write test swf: %v", err)
	}

	mainReady := make(chan uintptr, 1)
	mainQuit := make(chan struct{})
	mainDone := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(mainDone)

		hInst, _, _ := procGetModuleHandleW.Call(0)
		clsName, _ := syscall.UTF16PtrFromString("STATIC")
		hwnd, _, _ := procCreateWindowExW.Call(
			0,
			uintptr(unsafe.Pointer(clsName)),
			0,
			wsOverlappedWindow|wsVisible,
			120, 100, 1520, 820,
			0, 0, hInst, 0,
		)
		mainReady <- hwnd
		if hwnd == 0 {
			return
		}
		var m msgStruct
		for {
			select {
			case <-mainQuit:
				procDestroyWindow.Call(hwnd)
				return
			default:
				r, _, _ := procPeekMessageWTest.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 1)
				if r != 0 {
					procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
					procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
				} else {
					time.Sleep(10 * time.Millisecond)
				}
			}
		}
	}()
	mainHWND := <-mainReady
	if mainHWND == 0 {
		t.Fatalf("failed to create dummy mainHWND")
	}
	defer func() {
		close(mainQuit)
		<-mainDone
	}()

	host, err := Start(Config{
		OCXPath:         ocx,
		Title:           "DDT Hub Capturable Background Test",
		Movie:           swfPath,
		WMode:           "Direct",
		Scale:           "ShowAll",
		Quality:         "Best",
		BGColor:         "22C55E",
		BorderlessPopup: true,
		StartHidden:     true,
		OwnerHWND:       mainHWND,
		Width:           1000,
		Height:          600,
	})
	if err != nil {
		t.Fatalf("flashhost.Start: %v", err)
	}
	defer host.Close()

	host.SetMovieSettled(true)
	host.ApplyDirectNativeRect(mainHWND, 360, 140, 1250, 750, false)
	if !isWindowVisible(host.HWND()) || isBehindInZOrder(host.HWND(), mainHWND) {
		t.Fatalf("precondition failed: host must be visible above mainHWND")
	}

	// 1. Hot-switch to capturable background behind main shell (visible, no owner, WS_EX_NOACTIVATE, strictly behind mainHWND)
	host.ParkCapturableBackground(mainHWND, true, 360, 140, 1250, 750)
	if !isWindowVisible(host.HWND()) {
		t.Fatalf("expected parked capturable background host to remain WS_VISIBLE")
	}
	if owner, _, _ := procGetWindow.Call(host.HWND(), gwOwnerTest); owner != 0 {
		t.Fatalf("expected GW_OWNER=0 while parked behind mainHWND, got 0x%X", owner)
	}
	exStyle, _, _ := procGetWindowLongW.Call(host.HWND(), gwlExStyle)
	if (exStyle&wsExToolWindow) == 0 || (exStyle&wsExNoActivate) == 0 {
		t.Fatalf("expected WS_EX_TOOLWINDOW|WS_EX_NOACTIVATE while parked, got 0x%X", exStyle)
	}
	if !isBehindInZOrder(host.HWND(), mainHWND) {
		t.Fatalf("expected parked capturable background host to sit strictly BEHIND mainHWND")
	}
	var wr rect
	procGetWindowRectFH.Call(host.HWND(), uintptr(unsafe.Pointer(&wr)))
	if wr.Left != 360 || wr.Top != 140 || (wr.Right-wr.Left) != 1250 || (wr.Bottom-wr.Top) != 750 {
		t.Fatalf("expected parked behind rect (360,140,1250x750), got (%d,%d,%dx%d)",
			wr.Left, wr.Top, wr.Right-wr.Left, wr.Bottom-wr.Top)
	}
	if host.NeedsParkedBackgroundRepair(mainHWND, true, 360, 140, 1250, 750) {
		t.Fatalf("expected NeedsParkedBackgroundRepair=false when cleanly parked behind mainHWND")
	}

	// 2. Verify repair detects accidental Z-order leak in front of mainHWND
	host.runOnUI(func() {
		above := insertAfterAboveOwner(host.HWND(), mainHWND)
		procSetWindowPos.Call(host.HWND(), above, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate|swpNoOwnerZOrder)
	})
	if isBehindInZOrder(host.HWND(), mainHWND) {
		t.Fatalf("precondition failed: expected host forced above mainHWND")
	}
	if !host.NeedsParkedBackgroundRepair(mainHWND, true, 360, 140, 1250, 750) {
		t.Fatalf("expected NeedsParkedBackgroundRepair=true after host slipped above mainHWND")
	}
	host.ParkCapturableBackground(mainHWND, true, 360, 140, 1250, 750)
	if !isBehindInZOrder(host.HWND(), mainHWND) || host.NeedsParkedBackgroundRepair(mainHWND, true, 360, 140, 1250, 750) {
		t.Fatalf("expected ParkCapturableBackground to repair host cleanly back behind mainHWND")
	}

	// 3. Hot-switch to pseudo-minimize off-screen (main shell minimized -> dockBehindOwner=false)
	host.ParkCapturableBackground(mainHWND, false, 360, 140, 1250, 750)
	if !isWindowVisible(host.HWND()) {
		t.Fatalf("expected pseudo-minimized host to stay WS_VISIBLE for WGC capture")
	}
	if isWindowIconic(host.HWND()) {
		t.Fatalf("expected pseudo-minimized host NOT to be WS_MINIMIZE iconic")
	}
	procGetWindowRectFH.Call(host.HWND(), uintptr(unsafe.Pointer(&wr)))
	vx, _, _ := procGetSystemMetricsFH.Call(smXVirtualScreenFH)
	vy, _, _ := procGetSystemMetricsFH.Call(smYVirtualScreenFH)
	if (wr.Right-wr.Left) != 1250 || (wr.Bottom-wr.Top) != 750 {
		t.Fatalf("expected pseudo-minimized host to preserve 1250x750 dimensions, got %dx%d",
			wr.Right-wr.Left, wr.Bottom-wr.Top)
	}
	if int(wr.Right) > int(int32(vx)) && int(wr.Bottom) > int(int32(vy)) {
		t.Fatalf("expected pseudo-minimized host strictly off-screen (virt=(%d,%d)), got rect=(%d,%d)..(%d,%d)",
			int32(vx), int32(vy), wr.Left, wr.Top, wr.Right, wr.Bottom)
	}
	if host.NeedsParkedBackgroundRepair(mainHWND, false, 360, 140, 1250, 750) {
		t.Fatalf("expected NeedsParkedBackgroundRepair=false when cleanly parked off-screen")
	}

	// 4. Promote back to foreground seamlessly & verify HideOwned still turns everything off cleanly
	host.ApplyDirectNativeRect(mainHWND, 360, 140, 1250, 750, false)
	if !isWindowVisible(host.HWND()) || isBehindInZOrder(host.HWND(), mainHWND) {
		t.Fatalf("expected host restored above mainHWND after ApplyDirectNativeRect")
	}
	if owner, _, _ := procGetWindow.Call(host.HWND(), gwOwnerTest); owner != mainHWND {
		t.Fatalf("expected GW_OWNER restored to mainHWND (0x%X), got 0x%X", mainHWND, owner)
	}
	exStyle, _, _ = procGetWindowLongW.Call(host.HWND(), gwlExStyle)
	if (exStyle & wsExNoActivate) != 0 {
		t.Fatalf("expected WS_EX_NOACTIVATE cleared on foreground restore, got 0x%X", exStyle)
	}
	host.HideOwned()
	if isWindowVisible(host.HWND()) {
		t.Fatalf("expected host hidden after HideOwned when disabling background capture")
	}
}

func TestDirectNativeZeroSmallFlashOnRestoreAndScaleHeal(t *testing.T) {
	ocxPath := locateTestFlashOCX()
	if ocxPath == "" {
		t.Skip("local Flash OCX not present")
	}
	swfPath := filepath.Join(t.TempDir(), "zero_flash.swf")
	if err := os.WriteFile(swfPath, buildAnimatedDirtyVectorSWF(25), 0o600); err != nil {
		t.Fatalf("write swf: %v", err)
	}

	host, err := Start(Config{
		OCXPath:         ocxPath,
		Title:           "Zero Small Flash Verify",
		Movie:           swfPath,
		WMode:           "Window",
		Scale:           "ShowAll",
		Quality:         "High",
		Width:           1000,
		Height:          600,
		DesignWidth:     1000,
		DesignHeight:    600,
		BorderlessPopup: true,
		StartHidden:     true,
		InitialMuted:    true,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		SetPerfTelemetryEnabled(false)
		host.Close()
		host.Wait()
	}()

	time.Sleep(150 * time.Millisecond)

	// 1. Settle and compact hidden background host to 1000x600 zero-paint, then restore to 1500x900:
	//    Must paint synchronously at 1500x900 while DWM-cloaked and uncloak cleanly before returning.
	host.SetMovieSettled(true)
	if !host.CompactHiddenStage() {
		t.Fatalf("expected CompactHiddenStage() to compact settled hidden host")
	}

	SetPerfTelemetryEnabled(true)
	p0 := ReadPerfCounters(false)
	host.ApplyDirectNativeRect(0, 200, 120, 1500, 900, false)
	p1 := ReadPerfCounters(false)

	if !isWindowVisible(host.HWND()) {
		t.Fatalf("expected host visible after ApplyDirectNativeRect")
	}
	if isWindowCloaked(host.HWND()) {
		t.Fatalf("expected host uncloaked after ApplyDirectNativeRect")
	}
	if p1.PaintCount <= p0.PaintCount {
		t.Fatalf("expected synchronous BeginPaint while DWM-cloaked before uncloak, paint delta=%d", p1.PaintCount-p0.PaintCount)
	}
	var hostRC, childRC rect
	host.runOnUI(func() {
		procGetClientRect.Call(host.HWND(), uintptr(unsafe.Pointer(&hostRC)))
		if child := host.flashChildHWNDOnUI(); child != 0 {
			procGetClientRect.Call(child, uintptr(unsafe.Pointer(&childRC)))
		}
	})
	if hostRC.Right != 1500 || hostRC.Bottom != 900 || childRC.Right != 1500 || childRC.Bottom != 900 {
		t.Fatalf("expected host & child restored to 1500x900, got host=%dx%d child=%dx%d",
			hostRC.Right, hostRC.Bottom, childRC.Right, childRC.Bottom)
	}

	// 2. Simulate login NoScale -> ScaleHeal while visible at 1500x900:
	//    Must DWM-cloak the popup during the 150ms 1000x600 top-left reset, then uncloak at 1500x900.
	var cloakedDuringHeal bool
	host.runOnUI(func() {
		host.startScaleHealOnUI()
		cloakedDuringHeal = isWindowCloaked(host.HWND())
	})
	if !cloakedDuringHeal {
		t.Fatalf("expected visible DirectNative popup to be DWM-cloaked while ScaleHeal shrinks to 1000x600")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !host.scaleHealingAtomic.Load() {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if host.scaleHealingAtomic.Load() {
		t.Fatalf("ScaleHeal did not complete within 2s")
	}
	if isWindowCloaked(host.HWND()) {
		t.Fatalf("expected host uncloaked immediately once ScaleHeal completed")
	}
	host.runOnUI(func() {
		if child := host.flashChildHWNDOnUI(); child != 0 {
			procGetClientRect.Call(child, uintptr(unsafe.Pointer(&childRC)))
		}
	})
	if childRC.Right != 1500 || childRC.Bottom != 900 {
		t.Fatalf("expected child restored to 1500x900 after ScaleHeal, got %dx%d", childRC.Right, childRC.Bottom)
	}
}
