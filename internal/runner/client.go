package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// Client is the agent's side. Everything it reads comes from the engine container and is treated as untrusted: frames are
// bounded and typed, JSON is strict, and a frame out of order ends the connection, which stops the process.
type Client struct {
	// Socket is the runner's socket (<socket folder>/runner.sock).
	Socket string
	// CheckPeer checks who answers on the socket before anything is sent; the default is PeerSameUser.
	CheckPeer func(net.Conn) error
}

// ErrUnknownExit is the exit code of a process whose runner went away without saying how it ended.
const ErrUnknownExit = -1

func (c *Client) dial(ctx context.Context) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.Socket)
	if err != nil {
		return nil, fmt.Errorf("the engine service does not answer on its socket: %w", err)
	}
	check := c.CheckPeer
	if check == nil {
		check = PeerSameUser
	}
	if err := check(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("the engine service's socket is not held by the expected user: %w", err)
	}
	return conn, nil
}

// Proc is a process the runner started for this agent. Its output arrives on Out; it ends when Kill is called, when the
// process exits, or when the connection breaks.
type Proc struct {
	PID  int      // in the engine container's namespace: for the log only
	Out  *os.File // the process's stdout and stderr, as the runner relayed them
	conn net.Conn
	w    *os.File
	done chan struct{}

	mu     sync.Mutex
	code   int
	killed bool
}

// Start asks the runner to start bin with args. It returns once the runner says the process runs, or why it does not.
func (c *Client) Start(ctx context.Context, bin string, args []string, gpu string) (*Proc, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	} else {
		conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	if err := WriteJSON(conn, TypeStart, StartRequest{Bin: bin, Args: args, GPU: gpu}); err != nil {
		conn.Close()
		return nil, fmt.Errorf("the engine service did not take the request: %w", err)
	}
	pid, err := readStarted(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	conn.SetDeadline(time.Time{})
	r, w, err := os.Pipe()
	if err != nil {
		conn.Close()
		return nil, err
	}
	p := &Proc{PID: pid, Out: r, conn: conn, w: w, done: make(chan struct{}), code: ErrUnknownExit}
	go p.run()
	return p, nil
}

// readStarted reads the runner's answer to a start: the process's pid, or its refusal.
func readStarted(r io.Reader) (int, error) {
	f, err := ReadFrame(r, StartLimits)
	if err != nil {
		return 0, fmt.Errorf("the engine service answered badly: %w", err)
	}
	switch f.Type {
	case TypeStarted:
		var s Started
		if err := DecodeStrict(f.Payload, &s); err != nil {
			return 0, err
		}
		if s.PID < 0 || s.PID > 1<<22 {
			return 0, fmt.Errorf("%w: pid out of range", ErrBadFrame)
		}
		return s.PID, nil
	default: // TypeFailed
		var e Failed
		if err := DecodeStrict(f.Payload, &e); err != nil {
			return 0, err
		}
		return 0, &RefusedError{Why: printable(e.Error, 300)}
	}
}

// RefusedError is the runner's refusal, in its words (shortened and made printable).
type RefusedError struct{ Why string }

func (e *RefusedError) Error() string { return "the engine service refused: " + e.Why }

func (p *Proc) run() {
	code, err := pump(p.conn, p.w)
	p.mu.Lock()
	p.code = code
	p.mu.Unlock()
	if err != nil && !errors.Is(err, net.ErrClosed) && !p.wasKilled() {
		fmt.Fprintf(p.w, "the link to the engine service ended: %v\n", err)
	}
	p.w.Close()
	p.conn.Close()
	close(p.done)
}

// pump copies the process's output to out until the exit frame and returns the exit code. A frame of any other type, an
// oversized one, or a broken stream ends it with ErrUnknownExit.
func pump(r io.Reader, out io.Writer) (int, error) {
	for {
		f, err := ReadFrame(r, RunLimits)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return ErrUnknownExit, err
		}
		if f.Type == TypeOutput {
			if _, err := out.Write(f.Payload); err != nil {
				return ErrUnknownExit, err
			}
			continue
		}
		var x Exit
		if err := DecodeStrict(f.Payload, &x); err != nil {
			return ErrUnknownExit, err
		}
		if x.Code < -1 || x.Code > 255+128 {
			return ErrUnknownExit, fmt.Errorf("%w: exit code out of range", ErrBadFrame)
		}
		return x.Code, nil
	}
}

func (p *Proc) wasKilled() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.killed
}

// Done is closed when the process has ended (or its runner went away).
func (p *Proc) Done() <-chan struct{} { return p.done }

// ExitCode is valid after Done: the process's exit code, 128+signal, or ErrUnknownExit.
func (p *Proc) ExitCode() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.code
}

// Kill asks the runner to stop the process, and closes the connection if it has not ended a few seconds later: the runner
// kills the process when the connection closes, so it stops either way.
func (p *Proc) Kill() {
	p.mu.Lock()
	first := !p.killed
	p.killed = true
	p.mu.Unlock()
	if !first {
		return
	}
	p.conn.SetWriteDeadline(time.Now().Add(time.Second))
	if err := WriteFrame(p.conn, TypeKill, nil); err != nil {
		p.conn.Close()
		return
	}
	go func() {
		select {
		case <-p.done:
		case <-time.After(3 * time.Second):
			p.conn.Close()
		}
	}()
}

// GPUs runs the runner's one fixed nvidia-smi query and returns its CSV output (untrusted: the caller parses it with bounds).
func (c *Client) GPUs(ctx context.Context) ([]byte, error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	dl := time.Now().Add(15 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(dl) {
		dl = d
	}
	conn.SetDeadline(dl)
	if err := WriteFrame(conn, TypeGPUs, nil); err != nil {
		return nil, err
	}
	return readGPUs(conn)
}

func readGPUs(r io.Reader) ([]byte, error) {
	f, err := ReadFrame(r, GPULimits)
	if err != nil {
		return nil, fmt.Errorf("the engine service answered badly: %w", err)
	}
	if f.Type == TypeFailed {
		var e Failed
		if err := DecodeStrict(f.Payload, &e); err != nil {
			return nil, err
		}
		return nil, &RefusedError{Why: printable(e.Error, 300)}
	}
	return f.Payload, nil
}

// printable keeps the first max bytes of s with anything outside printable ASCII replaced, so text from the engine container
// cannot forge log lines or terminal sequences.
func printable(s string, max int) string {
	if len(s) > max {
		s = s[:max]
	}
	b := []byte(s)
	for i, c := range b {
		if c < 0x20 || c > 0x7e {
			b[i] = '?'
		}
	}
	return string(b)
}
