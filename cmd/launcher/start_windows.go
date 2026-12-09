//go:build windows

package main

import (
	"os"

	"golang.org/x/sys/windows"

	"github.com/cheetahrunout/cr-agent/internal/launch"
)

// startAgent starts the agent in a Job Object (launch.StartJob): ending the launcher, or failing the health gate, ends the
// agent and everything it started.
func startAgent(exe string, args []string) (launch.Proc, error) {
	return launch.StartJob(exe, args, nil, os.Stdout, os.Stderr)
}

// notify shows the host a plain message box. The launcher stays small: no dialog library.
func notify(text string) {
	t, err1 := windows.UTF16PtrFromString(text)
	c, err2 := windows.UTF16PtrFromString("CR Agent")
	if err1 == nil && err2 == nil {
		windows.MessageBox(0, t, c, windows.MB_OK|windows.MB_ICONWARNING)
	}
}
