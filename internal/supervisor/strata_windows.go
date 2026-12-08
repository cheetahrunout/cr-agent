//go:build windows

package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"

	"github.com/cheetahrunout/cr-agent/internal/confine"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

// startStrata starts a Strata load as the spike proved it (docs/strata-spike.md, section D): the sandbox as for llama.cpp,
// with the job's process limit at 3; the bridge and Strata's server started suspended in that one job and container; the
// server's token locked; then both resumed. The agent talks to the bridge's socket as it talks to llama-server's, with the
// same owner check. Strata is only ever started in the AppContainer: a host's opt-in to low integrity is for llama.cpp.
func startStrata(ctx context.Context, c Config) (*Engine, error) {
	log := c.Log
	if log == nil {
		log = slog.Default()
	}
	l := c.Strata
	if l == nil || l.Pack == nil {
		return nil, errors.New("a Strata start without its launch")
	}
	if c.Level != LevelAppContainer {
		return nil, fmt.Errorf("%w: Strata runs only in the AppContainer", ErrSandboxUnavailable)
	}
	lock := stratalock.Pinned()
	dir, err := filepath.Abs(l.Dir)
	if err != nil {
		return nil, err
	}
	python := filepath.Join(dir, filepath.FromSlash(lock.Run.Python))
	server := filepath.Join(dir, filepath.FromSlash(lock.Run.Server))
	control := filepath.Join(dir, filepath.FromSlash(lock.Run.Control))
	for _, p := range []string{python, server, filepath.Join(dir, filepath.FromSlash(lock.Run.Engine)), l.Bridge, l.Model, l.PLE} {
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			return nil, fmt.Errorf("a file of the Strata start is missing: %s", filepath.Base(p))
		}
	}
	if err := prepareStrata(dir, l, c.ModelGrant, c.OnGrant); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSandboxUnavailable, err)
	}
	sid, err := engineContainer()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSandboxUnavailable, err)
	}
	temp, err := containerTemp(sid)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSandboxUnavailable, err)
	}
	if err := confine.NoReparse(filepath.Dir(temp), temp); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSandboxUnavailable, err)
	}
	paths := strataPaths{Root: filepath.Join(temp, "st-"+randHex(4)), CUDACache: filepath.Join(temp, "strata-cuda")}
	paths.Config, paths.Log = filepath.Join(paths.Root, "run.json"), filepath.Join(paths.Root, "engine.log")
	cleanup := func() { removeUnder(temp, paths.Root) }
	ok := false
	defer func() {
		if !ok {
			cleanup()
		}
	}()
	for _, d := range append(append([]string{}, strataDirs...), "") {
		if err := mkdirUnder(temp, filepath.Join(paths.Root, d)); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrSandboxUnavailable, err)
		}
	}
	if err := mkdirUnder(temp, paths.CUDACache); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSandboxUnavailable, err)
	}
	t0 := time.Now()
	if paths.Tokenizer, err = strataTokenizer(ctx, temp, dir, python, l, c, log); err != nil {
		return nil, err
	}

	key := randHex(32)
	port, err := freePort()
	if err != nil {
		return nil, err
	}
	socket, err := newSocketPath()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSandboxUnavailable, err)
	}
	gpu := 0
	if g := c.GPUSelect; len(g) == 1 && g[0] >= '0' && g[0] <= '7' {
		gpu = int(g[0] - '0') // Strata numbers the cards as nvidia-smi does, and sets CUDA_VISIBLE_DEVICES from it itself
	}
	cfg, err := StrataRunConfig(l, c.Settings, paths, port, key, gpu)
	if err != nil {
		return nil, err
	}
	if err := writeUnder(temp, paths.Config, cfg); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSandboxUnavailable, err)
	}
	deadline := c.Deadline
	if deadline <= 0 {
		deadline = 5 * time.Minute
	}
	base := registerSocket(socket)
	p, err := spawnJob(jobOptions{
		Programs: []program{
			{Exe: l.Bridge, Args: []string{socket, fmt.Sprint(port)}, Dir: paths.Root},
			{Exe: python, Args: StrataServerArgs(server, paths.Config, port, c.Settings), Dir: control, LockToken: !strataNoLockForTest},
		},
		Limit: strataProcessLimit, Level: LevelAppContainer, MemLimit: c.MemLimit, GPUSelect: c.GPUSelect,
		Env: strataEnv(paths.Root, paths.CUDACache, filepath.Join(dir, filepath.FromSlash(lock.Run.Components))),
	})
	if err != nil {
		forgetSocket(socket)
		return nil, err
	}
	bridge := p.OtherPIDs()[0]
	e := &Engine{p: p, base: base, key: key, alias: c.Alias, socket: socket, log: log, pumpDone: make(chan struct{}), kind: strataKind, cleanup: cleanup}
	go e.pump(p.out)
	log.Info("engine spawned", "engine", "strata", "pid", p.PID(), "bridge_pid", bridge, "isolation", c.Level.String(), "integrity", p.Integrity(),
		"mem_cap_mb", c.MemLimit>>20, "ctx", c.Settings.Ctx, "people", Slots(c.Settings), "draft", StrataDrafts(c.Settings),
		"ram_reserve_mb", l.RAMReserveMiB, "vram_reserve_mb", l.VRAMReserveMB)
	ok = true // from here Stop cleans up
	if err := e.waitHealthy(ctx, deadline); err != nil {
		e.Stop()
		return nil, err
	}
	if owner, err := socketOwner(socket); err != nil || owner != bridge {
		e.Stop()
		if err != nil {
			return nil, fmt.Errorf("the socket's owner cannot be checked: %w", err)
		}
		return nil, fmt.Errorf("the socket is not owned by the bridge (owner %d)", owner)
	}
	e.Started = time.Since(t0)
	log.Info("engine healthy", "engine", "strata", "pid", p.PID(), "start_ms", e.Started.Milliseconds())
	return e, nil
}

