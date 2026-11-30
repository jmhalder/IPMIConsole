package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenLocalMedia(t *testing.T) {
	dir := t.TempDir()
	iso := filepath.Join(dir, "disk.iso")
	if err := os.WriteFile(iso, make([]byte, 2048*10), 0o644); err != nil {
		t.Fatal(err)
	}
	m, err := openLocalMedia("cd", `"`+iso+`"`, false) // "Copy as path" quotes are tolerated
	if err != nil {
		t.Fatalf("cd: %v", err)
	}
	if m.Blocks() != 10 || m.BlockSize() != 2048 {
		t.Errorf("cd geometry %d x %d", m.Blocks(), m.BlockSize())
	}
	m.Close()

	img := filepath.Join(dir, "stick.img")
	os.WriteFile(img, make([]byte, 512*8), 0o444) // read-only file on disk
	if m, err := openLocalMedia("usb", img, false); err != nil {
		t.Fatalf("read-only usb on a read-only file should open: %v", err)
	} else {
		m.Close()
	}

	empty := filepath.Join(dir, "empty.img")
	os.WriteFile(empty, nil, 0o644)
	for name, c := range map[string]struct{ kind, path string }{
		"empty path": {"cd", ""},
		"folder":     {"cd", dir},
		"empty file": {"floppy", empty},
		"missing":    {"cd", filepath.Join(dir, "nope.iso")},
		"bad kind":   {"tape", iso},
	} {
		if _, err := openLocalMedia(c.kind, c.path, false); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	_, err = openLocalMedia("cd", dir, false)
	if err == nil || !strings.Contains(err.Error(), "folder") {
		t.Errorf("folder error should say so, got %v", err)
	}
}
