package main

// The agent's local command line (ruling B86, decision 1; issue #7): what the tray does on Windows, a host does with
// `cragent <option>` in a terminal, and in a container with `docker exec <agent> cragent <command>`. The words are
// internal/cli's one table, both spellings. A command talks to the running agent over its control channel (internal/local:
// a Unix socket in the container, a named pipe of this user on Windows), and the agent answers with the same code the
// tray's actions use: the same pairing, the same approval queue with the dialog's text and deadline, the same model
// import, the same token check, the same pause, the same update. On Windows, with no agent running, a command that needs
// none is answered here, from the same code, by an agent of this folder made for that one command (offline).

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	cragentroot "github.com/cheetahrunout/cr-agent"
	"github.com/cheetahrunout/cr-agent/internal/approve"
	"github.com/cheetahrunout/cr-agent/internal/cli"
	"github.com/cheetahrunout/cr-agent/internal/connector"
	"github.com/cheetahrunout/cr-agent/internal/container"
	"github.com/cheetahrunout/cr-agent/internal/hf"
	"github.com/cheetahrunout/cr-agent/internal/layout"
	"github.com/cheetahrunout/cr-agent/internal/link"
	"github.com/cheetahrunout/cr-agent/internal/local"
	"github.com/cheetahrunout/cr-agent/internal/models"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/status"
	"github.com/cheetahrunout/cr-agent/internal/store"
	"github.com/cheetahrunout/cr-agent/internal/tray"
	"github.com/cheetahrunout/cr-agent/internal/trust"
	"github.com/cheetahrunout/cr-agent/internal/ui"
	"github.com/cheetahrunout/cr-agent/internal/updater"
)

// inContainer is true where the agent runs as the container's service: what makes no sense there says why.
func inContainer() bool { return container.Runtime() == protocol.RuntimeContainer }

