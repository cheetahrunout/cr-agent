package agent

// The engines of protocol 1.2 (draft): llama.cpp always, and Strata beside it where the host turned it on (rulings B85 and
// B89). A load names its engine in settings.engine; what the agent reports of each is hello.engines.

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/enginelock"
	"github.com/cheetahrunout/cr-agent/internal/fit"
	"github.com/cheetahrunout/cr-agent/internal/link"
	"github.com/cheetahrunout/cr-agent/internal/models"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
	"github.com/cheetahrunout/cr-agent/internal/supervisor"
)

// StrataConfig is the Strata engine on this PC. Only the host turns it on, in the tray; no frame from the hub reaches any of it.
type StrataConfig struct {
	// Installed says whether the host turned Strata on and its files are in place: "" when they are, else why not (shown as
	// not_installed). Dir is then the install folder.
	Installed func() (dir string, why string)
	// Bridge is crbridge.exe, shipped with the agent.
	Bridge string
	// Check verifies the installed files against strata.lock before they run, once per process; nil: no check (a debug run).
	Check func() error
}

// Engine is a running engine that can say which processes are its own (the Strata engine is its server's child).
type enginePIDs interface{ PIDs() []uint32 }

// llamaKV and the bounds of hello's llama entry: what CheckSettings takes.
var llamaKV = []string{"f16", "q8_0"}

// engines is hello.engines: llama.cpp always, Strata when this build has it (Windows) and the agent was given it.
func (a *Agent) engines() []protocol.EngineInfo {
	out := []protocol.EngineInfo{{ID: protocol.EngineLlama, Version: a.cfg.LlamaTag, State: protocol.EngineReady, KVTypes: llamaKV,
		Drafting: true, CtxMax: protocol.MaxCtx, MaxParallel: supervisor.MaxParallel}}
	if a.cfg.Strata == nil || runtime.GOOS != "windows" {
		return out
	}
	lock := stratalock.Pinned()
	state, _ := a.strataState()
	e := protocol.EngineInfo{ID: protocol.EngineStrata, Version: lock.Strata, State: state, KVTypes: []string{}, Packs: []protocol.PackInfo{}}
	seen := map[string]bool{}
	for _, p := range lock.Packs {
		pi := protocol.PackInfo{Pack: p.Pack, Repo: p.Repo, Commit: p.Commit, CtxMax: p.CtxMax, MaxParallel: p.MaxParallel, Drafting: p.Drafting, Label: p.Label}
		for _, f := range p.Files {
			pi.Files = append(pi.Files, protocol.LocalFile{Path: f.Path, Size: f.Size, SHA256: f.SHA256})
		}
		e.Packs = append(e.Packs, pi)
		e.Drafting = e.Drafting || p.Drafting
		e.CtxMax, e.MaxParallel = max(e.CtxMax, p.CtxMax), max(e.MaxParallel, p.MaxParallel)
		for _, k := range p.KVTypes {
			if !seen[k] {
				seen[k] = true
				e.KVTypes = append(e.KVTypes, k)
			}
		}
	}
	return append(out, e)
}

// strataState is Strata's state and, when it is not ready, why (for the log and the tray, never with a path): the host's
// switch and the install, then the driver below the lock's floor, then the host's opt-in to low integrity, which Strata
// never runs at.
func (a *Agent) strataState() (state, why string) {
	if a.cfg.Strata == nil {
		return protocol.EngineNotInstalled, "Strata is not part of this agent"
	}
	if _, why := a.cfg.Strata.Installed(); why != "" {
		return protocol.EngineNotInstalled, why
	}
	a.mu.Lock()
	d, low := a.driver, a.lowIntegrityOK
	a.mu.Unlock()
	floor := stratalock.Pinned().MinDriver
	if d != nil {
		if c, ok := enginelock.CompareDriver(d.Version, floor); ok && c < 0 {
			return protocol.EngineUnavailable, "the NVIDIA driver " + d.Version + " is below the " + floor + " Strata needs"
		}
	}
	if low {
		return protocol.EngineUnavailable, "the host chose low integrity for the engine, and Strata runs only in the AppContainer"
	}
	return protocol.EngineReady, ""
}

