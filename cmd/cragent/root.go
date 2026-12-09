package main

import (
	"fmt"
	"os"

	"github.com/cheetahrunout/cr-agent/internal/container"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// dropRoot is the image's first step (protocol 1.3 draft, section 4): in a container started as root, the agent gives its
// folders to the services' user where root owns them and drops to that user with no capability and no_new_privs, before
// anything else runs: before the subcommands (cragent status run with docker compose exec as root too) and before the
// agent. It is false when the process must stop.
func dropRoot() bool {
	if container.Runtime() != protocol.RuntimeContainer {
		return true
	}
	changed, err := container.DropRoot()
	for _, c := range changed {
		fmt.Fprintln(os.Stderr, "cragent: "+c)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "cragent: could not stop running as root, so nothing is started: "+err.Error())
		return false
	}
	return true
}
