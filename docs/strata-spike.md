# Strata, stage 0: the trial on the owner's PC

The trial of `docs/next-plan.md` step 6, "Stage 0", run on 2026-12-08 on the owner's PC: Windows 11 Pro 10.0.26300, RTX 5090
32 GB, driver 621.14, Ryzen 7 9800X3D, 62 GB RAM, the user in the Administrators group running unelevated. Everything lived in
`C:\Users\Admin\Desktop\AI\strata-trial`. Nothing was installed, and no PATH, registry, service, task or shortcut was changed.
The agent (`cragent`) was not running at any check and was not touched.

Each claim carries one of three marks: **[measured]** (seen on this PC today), **[source]** (read in Strata's code or docs, release
0.2.29), **[not checked]**.

## Verdict

**Go, with one change to how the agent starts Strata.** Strata's released files start with fetching off, stay on 127.0.0.1, run
inside the agent's AppContainer with CUDA, serve through a bridge on the agent's Unix socket, die cleanly with the job, leave no
prompt text on disk, and were faster than llama.cpp b13056 in both memory cases. The one thing that does not work as the plan
assumed: Strata's server, at its first line, rewrites its own token's default DACL, which in an AppContainer locks it out of its
own pipes, so it cannot start its engine. The launcher fixes that from outside by giving the server a token it may not change; no
Strata file is touched (section D).

## A. Hashes and Defender

