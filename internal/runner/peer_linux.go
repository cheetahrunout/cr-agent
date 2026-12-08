//go:build linux

package runner

import (
	"errors"
	"fmt"
	"net"
	"os"

	"golang.org/x/sys/unix"
)

// PeerCred is who holds the other end of a Unix socket, as the kernel says (SO_PEERCRED). Pid is in the reader's own process
// namespace: 0 when the peer runs in another container's.
func PeerCred(c net.Conn) (pid int32, uid uint32, err error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, 0, errors.New("not a Unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var cred *unix.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) { cred, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }); err != nil {
		return 0, 0, err
	}
	if cerr != nil {
		return 0, 0, cerr
	}
	return cred.Pid, cred.Uid, nil
}

// PeerSameUser accepts a peer that runs as this process's own user id: both services of the compose file run as the one
// fixed non-root user.
func PeerSameUser(c net.Conn) error {
	_, uid, err := PeerCred(c)
	if err != nil {
		return err
	}
	if want := uint32(os.Getuid()); uid != want {
		return fmt.Errorf("peer user %d, want %d", uid, want)
	}
	return nil
}
