//go:build !linux && !windows

package local

import (
	"errors"
	"net"
)

func listenPrivate(path string) (net.Listener, error) { return net.Listen("unix", path) }

// peerIsMe: the control socket answers only on Linux, where the kernel says who connected.
func peerIsMe(net.Conn) error {
	return errors.New("the control socket is for the Linux container only")
}
