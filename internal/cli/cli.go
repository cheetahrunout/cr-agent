// Package cli is the agent's one table of command-line options (issue #7): the words of the console program on Windows
// (cragent in a terminal), of the agent itself, and of the container's cragent <command>. Every option has two spellings,
// --status and status, which are the same command; a variable of the same meaning (CR_...) sets it too, and an option typed
// on the line wins over the variable. The help text, the Setup page and the docs list these words and no others.
package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Then says what the agent does after an option.
type Then int

const (
	// Exits options do their one thing, print what they did, and end: 0, or 1 with the reason.
	Exits Then = iota
	// Runs options are settings for an agent that then runs (in this window, on Windows).
	Runs
	// With options only go with another option.
	With
)

// Option is one row of the table.
type Option struct {
	Name   string   // the long name, without dashes: --name or the word name
	Short  string   // a one-letter alias (-h), or ""
	Arg    string   // the argument's placeholder; "" when it takes none
	OptArg bool     // the argument may be left out
	Values []string // the only values the argument may have, when they are fixed
	Env    string   // the variable of the same meaning, or ""
	Then   Then
	Group  string
	Help   string
	// Container says why the option does nothing in a container, where it exits 1 with that reason; "" where it works.
	Container string
	// Hidden options are the container's older spellings, kept so that nothing written before breaks.
	Hidden bool
}

// Groups, in the order the help text lists them.
const (
	GroupRun     = "Run (CR Agent then runs in this window)"
	GroupRunning = "While it runs (these reach the running agent, in the tray or in a window)"
	GroupModels  = "Models"
	GroupPC      = "This PC"
)

var groups = []string{GroupRun, GroupRunning, GroupModels, GroupPC}

const (
	noUpdate    = "a container never updates itself: pull the newer image (cragent status says which)"
	noAutostart = "a container starts with Docker: set its restart policy in the compose file"
	noStrata    = "Strata runs on Windows only; the image has no Strata"
)

// Table is every option, in the help text's order.
var Table = []Option{
	{Name: "pair", Arg: "<code>", Env: "CR_PAIR_CODE", Then: Runs, Group: GroupRun,
		Help: "pair this PC with a code (or pairing string) from the hub's Add a machine, then run; a PC with a key ignores it"},
	{Name: "own-server", Arg: "<host:port>", Env: "CR_SERVER", Then: Runs, Group: GroupRun,
		Help: "relay to your own llama-server at that address instead of running models; saved"},
	{Name: "server-key-file", Arg: "<path>", Env: "CR_SERVER_KEY_FILE", Then: With, Group: GroupRun,
		Help: "the file holding the key your server takes (llama-server --api-key); with --own-server"},
	{Name: "managed", Then: Runs, Group: GroupRun,
		Help: "back to CR Agent running the models itself; saved"},
	{Name: "models-dir", Arg: "<folder>", Then: Runs, Group: GroupRun,
		Help: "where downloads go; saved"},
	{Name: "log-level", Arg: "info|debug", Values: []string{"info", "debug"}, Env: "CR_LOG_LEVEL", Then: Runs, Group: GroupRun,
		Help: "what the window and the log show"},
	{Name: "update", Then: Runs, Group: GroupRun, Container: noUpdate,
		Help: "install the newest signed release now and run it in this window (a running agent updates where it runs)"},

	{Name: "status", Then: Exits, Group: GroupRunning,
		Help: "paired or not, machine name, mode, engine and loaded model, models, Strata, update available"},
	{Name: "pause", Then: Exits, Group: GroupRunning, Help: "stop taking new requests and free the GPU, as the tray's Pause hosting"},
	{Name: "resume", Then: Exits, Group: GroupRunning, Help: "take requests again"},
	{Name: "approvals", Then: Exits, Group: GroupRunning, Help: "list the downloads waiting for your yes"},
	{Name: "approve", Arg: "<id>", OptArg: true, Then: Exits, Group: GroupRunning,
		Help: "allow a waiting download (the oldest without an id); typing it is your own act, like the tray's Allow"},
	{Name: "deny", Arg: "<id>", OptArg: true, Then: Exits, Group: GroupRunning, Help: "deny a waiting download (the oldest without an id)"},
	{Name: "stop", Then: Exits, Group: GroupRunning, Help: "ask the running agent (tray or window) to quit, as the tray's Quit"},

	{Name: "models", Then: Exits, Group: GroupModels, Help: "list the models on this PC with their state and size"},
	{Name: "add-model", Arg: "<file or folder>", Then: Exits, Group: GroupModels,
		Help: "add GGUF files already in the model folder (all of a folder's); typing it is the approval"},
	{Name: "remove-model", Arg: "<id>", Then: Exits, Group: GroupModels,
		Help: "forget a model; a file you added yourself is never deleted"},
	{Name: "hf-token", Env: "CR_HF_TOKEN_FILE", Then: Exits, Group: GroupModels,
		Help: "ask for a Hugging Face token without showing it (or read it from the file); stored as the tray stores it"},
	{Name: "hf-token-clear", Then: Exits, Group: GroupModels, Help: "forget the Hugging Face token"},
	{Name: "strata", Arg: "on|off", Values: []string{"on", "off"}, Then: Exits, Group: GroupModels, Container: noStrata,
		Help: "turn the optional Strata engine on (fetched from CR Agent's own signed release) or off"},

	{Name: "unpair", Then: Exits, Group: GroupPC, Help: "forget this PC's machine key"},
	{Name: "check-update", Then: Exits, Group: GroupPC, Container: noUpdate, Help: "say whether a newer signed release exists"},
	{Name: "autostart", Arg: "on|off", Values: []string{"on", "off"}, Then: Exits, Group: GroupPC, Container: noAutostart,
		Help: "start the tray agent when you sign in to Windows, or not"},
	{Name: "logs", Then: Exits, Group: GroupPC, Help: "print the log folder and open it in Explorer (--logs --no-open only prints)"},
	{Name: "changelog", Then: Exits, Group: GroupPC, Help: "what changed in each version"},
	{Name: "version", Then: Exits, Group: GroupPC, Help: "the agent's version, its engine (llama.cpp tag) and protocol"},
	{Name: "help", Short: "h", Then: Exits, Group: GroupPC, Help: "this overview"},
}

