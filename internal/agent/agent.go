// Package agent is the agent's core: it answers the link's frames, runs the engine supervisor on
// load and unload, relays requests, hands downloads, inspects and deletes to the model manager, owns
// pause and sleep, and builds hello and status from its own state.
//
// In connector mode (ruling B88, Config.Connector) there is no engine and no model folder: the agent relays to its host's own
// llama-server, reports what that server offers, and on a router-mode server switches between the models it listed.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/connector"
	"github.com/cheetahrunout/cr-agent/internal/enginelock"
	"github.com/cheetahrunout/cr-agent/internal/fit"
	"github.com/cheetahrunout/cr-agent/internal/link"
	"github.com/cheetahrunout/cr-agent/internal/models"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/relay"
	"github.com/cheetahrunout/cr-agent/internal/status"
	"github.com/cheetahrunout/cr-agent/internal/store"
	"github.com/cheetahrunout/cr-agent/internal/supervisor"
	"github.com/cheetahrunout/cr-agent/internal/updater"
)

// Engine is a running engine (supervisor.Engine, or a fake in tests).
type Engine interface {
	Target() (base, key, alias string)
	PID() uint32
	Done() <-chan struct{}
	Stop()
}

// StartFunc starts an engine and returns once it is healthy.
type StartFunc func(ctx context.Context, c supervisor.Config) (Engine, error)

// Config configures the agent.
type Config struct {
	Version  string
	LlamaTag string
	// SupportedArchs is the architecture list of the pinned engine, reported in hello.
	SupportedArchs []string
	// SupportedPre is the pinned engine's pre-tokenizer list, reported in hello (ruling B87). The
	// models package checks a model against the same list before a download and before a load.
	SupportedPre []string
	EngineDir    string
	MemLimit     uint64
	// LogicalCores bounds threads; n_layer and n_ctx_train come from each model's own header.
	LogicalCores int
	Log          *slog.Logger

	// LocalModelPath and LocalModelID name one GGUF file outside the model folder (a development
	// aid kept from M0). Models downloaded through the hub come from Models.
	LocalModelPath string
	LocalModelID   string

	Models *models.Manager // nil: no model folder (downloads, inspect and delete answer unsupported)
	Store  *store.Store    // nil: pause and config are not persisted

	Start    StartFunc                                           // default: supervisor.Start
	Hardware func(ctx context.Context) protocol.Hardware         // default: empty report
	GPUInUse func(ctx context.Context, pid uint32) (bool, error) // nil: skip the CUDA check
	// ProbeCUDA asks the engine alone, under low integrity, whether it sees a CUDA device. Only its
	// "no" raises the tray's offer. Default with the real supervisor: supervisor.ProbeCUDA.
	ProbeCUDA func() (bool, error)
	// ModelGrant names the model folder the agent may let the sandbox read at a load: its own, or the one
	// the host allowed. "" means it changes no permissions.
	ModelGrant func() string
	// ModelGranted is told each path a read entry was added to, so that it can be taken away again.
	ModelGranted func(path string)
	// ModelFolderCheck says why the current model folder cannot be used; nil when it can.
	ModelFolderCheck func() error
	HFToken          func() string // absent | present | invalid; nil: not reported

	// OnChange is called when anything the tray shows may have changed. It must not block.
	OnChange func()
	// ResumedByHub is called when a pause set on this PC was lifted from the hub (ruling B4).
	ResumedByHub func()
	// TuneLink lets tests shorten the link's timings.
	TuneLink func(*link.Config)
	// GPUFree returns the free VRAM in bytes for the pre-load check (ruling B6); nil skips the check.
	GPUFree func(ctx context.Context) (int64, error)
	// RAMTotal is the PC's installed RAM in bytes for the RAM side of the pre-load check (ruling B78);
	// 0 skips it.
	RAMTotal int64
	// KeepAwake is told whether Windows should be kept from sleeping on its own (§12.4); nil: never.
	KeepAwake func(on bool)
	// WakeCheck verifies an engine kept across a sleep (ruling B12); default: /health, then a
	// one-token completion.
	WakeCheck func(ctx context.Context, base, key, alias string) error
	// Tick is how often the idle rules are checked (10 s); OfflineUnload is how long the hub may be
	// unreachable before the model is unloaded (180 s, ruling B10); IdleUnit is the unit of
	// idle_unload_min (a minute; tests shorten it).
	Tick, OfflineUnload, IdleUnit time.Duration
	// Updater installs a signed release (the update command); nil: this copy is not an installed one.
	Updater Updater
	// Restart is called after an update was installed: the process exits so the launcher starts the new version.
	Restart func()
	// LatestVerified is the newest version the daily check verified, reported in hello.
	LatestVerified func() string
	// RolledBack names, once, a version the launcher reverted before this start.
	RolledBack func() string
	// EngineCheck verifies the engine files against the signed release before they are run; nil: no check.
	EngineCheck func() error
	// CheckHub validates a hub URL read from the store; default link.ValidateHubURL (the build's host
	// allowlist). Tests that run a local hub replace it.
	CheckHub func(string) (string, error)

	// Connector, when set, is the host's own llama-server (ruling B88): connector mode. The host chose it on the PC (CR_SERVER
	// or the tray); nothing from the hub reaches it. Start, the model folder, the hardware scan and the idle rules are not used.
	Connector *connector.Server
	// Runtime is hello's runtime: native or container (ruling B86). Default native. In a container hello also carries the
	// image, and the hub's update is answered update_by_host.
	Runtime string
	// Image is hello.image in a container: the image the compose file names and whether a signed record matched it.
	Image func() *protocol.ImageInfo
	// LoadDeadline bounds a model switch on a router-mode server (ruling B28: 5 min, as a managed load).
	LoadDeadline time.Duration
	// Strata is the second engine where this build has it (rulings B85 and B89, strata.go); nil: llama.cpp only.
	Strata *StrataConfig
}

// Updater is the part of internal/updater the agent uses.
type Updater interface {
	Update(ctx context.Context, version string, progress updater.Progress) error
	// UpdateLocal is Update started by the host on the PC: nothing the hub said has a part in it.
	UpdateLocal(ctx context.Context, version string, progress updater.Progress) error
}

// Agent implements link.Handler.
type Agent struct {
	cfg   Config
	log   *slog.Logger
	relay *relay.Relay

	mu                sync.Mutex
	sess              *link.Session
	mode              string
	state             string
	engine            Engine
	loadedID          string
	engineID          string // the engine of loadedID: llama or strata (protocol 1.2 draft)
	settings          *protocol.Settings
	engineErr         string
	lastDisc          string
	loading           bool
	stopping          bool
	paused            bool
	sleeping          bool
	config            protocol.ConfigArgs
	sandboxResult     string
	testBeforeResolve func()             // tests only
	sandboxBlocked    bool               // the AppContainer does not work on this PC: the tray offers the opt-in
	driverTooOld      bool               // the last load found no CUDA device on a driver below the pin's floor
	driver            *enginelock.Driver // the PC's driver as the last hardware report gave it
	lowIntegrityOK    bool               // the host clicked the opt-in; remembered per PC by the caller
	hubVersion        string
	update            *protocol.UpdateStatus // set while an update runs or after one failed
	updating          bool
	attempts          int       // link connection attempts since Connect
	lastOnline        time.Time // last moment the link was connected (or the engine was loaded)
	lastActivity      time.Time // last moment a request ran (or the engine was loaded)
	stopTick          chan struct{}
	tickOnce          sync.Once
	cmdJobs           map[string]string             // download command id → model id
	inspects          map[string]context.CancelFunc // inspect command id → cancel

	// Connector mode (ruling B88).
	server      protocol.ServerReport // the last look at the host's server
	serverSaid  string                // what hello or status last said of it, to send a status only on a change
	connLoading string                // the model a switch on a router-mode server is bringing in
	hubTooOld   bool                  // the hub's welcome said a proto before 1.1: no request is served
	stopServer  context.CancelFunc

	linkMu     sync.Mutex
	linkCancel context.CancelFunc
	linkDone   chan struct{}
	linkHub    string
	linkKey    string
	phase      link.Phase
}

