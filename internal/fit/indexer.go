package fit

import (
	"github.com/cheetahrunout/cr-agent/internal/gguf"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// indexerArchs are the architectures whose memory in llama.cpp b13056 is llama_memory_hybrid_idx: a sparse-attention model
// whose lightning indexer keeps a key cache of its own beside the KV cache (src/llama-model.cpp, create_memory,
// needs_mem_idx). kpoolRow is how many key widths one cached row holds when the model pools keys (hparams.indexer_kpool_row:
// qwen4exp caches the raw key and the pooled one, src/models/qwen4exp.cpp; the default is 3).
var indexerArchs = map[string]struct{ kpoolRow int64 }{
	"qwen4exp": {2},
	"kimi-k31": {3},
}

// IndexerBytes is the indexer's key cache of the blocks from start up, as llama_memory_hybrid_idx sizes it at b13056: one
// key head of attention.indexer.key_length (times the row width when the model pools keys), no V, in the -ctk type, for
// every token of the context, on each block with attention (the recurrent blocks have none). Measured with Qwen4-35B-A3B
// UD-Q4_K_XL (key_length 128, pooled, 10 attention blocks): 1,280 MiB at 262,144 tokens with f16, 5,120 MiB at 1,048,576
// (docs/fit-measurements.md); the formula gives exactly that. Its q8_0 figure is measured there too.
func IndexerBytes(h *gguf.Header, s protocol.Settings, start int) int64 {
	a, ok := indexerArchs[h.Arch]
	if !ok || h.IndexerKeyLength <= 0 {
		return 0
	}
	width := h.IndexerKeyLength
	if h.CompressRatio > 0 {
		width *= a.kpoolRow
	}
	var total float64
	for i := start; i < mainLayers(h); i++ {
		if isRecurrent(h, i) {
			continue
		}
		total += float64(width) * kvBytes(s.KVType) * float64(s.Ctx)
	}
	return int64(total)
}

// ComputeBytes is the compute buffer: 256 MiB plus the larger of what the output layer needs (512 × n_vocab × 4 B, the term
// the earlier calibration rests on, docs/fit-measurements.md) and what grows with the context. The attention's mask and
// scores take n_ubatch × 2 B per token of context (the f16 mask), and a model with a lightning indexer n_ubatch × 4 B (its
// scores over every cached key besides). Measured with Qwen4-35B-A3B at -np 1: 544 MiB at 262,144 tokens and 2,014 MiB at
// 1,048,576, about 1.9 KiB a token; this gives 768 and 2,304 MiB there.
func ComputeBytes(h *gguf.Header, s protocol.Settings) int64 {
	vocab := 512 * h.NVocab * 4
	perToken := int64(engineUbatch * 2)
	if _, ok := indexerArchs[h.Arch]; ok && h.IndexerKeyLength > 0 {
		perToken *= 2
	}
	if s.KVType == "q8_0" {
		perToken *= 2 // measured: a q8_0 cache doubles it (1,072 MiB at 262,144 tokens against 544 with f16)
	}
	return 256<<20 + max(vocab, perToken*int64(s.Ctx))
}

// mainLayers is the number of blocks the main context caches for. A hybrid or sparse-attention model's draft layers (the
// last nextn_predict_layers blocks) carry no cache there: b13056's layer filters for them take il < n_layer(), which leaves
// the NextN blocks out (src/llama-model.cpp, create_memory); drafting ahead has its own context (DraftBytes). Measured with
// Qwen4-35B-A3B: 10 cached blocks of 41, the 41st being its draft layer.
func mainLayers(h *gguf.Header) int {
	n := int(h.BlockCount)
	hybrid := len(h.RecurrentLayers) > 0 || h.FullAttentionInterval > 0 || fullAttentionDefaults[h.Arch] > 0
	if _, ok := indexerArchs[h.Arch]; ok {
		hybrid = true
	}
	if hybrid && h.NextNLayers > 0 && h.NextNLayers < h.BlockCount {
		n -= int(h.NextNLayers)
	}
	return n
}
