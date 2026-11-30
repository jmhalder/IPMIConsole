//go:build !windows

package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// No OS credential store is wired up outside Windows yet: passwords are
// typed at connect time and never saved.
var errNoCredStore = errors.New("no credential store on this platform")

func credStoreAvailable() bool                    { return false }
func credStoreName() string                       { return "" }
func credWrite(target, user, secret string) error { return errNoCredStore }
func credRead(target string) (string, error)      { return "", nil }
func credExists(target string) bool               { return false }
func credDelete(target string) error              { return nil }

func openAppWindow(url, dataDir string, w, h int) error {
	if os.Getenv("IPMICONSOLE_NO_WINDOW") != "" {
		log.Printf("window: %s", url)
		return nil
	}
	profileDir := filepath.Join(dataDir, "browser")
	for _, exe := range []string{"google-chrome", "chromium", "chromium-browser", "microsoft-edge"} {
		if p, err := exec.LookPath(exe); err == nil {
			cmd := exec.Command(p, "--app="+url, "--user-data-dir="+profileDir,
				"--no-first-run", fmt.Sprintf("--window-size=%d,%d", w, h))
			if cmd.Start() == nil {
				_ = cmd.Process.Release()
				return nil
			}
		}
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	cmd := exec.Command(opener, url)
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

func hideChildWindow(cmd *exec.Cmd) {}

func fatalDialog(format string, args ...any) { log.Fatalf(format, args...) }
