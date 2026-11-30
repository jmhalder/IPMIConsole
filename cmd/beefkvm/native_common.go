package main

// Platform-neutral logic for the native console: keyboard mapping, clipboard
// typing, image placement, macros and the recent-media list. Kept free of
// Win32 calls so it is unit-tested on every platform.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// PC scan code (set 1, as Windows reports it in WM_KEYDOWN lParam bits 16-23
// and KBDLLHOOKSTRUCT.scanCode) → USB HID keyboard usage, which is what the
// BMC expects. Scan codes are layout-independent, like the browser's
// KeyboardEvent.code the web console used: the BMC applies its own keymap.
var scanHID = map[uint32]uint16{
	0x01: 41,                                                                                           // Esc
	0x02: 30, 0x03: 31, 0x04: 32, 0x05: 33, 0x06: 34, 0x07: 35, 0x08: 36, 0x09: 37, 0x0A: 38, 0x0B: 39, // 1..0
	0x0C: 45, 0x0D: 46, 0x0E: 42, 0x0F: 43, // - = Backspace Tab
	0x10: 20, 0x11: 26, 0x12: 8, 0x13: 21, 0x14: 23, 0x15: 28, 0x16: 24, 0x17: 12, 0x18: 18, 0x19: 19, // Q..P
	0x1A: 47, 0x1B: 48, 0x1C: 40, 0x1D: 224, // [ ] Enter LCtrl
	0x1E: 4, 0x1F: 22, 0x20: 7, 0x21: 9, 0x22: 10, 0x23: 11, 0x24: 13, 0x25: 14, 0x26: 15, // A..L
	0x27: 51, 0x28: 52, 0x29: 53, 0x2A: 225, 0x2B: 49, // ; ' ` LShift backslash
	0x2C: 29, 0x2D: 27, 0x2E: 6, 0x2F: 25, 0x30: 5, 0x31: 17, 0x32: 16, // Z..M
	0x33: 54, 0x34: 55, 0x35: 56, 0x36: 229, 0x37: 85, 0x38: 226, 0x39: 44, 0x3A: 57, // , . / RShift KP* LAlt Space Caps
	0x3B: 58, 0x3C: 59, 0x3D: 60, 0x3E: 61, 0x3F: 62, 0x40: 63, 0x41: 64, 0x42: 65, 0x43: 66, 0x44: 67, // F1..F10
	0x45: 83, 0x46: 71, // NumLock ScrollLock
	0x47: 95, 0x48: 96, 0x49: 97, 0x4A: 86, 0x4B: 92, 0x4C: 93, 0x4D: 94, 0x4E: 87, // KP 7 8 9 - 4 5 6 +
	0x4F: 89, 0x50: 90, 0x51: 91, 0x52: 98, 0x53: 99, // KP 1 2 3 0 .
	0x56: 100, 0x57: 68, 0x58: 69, // non-US backslash, F11, F12
	0x64: 104, 0x65: 105, 0x66: 106, 0x67: 107, 0x68: 108, 0x69: 109, 0x6A: 110, 0x6B: 111, 0x6C: 112, 0x6D: 113, 0x6E: 114, // F13..F23
	0x70: 136, 0x73: 135, 0x79: 138, 0x7B: 139, 0x7D: 137, // Japanese keys
}

// Extended (E0-prefixed) scan codes.
var scanHIDExt = map[uint32]uint16{
	0x1C: 88,                                                                       // KP Enter
	0x1D: 228,                                                                      // RCtrl
	0x35: 84,                                                                       // KP /
	0x37: 70,                                                                       // Print Screen
	0x38: 230,                                                                      // RAlt / AltGr
	0x46: 72,                                                                       // Ctrl+Break → Pause
	0x47: 74, 0x48: 82, 0x49: 75, 0x4B: 80, 0x4D: 79, 0x4F: 77, 0x50: 81, 0x51: 78, // Home Up PgUp Left Right End Down PgDn
	0x52: 73, 0x53: 76, // Insert Delete
	0x5B: 227, 0x5C: 231, 0x5D: 101, // LWin RWin Menu
	0x5E: 102, // Power
}

// Windows virtual keys whose scan codes are ambiguous.
const (
	vkCodePause    = 0x13
	vkCodeSnapshot = 0x2C
	vkCodeNumLock  = 0x90
)

