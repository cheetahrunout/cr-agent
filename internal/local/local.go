// Package local is the agent's control socket (ruling B86, decision 1): in a container there is no tray, so the host gives
// the approvals the tray would ask for with `cragent <command>` run inside the agent's container (docker exec). That needs
// control of Docker on that PC, which is the host's own act; the hub gets no new power.
//
// The socket is a Unix socket in the agent's state folder, mode 0600 in a folder of mode 0700, inside the agent's container
// only: the engine container never mounts the state volume, and no hub frame opens a connection or reaches this code. The
// server also asks the kernel who connected (SO_PEERCRED) and answers only the agent's own user.
//
// On Windows (issue #7) the same requests travel on a named pipe of this PC (pipe_windows.go): its name carries the user's SID
// and the state folder, its only access entry is that user's, remote clients are refused, a sandboxed engine cannot open it,
// and each end checks that the other runs as the same user at medium integrity or above. It is how cragent in a terminal
// reaches the agent in the tray or in another window; nothing from the hub can reach it.
//
// One request per connection: a line of JSON, then the answer as lines of JSON (text to print, then the exit code).
package local

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"
)

// InstanceID is the short id of a state folder that names, on Windows, the mutex an agent holds while it runs and its
// control pipe: the first 8 bytes of the SHA-256 of the folder's path in lower case, in hex (as agents before 0.2.11 named
// their mutex, so a newer cragent sees an older agent run).
func InstanceID(stateDir string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(stateDir)))
	return hex.EncodeToString(sum[:8])
}

// SocketName is the control socket's name in the state folder (Linux).
const SocketName = "control.sock"

// Bounds of a request.
const (
	maxRequest = 64 << 10
	maxArgs    = 32
	maxArg     = 4096
)

// Request is one command.
type Request struct {
	Cmd   string   `json:"cmd"`
	Args  []string `json:"args,omitempty"`
	Input string   `json:"input,omitempty"` // what the command reads from stdin (a token), never put in Args
}

// answer is one line of the reply: text to print, or the end with an exit code.
type answer struct {
	Out  *string `json:"out,omitempty"`
	Exit *int    `json:"exit,omitempty"`
}

// Handler runs a command, printing with out, and returns its exit code. ctx ends when the client goes away.
type Handler func(ctx context.Context, r Request, out func(string)) int

// Server answers the control socket.
type Server struct {
	Handle Handler
	Log    *slog.Logger
	// CheckPeer checks who connected; the default is the kernel's word that it is this process's own user.
	CheckPeer func(net.Conn) error
}

// Serve answers until ln is closed.
func (s *Server) Serve(ln net.Listener) error {
	if s.Log == nil {
		s.Log = slog.Default()
	}
	check := s.CheckPeer
	if check == nil {
		check = peerIsMe
	}
	sem := make(chan struct{}, 8)
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		select {
		case sem <- struct{}{}:
		default:
			c.Close()
			continue
		}
		go func() {
			defer func() { <-sem }()
			defer c.Close()
			if err := check(c); err != nil {
				s.Log.Warn("a connection to the control socket was refused", "why", err.Error())
				return
			}
			s.serve(c)
		}()
	}
}

func (s *Server) serve(c net.Conn) {
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	r, err := ReadRequest(c)
	if err != nil {
		writeAnswer(c, answer{Out: ptr("cragent: " + err.Error())})
		writeAnswer(c, answer{Exit: ptr(2)})
		return
	}
	c.SetReadDeadline(time.Time{})
	var after []func()
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), afterKey{}, &after))
	defer cancel()
	// The client's end cancels a long command (a pairing, an import).
	go func() {
		io.Copy(io.Discard, c)
		cancel()
	}()
	if !(r.Cmd == "status" && len(r.Args) == 1 && r.Args[0] == "--health") { // the health check runs every 30 s
		s.Log.Info("local command", "cmd", r.Cmd, "args", len(r.Args)) // never the input
	}
	var mu sync.Mutex // a handler may print from more than one goroutine
	code := s.Handle(ctx, r, func(line string) {
		mu.Lock()
		defer mu.Unlock()
		writeAnswer(c, answer{Out: &line})
	})
	mu.Lock()
	writeAnswer(c, answer{Exit: &code})
	mu.Unlock()
	c.Close()
	for _, fn := range after {
		fn()
	}
}

// ReadRequest reads one request line: bounded, strict JSON, a command name of lowercase letters and dashes.
func ReadRequest(r io.Reader) (Request, error) {
	br := bufio.NewReaderSize(io.LimitReader(r, maxRequest+1), 4096)
	line, err := br.ReadBytes('\n')
	if len(line) > maxRequest {
		return Request{}, errors.New("request too large")
	}
	if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
		return Request{}, errors.New("no request")
	}
	var req Request
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return Request{}, errors.New("the request is not valid")
	}
	if req.Cmd == "" || len(req.Cmd) > 32 || strings.Trim(req.Cmd, "abcdefghijklmnopqrstuvwxyz-") != "" {
		return Request{}, errors.New("not a command")
	}
	if len(req.Args) > maxArgs || len(req.Input) > maxArg {
		return Request{}, errors.New("too many arguments")
	}
	for _, a := range req.Args {
		if len(a) > maxArg || strings.ContainsAny(a, "\x00\n") {
			return Request{}, errors.New("an argument is too long or holds a line break")
		}
	}
	return req, nil
}

func writeAnswer(c net.Conn, a answer) {
	b, _ := json.Marshal(a)
	c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	c.Write(append(b, '\n'))
}

func ptr[T any](v T) *T { return &v }

// ErrNoAgent is Call's error when no agent answers: none runs for this state folder, or one that has no control channel.
var ErrNoAgent = errors.New("no agent answers")

// afterKey carries the functions a handler asked to run once its answer is written.
type afterKey struct{}

// AfterReply runs fn once the answer to this request is written and the connection closed: a handler that ends the agent
// (stop, an update's restart) says so first, so the person who asked reads it.
func AfterReply(ctx context.Context, fn func()) {
	if p, ok := ctx.Value(afterKey{}).(*[]func()); ok {
		*p = append(*p, fn)
		return
	}
	fn()
}

// Call sends one request to the agent's control socket and copies its text to w. It returns the command's exit code.
func Call(ctx context.Context, stateDir string, r Request, w io.Writer) (int, error) {
	c, err := dial(ctx, stateDir)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrNoAgent, err)
	}
	defer c.Close()
	go func() {
		<-ctx.Done()
		c.Close()
	}()
	b, _ := json.Marshal(r)
	if _, err := c.Write(append(b, '\n')); err != nil {
		return 0, err
	}
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		var a answer
		if json.Unmarshal(sc.Bytes(), &a) != nil {
			return 0, errors.New("the agent's answer is not readable")
		}
		if a.Out != nil {
			fmt.Fprintln(w, *a.Out)
		}
		if a.Exit != nil {
			return *a.Exit, nil
		}
	}
	return 0, errors.New("the agent ended the answer early")
}