// command runs an option that does one thing and exits (cli.Exits), and returns the exit code: 0, or 1 with the reason
// printed, or 2 for a command line that is wrong.
func command(inv cli.Invocation) int {
	o, err := parseFlags(inv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent:", err)
		return 2
	}
	switch inv.Cmd {
	case "help":
		fmt.Print(cli.Help(runtime.GOOS != "windows"))
		return 0
	case "version":
		for _, l := range versionLines() {
			fmt.Println(l)
		}
		return 0
	case "changelog":
		fmt.Print(cragentroot.Changelog)
		return 0
	}
	if opt, _ := cli.Lookup(inv.Cmd); opt.Container != "" && (inContainer() || runtime.GOOS != "windows") {
		fmt.Fprintln(os.Stderr, "cragent "+inv.Cmd+": not here: "+opt.Container+".")
		return 1
	}
	home, root, managed, err := homeFor(o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent: no state folder:", err)
		return 2
	}
	switch inv.Cmd { // these two are this PC's, not the agent's: no agent is asked
	case "logs":
		return showLogs(home, inv.Args)
	case "autostart":
		return autostart(root, managed, inv.Args[0] == "on")
	}
	req, code := request(inv)
	if code != 0 {
		return code
	}
	ctx, stop := interruptContext(context.Background(), os.Interrupt)
	defer stop()
	health := req.Cmd == "status" && len(req.Args) == 1 && req.Args[0] == "--health"
	if health {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	code, err = local.Call(ctx, home, req, os.Stdout)
	switch {
	case err == nil:
		return code
	case !errors.Is(err, local.ErrNoAgent) || runtime.GOOS != "windows" || health:
		fmt.Fprintln(os.Stderr, "cragent:", err)
		return 1
	case local.Running(home) && req.Cmd == "status": // what the settings say (offlineStatus); its own state is in its tray
	case local.Running(home):
		return olderAgent(req, root)
	}
	return offline(ctx, home, root, managed, o, req)
}

// versionLines is cragent --version.
func versionLines() []string {
	return []string{"CR Agent " + version, "Engine: llama.cpp " + llamaTag,
		"Protocol: " + protocol.Proto + " (" + protocol.ProtoConnector + " with your own server)"}
}

// homeFor is the state folder a command works on: --home, CRAGENT_HOME, the install folder, or the default.
func homeFor(o options) (home, root string, managed bool, err error) {
	if exe, err := os.Executable(); err == nil {
		root, _, managed = layout.Find(exe)
	}
	home = o.home
	if home == "" && managed {
		home = root
	}
	if home == "" {
		home, err = store.DefaultDir()
	}
	return home, root, managed, err
}

// request turns a command into what the running agent is sent: a path made absolute here (the agent runs in another
// folder), a token read here (never from the command line).
func request(inv cli.Invocation) (local.Request, int) {
	req := local.Request{Cmd: inv.Cmd, Args: inv.Args}
	switch req.Cmd {
	case "add-model":
		if len(req.Args) == 1 && !inContainer() {
			if _, err := os.Stat(req.Args[0]); err == nil {
				if abs, err := filepath.Abs(req.Args[0]); err == nil {
					req.Args[0] = abs
				}
			}
		}
	case "hf-token":
		if len(req.Args) > 0 {
			fmt.Fprintln(os.Stderr, "cragent: the token is never taken from the command line. Type it when asked, or pipe it in:"+
				" echo hf_... | cragent hf-token (in a container: | docker compose exec -T agent cragent hf-token)")
			return req, 2
		}
		tok, err := readToken()
		if err != nil {
			fmt.Fprintln(os.Stderr, "cragent:", err)
			return req, 2
		}
		req.Input = tok
	}
	return req, 0
}

// readToken reads a Hugging Face token: from the file CR_HF_TOKEN_FILE names, else asked in the console without showing
// it, else the first line of stdin.
func readToken() (string, error) {
	if path := os.Getenv("CR_HF_TOKEN_FILE"); path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("CR_HF_TOKEN_FILE: %w", err)
		}
		if len(b) > 4096 {
			return "", errors.New("CR_HF_TOKEN_FILE: the file is too large for a token")
		}
		line, _, _ := strings.Cut(string(b), "\n")
		if tok := strings.TrimSpace(line); tok != "" {
			return tok, nil
		}
		return "", errors.New("CR_HF_TOKEN_FILE: the file is empty")
	}
	if isConsole(os.Stdin) {
		tok, err := readSecret("Hugging Face token (it is not shown as you type): ")
		if err != nil {
			return "", err
		}
		if tok == "" {
			return "", errors.New("no token was typed; nothing was changed")
		}
		return tok, nil
	}
	line, err := bufio.NewReader(io.LimitReader(os.Stdin, 4096)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", errors.New("the token could not be read from stdin")
	}
	if tok := strings.TrimSpace(line); tok != "" {
		return tok, nil
	}
	return "", errors.New("no token was given on stdin")
}

// showLogs is cragent --logs: the log folder, opened in Explorer unless --no-open.
func showLogs(home string, args []string) int {
	dir := filepath.Join(home, "logs")
	open := true
	for _, a := range args {
		if a != "--no-open" {
			fmt.Fprintln(os.Stderr, "cragent: --logs takes only --no-open")
			return 2
		}
		open = false
	}
	fmt.Println(dir)
	if open && !inContainer() {
		if err := ui.Open(dir); err != nil {
			fmt.Fprintln(os.Stderr, "cragent: the folder could not be opened:", err)
			return 1
		}
	}
	return 0
}

// olderAgent answers when an agent runs for this folder but has no control pipe: a version before 0.2.11, in the tray.
func olderAgent(req local.Request, root string) int {
	if req.Cmd == "stop" && closeTrayWindow(root) {
		fmt.Println("CR Agent was asked to quit, as its tray's Quit does. This PC goes offline in the hub.")
		return 0
	}
	fmt.Println("CR Agent is running in the tray, in a version that does not answer commands from a terminal. " +
		"Quit it there (or run cragent --stop) and run this again.")
	return 1
}