// keyToHID maps a Windows key event to a HID usage (0 = unmapped).
func keyToHID(vk, scan uint32, extended bool) uint16 {
	switch vk {
	case vkCodePause:
		return 72
	case vkCodeNumLock: // Windows reports NumLock as scan 0x45 *with* the extended bit
		return 83
	case vkCodeSnapshot:
		return 70
	}
	if extended {
		return scanHIDExt[scan]
	}
	return scanHID[scan]
}

const (
	hidLCtrl  = 224
	hidLShift = 225
	hidLAlt   = 226
	hidLGui   = 227
)

// keyStroke is one press or release for typed text and macros.
type keyStroke struct {
	HID     uint16
	Pressed bool
}

// charHID maps a character to its US-layout HID usage and shift state,
// matching the web console's paste (and the Avocent client).
func charHID(r rune) (hid uint16, shift bool, ok bool) {
	switch {
	case r >= 'a' && r <= 'z':
		return uint16(4 + r - 'a'), false, true
	case r >= 'A' && r <= 'Z':
		return uint16(4 + r - 'A'), true, true
	case r >= '1' && r <= '9':
		return uint16(30 + r - '1'), false, true
	case r == '0':
		return 39, false, true
	}
	unshifted := map[rune]uint16{' ': 44, '\n': 40, '\t': 43, '-': 45, '=': 46, '[': 47, ']': 48,
		'\\': 49, ';': 51, '\'': 52, '`': 53, ',': 54, '.': 55, '/': 56}
	if h, ok := unshifted[r]; ok {
		return h, false, true
	}
	shifted := map[rune]uint16{'!': 30, '@': 31, '#': 32, '$': 33, '%': 34, '^': 35, '&': 36,
		'*': 37, '(': 38, ')': 39, '_': 45, '+': 46, '{': 47, '}': 48, '|': 49, ':': 51,
		'"': 52, '~': 53, '<': 54, '>': 55, '?': 56}
	if h, ok := shifted[r]; ok {
		return h, true, true
	}
	return 0, false, false
}

// textToStrokes converts text into press/release events. Characters not on
// the US layout are skipped and counted.
func textToStrokes(text string) (strokes []keyStroke, skipped int) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	for _, r := range text {
		if r == '\r' {
			continue
		}
		hid, shift, ok := charHID(r)
		if !ok {
			skipped++
			continue
		}
		if shift {
			strokes = append(strokes, keyStroke{hidLShift, true})
		}
		strokes = append(strokes, keyStroke{hid, true}, keyStroke{hid, false})
		if shift {
			strokes = append(strokes, keyStroke{hidLShift, false})
		}
	}
	return strokes, skipped
}

// comboStrokes presses keys in order and releases them in reverse.
func comboStrokes(keys ...uint16) []keyStroke {
	var s []keyStroke
	for _, k := range keys {
		s = append(s, keyStroke{k, true})
	}
	for i := len(keys) - 1; i >= 0; i-- {
		s = append(s, keyStroke{keys[i], false})
	}
	return s
}

// keyMacro is a Keyboard-menu entry.
type keyMacro struct {
	Label string
	Keys  []uint16
}

var keyMacros = []keyMacro{
	{"Ctrl+Alt+Del", []uint16{hidLCtrl, hidLAlt, 76}},
	{"Alt+Tab", []uint16{hidLAlt, 43}},
	{"Alt+F4", []uint16{hidLAlt, 61}},
	{"Windows key", []uint16{hidLGui}},
	{"Ctrl+Esc", []uint16{hidLCtrl, 41}},
	{"Print Screen", []uint16{70}},
	{"Ctrl+Alt+Backspace", []uint16{hidLCtrl, hidLAlt, 42}},
	{"Ctrl+Alt+F1", []uint16{hidLCtrl, hidLAlt, 58}},
	{"Ctrl+Alt+F2", []uint16{hidLCtrl, hidLAlt, 59}},
	{"Ctrl+Alt+F3", []uint16{hidLCtrl, hidLAlt, 60}},
	{"Ctrl+Alt+F4", []uint16{hidLCtrl, hidLAlt, 61}},
	{"Ctrl+Alt+F5", []uint16{hidLCtrl, hidLAlt, 62}},
	{"Ctrl+Alt+F6", []uint16{hidLCtrl, hidLAlt, 63}},
	{"Ctrl+Alt+F7", []uint16{hidLCtrl, hidLAlt, 64}},
}

