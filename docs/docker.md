# CR Agent in Docker: hosting from a Linux machine

CR Agent can host models from Linux in two containers made from one image (ruling B86). This is the way to host from Linux,
and the case it is built for. On Windows the installed agent remains the better choice; Docker Desktop on Windows can run the
containers, with the limits listed below.

If you already run llama.cpp's own `llama-server` and only want the hub to route to it, you need one small container, not
these two: see `docs/connector.md`.

## What runs

| Service | What it does | What it has | What it does not have |
| --- | --- | --- | --- |
| `agent` | talks to the hub, holds the machine key, downloads and checks models, builds the engine's command line, relays requests | the network, the state volume (`/data`), the model volume (`/models`), the socket volume (`/run/cr`) | the GPU; it runs no model code |
| `engine` | runs `llama-server`, the pinned llama.cpp b13056, when the agent asks | the GPU, the model volume read-only, the socket volume | the network (only the loopback interface), the machine key, the state volume, any capability, a writable root |

In the engine container a small runner, `crengine`, takes the agent's requests on a Unix socket in the shared volume. It starts
only `llama-server`, from its fixed place in the image, never through a shell, and only with arguments from the closed list
the agent itself uses; the hub never names a path, a flag or an address. When the agent's connection to it closes, for any
reason, the runner kills the engine: if the agent stops, the model stops.

Everything from the engine container is untrusted to the agent: a model can take over the engine. The agent reads the
runner's messages with fixed types and sizes, checks with the kernel that the engine's socket is held by the services' own
user, filters the engine's log as on Windows, and the runner itself refuses any request that comes from a process it started.

## Requirements

- An NVIDIA card. AMD and Intel cards are not supported by this image; for them, run your own `llama-server` and use the
  connector.
- The NVIDIA driver 580 or newer (the 620 series for RTX 20 cards), as for the Windows agent.
- **Linux**: Docker Engine with the Compose plugin, and the NVIDIA Container Toolkit, so that `docker run --rm --gpus all
  ubuntu nvidia-smi` shows your card.
- **Windows**: Docker Desktop with the WSL 2 backend. Read *On Windows* below first.

## Start it

1. Put `compose.minimal.yaml` from the repository in a folder of its own, as `compose.yaml`:

   ```yaml
   services:
     agent:
       image: ghcr.io/cheetahrunout/cr-agent:latest
       command: ["run", "--no-tray", "--models-dir", "/models"]
       restart: unless-stopped
       environment:
         CR_PAIR_CODE: "<pairing code>"
       volumes: ["./cr-agent-state:/data", "./models:/models", "cr-run:/run/cr"]
       depends_on: [engine]
     engine:
       image: ghcr.io/cheetahrunout/cr-agent:latest
       entrypoint: ["/usr/local/bin/crengine"]
       restart: unless-stopped
       network_mode: none
       read_only: true
       cap_drop: [ALL]
       security_opt: ["no-new-privileges:true"]
       user: "65532"
       gpus: all
       volumes: ["./models:/models:ro", "cr-run:/run/cr"]
   volumes:
     cr-run:      # the two programs' sockets: a Unix socket does not work in a folder shared from Windows
   ```