// strataNoLockForTest is set only by the test that shows the token lock is needed: without it Strata's server cannot start
// its engine in the AppContainer.
var strataNoLockForTest bool

// prepareStrata lets the container read the Strata install, the bridge and the pack's files. The install and the bridge are
// the agent's own and signed; the pack's folder is granted as a model folder is (prepareModel), and every file of the pack is
// checked on its own, because a file moved in from elsewhere keeps its own permissions.
func prepareStrata(dir string, l *StrataLaunch, grant string, added func(string)) error {
	if _, err := engineContainer(); err != nil {
		return err
	}
	if err := grantEngineFolder(dir); err != nil {
		return fmt.Errorf("Strata folder: %w", err)
	}
	if err := grantEngineFolder(l.Bridge); err != nil {
		return fmt.Errorf("the bridge: %w", err)
	}
	if err := prepareModel(grant, l.Model, added); err != nil {
		return fmt.Errorf("model folder: %w", err)
	}
	if grant == "" {
		return nil
	}
	if added == nil {
		added = func(string) {}
	}
	all, err := allPackages()
	if err != nil {
		return err
	}
	files := []string{l.Model, l.PLE, l.Tokenizer}
	if l.MTP != "" {
		files = append(files, l.MTP)
	}
	for _, f := range l.Pack.Files {
		if f.Role == "tokenizer" {
			files = append(files, filepath.Join(l.Tokenizer, filepath.Base(filepath.FromSlash(f.Path))))
		}
	}
	for _, p := range files {
		if err := noLinkOnTheWay(p); err != nil {
			return err
		}
		ok, err := allowsRead(p, all)
		if err != nil {
			return err
		}
		if !ok {
			if err := grantRead(p, all); err != nil {
				return err
			}
			added(p)
		}
	}
	return nil
}

// strataTokenizer returns the folder of the converted tokenizer the server reads, in the container's folder. Strata's own
// code converts the pack's four Hugging Face files, run in the sandbox like the engine (its own job, one process, the memory
// cap, no network), and the five files it writes must be exactly the ones strata.lock pins. A conversion of an earlier start
// of this agent run is used again when its files still match.
func strataTokenizer(ctx context.Context, temp, dir, python string, l *StrataLaunch, c Config, log *slog.Logger) (string, error) {
	out := filepath.Join(temp, "strata-tok-"+l.Pack.Pack)
	tok := filepath.Join(out, "tokenizer")
	if converted(temp, tok, l.Pack.TokenizerConverted) == nil {
		return tok, nil
	}
	removeUnder(temp, out)
	if err := mkdirUnder(temp, out); err != nil {
		return "", fmt.Errorf("%w: %v", ErrSandboxUnavailable, err)
	}
	t0 := time.Now()
	tools := filepath.Join(dir, filepath.FromSlash(stratalock.Pinned().Run.Tools))
	p, err := spawnJob(jobOptions{
		Programs: []program{{Exe: python, Args: []string{"-I", "-B", "-X", "utf8", "-c", tokenizerCode, tools, l.Tokenizer, out}, Dir: out}},
		Limit:    1, Level: LevelAppContainer, MemLimit: c.MemLimit,
		Env: []string{"TEMP=" + out, "TMP=" + out, "USERPROFILE=" + out, "LOCALAPPDATA=" + out, "APPDATA=" + out},
	})
	if err != nil {
		return "", err
	}
	go io.Copy(io.Discard, p.out) // its output may quote paths: none of it reaches the log
	select {
	case <-p.Done():
	case <-ctx.Done():
	case <-time.After(3 * time.Minute):
	}
	p.Kill()
	p.out.Close()
	code := p.ExitCode()
	if err := converted(temp, tok, l.Pack.TokenizerConverted); err != nil {
		log.Error("the converted tokenizer is not the one strata.lock pins", "exit_code", code, "why", err.Error())
		return "", fmt.Errorf("%w: the tokenizer conversion: %v", ErrEngineExited, err)
	}
	log.Info("tokenizer converted for Strata", "pack", l.Pack.Pack, "ms", time.Since(t0).Milliseconds())
	return tok, nil
}

