package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/agent"
	"github.com/cheetahrunout/cr-agent/internal/approve"
	"github.com/cheetahrunout/cr-agent/internal/gguf/gguftest"
	"github.com/cheetahrunout/cr-agent/internal/local"
	"github.com/cheetahrunout/cr-agent/internal/models"
	"github.com/cheetahrunout/cr-agent/internal/store"
	"github.com/cheetahrunout/cr-agent/internal/supervisor"
	"github.com/cheetahrunout/cr-agent/internal/tray"
)

// localApp is an agent with a model folder and an approval queue, as the container runs it, without a hub.
func localApp(t *testing.T) *app {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	ap := &app{st: st, log: log, refresh: make(chan struct{}, 1), quit: make(chan struct{}, 1), tr: tray.New(func(tray.Action, string) {})}
	ap.q = approve.New(func(string, string) {}, func() {})
	dir := filepath.Join(t.TempDir(), "models")
	os.MkdirAll(dir, 0o755)
	ap.mm, err = models.New(models.Options{Store: st, Dir: dir, Log: log, Approver: ap.q})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ap.mm.Close)
	ap.a = agent.New(agent.Config{Version: "0.2.9", Store: st, Models: ap.mm, Log: log,
		Start: func(context.Context, supervisor.Config) (agent.Engine, error) {
			t.Error("no engine in this test")
			return nil, nil
		}})
	t.Cleanup(ap.a.Shutdown)
	return ap
}

func do(ap *app, cmd string, args ...string) (int, string) {
	var b strings.Builder
	code := ap.handleLocal(context.Background(), local.Request{Cmd: cmd, Args: args}, func(s string) { b.WriteString(s + "\n") })
	return code, b.String()
}

func TestLocalCommands(t *testing.T) {
	ap := localApp(t)
	if code, out := do(ap, "status"); code != 0 || !strings.Contains(out, "Status: Not paired") || !strings.Contains(out, "cragent pair <code>") {
		t.Fatalf("status: %d %s", code, out)
	}
	if code, out := do(ap, "status", "--health"); code != 0 || out != "ok\n" {
		t.Fatalf("health: %d %q", code, out)
	}
	if code, _ := do(ap, "pause"); code != 0 || !ap.a.Paused() {
		t.Fatal("pause")
	}
	if _, out := do(ap, "status"); !strings.Contains(out, "Paused on this machine") {
		t.Fatalf("status while paused: %s", out)
	}
	if code, _ := do(ap, "resume"); code != 0 || ap.a.Paused() {
		t.Fatal("resume")
	}
	if code, out := do(ap, "launch-missiles"); code != 2 || !strings.Contains(out, "unknown command") {
		t.Fatalf("unknown: %d %s", code, out)
	}
	if code, _ := do(ap, "pause", "now"); code != 2 {
		t.Fatal("pause with an argument")
	}
	if code, out := do(ap, "pair"); code != 2 || !strings.Contains(out, "usage") {
		t.Fatalf("pair without a code: %d %s", code, out)
	}
	if code, out := do(ap, "pair", "not-a-code"); code != 1 || out == "" {
		t.Fatalf("pair with a bad code: %d %s", code, out)
	}
}

// The tray's Add model files… as commands: scan lists, add imports, and the model is then one the hub can load.
func TestLocalModels(t *testing.T) {
	ap := localApp(t)
	if code, out := do(ap, "models", "scan"); code != 0 || !strings.Contains(out, "no new model files") {
		t.Fatalf("empty scan: %d %s", code, out)
	}
	os.WriteFile(filepath.Join(ap.mm.Dir(), "tiny-model.gguf"), gguftest.Build(gguftest.Default()), 0o644)
	code, out := do(ap, "models", "scan")
	if code != 0 || !strings.Contains(out, "tiny-model.gguf") || !strings.Contains(out, "cragent models add") {
		t.Fatalf("scan: %d %s", code, out)
	}
	if code, out := do(ap, "models", "add", "other.gguf"); code != 1 || !strings.Contains(out, "Not every file") {
		t.Fatalf("add a file not found: %d %s", code, out)
	}
	if code, out := do(ap, "models", "add", "--all"); code != 0 || !strings.Contains(out, "Added") {
		t.Fatalf("add: %d %s", code, out)
	}
	ms := ap.mm.Models()
	if len(ms) != 1 || !strings.HasPrefix(ms[0].Repo, models.LocalOwner+"/") || ms[0].State != "ready" {
		t.Fatalf("models %+v", ms)
	}
	if code, out := do(ap, "models", "scan"); code != 0 || !strings.Contains(out, "no new model files") {
		t.Fatalf("scan after: %d %s", code, out)
	}
	if code, _ := do(ap, "models", "delete"); code != 2 {
		t.Fatal("models delete is not a command")
	}
}

