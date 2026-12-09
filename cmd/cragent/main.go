// Command cragent is the CR agent: one tray icon on the host's PC, one outbound WebSocket to the hub.
// It logs JSON lines to <home>\logs\agent.log (and to stderr when started from a console).
//
// Its command line is internal/cli's table (issue #7): cragent --status and cragent status are one command. The console
// program bin\cragent.exe (cmd/cli) starts it with --console to run in a terminal's window instead of the tray (window.go).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	cragentroot "github.com/cheetahrunout/cr-agent"
	"github.com/cheetahrunout/cr-agent/internal/agent"
	"github.com/cheetahrunout/cr-agent/internal/approve"
	"github.com/cheetahrunout/cr-agent/internal/cli"
	"github.com/cheetahrunout/cr-agent/internal/connector"
	"github.com/cheetahrunout/cr-agent/internal/container"
	"github.com/cheetahrunout/cr-agent/internal/enginelock"
	"github.com/cheetahrunout/cr-agent/internal/hf"
	"github.com/cheetahrunout/cr-agent/internal/hw"
	"github.com/cheetahrunout/cr-agent/internal/keepawake"
	"github.com/cheetahrunout/cr-agent/internal/layout"
	"github.com/cheetahrunout/cr-agent/internal/link"
	"github.com/cheetahrunout/cr-agent/internal/models"
	"github.com/cheetahrunout/cr-agent/internal/pairing"
	"github.com/cheetahrunout/cr-agent/internal/power"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/status"
	"github.com/cheetahrunout/cr-agent/internal/store"
	"github.com/cheetahrunout/cr-agent/internal/supervisor"
	"github.com/cheetahrunout/cr-agent/internal/tray"
	"github.com/cheetahrunout/cr-agent/internal/trust"
	"github.com/cheetahrunout/cr-agent/internal/ui"
	"github.com/cheetahrunout/cr-agent/internal/updater"
)

// version is set by the release build (-ldflags "-X main.version=...").
var version = "0.1.0"

// sabotage is empty in every build but the rollback test's (PLAN ruling B27), which is linked with
// -X main.sabotage=unhealthy-<its own version>: that one binary never passes the health gate, so the
// launcher has something to revert. It is a link-time string naming one version: nothing at run time
// can set it, and the source on main has no broken path of its own.
var sabotage string

// neverHealthy reports whether this binary is the rollback test's.
func neverHealthy() bool { return sabotage == "unhealthy-"+version }

// llamaTag is the pinned llama.cpp build, from engine.lock.
var llamaTag = enginelock.Pinned().Tag

