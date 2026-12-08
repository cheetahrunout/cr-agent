package supervisor

import (
	"encoding/json"
	"net/http"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

// An engine kind is what differs between the two engines the agent runs (rulings B85 and B89). What they share is in
// engine.go and proc_windows.go: the Job Object, the AppContainer with no capabilities, the private desktop, the Unix socket
// in the container's own folder, the check that the socket belongs to the process the agent started, the pump that filters
// the output before it reaches the agent log, and the stop, which ends the whole job.
//
//	                 llama.cpp                                Strata
//	programs         llama-server.exe                         crbridge.exe, then Control's python.exe serve\server.py,
//	                                                          which starts strata-q4-lite.exe itself
//	process limit    1                                        3 (bridge, server, engine; conhost.exe does not count)
//	the start        BuildArgs: every flag from settings      StrataArgs and a run config written by the agent from
//	                                                          typed settings (StrataRunConfig); never Strata's launcher
//	token            as created                               the server's token is locked (lockToken) before it runs
//	socket owner     llama-server                             the bridge
//	ready            /health 200                              /health 200 with "loaded": true
//	log filter       engine.lock's stderr_allow               strata.lock's stderr_allow, and never a line with a path
//	settings bounds  CheckSettings                            CheckStrataSettings: the pack's own bounds
//	people at once   1..4 (-np, -no-kvu)                      1..4 (--parallel, --max-ctx = ctx / people)
//
// A nil *kind is llama-server, so the llama.cpp path is the one it always was.
type kind struct {
	name   string
	allow  func(line string) bool
	health func(status int, body []byte) bool
}

func (k *kind) id() string {
	if k == nil {
		return protocol.EngineLlama
	}
	return k.name
}

// allowed is the output filter of ruling B16 for this engine.
func (k *kind) allowed(line string) bool {
	if k == nil {
		return allowed(line)
	}
	return k.allow(line)
}

// ready reads one answer of /health.
func (k *kind) ready(status int, body []byte) bool {
	if k == nil {
		return status == http.StatusOK
	}
	return k.health(status, body)
}

// outOfMemory reads the last allowed lines of an engine that exited before it was ready.
func (k *kind) outOfMemory(lines string) bool { return reOutOfMemory.MatchString(lines) }

// strataKind is Strata 0.2.29 as the spike ran it (docs/strata-spike.md).
var strataKind = &kind{
	name:  protocol.EngineStrata,
	allow: func(line string) bool { return stratalock.Pinned().Allowed(line) },
	// Strata's server answers /health before its engine is up; "loaded" says when the model is in.
	health: func(status int, body []byte) bool {
		var h struct {
			Loaded bool `json:"loaded"`
		}
		return status == http.StatusOK && json.Unmarshal(body, &h) == nil && h.Loaded
	},
}

// Process limits of the engines' jobs. Strata's three were measured: at two its server cannot start its engine (WinError
// 1816), and conhost.exe is not held against the limit (docs/strata-spike.md, section D4).
const (
	llamaProcessLimit  = 1
	strataProcessLimit = 3
)
