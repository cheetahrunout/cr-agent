# MTP (draft ahead) measured

Measured on 2026-12-08 on the owner's PC: RTX 5090 32 GB, driver 621.14, Windows 11, llama.cpp b12125, started directly
(not through the agent, so not in the sandbox). Model: Qwen3.8-27B UD-Q5_K_XL (18.8 GB, arch `qwen35`, has NextN layers).
Flags: `-c 32768 -ngl 99 -np N -no-kvu --fit off -fa on`, with and without `--spec-type draft-mtp`. One request at a time,
256 tokens at temperature 0, three runs, the prompt cache off. Memory is the card's used memory above its level before the
start (2.4 GB for the desktop).

| People (`-np`) | MTP | Graphics memory | Tokens per second | Drafts accepted |
| --- | --- | --- | --- | --- |
| 1 | off | 21.0 GB | 66.7, 68.4, 68.3 | |
| 1 | on | 22.0 GB | 144.5, 145.7, 146.2 | 172 of 247 (70 %) |
| 4 | off | 21.4 GB | 68.2, 68.2, 68.3 | |
| 4 | on | 23.8 GB | 147.1, 145.8, 145.1 | 172 of 247 (70 %) |

What it says:

- **MTP more than doubles the speed of this model here**: 68 to 146 tokens per second, with 70 % of the drafted tokens kept.
- **It costs about 1.0 GB of graphics memory with one person and about 2.4 GB with four**: roughly 0.45 GB once and 0.5 GB
  per person. That is the term for the fit formula, for this model and context; it has to be measured for another context
  size and model before the formula is trusted.
- The engine logs one line per answer with the acceptance (`draft acceptance = …`), and at start
  `creating MTP draft context against the target model '<path>'`: a path in a log line, which the agent's log filter must
  keep dropping.

Not measured: four people answering at once; another context size; the 8-bit cache with MTP; the same in the AppContainer;
a model without NextN layers (the engine should refuse with "model doesn't contain MTP layers").

## Measured again on b13056 (2026-12-08)

The engine moved to llama.cpp b13056. Same PC, driver and model, low integrity on 127.0.0.1, the agent's own flags
(`BuildArgs`: `-c 32768 -ngl 999 -np N -no-kvu --fit off -fa on`, f16 cache unless said) plus `--spec-type draft-mtp` where
MTP is on. One request at a time, 256 tokens at temperature 0 with `ignore_eos`, three runs, the prompt cache off; another
prompt than above, so acceptance differs from the table above. Memory is the rise above the card's level before the start
(about 2.0 GB for the desktop). The agent itself does not pass `--spec-type`.

| People (`-np`) | Cache | MTP | Graphics memory | Tokens per second | Drafts accepted |
| --- | --- | --- | --- | --- | --- |
| 1 | f16 | off | 20,987 MiB | 68.6, 70.1, 70.1 | |
| 1 | f16 | on | 21,624 MiB | 141.1, 143.0, 143.4 | 166 of 267 (62 %) |
| 4 | f16 | off | 21,414 MiB | 68.9, 69.9, 69.9 | |
| 4 | f16 | on | 22,090 MiB | 141.6, 143.2, 143.3 | 166 of 267 (62 %) |
| 1 | q8_0 | off | 20,119 MiB | 69.0, 69.5, 69.4 | |
| 1 | q8_0 | on | 20,755 MiB | 136.1, 137.1, 137.2 | 164 of 268 (61 %) |

The same day on b12125, with MTP on: 22,017 MiB and 135.4 to 137.9 tokens per second with one slot, 23,805 MiB and 134.6 to
138.0 with four, 165 of 270 drafts kept (61 %).

**Four requests at once** on 4 slots, 256 tokens each:

| Engine | MTP | Each | Total |
| --- | --- | --- | --- |
| b13056 | off | 61.4 ×4 | 236 tok/s |
| b13056 | on | 82.7, 99.6, 104.3, 104.3 | 310 tok/s |
| b12125 | on | 72.8, 97.0, 89.8, 89.8 | 277 tok/s |

What it says:

- **MTP still doubles the speed of one answer on b13056** (70 to 143 tokens per second), about as on b12125.
- **It costs less memory on b13056**: about 0.64 GB with one slot and 0.68 GB with four, against 1.0 GB and 2.4 GB on
  b12125, measured the same day. The per-person cost of b12125 (about 0.5 GB) is gone. The term for the fit formula has to
  be taken from b13056, for this model and context.
- With four answering at once MTP gains less: 310 against 236 tokens per second in all, and the four do not get the same
  speed.
- The 8-bit cache saves 0.87 GB here, costs a few per cent of speed with MTP on, and keeps the same acceptance.
- The start line `creating MTP draft context against the target model '<path>'` is unchanged, and the agent's filter drops
  it (checked on real output, `docs/engine-update-notes.md`, section 7).

Still not measured: another context size; the same in the AppContainer; a model without NextN layers.