// StrataState is Strata's state for the tray and About.
func (a *Agent) StrataState() (state, why string) { return a.strataState() }

// LoadedEngine is the engine of the model that is loaded or loading, "" when none.
func (a *Agent) LoadedEngine() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state != protocol.EngineLoaded && a.state != protocol.EngineLoading {
		return ""
	}
	return a.engineID
}

// strataUnavailable answers a load for an engine that is not ready here, with the reason in the log.
func (a *Agent) strataUnavailable(s *link.Session, id, why string) {
	a.log.Warn("load refused: the Strata engine is not ready on this PC", "id", id, "why", why)
	a.cmdErr(s, id, protocol.ErrEngineUnavailable, "engine", "the Strata engine is not ready on this PC: "+why)
}

// cmdLoadStrata is a load with settings.engine "strata": the engine's state, the pack and the settings against the lock's
// bounds, the agent's own fit for Strata, then the start through the same load path as llama.cpp.
func (a *Agent) cmdLoadStrata(s *link.Session, id string, args *protocol.LoadArgs) {
	if !a.beginLoad() {
		a.cmdErr(s, id, protocol.ErrBusy, "", "a load is already running")
		return
	}
	defer a.endLoad()
	state, why := a.strataState()
	if state != protocol.EngineReady {
		a.strataUnavailable(s, id, why)
		return
	}
	if a.cfg.Models == nil {
		a.cmdErr(s, id, protocol.ErrNotFound, "model_id", "model not on this PC")
		return
	}
	kind, packName, ok := a.cfg.Models.KindOf(args.ModelID)
	if !ok {
		a.cmdErr(s, id, protocol.ErrNotFound, "model_id", "model not on this PC")
		return
	}
	pack, _ := stratalock.Pinned().Pack(packName)
	if kind != protocol.KindStrata || pack == nil {
		a.cmdErr(s, id, protocol.ErrBadSetting, "engine", "this model is not a Strata pack: it loads on llama")
		return
	}
	// Bounds before the minutes of a first load's hash.
	if fe := supervisor.CheckStrataSettings(args.Settings, pack); fe != nil {
		a.log.Warn("load refused", "id", id, "field", fe.Field)
		a.cmdErr(s, id, protocol.ErrBadSetting, fe.Field, fe.Msg)
		return
	}
	_ = s.Send(&protocol.CmdAck{ID: id})
	sm, lerr := a.cfg.Models.ResolveStrata(args.ModelID, a.hashProgress(s, id))
	if lerr != nil {
		a.modelErr(s, id, lerr)
		return
	}
	if supervisor.StrataDrafts(args.Settings) && sm.MTP == "" {
		a.cmdErr(s, id, protocol.ErrBadSetting, "draft", "the pack's MTP file is not on this PC")
		return
	}
	if a.checkStrataFit(s, id, sm, args.Settings) {
		return
	}
	dir, _ := a.cfg.Strata.Installed()
	launch := &supervisor.StrataLaunch{Dir: dir, Bridge: a.cfg.Strata.Bridge, Pack: sm.Pack, Model: sm.Model, PLE: sm.PLE, MTP: sm.MTP,
		Tokenizer: sm.Tokenizer, RAMReserveMiB: fit.StrataRAMReserve(a.cfg.RAMTotal), VRAMReserveMB: supervisor.StrataVRAMReserveMB}
	res, err := a.loadEngine(s.Context(), args.ModelID, "", args.Settings, launch)
	if err != nil {
		if errors.Is(err, errBusy) {
			a.cmdErr(s, id, protocol.ErrBusy, "", "a load is already running, or the PC is paused or asleep")
			return
		}
		if errors.Is(err, supervisor.ErrEngineOutOfMemory) {
			a.outOfMemory(s, id, 0)
			return
		}
		msg := "the Strata engine did not start"
		if errors.Is(err, errFolderRefused) {
			msg = EngineFolderRefused + ": the model folder on this PC cannot be used; only the host can choose another, on the PC"
		}
		a.cmdErr(s, id, protocol.ErrEngineFailed, "", msg)
		return
	}
	_ = s.Send(&protocol.CmdDone{ID: id, Result: res})
}

