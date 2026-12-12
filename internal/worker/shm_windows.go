//go:build windows

package worker

import (
	"fmt"
	"strings"
	"sync/atomic"
	"syscall"
	"unsafe"

	"ddt-hub/internal/flashhost"
)

const (
	FrameWidth    = 1000
	FrameHeight   = 600
	ShmHeaderSize = 256
	ShmTotalSize  = ShmHeaderSize // Ultra-lightweight 256-byte lock-free control block (zero BGRA frame buffer!)
	pageReadWrite = 0x04
	fileMapAllAcc = 0x000F001F
	invalidHandle = ^uintptr(0)

	FlashQualityLow    int32 = 0
	FlashQualityMedium int32 = 1
	FlashQualityHigh   int32 = 2
	FlashQualityBest   int32 = 3

	BackgroundSyncOff    int32 = 0
	BackgroundSyncSmart  int32 = 1
	BackgroundSyncAlways int32 = 2
)

func BackgroundSyncCode(mode string) int32 {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "smart":
		return BackgroundSyncSmart
	case "always":
		return BackgroundSyncAlways
	default:
		return BackgroundSyncOff
	}
}

func BackgroundSyncName(code int32) string {
	switch code {
	case BackgroundSyncSmart:
		return "smart"
	case BackgroundSyncAlways:
		return "always"
	default:
		return "off"
	}
}

func FlashQualityCode(q string) int32 {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "low":
		return FlashQualityLow
	case "medium", "med":
		return FlashQualityMedium
	case "best":
		return FlashQualityBest
	default:
		return FlashQualityHigh
	}
}

func FlashQualityName(code int32) string {
	switch code {
	case FlashQualityLow:
		return "Low"
	case FlashQualityMedium:
		return "Medium"
	case FlashQualityBest:
		return "Best"
	default:
		return "High"
	}
}

var (
	modKernel32W          = syscall.NewLazyDLL("kernel32.dll")
	procCreateFileMapping = modKernel32W.NewProc("CreateFileMappingW")
	procOpenFileMapping   = modKernel32W.NewProc("OpenFileMappingW")
	procMapViewOfFile     = modKernel32W.NewProc("MapViewOfFile")
	procUnmapViewOfFile   = modKernel32W.NewProc("UnmapViewOfFile")
	procCloseHandle       = modKernel32W.NewProc("CloseHandle")
)

// ShmHeader is a compact, naturally aligned cross-process control block (<= 256 bytes).
type ShmHeader struct {
	// Written by main shell, read by worker
	Active        int32
	Muted         int32
	Shutdown      int32
	ReloadSeq     uint32
	FlashQuality  int32 // 0=Low, 1=Medium, 2=High, 3=Best
	HostVisible   int32
	StageScreenX  int32
	StageScreenY  int32
	StageScreenW  int32
	StageScreenH  int32
	FocusSeq      uint32
	SpeedCenti    uint32 // 100 = 1.00x, 1 = 0.01x, 25600 = 256.0x
	MainHWND      uint64
	HotkeyGuides  uint32
	HotkeySpeed   uint32
	HotkeyPrevTab uint32
	HotkeyNextTab uint32

	// Worker handles. The shell writes the opt-out into the old padding
	// without moving any handles. A zeroed channel defaults to protection.
	WorkerPID              uint32
	DisableSpeedBattleSync uint32
	FlashChildHWND         uint64
	FlashHostHWND          uint64

	// Extended main->worker hotkey bindings & background sync/capture policy
	HotkeyPowerTable      uint32
	BackgroundSyncMode    int32
	HotkeySpeedPresetMask uint32
	BackgroundCapture     int32 // 0=off (HideOwned), 1=on (keep WS_VISIBLE behind main shell / off-screen pseudo-minimize)
	PerfTelemetry         int32 // 0=off (default, zero telemetry overhead), 1=on (opt-in diagnostic sampling)
	ExtObserverActive     int32 // 0=idle (no companion listening; skip Snapshot+POST), 1=active (companion connected)
	PlaymodActive         int32 // 0=idle (no ruleset/effects/panel active; bypass input observation & 25ms ticker), 1=active
	PerfResetSeq          uint32
	HoldVisible           int32 // 1=keep outgoing foreground window visible until incoming active worker finishes uncloaking
	IncidentCapture       int32
	IncidentMarkSeq       uint32
	SlowAssetSec          uint32
}

