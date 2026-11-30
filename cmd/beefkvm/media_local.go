package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zheng1/beefkvm/internal/vm"
)

// Local-file virtual media: images are opened in place on this PC and read
// sector by sector as the BMC asks for them. Nothing is uploaded or copied.

// mediaDialogText returns the dialog title and the GetOpenFileName-style
// filter ("label\x00pattern\x00...\x00\x00") for a media kind.
func mediaDialogText(kind string) (title, filter string) {
	switch kind {
	case "usb":
		return "Choose a USB disk image",
			"Disk images (*.img;*.ima;*.bin;*.raw;*.dd)\x00*.img;*.ima;*.bin;*.raw;*.dd\x00All files (*.*)\x00*.*\x00\x00"
	case "floppy":
		return "Choose a floppy image",
			"Floppy images (*.img;*.ima;*.flp;*.vfd)\x00*.img;*.ima;*.flp;*.vfd\x00All files (*.*)\x00*.*\x00\x00"
	default:
		return "Choose a CD/DVD image",
			"CD/DVD images (*.iso)\x00*.iso\x00All files (*.*)\x00*.*\x00\x00"
	}
}

// openLocalMedia validates path and opens it as the requested media kind.
func openLocalMedia(kind, path string, writable bool) (*vm.Media, error) {
	path = strings.Trim(strings.TrimSpace(path), `"`) // tolerate "Copy as path" quotes
	if path == "" {
		return nil, fmt.Errorf("choose a file first")
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("cannot open %s: %w", path, err)
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%s is a folder; choose an image file", path)
	}
	if st.Size() == 0 {
		return nil, fmt.Errorf("%s is empty", path)
	}
	switch kind {
	case "cd":
		return vm.OpenCD(path)
	case "usb":
		if writable {
			return vm.OpenUSB(path, false, 0)
		}
		return vm.OpenUSBReadOnly(path)
	case "floppy":
		return vm.OpenFloppy(path, writable)
	}
	return nil, fmt.Errorf("type must be cd, usb or floppy")
}

var (
	pickerMu sync.Mutex // one dialog at a time
	lastDir  string
)

// handleVMBrowse opens the native file dialog on this PC and returns the
// chosen path. Body: {"type":"cd|usb|floppy","initial_dir":"..."}.
// Response: {"path":"..."} or {"cancelled":true}.
func (b *bridge) handleVMBrowse(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Type       string `json:"type"`
		InitialDir string `json:"initial_dir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if !pickerAvailable() {
		http.Error(w, "no native file dialog on this platform", http.StatusNotImplemented)
		return
	}
	if !pickerMu.TryLock() {
		http.Error(w, "a file dialog is already open", http.StatusConflict)
		return
	}
	defer pickerMu.Unlock()
	dir := req.InitialDir
	if dir == "" {
		dir = lastDir
	}
	path, err := pickMediaFile(req.Type, dir)
	if err != nil {
		log.Printf("bridge: file dialog: %v", err)
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if path == "" {
		writeJSON(w, map[string]any{"cancelled": true})
		return
	}
	lastDir = filepath.Dir(path)
	writeJSON(w, map[string]any{"path": path})
}