2. In the hub, choose *Add a machine*, type the machine's name, and put the code it shows in place of `<pairing code>`
   (the hub's setup page shows this file with the code filled in). Then, within 10 minutes:

   ```sh
   docker compose up -d
   docker compose exec agent cragent status
   ```

That is all: no `.env`, no digest, no `user:` line. The agent keeps its state in `./cr-agent-state` and its models in
`./models`, plain folders beside the file. Docker makes them, owned by root; the agent starts as root only to give them to
its own user (65532) and then drops to that user for good, with every capability cleared and no new privileges, before it
does anything else (*How the agent starts*, below). The engine runs as 65532 from the start, with no network, no capability
and a read-only root, as before.

The code is used once. The agent keeps its machine key in `./cr-agent-state`, as a file only its user can read; after that
the variable is ignored and you can leave it out. A code the hub refuses leaves the agent running and unpaired, and its log
and `cragent status` say so: get a new code and run `docker compose exec agent cragent pair <code>`.

Without a code the agent starts unpaired and waits; `cragent status` says `Not paired`.

`docker compose logs agent` shows the agent's log; it is also in `./cr-agent-state/logs/`.

**On Docker Desktop**, keep this folder on the Linux side (in your WSL distribution, such as `\wsl$\Ubuntu\home\you\cr`),
not on drive C:: models read from a Windows folder load 15 to 20 times slower (below, *Models*). The socket volume `cr-run`
is a named volume for the same reason: a Unix socket does not work in a folder shared from Windows.

### The locked-down file, for those who want more

`compose.yaml` in the repository is the earlier, stricter form: both services with a read-only root and no capability from the
start (`user: "65532"`, `cap_drop: [ALL]`, `no-new-privileges`), named volumes, the image pinned by its digest in a `.env`
beside it (`CR_IMAGE_DIGEST=sha256:…`), a health check and an optional Hugging Face token secret. It keeps working as it did:
a compose file that sets `user:` starts the agent as that user, and the first step has nothing to do. With it, start with
`CR_PAIR_CODE=K7M2-9QWD-X3 docker compose up -d` (in PowerShell: `$env:CR_PAIR_CODE="K7M2-9QWD-X3"; docker compose up -d`).

### How the agent starts

The image has no `USER`: the agent starts as root, with the capabilities Docker gives every container. Its first step, before
it reads a setting or opens a socket, and also before `cragent status` and every other command run with `docker compose
exec`:

1. gives `/data` and `/run/cr`, and every file and folder in them, to 65532 where root owns them, and the folder `/models`
   itself (not the files in it); it never follows a link, stays on that volume, and leaves files of other users and files
   with several hard links alone;
2. empties the capability bounding set, sets `no_new_privs`, drops every supplementary group, and becomes 65532 (user, group,
   saved and effective ids) on every thread, which clears the permitted and effective capabilities; it clears the
   inheritable and ambient ones too;
3. reads its own `/proc/self/task/*/status` and stops, starting nothing, unless every thread is 65532 with no capability and
   `NoNewPrivs: 1`.

It needs only `CHOWN`, `SETUID` and `SETGID` for this (and `SETPCAP` to empty the bounding set; without it the bounding set
stays as Docker set it, which no exec can use after `no_new_privs`). The engine's runner refuses to run as root at all.

## Approvals and everything the tray does

There is no tray in a container. What the tray asks you on Windows, you answer with a command run in the agent's container.
The words are the same as on Windows (`docs/cli.md`), with or without dashes: `cragent status` is `cragent --status`, and
`cragent --help` lists them all:

```sh
docker compose exec agent cragent status            # what the agent is doing, the image it runs, and any newer image
docker compose exec agent cragent pair <code>       # pair, or pair again
docker compose exec agent cragent unpair
docker compose exec agent cragent approvals         # downloads waiting for your answer
docker compose exec agent cragent approve [id]      # allow one (the oldest without an id)
docker compose exec agent cragent deny [id]
docker compose exec agent cragent models scan       # GGUF files you put in the model volume yourself
docker compose exec agent cragent models add <file> ...   # or: models add --all
echo hf_xxx | docker compose exec -T agent cragent hf-token   # a Hugging Face token, from stdin; --clear removes it
docker compose exec agent cragent pause
docker compose exec agent cragent resume
docker compose exec agent cragent changelog
```

A download from a publisher outside the built-in list waits for your answer for 10 minutes, as the tray's dialog does: the
log and `cragent approvals` show the same question, with the repo, the files and their size from the agent's own look at
Hugging Face. Allow is remembered for that repo, commit and file. No answer is a Deny, and the hub offers *Ask again*.

These commands reach the running agent over a Unix socket in its state folder, mode 0600, in a folder only the agent's user
can open, inside the agent's container. Running them needs control of Docker on that machine, which is your own act. No
message from the hub can reach that socket or give an approval.

The Hugging Face token can also be a Docker secret: put it in `hf_token.txt` beside `compose.yaml`, and uncomment the
`secrets` lines there. A token stored with `cragent hf-token` takes precedence. The token goes only to huggingface.co, never
to the hub and never into the engine container.

## Models

With the minimal file, models live in `./models` beside it. On Linux that folder is as fast as any. On Docker Desktop, a
folder on drive C: makes every load 15 to 20 times slower (90 to 112 s against 6 s for an 18 GB model, measured) and its pages
count against the VM's memory: keep the folder on the Linux side, or use `compose.yaml`, whose models are in the named volume
`models`.

Models the hub asks for are downloaded there by the agent. To add a GGUF file you already have, copy it into `./models` (with
the locked-down file, into the volume) and add it:

```sh
cp /path/to/your-model.gguf ./models/          # the minimal file
docker run --rm -v cr-agent_models:/models -v /path/to/your/files:/src:ro --user 65532 --entrypoint cp \
  ghcr.io/cheetahrunout/cr-agent:latest /src/your-model.gguf /models/      # compose.yaml's volume
docker compose exec agent cragent models scan
docker compose exec agent cragent models add your-model.gguf
```

Adding checks the file and hashes it once; the hub then lists it for this machine.

## Updating

A container never updates itself. The image is published under two tags, `:<version>` and `:latest`, both on the digest the
signed record of that version names. Once a day, and at every start, the running agent fetches the signed image record
(`image.json`) of the newest release from the same GitHub releases the Windows agent updates from, and checks its signature
with the release key compiled into it. The hub has no part in this. When a newer image is published, `cragent status` shows
its version and digest and the two commands that move to it:

```sh
docker compose pull
docker compose up -d
```

(With `compose.yaml`, which pins the image by digest, first write the new digest in the `.env`: `cragent status` shows the
line.)

The hub's *Update* button is not offered for a container host; if an older hub sends the update anyway, the agent answers
*update by host*: you pull the new image, and nothing is changed by the hub.

`cragent status`, the log and `hello.image.verified` also say whether the image you run is a signed one. At start the agent
hashes its own two programs, `/usr/local/bin/cragent` and `/usr/local/bin/crengine`, and compares them with the files of the
signed record of its own version: equal is a signed image, and the hub is told the record's digest; different, or no record,
is not. No digest from you is needed; `CR_IMAGE_DIGEST` is still read when given (for a record of 0.2.9, which names no
files, and to warn when it names another digest than the record).

## What the container cannot do

- **Pick one of several cards by number in Docker Desktop.** Docker Desktop passes all cards or none. Set
  `CUDA_VISIBLE_DEVICES` in the engine service to show it one card; whether the other card is then isolated was not
  checked.
- **Measure the engine's own graphics memory.** In a container the per-process query of `nvidia-smi` returns nothing, so the
  agent sees only the whole card's free memory (which is the truth for a free-memory check) and cannot confirm a CUDA context
  per process. It checks the card through the engine's runner instead.
- **Keep the machine awake.** The hub's keep-awake setting does nothing in a container.
- **See sleep coming.** Linux gives a container no notice. The agent notices the clock jump after the machine wakes, drops
  its old connection, reconnects and checks a model that stayed loaded before it is used again.
- **Run the engine at low integrity, or allow another model folder.** The engine container is the only isolation, and there
  is nothing weaker; the model folder is the volume.
- **Update itself, or be updated by the hub.** You pull the new image.

## On Windows, with Docker Desktop

It works: the trial on an RTX 5090 found the GPU working in the fully locked-down engine container, about 2 % slower than the
Windows agent for a large model. But it is the weaker choice there, and the Windows agent remains the recommendation:

- **Half the RAM.** Docker Desktop's VM gets half of your PC's memory unless you raise it in `%UserProfile%\.wslconfig`
  (`[wsl2]` then `memory=48GB`, for example). The fit check sees the VM's memory, not the PC's.
- **The disk does not give space back.** Models in the volume live in Docker's virtual disk (`docker_data.vhdx`), which grows
  as you add them and does not shrink when you delete them.
- **Free disk space is overstated.** Inside the VM, the volume reports the virtual disk's size (about 1 TB), not what is free
  on drive C:.
- **A signed-in user.** Docker Desktop and its VM run in the session of the user who is signed in. Treat hosting without a
  signed-in user as unsupported.
- **One card choice**, as above.
- Sleep and wake of a Windows PC with the containers running were not tested.

## How it is built and trusted

The owner builds the image on their own PC, from the reviewed checkout (`scripts/build-image.ps1`): the two llama.cpp Linux
archives are checked against `engine.lock` before Docker sees them and again inside the build, Microsoft Defender scans
everything the image packs, and the bases are pinned by digest. The script tags the image `:<version>` and `:latest` on the
owner's PC only, copies the two programs out of the built image, and writes `image.json` with the image's digest and the
programs' SHA-256; the owner signs it with the release key, offline, as a release (`signtool sign-image`, which refuses a
record without the programs), checks it (`signtool verify-image`, which can hash the copied programs again), pushes both tags
and publishes the record beside the release. Nothing is signed by CI.

