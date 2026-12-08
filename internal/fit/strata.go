package fit

import "github.com/cheetahrunout/cr-agent/internal/stratalock"

// The agent's own pre-load check for a Strata load (rulings B85 and B89), from the spike's measured numbers and its
// corrections to Strata's own formula (docs/strata-spike.md, "Fit against Strata's published formula"). Strata's formula
// (qwen4_fit.vram_need_gib: the pack, the MTP pack, the cache, 1.5 GiB of work) under-estimated the card by 11 to 15 % with
// one or two people. This one adds what the engine's log shows the formula leaves out: the packed S8 copies, the mixer state
// of each slot, and drafting at what it really takes.
//
// Fully on the card, or part of the experts in pinned RAM, is allowed; reading experts from the drive is refused as
// insufficient_ram (B85, by B78's reasoning: the host's PC would crawl).
const (
	strataTrunk     = 2662 << 20 // the dense trunk inside a .strata: "trunk 2.59 GiB" in the engine's log, Strata's own 2.6 GiB
	strataS8Copies  = 1475 << 20 // "packed S8 copies 1.44 GiB", made when the card has room, dropped when it is short
	strataWork      = 1536 << 20 // CUDA context, activations, buffers: Strata's WORK_GIB, 1.5 GiB
	strataArenaSlot = 410 << 20  // "mixers state arena": 394.5 MiB for one slot, 547 MiB for two; 0.4 GiB a slot is above both
	strataDraft     = 1 << 30    // drafting: "MTP: weights 203.4 MiB, experts 254 MiB, scratch + KV 506 MiB" (963 MiB)
	strataKVToken   = 10560      // int8 K/V bytes per token (Strata's KV_BYTES_PER_TOKEN)
	strataIndexer   = 1280       // the sparse-attention indexer's bytes per token, whatever the cache type
	strataGDNState  = 30 * 32 * 128 * 128 * 4
	// StrataHost is the RAM the server and the engine's host side commit beside the PLE table: the job's peak was 17,235 to
	// 18,109 MiB with two slots, of which 10,987 MiB is the table.
	strataHost = 7 << 30
)

// StrataPlan is where a Strata load goes, in bytes.
type StrataPlan struct {
	Card   int64 // the whole load on the card: the pack, the cache, the work, the S8 copies, the mixer state, drafting
	Fixed  int64 // what must be on the card whatever the engine tiers: all of it but the experts and the S8 copies
	Spill  int64 // experts that go to pinned RAM because the card has no room for them
	RAM    int64 // RAM: the PLE table, locked, the spilled experts, the host side
	Budget int64 // the card memory the engine may use: free less the reserve it keeps itself
}

// StrataCache is the cache of a load: int8 K/V and the indexer for the whole context (divided among the people, so the same
// whatever their number), and each slot's own recurrent state. It is counted in full: the engine maps it as it grows.
func StrataCache(ctx, people int) int64 {
	return int64(ctx)*(strataKVToken+strataIndexer) + int64(people)*strataGDNState
}

// Strata plans a load of a pack with ctx in total for people at once, drafting or not, on a card with free bytes free of
// which the engine keeps vramReserve free itself.
func Strata(p *stratalock.Pack, ctx, people int, drafting bool, free, vramReserve int64) StrataPlan {
	model, _ := p.Role("model")
	ple, _ := p.Role("ple")
	fixed := strataTrunk + StrataCache(ctx, people) + strataWork + int64(people)*strataArenaSlot
	if drafting {
		fixed += strataDraft
	}
	experts := model.Size - strataTrunk
	plan := StrataPlan{Fixed: fixed, Card: fixed + experts + strataS8Copies, Budget: max(0, free-vramReserve)}
	if plan.Card > plan.Budget {
		plan.Spill = min(experts, plan.Card-plan.Budget)
	}
	plan.RAM = ple.Size + plan.Spill + strataHost
	return plan
}

// StrataCheck is the pre-load rule: the card must hold the fixed part, and the RAM budget (RAMBudget, as for llama.cpp)
// must hold the PLE table, the spilled experts and the host side. needMB and haveMB are for the refusal.
func StrataCheck(plan StrataPlan, ramTotal int64) (vramOK, ramOK bool, ramNeedMB, ramBudgetMB int64) {
	budget := RAMBudget(ramTotal)
	return plan.Fixed <= plan.Budget, ramTotal <= 0 || plan.RAM <= budget, plan.RAM >> 20, budget >> 20
}

// StrataRAMReserve is what the engine is told to keep free of the PC's RAM (--ram-reserve-mib): the share the RAM budget
// keeps back, max(6 GiB, 25 %). Strata sizes its pinned RAM from the PC's RAM, not from the job's memory cap, so the agent
// gives it the same budget its own check used; the job's cap (RAM less 4 GiB) is above it on every PC.
func StrataRAMReserve(ramTotal int64) int64 {
	if ramTotal <= 0 {
		return 0
	}
	return (ramTotal - RAMBudget(ramTotal)) >> 20
}
