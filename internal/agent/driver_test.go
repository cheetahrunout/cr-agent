package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/status"
	"github.com/cheetahrunout/cr-agent/internal/supervisor"
)

// fakeHardware reports one NVIDIA card with a driver version, as nvidia-smi would.
func fakeHardware(driver, card string) func(context.Context) protocol.Hardware {
	return func(context.Context) protocol.Hardware {
		return protocol.Hardware{Driver: driver, OS: "Windows 11",
			Pools: []protocol.Pool{{ID: "gpu0", Kind: "dedicated", Name: card, TotalMB: 24576, Backend: "cuda"}, {ID: "host", Kind: "host"}}}
	}
}

// driverAgent is an agent whose engine starts but holds no CUDA context, on a PC with this driver and card; found is what
// the agent's own probe in the AppContainer says.
func driverAgent(driver, card string, found *bool, runs *[]supervisor.Level) *Agent {
	return New(Config{Version: "0.2.9", Hardware: fakeHardware(driver, card),
		GPUInUse:  func(context.Context, uint32) (bool, error) { return false, nil },
		ProbeCUDA: func() (bool, error) { return *found, nil },
		Start: func(ctx context.Context, c supervisor.Config) (Engine, error) {
			*runs = append(*runs, c.Level)
			return &bareEngine{done: make(chan struct{})}, nil
		}})
}

func engineErr(a *Agent) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.engineErr
}

// No CUDA device on a driver below the pin's floor (580): the engine error says driver_too_old, the tray is told the driver
// to install and is NOT offered low integrity, which cannot help. The sandbox and the rest stay as they are.
func TestDriverTooOldIsSaidAndNoLowIntegrityOffered(t *testing.T) {
	found := false
	var runs []supervisor.Level
	a := driverAgent("566.36", "NVIDIA GeForce RTX 4090", &found, &runs)
	defer a.Shutdown()
	_, err := a.Load(context.Background(), "m", "x.gguf", sandboxSettings(1))
	if !errors.Is(err, errDriverTooOld) || !errors.Is(err, errNoCUDAUnderLowIL) {
		t.Fatalf("err %v", err)
	}
	if code := engineErr(a); code != EngineDriverTooOld {
		t.Fatalf("engine_error %q", code)
	}
	if a.SandboxBlocked() {
		t.Fatal("low integrity was offered for a driver that is too old")
	}
	if old, need := a.DriverTooOld(); !old || need != "580" {
		t.Fatalf("DriverTooOld %v %q", old, need)
	}
	if in := a.Snapshot(true); !in.DriverTooOld || in.Engine != protocol.EngineError {
		t.Fatalf("snapshot %+v", in)
	}
	if len(runs) != 1 || runs[0] != supervisor.LevelAppContainer || a.Level() != supervisor.LevelAppContainer {
		t.Fatalf("runs %v, level %v: the sandbox changed", runs, a.Level())
	}
	if d := a.Driver(); d.Version != "566.36" || d.Floor != "580" || !d.TooOld {
		t.Fatalf("About's driver %+v", d)
	}
	// The host updates the driver; the next load works and the word goes.
	a.cfg.Hardware = fakeHardware("581.42", "NVIDIA GeForce RTX 4090")
	a.cfg.GPUInUse = func(context.Context, uint32) (bool, error) { return true, nil }
	if _, err := a.Load(context.Background(), "m", "x.gguf", sandboxSettings(1)); err != nil {
		t.Fatal(err)
	}
	if old, _ := a.DriverTooOld(); old || a.Snapshot(true).DriverTooOld {
		t.Fatal("still too old after a load that worked")
	}
}

// At low integrity (the host's own choice) there is no probe: an engine without a CUDA context is the evidence.
func TestDriverTooOldAtLowIntegrity(t *testing.T) {
	found := true
	var runs []supervisor.Level
	a := driverAgent("552.22", "NVIDIA GeForce RTX 3060", &found, &runs)
	defer a.Shutdown()
	a.AllowLowIntegrity(true)
	if _, err := a.Load(context.Background(), "m", "x.gguf", sandboxSettings(1)); !errors.Is(err, errDriverTooOld) {
		t.Fatalf("err %v", err)
	}
	if engineErr(a) != EngineDriverTooOld || len(runs) != 1 || runs[0] != supervisor.LevelLowIntegrity {
		t.Fatalf("code %q runs %v", engineErr(a), runs)
	}
}