// offline answers a command with no agent running (Windows): an agent of this folder made for this one command, with no
// link to the hub, no engine and no download, answers it with the same code a running agent would.
func offline(ctx context.Context, home, root string, managed bool, o options, req local.Request) int {
	st, err := store.Open(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent: cannot open the agent's folder:", err)
		return 1
	}
	lw := newLogWriter(st.LogPath())
	lw.quiet()
	defer lw.Close()
	log := slog.New(slog.NewJSONHandler(lw, nil))
	ap := &app{o: o, st: st, log: log, root: root, managed: managed, refresh: make(chan struct{}, 1), quit: make(chan struct{}, 1),
		hfState: hf.TokenAbsent, tr: tray.New(func(tray.Action, string) {})}
	ap.ownServer = st.Config().ServerAddr
	if v := os.Getenv("CR_SERVER"); v != "" {
		ap.ownServer, ap.ownServerEnv = v, true
	}
	switch req.Cmd {
	case "models", "add-model", "remove-model":
		if ap.ownServer == "" {
			mm, err := models.New(models.Options{Store: st, Dir: st.ModelsDir(), Log: log, NoResume: true})
			if err != nil {
				fmt.Fprintln(os.Stderr, "cragent: model folder:", err)
				return 1
			}
			defer mm.Close()
			ap.mm = mm
		}
	case "hf-token", "hf-token-clear":
		if ap.ownServer == "" {
			if ap.hf, err = hf.New(hf.Options{Base: o.hfBase, UserAgent: "cr-agent/" + version}); err != nil {
				fmt.Fprintln(os.Stderr, "cragent:", err)
				return 1
			}
		}
	case "check-update", "strata":
		if managed {
			if ap.up, err = updater.New(updater.Config{Root: root, Version: version, Store: st, Keys: trust.Keys(), Base: o.releaseBase, Log: log}); err != nil {
				fmt.Fprintln(os.Stderr, "cragent:", err)
				return 1
			}
		}
	}
	return ap.handleLocal(ctx, req, func(s string) { fmt.Println(s) })
}

// usageOf is the one usage line of a command, from the table.
func usageOf(cmd string) string {
	if o, ok := cli.Lookup(cmd); ok {
		l := "cragent --" + o.Name
		if o.Arg != "" {
			if o.OptArg {
				l += " [" + strings.Trim(o.Arg, "<>") + "]"
			} else {
				l += " " + o.Arg
			}
		}
		return "usage: " + l + "   " + o.Help
	}
	return "usage: cragent --help lists the commands"
}

// notRunning is what a command that needs a running agent says when none runs.
const notRunning = "CR Agent is not running on this PC."

