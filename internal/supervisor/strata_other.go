//go:build !windows

package supervisor

import (
	"context"
	"errors"
	"time"
)

// startStrata: Strata runs on Windows only for now (rulings B85 and B89); elsewhere its engine entry is absent.
func startStrata(context.Context, Config) (*Engine, error) {
	return nil, errors.New("Strata runs on Windows only")
}

// jobPIDs is the engine's own process: elsewhere the job holds no program of the agent's but the engine.
func jobPIDs(p *proc) []uint32 { return []uint32{p.PID()} }

func endJob(p *proc) { p.Kill() }

func waitJobGone(p *proc, _ time.Duration) { p.Kill() }

// ContainerFolder is the sandbox's own folder: none here.
func ContainerFolder() (string, error) { return "", errors.New("Windows only") }
