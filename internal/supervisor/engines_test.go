package supervisor

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

func one() *int { n := 1; return &n }

// Drafting ahead on llama.cpp is one flag, and nothing of it when off or absent: the args of every load without it are the
// ones they always were.
func TestDraftArgs(t *testing.T) {
	s := protocol.Settings{Ctx: 32768, GPULayers: protocol.AllLayers(), Threads: 8, KVType: "f16", FlashAttn: "on", Parallel: one()}
	plain := BuildArgs(Launch{ModelPath: "m.gguf", Alias: "m", Port: 1, APIKey: "k", Settings: s})
	s.Draft = "off"
	if got := BuildArgs(Launch{ModelPath: "m.gguf", Alias: "m", Port: 1, APIKey: "k", Settings: s}); !slices.Equal(got, plain) {
		t.Fatalf("draft off changed the args: %v", got)
	}
	s.Draft = "on"
	got := BuildArgs(Launch{ModelPath: "m.gguf", Alias: "m", Port: 1, APIKey: "k", Settings: s})
	if !slices.Equal(got[:len(plain)], plain) || !slices.Equal(got[len(plain):], []string{"--spec-type", "draft-mtp"}) {
		t.Fatalf("draft on: %v", got)
	}
}

func TestLlamaBoundsForTheNewSettings(t *testing.T) {
	s := protocol.Settings{Ctx: 8192, GPULayers: protocol.AllLayers(), Threads: 4, KVType: "int8", FlashAttn: "on"}
	if fe := CheckSettings(s, Limits{}); fe == nil || fe.Field != "kv_type" {
		t.Fatalf("int8 on llama.cpp: %v", fe)
	}
	s.KVType, s.Draft = "q8_0", "on"
	if fe := CheckSettings(s, Limits{}); fe != nil {
		t.Fatalf("before the header is read, drafting is not judged: %v", fe)
	}
	if fe := CheckSettings(s, Limits{Model: true, NextN: 0}); fe == nil || fe.Field != "draft" {
		t.Fatalf("a model without draft layers: %v", fe)
	}
	if fe := CheckSettings(s, Limits{Model: true, NextN: 1}); fe != nil {
		t.Fatalf("a model with one: %v", fe)
	}
}

func TestStrataBounds(t *testing.T) {
	p := &stratalock.Pinned().Packs[0]
	ok := protocol.Settings{Ctx: 32768, GPULayers: protocol.AllLayers(), Threads: 16, KVType: "int8", FlashAttn: "on", Parallel: one(), Engine: "strata", Draft: "on"}
	if fe := CheckStrataSettings(ok, p); fe != nil {
		t.Fatalf("the hub's shape: %v", fe)
	}
	four, moe := 4, 3
	for field, mod := range map[string]func(s *protocol.Settings){
		"kv_type":       func(s *protocol.Settings) { s.KVType = "f16" },
		"ctx":           func(s *protocol.Settings) { s.Ctx, s.Parallel = 8192, &four },
		"gpu_layers":    func(s *protocol.Settings) { s.GPULayers = protocol.Layers(20) },
		"n_cpu_moe":     func(s *protocol.Settings) { s.NCPUMoE = &moe },
		"chat_template": func(s *protocol.Settings) { s.ChatTemplate = "chatml" },
	} {
		s := ok
		mod(&s)
		if fe := CheckStrataSettings(s, p); fe == nil || fe.Field != field {
			t.Errorf("%s: %v", field, fe)
		}
	}
	two := 2
	shared := ok
	shared.Parallel = &two
	if StrataDrafts(shared) || !StrataDrafts(ok) || StrataPerSlotCtx(shared) != 16384 {
		t.Fatal("drafting is one person's, and the context is divided among the people")
	}
}

