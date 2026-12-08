// Package container says whether the agent runs in a container (ruling B86): hello's runtime, and the defaults a container
// needs. It reads only the agent's own environment and two marker files the container engines write; nothing from the hub.
package container

import (
	"os"
	"runtime"
	"strings"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// Runtime is "container" when CR_RUNTIME=container is set or a container is detected (Docker's /.dockerenv, Podman's
// /run/.containerenv, on Linux), else "native".
func Runtime() string { return runtimeOf(os.Getenv, runtime.GOOS, exists) }

func runtimeOf(getenv func(string) string, goos string, exists func(string) bool) string {
	if strings.EqualFold(strings.TrimSpace(getenv("CR_RUNTIME")), protocol.RuntimeContainer) {
		return protocol.RuntimeContainer
	}
	if goos == "linux" && (exists("/.dockerenv") || exists("/run/.containerenv")) {
		return protocol.RuntimeContainer
	}
	return protocol.RuntimeNative
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
