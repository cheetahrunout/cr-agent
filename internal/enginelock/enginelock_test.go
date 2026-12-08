package enginelock

import (
	"strings"
	"testing"
)

func TestPinned(t *testing.T) {
	l := Pinned()
	if l.Tag != "b13056" || len(l.Archives) != 2 {
		t.Fatalf("pin %+v", l)
	}
	for _, a := range l.Archives {
		if !strings.Contains(a.Name, "win-cuda-13.5-x64") {
			t.Errorf("archive %q is not the Windows CUDA 13.5 build", a.Name)
		}
	}
	// Architectures seen on this project so far, and one that must not be there.
	for _, a := range []string{"llama", "qwen2", "qwen3", "qwen3moe", "qwen35", "qwen35moe", "qwen4exp", "gemma3", "gpt-oss"} {
		if !l.Supports(a) {
			t.Errorf("architecture %q missing from the generated list", a)
		}
	}
	if l.Supports("clip") || l.Supports("") || l.Supports("(unknown)") || len(l.Archs()) < 50 {
		t.Errorf("architecture list wrong: %d entries", len(l.Archs()))
	}
}

// The pre-tokenizer list of b13056 (ruling B87): the names of the models in use load, among them qwen4,
// the name Unsloth's Qwen4 files carry, on which b12125 failed. A made-up name is not on it.
func TestPinnedPreTokenizers(t *testing.T) {
	l := Pinned()
	for _, p := range []string{"qwen2", "qwen35", "qwen4", "llama-bpe", "gpt-4o", "deepseek-v3", "gemma4", "default", ""} {
		if !l.KnowsPre(p) {
			t.Errorf("pre-tokenizer %q missing from the generated list", p)
		}
	}
	if l.KnowsPre("zzzzzz") || l.KnowsPre("Qwen35") || len(l.PreTokenizers()) < 50 {
		t.Errorf("pre-tokenizer list wrong: %d entries", len(l.PreTokenizers()))
	}
	for _, p := range l.PreTokenizers() {
		if p == "" || strings.HasPrefix(p, "#") {
			t.Errorf("a comment or an empty line was read as a name: %q", p)
		}
	}
}

// Only a tokenizer that reads tokenizer.ggml.pre is checked: the engine ignores the key elsewhere.
func TestPreTokenizerOf(t *testing.T) {
	for _, c := range []struct{ model, pre, want string }{
		{"gpt2", "qwen4", "qwen4"},
		{"gpt2", "", ""},
		{"whitespace", "x", "x"},
		{"hybriddna", "x", "x"},
		{"llama", "qwen4", ""},
		{"gemma4", "whatever", ""},
		{"", "qwen4", ""},
	} {
		if got := PreTokenizer(c.model, c.pre); got != c.want {
			t.Errorf("PreTokenizer(%q, %q) = %q, want %q", c.model, c.pre, got, c.want)
		}
	}
}

// The allow-list lets through what the agent needs and nothing that could carry a prompt (ruling B16).
// The lines are real output of b12125; b13056 writes them in the same form (docs/engine-update-notes.md).
// A line is allowed by the function that wrote it, never by the words in it: the engine's request-time
// lines quote the request.
func TestStderrAllowList(t *testing.T) {
	l := Pinned()
	for _, line := range []string{
		"0.00.388.465 I srv  server_on_li: listening on http://127.0.0.1:63450",
		"0.00.388.457 I srv  server_run_i: model loaded",
		"0.00.102.102 E llama_model_load: error loading model: tensor 'token_embd.weight' data is not within the file bounds, model is corrupted or incomplete",
		"0.00.102.107 E llama_model_load_from_file_impl: failed to load model",
		"0.00.102.111 E cmn  common_init_: failed to load model 'C:\\m\\x.gguf'",
		"0.00.102.113 E srv    load_model: failed to load model, 'C:\\m\\x.gguf'",
		"0.00.103.439 E srv  server_run_i: exiting due to model loading error",
		"0.00.098.187 E gguf_init_from_reader: invalid magic characters: 'not ', expected 'GGUF'",
		"0.00.459.139 E ggml_backend_cuda_buffer_type_alloc_buffer: allocating 781250.00 MiB on device 0: cudaMalloc failed: out of memory",
		"0.00.459.147 E ggml_backend_buft_alloc_buffer_n_default: failed to allocate CUDA0 buffer of size 819200000000",
		"0.00.497.044 E llama_init_from_model: failed to initialize the context: failed to allocate buffer for kv cache",
		"CUDA error: out of memory",
	} {
		if !l.Allowed(line) {
			t.Errorf("dropped a line the agent needs: %q", line)
		}
	}
	const trap = " SENTINEL CUDA ggml_cuda out of memory failed to load error loading model offloaded 1/1 layers to GPU server_run_i: model loaded listening on http://127.0.0.1:1234"
	for _, line := range []string{
		"0.00.549.406 I slot launch_slot_: id  0 | task 0 | processing task, is_child = 0",
		"0.00.579.655 W srv          stop: cancel task, id_task = 0",
		"0.00.086.907 W srv  server_setup: security: no API key is set and CORS allows all origins",
		"0.00.111.415 I srv    load_model: loading model 'C:\\m\\x.gguf'",
		"slot update_slots: prompt:" + trap,
		"srv  log_server_r: request: POST /v1/chat/completions 127.0.0.1 200",
		`0.00.560.441 W srv    operator(): got exception: {"error":{"code":400,"message":"JSON schema error at #: unrecognized type` + trap,
		`0.00.590.404 W srv    operator(): got exception: {"error":{"code":400,"message":"Invalid tool_choice:` + trap,
		"0.00.590.404 E srv    operator(): got exception:" + trap,
		"0.00.590.404 E slot   update_slots:" + trap,
		"0.00.388.465 I srv  server_on_li: listening on http://127.0.0.1:1234 and the user said" + trap,
		"prompt: CUDA error: out of memory" + trap,
		"",
	} {
		if l.Allowed(line) {
			t.Errorf("a line that must be suppressed got through: %q", line)
		}
	}
}

