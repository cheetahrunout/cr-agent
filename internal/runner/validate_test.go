package runner_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
	. "github.com/cheetahrunout/cr-agent/internal/runner"
	"github.com/cheetahrunout/cr-agent/internal/supervisor"
)

func testPolicy(t *testing.T) (Policy, string) {
	t.Helper()
	p := Policy{EngineDir: t.TempDir(), ModelsDir: t.TempDir(), SocketDir: t.TempDir()}
	model := filepath.Join(p.ModelsDir, "owner", "repo", "0123456789ab", "m.gguf")
	if err := os.MkdirAll(filepath.Dir(model), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(model, []byte("GGUF"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p, model
}

// The runner must accept exactly what the agent's own BuildArgs makes for a socket engine, for every kind of setting.
func TestCheckAcceptsBuildArgs(t *testing.T) {
	p, model := testPolicy(t)
	four, moe := 4, 3
	sock := filepath.Join(p.SocketDir, "engine-0123456789abcdef0123456789abcdef.sock")
	for _, s := range []protocol.Settings{
		supervisor.DefaultSettings(8),
		{Ctx: 262144, GPULayers: protocol.Layers(12), Threads: 256, KVType: "q8_0", FlashAttn: "auto", Parallel: &four, NCPUMoE: &moe, ChatTemplate: "chatml"},
		{Ctx: protocol.MaxCtx, GPULayers: protocol.Layers(12), Threads: 8, KVType: "q8_0", FlashAttn: "on"}, // 1,048,576 (agent 0.2.10)
	} {
		args := supervisor.BuildArgs(supervisor.Launch{ModelPath: model, Alias: "local-file-my-model.q8_0", APIKey: strings.Repeat("ab", 32), Settings: s, Socket: sock})
		c, err := p.Check(StartRequest{Bin: "llama-server", Args: args, GPU: "1"})
		if err != nil {
			t.Fatalf("BuildArgs %v refused: %v", args, err)
		}
		if c.Socket != sock || c.CUDA != "1" || c.Exe != filepath.Join(p.EngineDir, "llama-server") {
			t.Fatalf("checked: %+v", c)
		}
	}
	for _, probe := range [][]string{{"--list-devices"}, {"--version"}} {
		if _, err := p.Check(StartRequest{Bin: "llama-server", Args: probe}); err != nil {
			t.Fatalf("probe %v: %v", probe, err)
		}
	}
}

func TestCheckRefuses(t *testing.T) {
	p, model := testPolicy(t)
	sock := filepath.Join(p.SocketDir, "engine-0123456789abcdef.sock")
	key := strings.Repeat("0f", 32)
	good := []string{"-m", model, "--alias", "m", "--host", sock, "--api-key", key}
	if _, err := p.Check(StartRequest{Bin: "llama-server", Args: good}); err != nil {
		t.Fatalf("minimal start refused: %v", err)
	}
	outside := filepath.Join(t.TempDir(), "x.gguf")
	os.WriteFile(outside, []byte("GGUF"), 0o644)
	notGGUF := filepath.Join(p.ModelsDir, "x.bin")
	os.WriteFile(notGGUF, []byte("x"), 0o644)
	existing := filepath.Join(p.SocketDir, "engine-00000000000000000000.sock")
	os.WriteFile(existing, nil, 0o600)
	with := func(flag, val string) []string {
		out := append([]string{}, good...)
		for i := range out {
			if out[i] == flag {
				out[i+1] = val
				return out
			}
		}
		return append(out, flag, val)
	}
	cases := map[string]StartRequest{
		"a binary not on the list":   {Bin: "sh", Args: []string{"-c", "id"}},
		"a path as binary":           {Bin: "/opt/cr/engine/b13056/llama-server", Args: []string{"--version"}},
		"another llama tool":         {Bin: "llama-cli", Args: []string{"--version"}},
		"an unknown flag":            {Bin: "llama-server", Args: append(append([]string{}, good...), "--rpc", "1.2.3.4:50052")},
		"a file argument":            {Bin: "llama-server", Args: append(append([]string{}, good...), "--lora", model)},
		"a template file":            {Bin: "llama-server", Args: append(append([]string{}, good...), "--chat-template-file", model)},
		"slot save path":             {Bin: "llama-server", Args: append(append([]string{}, good...), "--slot-save-path", p.SocketDir)},
		"verbose logging":            {Bin: "llama-server", Args: append(append([]string{}, good...), "-v")},
		"metrics":                    {Bin: "llama-server", Args: append(append([]string{}, good...), "--metrics")},
		"a flag twice":               {Bin: "llama-server", Args: append(append([]string{}, good...), "-m", model)},
		"no model":                   {Bin: "llama-server", Args: good[2:]},
		"no key":                     {Bin: "llama-server", Args: good[:6]},
		"a model outside the folder": {Bin: "llama-server", Args: with("-m", outside)},
		"a relative model":           {Bin: "llama-server", Args: with("-m", "m.gguf")},
		"a climbing model":           {Bin: "llama-server", Args: with("-m", p.ModelsDir+string(filepath.Separator)+".."+string(filepath.Separator)+"x.gguf")},
		"not a gguf":                 {Bin: "llama-server", Args: with("-m", notGGUF)},
		"a missing model":            {Bin: "llama-server", Args: with("-m", filepath.Join(p.ModelsDir, "none.gguf"))},
		"a TCP host":                 {Bin: "llama-server", Args: with("--host", "0.0.0.0")},
		"the runner's own socket":    {Bin: "llama-server", Args: with("--host", filepath.Join(p.SocketDir, RunnerSocketName))},
		"a socket elsewhere":         {Bin: "llama-server", Args: with("--host", filepath.Join(p.ModelsDir, "engine-0123456789abcdef.sock"))},
		"an existing socket":         {Bin: "llama-server", Args: with("--host", existing)},
		"a short key":                {Bin: "llama-server", Args: with("--api-key", "abc")},
		"an alias with a slash":      {Bin: "llama-server", Args: with("--alias", "a/b")},
		"ctx too large":              {Bin: "llama-server", Args: with("-c", "1048577")},
		"ctx with a sign":            {Bin: "llama-server", Args: with("-c", "+4096")},
		"five slots":                 {Bin: "llama-server", Args: with("-np", "5")},
		"another cache type":         {Bin: "llama-server", Args: with("-ctk", "q4_0")},
		"another origin":             {Bin: "llama-server", Args: with("--cors-origins", "*")},
		"a template not built in":    {Bin: "llama-server", Args: with("--chat-template", "{{evil}}")},
		"a value missing at the end": {Bin: "llama-server", Args: append(append([]string{}, good...), "-c")},
		"a positional argument":      {Bin: "llama-server", Args: append(append([]string{}, good...), "extra")},
		"a NUL":                      {Bin: "llama-server", Args: with("--alias", "m\x00")},
		"a bad gpu":                  {Bin: "llama-server", Args: good, GPU: "8"},
		"a gpu list":                 {Bin: "llama-server", Args: good, GPU: "0,1"},
		"a probe with more":          {Bin: "llama-server", Args: []string{"--list-devices", "-m", model}},
		"too many arguments":         {Bin: "llama-server", Args: make([]string, 65)},
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(p.ModelsDir, "link.gguf")
		if err := os.Symlink(outside, link); err == nil {
			cases["a link out of the folder"] = StartRequest{Bin: "llama-server", Args: with("-m", link)}
		}
	}
	for name, r := range cases {
		if _, err := p.Check(r); err == nil {
			t.Errorf("%s: accepted %v", name, r.Args)
		}
	}
}

func TestEnvIsFixed(t *testing.T) {
	env := Env("/opt/cr/engine/b13056", "2", func(k string) string {
		return map[string]string{"NVIDIA_VISIBLE_DEVICES": "all", "CR_PAIR_CODE": "secret", "HF_TOKEN": "hf_x"}[k]
	})
	joined := strings.Join(env, "\n")
	for _, want := range []string{"LD_LIBRARY_PATH=/opt/cr/engine/b13056", "NVIDIA_VISIBLE_DEVICES=all", "CUDA_VISIBLE_DEVICES=2"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %s in %v", want, env)
		}
	}
	for _, never := range []string{"CR_PAIR_CODE", "HF_TOKEN", "secret"} {
		if strings.Contains(joined, never) {
			t.Errorf("%s leaked into %v", never, env)
		}
	}
}
