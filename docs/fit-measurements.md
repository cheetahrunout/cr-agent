# The pre-load check against the real engine

Measured on the RTX 5090 (32,607 MiB, driver 610.88) with llama.cpp b12125, at low integrity, reading the models in place. "Measured" is the rise in `nvidia-smi` memory used, 1.5 s after the engine reported healthy. "Estimate" is what the check holds against free memory: `fit.For` plus the 512 MiB reserve. To repeat it:

    CRAGENT_TEST_FIT=<model folder> CRAGENT_ENGINE_DIR=<engine> go test -v -run TestFitAgainstTheRealEngine ./internal/supervisor

| Model | Layers | Context | Weights + KV + compute + reserve (MiB) | Estimate (MiB) | Measured (MiB) | Ratio |
|---|---|---|---|---|---|---|
| Qwen3.8-27B-UD-Q5_K_XL (`qwen35`) | all | 32768 | 18437 + 2048 + 741 + 512 | 21738 | 20993 | 1.035 |
| Qwen3.8-27B-UD-Q5_K_XL (`qwen35`) | all | 8192 | 18437 + 512 + 741 + 512 | 20202 | 19428 | 1.040 |
| Qwen3.6Q4_K_XL (`qwen35`) | all | 32768 | 16386 + 2048 + 741 + 512 | 19687 | 19015 | 1.035 |
| Qwen3.6Q6_K (`qwen35moe`) | 30 | 16384 | 20070 + 256 + 741 + 512 | 21579 | 21183 | 1.019 |
| Qwen3.6Q6_K (`qwen35moe`) | 20 | 8192 | 13393 + 80 + 741 + 512 | 14726 | 14292 | 1.030 |

Before this change the first row estimated 28010 MiB, a ratio of 1.33, and refused a model that fits.

## Measured again on b13056 (2026-12-08)

The engine moved to llama.cpp b13056 (CUDA 13.5). Same card, driver 621.14, low integrity, the models read in place, the
agent's flags (`--fit off`, `-fa on`, f16 cache, 8 threads, 1 slot). Each case was loaded once on each tag the same day;
`TestFitAgainstTheRealEngine` also passed on b13056 with the same ratios. Speed is a 200-token answer at temperature 0,
three runs (500 tokens for Qwen4).

| Model | Layers | Context | Estimate (MiB) | Measured b12125 | Measured b13056 | Ratio b13056 | Tokens/s b12125 | Tokens/s b13056 |
|---|---|---|---|---|---|---|---|---|
| Qwen3.8-27B-UD-Q5_K_XL (`qwen35`) | all | 32768 | 21738 | 20987 | 20988 | 1.036 | 65.9, 67.2, 67.3 | 67.5, 68.2, 67.8 |
| Qwen3.8-27B-UD-Q5_K_XL (`qwen35`) | all | 8192 | 20202 | 19427 | 19441 | 1.039 | 66.5, 67.3, 67.2 | 67.8, 69.7, 69.7 |
| Qwen3.6Q4_K_XL (`qwen35`) | all | 32768 | 19687 | 19005 | 19006 | 1.036 | 73.4, 73.8, 73.7 | 76.0, 76.8, 76.7 |
| Qwen3.6Q6_K (`qwen35moe`) | 30 | 16384 | 21579 | 21179 | 21180 | 1.019 | 24.0, 55.6, 56.3 | 55.6, 58.6, 59.0 |
| Qwen3.6Q6_K (`qwen35moe`) | 20 | 8192 | 14726 | 14291 | 14292 | 1.030 | 28.9, 32.1, 31.8 | 31.4, 33.3, 33.4 |
| Qwen4-35B-A3B UD-Q4_K_XL, 2 parts (`qwen4exp`) | all | 8192 | 24719 | does not load | 23645 | 1.045 | | 183.5, 195.1, 195.7 |
| SmolLM2 360M Q8_0 (`llama`) | all | 4096 | 1390 | 1049 | 1049 | 1.325 | | |

**The fit check's numbers still hold on b13056**: every ratio of the calibrated models is within its tolerance (0.95 to
1.15) and the memory is the same as on b12125 to within 15 MiB. Qwen4 at 1.045 is new: its estimate counts block 40, whose
30 tensors the engine ignores ("model has unused tensor blk.40…"): 566 MiB, exactly the gap between the estimate's weights
(23,290 MiB) and the engine's `CUDA0 model buffer` (22,724 MiB). It leaves out the 11 GB n-gram
table, which the engine keeps on disk (`CPU_Mapped`, lazy read), as `fit.OnDisk` says. SmolLM2 is over by a third, as
before: the compute term is sized for a large vocabulary and does not matter at that size. The 24.0 tokens per second is
the first answer after a cold start.

Checked again at b13056 from its source: `llm_arch_is_recurrent` is unchanged (`mamba`, `mamba2`, `rwkv6`, `rwkv6qwen2`,
`rwkv7`, `arwkv7`). `llm_arch_is_hybrid` has three architectures that are new since b12125, `zaya1`, `kimi-k31` and
`raon1`; the check has no interval for them, so it counts a cache for every block (too high, never too low).
`create_memory`, the intervals and the SWA layouts were not read again.

## Why it was too high

These models did not reach the unknown-layout fallback. Their header states `head_count_kv` 4 and `key_length` 256, and the check gave every one of the 65 blocks a KV cache of that size. They are hybrid models: in llama.cpp only every 4th block has attention and a KV cache (`full_attention_interval`, default 4, in `src/models/qwen35.cpp`), and the rest use linear attention, with no cache that grows with the context. That was 6272 MiB too much at 32768.