func main() {
	if !dropRoot() {
		os.Exit(2)
	}
	if slices.Contains(os.Args[1:], "--console") {
		attachConsole() // started by bin\cragent.exe: its window is this agent's (console_windows.go)
	}
	inv, err := cli.Parse(os.Args[1:], os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent:", strings.TrimPrefix(err.Error(), "usage: "))
		os.Exit(2)
	}
	if inv.Cmd != "" { // an option that does one thing and exits, answered by the running agent if there is one (local.go)
		os.Exit(command(inv))
	}
	if inContainer() && !inv.Run && len(inv.Set) > 0 { // cragent pair <code> in the container: to the agent there
		os.Exit(forward(inv))
	}
	os.Exit(run(inv))
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// devEnv reads a variable that only a debug build listens to (finding L7).
func devEnv(name string) string {
	if debugBuild {
		return os.Getenv(name)
	}
	return ""
}

// debugOnlyFlags names the flags set that only a debug build accepts. In a release build the engine
// comes from the install layout, the key from the pairing, the model from the hub's model list, and
// the sandbox is not a flag (finding L7).
func debugOnlyFlags(o options) []string {
	var set []string
	add := func(on bool, name string) {
		if on {
			set = append(set, name)
		}
	}
	add(o.approve != "ask", "--approve-mode")
	add(o.hfBase != "", "--hf-base")
	add(o.releaseBase != "", "--release-base")
	add(o.engine != "", "--engine")
	add(o.strata != "", "--strata-dir")
	add(o.key != "", "--key")
	add(o.model != "", "--model")
	add(o.modelID != "", "--model-id")
	add(o.load, "--load")
	add(o.noMemCap, "--no-mem-cap")
	return set
}

type options struct {
	home, hub, key, engine, model, modelID, modelsDir, pair, hfBase, approve, releaseBase, strata string
	load, noMemCap, noTray, verbose                                                               bool
	// console: started by bin\cragent.exe, in a terminal's window (issue #7). The rest are the command line's settings for
	// the run (internal/cli): the host's own server or managed models, saved; an update first.
	console                  bool
	ownServer, serverKeyFile string
	managedAgain, update     bool
}

// parseFlags reads the agent's own flags (cli.Passthrough) and the run's settings from the table, a typed option before its
// variable.
func parseFlags(inv cli.Invocation) (options, error) {
	var o options
	fs := flag.NewFlagSet("cragent", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&o.home, "home", env("CRAGENT_HOME", ""), "folder for config, state and logs (default %LOCALAPPDATA%\\cr-agent)")
	fs.StringVar(&o.hub, "hub", env("CRAGENT_HUB", "wss://"+link.ProductionHost+"/agent"), "hub WebSocket URL a bare pairing code is used with")
	fs.StringVar(&o.engine, "engine", devEnv("CRAGENT_ENGINE"), "debug builds only: folder with llama-server.exe")
	fs.StringVar(&o.strata, "strata-dir", devEnv("CRAGENT_STRATA"), "debug builds only: a Strata install (control and components), checked against strata.lock")
	fs.BoolVar(&o.noMemCap, "no-mem-cap", false, "debug builds only: do not cap the engine's job memory at RAM - 4 GiB")
	fs.BoolVar(&o.noTray, "no-tray", false, "run as a console program without the tray icon")
	fs.BoolVar(&o.console, "console", false, "run in the window of bin\\cragent.exe, without the tray icon")
	fs.BoolVar(&o.verbose, "v", false, "debug logging")
	// Development aids.
	fs.StringVar(&o.key, "key", "", "debug builds only: connect with this machine key instead of the stored pairing (or env CRAGENT_KEY)")
	fs.StringVar(&o.model, "model", devEnv("CRAGENT_MODEL"), "debug builds only: a local .gguf outside the model folder")
	fs.StringVar(&o.modelID, "model-id", "", "debug builds only: model id for --model (default: from the file name)")
	fs.BoolVar(&o.load, "load", false, "debug builds only: load --model at start")
	fs.StringVar(&o.hfBase, "hf-base", "", "debug builds only: a local stand-in for huggingface.co")
	fs.StringVar(&o.releaseBase, "release-base", "", "debug builds only: a local stand-in for the GitHub release downloads")
	fs.StringVar(&o.approve, "approve-mode", "ask", "debug builds only: ask | allow | deny for downloads outside the publisher allowlist")
	if err := fs.Parse(inv.Flags); err != nil {
		return o, err
	}
	if fs.NArg() > 0 {
		return o, fmt.Errorf("%s is not an option; cragent --help lists them", fs.Arg(0))
	}
	if o.key == "" {
		o.key = devEnv("CRAGENT_KEY")
	}
	// CR_PAIR_CODE is not read here: a code in the variable is used once, in the background, and only by an unpaired PC.
	o.pair = inv.Set["pair"]
	o.modelsDir = inv.Set["models-dir"]
	o.update = inv.Typed("update")
	o.managedAgain = inv.Typed("managed")
	if inv.Typed("own-server") {
		o.ownServer = inv.Set["own-server"]
		o.serverKeyFile, _ = inv.Value("server-key-file", os.Getenv)
	} else if inv.Typed("server-key-file") { // with CR_SERVER: the typed file wins over CR_SERVER_KEY_FILE
		o.serverKeyFile = inv.Set["server-key-file"]
	}
	switch level, _ := inv.Value("log-level", os.Getenv); level {
	case "debug":
		o.verbose = true
	case "", "info":
	default:
		return o, fmt.Errorf("CR_LOG_LEVEL is %q; it takes info or debug", level)
	}
	return o, nil
}

// getenv is os.Getenv, except that a server chosen on the command line wins over CR_SERVER and CR_SERVER_KEY_FILE.
func (o options) getenv(name string) string {
	switch {
	case name == "CR_SERVER" && (o.ownServer != "" || o.managedAgain):
		return ""
	case name == "CR_SERVER_KEY_FILE" && o.serverKeyFile != "":
		return o.serverKeyFile
	}
	return os.Getenv(name)
}

// app is the running agent with its tray.
type app struct {
	o          options
	log        *slog.Logger
	st         *store.Store
	hf         *hf.Client
	mm         *models.Manager
	a          *agent.Agent
	aRef       atomic.Pointer[agent.Agent]
	tr         *tray.Tray
	adding     atomic.Bool // the Add model files dialog or its import is running
	q          *approve.Queue
	defaultHub string

	mu       sync.Mutex
	hfToken  string
	hfState  hf.TokenState
	devKeyed bool
	refresh  chan struct{}

	available latestBox // the version the daily check offers, "" for none
	// ownServer is the address of the host's own llama-server in connector mode (ruling B88), "" when the agent manages
	// models; ownServerEnv says CR_SERVER chose it, so the tray does not offer to change it.
	ownServer    string
	ownServerEnv bool
	root         string // the install folder, when this agent runs from one
	managed      bool
	up           *updater.Updater
	trayUp       atomic.Bool
	quit         chan struct{}
	code         int

	strataBusy       strataStateBox // what the Strata install is doing, for the tray
	strataInstalling atomic.Bool

	// win is the console window the agent runs in instead of the tray (issue #7); nil in the tray and in a container.
	win *window
	// restartHold is 1 while a command from cragent installs an update, 2 once that update asked for the restart: the
	// restart waits until the command's answer is written (installNewest).
	restartHold atomic.Int32
}

func run(inv cli.Invocation) int {
	o, err := parseFlags(inv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent:", err)
		return 2
	}
	// An installed agent lives in <root>\versions\<version>\ beside the launcher's current.json.
	root, layoutVersion, managed := "", "", false
	if exe, err := os.Executable(); err == nil {
		root, layoutVersion, managed = layout.Find(exe)
	}
	home := o.home
	if home == "" && managed {
		home = root
	}
	if home == "" {
		var err error
		if home, err = store.DefaultDir(); err != nil {
			fmt.Fprintln(os.Stderr, "cannot find a home folder:", err)
			return 2
		}
	}
	dialogs := !o.noTray && !o.console // a console window says it in the window instead
	st, err := store.Open(home)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot open the agent's folder:", err)
		// A build without a console has no other way to say this. Nothing retries it: the file stays damaged.
		if dialogs {
			ui.Error(openFailure(home, err))
		}
		return 2
	}
	var release func()
	if o.console {
		// One agent per PC: in a window, another agent is found before anything is written to the log they would share.
		r, running := singleInstance(st.Dir())
		if running {
			return busy(st.Dir(), inv, o)
		}
		release = r
	}
	logFile := newLogWriter(st.LogPath())
	defer logFile.Close()
	level := slog.LevelInfo
	if o.verbose {
		level = slog.LevelDebug
	}
	var win *window
	var handler slog.Handler = slog.NewJSONHandler(logFile, &slog.HandlerOptions{Level: level})
	if o.console {
		logFile.quiet() // the window gets plain lines, not the file's JSON
		win = newWindow(os.Stdout)
		handler = fanout{handler, &plainHandler{print: win.Println, level: level}}
	}
	log := slog.New(handler)
	slog.SetDefault(log)

	if set := debugOnlyFlags(o); !debugBuild && len(set) > 0 {
		log.Error("these flags exist only in debug builds", "flags", strings.Join(set, " "))
		return 2
	}
	if releaseRefusesStrataVariable(os.Getenv) {
		log.Error("CRAGENT_STRATA exists only in debug builds; a release build takes Strata from its own signed release only")
		fmt.Fprintln(os.Stderr, "cragent: CRAGENT_STRATA is refused by a release build")
		return 2
	}
	if managed && layoutVersion != version {
		log.Error("this agent is not the version its folder is named for", "folder", layoutVersion, "agent", version)
		return 2
	}
	defaultHub, err := link.ValidateHubURL(o.hub)
	if err != nil {
		log.Error("hub URL refused", "err", err.Error())
		return 2
	}
	if o.key != "" && !pairing.ValidKey(o.key) {
		log.Error("machine key malformed (want crm_<8 base32>_<52 base32>)")
		return 2
	}
	// A release build runs only with a production signing key compiled in (ruling B20): without one
	// it could never verify an update, and with the test key anyone could sign one.
	if err := trust.Check(); err != nil {
		log.Error("this build cannot run", "err", err.Error())
		fmt.Fprintln(os.Stderr, "cragent:", err)
		return 2
	}
	if release == nil {
		r, running := singleInstance(st.Dir())
		if running {
			log.Error("another CR agent is already running with this folder")
			return 2
		}
		release = r
	}
	defer release()
	// The server chosen on the command line is saved, as the tray saves it (ruling B88).
	if err := saveModeChoice(st, o, log); err != nil {
		log.Error(err.Error())
		return 2
	}

	ap := &app{o: o, log: log, st: st, defaultHub: defaultHub, refresh: make(chan struct{}, 1), hfState: hf.TokenAbsent,
		root: root, managed: managed, quit: make(chan struct{}, 1), win: win}
	if err := ap.start(); err != nil {
		log.Error("start failed", "err", err.Error())
		ptr, perr := layout.ReadPointer(root)
		text, code := startFailure(err, managed, managed && perr == nil && ptr.PendingSince != nil)
		if text != "" && dialogs {
			ui.Error(text)
		}
		return code
	}
	defer ap.stop()
	if win != nil {
		win.Println("CR Agent " + version + " runs in this window, without a tray icon: this PC is online while the window is open.")
		win.Println("Ctrl+C or closing the window takes it offline. " + cli.KeyHelp)
		defer win.Println("CR Agent stopped. This PC is offline in the hub.")
	}

	if code := os.Getenv("CR_PAIR_CODE"); code != "" && o.pair == "" {
		go ap.pairFromVariable(code)
	}
	if o.pair != "" {
		switch {
		case o.console && ap.st.Paired():
			// The command line's code is used once: a PC with a key ignores it (issue #7).
			log.Info("this PC is already paired, so the code given with --pair is not used; to pair it again, run cragent --unpair first",
				"machine", ap.st.Config().Slug)
		default:
			if slug, err := ap.pair(o.pair, func() { log.Info("this PC was paired before: choose Replace key or a new name in the hub") }); err != nil {
				log.Error("pairing failed", "why", pairingMessage(err))
				if !o.console {
					fmt.Fprintln(os.Stderr, pairingMessage(err))
				}
				// A PC that is already paired stays connected with the key it has (a code on the command
				// line is used once; a later start with the same line must not leave the PC offline).
				if ap.a.ConnectStored() {
					log.Info("using the pairing this PC already has")
				}
			} else if o.console {
				log.Info("paired with the hub; the code is not needed any more", "machine", slug)
			} else {
				fmt.Fprintln(os.Stderr, "Paired.")
			}
		}
	}
	if o.update && win != nil {
		go ap.installNewest(context.Background(), win.Println, false)
	}

	if !o.noTray {
		ready := make(chan struct{})
		go func() {
			<-ready
			ap.trayUp.Store(true)
			ap.requestRefresh()
			ap.noticeModelFiles()
			if win != nil {
				go win.keyLoop(consoleKeys(), ap.windowKey)
			}
		}()
		go ap.signalQuit()
		err := ap.tr.Run(ready)
		if err == nil {
			return ap.exitCode()
		}
		log.Warn("no tray available; running as a console program", "err", err.Error())
	}
	ap.trayUp.Store(true) // console mode: there is no tray to wait for
	if win != nil {
		go win.keyLoop(consoleKeys(), ap.windowKey)
	}
	ctx, stopSig := interruptContext(context.Background(), os.Interrupt)
	defer stopSig()
	select {
	case <-ctx.Done():
	case <-ap.quit:
	}
	return ap.exitCode()
}

