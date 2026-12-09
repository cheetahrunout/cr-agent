# CR Agent on the command line

Issue #7. The tray agent stays as it is: the Start menu shortcut, double-clicking and the start at sign-in run it with its
icon. The command line is a second way in to the same install, with the same key, models, settings and updates. Someone who
never opens a terminal sees no difference.

The words are one table (`internal/cli`): every option has two spellings, `cragent --status` and `cragent status`, on Windows
and in the container alike, and `cragent --help` prints the table. A variable of the same meaning (`CR_...`) sets an option
the same way; an option typed on the line wins over the variable.

## Windows

The installer puts a small console program, `bin\cragent.exe`, in the install folder (`%LOCALAPPDATA%\cr-agent\bin` by
default) and adds that folder to your own PATH (per user, no administrator; the uninstaller takes it out again). Open a new
terminal after installing: Windows Terminal, PowerShell or cmd.

```
cragent --pair <code>                       # once, with a code from the hub's Add a machine; then runs
cragent                                     # runs in this window; close it to go offline
cragent --own-server 127.0.0.1:8080         # your own llama-server instead
cragent --help                              # every option
```

`cragent` with no option runs the agent **in that window**, without a tray icon. The PC is online while the window is open;
Ctrl+C or closing the window takes it offline cleanly: the engine stops and the hub sees the PC go. Log lines go to the window
as plain text, and to `logs\agent.log` as JSON, as in the tray.

While it runs, single keys in the window:

| Key | Does |
| --- | --- |
| `s` | status |
| `p` | pause hosting (as the tray's Pause hosting: no new requests, the GPU is freed) |
| `r` | resume |
| `a` | the downloads waiting for your answer |
| `h` | the keys |
| `q` | quit (as Ctrl+C) |

A download from a publisher outside the built-in list (rulings B13, B14) is asked in the window, with the tray dialog's own
text and its 10-minute deadline:

```
Allow download owner/repo > file.gguf (9.0 GB, unknown publisher)? [y/N]
```

`y` (or `yes`) allows it; anything else denies it; no answer within 10 minutes denies it. Your typed answer in the PC's own
window is your act, like the tray's click. `cragent --approve <id>` from another window answers it too.

### One agent per PC

One agent runs per install, in the tray or in a window. `cragent` while the tray agent runs says so and changes nothing:

```
CR Agent is running in the tray. Quit it there (or run cragent --stop) and run this again.
```

Commands that read, or change a saved setting, work either way: they reach the running agent through a channel of this PC and
this user only (below), or, with none running, the install's settings directly. A setting for a run given while an agent
runs (`--pair`, `--own-server`, `--managed`, `--update`) is handed to that agent, which applies it where it runs. An agent
before 0.2.11 has no such channel: `cragent --status` then shows what the settings say, and `cragent --stop` closes it as the
installer does.

### Updates

`cragent --update` checks, downloads and verifies the newest signed release exactly as the tray's Install update does (the
same signatures, the same rules), switches the install to it, and the new version starts in the same window, under the same
health gate and rollback as in the tray. If the agent runs in the tray (or another window) when you type it, that agent
installs the update and starts again where it runs, so the PC is online again the way it was. `cragent --check-update` only
says whether there is one. An update also replaces `bin\cragent.exe`.

## The options

"exits" options do their one thing, print what they did, and end with exit code 0, or 1 with the reason. "runs" options set
something and then run the agent in the window. A wrong option or value ends with 2 and starts nothing.

