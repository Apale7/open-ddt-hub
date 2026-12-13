//go:build windows

package shell

import "testing"

// Synthetic Z orders only. This must not activate, enumerate or move desktop windows.
func TestGameBehindWorkbench(t *testing.T) {
	const (
		main uintptr = iota + 1
		frameA
		hostA
		frameB
		hostB
		browser
		canvas
		proxy
		overlay
		hidden
	)
	frames := map[string]*gameWindow{
		"a": {frame: &detachedFrame{hwnd: frameA}, lastHost: hostA},
		"b": {frame: &detachedFrame{hwnd: frameB}, lastHost: hostB},
	}
	styles := map[uintptr]uintptr{
		frameA: wsExToolWindowShell, frameB: wsExToolWindowShell,
		hostA: wsExToolWindowShell, hostB: wsExToolWindowShell,
		canvas: wsExPassiveAppWindow, proxy: wsExPassiveAppWindow, overlay: wsExTransparent,
	}
	for _, tc := range []struct {
		name      string
		order     []uintptr
		minimized uintptr
		want      uintptr
	}{
		{"games then workbench", []uintptr{hostA, frameA, hostB, frameB, browser}, 0, frameA},
		{"other group in front", []uintptr{proxy, canvas, overlay, hostB, frameB, hostA, frameA}, 0, frameB},
		{"login frame", []uintptr{frameB, hostA, frameA}, 0, frameB},
		{"other application intervened", []uintptr{canvas, browser, frameB, hostA, frameA}, 0, 0},
		{"skip minimized frame and parked worker", []uintptr{hostA, frameA, hidden, frameB, browser}, frameA, frameB},
		{"no visible game", []uintptr{proxy, hostB, frameB, browser}, frameB, 0},
		{"empty desktop", nil, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			successors := map[uintptr]uintptr{}
			prev := main
			for _, hwnd := range tc.order {
				successors[prev] = hwnd
				prev = hwnd
			}
			got := gameBehindWorkbench(main, frames, func(h uintptr) uintptr { return successors[h] }, func(h uintptr) bool { return h != hidden && h != tc.minimized }, func(h uintptr) uintptr { return styles[h] })
			if got != tc.want {
				t.Fatalf("handoff to %d, want %d", got, tc.want)
			}
		})
	}
}