## The layout rules now

All from the source of b12125 (commit 7d516e25e), the pin when this was written; see the b13056 section below for what was checked again:

- Per block: `n_head_kv(il) × (key_length + value_length) × bytes per value × tokens`, for any architecture, as `llama_kv_cache` sizes it. A missing `key_length` or `head_count_kv` takes llama.cpp's own default.
- A block holds no cache if the file's `attention.recurrent_layers` or `full_attention_interval` says so, if its `head_count_kv` is 0, or by the default interval of `qwen35`, `qwen35moe`, `qwen3next`, `qwen4exp` (4) and `minimax-01` (8).
- No cache that grows with the context: what `create_memory` gives no memory (the `bert` family, `wavtokenizer-dec`, `gemma-embedding`, `dream`, `llada`, `rnd1`, `clef`) and `llm_arch_is_recurrent` (`mamba`, `rwkv`).
- Sliding-window blocks hold `n_swa + n_ubatch` cells, padded, by the file's pattern or the default of `load_swa_pattern`. If neither says which blocks, every block counts as full: a little over, never far under.
- The 20 % fallback is only for a header with neither head counts nor a way to derive them.

Only the two hybrid architectures above were measured. The other rules come from reading the source.

## What the check does with an estimate

A confident estimate that does not fit is refused. An estimate on the fallback does not refuse: the agent logs it and lets the engine try.

A real out-of-memory load ends as an engine error with `insufficient_vram`, the code of the pre-load check, in 6.7 s (Qwen3.6Q6_K with the job's memory capped at 2 GiB: exit code 1, `cudaMalloc failed: out of memory`, and the GPU back at rest).

**A full GPU does not cause that on this driver.** With another engine holding 21 GB, Qwen3.6Q6_K (28 GB) still loaded, in 41 s against about 10 s, far past the card's 32,607 MiB: the driver spills to system memory. So a load the check lets through can succeed and run slowly, not fail. The job's memory cap (RAM minus 4 GiB) is then what bounds it. Speed in that state was not measured. On other drivers or settings this may fail instead.

## Long contexts and Qwen4's lightning indexer (2026-12-09, agent 0.2.10)

The owner found the context stuck at 262,144 and the check too low for Qwen4-35B-A3B. Measured on b13056 with Qwen4-35B-A3B
UD-Q4_K_XL (2 parts, read in place), all on the RTX 5090, `-np 1 -no-kvu -fa on --fit off`, the agent's other flags, the
engine's own buffer sizes from its log (`-lv 4`) and the card's rise over idle (1,280 to 1,294 MiB) 2 s after it was ready:

| Cache | Context | Main KV | Indexer cache | Recurrent | Compute (CUDA0) | Buffers | Card | Estimate + reserve |
|---|---|---|---|---|---|---|---|---|
| f16 | 262,144 | 5,120 | 1,280 | 63 | 544 | 29,731 | 30,228 | 30,970 (1.025) |
| q8_0 | 262,144 | 2,720 | 680 | 63 | 1,072 | 27,259 | 27,763 | 28,482 (1.026) |
| q8_0 | 524,288 | 5,440 | 1,360 | 63 | 2,072 | 31,659 | 30,237 (spilled) | 32,906: refused on this card |
| f16 | 1,048,576 | 20,480 | 5,120 | 63 | 2,014 | 50,401 | spilled (the coordinator's run) | 51,706: refused |

Buffers is the model's 22,724 MiB plus the columns; the estimate counts 23,290 MiB of weights (its draft block, 566 MiB, which
the engine leaves unused without drafting). At 524,288 tokens with q8_0 the buffers are larger than the card's free memory:
Windows put the rest in shared system memory, so the card's rise is lower than the buffers and the load "worked" far too
slowly. The new check refuses it.

What the check got wrong before (the owner's agent logged need 24,004 MiB for a load the engine took 30 GB for):

- **The indexer cache was not counted.** b13056 gives qwen4exp (and kimi-k31) a `llama_memory_hybrid_idx`: beside the KV
  cache, a K-only cache of one head of `attention.indexer.key_length` values, twice that when the model pools keys
  (`attention.compress_ratios`, qwen4exp's raw and pooled key side by side), on each attention block, in the `-ctk` type:
  10 × 256 × 2 B × 262,144 = 1,280 MiB with f16, and 680 MiB with q8_0 (measured: it follows the cache type).
  `fit.IndexerBytes`.
- **The draft block's cache was counted.** The 41st block of Qwen4 is its draft layer, flagged as attention in
  `recurrent_layers`; b13056's filters for hybrid models leave it out of the main context (`il < n_layer()`), so the main KV
  is 10 blocks, 5,120 MiB at 262,144 with f16 (it was 5,632). Drafting ahead's own context counts it, with its indexer
  (`fit.DraftBytes`).
- **The compute buffer grows with the context.** It is now 256 MiB plus the larger of the output term (512 × n_vocab × 4 B)
  and n_ubatch × 2 B per token of context, twice that with an indexer and twice again with a q8_0 cache: 768, 1,280, 2,304
  and 2,304 MiB for the four rows, against 544, 1,072, 2,072 and 2,014 measured. The models of the table above are
  unchanged: their contexts are small enough that the output term wins (`TestFitAgainstTheRealEngine` gave the same ratios
  on 2026-12-09).
- The recurrent state (63 MiB) is not counted; the estimate stays above the engine's buffers by 657 to 739 MiB.

`TestQwen4AgainstTheEngine` (`internal/fit`) holds these numbers. The context cap is now min(n_ctx_train, 1,048,576) for
llama.cpp, so this check is what stops a context that does not fit.
