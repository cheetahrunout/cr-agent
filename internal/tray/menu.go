// Package tray is the agent's one tray icon (§3.5.6, §9.1): a status line, Pause/Resume hosting, the
// pending download approvals, the three local inputs (pairing, Hugging Face token, model folder),
// Open hub, Open log, Open log folder, About and Quit. It is written on the Win32 calls of golang.org/x/sys/windows:
// no CGO and no tray library, because the click on a notification must arrive in this process's own
// window (ruling B14: no protocol handler and no COM activator, which a web page could forge).
package tray

import (
	"fmt"

	"github.com/cheetahrunout/cr-agent/internal/status"
)

// Action is something the host chose.
type Action int

// Actions.
const (
	ActNone Action = iota
	ActPauseToggle
	ActPair
	ActHFToken
	ActModelFolder
	ActOpenHub
	ActOpenLog
	ActAbout
	ActQuit
	ActInstallUpdate // the verified latest version; arg is the version
	ActSandbox       // the host's choice between the AppContainer and low integrity
	ActPending       // a pending approval was chosen from the menu; arg is its id
	ActNotification  // the notification was clicked
	ActAddModels     // the host wants to add GGUF files from the model folder
	ActChangelog     // the host wants to see what changed
	ActOpenLogFolder // the logs folder, so the host can pick up every log file and send them
	ActOwnServer     // the host wants the agent to relay to their own llama-server (ruling B88), or to change its address
	ActManagedAgain  // the host wants the agent to manage models on this PC again
	ActDriver        // the host wants to know which NVIDIA driver this version needs
	ActStrata        // the host turns the Strata engine on or off (rulings B85, B89)
)

// Pending is a download waiting for the host's Allow or Deny.
type Pending struct {
	ID    string
	Label string // built by the agent from its own Hugging Face lookup
}

// State is everything the tray shows.
type State struct {
	Status    string
	Icon      status.Icon
	Paired    bool
	Paused    bool
	Pending   []Pending
	ModelsDir string
	HFToken   string // absent | present | invalid
	Version   string
	// UpdateAvailable is the version the agent's own daily check verified, never one the hub named.
	UpdateAvailable string
	SandboxBlocked  bool // the AppContainer does not work here: offer the opt-in
	LowIntegrity    bool // the host chose low integrity: say so, and offer the way back
	// DriverNeed is the NVIDIA driver to install when the last load found no CUDA device on a driver below the engine's
	// floor: the tray says so, and does not offer low integrity, which cannot help. DriverHint is the softer word for a card
	// the engine carries only PTX for, after a failed load: the driver may be the cause.
	DriverNeed, DriverHint string
	// OwnServer is the address of the host's own llama-server in connector mode (ruling B88); "" when the agent manages models.
	OwnServer string
	// OwnServerChoice offers the switch between the two in the menu. Off where the mode was set outside the tray (CR_SERVER).
	OwnServerChoice bool
	// Strata is the Strata engine's word for the menu ("off", "on", "being installed", ...); "" where there is none.
	Strata string
}

// Item is one menu row.
type Item struct {
	Label     string
	Action    Action
	Arg       string
	Disabled  bool
	Separator bool
}

// Menu builds the menu for a state. The wording follows the mockup in §3.5.6.
func Menu(s State) []Item {
	items := []Item{
		{Label: "CR Agent", Disabled: true},
		{Label: s.Status, Disabled: true},
		{Separator: true},
	}
	switch {
	case s.Paused:
		items = append(items, Item{Label: "Resume hosting", Action: ActPauseToggle})
	case s.OwnServer != "":
		// The host's own server keeps its model: a pause only stops the hub's requests.
		items = append(items, Item{Label: "Pause hosting", Action: ActPauseToggle, Disabled: !s.Paired})
	default:
		items = append(items, Item{Label: "Pause hosting (frees your GPU)", Action: ActPauseToggle, Disabled: !s.Paired})
	}
	for _, p := range s.Pending {
		items = append(items, Item{Label: "Waiting for you: " + p.Label + "…", Action: ActPending, Arg: p.ID})
	}
	if s.UpdateAvailable != "" {
		items = append(items, Item{Label: "Install update " + s.UpdateAvailable + "…", Action: ActInstallUpdate, Arg: s.UpdateAvailable})
	}
	switch {
	case s.DriverNeed != "":
		items = append(items, Item{Label: "Update your NVIDIA driver to " + s.DriverNeed + " or newer: this version of CR Agent needs it.", Action: ActDriver})
	case s.DriverHint != "":
		items = append(items, Item{Label: "If loads fail, update your NVIDIA driver to " + s.DriverHint + " or newer.", Action: ActDriver})
	}
	switch {
	case s.LowIntegrity:
		items = append(items, Item{Label: "Low integrity: the engine can read your files. Use its sandbox again…", Action: ActSandbox})
	case s.SandboxBlocked && s.DriverNeed == "":
		items = append(items, Item{Label: "The engine's sandbox does not work on this PC: use low integrity…", Action: ActSandbox})
	}
	items = append(items, Item{Separator: true})
	if s.Paired {
		items = append(items, Item{Label: "Pair again…", Action: ActPair})
	} else {
		items = append(items, Item{Label: "Pair with the hub…", Action: ActPair})
	}
	token := "not set"
	switch s.HFToken {
	case "present":
		token = "set"
	case "invalid":
		token = "not accepted"
	}
	if s.OwnServer != "" {
		// Connector mode: nothing is downloaded and there is no model folder; the server is the host's.
		items = append(items, Item{Label: "Own llama-server…   " + s.OwnServer, Action: ActOwnServer, Disabled: !s.OwnServerChoice})
		if s.OwnServerChoice {
			items = append(items, Item{Label: "Let CR Agent manage models again…", Action: ActManagedAgain})
		}
	} else {
		items = append(items,
			Item{Label: "Hugging Face token…   " + token, Action: ActHFToken},
			Item{Label: "Model folder…   " + s.ModelsDir, Action: ActModelFolder},
			Item{Label: "Add model files…", Action: ActAddModels},
		)
		if s.Strata != "" {
			items = append(items, Item{Label: "Strata engine…   " + s.Strata, Action: ActStrata})
		}
		if s.OwnServerChoice {
			items = append(items, Item{Label: "Use my own llama-server…", Action: ActOwnServer})
		}
	}
	items = append(items,
		Item{Separator: true},
		Item{Label: "Open hub", Action: ActOpenHub},
		Item{Label: "Open log", Action: ActOpenLog},
		Item{Label: "Open log folder", Action: ActOpenLogFolder},
		Item{Label: "What's new", Action: ActChangelog},
		Item{Label: fmt.Sprintf("About · %s", s.Version), Action: ActAbout},
		Item{Label: "Quit (machine goes offline)", Action: ActQuit},
	)
	return items
}

// Tooltip is the icon's hover text, within Windows' 127 characters.
func Tooltip(s State) string {
	t := "CR Agent\n" + s.Status
	if r := []rune(t); len(r) > 127 {
		t = string(r[:126]) + "…"
	}
	return t
}
