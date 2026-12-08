//go:build linux

package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// NvidiaSMIPaths are the only places the runner runs nvidia-smi from: where the NVIDIA Container Toolkit mounts it on Linux,
// and where Docker Desktop's WSL 2 backend does.
var NvidiaSMIPaths = []string{"/usr/bin/nvidia-smi", "/usr/lib/wsl/lib/nvidia-smi"}

// GPUQueryArgs is the one nvidia-smi query the runner runs: the card's name, total and used memory and the driver version. The
// per-process query is not offered: in a container it returns nothing (docs/container-findings.md, section 5).
var GPUQueryArgs = []string{"--query-gpu=name,memory.total,memory.used,driver_version", "--format=csv,noheader,nounits"}

// Server is the runner.
type Server struct {
	Policy Policy
	Log    *slog.Logger
	// MaxProcs bounds the processes running at once (an engine and a probe).
	MaxProcs int
	// MaxConns bounds the connections served at once.
	MaxConns int
	// Getenv reads the runner's own environment for the variables a started process may inherit.
	Getenv func(string) string
	// SMIPaths overrides NvidiaSMIPaths (tests).
	SMIPaths []string

	mu      sync.Mutex
	running int
	conns   chan struct{}
	once    sync.Once
}

func (s *Server) init() {
	s.once.Do(func() {
		if s.Log == nil {
			s.Log = slog.Default()
		}
		if s.MaxProcs <= 0 {
			s.MaxProcs = 2
		}
		if s.MaxConns <= 0 {
			s.MaxConns = 16
		}
		if s.Getenv == nil {
			s.Getenv = os.Getenv
		}
		if s.SMIPaths == nil {
			s.SMIPaths = NvidiaSMIPaths
		}
		s.conns = make(chan struct{}, s.MaxConns)
	})
}

// Listen makes the runner's socket: any stale file of that name goes first, and the socket is left to its owner alone (0600):
// connecting to a Unix socket needs write permission on it.
func Listen(path string) (*net.UnixListener, error) {
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		os.Remove(path)
	}
	old := syscall.Umask(0o177)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Serve answers connections until ln is closed.
func (s *Server) Serve(ln net.Listener) error {
	s.init()
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		select {
		case s.conns <- struct{}{}:
			go func() {
				defer func() { <-s.conns }()
				s.handle(c)
			}()
		default:
			s.Log.Warn("too many connections; one was closed")
			c.Close()
		}
	}
}

// CheckPeer refuses a peer of another user, and any process the runner itself started or its descendants: an engine that a
// model took over shares this container and must never be able to start anything. The agent runs in another container, where
// the kernel reports its pid as 0 here.
func CheckPeer(c net.Conn) error {
	pid, uid, err := PeerCred(c)
	if err != nil {
		return err
	}
	if want := uint32(os.Getuid()); uid != want {
		return fmt.Errorf("peer user %d, want %d", uid, want)
	}
	if pid > 0 && IsDescendant(int(pid), os.Getpid()) {
		return fmt.Errorf("peer %d is a process this runner started", pid)
	}
	return nil
}

// IsDescendant reports whether pid is a child, grandchild, ... of ancestor, reading /proc.
func IsDescendant(pid, ancestor int) bool {
	for hops := 0; hops < 64 && pid > 1; hops++ {
		ppid, err := parentOf(pid)
		if err != nil {
			return false
		}
		if ppid == ancestor {
			return true
		}
		pid = ppid
	}
	return false
}

func parentOf(pid int) (int, error) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, err
	}
	// The command name is in parentheses and may itself hold spaces or parentheses: the fields start after the last ')'.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, errors.New("bad stat")
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 2 {
		return 0, errors.New("bad stat")
	}
	return strconv.Atoi(f[1])
}

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	if err := CheckPeer(c); err != nil {
		s.Log.Warn("a connection was refused", "why", err.Error())
		return
	}
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	f, err := ReadFrame(c, RequestLimits)
	if err != nil {
		s.Log.Warn("a request could not be read", "err", err.Error())
		return
	}
	c.SetReadDeadline(time.Time{})
	switch f.Type {
	case TypeGPUs:
		s.gpus(c)
	case TypeStart:
		var r StartRequest
		if err := DecodeStrict(f.Payload, &r); err != nil {
			s.fail(c, "the request is not a start request")
			return
		}
		s.start(c, r)
	default:
		s.fail(c, "nothing is running on this connection")
	}
}