// handleLocal answers a command on the control channel, or one typed while no agent runs (ap.a is then nil). Nothing here
// is reachable from a hub frame.
func (ap *app) handleLocal(ctx context.Context, r local.Request, out func(string)) int {
	usage := func() int { out(usageOf(r.Cmd)); return 2 }
	running := ap.a != nil
	switch r.Cmd {
	case "front": // which way this agent runs, for cragent's "already running" message
		out(ap.front())
		return 0
	case "status":
		if len(r.Args) == 1 && r.Args[0] == "--health" {
			out("ok")
			return 0
		}
		if len(r.Args) != 0 {
			return usage()
		}
		lines := ap.offlineStatus
		if running {
			lines = ap.statusText
		}
		for _, l := range lines() {
			out(l)
		}
		return 0
	case "pair":
		if len(r.Args) != 1 {
			return usage()
		}
		if !running {
			out(notRunning + " cragent --pair <code> pairs it and runs it in this window.")
			return 1
		}
		if runtime.GOOS == "windows" && ap.st.Paired() {
			// The command line's code is used once: a PC with a key ignores it (issue #7). The tray's Pair again… stays.
			out("This PC is already paired as " + ap.st.Config().Slug + ", so the code is not used. To pair it again, run cragent --unpair first.")
			return 1
		}
		out("Pairing with the hub…")
		slug, err := ap.pair(r.Args[0], func() {
			out("This machine was paired before. In the hub, choose Replace key or Pair as new.")
		})
		if err != nil {
			out(pairingMessage(err))
			return 1
		}
		out("Paired as " + slug + ". The machine key is kept " + ap.savedWhere() + "; the pairing code is not needed any more.")
		return 0
	case "unpair":
		if len(r.Args) != 0 {
			return usage()
		}
		var err error
		if running {
			err = ap.a.Unpair()
		} else {
			err = ap.st.Unpair()
		}
		if err != nil {
			out("The machine key could not be removed: " + err.Error())
			return 1
		}
		out("Unpaired: the machine key was removed " + ap.removedWhere() + ". Pair again with a new code from the hub (cragent --pair <code>).")
		return 0
	case "approvals":
		if !running {
			out(notRunning + " No download is waiting.")
			return 0
		}
		return ap.listApprovals(out)
	case "approve", "deny":
		if len(r.Args) > 1 {
			return usage()
		}
		if !running {
			out(notRunning + " No download is waiting.")
			return 1
		}
		return ap.decide(r, out)
	case "models":
		return ap.localModels(ctx, r, out)
	case "add-model":
		if len(r.Args) != 1 {
			return usage()
		}
		return ap.addModel(ctx, r.Args[0], out)
	case "remove-model":
		if len(r.Args) != 1 {
			return usage()
		}
		return ap.removeModel(r.Args[0], out)
	case "hf-token":
		if len(r.Args) == 1 && r.Args[0] == "--clear" { // the container's older spelling
			return ap.localToken(ctx, local.Request{Cmd: "hf-token-clear"}, out)
		}
		return ap.localToken(ctx, r, out)
	case "hf-token-clear":
		return ap.localToken(ctx, r, out)
	case "pause", "resume":
		if len(r.Args) != 0 {
			return usage()
		}
		pause := r.Cmd == "pause"
		if !running { // saved: the agent starts paused, or not, as the tray's switch is kept
			if err := ap.st.Update(func(c *store.Config) { c.LocalPause = pause }); err != nil {
				out("The choice could not be saved on this PC.")
				return 1
			}
			out(notRunning + map[bool]string{true: " It starts paused next time: cragent --resume shares it again.",
				false: " It shares this PC again when it next starts."}[pause])
			return 0
		}
		ap.a.SetPaused(pause, true)
		if pause {
			out("Paused: this machine is not shared until you resume it.")
		} else {
			out("Resumed: this machine is shared again.")
		}
		return 0
	case "stop":
		if !running {
			out(notRunning)
			return 0
		}
		out("CR Agent is quitting " + ap.front() + ": this PC goes offline in the hub.")
		local.AfterReply(ctx, func() { ap.exit(0) })
		return 0
	case "strata":
		if len(r.Args) != 1 || (r.Args[0] != "on" && r.Args[0] != "off") {
			return usage()
		}
		return ap.localStrata(r.Args[0] == "on", out)
	case "check-update":
		return ap.checkUpdate(ctx, out)
	case "update":
		if !running {
			out(notRunning)
			return 1
		}
		return ap.installNewest(ctx, out, true)
	case "own-server":
		if len(r.Args) < 1 || len(r.Args) > 2 || !running {
			return usage()
		}
		return ap.ownServerCommand(ctx, r.Args, out)
	case "managed":
		if !running {
			return usage()
		}
		return ap.managedCommand(ctx, out)
	}
	out("cragent: unknown command " + r.Cmd)
	return 2
}

// front says which way this agent runs.
func (ap *app) front() string {
	switch {
	case ap.win != nil:
		return "in a window"
	case ap.runtime() == protocol.RuntimeContainer:
		return "in a container"
	case ap.o.noTray:
		return "as a console program"
	}
	return "in the tray"
}

