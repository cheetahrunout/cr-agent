package runner

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// Fixed places of the container image and its volumes. The agent and the runner use the same paths: the model volume is
// /models in both containers (read-write in the agent's, read-only in the engine's), the socket volume /run/cr in both.
const (
	DefaultSocketDir = "/run/cr"
	DefaultModelsDir = "/models"
	// EngineRoot holds the pinned engine, unpacked at build time and checked against engine.lock: <EngineRoot>/<tag>/.
	EngineRoot = "/opt/cr/engine"
	// RunnerSocketName is the runner's socket in the socket folder.
	RunnerSocketName = "runner.sock"
	// SocketOrigin is the CORS origin the agent gives an engine on a socket (supervisor.socketOrigin): no web page has it.
	SocketOrigin = "http://cr-engine.invalid"
)

// Binaries is the fixed list of what the runner may start: a name the agent says, and the file it stands for in the engine
// folder. Nothing else is ever executed, and never through a shell.
var Binaries = map[string]string{"llama-server": "llama-server"}

// Policy is where the runner finds the engine, the models and the sockets.
type Policy struct {
	EngineDir string // the pinned engine's folder; also the working directory of what runs
	ModelsDir string // the model volume, mounted read-only
	SocketDir string // the shared socket volume
}

// Checked is a start request the policy accepts.
type Checked struct {
	Exe    string   // absolute path of the binary
	Args   []string // the arguments as given (all checked)
	Socket string   // the engine's own socket, when it serves; the runner removes it when the process ends
	CUDA   string   // CUDA_VISIBLE_DEVICES, "" to leave every card visible
}

type kind int

const (
	kNone kind = iota
	kModel
	kAlias
	kSocket
	kKey
	kInt
	kEnum
	kTemplate
)

type flagRule struct {
	kind     kind
	min, max int
	enum     []string
}

// serveFlags is the closed set of flags the agent's BuildArgs emits (internal/supervisor/settings.go), each with the values it
// may take. A flag not here is refused, and so is any flag given twice. When BuildArgs gains a flag, this table must gain it
// too, or the engine container refuses the start: that is the point.
var serveFlags = map[string]flagRule{
	"-m":                    {kind: kModel},
	"--alias":               {kind: kAlias},
	"--host":                {kind: kSocket},
	"--api-key":             {kind: kKey},
	"--jinja":               {kind: kNone},
	"--no-webui":            {kind: kNone},
	"--no-slots":            {kind: kNone},
	"--no-cors-credentials": {kind: kNone},
	"-no-kvu":               {kind: kNone},
	"--cors-origins":        {kind: kEnum, enum: []string{SocketOrigin}},
	"--reasoning-format":    {kind: kEnum, enum: []string{"deepseek"}},
	"--fit":                 {kind: kEnum, enum: []string{"off"}},
	// Drafting ahead with the model's own layers (B84): the one value the agent ever passes.
	"--spec-type":     {kind: kEnum, enum: []string{"draft-mtp"}},
	"-c":              {kind: kInt, min: 512, max: protocol.MaxCtx},
	"-ngl":            {kind: kInt, min: 0, max: 1024},
	"-t":              {kind: kInt, min: 1, max: 256},
	"-ctk":            {kind: kEnum, enum: []string{"f16", "q8_0"}},
	"-ctv":            {kind: kEnum, enum: []string{"f16", "q8_0"}},
	"-fa":             {kind: kEnum, enum: []string{"on", "auto"}},
	"-np":             {kind: kInt, min: 1, max: 4},
	"--n-cpu-moe":     {kind: kInt, min: 0, max: 1024},
	"--chat-template": {kind: kTemplate},
}

// required are the flags a serving start must have: the model, its name, the socket and the per-launch key.
var required = []string{"-m", "--alias", "--host", "--api-key"}

// probes are the only other argument vectors: a look at the build and at the devices, with no model and no socket.
var probes = [][]string{{"--list-devices"}, {"--version"}}

var (
	reEngineSocket = regexp.MustCompile(`^engine-[0-9a-f]{16,64}\.sock$`)
	reAPIKey       = regexp.MustCompile(`^[0-9a-f]{32,128}$`)
	reInt          = regexp.MustCompile(`^(0|[1-9][0-9]{0,6})$`)
)