// New builds an agent.
func New(cfg Config) *Agent {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Connector != nil {
		// The model folder and everything that needs it are not used: downloads, inspects and deletes answer unsupported.
		cfg.Models, cfg.LocalModelPath, cfg.LocalModelID = nil, "", ""
		if cfg.Runtime == "" {
			cfg.Runtime = protocol.RuntimeNative
		}
	}
	if cfg.LoadDeadline <= 0 {
		cfg.LoadDeadline = 5 * time.Minute
	}
	realEngine := cfg.Start == nil && cfg.Connector == nil
	if cfg.Start == nil {
		cfg.Start = func(ctx context.Context, c supervisor.Config) (Engine, error) {
			e, err := supervisor.Start(ctx, c)
			if err != nil {
				return nil, err
			}
			return e, nil
		}
	}
	if cfg.ProbeCUDA == nil && realEngine {
		dir := cfg.EngineDir
		cfg.ProbeCUDA = func() (bool, error) { return supervisor.ProbeCUDA(dir) }
	}
	if cfg.OnChange == nil {
		cfg.OnChange = func() {}
	}
	if cfg.CheckHub == nil {
		cfg.CheckHub = link.ValidateHubURL
	}
	if cfg.WakeCheck == nil {
		cfg.WakeCheck = wakeCheck
	}
	if cfg.Tick <= 0 {
		cfg.Tick = 10 * time.Second
	}
	if cfg.OfflineUnload <= 0 {
		cfg.OfflineUnload = 180 * time.Second
	}
	if cfg.IdleUnit <= 0 {
		cfg.IdleUnit = time.Minute
	}
	a := &Agent{cfg: cfg, log: cfg.Log, state: protocol.EngineUnloaded, mode: "normal",
		cmdJobs: map[string]string{}, inspects: map[string]context.CancelFunc{}}
	a.relay = relay.New(a.target, cfg.Log)
	a.relay.Engine = a.servingEngine
	if cfg.Connector != nil {
		a.relay.Client, a.relay.Upstream = cfg.Connector.Client(), cfg.Connector
		// The first look before anything is said to the hub, so hello already says what the server offers.
		a.server = cfg.Connector.Poll(context.Background())
		ctx, cancel := context.WithCancel(context.Background())
		a.stopServer = cancel
		go cfg.Connector.Watch(ctx, a.onServer)
		a.log.Info("connector mode: relaying to the host's own server", "addr", cfg.Connector.Addr(), "answers", a.server.Reachable,
			"router", a.server.Router, "models", len(a.server.Models))
	}
	if cfg.Store != nil {
		c := cfg.Store.Config()
		a.paused = c.LocalPause
		if c.KeepAwake {
			t := true
			a.config.KeepAwake = &t
		}
		if c.IdleUnloadMin > 0 {
			n := c.IdleUnloadMin
			a.config.IdleUnloadMin = &n
		}
		if c.GPUSelect != "" {
			g := c.GPUSelect
			a.config.GPUSelect = &g
		}
		a.lowIntegrityOK = c.EngineLowIntegrity
	}
	if a.paused && cfg.Models != nil {
		cfg.Models.SetPaused(true)
	}
	a.stopTick = make(chan struct{})
	go func() {
		t := time.NewTicker(cfg.Tick)
		defer t.Stop()
		for {
			select {
			case <-a.stopTick:
				return
			case now := <-t.C:
				a.tick(now)
			}
		}
	}()
	return a
}

// tick applies the local idle rules (ruling B10), so a dead hub or a forgotten model never holds the
// host's VRAM: unload when the hub has been unreachable for more than 180 s, or after
// idle_unload_min without a request.
func (a *Agent) tick(now time.Time) {
	a.linkMu.Lock()
	phase := a.phase
	a.linkMu.Unlock()
	inflight := len(a.relay.Inflight())
	a.mu.Lock()
	if phase == link.PhaseConnected || a.lastOnline.IsZero() {
		a.lastOnline = now
	}
	if inflight > 0 || a.lastActivity.IsZero() {
		a.lastActivity = now
	}
	loaded := a.state == protocol.EngineLoaded && a.engine != nil && !a.sleeping
	idleMin := 0
	if a.config.IdleUnloadMin != nil {
		idleMin = *a.config.IdleUnloadMin
	}
	offline, idle := now.Sub(a.lastOnline), now.Sub(a.lastActivity)
	a.mu.Unlock()
	// A connector's model is its host's server's: neither a lost hub nor an idle time unloads it.
	if loaded && a.cfg.Connector == nil {
		switch {
		case offline > a.cfg.OfflineUnload:
			a.log.Warn("unloading the model: the hub has been unreachable too long", "offline_s", int(offline.Seconds()))
			a.Unload()
		case idleMin > 0 && inflight == 0 && idle > time.Duration(idleMin)*a.cfg.IdleUnit:
			a.log.Info("unloading the model: no request for the idle time", "idle_unload_min", idleMin)
			a.Unload()
		}
	}
	a.updateAwake()
}

// updateAwake keeps Windows from sleeping on its own while a request, a load or a download runs,
// and, when the host switched keep_awake on, for as long as a model is loaded (§12.4).
func (a *Agent) updateAwake() {
	if a.cfg.KeepAwake == nil {
		return
	}
	_, jobs := a.localModels()
	downloading := false
	for _, j := range jobs {
		if j.Kind == "download" && j.State == "running" {
			downloading = true
		}
	}
	inflight := len(a.relay.Inflight())
	a.mu.Lock()
	keep := a.config.KeepAwake != nil && *a.config.KeepAwake
	want := !a.sleeping && (inflight > 0 || a.loading || downloading || (keep && a.state == protocol.EngineLoaded))
	if a.cfg.Connector != nil {
		// A connector's server is always there, so "while a model is loaded" would be for ever: only a request or a switch holds it.
		want = !a.sleeping && (inflight > 0 || a.loading)
	}
	a.mu.Unlock()
	a.cfg.KeepAwake(want)
}

// Level is how the next engine will be isolated: the AppContainer, unless the host opted out on this PC.
func (a *Agent) Level() supervisor.Level {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.lowIntegrityOK {
		return supervisor.LevelLowIntegrity
	}
	return supervisor.LevelAppContainer
}

// wakeCheck is the default check of an engine kept across a sleep: /health, then one token.
func wakeCheck(ctx context.Context, base, key, alias string) error {
	c := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true, DialContext: supervisor.DialEngine}, Timeout: 20 * time.Second}
	do := func(method, path, body string) error {
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+key)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.Do(req)
		if err != nil {
			return errors.New(path + " did not answer")
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s answered HTTP %d", path, resp.StatusCode)
		}
		return nil
	}
	var err error
	for i := 0; i < 10; i++ { // the GPU may need a moment after the wake
		if err = do(http.MethodGet, "/health", ""); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	if err != nil {
		return err
	}
	b, _ := json.Marshal(map[string]any{"model": alias, "max_tokens": 1, "stream": false,
		"messages": []map[string]string{{"role": "user", "content": "hi"}}})
	return do(http.MethodPost, "/v1/chat/completions", string(b))
}

// Relay exposes the relay (tests).
func (a *Agent) Relay() *relay.Relay { return a.relay }

