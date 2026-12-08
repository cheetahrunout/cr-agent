# llama.cpp against Strata: the same model, measured (2026-12-08)

One model, Qwen4-35B-A3B, on two engines, on the owner's PC: RTX 5090 32 GB, driver 621.14, 61.6 GB RAM, Windows 11. This
report puts together everything measured that day: speed, memory, quality, safety and how each fits the agent. Where a number
comes from another document it says so; `strata-spike.md`, `engine-update-notes.md` and `mtp-measurements.md` hold the detail.

## The short answer

| | llama.cpp b13056, UD-Q4_K_XL | Strata 0.2.29, Ultra | Strata 0.2.29, Compact |
| --- | --- | --- | --- |
| Model files | 33.7 GB | 28.1 GB + 21.8 GB table | 11.5 GB + 11.5 GB table |
| Quality, 88 checked questions | **85** | 82 | 71 |
| Speed, one person, all on the card | 186 to 196 tokens/s | about 100 to 144 tokens/s (rough) | **235 to 264** tokens/s |
| Graphics memory, 32k context | 23.9 GB | about 26.4 GB | **15.3 GB** |
| Speed held to an 11 GB card | 64 to 119 tokens/s | does not fit | **165 to 187** tokens/s |
| Runs in the agent's sandbox | yes | yes, with one change on our side | yes, with one change on our side |

- **On a big card, llama.cpp with the Q4 file is the better choice**: the best answers of the three, faster than Ultra, and
  less memory than Ultra.
- **Strata Ultra gives nothing here that llama.cpp does not**: close in quality but a little behind, slower, and it needs
  more memory and 50 GB of files.
- **Strata Compact is the reason to have Strata**: it is the fastest by a wide margin and needs two thirds of the memory, so
  it runs well on an 11 GB card where llama.cpp crawls. It pays for that in exact work: letter-level tasks, some code,
  exact arithmetic. For talking, explaining, looking things up in a text and logic it kept up.

## What was compared

| | llama.cpp | Strata Ultra | Strata Compact |
| --- | --- | --- | --- |
| Engine | llama.cpp b13056 (CUDA 13.5) | strata-q4-lite 0.1.77 | strata-q4-lite 0.1.77 |
| Model | `unsloth/Qwen4-35B-A3B-GGUF` UD-Q4_K_XL, two parts | `strata-engine/Qwen4-35B-A3B-Strata` Ultra pack, PLE table Q8_0 | the same repo, Compact pack, PLE table Q4 |
| Cache | 16-bit | 16-bit (`fp16`) | 8-bit (`int8`) |
| Context | 32,768 | 32,768 | 32,768 |
| Drafting (MTP) | off | on | on |
| Thinking | off | off | off |

Every Strata file's SHA-256 equals the pin in Strata's own code and Hugging Face's; the llama.cpp archives equal GitHub's
digests. Ultra is Strata's best build ("for a card of 32 GB or more"), downloaded to give it the best chance; Compact is its
smallest. Temperature 0, one question at a time, the same prompts to all three.

## Quality

Two sets of questions, 88 in all, each with an answer a script checks: an exact value, code run against tests, or a format
rule. The first set (40) was too easy to separate the top two, so a harder one (48) was added, most of it with answers the
script computes itself, so nothing can be known by heart.

| Group | Questions | llama.cpp | Strata Ultra | Strata Compact |
| --- | --- | --- | --- | --- |
| Arithmetic, first set | 10 | 10 | 10 | 8 |
| Arithmetic, multi-step with large numbers | 10 | 10 | 10 | 9 |
| Trick questions | 6 | 6 | 6 | 6 |
| Logic puzzles | 8 | 8 | 8 | 8 |
| Letters and words, first set | 4 | 3 | 3 | 3 |
| Strings: reverse, count, shift, sort | 10 | 9 | 7 | 3 |
| Code, first set | 6 | 6 | 6 | 5 |
| Code, harder | 8 | 8 | 6 | 4 |
| Format and instructions, first set | 5 | 5 | 5 | 4 |
| Strict formats | 6 | 5 | 6 | 6 |
| Finding facts in a long text (240 and 420 records) | 9 | 9 | 9 | 9 |
| Facts | 6 | 6 | 6 | 6 |
| **Total** | **88** | **85 (97 %)** | **82 (93 %)** | **71 (81 %)** |

What each one got wrong:

- **llama.cpp (3)**: spelled "transformer" and "nightingale" backwards wrongly; wrote four words when asked for exactly five.
- **Strata Ultra (6)**: "transformer" and "watermelon" backwards; miscounted the letter s in a sentence; a wrong Caesar
  shift; two code tasks failed their tests (counting n-queens placements, the longest well-formed bracket run).
- **Strata Compact (17)**: 123456789 × 9 and one multi-step sum; the sum of the primes below 30; four of five words
  backwards; counting letters and vowels; the Caesar shift; taking first letters; five code tasks (Roman numerals both ways,
  n-queens, edit distance, bracket run); punctuation in an answer that had to be three bare words.

What stands out:

- **Reasoning held everywhere.** All three got every trick question, every logic puzzle, every long-text lookup (including
  two-step ones in 420 records) and every fact right. The Compact pack does not make the model "dumber" in the everyday
  sense.
- **Exactness is where the smaller pack loses.** Letter-by-letter work, exact arithmetic and code that must be right the
  first time: Compact failed 11 of the 18 harder string and code tasks; llama.cpp failed 1. That matters for a coding agent
  more than for a chat.
