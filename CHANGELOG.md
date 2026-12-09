# What's new in CR Agent

Add a section here for every release, newest first: scripts\build-release.ps1 refuses a version without one. Its lines also go into the signed release's notes, so write them for the people who use the agent, keep them to plain text, and do not use double quotes.

## 0.2.11

- CR Agent now also runs from a terminal. The installer adds the command cragent to your PATH: typed in Windows Terminal, PowerShell or cmd, it runs the agent in that window instead of the tray, and the PC is online while the window is open. Ctrl+C or closing the window takes it offline cleanly: the engine stops and the hub sees the PC go. The tray agent is unchanged, and the Start menu and the start at sign-in still run it.
- In the window, single keys do what the tray menu does: s status, p pause, r resume, a downloads waiting for you, h help, q quit. A download from an unknown publisher is asked in the window, with the same text and the same 10-minute deadline as the tray's dialog: y allows it, anything else or no answer denies it.
- Everything the tray does is also a command: cragent --status, --pair, --unpair, --own-server, --managed, --models, --add-model, --remove-model, --models-dir, --hf-token, --strata on or off, --check-update, --update, --autostart on or off, --pause, --resume, --approvals, --approve, --deny, --stop, --logs, --changelog and --version. cragent --help lists them all with examples. Each also works as a word without dashes, cragent status is cragent --status, and the Docker container takes the same words.
- For scripts, scheduled tasks and Docker, an option can also be set with a variable of the same meaning, such as CR_SERVER, CR_PAIR_CODE or CR_LOG_LEVEL. An option typed on the command line wins over the variable.
- One agent runs on a PC at a time. Typed while the tray agent runs, cragent says so and changes nothing, and cragent --stop quits the tray agent. Commands such as cragent --status or --approve reach the agent in the tray through a channel of your own on this PC, which nothing from the hub can reach, and work with no agent running too.
- cragent --update installs the newest signed release, checked exactly as the tray's Install update checks it, and starts it again in the same window. An agent running in the tray updates there and is online again as before.
- A PC that updates itself from an earlier version gets the agent's new commands but not the cragent command on its PATH: run this version's installer once for that. Your pairing, models and settings stay.

## 0.2.10

- Longer conversations through the hub: a request can now be up to 8 MB and 2,000 messages, instead of 256 KB and 200. Clients such as Pi no longer have to shorten a long chat early because the hub refused it as too large. A large request travels to your PC in parts, and the agent checks it as a whole before your engine sees it.
- Thinking settings from clients such as Pi now reach the model: a client can turn a model's thinking on or off and ask for a thinking level. If the model does not know the level asked for, the agent picks the nearest one it knows, so the request is answered instead of refused.
- The hub can now show clients the chat template of the model that is loaded, so a client like Pi can see that the model thinks and offer its thinking switch. Only the template, the context per person and whether it takes images leave your PC, never what anyone typed.
- On llama.cpp a model can now be loaded with a context of up to about one million tokens, as far as the model itself was trained for, instead of 262,144. The check before a load decides whether it fits your graphics card. Strata keeps its own limit.
- The check before a load now counts the extra memory of models with sparse attention, such as Qwen4-35B-A3B, and the working memory that grows with a long context. A long context that would not fit on the card is refused with the numbers, instead of spilling into shared system memory and running far too slowly.
- Simpler Docker files: the container now starts from a short compose file with the image tag latest, plain folders beside the file, and no user line, digest or .env. The agent starts as root only to make its own folders its own, then drops to an ordinary user with no privileges before it does anything else. The earlier, stricter compose files keep working.
- In a container, the agent now checks by itself whether it runs a signed image, by comparing its own programs with the signed record of its version. CR_IMAGE_DIGEST is no longer needed.

## 0.2.9

