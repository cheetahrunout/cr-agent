// Package status turns the agent's state into the tray's one status line and icon. The order is
// ruling B30's precedence as far as the PC can know it: removed > not connected for a stated reason >
// paused > reconnecting > update required > occupancy. A failed load is not a state of the machine
// (ruling B82): the PC stays shared and another model can load, so it is a note after "sharing".
// (Who is using the machine and "owner not a host" are known only to the hub.)
package status

import (
	"fmt"

	"github.com/cheetahrunout/cr-agent/internal/link"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// Icon is the tray icon's shape (§3.5.6): shapes differ so colour is never the only signal.
type Icon int

// Icons.
const (
	IconGrey     Icon = iota // paused or not paired
	IconGreyBang             // update required, key not accepted, removed
	IconRing                 // connecting
	IconGreen                // connected, available
	IconAmber                // in use
)

// Input is what the status line is made from.
type Input struct {
	Paired      bool
	Link        link.Phase
	Mode        string // normal | update_required
	Paused      bool
	Engine      string // protocol engine state
	ModelID     string
	Inflight    int
	Downloading bool
	DownloadPct float64
	// DriverTooOld: the last load found no CUDA device on an NVIDIA driver below what the engine needs.
	DriverTooOld bool
	// Connector mode (ruling B88): the address of the host's own server, whether it answered the last look, and whether the
	// hub is too old to be served by a connector.
	Server        string
	ServerAnswers bool
	HubTooOld     bool
}

// Line returns the status text and icon.
func Line(in Input) (string, Icon) {
	switch {
	case !in.Paired:
		return "Not paired", IconGrey
	case in.Link == link.PhaseRemoved:
		return "This PC was removed from the hub", IconGreyBang
	case in.Link == link.PhaseKeyRejected:
		return "Key not accepted · pair again", IconGreyBang
	case in.Link == link.PhaseReplaced:
		return "Not connected · this PC's key is in use elsewhere", IconGreyBang
	case in.Link == link.PhaseUpdateRequired:
		return "Update required", IconGreyBang
	case in.Paused:
		return "Paused · not sharing", IconGrey
	case in.Link == link.PhaseDown:
		return "Reconnecting…", IconRing
	case in.Link != link.PhaseConnected:
		return "Connecting…", IconRing
	case in.Mode == "update_required":
		return "Update required", IconGreyBang
	case in.Server != "":
		return connectorLine(in)
	}
	text, icon := "Connected · sharing · no model loaded", IconGreen
	switch {
	case in.Inflight > 0:
		text, icon = "Connected · sharing · in use", IconAmber
	case in.Engine == protocol.EngineLoading:
		text, icon = "Connected · loading a model", IconAmber
	case in.Engine == protocol.EngineLoaded:
		text = "Connected · sharing · model loaded"
	case in.Engine == protocol.EngineError && in.DriverTooOld:
		text, icon = "Connected · NVIDIA driver too old to load a model", IconGreyBang
	case in.Engine == protocol.EngineError:
		text = "Connected · sharing · last load failed"
	}
	if in.Downloading {
		text += fmt.Sprintf(" · downloading %.0f %%", in.DownloadPct)
	}
	return text, icon
}

// connectorLine is the line of an agent beside its host's own server: where that server is, and whether it answers.
func connectorLine(in Input) (string, Icon) {
	own := "own server at " + in.Server
	switch {
	case in.HubTooOld:
		return "Connected · the hub is too old for " + own, IconGreyBang
	case !in.ServerAnswers:
		return "Connected · " + own + " · not answering", IconGreyBang
	case in.Inflight > 0:
		return "Connected · " + own + " · in use", IconAmber
	case in.Engine == protocol.EngineLoading:
		return "Connected · " + own + " · loading a model", IconAmber
	case in.Engine == protocol.EngineLoaded:
		return "Connected · " + own + " · sharing", IconGreen
	}
	return "Connected · " + own + " · no model loaded", IconGreen
}
