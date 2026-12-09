//go:build !windows

package local

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
)

// Path is the control socket of a state folder.
func Path(stateDir string) string { return filepath.Join(stateDir, SocketName) }

// Listen makes the socket: the state folder is made private (0700), a stale socket of that name goes, the new one is 0600.
func Listen(stateDir string) (net.Listener, error) {
	if err := os.Chmod(stateDir, 0o700); err != nil {
		return nil, err
	}
	path := Path(stateDir)
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		os.Remove(path)
	}
	ln, err := listenPrivate(path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func dial(ctx context.Context, stateDir string) (net.Conn, error) {
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", Path(stateDir))
	if err != nil {
		return nil, fmt.Errorf("nothing answers on %s: is the agent running in this container? (%w)", Path(stateDir), err)
	}
	return c, nil
}

// Running reports whether an agent answers on the state folder's control socket.
func Running(stateDir string) bool {
	c, err := net.Dial("unix", Path(stateDir))
	if err != nil {
		return false
	}
	c.Close()
	return true
}
