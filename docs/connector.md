# Connector mode: your own llama-server behind the hub

CR Agent usually manages models on the PC itself: it downloads them, checks that they fit, and runs them in its own
sandboxed engine. In **connector mode** (ruling B88) it does none of that. You run llama.cpp's own `llama-server` yourself,
on any hardware and with any flags (an Intel or AMD card, a 512k context, MTP, a vision projector), and the agent only
passes the hub's requests to that one server. The hub stays the router: sign-in, keys, who may use the machine, taking
turns, the queue and usage all work as on any machine. Downloads, the fit check, load settings and the engine choice do not
apply, and the hub does not show them.

Your server is yours, and so is what it logs. On a managed machine the agent starts the engine without prompt logging; here
the hub's machine card and privacy page say: this PC runs its own server; its owner decides what it logs.

## With Docker, beside your server

The agent runs as a second container next to your `llama-server`. It needs no GPU, no model folder and no `user:` line: only
a state folder and the network to reach your server and the hub. Add this service to the compose file of your server
(`compose.connector.minimal.yaml` in the repository), with your server's service name and port in `CR_SERVER` and the code
from the hub's *Add a machine* in place of `<pairing code>` (the hub's setup page shows it filled in):

```yaml
services:
  cr-agent:
    image: ghcr.io/cheetahrunout/cr-agent:latest
    command: ["run", "--no-tray"]
    restart: unless-stopped
    environment:
      CR_SERVER: "llama-server:8080"      # host:port of your own server
      CR_PAIR_CODE: "<pairing code>"      # used once
    volumes: ["./cr-agent-state:/data"]
```

Then, within the 10 minutes the code lasts:

```sh
docker compose up -d
docker compose exec cr-agent cragent status
```

`./cr-agent-state` is a plain folder beside the file; Docker makes it, owned by root. The agent starts as root only to give
that folder to its own user (65532), then drops to that user for good, with every capability cleared and no new privileges,
before it does anything else (`docs/docker.md`, *How the agent starts*). It needs no digest either: it hashes its own
programs and compares them with the signed record of its version, and `cragent status` says whether it is a signed image.
The image is the one of the full container host (`docs/docker.md`): it also holds the engine, which a connector never
starts, so it is larger than the connector alone would need (about 1.7 GB).

The code is used once. The agent saves its machine key in `./cr-agent-state`; after that the variable is ignored (the log
says so once), and you can leave it out. A code the hub refuses leaves the agent running and unpaired, and the log says
why; get a new code and start it again with that one. If the container restarts in the middle of pairing, it presents the
same key again rather than spending the code twice.

`docker compose logs cr-agent` shows the agent's log; it is also in `./cr-agent-state/logs/`.

