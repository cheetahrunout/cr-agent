package main

// Strata beside llama.cpp on this PC (rulings B85 and B89): an option only the host turns on, in the tray, fetched from the
// agent's own signed release. No hub frame reaches any of this.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/agent"
	"github.com/cheetahrunout/cr-agent/internal/layout"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/store"
	"github.com/cheetahrunout/cr-agent/internal/stratainstall"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
	"github.com/cheetahrunout/cr-agent/internal/ui"
	"github.com/cheetahrunout/cr-agent/internal/updater"
)

// strataStateBox is what the install is doing, for the tray: "", "installing", or the last failure in the agent's own words.
type strataStateBox struct{ v atomic.Pointer[string] }

func (b *strataStateBox) set(s string) { b.v.Store(&s) }
func (b *strataStateBox) get() string {
	if p := b.v.Load(); p != nil {
		return *p
	}
	return ""
}

// releaseRefusesStrataVariable is true when a build that can be released was started with the debug-only variable: it
// refuses to start rather than ignore it, so nobody believes Strata came from a folder of their choosing.
func releaseRefusesStrataVariable(getenv func(string) string) bool {
	return !debugBuild && getenv("CRAGENT_STRATA") != ""
}

// strataConfig is the Strata engine for the agent, on Windows only.
func (ap *app) strataConfig() *agent.StrataConfig {
	if runtime.GOOS != "windows" {
		return nil
	}
	bridge := ""
	if ap.managed {
		bridge = layout.BridgeExe(ap.root, version)
	} else if exe, err := os.Executable(); err == nil {
		bridge = filepath.Join(filepath.Dir(exe), "crbridge.exe")
	}
	c := &agent.StrataConfig{Bridge: bridge, Installed: ap.strataInstalled}
	c.Check = func() error {
		dir, why := ap.strataInstalled()
		if why != "" {
			return errors.New(why)
		}
		return stratainstall.Verify(dir)
	}
	return c
}

// strataInstalled is the install folder, or why there is none: the debug folder of CRAGENT_STRATA in a debug build, else the
// host's switch and the install the updater made from the signed release.
func (ap *app) strataInstalled() (string, string) {
	if debugBuild && ap.o.strata != "" {
		dir, err := filepath.Abs(ap.o.strata)
		if err != nil {
			return "", "the debug Strata folder cannot be used"
		}
		for _, sub := range []string{"control", "components"} {
			if st, err := os.Stat(filepath.Join(dir, sub)); err != nil || !st.IsDir() {
				return "", "the debug Strata folder has no " + sub + " folder"
			}
		}
		return dir, ""
	}
	if !ap.st.Config().Strata {
		return "", "the host has not turned Strata on"
	}
	if !ap.managed {
		return "", "this copy of the agent was not installed by the installer"
	}
	dir := layout.StrataDir(ap.root, stratalock.Pinned().Strata)
	if !stratainstall.Installed(dir) {
		if s := ap.strataBusy.get(); s != "" {
			return "", "Strata is " + s
		}
		return "", "Strata is not installed yet"
	}
	return dir, ""
}

// strataText is the dialog of the tray's Strata engine… item: what it is, its size, its trade, where it comes from.
func strataText(on bool) string {
	l := stratalock.Pinned()
	what := "Strata " + l.Strata + " is a second engine beside llama.cpp, for Qwen4-35B-A3B in its Compact pack only. " +
		"It is faster and smaller, less exact with code, spelling and long sums. llama.cpp stays the engine a model loads with unless someone chooses Strata.\n\n" +
		"It is about 1.3 GB on this PC, fetched from CR Agent's own signed release, never from Strata's site, and every file is checked against the list built into this agent. " +
		"It runs in the same sandbox as llama.cpp. The hub cannot turn it on."
	if on {
		return "Strata is on.\n\n" + what + "\n\nTurn Strata off and remove its files from this PC?"
	}
	return what + "\n\nTurn Strata on?"
}

// toggleStrata is the host's click on Strata engine…: on fetches and installs it in the background; off removes it.
func (ap *app) toggleStrata() {
	on := ap.st.Config().Strata
	if !ui.Confirm(strataText(on), map[bool]string{true: "Turn off", false: "Turn on"}[on]) {
		return
	}
	if on {
		if err := ap.strataOff(); err != nil {
			ui.Error(err.Error())
		}
		return
	}
	if err := ap.strataOn(); err != nil {
		ui.Error(err.Error())
		return
	}
	go ap.installStrata(true)
}

