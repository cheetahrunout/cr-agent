//go:build linux

package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// singleInstance takes an exclusive lock on <home>/agent.lock, so two agents never share one state folder, one model folder
// and one machine key (two containers given the same state volume, or a cragent run by hand beside the service). The kernel
// drops the lock when the process ends, however it ends. running is true when another agent holds it.
func singleInstance(home string) (release func(), running bool) {
	f, err := os.OpenFile(filepath.Join(home, "agent.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}, false
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		return func() {}, err == unix.EWOULDBLOCK
	}
	return func() { f.Close() }, false
}
