//go:build !windows

package main

import "errors"

// No native picker outside Windows yet; the Media tab falls back to typing a
// path (files are still read straight from disk, never uploaded).
func pickerAvailable() bool { return false }

func pickMediaFile(kind, initialDir string) (string, error) {
	return "", errors.New("no native file dialog on this platform; type the path instead")
}
