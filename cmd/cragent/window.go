package main

// The agent in a console window (issue #7): `cragent` typed in Windows Terminal, PowerShell or cmd runs the agent in that
// window instead of the tray. The console program bin\cragent.exe starts the current version with --console; the agent
// joins its console (console_windows.go), so Ctrl+C and closing the window reach it and take the PC offline cleanly. Log
// lines go to the window as plain text and to the log file as JSON. Single keys act as the tray's menu does, and a download
// from an unknown publisher (B13, B14) is asked in the window with the dialog's text and its 10-minute deadline: a typed y
// in the PC's own window is the host's own act, like the tray's click. Nothing from the hub reaches the window's keys.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/cheetahrunout/cr-agent/internal/approve"
	"github.com/cheetahrunout/cr-agent/internal/cli"
	"github.com/cheetahrunout/cr-agent/internal/local"
	"github.com/cheetahrunout/cr-agent/internal/models"
	"github.com/cheetahrunout/cr-agent/internal/ui"
)

// window is the console window the agent runs in.
type window struct {
	out io.Writer

	mu         sync.Mutex // one line at a time, and the question being typed redrawn after it
	prompt     *prompt
	lastStatus string
	keys       bool // a keyboard to read from

	askMu sync.Mutex // one question at a time
}

// prompt is a question being answered with a typed line.
type prompt struct {
	text string
	line []rune
	done chan string
}

func newWindow(out io.Writer) *window { return &window{out: out} }

// Println prints a line, above the question being typed if there is one.
func (w *window) Println(s string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if p := w.prompt; p != nil {
		fmt.Fprint(w.out, "\r\n")
		fmt.Fprintln(w.out, s)
		fmt.Fprint(w.out, p.text+string(p.line))
		return
	}
	fmt.Fprintln(w.out, s)
}

// status prints the tray's status line when it changes.
func (w *window) status(line string) {
	w.mu.Lock()
	same := line == w.lastStatus
	w.lastStatus = line
	w.mu.Unlock()
	if !same && line != "" {
		w.Println("Status: " + line)
	}
}

// keyLoop reads keys until the console goes away: a question being answered takes them as a line, else each key acts.
func (w *window) keyLoop(keys <-chan rune, act func(rune)) {
	if keys == nil {
		w.Println("No keyboard reaches this window (its input is redirected): stop it with Ctrl+C or cragent --stop.")
		return
	}
	w.mu.Lock()
	w.keys = true
	w.mu.Unlock()
	for r := range keys {
		w.mu.Lock()
		p := w.prompt
		if p == nil {
			w.mu.Unlock()
			act(unicode.ToLower(r))
			continue
		}
		switch {
		case r == '\r' || r == '\n':
			fmt.Fprint(w.out, "\r\n")
			w.prompt = nil
			p.done <- string(p.line)
		case r == '\b' || r == 0x7f:
			if len(p.line) > 0 {
				p.line = p.line[:len(p.line)-1]
				fmt.Fprint(w.out, "\b \b")
			}
		case r == 0x1b: // Esc: the line is cleared
			fmt.Fprint(w.out, strings.Repeat("\b \b", len(p.line)))
			p.line = p.line[:0]
		case unicode.IsPrint(r) && len(p.line) < 64:
			p.line = append(p.line, r)
			fmt.Fprint(w.out, string(r))
		}
		w.mu.Unlock()
	}
}

// ask asks a question and waits for the typed answer, or for ctx. ok is false when no answer was typed.
func (w *window) ask(ctx context.Context, question string) (answer string, ok bool) {
	w.askMu.Lock()
	defer w.askMu.Unlock()
	w.mu.Lock()
	keys := w.keys
	w.mu.Unlock()
	if !keys || ctx.Err() != nil {
		return "", false
	}
	p := &prompt{text: question, done: make(chan string, 1)}
	w.mu.Lock()
	fmt.Fprint(w.out, question)
	w.prompt = p
	w.mu.Unlock()
	select {
	case s := <-p.done:
		return strings.TrimSpace(s), true
	case <-ctx.Done():
		w.mu.Lock()
		if w.prompt == p {
			w.prompt = nil
			fmt.Fprint(w.out, "\r\n")
		}
		w.mu.Unlock()
		return "", false
	}
}

