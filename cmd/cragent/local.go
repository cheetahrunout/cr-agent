package main

// The agent's local command line (ruling B86, decision 1): what the tray does on Windows, a host in a container does with
// `docker exec <agent> cragent <command>`. The command talks to the running agent over its control socket (internal/local),
// and the agent answers with the same code the tray's actions use: the same pairing, the same approval queue with the
// dialog's text and deadline, the same model import, the same token check, the same pause.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"time"

	cragentroot "github.com/cheetahrunout/cr-agent"
	"github.com/cheetahrunout/cr-agent/internal/approve"
	"github.com/cheetahrunout/cr-agent/internal/hf"
	"github.com/cheetahrunout/cr-agent/internal/link"
	"github.com/cheetahrunout/cr-agent/internal/local"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/status"
	"github.com/cheetahrunout/cr-agent/internal/store"
	"github.com/cheetahrunout/cr-agent/internal/trust"
	"github.com/cheetahrunout/cr-agent/internal/ui"
)

// localCommands are the subcommands that talk to a running agent.
var localCommands = map[string]string{
	"status":    "status [--health]       what the agent is doing; --health only answers whether it runs",
	"pair":      "pair <code>             pair with the hub using a code from the hub's Add a machine",
	"unpair":    "unpair                  forget this machine's key",
	"approvals": "approvals               list the downloads waiting for your answer",
	"approve":   "approve [id]            allow a waiting download (the oldest without an id)",
	"deny":      "deny [id]               deny a waiting download (the oldest without an id)",
	"models":    "models scan | models add <file>... | models add --all   add GGUF files you put in the model volume",
	"hf-token":  "hf-token [--clear]      store a Hugging Face token read from stdin, or remove it",
	"pause":     "pause                   stop sharing this machine",
	"resume":    "resume                  share it again",
	"changelog": "changelog               what changed in each version",
}

// subcommand runs a local command when args name one (Linux only: on Windows the tray does all of this, and the agent's
// command line is unchanged). "run" starts the agent itself, with the flags that follow.
func subcommand(args []string) (int, bool) {
	if runtime.GOOS == "windows" || len(args) == 0 {
		return 0, false
	}
	switch args[0] {
	case "run":
		os.Args = append([]string{os.Args[0]}, args[1:]...)
		return 0, false
	case "help", "-h", "--help":
		if len(args) == 1 {
			fmt.Println("usage: cragent run [flags]   start the agent\n       cragent <command>, run where the agent runs:")
			for _, k := range []string{"status", "pair", "unpair", "approvals", "approve", "deny", "models", "hf-token", "pause", "resume", "changelog"} {
				fmt.Println("  cragent " + localCommands[k])
			}
			return 0, true
		}
	}
	if _, ok := localCommands[args[0]]; !ok {
		if !strings.HasPrefix(args[0], "-") { // a word that is no command must not start a second agent
			fmt.Fprintln(os.Stderr, "cragent: unknown command "+args[0]+"; cragent help lists them")
			return 2, true
		}
		return 0, false
	}
	return runLocal(args), true
}

func runLocal(args []string) int {
	if args[0] == "changelog" {
		fmt.Print(cragentroot.Changelog)
		return 0
	}
	home := os.Getenv("CRAGENT_HOME")
	if home == "" {
		var err error
		if home, err = store.DefaultDir(); err != nil {
			fmt.Fprintln(os.Stderr, "cragent: no state folder:", err)
			return 2
		}
	}
	req := local.Request{Cmd: args[0], Args: args[1:]}
	if req.Cmd == "hf-token" && !(len(req.Args) == 1 && req.Args[0] == "--clear") {
		if len(req.Args) > 0 {
			fmt.Fprintln(os.Stderr, "cragent: the token is read from stdin, never from the command line: echo hf_... | docker exec -i <agent> cragent hf-token")
			return 2
		}
		line, err := bufio.NewReader(io.LimitReader(os.Stdin, 4096)).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			fmt.Fprintln(os.Stderr, "cragent: the token could not be read from stdin")
			return 2
		}
		req.Input = strings.TrimSpace(line)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if req.Cmd == "status" && len(req.Args) == 1 && req.Args[0] == "--health" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	code, err := local.Call(ctx, home, req, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent:", err)
		return 1
	}
	return code
}