The record (`image.json`):

```json
{ "kind": "cr-agent-image", "version": "0.2.10", "release_seq": 2, "platform": "linux-amd64",
  "image": "ghcr.io/cheetahrunout/cr-agent", "digest": "sha256:…",
  "engines": [ { "id": "llama", "tag": "b13056", "sha256": ["b89d95db…", "3641ea2a…"] } ],
  "protocol": "1.1",
  "files": [ { "path": "/usr/local/bin/cragent", "sha256": "…" }, { "path": "/usr/local/bin/crengine", "sha256": "…" } ] }
```

signed in the minisign form of a release manifest, `image.json.minisig`, with the trusted comment
`product=cr-agent-image version=<version> release_seq=<n>`. A record of 0.2.9 has no `files` and stays valid.

## What was proven on the owner's PC (2026-12-08)

Windows 11, RTX 5090 (driver 621.14), Docker Desktop with engine 29.7.2 and the WSL 2 backend; the image built with
`scripts/build-image.ps1` from the committed checkout, never pushed. Measured unless marked otherwise.

**The build.** The two b13056 Linux archives matched `engine.lock`; the image build unpacked 55 files and 10 links; Defender
scanned the 69 packed files (917 MB) and the two archives and flagged nothing; build with a warm cache about 80 s. The image
is 1.73 GB. `llama-server --version` in it: `1.1.1-dev (build 13056, commit d7e1e799b)`, running with the libgomp of the
pinned Debian build image.

