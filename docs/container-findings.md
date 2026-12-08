# Container trial on the owner's PC (step 7, task 1) and the connector against a real llama-server (step 7a)

Done on 2026-12-08 on the owner's PC, with the owner's permission. Every claim is marked: **[measured]** here on that day,
**[read]** in the named primary source, or **[not checked]**.

The PC: Windows 11 Pro 10.0.26300, RTX 5090 32 GB (32,607 MiB), driver 621.14, Ryzen 7 9800X3D, 61.6 GB RAM, Docker
Desktop 4.87.0 (engine 29.7.2) with the WSL 2 backend **[measured]**. Nothing was pushed, nothing in Docker Desktop's
settings was changed, no `.wslconfig` was made, nobody was signed in or out of anything.

The scripts, the trial's Dockerfile, the raw JSON of part 2 and the engine logs are in
`C:\Users\Admin\Desktop\AI\container-trial` (`scripts\`, `build\Dockerfile`, `part2\raw\`, `out\`).

## Part 1. The container trial

### 1. Docker Desktop and the VM

- Docker Desktop was not running and its WSL distro was stopped. Started from its executable, `docker version` answered
  after 6.5 s **[measured]**.
- Versions: Docker Desktop 4.87.0 (236836), engine and client 29.7.2, containerd 2.2.5, runc 1.3.6, Compose 5.4.0, kernel
  6.18.33.2-microsoft-standard-WSL2, cgroup v2, storage `overlayfs` on the containerd snapshotter, runtimes `runc` and
  `nvidia` **[measured]**.
- The VM: 16 CPUs and 30.14 GiB of memory, half of the PC's 61.6 GB, as Docker's default with no `.wslconfig`; 8 GiB swap
  **[measured]**. That was enough for the 17.9 GB model, so no smaller model was needed for the speed runs.
- A GPU is offered: `docker run --rm --gpus all nvidia/cuda:13.0.2-base-ubuntu24.04@sha256:2ab6381d…` ran `nvidia-smi` and
  listed the RTX 5090 with driver 621.14 and CUDA 13.5 **[measured]**.
- Already present before the trial, and not touched: 15 containers (14 stopped; `lbc-demo-db`, a Postgres container with
  `restart: unless-stopped`, started by itself when Docker Desktop started and stopped again when it was quit), 15 images
  (including `ghcr.io/ggml-org/llama.cpp:server-cuda` and `nvidia/cuda:12.4.0-base-ubuntu22.04`), 9 volumes, two compose
  networks **[measured]**.

### 2. The engine image

- Upstream's own Linux build of the pinned engine exists for b13056: `llama-b13056-bin-ubuntu-cuda-13.5-x64.tar.gz`
  (234,204,538 bytes, SHA-256 `b89d95db93127128f8b74ce5fa1f7a3fcbe0b2386e8e1e3cb844fc76c0b00a20`) and
  `cudart-llama-b13056-bin-ubuntu-cuda-13.5-x64.tar.gz` (444,078,984 bytes, `3641ea2a54ab27b5b05be83ced35baaea0b89357564e0d9820dfe6a4a14153fb`).
  The release API names both, with these digests; the downloaded files hash to the same **[measured]**. The cudart name is
  `cudart-llama-b13056-bin-…`, with the tag in it, unlike the Windows `cudart-llama-bin-win-…` **[read: release API]**.
- Image built locally on `ubuntu:24.04@sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391` (index
  digest, read with `docker buildx imagetools inspect`), the two archives unpacked into one folder, a user of uid 10001
  **[measured]**. The official `server-cuda` image was not needed.
- The tarball does not run on a bare Ubuntu base: every CPU backend and `libllama-server-impl.so` need `libgomp.so.1`, so
  the image must install `libgomp1` **[measured]**. `libcuda.so.1` is not in the image and must not be: `--gpus all` mounts
  it from the Windows driver (`/usr/lib/wsl/drivers/…/libcuda.so.1.1`, read-only 9p) together with `nvidia-smi` and
  `/dev/dxg` **[measured]**.
- `llama-server --version`: `1.1.1-dev (build 13056, commit d7e1e799b)`, built with GNU 13.3.0; `--list-devices` in the
  container: `CUDA0: NVIDIA GeForce RTX 5090 (32579 MiB, 30927 MiB free)`; the build has CUDA archs 750 to 1210
  **[measured]**.

### 3. The restrictions of the `engine` service, one at a time

SmolLM2 360M Q8_0, bind-mounted read-only, `--gpus all`, the flags of section 4, talked to over a Unix socket
(`--host /run/cr/engine.sock`) in a named volume from a second container that had the network. Each step adds one
restriction to the one before. "CUDA" means every layer on the GPU (`offloaded 33/33 layers to GPU`, `CUDA0 model
buffer 366.82 MiB` in the verbose run) and the card's memory rising by 1,277 MiB **[measured]**.

| Step | Added | Result | Tokens/s (64 tokens) |
| --- | --- | --- | --- |
| 0 | nothing (root, bridge network) | CUDA works | 705 |
| 1 | `--network none` | CUDA works | 616 |
| 2 | `--read-only` | CUDA works | 671 |
| 3 | `--user 10001:10001` | CUDA works | 707 |
| 4 | `--cap-drop ALL` | CUDA works | 699 |
| 5 | `--security-opt no-new-privileges` | CUDA works | 689 |
| 6 | `--tmpfs /tmp` | CUDA works | 703 |

**No restriction breaks CUDA** **[measured]**. Inside the step-5 container: uid 10001, every capability set empty,
`NoNewPrivs: 1`, `/` and `/tmp` read-only, only `lo` as a network interface, no name resolution **[measured]**. Root with
only `--cap-drop ALL` and `no-new-privileges` also ran CUDA (748 tokens/s) **[measured]**.

Two things that are not about CUDA broke on the way, and the compose file must settle both **[measured]**:

- **The socket's owner.** llama-server makes its socket `srwxr-xr-x` (umask 022), and connecting to a Unix socket needs
  write permission. A client of another uid gets `Permission denied`; so the agent must run as the engine's uid (or the
  runner must set the socket's mode or group).
- **The socket folder's owner.** With `--cap-drop ALL` even root cannot create a file in a folder it does not own (no
  `CAP_DAC_OVERRIDE`). The image creates `/run/cr` owned by the engine's uid, and a named volume mounted there copies that
  owner on first use.

llama-server b13056 writes nothing but its socket: it ran with a read-only root and no tmpfs at all **[measured]**. Its
`/slots` save path, multimodal and download paths were not exercised **[not checked]**.

### 4. Speed against Windows

Qwen3.6 Q4_K_XL (17,909,097,600 bytes), flags `-c 8192 -ngl 999 -fa on -ctk f16 -ctv f16 -np 1 -no-kvu --fit off`, three
starts each, three answers of exactly 500 tokens per start (`/completion`, temperature 0, `ignore_eos`). Load is the
engine's own timestamp of `model loaded` after its start. Graphics memory is the rise in the host's `nvidia-smi` memory
used. The container is the fully restricted one of step 5 over its socket. Windows is the same b13056 binary run natively
on the same day (`engine\b13056\llama-server.exe`, an ordinary process on 127.0.0.1, not the agent's sandbox; the
sandbox runs at the same speed, `docs/engine-sandbox.md`) **[measured]**.

| Where the model is | Load | Tokens/s, 500 tokens | Graphics memory |
| --- | --- | --- | --- |
| Windows, native | 7.49 s cold, then 5.87 to 5.92 s | 75.5 to 77.3 (one answer at 46.6) | 17,508 to 17,549 MiB |
| Container, Docker named volume | 10.1 s cold, then 1.94 to 2.24 s | 74.9 to 75.9 | 17,613 MiB |
| Container, bind mount of the Windows folder (read-only) | 90.5, 111.5, 105.5 s | 73.5 to 75.2 (first answer 54.2) | 17,621 to 17,724 MiB |

- **Generation in the container is about 2 % slower** than native for this model (75.4 against 77.2 tokens/s in the
  bracketing runs) and uses about 64 MiB more graphics memory **[measured]**. The single slow native answer (46.6) and
  the slow first container answer (54.2) came with other programs open on the owner's PC; they were not repeated
  **[measured]**.
- **For a tiny model the gap is larger**: SmolLM2, 500 tokens, native 815 to 829 tokens/s, container 689 to 753 tokens/s
  (about 10 %), as a fixed cost per token through WSL's GPU paravirtualization would give **[measured; the cause not
  checked]**.
- **A Windows folder mounted into the container is not usable for models.** It is a 9p `drvfs` mount (`msize=65536`); the
  18 GB model took 90 to 112 s to load against 6 s natively, every time (no warm speedup) **[measured]**, as Docker's own
  page warns **[read: plan §7, from docs.docker.com]**. And `docker stats` charged 17.2 GiB of the VM's 30.1 GiB to the
  engine while it served from the bind mount, against 1.1 to 1.2 GiB from a volume **[measured]**: the file's pages count
  as the container's memory there.
- **From a named volume the load is faster than on Windows once the VM has the file cached** (2 s against 6 s) and 10 s
  cold **[measured]**.
- Copying the 17.9 GB model into a named volume took about 110 s (a container reading the Windows folder and writing the
  volume); its SHA-256 matched the original (`4085665e…3095`) **[measured]**.
- `docker run -d` of the GPU container returned in 438 ms; container start to `/health` was 0.2 to 0.4 s more than the
  engine's own load figure **[measured]**.

### 5. `nvidia-smi` inside the container

- `nvidia-smi --query-gpu=name,memory.total,memory.used,memory.free,driver_version` works: `NVIDIA GeForce RTX 5090,
  32607 MiB, 19658 MiB, 12530 MiB, 621.14` with the engine loaded **[measured]**. `memory.used` is the **whole card's**,
  including what Windows and its programs use (about 2.1 GiB at rest), so a free-memory check from inside sees the truth
  for the card **[measured]**.
- `uuid`, `pci.bus_id`, `compute_cap` (12.0), `power.draw`, `temperature.gpu`, `utilization.gpu`, `clocks.sm` and
  `nvidia-smi -q -d MEMORY` also answer **[measured]**. The banner says `NVIDIA-SMI 620.70.03` (the Linux-side build of
  the same driver) while `driver_version` says 621.14 **[measured]**; the agent must read the query, not the banner.
- **The per-process query returns nothing**: `--query-compute-apps=pid,process_name,used_memory` prints only its header
  (exit 0) inside the container, and the host's own list does not show the container's engine either **[measured]**. So
  on Docker Desktop the agent cannot attribute graphics memory to the engine; only the rise of the card's total works.
- `CUDA_VISIBLE_DEVICES` is honoured: `0` and the card's UUID show the card, `1` and an empty value show none
  **[measured]**. `NVIDIA_VISIBLE_DEVICES=1` beside `--gpus all` changed nothing **[measured]**. `--gpus device=0`,
  `--gpus device=<uuid>` and `--gpus 1` were accepted, `--gpus device=1` refused with `unknown device` **[measured]**.
  Whether picking one card of two isolates the other on Docker Desktop could not be tested with one card
  **[not checked]**. Docker's GPU page shows only `--gpus=all` and says nothing for or against picking a card
  **[read: https://docs.docker.com/desktop/features/gpu/]**; the plan's "picking a card by number is not supported" was
  not found on that page today.

### 6. What the container sees as RAM and disk

- `nproc` 16; `/proc/meminfo` MemTotal 30.1 GiB (the VM, not the PC's 61.6 GB), swap 8 GiB; cgroup `memory.max` and
  `cpu.max` unlimited **[measured]**. That is the right figure for a fit check in the container: it is what the engine
  really has. Models whose weights plus page cache pass about 28 GiB will not fit on a default Docker Desktop
  **[not checked beyond the 17.9 GB model]**.
- `df` on `/`, the model volume and the socket volume all show the VM's virtual disk: 1,007 GiB, 894 GiB free
  **[measured]**, while drive C:, which holds that disk, had about 756 GiB free **[measured]**. **On Docker Desktop
  `statfs` overstates free space**; a disk check must not trust it there.
- The VM's disk file (`%LOCALAPPDATA%\Docker\wsl\disk\docker_data.vhdx`, not sparse) grew from 51.2 GiB to 64.8 GiB while
  the model was in a volume and **did not shrink** after the volume, images and build cache were removed, nor after Docker
  Desktop was quit **[measured]**. A host who copies models into volumes loses that space on C: until Docker's or
  Windows' own disk compaction is run **[not checked]**.
- `docker stats` for the engine: 510 MiB right after the load, 1.15 to 1.22 GiB after answers, from a volume; 17.2 GiB
  from a bind mount; limit shown 30.14 GiB; CPU 0.04 % at rest; network I/O 0 B **[measured]**.

### 7. Sleep and wake

Not tried: the PC was not put to sleep or hibernated, and Docker Desktop was not restarted beyond the trial's one start
and stop. **The sleep and wake question stays open** **[not checked]**.

### 8. Does Docker Desktop need a signed-in Windows user?

- Docker's documentation does not say so in words. What it says: "Docker Desktop is not supported on server versions of
  Windows, such as Windows Server 2019 or Windows Server 2022" and "Docker Desktop does not start automatically after
  installation" **[read: https://docs.docker.com/desktop/setup/install/windows-install/]**; its only start-up setting is
  "Start Docker Desktop when you sign in to your computer" **[read:
  https://docs.docker.com/desktop/settings-and-maintenance/settings/]**; with WSL 2 the helper service "isn't necessary and
  therefore doesn't run automatically when the system boots" **[read:
  https://docs.docker.com/desktop/setup/install/windows-permission-requirements/]**. The general FAQ says nothing about it
  **[read: https://docs.docker.com/desktop/troubleshoot-and-support/faqs/general/]**.
- Observed: every Docker Desktop process (`Docker Desktop`, `com.docker.backend`, `com.docker.build`, `wsl`, `wslhost`,
  `wslrelay`) ran in session 3, the signed-in user's session; only `vmmemWSL` and `wslservice` ran in session 0;
  `com.docker.service` was stopped, start type Manual **[measured]**. So the VM that runs the containers is started and
  kept by a program in the user's session. What happens to running containers at sign-out was not tried **[not checked]**.
  Headless Windows hosting should be treated as unsupported.

## Part 2. The connector against a real llama-server

llama-server b13056 from `C:\Users\Admin\Desktop\AI\engine\b13056`, on 127.0.0.1 at a random port. The connector was run
from a throwaway program in `container-trial\part2\conn` (a module `github.com/cheetahrunout/cr-agent/trialconn` with a
`replace` to this repository, so it imports `internal/connector` unchanged); the repository was not modified
**[measured]**. The chat was relayed as the relay does it: `Base() + /v1/chat/completions + Query()`, through
`Client()`, with the server's own name from `Name(id)`.

### a. Single-model mode (`-m smollm2 -np 4 -c 32768`, then variants)

| Field | What the server says | What the connector reported | Right? |
| --- | --- | --- | --- |
| model id | `/v1/models` `data[0].id` is the **path given to `-m`**: `C:\Users\Admin\Desktop\AI\models\smollm2-360m-q8_0.gguf`; with `--alias my-org/Small-Model:Q8_0` it is the alias | `c--users-admin-desktop-ai-models-smollm2-360m-q8_0.gguf`; with the alias `my-org-small-model-q8_0` | **No** (see c.1) |
| ctx | `/props` `default_generation_settings.n_ctx`, `/v1/models` `meta.n_ctx` and every `/slots` entry all give **one slot's** context: 8,192 for `-c 32768 -np 4` (also the model's training length, so ambiguous), 4,096 for `-c 16384 -np 4`, 2,048 for `-c 4096 -np 2` | 8,192, 4,096, 2,048 | yes |
| ctx with `-kvu` | `-c 16384 -np 4 -kvu`: every slot says 8,192 (the whole cache, capped at the training length), shared by the four | 8,192 for each of 4 people | over-promises (c.6) |
| slots | `/props` `total_slots` 4 (2, 1 in the variants); `/slots` lists 4 | 4 (2, 1) | yes |
| vision | `/props` `modalities.vision: false` (no projector) | false | yes; a server with a projector was not tried **[not checked]** |
| reachable | `/health` `{"status":"ok"}`; while loading every route answers `503 {"error":{"message":"Loading model","type":"unavailable_error","code":503}}`; stopped: no answer | true; while loading true with no models (a fresh agent); stopped: `reachable:false`, no models | yes |
| build | `/props` `build_info` `b13056-d7e1e799b` | the same | yes |
| query | | `""` (no `autoload=false` once the server is known to be single-model) | yes |

`/models` (no `/v1`) also exists on a single-model server and is the same as `/v1/models`, without `status`
**[measured]**. The relayed chat answered 200 **[measured]**.

### b. Router mode (`--models-dir` with two copies of SmolLM2, `--models-max 1`, `-c 16384 -np 4 -ngl 999`)

What the server answered **[measured]** (full bodies in `container-trial\part2\raw`):

- `GET /models` = `GET /v1/models`: `{"data":[{"id","aliases","tags","object":"model","owned_by":"llamacpp","created",
  "status":{"value","args":[…the child's whole command line…],"preset":"…ini text…"},"architecture":{"input_modalities",
  "output_modalities"},"source":"models_dir","can_remove":false,"context_length":8192}, …]}`. A loaded (and a sleeping)
  model adds `"meta":{"n_ctx":4096,"n_ctx_train":8192,…}`. A failed one has `"status":{"value":"unloaded","exit_code":99,
  "failed":true}`. Ids are the file names without `.gguf` (`smollm2-360m-q8_0`, `Second-Small.Q8_0`).
- **The router also lists the Hugging Face cache** (`"source":"cache"`, `"can_remove":true`, `"sidecars":["mmproj"]`), here
  the owner's `unsloth/Qwen3.8-Flash-Next-GGUF:IQ4_XS` (`context_length` 262,144) and
  `unsloth/Qwen4-35B-A3B-GGUF:Q4_K_XL` (1,048,576), both with `image` input, although only `--models-dir` was given. They
  were never loaded.
- `GET /props`: `{"role":"router","max_instances":1,"models_autoload":true,"model_alias":"llama-server","model_path":"none",
  "default_generation_settings":{"params":null,"n_ctx":0},"build_info":"b13056-d7e1e799b",…}`; no `total_slots`.
- `GET /props?model=X` **without** `autoload=false` **loaded the model** (it was unloaded; afterwards it was loaded). With
  `autoload=false`: a loaded model gives the model's own `/props` (`n_ctx` 4,096, `total_slots` 4, `modalities`); an
  unloaded one `400 {"error":{"code":400,"message":"model is not loaded","type":"invalid_request_error"}}`; a sleeping one
  200 with `"is_sleeping":true`.
- `POST /models/load {"model":X}`: `{"success":true}` in about 60 ms, then `loading` for about 300 ms, then `loaded`. Already
  running: `400 "model is already running"`. Unknown: `404 {"error":{"message":"File Not Found","type":"not_found_error",
  "code":404}}`. With `--models-max 1` and another model loaded, the load **evicts** that model by itself (200).
  **Right after an unload, while the old instance is still stopping: `500 {"error":{"code":500,"message":"model limit
  reached, try again later","type":"server_error"}}`.**
- `POST /models/unload {"model":X}`: `{"success":true}` at once; the list still says `loaded` for up to a few hundred ms.
  Not running: `400 "model is not running"`. During `loading`: `{"success":true}`, the child is force-killed, and the model
  then reads `unloaded` with `failed:true, exit_code:99` until it is loaded again.
- Status values seen: `unloaded`, `loading`, `loaded`, `sleeping` (with `--sleep-idle-seconds 3`); the download values were
  not seen **[not checked]**.
- `GET /slots` without `?model=`: `400 "model name is missing from the request"`; with it, one entry per slot, each
  `n_ctx` 4,096.
- Chat with `?autoload=false` to an unloaded model: `400 "model is not loaded"`, nothing loaded; to a sleeping model: 200,
  and it wakes.

What the connector did **[measured]**:

| Call | Result |
| --- | --- |
| Poll, smollm loaded | `router:true, slots:4`, smollm `loaded, ctx 4096`; Second `unloaded, ctx 8192`; the two cache models `unloaded`, ctx 262,144 and 1,048,576, `vision:true`. `Engine()` = loaded/smollm. `Query` = `?autoload=false`. |
| Relayed chat to smollm | 200 |
| `Load(second)` while smollm was loaded | **failed in 3 ms with `ErrLoadFailed`**: it posted `/models/unload` smollm, then `/models/load` Second at once, and got the 500 "model limit reached". The next poll's `/props` for smollm (still stopping) answered 500, and a chat to smollm got `500 proxy error: Could not establish connection`. |
| `Unload()` | nil; a poll right after the second Unload still read `loaded`, the next one `unloaded` |
| Relayed chat to an unloaded model | `400 model is not loaded`, nothing loaded |
| `Load(smollm)` with nothing loaded | nil after 607 ms, 3 looks |
| Poll of a sleeping model | `loaded, ctx 4096`; the relayed chat woke it (200) |
| Poll of a model unloaded while loading | `state: failed` |
| Poll after a fresh start with nothing loaded | `slots: 1` |
| Poll of a stopped server | `reachable:false`, models kept from the last look, all `unloaded` (a fresh process: none) |

**The open point is settled: for a loaded model in router mode the context the connector reports is one slot's** (4,096
for `-c 16384 -np 4`), from `/props?model=…&autoload=false`, and `meta.n_ctx` says the same **[measured]**. For a model
that is **not** loaded it reports `context_length`, which is **the model's training length** (8,192 here; 262,144 and
1,048,576 for the cache models), neither one slot's nor the total **[measured]**. The note in `next-plan.md` ("a figure
that may be the total across people") should say that.

Against `next-plan.md`, "Router mode and Pi, as read", field by field **[measured]**: `/models` equals `/v1/models` (yes);
`id`, `status.value`, `status.args`, `failed`, `exit_code` (yes; also `preset`, `source`, `can_remove`, `sidecars`,
`aliases`, `tags`, `created`); `architecture.input_modalities` (yes); `context_length` (yes, the training length);
`meta.n_ctx` while the model runs (yes, per slot, also while sleeping); status values (four of seven seen); a failed load
is `unloaded` with `failed: true` (yes, also when unloaded during loading); load and unload take `{"model": id}` and answer
`{"success": true}` (yes on success; errors as above, not always success); the load runs in the background (yes); a
single-model server has no `status` (yes); its `/props` gives `n_ctx` per slot, `total_slots`, `modalities.vision` (yes);
the router's `/props` has `models_autoload` (yes, `true` by default). The connector's parser reads exactly these fields and
none of `args` or `preset` (which hold the host's paths) **[read: `internal/connector/connector.go`]**.

### c. What is wrong in the connector, and the fix (not changed in this run)

1. **A single-model server's id is the host's file path.** llama-server names the model by the path given to `-m` unless
   `--alias` is set, so the hub is told `c--users-admin-desktop-ai-models-…` (a Windows user name and folder layout), or
   `models-qwen4-….gguf` for the compose example in `docs/connector.md`. Fix in `readSingle`: when the name holds `/` or
   `\`, use the part after the last separator, without `.gguf`, before `ids.assign`; say in `docs/connector.md` that
   `--alias` sets the name.
2. **`Load` fails on a router with `--models-max 1`** (and whenever the limit is reached): it unloads the other model and
   posts the load before the old instance has stopped, and the server answers 500 "model limit reached, try again later".
   Fix in `Load`: after posting the unloads, read `/models` every `loadPoll` until each of those models reads `unloaded`
   (failed or not), bounded by `ctx`, and only then post the load; also treat a 5xx on `/models/load` whose message is
   "model limit reached" as "try again" until `ctx` ends, and a `400 model is already running` as accepted (go on to
   polling).
3. **`Unload` returns before the model is out.** Fix: after the posts, poll `/models` until none is `loaded` or
   `loading` (bounded), or document that the next report is the truth.
4. **A model the agent unloads while it loads is reported `failed`** (llama.cpp force-kills it and sets `failed:true`), so
   the hub would show a failed load it caused itself, and could start B82's wait. Fix: remember the names the agent itself
   unloaded while `loading`, and report them `unloaded` until they are loaded again.
5. **An unloaded model's context is its training length**, which the hub would offer as the context per person
   (1,048,576 for a Qwen4 in the cache). Fix in `readRouter`: for a model that is not loaded, take `--ctx-size`/`-c` and
   `--parallel`/`-np` from `status.args` (the router's own command line for that model, not sent anywhere) and report
   ctx ÷ parallel; else the per-slot context last seen for that name; else `context_length` and log once that it is an
   upper bound. The same `--parallel` gives the slots before any model is loaded (now 1 after a restart).
6. **`-kvu` makes every slot report the whole cache**, so with `-np 4` the hub promises four people the full context they
   share. llama-server's `/props` does not say whether the cache is unified **[measured: not in the body]**. Fix: in
   `docs/connector.md`, ask hosts to leave `-kvu` off when `-np` is above 1; the same `status.args` check can see `-kvu`
   in router mode.
7. **Not a parser fault, for the planning of stage 3**: a router lists the Hugging Face cache beside `--models-dir`, so the
   hub would be offered every model the host has cached. The entry's `source` (`models_dir`, `cache`) is there to filter
   by if that is wanted. Whether llama-server has a flag to leave the cache out was not checked **[not checked]**. The
   hub's planned `/models/unload` answers `{"success":true}` when nothing changed, where llama.cpp answers `400 model is
   not running`; whether Pi minds was not checked **[not checked]**.

What is right and needs nothing: router detection by `status.value`; `sleeping` read as loaded and a chat waking it;
`autoload=false` on chat and on `/props?model=` (without it, asking `/props` loads the model: measured, so the
connector's habit is necessary); `failed` read as failed; per-slot context and slots for single-model servers and for
loaded router models; `vision` from `architecture.input_modalities`; unreachable reported as such; the closed list of
fields read **[measured]**.

## The end of it

### Each restriction of the plan's `engine` service

| Restriction | Verdict |
| --- | --- |
| `network_mode: none` | works **[measured]** |
| `read_only: true` | works, without any tmpfs **[measured]** |
| `cap_drop: [ALL]` | works **[measured]** |
| `no-new-privileges` | works **[measured]** (not in the plan's sketch; add it) |
| a non-root user | works **[measured]** |
| models read-only | works **[measured]** |
| `--gpus all` / the compose `devices` reservation | works with `docker run --gpus all` **[measured]**; the compose form was not run **[not checked]** |
| a tmpfs | not needed by llama-server b13056 **[measured]** |
| Unix socket in a shared named volume | works, given the owner and uid rules above **[measured]** |
| Docker Desktop's Enhanced Container Isolation, seccomp other than the default, AppArmor or SELinux | **[not checked]** |
| plain Linux with the NVIDIA Container Toolkit | **[not checked]**: this was WSL 2 under Docker Desktop |

### Speed in the container against Windows

About 2 % fewer tokens per second for Qwen3.6 Q4_K_XL (74.9 to 75.9 against 75.5 to 77.3), about 10 % for a 360M model,
about 64 MiB more graphics memory, and a faster load once the VM has cached the file (2 s against 6 s) provided the model
is in a Docker volume; from a Windows folder the load takes 90 to 112 s **[measured]**.

### Ruling B86

**Build the full container, aimed at Linux hosts; let it run on Windows with Docker Desktop, but keep recommending the
Windows agent there and spend no Windows-only work on it.** The plan's gate for Windows is passed: the GPU works in the
fully locked-down engine container on Docker Desktop and is not clearly slower **[measured]**. But on Windows the
container is worse than the agent it would replace: models must be copied into a VM disk that does not give the space
back, the VM has half the RAM, `statfs` and per-process GPU memory are wrong or missing for the fit and free-memory
checks, a signed-in user is needed, and sleep and wake are untested. On Linux it is the only way to host at all. The trial
ran Linux containers only under WSL 2, so the first real Linux host is still the check that matters for the main target.

### What the compose file must set

- `engine`: `gpus: all` (or the `devices` reservation of the sketch), `network_mode: none`, `read_only: true`,
  `cap_drop: [ALL]`, `security_opt: ["no-new-privileges:true"]`, `user:` the same fixed non-root uid as the agent (the
  agent's image is uid 65532), no `ports`, `models:/models:ro`, `sock:/run/cr`. No tmpfs is needed for llama-server.
- The image: `libgomp1` installed; `/run/cr` created and owned by that uid so the `sock` volume starts writable; no
  `libcuda` inside.
- `agent`: the same uid, `sock:/run/cr`, `models:/models` (it writes them), and the network.
- Models in a named volume, never a bind mount of a Windows folder. For Docker Desktop, say that the VM has half the RAM
  unless the host raises it in `.wslconfig`, and that the volume's space stays in Docker's disk after models are deleted.
- Card choice through `CUDA_VISIBLE_DEVICES` (honoured), not `--gpus device=` (isolation on Docker Desktop unknown).
- Every image pinned by digest, as the sketch does.
- For the agent's Linux code (task 3): read RAM from `/proc/meminfo` (right inside the VM); do not trust `statfs` for free
  disk on Docker Desktop; read the card from `nvidia-smi --query-gpu` (works) and expect the per-process query to be empty.

### The connector

It reads a real llama-server b13056 correctly in single-model mode except for the id, which leaks the host's model path,
and in router mode reads loaded models correctly with the context of one slot. Seven fixes or notes, in c above; the two
that matter most are the path in the id (c.1) and `Load` failing on a router with `--models-max 1` (c.2).

## Part 3. The built container (later the same day)

The full container was then built and run on the same PC: one image for both services, the agent driving the engine
container through its runner, approvals by command, the connector beside a llama-server of its own. What was proven, with
the numbers, is in `docs/docker.md`, section *What was proven on the owner's PC*. Three findings of the build belong here:

- **The Ubuntu base has no CA certificates**: without them the agent could not check any TLS certificate (the hub, Hugging
  Face, GitHub). The image takes Debian's bundle from the pinned build image **[measured]**.
- **libgomp from the pinned Debian build image is enough**: the engine needs `GOMP_1.0`, `GOMP_4.0`, `GOMP_4.5` and
  `OMP_1.0`, all in Debian 12's libgomp (GCC 12), so nothing is fetched from a package archive **[measured]**.
- The per-process query being empty (section 5), the agent does not ask it in a container; the card's memory rose by
  1,279 MiB for SmolLM2 with every layer on the GPU, as in section 3 **[measured]**.

## What was left behind

- In Docker: nothing of the trial. Its containers, the two volumes (`crtrial-sock`, `crtrial-models`), the image
  `crtrial-llama:b13056`, the pulled `nvidia/cuda:13.0.2-base-ubuntu24.04` and `ubuntu:24.04` and every
  build-cache record of the trial's two builds were removed **[measured]**. Docker Desktop was quit, as it was found; its WSL distro reads Stopped
  **[measured]**. Docker's disk file stays 13.6 GiB larger than before (section 6).
- On disk: `C:\Users\Admin\Desktop\AI\container-trial` (about 650 MB, mostly the two verified Linux archives in `dl\`, kept
  for the image of step 7b; the scripts, logs and raw JSON). The model copies made for router mode were deleted.