// handleLocal answers a command on the control socket. Nothing here is reachable from a hub frame.
func (ap *app) handleLocal(ctx context.Context, r local.Request, out func(string)) int {
	usage := func() int { out("usage: cragent " + localCommands[r.Cmd]); return 2 }
	switch r.Cmd {
	case "status":
		if len(r.Args) == 1 && r.Args[0] == "--health" {
			out("ok")
			return 0
		}
		if len(r.Args) != 0 {
			return usage()
		}
		for _, l := range ap.statusText() {
			out(l)
		}
		return 0
	case "pair":
		if len(r.Args) != 1 {
			return usage()
		}
		out("Pairing with the hub…")
		slug, err := ap.pair(r.Args[0], func() {
			out("This machine was paired before. In the hub, choose Replace key or Pair as new.")
		})
		if err != nil {
			out(pairingMessage(err))
			return 1
		}
		out("Paired as " + slug + ". The machine key is in the state volume; the pairing code is not needed any more.")
		return 0
	case "unpair":
		if len(r.Args) != 0 {
			return usage()
		}
		if err := ap.a.Unpair(); err != nil {
			out("The machine key could not be removed: " + err.Error())
			return 1
		}
		out("Unpaired: the machine key was removed from the state volume. Pair again with a new code from the hub.")
		return 0
	case "approvals":
		return ap.listApprovals(out)
	case "approve", "deny":
		if len(r.Args) > 1 {
			return usage()
		}
		return ap.decide(r, out)
	case "models":
		return ap.localModels(ctx, r, out)
	case "hf-token":
		return ap.localToken(ctx, r, out)
	case "pause", "resume":
		if len(r.Args) != 0 {
			return usage()
		}
		ap.a.SetPaused(r.Cmd == "pause", true)
		if r.Cmd == "pause" {
			out("Paused: this machine is not shared until you resume it.")
		} else {
			out("Resumed: this machine is shared again.")
		}
		return 0
	}
	out("cragent: unknown command " + r.Cmd)
	return 2
}

// statusText is `cragent status`: the tray's status line and About, as text.
func (ap *app) statusText() []string {
	paired := ap.paired()
	in := ap.a.Snapshot(paired)
	line, _ := status.Line(in)
	c := ap.st.Config()
	where := "native"
	if ap.runtime() == protocol.RuntimeContainer {
		where = "container"
	}
	out := []string{"CR Agent " + version + " (" + where + "), llama.cpp " + llamaTag, "Status: " + line}
	if paired && c.Slug != "" {
		out = append(out, "Machine: "+c.Slug+" on "+link.OpenURL(c.Hub))
	}
	if !paired {
		out = append(out, "Not paired: run cragent pair <code>, with a code from the hub's Add a machine, or start with CR_PAIR_CODE set.")
	}
	if ap.ownServer != "" {
		out = append(out, ownServerText(ap.ownServer, ap.a.ServerAnswers()))
		r := ap.a.ServerReport()
		kind := "one model"
		if r.Router {
			kind = "router mode"
		}
		out = append(out, fmt.Sprintf("Your server: %s, %d slots, build %s; the hub is offered:", kind, r.Slots, r.Build))
		for _, m := range r.Models {
			out = append(out, fmt.Sprintf("  %s  %s, %d context per person, images %v", m.ModelID, m.State, m.Ctx, m.Vision))
		}
	} else {
		engine := in.Engine
		if in.ModelID != "" {
			engine += " (" + in.ModelID + ")"
		}
		out = append(out, "Engine: "+engine)
		if ap.mm != nil {
			out = append(out, "Model folder: "+ap.mm.Dir())
		}
		out = append(out, driverText(ap.a.Driver()))
	}
	if in.Paused {
		out = append(out, "Paused on this machine: cragent resume shares it again.")
	}
	if ap.q != nil {
		if n := len(ap.q.List()); n > 0 {
			out = append(out, fmt.Sprintf("Downloads waiting for your answer: %d (cragent approvals)", n))
		}
	}
	ap.mu.Lock()
	out = append(out, "Hugging Face token: "+string(ap.hfState))
	ap.mu.Unlock()
	out = append(out, ap.imageLines()...)
	for _, k := range trust.Keys() {
		out = append(out, "Release key id: "+k.ID.String())
	}
	if c.KeyID != "" {
		out = append(out, "This machine's key id: "+c.KeyID)
	}
	return out
}

func (ap *app) listApprovals(out func(string)) int {
	if ap.q == nil {
		out("This agent asks for no approvals: downloads from publishers outside the built-in list are denied.")
		return 0
	}
	items := ap.q.List()
	if len(items) == 0 {
		out("No download is waiting for your answer.")
		return 0
	}
	for _, it := range items {
		left := time.Until(it.Deadline).Round(time.Second)
		if left < 0 {
			left = 0
		}
		out("id: " + it.ID + " (answer within " + left.String() + ", or it is denied)")
		for _, l := range strings.Split(it.Text, "\n") {
			out("  " + l)
		}
		out("  cragent approve " + it.ID + "   or   cragent deny " + it.ID)
	}
	return 0
}