// A driver at or above the floor, or one that is not known, or a probe that sees the card: nothing changes, and the offer
// is raised as before when the probe sees no device.
func TestDriverNotTheCause(t *testing.T) {
	for _, c := range []struct {
		name, driver string
		found        bool
		offer        bool
	}{
		{"new enough", "581.42", false, true},
		{"not known", "", false, true},
		{"not a version", "N/A", false, true},
		{"the probe sees the card", "566.36", true, false},
	} {
		found := c.found
		var runs []supervisor.Level
		a := driverAgent(c.driver, "NVIDIA GeForce RTX 4090", &found, &runs)
		_, err := a.Load(context.Background(), "m", "x.gguf", sandboxSettings(1))
		if errors.Is(err, errDriverTooOld) || engineErr(a) != EngineNoCUDALowIL || a.SandboxBlocked() != c.offer {
			t.Errorf("%s: err %v, code %q, offer %v", c.name, err, engineErr(a), a.SandboxBlocked())
		}
		if old, _ := a.DriverTooOld(); old {
			t.Errorf("%s: said too old", c.name)
		}
		a.Shutdown()
	}
	// A crash says nothing about a device: not the driver either, even an old one.
	a := New(Config{Version: "0.2.9", Hardware: fakeHardware("500.01", "NVIDIA GeForce RTX 4090"),
		ProbeCUDA: func() (bool, error) { return true, nil },
		Start: func(ctx context.Context, c supervisor.Config) (Engine, error) {
			return nil, supervisor.ErrEngineExited
		}})
	defer a.Shutdown()
	if _, err := a.Load(context.Background(), "m", "x.gguf", sandboxSettings(0)); errors.Is(err, errDriverTooOld) || engineErr(a) != EngineFailed {
		t.Fatalf("crash: %v %q", err, engineErr(a))
	}
}

// An RTX 20 or GTX card on a driver between 580 and 620: a failed load brings the softer hint, and the low-integrity offer
// stays (the cause is not certain). Below 580 such a card is told 620, what it needs.
func TestDriverHintForPTXCards(t *testing.T) {
	found := false
	var runs []supervisor.Level
	a := driverAgent("581.42", "NVIDIA GeForce RTX 2080 Ti", &found, &runs)
	defer a.Shutdown()
	a.Hello() // the hardware report the agent keeps
	if hint, _ := a.DriverHint(); hint {
		t.Fatal("a hint before any load failed")
	}
	if _, err := a.Load(context.Background(), "m", "x.gguf", sandboxSettings(1)); errors.Is(err, errDriverTooOld) {
		t.Fatalf("err %v", err)
	}
	if hint, need := a.DriverHint(); !hint || need != "620" || !a.SandboxBlocked() {
		t.Fatalf("hint %v %q, offer %v", hint, need, a.SandboxBlocked())
	}
	b := driverAgent("566.36", "NVIDIA GeForce GTX 1660 SUPER", &found, &runs)
	defer b.Shutdown()
	b.Load(context.Background(), "m", "x.gguf", sandboxSettings(1))
	if old, need := b.DriverTooOld(); !old || need != "620" || b.SandboxBlocked() {
		t.Fatalf("GTX below the floor: %v %q, offer %v", old, need, b.SandboxBlocked())
	}
}

// What the hub hears: cmd.err engine_failed whose message starts with the code, and status engine_error driver_too_old.
func TestDriverTooOldReachesTheHub(t *testing.T) {
	w := newWorldWith(t, func(c *Config) {
		c.Hardware = fakeHardware("566.36", "NVIDIA GeForce RTX 4090")
		c.GPUInUse = func(context.Context, uint32) (bool, error) { return false, nil }
		c.ProbeCUDA = func() (bool, error) { return false, nil }
	})
	h, _ := w.connect()
	w.a.cfg.LocalModelID, w.a.cfg.LocalModelPath = "smollm2-360m-q8_0", "local.gguf"
	h.send(loadOK)
	var engineError any
	e := h.until("the refusal", 5*time.Second, func(m map[string]any) bool {
		if m["t"] == "status" && m["engine_error"] != nil {
			engineError = m["engine_error"]
		}
		return m["t"] == "cmd.err"
	})
	msg, _ := e["message"].(string)
	if e["code"] != "engine_failed" || !strings.HasPrefix(msg, EngineDriverTooOld+":") || !strings.Contains(msg, "580 or newer") {
		t.Fatalf("cmd.err %v", e)
	}
	if engineError == nil {
		e = h.until("the status", 5*time.Second, func(m map[string]any) bool { return m["t"] == "status" && m["engine_error"] != nil })
		engineError = e["engine_error"]
	}
	if engineError != EngineDriverTooOld {
		t.Fatalf("status engine_error %v", engineError)
	}
	if text, _ := status.Line(w.a.Snapshot(true)); !strings.Contains(text, "NVIDIA driver too old") {
		t.Fatalf("status line %q", text)
	}
}
