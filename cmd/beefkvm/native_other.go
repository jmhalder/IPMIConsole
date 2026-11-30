//go:build !windows

package main

// The native UI is Windows-only; other platforms use the browser UI.

func nativeUIAvailable() bool { return false }

func runNativeManager() { runLauncher() }

func runNativeConsole(b *bridge) { panic("native console is Windows-only") }
