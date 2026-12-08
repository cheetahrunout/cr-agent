//go:build linux

package supervisor

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/runner"
)

// The whole Linux path without Docker: the supervisor asks a runner (in this test process) to start a stand-in engine (this
// test binary again, as TestHelperEngine), waits for /health on the engine's own socket, checks who holds that socket, talks
// to it through DialEngine, and stops it.
func TestEngineThroughRunner(t *testing.T) {
	root := t.TempDir()
	engineDir, models, socks := filepath.Join(root, "engine"), filepath.Join(root, "models"), filepath.Join(root, "s")
	for _, d := range []string{engineDir, models, socks} {
		os.MkdirAll(d, 0o755)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(engineDir, "llama-server"), []byte("#!/bin/sh\nexec "+self+" -test.run=TestHelperEngine -- \"$@\"\n"), 0o755)
	model := filepath.Join(models, "m.gguf")
	os.WriteFile(model, []byte("GGUF"), 0o644)

	old := SocketDir
	SocketDir = socks
	defer func() { SocketDir = old }()
	ln, err := runner.Listen(filepath.Join(socks, runner.RunnerSocketName))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	srv := &runner.Server{Policy: runner.Policy{EngineDir: engineDir, ModelsDir: models, SocketDir: socks},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	go srv.Serve(ln)

	e, err := Start(context.Background(), Config{EngineDir: engineDir, ModelPath: model, Alias: "m", Settings: DefaultSettings(4),
		Deadline: 20 * time.Second, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	base, key, alias := e.Target()
	if !strings.HasPrefix(base, "http://cr-engine-") || len(key) != 64 || alias != "m" {
		t.Fatalf("target %s %d %s", base, len(key), alias)
	}
	c := &http.Client{Transport: &http.Transport{DialContext: DialEngine}}
	req, _ := http.NewRequest(http.MethodGet, base+"/health", nil)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := c.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("health: %v %v", resp, err)
	}
	resp.Body.Close()
	e.mu.Lock()
	tail := strings.Join(e.tail, "|")
	e.mu.Unlock()
	if !strings.Contains(tail, "model loaded") || strings.Contains(tail, "secret prompt") {
		t.Fatalf("the stderr filter let through %q", tail)
	}
	if e.suppressed.Load() == 0 {
		t.Fatal("nothing was suppressed")
	}
	pid := int(e.PID())
	e.Stop()
	select {
	case <-e.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("not stopped")
	}
	for i := 0; i < 100 && syscall.Kill(pid, 0) == nil; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(socks, filepath.Base(e.socket))); !os.IsNotExist(err) {
		t.Fatalf("the engine's socket was left: %v", err)
	}
	// The CUDA probe runs through the same runner.
	if ok, err := ProbeCUDA(engineDir); err != nil || !ok {
		t.Fatalf("probe: %v %v", ok, err)
	}
	// A low-integrity opt-in starts nothing on Linux.
	if _, err := spawn(spawnOptions{Exe: filepath.Join(engineDir, "llama-server"), Args: []string{"--version"}, Level: LevelLowIntegrity}); err == nil {
		t.Fatal("a weaker level started")
	}
}

// TestHelperEngine is the stand-in llama-server, run only by the runner in TestEngineThroughRunner.
func TestHelperEngine(t *testing.T) {
	args := flag.Args()
	if len(args) == 0 {
		t.Skip("only as the stand-in engine")
	}
	if args[0] == "--list-devices" {
		fmt.Println("Available devices:\n  CUDA0: Stand-in GPU (1000 MiB, 900 MiB free)")
		os.Exit(0)
	}
	var host, key string
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--host":
			host = args[i+1]
		case "--api-key":
			key = args[i+1]
		}
	}
	fmt.Fprintln(os.Stderr, "0.00.001.000 I srv  load_model: secret prompt that must not reach the log")
	ln, err := net.Listen("unix", host)
	if err != nil {
		os.Exit(3)
	}
	fmt.Fprintln(os.Stderr, "0.00.002.000 I srv  server_run_i: model loaded")
	http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{"status":"ok"}`))
	}))
}
