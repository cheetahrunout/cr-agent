//go:build linux

// Command crengine is the runner of the container's engine service (ruling B86, decision 3). It runs in the engine container,
// which has the GPU and no network, no machine key, a read-only root, no capabilities and the models read-only. It listens on
// a Unix socket in the volume it shares with the agent and, on the agent's typed requests, starts, stops and probes only the
// binaries of a fixed list (llama-server), with the argument vector the agent built and the runner checks against a closed
// set of flags, never through a shell. It streams each process's output back and says how it ended; when the agent's
// connection closes, the process is killed.
//
//	crengine [-sockets /run/cr] [-models /models] [-engine /opt/cr/engine/<tag>]
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/cheetahrunout/cr-agent/internal/enginelock"
	"github.com/cheetahrunout/cr-agent/internal/runner"
)

func main() { os.Exit(run()) }

func run() int {
	sockets := flag.String("sockets", runner.DefaultSocketDir, "the socket folder shared with the agent")
	models := flag.String("models", runner.DefaultModelsDir, "the model folder, mounted read-only")
	engine := flag.String("engine", filepath.Join(runner.EngineRoot, enginelock.Pinned().Tag), "the pinned engine's folder")
	flag.Parse()
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if os.Getuid() == 0 {
		log.Error("crengine does not run as root: give the engine service the image's own user")
		return 2
	}
	for _, d := range []string{*sockets, *models, *engine} {
		if !filepath.IsAbs(d) {
			fmt.Fprintln(os.Stderr, "crengine: folders must be absolute")
			return 2
		}
	}
	if fi, err := os.Stat(filepath.Join(*engine, "llama-server")); err != nil || !fi.Mode().IsRegular() {
		log.Error("the engine is not in its folder", "engine", *engine)
		return 2
	}
	ln, err := runner.Listen(filepath.Join(*sockets, runner.RunnerSocketName))
	if err != nil {
		log.Error("the runner's socket cannot be made", "err", err.Error())
		return 1
	}
	s := &runner.Server{Policy: runner.Policy{EngineDir: *engine, ModelsDir: *models, SocketDir: *sockets}, Log: log}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	log.Info("crengine listening", "socket", filepath.Join(*sockets, runner.RunnerSocketName), "engine", *engine,
		"models", *models, "uid", os.Getuid(), "tag", enginelock.Pinned().Tag)
	if err := s.Serve(ln); err != nil {
		log.Error("crengine stopped", "err", err.Error())
		return 1
	}
	log.Info("crengine stopped")
	return 0
}