func (c *FrameChannel) SetIncidentCapture(enabled bool) {
	var value int32
	if enabled {
		value = 1
	}
	atomic.StoreInt32(&c.hdr.IncidentCapture, value)
}

func (c *FrameChannel) IncidentCapture() bool {
	return atomic.LoadInt32(&c.hdr.IncidentCapture) != 0
}

func (c *FrameChannel) SignalSlowAsset(sec uint32) {
	atomic.StoreUint32(&c.hdr.SlowAssetSec, sec)
}

func (c *FrameChannel) takeSlowAsset() uint32 {
	return atomic.SwapUint32(&c.hdr.SlowAssetSec, 0)
}

func (c *FrameChannel) MarkIncident() {
	atomic.AddUint32(&c.hdr.IncidentMarkSeq, 1)
}

func (c *FrameChannel) IncidentMarkSeq() uint32 {
	return atomic.LoadUint32(&c.hdr.IncidentMarkSeq)
}

// FrameChannel is a lock-free 256-byte shared-memory control channel between the main shell and one worker.
type FrameChannel struct {
	name   string
	handle uintptr
	base   uintptr
	hdr    *ShmHeader
}

func shmPtr(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}

func CreateFrameChannel(name string) (*FrameChannel, error) {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, _, lastErr := procCreateFileMapping.Call(
		invalidHandle,
		0,
		pageReadWrite,
		0,
		ShmTotalSize,
		uintptr(unsafe.Pointer(namePtr)),
	)
	if h == 0 {
		return nil, fmt.Errorf("CreateFileMappingW(%s) failed: %v", name, lastErr)
	}
	fc, err := mapChannel(name, h, true)
	if err != nil {
		procCloseHandle.Call(h)
		return nil, err
	}
	return fc, nil
}

func OpenFrameChannel(name string) (*FrameChannel, error) {
	namePtr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, _, lastErr := procOpenFileMapping.Call(
		fileMapAllAcc,
		0,
		uintptr(unsafe.Pointer(namePtr)),
	)
	if h == 0 {
		return nil, fmt.Errorf("OpenFileMappingW(%s) failed: %v", name, lastErr)
	}
	fc, err := mapChannel(name, h, false)
	if err != nil {
		procCloseHandle.Call(h)
		return nil, err
	}
	return fc, nil
}

func mapChannel(name string, handle uintptr, zeroHeader bool) (*FrameChannel, error) {
	base, _, lastErr := procMapViewOfFile.Call(handle, fileMapAllAcc, 0, 0, ShmTotalSize)
	if base == 0 {
		return nil, fmt.Errorf("MapViewOfFile(%s) failed: %v", name, lastErr)
	}
	hdr := (*ShmHeader)(shmPtr(base))
	if zeroHeader {
		hdrSlice := unsafe.Slice((*byte)(shmPtr(base)), ShmHeaderSize)
		for i := range hdrSlice {
			hdrSlice[i] = 0
		}
		atomic.StoreInt32(&hdr.HostVisible, 1)
		atomic.StoreInt32(&hdr.FlashQuality, FlashQualityHigh)
		atomic.StoreUint32(&hdr.SpeedCenti, flashhost.DefaultSpeedCenti)
	}
	return &FrameChannel{
		name:   name,
		handle: handle,
		base:   base,
		hdr:    hdr,
	}, nil
}