func (a *Agent) target(modelID string) (string, string, string, bool) {
	if c := a.cfg.Connector; c != nil {
		// The configured server, its key, and its own name for the id: the hub names only ids this agent reported.
		name := ""
		if modelID != "" {
			var ok bool
			if name, ok = c.Name(modelID); !ok {
				return "", "", "", false
			}
		}
		return c.Base(), c.Key(), name, true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.engine == nil || a.state != protocol.EngineLoaded {
		return "", "", "", false
	}
	b, k, al := a.engine.Target()
	return b, k, al, true
}

// servingEngine is the managed engine of the loaded model (llama or strata), for the relay's fitting of reasoning_effort; ""
// in connector mode, whose server is llama.cpp.
func (a *Agent) servingEngine() string {
	if a.cfg.Connector != nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.engineID
}

// capabilities: "parallel" says that a load may ask for up to 4 slots, so the hub may offer sharing (ruling B74).
// An agent without it refuses parallel != 1. chunked_bodies, thinking and props are protocol 1.3 (draft): bodies up to
// 8 MiB in req.body parts, chat_template_kwargs and reasoning_effort, and /props as a request path.
func (a *Agent) capabilities() []string {
	if a.cfg.Models != nil {
		return []string{"config", "inspect", "parallel", "engines", protocol.CapChunkedBodies, protocol.CapThinking, protocol.CapProps}
	}
	return []string{"config", "parallel", "engines", protocol.CapChunkedBodies, protocol.CapThinking, protocol.CapProps}
}

func (a *Agent) localModels() ([]protocol.LocalModel, []protocol.Job) {
	if a.cfg.Models == nil {
		return []protocol.LocalModel{}, []protocol.Job{}
	}
	return a.cfg.Models.Models(), a.cfg.Models.Jobs()
}

// Hello is the full state snapshot (§10.1).
func (a *Agent) Hello() *protocol.Hello {
	if a.cfg.Connector != nil {
		return a.connectorHello()
	}
	var hwr protocol.Hardware
	if a.cfg.Hardware != nil {
		hwr = a.cfg.Hardware(context.Background())
		card := ""
		for _, p := range hwr.Pools {
			if p.Kind == "dedicated" {
				card = p.Name
				break
			}
		}
		d := enginelock.Pinned().CheckDriver(hwr.Driver, card)
		a.mu.Lock()
		a.driver = &d
		a.mu.Unlock()
	}
	if hwr.Pools == nil {
		hwr.Pools = []protocol.Pool{}
	}
	ms, jobs := a.localModels()
	a.mu.Lock()
	defer a.mu.Unlock()
	h := &protocol.Hello{
		AgentVersion:         a.cfg.Version,
		Proto:                protocol.Proto,
		Platform:             runtime.GOOS + "-" + runtime.GOARCH,
		Backend:              "cuda",
		Capabilities:         a.capabilities(),
		SupportedArchs:       append([]string{}, a.cfg.SupportedArchs...),
		SupportedPre:         append([]string(nil), a.cfg.SupportedPre...),
		LlamaTag:             a.cfg.LlamaTag,
		Hardware:             hwr,
		Engine:               a.state,
		Models:               ms,
		Jobs:                 jobs,
		Inflight:             append([]string{}, a.relay.Inflight()...),
		LastDisconnectReason: a.lastDisc,
		LocalPause:           a.paused,
	}
	a.mu.Unlock()
	h.Engines = a.engines() // reads the agent's state itself
	a.mu.Lock()
	if a.cfg.HFToken != nil {
		h.HFToken = a.cfg.HFToken()
	}
	if a.cfg.LatestVerified != nil {
		h.LatestVerified = a.cfg.LatestVerified()
	}
	if a.state == protocol.EngineLoaded || a.state == protocol.EngineLoading {
		h.ModelID = a.loadedID
		h.SettingsInUse = a.settings
	}
	a.containerHello(h)
	return h
}

// OnWelcome records the session and mode.
func (a *Agent) OnWelcome(s *link.Session, w *protocol.Welcome) {
	a.mu.Lock()
	a.sess = s
	a.mode = w.Mode
	a.hubVersion = w.HubVersion
	if a.cfg.Connector != nil {
		// An older hub would take this connector for a managed machine: nothing is served until the hub speaks 1.1 (ruling B88).
		old := !protocol.ProtoAtLeast(w.Proto, 1, 1)
		if old && !a.hubTooOld {
			a.log.Error("the hub is too old for an agent beside its host's own server: it speaks protocol "+link.Clip(w.Proto)+
				", connector mode needs 1.1; every request is refused until the hub is updated", "hub_version", link.Clip(w.HubVersion))
		}
		a.hubTooOld = old
	}
	pendingError := a.engineErr != ""
	if a.cfg.RolledBack != nil && a.update == nil {
		if v := a.cfg.RolledBack(); v != "" { // the launcher reverted an update: tell the hub once
			a.update = &protocol.UpdateStatus{State: "failed", Version: v}
			pendingError = true
		}
	}
	a.mu.Unlock()
	if pendingError { // hello has no engine_error and no update state: a status frame carries them
		a.sendStatus(false)
	}
	if a.cfg.Connector != nil {
		a.connectorWelcomed()
	}
	a.cfg.OnChange()
}

// OnDisconnect forgets the session. The link has already cancelled every request on it.
func (a *Agent) OnDisconnect(reason string) {
	a.mu.Lock()
	a.sess = nil
	if a.sleeping {
		reason = "sleep"
	}
	a.lastDisc = reason
	for id, cancel := range a.inspects { // command ids die with the socket
		cancel()
		delete(a.inspects, id)
	}
	a.mu.Unlock()
	a.cfg.OnChange()
}

// OnFrame dispatches hub frames; it never blocks the reader.
func (a *Agent) OnFrame(s *link.Session, f protocol.Frame) {
	a.mu.Lock()
	if a.sess == nil {
		a.sess = s // a hub that skips welcome still gets answers on this socket
	}
	mode, paused, tooOld := a.mode, a.paused, a.hubTooOld
	a.mu.Unlock()
	switch f := f.(type) {
	case *protocol.Req:
		switch {
		case tooOld:
			a.relay.Refuse(s, f.ID, 503, "machine_offline", "this PC runs its own server, which needs a newer hub")
		case mode == "update_required":
			a.relay.Refuse(s, f.ID, 503, "machine_offline", "this PC needs an agent update")
		case paused:
			a.relay.Refuse(s, f.ID, 503, "machine_paused", "the host paused this PC")
		default:
			a.mu.Lock()
			a.lastActivity = time.Now()
			a.mu.Unlock()
			a.relay.Handle(s, f)
			a.updateAwake()
			a.cfg.OnChange()
		}
	case *protocol.Cancel:
		if !a.cancelID(f.ID) {
			a.log.Info("cancel for an unknown id dropped", "id", link.Clip(f.ID))
		}
	case *protocol.ReqBody:
		// A part of a body being assembled (protocol 1.3 draft); a part for any other id is late or stray, and dropped.
		if !a.relay.Part(f) {
			a.log.Info("req.body for an id whose body is not being assembled dropped", "id", link.Clip(f.ID))
		}
	case *protocol.Cmd:
		go a.handleCmd(s, f)
	}
}

// cancelID aborts a request (r-) or the job of a command (c-).
func (a *Agent) cancelID(id string) bool {
	if a.relay.Cancel(id) {
		return true
	}
	a.mu.Lock()
	modelID, isJob := a.cmdJobs[id]
	stopInspect := a.inspects[id]
	a.mu.Unlock()
	switch {
	case stopInspect != nil:
		stopInspect()
		return true
	case isJob && a.cfg.Models != nil:
		go a.cfg.Models.Cancel(modelID)
		return true
	}
	return false
}

func (a *Agent) cmdErr(s *link.Session, id, code, field, msg string) {
	_ = s.Send(&protocol.CmdErr{ID: id, Code: code, Field: field, Message: msg})
}

func (a *Agent) modelErr(s *link.Session, id string, e *models.Error) {
	_ = s.Send(&protocol.CmdErr{ID: id, Code: e.Code, Field: e.Field, Message: e.Message, NeedMB: e.NeedMB, FreeMB: e.FreeMB})
}

func (a *Agent) handleCmd(s *link.Session, c *protocol.Cmd) {
	a.log.Info("cmd", "id", c.ID, "op", c.Op)
	a.mu.Lock()
	mode, paused, loadedID := a.mode, a.paused, a.loadedID
	a.mu.Unlock()
	if mode == "update_required" && c.Op != protocol.OpUpdate && c.Op != protocol.OpConfig {
		a.cmdErr(s, c.ID, protocol.ErrUnsupported, "", "update required")
		return
	}
	if a.cfg.Connector != nil && (c.Op == protocol.OpLoad || c.Op == protocol.OpUnload) {
		a.connectorCmd(s, c, paused)
		return
	}
	switch args := c.Args.(type) {
	case *protocol.LoadArgs:
		if args.Settings.EngineID() == protocol.EngineStrata {
			if paused {
				a.cmdErr(s, c.ID, protocol.ErrBusy, "", "the host paused this PC")
				return
			}
			a.cmdLoadStrata(s, c.ID, args)
			return
		}
		a.cmdLoad(s, c.ID, args, paused)

	case *protocol.DownloadArgs:
		if a.cfg.Models == nil {
			a.cmdErr(s, c.ID, protocol.ErrUnsupported, "", "no model folder")
			return
		}
		if args.ModelID == loadedID {
			a.cmdErr(s, c.ID, protocol.ErrBusy, "", "the model is loaded; unload it first")
			return
		}
		_ = s.Send(&protocol.CmdAck{ID: c.ID})
		a.mu.Lock()
		a.cmdJobs[c.ID] = args.ModelID
		a.mu.Unlock()
		a.cfg.Models.Download(args, func(o models.Outcome) {
			a.mu.Lock()
			delete(a.cmdJobs, c.ID)
			a.mu.Unlock()
			// The command id died with its socket if that is gone; hello and status carry the outcome then.
			if o.Err != nil {
				a.modelErr(s, c.ID, o.Err)
			} else {
				_ = s.Send(&protocol.CmdDone{ID: c.ID, Result: o.Result})
			}
		})

	case *protocol.InspectArgs:
		if a.cfg.Models == nil {
			a.cmdErr(s, c.ID, protocol.ErrUnsupported, "", "no model folder")
			return
		}
		_ = s.Send(&protocol.CmdAck{ID: c.ID})
		ctx, cancel := context.WithCancel(s.Context())
		a.mu.Lock()
		a.inspects[c.ID] = cancel
		a.mu.Unlock()
		facts, ierr := a.cfg.Models.Inspect(ctx, args)
		a.mu.Lock()
		delete(a.inspects, c.ID)
		a.mu.Unlock()
		cancelled := ctx.Err() != nil
		cancel()
		switch {
		case cancelled:
			a.cmdErr(s, c.ID, protocol.ErrCancelled, "", "cancelled")
		case ierr != nil:
			a.modelErr(s, c.ID, ierr)
		default:
			a.log.Info("inspect", "repo", args.Repo, "arch", facts.Header.Arch, "from_disk", facts.FromDisk, "read_bytes", facts.ReadBytes)
			_ = s.Send(&protocol.CmdDone{ID: c.ID, Result: facts.Result()})
		}

	case *protocol.ModelArgs: // delete
		if a.cfg.Models == nil {
			a.cmdErr(s, c.ID, protocol.ErrUnsupported, "", "no model folder")
			return
		}
		if derr := a.cfg.Models.Delete(args.ModelID, args.ModelID == loadedID); derr != nil {
			a.modelErr(s, c.ID, derr)
			return
		}
		_ = s.Send(&protocol.CmdDone{ID: c.ID})

	case *protocol.EmptyArgs:
		_ = s.Send(&protocol.CmdAck{ID: c.ID})
		switch c.Op {
		case protocol.OpUnload:
			a.Unload()
		case protocol.OpPause:
			a.SetPaused(true, false)
		case protocol.OpResume:
			a.SetPaused(false, false)
		}
		_ = s.Send(&protocol.CmdDone{ID: c.ID})

	case *protocol.ConfigArgs:
		// Values are bounded by the decoder and stored; keep-awake and idle unload act on them later.
		a.mu.Lock()
		if args.KeepAwake != nil {
			a.config.KeepAwake = args.KeepAwake
		}
		if args.IdleUnloadMin != nil {
			a.config.IdleUnloadMin = args.IdleUnloadMin
		}
		if args.GPUSelect != nil {
			a.config.GPUSelect = args.GPUSelect
		}
		a.mu.Unlock()
		if a.cfg.Store != nil {
			if err := a.cfg.Store.Update(func(sc *store.Config) {
				if args.KeepAwake != nil {
					sc.KeepAwake = *args.KeepAwake
				}
				if args.IdleUnloadMin != nil {
					sc.IdleUnloadMin = *args.IdleUnloadMin
				}
				if args.GPUSelect != nil {
					sc.GPUSelect = *args.GPUSelect
				}
			}); err != nil {
				a.log.Warn("config not saved", "err", err.Error())
			}
		}
		_ = s.Send(&protocol.CmdAck{ID: c.ID})
		_ = s.Send(&protocol.CmdDone{ID: c.ID})

	case *protocol.IDArgs: // op cancel
		a.cancelID(args.ID)
		_ = s.Send(&protocol.CmdDone{ID: c.ID})

	case *protocol.UpdateArgs:
		a.cmdUpdate(s, c.ID, args.Version)

	default:
		a.cmdErr(s, c.ID, protocol.ErrUnsupported, "", "not in this version")
	}
}

// cmdUpdate runs update{version} (ruling B23). The hub names only the version; the updater builds
// every URL itself and verifies the signed manifest before it fetches anything else.
func (a *Agent) cmdUpdate(s *link.Session, id, version string) {
	if a.inContainer() {
		a.cmdErr(s, id, protocol.ErrUpdateByHost, "", updateMessage)
		return
	}
	if a.cfg.Updater == nil {
		a.cmdErr(s, id, protocol.ErrUnsupported, "", "this copy of the agent was not installed by the installer")
		return
	}
	a.mu.Lock()
	if a.updating {
		a.mu.Unlock()
		a.cmdErr(s, id, protocol.ErrBusy, "", "an update is already running")
		return
	}
	a.updating = true
	a.mu.Unlock()
	_ = s.Send(&protocol.CmdAck{ID: id})
	err := a.runUpdate(version, false)
	var ue *updater.Error
	switch {
	case err == nil:
		a.log.Info("update installed", "version", version)
		_ = s.Send(&protocol.CmdDone{ID: id, Result: map[string]any{"version": version, "restarting": true}})
		if a.cfg.Restart != nil {
			a.cfg.Restart()
		}
	case errors.Is(err, updater.ErrAlreadyInstalled):
		a.sendStatus(false)
		_ = s.Send(&protocol.CmdDone{ID: id, Result: map[string]any{"version": version, "already_installed": true}})
	case errors.As(err, &ue):
		a.log.Warn("update refused", "version", version, "code", ue.Code, "why", ue.Msg)
		a.sendStatus(false)
		a.cmdErr(s, id, ue.Code, "", ue.Msg)
	default:
		a.log.Warn("update failed", "version", version, "err", err.Error())
		a.sendStatus(false)
		a.cmdErr(s, id, protocol.ErrUpdateFailed, "", "the update failed")
	}
}

// InstallUpdate is the tray's *Install update* (ruling B9): the host starts it on the PC, with no hub
// involved, for the version the daily check verified. On success the agent restarts into it.
func (a *Agent) InstallUpdate(version string) error {
	if a.cfg.Updater == nil {
		return errors.New("this copy of the agent was not installed by the installer")
	}
	a.mu.Lock()
	if a.updating {
		a.mu.Unlock()
		return errors.New("an update is already running")
	}
	a.updating = true
	a.mu.Unlock()
	err := a.runUpdate(version, true)
	if errors.Is(err, updater.ErrAlreadyInstalled) {
		a.sendStatus(false)
		return nil
	}
	if err != nil {
		a.log.Warn("update from the tray failed", "version", version, "err", err.Error())
		a.sendStatus(false)
		return err
	}
	a.log.Info("update installed from the tray", "version", version)
	if a.cfg.Restart != nil {
		a.cfg.Restart()
	}
	return nil
}

// runUpdate runs the updater with progress as status frames. The caller set a.updating.
func (a *Agent) runUpdate(version string, local bool) error {
	lastState, lastPct := "", -1.0
	progress := func(state string, pct float64) {
		whole := float64(int(pct))
		if state == lastState && whole == lastPct {
			return
		}
		lastState, lastPct = state, whole
		a.mu.Lock()
		a.update = &protocol.UpdateStatus{State: state, Pct: &whole, Version: version}
		a.mu.Unlock()
		a.sendStatus(false)
	}
	// The update goes on if the socket drops: it is the agent's own job, like a download.
	run := a.cfg.Updater.Update
	if local {
		run = a.cfg.Updater.UpdateLocal
	}
	err := run(context.Background(), version, progress)
	a.mu.Lock()
	a.updating = false
	switch {
	case err == nil:
	case errors.Is(err, updater.ErrAlreadyInstalled):
		a.update = nil
	default:
		a.update = &protocol.UpdateStatus{State: "failed", Version: version}
	}
	a.mu.Unlock()
	return err
}

// HubVersion is the hub's version from the last welcome.
func (a *Agent) HubVersion() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hubVersion
}