// saveModeChoice saves the server typed on the command line (--own-server, --managed), as the tray's choice is saved: checked
// first, so a wrong address or key file changes nothing.
func saveModeChoice(st *store.Store, o options, log *slog.Logger) error {
	switch {
	case o.ownServer != "":
		addr, err := connector.ParseAddr(o.ownServer)
		if err != nil {
			return fmt.Errorf("--own-server: %w", err)
		}
		keyFile := o.serverKeyFile
		if keyFile != "" {
			if keyFile, err = filepath.Abs(keyFile); err != nil {
				return fmt.Errorf("--server-key-file: %w", err)
			}
			if _, err := connector.ReadKeyFile(keyFile); err != nil {
				return fmt.Errorf("--server-key-file: %w", err)
			}
		}
		if err := st.Update(func(c *store.Config) { c.ServerAddr, c.ServerKeyFile = addr, keyFile }); err != nil {
			return fmt.Errorf("the server could not be saved on this PC: %w", err)
		}
		log.Info("the host chose their own server on the command line", "server", addr, "server_key", keyFile != "")
	case o.managedAgain:
		if st.Config().ServerAddr == "" {
			return nil
		}
		if err := st.Update(func(c *store.Config) { c.ServerAddr, c.ServerKeyFile = "", "" }); err != nil {
			return fmt.Errorf("the choice could not be saved on this PC: %w", err)
		}
		log.Info("the host chose on the command line to let the agent manage models again")
	}
	return nil
}

// interruptContext ends with Ctrl+C (and the other signals given), arriving through os/signal or, in a console the agent
// joined, through its own console handler (consoleSignals).
func interruptContext(parent context.Context, sigs ...os.Signal) (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(parent, sigs...)
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-consoleSignals():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, func() { cancel(); stop() }
}

// latestBox holds a string for the tray, set by the daily check.
type latestBox struct{ v atomic.Pointer[string] }

func (b *latestBox) Store(s string) { b.v.Store(&s) }
func (b *latestBox) Load() string {
	if p := b.v.Load(); p != nil {
		return *p
	}
	return ""
}

// startFailure decides what a failed start means to the host. The exit code tells the launcher what
// to do: 1 is retried a few times, 2 is not. Only release state that cannot be read needs a reinstall:
// anything else may pass (a model drive that is not connected yet), so the launcher retries, and it
// tells the host itself if it gives up. A version on trial just fails: the launcher reverts it.
func startFailure(err error, managed, onTrial bool) (text string, code int) {
	switch {
	case onTrial:
		return "", 1
	case errors.Is(err, updater.ErrStateUnreadable):
		return "CR Agent cannot read its release state on this PC, so it cannot tell which versions are safe to run.\n\nUninstall CR Agent and install it again. Your models stay where they are.", 2
	case managed:
		return "", 1 // the launcher retries, and tells the host if it gives up
	default: // no launcher to retry or to tell the host
		return "CR Agent cannot start: " + err.Error() + ".", 1
	}
}

// openFailure is what the host reads when the agent's folder or settings cannot be opened.
func openFailure(home string, err error) string {
	return "CR Agent cannot read its settings in " + home + ":\n" + err.Error() +
		".\n\nIf config.json is damaged, move it out of that folder and start CR Agent again. You may then have to pair this PC again."
}

// exit ends the agent with an exit code: 75 asks the launcher to start the version its pointer names.
func (ap *app) exit(code int) {
	ap.mu.Lock()
	ap.code = code
	ap.mu.Unlock()
	select {
	case ap.quit <- struct{}{}:
	default:
	}
	ap.tr.Close()
}

// restartForUpdate is the agent's Restart after an installed update: it asks the launcher (or the console program) to start
// the version the pointer names. While a command from cragent installs the update, it waits for that command's answer.
func (ap *app) restartForUpdate() {
	if ap.restartHold.CompareAndSwap(1, 2) {
		return
	}
	ap.exit(layout.ExitRestart)
}

// newTray is the tray icon, or in a console window the same window without an icon, its notifications printed.
func (ap *app) newTray() *tray.Tray {
	if ap.win != nil {
		return tray.NewHidden(ap.onAction, func(title, text string) {
			ap.win.Println(title + ": " + strings.ReplaceAll(text, "\n", " "))
		})
	}
	return tray.New(ap.onAction)
}

func (ap *app) exitCode() int {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	ap.log.Info("stopped", "exit_code", ap.code)
	return ap.code
}

// healthGate decides when this agent is healthy (ruling B22): it verified its files (Startup passed),
// its tray is up, and it reached welcome or made three connection attempts. It then writes
// healthy.<version>, which the launcher waits for, and commits the release.
func (ap *app) healthGate() {
	if neverHealthy() {
		ap.log.Warn("this build is the rollback test: it never passes the health gate", "version", version)
		return
	}
	for {
		time.Sleep(250 * time.Millisecond)
		paired := ap.paired()
		in := ap.a.Snapshot(paired)
		if ap.trayUp.Load() && (!paired || in.Link == link.PhaseConnected || ap.a.LinkAttempts() > 3) {
			if err := ap.up.MarkHealthy(); err != nil {
				ap.log.Error("health mark not written", "err", err.Error())
			} else {
				ap.log.Info("healthy", "version", version, "connected", in.Link == link.PhaseConnected)
			}
			return
		}
	}
}

// bootstrap fetches and checks the manifest of a freshly installed version (the installer cannot
// carry the manifest that lists the installer itself). A PC that is offline or a release not
// published yet is no reason to stop the agent: it runs unverified, says so in About, and keeps trying.
func (ap *app) bootstrap() {
	for try := 0; ; try++ {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		err := ap.up.Bootstrap(ctx)
		cancel()
		if err == nil {
			ap.requestRefresh()
			ap.installStrata(false) // turned on by the host before, and not there yet: from this verified release
			return
		}
		ap.log.Warn("this version's signed manifest could not be checked yet; the agent runs on and tries again",
			"err", err.Error(), "next_retry_min", int(bootstrapDelay(try)/time.Minute))
		time.Sleep(bootstrapDelay(try))
	}
}

// bootstrapDelay is one minute, then five, then an hour for as long as it takes.
func bootstrapDelay(try int) time.Duration {
	switch try {
	case 0:
		return time.Minute
	case 1:
		return 5 * time.Minute
	}
	return time.Hour
}

// pollLatest is the daily check of the signed latest release (§13, ruling B9): the hub has no part in
// it, so a hacked hub cannot hide an update.
func (ap *app) pollLatest() {
	time.Sleep(time.Minute)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		v, err := ap.up.CheckLatest(ctx)
		cancel()
		if err != nil {
			ap.log.Info("the daily check of the latest release found nothing usable", "err", err.Error())
		} else {
			ap.log.Info("daily check of the latest release", "latest", v, "offered", ap.up.UpdateAvailable())
		}
		ap.available.Store(ap.up.UpdateAvailable())
		ap.requestRefresh()
		time.Sleep(latestDelay(rand.Int64N(int64(time.Hour))))
	}
}

