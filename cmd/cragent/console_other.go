//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
)

// attachConsole: outside Windows a program keeps the terminal it was started in.
func attachConsole() {}

// consoleSignals: outside Windows the signals arrive through os/signal alone.
func consoleSignals() <-chan os.Signal { return nil }

// isConsole reports whether f is a terminal.
func isConsole(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// consoleKeys: the window's single keys are Windows only.
func consoleKeys() <-chan rune { return nil }

// readSecret: a token comes from stdin outside Windows (echo hf_... | cragent hf-token).
func readSecret(string) (string, error) {
	return "", errors.New("pipe the token in: echo hf_... | cragent hf-token")
}

// closeTrayWindow: there is no tray outside Windows.
func closeTrayWindow(string) bool { return false }

// autostart: Windows only.
func autostart(string, bool, bool) int {
	fmt.Println("--autostart is for Windows: a container starts with Docker.")
	return 1
}