`docker compose exec cr-agent cragent status` says whether it is paired, whether your server answers, and what it offers
the hub (each model's id, state, context per person and whether it takes images); `cragent pair <code>`, `unpair`, `pause`
and `resume` work as for the full container (`docs/docker.md`, *Approvals and everything the tray does*).

### The locked-down file, with a server key

`compose.connector.yaml` in the repository is the stricter example, with the server beside it: the agent with a read-only
root, no capability from the start (`user: "65532"`, `cap_drop: [ALL]`), the image pinned by digest, a health check, and
your server's API key as a Docker secret:

```yaml
services:
  llama:                         # your own server: your image, your flags, your hardware
    image: ghcr.io/ggml-org/llama.cpp:server-intel
    command: ["--host", "0.0.0.0", "--port", "8080",
              "-m", "/models/Qwen4-35B-A3B-Q8_0.gguf", "-c", "524288", "-np", "1",
              "--api-key-file", "/run/secrets/llama_key"]
    devices: ["/dev/dri:/dev/dri"]
    volumes: ["/srv/models:/models:ro"]
    secrets: [llama_key]
    restart: unless-stopped

  cr-agent:                      # talks to the hub, holds the machine key, runs no model code
    image: ghcr.io/cheetahrunout/cr-agent@sha256:…   # the digest from the release notes
    command: ["run", "--no-tray"]
    restart: unless-stopped
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    user: "65532"
    environment:
      CR_SERVER: "llama:8080"
      CR_SERVER_KEY_FILE: /run/secrets/llama_key
      CR_PAIR_CODE: "${CR_PAIR_CODE:-}"
    secrets: [llama_key]
    volumes: ["cr-agent-state:/data"]
    depends_on: [llama]

secrets:
  llama_key:
    file: ./llama_key.txt        # one line: the key your server takes; leave both secrets out for a server without one

volumes:
  cr-agent-state:
```

Start it with the code once: `CR_PAIR_CODE=K7M2-9QWD-X3 docker compose up -d`. A server with an API key needs
`CR_SERVER_KEY_FILE` in the minimal file too, with the secret.

### The variables

| Variable | What it does |
| --- | --- |
| `CR_SERVER` | `host:port` of your server, and nothing else: no `http://`, no path, no user name. Set, it makes the agent a connector. |
| `CR_SERVER_KEY_FILE` | A file holding your server's API key (a Docker secret). The key goes only to `CR_SERVER`, as `Authorization: Bearer`, and is never logged or sent to the hub. |
| `CR_PAIR_CODE` | The pairing code from the hub, used once. |
| `CRAGENT_HOME` | The state folder; `/data` in the image. |
| `CR_RUNTIME` | `container` in the image; the hub shows the machine as running in a container. |

## On Windows

Run your `llama-server` as you like, then choose **Use my own llama-server…** in CR Agent's tray menu. Type its address
(`127.0.0.1:8080` for one on the same PC), choose its key file if it has one, and confirm. CR Agent restarts as a
connector; the tray's status line and About say *own server at* the address and whether it answers.
**Let CR Agent manage models again…** switches back. Your models folder and downloaded models stay where they are.

## What the agent reads from your server

Every 10 seconds, and at once after an error, the agent reads `/health`, `/v1/models` and `/props`, and reports to the hub
which models your server offers, which one is loaded, the context each person gets (the context of one slot) and whether it
takes images. It sends a status to the hub whenever that changes, including when your server stops answering. It reads
`/slots` only when `/props` does not say how many slots there are, and then only counts them: what they hold (the prompts
being worked on) is not kept, logged or passed on. With slots off, one person uses the machine at a time.

People at once: the smaller of 4 and your server's slots (`-np`). Each gets your server's own context per slot.

Set `-np` yourself and leave `-kvu` (`--kv-unified`) off when `-np` is above 1. Without `-np`, llama.cpp picks the number of
slots itself and gives them one shared cache, and with `-kvu` it does so too: then every slot says it has the whole cache,
which the people using it share. A server with one model does not say whether its cache is shared, so the hub would offer
each person more context than they get when several use it at once. In router mode the agent reads `-c`, `-np` and `-kvu`
from the command line your router starts each model with and reports the cache divided by the slots.

Your server's model names become ids the hub accepts: `ggml-org/MY-MODEL-GGUF:Q8_0` is shown as
`ggml-org-my-model-gguf-q8_0`. A server started with one model (`-m`) names it by the path you gave; the agent then reports
only the file's name (`/models/Qwen4-35B-A3B-Q8_0.gguf` is shown as `qwen4-35b-a3b-q8_0`, and a split model without its
`-00001-of-00003`), never the folders. `--alias` sets the name yourself, and wins.

In router mode the context the hub is offered for a model that is not loaded comes from your router's `-c` and `-np` for that
model. A router also lists the models in your Hugging Face cache beside `--models-dir`: they are your server's models too,
and the hub is offered them.

## One model, or several (router mode)

- A server started with one model (`-m`) serves that model. The hub cannot change it: to offer another, restart your server
  with it, and the hub sees the change within 10 seconds.
- A server in llama.cpp's **router mode** (started without `-m`, with `--models-dir` or a presets file) lists several models.
  The hub may then ask it to switch to another model it listed, when someone sends a message to that model and nobody else
  holds the machine, or when you choose Load in the hub. The agent unloads the other models first and waits until they are out, so one is in at a
  time and a server limited with `--models-max 1` has room (while it says its model limit is reached, the agent asks again
  until the load deadline), and sends the server only the model's name: your server uses its own flags. To every chat and model-list call the agent
  adds `?autoload=false` itself, so your server never loads a model behind the hub's back.

## The rules that keep it safe

- The address is yours, set in the compose file or the tray. No message from the hub can set, read or change it. The
  agent's connection to your server dials only that address, follows no redirect, uses no proxy, and speaks plain http.
  Keep your server on a private network (the compose network above), not open to the internet.
- The hub names only model ids the agent reported. Request paths stay the same closed list as on a managed machine, and the
  chat body the same list of fields. `/props` (agent 0.2.10) is asked of your server as `/props?model=<its name>&autoload=false`,
  so asking never loads a model, and the hub gets only the chat template (at most 128 KiB), the context per person, whether
  it takes images and the hub's own id of the model: never your server's name for it, its paths, or what its slots hold.
- A connector serves only a hub new enough to know what it is (protocol 1.1). With an older hub it refuses every request
  and the log says the hub is too old.
- There is no self-update inside the container. The agent checks the signed image record daily, and `cragent status`
  says when a newer image is published: with the `:latest` tag run `docker compose pull` and `docker compose up -d` (a
  compose file pinned by digest: write the new digest in it first; the status shows it).
