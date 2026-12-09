//go:build windows

package local

// The control channel on Windows (issue #7): a named pipe of this PC for one user and one state folder. cragent in a terminal
// reaches the agent in the tray or in another window through it; nothing the hub sends can open it.
//
//   - Its name carries the user's SID and the state folder's id, so two users, or two installs, never meet.
//   - Its only access entry is the user's own SID (D:P), with a medium mandatory label (no write up): a process at low
//     integrity, as the engine runs when the host chose that, cannot open it for writing, and an AppContainer process, as the
//     engine runs by default, has no entry at all.
//   - Remote clients are refused (PIPE_REJECT_REMOTE_CLIENTS), and the first instance is created with
//     FILE_FLAG_FIRST_PIPE_INSTANCE, so a program that took the name first makes Listen fail instead of sharing it.
//   - Each end asks Windows which process is at the other end and checks that it runs as the same user, at medium integrity
//     or above, outside an AppContainer: the client so that it never hands a token to a program squatting the name, the
//     server as SO_PEERCRED does on Linux. A token it may not open belongs to a process with more rights than the user's
//     own (an administrator's window of the same user): the access entry already let it in.
//
// The pipe uses overlapped I/O, so a read and a write can wait at once (the server reads the client's end while it answers),
// and deadlines and Close end a wait.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Path is the control pipe of a state folder, for the user running this process.
func Path(stateDir string) string {
	sid := "unknown"
	if u, err := windows.GetCurrentProcessToken().GetTokenUser(); err == nil {
		sid = u.User.Sid.String()
	}
	return `\\.\pipe\CRAgent-` + sid + `-` + InstanceID(stateDir)
}

// MutexName is the named mutex an agent holds for its state folder while it runs (single_windows.go takes it).
func MutexName(stateDir string) string { return `Local\CRAgent-` + InstanceID(stateDir) }

// Running reports whether an agent holds the mutex of this state folder in this Windows session: in the tray or in a window,
// of this version or an older one that has no control pipe.
func Running(stateDir string) bool {
	name, err := windows.UTF16PtrFromString(MutexName(stateDir))
	if err != nil {
		return false
	}
	h, err := windows.OpenMutex(windows.SYNCHRONIZE, false, name)
	if err == nil {
		windows.CloseHandle(h)
		return true
	}
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) // it exists, held by something we may not open
}

const (
	pipeBuffer = 64 << 10
	sddlLabel  = "S:(ML;;NW;;;ME)"
)

func pipeSD() (*windows.SECURITY_DESCRIPTOR, *windows.SECURITY_DESCRIPTOR, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, nil, err
	}
	dacl := "D:P(A;;GA;;;" + u.User.Sid.String() + ")"
	withLabel, err := windows.SecurityDescriptorFromString(dacl + sddlLabel)
	if err != nil {
		return nil, nil, err
	}
	plain, err := windows.SecurityDescriptorFromString(dacl)
	return withLabel, plain, err
}

type pipeListener struct {
	name    string
	name16  *uint16
	sd      *windows.SECURITY_DESCRIPTOR
	closeEv windows.Handle
	closed  atomic.Bool
	accept  *ioOp

	mu   sync.Mutex
	next windows.Handle // the instance the next client connects to
	once sync.Once
}

// Listen makes the control pipe of a state folder. It fails when another program holds the name.
func Listen(stateDir string) (net.Listener, error) {
	l := &pipeListener{name: Path(stateDir), accept: &ioOp{}}
	var err error
	if l.name16, err = windows.UTF16PtrFromString(l.name); err != nil {
		return nil, err
	}
	labelled, plain, err := pipeSD()
	if err != nil {
		return nil, err
	}
	l.sd = labelled
	h, err := l.instance(true)
	if err != nil && !errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_PIPE_BUSY) {
		l.sd = plain // a system that will not take the label: the access entry alone keeps others out
		h, err = l.instance(true)
	}
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PIPE_BUSY) {
			return nil, fmt.Errorf("another program holds the control pipe %s", l.name)
		}
		return nil, err
	}
	if l.closeEv, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	if l.accept.ev, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	l.next = h
	return l, nil
}

