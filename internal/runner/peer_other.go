//go:build !linux

package runner

import (
	"errors"
	"net"
)

// PeerCred is Linux only.
func PeerCred(net.Conn) (pid int32, uid uint32, err error) {
	return 0, 0, errors.New("peer credentials: Linux only")
}

// PeerSameUser is Linux only: elsewhere no peer is accepted.
func PeerSameUser(net.Conn) error { return errors.New("peer credentials: Linux only") }
