//go:build windows

package main

import (
	"errors"

	"golang.org/x/sys/windows"

	"github.com/cheetahrunout/cr-agent/internal/local"
)

// singleInstance takes a named mutex for the home folder, so two agents never share one store, one
// model folder and one machine key. running is true when another agent holds it: in the tray or in a window.
func singleInstance(home string) (release func(), running bool) {
	name, err := windows.UTF16PtrFromString(local.MutexName(home))
	if err != nil {
		return func() {}, false
	}
	h, err := windows.CreateMutex(nil, false, name)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if h != 0 {
			windows.CloseHandle(h)
		}
		return func() {}, true
	}
	if err != nil || h == 0 {
		return func() {}, false
	}
	return func() { windows.CloseHandle(h) }, false
}
