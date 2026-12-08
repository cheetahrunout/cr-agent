package fit

import (
	"os"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/gguf"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

func settings(layers protocol.GPULayers, ctx int, kv string) protocol.Settings {
	return protocol.Settings{Ctx: ctx, GPULayers: layers, Threads: 4, KVType: kv, FlashAttn: "on"}
}

// A model shaped like Qwen3-8B: §12.2 says 144 KiB of KV per token, so 4.5 GiB at 32k and f16.
func TestKVMatchesThePlansExample(t *testing.T) {
	h := &gguf.Header{BlockCount: 36, HeadCount: 32, HeadCountKV: 8, KeyLength: 128, EmbeddingLength: 4096, NVocab: 151936}
	e := For(h, map[string]int64{}, settings(protocol.AllLayers(), 32768, "f16"))
	if perToken := e.KV / 32768; perToken != 144<<10 {
		t.Fatalf("KV per token = %d B, want 144 KiB", perToken)
	}
	if got := float64(e.KV) / (1 << 30); got < 4.49 || got > 4.51 {
		t.Fatalf("KV at 32k = %.2f GiB", got)
	}
	q8 := For(h, map[string]int64{}, settings(protocol.AllLayers(), 32768, "q8_0"))
	if ratio := float64(q8.KV) / float64(e.KV); ratio < 0.53 || ratio > 0.54 {
		t.Fatalf("q8_0 / f16 = %.3f, want 1.0625/2", ratio)
	}
	if e.Compute != 256<<20+512*151936*4 {
		t.Fatalf("compute buffer %d", e.Compute)
	}
}

func TestWhichLayersGoToTheGPU(t *testing.T) {
	h := &gguf.Header{BlockCount: 4, HeadCount: 4, HeadCountKV: 2, EmbeddingLength: 64, NVocab: 100}
	sizes := map[string]int64{"token_embd.weight": 1000, "output.weight": 500, "output_norm.weight": 5}
	for i := 0; i < 4; i++ {
		b := "blk." + string(rune('0'+i))
		sizes[b+".attn_q.weight"] = 100
		sizes[b+".ffn_up_exps.weight"] = 300
	}
	cases := []struct {
		layers  protocol.GPULayers
		moe     int
		blocks  int
		weights int64
	}{
		{protocol.Layers(0), 0, 0, 0},                   // nothing on the GPU: no check at all
		{protocol.Layers(1), 0, 0, 505},                 // the output layer comes first
		{protocol.Layers(3), 0, 2, 505 + 2*400},         // then the last two blocks
		{protocol.Layers(5), 0, 4, 505 + 4*400},         // n_layer + 1 = everything
		{protocol.Layers(99), 0, 4, 505 + 4*400},        // more than there is
		{protocol.AllLayers(), 0, 4, 505 + 4*400},       //
		{protocol.AllLayers(), 3, 4, 505 + 4*100 + 300}, // experts of the first three blocks stay in RAM
	}
	for _, c := range cases {
		s := settings(c.layers, 4096, "f16")
		if c.moe > 0 {
			s.NCPUMoE = &c.moe
		}
		e := For(h, sizes, s)
		if e.GPUBlocks != c.blocks || e.Weights != c.weights {
			t.Errorf("layers %+v moe %d: %d blocks, %d weight bytes; want %d, %d", c.layers, c.moe, e.GPUBlocks, e.Weights, c.blocks, c.weights)
		}
		if c.blocks == 0 && !c.layers.All && c.layers.N == 0 && e.Total() != 0 {
			t.Errorf("gpu_layers 0 needs %d bytes of VRAM", e.Total())
		}
	}
	// Tied embeddings (no output.weight): the token embedding is needed on the GPU as the output matrix.
	delete(sizes, "output.weight")
	if e := For(h, sizes, settings(protocol.Layers(1), 4096, "f16")); e.Weights != 1005 {
		t.Errorf("tied output: %d", e.Weights)
	}
}

// What stays in RAM is the rest of the weights, and the KV cache of the blocks on the CPU.
func TestWhatStaysInRAM(t *testing.T) {
	h := &gguf.Header{BlockCount: 4, HeadCount: 4, HeadCountKV: 2, EmbeddingLength: 64, NVocab: 100}
	sizes := map[string]int64{"token_embd.weight": 1000, "output.weight": 500, "output_norm.weight": 5, "rope_freqs.weight": 7}
	for i := 0; i < 4; i++ {
		b := "blk." + string(rune('0'+i))
		sizes[b+".attn_q.weight"] = 100
		sizes[b+".ffn_up_exps.weight"] = 300
	}
	var total int64
	for _, n := range sizes {
		total += n
	}
	// KV per block at 1024 tokens, f16: 2 heads × (16 + 16) × 2 bytes × 1024.
	const kvBlock = 2 * 32 * 2 * 1024
	cases := []struct {
		layers protocol.GPULayers
		moe    int
		ram    int64
	}{
		{protocol.Layers(0), 0, total + 4*kvBlock},                  // all on the CPU, the output too
		{protocol.Layers(1), 0, 1000 + 7 + 4*400 + 4*kvBlock},       // only the output on the GPU
		{protocol.Layers(3), 0, 1000 + 7 + 2*400 + 2*kvBlock},       // the first two blocks stay
		{protocol.AllLayers(), 0, 1000 + 7},                         // token_embd and the odd tensor only
		{protocol.Layers(99), 0, 1000 + 7},                          //
		{protocol.AllLayers(), 3, 1000 + 7 + 3*300},                 // the experts n_cpu_moe keeps back
		{protocol.Layers(3), 3, 1000 + 7 + 2*400 + 300 + 2*kvBlock}, // blocks 0-1 whole, block 2's experts
	}
	for _, c := range cases {
		s := settings(c.layers, 1024, "f16")
		if c.moe > 0 {
			s.NCPUMoE = &c.moe
		}
		ram, uncertain := RAMFor(h, sizes, s)
		if ram != c.ram || uncertain {
			t.Errorf("layers %+v moe %d: %d bytes in RAM (uncertain %v), want %d", c.layers, c.moe, ram, uncertain, c.ram)
		}
		// Every weight is in one place or the other (the output tensor is not tied here).
		gpu := For(h, sizes, s)
		kv, _ := kvCache(h, s, 0)
		if gpu.Weights+ram-(kv-gpu.KV) != total {
			t.Errorf("layers %+v moe %d: %d on the GPU and %d in RAM, of %d", c.layers, c.moe, gpu.Weights, ram-(kv-gpu.KV), total)
		}
	}
	// No block count: everything counts, and the estimate is a guess.
	if ram, uncertain := RAMFor(&gguf.Header{}, sizes, settings(protocol.AllLayers(), 1024, "f16")); ram != total || !uncertain {
		t.Errorf("no layout: %d uncertain %v", ram, uncertain)
	}
}

// Qwen3.8-Flash-Next's n-gram table stays on disk: llama.cpp reads it lazily, row by row, when it is
// over 4 GiB, and only for the architecture that asks for it.
func TestTableOnDiskNeedsNoRAM(t *testing.T) {
	base := map[string]int64{"token_embd.weight": 1000, "output.weight": 50, "blk.0.ffn_up_exps.weight": 300}
	with := func(table int64) map[string]int64 {
		s := map[string]int64{"per_layer_token_embd.weight": table}
		for k, v := range base {
			s[k] = v
		}
		return s
	}
	cpu := settings(protocol.Layers(0), 1024, "f16")
	for _, c := range []struct {
		arch  string
		table int64
		ram   int64
	}{
		{"qwen4exp", 28_800_000_000, 1350},                 // the IQ4_NL table: on disk
		{"qwen4exp", 4<<30 + 1, 1350},                      // just over the engine's threshold
		{"qwen4exp", 4 << 30, 1350 + 4<<30},                // at it: loaded like any tensor
		{"gemma3n", 28_800_000_000, 1350 + 28_800_000_000}, // a table the engine does not read lazily
	} {
		h := &gguf.Header{Arch: c.arch, BlockCount: 1, HeadCount: 4, HeadCountKV: 2, EmbeddingLength: 64}
		ram, _ := RAMFor(h, with(c.table), cpu)
		kv, _ := kvCache(h, cpu, 0)
		if ram-kv != c.ram {
			t.Errorf("%s with a %d-byte table: %d bytes of weights in RAM, want %d", c.arch, c.table, ram-kv, c.ram)
		}
		// Never on the GPU either: it is an input table.
		if e := For(h, with(c.table), settings(protocol.AllLayers(), 1024, "f16")); e.Weights != 350 {
			t.Errorf("%s: %d bytes of weights on the GPU, want 350", c.arch, e.Weights)
		}
	}
	// No block count: the guess still leaves the table out.
	if ram, _ := RAMFor(&gguf.Header{Arch: "qwen4exp"}, with(28_800_000_000), cpu); ram != 1350 {
		t.Errorf("no layout: %d", ram)
	}
}

// The hub's budget: RAM − max(6 GiB, 25 %).
func TestRAMBudget(t *testing.T) {
	for _, c := range []struct{ total, budget int64 }{
		{16 << 30, 10 << 30}, {24 << 30, 18 << 30}, {32 << 30, 24 << 30}, {128 << 30, 96 << 30}, {4 << 30, 0},
	} {
		if got := RAMBudget(c.total); got != c.budget {
			t.Errorf("RAM %d GiB: budget %d GiB, want %d", c.total>>30, got>>30, c.budget>>30)
		}
	}
	if need, budget, ok := CheckRAM(97<<30, 128<<30); ok || need != 97<<10 || budget != 96<<10 {
		t.Errorf("97 GiB of 96: %d %d %v", need, budget, ok)
	}
	if _, _, ok := CheckRAM(96<<30, 128<<30); !ok {
		t.Error("exactly the budget refused")
	}
}

func TestCheck(t *testing.T) {
	e := Estimate{Weights: 10 << 30, KV: 1 << 30, Compute: 512 << 20}
	if need, free, ok := Check(e, 12<<30); !ok || need != (11<<30+1<<30)>>20 || free != 12<<10 {
		t.Fatalf("fits exactly: need %d free %d ok %v", need, free, ok)
	}
	if need, free, ok := Check(e, 12<<30-1); ok || need <= free-1 {
		t.Fatalf("one byte short: need %d free %d ok %v", need, free, ok)
	}
	if _, _, ok := Check(Estimate{}, 0); !ok {
		t.Fatal("a CPU-only load was refused for VRAM")
	}
}

// Calibration against loads measured on the RTX 5090 with llama.cpp b12125 (docs/m0-findings.md); b13056
// gives the same memory to within 15 MiB (docs/fit-measurements.md).
func TestAgainstMeasuredLoads(t *testing.T) {
	for _, c := range []struct {
		path       string
		layers     protocol.GPULayers
		ctx        int
		measuredMB int64 // rise of GPU memory in use during the load (includes the CUDA context)
	}{
		{`C:\Users\Admin\Documents\hfdownloader\models\Qwen3.6Q6_K.gguf`, protocol.Layers(20), 8192, 14392},
		{`C:\Users\Admin\Documents\hfdownloader\models\Qwen3.8-27B-UD-Q5_K_XL.gguf`, protocol.AllLayers(), 32768, 20993},
		{`C:\Users\Admin\Documents\hfdownloader\models\Qwen3.8-27B-UD-Q5_K_XL.gguf`, protocol.AllLayers(), 8192, 19428},
		{`C:\Users\Admin\Documents\hfdownloader\models\Qwen3.6Q4_K_XL.gguf`, protocol.AllLayers(), 32768, 19015},
		{`C:\Users\Admin\Documents\hfdownloader\models\Qwen3.6Q6_K.gguf`, protocol.Layers(30), 16384, 21183},
	} {
		f, err := os.Open(c.path)
		if err != nil {
			t.Skip("the measured model is not on this PC")
		}
		st, _ := f.Stat()
		h, err := gguf.Parse(f, gguf.MaxHeaderBytes, time.Now().Add(2*time.Second))
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		sizes, ok := h.TensorBytes(uint64(st.Size()))
		if !ok {
			t.Fatal("tensor sizes not complete")
		}
		e := For(h, sizes, settings(c.layers, c.ctx, "f16"))
		gotMB := (e.Total() + Reserve) >> 20
		ratio := float64(gotMB) / float64(c.measuredMB)
		t.Logf("%s: %d blocks on GPU; weights %d MB + KV %d MB + compute %d MB + reserve 512 MB = %d MB; measured %d MB (ratio %.2f)",
			h.Name, e.GPUBlocks, e.Weights>>20, e.KV>>20, e.Compute>>20, gotMB, c.measuredMB, ratio)
		if ratio < 0.85 || ratio > 1.15 { // §12.2: the constants are good to ±15 %
			t.Errorf("estimate is off by more than 15 %%")
		}
	}
}

// A hybrid model holds a KV cache only on the layers that have attention heads (qwen35: 1 in 4).
func TestPerBlockHeadCounts(t *testing.T) {
	per := make([]int64, 8)
	per[3], per[7] = 4, 4
	h := &gguf.Header{Arch: "some-hybrid", BlockCount: 8, HeadCount: 24, HeadCountKV: 4, HeadCountKVByBlock: per, KeyLength: 256, ValueLength: 256, EmbeddingLength: 5120, NVocab: 100}
	e := For(h, map[string]int64{}, settings(protocol.AllLayers(), 1024, "f16"))
	if want := int64(2 * 4 * 512 * 2 * 1024); e.KV != want || e.Uncertain {
		t.Fatalf("KV %d, want %d, uncertain %v", e.KV, want, e.Uncertain)
	}
	// Only the blocks on the GPU count: the last two of 8 hold one with heads.
	if e := For(h, map[string]int64{}, settings(protocol.Layers(3), 1024, "f16")); e.KV != int64(4*512*2*1024) {
		t.Fatalf("partial KV %d", e.KV)
	}
}

// key_length and value_length are used for any architecture, known to the agent or not.
func TestKeyAndValueLengths(t *testing.T) {
	h := &gguf.Header{Arch: "some-new-arch", BlockCount: 2, HeadCount: 8, HeadCountKV: 2, KeyLength: 100, ValueLength: 50, EmbeddingLength: 4096}
	e := For(h, map[string]int64{}, settings(protocol.AllLayers(), 1000, "f16"))
	if want := int64(2 * 2 * 150 * 2 * 1000); e.KV != want || e.Uncertain {
		t.Fatalf("KV %d, want %d, uncertain %v", e.KV, want, e.Uncertain)
	}
}

// The 20 % fallback is only for a header that lacks what it takes, and says so.
func TestUnknownLayoutIsMarked(t *testing.T) {
	h := &gguf.Header{Arch: "some-new-arch", BlockCount: 2, EmbeddingLength: 1000}
	e := For(h, map[string]int64{}, settings(protocol.AllLayers(), 1000, "f16"))
	if !e.Uncertain || e.KV != int64(2*2*1000*2*1000*1.2) {
		t.Fatalf("%+v", e)
	}
}

// Recurrent and embedding models hold no cache that grows with the context, and that is known, not a guess.
func TestArchitecturesWithNoKVCache(t *testing.T) {
	for _, arch := range []string{"rwkv7", "mamba2", "bert"} {
		e := For(&gguf.Header{Arch: arch, BlockCount: 4, EmbeddingLength: 1000}, map[string]int64{}, settings(protocol.AllLayers(), 32768, "f16"))
		if e.KV != 0 || e.Uncertain {
			t.Errorf("%s: %+v", arch, e)
		}
	}
}

// Sliding-window layers hold n_swa + n_ubatch cells; the others the whole context. gemma3: 5 of 6 windowed.
func TestSlidingWindowLayers(t *testing.T) {
	h := &gguf.Header{Arch: "gemma3", BlockCount: 6, HeadCount: 4, HeadCountKV: 4, KeyLength: 256, ValueLength: 256, EmbeddingLength: 1024, SlidingWindow: 512}
	e := For(h, map[string]int64{}, settings(protocol.AllLayers(), 32768, "f16"))
	block := func(tokens int64) int64 { return 4 * 512 * 2 * tokens }
	if want := 5*block(1024) + block(32768); e.KV != want {
		t.Fatalf("KV %d, want %d", e.KV, want)
	}
	// A window with no known pattern counts every layer full: a little over, never far under.
	h.Arch = "no-such-arch"
	if e := For(h, map[string]int64{}, settings(protocol.AllLayers(), 32768, "f16")); e.KV != 6*block(32768) {
		t.Fatalf("unknown pattern: %d", e.KV)
	}
	// The file's own pattern wins.
	h.SWAPattern = []int64{1, 1, 0, 0, 0, 0}
	if e := For(h, map[string]int64{}, settings(protocol.AllLayers(), 32768, "f16")); e.KV != 2*block(1024)+4*block(32768) {
		t.Fatalf("file pattern: %d", e.KV)
	}
}

// qwen35 states head_count_kv once, but only every 4th block has a cache, by llama.cpp's default interval.
func TestHybridModelsHoldACacheOnlyOnAttentionBlocks(t *testing.T) {
	h := &gguf.Header{Arch: "qwen35", BlockCount: 8, HeadCount: 24, HeadCountKV: 4, KeyLength: 256, ValueLength: 256, EmbeddingLength: 5120}
	block := int64(4 * 512 * 2 * 1024)
	if e := For(h, map[string]int64{}, settings(protocol.AllLayers(), 1024, "f16")); e.KV != 2*block || e.Uncertain {
		t.Fatalf("default interval: %+v", e)
	}
	// The file's interval and list win; another architecture has none unless the file says so.
	h.FullAttentionInterval = 2
	if e := For(h, map[string]int64{}, settings(protocol.AllLayers(), 1024, "f16")); e.KV != 4*block {
		t.Fatalf("file's interval: %+v", e)
	}
	h.RecurrentLayers = []int64{1, 1, 1, 1, 1, 1, 1, 0}
	if e := For(h, map[string]int64{}, settings(protocol.AllLayers(), 1024, "f16")); e.KV != block {
		t.Fatalf("file's list: %+v", e)
	}
	h = &gguf.Header{Arch: "qwen3", BlockCount: 8, HeadCount: 24, HeadCountKV: 4, KeyLength: 256, ValueLength: 256, EmbeddingLength: 5120}
	if e := For(h, map[string]int64{}, settings(protocol.AllLayers(), 1024, "f16")); e.KV != 8*block {
		t.Fatalf("not hybrid: %+v", e)
	}
}
