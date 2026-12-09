// Package fit estimates how much GPU memory a load will take, for the agent's pre-load check
// (ruling B6): estimate(gpu_layers, ctx) must be at most the free VRAM minus 0.5 GiB, otherwise the
// load is refused with cmd.err{insufficient_vram, need, free}. Nothing is adjusted automatically.
//
// The formula is §12.2's, from the model's own GGUF header: the weights of the layers that go to the
// GPU (by tensor sizes, not file size), the KV cache for those layers, and a compute buffer.
package fit

import (
	"strconv"
	"strings"

	"github.com/cheetahrunout/cr-agent/internal/gguf"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// Reserve is what must stay free beside the estimate (the CUDA context and driver overhead).
const Reserve = 512 << 20

// Estimate is the breakdown of a load's GPU memory, in bytes.
type Estimate struct {
	Weights int64
	KV      int64
	// Indexer is the lightning indexer's own key cache of a sparse-attention model (qwen4exp), beside KV (IndexerBytes).
	Indexer   int64
	Compute   int64
	GPUBlocks int  // repeating blocks placed on the GPU
	Output    bool // the output layer is on the GPU
	// Uncertain means the KV cache rests on the unknown-layout fallback: the header lacks what it takes.
	Uncertain bool
	// Draft is drafting ahead's own graphics memory (DraftBytes), 0 when the settings do not ask for it.
	Draft int64
}

// Total is the sum.
func (e Estimate) Total() int64 { return e.Weights + e.KV + e.Indexer + e.Compute + e.Draft }

// kvBytes is the size of one KV cache element.
func kvBytes(kvType string) float64 {
	if kvType == "q8_0" {
		return 1.0625
	}
	return 2 // f16
}

// blockOf returns the block index of a tensor named blk.<i>.<rest>.
func blockOf(name string) (int, bool) {
	rest, ok := strings.CutPrefix(name, "blk.")
	if !ok {
		return 0, false
	}
	num, _, ok := strings.Cut(rest, ".")
	if !ok {
		return 0, false
	}
	i, err := strconv.Atoi(num)
	return i, err == nil && i >= 0
}

// For computes the estimate. sizes are the tensor byte sizes by name (gguf.Header.TensorBytes).
//
// llama.cpp puts the output layer and the last gpu_layers-1 blocks on the GPU: block i is offloaded
// when i >= n_layer + 1 - gpu_layers. With n_cpu_moe, the expert weights of the first n_cpu_moe
// blocks stay in RAM.
func For(h *gguf.Header, sizes map[string]int64, s protocol.Settings) Estimate {
	var e Estimate
	nLayer := int(h.BlockCount)
	n := nLayer + 1
	if !s.GPULayers.All {
		n = min(s.GPULayers.N, nLayer+1)
	}
	if n <= 0 || nLayer <= 0 {
		return e
	}
	start := nLayer + 1 - n
	e.GPUBlocks, e.Output = nLayer-start, true
	cpuMoE := 0
	if s.NCPUMoE != nil {
		cpuMoE = *s.NCPUMoE
	}
	tied := true // no output.weight: the token embedding doubles as the output matrix
	for name, size := range sizes {
		if i, ok := blockOf(name); ok {
			if i >= start && !(i < cpuMoE && strings.Contains(name, "_exps")) {
				e.Weights += size
			}
			continue
		}
		if strings.HasPrefix(name, "output") { // output.weight, output_norm.*
			e.Weights += size
			if name == "output.weight" {
				tied = false
			}
		}
	}
	if tied {
		e.Weights += sizes["token_embd.weight"]
	}

	e.KV, e.Uncertain = kvCache(h, s, start)
	e.Indexer = IndexerBytes(h, s, start)
	e.Compute = ComputeBytes(h, s)
	if s.Drafting() {
		e.Draft = DraftBytes(h, s)
	}
	return e
}

// DraftBytes is the graphics memory drafting ahead adds on llama.cpp (--spec-type draft-mtp): a draft context of its own
// beside the model, counted as a second compute buffer (256 MiB + 512 × n_vocab × 4 B) and the cache of one attention
// layer over the whole context (the draft layer's own). The draft layer's weights are the model's blk tensors and are in
// Weights already. Measured on b13056 with Qwen3.8-27B UD-Q5_K_XL at 32k (docs/mtp-measurements.md): 637 MiB with one slot
// and 676 MiB with four (f16), 636 MiB (q8_0); this gives 869 MiB and 809 MiB there, 28 to 37 % above (measured again in the agent's
// AppContainer, docs/strata.md: 636 MiB with one slot, 627 MiB with the q8_0 cache). The number of slots
// does not change it: -no-kvu splits the same context.
func DraftBytes(h *gguf.Header, s protocol.Settings) int64 {
	n := 256<<20 + 512*h.NVocab*4
	heads := h.HeadCountKV
	for _, v := range h.HeadCountKVByBlock {
		heads = max(heads, v)
	}
	if heads <= 0 {
		heads = h.HeadCount
	}
	k, v := h.KeyLength, h.ValueLength
	if k <= 0 && h.HeadCount > 0 {
		k = h.EmbeddingLength / h.HeadCount
	}
	if v <= 0 {
		v = k
	}
	if heads > 0 && k > 0 {
		n += int64(float64(heads*(k+v)) * kvBytes(s.KVType) * float64(s.Ctx))
	} else {
		n += int64(float64(2*h.EmbeddingLength) * kvBytes(s.KVType) * float64(s.Ctx)) // the unknown-layout width
	}
	// A sparse-attention model's draft layer has its indexer too, and its cache (b13056: filter_idx il >= n_layer() in the
	// draft context).
	if a, ok := indexerArchs[h.Arch]; ok && h.IndexerKeyLength > 0 {
		width := h.IndexerKeyLength
		if h.CompressRatio > 0 {
			width *= a.kpoolRow
		}
		n += int64(float64(width) * kvBytes(s.KVType) * float64(s.Ctx))
	}
	return n
}

// RAMFor is what a load keeps in RAM with these settings, in bytes: every weight that does not go to
// the GPU and the KV cache of the blocks that stay on the CPU. That is token_embd (llama.cpp keeps the
// input embedding in RAM; a tied output gets its own copy on the GPU, which For counts), the blocks
// below the offloaded ones, the expert weights that n_cpu_moe keeps back, the output layer when
// nothing is offloaded, and any other tensor, except a table the engine leaves on disk (OnDisk). sizes
// are every part's tensors.
//
// The weights are mapped from the model file, not allocated, so they never hit the job's memory cap;
// but when they do not fit in RAM the engine reads them from disk for every token and the host's PC
// crawls. uncertain is as in For: the KV cache rests on the unknown-layout fallback.
func RAMFor(h *gguf.Header, sizes map[string]int64, s protocol.Settings) (bytes int64, uncertain bool) {
	nLayer := int(h.BlockCount)
	if nLayer <= 0 {
		for name, size := range sizes {
			if !OnDisk(h.Arch, name, size) {
				bytes += size
			}
		}
		return bytes, true
	}
	n := nLayer + 1
	if !s.GPULayers.All {
		n = max(0, min(s.GPULayers.N, nLayer+1))
	}
	start := nLayer + 1 - n // blocks from start up are on the GPU; with n = 0 none are, nor is the output
	cpuMoE := 0
	if s.NCPUMoE != nil {
		cpuMoE = *s.NCPUMoE
	}
	for name, size := range sizes {
		if i, ok := blockOf(name); ok {
			if i < start || (i < cpuMoE && strings.Contains(name, "_exps")) {
				bytes += size
			}
			continue
		}
		if strings.HasPrefix(name, "output") && n > 0 {
			continue // on the GPU, in For
		}
		if OnDisk(h.Arch, name, size) {
			continue
		}
		bytes += size
	}
	all, uncertain := kvCache(h, s, 0)
	gpu, _ := kvCache(h, s, min(start, nLayer))
	all += IndexerBytes(h, s, 0)
	gpu += IndexerBytes(h, s, min(start, nLayer))
	return bytes + max(0, all-gpu), uncertain
}

// lazyTables are the tensors llama.cpp creates with TENSOR_READ_LAZY, by architecture, read at b12125:
// src/models/qwen4exp.cpp's n-gram table (Qwen3.8-Flash-Next's "engram", 28.8 GB at IQ4_NL). b13056
// still reads it lazily: its log says "lazy read enabled" for Qwen4-35B-A3B's 11 GB table and keeps it
// as a CPU_Mapped buffer out of the process's working set (docs/engine-update-notes.md, section 7).
var lazyTables = map[string]string{"qwen4exp": "per_layer_token_embd.weight"}

// lazyMin is the size above which the engine's default lazy mode (LLAMA_LAZY_MODE_AUTO) reads such a
// tensor lazily: llama_model_loader::lazy_read::add skips anything of 4 GiB or less.
const lazyMin = 4 << 30

// OnDisk reports a tensor the engine leaves on disk: it is mapped from the file but left out of the
// load's prefetch, and each batch reads only the rows its tokens need (llama_prefetch_rows). The
// default lazy mode is on whenever every device can map files, which a discrete NVIDIA GPU and the
// CPU can; the agent never turns it or mmap off. It needs no RAM, only a disk fast enough for random
// reads, and the rows used often stay in Windows' file cache when RAM is spare.
func OnDisk(arch, name string, size int64) bool {
	return lazyTables[arch] == name && size > lazyMin
}

// RAMBudget is what a load may keep in RAM on a PC with this much: RAM − max(6 GiB, 25 %), the hub's
// own budget (hub/src/models/fit.ts), so a split the hub chose is judged by the same rule.
func RAMBudget(total int64) int64 {
	return max(0, total-max(6<<30, total/4))
}

// CheckRAM is the RAM side of the pre-load rule: the megabytes needed and allowed, and whether it fits.
func CheckRAM(need, total int64) (needMB, budgetMB int64, ok bool) {
	budget := RAMBudget(total)
	return need >> 20, budget >> 20, need <= budget
}

// kvCache is the KV cache of the blocks from start up: n_head_kv(il) × (key_length + value_length) × bytes
// per value × tokens, per block, as llama_kv_cache sizes it. uncertain is true when it rests on the
// unknown-layout fallback, every layer full-width plus 20 % (§12.2).
func kvCache(h *gguf.Header, s protocol.Settings, start int) (bytes int64, uncertain bool) {
	switch {
	case noKVCache[h.Arch]:
		return 0, false
	}
	nLayer := int(h.BlockCount)
	headDim := h.KeyLength
	if headDim <= 0 && h.HeadCount > 0 {
		headDim = h.EmbeddingLength / h.HeadCount // llama.cpp's default for a missing key_length
	}
	valueDim := h.ValueLength
	if valueDim <= 0 {
		valueDim = headDim
	}
	defaultHeads := h.HeadCountKV
	if defaultHeads <= 0 {
		defaultHeads = h.HeadCount // llama.cpp's default for a missing head_count_kv
	}
	if len(h.HeadCountKVByBlock) == 0 && defaultHeads <= 0 || headDim <= 0 || valueDim <= 0 {
		perBlock := float64(2*h.EmbeddingLength) * kvBytes(s.KVType) * float64(s.Ctx) * 1.2
		return int64(perBlock * float64(nLayer-start)), true
	}
	var total float64
	for i := start; i < mainLayers(h); i++ {
		if isRecurrent(h, i) {
			continue
		}
		heads := defaultHeads
		if i < len(h.HeadCountKVByBlock) {
			heads = h.HeadCountKVByBlock[i]
		}
		tokens := int64(s.Ctx)
		if h.SlidingWindow > 0 && isSWA(h, i) {
			// llama_kv_cache_iswa: n_swa + n_ubatch cells, padded, for the windowed layers.
			tokens = min(tokens, (h.SlidingWindow+engineUbatch+255)/256*256)
		}
		total += float64(heads*(headDim+valueDim)) * kvBytes(s.KVType) * float64(tokens)
	}
	return int64(total), false
}

// engineUbatch is llama.cpp's default n_ubatch, which the agent does not change.
const engineUbatch = 512

// noKVCache is every architecture whose memory does not grow with the context, read at llama.cpp b12125:
// llama_model::create_memory returns no memory for the first group, and llm_arch_is_recurrent names the
// second (unchanged at b13056; create_memory was not read again).
var noKVCache = map[string]bool{
	"bert": true, "jina-bert-v2": true, "jina-bert-v3": true, "nomic-bert": true, "nomic-bert-moe": true, "neo-bert": true,
	"eurobert": true, "wavtokenizer-dec": true, "modern-bert": true, "gemma-embedding": true, "gemma-embedding2": true,
	"dream": true, "llada": true, "llada-moe": true, "rnd1": true, "clef": true,
	"mamba": true, "mamba2": true, "rwkv6": true, "rwkv6qwen2": true, "rwkv7": true, "arwkv7": true,
}

// fullAttentionDefaults is the default full_attention_interval of the hybrid models that have one, from
// llama.cpp b12125's src/models/: every Nth block has attention and a KV cache, the others linear attention.
// Measured again on b13056 for qwen35, qwen35moe and qwen4exp. b13056's hybrids zaya1, kimi-k31 and raon1
// are new and not here, so their cache is counted for every block: too high, never too low.
var fullAttentionDefaults = map[string]int64{"qwen35": 4, "qwen35moe": 4, "qwen3next": 4, "qwen4exp": 4, "minimax-01": 8}

// isRecurrent reports a block with linear attention, which holds no KV cache: the file's own list, else its
// interval, else the architecture's. A hybrid model that marks such blocks by head_count_kv 0 needs nothing here.
func isRecurrent(h *gguf.Header, i int) bool {
	if len(h.RecurrentLayers) > 0 {
		return i < len(h.RecurrentLayers) && h.RecurrentLayers[i] != 0
	}
	every := h.FullAttentionInterval
	if every <= 0 {
		every = fullAttentionDefaults[h.Arch]
	}
	return every > 0 && (i+1)%int(every) != 0
}

// swaLayout is the default of load_swa_pattern(ml, every, denseFirst) in llama.cpp b12125's src/models/
// (not read again at b13056).
type swaLayout struct {
	every      int
	denseFirst bool
}

var swaDefaults = map[string]swaLayout{
	"afmoe": {4, false}, "cohere2": {4, false}, "cohere2moe": {4, true}, "exaone-moe": {4, false}, "exaone4": {4, false},
	"gemma2": {2, false}, "gemma3": {6, false}, "gemma3n": {5, false}, "laguna": {4, true}, "limite": {4, false},
	"llama4": {4, false}, "mellum": {4, false}, "muse-glimmer": {4, false}, "olmo2": {4, false}, "gpt-oss": {2, false},
	"plamo3": {8, false}, "smallthinker": {4, true},
}

// isSWA reports whether a block sees only the sliding window, by the rule of set_swa_pattern. When neither
// the file nor the table says, the block counts as full: better a little over than far under.
func isSWA(h *gguf.Header, i int) bool {
	if len(h.SWAPattern) > 0 {
		return i < len(h.SWAPattern) && h.SWAPattern[i] != 0
	}
	layout, known := swaDefaults[h.Arch]
	if h.SWAEvery > 0 {
		layout.every, known = int(h.SWAEvery), true
	}
	if !known || layout.every <= 0 {
		return false
	}
	if layout.denseFirst {
		return i%layout.every != 0
	}
	return i%layout.every < layout.every-1
}

// Check is the pre-load rule. It returns the megabytes needed and free when the load must be refused.
func Check(e Estimate, freeBytes int64) (needMB, freeMB int64, ok bool) {
	need := e.Total()
	if need == 0 {
		return 0, freeBytes >> 20, true // nothing goes to the GPU
	}
	return (need + Reserve) >> 20, freeBytes >> 20, need <= freeBytes-Reserve
}