func (c *FrameChannel) Close() {
	if c == nil {
		return
	}
	if c.base != 0 {
		procUnmapViewOfFile.Call(c.base)
		c.base = 0
		c.hdr = nil
	}
	if c.handle != 0 {
		procCloseHandle.Call(c.handle)
		c.handle = 0
	}
}

func (c *FrameChannel) Name() string { return c.name }

func (c *FrameChannel) SetActive(active bool) {
	if c == nil || c.hdr == nil {
		return
	}
	var v int32
	if active {
		v = 1
	}
	atomic.StoreInt32(&c.hdr.Active, v)
}

func (c *FrameChannel) IsActive() bool {
	if c == nil || c.hdr == nil {
		return false
	}
	return atomic.LoadInt32(&c.hdr.Active) != 0
}

func (c *FrameChannel) SetMuted(muted bool) {
	if c == nil || c.hdr == nil {
		return
	}
	var v int32
	if muted {
		v = 1
	}
	atomic.StoreInt32(&c.hdr.Muted, v)
}

func (c *FrameChannel) IsMuted() bool {
	if c == nil || c.hdr == nil {
		return false
	}
	return atomic.LoadInt32(&c.hdr.Muted) != 0
}

func (c *FrameChannel) SetFlashQuality(code int32) {
	if c == nil || c.hdr == nil {
		return
	}
	atomic.StoreInt32(&c.hdr.FlashQuality, code)
}

func (c *FrameChannel) FlashQuality() int32 {
	if c == nil || c.hdr == nil {
		return FlashQualityHigh
	}
	return atomic.LoadInt32(&c.hdr.FlashQuality)
}

func (c *FrameChannel) SetStageLayout(mainHWND uintptr, hostVisible bool, sx, sy, sw, sh int32) {
	if c == nil || c.hdr == nil {
		return
	}
	atomic.StoreUint64(&c.hdr.MainHWND, uint64(mainHWND))
	atomic.StoreInt32(&c.hdr.StageScreenX, sx)
	atomic.StoreInt32(&c.hdr.StageScreenY, sy)
	atomic.StoreInt32(&c.hdr.StageScreenW, sw)
	atomic.StoreInt32(&c.hdr.StageScreenH, sh)
	var vis int32
	if hostVisible {
		vis = 1
	}
	atomic.StoreInt32(&c.hdr.HostVisible, vis)
}

func (c *FrameChannel) StageLayout() (mainHWND uintptr, hostVisible bool, sx, sy, sw, sh int32) {
	if c == nil || c.hdr == nil {
		return 0, false, 0, 0, 0, 0
	}
	return uintptr(atomic.LoadUint64(&c.hdr.MainHWND)),
		atomic.LoadInt32(&c.hdr.HostVisible) != 0,
		atomic.LoadInt32(&c.hdr.StageScreenX),
		atomic.LoadInt32(&c.hdr.StageScreenY),
		atomic.LoadInt32(&c.hdr.StageScreenW),
		atomic.LoadInt32(&c.hdr.StageScreenH)
}

func (c *FrameChannel) BumpFocus() {
	if c == nil || c.hdr == nil {
		return
	}
	atomic.AddUint32(&c.hdr.FocusSeq, 1)
}

func (c *FrameChannel) FocusSeq() uint32 {
	if c == nil || c.hdr == nil {
		return 0
	}
	return atomic.LoadUint32(&c.hdr.FocusSeq)
}

func (c *FrameChannel) RequestShutdown() {
	if c == nil || c.hdr == nil {
		return
	}
	atomic.StoreInt32(&c.hdr.Shutdown, 1)
}

func (c *FrameChannel) ShutdownRequested() bool {
	if c == nil || c.hdr == nil {
		return true
	}
	return atomic.LoadInt32(&c.hdr.Shutdown) != 0
}

func (c *FrameChannel) RequestReload() {
	if c == nil || c.hdr == nil {
		return
	}
	atomic.AddUint32(&c.hdr.ReloadSeq, 1)
}