| Option | Variable | What it does | Then |
| --- | --- | --- | --- |
| `--help`, `-h` | | The overview of every option, grouped, with one line each and examples | exits |
| `--version` | | Agent version, engine (llama.cpp tag), protocol | exits |
| `--status` | | Paired or not, machine name, where it runs, mode (managed or own server), engine and loaded model, models, Strata, update available | exits |
| `--pair <code or pairing string>` | `CR_PAIR_CODE` | Pairs this PC (used once; a PC with a key ignores it: `--unpair` first to pair again) | runs |
| `--unpair` | | Forgets this PC's key | exits |
| `--own-server <host:port>` | `CR_SERVER` | Connector mode with your own llama-server at that address; saved | runs |
| `--server-key-file <path>` | `CR_SERVER_KEY_FILE` | The key your server takes, read from a file | with `--own-server` |
| `--managed` | | Back to CR Agent running the models itself; saved | runs |
| `--models` | | Lists the models on this PC with their state and size | exits |
| `--add-model <file or folder>` | | Adds GGUF files already in the model folder (B64); a folder adds every file found in it; typing it is the approval | exits |
| `--remove-model <id>` | | Forgets a model; a file you added yourself is never deleted (a download's files are) | exits |
| `--models-dir <folder>` | | Where downloads go; saved | runs |
| `--hf-token` | `CR_HF_TOKEN_FILE` | Asks for a Hugging Face token without showing it (or reads it from the file, or from stdin); stored as the tray stores it | exits |
| `--hf-token-clear` | | Forgets the token | exits |
| `--strata on\|off` | | Turns the optional Strata engine on (fetched from CR Agent's own signed release) or off | exits |
| `--check-update` | | Says whether a newer signed release exists | exits |
| `--update` | | Installs the newest signed release now and starts it again in the same window | runs the new version |
| `--autostart on\|off` | | The tray agent at sign-in | exits |
| `--log-level info\|debug` | `CR_LOG_LEVEL` | What the window (and the log) shows | runs |
| `--stop` | | Asks the running agent (tray or window) to quit, as the tray's Quit does | exits |
| `--pause` / `--resume` | | Stops taking new requests / takes them again (as the tray); with no agent running, saved for its next start | exits |
| `--approvals` | | Lists downloads waiting for the host's yes | exits |
| `--approve [id]` / `--deny [id]` | | Answers one (the oldest without an id); typing it is the host's own act | exits |
| `--logs` | | Prints the log folder's path and opens it in Explorer (`--logs --no-open` only prints) | exits |
| `--changelog` | | What changed in each version | exits |

`--add-model` looks only in the model folder, as the tray's Add model files… does; a file elsewhere is refused with the folder
to move it to. `--hf-token` never takes the token on the command line.

The agent's own flags stay: `--home <folder>`, `--hub <url>`, `-v` (as `--log-level debug`), `--no-tray`. In debug builds the
development flags `--approve` and `--strata` are now `--approve-mode` and `--strata-dir`, as `--approve <id>` and
`--strata on|off` are the table's.

## Docker

The container's `cragent` takes the same words: `docker compose exec agent cragent status` and `... cragent --status` are one
command, and the older words still work (`models scan`, `models add <file>... | --all`, `hf-token --clear`, `status --health`).
`cragent run [flags]` is the image's own start. Options that make no sense in a container (`--update`, `--check-update`,
`--autostart`, `--strata`) say why and exit 1. The token is read from stdin there:
`echo hf_... | docker compose exec -T agent cragent hf-token`. See `docs/docker.md`.

## How it works

- `bin\cragent.exe` (`cmd/cli`) is a console program: a terminal waits for it and it has a window. It finds the install from
  its own folder (`bin\..`), reads `current.json` as the launcher does, checks the version's signed manifest
  (`launch.Verify`), and starts `versions\<v>\cragent.exe --home <install> --console <what you typed>` in a Job Object, so the
  agent ends with it. It ignores Ctrl+C and the window's close itself and waits for the agent; its exit code is the agent's.
  A run goes through the launcher's own loop (`launch.Runner`): exit code 75 starts the version the pointer names (after an
  update), a version on trial gets the health gate and goes back to the previous one if it fails. A command that exits starts
  the current version once, with no gate. The settings typed for a run (`--own-server`, `--managed`, `--models-dir`,
  `--pair`, `--update`) are the first start's: they are saved or done then, and a restart in the same window (after an
  update, or a mode changed since in the tray or with cragent) starts without them; `--log-level` stays. Its own log is
  `logs\console.log`.
- The agent is a windows-GUI program, which Windows starts without a console and without console handles. With `--console`
  it joins the console of the program that started it (`AttachConsole`), takes the console's handles where none were passed
  (a redirected output stays redirected), and sets up its own console handler: Go's, made before there was a console, does
  not survive the joining. Ctrl+C and the window's close (`CTRL_CLOSE_EVENT`) then stop it as the tray's Quit does, the engine
  first; Windows gives a closing window's programs a few seconds. Checked with a pseudoconsole, as Windows Terminal runs
  programs: the keys, Ctrl+C and the close each ended it cleanly, with exit code 0 and "stopped" in its log.
- In the window the agent keeps the tray's own window, of the tray's class, without an icon: the installer's and the update's
  way of closing the tray agent closes it the same way, and its notifications go to the window.
- One agent per install: the agent holds the named mutex `Local\CRAgent-<id of the install folder>` while it runs (as before
  0.2.11). Its control channel is the named pipe `\\.\pipe\CRAgent-<user SID>-<id>`: its only access entry is your own SID,
  with a medium integrity label (no write up), remote clients are refused, and the first instance is made with
  `FILE_FLAG_FIRST_PIPE_INSTANCE`. Each end checks the process at the other end runs as the same user, at medium integrity or
  above, outside an AppContainer, so the sandboxed engine cannot reach it and `cragent` never hands a token to a program that
  took the name first. Nothing the hub sends can open it; it carries the same requests as the container's control socket.
- With no agent running, a command that needs none (status, models, add-model, hf-token, pause, unpair, check-update,
  strata) is answered by the current version from the install's settings with the same code the running agent uses, with no
  link to the hub, no engine and no download started.