// Passthrough are the agent's own flags, which the table does not own: they go to the agent's flag set as typed. The value
// says whether the flag takes an argument. Those marked debug work in debug builds only.
var Passthrough = map[string]bool{
	"home": true, "hub": true, "no-tray": false, "v": false,
	"console": false, // the console program's word to the agent: run in the window it was started from
	// Debug builds only (finding L7).
	"engine": true, "strata-dir": true, "no-mem-cap": false, "key": true, "model": true, "model-id": true, "load": false,
	"hf-base": true, "release-base": true, "approve-mode": true,
}

// Lookup finds an option by its long or short name.
func Lookup(name string) (Option, bool) {
	for _, o := range Table {
		if o.Name == name || (o.Short != "" && o.Short == name) {
			return o, true
		}
	}
	return Option{}, false
}

// Invocation is one parsed command line.
type Invocation struct {
	// Cmd is the Exits option given, "" when the agent is to run.
	Cmd string
	// Args are the command's arguments (an Exits option's value, and what follows it, such as --no-open).
	Args []string
	// Set holds the Runs and With options typed on the line: the value, or "on" for a switch.
	Set map[string]string
	// Flags are the agent's own flags (Passthrough), as typed, for its flag set.
	Flags []string
	// Run is true when the line began with the word run: the container's own start of the agent.
	Run bool
}

// Value is a Runs or With option's value: typed on the line, else its variable. A typed option wins over the variable.
func (inv Invocation) Value(name string, getenv func(string) string) (string, bool) {
	if v, ok := inv.Set[name]; ok {
		return v, true
	}
	if o, ok := Lookup(name); ok && o.Env != "" && getenv != nil {
		if v := getenv(o.Env); v != "" {
			return v, true
		}
	}
	return "", false
}

// Typed is true when the option was typed on the line.
func (inv Invocation) Typed(name string) bool { _, ok := inv.Set[name]; return ok }

// ErrUsage wraps every refusal of a command line: the caller prints it and exits 2.
var ErrUsage = errors.New("usage")

func usage(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrUsage, fmt.Sprintf(format, a...))
}

// dashName splits -x, --x and --x=v.
func dashName(tok string) (name, value string, hasValue, ok bool) {
	if !strings.HasPrefix(tok, "-") || tok == "-" || tok == "--" {
		return "", "", false, false
	}
	name = strings.TrimPrefix(strings.TrimPrefix(tok, "-"), "-")
	name, value, hasValue = strings.Cut(name, "=")
	return name, value, hasValue, name != ""
}

// legacy turns the container's older spellings into the table's: hf-token --clear, models scan, models add.
func legacy(cmd string, args []string) (string, []string) {
	if cmd == "hf-token" && len(args) == 1 && args[0] == "--clear" {
		return "hf-token-clear", nil
	}
	return cmd, args
}