func (l *pipeListener) instance(first bool) (windows.Handle, error) {
	flags := uint32(windows.PIPE_ACCESS_DUPLEX | windows.FILE_FLAG_OVERLAPPED)
	if first {
		flags |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: l.sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	return windows.CreateNamedPipe(l.name16, flags,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		windows.PIPE_UNLIMITED_INSTANCES, pipeBuffer, pipeBuffer, 0, sa)
}

// Accept waits for the next client. Serve calls it from one goroutine.
func (l *pipeListener) Accept() (net.Conn, error) {
	for {
		if l.closed.Load() {
			return nil, net.ErrClosed
		}
		l.mu.Lock()
		h := l.next
		l.next = 0
		l.mu.Unlock()
		if h == 0 {
			var err error
			if h, err = l.instance(false); err != nil {
				return nil, err
			}
		}
		op := l.accept
		windows.ResetEvent(op.ev)
		op.ov = windows.Overlapped{HEvent: op.ev}
		err := windows.ConnectNamedPipe(h, &op.ov)
		if errors.Is(err, windows.ERROR_IO_PENDING) {
			r, _ := windows.WaitForMultipleObjects([]windows.Handle{op.ev, l.closeEv}, false, windows.INFINITE)
			if r != windows.WAIT_OBJECT_0 {
				windows.CancelIoEx(h, &op.ov)
			}
			var n uint32
			err = windows.GetOverlappedResult(h, &op.ov, &n, true)
		}
		if err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
			windows.CloseHandle(h)
			if l.closed.Load() {
				return nil, net.ErrClosed
			}
			continue // a client that came and went: wait for the next
		}
		// The next instance is made before this one is handed on, so a client never finds the name gone.
		if nh, err := l.instance(false); err == nil {
			l.mu.Lock()
			if l.closed.Load() {
				windows.CloseHandle(nh)
			} else {
				l.next = nh
			}
			l.mu.Unlock()
		}
		var pid uint32
		windows.GetNamedPipeClientProcessId(h, &pid)
		return newPipeConn(h, l.name, pid)
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() {
		l.closed.Store(true)
		windows.SetEvent(l.closeEv)
		l.mu.Lock()
		if l.next != 0 {
			windows.CloseHandle(l.next)
			l.next = 0
		}
		l.mu.Unlock()
	})
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr(l.name) }

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

// ioOp is one direction's overlapped structure and event. It lives on the heap, in its connection, for as long as the
// handle does: the kernel writes to it after the call that started the I/O has returned.
type ioOp struct {
	ov windows.Overlapped
	ev windows.Handle
}

type pipeConn struct {
	h       windows.Handle
	name    string
	pid     uint32 // the process at the other end
	closeEv windows.Handle
	closed  atomic.Bool
	once    sync.Once

	rmu, wmu sync.Mutex // one read and one write at a time
	rop, wop *ioOp

	dmu      sync.Mutex
	rdl, wdl time.Time
}

func newPipeConn(h windows.Handle, name string, pid uint32) (*pipeConn, error) {
	c := &pipeConn{h: h, name: name, pid: pid, rop: &ioOp{}, wop: &ioOp{}}
	var err error
	for _, p := range []*windows.Handle{&c.closeEv, &c.rop.ev, &c.wop.ev} {
		if *p, err = windows.CreateEvent(nil, 1, 0, nil); err != nil {
			c.release()
			return nil, err
		}
	}
	return c, nil
}

func (c *pipeConn) release() {
	for _, h := range []windows.Handle{c.h, c.closeEv, c.rop.ev, c.wop.ev} {
		if h != 0 {
			windows.CloseHandle(h)
		}
	}
}

// do runs one overlapped read or write to its end, a deadline, or Close.
func (c *pipeConn) do(op *ioOp, deadline time.Time, start func(*windows.Overlapped) error) (int, error) {
	if c.closed.Load() {
		return 0, net.ErrClosed
	}
	windows.ResetEvent(op.ev)
	op.ov = windows.Overlapped{HEvent: op.ev}
	if err := start(&op.ov); err != nil && !errors.Is(err, windows.ERROR_IO_PENDING) {
		return 0, err
	}
	timeout := uint32(windows.INFINITE)
	if !deadline.IsZero() {
		timeout = 0
		if d := time.Until(deadline); d > 0 {
			timeout = uint32(d.Milliseconds()) + 1
		}
	}
	r, _ := windows.WaitForMultipleObjects([]windows.Handle{op.ev, c.closeEv}, false, timeout)
	if r != windows.WAIT_OBJECT_0 {
		windows.CancelIoEx(c.h, &op.ov)
	}
	var n uint32
	err := windows.GetOverlappedResult(c.h, &op.ov, &n, true)
	switch {
	case err == nil:
		return int(n), nil // it finished before the cancel took
	case r == windows.WAIT_OBJECT_0+1:
		return int(n), net.ErrClosed
	case r == uint32(windows.WAIT_TIMEOUT):
		return int(n), os.ErrDeadlineExceeded
	}
	return int(n), err
}

