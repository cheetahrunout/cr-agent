# Engine update notes: from b12125 to a llama.cpp with Qwen4 (ruling B87)

Step 4 of the hub's plan (`docs/next-plan.md` in the hub repository), task 1. Written on 2026-12-08 for the test on the owner's
PC (task 2), which comes before `engine.lock` changes. Nothing here was downloaded or run: the facts come from GitHub's API,
the llama.cpp source at each tag (raw.githubusercontent.com), NVIDIA's documentation, and `--help` of the pinned b12125.

Each fact is marked **verified** with where it was read, or **not found**.

## 1. The first release with Qwen4

- **Verified.** Commit `74e7f44650e264c311e777cd894e24f9847dc050`, "model: qwen4 (#33626)", committed 2026-12-03 18:18:55 UTC.
  <https://api.github.com/repos/ggml-org/llama.cpp/commits/74e7f44>
- **Verified.** The first release tag that contains it is **b12969** (published 2026-12-03 19:27 UTC): its target is that commit
  itself (`compare/74e7f44...b12969` answers `identical`). The release before it, b12966, is 3 commits behind (`behind`).
  b12967 and b12968 do not exist as tags. <https://api.github.com/repos/ggml-org/llama.cpp/compare/74e7f44650e264c311e777cd894e24f9847dc050...b12969>
- **Verified.** The pre-tokenizer name the Qwen4 files carry, `qwen4`, is in the pre-tokenizer chain of `src/llama-vocab.cpp` at
  b12969 and at b13056, and not at b12125 (read with the same rule as `tools/genarchs`: 98 names at b12125, 103 at b12969 and
  b13056). New at b13056 compared with b12125: `domyn-edge`, `inkling2`, `qwen4`, `raon`, `zonos3`; none removed.
  <https://raw.githubusercontent.com/ggml-org/llama.cpp/b13056/src/llama-vocab.cpp>
- **Verified.** The architecture `qwen4exp` is in `LLM_ARCH_NAMES` at both b12125 and b13056. At b13056 there are 184
  architectures, 16 more than b12125's 168, none removed.
- **Verified.** The tokenizers for which the engine reads `tokenizer.ggml.pre` are unchanged at b13056 (`gpt2`, `hybriddna`,
  `whitespace`; `gemma4` sets its own). The agent's `bpeTokenizers` in `internal/enginelock/enginelock.go` matches.
- Seen along the way, **verified**: changes after #33626 touch the Qwen4-Exp graph again, for example "simplify the Qwen4-Exp
  PLE conv graph" (#33380), listed in the notes of the curated release v1.1.1. So a release only just past b12969 is not
  necessarily the best one for Qwen4; task 2 decides.

## 2. The newest release and its Windows CUDA files

- **Verified.** The newest `b` release on 2026-12-08 is **b13056** (published 2026-12-07 21:54 UTC, target
  `d7e1e799b8d5c0c510b6656e079df62fe4f889ac`), 87 commits past 74e7f44. <https://api.github.com/repos/ggml-org/llama.cpp/releases?per_page=100>
- **Verified.** Its Windows x64 CUDA files are `llama-b13056-bin-win-cuda-13.5-x64.zip` (235,317,502 bytes, GitHub digest
  sha256:f9d68ac70fadcd7e03b9e2aad43d40c1137050e204683af09d655c94f102da23) and `cudart-llama-bin-win-cuda-13.5-x64.zip`
  (426,314,199 bytes, sha256:c2bf4cc202bfbaaa7a0b75f5082457c3811326947bb216059b72839d844e9cba). A CUDA 12.4 pair is also
  published; there is no 13.4 build. The digests are GitHub's, read from the API: the hashes for `engine.lock` must be
  computed again from the downloaded files on the day of the build.
