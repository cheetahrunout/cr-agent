package agent

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/connector"
	"github.com/cheetahrunout/cr-agent/internal/link"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// Connector mode (ruling B88): what hello, status and the load and unload commands are when the agent relays to its host's own
// llama-server. Nothing here names the server's address or key to the hub.

// connectorEngine is the engine and model_id hello and status say: the server's own state, or, while a switch the hub asked
// for runs, that model loading. The caller holds a.mu.
func (a *Agent) connectorEngine() (string, string) {
	st, id := connector.Engine(a.server)
	if a.connLoading != "" && !(st == protocol.EngineLoaded && id == a.connLoading) {
		return protocol.EngineLoading, a.connLoading
	}
	return st, id
}

// connectorReport is a copy of the last report with a models list that is never null.
func (a *Agent) connectorReport() *protocol.ServerReport {
	r := a.server
	r.Models = append([]protocol.ServerModel{}, a.server.Models...)
	if r.Slots < 1 {
		r.Slots = 1
	}
	return &r
}

// said is what a frame says of the server and its engine, to send a status only when that changed. The caller holds a.mu.
func (a *Agent) said(engine, modelID string, r *protocol.ServerReport) string {
	b, _ := json.Marshal(struct {
		E, M string
		R    *protocol.ServerReport
		P    bool
	}{engine, modelID, r, a.paused})
	return string(b)
}

// connectorHello is a connector's hello: protocol 1.1, mode connector, config only, no models or settings of the hub's, the
// server's report, and of the hardware only the OS. The hardware scan is not run.
func (a *Agent) connectorHello() *protocol.Hello {
	osName := ""
	if a.cfg.Hardware != nil {
		osName = a.cfg.Hardware(context.Background()).OS
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	engine, modelID := a.connectorEngine()
	r := a.connectorReport()
	a.serverSaid = a.said(engine, modelID, r)
	h := &protocol.Hello{
		AgentVersion:         a.cfg.Version,
		Proto:                protocol.ProtoConnector,
		Platform:             runtime.GOOS + "-" + runtime.GOARCH,
		Backend:              "cuda",
		Capabilities:         []string{"config", protocol.CapChunkedBodies, protocol.CapThinking, protocol.CapProps},
		SupportedArchs:       []string{},
		LlamaTag:             r.Build,
		Hardware:             protocol.Hardware{Pools: []protocol.Pool{}, OS: osName},
		Engine:               engine,
		ModelID:              modelID,
		Models:               []protocol.LocalModel{},
		Jobs:                 []protocol.Job{},
		Inflight:             append([]string{}, a.relay.Inflight()...),
		LastDisconnectReason: a.lastDisc,
		LocalPause:           a.paused,
		Mode:                 protocol.ModeConnector,
		Runtime:              a.cfg.Runtime,
		Server:               r,
	}
	if a.cfg.LatestVerified != nil {
		h.LatestVerified = a.cfg.LatestVerified()
	}
	a.containerHello(h)
	return h
}

// connectorStatusFrame is a connector's status, and what it says (said). The caller holds a.mu.
func (a *Agent) connectorStatusFrame() (*protocol.Status, string) {
	engine, modelID := a.connectorEngine()
	r := a.connectorReport()
	return &protocol.Status{Engine: engine, ModelID: modelID, Jobs: []protocol.Job{}, LocalPause: a.paused, Update: a.update, Server: r},
		a.said(engine, modelID, r)
}

// connectorStatus sends a status. What it said counts as said only once it left: a change found while no socket is up, or
// before the welcome, goes in the next one (OnWelcome looks again).
func (a *Agent) connectorStatus() {
	a.mu.Lock()
	s := a.sess
	st, said := a.connectorStatusFrame()
	a.mu.Unlock()
	if s != nil && s.Send(st) == nil {
		a.mu.Lock()
		a.serverSaid = said
		a.mu.Unlock()
	}
	a.updateAwake()
	a.cfg.OnChange()
}

// connectorWelcomed sends a status when the server changed between the hello and the welcome.
func (a *Agent) connectorWelcomed() {
	a.mu.Lock()
	engine, modelID := a.connectorEngine()
	changed := a.said(engine, modelID, a.connectorReport()) != a.serverSaid
	a.mu.Unlock()
	if changed {
		a.connectorStatus()
	}
}

// onServer takes a look at the server and sends a status when it found a change.
func (a *Agent) onServer(r protocol.ServerReport) {
	a.mu.Lock()
	wasReachable := a.server.Reachable
	a.server = r
	engine, modelID := a.connectorEngine()
	changed := a.said(engine, modelID, a.connectorReport()) != a.serverSaid
	a.mu.Unlock()
	if wasReachable != r.Reachable {
		a.log.Info("the host's server", "answers", r.Reachable)
	}
	if changed {
		a.connectorStatus()
	}
}

// refreshServer looks at the server now and reports a change, before a command's answer, so the hub has the new state first.
func (a *Agent) refreshServer() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	a.onServer(a.cfg.Connector.Poll(ctx))
}