func (c *FrameChannel) ReloadSeq() uint32 {
	if c == nil || c.hdr == nil {
		return 0
	}
	return atomic.LoadUint32(&c.hdr.ReloadSeq)
}

func (c *FrameChannel) SetWorkerHandles(pid uint32, hostHWND, childHWND uintptr) {
	if c == nil || c.hdr == nil {
		return
	}
	atomic.StoreUint32(&c.hdr.WorkerPID, pid)
	atomic.StoreUint64(&c.hdr.FlashHostHWND, uint64(hostHWND))
	atomic.StoreUint64(&c.hdr.FlashChildHWND, uint64(childHWND))
}

func (c *FrameChannel) WorkerPID() uint32 {
	if c == nil || c.hdr == nil {
		return 0
	}
	return atomic.LoadUint32(&c.hdr.WorkerPID)
}

func (c *FrameChannel) FlashChildHWND() uintptr {
	if c == nil || c.hdr == nil {
		return 0
	}
	return uintptr(atomic.LoadUint64(&c.hdr.FlashChildHWND))
}

func (c *FrameChannel) FlashHostHWND() uintptr {
	if c == nil || c.hdr == nil {
		return 0
	}
	return uintptr(atomic.LoadUint64(&c.hdr.FlashHostHWND))
}

func (c *FrameChannel) SetHotkeys(guidesPacked uint32) {
	if c == nil || c.hdr == nil {
		return
	}
	atomic.StoreUint32(&c.hdr.HotkeyGuides, guidesPacked)
}

func (c *FrameChannel) Hotkeys() uint32 {
	if c == nil || c.hdr == nil {
		return 0
	}
	return atomic.LoadUint32(&c.hdr.HotkeyGuides)
}

func (c *FrameChannel) SetHotkeyBindings(b flashhost.HotkeyBindings) {
	if c == nil || c.hdr == nil {
		return
	}
	atomic.StoreUint32(&c.hdr.HotkeyGuides, b.ToggleGuides)
	atomic.StoreUint32(&c.hdr.HotkeySpeed, b.ToggleSpeed)
	atomic.StoreUint32(&c.hdr.HotkeyPrevTab, b.PrevSession)
	atomic.StoreUint32(&c.hdr.HotkeyNextTab, b.NextSession)
	atomic.StoreUint32(&c.hdr.HotkeyPowerTable, b.TogglePowerTable)
	atomic.StoreUint32(&c.hdr.HotkeySpeedPresetMask, b.SpeedPresetMask)
}

func (c *FrameChannel) HotkeyBindings() flashhost.HotkeyBindings {
	if c == nil || c.hdr == nil {
		return flashhost.HotkeyBindings{}
	}
	return flashhost.HotkeyBindings{
		ToggleGuides:     atomic.LoadUint32(&c.hdr.HotkeyGuides),
		ToggleSpeed:      atomic.LoadUint32(&c.hdr.HotkeySpeed),
		PrevSession:      atomic.LoadUint32(&c.hdr.HotkeyPrevTab),
		NextSession:      atomic.LoadUint32(&c.hdr.HotkeyNextTab),
		TogglePowerTable: atomic.LoadUint32(&c.hdr.HotkeyPowerTable),
		SpeedPresetMask:  atomic.LoadUint32(&c.hdr.HotkeySpeedPresetMask),
	}
}

func (c *FrameChannel) SetSpeedCenti(centi uint32) {
	if c == nil || c.hdr == nil {
		return
	}
	if centi == 0 {
		centi = flashhost.DefaultSpeedCenti
	}
	atomic.StoreUint32(&c.hdr.SpeedCenti, centi)
}

func (c *FrameChannel) SpeedCenti() uint32 {
	if c == nil || c.hdr == nil {
		return flashhost.DefaultSpeedCenti
	}
	v := atomic.LoadUint32(&c.hdr.SpeedCenti)
	if v == 0 {
		return flashhost.DefaultSpeedCenti
	}
	return v
}