// latestDelay is a day and some jitter, so PCs do not all ask at one moment.
func latestDelay(jitter int64) time.Duration { return 24*time.Hour + time.Duration(jitter) }

func (ap *app) signalQuit() {
	sigs := []os.Signal{os.Interrupt}
	if ap.win != nil {
		sigs = append(sigs, syscall.SIGTERM) // the window is closing: Windows gives its programs a few seconds
	}
	ctx, stop := interruptContext(context.Background(), sigs...)
	defer stop()
	<-ctx.Done()
	if ap.win != nil {
		ap.win.Println("Stopping: the engine stops and this PC goes offline in the hub.")
		go ap.a.Unload() // at once, beside the shutdown that follows: the engine is what must not be left running
	}
	ap.tr.Close()
}

// serverChoice is the mode, chosen on this PC and never by the hub (ruling B88): the agent relays to the host's own
// llama-server when CR_SERVER=host:port is set, or when the host chose one in the tray; else it manages models itself.
// keyFile is where that server's API key is read from: CR_SERVER_KEY_FILE, or the file chosen in the tray.
func serverChoice(getenv func(string) string, c store.Config) (addr, keyFile string, fromEnv bool, err error) {
	if v := getenv("CR_SERVER"); v != "" {
		addr, err = connector.ParseAddr(v)
		if err != nil {
			return "", "", true, fmt.Errorf("CR_SERVER: %w", err)
		}
		return addr, getenv("CR_SERVER_KEY_FILE"), true, nil
	}
	if c.ServerAddr != "" {
		// config.json is a plain file: what it names is checked again at every start, like CR_SERVER.
		addr, err = connector.ParseAddr(c.ServerAddr)
		if err != nil {
			return "", "", false, fmt.Errorf("the server address chosen in the tray: %w", err)
		}
		return addr, c.ServerKeyFile, false, nil
	}
	return "", "", false, nil
}

// newServer is the host's own server. A key file that cannot be read leaves the agent running without the key, saying so:
// the server then refuses it, and the tray and log say the server does not answer. The key is never logged.
func newServer(addr, keyFile string, log *slog.Logger) (*connector.Server, error) {
	key := ""
	if keyFile != "" {
		k, err := connector.ReadKeyFile(keyFile)
		if err != nil {
			log.Error("the key of the host's own server is not used", "why", err.Error())
		} else {
			key = k
		}
	}
	return connector.New(connector.Options{Addr: addr, Key: key, Log: log})
}

// osName is the OS string a connector's hello keeps of the hardware report.
func osName(sys hw.System) string {
	if sys.OS != "" {
		return sys.OS
	}
	if runtime.GOOS == "linux" {
		return "Linux"
	}
	return runtime.GOOS
}

// start builds everything and connects when this PC is paired.
func (ap *app) start() error {
	o, st, log := ap.o, ap.st, ap.log
	addr, keyFile, fromEnv, err := serverChoice(o.getenv, st.Config())
	if err != nil {
		return err
	}
	ap.ownServer, ap.ownServerEnv = addr, fromEnv
	if addr != "" {
		return ap.startConnector(addr, keyFile)
	}
	if o.modelsDir != "" {
		dir, err := models.CheckFolder(o.modelsDir)
		if err != nil {
			return fmt.Errorf("model folder: %w", err)
		}
		if err := st.Update(func(c *store.Config) { c.ModelsDir = dir }); err != nil {
			return err
		}
	}
	ap.hfToken = storedToken(st, log)
	if ap.hf, err = hf.New(hf.Options{Base: o.hfBase, UserAgent: "cr-agent/" + version, Token: func() string {
		ap.mu.Lock()
		defer ap.mu.Unlock()
		return ap.hfToken
	}}); err != nil {
		return err
	}

	sys, err := hw.QuerySystem(st.Dir())
	if err != nil {
		log.Warn("system probe incomplete", "err", err.Error())
	}
	var memCap uint64
	if !o.noMemCap && sys.RAMTotalMB > 8192 {
		memCap = uint64(sys.RAMTotalMB-4096) << 20 // ruling B15: RAM - 4 GiB
	}

	ap.tr = ap.newTray()
	var approver models.Approver = models.DenyAll{}
	switch {
	case debugBuild && o.approve == "allow":
		approver = allowAll{}
	case debugBuild && o.approve == "deny":
	case !o.noTray || localControl: // without a tray, the control socket answers on Linux (ruling B86)
		ap.q = approve.New(ap.tr.Notify, ap.requestRefresh)
		if ap.win != nil { // asked in the window: the dialog's text and deadline, typed y or N (window.go)
			ap.win.approvals(ap.q)
		}
		approver = ap.q
	}
	ap.mm, err = models.New(models.Options{Store: st, Dir: st.ModelsDir(), HF: ap.hf, Log: log, Approver: approver,
		Started: func(p models.Prompt) {
			ap.tr.Notify("Downloading a model", ui.ApprovalLabel(p)+"\nRequested in the hub.")
		},
		OnChange: func(withModels bool) {
			if a := ap.aRef.Load(); a != nil {
				a.ModelsChanged(withModels)
			}
		}})
	if err != nil {
		return fmt.Errorf("model folder: %w", err)
	}

	cfg := agent.Config{
		Version: version, LlamaTag: llamaTag, SupportedArchs: enginelock.Pinned().Archs(), SupportedPre: enginelock.Pinned().PreTokenizers(), EngineDir: o.engine, ModelGrant: ap.modelGrant, ModelGranted: ap.recordGrant, ModelFolderCheck: ap.modelFolderCheck, MemLimit: memCap, LogicalCores: sys.Logical,
		RAMTotal: int64(sys.RAMTotalMB) << 20, // the same figure hello reports as ram_mb, which the hub's budget uses
		Log:      log, Models: ap.mm, Store: st,
		Hardware: func(ctx context.Context) protocol.Hardware {
			h, err := hw.Report(ctx, ap.mm.Dir())
			if err != nil {
				log.Warn("hardware report incomplete", "err", err.Error())
			}
			return h
		},
		GPUInUse: func(ctx context.Context, pid uint32) (bool, error) {
			pids, err := hw.ComputePIDs(ctx)
			return pids[pid], err
		},
		HFToken: func() string {
			ap.mu.Lock()
			defer ap.mu.Unlock()
			return string(ap.hfState)
		},
		GPUFree: func(ctx context.Context) (int64, error) {
			index := -1 // all GPUs
			if sel := st.Config().GPUSelect; len(sel) == 1 && sel[0] >= '0' && sel[0] <= '7' {
				index = int(sel[0] - '0')
			}
			return hw.GPUFree(ctx, index)
		},
		LatestVerified: func() string {
			if ap.up != nil {
				return ap.up.LatestVerified()
			}
			return ""
		},
		KeepAwake:    keepawake.New().Set,
		OnChange:     ap.requestRefresh,
		ResumedByHub: func() { ap.tr.Notify("Hosting resumed", "Sharing on this PC was resumed from the hub.") },
	}
	if o.model != "" {
		path, err := filepath.Abs(o.model)
		if err != nil || !strings.EqualFold(filepath.Ext(path), ".gguf") {
			return errors.New("--model must be a .gguf file")
		}
		if fi, err := os.Stat(path); err != nil || fi.IsDir() {
			return errors.New("--model not found")
		}
		cfg.LocalModelPath, cfg.LocalModelID = path, o.modelID
		if cfg.LocalModelID == "" {
			cfg.LocalModelID = deriveID(filepath.Base(path))
		}
		if !protocol.ValidModelID(cfg.LocalModelID) {
			return errors.New("model id invalid")
		}
	}
	if ap.managed {
		up, err := updater.New(updater.Config{Root: ap.root, Version: version, Store: st, Keys: trust.Keys(), Base: o.releaseBase, Log: log,
			HubVersion: func() string {
				if a := ap.aRef.Load(); a != nil {
					return a.HubVersion()
				}
				return ""
			},
			StopEngine: func() {
				if a := ap.aRef.Load(); a != nil {
					a.Unload()
				}
			}})
		if err != nil {
			return err
		}
		// The signature of the installed release and the agent's own files, at every start (ruling B21).
		if err := up.Startup(); err != nil {
			return fmt.Errorf("install check: %w", err)
		}
		ap.up = up
		cfg.Updater, cfg.RolledBack, cfg.EngineCheck = up, up.RolledBack, up.VerifyEngine
		cfg.Restart = ap.restartForUpdate
		cfg.EngineDir = layout.EngineDir(ap.root, llamaTag)
	}
	cfg.Strata = ap.strataConfig()
	ap.platformConfig(&cfg)
	// Whatever a model left in the container's profile between loads goes now, before any engine runs.
	supervisor.ScopeContainer(st.Dir())
	if err := supervisor.ResetSandbox(); err != nil {
		log.Warn("the engine's sandbox could not be reset", "err", err.Error())
	}
	ap.a = agent.New(cfg)
	ap.aRef.Store(ap.a)
	ap.run(cfg)
	go ap.checkToken()
	log.Info("cragent starting", "version", version, "llama_tag", llamaTag, "home", st.Dir(), "models_dir", ap.mm.Dir(),
		"isolation", ap.a.Level().String(), "mem_cap_mb", memCap>>20, "paired", st.Paired(), "debug_build", debugBuild)
	ap.connectAtStart()
	if o.load && cfg.LocalModelPath != "" {
		go func() {
			if _, err := ap.a.Load(context.Background(), cfg.LocalModelID, cfg.LocalModelPath, supervisor.DefaultSettings(sys.Physical)); err != nil {
				log.Error("load at start failed", "err", err.Error())
			}
		}()
	}
	return nil
}