- **Verified.** The cudart zip has the same name and digest at b12969 and at b13056: the CUDA 13.5 runtime did not change between them.
- **Verified.** GitHub's "latest release" is not a `b` tag: it is **v1.1.1** (published 2026-12-04 08:21 UTC), a curated
  release whose only asset is `nightly-tag.txt`, which names **b12977**. v1.1.1's notes list Qwen4-35B-A3B (#33626). b12977
  has the same Windows CUDA 13.5 file names. `engine.lock` accepts only `b` tags (`^b\d{3,6}$`); b12977 is a candidate
  with written release notes, b13056 the newest. <https://api.github.com/repos/ggml-org/llama.cpp/releases/latest>
- **Verified.** The Windows CUDA build is made with `GGML_NATIVE=OFF` and no explicit architectures, so for CUDA 13.x
  ggml-cuda carries machine code for 86 (RTX 30), 89 (RTX 40), 120a (RTX 50), 103 and 121a, and only PTX for 75 (RTX 20),
  80 (A100) and 90 (H100). A card of the second group runs PTX compiled by the driver on first use, which needs a driver that
  knows CUDA 13.5's PTX (see 3). <https://raw.githubusercontent.com/ggml-org/llama.cpp/b13056/ggml/src/ggml-cuda/CMakeLists.txt>,
  <https://raw.githubusercontent.com/ggml-org/llama.cpp/b13056/.github/workflows/release.yml>

## 3. The NVIDIA driver the CUDA 13.5 runtime needs on Windows

- **Verified.** NVIDIA maps CUDA 13.5 to the **R620** driver branch (CUDA 13.4 to R615) and says "CUDA 13.5 new features and
  newly enabled platforms require an R620 or later driver". <https://docs.nvidia.com/cuda/cuda-toolkit-release-notes/index.html>
- **Verified.** Under minor version compatibility, an application built with any CUDA 13.x toolkit runs on a driver **>= 580**,
  with limits: "Applications that compile device code to PTX will not work on older drivers", and features that need a newer
  driver fail with `cudaErrorCallRequiresNewerDriver`. The table has no separate Windows column for 13.x.
  <https://docs.nvidia.com/deploy/cuda-compatibility/620/minor-version-compatibility.html>
- **Not found.** An exact minimum Windows driver build number for CUDA 13.5 (such as 620.xx). The release notes no longer give
  Windows numbers for 13.x, and the Windows driver is no longer bundled with the toolkit since 13.0.
- What follows from the two verified facts, to be checked in the test: on an RTX 30, 40 or 50 card a driver of 580 or newer
  should run the 13.5 build (machine code, no PTX); on an RTX 20 or a data-centre card of the PTX group it needs an R620
  driver. The hub's warning should therefore use 580 as the floor for everyone and say R620 for a card of the PTX group,
  unless the test shows more is needed. The pinned b12125 (CUDA 13.4) has the same 580 floor, so on RTX 30/40/50 no host
  that works today should be cut off.

## 4. What changed for the agent between b12125 and b13056

Read from the source at both tags, not from a running engine.

### The flags the agent passes (`internal/supervisor/settings.go`, `BuildArgs`)

- **Verified.** Every flag still exists at b13056 with the same spelling: `-m`, `--alias`, `--host`, `--port`, `--api-key`,
  `--jinja`, `--no-webui`, `--no-slots`, `--cors-origins`, `--no-cors-credentials`, `--reasoning-format` (value `deepseek`
  still listed), `--fit` (`on|off`), `-c`, `-ngl`, `-t`, `-ctk`, `-ctv`, `-fa`, `-np`, `-no-kvu`, `--n-cpu-moe`,
  `--chat-template`. <https://raw.githubusercontent.com/ggml-org/llama.cpp/b13056/common/arg.cpp>
  b12125's own `--help` lists the same (run on this PC).
- **Verified.** The built-in chat template names (`src/llama-chat.cpp`, 54 names) are the same at both tags, so
  `protocol.BuiltinTemplates` needs no change.
- **Verified.** Flags removed: `-dt` / `--defrag-thold` (deprecated, the agent does not pass it). Flags added:
  `--allow-unauthenticated-tools`, `--media-allow-private-urls`, `--ui-agent`, `--ui-mcp-proxy-allow-private-urls`,
  `--moe-cache-cpu-share`, `--shard` / `--ple` (extra GGUF shards from any path), `--tts-speaker-text`. All are off unless
  given, and each also has an `LLAMA_ARG_*` variable, which the engine's environment allow-list already keeps out.