func (c *pipeConn) Read(b []byte) (int, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	if len(b) == 0 {
		return 0, nil
	}
	c.dmu.Lock()
	dl := c.rdl
	c.dmu.Unlock()
	n, err := c.do(c.rop, dl, func(ov *windows.Overlapped) error { return windows.ReadFile(c.h, b, nil, ov) })
	if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) || errors.Is(err, windows.ERROR_NO_DATA) {
		return n, io.EOF
	}
	if errors.Is(err, windows.ERROR_MORE_DATA) {
		err = nil
	}
	return n, err
}

func (c *pipeConn) Write(b []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.dmu.Lock()
	dl := c.wdl
	c.dmu.Unlock()
	done := 0
	for done < len(b) {
		n, err := c.do(c.wop, dl, func(ov *windows.Overlapped) error { return windows.WriteFile(c.h, b[done:], nil, ov) })
		done += n
		if err != nil {
			if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_NO_DATA) {
				err = io.ErrClosedPipe
			}
			return done, err
		}
	}
	return done, nil
}

// Close ends the connection. Data already written stays readable by the other end: the handle is closed, not disconnected.
func (c *pipeConn) Close() error {
	c.once.Do(func() {
		c.closed.Store(true)
		windows.SetEvent(c.closeEv)
		c.rmu.Lock() // the reads and writes in flight end on closeEv
		c.wmu.Lock()
		c.release()
		c.wmu.Unlock()
		c.rmu.Unlock()
	})
	return nil
}

func (c *pipeConn) LocalAddr() net.Addr  { return pipeAddr(c.name) }
func (c *pipeConn) RemoteAddr() net.Addr { return pipeAddr(c.name) }

func (c *pipeConn) SetDeadline(t time.Time) error {
	c.dmu.Lock()
	c.rdl, c.wdl = t, t
	c.dmu.Unlock()
	return nil
}

func (c *pipeConn) SetReadDeadline(t time.Time) error {
	c.dmu.Lock()
	c.rdl = t
	c.dmu.Unlock()
	return nil
}

func (c *pipeConn) SetWriteDeadline(t time.Time) error {
	c.dmu.Lock()
	c.wdl = t
	c.dmu.Unlock()
	return nil
}

func dial(ctx context.Context, stateDir string) (net.Conn, error) {
	name := Path(stateDir)
	name16, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	var h windows.Handle
	for {
		h, err = windows.CreateFile(name16, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == nil {
			break
		}
		if !errors.Is(err, windows.ERROR_PIPE_BUSY) {
			if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
				return nil, errors.New("no control pipe: no agent of this version runs for this folder")
			}
			return nil, err
		}
		select { // every instance is busy for a moment: try again
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(h, &pid); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	if err := sameUser(pid); err != nil {
		windows.CloseHandle(h)
		return nil, fmt.Errorf("the program holding the control pipe is not CR Agent of this user: %w", err)
	}
	return newPipeConn(h, name, pid)
}

// peerIsMe checks the client of a server connection.
func peerIsMe(c net.Conn) error {
	pc, ok := c.(*pipeConn)
	if !ok {
		return errors.New("not a pipe connection")
	}
	return sameUser(pc.pid)
}

const (
	tokenIsAppContainer = 29
	mediumRID           = 0x2000
)

// sameUser checks that a process runs as this process's user, at medium integrity or above, and outside an AppContainer.
func sameUser(pid uint32) error {
	if pid == 0 {
		return errors.New("no process at the other end")
	}
	ph, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil // a process with more rights than this user's: the pipe's access entry already let it in
		}
		return err
	}
	defer windows.CloseHandle(ph)
	var tok windows.Token
	if err := windows.OpenProcessToken(ph, windows.TOKEN_QUERY, &tok); err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return nil
		}
		return err
	}
	defer tok.Close()
	them, err := tok.GetTokenUser()
	if err != nil {
		return err
	}
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if !them.User.Sid.Equals(me.User.Sid) {
		return errors.New("it runs as another user")
	}
	var buf [64]byte
	var n uint32
	if err := windows.GetTokenInformation(tok, windows.TokenIntegrityLevel, &buf[0], uint32(len(buf)), &n); err != nil {
		return err
	}
	label := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0]))
	sid := label.Label.Sid
	if c := sid.SubAuthorityCount(); c == 0 || sid.SubAuthority(uint32(c)-1) < mediumRID {
		return errors.New("it runs at low integrity")
	}
	var appc uint32
	if err := windows.GetTokenInformation(tok, tokenIsAppContainer, (*byte)(unsafe.Pointer(&appc)), 4, &n); err == nil && appc != 0 {
		return errors.New("it runs in an AppContainer")
	}
	return nil
}
