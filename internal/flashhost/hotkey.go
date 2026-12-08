package flashhost

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	HotkeyModCtrl  uint32 = 1 << 16
	HotkeyModAlt   uint32 = 1 << 17
	HotkeyModShift uint32 = 1 << 18

	HotkeyActionToggleGuides     uintptr = 1
	HotkeyActionToggleSpeed      uintptr = 2
	HotkeyActionPrevSession      uintptr = 3
	HotkeyActionNextSession      uintptr = 4
	HotkeyActionTogglePowerTable        uintptr = 5
	HotkeyActionSpeedPreset             uintptr = 6
	HotkeyActionPlaymodEmergencyReset   uintptr = 7
	HotkeyActionCloseActiveSession      uintptr = 8
	HotkeyActionReloadActiveSession     uintptr = 9
	HotkeyActionRestartActiveSession    uintptr = 10
	HotkeyActionReopenClosedSession     uintptr = 11
	HotkeyActionToggleMuteActiveSession uintptr = 12
	HotkeyActionToggleSidebar           uintptr = 13

	CycleSessionNext uintptr = 1
	CycleSessionPrev uintptr = 2

	vkTabKey   uint32 = 0x09
	vkPriorKey uint32 = 0x21 // PageUp
	vkNextKey  uint32 = 0x22 // PageDown
	vkF4Key    uint32 = 0x73 // F4
	vkF5Key    uint32 = 0x74 // F5
)

// HotkeyBindings packs user-configurable shortcuts forwarded from DirectNative Flash to the main shell.
type HotkeyBindings struct {
	ToggleGuides     uint32
	ToggleSpeed      uint32
	PrevSession      uint32
	NextSession      uint32
	TogglePowerTable uint32
	SpeedPresetMask  uint32 // bit i (0..8) enables Alt+(i+1) for speed preset slot i
}

// IsBuiltinCycleSessionKey matches standard browser tab-switching shortcuts:
//   - Ctrl+Tab / Ctrl+PageDown -> next logged-in account (+1)
//   - Ctrl+Shift+Tab / Ctrl+PageUp -> previous logged-in account (-1)
func IsBuiltinCycleSessionKey(vk uint32, ctrlDown, altDown, shiftDown bool) (delta int, ok bool) {
	if !ctrlDown || altDown {
		return 0, false
	}
	switch vk & 0xFFFF {
	case vkTabKey:
		if shiftDown {
			return -1, true
		}
		return 1, true
	case vkNextKey:
		if !shiftDown {
			return 1, true
		}
	case vkPriorKey:
		if !shiftDown {
			return -1, true
		}
	}
	return 0, false
}

// MatchBuiltinBrowserHotkey matches common unconfigurable mainstream browser shortcuts
// (checked after user-configured hotkeys so custom user bindings always take precedence):
//   - Ctrl+W / Ctrl+F4       -> close active account session
//   - Ctrl+Shift+T           -> reopen most recently closed account
//   - Ctrl+R / F5            -> reload active account session
//   - Ctrl+Shift+R / Ctrl+F5 -> hard restart active account process
//   - Ctrl+M                 -> toggle mute on active account
//   - Ctrl+B                 -> toggle sidebar collapsed state
func MatchBuiltinBrowserHotkey(vk uint32, ctrlDown, altDown, shiftDown bool) (action uintptr, ok bool) {
	if altDown {
		return 0, false
	}
	k := vk & 0xFFFF
	if ctrlDown && !shiftDown {
		switch k {
		case 'W', vkF4Key:
			return HotkeyActionCloseActiveSession, true
		case 'R':
			return HotkeyActionReloadActiveSession, true
		case vkF5Key:
			return HotkeyActionRestartActiveSession, true
		case 'M':
			return HotkeyActionToggleMuteActiveSession, true
		case 'B':
			return HotkeyActionToggleSidebar, true
		}
		return 0, false
	}
	if ctrlDown && shiftDown {
		switch k {
		case 'T':
			return HotkeyActionReopenClosedSession, true
		case 'R':
			return HotkeyActionRestartActiveSession, true
		}
		return 0, false
	}
	if !ctrlDown && !shiftDown && k == vkF5Key {
		return HotkeyActionReloadActiveSession, true
	}
	return 0, false
}