// LinkAttempts counts the connection attempts since Connect (the launcher's health gate, ruling B22).
func (a *Agent) LinkAttempts() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.attempts
}

func (a *Agent) cmdLoad(s *link.Session, id string, args *protocol.LoadArgs, paused bool) {
	if paused {
		a.cmdErr(s, id, protocol.ErrBusy, "", "the host paused this PC")
		return
	}
	// Held from here, through the first load's hash: a slow hash must not finish after a later load
	// and replace the model that one loaded.
	if !a.beginLoad() {
		a.cmdErr(s, id, protocol.ErrBusy, "", "a load is already running")
		return
	}
	defer a.endLoad()
	lim := supervisor.Limits{LogicalCores: a.cfg.LogicalCores}
	// Settings are judged against the machine's bounds first, so a bad value is named even for an unknown model.
	if fe := supervisor.CheckSettings(args.Settings, lim); fe != nil {
		a.log.Warn("load refused", "id", id, "field", fe.Field)
		a.cmdErr(s, id, protocol.ErrBadSetting, fe.Field, fe.Msg)
		return
	}
	_ = s.Send(&protocol.CmdAck{ID: id}) // before the first load's hash, which can take a minute
	path := ""
	var needMB int64
	switch {
	case a.cfg.LocalModelID != "" && args.ModelID == a.cfg.LocalModelID:
		path = a.cfg.LocalModelPath
	case a.cfg.Models != nil:
		if a.testBeforeResolve != nil {
			a.testBeforeResolve()
		}
		l, lerr := a.cfg.Models.ResolveProgress(args.ModelID, a.hashProgress(s, id))
		if lerr != nil {
			a.modelErr(s, id, lerr)
			return
		}
		path = l.Path
		lim.NLayer, lim.NCtxTrain = int(l.Header.BlockCount), int(l.Header.ContextLength)
		lim.Model, lim.NextN = true, int(l.Header.NextNLayers)
		if fe := supervisor.CheckSettings(args.Settings, lim); fe != nil { // now against the model's own header
			a.log.Warn("load refused", "id", id, "field", fe.Field)
			a.cmdErr(s, id, protocol.ErrBadSetting, fe.Field, fe.Msg)
			return
		}
		// RAM first: it depends on nothing loaded, and the VRAM check unloads the model that is in.
		if a.checkRAM(s, id, l, args.Settings) {
			return
		}
		var refused bool
		if refused, needMB = a.checkVRAM(s, id, l, args.Settings); refused {
			return
		}
	default:
		a.cmdErr(s, id, protocol.ErrNotFound, "model_id", "model not on this PC")
		return
	}
	res, err := a.loadHeld(s.Context(), args.ModelID, path, args.Settings)
	if err != nil {
		code := protocol.ErrEngineFailed
		if errors.Is(err, errBusy) {
			code = protocol.ErrBusy
		}
		if errors.Is(err, supervisor.ErrEngineOutOfMemory) {
			a.outOfMemory(s, id, needMB)
			return
		}
		msg := "engine did not start"
		if errors.Is(err, errNoCUDAUnderLowIL) {
			msg = EngineNoCUDALowIL + ": the engine got no GPU in its sandbox with these settings"
		}
		if errors.Is(err, errDriverTooOld) { // only the host can update the driver
			_, need := a.DriverTooOld()
			msg = EngineDriverTooOld + ": the NVIDIA driver on this PC is older than this engine needs; the host must update it to " + need + " or newer"
		}
		if errors.Is(err, errFolderRefused) { // the path and the reason stay on the PC
			msg = EngineFolderRefused + ": the model folder on this PC cannot be used; only the host can choose another, on the PC"
		}
		a.cmdErr(s, id, code, "", msg)
		return
	}
	_ = s.Send(&protocol.CmdDone{ID: id, Result: res})
}