// Parse reads a command line (without the program's name). getenv answers the With options' partner check; it may be nil.
// An empty line runs the agent. The first word may be an option without dashes (cragent status), and "run" starts the
// agent with the flags that follow (the container's spelling).
func Parse(args []string, getenv func(string) string) (Invocation, error) {
	inv := Invocation{Set: map[string]string{}}
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	// The agent's own flags may come before a word: the console program starts the agent with --home <root> --console and
	// then what was typed (cragent status).
	lead := 0
	for lead < len(args) {
		name, _, hasValue, ok := dashName(args[lead])
		takes, pass := Passthrough[name]
		if !ok || !pass {
			break
		}
		if takes && !hasValue {
			lead++
		}
		lead++
	}
	if lead < len(args) && !strings.HasPrefix(args[lead], "-") {
		inv.Flags = append(inv.Flags, args[:lead]...)
		args = args[lead:]
		word := args[0]
		if word == "run" {
			inv.Run = true
			return parseFlags(inv, args[1:], getenv)
		}
		o, ok := Lookup(word)
		if !ok || o.Short == word { // a one-letter word is no command
			return inv, usage("unknown command %s; cragent --help lists them", word)
		}
		if o.Then != Exits {
			// cragent pair <code>, cragent update: the same as the option with dashes.
			rest := args[1:]
			tok := []string{"--" + word}
			if o.Arg != "" && len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
				tok, rest = append(tok, rest[0]), rest[1:]
			}
			return parseFlags(inv, append(tok, rest...), getenv)
		}
		inv.Cmd = word
		// The words after a command are its own (models scan, approve <id>, logs --no-open, status --health), except the
		// agent's own flags (--home <folder>).
		cmdArgs, flags, err := splitCommandArgs(args[1:])
		if err != nil {
			return inv, err
		}
		inv.Args, inv.Flags = cmdArgs, append(inv.Flags, flags...)
		inv.Cmd, inv.Args = legacy(inv.Cmd, inv.Args)
		return inv, checkCommand(inv)
	}
	return parseFlags(inv, args, getenv)
}

// splitCommandArgs keeps the agent's own flags apart from a command's arguments.
func splitCommandArgs(args []string) (cmdArgs, flags []string, err error) {
	for i := 0; i < len(args); i++ {
		name, _, hasValue, ok := dashName(args[i])
		takes, pass := Passthrough[name]
		if !ok || !pass {
			cmdArgs = append(cmdArgs, args[i])
			continue
		}
		flags = append(flags, args[i])
		if takes && !hasValue {
			if i+1 >= len(args) {
				return nil, nil, usage("--%s needs a value", name)
			}
			i++
			flags = append(flags, args[i])
		}
	}
	return cmdArgs, flags, nil
}

func parseFlags(inv Invocation, args []string, getenv func(string) string) (Invocation, error) {
	for i := 0; i < len(args); i++ {
		tok := args[i]
		name, value, hasValue, ok := dashName(tok)
		if !ok {
			if inv.Cmd != "" {
				inv.Args = append(inv.Args, tok)
				continue
			}
			return inv, usage("%s is not an option; cragent --help lists them", tok)
		}
		if takes, pass := Passthrough[name]; pass {
			inv.Flags = append(inv.Flags, tok)
			if takes && !hasValue {
				if i+1 >= len(args) {
					return inv, usage("--%s needs a value", name)
				}
				i++
				inv.Flags = append(inv.Flags, args[i])
			}
			continue
		}
		o, known := Lookup(name)
		if !known || o.Hidden {
			if inv.Cmd != "" { // a command's own words: --no-open, --health, --all
				inv.Args = append(inv.Args, tok)
				continue
			}
			return inv, usage("unknown option %s; cragent --help lists them", tok)
		}
		if o.Arg == "" && hasValue {
			return inv, usage("--%s takes no value", o.Name)
		}
		if o.Arg != "" && !hasValue && i+1 < len(args) && (!o.OptArg || !strings.HasPrefix(args[i+1], "-")) {
			i++
			value, hasValue = args[i], true
		}
		if o.Arg != "" && !hasValue && !o.OptArg {
			return inv, usage("--%s needs %s", o.Name, o.Arg)
		}
		if hasValue && len(o.Values) > 0 && !slices.Contains(o.Values, value) {
			return inv, usage("--%s takes %s, not %s", o.Name, o.Arg, value)
		}
		if o.Then == Exits {
			if inv.Cmd != "" {
				return inv, usage("--%s and --%s: one command at a time", inv.Cmd, o.Name)
			}
			inv.Cmd = o.Name
			if hasValue {
				inv.Args = append(inv.Args, value)
			}
			continue
		}
		if _, dup := inv.Set[o.Name]; dup {
			return inv, usage("--%s is given twice", o.Name)
		}
		if !hasValue {
			value = "on"
		}
		inv.Set[o.Name] = value
	}
	inv.Cmd, inv.Args = legacy(inv.Cmd, inv.Args)
	if inv.Cmd != "" {
		for name := range inv.Set {
			return inv, usage("--%s and --%s: a command that exits does not go with a setting for a run", inv.Cmd, name)
		}
		return inv, checkCommand(inv)
	}
	if inv.Typed("own-server") && inv.Typed("managed") {
		return inv, usage("--own-server and --managed: choose one")
	}
	if inv.Typed("server-key-file") && !inv.Typed("own-server") && getenv("CR_SERVER") == "" {
		return inv, usage("--server-key-file goes with --own-server")
	}
	return inv, nil
}

