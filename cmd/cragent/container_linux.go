//go:build linux

package main

// What the agent needs on Linux, in its container (ruling B86): the engine through the engine service's runner, the GPUs
// from the runner's one nvidia-smi query, the signed image record, approvals and the tray's other actions on the control
// socket, and a Hugging Face token from a Docker secret file.

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/agent"
	"github.com/cheetahrunout/cr-agent/internal/container"
	"github.com/cheetahrunout/cr-agent/internal/hw"
	"github.com/cheetahrunout/cr-agent/internal/local"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/runner"
	"github.com/cheetahrunout/cr-agent/internal/supervisor"
	"github.com/cheetahrunout/cr-agent/internal/trust"
	"github.com/cheetahrunout/cr-agent/internal/updater"
)

// localControl: approvals and the tray's other actions are answered on the control socket here.
const localControl = true

// hfTokenFile is where a Docker secret named hf_token appears; CR_HF_TOKEN_FILE names another file.
const hfTokenFile = "/run/secrets/hf_token"

var plat struct {
	rt string
	ic *updater.ImageChecker
}

func (ap *app) runtime() string {
	if plat.rt == "" {
		return container.Runtime()
	}
	return plat.rt
}

// platformConfig completes the agent's configuration before it is built.
func (ap *app) platformConfig(cfg *agent.Config) {
	plat.rt = container.Runtime()
	cfg.Runtime = plat.rt
	if plat.rt != protocol.RuntimeContainer {
		return
	}
	ic, err := updater.NewImageChecker(updater.ImageConfig{Base: ap.o.releaseBase, Keys: trust.Keys(), Version: version,
		Digest: os.Getenv("CR_IMAGE_DIGEST"), StatePath: updater.ImageStatePath(ap.st.Dir()), Log: ap.log})
	if err != nil {
		ap.log.Error("the image record cannot be checked", "err", err.Error())
	} else {
		plat.ic = ic
		cfg.Image = ic.Hello
	}
	if cfg.Connector != nil {
		return
	}
	// The pinned engine is unpacked in the image at a fixed path; the runner starts it from its own copy of that path.
	if cfg.EngineDir == "" {
		cfg.EngineDir = filepath.Join(runner.EngineRoot, llamaTag)
	}
	hw.GPUQuery = supervisor.RunnerGPUs
	cfg.GPUInUse = nil // the per-process query answers nothing in a container (docs/container-findings.md, section 5)
	cfg.MemLimit = 0   // the engine service's memory is the compose file's to set
	if ap.q != nil {
		ap.q.Notify = func(title, text string) {
			if title != "" {
				ap.log.Warn(title, "download", strings.ReplaceAll(text, "\n", " "),
					"answer_within", "10 minutes", "how", "docker compose exec agent cragent approvals")
			}
		}
	}
	if ap.hfToken == "" {
		if tok := secretToken(); tok != "" {
			ap.hfToken = tok
			ap.log.Info("the Hugging Face token comes from the secret file") // never the token
		}
	}
}

// secretToken reads a Hugging Face token from the secret file, if there is one: the first line, at most 4 KiB.
func secretToken() string {
	path := os.Getenv("CR_HF_TOKEN_FILE")
	if path == "" {
		path = hfTokenFile
	}
	b, err := os.ReadFile(path)
	if err != nil || len(b) > 4096 {
		return ""
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(line)
}

// platformRun starts what runs beside the agent: the image check (once now, before the first hello, then daily) and the
// control socket.
func (ap *app) platformRun() {
	if plat.ic != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		if err := plat.ic.Check(ctx); err != nil {
			ap.log.Info("the image record check found nothing usable", "err", err.Error())
		}
		cancel()
		if s := plat.ic.Status(); s.Verified {
			ap.log.Info("a signed image: its programs match the signed record of version "+s.Own.Version, "digest", s.Own.Digest)
			if s.Digest != "" && s.Digest != s.Own.Digest {
				ap.log.Warn("CR_IMAGE_DIGEST names another digest than the signed record of this image; it is not needed and can be left out",
					"compose_names", s.Digest, "record_names", s.Own.Digest)
			}
		} else {
			ap.log.Warn("not a signed image: "+s.Why, "version", version)
		}
		go func() {
			time.Sleep(24*time.Hour + time.Duration(rand.Int64N(int64(time.Hour))))
			plat.ic.Loop(context.Background(), ap.requestRefresh)
		}()
	}
	ln, err := local.Listen(ap.st.Dir())
	if err != nil {
		ap.log.Error("the control socket cannot be made: cragent commands will not reach this agent", "err", err.Error())
		return
	}
	go func() {
		if err := (&local.Server{Handle: ap.handleLocal, Log: ap.log}).Serve(ln); err != nil && !errors.Is(err, context.Canceled) {
			ap.log.Error("the control socket stopped", "err", err.Error())
		}
	}()
	ap.log.Info("local commands answer here: docker compose exec agent cragent status", "socket", local.Path(ap.st.Dir()))
	if plat.rt == protocol.RuntimeContainer && ap.ownServer == "" {
		ap.log.Info("the engine runs in the engine service's container, started by its runner over the socket volume",
			"runner", filepath.Join(supervisor.SocketDir, runner.RunnerSocketName))
	}
	if !ap.st.Paired() && os.Getenv("CR_PAIR_CODE") == "" {
		ap.log.Info("not paired: run docker compose exec agent cragent pair <code>, with a code from the hub's Add a machine")
	}
}

// imageLines is what `cragent status` says of the image.
func (ap *app) imageLines() []string {
	if plat.ic == nil {
		return nil
	}
	s := plat.ic.Status()
	var out []string
	if s.Verified {
		out = append(out, "Image: a signed image. Its programs match the signed record of version "+s.Own.Version+", which names "+s.Own.Digest+".")
		if s.Digest != "" && s.Digest != s.Own.Digest {
			out = append(out, "CR_IMAGE_DIGEST names "+s.Digest+", another digest; it is not needed and can be left out.")
		}
	} else {
		out = append(out, "Image: NOT a signed image of version "+version+": "+s.Why+".")
	}
	if s.Newer {
		out = append(out, "A newer image is published, checked against the release key: version "+s.Latest.Version+", "+s.Latest.Digest+".",
			"To move to it, run beside your compose file:", "  "+s.Commands[0], "  "+s.Commands[1],
			"(a compose file that pins the image by digest: first write this line in the .env beside it: "+s.EnvLine+")")
	} else if s.Latest != nil {
		out = append(out, "Latest published image: version "+s.Latest.Version+" (not newer than this one).")
	}
	if !s.Checked.IsZero() {
		line := "Image record last checked: " + s.Checked.UTC().Format(time.RFC3339)
		if s.LastError != "" {
			line += " (" + strings.ReplaceAll(s.LastError, "\n", "; ") + ")"
		}
		out = append(out, line)
	}
	return out
}
