package fit

import (
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/gguf"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

// The Strata check against what the spike measured on the RTX 5090 (docs/strata-spike.md, sections E and the fit table): it
// must be above every measurement it covers, and not far.
func TestStrataAgainstTheSpike(t *testing.T) {
	p := &stratalock.Pinned().Packs[0]
	free := int64(30477) << 20 // the card less the desktop's 2,130 MiB
	for _, c := range []struct {
		name               string
		ctx, people        int
		draft              bool
		measured, maxRatio float64
	}{
		{"1 slot, 32K, MTP on", 32768, 1, true, 15251, 1.08},
		{"1 slot, 32K, MTP off", 32768, 1, false, 14283, 1.08},
		{"2 slots, 32K each, MTP on (the spike's sandbox run)", 65536, 2, true, 15443, 1.10},
	} {
		plan := Strata(p, c.ctx, c.people, c.draft, free, 1536*1000*1000)
		got := float64(plan.Card >> 20)
		r := got / c.measured
		t.Logf("%s: %0.f MiB against %0.f measured (%.3f)", c.name, got, c.measured, r)
		if r < 1 || r > c.maxRatio || plan.Spill != 0 {
			t.Errorf("%s: %.0f MiB against %.0f measured", c.name, got, c.measured)
		}
	}
	// RAM: the table, locked, and the host side, against the job's peak of 17,235 to 18,109 MiB with two slots.
	plan := Strata(p, 32768, 2, false, free, 1536*1000*1000)
	if mb := plan.RAM >> 20; mb < 18109 || mb > 19000 {
		t.Errorf("RAM %d MiB", mb)
	}
	// An 11 GB card: the experts spill to RAM (measured 2.49 GiB there; this counts more, never less), and a 62 GB PC holds them.
	small := Strata(p, 32768, 1, true, int64(10068)<<20+1536*1000*1000, 1536*1000*1000)
	vramOK, ramOK, _, _ := StrataCheck(small, 62<<30)
	t.Logf("11 GB card: spill %d MiB, RAM %d MiB", small.Spill>>20, small.RAM>>20)
	if small.Spill < 2550<<20 || !vramOK || !ramOK {
		t.Errorf("11 GB card: %+v", small)
	}
	// A 16 GB PC cannot hold the table and the spill: refused as insufficient_ram, never read from the drive.
	if _, ramOK, _, _ := StrataCheck(small, 16<<30); ramOK {
		t.Error("a 16 GB PC was let read experts from the drive")
	}
	// A card that cannot hold even the trunk, the cache and the work: refused.
	if vramOK, _, _, _ := StrataCheck(Strata(p, 262144, 1, true, 6<<30, 1536*1000*1000), 62<<30); vramOK {
		t.Error("a 6 GB card with 256k context passed")
	}
	if r := StrataRAMReserve(62 << 30); r != (62<<30-RAMBudget(62<<30))>>20 {
		t.Errorf("reserve %d", r)
	}
}

// Drafting on llama.cpp adds a draft context only when asked, and nothing otherwise.
func TestDraftBytes(t *testing.T) {
	h := &gguf.Header{Arch: "qwen35", BlockCount: 65, NVocab: 248320, HeadCount: 24, HeadCountKV: 4, KeyLength: 256, ValueLength: 256, EmbeddingLength: 5120}
	s := protocol.Settings{Ctx: 32768, GPULayers: protocol.AllLayers(), Threads: 8, KVType: "f16", FlashAttn: "on"}
	if e := For(h, map[string]int64{"blk.0.attn_q.weight": 1 << 20}, s); e.Draft != 0 {
		t.Fatal("drafting counted when off")
	}
	s.Draft = "on"
	e := For(h, map[string]int64{"blk.0.attn_q.weight": 1 << 20}, s)
	if e.Draft != DraftBytes(h, s) || e.Draft>>20 < 676 {
		t.Fatalf("draft %d MiB, below the 676 measured", e.Draft>>20)
	}
	t.Logf("draft context: %d MiB (measured 637 with one slot, 676 with four)", e.Draft>>20)
}