// checkCommand checks the arguments an Exits option takes from the table; commands with words of their own (models,
// status, logs) check those themselves.
func checkCommand(inv Invocation) error {
	o, ok := Lookup(inv.Cmd)
	if !ok {
		return usage("unknown command %s", inv.Cmd)
	}
	switch {
	case o.Arg != "" && !o.OptArg && len(inv.Args) == 0:
		return usage("%s needs %s", o.Name, o.Arg)
	case len(o.Values) > 0 && len(inv.Args) > 0 && !slices.Contains(o.Values, inv.Args[0]):
		return usage("%s takes %s, not %s", o.Name, o.Arg, inv.Args[0])
	}
	return nil
}

// Help is the overview of every option, grouped, with one line each and examples. container is the help of the container's
// cragent, which lists the options that do nothing there apart.
func Help(container bool) string {
	var b strings.Builder
	if container {
		b.WriteString("CR Agent in a container. Run a command where the agent runs:\n" +
			"  docker compose exec agent cragent <command>       for example: docker compose exec agent cragent status\n" +
			"  cragent run [flags]                               starts the agent (the image's own start)\n\n")
	} else {
		b.WriteString("CR Agent on the command line. The tray agent is unchanged; this is a second way in to the same install.\n\n" +
			"  cragent                 run CR Agent in this window, without a tray icon: this PC is online while the window is\n" +
			"                          open; Ctrl+C or closing the window takes it offline\n" +
			"  cragent <option>        do one thing, or set something and then run\n\n")
	}
	b.WriteString("Every option also works as a word without dashes: cragent status is cragent --status.\n" +
		"A variable shown in [brackets] sets the option the same way; an option typed on the line wins over it.\n")
	width := 0
	for _, o := range Table {
		if l := len(optionLabel(o)); l > width && !o.Hidden {
			width = l
		}
	}
	for _, g := range groups {
		title := g
		if container && g == GroupRun {
			title = "Settings for the agent's start (in the compose file, as variables or after cragent run)"
		}
		b.WriteString("\n" + title + "\n")
		for _, o := range Table {
			if o.Group != g || o.Hidden {
				continue
			}
			line := o.Help
			if o.Env != "" {
				line += "  [" + o.Env + "]"
			}
			if container && o.Container != "" {
				line = "not in a container: " + o.Container
			}
			fmt.Fprintf(&b, "  %-*s  %s\n", width, optionLabel(o), line)
		}
	}
	if container {
		b.WriteString("\nThe container's older words still work: models scan, models add <file>... | --all, hf-token --clear,\n" +
			"status --health. The token is read from stdin: echo hf_... | docker compose exec -T agent cragent hf-token\n")
		return b.String()
	}
	b.WriteString("\nExamples\n" +
		"  cragent --pair K7M2-9QWD-X3                   pair this PC once, then run in this window\n" +
		"  cragent                                       run in this window; close it to go offline\n" +
		"  cragent --own-server 127.0.0.1:8080           relay to your own llama-server instead\n" +
		"  cragent --add-model D:\\models\\qwen.gguf       add a file that is already in the model folder\n" +
		"  cragent status                                the same as cragent --status\n" +
		"  cragent --update                              install the newest release and run it\n" +
		"\nKeys while CR Agent runs in the window: s status, p pause, r resume, a approvals, h help, q quit.\n" +
		"A download from an unknown publisher is asked in the window: y allows it, anything else denies it, and no answer\n" +
		"within 10 minutes denies it.\n" +
		"\nOne agent per PC: while the tray agent runs, cragent says so; cragent --stop quits it.\n" +
		"Exit codes: 0 done; 1 failed, or another agent runs (the reason is printed); 2 a wrong option or setting, nothing started.\n")
	return b.String()
}

func optionLabel(o Option) string {
	l := "--" + o.Name
	if o.Short != "" {
		l += ", -" + o.Short
	}
	if o.Arg != "" {
		if o.OptArg {
			l += " [" + strings.Trim(o.Arg, "<>") + "]"
		} else {
			l += " " + o.Arg
		}
	}
	return l
}

// KeyHelp is what the window shows for h.
const KeyHelp = "Keys: s status, p pause, r resume, a approvals, h help, q quit (or Ctrl+C, or close the window)."