// hashProgressEvery is how often a load reports the hashing of a first load. The hub restarts its load
// deadline on each report, so the minutes a large model's hash takes do not count against it.
const hashProgressEvery = 5 * time.Second

// hashProgress reports a first load's hashing to the hub as cmd.progress, at most every hashProgressEvery.
func (a *Agent) hashProgress(s *link.Session, id string) models.HashProgress {
	var last time.Time
	return func(done, total int64) {
		if time.Since(last) < hashProgressEvery && done < total {
			return
		}
		last = time.Now()
		d, t := done, total
		p := 0.0
		if total > 0 {
			p = float64(done) * 100 / float64(total)
		}
		_ = s.Send(&protocol.CmdProgress{ID: id, State: "running", Pct: &p, BytesDone: &d, BytesTotal: &t})
	}
}

// checkRAM is the RAM side of the pre-load check (ruling B78): what stays out of the GPU, weights and
// KV cache, must fit in the hub's RAM budget, RAM − max(6 GiB, 25 %). As in checkVRAM nothing is
// adjusted, and an estimate on the unknown-layout fallback does not refuse. It reports whether the load
// was refused.
func (a *Agent) checkRAM(s *link.Session, id string, l *models.Loadable, st protocol.Settings) bool {
	if a.cfg.RAMTotal <= 0 || !l.SizesOK {
		return false
	}
	need, uncertain := fit.RAMFor(l.Header, l.Sizes, st)
	needMB, budgetMB, fits := fit.CheckRAM(need, a.cfg.RAMTotal)
	a.log.Info("pre-load RAM check", "need_mb", needMB, "budget_mb", budgetMB, "fits", fits, "unknown_layout", uncertain)
	if fits || uncertain {
		return false
	}
	_ = s.Send(&protocol.CmdErr{ID: id, Code: protocol.ErrInsufficientRAM, NeedMB: &needMB, FreeMB: &budgetMB,
		Message: "not enough RAM for the part of the model that stays out of the GPU with these settings"})
	return true
}

// checkVRAM is the pre-load check of ruling B6: the estimate for these settings, from the model's own
// header, must fit in the free VRAM minus 0.5 GiB. Nothing is adjusted: a load that does not fit is
// refused with the numbers. It reports whether the load was refused, and the megabytes it estimated.
//
// An estimate that rests on the unknown-layout fallback does not refuse: the engine tries, and a real
// out-of-memory load ends as an engine error with the same code.
func (a *Agent) checkVRAM(s *link.Session, id string, l *models.Loadable, st protocol.Settings) (bool, int64) {
	if a.cfg.GPUFree == nil {
		return false, 0
	}
	// The sizes are every part's: the first part of a set may hold few of the weights, or none.
	if !l.SizesOK {
		return false, 0
	}
	est := fit.For(l.Header, l.Sizes, st)
	if est.Total() == 0 {
		return false, 0 // nothing goes to the GPU
	}
	// A model that is loaded now will be replaced by this load: free its memory before measuring.
	a.mu.Lock()
	loaded := a.engine != nil
	a.mu.Unlock()
	if loaded {
		a.Unload()
	}
	free, err := a.cfg.GPUFree(s.Context())
	if err != nil {
		a.log.Warn("free VRAM unknown; loading without the pre-load check", "err", err.Error())
		return false, 0
	}
	need, freeMB, fits := fit.Check(est, free)
	a.log.Info("pre-load check", "need_mb", need, "free_mb", freeMB, "gpu_blocks", est.GPUBlocks, "fits", fits, "unknown_layout", est.Uncertain)
	if fits {
		return false, need
	}
	if est.Uncertain {
		a.log.Warn("the estimate rests on the unknown-layout fallback, so the engine tries anyway", "arch", l.Header.Arch, "need_mb", need, "free_mb", freeMB)
		return false, need
	}
	_ = s.Send(&protocol.CmdErr{ID: id, Code: protocol.ErrInsufficientVRAM, NeedMB: &need, FreeMB: &freeMB,
		Message: "not enough free GPU memory for these settings"})
	return true, need
}

