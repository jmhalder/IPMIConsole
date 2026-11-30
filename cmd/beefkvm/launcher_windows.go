//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

// ---- Windows Credential Manager (generic credentials) ----
//
// Saved passwords appear in Control Panel → Credential Manager → Windows
// Credentials as "IPMIConsole/<id>/bmc" (and ".../ipmi"). They are protected
// by your Windows login (DPAPI) and never written to connections.json.

var (
	modAdvapi32     = syscall.NewLazyDLL("advapi32.dll")
	procCredWriteW  = modAdvapi32.NewProc("CredWriteW")
	procCredReadW   = modAdvapi32.NewProc("CredReadW")
	procCredDeleteW = modAdvapi32.NewProc("CredDeleteW")
	procCredFree    = modAdvapi32.NewProc("CredFree")

	modUser32       = syscall.NewLazyDLL("user32.dll")
	procMessageBoxW = modUser32.NewProc("MessageBoxW")
)

const (
	credTypeGeneric         = 1
	credPersistLocalMachine = 2
	errorNotFound           = 1168
)

// credentialW mirrors CREDENTIALW; Go's natural alignment matches the C
// layout on both 386 and amd64/arm64.
type credentialW struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        syscall.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         uintptr
	TargetAlias        *uint16
	UserName           *uint16
}

func credStoreAvailable() bool { return procCredWriteW.Find() == nil }
func credStoreName() string    { return "Windows Credential Manager" }

func credWrite(target, user, secret string) error {
	t, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	u, err := syscall.UTF16PtrFromString(user)
	if err != nil {
		return err
	}
	c, _ := syscall.UTF16PtrFromString("IPMI Console saved password")
	blob := []byte(secret)
	cred := credentialW{
		Type:               credTypeGeneric,
		TargetName:         t,
		Comment:            c,
		CredentialBlobSize: uint32(len(blob)),
		Persist:            credPersistLocalMachine,
		UserName:           u,
	}
	if len(blob) > 0 {
		cred.CredentialBlob = &blob[0]
	}
	r, _, e := procCredWriteW.Call(uintptr(unsafe.Pointer(&cred)), 0)
	if r == 0 {
		return fmt.Errorf("CredWrite: %w", e)
	}
	return nil
}

func credRead(target string) (string, error) {
	t, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return "", err
	}
	var pcred *credentialW
	r, _, e := procCredReadW.Call(uintptr(unsafe.Pointer(t)), credTypeGeneric, 0, uintptr(unsafe.Pointer(&pcred)))
	if r == 0 {
		if errno, ok := e.(syscall.Errno); ok && errno == errorNotFound {
			return "", nil
		}
		return "", fmt.Errorf("CredRead: %w", e)
	}
	defer procCredFree.Call(uintptr(unsafe.Pointer(pcred)))
	if pcred.CredentialBlobSize == 0 || pcred.CredentialBlob == nil {
		return "", nil
	}
	return string(unsafe.Slice(pcred.CredentialBlob, pcred.CredentialBlobSize)), nil
}

func credExists(target string) bool {
	s, err := credRead(target)
	return err == nil && s != ""
}

func credDelete(target string) error {
	t, err := syscall.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	r, _, e := procCredDeleteW.Call(uintptr(unsafe.Pointer(t)), credTypeGeneric, 0)
	if r == 0 {
		if errno, ok := e.(syscall.Errno); ok && errno == errorNotFound {
			return nil
		}
		return fmt.Errorf("CredDelete: %w", e)
	}
	return nil
}

// ---- windows ----

// openAppWindow shows url in a chromeless Edge (or Chrome) "app" window that
// uses a private browser profile under the data folder, so it doesn't touch
// your normal browser tabs, extensions or history. Falls back to the default
// browser if neither is installed.
func openAppWindow(url, dataDir string, w, h int) error {
	profileDir := filepath.Join(dataDir, "browser")
	for _, exe := range browserCandidates() {
		if _, err := os.Stat(exe); err != nil {
			continue
		}
		cmd := exec.Command(exe,
			"--app="+url,
			"--user-data-dir="+profileDir,
			"--no-first-run",
			"--no-default-browser-check",
			"--disable-features=Translate",
			fmt.Sprintf("--window-size=%d,%d", w, h),
		)
		if err := cmd.Start(); err == nil {
			_ = cmd.Process.Release()
			return nil
		}
	}
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

func browserCandidates() []string {
	var out []string
	for _, env := range []string{"ProgramFiles(x86)", "ProgramFiles", "LOCALAPPDATA"} {
		base := os.Getenv(env)
		if base == "" {
			continue
		}
		out = append(out,
			filepath.Join(base, `Microsoft\Edge\Application\msedge.exe`),
		)
	}
	for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LOCALAPPDATA"} {
		base := os.Getenv(env)
		if base == "" {
			continue
		}
		out = append(out, filepath.Join(base, `Google\Chrome\Application\chrome.exe`))
	}
	return out
}

// hideChildWindow keeps console-mode children from flashing a console window
// (matters if the exe was built without -H=windowsgui).
func hideChildWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}

// fatalDialog reports a startup failure. A GUI-subsystem exe has no console,
// so a message box is the only way the user would see it.
func fatalDialog(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	m, _ := syscall.UTF16PtrFromString(msg)
	t, _ := syscall.UTF16PtrFromString("IPMI Console")
	const mbIconError = 0x10
	procMessageBoxW.Call(0, uintptr(unsafe.Pointer(m)), uintptr(unsafe.Pointer(t)), mbIconError)
	os.Exit(1)
}
