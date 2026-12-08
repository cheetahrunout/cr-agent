package agent

import "github.com/cheetahrunout/cr-agent/internal/protocol"

// The container's part of hello and of the update command (ruling B86). Config.Runtime says where the agent runs; set to
// container, hello says so with the image it runs, and the hub's update is answered update_by_host: the host pulls a new
// image, the agent never replaces itself there.

// inContainer reports whether this agent runs in a container.
func (a *Agent) inContainer() bool { return a.cfg.Runtime == protocol.RuntimeContainer }

// containerHello adds runtime and image to a hello. hello.runtime is a field of protocol 1.1, so a managed agent in a
// container says 1.1; a native managed agent's hello stays exactly as before.
func (a *Agent) containerHello(h *protocol.Hello) {
	if !a.inContainer() {
		return
	}
	h.Runtime = protocol.RuntimeContainer
	if h.Proto == protocol.Proto {
		h.Proto = protocol.ProtoConnector
	}
	if a.cfg.Image != nil {
		h.Image = a.cfg.Image()
	}
}

// updateMessage is the text of update_by_host.
const updateMessage = "this agent runs in a container: its host pulls the new image"

// ServerReport is the last look at the host's own server in connector mode, for `cragent status`: what the hub is told, never
// the server's address or key.
func (a *Agent) ServerReport() protocol.ServerReport {
	a.mu.Lock()
	defer a.mu.Unlock()
	r := a.server
	r.Models = append([]protocol.ServerModel(nil), a.server.Models...)
	return r
}