- Release `v0.2.29` (published 2026-12-08 06:29 UTC, the latest; 0.2.28 was the plan's) **[measured]**. Downloaded from
  `github.com/Niko1221/Strata/releases/download/v0.2.29/` only, no installer, no `install.ps1`:
  - `strata-control-0.1.77-windows-x86_64.zip`, 63,651,130 bytes, SHA-256
    `3326137c8e8a575a9fba5e82ba214d36337b2c662e208d807297f619120aab12`;
  - `strata-q4-lite-0.1.77-windows-x86_64-cuda-cuda13.tar.gz`, 694,765,674 bytes, SHA-256
    `01fadbf3d2e33d00c9a1be936c80a99563525a59e82b1d6fd6141341fc52b808`.

  Both equal the `digest` of GitHub's release API, the release's `SHA256SUMS.txt` and the signed feed `strata-feed.json`
  **[measured]**. The engine's `engine-component.json` lists all 12 files with SHA-256: all 12 match **[measured]**. Its ed25519
  signature was not verified by me **[not checked]**; Strata's own start checks the hashes and that signature whenever the run
  config names the engine as `component:...` **[source]** (`strata_control/engine_component.py`, `expand`).
- Neither archive holds a link, an absolute path or `..` **[measured]**.
- Models, from `huggingface.co/strata-engine/Qwen4-35B-A3B-Strata` at commit `be0314cb8e869650794a139c336a62af475ec561`
  **[measured]**: `Qwen4-35B-A3B-Compact.strata` (11,489,329,152 bytes, `57bd0ebb…4829`), `Qwen4-35B-A3B-PLE-Q4.gguf` (the
  "small-model file" of the plan is this PLE n-gram table: 11,520,226,288 bytes, `2d98fe1c…2c60`), the MTP pack (the repo file
  `Qwen4-35B-A3B-MTP-ptq-e45bb9529f2e.strata`, saved under Strata's local name `Qwen4-35B-A3B-MTP.strata`, 375,226,368 bytes,
  `33251c4b…2248`) and the four tokenizer files. Every hash equals Hugging Face's LFS oid and Control's own pins
  (`strata_control/qwen4_family.py`, `FILES`, `TOKENIZER_FILES`) **[measured]**. One inconsistency: the repo's own
  `SHA256SUMS.txt` still gives `Qwen4-35B-A3B-MTP.strata` the hash of the older MTP file (`a88c15d2…`), which is what that name
  holds on Hugging Face; Control pins the newer `-ptq-` file **[measured]**.
- Microsoft Defender (signatures 1.463.660.0), `-ScanType 3` on the unpacked Control, the engine, the archives and the model
  folder: no threats **[measured]**. No exclusion was added.
- After all runs the three model files and both engine programs hash the same as before **[measured]**.

## B. Outside the sandbox

**What the archives hold.** Control: its own CPython 3.12.15 and 26 pinned packages, `serve\server.py`, `setup.py`,
`strata_control\` (64 MB packed, 207 MB unpacked) **[measured]**. The engine package: `strata.exe` (the GGUF engine),
`strata-q4-lite.exe` (the host for `.strata` packs), `strata-vision.exe`, cuBLAS 13 and the VC runtime (1.1 GB unpacked); the CUDA
runtime is linked in **[measured]**. By their import tables `strata-q4-lite.exe` links `kernel32`, `msvcp140`, `vcruntime140`
and the CRT, and nothing for networking (`ws2_32`, `wininet`, `winhttp` absent); it imports `VirtualLock` and
`SetProcessWorkingSetSizeEx`. `strata.exe` also imports `AdjustTokenPrivileges` **[measured]**.

**The run config.** Strata's own setup wrote it once, with every folder pointed into the scratch folder (`STRATA_HOME`,
`APPDATA`, `LOCALAPPDATA`, `USERPROFILE`, `TEMP`, `STRATA_COMPONENTS_DIR`, `STRATA_RUNTIME_DIR`, `STRATA_STATE_DIR`,
`STRATA_PROFILE_DIR`, `STRATA_INSTALL_DIR`, `STRATA_DATA_DIR`, `STRATA_TUNE_DIR`, `STRATA_TIMESKIP_DIR`, `STRATA_SETTINGS_FILE`,
`CUDA_CACHE_PATH`) and `STRATA_NO_ACQUIRE=1`, `STRATA_UPDATE_CHECK=0`, `STRATA_OFFLINE=1`, `HF_HUB_OFFLINE=1` from the first run
**[measured]**:

- Setup stops at "Python packages" with exit 5 unless `STRATA_CONTROL_INSTALL=1` is set (it would run pip, which
  `STRATA_NO_ACQUIRE` refuses). With it, and `--gguf-dir` naming the downloaded pack, it hashed the 23 GB, converted the
  tokenizer and wrote `strata-qwen4-35b-a3b-compact.json` without fetching anything **[measured]**.
- Setup wrote outside its install folder only inside the scratch folder, but also into the Control folder itself
  (`control\marks\*.done`, 239 `__pycache__` files) and `components\.updates\update.lock` **[measured]**. It started `nvidia-smi`
  three times and PowerShell three times **[measured]**.

**The server, started directly** (`python serve\server.py --engine strata --config ... --host 127.0.0.1 --offline`), watched for
30 minutes (10:28:40 to 10:58:45), with the API tests and 200 requests inside that window **[measured]**:

- Processes: Python's server; at start it ran PowerShell once (a `Win32_VideoController` query), `nvidia-smi` twice and
  `strata-q4-lite.exe --features`; then the engine, `strata-q4-lite.exe --serve`, as its child, each with a `conhost.exe`. After
  start it started nothing more **[measured]**.
- The engine command line serve built: `--serve --model ... --ple-gguf ... --max-ctx 32768 --kv int8 --mtp ...MTP.strata --spec 2
  --vram-reserve 1536 --ram-reserve-mib 12607 --parallel 16` **[measured]**. With no `--parallel` given it chose 16 slots ("what
  this card holds at 32K context") **[measured]**.
- Ports: the server listened on 127.0.0.1:8095 only. The engine never held a socket of any kind **[measured]**.
- Ready: the engine started at 10:28:42.9 and the port opened at 10:29:01.8, 19 s, with an empty CUDA cache **[measured]**.
- Writes, all inside the scratch folder: `home\AppData\Local\Strata\procs\<pid>.json` (the engine's full command line, left
  behind after a kill), `home\runtime\.activity.lock`, the engine log at the config's `log` path, 154 MB of CUDA JIT cache in
  `CUDA_CACHE_PATH` (45 files), Python `__pycache__` in the Control folder, and PowerShell's startup-profile file under the
  redirected `LOCALAPPDATA` **[measured]**. A sweep of every file under `C:\Users\Admin` (outside `Desktop\AI`), `C:\ProgramData`
  and `C:\Users\Public` changed since setup began found nothing of Strata's, Python's or CUDA's; what changed belonged to Chrome,
  Discord, Spotify, Epic, NordVPN, the NVIDIA app and Windows **[measured]**. This was a comparison of modification and creation
  times, not a trace: Process Monitor is not on this PC **[measured]**.
- Network: a sampler read the TCP (v4 and v6) and UDP tables every 100 ms (17,723 samples) for every process whose program lies in
  the scratch folder and every child of one. In the whole setup and 30-minute window: 231 rows, all on 127.0.0.1, no UDP row, no
  IPv6 row, no remote address **[measured]**. How sure: high for any TCP connection that lasts 100 ms or more, which includes a
  connection attempt to an unreachable host (Windows retries a SYN for about 21 s); a connection opened and closed inside 100 ms
  could be missed, and a name lookup goes through Windows' DNS Client service, not the process, so it would not show. The firewall
  log and the DNS cache both need elevation, so neither was used **[measured]**. The code agrees: the server's outbound paths are
  image URLs (refused under `--offline`) and MCP tool servers (none configured) **[source]** (`serve/server.py` `download`,
  `serve/mcp.py`); the engine has no network imports (above).

## C. The API, plain HTTP on 127.0.0.1

Run once outside the sandbox (16 slots) and again inside it through the bridge (2 slots); the results were the same **[measured]**.

- `/health` answers 200 without a key, and so does `/` (Strata's web chat page). `/v1/models`, `/props`, `/metrics`, `/slots` and
  `/v1/telemetry` answer 401 without the key or with a wrong one **[measured]**.
- A stream ends with `finish_reason: stop`, then a chunk with empty `choices` and `usage` (`prompt_tokens`, `completion_tokens`,
  `cached_tokens`, `reasoning_tokens`), then `[DONE]`; chunks also carry llama.cpp-style `timings` **[measured]**.
- Tool call: non-streamed, `content: null`, one `tool_calls` entry (`get_weather`, `{"city":"Utrecht","unit":"c"}`) and
  **`finish_reason: tool_calls`**; streamed, the call arrives in `tool_calls` deltas and the stream ends with `finish_reason:
  tool_calls`. The second turn with the tool's result answers 200 **[measured]**. In the 400 stability requests, 45 of 52 tool
  requests ended in `tool_calls` and the rest answered in text at temperature 0.7 **[measured]**.
- `response_format`: `json_object` and a strict `json_schema` both gave valid JSON that matched (2 of 2) **[measured]**. It is a
  prompt plus a check, not a grammar **[source]**.
- Over the context: a 40,039-token prompt against 32,768 is refused with 400 in 0.02 to 0.04 s ("requests are never truncated");
  a 27,039-token prompt is answered (prompt at 8,151 t/s) **[measured]**.
- Cancel: the client closes after 40 tokens of a long answer; GPU use falls from 92 to 98 % to 0 or 1 % within 0.2 s outside and
  0.3 s through the bridge, which is the resolution of `nvidia-smi`'s sampling **[measured]**.
- Wrong or missing key: 401 **[measured]**.
- Two requests at once with `--parallel 2`: both stream from the start and each makes 300 tokens in 4.3 s (about 70 t/s each,
  140 together); the same with 16 slots took 4.0 s **[measured]**.
- MTP drafting shows only with one slot: `draft_n` was 408 to 424 per 500 tokens with `--parallel 1` and 0 with 2 or 16 slots
  **[measured]**; why was not read **[not checked]**.
- With pictures off, a request with an image (file URL, plain local path or http URL) is refused with 400 before anything is read
  **[measured]**. With pictures on, the server reads local paths and fetches http URLs unless `--offline` **[source]**.

## D. The sandbox

The probe (`strata-trial\probe\acrun`) copies the agent's start from `internal/supervisor/proc_windows.go` and
`sandbox_windows.go`: an AppContainer with no capabilities, a Job Object with `KILL_ON_JOB_CLOSE`, `DIE_ON_UNHANDLED_EXCEPTION`,
every UI limit and an optional memory cap, a private desktop, stdin from NUL, the agent's environment allowlist, and read access
for ALL APPLICATION PACKAGES on the scratch subfolders (`control`, `components`, `models`, `data`, `sandbox`, `probe\bin`), as the
agent grants a model folder. Unlike the agent it takes the process limit as a flag and can start two programs in one job.

1. **Python runs in the AppContainer, passed** **[measured]**. Strata's Python 3.12 starts, imports numpy, jinja2, psutil and
   `serve.server`, reads the granted model folder, cannot write it (Errno 13) and cannot list Documents. psutil sees 3 processes.
2. **Two processes in one AppContainer reach each other on 127.0.0.1, passed** **[measured]**. A listener and a client of my own,
   each in its own job in the same container: 3 of 3 requests answered. A client in another AppContainer and a client outside
   both time out. Later the bridge inside the container reached Strata's port in every request of the trial, while Strata's port
   stayed unreachable from outside.
3. **A process outside reaches a Unix socket served from inside, passed** **[measured]**, for my listener and for the bridge in
   front of Strata.
4. **Strata starts fully inside, with the model folder read-only: passed after one fix** **[measured]**.
   - As first started, the server died before its engine: `subprocess.Popen` failed in `_winapi.CreatePipe` with "Access is
     denied". The cause, found in the source and confirmed in a two-line test: `serve/server.py` `_main()` begins with
     `private_files.adopt_user_defaults()`, which sets the process token's default owner and default DACL to the user, SYSTEM and
     Administrators. An AppContainer's default DACL also names the container; without it every object the server creates
     afterwards, including the pipe to its engine, is closed to the server itself. The same call returns True and `CreatePipe`
     fails in a bare container; with the fix it returns False and `CreatePipe` works **[measured]**.
   - The fix, from outside, changing no Strata file: the launcher creates the server suspended, replaces the DACL of its primary
     token so the user and the container may query, duplicate and assign it but not adjust it (`0x2001F`), then resumes it.
     `adopt_user_defaults` then fails quietly, as its code allows, and everything after works **[measured]**.
   - With it, Strata reached READY with CUDA in the container (the engine found 26.4 GiB free on the card and put all 10,240
     experts on it), answered every test of section C through the bridge, and ran 200 requests **[measured]**. Its nested job
     (`serve/winjob.py`) works inside ours **[measured]**. The engine locked the 10.7 GiB PLE table in RAM with `VirtualLock`
     inside the container ("PLE table: locked in RAM") **[measured]**. The server's `nvidia-smi` ran in the container; whether it
     returned data was not checked; the engine itself saw the card **[measured]** / **[not checked]**.
   - Processes in the job: the bridge, Python's server and the engine, each with a `conhost.exe`: 6 active. With the active process
     limit at **3** it starts and serves; at 2 the server's start of the engine fails with `WinError 1816` (not enough quota). So
     the `conhost.exe` helpers are not held against the limit, and 3 is the number **[measured]**. The transient children at start
     (`nvidia-smi`, the `--features` probe) ran while only two were active; PowerShell is not on the container's PATH and was not
     started **[measured]**. During serving the job's total stayed at 15, so no process is started later, including on
     `/v1/telemetry` and `/metrics` **[measured]**.
   - First load in a fresh container: 19 s (empty CUDA cache, as outside); warm starts outside took 10.2 to 11.3 s **[measured]**.
     The agent resets the container's profile at every agent start, so the CUDA cache is rebuilt then; that the 8 s difference is
     the JIT is likely but not separated **[not checked]**.
5. **Under the job's memory cap, passed** **[measured]**. With the agent's rule (RAM less 4 GiB: 58,000 MiB) and limit 3 it starts
   and serves; the job's peak committed memory was 17,235 to 18,109 MiB with 2 slots. With a cap of 12,000 MiB the engine fails to pin
   its RAM and exits after 11 s ("the engine exited before it was ready"), the server exits 1, the job is ended and the card is
   back at its idle level. Strata sizes its RAM use from the system's free RAM, not from the job's cap: it asked to keep 12,607 MiB
   free and to pin more than the cap allowed **[measured]**.
6. **Writes only in the container's own folder, passed** **[measured]**. During the sandbox runs the only new files were in
   `...\Packages\strata-trial-ac\AC\Temp\s` (the CUDA JIT cache, 45 files, and the engine log); nothing new under the scratch
   folder's program, model or data folders, and outside, only the NVIDIA app's and Windows' own files. The `procs\<pid>.json` that
   outside runs write was not written in the container.
7. **A connection out from inside fails, passed** **[measured]**: 1.1.1.1:443, 8.8.8.8:53 and 140.82.112.3:443 are refused
   ("forbidden by its access permissions") and a name lookup fails; the same from outside all succeed. During the 25 minutes of
   sandbox runs the sampler (14,013 samples) saw 923 rows, all on 127.0.0.1.
8. **Killing the job ends every process and frees the card, passed** **[measured]**: 6 processes before, 0 at once after
   `TerminateJobObject`; graphics memory back from 17,903 to 2,130 MiB within 2.5 s of asking, which includes up to 2 s of the
   probe's own polling.

**The plan's first fallback** (a Unix-socket listener handed to Strata's server by a small script) was not needed, but was tried as
far as it goes, outside the container **[measured]**: Strata's Python has no `socket.AF_UNIX` on Windows. A socket made through
Winsock by ctypes binds, listens and wraps as a Python socket, but Python's own `accept()` fails ("getsockaddrlen: bad family").
An accept loop in ctypes, wrapping each connection and handing it to `ThreadingHTTPServer.process_request`, served 2 of 2 requests.
So it works, but only with our own accept loop driving Strata's server object: more of their insides than the plan said.

## E. Speed against llama.cpp b13056

Same model family, `--parallel 1` (llama.cpp `-np 1`), 32K context, Strata's KV cache int8 and llama.cpp's q8_0, three starts per
row with three runs each (9 values), outside the sandbox (the agent's sandbox did not change llama.cpp's speed,
`docs/engine-sandbox.md`, and Strata in it measured the same as outside on the short tests). Prompt: about 4,100 tokens with a fresh
start each run; answer: 500 tokens at temperature 0, `ignore_eos`. Rates are each engine's own `timings`. Engine memory is the
card's use less the idle 2,130 MiB. Load is the time to a loaded `/health`, with warm caches **[measured]**.

| | Load | Graphics memory | RAM, working set / private | Prompt t/s | Answer t/s |
|---|---|---|---|---|---|
| Strata Compact, MTP on, all on the card | 10.2 to 10.8 s | 15,251 MiB | 11.9 / 16.3 to 16.7 GB | 6,479 to 8,439 | **235 to 264** |
| Strata Compact, MTP off, all on the card | 10.2 to 10.3 s | 14,283 MiB | 11.9 / 15.4 to 15.7 GB | 7,127 to 10,121 | 212 to 218 |
| llama.cpp UD-Q4_K_XL, all on the card | 8.2 to 9.9 s | 23,913 MiB | 23.3 / 25.5 GB | 3,865 to 8,198 | 186 to 191 |
| Strata Compact, MTP on, about 11 GB | 10.8 to 11.3 s | 10,989 MiB | 14.3 / 14.4 to 14.7 GB | 4,164 to 6,472 | **165 to 187** |
| Strata Compact, MTP off, about 10 GB | 10.7 s | 10,021 MiB | 14.3 / 13.3 to 13.5 GB | 4,543 to 7,240 | 169 to 178 |
| llama.cpp, `--n-cpu-moe 40 --moe-cache-mib 7200` | 5.0 s | 10,957 MiB | 23.3 / 12.6 GB | 881 to 913 | 107 to 119 |
| llama.cpp, `--n-cpu-moe 27` | 5.0 s | 11,067 MiB | 11.2 / 12.6 GB | 734 to 1,161 | 64 to 66 |

- **Fully on the card**, Strata answers 23 to 42 % faster with MTP as Control sets it up, 11 to 17 % faster without; prompts are
  about as fast; it uses 8,662 MiB less graphics memory and 9 to 10 GB less private RAM. llama.cpp loads 1 to 2 s faster.
- **Held to about 11 GB**, Strata answers 39 to 75 % faster than llama.cpp's best setting here (2.5 to 2.9 times `--n-cpu-moe`
  alone) and reads prompts 4.6 to 7.3 times faster.
- How memory was held: Strata's `--vram-budget` reaches the engine and is ignored, and serve strips `--vram-cap-mib` ("the engine
  does not take --vram-cap-mib"). What works is the reserve the engine keeps free, `--vram-reserve 21400` (MB): 63.9 % of the
  experts stayed on the card and 2.49 GiB in pinned RAM. On an 11 GB card the card itself is the limit, so this emulates gc-s-mm2's
  card, not its PCIe bus or its RTX 2080 Ti **[measured]**.
- **Not comparable by speed alone:** Compact is Strata's own quantization of about 11.5 GB; UD-Q4_K_XL is a 24.7 GB file plus the
  same 11.5 GB n-gram table. Compact holds about half the bytes, so it is expected to be less faithful to the model. Quality was not
  measured **[not checked]**.
- The plan's rule (experimental unless at least 15 % faster in either case): Strata is at least 15 % faster in both cases with MTP
  on, and in the 11 GB case without it; fully on the card without MTP it is 11 to 17 % **[measured]**.

## F. Stability

The cache type settled on is **int8** (Control's default for these packs; the only one run). Two sets of 200 requests, two at a time,
every 10th with a prompt of about 16,700 tokens, every 7th a tool call, a third of the rest streamed, 64 to 400 tokens, temperature
0.7 **[measured]**:

- Outside the sandbox, 16 slots: 200 of 200 answered 200, no error, 3 min 58 s; the server and engine kept running.
- Inside the sandbox through the bridge, 2 slots: 200 of 200, no error, 4 min 9 s.
- Over the whole trial (20 engine starts that reached ready, about 300 further requests) no crash and no engine restart; the
  only engine exits were the ones caused on purpose (the 12,000 MiB cap, kills).

fp16, fp8, k8v4 and q4_0 were not run **[not checked]**; Control's notes say the four non-fp16 formats crashed on the standalone host
before engine fix `e79432dd9c` and are marked ready since **[source]** (`qwen4_family.KV_READY`).

## G. Prompt text on disk

A unique marker (`ZQXMARK-...`) was planted in about 410 prompts: short ones, a 19,551-token one, streamed ones, tool requests,
`/v1/messages`, and every stability request, outside and inside the sandbox **[measured]**. Afterwards it was searched, as bytes and
as UTF-16, in every file under the scratch folder except the unchanged model files and my own logs (4,416 files, 2.2 GB: Control, the
engine, the CUDA cache, Strata's home, logs and run configs), in the container's folder before it was deleted (113 files, 153 MB),
and in every file under the user profile, `ProgramData` and `Public` changed during the runs (386 and 91 files). **No hit**, except
this session's own transcript, which holds the marker because I wrote it **[measured]**. Strata's server and engine logs record
token counts and speeds, not text **[measured]**. The page file, crash dumps and hibernation file were not searched **[not checked]**.

## Fit against Strata's published formula

`strata_control/qwen4_fit.py` (`vram_need_gib`: the pack, the MTP pack, the KV of the context, 1.5 GiB of work) against the
engine's measured use (card use less the idle level) **[measured]**, formula values computed from the source **[source]**:

| Case | Formula | Measured | Measured / formula |
|---|---|---|---|
| 1 slot, 32K, int8, MTP on | 13,281 MiB | 15,251 MiB | 1.15 |
| 1 slot, 32K, int8, MTP off | 12,923 MiB | 14,283 MiB | 1.11 |
| 2 slots, 32K, int8, MTP on (in the sandbox) | 13,711 MiB | 15,443 MiB | 1.13 |
| 16 slots, 32K, int8, MTP on | 19,733 MiB | 18,161 MiB at ready, 21,294 MiB after 230 requests | 0.92 to 1.08 |
| An 11 GiB card, MTP on | "hybrid", 1.97 GiB of experts spill to RAM | at 10,989 MiB, 2.49 GiB of experts in pinned RAM | 1.26 |

What the formula leaves out, by the engine's log **[measured]**: 1.44 GiB of "packed S8 copies" made when memory allows (dropped
when it is short), and a "mixers state arena" of about 0.27 GiB per slot (547 MiB for 2, 2,140 MiB for 16) where the formula counts
60 MiB. The KV grows with use ("kv: 0.08 of 0.35 GiB mapped ... grows with the context"), so a load's first figure is not its peak.
For RAM the formula says the PLE table is read from the drive on a discrete card; in every run it was locked in RAM (10.7 GiB) because
RAM allowed, and the job's peak committed memory was 17,235 to 18,109 MiB with 2 slots **[measured]**.

## The plan's go/no-go list

It must pass:

| Item | Result |
|---|---|
| The hashes match | **Passed** (A) |
| Nothing tries to connect out | **Passed** as far as sampling every 100 ms can show, with the code agreeing; DNS not observable unelevated (B, D7) |
| A route into the AppContainer works | **Passed**: Unix socket to a bridge in the same container, loopback inside it (D2, D3, D4) |
| Models read-only and writes only in the container | **Passed** (D1, D6; model files hash the same after) |
| Works under the memory cap and dies cleanly | **Passed** (D5, D8) |
| Streaming, usage, tool calls, and a cancel within two seconds | **Passed**: cancel within 0.3 s (C) |
| No prompt text in any file | **Passed** for files; page file and dumps not checked (G) |
| No crash on the chosen version | **Passed** for 0.2.29 / engine 0.1.77 with int8 (F); other cache types not checked |

It informs: `response_format` works by prompt and check (2 of 2 valid); sharing works with 2 slots at about 70 t/s each, but no
MTP drafts are counted with more than one slot; speed: Strata is faster in both cases (E), so it need not be marked experimental.

## The recommended way to run Strata in the agent

**The bridge, as the plan's ruling B85 has it, with the token locked.** The agent creates the job (limit 3, its memory cap, UI
limits, kill on close) and the private desktop, starts `cr-bridge.exe` and Strata's `python.exe serve\server.py` both suspended in
the same AppContainer and job, replaces the server's token DACL before resuming it, and talks to the bridge on its Unix socket as it
talks to llama-server today. Reasons: every part of it was measured working here; it leaves Strata's files unchanged and talks to
their server as published; and it needs no administrator. The Unix-socket script works only with our own accept loop inside their
server object, and the other fallbacks were not needed.

## The version and cache types to pin

- Release `v0.2.29`: Control 0.1.77 (`strata-control-0.1.77-windows-x86_64.zip`, `3326137c…2b`, commit
  `c6957016d3345de2c4e1c8121cbf5f11dc6e0250`) and `strata-q4-lite` 0.1.77 CUDA 13 (`…cuda-cuda13.tar.gz`, `01fadbf3…08`, build
  `84b1e8307f54+cuda13.0`, needs driver 580.65 or newer). It was published the morning of the trial.
- Models at Hugging Face commit `be0314cb8e869650794a139c336a62af475ec561`, with the hashes in section A, the MTP pack by its
  `-ptq-e45bb9529f2e` file name.
- KV cache: **int8** only, until the others are run as section F was.

## What stage 1 must change in the plan

1. **The token lock.** The supervisor's Strata kind starts the server suspended and gives its token a DACL without
   `TOKEN_ADJUST_DEFAULT` (and without owner, group and privilege changes) before resuming it, or Strata cannot start its engine in
   the AppContainer. A test must hold it: a server started without the lock must fail as above. Worth reporting upstream too:
   `adopt_user_defaults` is meant for elevated runs and could be skipped when the process is not elevated or is in an AppContainer.
2. **Two processes started by the agent into one job.** In the trial the launcher started the bridge and the server into one
   job and locked the server's token itself. Having the bridge start the server instead would need the bridge to apply the lock
   from inside the container, which was not tried. The process limit is 3; `conhost.exe` does not count against it.
3. **Loopback inside one container is proven** (the "Not proven" item); the bridge's target port is fixed inside the container and
   not reachable from outside or from another container.
4. **The run config the agent writes** must set `--parallel` itself (Control picks 16 on a 32 GB card), name the engine program
   by path, set `log` and `CUDA_CACHE_PATH` inside the container's folder, set `PYTHONDONTWRITEBYTECODE=1`, keep pictures off, keep
   `--offline`, and pass the RAM limits (`--ram-reserve-mib` or `--ram-budget-mib`) from the job's cap, because Strata sizes its RAM
   from the system's free memory, not the cap. That last flag was not tried.
5. **The VRAM knob is the reserve.** For a load held below the card, the agent passes `--vram-reserve <MB to keep free>`;
   `--vram-budget` is ignored and serve strips `--vram-cap-mib`.
6. **The fit function** ported from Strata's must add the 1.44 GiB packed copies when memory allows, about 0.27 GiB per slot for
   the mixer state, the KV growth with use, and the PLE table's 10.7 GiB in RAM when RAM allows. Calibrated against this trial it
   under-estimated by 11 to 15 % with 1 or 2 slots.
7. **Sharing on Strata loses MTP**: with more than one slot no draft is made, so a shared load answers at about 70 t/s per person
   (2 people) against 235 to 264 for one. The hub's hint on which engine to pick should say so.
8. **The first load after an agent start is slower** (19 s against 10 to 11 s), most likely the CUDA JIT cache, which the reset of
   the container's profile empties.
9. **`/` and `/health` are open without the key** on Strata's port. Behind the bridge only the agent reaches them, but the bridge
   should pass only the `/v1` routes and `/health` that the agent uses.

## What could not be done

- Process Monitor is not on this PC, and the firewall log and DNS cache need elevation: file writes were found by time stamps and
  network attempts by sampling, as said above.
- Only the int8 KV cache was run; fp16, fp8, k8v4 and q4_0 were not.
- Quality of Compact against UD-Q4_K_XL was not measured.
- gc-s-mm2 itself (two RTX 2080 Ti) was not available; the 11 GB case is this card held down by the reserve.
- The ed25519 signature of the engine package was not verified by me.
- `--ram-budget-mib` under a tight cap, a standard user account, other drivers and a second Strata version were not tried.

## Files

- Scratch folder `C:\Users\Admin\Desktop\AI\strata-trial`, 25.7 GB in all: `models` 22 GB (Compact, PLE-Q4, MTP, tokenizer), `dl`
  724 MB (the two archives and the release's metadata), `components` 1.1 GB (the engine), `control` 216 MB, `home` 154 MB (the
  outside runs' CUDA cache, run config and logs), `data` 23 MB (the converted tokenizer), `probe` 22 MB (the probe programs and
  scripts: `acrun`, `netprobe`, `netwatch`, `fsnewer`, `py\apitest.py`, `py\bench.py`, `py\stability.py`), `logs` 2 MB.
- Read access for ALL APPLICATION PACKAGES remains on the scratch subfolders `control`, `components`, `models`, `data`, `sandbox`,
  `probe\bin` and `probe\py2`; any AppContainer on the PC can read them. `icacls <folder> /remove *S-1-15-2-1` takes it away.
- The two test AppContainer profiles (`strata-trial-ac`, `strata-trial-ac2`) were deleted after the searches. No process of the
  trial is running.
