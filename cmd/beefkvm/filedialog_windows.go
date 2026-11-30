//go:build windows

package main

import (
	"errors"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// Native "Open file" dialog (comdlg32 GetOpenFileNameW), so virtual media is
// chosen with the normal Windows picker and then read straight from disk.
// A browser file input can't do this: it hides the real path, which is why
// upstream beefkvm had to upload (copy) the whole image first.

var (
	modComdlg32              = syscall.NewLazyDLL("comdlg32.dll")
	procGetOpenFileNameW     = modComdlg32.NewProc("GetOpenFileNameW")
	procCommDlgExtendedError = modComdlg32.NewProc("CommDlgExtendedError")
	procGetForegroundWindow  = modUser32.NewProc("GetForegroundWindow")
)

// openFileNameW mirrors OPENFILENAMEW. Go's natural alignment reproduces the
// C layout (including padding after the uint32 fields) on 386 and amd64.
type openFileNameW struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

const (
	ofnHideReadOnly    = 0x00000004
	ofnNoChangeDir     = 0x00000008
	ofnPathMustExist   = 0x00000800
	ofnFileMustExist   = 0x00001000
	ofnExplorer        = 0x00080000
	ofnForceShowHidden = 0x10000000
)

func pickerAvailable() bool { return procGetOpenFileNameW.Find() == nil }

// pickMediaFile shows the dialog for the given media kind ("cd", "usb",
// "floppy"), starting in initialDir if set. It returns ("", nil) when the
// user cancels.
func pickMediaFile(kind, initialDir string) (string, error) {
	title, filter := mediaDialogText(kind)

	// The dialog must run on one OS thread for its whole life.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	buf := make([]uint16, 32768) // long-path friendly
	filt := utf16.Encode([]rune(filter))
	ttl, _ := syscall.UTF16PtrFromString(title)
	ofn := openFileNameW{
		hwndOwner:    foregroundWindow(), // the console window: dialog stays on top of it
		lpstrFilter:  &filt[0],
		nFilterIndex: 1,
		lpstrFile:    &buf[0],
		nMaxFile:     uint32(len(buf)),
		lpstrTitle:   ttl,
		flags:        ofnExplorer | ofnFileMustExist | ofnPathMustExist | ofnHideReadOnly | ofnNoChangeDir | ofnForceShowHidden,
	}
	ofn.lStructSize = uint32(unsafe.Sizeof(ofn))
	if initialDir != "" {
		if d, err := syscall.UTF16PtrFromString(filepath.Clean(initialDir)); err == nil {
			ofn.lpstrInitialDir = d
		}
	}
	r, _, _ := procGetOpenFileNameW.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		code, _, _ := procCommDlgExtendedError.Call()
		if code == 0 {
			return "", nil // cancelled
		}
		return "", errors.New("file dialog failed (CommDlgExtendedError " + strconv.Itoa(int(code)) + ")")
	}
	return syscall.UTF16ToString(buf), nil
}

func foregroundWindow() uintptr {
	h, _, _ := procGetForegroundWindow.Call()
	return h
}
