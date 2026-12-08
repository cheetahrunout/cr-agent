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

1. Put `compose.yaml` from the repository in a folder of its own.
2. Beside it, make a file named `.env` with one line, the image's digest from the release notes:
   `CR_IMAGE_DIGEST=sha256:…`. The compose file pins the image by that digest, never by a tag, because a tag can be moved.
3. In the hub, choose *Add a machine*, type the machine's name, and copy the code. Then, within 10 minutes:

   ```sh
   CR_PAIR_CODE=K7M2-9QWD-X3 docker compose up -d
   docker compose exec agent cragent status
   ```

   (In PowerShell: `$env:CR_PAIR_CODE="K7M2-9QWD-X3"; docker compose up -d`.)

The code is used once. The agent keeps its machine key in the state volume, as a file only its user can read; after that the
variable is ignored and you can leave it out. A code the hub refuses leaves the agent running and unpaired, and its log and
`cragent status` say so: get a new code and run `docker compose exec agent cragent pair <code>`.

Without a code the agent starts unpaired and waits; `cragent status` says `Not paired`.

`docker compose logs agent` shows the agent's log; it is also in the state volume under `logs/`.

## Approvals and everything the tray does

There is no tray in a container. What the tray asks you on Windows, you answer with a command run in the agent's container:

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

Models live in the named volume `models`, never in a folder of your PC mounted into the container: on Docker Desktop a
Windows folder makes every load 15 to 20 times slower (90 to 112 s against 6 s for an 18 GB model, measured), and its pages
count against the VM's memory.

Models the hub asks for are downloaded into the volume by the agent. To add a GGUF file you already have, copy it into the
volume and add it:

```sh
docker run --rm -v cr-agent_models:/models -v /path/to/your/files:/src:ro --user 65532 --entrypoint cp \
  ghcr.io/cheetahrunout/cr-agent@sha256:… /src/your-model.gguf /models/
docker compose exec agent cragent models scan
docker compose exec agent cragent models add your-model.gguf
```

Adding checks the file and hashes it once; the hub then lists it for this machine.

## Updating

A container never updates itself. Once a day, and at every start, the running agent fetches the signed image record
(`image.json`) of the newest release from the same GitHub releases the Windows agent updates from, and checks its signature
with the release key compiled into it. The hub has no part in this. When a newer image is published, `cragent status` shows
its version and digest, the line to write in the `.env` beside `compose.yaml`, and the two commands that move to it:

```sh
# in .env: CR_IMAGE_DIGEST=sha256:<new digest>
docker compose pull
docker compose up -d
```

The hub's *Update* button is not offered for a container host; if an older hub sends the update anyway, the agent answers
*update by host*: you pull the new image, and nothing is changed by the hub.

`cragent status` also says whether the image you run is a signed one: the agent compares the digest your `.env` names with
the signed record of its own version. It cannot see its own image from inside the container, so this checks your compose
file's pin, and Docker checks that what it runs is the image of that digest.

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
everything the image packs, and the bases are pinned by digest. The script writes `image.json` with the image's digest; the
owner signs it with the release key, offline, as a release (`signtool sign-image`), checks it (`signtool verify-image`),
pushes the image and publishes the record beside the release. Nothing is signed by CI.

The record (`image.json`):

```json
{ "kind": "cr-agent-image", "version": "0.2.9", "release_seq": 1, "platform": "linux-amd64",
  "image": "ghcr.io/cheetahrunout/cr-agent", "digest": "sha256:…",
  "engines": [ { "id": "llama", "tag": "b13056", "sha256": ["b89d95db…", "3641ea2a…"] } ],
  "protocol": "1.1" }
```

signed in the minisign form of a release manifest, `image.json.minisig`, with the trusted comment
`product=cr-agent-image version=<version> release_seq=<n>`.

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