// NormalizeHotkey validates and normalizes a user-facing shortcut string (e.g. "Alt+G", "Ctrl+Shift+S", "F9", or "" to disable)
// into a canonical display string and a 32-bit packed representation (low 16 bits = Win32 VK, bits 16..18 = Ctrl/Alt/Shift).
// Plain single letters/digits without Ctrl/Alt are rejected so normal game typing/movement is never intercepted,
// and Ctrl+1..9 is reserved for multi-account session switching.
func NormalizeHotkey(raw string) (canonical string, packed uint32, err error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "none") || strings.EqualFold(s, "off") {
		return "", 0, nil
	}

	parts := strings.Split(s, "+")
	var ctrl, alt, shift bool
	var keyToken string
	for _, p := range parts {
		tok := strings.TrimSpace(p)
		if tok == "" {
			continue
		}
		switch strings.ToLower(tok) {
		case "ctrl", "control":
			ctrl = true
		case "alt", "menu":
			alt = true
		case "shift":
			shift = true
		default:
			if keyToken != "" {
				return "", 0, fmt.Errorf("快捷键格式无效: %q", raw)
			}
			keyToken = strings.ToUpper(tok)
		}
	}

	if keyToken == "" {
		return "", 0, fmt.Errorf("快捷键缺少主键: %q", raw)
	}

	var vk uint32
	var keyLabel string
	switch {
	case len(keyToken) == 1 && keyToken[0] >= 'A' && keyToken[0] <= 'Z':
		vk = uint32(keyToken[0])
		keyLabel = keyToken
	case len(keyToken) == 1 && keyToken[0] >= '0' && keyToken[0] <= '9':
		vk = uint32(keyToken[0])
		keyLabel = keyToken
	case strings.HasPrefix(keyToken, "F") && len(keyToken) >= 2 && len(keyToken) <= 3:
		fn, nErr := strconv.Atoi(keyToken[1:])
		if nErr != nil || fn < 1 || fn > 12 {
			return "", 0, fmt.Errorf("不支持的功能键: %q", keyToken)
		}
		vk = uint32(0x70 + fn - 1)
		keyLabel = fmt.Sprintf("F%d", fn)
	case keyToken == "TAB":
		vk, keyLabel = vkTabKey, "Tab"
	case keyToken == "PAGEUP" || keyToken == "PGUP" || keyToken == "PRIOR":
		vk, keyLabel = vkPriorKey, "PageUp"
	case keyToken == "PAGEDOWN" || keyToken == "PGDN" || keyToken == "NEXT":
		vk, keyLabel = vkNextKey, "PageDown"
	case keyToken == "LEFT" || keyToken == "ARROWLEFT":
		vk, keyLabel = 0x25, "Left"
	case keyToken == "UP" || keyToken == "ARROWUP":
		vk, keyLabel = 0x26, "Up"
	case keyToken == "RIGHT" || keyToken == "ARROWRIGHT":
		vk, keyLabel = 0x27, "Right"
	case keyToken == "DOWN" || keyToken == "ARROWDOWN":
		vk, keyLabel = 0x28, "Down"
	case keyToken == "[" || keyToken == "BRACKETLEFT":
		vk, keyLabel = 0xDB, "["
	case keyToken == "]" || keyToken == "BRACKETRIGHT":
		vk, keyLabel = 0xDD, "]"
	case keyToken == "-" || keyToken == "MINUS":
		vk, keyLabel = 0xBD, "-"
	case keyToken == "=" || keyToken == "EQUAL":
		vk, keyLabel = 0xBB, "="
	case keyToken == "`" || keyToken == "BACKQUOTE":
		vk, keyLabel = 0xC0, "`"
	default:
		return "", 0, fmt.Errorf("暂不支持按键 %q（支持 A-Z、0-9、F1-F12、方向键、PageUp/Down、[ ] 等）", keyToken)
	}

	isFnKey := vk >= 0x70 && vk <= 0x7B
	if !isFnKey && !ctrl && !alt {
		return "", 0, fmt.Errorf("该快捷键须搭配 Ctrl 或 Alt（如 Alt+%s）", keyLabel)
	}
	if ctrl && !alt && !shift && vk >= '1' && vk <= '9' {
		return "", 0, fmt.Errorf("Ctrl+%s 已固定用于多开账号切换", keyLabel)
	}
	if _, builtin := IsBuiltinCycleSessionKey(vk, ctrl, alt, shift); builtin {
		return "", 0, fmt.Errorf("该组合键已内置用于上/下一个账号页签切换")
	}

	var mods uint32
	var outParts []string
	if ctrl {
		mods |= HotkeyModCtrl
		outParts = append(outParts, "Ctrl")
	}
	if alt {
		mods |= HotkeyModAlt
		outParts = append(outParts, "Alt")
	}
	if shift {
		mods |= HotkeyModShift
		outParts = append(outParts, "Shift")
	}
	outParts = append(outParts, keyLabel)
	return strings.Join(outParts, "+"), mods | (vk & 0xFFFF), nil
}

// MatchPackedHotkey checks whether a Win32 virtual key and modifier state match a non-zero packed hotkey.
func MatchPackedHotkey(packed uint32, vk uint32, ctrlDown, altDown, shiftDown bool) bool {
	if packed == 0 {
		return false
	}
	wantVK := packed & 0xFFFF
	if (vk & 0xFFFF) != wantVK {
		return false
	}
	wantCtrl := (packed & HotkeyModCtrl) != 0
	wantAlt := (packed & HotkeyModAlt) != 0
	wantShift := (packed & HotkeyModShift) != 0
	return ctrlDown == wantCtrl && altDown == wantAlt && shiftDown == wantShift
}

// MatchSpeedPresetHotkey checks whether (vk, mods) matches an enabled Alt+1..9 speed preset slot (0..8).
// Only main keyboard digit keys '1'..'9' are matched so Windows Alt+Numpad input codes remain untouched.
func MatchSpeedPresetHotkey(mask uint32, vk uint32, ctrlDown, altDown, shiftDown bool) (slot int, ok bool) {
	if mask == 0 || ctrlDown || !altDown || shiftDown {
		return 0, false
	}
	k := vk & 0xFFFF
	if k < '1' || k > '9' {
		return 0, false
	}
	idx := int(k - '1')
	if (mask & (1 << uint(idx))) == 0 {
		return 0, false
	}
	return idx, true
}