func (c *FrameChannel) SetBackgroundSyncMode(code int32) {
	if c == nil || c.hdr == nil {
		return
	}
	if code < BackgroundSyncOff || code > BackgroundSyncAlways {
		code = BackgroundSyncOff
	}
	atomic.StoreInt32(&c.hdr.BackgroundSyncMode, code)
}

func (c *FrameChannel) BackgroundSyncMode() int32 {
	if c == nil || c.hdr == nil {
		return BackgroundSyncOff
	}
	v := atomic.LoadInt32(&c.hdr.BackgroundSyncMode)
	if v < BackgroundSyncOff || v > BackgroundSyncAlways {
		return BackgroundSyncOff
	}
	return v
}

func (c *FrameChannel) SetSpeedBattleSync(enabled bool) {
	if c == nil || c.hdr == nil {
		return
	}
	var disabled uint32
	if !enabled {
		disabled = 1
	}
	atomic.StoreUint32(&c.hdr.DisableSpeedBattleSync, disabled)
}

func (c *FrameChannel) SpeedBattleSync() bool {
	return c != nil && c.hdr != nil && atomic.LoadUint32(&c.hdr.DisableSpeedBattleSync) == 0
}

func (c *FrameChannel) SetBackgroundCapture(enabled bool) {
	if c == nil || c.hdr == nil {
		return
	}
	var v int32
	if enabled {
		v = 1
	}
	atomic.StoreInt32(&c.hdr.BackgroundCapture, v)
}

func (c *FrameChannel) BackgroundCapture() bool {
	if c == nil || c.hdr == nil {
		return false
	}
	return atomic.LoadInt32(&c.hdr.BackgroundCapture) != 0
}

func (c *FrameChannel) SetPerfTelemetry(enabled bool) {
	if c == nil || c.hdr == nil {
		return
	}
	var v int32
	if enabled {
		v = 1
	}
	atomic.StoreInt32(&c.hdr.PerfTelemetry, v)
}

func (c *FrameChannel) PerfTelemetry() bool {
	if c == nil || c.hdr == nil {
		return false
	}
	return atomic.LoadInt32(&c.hdr.PerfTelemetry) != 0
}

func (c *FrameChannel) SetExtObserverActive(active bool) {
	if c == nil || c.hdr == nil {
		return
	}
	var v int32
	if active {
		v = 1
	}
	atomic.StoreInt32(&c.hdr.ExtObserverActive, v)
}

func (c *FrameChannel) ExtObserverActive() bool {
	if c == nil || c.hdr == nil {
		return false
	}
	return atomic.LoadInt32(&c.hdr.ExtObserverActive) != 0
}

func (c *FrameChannel) SetPlaymodActive(active bool) {
	if c == nil || c.hdr == nil {
		return
	}
	var v int32
	if active {
		v = 1
	}
	atomic.StoreInt32(&c.hdr.PlaymodActive, v)
}

func (c *FrameChannel) PlaymodActive() bool {
	if c == nil || c.hdr == nil {
		return false
	}
	return atomic.LoadInt32(&c.hdr.PlaymodActive) != 0
}

func (c *FrameChannel) BumpPerfReset() {
	if c == nil || c.hdr == nil {
		return
	}
	atomic.AddUint32(&c.hdr.PerfResetSeq, 1)
}

func (c *FrameChannel) PerfResetSeq() uint32 {
	if c == nil || c.hdr == nil {
		return 0
	}
	return atomic.LoadUint32(&c.hdr.PerfResetSeq)
}

func (c *FrameChannel) SetHoldVisible(hold bool) {
	if c == nil || c.hdr == nil {
		return
	}
	var v int32
	if hold {
		v = 1
	}
	atomic.StoreInt32(&c.hdr.HoldVisible, v)
}

func (c *FrameChannel) HoldVisible() bool {
	if c == nil || c.hdr == nil {
		return false
	}
	return atomic.LoadInt32(&c.hdr.HoldVisible) != 0
}
