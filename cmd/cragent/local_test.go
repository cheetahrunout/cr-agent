package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/agent"
	"github.com/cheetahrunout/cr-agent/internal/approve"
	"github.com/cheetahrunout/cr-agent/internal/cli"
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

// cragent --models, --add-model (a file or a folder, only in the model folder) and --remove-model (a file the host added is
// forgotten and stays).
func TestModelCommands(t *testing.T) {
	ap := localApp(t)
	dir := ap.mm.Dir()
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "tiny-model.gguf"), gguftest.Build(gguftest.Default()), 0o644)
	os.WriteFile(filepath.Join(dir, "sub", "other-model.gguf"), gguftest.Build(gguftest.Default()), 0o644)
	outside := filepath.Join(t.TempDir(), "elsewhere.gguf")
	os.WriteFile(outside, gguftest.Build(gguftest.Default()), 0o644)
	if code, out := do(ap, "add-model", outside); code != 1 || !strings.Contains(out, "only files in its model folder") {
		t.Fatalf("outside: %d %s", code, out)
	}
	if code, out := do(ap, "add-model", "nothing-here.gguf"); code != 1 || !strings.Contains(out, "Nothing to add") {
		t.Fatalf("missing: %d %s", code, out)
	}
	if code, out := do(ap, "add-model", filepath.Join(dir, "tiny-model.gguf")); code != 0 || !strings.Contains(out, "Added") {
		t.Fatalf("a file: %d %s", code, out)
	}
	if code, out := do(ap, "add-model", filepath.Join(dir, "sub")); code != 0 || !strings.Contains(out, "Added") {
		t.Fatalf("a folder: %d %s", code, out)
	}
	if code, out := do(ap, "add-model", "tiny-model.gguf"); code != 0 || !strings.Contains(out, "already added") {
		t.Fatalf("again: %d %s", code, out)
	}
	code, out := do(ap, "models")
	if code != 0 || strings.Count(out, "added by you") != 2 || !strings.Contains(out, "ready") {
		t.Fatalf("list: %d %s", code, out)
	}
	id := ap.mm.Models()[0].ModelID
	if code, out := do(ap, "remove-model", id); code != 0 || !strings.Contains(out, "Its file stays") {
		t.Fatalf("remove: %d %s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "tiny-model.gguf")); err != nil {
		t.Fatal("a file the host added was deleted")
	}
	if code, _ := do(ap, "remove-model", id); code != 1 {
		t.Fatal("a model removed twice")
	}
	if len(ap.mm.Models()) != 1 {
		t.Fatalf("models %+v", ap.mm.Models())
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

// The command lines the image and the launcher start the agent with still start it, with the same flags; a word that is no
// command does not start a second agent.
func TestStartCommandLines(t *testing.T) {
	for _, c := range []struct {
		args  []string
		check func(options) bool
	}{
		{[]string{"run", "--no-tray", "--models-dir", "/models"}, func(o options) bool { return o.noTray && o.modelsDir == "/models" }},
		{[]string{"--home", `C:\cr`}, func(o options) bool { return o.home == `C:\cr` && !o.noTray && !o.console }},
		{[]string{"--home", `C:\cr`, "--console", "pair", "K7M2-9QWD-X3"}, func(o options) bool { return o.console && o.pair == "K7M2-9QWD-X3" }},
		{[]string{"--console", "--own-server", "127.0.0.1:8080", "--log-level", "debug"}, func(o options) bool {
			return o.ownServer == "127.0.0.1:8080" && o.verbose && o.getenv("CR_SERVER") == ""
		}},
		{[]string{"-v", "--approve-mode", "allow", "--strata-dir", "x"}, func(o options) bool { return o.verbose && o.approve == "allow" && o.strata == "x" }},
	} {
		inv, err := cli.Parse(c.args, os.Getenv)
		if err != nil || inv.Cmd != "" {
			t.Fatalf("%v: %+v %v", c.args, inv, err)
		}
		o, err := parseFlags(inv)
		if err != nil || !c.check(o) {
			t.Fatalf("%v: %+v %v", c.args, o, err)
		}
	}
	if _, err := cli.Parse([]string{"nonsense"}, nil); err == nil {
		t.Fatal("an unknown word would start a second agent")
	}
	// The image's health check is a command, not a run.
	if inv, err := cli.Parse([]string{"status", "--health"}, nil); err != nil || inv.Cmd != "status" || len(inv.Args) != 1 {
		t.Fatalf("health: %+v %v", inv, err)
	}
}

// CR_LOG_LEVEL sets the level, a typed --log-level wins over it, and a value the table does not know stops the start.
func TestLogLevelVariable(t *testing.T) {
	t.Setenv("CR_LOG_LEVEL", "debug")
	inv, _ := cli.Parse(nil, os.Getenv)
	if o, err := parseFlags(inv); err != nil || !o.verbose {
		t.Fatalf("variable: %+v %v", o, err)
	}
	inv, _ = cli.Parse([]string{"--log-level", "info"}, os.Getenv)
	if o, err := parseFlags(inv); err != nil || o.verbose {
		t.Fatalf("typed wins: %+v %v", o, err)
	}
	t.Setenv("CR_LOG_LEVEL", "loud")
	inv, _ = cli.Parse(nil, os.Getenv)
	if _, err := parseFlags(inv); err == nil {
		t.Fatal("CR_LOG_LEVEL=loud accepted")
	}
}

// Every command of the table that reaches an agent is one the agent answers: the table and the handler cannot drift apart.
func TestEveryCommandIsAnswered(t *testing.T) {
	ap := localApp(t)
	for _, o := range cli.Table {
		if o.Then != cli.Exits {
			continue
		}
		switch o.Name {
		case "help", "version", "changelog", "logs", "autostart": // answered before any agent is asked (command)
			continue
		case "stop": // would end the test's agent after the reply; answered below without a running agent
			continue
		}
		args := []string{}
		if o.Arg != "" && !o.OptArg {
			args = append(args, "x")
		}
		if len(o.Values) > 0 {
			args = []string{o.Values[len(o.Values)-1]}
		}
		code, out := do(ap, o.Name, args...)
		if strings.Contains(out, "unknown command") {
			t.Errorf("%s: %d %s", o.Name, code, out)
		}
	}
}

// With no agent running (Windows), the commands that need none are answered from the store; the rest say none runs.
func TestCommandsWithoutAnAgent(t *testing.T) {
	ap := localApp(t)
	ap.a.Shutdown()
	ap.a = nil
	if code, out := do(ap, "status"); code != 0 || !strings.Contains(out, "Status: not running") || !strings.Contains(out, "Not paired") {
		t.Fatalf("status: %d %s", code, out)
	}
	if code, out := do(ap, "pause"); code != 0 || !ap.st.Config().LocalPause || !strings.Contains(out, "starts paused") {
		t.Fatalf("pause: %d %s", code, out)
	}
	if code, _ := do(ap, "resume"); code != 0 || ap.st.Config().LocalPause {
		t.Fatal("resume")
	}
	if code, out := do(ap, "approvals"); code != 0 || !strings.Contains(out, "not running") {
		t.Fatalf("approvals: %d %s", code, out)
	}
	if code, _ := do(ap, "approve", "x"); code != 1 {
		t.Fatal("approve with no agent")
	}
	if code, out := do(ap, "stop"); code != 0 || !strings.Contains(out, "not running") {
		t.Fatalf("stop: %d %s", code, out)
	}
	if code, out := do(ap, "unpair"); code != 0 || !strings.Contains(out, "Unpaired") {
		t.Fatalf("unpair: %d %s", code, out)
	}
	if code, out := do(ap, "models"); code != 0 || !strings.Contains(out, "No models") {
		t.Fatalf("models: %d %s", code, out)
	}
}