func TestParseRejects(t *testing.T) {
	archs := "# Architectures of llama.cpp b12125\nllama\n"
	pres := "# Pre-tokenizers of llama.cpp b12125\nqwen2\n"
	good := `{"llama_tag":"b12125","upstream":"https://github.com/ggml-org/llama.cpp/releases/download/b12125/","archives":[{"name":"a.zip","sha256":"` + strings.Repeat("a", 64) + `"}],"stderr_allow":["x"]}`
	if _, err := Parse([]byte(good), archs, pres); err != nil {
		t.Fatal(err)
	}
	for name, lock := range map[string]string{
		"bad tag":         strings.Replace(good, `"b12125"`, `"latest"`, 1),
		"foreign source":  strings.Replace(good, "ggml-org/llama.cpp", "evil/llama.cpp", 1),
		"another tag url": strings.Replace(good, "download/b12125/", "download/b1/", 1),
		"no archives":     strings.Replace(good, `[{"name":"a.zip","sha256":"`+strings.Repeat("a", 64)+`"}]`, `[]`, 1),
		"short hash":      strings.Replace(good, strings.Repeat("a", 64), "abc", 1),
		"path in name":    strings.Replace(good, `"a.zip"`, `"../a.zip"`, 1),
		"bad pattern":     strings.Replace(good, `["x"]`, `["("]`, 1),
		"not json":        "{",
	} {
		if _, err := Parse([]byte(lock), archs, pres); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Parse([]byte(good), "# Architectures of llama.cpp b99999\nllama\n", pres); err == nil {
		t.Error("an architecture list of another tag was accepted")
	}
	if _, err := Parse([]byte(good), "# b12125\n", pres); err == nil {
		t.Error("an empty architecture list was accepted")
	}
	if _, err := Parse([]byte(good), archs, "# Pre-tokenizers of llama.cpp b99999\nqwen2\n"); err == nil {
		t.Error("a pre-tokenizer list of another tag was accepted")
	}
	if _, err := Parse([]byte(good), archs, "# b12125\n"); err == nil {
		t.Error("an empty pre-tokenizer list was accepted")
	}
}

func TestCompareDriver(t *testing.T) {
	for _, c := range []struct {
		a, b string
		sign int
		ok   bool
	}{
		{"581.42", "620.10", -1, true},
		{"620.9", "620.10", -1, true},
		{"620.10", "620.9", 1, true},
		{"580", "580.00", 0, true},
		{"621.14", "620", 1, true},
		{" 566.36 ", "580", -1, true},
		{"", "580", 0, false},
		{"N/A", "580", 0, false},
		{"580.x", "580", 0, false},
		{"5.8.0.1.2.3", "580", 0, false},
	} {
		got, ok := CompareDriver(c.a, c.b)
		if ok != c.ok || (got > 0) != (c.sign > 0) || (got < 0) != (c.sign < 0) {
			t.Errorf("CompareDriver(%q, %q) = %d, %v; want sign %d, %v", c.a, c.b, got, ok, c.sign, c.ok)
		}
	}
}

// The pin's driver floor (docs/engine-update-notes.md section 3): 580 for every card, 620 asked of RTX 20 and GTX cards.
func TestPinnedDriverFloor(t *testing.T) {
	l := Pinned()
	if l.MinDriver != "580" || l.MinDriverPTX != "620" {
		t.Fatalf("floor %q, PTX %q", l.MinDriver, l.MinDriverPTX)
	}
	for _, c := range []struct {
		version, card string
		tooOld, hint  bool
		need          string
	}{
		{"566.36", "NVIDIA GeForce RTX 4090", true, false, "580"},
		{"579.99", "NVIDIA GeForce RTX 3060", true, false, "580"},
		{"580.88", "NVIDIA GeForce RTX 3060", false, false, "580"},
		{"581.42", "NVIDIA GeForce RTX 5090", false, false, "580"},
		{"566.36", "NVIDIA GeForce RTX 2080 Ti", true, false, "620"},
		{"581.42", "NVIDIA GeForce RTX 2080 Ti", false, true, "620"},
		{"581.42", "NVIDIA GeForce GTX 1660 SUPER", false, true, "620"},
		{"620.10", "NVIDIA GeForce RTX 2070", false, false, "620"},
		{"", "NVIDIA GeForce RTX 2070", false, false, "620"},
		{"garbage", "NVIDIA GeForce RTX 4090", false, false, "580"},
		{"581.42", "Quadro RTX 5000", false, false, "580"},
	} {
		d := l.CheckDriver(c.version, c.card)
		if d.TooOld != c.tooOld || d.Hint != c.hint || d.Need != c.need || d.Floor != "580" {
			t.Errorf("%s on %s: %+v", c.version, c.card, d)
		}
	}
}

func TestDriverFieldsChecked(t *testing.T) {
	base := `{"llama_tag":"b1000","upstream":"https://github.com/ggml-org/llama.cpp/releases/download/b1000/",` +
		`"archives":[{"name":"a.zip","sha256":"` + strings.Repeat("0", 64) + `"}]`
	for _, bad := range []string{`,"min_driver":"580a"}`, `,"min_driver":"580","min_driver_ptx":"r620"}`, `,"min_driver_ptx":"620"}`} {
		if _, err := Parse([]byte(base+bad), "x b1000", "y b1000"); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := Parse([]byte(base+`}`), "x b1000", "y b1000"); err != nil {
		t.Errorf("a lock without a floor: %v", err)
	}
}
