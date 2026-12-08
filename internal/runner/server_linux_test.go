//go:build linux

package runner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeEngine is a stand-in llama-server: it says what it was given on stderr, answers --version, and otherwise waits.
const fakeEngine = `#!/bin/sh
echo "args: $*" >&2
echo "env: CUDA=${CUDA_VISIBLE_DEVICES:-none} TOKEN=${HF_TOKEN:-none}" >&2
if [ "$1" = "--version" ]; then echo "version: 13056 (d7e1e799b)"; exit 3; fi
exec sleep 300
`

type rig struct {
	p      Policy
	client *Client
	model  string
	srv    *Server
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root := t.TempDir()
	p := Policy{EngineDir: filepath.Join(root, "engine"), ModelsDir: filepath.Join(root, "models"), SocketDir: filepath.Join(root, "s")}
	for _, d := range []string{p.EngineDir, p.ModelsDir, p.SocketDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(p.EngineDir, "llama-server"), []byte(fakeEngine), 0o755); err != nil {
		t.Fatal(err)
	}
	smi := filepath.Join(root, "nvidia-smi")
	os.WriteFile(smi, []byte("#!/bin/sh\necho \"NVIDIA GeForce RTX 5090, 32607, 2100, 621.14\"\necho \"args: $*\" >&2\n"), 0o755)
	model := filepath.Join(p.ModelsDir, "m.gguf")
	os.WriteFile(model, []byte("GGUF"), 0o644)
	sock := filepath.Join(p.SocketDir, RunnerSocketName)
	ln, err := Listen(sock)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(sock)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("runner socket mode %v, want 0600", fi.Mode().Perm())
	}
	srv := &Server{Policy: p, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), SMIPaths: []string{filepath.Join(root, "none"), smi},
		Getenv: func(k string) string { return map[string]string{"HF_TOKEN": "hf_secret"}[k] }}
	go srv.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	return &rig{p: p, client: &Client{Socket: sock}, model: model, srv: srv}
}

func (r *rig) serveArgs() []string {
	return []string{"-m", r.model, "--alias", "m", "--host", filepath.Join(r.p.SocketDir, "engine-"+strings.Repeat("a", 32)+".sock"),
		"--api-key", strings.Repeat("ab", 32), "-c", "4096", "-np", "1"}
}

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func waitGone(t *testing.T, pid int) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if !alive(pid) {
			return
		}
		// A zombie still answers kill(0): look at its state.
		if b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil && strings.Contains(string(b), ") Z ") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("process %d is still running", pid)
}

func TestStartOutputKill(t *testing.T) {
	r := newRig(t)
	p, err := r.client.Start(context.Background(), "llama-server", r.serveArgs(), "1")
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 4096)
	var got string
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(got, "env:") && time.Now().Before(deadline) {
		n, err := p.Out.Read(buf)
		got += string(buf[:n])
		if err != nil {
			break
		}
	}
	if !strings.Contains(got, "args: -m "+r.model) || !strings.Contains(got, "CUDA=1") {
		t.Fatalf("output: %q", got)
	}
	if strings.Contains(got, "hf_secret") {
		t.Fatalf("the runner's environment leaked into the engine: %q", got)
	}
	if !alive(p.PID) {
		t.Fatal("not running")
	}
	p.Kill()
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("not stopped")
	}
	if p.ExitCode() != 128+9 {
		t.Fatalf("exit code %d, want 137", p.ExitCode())
	}
	waitGone(t, p.PID)
}

// When the agent goes, the engine stops: the connection's end is the kill.
func TestConnectionEndKills(t *testing.T) {
	r := newRig(t)
	p, err := r.client.Start(context.Background(), "llama-server", r.serveArgs(), "")
	if err != nil {
		t.Fatal(err)
	}
	p.conn.Close()
	waitGone(t, p.PID)
	// And its slot is free again.
	for i := 0; i < 3; i++ {
		q, err := r.client.Start(context.Background(), "llama-server", []string{"--version"}, "")
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, q.Out)
		<-q.Done()
		if q.ExitCode() != 3 {
			t.Fatalf("probe exit %d", q.ExitCode())
		}
	}
}