- **Verified** in v1.1.1's notes: "answer a list of CORS origins with the origin that asked" (#33602). The agent passes one
  origin, so no change is expected; the test checks the engine still refuses another origin.

### The log lines `engine.lock`'s `stderr_allow` matches

- **Verified.** `common/log.cpp` is identical at b12125 and b13056, and the server's `SRV_INF`/`SRV_ERR` macros
  (`"srv  %12.*s: "` with the function name cut to 12 characters) are unchanged.
- **Verified.** The lines are written by the same functions at both tags: `listening on %s` in `server_on_listening`, `model
  loaded` and `exiting due to model loading error` in `server_run_instance`, `failed to load model, '%s'` in `load_model`,
  `failed to load model '%s'` in `common_init_from_params`, `error loading model:` in `llama_model_load`,
  `failed to initialize the context:` in `llama_init_from_model`, `invalid magic characters` in `gguf.cpp`, `cudaMalloc failed`
  in `ggml_backend_cuda_buffer_type_alloc_buffer`, `failed to allocate %s buffer of size` in `ggml-backend.cpp` and
  `ggml-alloc.c`, and `CUDA error`. So the five patterns should still match; the test confirms it on real output.
- **Verified.** `unknown pre-tokenizer type: '%s'` is still the engine's line for an unknown name. It is thrown in
  `llama_model_load` and logged there as `llama_model_load: error loading model: error loading model vocabulary: ...`, which
  the third pattern lets through (the line in gc-s-mm2's log).

### Other places in the agent that name b12125

`internal/fit/fit.go` (lazy tables, architectures without KV cache, full-attention intervals, SWA layouts),
`internal/protocol/decode.go` (`BuiltinTemplates`), `internal/enginelock/enginelock.go` (`bpeTokenizers`),
`internal/enginelock/enginelock_test.go` (tag and `win-cuda-13.4-x64`), `internal/release/reltest`, `installer/cr-agent.iss`
(comment) and `scripts/dryrun.ps1`. `scripts/build-installer.ps1` derives `cuda13` from `engine.lock`'s `backend`, which
becomes `cuda-13.5`. The fit tables were not compared between the tags here: that is part of the test.

## 5. The test on the owner's PC (task 2, asked first)

One scratch folder, nothing installed, the installed agent left as it is. Record everything in the files named.

1. **Pick the tag.** b13056 unless a newer `b` tag exists that day; write the tag and its target commit down. Check it still
   contains 74e7f44: `curl -s https://api.github.com/repos/ggml-org/llama.cpp/compare/74e7f44...<tag>` must say `ahead` or
   `identical`.
2. **Driver.** Record `nvidia-smi --query-gpu=name,driver_version,pci.bus_id --format=csv` and the card's compute capability.
3. **Fetch** into a new folder, e.g. `C:\scratch\engine-<tag>`:
   `llama-<tag>-bin-win-cuda-13.5-x64.zip` and `cudart-llama-bin-win-cuda-13.5-x64.zip` from
   `https://github.com/ggml-org/llama.cpp/releases/download/<tag>/`. Record `Get-FileHash -Algorithm SHA256` of both and compare
   with GitHub's digests above (for b13056). Unpack both into one folder.
4. **Version and flags.** `llama-server.exe --version` (record the build and commit) and `llama-server.exe --help`; check
   every flag in section 4 is listed.
5. **Generate the lists** for the tag, without touching the repository: copy `engine.lock` to the scratch folder, set its
   `llama_tag` to the tag there, and run from the agent's checkout
   `go run ./tools/genarchs -lock <scratch>\engine.lock -out <scratch>\archs.txt -pre-out <scratch>\pre.txt`.
   `pre.txt` must list `qwen4` and `qwen35`; `archs.txt` must list `qwen4exp`. Check the strings are in the engine:
   each name of `pre.txt` must appear in `llama.dll` (some only as the end of a longer string, as `qwen2` and `tekken` do in
   b12125).
6. **The sandbox table.** Run the steps of `docs/engine-sandbox.md` with the new folder as the engine, in the AppContainer,
   and fill a new column for the tag. In particular: the CUDA check passes, and nothing falls back to the CPU.
7. **Qwen4.** With the smallest quant the owner has, `unsloth/Qwen4-35B-A3B-GGUF` UD-Q3_K_XL (31 GB), start `llama-server`
   with the agent's flags (`BuildArgs`, `-c 8192 -ngl 999 -fa on -ctk f16 -ctv f16 -np 1 -no-kvu --fit off`) in the sandbox.
   Record: the time to `model loaded`, VRAM from `nvidia-smi`, tokens per second for a 500-token answer, and that the chat
   template works (a two-turn chat, one tool call if the hub uses tools).
8. **The models used today**, each loaded once as in step 7 on both b12125 and the new tag: record VRAM and speed in
   `docs/fit-measurements.md`, so the fit check's calibration (B6) can be compared.
9. **The log filter.** Save the engine's whole stderr of steps 7 and 8 and of one forced failure of each kind (a file cut
   short, a context that does not fit, a model with an unknown pre-tokenizer on the new tag if one is at hand). Run each line
   through the patterns of `engine.lock`: every line the agent needs passes, no line with a prompt does
   (`TestStderrAllowList` shows the kinds).