// checkStrataFit is the agent's own pre-load check for Strata (fit.Strata): the card must hold everything but the experts,
// and the RAM budget the PLE table, the experts that do not fit on the card and the host side. Experts read from the drive
// are refused as insufficient_ram (B85). It reports whether the load was refused.
func (a *Agent) checkStrataFit(s *link.Session, id string, sm *models.StrataModel, st protocol.Settings) bool {
	people, drafts := supervisor.Slots(st), supervisor.StrataDrafts(st)
	free := int64(-1)
	if a.cfg.GPUFree != nil {
		a.mu.Lock()
		loaded := a.engine != nil
		a.mu.Unlock()
		if loaded { // this load replaces it: measure without it
			a.Unload()
		}
		if f, err := a.cfg.GPUFree(s.Context()); err == nil {
			free = f
		} else {
			a.log.Warn("free VRAM unknown; the Strata check judges the RAM only", "err", err.Error())
		}
	}
	reserve := int64(supervisor.StrataVRAMReserveMB) * 1000 * 1000
	plan := fit.Strata(sm.Pack, st.Ctx, people, drafts, max(free, 0), reserve)
	if free < 0 { // unknown card: judge the RAM as if all of it were on the card
		plan = fit.Strata(sm.Pack, st.Ctx, people, drafts, 1<<50, reserve)
	}
	vramOK, ramOK, ramNeed, ramBudget := fit.StrataCheck(plan, a.cfg.RAMTotal)
	a.log.Info("pre-load check, Strata", "card_mb", plan.Card>>20, "fixed_mb", plan.Fixed>>20, "budget_mb", plan.Budget>>20,
		"spill_mb", plan.Spill>>20, "ram_mb", ramNeed, "ram_budget_mb", ramBudget, "people", people, "draft", drafts)
	if free >= 0 && !vramOK {
		need, freeMB := (plan.Fixed+reserve)>>20, free>>20
		_ = s.Send(&protocol.CmdErr{ID: id, Code: protocol.ErrInsufficientVRAM, NeedMB: &need, FreeMB: &freeMB,
			Message: "not enough free GPU memory for this pack with these settings, even with experts in RAM"})
		return true
	}
	if !ramOK {
		_ = s.Send(&protocol.CmdErr{ID: id, Code: protocol.ErrInsufficientRAM, NeedMB: &ramNeed, FreeMB: &ramBudget,
			Message: "not enough RAM for the PLE table and the experts that do not fit on the GPU: experts would be read from the drive"})
		return true
	}
	return false
}

// settingsInUse is what a load runs with, said truthfully: Strata makes no drafts with more than one person, so its MTP
// pack is not loaded then and draft says "off".
func settingsInUse(st protocol.Settings) protocol.Settings {
	if st.EngineID() == protocol.EngineStrata && st.Drafting() && !supervisor.StrataDrafts(st) {
		st.Draft = protocol.DraftOff
	}
	return st
}

// engineVersion is the version a load's result names.
func (a *Agent) engineVersion(engine string) string {
	if engine == protocol.EngineStrata {
		return stratalock.Pinned().Strata
	}
	return a.cfg.LlamaTag
}

// gpuInUse asks whether the engine holds a CUDA context: any process of its job, since Strata's engine is its server's child.
func (a *Agent) gpuInUse(ctx context.Context, eng Engine) (bool, error) {
	if p, ok := eng.(enginePIDs); ok {
		var firstErr error
		for _, pid := range p.PIDs() {
			on, err := a.cfg.GPUInUse(ctx, pid)
			if on {
				return true, nil
			}
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
		return false, firstErr
	}
	return a.cfg.GPUInUse(ctx, eng.PID())
}

// strataCheck verifies the installed Strata files before they run.
func (a *Agent) strataCheck() error {
	if a.cfg.Strata == nil || a.cfg.Strata.Check == nil {
		return nil
	}
	t0 := time.Now()
	err := a.cfg.Strata.Check()
	if err == nil {
		a.log.Info("Strata's installed files match strata.lock", "ms", time.Since(t0).Milliseconds())
	}
	return err
}
