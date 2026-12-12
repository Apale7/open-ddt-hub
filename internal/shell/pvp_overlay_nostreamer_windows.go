//go:build windows

package shell

type streamerWindowFields struct{}

func (w *Window) hidePVPOverlayOnUI()                        {}
func (w *Window) syncPVPOverlayOnUI(lay StageLayoutInfo)     {}
func (w *Window) syncPVPFloatOnUI()                          {}
func (w *Window) keepPVPFloatAboveStageOnUI()                {}
func (w *Window) syncMapPickerFloatOnUI()                    {}
func (w *Window) keepMapPickerFloatAboveStageOnUI()          {}
func (w *Window) isStreamerAuxFloatHWND(hwnd uintptr) bool   { return false }
func (w *Window) applyStreamerDarkTitlebarOnUI(dark bool)    {}
func (w *Window) destroyStreamerWindowsOnUI()                {}

type liveCanvasPVPState struct{}

func (a *liveCanvasApp) pollPVPOverlay() bool                     { return false }
func (a *liveCanvasApp) snapshotPVPOverlayBGRA(w, h int) gpuOverlayFrame { return gpuOverlayFrame{} }
func (a *liveCanvasApp) closePVPOverlay()                         {}