// run starts what both modes share: the release checks of an installed agent, the tray's refresh, and sleep and wake.
func (ap *app) run(cfg agent.Config) {
	if ap.up != nil {
		ap.available.Store(ap.up.UpdateAvailable())
		go ap.bootstrap()
		go ap.healthGate()
		go ap.pollLatest()
	}
	go ap.refreshLoop()
	ap.platformRun()
	if stopWatch, err := power.Watch(func(e power.Event) {
		if e == power.Suspend {
			ap.a.Suspend()
		} else {
			ap.a.Resume()
		}
	}); err != nil {
		ap.log.Warn("sleep and wake are not watched", "err", err.Error())
	} else {
		_ = stopWatch // lives as long as the process
	}
}

// connectAtStart connects with the stored pairing, or the debug key, unless a pairing code is about to be used.
func (ap *app) connectAtStart() {
	switch {
	case ap.o.key != "":
		ap.mu.Lock()
		ap.devKeyed = true
		ap.mu.Unlock()
		ap.a.Connect(ap.defaultHub, ap.o.key)
	case ap.o.pair == "":
		if !ap.a.ConnectStored() && os.Getenv("CR_PAIR_CODE") == "" {
			if ap.win != nil {
				ap.log.Info("not paired: run cragent --pair <code> with a code from the hub's Add a machine")
			} else {
				ap.log.Info("not paired: choose Pair with the hub in the tray menu, or set CR_PAIR_CODE")
			}
		}
	}
}

// startConnector builds the agent for connector mode (ruling B88): no engine, no sandbox, no model folder, no downloads and
// no hardware scan. The agent relays to the one address the host set, and the hub never learns or sets that address.
func (ap *app) startConnector(addr, keyFile string) error {
	o, st, log := ap.o, ap.st, ap.log
	if o.modelsDir != "" || o.model != "" || o.engine != "" {
		log.Warn("the model folder, --model and --engine are not used: this agent relays to the host's own server")
	}
	srv, err := newServer(addr, keyFile, log)
	if err != nil {
		return err
	}
	// Only the OS string of the hardware report is sent; the scan itself is not run.
	sys, _ := hw.QuerySystem(st.Dir())
	osStr := osName(sys)
	ap.tr = ap.newTray()
	cfg := agent.Config{
		Version: version, LlamaTag: llamaTag, Log: log, Store: st, Connector: srv, Runtime: container.Runtime(),
		Hardware: func(context.Context) protocol.Hardware { return protocol.Hardware{Pools: []protocol.Pool{}, OS: osStr} },
		LatestVerified: func() string {
			if ap.up != nil {
				return ap.up.LatestVerified()
			}
			return ""
		},
		KeepAwake:    keepawake.New().Set,
		OnChange:     ap.requestRefresh,
		ResumedByHub: func() { ap.tr.Notify("Hosting resumed", "Sharing on this PC was resumed from the hub.") },
	}
	if ap.managed {
		up, err := updater.New(updater.Config{Root: ap.root, Version: version, Store: st, Keys: trust.Keys(), Base: o.releaseBase, Log: log,
			HubVersion: func() string {
				if a := ap.aRef.Load(); a != nil {
					return a.HubVersion()
				}
				return ""
			},
			StopEngine: func() {}}) // there is no engine: the host's server is left as it is
		if err != nil {
			return err
		}
		if err := up.Startup(); err != nil {
			return fmt.Errorf("install check: %w", err)
		}
		ap.up = up
		cfg.Updater, cfg.RolledBack = up, up.RolledBack
		cfg.Restart = ap.restartForUpdate
	}
	ap.platformConfig(&cfg)
	ap.a = agent.New(cfg)
	ap.aRef.Store(ap.a)
	ap.run(cfg)
	log.Info("cragent starting in connector mode", "version", version, "home", st.Dir(), "server", addr, "server_key", keyFile != "",
		"server_answers", ap.a.ServerAnswers(), "runtime", cfg.Runtime, "set_by", map[bool]string{true: "CR_SERVER", false: "the saved choice (tray or cragent)"}[ap.ownServerEnv],
		"paired", st.Paired(), "debug_build", debugBuild)
	ap.connectAtStart()
	return nil
}

func (ap *app) stop() {
	ap.a.Shutdown()
	if ap.mm != nil {
		ap.mm.Close()
	}
}

// pairFromVariable pairs with the code the host set at deploy in CR_PAIR_CODE (ruling B86), used once. A refused code leaves
// the agent up and unpaired, saying so: no exit, so no restart loop. A hub that cannot be reached is tried again for a while.
func (ap *app) pairFromVariable(input string) {
	log := ap.log
	if ap.st.Paired() {
		log.Info("CR_PAIR_CODE is ignored: this agent already holds a machine key in its state folder")
		return
	}
	hub, code, err := pairing.ParseInput(input, ap.defaultHub)
	if err != nil {
		log.Error("CR_PAIR_CODE is not a pairing code this agent can use; it runs unpaired", "why", pairingMessage(err))
		return
	}
	for try := 0; ; try++ {
		ctx, cancel := context.WithTimeout(context.Background(), 11*time.Minute)
		_, err := ap.a.PairByCode(ctx, hub, code, nil, func() {
			log.Info("this PC was paired before: choose Replace key or Pair as new in the hub")
		})
		cancel()
		switch {
		case err == nil:
			log.Info("paired with the code in CR_PAIR_CODE; the variable is not needed any more")
			ap.requestRefresh()
			return
		case errors.Is(err, agent.ErrPairCodeIgnored):
			if ap.st.Paired() {
				log.Info("CR_PAIR_CODE is ignored: this agent already holds a machine key in its state folder")
			} else {
				log.Error("the hub refused the code in CR_PAIR_CODE before; the agent runs unpaired. Get a new code in the hub and set it")
			}
			return
		case pairing.Final(err):
			log.Error("the hub refused the code in CR_PAIR_CODE; the agent runs unpaired. Get a new code in the hub and set it", "why", pairingMessage(err))
			ap.requestRefresh()
			return
		case try >= 12:
			log.Error("pairing with CR_PAIR_CODE gave up; the agent runs unpaired. Restart it to try again", "why", pairingMessage(err))
			return
		}
		wait := min(5*time.Second<<min(try, 5), 2*time.Minute)
		log.Warn("pairing with CR_PAIR_CODE will be tried again", "why", pairingMessage(err), "in_s", int(wait.Seconds()))
		time.Sleep(wait)
	}
}

