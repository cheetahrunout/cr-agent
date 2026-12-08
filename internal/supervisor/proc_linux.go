//go:build linux

package supervisor

// On Linux the engine runs in the container's engine service (ruling B86, decision 3), not as a child of the agent: the
// agent asks the runner there (cmd/crengine) to start llama-server with the arguments BuildArgs made, and reaches the engine
// on its own Unix socket in the volume both containers share. What the Job Object and the AppContainer give on Windows, the
// engine container gives here: no network, no machine key, a read-only root, no capabilities, the models read-only. The
// connection to the runner is the kill-on-close: when the agent goes, the engine stops.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/runner"
)

// engineExe is the engine's file name in its folder, and the name the runner knows it by.
const engineExe = "llama-server"

// SocketDir is the socket volume shared with the engine service: CR_SOCKET_DIR, set by the host in the compose file, or
// /run/cr. The hub has no part in it.
var SocketDir = func() string {
	if d := os.Getenv("CR_SOCKET_DIR"); d != "" && filepath.IsAbs(d) {
		return filepath.Clean(d)
	}
	return runner.DefaultSocketDir
}()

func runnerClient() *runner.Client {
	return &runner.Client{Socket: filepath.Join(SocketDir, runner.RunnerSocketName)}
}

type proc struct {
	rp  *runner.Proc
	out *os.File
}

type spawnOptions struct {
	Exe       string
	Args      []string
	Dir       string
	Level     Level
	MemLimit  uint64 // not applied here: the host sets the engine service's memory in the compose file
	GPUSelect string
}

// owners maps an engine's socket to the process the runner started for it, for the socket check after /health.
var (
	ownersMu sync.Mutex
	owners   = map[string]*proc{}
)

func spawn(o spawnOptions) (*proc, error) {
	// The engine container is the only isolation here, and nothing weaker exists: a low-integrity opt-in set on Windows, or
	// in config.json by hand, starts nothing.
	if o.Level != LevelAppContainer {
		return nil, fmt.Errorf("%w: only the engine container is available on Linux", ErrSandboxUnavailable)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rp, err := runnerClient().Start(ctx, filepath.Base(o.Exe), o.Args, o.GPUSelect)
	if err != nil {
		return nil, err
	}
	p := &proc{rp: rp, out: rp.Out}
	if sock := hostArg(o.Args); sock != "" {
		ownersMu.Lock()
		owners[sock] = p
		ownersMu.Unlock()
		go func() {
			<-rp.Done()
			ownersMu.Lock()
			if owners[sock] == p {
				delete(owners, sock)
			}
			ownersMu.Unlock()
		}()
	}
	return p, nil
}

// hostArg is the value of --host in args.
func hostArg(args []string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--host" {
			return args[i+1]
		}
	}
	return ""
}

func (p *proc) PID() uint32           { return uint32(p.rp.PID) }
func (p *proc) Done() <-chan struct{} { return p.rp.Done() }
func (p *proc) ExitCode() uint32      { return uint32(int32(p.rp.ExitCode())) }
func (p *proc) Kill()                 { p.rp.Kill() }
func (p *proc) Integrity() string     { return "container" }
func (p *proc) PeakMemory() uint64    { return 0 }

func portOwner(int) (uint32, error) { return 0, errors.New("the engine is reached on a socket only") }

// prepareSandbox has nothing to prepare: the engine service's restrictions are in the compose file, and the runner checks the
// model path again.
func prepareSandbox(string, string, string, func(string)) error {
	if fi, err := os.Stat(SocketDir); err != nil || !fi.IsDir() {
		return fmt.Errorf("the socket folder %s shared with the engine service is not there", SocketDir)
	}
	return nil
}

// newSocketPath is a fresh engine socket in the shared volume, of the form the runner accepts.
func newSocketPath() (string, error) {
	p := filepath.Join(SocketDir, "engine-"+randHex(16)+".sock")
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("socket name taken")
	}
	return p, nil
}

// socketOwner checks the engine's socket: the kernel's word on who listens (SO_PEERCRED) must be the services' own user.
// The pid the runner reported lives in the engine container's namespace and cannot be compared from here, so a passing
// check answers with the pid of the process started for that socket.
func socketOwner(path string) (uint32, error) {
	c, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	if err := runner.PeerSameUser(c); err != nil {
		return 0, err
	}
	ownersMu.Lock()
	p := owners[path]
	ownersMu.Unlock()
	if p == nil {
		return 0, errors.New("no engine was started for this socket")
	}
	return p.PID(), nil
}

// RunnerGPUs runs the runner's fixed nvidia-smi query in the engine container, which alone has the GPU.
func RunnerGPUs(ctx context.Context) ([]byte, error) { return runnerClient().GPUs(ctx) }

// GrantModelFolder: the model volume is mounted into the engine service; there is nothing to grant.
func GrantModelFolder(string) (bool, error) { return false, nil }

// RevokeModelGrant: nothing was granted.
func RevokeModelGrant(string) error { return nil }

// ScopeContainer: there is no AppContainer profile here.
func ScopeContainer(string) {}

// ResetSandbox: the engine container starts clean every time it starts.
func ResetSandbox() error { return nil }

// DeleteContainer: there is no AppContainer profile here.
func DeleteContainer() error { return nil }

// CheckModelFolder: the model folder is the volume the compose file mounts.
func CheckModelFolder(string, string) error { return nil }

// IsOwnModelFolder: the model volume is the agent's own.
func IsOwnModelFolder(string, string) bool { return true }

// CanEngineRead: the engine service mounts the model volume read-only.
func CanEngineRead(string) bool { return true }