// The run config is typed values only: the paths the agent resolved, the per-slot context, the cache, the memory flags, the
// key, MTP only for one person, and every Strata extra off.
func TestStrataRunConfig(t *testing.T) {
	p := &stratalock.Pinned().Packs[0]
	l := &StrataLaunch{Dir: `C:\x\strata\0.2.29`, Pack: p, Model: `C:\m\Compact.strata`, PLE: `C:\m\PLE.gguf`, MTP: `C:\m\MTP.strata`,
		RAMReserveMiB: 15000, VRAMReserveMB: 1536}
	two := 2
	for _, c := range []struct {
		people int
		draft  string
		mtp    bool
		ctx    string
	}{{1, "on", true, "32768"}, {1, "off", false, "32768"}, {2, "on", false, "16384"}} {
		s := protocol.Settings{Ctx: 32768, GPULayers: protocol.AllLayers(), Threads: 8, KVType: "int8", FlashAttn: "on", Engine: "strata", Draft: c.draft, Parallel: one()}
		if c.people == 2 {
			s.Parallel = &two
		}
		b, err := StrataRunConfig(l, s, strataPaths{Tokenizer: `C:\ac\tok`, Log: `C:\ac\st\engine.log`}, 50000, "key", 0)
		if err != nil {
			t.Fatal(err)
		}
		var cfg map[string]any
		json.Unmarshal(b, &cfg)
		args := strings.Join(func() []string {
			var out []string
			for _, a := range cfg["args"].([]any) {
				out = append(out, a.(string))
			}
			return out
		}(), " ")
		want := `--model C:\m\Compact.strata --ple-gguf C:\m\PLE.gguf --max-ctx ` + c.ctx + ` --kv int8 --vram-reserve 1536 --ram-reserve-mib 15000`
		if args != want {
			t.Errorf("args %q", args)
		}
		_, hasMTP := cfg["qwen4_mtp"]
		if hasMTP != c.mtp || cfg["host"] != "127.0.0.1" || cfg["api_key"] != "key" || cfg["drafting"] != "off" || cfg["open_browser"] != false ||
			!strings.HasSuffix(cfg["exe"].(string), `strata-q4-lite.exe`) {
			t.Errorf("%d people, draft %s: %s", c.people, c.draft, b)
		}
		for _, k := range []string{"mcp_servers", "before_load", "slot_save_path", "api_monitor", "vision", "replicas"} {
			if _, ok := cfg[k]; ok {
				t.Errorf("%s in the run config", k)
			}
		}
	}
	args := strings.Join(StrataServerArgs(`C:\x\server.py`, `C:\ac\run.json`, 50000, protocol.Settings{Parallel: &two}), " ")
	if args != `-I -B -u -X utf8 C:\x\server.py --engine strata --config C:\ac\run.json --host 127.0.0.1 --port 50000 --offline --parallel 2` {
		t.Fatalf("server args %q", args)
	}
	env := strings.Join(strataEnv(`C:\ac\st`, `C:\ac\cuda`, `C:\x\components`), "\n")
	for _, kv := range []string{"STRATA_NO_ACQUIRE=1", "STRATA_UPDATE_CHECK=0", "STRATA_OFFLINE=1", "HF_HUB_OFFLINE=1", "TEMP=" + filepath.Join(`C:\ac\st`, "temp"), "USERPROFILE=" + filepath.Join(`C:\ac\st`, "home")} {
		if !strings.Contains(env, kv) {
			t.Errorf("the environment lacks %s", kv)
		}
	}
}

// Strata's output reaches the log only by strata.lock's list, and never a line with a path: its error output quotes the
// model's and the container's paths. llama.cpp's drafting lines stay out of the log as well (engine.lock's list).
func TestOutputFilters(t *testing.T) {
	k := strataKind
	for _, l := range []string{
		"loading the model (the first start takes a minute or two) ...",
		"ready: http://127.0.0.1:55893/v1  (OpenAI: /v1/chat/completions, Anthropic: /v1/messages, context 8192 tokens, API key required)",
		"the engine process ended: exit code 1",
	} {
		if !k.allowed(l) {
			t.Errorf("dropped: %s", l)
		}
	}
	for _, l := range []string{
		`serve.server_parts.engines.EngineDied: the engine exited before it was ready (see C:\Users\Admin\AppData\Local\Packages\x\AC\Temp\st\engine.log)`,
		`  [strata] 2026-12-08 11:10:01 engine started: C:\x\strata-q4-lite.exe --serve --model C:\m\Compact.strata`,
		"[strata] done: 300 tokens in 4 s (71.6 tok/s) (length, cancel=False)",
		"[strata] 400 invalid request: request exceeds the context window: prompt (40039 tokens)",
		`  File "C:\x\serve\server.py", line 10616, in <module>`,
	} {
		if k.allowed(l) {
			t.Errorf("let through: %s", l)
		}
	}
	var llama *kind
	for _, l := range []string{
		`0.01.234.567 I srv  load_model: creating MTP draft context against the target model 'C:\models\Qwen3.8-27B.gguf'`,
		`creating MTP draft context against the target model 'C:\models\Qwen3.8-27B.gguf'`,
		"0.12.345.678 I slot print_timing: id  0 | task 3 | draft acceptance = 0.62105 (  166 accepted /   267 generated)",
		"draft acceptance = 0.62105 (  166 accepted /   267 generated)",
	} {
		if llama.allowed(l) {
			t.Errorf("llama.cpp's drafting line let through: %s", l)
		}
	}
}