// placeImage returns where an fbW×fbH image is drawn inside an areaW×areaH
// area (offsets relative to the area). fit = largest aspect-preserving size;
// otherwise the largest whole-number scale ≥1 (sharp pixels), centred, which
// may overflow a too-small area.
func placeImage(areaW, areaH, fbW, fbH int, fit bool) (x, y, w, h int) {
	if fbW <= 0 || fbH <= 0 || areaW <= 0 || areaH <= 0 {
		return 0, 0, 0, 0
	}
	if fit {
		// Compare areaW/fbW with areaH/fbH without floating point.
		if areaW*fbH <= areaH*fbW {
			w = areaW
			h = fbH * areaW / fbW
		} else {
			h = areaH
			w = fbW * areaH / fbH
		}
	} else {
		s := areaW / fbW
		if t := areaH / fbH; t < s {
			s = t
		}
		if s < 1 {
			s = 1
		}
		w, h = fbW*s, fbH*s
	}
	return (areaW - w) / 2, (areaH - h) / 2, w, h
}

// toFramebuffer maps a point inside the drawn image to framebuffer pixels,
// clamped to the image.
func toFramebuffer(px, py, dx, dy, dw, dh, fbW, fbH int) (int, int) {
	if dw <= 0 || dh <= 0 {
		return 0, 0
	}
	x := (px - dx) * fbW / dw
	y := (py - dy) * fbH / dh
	return clampInt(x, 0, fbW-1), clampInt(y, 0, fbH-1)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// recentMedia is one remembered image, shared by all connections.
type recentMedia struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // cd | usb | usb-rw | floppy | floppy-rw
}

const maxRecentMedia = 8

func recentMediaPath(dataDir string) string { return filepath.Join(dataDir, "recent-media.json") }

func loadRecentMedia(dataDir string) []recentMedia {
	b, err := os.ReadFile(recentMediaPath(dataDir))
	if err != nil {
		return nil
	}
	var list []recentMedia
	if json.Unmarshal(b, &list) != nil {
		return nil
	}
	if len(list) > maxRecentMedia {
		list = list[:maxRecentMedia]
	}
	return list
}

func addRecentMedia(dataDir, path, kind string) []recentMedia {
	list := []recentMedia{{Path: path, Kind: kind}}
	for _, r := range loadRecentMedia(dataDir) {
		if !strings.EqualFold(r.Path, path) {
			list = append(list, r)
		}
	}
	if len(list) > maxRecentMedia {
		list = list[:maxRecentMedia]
	}
	if b, err := json.MarshalIndent(list, "", "  "); err == nil {
		_ = os.MkdirAll(dataDir, 0o700)
		tmp := recentMediaPath(dataDir) + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			_ = os.Rename(tmp, recentMediaPath(dataDir))
		}
	}
	return list
}

// mediaKindLabel names a media kind for menus and the status bar.
func mediaKindLabel(kind string) string {
	switch kind {
	case "usb":
		return "USB (read-only)"
	case "usb-rw":
		return "USB (writable)"
	case "floppy":
		return "Floppy (read-only)"
	case "floppy-rw":
		return "Floppy (writable)"
	}
	return "CD/DVD"
}

// splitMediaKind turns "usb-rw" into ("usb", true).
func splitMediaKind(kind string) (base string, writable bool) {
	if strings.HasSuffix(kind, "-rw") {
		return strings.TrimSuffix(kind, "-rw"), true
	}
	return kind, false
}

// formatFingerprint renders a hex SHA-256 as colon-separated pairs in two
// lines of 16, for confirmation dialogs.
func formatFingerprint(fp string) string {
	fp = strings.ToUpper(fp)
	var pairs []string
	for i := 0; i+2 <= len(fp); i += 2 {
		pairs = append(pairs, fp[i:i+2])
	}
	if len(pairs) <= 16 {
		return strings.Join(pairs, ":")
	}
	return strings.Join(pairs[:16], ":") + "\n" + strings.Join(pairs[16:], ":")
}
