//go:build windows

package shell

import (
	"encoding/json"
	"slices"
	"strconv"
	"sync"
	"unsafe"

	"ddt-hub/internal/account"
	"ddt-hub/web"
)

// A native strip in the frame's client area. No extra focus, lifetime,
// popup z-order, WebView profile or state stream to coordinate.
type gamePowerDock struct {
	ids     []string
	methods []gamePowerMethod
	notes   bool
	offset  int
	second  bool
}

type gamePowerMethod struct {
	ID, Label, WindNote string
	Powers              []string
}

type rawBuiltinPowerMethod struct {
	ID, Label, WindNote string
	Powers              []json.Number
}

var builtinPowerMethodsByID = sync.OnceValue(func() map[string]gamePowerMethod {
	var data []rawBuiltinPowerMethod
	if err := json.Unmarshal([]byte(web.PowerMethodsJSON), &data); err != nil {
		return nil
	}
	index := make(map[string]gamePowerMethod, len(data))
	for _, m := range data {
		if len(m.Powers) != 20 {
			continue
		}
		cells := make([]string, 20)
		for i, n := range m.Powers {
			cells[i] = n.String()
		}
		index[m.ID] = gamePowerMethod{
			ID:       m.ID,
			Label:    m.Label,
			WindNote: m.WindNote,
			Powers:   cells,
		}
	}
	return index
})

func formatPowerFloatCell(v *float64) string {
	if v == nil {
		return ""
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

func powerMethodFromConfig(cfg account.PowerMethodConfig) gamePowerMethod {
	cells := make([]string, 20)
	for i := 0; i < 20 && i < len(cfg.Powers); i++ {
		cells[i] = formatPowerFloatCell(cfg.Powers[i])
	}
	return gamePowerMethod{
		ID:       cfg.ID,
		Label:    cfg.Label,
		WindNote: cfg.WindNote,
		Powers:   cells,
	}
}

func resolveDetachedPowerMethods(p account.Preferences) []gamePowerMethod {
	builtins := builtinPowerMethodsByID()
	hidden := make(map[string]struct{}, len(p.PowerTableHiddenBuiltins))
	for _, id := range p.PowerTableHiddenBuiltins {
		hidden[id] = struct{}{}
	}
	customByID := make(map[string]gamePowerMethod, len(p.PowerTableCustomMethods))
	for _, cm := range p.PowerTableCustomMethods {
		customByID[cm.ID] = powerMethodFromConfig(cm)
	}
	out := make([]gamePowerMethod, 0, len(p.PowerTableMethods))
	for _, id := range p.PowerTableMethods {
		if _, isHidden := hidden[id]; isHidden {
			continue
		}
		if ov, ok := p.PowerTableOverrides[id]; ok {
			out = append(out, powerMethodFromConfig(ov))
			continue
		}
		if m, ok := builtins[id]; ok {
			out = append(out, m)
			continue
		}
		if cm, ok := customByID[id]; ok {
			out = append(out, cm)
		}
	}
	return out
}

func equalPowerMethods(a, b []gamePowerMethod) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Label != b[i].Label || a[i].WindNote != b[i].WindNote || !slices.Equal(a[i].Powers, b[i].Powers) {
			return false
		}
	}
	return true
}

const dockLineDIP = 16

func (g *gameWindow) syncPowerDock(p account.Preferences) bool {
	f, d := g.frame, &g.power
	height := 0
	var resolved []gamePowerMethod
	if g.powerOn {
		resolved = resolveDetachedPowerMethods(p)
		height = (1 + min(max(1, len(resolved)), 6)) * dockLineDIP
	}
	if f.dockDIP == height && (height == 0 || (slices.Equal(d.ids, p.PowerTableMethods) && equalPowerMethods(d.methods, resolved) && d.notes == p.PowerTableShowNotes)) {
		return false
	}
	f.dockDIP = height
	*d = gamePowerDock{ids: slices.Clone(p.PowerTableMethods), methods: resolved, notes: p.PowerTableShowNotes}
	if f.hwnd != 0 {
		procInvalidateRect.Call(f.hwnd, 0, 0)
	}
	return true
}

type dockGrid struct{ rows, first, cols, label, notes int }

func (d *gamePowerDock) grid(width, height int, dpi uint32) dockGrid {
	rows := min(len(d.methods), max(1, (unscaleDIP(height, dpi)/dockLineDIP)-1))
	label := scaleDIP(46, dpi)
	cols, first := 20, 0
	if width-label < scaleDIP(20*26, dpi) {
		cols = 10
		if d.second {
			first = 10
		}
	}
	notes := 0
	if d.notes && width-label >= scaleDIP(20*26+112, dpi) {
		notes = scaleDIP(112, dpi)
	}
	return dockGrid{rows, first, cols, label, notes}
}

func (f *detachedFrame) paintPowerDock(dc uintptr) {
	f.paintPowerDockAt(dc, f.dockRect())
}