// outOfMemory answers a load the engine could not fit, with the code of the pre-load check.
func (a *Agent) outOfMemory(s *link.Session, id string, needMB int64) {
	e := &protocol.CmdErr{ID: id, Code: protocol.ErrInsufficientVRAM, Message: "the engine ran out of GPU memory loading this model"}
	if needMB > 0 {
		e.NeedMB = &needMB
	}
	if a.cfg.GPUFree != nil {
		if free, err := a.cfg.GPUFree(s.Context()); err == nil {
			mb := free >> 20
			e.FreeMB = &mb
		}
	}
	_ = s.Send(e)
}

var errBusy = errors.New("a load is already running, or the PC is paused or asleep")

// Load (re)starts the engine on a model file with the given settings. ctx bounds the wait for /health.
func (a *Agent) Load(ctx context.Context, modelID, path string, st protocol.Settings) (map[string]any, error) {
	if !a.beginLoad() {
		return nil, errBusy
	}
	defer a.endLoad()
	return a.loadHeld(ctx, modelID, path, st)
}

// beginLoad takes the one load slot; false when a load is running or the PC is paused or asleep.
func (a *Agent) beginLoad() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.loading || a.paused || a.sleeping {
		return false
	}
	a.loading = true
	return true
}

func (a *Agent) endLoad() {
	a.mu.Lock()
	a.loading = false
	a.mu.Unlock()
}

// loadHeld is Load for a caller that holds the load slot.
func (a *Agent) loadHeld(ctx context.Context, modelID, path string, st protocol.Settings) (map[string]any, error) {
	return a.loadEngine(ctx, modelID, path, st, nil)
}

// loadEngine starts an engine for a caller that holds the load slot: llama-server on path, or Strata with its launch.
func (a *Agent) loadEngine(ctx context.Context, modelID, path string, st protocol.Settings, strata *supervisor.StrataLaunch) (map[string]any, error) {
	a.mu.Lock()
	if a.paused || a.sleeping { // paused or put to sleep during the first load's hash
		a.mu.Unlock()
		return nil, errBusy
	}
	old := a.engine
	inUse := settingsInUse(st)
	a.engine, a.state, a.settings, a.engineErr, a.loadedID, a.engineID = nil, protocol.EngineLoading, &inUse, "", modelID, st.EngineID()
	a.mu.Unlock()
	a.sendStatus(false)
	if old != nil {
		a.stopEngine(old)
	}
	// The load continues even if the socket drops (long jobs are agent-owned, ruling B3).
	lctx := context.WithoutCancel(ctx)

	check := a.cfg.EngineCheck
	if strata != nil {
		check = a.strataCheck
	}
	if check != nil {
		if err := check(); err != nil { // the engine files are not the signed ones: never run them
			a.mu.Lock()
			a.state, a.engineErr, a.settings, a.loadedID = protocol.EngineError, "engine_files_changed", nil, ""
			a.mu.Unlock()
			a.log.Error("load refused: the engine files do not match the signed release", "err", err.Error())
			a.sendStatus(false)
			return nil, err
		}
	}
	if a.cfg.ModelFolderCheck != nil {
		if err := a.cfg.ModelFolderCheck(); err != nil { // nothing is started and nothing is granted
			a.mu.Lock()
			a.state, a.engineErr, a.settings, a.loadedID = protocol.EngineError, EngineFolderRefused, nil, ""
			a.mu.Unlock()
			a.log.Error("load refused: the model folder cannot be used", "why", err.Error())
			a.sendStatus(false)
			return nil, fmt.Errorf("%w: %v", errFolderRefused, err)
		}
	}
	a.mu.Lock()
	level, gpuSelect := supervisor.LevelAppContainer, ""
	if a.lowIntegrityOK {
		level = supervisor.LevelLowIntegrity
	}
	if a.config.GPUSelect != nil {
		gpuSelect = *a.config.GPUSelect
	}
	a.mu.Unlock()
	sc := supervisor.Config{EngineDir: a.cfg.EngineDir, ModelPath: path, Alias: modelID,
		Settings: st, Level: level, GPUSelect: gpuSelect, MemLimit: a.cfg.MemLimit, Log: a.log}
	if strata != nil {
		sc.Engine, sc.Strata, sc.ModelPath = protocol.EngineStrata, strata, strata.Model
	}
	if a.cfg.ModelGrant != nil {
		sc.ModelGrant = a.cfg.ModelGrant()
	}
	sc.OnGrant = a.cfg.ModelGranted
	t0 := time.Now()
	eng, err := a.cfg.Start(lctx, sc)
	wantGPU := st.GPULayers.All || st.GPULayers.N > 0 || strata != nil
	failure := EngineFailed
	// The offer to leave the AppContainer. A load's settings come from the hub and a model can crash on
	// purpose, so only the agent's own probe may raise it. Below the AppContainer nothing is left to offer.
	// noDevice is the agent's own evidence that the engine sees no CUDA device: the probe's "no", or at low
	// integrity (no probe) an engine with no CUDA context.
	probed, noDevice := false, false
	probeForOffer := func() {
		// A failed Strata start says nothing of llama.cpp's sandbox: Strata never runs at low integrity, so no offer.
		if level != supervisor.LevelAppContainer || a.cfg.ProbeCUDA == nil || strata != nil {
			return
		}
		found, perr := a.cfg.ProbeCUDA()
		a.log.Info("CUDA probe in the AppContainer", "device_found", found, "probe_failed", perr != nil)
		probed, noDevice = true, perr == nil && !found
	}
	switch {
	case errors.Is(err, supervisor.ErrEngineOutOfMemory):
		// The model did not fit. That says nothing about the sandbox, so no probe and no offer.
		a.setSandboxResult("failed: the engine ran out of GPU memory at " + level.String())
		failure = protocol.ErrInsufficientVRAM
	case errors.Is(err, supervisor.ErrSandboxUnavailable):
		// An engine error, never a start with weaker isolation (ruling B63). A model can have caused this:
		// the container's own profile is writable from inside. Start has already made that profile anew and
		// tried again, so only the agent's own probe may now raise the host's offer.
		a.setSandboxResult("failed: " + level.String() + " cannot be used on this PC")
		a.log.Error("the engine's isolation cannot be used on this PC", "isolation", level.String(), "err", err.Error())
		probeForOffer()
	case err != nil:
		a.setSandboxResult("failed: the engine did not start at " + level.String())
		probeForOffer()
	case wantGPU && a.cfg.GPUInUse != nil:
		ok, cerr := a.gpuInUse(lctx, eng)
		switch {
		case cerr != nil:
			// The check itself failed. The engine stays where it is, in the sandbox.
			a.setSandboxResult("ok: engine healthy at " + level.String() + " (CUDA could not be checked)")
		case !ok:
			a.setSandboxResult("failed: the engine holds no CUDA context at " + level.String())
			eng.Stop()
			eng, err, failure = nil, errNoCUDAUnderLowIL, EngineNoCUDALowIL
			noDevice = level != supervisor.LevelAppContainer
			probeForOffer()
		default:
			a.setSandboxResult("ok: CUDA context present at " + level.String())
		}
	default:
		a.setSandboxResult("ok: engine healthy at " + level.String() + " (CUDA not checked)")
	}
	// No CUDA device and a driver below the pin's floor: the driver is the cause, and leaving the sandbox
	// cannot help, so the host is told to update it and is not offered low integrity for this.
	tooOld := false
	if err != nil && noDevice {
		if d := a.checkDriver(lctx); d.TooOld {
			tooOld, failure = true, EngineDriverTooOld
			err = fmt.Errorf("%w (%w)", errDriverTooOld, err)
			a.log.Error("the NVIDIA driver is older than this engine needs", "driver", d.Version, "need", d.Need)
		}
	}
	a.mu.Lock()
	if probed {
		a.sandboxBlocked = noDevice && !tooOld
	}
	if err != nil && noDevice {
		a.driverTooOld = tooOld
	}
	a.mu.Unlock()
	ms := time.Since(t0).Milliseconds()
	a.mu.Lock()
	if err == nil && (a.paused || a.sleeping) { // paused or put to sleep while the engine was starting
		a.state, a.settings, a.loadedID = protocol.EngineUnloaded, nil, ""
		a.mu.Unlock()
		eng.Stop()
		a.sendStatus(false)
		return nil, errBusy
	}
	if err != nil {
		a.state, a.engineErr, a.settings, a.loadedID = protocol.EngineError, failure, nil, ""
		a.mu.Unlock()
		a.log.Error("load failed", "code", failure, "err", err.Error(), "ms", ms)
		a.sendStatus(false)
		return nil, err
	}
	a.engine, a.state = eng, protocol.EngineLoaded
	a.lastActivity, a.lastOnline = time.Now(), time.Now() // both idle clocks start at the load
	a.sandboxBlocked = false                              // the engine just worked at this level
	a.driverTooOld = false
	a.mu.Unlock()
	// low_il is true at both levels: an AppContainer is low integrity too, and nothing lower is ever
	// started. The schema has no field for which level, so the log and the tray say that.
	res := map[string]any{"start_ms": ms, "low_il": true, "engine": st.EngineID(), "engine_version": a.engineVersion(st.EngineID())}
	if a.cfg.GPUInUse != nil && wantGPU {
		onGPU, err := a.gpuInUse(lctx, eng)
		res["cuda_context"] = onGPU
		if err != nil || !onGPU {
			a.log.Warn("engine holds no CUDA context; it is running on the CPU", "err", fmt.Sprint(err))
		}
	}
	a.log.Info("model loaded", "model_id", modelID, "engine", st.EngineID(), "ms", ms, "isolation", level.String(), "low_il", true, "cuda_context", res["cuda_context"],
		"draft", inUse.Draft)
	go a.watch(eng)
	a.sendStatus(false)
	return res, nil
}