// approvals makes the queue ask in the window: each waiting download is asked in turn, with the dialog's text.
func (w *window) approvals(q *approve.Queue) {
	q.Dialog = w.allowDownload
	q.Notify = func(title, text string) {
		if title != "" {
			go q.Open("") // the oldest not asked yet; a second waits for the first's answer
		}
	}
}

// allowDownload is the tray's Allow/Deny dialog in the window: the same text, the same deadline, y allows and anything else
// denies. answered is false when the deadline passed, or the download was answered elsewhere (cragent --approve).
func (w *window) allowDownload(ctx context.Context, p models.Prompt) (allow, answered bool) {
	w.Println("")
	w.Println(ui.ApprovalText(p))
	left := time.Until(p.Deadline).Round(time.Second)
	if left <= 0 || p.Deadline.IsZero() {
		left = 10 * time.Minute
	}
	w.Println(fmt.Sprintf("Answer within %s, or it is denied. From another window: cragent --approve %s, or cragent --deny %s.", left, p.ModelID, p.ModelID))
	ans, ok := w.ask(ctx, ui.ApprovalQuestion(p)+" ")
	if !ok {
		if ctx.Err() == context.DeadlineExceeded {
			w.Println("No answer in time: the download of " + p.Repo + " is denied.")
		}
		return false, false
	}
	allow = strings.EqualFold(ans, "y") || strings.EqualFold(ans, "yes")
	if allow {
		w.Println("Allowed: " + ui.ApprovalLabel(p) + ". The download starts now; this repo, commit and files are remembered.")
	} else {
		w.Println("Denied: " + ui.ApprovalLabel(p) + ".")
	}
	return allow, true
}

// windowKey acts on one key: the tray's menu, in single keys.
func (ap *app) windowKey(r rune) {
	w := ap.win
	do := func(cmd string) {
		ap.handleLocal(context.Background(), local.Request{Cmd: cmd}, w.Println)
	}
	switch r {
	case 's':
		do("status")
	case 'p':
		go do("pause") // the engine stops: that takes a moment
	case 'r':
		go do("resume")
	case 'a':
		do("approvals")
		if ap.q != nil {
			go ap.q.Open("") // one asked earlier and not answered in the window is asked again
		}
	case 'h', '?':
		w.Println(cli.KeyHelp + " cragent --help in another window lists every option.")
	case 'q':
		w.Println("Quitting: this PC goes offline in the hub.")
		ap.exit(0)
	}
}

// busy is `cragent` (or a setting for a run) while another agent runs for this folder: one agent per PC. A setting is
// handed to the running agent through the control channel, which applies it where it runs; a plain run says where the
// agent runs and offers nothing destructive.
func busy(home string, inv cli.Invocation, o options) int {
	ctx := context.Background()
	call := func(req local.Request) (int, error) { return local.Call(ctx, home, req, os.Stdout) }
	var where strings.Builder
	_, err := local.Call(ctx, home, local.Request{Cmd: "front"}, &where)
	front := strings.TrimSpace(where.String())
	req := settingRequest(o)
	if req != nil && err == nil {
		fmt.Println("CR Agent is running " + front + ": it is told, and does this where it runs.")
		code, cerr := call(*req)
		if cerr != nil {
			fmt.Fprintln(os.Stderr, "cragent:", cerr)
			return 1
		}
		return code
	}
	switch {
	case err != nil: // an agent without a control pipe: a version before 0.2.11, in the tray
		fmt.Println("CR Agent is running in the tray. Quit it there (or run cragent --stop) and run this again.")
	case front == "in the tray":
		fmt.Println("CR Agent is running in the tray. Quit it there (or run cragent --stop) and run this again.")
	default:
		fmt.Println("CR Agent is running " + front + ". Quit it there (q or Ctrl+C in that window, or cragent --stop) and run this again.")
	}
	if inv.Typed("models-dir") || inv.Typed("log-level") {
		fmt.Println("--models-dir and --log-level take effect when CR Agent starts.")
	}
	return 1
}

