# CR agent link protocol

One WebSocket per machine from the agent (on the host's PC) to the hub at `wss://cr-ai.apps.grovestreet.zip/agent`, JSON text
frames, one envelope. This folder is the single source for both sides: the hub pins it as a git submodule and generates its
TypeScript types from `schema.json`; the agent generates its Go structs from the same file. Both test suites must parse and emit every
file under `golden/` byte-for-byte in meaning (`golden/README.md`).

The design and the reasons are in the hub repository's `PLAN.md` (§10 and rulings B1–B12). This file is the operational summary.

## Versions

- `proto` is `major.minor`, independent of the agent's semver. **Minor is additive only**: new optional fields, new frame types.
  Major breaks. v1 starts at `1.0`; `1.1` adds connector mode (below).
- The agent sends its `proto` in `hello`; the hub answers `welcome` with the `proto` it will speak (the agent's minor or lower) and
  sends only the fields of that minor. The hub accepts any agent with the same major.
- Below the hub's minimum agent version the agent is accepted in `mode: update_required`: heartbeats, `hw`, `status` and the
  `update` command still work; nothing else is routed. A major mismatch closes with 4001.

## Envelope and ids

`{"v":1,"t":"<type>","id":"r-01J…"|"c-01J…", "seq":n, …payload}`

- `id` is present on requests (`r-`) and commands (`c-`) and is minted **only by the hub** (ULID). Request ids die with the socket;
  late frames for unknown ids are dropped.
- Long jobs (downloads, inspects, pending approvals, loads) are **agent-owned and keyed by `model_id`**: they survive a dropped
  socket, `hello` lists them in `jobs[]`, their progress travels in `status` frames, and a repeated `download` for the same
  `model_id` attaches to the running job.
- Frames ≤ 256 KiB; hard `maxPayload` 1 MiB on both sides. Larger request bodies (to an agent with `chunked_bodies`) are split into `req.body` parts with `seq`,
  reassembled in order, interleaved with other traffic.

## Decoder rule (ruling B2)

- `cmd.args` and `req` are **strict**: unknown fields are rejected (`DisallowUnknownFields`); the hub sends only the fields of the
  negotiated minor.
- `welcome`, `ping`, `pong` and every other frame are **tolerant**: unknown fields are ignored.
- An unknown `t` is logged and dropped, never fatal.

## Authentication and pairing (ruling B1)

Pairing is HTTP, not a frame: `POST /agent/pair {code, key_id, key_secret, prior_machine_id?}` → `200 {machine_id, slug}` or
`202 {pending: true}` (poll every 3 s, up to 10 min) while the host chooses *Replace key* / *Pair as new* in the hub. The agent mints
the machine key from its own random source: `key_id` is exactly 8 and the secret exactly 52 RFC 4648 base32 characters (A-Z, 2-7;
260 bits). The hub mints `machine_id`. The WebSocket upgrade carries
`Authorization: Bearer crm_<key_id>_<secret>`; the hub authenticates **before** the upgrade.

Close codes: 4000 key not accepted (retry hourly and at start), 4001 upgrade required (major mismatch), 4002 replaced by a newer
socket, 4003 machine revoked (stop reconnecting).

## Keepalive and reconnect

- Hub `ping` every 25 s, agent `pong`; either side treats 60 s without any frame as dead (Grove's limit is ~75 s).
- Reconnect with full jitter: `random(0, min(30 s, 1 s × 2^n))`, reset after 60 s healthy; after a clean `going_away`/1012 close,
  0–3 s. Every connection starts with `hello` carrying the agent's full state; the hub rebuilds its view from it.
- If the socket closes for any reason the agent aborts every local request in flight.

## Progress and state changes

- While a download moves bytes the agent sends one `status` frame a second with the job's `pct`, `bytes_done` and `bytes_total`,
  and one more at once on every state change (a job starts, waits for a click, pauses, ends; the engine changes state).
- `models[]` is in a `status` frame only when a model's state changed; a frame without it leaves the hub's list as it is.
- A `repo` of owner `local-file` is a file the host added on the PC (ruling B64); there is nothing to fetch. `commit` is the first 40 hex of its SHA-256 (of the list of its parts' hashes for a multi-part set). The hub cannot start that import; `download` for the owner is refused with `denied`, `inspect` answers only for an added file, and `delete` forgets it and leaves the file.
- A download waiting its turn (one runs at a time) is reported as `running` with 0 bytes done.
- `hello` has no `engine_error`: when an engine error is pending at connect, the agent sends a `status` frame right after `welcome`.
- `hf_token` travels only in `hello`: a token set or removed while connected reaches the hub at the next connection.
- Capability `parallel` (agent 0.2.8, ruling B74): a `load` may set `settings.parallel` to 1..4, the people sharing the engine at once. The engine gets `-np parallel -no-kvu`: each slot has `ctx / parallel` of the cache, and a request larger than its slot is refused by the engine without touching the others. An agent without the capability refuses `parallel` other than 1, so the hub offers sharing only to an agent that lists it. A hub older than this capability drops a `hello` that lists it, so the hub goes first.
- Pre-tokenizers (agent 0.2.9, ruling B87): `hello.supported_pre_tokenizers` lists the `tokenizer.ggml.pre` names the pinned engine loads, and the `inspect` result carries the file's `pre_tokenizer` when its tokenizer is one the engine reads that key for (absent otherwise). A model loads when the name is absent, `default`, or on the list. The agent itself refuses any other before a download (after Hugging Face's listing, before the host is asked and before a byte is written) and before a load, with `cmd.err` code `unsupported` and field `pre_tokenizer`; a model already on the PC is left as it is and loads after an agent update. Both fields are optional and the hub goes first: it must accept them before an agent that sends them is released.

## Engines, Strata and drafting ahead (1.2 draft, rulings B85 and B89)

Additive and optional; the agent still says `proto` 1.0 in a managed `hello` (a connector says 1.1), and the capability
`engines` is the gate. The hub's `welcome.proto` stays 1.1.

- `hello.capabilities` gains `engines`; `hello.engines` lists every engine (at most 4): `{id: llama|strata, version, state:
  ready|not_installed|unavailable, kv_types, drafting, ctx_max, max_parallel, packs?}`. llama is always `ready` (b13056,
  `f16`/`q8_0`, drafting true). Strata (Windows only; absent elsewhere) is `not_installed` until the host turned it on in the
  tray and it is installed from the agent's signed release, `unavailable` when the NVIDIA driver is below strata.lock's floor
  or the host chose low integrity (Strata runs only in the AppContainer), else `ready`. Its `packs` come from strata.lock:
  `{pack, repo, commit, files[{path, size, sha256}], ctx_max, max_parallel, drafting, label}`.
- `settings` gains `engine` (`llama`|`strata`, absent is llama; the hub never sends it for llama) and `draft` (`off`|`on`,
  absent is off); `kv_type` gains `int8`. llama takes `f16`/`q8_0` and `draft: on` only for a model whose header has NextN
  layers (else `bad_setting` field `draft`, before the engine starts); it adds `--spec-type draft-mtp`. strata takes `int8`,
  `gpu_layers: "all"`, no `n_cpu_moe` and no `chat_template` (each else `bad_setting`), `ctx` up to the pack's `ctx_max` with
  at least 4096 a person (`ctx` is the whole context; Strata's `--max-ctx` is `ctx / parallel`), `parallel` up to the pack's
  `max_parallel`; `threads` and `flash_attn` are accepted and not used. Strata drafts with one person only: with more,
  `settings_in_use.draft` says `off`.
- The `inspect` result always carries `nextn_layers` (0 when the file has no `<arch>.nextn_predict_layers`).
- `download.kind` and a local model's `kind` gain `strata`; a strata download's files may have any extension (one folder at
  most, as `tokenizer/tokenizer.json`), and the agent takes them only when repo, commit and files are a pack of its lock (the
  MTP pack may be left out), each with the lock's size and SHA-256 and Hugging Face's own hash (LFS, or git's object id for a
  small file). A local model of kind strata carries `pack`. The hub names no pack: the agent finds it.
- `status.engine_id` names the engine of the loaded or loading model; a load's `cmd.done` result gains `engine` and
  `engine_version`. `cmd.err.code` gains `engine_unavailable` (field `engine`): the engine asked for is not ready here.

## Larger requests, thinking, /props and the image (1.3 draft, agent 0.2.10)

Additive; each behaviour is gated by a capability in `hello` (`docs/protocol-1.3-draft.md` in the hub repository). The
agent's `proto` strings do not change.

- `chunked_bodies`: a body over 192 KiB comes as `req` with `body_parts` N (1..128) and no `body`, then N `req.body` frames,
  `seq` 0..N-1, `data` the base64 of consecutive slices of the UTF-8 JSON body (each at most 144 KiB). The agent ends the
  request with `res.end` error and frees what it held for a part out of order (400 `invalid_request`), a part again (400),
  a part missing 30 s after the `req` (400), not base64 (400), more than 8 MiB decoded (413 `request_too_large`), or a `req`
  naming more than 128 parts (413, from the decoder); a `cancel` or a lost socket mid-way ends it as `cancelled`. At most 8
  bodies are assembled at once (a further one: 503 `machine_busy`), so at most 64 MiB of parts are held. Then the same checks
  as an inline body. `body` with `body_parts`, and `model` on any path but `/props`, are refused by the decoder.
- The limits, the same on both sides: a request body at most 8 MiB and 2,000 messages (ruling B7 as changed).
- `thinking`: the body field list gains `chat_template_kwargs` (an object of at most 4 KiB as compact JSON, values booleans,
  numbers or strings of at most 256 characters) and `reasoning_effort` (`[a-z]{0,16}`; empty is left out), passed to the
  engine. llama.cpp b13056 honours both itself; a level the loaded template rejects (its `chat_template_caps`) becomes the
  nearest level it renders, and on Strata a word Strata does not know is left out, so a valid value never fails a request.
- `props`: the path enum gains `/props` (no body), and `req` an optional `model` (a model id) used only with it. The answer is
  only `{chat_template (at most 128 KiB, cut on a character), chat_template_truncated, n_ctx (per person), modalities:
  {vision}, model_alias (the hub's model id)}`, from the engine's `/props` or a connector server's
  `/props?model=<its name>&autoload=false`; 404 (with `res.end` done) when the model is not loaded or the engine has no
  `/props` (Strata).
- `hello.engines[llama].ctx_max` is 1,048,576 from agent 0.2.10 (262,144 before); `settings.ctx` takes 4096..1,048,576, and
  llama.cpp loads up to min(n_ctx_train, 1,048,576). Strata's packs keep their own `ctx_max`.
- `hello.image.digest` is optional: the record's digest when the agent's own programs match the `files` of the signed image
  record of its version, else absent; `verified` says which. The hub goes first: it must accept an `image` without a digest
  before an agent that sends one is released.

## Connector mode (proto 1.1, ruling B88)

A connector is an agent beside its host's own llama.cpp `llama-server` (any hardware, the host's own flags). It supervises no
engine, downloads nothing, and relays the hub's requests to that one server; the hub is only the router. The host chooses the
mode on the PC (`CR_SERVER=host:port` in a console or container, or the tray on Windows); no frame can set, read or change the
server's address, and its API key never leaves the agent except to that address.

- `hello` and `status` gain optional `mode` (`managed` | `connector`), `runtime` (`native` | `container`) and `server`
  (`reachable`, `router`, `slots` 1..64, `build`?, up to 64 `models` of `{model_id, state: loaded|loading|unloaded|failed, ctx, vision}`).
  `ctx` is the context of one slot, what each person gets. A 1.0 agent sends none of them and is a managed machine.
- A connector's `hello` says `proto: "1.1"`, `mode: "connector"`, `capabilities: ["config"]` (from 0.2.10 also `chunked_bodies`, `thinking`, `props`), `models: []`, no
  `settings_in_use`, empty hardware pools and zero RAM (the OS string stays). `engine` and `model_id` name the model the server
  has loaded: `loaded` when exactly one is, `loading` while one loads, else `unloaded`; they agree with `server.models`.
- The hub reads the mode from `hello` only; a `status` carrying `server` replaces the report. The agent polls its server every
  10 s, and at once after a 5xx or a dial error, and sends a `status` whenever that finds a change.
- `model_id` is the agent's own id for the server's name: lowercased, every character outside `[a-z0-9._-]` made `-`, a
  leading `.`, `_` or `-` dropped, cut to 80, `-2`, `-3`… on a clash, stable for as long as the agent runs. The hub names only ids
  the agent reported.
- Commands a connector takes: `config` (only keep-awake is used; the hub sends an idle unload of 0), `pause` and `resume`, and on
  a server in router mode `load {model_id, settings}` (the settings are ignored: the server runs its host's flags) and `unload {}`.
  On a single-model server `load` of the loaded model is `done`, of any other `unsupported`, and `unload` is `done` with no
  action. Downloads, inspects and deletes answer `unsupported`.
- To a router-mode server the agent itself appends `?autoload=false` to every relayed chat and model-list call, so the server
  never swaps a model behind the hub's claims. The hub never sends a query string.
- A connector serves only a hub whose `welcome.proto` is 1.1 or later; with an older hub it refuses every `req` locally as offline.

## Frames

| Dir | `t` | Payload |
| --- | --- | --- |
| A→G | `hello` | `agent_version, proto, platform, backend, capabilities[], supported_archs[], supported_pre_tokenizers[]?, llama_tag, hardware, engine, models[], jobs[], inflight[], last_disconnect_reason, local_pause, latest_verified_release?, mode?, runtime?, server?` |
| G→A | `welcome` | `proto, mode: normal\|update_required, ping_interval_s, limits{max_frame, max_body}, hub_version` |
| G→A | `reject` | `code, message` (then close) |
| A→G | `hw` | `pools[], cpu, ram, disk, os, driver` (also inside `hello.hardware`) |
| A→G | `status` | `engine, model_id?, jobs[], local_pause, sleeping?, settings_in_use?, server?` |
| G→A | `cmd` | `id, op, args` — `op` ∈ `download, inspect, load, unload, pause, resume, cancel, delete, update, config` |
| A→G | `cmd.ack` / `cmd.progress` / `cmd.done` / `cmd.err` | `id`, plus `pct, bytes` / `result` / `code, message, field?` |
| G→A | `req` | `id, path ∈ {/v1/chat/completions, /v1/models, /health, /props}, stream, body` or `body_parts`, `model` (only `/props`) |
| G→A | `req.body` | `id, seq, data` |
| A→G | `res.head` | `id, status, ctype` |
| A→G | `res.data` | `id, d:[…raw SSE data payloads or one body…]` |
| A→G | `res.end` | `id, reason: done\|cancelled\|error, error?` |
| G→A | `cancel` | `id` (an `r-` or a `c-` id) |
| both | `ping` / `pong` | `ts` |

The exact shapes, enums and bounds are in `schema.json`.