func (f *detachedFrame) paintPowerDockAt(dc uintptr, r rect) {
	g := f.owner.frames[f.sessionID]
	if g == nil {
		return
	}
	w, h := int(r.Right-r.Left), int(r.Bottom-r.Top)
	if w <= 0 || h <= 0 {
		return
	}
	d := &g.power
	dpi := getDPI(f.hwnd)
	grid := d.grid(w, h, dpi)
	d.offset = min(d.offset, max(0, len(d.methods)-grid.rows))
	theme := f.title.palette
	bg := parseHexColorBGR(theme.RulerBgColor, 0xfafafa)
	ink := parseHexColorBGR(theme.RulerTextColor, 0x252525)
	accent := parseHexColorBGR(theme.SashHotColor, 0xb86600)
	font := detachedFont("Microsoft YaHei UI", 11, dpi)
	defer procDeleteObject.Call(font)
	// Buffer only the dock, including on a wheel scroll.
	mem, _, _ := procCreateCompatibleDC.Call(dc)
	if mem == 0 {
		return
	}
	defer procDeleteDC.Call(mem)
	bmp, _, _ := procCreateCompatibleBitmap.Call(dc, uintptr(w), uintptr(h))
	if bmp == 0 {
		return
	}
	defer procDeleteObject.Call(bmp)
	old, _, _ := procSelectObject.Call(mem, bmp)
	defer procSelectObject.Call(mem, old)
	detachedFill(mem, bg, 0, 0, w, h)
	if len(d.methods) == 0 {
		detachedText(mem, font, ink, rect{0, 0, int32(w), int32(h)}, "请在设置中选择力度表打法", dtCenter|dtSingleLine|dtVCenter)
	} else {
		for i := 0; i <= grid.rows; i++ {
			y, bottom := i*h/(grid.rows+1), (i+1)*h/(grid.rows+1)
			rowBg := bg
			if i == 0 {
				rowBg = blendBGR(bg, accent, 14)
			} else if i%2 == 0 {
				rowBg = blendBGR(bg, ink, 5)
			}
			detachedFill(mem, rowBg, 0, y, w, bottom-y)
			draw := func(l, r int, s string, color uintptr) {
				detachedText(mem, font, color, rect{int32(l), int32(y), int32(r), int32(bottom)}, s, dtCenter|dtVCenter|dtSingleLine)
			}
			var method gamePowerMethod
			title, note := "距离", "风力变角"
			if grid.cols == 10 {
				title = "1–10 ›"
				if grid.first != 0 {
					title = "‹ 11–20"
				}
			}
			if i > 0 {
				method = d.methods[d.offset+i-1]
				title = method.Label
				note = method.WindNote
			}
			draw(0, grid.label, title, ink)
			span := w - grid.label - grid.notes
			for j := 0; j < grid.cols; j++ {
				idx := j + grid.first
				l, right := grid.label+j*span/grid.cols, grid.label+(j+1)*span/grid.cols
				text, color := strconv.Itoa(idx+1), ink
				if (idx+1)%5 == 0 {
					detachedFill(mem, blendBGR(rowBg, accent, 11), l, y, right-l, bottom-y)
				}
				if i > 0 {
					text = "—"
					if idx < len(method.Powers) && method.Powers[idx] != "" {
						text = method.Powers[idx]
					} else {
						color = blendBGR(ink, bg, 50)
					}
				}
				draw(l, right, text, color)
			}
			if grid.notes != 0 {
				draw(w-grid.notes, w, note, ink)
			}
		}
		if grid.rows < len(d.methods) {
			top := d.offset * h / len(d.methods)
			detachedFill(mem, accent, w-3, top, 3, max(1, grid.rows*h/len(d.methods)))
		}
	}
	procBitBlt.Call(dc, uintptr(r.Left), uintptr(r.Top), uintptr(w), uintptr(h), mem, 0, 0, srcCopy)
}

func (f *detachedFrame) powerDockMessage(msg, wp, lp uintptr) bool {
	if msg != wmLButtonDown && msg != wmLButtonUp && msg != wmMouseWheel {
		return false
	}
	g := f.owner.frames[f.sessionID]
	if g == nil || f.pressed != "" {
		return false
	}
	pt := point{X: int32(int16(lp)), Y: int32(int16(lp >> 16))}
	if msg == wmMouseWheel {
		procScreenToClient.Call(f.hwnd, uintptr(unsafe.Pointer(&pt)))
	}
	r := f.dockRect()
	if pt.X < r.Left || pt.X >= r.Right || pt.Y < r.Top || pt.Y >= r.Bottom {
		return false
	}
	d := &g.power
	h := int(r.Bottom - r.Top)
	grid := d.grid(int(r.Right-r.Left), h, getDPI(f.hwnd))
	if msg == wmMouseWheel {
		delta := int16(wp >> 16)
		if delta == 0 {
			return true
		}
		step := 1
		if delta > 0 {
			step = -1
		}
		d.offset = max(0, min(len(d.methods)-grid.rows, d.offset+step))
	} else if msg == wmLButtonDown {
		if grid.cols == 10 && int(pt.Y-r.Top) < h/(grid.rows+1) {
			d.second = !d.second
		} else {
			return true
		}
	} else {
		f.restoreGameFocus()
		return true
	}
	procInvalidateRect.Call(f.hwnd, uintptr(unsafe.Pointer(&r)), 0)
	return true
}