// settingRequest is the request that hands a setting for a run to an agent that runs already, or nil when the line has
// none: the running agent applies it where it runs.
func settingRequest(o options) *local.Request {
	switch {
	case o.update:
		return &local.Request{Cmd: "update"}
	case o.pair != "":
		return &local.Request{Cmd: "pair", Args: []string{o.pair}}
	case o.ownServer != "":
		args := []string{o.ownServer}
		if o.serverKeyFile != "" {
			if abs, err := filepath.Abs(o.serverKeyFile); err == nil {
				args = append(args, abs)
			}
		}
		return &local.Request{Cmd: "own-server", Args: args}
	case o.managedAgain:
		return &local.Request{Cmd: "managed"}
	}
	return nil
}

// forward is a setting typed in the agent's container (docker compose exec agent cragent pair <code>): it goes to the agent
// that runs there and never starts a second one. Only cragent run starts the agent in a container.
func forward(inv cli.Invocation) int {
	o, err := parseFlags(inv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent:", err)
		return 2
	}
	for name := range inv.Set {
		if opt, _ := cli.Lookup(name); opt.Container != "" {
			fmt.Fprintln(os.Stderr, "cragent "+name+": not here: "+opt.Container+".")
			return 1
		}
	}
	req := settingRequest(o)
	if req == nil {
		fmt.Fprintln(os.Stderr, "cragent: in a container these settings are the compose file's, or follow cragent run")
		return 2
	}
	home, _, _, err := homeFor(o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent: no state folder:", err)
		return 2
	}
	ctx, stop := interruptContext(context.Background(), os.Interrupt)
	defer stop()
	code, err := local.Call(ctx, home, *req, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent:", err)
		return 1
	}
	return code
}

// plainHandler writes log records to the window as plain lines: the time, the level when it is a warning or an error, the
// message and its fields.
type plainHandler struct {
	print func(string)
	level slog.Leveler
	attrs []slog.Attr
	group string
}

func (h *plainHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.level.Level() }

func (h *plainHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Time.Format("15:04:05") + " ")
	if r.Level >= slog.LevelWarn {
		b.WriteString(r.Level.String() + " ")
	}
	b.WriteString(r.Message)
	write := func(a slog.Attr) {
		v := a.Value.Resolve().String()
		if strings.ContainsAny(v, " \t\n\"=") {
			v = fmt.Sprintf("%q", v)
		}
		key := a.Key
		if h.group != "" {
			key = h.group + "." + key
		}
		b.WriteString(" " + key + "=" + v)
	}
	for _, a := range h.attrs {
		write(a)
	}
	r.Attrs(func(a slog.Attr) bool { write(a); return true })
	h.print(b.String())
	return nil
}

func (h *plainHandler) WithAttrs(as []slog.Attr) slog.Handler {
	c := *h
	c.attrs = append(append([]slog.Attr(nil), h.attrs...), as...)
	return &c
}

func (h *plainHandler) WithGroup(name string) slog.Handler {
	c := *h
	if c.group != "" {
		name = c.group + "." + name
	}
	c.group = name
	return &c
}

// fanout sends each record to every handler that wants it: the log file and the window.
type fanout []slog.Handler

func (f fanout) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range f {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}

func (f fanout) Handle(ctx context.Context, r slog.Record) error {
	for _, h := range f {
		if h.Enabled(ctx, r.Level) {
			_ = h.Handle(ctx, r.Clone())
		}
	}
	return nil
}

func (f fanout) WithAttrs(as []slog.Attr) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithAttrs(as)
	}
	return out
}

func (f fanout) WithGroup(name string) slog.Handler {
	out := make(fanout, len(f))
	for i, h := range f {
		out[i] = h.WithGroup(name)
	}
	return out
}