func TestRefusalsAndLimits(t *testing.T) {
	r := newRig(t)
	_, err := r.client.Start(context.Background(), "sh", []string{"-c", "id"}, "")
	var re *RefusedError
	if !errors.As(err, &re) {
		t.Fatalf("sh: %v", err)
	}
	_, err = r.client.Start(context.Background(), "llama-server", append(r.serveArgs(), "--rpc", "10.0.0.1:1"), "")
	if !errors.As(err, &re) {
		t.Fatalf("rpc: %v", err)
	}
	// Two processes at most.
	args2 := r.serveArgs()
	args2[5] = filepath.Join(r.p.SocketDir, "engine-"+strings.Repeat("b", 32)+".sock")
	a, err := r.client.Start(context.Background(), "llama-server", r.serveArgs(), "")
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.client.Start(context.Background(), "llama-server", args2, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.client.Start(context.Background(), "llama-server", []string{"--version"}, ""); !errors.As(err, &re) || !strings.Contains(re.Why, "busy") {
		t.Fatalf("third: %v", err)
	}
	a.Kill()
	b.Kill()
	<-a.Done()
	<-b.Done()
	// A raw connection that sends garbage gets nothing started.
	c, err := net.Dial("unix", r.client.Socket)
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte{'Z', 0, 0, 0, 1, 'x'})
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if n, _ := c.Read(make([]byte, 16)); n != 0 {
		t.Fatalf("garbage got an answer of %d bytes", n)
	}
	c.Close()
}

func TestGPUQuery(t *testing.T) {
	r := newRig(t)
	out, err := r.client.GPUs(context.Background())
	if err != nil || !strings.Contains(string(out), "RTX 5090, 32607") || strings.Contains(string(out), "args") {
		t.Fatalf("gpus: %q %v", out, err)
	}
	r.srv.SMIPaths = []string{"/nonexistent/nvidia-smi"}
	var re *RefusedError
	if _, err := r.client.GPUs(context.Background()); !errors.As(err, &re) {
		t.Fatalf("no nvidia-smi: %v", err)
	}
}

func TestIsDescendant(t *testing.T) {
	cmd := exec.Command("sleep", "5")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	if !IsDescendant(cmd.Process.Pid, os.Getpid()) {
		t.Fatal("a child is not a descendant")
	}
	if IsDescendant(os.Getppid(), os.Getpid()) || IsDescendant(os.Getpid(), os.Getpid()) {
		t.Fatal("the parent, or itself, is a descendant")
	}
}

// A process the runner started cannot itself ask the runner for anything.
func TestChildIsRefused(t *testing.T) {
	r := newRig(t)
	// The fake engine is replaced by one that connects back to the runner's socket with the test binary's own helper.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec " + self + " -test.run=TestHelperDial -test.v\n"
	os.WriteFile(filepath.Join(r.p.EngineDir, "llama-server"), []byte(script), 0o755)
	p, err := r.client.Start(context.Background(), "llama-server", []string{"--version"}, "")
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(p.Out)
	<-p.Done()
	if !strings.Contains(string(out), "HELPER: refused") {
		t.Fatalf("the child was not refused: %s", out)
	}
}

// TestHelperDial runs only as the child of TestChildIsRefused: it finds the runner's socket next to its engine folder.
func TestHelperDial(t *testing.T) {
	wd, _ := os.Getwd()
	sock := filepath.Join(filepath.Dir(wd), "s", RunnerSocketName)
	if _, err := os.Stat(sock); err != nil {
		t.Skip("not the helper")
	}
	c := &Client{Socket: sock}
	_, err := c.GPUs(context.Background())
	if err != nil {
		os.Stderr.WriteString("HELPER: refused: " + err.Error() + "\n")
		return
	}
	os.Stderr.WriteString("HELPER: answered\n")
}