func (ap *app) decide(r local.Request, out func(string)) int {
	if ap.q == nil {
		out("No download is waiting for your answer.")
		return 1
	}
	id := ""
	if len(r.Args) == 1 {
		id = r.Args[0]
	}
	it, err := ap.q.Decide(id, r.Cmd == "approve")
	if errors.Is(err, approve.ErrNothingWaiting) {
		out("No download is waiting for an answer" + map[bool]string{true: " with id " + id, false: ""}[id != ""] + ".")
		return 1
	}
	if r.Cmd == "approve" {
		out("Allowed: " + it.Label + ". The download starts now; this repo, commit and files are remembered.")
	} else {
		out("Denied: " + it.Label + ".")
	}
	ap.requestRefresh()
	return 0
}

// localModels is the tray's Add model files… (ruling B64) as commands: the host's command is the approval.
func (ap *app) localModels(ctx context.Context, r local.Request, out func(string)) int {
	if ap.mm == nil {
		out("This agent relays to the host's own server and has no model folder.")
		return 1
	}
	if len(r.Args) == 0 || (r.Args[0] != "scan" && r.Args[0] != "add") {
		out("usage: cragent " + localCommands["models"])
		return 2
	}
	s := ap.mm.Scan()
	if r.Args[0] == "scan" {
		if len(s.Found) == 0 {
			out(ui.NothingToAddText(s))
		}
		for _, f := range s.Found {
			out("  " + f.Key + "  (" + ui.HumanSize(f.Size) + ")")
		}
		if len(s.Found) > 0 {
			out("To add them: cragent models add <file> ...   or   cragent models add --all")
		}
		if len(s.Refused) > 0 {
			out(ui.RefusedText(s))
		}
		return 0
	}
	keys := r.Args[1:]
	if len(keys) == 1 && keys[0] == "--all" {
		keys = nil
		for _, f := range s.Found {
			keys = append(keys, f.Key)
		}
	}
	if len(keys) == 0 {
		out("Name the files to add (as cragent models scan lists them), or --all.")
		return 2
	}
	picks := s.Picks(keys)
	if len(picks) != len(keys) {
		out("Not every file named is in the scan: run cragent models scan, and use the names it lists.")
		return 1
	}
	if !ap.adding.CompareAndSwap(false, true) {
		out("An import is already running.")
		return 1
	}
	defer ap.adding.Store(false)
	last := time.Now()
	progress := func(file string, done, total int64) {
		if time.Since(last) < 2*time.Second || total <= 0 {
			return
		}
		last = time.Now()
		out(fmt.Sprintf("  checking %s: %d %%", file, done*100/total))
	}
	failed := false
	importAndTell(ctx, ap.mm, picks, progress, ap.requestRefresh, func(text string) {
		failed = strings.Contains(text, "not added") || strings.Contains(text, "could not")
		for _, l := range strings.Split(text, "\n") {
			out(l)
		}
	})
	if failed {
		return 1
	}
	return 0
}

func (ap *app) localToken(ctx context.Context, r local.Request, out func(string)) int {
	if ap.hf == nil {
		out("This agent relays to the host's own server and downloads nothing.")
		return 1
	}
	if len(r.Args) == 1 && r.Args[0] == "--clear" {
		if err := ap.clearHFToken(); err != nil {
			out(err.Error())
			return 1
		}
		out("The Hugging Face token was removed from the state volume.")
		return 0
	}
	if r.Input == "" {
		out("No token was given on stdin.")
		return 2
	}
	if err := ap.saveHFToken(ctx, r.Input); err != nil {
		out(err.Error())
		return 1
	}
	out("The token was saved in the state volume. It is sent only to huggingface.co, never to the hub.")
	return 0
}

// saveHFToken checks a token with Hugging Face and stores it: the tray's dialog and the command line both come here.
func (ap *app) saveHFToken(ctx context.Context, tok string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	state, err := ap.hf.CheckToken(ctx, tok)
	switch {
	case err != nil:
		return errors.New("Hugging Face could not be reached to check the token. Nothing was saved.")
	case state == hf.TokenInvalid:
		return errors.New("Hugging Face did not accept that token. Nothing was saved.")
	}
	if err := ap.st.WriteSecret(store.SecretHFToken, []byte(tok)); err != nil {
		return errors.New("The token could not be saved on this PC.")
	}
	ap.mu.Lock()
	ap.hfToken, ap.hfState = tok, hf.TokenPresent
	ap.mu.Unlock()
	ap.log.Info("hugging face token saved") // never the token
	ap.requestRefresh()
	return nil
}

// clearHFToken removes the stored token: the tray's dialog (an empty token) and the command line both come here.
func (ap *app) clearHFToken() error {
	if err := ap.st.DeleteSecret(store.SecretHFToken); err != nil {
		return errors.New("The token could not be removed.")
	}
	ap.mu.Lock()
	ap.hfToken, ap.hfState = "", hf.TokenAbsent
	ap.mu.Unlock()
	ap.requestRefresh()
	return nil
}
