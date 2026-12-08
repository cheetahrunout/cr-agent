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