10. **Sharing.** Four people at once with `-np 4`, as in `docs/parallel-measurements.md`; record the numbers.
11. **The RAM check (B78).** Repeat the measurement of the table the engine reads from disk for the model it was made for, and
    check `fit.lazyTables` still holds on the new tag.
12. **Two cards**, if a PC with two different cards is at hand: `gpu_select` 1 with the agent built from this tree must use the
    card nvidia-smi calls 1 (`CUDA_DEVICE_ORDER=PCI_BUS_ID`); record which card's memory grows.
13. Write the results into `docs/engine-sandbox.md`, `docs/fit-measurements.md` and `docs/parallel-measurements.md`, and the
    chosen tag, hashes and driver floor here. Only then change `engine.lock` (tag, commit, `backend: cuda-13.5`, both archive
    names and hashes, patterns if the log changed), regenerate both lists with `go run ./tools/genarchs`, and update the tests
    that name b12125 or CUDA 13.4.

## 6. First results on the owner's PC (2026-12-08)

RTX 5090 32 GB, driver 621.14, Windows 11. Started directly, not through the agent and not in the sandbox, so steps 6 and 8
to 13 above are still to do. The new build is unpacked in `C:\Users\Admin\Desktop\AI\engine\b13056`.

- **Step 3, done.** Both b13056 archives downloaded; their SHA-256 match the digests in section 2
  (`f9d68ac7…02da23` and `c2bf4cc2…4e9cba`). `llama-server.exe --version`: `1.1.1-dev (build 13056, commit d7e1e799b)`.
- **Step 7, done outside the sandbox**, with the owner's own file `unsloth/Qwen4-35B-A3B-GGUF` UD-Q4_K_XL (two parts,
  33.7 GB, commit `85a51187d937`), flags `-c 8192 -fa on -ctk f16 -ctv f16 -np 1 -no-kvu --fit on --jinja`:

  | Engine | Result |
  | --- | --- |
  | b12125 | does not start: `error loading model vocabulary: unknown pre-tokenizer type: 'qwen4'`, the line from the host's log |
  | b13056 | loaded in 10.6 s, 23.6 GB of graphics memory, 175 tokens per second; a two-turn chat answers; a tool call ends with `finish_reason: tool_calls` and well-formed arguments |

- The two log lines the agent waits for are unchanged in form on b13056:
  `I srv  server_run_i: model loaded` and `I srv  server_on_li: listening on http://127.0.0.1:<port>`.
- `--fit on` was used here because the file is larger than the card; the agent passes `--fit off` and its own split, which
  step 7 in the sandbox must repeat.