func (ap *app) paired() bool {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	return ap.devKeyed || ap.st.Paired()
}

func (ap *app) requestRefresh() {
	select {
	case ap.refresh <- struct{}{}:
	default:
	}
}

// refreshLoop redraws the tray at most ten times a second.
func (ap *app) refreshLoop() {
	for range ap.refresh {
		s := ap.trayState()
		ap.tr.Update(s)
		if ap.win != nil {
			ap.win.status(s.Status)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (ap *app) trayState() tray.State {
	paired := ap.paired()
	in := ap.a.Snapshot(paired)
	text, icon := status.Line(in)
	s := tray.State{Status: text, Icon: icon, Paired: paired, Paused: in.Paused, Version: version, UpdateAvailable: ap.available.Load(),
		OwnServer: ap.ownServer, OwnServerChoice: runtime.GOOS == "windows" && !ap.ownServerEnv}
	if ap.mm != nil {
		s.ModelsDir = ap.mm.Dir()
		s.SandboxBlocked, s.LowIntegrity = ap.a.SandboxBlocked(), ap.a.Level() == supervisor.LevelLowIntegrity
		s.Strata = ap.strataMenuState()
		if old, need := ap.a.DriverTooOld(); old {
			s.DriverNeed = need
		} else if hint, need := ap.a.DriverHint(); hint {
			s.DriverHint = need
		}
	}
	if ap.q != nil {
		s.Pending = ap.q.Pending()
	}
	ap.mu.Lock()
	s.HFToken = string(ap.hfState)
	ap.mu.Unlock()
	return s
}

// checkToken learns whether the stored token is accepted; the hub hears only present, absent or invalid.
func (ap *app) checkToken() {
	if ap.hf == nil {
		return
	}
	ap.mu.Lock()
	tok := ap.hfToken
	ap.mu.Unlock()
	state := hf.TokenAbsent
	if tok != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		got, err := ap.hf.CheckToken(ctx, tok)
		if err != nil {
			got = hf.TokenPresent // not checkable now (offline): it is there; a download will tell
		}
		state = got
	}
	ap.mu.Lock()
	ap.hfState = state
	ap.mu.Unlock()
	ap.requestRefresh()
}

// pair runs the exchange for what the host typed and returns the machine's name.
func (ap *app) pair(input string, waiting func()) (string, error) {
	hub, code, err := pairing.ParseInput(input, ap.defaultHub)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 11*time.Minute)
	defer cancel()
	res, err := ap.a.PairWith(ctx, hub, code, nil, waiting)
	if err != nil {
		return "", err
	}
	ap.mu.Lock()
	ap.devKeyed = false
	ap.mu.Unlock()
	ap.requestRefresh()
	return res.Slug, nil
}

func pairingMessage(err error) string {
	var pe *pairing.Error
	if errors.As(err, &pe) {
		return pe.Message()
	}
	return "Pairing failed. Try again."
}

// onAction handles a choice from the tray. It runs on its own goroutine.
func (ap *app) onAction(a tray.Action, arg string) {
	switch a {
	case tray.ActPauseToggle:
		ap.a.SetPaused(!ap.a.Paused(), true)
	case tray.ActPair:
		input, ok := ui.AskPairingCode()
		if !ok || input == "" {
			return
		}
		slug, err := ap.pair(input, func() {
			ap.tr.Notify("Finish pairing in the hub", "This PC was paired before. In the hub, choose Replace key or a new name.")
		})
		if err != nil {
			ap.log.Warn("pairing failed", "why", pairingMessage(err))
			ui.Error(pairingMessage(err))
			return
		}
		_ = slug
		ui.Info("This PC is now paired with the hub.")
	case tray.ActHFToken:
		if ap.mm != nil {
			ap.setToken()
		}
	case tray.ActModelFolder:
		if ap.mm != nil {
			ap.setFolder()
		}
	case tray.ActOwnServer:
		ap.useOwnServer()
	case tray.ActManagedAgain:
		ap.useManagedAgain()
	case tray.ActOpenHub:
		hub := ap.st.Config().Hub
		if hub == "" {
			hub = ap.defaultHub
		}
		if u := link.OpenURL(hub); u != "" {
			_ = ui.Open(u)
		}
	case tray.ActOpenLog:
		_ = ui.Open(ap.st.LogPath())
	case tray.ActOpenLogFolder:
		// The folder rather than one file: agent.log, the older agent.log.1 and launcher.log go together
		// when a host sends them to someone (ruling B82).
		_ = ui.Open(filepath.Dir(ap.st.LogPath()))
	case tray.ActChangelog:
		// A plain file beside the log, so it opens in the host's own text viewer and goes with the logs on uninstall.
		path := filepath.Join(filepath.Dir(ap.st.LogPath()), "changelog.txt")
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(cragentroot.Changelog, "\n", "\r\n")), 0o600); err != nil {
			ui.Error("The list of changes could not be written: " + err.Error())
			return
		}
		_ = ui.Open(path)
	case tray.ActAbout:
		c := ap.st.Config()
		text := "CR Agent " + version + "\n" + ap.strataAbout() + "\n" + isolationText(ap.a.Level()) + "\n" + driverText(ap.a.Driver())
		if ap.ownServer != "" {
			text = "CR Agent " + version + "\n" + ownServerText(ap.ownServer, ap.a.ServerAnswers())
		}
		for _, k := range trust.Keys() {
			text += "\nRelease key id: " + k.ID.String()
		}
		if c.KeyID != "" {
			text += "\nThis PC's machine key id: " + c.KeyID
		}
		text += "\nLog folder: " + filepath.Dir(ap.st.LogPath())
		if ap.up != nil && ap.up.Unverified() {
			text += "\nThis version's signed manifest could not be checked yet (offline, or the release is not published). Trying again."
		}
		ui.Info(text)
	case tray.ActInstallUpdate:
		if !layout.ValidVersion(arg) || !ui.Confirm("Install CR Agent "+arg+"?\n\nIt was checked against the release key. The agent restarts, and any answer running now stops.", "Install") {
			return
		}
		if err := ap.a.InstallUpdate(arg); err != nil {
			ui.Error("The update did not install: " + err.Error() + ".")
		}
	case tray.ActDriver:
		if ap.mm != nil {
			ui.Info(driverText(ap.a.Driver()) + "\n\nGet the newest driver for your card from NVIDIA's website or the NVIDIA app, then load a model again. " +
				"CR Agent never runs the engine on the processor instead, and its sandbox stays as it is.")
		}
	case tray.ActSandbox:
		if ap.mm != nil {
			ap.toggleSandbox()
		}
	case tray.ActAddModels:
		if ap.mm != nil {
			ap.addModels()
		}
	case tray.ActStrata:
		if ap.mm != nil {
			ap.toggleStrata()
		}
	case tray.ActQuit:
		ap.tr.Close()
	case tray.ActPending:
		if ap.q != nil {
			ap.q.Open(arg)
		}
	case tray.ActNotification:
		if ap.q != nil {
			ap.q.Open("")
		}
	}
}

func (ap *app) engineSandboxed() bool { return ap.a.Level() == supervisor.LevelAppContainer }

// ownServerText says in About where the agent relays to and whether that server answers.
func ownServerText(addr string, answers bool) string {
	state := "it answers"
	if !answers {
		state = "it does not answer"
	}
	return "Relaying to your own server at " + addr + " (" + state + ").\nCR Agent manages no models on this PC; your server decides what it logs."
}

