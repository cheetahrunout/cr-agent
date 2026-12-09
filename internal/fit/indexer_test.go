package fit

import (
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/gguf"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// qwen4Header is Qwen4-35B-A3B UD-Q4_K_XL's header as the agent reads it (arch qwen4exp, 41 blocks, the last its draft
// layer; attention on every 4th; 2 KV heads of 256; a lightning indexer of key length 128 pooling over 4).
func qwen4Header() *gguf.Header {
	rec := make([]int64, 41)
	for i := range rec {
		if (i+1)%4 != 0 && i != 40 {
			rec[i] = 1
		}
	}
	return &gguf.Header{Arch: "qwen4exp", BlockCount: 41, ContextLength: 1 << 20, EmbeddingLength: 2048, HeadCount: 16,
		HeadCountKV: 2, KeyLength: 256, ValueLength: 256, NVocab: 248320, RecurrentLayers: rec, FullAttentionInterval: 4,
		IndexerHeadCount: 4, IndexerKeyLength: 128, CompressRatio: 4, NextNLayers: 1, HasNextN: true}
}

// The engine's own figures for Qwen4-35B-A3B UD-Q4_K_XL on b13056 (-np 1 -no-kvu -fa on, all on the GPU, RTX 5090,
// docs/fit-measurements.md): its log's buffer sizes in MiB, and the card's rise over idle where it was read.
var qwen4Measured = []struct {
	kv                       string
	ctx                      int
	kvMiB, idxMiB, computeMB float64
	cardMiB                  int64 // 0: not read, or spilled past the card
}{
	{"f16", 262144, 5120, 1280, 543.58, 30228},
	{"f16", 1048576, 20480, 5120, 2014, 0}, // the coordinator's run; it spilled into shared memory
	{"q8_0", 262144, 2720, 680, 1071.58, 27763},
	{"q8_0", 524288, 5440, 1360, 2072.33, 0}, // 31,659 MiB of buffers on a 32,607 MiB card: spilled
}

const (
	qwen4EngineWeightsMiB = 22724.32 // CUDA0 model buffer: the estimate also counts the draft block's 566 MiB, unused without drafting
	qwen4RecurrentMiB     = 63.09    // the recurrent state, not counted by the estimate
)

func TestQwen4AgainstTheEngine(t *testing.T) {
	h := qwen4Header()
	const mib = 1 << 20
	for _, m := range qwen4Measured {
		s := protocol.Settings{Ctx: m.ctx, GPULayers: protocol.GPULayers{All: true}, KVType: m.kv}
		e := For(h, map[string]int64{"blk.0.attn_q.weight": qwen4Weights()}, s)
		if float64(e.KV)/mib != m.kvMiB || float64(e.Indexer)/mib != m.idxMiB {
			t.Errorf("%s %d: KV %d MiB (engine %v), indexer %d MiB (engine %v)", m.kv, m.ctx, e.KV/mib, m.kvMiB, e.Indexer/mib, m.idxMiB)
		}
		c := float64(e.Compute) / mib
		if c < m.computeMB || c > m.computeMB*1.5 {
			t.Errorf("%s %d: compute %.0f MiB, engine %.0f", m.kv, m.ctx, c, m.computeMB)
		}
		engine := qwen4EngineWeightsMiB + m.kvMiB + m.idxMiB + qwen4RecurrentMiB + m.computeMB
		need := float64(e.Total()+Reserve) / mib
		t.Logf("%s at %d: estimate %.0f MiB with the reserve (KV %d, indexer %d, compute %.0f); the engine's buffers %.0f MiB, %+.0f MiB (%.3f); card %d MiB",
			m.kv, m.ctx, need, e.KV/mib, e.Indexer/mib, c, engine, need-engine, need/engine, m.cardMiB)
		if need < engine {
			t.Errorf("%s %d: the estimate is under the engine's own buffers", m.kv, m.ctx)
		}
		if m.cardMiB > 0 && (need < float64(m.cardMiB) || need > float64(m.cardMiB)*1.06) {
			t.Errorf("%s %d: estimate %.0f MiB against %d MiB on the card", m.kv, m.ctx, need, m.cardMiB)
		}
	}
	// 524,288 tokens with q8_0 does not fit a 32 GiB card that has 31,322 MiB free: refused, not spilled.
	e := For(h, map[string]int64{"blk.0.attn_q.weight": qwen4Weights()}, protocol.Settings{Ctx: 524288, GPULayers: protocol.GPULayers{All: true}, KVType: "q8_0"})
	if _, _, ok := Check(e, 31322*mib); ok {
		t.Error("524,288 tokens with q8_0 passes the check on a card it spilled from")
	}
	// The weights as the estimate counts them, with the draft block (23,290 MiB): at 262,144 tokens and f16 it fits a card
	// with 31,322 MiB free, as the engine did.
	e = For(h, map[string]int64{"blk.0.attn_q.weight": 23290 * mib}, protocol.Settings{Ctx: 262144, GPULayers: protocol.GPULayers{All: true}, KVType: "f16"})
	if need, _, ok := Check(e, 31322*mib); !ok {
		t.Errorf("262,144 tokens with f16 refused: need %d MiB", need)
	}
}

func TestIndexerOnlyWhereTheEngineHasOne(t *testing.T) {
	h := qwen4Header()
	s := protocol.Settings{Ctx: 65536, GPULayers: protocol.GPULayers{All: true}, KVType: "f16"}
	if IndexerBytes(h, s, 0) != 10*256*2*65536 {
		t.Fatalf("indexer %d", IndexerBytes(h, s, 0))
	}
	// Without pooling a row is the key alone.
	h.CompressRatio = 0
	if IndexerBytes(h, s, 0) != 10*128*2*65536 {
		t.Fatalf("unpooled indexer %d", IndexerBytes(h, s, 0))
	}
	// Blocks below start stay on the CPU: their cache is RAM's.
	if IndexerBytes(h, s, 20) != 5*128*2*65536 {
		t.Fatalf("indexer from block 20: %d", IndexerBytes(h, s, 20))
	}
	// A qwen35 model with the same keys has no indexer cache, and its draft layer no KV cache.
	h.Arch = "qwen35"
	if IndexerBytes(h, s, 0) != 0 {
		t.Fatal("an indexer cache for an architecture without one")
	}
	h.Arch, h.IndexerKeyLength = "qwen4exp", 0
	if IndexerBytes(h, s, 0) != 0 {
		t.Fatal("an indexer cache without the key")
	}
}

func qwen4Weights() int64 { w := qwen4EngineWeightsMiB; return int64(w * (1 << 20)) }