// Check refuses anything but a binary of the list with arguments of the closed set. It reads the file system only to see that
// the model is a regular file inside the model folder and that the socket does not exist yet.
func (p Policy) Check(r StartRequest) (*Checked, error) {
	name, ok := Binaries[r.Bin]
	if !ok {
		return nil, fmt.Errorf("%q is not a binary this runner starts", r.Bin)
	}
	c := &Checked{Exe: filepath.Join(p.EngineDir, name), Args: r.Args}
	switch r.GPU {
	case "", "all":
	default:
		if len(r.GPU) != 1 || r.GPU[0] < '0' || r.GPU[0] > '7' {
			return nil, errors.New("gpu must be all or 0..7")
		}
		c.CUDA = r.GPU
	}
	if len(r.Args) > 64 {
		return nil, errors.New("too many arguments")
	}
	for _, a := range r.Args {
		if len(a) > 1024 || strings.ContainsRune(a, 0) {
			return nil, errors.New("an argument is too long or holds a NUL")
		}
	}
	for _, pr := range probes {
		if equal(r.Args, pr) {
			return c, nil
		}
	}
	seen := map[string]bool{}
	for i := 0; i < len(r.Args); i++ {
		f := r.Args[i]
		rule, ok := serveFlags[f]
		if !ok {
			return nil, fmt.Errorf("argument %d (%.40q) is not a flag this runner allows", i, f)
		}
		if seen[f] {
			return nil, fmt.Errorf("flag %s given twice", f)
		}
		seen[f] = true
		if rule.kind == kNone {
			continue
		}
		if i+1 >= len(r.Args) {
			return nil, fmt.Errorf("flag %s has no value", f)
		}
		i++
		v := r.Args[i]
		if err := p.checkValue(f, rule, v, c); err != nil {
			return nil, err
		}
	}
	for _, f := range required {
		if !seen[f] {
			return nil, fmt.Errorf("flag %s is required", f)
		}
	}
	return c, nil
}

func (p Policy) checkValue(f string, rule flagRule, v string, c *Checked) error {
	bad := func(why string) error { return fmt.Errorf("value of %s: %s", f, why) }
	switch rule.kind {
	case kModel:
		if err := p.checkModel(v); err != nil {
			return bad(err.Error())
		}
	case kAlias:
		if !protocol.ValidModelID(v) {
			return bad("not a model id")
		}
	case kSocket:
		if filepath.Clean(v) != v || filepath.Dir(v) != filepath.Clean(p.SocketDir) || !reEngineSocket.MatchString(filepath.Base(v)) {
			return bad("not an engine socket in the socket folder")
		}
		if _, err := os.Lstat(v); !errors.Is(err, os.ErrNotExist) {
			return bad("the socket already exists")
		}
		c.Socket = v
	case kKey:
		if !reAPIKey.MatchString(v) {
			return bad("not a per-launch key")
		}
	case kInt:
		if !reInt.MatchString(v) {
			return bad("not a number")
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < rule.min || n > rule.max {
			return bad(fmt.Sprintf("must be %d..%d", rule.min, rule.max))
		}
	case kEnum:
		for _, e := range rule.enum {
			if v == e {
				return nil
			}
		}
		return bad("not an allowed value")
	case kTemplate:
		if !protocol.BuiltinTemplates[v] {
			return bad("not a built-in template name")
		}
	}
	return nil
}

// checkModel: an absolute, clean path to a .gguf file inside the model folder that stays inside it once links are resolved.
func (p Policy) checkModel(v string) error {
	root := filepath.Clean(p.ModelsDir)
	if !filepath.IsAbs(v) || filepath.Clean(v) != v || !strings.HasPrefix(v, root+string(filepath.Separator)) {
		return errors.New("not a path inside the model folder")
	}
	if !strings.EqualFold(filepath.Ext(v), ".gguf") {
		return errors.New("not a .gguf file")
	}
	real, err := filepath.EvalSymlinks(v)
	if err != nil {
		return errors.New("the file cannot be found")
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return errors.New("the model folder cannot be found")
	}
	if !strings.HasPrefix(real, realRoot+string(filepath.Separator)) {
		return errors.New("the file resolves outside the model folder")
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	return nil
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Env is the whole environment a started process gets: a fixed PATH, the engine folder for its libraries, the NVIDIA
// variables the container runtime set for the runner itself, and the card choice. Nothing else of the runner's environment.
func Env(engineDir, cuda string, getenv func(string) string) []string {
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LD_LIBRARY_PATH=" + engineDir, "HOME=/nonexistent", "LANG=C.UTF-8"}
	for _, k := range []string{"NVIDIA_VISIBLE_DEVICES", "NVIDIA_DRIVER_CAPABILITIES"} {
		if v := getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	if cuda != "" {
		env = append(env, "CUDA_VISIBLE_DEVICES="+cuda)
	}
	return env
}
