// Command cli is the console program the installer puts in <install>\bin\cragent.exe and on the user's PATH (issue #7):
// cragent typed in Windows Terminal, PowerShell or cmd. It is built as a console program, so the terminal waits for it and
// it has a window to write to; the agent itself is a windows-GUI program, which has neither.
//
// It starts the current installed version the way the launcher does (current.json names it, its signed manifest is checked
// first) with --console and the words typed, in this window, waits for it, and ends with its exit code. The agent joins this
// window's console, so Ctrl+C and closing the window reach it and it shuts down cleanly; this program only waits for it.
//
// A run (cragent alone, or a setting such as --own-server and then a run) goes through the launcher's own loop
// (internal/launch): a restart into the new version after --update (exit code 75), the health gate of a version on trial
// and the way back to the previous version. A command that exits (cragent --status) starts the current version once, as
// does a run while an agent already runs for this install, in the tray or in another window: that agent then says where it
// runs, or is handed the setting through its control pipe.
//
// This program knows the install's layout and the table's split between running and exiting (internal/cli), nothing else:
// every option is the agent's to check and to carry out, so a new version brings its options without a new console program.
package main

import (
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/cheetahrunout/cr-agent/internal/cli"
	"github.com/cheetahrunout/cr-agent/internal/launch"
	"github.com/cheetahrunout/cr-agent/internal/layout"
	"github.com/cheetahrunout/cr-agent/internal/local"
	"github.com/cheetahrunout/cr-agent/internal/trust"
)

func main() { os.Exit(run()) }

func run() int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent:", err)
		return 1
	}
	if p, err := filepath.EvalSymlinks(exe); err == nil {
		exe = p
	}
	bin := filepath.Dir(exe)
	root := filepath.Dir(bin)
	if _, err := layout.ReadPointer(root); err != nil {
		fmt.Fprintf(os.Stderr, "cragent: this program belongs in the bin folder of a CR Agent install, and %s has no usable current.json (%v). Install CR Agent again.\n", root, err)
		return 1
	}
	removeOld(bin)
	// Ctrl+C and the window's close are the agent's to act on (it is in this console too): this program waits for it.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		for range sig {
		}
	}()
	// A release build runs only with a production signing key compiled in (ruling B20), as the launcher.
	if err := trust.Check(); err != nil {
		fmt.Fprintln(os.Stderr, "cragent:", err)
		return 2
	}
	args := os.Args[1:]
	if loops(args, local.Running(root)) {
		return loop(root, args)
	}
	return once(root, args)
}

// loops says whether a command line runs the agent in this window under the launcher's loop: a run, with no agent running
// for this install. Anything else is started once; a line the table refuses is too, and the agent says why.
func loops(args []string, running bool) bool {
	inv, err := cli.Parse(args, os.Getenv)
	return err == nil && inv.Cmd == "" && !running
}

// agentArgs is the agent's command line: the install folder, the window, and what was typed.
func agentArgs(root string, args []string) []string {
	return append([]string{"--home", root, "--console"}, args...)
}

// once starts the current version for one command and returns its exit code.
func once(root string, args []string) int {
	p, err := layout.ReadPointer(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent:", err)
		return 1
	}
	if err := launch.Verify(root, p.Version, trust.Keys()); err != nil {
		fmt.Fprintln(os.Stderr, launch.Damaged+"\n("+err.Error()+")")
		return 1
	}
	proc, err := launch.StartJob(layout.AgentExe(root, p.Version), agentArgs(root, args), os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent: the agent did not start:", err)
		return 1
	}
	<-proc.Done()
	return proc.ExitCode()
}

// loop runs the agent in this window as the launcher runs it in the tray. The settings typed are the first start's only
// (afterFirstStart).
func loop(root string, args []string) int {
	first := true
	r := &launch.Runner{Root: root, Keys: trust.Keys(), Args: append([]string{"--console"}, args...), Log: openLog(root),
		MaxCrashes: 2, // a start that fails is tried once more; the window shows why
		Start: func(exe string, a []string) (launch.Proc, error) {
			if !first {
				a = afterFirstStart(a)
			}
			first = false
			return launch.StartJob(exe, a, os.Stdin, os.Stdout, os.Stderr)
		},
		Notify: func(text string) {
			if text == launch.GaveUp {
				text = "CR Agent stopped and was not started again. The reason is above, and in its log (cragent --logs)."
			}
			fmt.Fprintln(os.Stderr, text)
		}}
	return r.Run()
}

// firstStartOnly are the settings a run applies at its first start: saved (--own-server, --managed, --models-dir), used once
// (--pair) or done (--update). A restart (after an update, or a mode changed in the tray or by cragent) starts without them,
// so it does not undo what was chosen since; --log-level and the agent's own flags stay.
var firstStartOnly = map[string]bool{"update": true, "pair": true, "own-server": true, "server-key-file": true, "managed": true, "models-dir": true}

// afterFirstStart is an agent's command line without the first start's settings.
func afterFirstStart(a []string) []string {
	out := make([]string, 0, len(a))
	word := true // the first word after the agent's own flags may be one of them (cragent pair <code>)
	for i := 0; i < len(a); i++ {
		t := a[i]
		dashed := strings.HasPrefix(t, "-")
		name, _, hasValue := strings.Cut(strings.TrimLeft(t, "-"), "=")
		if !dashed {
			name, hasValue = t, false
			if !word {
				out = append(out, t)
				continue
			}
			word = false
		}
		takes := cli.Passthrough[name]
		if o, ok := cli.Lookup(name); ok && o.Arg != "" && !o.OptArg {
			takes = true
		}
		value := takes && !hasValue && i+1 < len(a)
		if firstStartOnly[name] {
			if value {
				i++
			}
			continue
		}
		out = append(out, t)
		if dashed && value {
			i++
			out = append(out, a[i])
		}
	}
	return out
}

// removeOld clears cragent.old and cragent.old.N, left by updates of this program: this start runs the new one.
func removeOld(bin string) {
	entries, err := os.ReadDir(bin)
	if err != nil {
		return
	}
	for _, e := range entries {
		if n := strings.ToLower(e.Name()); n == "cragent.old" || strings.HasPrefix(n, "cragent.old.") {
			os.Remove(filepath.Join(bin, e.Name()))
		}
	}
}

// openLog is the loop's log, logs\console.log, beside the launcher's.
func openLog(root string) *slog.Logger {
	os.MkdirAll(filepath.Join(root, "logs"), 0o700)
	path := filepath.Join(root, "logs", "console.log")
	if st, err := os.Stat(path); err == nil && st.Size() > 2<<20 {
		os.Remove(path + ".1")
		os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return slog.New(slog.DiscardHandler)
	}
	return slog.New(slog.NewJSONHandler(f, nil))
}