// connectorCmd answers load and unload. Only a router-mode server switches models; the settings a load carries are the
// protocol's bounds only and are not used: the server runs with its host's own flags.
func (a *Agent) connectorCmd(s *link.Session, c *protocol.Cmd, paused bool) {
	a.mu.Lock()
	tooOld, r := a.hubTooOld, a.server
	a.mu.Unlock()
	switch {
	case tooOld:
		a.cmdErr(s, c.ID, protocol.ErrUnsupported, "", "this PC runs its own server, which needs a newer hub")
		return
	case paused && c.Op == protocol.OpLoad:
		a.cmdErr(s, c.ID, protocol.ErrBusy, "", "the host paused this PC")
		return
	}
	if c.Op == protocol.OpUnload {
		a.connectorUnload(s, c.ID, r.Router)
		return
	}
	modelID := c.Args.(*protocol.LoadArgs).ModelID
	if !r.Router {
		// A single-model server serves the one model it was started with; only its host can change that.
		if st, id := connector.Engine(r); st == protocol.EngineLoaded && id == modelID {
			_ = s.Send(&protocol.CmdAck{ID: c.ID})
			_ = s.Send(&protocol.CmdDone{ID: c.ID})
			return
		}
		a.cmdErr(s, c.ID, protocol.ErrUnsupported, "", "this PC's own server runs one model; only its host can change it")
		return
	}
	if _, ok := a.cfg.Connector.Name(modelID); !ok {
		a.cmdErr(s, c.ID, protocol.ErrNotFound, "model_id", "the server does not list that model")
		return
	}
	if !a.beginLoad() {
		a.cmdErr(s, c.ID, protocol.ErrBusy, "", "a load is already running")
		return
	}
	defer a.endLoad()
	_ = s.Send(&protocol.CmdAck{ID: c.ID})
	a.mu.Lock()
	a.connLoading = modelID
	a.mu.Unlock()
	a.connectorStatus()
	// The switch is the agent's own job once asked (ruling B3): it goes on if the socket drops, within the load deadline.
	ctx, cancel := context.WithTimeout(context.Background(), a.cfg.LoadDeadline)
	t0 := time.Now()
	var last time.Time
	err := a.cfg.Connector.Load(ctx, modelID, func() {
		if time.Since(last) < hashProgressEvery {
			return
		}
		last = time.Now()
		_ = s.Send(&protocol.CmdProgress{ID: c.ID, State: "running"})
	})
	timedOut := errors.Is(err, context.DeadlineExceeded)
	cancel()
	a.mu.Lock()
	a.connLoading = ""
	a.mu.Unlock()
	a.refreshServer()
	ms := time.Since(t0).Milliseconds()
	switch {
	case err == nil:
		a.log.Info("the host's server switched model", "model_id", modelID, "ms", ms)
		_ = s.Send(&protocol.CmdDone{ID: c.ID, Result: map[string]any{"start_ms": ms}})
	case errors.Is(err, connector.ErrUnknownModel):
		a.cmdErr(s, c.ID, protocol.ErrNotFound, "model_id", "the server does not list that model")
	case errors.Is(err, connector.ErrNotRouter):
		a.cmdErr(s, c.ID, protocol.ErrUnsupported, "", "this PC's own server runs one model; only its host can change it")
	case timedOut:
		a.log.Warn("the host's server did not load the model in time", "model_id", modelID, "ms", ms)
		a.cmdErr(s, c.ID, protocol.ErrEngineFailed, "", "the server did not load the model in time")
	case errors.Is(err, connector.ErrUnreachable):
		a.cmdErr(s, c.ID, protocol.ErrEngineFailed, "", "the server did not answer")
	default:
		a.log.Warn("the host's server could not load the model", "model_id", modelID, "ms", ms)
		a.cmdErr(s, c.ID, protocol.ErrEngineFailed, "", "the server could not load the model")
	}
}

// connectorUnload is the hub's unload: on a router-mode server every model it has in is unloaded; a single-model server is
// left as it is and the command is done.
func (a *Agent) connectorUnload(s *link.Session, id string, router bool) {
	_ = s.Send(&protocol.CmdAck{ID: id})
	if !router {
		_ = s.Send(&protocol.CmdDone{ID: id})
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	err := a.cfg.Connector.Unload(ctx)
	cancel()
	a.refreshServer()
	if err != nil {
		a.cmdErr(s, id, protocol.ErrEngineFailed, "", "the server did not unload the model")
		return
	}
	_ = s.Send(&protocol.CmdDone{ID: id})
}

// ConnectorAddr is the address of the host's own server in connector mode, for the tray; "" in managed mode.
func (a *Agent) ConnectorAddr() string {
	if a.cfg.Connector == nil {
		return ""
	}
	return a.cfg.Connector.Addr()
}

// ServerAnswers reports whether the host's server answered the last look.
func (a *Agent) ServerAnswers() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.server.Reachable
}
