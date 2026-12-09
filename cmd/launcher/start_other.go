//go:build !windows

package main

import (
	"os"

	"github.com/cheetahrunout/cr-agent/internal/launch"
)

func startAgent(exe string, args []string) (launch.Proc, error) {
	return launch.StartJob(exe, args, nil, os.Stdout, os.Stderr)
}

func notify(string) {}