- Qwen4 models now load. The engine is now llama.cpp b13056, so Qwen4 files that failed with an engine error before, including those already on your PC, load after this update without being downloaded again.
- The new engine needs a recent NVIDIA driver: version 580 or newer for RTX 30, 40 and 50 cards, and the 620 series or newer for older cards such as the RTX 20 series. Update your driver before installing this version if it is older. With a driver that is too old, models do not load: the agent never runs them on the processor instead.
- If a model does not load because your NVIDIA driver is too old, the tray now says so and names the driver version to install, instead of offering to run the engine at low integrity, which would not help. About shows your driver version and the lowest one this version needs.
- A model that needs a newer engine than this agent has is now refused before its download, or at the latest a few MB into it, with a message that says so, instead of downloading tens of GB and then failing every load. A model like that which is already on your PC stays as it is, and loads after an agent update.
- After a failed load the tray now says sharing · last load failed instead of engine error. Your PC is still shared, and another model can load.
- Open log folder in the tray opens the folder with all of the agent's logs, so you can send them together. About shows where that folder is.
- On a PC with more than one graphics card, the card you pick in the hub is now always the card the engine uses. Before, CUDA could count the cards in another order and use the other one.
- Connector mode: if you already run llama.cpp's own llama-server, on any hardware and with your own settings, CR Agent can pass the hub's requests to it instead of managing models itself. On Windows, choose Use my own llama-server in the tray. On Linux, run the agent's container beside your server and set CR_SERVER to its address. The hub then shares your server like any machine, and your server decides what it logs.
- A server in llama.cpp's router mode offers all of its models in the hub, and the hub can switch between them. Your server never loads a model on its own because of a request from the hub.
- A server started with one model is shown in the hub by the model file's name, such as smollm2-360m-q8_0, not by the folders on your PC it is in. A name you set with --alias is used as it is.
- A router-mode server limited to one model at a time (--models-max 1) now switches models: the agent waits until the old model is out before it asks for the new one. Unloading from the hub also waits until the model is out.
- For a router-mode server, the hub is now offered the context each person gets with your settings (-c divided by -np) for models that are not loaded, instead of the model's full training length, and the number of people at once stays right after your server restarts with no model loaded. A model the hub unloads while it is still loading no longer shows as failed.
- Set -np yourself and leave -kvu off when -np is above 1: with a shared cache every slot claims the whole context, and on a server with one model the agent cannot see that.
- In a container, the agent pairs with the code in CR_PAIR_CODE once and keeps its key in its state volume. A refused code leaves it running and unpaired, and the log says why.
- Drafting ahead: a model that carries its own draft layers, such as Qwen3.8-27B, can now answer about twice as fast when the person loading it turns drafting on. It costs about 0.7 GB of graphics memory, which the check before a load counts. A model without draft layers is refused before the engine starts.
- Strata, a second engine beside llama.cpp, for Qwen4-35B-A3B in its Compact pack only. It is faster and smaller, and less exact with code, spelling and long sums. llama.cpp stays the engine a model loads with unless someone chooses Strata.
- Strata is off until you turn it on in the tray under Strata engine. It is about 1.3 GB, fetched from CR Agent's own signed release, never from Strata's site, and every file is checked against the list built into this version. The hub cannot turn it on. Turning it off removes its files.
- Strata runs in the same sandbox as llama.cpp, behind a small bridge of CR Agent's own. It loads only the files of its pack that this version lists, each checked by size and hash, and reads experts from your drive never: a load that would is refused.
- Up to 4 people can share a model on Strata as on llama.cpp. Strata drafts ahead only for one person, and the hub is told so.
- About shows both engines and their versions, whether Strata is on, and which engine the loaded model runs on.
- On Linux, CR Agent now also hosts models itself, in two containers made from one image: the agent, which talks to the hub and holds the machine key, and the engine, which has the graphics card and no network, no key, a read-only file system and no privileges. If the agent stops, the model stops. Start them with the compose file described in docs/docker.md. NVIDIA cards only.
- In a container, what the tray does on Windows is a command you run in the agent's container: cragent status, pair, unpair, approvals, approve, deny, models scan, models add, hf-token, pause and resume. A download from a publisher outside the built-in list waits 10 minutes for cragent approve, as the tray's dialog does, and the hub can never answer it.
- A container never updates itself. Once a day the agent checks the signed record of the newest image, and cragent status shows its digest and how to move to it. If the hub asks a container to update, the agent answers that its host pulls the new image.
- Docker Desktop on Windows can run the containers, but the Windows agent stays the better choice there: models must be copied into Docker's own disk, which does not give the space back, and Docker gets half your RAM unless you raise it.

## 0.2.8

- Up to 4 people can now use the loaded model on your PC at the same time, when the one using it agrees in the hub. Your graphics memory and the total context stay as you set them: the context is divided between the people sharing.
- Each person sharing has their own part of the context, so one person's long message cannot end another person's answer.
- Fixed: large models that come in several files, where the first file only describes the model, could not be downloaded, added or loaded. The download ran to the end and then said that a file was not a valid GGUF file.
- A downloaded file that cannot be used now stops the download as soon as it arrives, not after every other file of the model is in, and the agent's log says why.
- The check for whether a model fits in your graphics memory now counts every file of a model that comes in several files, not only the first.
- The first load after the agent starts checks the model's files, which takes minutes for a large model. The hub now sees that work going on, so the load no longer runs out of time.
- Before a load, the agent now also checks that the part of the model that stays out of your graphics card fits in your RAM. If it does not, the load is refused with the numbers, instead of the model running from the disk and slowing your whole PC down. A table the engine reads from disk on purpose, such as the n-gram table of Qwen3.8-Flash-Next, does not count.

## 0.2.7

- Installing again into a folder that still holds your models now works.
- Adds this list: choose What's new in the tray.

## 0.2.6

- You can choose where the agent installs, at the first install. A folder outside the default location is made private to you.
- After a reinstall, models the agent has no record of are no longer shown as ready. Files you added can be added again from the tray, and downloads can be fetched again from the hub.

## 0.2.5

- Fixed: an update could fail with Access is denied if the agent had not restarted since an earlier update that also changed the launcher.
- If antivirus software removes one of the agent's files, the agent now says so.
- The agent's programs now show their name and version in Windows, and every build is scanned with Microsoft Defender before it is signed.

## 0.2.4

- Fixed: the engine could leave a Windows error box on screen.
- Fixed: the check for whether a model fits could report far more graphics memory than the model really needs.

## 0.2.3

- Add model files you already have, with Add model files in the tray.
- The engine now runs inside a Windows sandbox, away from your files, the network and your screen.

## 0.2.2

- A deliberately broken test release, to prove that a failed update goes back by itself. It was withdrawn and never offered to anyone else.

## 0.2.1

- A test release, to prove the update path from one signed version to the next.

## 0.2.0

- The first signed release: pair a PC with the hub, download and run models, and take signed updates.
