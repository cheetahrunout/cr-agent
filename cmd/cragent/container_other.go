//go:build !linux

package main

import (
	"github.com/cheetahrunout/cr-agent/internal/agent"
	"github.com/cheetahrunout/cr-agent/internal/container"
)

// localControl: on Windows the tray (or the console window) asks for approvals; an agent without either (--no-tray) denies
// them. Its other commands come over the control pipe (platform_windows.go).
const localControl = false

func (ap *app) runtime() string { return container.Runtime() }

// platformConfig changes nothing outside Linux.
func (ap *app) platformConfig(*agent.Config) {}

func (ap *app) imageLines() []string { return nil }