// converted checks the converted tokenizer against the lock: these files and no others, each with its size and SHA-256.
func converted(temp, dir string, want []stratalock.File) error {
	if err := confine.NoReparse(temp, dir); err != nil {
		return err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return errors.New("not there")
	}
	if len(ents) != len(want) {
		return fmt.Errorf("%d files, the lock pins %d", len(ents), len(want))
	}
	for _, f := range want {
		path := filepath.Join(dir, f.Path)
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Size() != f.Size {
			return fmt.Errorf("%s is missing or has another size", f.Path)
		}
		sum, err := fileSHA256(path)
		if err != nil || sum != f.SHA256 {
			return fmt.Errorf("%s does not match its SHA-256", f.Path)
		}
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// mkdirUnder makes a folder inside the container's folder, never through a link a model left there.
func mkdirUnder(root, dir string) error {
	if err := confine.NoReparse(root, filepath.Dir(dir)); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return confine.NoReparse(root, dir)
}

// writeUnder writes a file inside the container's folder, never through a link.
func writeUnder(root, path string, b []byte) error {
	if err := confine.NoReparse(root, filepath.Dir(path)); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := confine.UnderRoot(f, root); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	_, werr := f.Write(b)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// removeUnder removes a folder the agent made inside the container's folder, unless a link is on the way to it.
func removeUnder(root, dir string) {
	if !strings.HasPrefix(strings.ToLower(dir), strings.ToLower(root)+string(filepath.Separator)) {
		return
	}
	if confine.NoReparse(root, dir) != nil {
		return
	}
	for i := 0; i < 10; i++ { // the processes that held files there may take a moment to let go
		if err := removeTree(dir); err == nil || errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// removeTree removes a folder and what is in it, and never follows a link: a junction or symlink a process in the container
// left there is removed itself, never what it leads to.
func removeTree(dir string) error {
	p16, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	attrs, err := windows.GetFileAttributes(p16)
	if err != nil {
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return os.ErrNotExist
		}
		return err
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0 && attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		ents, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		var first error
		for _, e := range ents {
			if err := removeTree(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) && first == nil {
				first = err
			}
		}
		if first != nil {
			return first
		}
	}
	if attrs&windows.FILE_ATTRIBUTE_READONLY != 0 {
		windows.SetFileAttributes(p16, attrs&^windows.FILE_ATTRIBUTE_READONLY)
	}
	if attrs&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return windows.RemoveDirectory(p16)
	}
	return windows.DeleteFile(p16)
}

// jobPIDs is every process in the engine's job.
func jobPIDs(p *proc) []uint32 { return p.JobPIDs() }

// endJob ends every process of the job and keeps its handles: when one program of a Strata load is gone, so is the load.
func endJob(p *proc) { windows.TerminateJobObject(p.job, 1) }

// waitJobGone ends every process of the job and waits until each has really exited, at most limit. A process leaves the
// job's list at once, but one that locked GBs of RAM takes seconds more to end; an unload is done only when the GPU and the
// RAM are free again.
func waitJobGone(p *proc, limit time.Duration) {
	var hs []windows.Handle
	for _, pid := range p.JobPIDs() {
		if h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid); err == nil {
			hs = append(hs, h)
		}
	}
	windows.TerminateJobObject(p.job, 1)
	deadline := time.Now().Add(limit)
	for _, h := range hs {
		if left := time.Until(deadline); left > 0 {
			windows.WaitForSingleObject(h, uint32(left/time.Millisecond))
		}
		windows.CloseHandle(h)
	}
}

// ContainerFolder is the one folder the sandbox can write to (its profile's Temp), for the tests that search it.
func ContainerFolder() (string, error) {
	sid, err := engineContainer()
	if err != nil {
		return "", err
	}
	return containerTemp(sid)
}
