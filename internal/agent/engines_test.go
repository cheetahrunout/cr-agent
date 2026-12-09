package agent

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// hello lists the engines (protocol 1.2 draft): llama always, Strata as its state on this PC; a load's result names the
// engine and its version, and the status the engine of the loaded model.
func TestEnginesInHelloAndLoad(t *testing.T) {
	a, _, hubs, _ := setup(t)
	why := "the host has not turned Strata on"
	a.cfg.Strata = &StrataConfig{Installed: func() (string, string) { return "", why }}
	h := <-hubs
	hello := h.next("hello", 2*time.Second)
	if !strings.Contains(fmt.Sprint(hello["capabilities"]), "engines") {
		t.Fatalf("capabilities %v", hello["capabilities"])
	}
	h.send(`{"v":1,"t":"welcome","proto":"1.1","mode":"normal","ping_interval_s":25,"limits":{}}`)
	got := a.Hello().Engines
	if got[0].ID != "llama" || got[0].State != "ready" || !got[0].Drafting || fmt.Sprint(got[0].KVTypes) != "[f16 q8_0]" || got[0].CtxMax != 1048576 {
		t.Fatalf("llama entry %+v", got[0])
	}
	if runtime.GOOS == "windows" {
		if len(got) != 2 || got[1].ID != "strata" || got[1].State != "not_installed" || got[1].Version != "0.2.29" || len(got[1].Packs) != 1 || got[1].Packs[0].Label != "Compact" {
			t.Fatalf("strata entry %+v", got)
		}
		// A Strata load while it is not ready: engine_unavailable, before anything else.
		h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T8","op":"load","args":{"model_id":"smollm2-360m-q8_0","settings":{"ctx":32768,"gpu_layers":"all","threads":4,"kv_type":"int8","flash_attn":"on","parallel":1,"engine":"strata","draft":"on"}}}`)
		if e := h.next("cmd.err", 2*time.Second); e["code"] != protocol.ErrEngineUnavailable {
			t.Fatalf("not ready: %v", e)
		}
		// The host's opt-in to low integrity: Strata runs only in the AppContainer.
		a.cfg.Strata.Installed = func() (string, string) { return `C:\x`, "" }
		a.AllowLowIntegrity(true)
		if s, w := a.StrataState(); s != protocol.EngineUnavailable || !strings.Contains(w, "AppContainer") {
			t.Fatalf("low integrity: %s %s", s, w)
		}
		a.AllowLowIntegrity(false)
	}
	h.send(loadOK)
	d := h.until("load done", 5*time.Second, func(m map[string]any) bool { return m["t"] == "cmd.done" })
	r := d["result"].(map[string]any)
	if r["engine"] != "llama" || r["engine_version"] != "test" {
		t.Fatalf("result %v", r)
	}
	if e := a.LoadedEngine(); e != "llama" {
		t.Fatalf("loaded engine %q", e)
	}
}

// settings_in_use says what runs: Strata drafts with one person only.
func TestSettingsInUseIsTruthful(t *testing.T) {
	two := 2
	s := protocol.Settings{Engine: "strata", Draft: "on", Parallel: &two}
	if settingsInUse(s).Draft != "off" {
		t.Fatal("two people on Strata draft")
	}
	s.Parallel = nil
	if settingsInUse(s).Draft != "on" {
		t.Fatal("one person on Strata does not draft")
	}
	l := protocol.Settings{Draft: "on", Parallel: &two}
	if settingsInUse(l).Draft != "on" {
		t.Fatal("llama.cpp drafts with several people (measured)")
	}
}

// A Strata engine that loses one of its programs is stopped whole, so nothing holds the GPU.
func TestStrataEngineExitStopsTheRest(t *testing.T) {
	a := New(Config{Version: "0.0.1", LlamaTag: "test", LogicalCores: 4})
	defer a.Shutdown()
	e := &strataFake{done: make(chan struct{}), stopped: make(chan struct{})}
	a.mu.Lock()
	a.engine, a.state = e, protocol.EngineLoaded
	a.mu.Unlock()
	go a.watch(e)
	close(e.done)
	select {
	case <-e.stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("not stopped")
	}
}

type strataFake struct{ done, stopped chan struct{} }

func (f *strataFake) Target() (string, string, string) { return "", "", "" }
func (f *strataFake) PID() uint32                      { return 1 }
func (f *strataFake) Done() <-chan struct{}            { return f.done }
func (f *strataFake) Stop()                            { close(f.stopped) }
func (f *strataFake) ID() string                       { return protocol.EngineStrata }