- **Ultra against llama.cpp is close, not equal.** Three questions apart of 88, all in strings and code. With this many
  questions a gap of three is weak evidence; it points the same way as the bytes do (Ultra's weights are a little smaller
  than the Q4 file's), and no further.

Three open questions, not scored, read side by side (an explanation of recursion for a child, a limerick, a short
argument): all three answers were fluent and correct. llama.cpp's and Ultra's were nearly the same text; Compact's
explanation used a weaker picture (mirrors) and its limerick rhymed less well. Nothing in them would be noticed in a chat.

## Speed

Tokens per second for a 500-token answer, one person, three runs each (from `strata-spike.md` section E, the same day).

| Case | llama.cpp b13056 | Strata Compact |
| --- | --- | --- |
| Everything on the card | 186 to 191 | 235 to 264 with drafting; 212 to 218 without |
| Reading a prompt | 3,900 to 8,200 | 6,500 to 8,400 |
| Held to about 11 GB of graphics memory | 107 to 119 with an expert cache; 64 to 66 without | 165 to 187 |
| Reading a prompt at 11 GB | under 1,200 | 4,200 to 6,500 |
| Load time | 5 to 10 s | 10 to 11 s (19 s the first time) |

Strata Ultra was not put through that speed test. Over the quality run it produced 6,754 tokens in 85 seconds against
llama.cpp's 5,319 in 35 and Compact's 4,833 in 23, and its own log shows 100 to 144 tokens per second on single answers. So
Ultra is clearly the slowest of the three on this card; its exact figure is still to be measured.

For scale, the other model on this PC: Qwen3.8-27B (not an expert model) runs at 70 tokens per second on llama.cpp and 143
with drafting (`mtp-measurements.md`). Qwen4 on llama.cpp was run without drafting here.

## Memory

| | llama.cpp Q4 | Strata Ultra | Strata Compact |
| --- | --- | --- | --- |
| Graphics memory, 32k context, one person | 23.9 GB | about 26.4 GB | 15.3 GB |
| RAM used by the engine | 25.5 GB | not measured; its 21.8 GB table is held in RAM | about 16 GB, of which 10.7 GB is the table, locked |
| On disk | 33.7 GB | 49.9 GB | 23.0 GB |

The Ultra figure is the card's use during the quality run less the desktop's 2 GB; the others are from the speed test,
which set one slot. In the quality run Strata was left to choose its own number of slots and Compact used 18.1 GB, so part
of Ultra's 26.4 GB is slots it would not need for one person.
Strata locks its table in RAM, so that memory cannot be paged out while the model is loaded.

## Safety and fit with the agent

| | llama.cpp | Strata |
| --- | --- | --- |
| In the agent's AppContainer with the GPU | yes, as today | yes, once the agent stops Strata's server from changing its own token's permissions at start; no change to Strata's files |
| Processes | one | three (a bridge of ours, Strata's Python server, its engine) |
| Network | none | none: loopback only over 31 minutes of sampling, and a connection out from the sandbox is refused |
| Prompt text on disk | none (the agent's own test) | none found: a marker in about 410 prompts, searched in every file it could write |
| Stability | in use since November | 400 of 400 requests, no crash in 20 starts, on the 8-bit cache only |
| Tool calls, streaming, cancel | yes | yes; a cancel frees the card in under a third of a second |
| `response_format` | enforced by a grammar | a prompt and a check, not enforced |
| Sharing one model between people | yes, drafting stays | yes, but drafting is off with more than one person |
| Who maintains it | a large project | one main developer, several releases a week, release files replaced after publication: we pin by hash and ship our own copy |
| Which models | any GGUF the engine knows | a fixed list; packs only at first |

## What it means for the hub

- **Keep llama.cpp as the default.** For a host with a card that holds the Q4 file it is the best of the three in quality
  and good in speed.
- **Offer Strata's Compact pack where memory is short or speed matters more than exactness**: an 11 GB or 12 GB card (the
  two RTX 2080 Ti of gc-s-mm2 are exactly this case), or a person who wants fast chat. The page should say what it costs:
  "faster and smaller; less exact with code, spelling and long sums".
- **Do not offer Ultra for this model.** It asks for more than llama.cpp and gives less.
- **For coding agents, steer to llama.cpp.** The code and string results are where the packs lost.

## What this does not show

- Eighty-eight questions is a small sample. Differences of two or three answers are not proof; the 14-answer gap to Compact
  is.
- Thinking was off everywhere. With thinking on, exact tasks usually improve, and the gap may narrow or widen: not measured.
- Only short answers were checked. Long writing, long code and many-turn conversations were not.
- Strata Compact ran with the 8-bit cache and llama.cpp with the 16-bit one. The 8-bit cache may account for a small part
  of Compact's misses; llama.cpp with an 8-bit cache was not run on this set.
- Strata's middle pack, Balanced (22.6 GB), was not downloaded. It is the likely sweet spot between Compact and Ultra and is
  the next thing to measure.
- Ultra's speed and RAM were not measured properly.
- One PC, one card, one driver. The 11 GB case was imitated on the 5090, not run on a real 11 GB card.
- Quality here is this model. Other models that both engines run may differ.

## Where the data is

`docs/llama-vs-strata-data/`: `quality.py` and `quality_hard.py` (the questions and their checks), `run.sh` (starts each
engine), and `results-<engine>.json` and `results-hard-<engine>.json` (every answer in full). The engines' logs stayed in
the trial folder on the owner's PC, `strata-trial\quality`.

## Decided

The owner, 2026-12-08 (ruling B89 in the hub's PLAN.md): Strata's Compact pack is offered as an option, never the default;
llama.cpp stays the default; Ultra is not offered for this model.
