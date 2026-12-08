//go:build !linux

package main

import (
	"github.com/cheetahrunout/cr-agent/internal/agent"
	"github.com/cheetahrunout/cr-agent/internal/container"
)

// localControl: on Windows the tray asks for approvals; there is no control socket.
const localControl = false

func (ap *app) runtime() string { return container.Runtime() }

// platformConfig changes nothing outside Linux.
func (ap *app) platformConfig(*agent.Config) {}

// platformRun starts nothing outside Linux.
func (ap *app) platformRun() {}

func (ap *app) imageLines() []string { return nil }
