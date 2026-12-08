//go:build linux

package local

import (
	"net"
	"syscall"

	"github.com/cheetahrunout/cr-agent/internal/runner"
)

// listenPrivate makes the socket with no permission for anyone but its owner from the first moment (umask 0177), before
// the chmod that follows.
func listenPrivate(path string) (net.Listener, error) {
	old := syscall.Umask(0o177)
	defer syscall.Umask(old)
	return net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
}

// peerIsMe: the kernel's word (SO_PEERCRED) that the client runs as this agent's own user, as `docker exec` into the
// agent's container does by default.
func peerIsMe(c net.Conn) error { return runner.PeerSameUser(c) }