// removedWhere says where the agent's state was removed from, in the words of its platform.
func (ap *app) removedWhere() string {
	if ap.runtime() == protocol.RuntimeContainer {
		return "from the state volume"
	}
	return "from this PC"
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
	if runtime.GOOS == "windows" {
		out = append(out, "Runs: "+ap.front())
	}
	if paired && c.Slug != "" {
		out = append(out, "Machine: "+c.Slug+" on "+link.OpenURL(c.Hub))
	}
	if !paired {
		out = append(out, "Not paired: run cragent pair <code>, with a code from the hub's Add a machine, or start with CR_PAIR_CODE set.")
	}
	if ap.ownServer != "" {
		out = append(out, "Mode: your own server")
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
		out = append(out, "Mode: managed (CR Agent runs the models)")
		engine := in.Engine
		if in.ModelID != "" {
			engine += " (" + in.ModelID + ")"
		}
		out = append(out, "Engine: "+engine)
		if ap.mm != nil {
			out = append(out, "Model folder: "+ap.mm.Dir())
			out = append(out, modelsCount(ap.mm.Models()))
		}
		if s := ap.strataMenuState(); s != "" {
			out = append(out, "Strata: "+s)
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
	if ap.up != nil {
		if v := ap.available.Load(); v != "" {
			out = append(out, "Update available: CR Agent "+v+", checked against the release key (cragent --update installs it)")
		} else {
			out = append(out, "Update available: none known (cragent --check-update asks now)")
		}
	}
	out = append(out, ap.imageLines()...)
	for _, k := range trust.Keys() {
		out = append(out, "Release key id: "+k.ID.String())
	}
	if c.KeyID != "" {
		out = append(out, "This machine's key id: "+c.KeyID)
	}
	return out
}

// offlineStatus is `cragent status` with no agent running: what this PC's settings say.
func (ap *app) offlineStatus() []string {
	c := ap.st.Config()
	out := []string{"CR Agent " + version + ", llama.cpp " + llamaTag,
		"Status: not running (cragent runs it in this window; the Start menu runs it in the tray)"}
	if local.Running(ap.st.Dir()) { // an agent before 0.2.11, which has no control pipe
		out[1] = "Status: running in the tray, in a version that does not answer commands from a terminal; what its settings say:"
	}
	if ap.st.Paired() {
		out = append(out, "Machine: "+c.Slug+" on "+link.OpenURL(c.Hub))
	} else {
		out = append(out, "Not paired: cragent --pair <code>, with a code from the hub's Add a machine.")
	}
	if ap.ownServer != "" {
		out = append(out, "Mode: your own server at "+ap.ownServer)
	} else {
		out = append(out, "Mode: managed (CR Agent runs the models)", "Model folder: "+ap.st.ModelsDir())
		if c.Strata {
			out = append(out, "Strata: on")
		} else if runtime.GOOS == "windows" {
			out = append(out, "Strata: off")
		}
	}
	if c.LocalPause {
		out = append(out, "Paused on this machine: cragent resume shares it again.")
	}
	if _, err := ap.st.ReadSecret(store.SecretHFToken); err == nil {
		out = append(out, "Hugging Face token: present")
	} else {
		out = append(out, "Hugging Face token: absent")
	}
	return out
}

func modelsCount(ms []protocol.LocalModel) string {
	ready := 0
	for _, m := range ms {
		if m.State == models.StateReady {
			ready++
		}
	}
	return fmt.Sprintf("Models: %d on this PC, %d ready (cragent --models lists them)", len(ms), ready)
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

// localModels is cragent models (the list), and the container's models scan and models add: the tray's Add model files…
// (ruling B64) as commands, the host's command being the approval.
func (ap *app) localModels(ctx context.Context, r local.Request, out func(string)) int {
	if ap.mm == nil {
		out("This agent relays to the host's own server and has no model folder.")
		if ap.a != nil {
			for _, m := range ap.a.ServerReport().Models {
				out(fmt.Sprintf("  %s  %s (on your server)", m.ModelID, m.State))
			}
		}
		return 1
	}
	if len(r.Args) == 0 {
		ms := ap.mm.Models()
		if len(ms) == 0 {
			out("No models on this PC yet. Load one from the hub, or add a GGUF file in the model folder with cragent --add-model <file>.")
			return 0
		}
		out("Models in " + ap.mm.Dir() + ":")
		for _, m := range ms {
			size := ""
			if m.SizeBytes != nil {
				size = ui.HumanSize(*m.SizeBytes)
			}
			from := m.Repo
			if strings.HasPrefix(m.Repo, models.LocalOwner+"/") {
				from = "added by you"
			}
			out(fmt.Sprintf("  %-44s %-12s %9s  %s", m.ModelID, m.State, size, from))
		}
		return 0
	}
	if r.Args[0] != "scan" && r.Args[0] != "add" {
		out("usage: cragent models | cragent models scan | cragent models add <file>... | cragent models add --all")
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
	return ap.importKeys(ctx, s, keys, out)
}

// addModel is cragent --add-model <file or folder>: a file in the model folder, or every file found in a folder of it (the
// model folder itself included). Only the model folder is looked in, as the tray's Add model files… does.
func (ap *app) addModel(ctx context.Context, arg string, out func(string)) int {
	if ap.mm == nil {
		out("This agent relays to the host's own server and has no model folder.")
		return 1
	}
	dir := ap.mm.Dir()
	rel := filepath.ToSlash(arg)
	if filepath.IsAbs(arg) {
		r, err := filepath.Rel(dir, arg)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			out("CR Agent adds only files in its model folder, " + dir + ". Move or copy the file there (or choose another folder with cragent --models-dir), then run this again.")
			return 1
		}
		rel = filepath.ToSlash(r)
	}
	rel = strings.Trim(rel, "/")
	s := ap.mm.Scan()
	var keys []string
	for _, f := range s.Found {
		match := rel == "." || rel == "" || f.Key == rel || strings.HasPrefix(f.Key, rel+"/") || (f.Base != "" && f.Base == rel)
		for _, part := range f.Files {
			match = match || part == rel || (f.Base != "" && f.Base+"/"+part == rel)
		}
		if match {
			keys = append(keys, f.Key)
		}
	}
	if len(keys) == 0 {
		for _, rf := range s.Refused {
			if rf.Name == rel || strings.HasPrefix(rf.Name, rel+"/") {
				out(rf.Name + " cannot be added: " + rf.Why + ".")
				return 1
			}
		}
		for _, m := range ap.mm.Models() {
			for _, f := range m.Files {
				if f.Path == rel || strings.HasSuffix(rel, "/"+f.Path) {
					out(arg + " is already added, as " + m.ModelID + ".")
					return 0
				}
			}
		}
		out("Nothing to add at " + arg + ". " + ui.NothingToAddText(s))
		return 1
	}
	return ap.importKeys(ctx, s, keys, out)
}

// importKeys adds the files a scan found, by their keys: the hash of each, with progress, as the tray's import.
func (ap *app) importKeys(ctx context.Context, s models.Scan, keys []string, out func(string)) int {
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
	for _, p := range picks {
		out("Adding " + p.Key + " (" + ui.HumanSize(p.Size) + "): its contents are checked first, which takes a while for a large file.")
	}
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

// removeModel is cragent --remove-model <id>: the hub's delete, typed on this PC. A file the host added is forgotten and
// stays; a download's files go. A loaded model is refused.
func (ap *app) removeModel(id string, out func(string)) int {
	if ap.mm == nil {
		out("This agent relays to the host's own server: its models are the server's own.")
		return 1
	}
	var found *protocol.LocalModel
	for _, m := range ap.mm.Models() {
		if m.ModelID == id {
			found = &m
			break
		}
	}
	if found == nil {
		out("No model with the id " + id + " is on this PC: cragent --models lists them.")
		return 1
	}
	loaded := false
	if ap.a != nil {
		in := ap.a.Snapshot(true)
		loaded = in.ModelID == id && in.Engine != protocol.EngineUnloaded && in.Engine != protocol.EngineError
	}
	if err := ap.mm.Delete(id, loaded); err != nil {
		out("The model was not removed: " + err.Message + ".")
		return 1
	}
	if strings.HasPrefix(found.Repo, models.LocalOwner+"/") {
		out("Forgot " + id + ". Its file stays where it is: you added it yourself, and cragent --add-model can add it again.")
	} else {
		out("Removed " + id + " and its downloaded files.")
	}
	ap.requestRefresh()
	return 0
}

func (ap *app) localToken(ctx context.Context, r local.Request, out func(string)) int {
	if ap.hf == nil {
		out("This agent relays to the host's own server and downloads nothing.")
		return 1
	}
	if r.Cmd == "hf-token-clear" {
		if err := ap.clearHFToken(); err != nil {
			out(err.Error())
			return 1
		}
		out("The Hugging Face token was removed " + ap.removedWhere() + ".")
		return 0
	}
	if r.Input == "" {
		out("No token was given.")
		return 2
	}
	if err := ap.saveHFToken(ctx, r.Input); err != nil {
		out(err.Error())
		return 1
	}
	out("The token was saved " + ap.savedWhere() + ". It is sent only to huggingface.co, never to the hub.")
	return 0
}

func (ap *app) savedWhere() string {
	if ap.runtime() == protocol.RuntimeContainer {
		return "in the state volume"
	}
	return "on this PC"
}

// localStrata is cragent --strata on|off: the tray's Strata engine… item, typed.
func (ap *app) localStrata(on bool, out func(string)) int {
	if runtime.GOOS != "windows" || inContainer() {
		out("Strata runs on Windows only; this agent has no Strata.")
		return 1
	}
	if ap.ownServer != "" {
		out("This agent relays to your own server: Strata is not used.")
		return 1
	}
	if !on {
		if !ap.st.Config().Strata {
			out("Strata is already off.")
			return 0
		}
		if err := ap.strataOff(); err != nil {
			out(err.Error())
			return 1
		}
		out("Strata is off. Its files were removed from this PC.")
		return 0
	}
	if !ap.st.Config().Strata {
		if err := ap.strataOn(); err != nil {
			out(err.Error())
			return 1
		}
	}
	switch {
	case ap.a == nil:
		out("Strata is on. CR Agent fetches it (about 1.3 GB) from its own signed release, and checks every file, the next time it starts.")
	case ap.up == nil:
		out("Strata is on, but this copy of the agent was not installed by the installer, so it cannot fetch it.")
	default:
		out("Strata is on. It is being fetched (about 1.3 GB) from CR Agent's own signed release and every file checked; cragent --status says when it is ready.")
		go ap.installStrata(false)
	}
	return 0
}

// checkUpdate is cragent --check-update: the daily check of the signed latest release, now.
func (ap *app) checkUpdate(ctx context.Context, out func(string)) int {
	if ap.up == nil {
		out("This copy of CR Agent was not installed by the installer, so it does not update itself.")
		return 1
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if _, err := ap.up.CheckLatest(ctx); err != nil {
		out("The newest release could not be checked: " + err.Error() + ".")
		return 1
	}
	v := ap.up.UpdateAvailable()
	ap.available.Store(v)
	ap.requestRefresh()
	if v == "" {
		out("CR Agent " + version + " is the newest signed release.")
		return 0
	}
	out("CR Agent " + v + " is available, checked against the release key (this PC runs " + version + "). cragent --update installs it.")
	return 0
}

// installNewest is cragent --update: the newest signed release, checked, downloaded and verified as the tray's Install
// update does, then the agent starts again as that version where it runs (its launcher, or the console program, starts it).
// hold keeps the restart until the command's answer is written.
func (ap *app) installNewest(ctx context.Context, out func(string), hold bool) int {
	if ap.up == nil || ap.a == nil {
		out("This copy of CR Agent was not installed by the installer, so it does not update itself.")
		return 1
	}
	out("Checking the newest signed release…")
	if code := ap.checkUpdate(ctx, out); code != 0 {
		out("Nothing was installed.")
		return code
	}
	v := ap.available.Load()
	if v == "" {
		return 0
	}
	out("Installing CR Agent " + v + ": it is downloaded and checked against the release key. Any answer running now stops.")
	if hold {
		ap.restartHold.Store(1)
		defer ap.restartHold.CompareAndSwap(1, 0)
	}
	if err := ap.a.InstallUpdate(v); err != nil {
		out("The update did not install: " + err.Error() + ".")
		return 1
	}
	out("CR Agent " + v + " is installed. It starts again " + ap.front() + " now.")
	if hold && ap.restartHold.CompareAndSwap(2, 0) {
		local.AfterReply(ctx, func() { ap.exit(layout.ExitRestart) })
	}
	return 0
}

// ownServerCommand is cragent --own-server sent to a running agent: saved as the tray saves it, then the agent starts again
// in the new mode where it runs.
func (ap *app) ownServerCommand(ctx context.Context, args []string, out func(string)) int {
	if ap.ownServerEnv {
		out("CR_SERVER chose this agent's server where it was started; change it there.")
		return 1
	}
	addr, err := connector.ParseAddr(args[0])
	if err != nil {
		out("CR Agent cannot use that address: " + err.Error() + ".")
		return 1
	}
	keyFile := ""
	if len(args) == 2 {
		keyFile = args[1]
		if _, err := connector.ReadKeyFile(keyFile); err != nil {
			out(err.Error() + ". Nothing was changed.")
			return 1
		}
	}
	if err := ap.saveOwnServer(addr, keyFile); err != nil {
		out(err.Error())
		return 1
	}
	out(strings.ReplaceAll(ui.OwnServerText(addr), "\n\n", " "))
	return ap.restartCommand(ctx, out)
}

// managedCommand is cragent --managed sent to a running agent.
func (ap *app) managedCommand(ctx context.Context, out func(string)) int {
	if ap.ownServerEnv {
		out("CR_SERVER chose this agent's server where it was started; change it there.")
		return 1
	}
	if ap.ownServer == "" {
		out("CR Agent already runs the models on this PC.")
		return 0
	}
	if err := ap.saveManaged(); err != nil {
		out(err.Error())
		return 1
	}
	out(strings.ReplaceAll(ui.ManagedAgainText(ap.ownServer), "\n\n", " "))
	return ap.restartCommand(ctx, out)
}

// restartCommand starts an installed agent again after a mode change, as the tray's restartForMode does.
func (ap *app) restartCommand(ctx context.Context, out func(string)) int {
	if !ap.managed {
		out("Quit CR Agent and start it again to switch.")
		return 0
	}
	out("CR Agent starts again " + ap.front() + " now.")
	local.AfterReply(ctx, func() { ap.exit(layout.ExitRestart) })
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

// serveLocal answers commands on the control channel: the socket in a container, the pipe on Windows. It returns false
// when the channel could not be made.
func (ap *app) serveLocal() bool {
	ln, err := local.Listen(ap.st.Dir())
	if err != nil {
		ap.log.Error("the control channel cannot be made: cragent commands will not reach this agent", "err", err.Error())
		return false
	}
	go func() {
		if err := (&local.Server{Handle: ap.handleLocal, Log: ap.log}).Serve(ln); err != nil && !errors.Is(err, context.Canceled) {
			ap.log.Error("the control channel stopped", "err", err.Error())
		}
	}()
	return true
}
