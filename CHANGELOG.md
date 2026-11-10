# What's new in CR Agent

Add a section here for every release, newest first: scripts\build-release.ps1 refuses a version without one. Its lines also go into the signed release's notes, so write them for the people who use the agent, keep them to plain text, and do not use double quotes.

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