// strataOff turns Strata off and removes its files: the tray's click and cragent --strata off both come here. Without a
// running agent (a command typed while none runs) there is no engine to unload.
func (ap *app) strataOff() error {
	if ap.a != nil && ap.a.LoadedEngine() == protocol.EngineStrata {
		ap.a.Unload()
	}
	if err := ap.st.Update(func(c *store.Config) { c.Strata = false }); err != nil {
		return errors.New("The choice could not be saved on this PC.")
	}
	if ap.up != nil {
		if err := ap.up.RemoveStrata(); err != nil {
			ap.log.Warn("Strata's files could not all be removed", "err", err.Error())
		}
	}
	ap.log.Info("the host turned Strata off")
	if ap.a != nil {
		ap.a.ModelsChanged(false)
	}
	return nil
}

// strataOn saves the host's choice; the caller fetches Strata (installStrata), or the agent does at its next start.
func (ap *app) strataOn() error {
	if err := ap.st.Update(func(c *store.Config) { c.Strata = true }); err != nil {
		return errors.New("The choice could not be saved on this PC.")
	}
	ap.log.Info("the host turned Strata on")
	return nil
}

// installStrata fetches Strata from the running release when the host has it on and it is not there yet. tell says whether
// the host is waiting for the outcome.
func (ap *app) installStrata(tell bool) {
	if ap.up == nil || !ap.st.Config().Strata || stratainstall.Installed(layout.StrataDir(ap.root, stratalock.Pinned().Strata)) {
		if tell && ap.up == nil {
			ui.Info("Strata is turned on, but this copy of the agent was not installed by the installer, so it cannot fetch it.")
		}
		return
	}
	if !ap.strataInstalling.CompareAndSwap(false, true) {
		return
	}
	defer ap.strataInstalling.Store(false)
	ap.strataBusy.set("being installed")
	ap.a.ModelsChanged(false)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	dir, err := ap.up.InstallStrata(ctx, nil)
	switch {
	case err == nil:
		ap.strataBusy.set("")
		ap.log.Info("Strata is ready", "dir", dir)
		if tell {
			ap.tr.Notify("Strata is ready", "The Strata engine was installed and checked. People can now choose it for its Compact pack.")
		}
	case errors.Is(err, updater.ErrNoStrataAsset):
		ap.strataBusy.set("not in this release of CR Agent")
		ap.log.Warn("Strata cannot be installed: this release does not carry it")
	default:
		ap.strataBusy.set("not installed: the last try failed")
		ap.log.Warn("Strata could not be installed", "err", err.Error())
		if tell {
			ui.Error("Strata could not be installed: " + err.Error() + ".")
		}
	}
	ap.a.ModelsChanged(false)
}

// strataAbout is About's lines on the engines: their versions, whether Strata is on, and which engine the loaded model runs on.
func (ap *app) strataAbout() string {
	l := stratalock.Pinned()
	state, why := ap.a.StrataState()
	text := "Engines: llama.cpp " + llamaTag
	if runtime.GOOS == "windows" {
		text += ", Strata " + l.Strata + " (Control " + l.Control + ", strata-q4-lite " + l.Engine + ")"
		switch state {
		case protocol.EngineReady:
			text += "\nStrata: on and ready"
		case protocol.EngineUnavailable:
			text += "\nStrata: on, but not usable here: " + why
		default:
			text += "\nStrata: off (" + strings.TrimPrefix(why, "the ") + ")"
		}
	}
	if e := ap.a.LoadedEngine(); e != "" {
		text += "\nThe loaded model runs on " + map[string]string{protocol.EngineLlama: "llama.cpp", protocol.EngineStrata: "Strata"}[e]
	}
	return text
}

// strataMenuState is the tray's word for Strata: off, on, installing, or not usable.
func (ap *app) strataMenuState() string {
	if runtime.GOOS != "windows" || ap.mm == nil {
		return ""
	}
	if !ap.st.Config().Strata && !(debugBuild && ap.o.strata != "") {
		return "off"
	}
	state, _ := ap.a.StrataState()
	switch {
	case state == protocol.EngineReady:
		return "on"
	case ap.strataBusy.get() != "":
		return ap.strataBusy.get()
	case state == protocol.EngineUnavailable:
		return "on, not usable here"
	}
	return "on, not installed"
}