**The full host without a hub** (`compose.yaml`, the release image, no pairing code): the agent stayed up, healthy, and said
`Not paired` in its log and in `cragent status`. `status` read the card through the engine service's runner: `NVIDIA driver:
621.14`. The model (SmolLM2 360M Q8_0) copied into the models volume was listed by `cragent models scan` and added by `models
add`; `approvals` said nothing waited and `approve`/`deny` answered exit 1; `pause` and `resume` worked; an unknown command is
refused. The control socket is `srw-------` in a `drwx------` folder; `cragent status` run as root (no capabilities) or as
another user was refused by the kernel (`permission denied`). The machine key and the other secrets are files of mode 0600 in
the state volume. The image record check reached GitHub and found no record (404), so the status says the image is NOT
verified: no image record has been published yet.

**The full host driven by a stand-in hub** (the debug image, the same compose file, `fakehub` run inside the agent container,
where a debug build accepts a hub on 127.0.0.1; paired with `cragent pair K7M2-9QWD-X3`):

- hello: `proto 1.1`, `runtime container`, `image {digest, version 0.2.9, verified false}`, the RTX 5090 with 32,607 MiB and
  driver 621.14 from the runner's `nvidia-smi --query-gpu`, 16 logical and 8 physical cores, 30,861 MB RAM (the VM's).
- load: the runner started `llama-server` with the agent's 33 arguments; healthy on its own socket in the shared volume after
  0.6 to 0.9 s, the load done in 1.0 to 1.35 s; the card's memory rose from 2,201 to 3,480 MiB (1,279 MiB, as the trial's
  CUDA run).
- a streamed chat: first payload after 46 to 56 ms, 116 payloads at about 780 to 855 a second;
- a stream cancelled after its first tokens: `res.end cancelled` 1 ms after the cancel;
- the hub's `update`: answered `update_by_host`;
- unload: the runner reported the engine ended (code 137), the card back at 2,205 MiB.
- The engine container: network mode `none` (only `lo`), no name resolution, read-only root, every capability set empty,
  `NoNewPrivs 1`, user 65532, `/models` read-only (`touch` refused), no state volume (its `/data` is the image's empty folder,
  no key anywhere), no published port; the agent container published no port either.
- With a model loaded, `docker kill` of the agent container: the runner logged the engine's end 72 ms after the container
  stopped, the card went back to 2,205 MiB, and the engine's socket was removed. The runner itself stays up for the next agent.

**The connector** (`compose.connector.yaml`'s shape with the release image as the agent and this image's `llama-server` as
the host's own server, on the GPU, `-c 8192 -np 2`, `--alias my-org/Small-Model:Q8_0`, with an API key file; a decoy HTTP
server on the same network): `cragent status` said `Relaying to your own server at llama:8080 (it answers)`, one model,
2 slots, build b13056-d7e1e799b, the model offered as `my-org-small-model-q8_0`, loaded, 4,096 context per person, no images.
The decoy logged no request in a minute of the agent's polling, and logged the one request made to it by hand.

**Not proven here, because the hub that speaks it is not deployed:** pairing by code against the real hub, the hub's pages for
a container host (the Docker tab, the download page's compose file, the machine page), a verified image record (none is
signed or published yet), the hub's handling of `hello.image`. Also not tried: plain Linux with the NVIDIA Container Toolkit
(the first real Linux host is the check that matters most), sleep and wake, two cards, gated downloads with a token.

## What was proven on the owner's PC (2026-12-09, agent 0.2.10)

Docker Desktop (engine 29.7.2, WSL 2), RTX 5090, driver 621.14. The image built with `scripts/build-image.ps1 -Version 0.2.10`
from a scratch clone holding the uncommitted 0.2.10 work (the script builds only a committed checkout), never pushed: the
engine archives matched `engine.lock`, Defender scanned 71 files and flagged nothing, the image was tagged
`ghcr.io/cheetahrunout/cr-agent:0.2.10` and `:latest` on the PC only, and `image.json` was written with its digest and the
SHA-256 of the two programs copied out of the image. `sha256sum` of `/usr/local/bin/cragent` and `/usr/local/bin/crengine`
in a running container gave the same two values.

**The connector, from `compose.connector.minimal.yaml` unchanged** (in a folder on drive C:, beside `llama-server` from
`ghcr.io/ggml-org/llama.cpp:server-cuda` with SmolLM2 360M on the GPU, `-c 8192 -np 2`; a second file added only that server
and an empty `CR_PAIR_CODE`, so no hub was asked): Docker made `./cr-agent-state`, owned by root inside; the agent's first
line was `cragent: /data: 1 entries owned by root given to 65532`; it wrote its state there (mode 0600 files, 0700 folders,
all 65532). `/proc/1/status` of the agent: `Uid 65532 65532 65532 65532`, `Groups` empty, `CapInh`, `CapPrm`, `CapEff`,
`CapBnd` and `CapAmb` all `0000000000000000`, `NoNewPrivs 1`. `docker compose exec cr-agent cragent status` (run as root by
Docker, dropped first) said `Relaying to your own server at llama-server:8080 (it answers)`, one model, 2 slots, `smollm2-360m-q8_0
loaded, 4096 context per person`, and `NOT a signed image of version 0.2.10: no signed image record of version 0.2.10 has
been found` (none is published). With `user: "65532"` added the agent ran as before (no first step; Docker's bounding set and
`NoNewPrivs 0`, as 0.2.9); with `user: "0"` it dropped as without the line. State made by an earlier run as root (every file
chowned to 0 by hand, one new file of mode 0600) was taken over at the next start: `8 entries owned by root given to 65532`.

**The full host, from `compose.minimal.yaml`** with the debug image of the same code in both services (a second file set the
image, an empty `CR_PAIR_CODE` and the debug build's local hub): `./cr-agent-state` and `./models` made by Docker and given
to 65532 by the first step; the agent dropped as above; `cragent status` read the driver through the runner; SmolLM2 copied
into `./models` was added with `cragent models add`. `fakehub -scenario container` run in the agent container as 65532, then
`cragent pair K7M2-9QWD-X3`: hello `image {"verified":false,"version":"0.2.10"}` (no digest: not a signed image), load done
in 4.5 s through the runner on the GPU, a streamed chat (first payload 59 ms, 116 payloads), a cancel answered `cancelled` in
2 ms, `update_by_host`, unload, `PASS`. The engine container unchanged: `crengine` as 65532, every capability set empty,
`NoNewPrivs 1`, only `lo`, `/models` and the root read-only, `network=none readonly=true capdrop=[ALL]
secopt=[no-new-privileges:true] user=65532`.

**The socket volume.** A form without the named volume worked on Docker Desktop: the engine with an anonymous volume at
`/run/cr` and the agent with `volumes_from: [engine]` (the agent's own `./models` bind then wins over the engine's read-only
one). It is not used: the hub's setup page already shows the file with `cr-run`, an anonymous volume is left behind by
every `docker compose down` without `-v`, and it was not run on a Linux host.