// The approval of an unknown publisher's download, answered on the command line: the dialog's text, the deadline, once.
func TestLocalApprovals(t *testing.T) {
	ap := localApp(t)
	if code, out := do(ap, "approvals"); code != 0 || !strings.Contains(out, "No download is waiting") {
		t.Fatalf("none: %d %s", code, out)
	}
	if code, _ := do(ap, "approve"); code != 1 {
		t.Fatal("approve with nothing waiting")
	}
	deadline := time.Now().Add(10 * time.Minute)
	got := make(chan bool, 1)
	go func() {
		ctx, cancel := context.WithDeadline(context.Background(), deadline)
		defer cancel()
		got <- ap.q.Ask(ctx, models.Prompt{ModelID: "someone-model", Repo: "someone/model-GGUF", Commit: strings.Repeat("a", 40),
			Files: []string{"model-Q4_K_M.gguf"}, SizeBytes: 5 << 30, Deadline: deadline})
	}()
	for i := 0; len(ap.q.List()) == 0 && i < 200; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	code, out := do(ap, "approvals")
	if code != 0 || !strings.Contains(out, "id: someone-model") || !strings.Contains(out, "someone/model-GGUF") ||
		!strings.Contains(out, "model-Q4_K_M.gguf") || !strings.Contains(out, "not on the built-in list") || !strings.Contains(out, "answer within ") {
		t.Fatalf("approvals: %s", out)
	}
	if _, out := do(ap, "status"); !strings.Contains(out, "Downloads waiting for your answer: 1") {
		t.Fatalf("status: %s", out)
	}
	if code, _ := do(ap, "deny", "other-model"); code != 1 {
		t.Fatal("deny of an id that does not wait")
	}
	if code, out := do(ap, "approve", "someone-model"); code != 0 || !strings.Contains(out, "Allowed: someone/model-GGUF") {
		t.Fatalf("approve: %d %s", code, out)
	}
	if !<-got {
		t.Fatal("approved, yet denied")
	}
	if code, _ := do(ap, "deny"); code != 1 {
		t.Fatal("a second answer found something waiting")
	}
}

func TestSubcommandsOnlyOffWindows(t *testing.T) {
	saved := os.Args
	defer func() { os.Args = saved }()
	os.Args = []string{"cragent", "run", "--no-tray"}
	if _, handled := subcommand(os.Args[1:]); handled {
		t.Fatal("run was taken for a local command")
	}
	_, statusHandled := subcommand([]string{"--no-tray"})
	if statusHandled {
		t.Fatal("a flag was taken for a local command")
	}
	if goruntime.GOOS == "windows" {
		// The agent's command line on Windows is unchanged: nothing is a subcommand, and "run" stays where it was.
		if len(os.Args) != 3 {
			t.Fatalf("args changed on Windows: %v", os.Args)
		}
		if _, h := subcommand([]string{"status"}); h {
			t.Fatal("status taken as a subcommand on Windows")
		}
		return
	}
	if code, h := subcommand([]string{"nonsense"}); !h || code != 2 {
		t.Fatal("an unknown word would start a second agent")
	}
	if len(os.Args) != 2 || os.Args[1] != "--no-tray" {
		t.Fatalf("run not removed: %v", os.Args)
	}
}