func (s *Server) fail(c net.Conn, why string) {
	s.Log.Warn("request refused", "why", why)
	c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_ = WriteJSON(c, TypeFailed, Failed{Error: printable(why, 400)})
}

func (s *Server) take() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running >= s.MaxProcs {
		return false
	}
	s.running++
	return true
}

func (s *Server) release() {
	s.mu.Lock()
	s.running--
	s.mu.Unlock()
}

// start runs one checked process for the life of the connection.
func (s *Server) start(c net.Conn, r StartRequest) {
	chk, err := s.Policy.Check(r)
	if err != nil {
		s.fail(c, err.Error())
		return
	}
	if !s.take() {
		s.fail(c, "busy: as many processes run as this runner allows")
		return
	}
	defer s.release()
	pr, pw, err := os.Pipe()
	if err != nil {
		s.fail(c, "no pipe")
		return
	}
	cmd := &exec.Cmd{Path: chk.Exe, Args: append([]string{chk.Exe}, chk.Args...), Dir: s.Policy.EngineDir,
		Env: Env(s.Policy.EngineDir, chk.CUDA, s.Getenv), Stdout: pw, Stderr: pw,
		// Its own process group, so a stop takes everything it started; and killed if the runner itself dies.
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}}
	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		s.fail(c, "the binary did not start")
		return
	}
	pw.Close()
	pid := cmd.Process.Pid
	s.Log.Info("started", "bin", r.Bin, "pid", pid, "args", len(chk.Args), "probe", chk.Socket == "")
	var wmu sync.Mutex
	write := func(typ byte, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		c.SetWriteDeadline(time.Now().Add(30 * time.Second))
		return WriteFrame(c, typ, p)
	}
	// The group is signalled only until the process has been reaped and the group cleared: after that its id may be reused.
	var kmu sync.Mutex
	ended := false
	kill := func() {
		kmu.Lock()
		defer kmu.Unlock()
		if !ended {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}
	if err := func() error { wmu.Lock(); defer wmu.Unlock(); return WriteJSON(c, TypeStarted, Started{PID: pid}) }(); err != nil {
		kill()
	}
	// The agent's side: a kill frame, or the connection's end, stops the process. Nothing else may arrive.
	go func() {
		f, err := ReadFrame(c, Limits{TypeKill: 0})
		if err == nil && f.Type == TypeKill {
			s.Log.Info("stop asked", "pid", pid)
		}
		kill()
	}()
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		buf := make([]byte, MaxChunk)
		for {
			n, err := pr.Read(buf)
			if n > 0 {
				if werr := write(TypeOutput, buf[:n]); werr != nil {
					kill()
					io.Copy(io.Discard, pr) // drain, so the process is never stuck on a full pipe
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	werr := cmd.Wait()
	// The whole group goes with the process: nothing it started outlives it.
	kmu.Lock()
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	ended = true
	kmu.Unlock()
	select {
	case <-outDone:
	case <-time.After(5 * time.Second):
	}
	pr.Close()
	if chk.Socket != "" {
		os.Remove(chk.Socket)
	}
	code := exitCode(cmd.ProcessState, werr)
	s.Log.Info("ended", "pid", pid, "code", code)
	b, _ := json.Marshal(Exit{Code: code})
	_ = write(TypeExit, b)
}

func exitCode(ps *os.ProcessState, err error) int {
	if ps == nil {
		return ErrUnknownExit
	}
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

// gpus runs the fixed nvidia-smi query from a fixed path and returns at most MaxChunk bytes of its output.
func (s *Server) gpus(c net.Conn) {
	path := ""
	for _, p := range s.SMIPaths {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			path = p
			break
		}
	}
	if path == "" {
		s.fail(c, "nvidia-smi is not in this container: no GPU was given to the engine service")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var out capped
	out.max = MaxChunk
	cmd := exec.CommandContext(ctx, path, GPUQueryArgs...)
	cmd.Env = Env("/nonexistent", "", s.Getenv)
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		s.fail(c, "nvidia-smi failed")
		return
	}
	c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_ = WriteFrame(c, TypeGPUList, out.b.Bytes())
}

// capped keeps the first max bytes written to it and drops the rest.
type capped struct {
	b   bytes.Buffer
	max int
}

func (w *capped) Write(p []byte) (int, error) {
	if room := w.max - w.b.Len(); room > 0 {
		if len(p) > room {
			w.b.Write(p[:room])
		} else {
			w.b.Write(p)
		}
	}
	return len(p), nil
}