// Engine error codes of status.engine_error.
const (
	EngineFailed      = "engine_failed"
	EngineNoCUDALowIL = "no_cuda_under_low_integrity"
	// EngineDriverTooOld: the engine saw no CUDA device and the NVIDIA driver is below the pin's min_driver.
	EngineDriverTooOld = "driver_too_old"
)

var (
	errNoCUDAUnderLowIL = errors.New("the engine holds no CUDA context in its sandbox")
	errDriverTooOld     = errors.New("the NVIDIA driver is older than this engine needs")
)

// checkDriver reads the PC's NVIDIA driver and first card from the hardware report and says what the pin
// needs of it. It is remembered for the tray and About.
func (a *Agent) checkDriver(ctx context.Context) enginelock.Driver {
	var version, card string
	if a.cfg.Hardware != nil {
		h := a.cfg.Hardware(ctx)
		version = h.Driver
		for _, p := range h.Pools {
			if p.Kind == "dedicated" {
				card = p.Name
				break
			}
		}
	}
	d := enginelock.Pinned().CheckDriver(version, card)
	a.mu.Lock()
	a.driver = &d
	a.mu.Unlock()
	return d
}

// DriverTooOld reports that the last load failed for want of a CUDA device on a driver below the pin's
// floor, and the version the host should install. The tray then says so, and offers no low integrity.
func (a *Agent) DriverTooOld() (bool, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.driverTooOld || a.driver == nil {
		return false, ""
	}
	return true, a.driver.Need
}

// Driver is what the pin says of this PC's NVIDIA driver, for About: from the last hardware report, or read
// now when there was none.
func (a *Agent) Driver() enginelock.Driver {
	a.mu.Lock()
	d := a.driver
	a.mu.Unlock()
	if d != nil {
		return *d
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return a.checkDriver(ctx)
}

// DriverHint reports that the last load failed on a card the engine carries only PTX for, whose driver
// meets the floor but not what such a card needs; the version to install. A hint only: the cause is not certain.
func (a *Agent) DriverHint() (bool, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != protocol.EngineError || a.driver == nil || !a.driver.Hint {
		return false, ""
	}
	return true, a.driver.Need
}

// EngineFolderRefused is the engine error of a stored model folder the sandbox must not be given.
const EngineFolderRefused = "model_folder_refused"

var errFolderRefused = errors.New("the model folder cannot be used")

// SandboxBlocked reports that the AppContainer does not work on this PC, by the agent's own evidence. The
// tray then offers the host the opt-in to low integrity.
func (a *Agent) SandboxBlocked() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sandboxBlocked
}

// AllowLowIntegrity records the host's own choice to run the engine at low integrity instead of in
// the AppContainer on this PC. It is reached only from the tray, after the host clicked; no frame from the
// hub leads here. Nothing weaker than low integrity exists.
func (a *Agent) AllowLowIntegrity(ok bool) {
	a.mu.Lock()
	a.lowIntegrityOK = ok
	if ok {
		a.sandboxBlocked = false
	}
	a.mu.Unlock()
	a.cfg.OnChange()
}

func (a *Agent) setSandboxResult(s string) {
	a.mu.Lock()
	a.sandboxResult = s
	a.mu.Unlock()
	a.log.Info("sandbox result", "result", s)
}

// SandboxResult reports the outcome of the last start.
func (a *Agent) SandboxResult() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sandboxResult
}

// watch notices an engine that exits without being asked to.
func (a *Agent) watch(e Engine) {
	<-e.Done()
	a.mu.Lock()
	if a.engine != e || a.stopping {
		a.mu.Unlock()
		return
	}
	a.engine, a.state, a.engineErr, a.settings, a.loadedID = nil, protocol.EngineError, "engine_exited", nil, ""
	a.mu.Unlock()
	a.log.Error("engine exited unexpectedly")
	if id, ok := e.(interface{ ID() string }); ok && id.ID() == protocol.EngineStrata {
		e.Stop() // one program of a Strata load is gone: end the others, so nothing holds the GPU
	}
	a.sendStatus(false)
}

func (a *Agent) stopEngine(e Engine) {
	a.mu.Lock()
	a.stopping = true
	a.mu.Unlock()
	e.Stop()
	a.mu.Lock()
	a.stopping = false
	a.mu.Unlock()
}

// Unload stops the engine. A connector has none: its server's models are its host's, and a pause, a quit or an update leaves
// them where they are. Only the hub's unload command on a router-mode server unloads one there (connectorCmd).
func (a *Agent) Unload() {
	if a.cfg.Connector != nil {
		a.sendStatus(false)
		return
	}
	a.mu.Lock()
	e := a.engine
	a.engine, a.settings, a.loadedID = nil, nil, ""
	if e != nil {
		a.state = protocol.EngineUnloading
	} else if a.state != protocol.EngineLoading {
		a.state, a.engineErr = protocol.EngineUnloaded, ""
	}
	a.mu.Unlock()
	if e != nil {
		a.sendStatus(false)
		a.stopEngine(e)
		a.mu.Lock()
		if a.state == protocol.EngineUnloading {
			a.state = protocol.EngineUnloaded
		}
		a.mu.Unlock()
	}
	a.sendStatus(false)
}