// useOwnServer is the host's own choice, in the tray, to have the agent relay to their own llama-server (ruling B88).
// Nothing from the hub leads here: the address and the key file are typed and chosen on this PC.
func (ap *app) useOwnServer() {
	if ap.ownServerEnv {
		return
	}
	in, ok := ui.AskServerAddress(ap.ownServer)
	if !ok || in == "" {
		return
	}
	addr, err := connector.ParseAddr(in)
	if err != nil {
		ui.Error("CR Agent cannot use that address: " + err.Error() + ".")
		return
	}
	keyFile, ok := ui.AskServerKeyFile()
	if !ok {
		return
	}
	if keyFile != "" {
		if _, err := connector.ReadKeyFile(keyFile); err != nil {
			ui.Error(err.Error() + ". Nothing was changed.")
			return
		}
	}
	if !ui.Confirm(ui.OwnServerText(addr), "Use my server") {
		return
	}
	if err := ap.saveOwnServer(addr, keyFile); err != nil {
		ui.Error(err.Error())
		return
	}
	ap.restartForMode()
}

// saveOwnServer saves the host's own server: the tray's choice and cragent --own-server to a running agent both come here.
func (ap *app) saveOwnServer(addr, keyFile string) error {
	if err := ap.st.Update(func(c *store.Config) { c.ServerAddr, c.ServerKeyFile = addr, keyFile }); err != nil {
		return errors.New("The choice could not be saved on this PC.")
	}
	ap.log.Info("the host chose their own server", "server", addr, "server_key", keyFile != "")
	return nil
}

// saveManaged saves the host's choice to let the agent manage models again: the tray's and cragent --managed's.
func (ap *app) saveManaged() error {
	if err := ap.st.Update(func(c *store.Config) { c.ServerAddr, c.ServerKeyFile = "", "" }); err != nil {
		return errors.New("The choice could not be saved on this PC.")
	}
	ap.log.Info("the host chose to let the agent manage models again")
	return nil
}

// useManagedAgain is the host's choice, in the tray, to let the agent manage models again.
func (ap *app) useManagedAgain() {
	if ap.ownServerEnv || ap.ownServer == "" || !ui.Confirm(ui.ManagedAgainText(ap.ownServer), "Manage models") {
		return
	}
	if err := ap.saveManaged(); err != nil {
		ui.Error(err.Error())
		return
	}
	ap.restartForMode()
}

// restartForMode starts the agent again in the mode just chosen: the launcher does that for an installed agent.
func (ap *app) restartForMode() {
	if ap.managed {
		ap.exit(layout.ExitRestart)
		return
	}
	ui.Info("Quit CR Agent and start it again to switch.")
}

// driverText says, for About, the PC's NVIDIA driver and the lowest one this version's engine needs.
func driverText(d enginelock.Driver) string {
	have := d.Version
	if have == "" {
		have = "not found"
	}
	text := "NVIDIA driver: " + have + ". This version needs " + d.Floor + " or newer"
	if d.Need != d.Floor {
		text += " (" + d.Need + " or newer for " + d.Card + ")"
	}
	text += "."
	switch {
	case d.TooOld:
		text += "\nUpdate your NVIDIA driver to " + d.Need + " or newer: this version of CR Agent needs it."
	case d.Hint:
		text += "\nIf loads fail, update your NVIDIA driver to " + d.Need + " or newer."
	}
	return text
}

// isolationText says the engine's true level, for the About window.
func isolationText(l supervisor.Level) string {
	if l == supervisor.LevelAppContainer {
		return "Engine isolation: AppContainer"
	}
	return "Engine isolation: low integrity, your choice on this PC. The engine can read your files."
}

// lowIntegrityQuestion says plainly what the opt-in gives up.
func lowIntegrityQuestion() string {
	return "The engine's sandbox does not work on this PC.\n\n" +
		"At low integrity the engine still cannot change your files. But a malicious model that attacks the engine could read your files, " +
		"including the keys CR Agent keeps on this PC, and could connect to the internet.\n\n" +
		"Allow this only if you trust the models you load.\n\nRun the engine at low integrity on this PC?"
}

// modelGrant is the model folder the agent may let the sandbox read at a load: <home>\models, or the one
// the host allowed by a click in this agent, if it may still be used. It changes the permissions of no other folder.
func (ap *app) modelGrant() string {
	dir := ap.mm.Dir()
	if ap.modelFolderCheck() != nil {
		return ""
	}
	if supervisor.IsOwnModelFolder(dir, ap.st.Dir()) || strings.EqualFold(ap.st.Config().EngineReadFolder, dir) {
		return dir
	}
	return ""
}

func (ap *app) modelFolderCheck() error { return supervisor.CheckModelFolder(ap.mm.Dir(), ap.st.Dir()) }

// storedToken is the Hugging Face token the host stored through the tray. There is no other way in: the
// sandbox can read HKCU\Environment, so a token in an environment variable would be open to a model.
func storedToken(st *store.Store, log *slog.Logger) string {
	b, err := st.ReadSecret(store.SecretHFToken)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			log.Warn("the stored Hugging Face token cannot be read", "err", err.Error())
		}
		return ""
	}
	return string(b)
}

func (ap *app) recordGrant(path string) {
	if err := recordGrant(ap.st, path); err != nil {
		ap.log.Warn("a read entry could not be recorded", "err", err.Error())
	}
}

// recordGrant remembers a path the agent itself added the sandbox's read entry to.
func recordGrant(st *store.Store, path string) error {
	return st.Update(func(c *store.Config) {
		for _, p := range c.EngineGrants {
			if strings.EqualFold(p, path) {
				return
			}
		}
		c.EngineGrants = append(c.EngineGrants, path)
	})
}

// revokeGrants takes away the read entries the agent added in a folder it no longer uses. An entry it
// did not add is not in the record, so a host's own is never touched.
func revokeGrants(st *store.Store, dir string, log *slog.Logger) {
	clean := strings.ToLower(filepath.Clean(dir))
	var keep []string
	for _, p := range st.Config().EngineGrants {
		cp := strings.ToLower(filepath.Clean(p))
		if cp != clean && !strings.HasPrefix(cp, clean+string(filepath.Separator)) {
			keep = append(keep, p)
			continue
		}
		if err := supervisor.RevokeModelGrant(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Warn("a read entry could not be taken away", "err", err.Error())
		}
	}
	if err := st.Update(func(c *store.Config) { c.EngineGrants = keep }); err != nil {
		log.Warn("the read entries could not be recorded", "err", err.Error())
	}
}

func modelFolderQuestion(dir string) string {
	return "The engine runs in a sandbox that cannot read this folder unless you allow it:\n" + dir +
		"\n\nAllowing adds one read-only permission to the folder, for sandboxed programs on this PC, the engine among them. Your other programs gain nothing." +
		"\n\nAllow only a folder that holds nothing but models: a model that attacks the engine could read what is in it."
}

// noticeModelFiles says, once at start and passively, that the model folder holds files the host could
// add. It offers no button and starts nothing: the tray's Add model files… is the only way in.
func (ap *app) noticeModelFiles() {
	if ap.mm == nil {
		return
	}
	if ap.modelFolderCheck() != nil {
		ap.tr.Notify("Your model folder cannot be used", "It holds more than models. Make a subfolder just for models, and choose it under Model folder in the tray menu.")
		return
	}
	// An earlier version had no sandbox to ask for: a folder the host chose then needs this one click.
	if ap.engineSandboxed() && ap.modelGrant() == "" && !supervisor.CanEngineRead(ap.mm.Dir()) {
		ap.tr.Notify("The engine cannot read your model folder", "Choose Model folder in the tray menu and pick it again to allow this.")
		return
	}
	s := ap.mm.Scan()
	if n := len(s.Found) + len(s.Refused); n > 0 { // a refused file also needs the host: the dialog says why
		if ap.win != nil {
			ap.win.Println(strings.Replace(modelFilesNotice(n), "choose Add model files in the tray menu", "run cragent --add-model <file> (cragent models scan lists them)", 1))
			return
		}
		ap.tr.Notify("Model files found", modelFilesNotice(n))
	}
}

