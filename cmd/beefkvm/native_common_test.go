package main

import (
	"strings"
	"testing"
)

func TestKeyToHID(t *testing.T) {
	cases := []struct {
		name     string
		vk, scan uint32
		ext      bool
		want     uint16
	}{
		{"A", 0x41, 0x1E, false, 4},
		{"Z", 0x5A, 0x2C, false, 29},
		{"1", 0x31, 0x02, false, 30},
		{"0", 0x30, 0x0B, false, 39},
		{"Enter", 0x0D, 0x1C, false, 40},
		{"KP Enter", 0x0D, 0x1C, true, 88},
		{"Esc", 0x1B, 0x01, false, 41},
		{"F1", 0x70, 0x3B, false, 58},
		{"F10", 0x79, 0x44, false, 67},
		{"F12", 0x7B, 0x58, false, 69},
		{"LCtrl", 0x11, 0x1D, false, 224},
		{"RCtrl", 0x11, 0x1D, true, 228},
		{"LAlt", 0x12, 0x38, false, 226},
		{"RAlt", 0x12, 0x38, true, 230},
		{"LShift", 0x10, 0x2A, false, 225},
		{"RShift", 0x10, 0x36, false, 229},
		{"Up", 0x26, 0x48, true, 82},
		{"KP8", 0x68, 0x48, false, 96},
		{"Delete", 0x2E, 0x53, true, 76},
		{"KP .", 0x6E, 0x53, false, 99},
		{"LWin", 0x5B, 0x5B, true, 227},
		{"NumLock (ext bit quirk)", 0x90, 0x45, true, 83},
		{"Pause", 0x13, 0x45, false, 72},
		{"PrintScreen", 0x2C, 0x37, true, 70},
		{"unknown", 0xFF, 0x7F, false, 0},
	}
	for _, c := range cases {
		if got := keyToHID(c.vk, c.scan, c.ext); got != c.want {
			t.Errorf("%s: keyToHID = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestTextToStrokes(t *testing.T) {
	s, skipped := textToStrokes("aB!\r\n€")
	want := []keyStroke{
		{4, true}, {4, false}, // a
		{hidLShift, true}, {5, true}, {5, false}, {hidLShift, false}, // B
		{hidLShift, true}, {30, true}, {30, false}, {hidLShift, false}, // !
		{40, true}, {40, false}, // \n (from \r\n)
	}
	if skipped != 1 {
		t.Errorf("skipped = %d, want 1 (euro sign)", skipped)
	}
	if len(s) != len(want) {
		t.Fatalf("got %d strokes, want %d: %v", len(s), len(want), s)
	}
	for i := range want {
		if s[i] != want[i] {
			t.Errorf("stroke %d = %v, want %v", i, s[i], want[i])
		}
	}
	// Every printable ASCII char must map.
	for r := rune(32); r < 127; r++ {
		if _, _, ok := charHID(r); !ok {
			t.Errorf("printable %q has no mapping", r)
		}
	}
}

func TestComboStrokes(t *testing.T) {
	s := comboStrokes(hidLCtrl, hidLAlt, 76)
	want := []keyStroke{{224, true}, {226, true}, {76, true}, {76, false}, {226, false}, {224, false}}
	for i := range want {
		if s[i] != want[i] {
			t.Fatalf("combo = %v", s)
		}
	}
}

func TestPlaceImage(t *testing.T) {
	// Fit: 800x600 into 1000x600 → pillarboxed 800x600 centred.
	if x, y, w, h := placeImage(1000, 600, 800, 600, true); x != 100 || y != 0 || w != 800 || h != 600 {
		t.Errorf("fit wide: %d,%d %dx%d", x, y, w, h)
	}
	// Fit: 1024x768 into 1000x1000 → 1000x750, letterboxed.
	if x, y, w, h := placeImage(1000, 1000, 1024, 768, true); x != 0 || y != 125 || w != 1000 || h != 750 {
		t.Errorf("fit tall: %d,%d %dx%d", x, y, w, h)
	}
	// Whole-number: 800x600 in 1700x1300 → 2x.
	if _, _, w, h := placeImage(1700, 1300, 800, 600, false); w != 1600 || h != 1200 {
		t.Errorf("integer 2x: %dx%d", w, h)
	}
	// Whole-number never below 1x, even if it overflows.
	if x, _, w, _ := placeImage(500, 400, 800, 600, false); w != 800 || x != -150 {
		t.Errorf("integer overflow: x=%d w=%d", x, w)
	}
	// Mapping back: centre of drawn image → centre of framebuffer.
	x, y, w, h := placeImage(1000, 1000, 1024, 768, true)
	if fx, fy := toFramebuffer(x+w/2, y+h/2, x, y, w, h, 1024, 768); fx != 512 || fy != 384 {
		t.Errorf("centre maps to %d,%d", fx, fy)
	}
	if fx, fy := toFramebuffer(-50, 5000, x, y, w, h, 1024, 768); fx != 0 || fy != 767 {
		t.Errorf("clamp: %d,%d", fx, fy)
	}
}

func TestRecentMedia(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 12; i++ {
		addRecentMedia(dir, `C:\iso\`+string(rune('a'+i))+".iso", "cd")
	}
	list := addRecentMedia(dir, `C:\ISO\C.ISO`, "usb") // case-insensitive de-dup moves it to the top
	if len(list) != maxRecentMedia || list[0].Kind != "usb" {
		t.Fatalf("list = %+v", list)
	}
	n := 0
	for _, r := range loadRecentMedia(dir) {
		if strings.EqualFold(r.Path, `C:\iso\c.iso`) {
			n++
		}
	}
	if n != 1 {
		t.Errorf("duplicate entries: %d", n)
	}
	if b, rw := splitMediaKind("floppy-rw"); b != "floppy" || !rw {
		t.Error("splitMediaKind")
	}
}

func TestFormatFingerprint(t *testing.T) {
	fp := strings.Repeat("ab", 32)
	got := formatFingerprint(fp)
	if strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, "AB:AB") || strings.Count(got, ":") != 30 {
		t.Errorf("formatFingerprint = %q", got)
	}
}