// SetPaused is "Pause hosting": it stops every answer, unloads the model so the GPU is free, and
// pauses downloads. It is one switch whether flipped in the tray (local) or by the hub's pause and
// resume commands; a pause lifted from the hub is reported to the tray (ruling B4).
func (a *Agent) SetPaused(p, local bool) {
	a.mu.Lock()
	was := a.paused
	a.paused = p
	a.mu.Unlock()
	if was == p {
		return
	}
	a.log.Info("pause changed", "paused", p, "local", local)
	if a.cfg.Store != nil {
		if err := a.cfg.Store.Update(func(c *store.Config) { c.LocalPause = p }); err != nil {
			a.log.Warn("pause not saved", "err", err.Error())
		}
	}
	if a.cfg.Models != nil {
		a.cfg.Models.SetPaused(p)
	}
	if p {
		a.relay.CancelAll()
		a.Unload()
		return
	}
	a.sendStatus(false)
	if !local && a.cfg.ResumedByHub != nil {
		a.cfg.ResumedByHub()
	}
}

// Paused reports the pause switch.
func (a *Agent) Paused() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.paused
}

// ModelsChanged is the model manager's OnChange: a job or a model changed.
func (a *Agent) ModelsChanged(withModels bool) { a.sendStatus(withModels) }

func (a *Agent) sendStatus(withModels bool) {
	if a.cfg.Connector != nil {
		a.connectorStatus()
		return
	}
	ms, jobs := a.localModels()
	a.mu.Lock()
	s := a.sess
	st := &protocol.Status{Engine: a.state, EngineError: a.engineErr, Jobs: jobs, SettingsInUse: a.settings, LocalPause: a.paused, Update: a.update}
	if withModels {
		st.Models = ms
	}
	if a.state == protocol.EngineLoaded || a.state == protocol.EngineLoading {
		st.ModelID, st.EngineID = a.loadedID, a.engineID
	}
	a.mu.Unlock()
	if s != nil {
		_ = s.Send(st)
	}
	a.updateAwake()
	a.cfg.OnChange()
}

// Snapshot is the input of the tray's status line.
func (a *Agent) Snapshot(paired bool) status.Input {
	_, jobs := a.localModels()
	a.linkMu.Lock()
	phase := a.phase
	a.linkMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	in := status.Input{Paired: paired, Link: phase, Mode: a.mode, Paused: a.paused, Engine: a.state,
		ModelID: a.loadedID, Inflight: len(a.relay.Inflight()), DriverTooOld: a.driverTooOld}
	if c := a.cfg.Connector; c != nil {
		in.Server, in.ServerAnswers, in.HubTooOld = c.Addr(), a.server.Reachable, a.hubTooOld
		in.Engine, in.ModelID = a.connectorEngine()
	}
	for _, j := range jobs {
		if j.Kind == "download" && j.State == "running" && j.Pct != nil {
			in.Downloading, in.DownloadPct = true, *j.Pct
		}
	}
	return in
}

// Connect starts (or restarts) the link with a hub URL and machine key. It returns at once.
func (a *Agent) Connect(hub, key string) {
	a.Disconnect()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	a.linkMu.Lock()
	a.linkCancel, a.linkDone, a.linkHub, a.linkKey, a.phase = cancel, done, hub, key, link.PhaseConnecting
	a.linkMu.Unlock()
	lc := link.Config{URL: hub, Key: key, Handler: a, Log: a.log, OnPhase: func(p link.Phase) {
		a.linkMu.Lock()
		if a.linkDone == done {
			a.phase = p
		}
		a.linkMu.Unlock()
		if p == link.PhaseConnecting {
			a.mu.Lock()
			a.attempts++
			a.mu.Unlock()
		}
		a.cfg.OnChange()
	}}
	if a.cfg.TuneLink != nil {
		a.cfg.TuneLink(&lc)
	}
	c := link.New(lc)
	go func() {
		defer close(done)
		if err := c.Run(ctx); errors.Is(err, link.ErrRevoked) {
			a.log.Error("this PC was removed from the hub; pair again to use it")
		}
	}()
	a.cfg.OnChange()
}

// Disconnect stops the link and waits for it to end.
func (a *Agent) Disconnect() {
	a.linkMu.Lock()
	cancel, done := a.linkCancel, a.linkDone
	a.linkCancel, a.linkDone = nil, nil
	a.linkMu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// Suspend is called when Windows is about to sleep (ruling B12): abort the answers in flight, say
// status{sleeping}, and close the link with 1001. The engine is kept; Resume checks it before it is
// reported as loaded again. Suspend returns within about a second, inside the time Windows grants.
func (a *Agent) Suspend() {
	a.mu.Lock()
	if a.sleeping {
		a.mu.Unlock()
		return
	}
	a.sleeping = true
	s := a.sess
	st := &protocol.Status{Engine: a.state, EngineError: a.engineErr, SettingsInUse: a.settings, LocalPause: a.paused}
	if a.state == protocol.EngineLoaded || a.state == protocol.EngineLoading {
		st.ModelID, st.EngineID = a.loadedID, a.engineID
	}
	if a.cfg.Connector != nil {
		st, _ = a.connectorStatusFrame()
	}
	a.mu.Unlock()
	a.log.Info("suspending")
	a.relay.CancelAll()
	if s != nil {
		t := true
		_, st.Jobs = a.localModels()
		st.Sleeping = &t
		_ = s.Send(st)
		s.Close(1001, "sleep")
		select { // give the close frame a moment to leave before the link is torn down
		case <-s.Context().Done():
		case <-time.After(700 * time.Millisecond):
		}
	}
	a.Disconnect()
	a.updateAwake()
	a.cfg.OnChange()
}

// Resume is called when Windows wakes: reconnect at once, without backoff, with the real state in
// hello. An engine kept across the sleep shows as loading until /health and a one-token completion
// have passed; if either fails the engine is stopped and reported unloaded with the reason.
func (a *Agent) Resume() {
	a.mu.Lock()
	if !a.sleeping {
		a.mu.Unlock()
		return
	}
	a.sleeping = false
	now := time.Now() // the clocks jumped: both idle rules start again
	a.lastOnline, a.lastActivity = now, now
	e := a.engine
	verify := e != nil && a.state == protocol.EngineLoaded
	if verify {
		a.state = protocol.EngineLoading
	}
	a.mu.Unlock()
	a.log.Info("resumed from sleep", "engine_kept", verify)
	if verify {
		go a.verifyAfterWake(e)
	}
	if a.cfg.Connector != nil {
		a.cfg.Connector.Kick() // the poll replaces the wake check: the server is looked at again at once
	}
	a.linkMu.Lock()
	hub, key := a.linkHub, a.linkKey
	a.linkMu.Unlock()
	if hub != "" && key != "" {
		a.Connect(hub, key)
	}
}

func (a *Agent) verifyAfterWake(e Engine) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	base, key, alias := e.Target()
	t0 := time.Now()
	err := a.cfg.WakeCheck(ctx, base, key, alias)
	a.mu.Lock()
	if a.engine != e || a.state != protocol.EngineLoading { // replaced or unloaded meanwhile
		a.mu.Unlock()
		return
	}
	if err == nil {
		a.state = protocol.EngineLoaded
		a.mu.Unlock()
		a.log.Info("engine passed the check after sleep", "ms", time.Since(t0).Milliseconds())
		a.sendStatus(false)
		return
	}
	a.engine, a.state, a.settings, a.loadedID, a.engineErr = nil, protocol.EngineUnloaded, nil, "", "sleep_check_failed"
	a.mu.Unlock()
	a.log.Error("engine failed the check after sleep; stopping it", "err", err.Error())
	a.stopEngine(e)
	a.sendStatus(false)
}

// Shutdown stops the link and the engine.
func (a *Agent) Shutdown() {
	a.tickOnce.Do(func() { close(a.stopTick) })
	if a.stopServer != nil {
		a.stopServer()
	}
	a.Disconnect()
	a.Unload()
	if a.cfg.KeepAwake != nil {
		a.cfg.KeepAwake(false)
	}
}