func modelFilesNotice(n int) string {
	what := "1 model file is"
	if n > 1 {
		what = fmt.Sprintf("%d model files are", n)
	}
	return what + " in the model folder but not added. To use them, choose Add model files in the tray menu."
}

// addModels is the host's own import of GGUF files from the model folder (ruling B64). Nothing from
// the hub leads here. onAction runs on its own goroutine, so the hash blocks neither tray nor link.
func (ap *app) addModels() {
	if !ap.adding.CompareAndSwap(false, true) {
		return
	}
	defer ap.adding.Store(false)
	s := ap.mm.Scan()
	if len(s.Found) == 0 {
		ui.Info(ui.NothingToAddText(s))
		return
	}
	if len(s.Refused) > 0 {
		ui.Info(ui.RefusedText(s))
	}
	keys, ok := ui.PickModelFiles(s)
	if !ok || !ui.Confirm(ui.ConfirmAddText(s, keys), "Add") {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := ui.NewProgress(cancel)
	importAndTell(ctx, ap.mm, s.Picks(keys), p.Set, func() {
		p.Close()
		ap.requestRefresh()
	}, ui.Info)
}

// importAndTell always tells the host what happened: a cancel keeps the files finished before it, so
// even a cancelled import has something to say.
func importAndTell(ctx context.Context, mm *models.Manager, picks []models.Found, progress models.ImportProgress, finished func(), tell func(string)) {
	results := mm.Import(ctx, picks, progress)
	finished()
	tell(ui.ImportResultText(results))
}

// toggleSandbox is the host's own choice, on this PC, about running the engine outside its
// low-integrity sandbox when CUDA does not work inside it. Nothing from the hub leads here.
func (ap *app) toggleSandbox() {
	low := ap.a.Level() == supervisor.LevelAppContainer
	if low && !ui.Confirm(lowIntegrityQuestion(), "Use low integrity") {
		return
	}
	if err := ap.st.Update(func(c *store.Config) { c.EngineLowIntegrity = low }); err != nil {
		ui.Error("The choice could not be saved on this PC.")
		return
	}
	ap.a.AllowLowIntegrity(low)
	ap.log.Warn("the host changed the engine's isolation", "isolation", ap.a.Level().String())
	text := "This takes effect the next time a model loads."
	if !low && ap.modelGrant() == "" && !supervisor.CanEngineRead(ap.mm.Dir()) {
		text += "\n\nThe sandbox cannot read your model folder yet: choose Model folder in the tray menu and pick it again to allow this."
	}
	ui.Info(text)
}

func (ap *app) setToken() {
	tok, ok := ui.AskHFToken()
	if !ok {
		return
	}
	// The tray and the command line (local.go) share what follows.
	if tok == "" {
		if err := ap.clearHFToken(); err != nil {
			ui.Error(err.Error())
			return
		}
		ui.Info("The Hugging Face token was removed from this PC.")
		return
	}
	if err := ap.saveHFToken(context.Background(), tok); err != nil {
		ui.Error(err.Error())
		return
	}
	ui.Info("The token was saved on this PC. It is sent only to huggingface.co, never to the hub.")
}

func (ap *app) setFolder() {
	dir, ok := ui.PickFolder(ap.mm.Dir())
	if !ok {
		return
	}
	if in := ap.a.Snapshot(true); in.Engine != protocol.EngineUnloaded && in.Engine != protocol.EngineError {
		ui.Error("A model is loaded. Unload it in the hub (or pause hosting) before changing the model folder.")
		return
	}
	if err := supervisor.CheckModelFolder(dir, ap.st.Dir()); err != nil {
		ui.Error(err.Error())
		return
	}
	// The engine's sandbox can read a folder only if the folder says so, and this one is the host's.
	own := supervisor.IsOwnModelFolder(dir, ap.st.Dir())
	readable := own || supervisor.CanEngineRead(dir)
	added := false
	if !readable && ap.engineSandboxed() {
		if !ui.Confirm(modelFolderQuestion(dir), "Allow") {
			return
		}
		var err error
		if added, err = supervisor.GrantModelFolder(dir); err != nil {
			ui.Error("The engine cannot be allowed to read that folder: " + err.Error() + ".")
			return
		}
		readable = true
	}
	old := ap.mm.Dir()
	if err := ap.mm.SetDir(dir); err != nil {
		if added {
			_ = supervisor.RevokeModelGrant(dir)
		}
		ui.Error("That folder cannot be used: " + err.Error() + ".")
		return
	}
	if err := ap.st.Update(func(c *store.Config) {
		c.ModelsDir = ap.mm.Dir()
		c.EngineReadFolder = ""
		if !own && readable { // never without the host's click: a later load may renew this folder's entry
			c.EngineReadFolder = ap.mm.Dir()
		}
	}); err != nil {
		ap.log.Warn("model folder not saved", "err", err.Error())
	}
	if added {
		ap.recordGrant(dir)
	}
	if !strings.EqualFold(filepath.Clean(old), filepath.Clean(ap.mm.Dir())) {
		revokeGrants(ap.st, old, ap.log)
	}
	ap.log.Info("model folder changed", "models_dir", ap.mm.Dir())
	ap.requestRefresh()
	ui.Info("The model folder is now " + ap.mm.Dir() + ".\nFiles in the old folder were left where they are.")
}

// allowAll is the debug build's --approve=allow.
type allowAll struct{}

func (allowAll) Ask(context.Context, models.Prompt) bool { return true }

// maxLogSize is when the log moves to agent.log.1, while the agent runs too: a talkative hub must
// not be able to fill the disk (finding L4).
const maxLogSize = 10 << 20

// logWriter writes each line to the log file and, best effort, to stderr.
type logWriter struct {
	mu     sync.Mutex
	path   string
	f      *os.File
	size   int64
	noEcho bool // nothing to stderr: the console window and the commands print their own words
}

// newLogWriter opens the log for appending. The agent runs on without a log if that fails.
func newLogWriter(path string) *logWriter {
	w := &logWriter{path: path}
	w.open()
	return w
}

func (w *logWriter) open() {
	if st, err := os.Stat(w.path); err == nil && st.Size() > maxLogSize {
		os.Remove(w.path + ".1")
		os.Rename(w.path, w.path+".1")
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		w.f, w.size = nil, 0
		return
	}
	w.f, w.size = f, 0
	if st, err := f.Stat(); err == nil {
		w.size = st.Size()
	}
}

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f != nil {
		if w.size+int64(len(p)) > maxLogSize {
			w.f.Close()
			if st, err := os.Stat(w.path); err == nil && st.Size() > 0 {
				os.Remove(w.path + ".1")
				os.Rename(w.path, w.path+".1")
			}
			w.open()
		}
		if w.f != nil {
			n, _ := w.f.Write(p)
			w.size += int64(n)
		}
	}
	if !w.noEcho {
		os.Stderr.Write(p) // fails silently in a build without a console
	}
	return len(p), nil
}

// quiet stops the copy to stderr.
func (w *logWriter) quiet() {
	w.mu.Lock()
	w.noEcho = true
	w.mu.Unlock()
}

func (w *logWriter) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f != nil {
		w.f.Close()
		w.f = nil
	}
}

// deriveID lowercases the file name without .gguf and keeps [a-z0-9._-].
func deriveID(name string) string {
	name = strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.TrimLeft(b.String(), "._-")
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}
