// Package stratalock reads strata.lock, compiled into the agent (rulings B85 and B89): the one Strata release the agent may
// install, its two archives with their size and SHA-256, every file those archives hold, the lines of Strata's output that may
// reach the agent log, the lowest NVIDIA driver it needs, and the packs it may load with every file of each. Nothing Strata may
// run or load is outside this file. A Strata update is a new agent release with a new lock, never automatic.
package stratalock

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	cragent "github.com/cheetahrunout/cr-agent"
)

// Archive is one of Strata's own release archives, carried byte for byte inside the agent's own signed release asset.
type Archive struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// Into is the folder of the install it unpacks into: control, or the engine's place in Strata's own component layout
	// (components/shapes/q4_lite/engine/<version>-<platform>), where Strata's server looks for the engine's version and so
	// for what it may pass it (--parallel, --ram-reserve-mib).
	Into string `json:"into"`
}

// File is one installed file, by its path under the install folder (control/... or engine/...).
type File struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Run names the files a start uses, under the install folder.
type Run struct {
	Python  string `json:"python"`  // Control's own CPython
	Server  string `json:"server"`  // serve/server.py, started directly, never through Strata's launcher
	Engine  string `json:"engine"`  // strata-q4-lite.exe, named by path in the run config
	Tools   string `json:"tools"`   // Control's tools folder, for the tokenizer conversion
	Control string `json:"control"` // the server's working directory
	// Components is STRATA_COMPONENTS_DIR: the engine's version is read there (nothing is hashed or fetched by Strata).
	Components string `json:"components"`
}

// PackFile is one file of a pack in the Hugging Face repo: the path there (and on the PC under the model's folder).
type PackFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Role   string `json:"role"` // model | ple | mtp | tokenizer
}

// Pack is a model Strata may load, every file pinned.
type Pack struct {
	Pack        string     `json:"pack"`
	Label       string     `json:"label"`
	ModelName   string     `json:"model_name"`
	Arch        string     `json:"arch"`
	Repo        string     `json:"repo"`
	Commit      string     `json:"commit"`
	CtxMax      int        `json:"ctx_max"`
	MaxParallel int        `json:"max_parallel"`
	Drafting    bool       `json:"drafting"`
	KVTypes     []string   `json:"kv_types"`
	Files       []PackFile `json:"files"`
	// TokenizerConverted is what Strata's own conversion makes of the tokenizer files (strata_tokenizer.extract_hf with the
	// source folder named "tokenizer"): the server reads only these, so the agent checks them before every start.
	TokenizerConverted []File `json:"tokenizer_converted"`
}

// Lock is strata.lock.
type Lock struct {
	Strata        string    `json:"strata"`
	Control       string    `json:"control"`
	ControlCommit string    `json:"control_commit"`
	Engine        string    `json:"engine"`
	EngineBuild   string    `json:"engine_build"`
	Upstream      string    `json:"upstream"`
	MinDriver     string    `json:"min_driver"`
	Asset         string    `json:"asset"`
	Archives      []Archive `json:"archives"`
	Run           Run       `json:"run"`
	StderrAllow   []string  `json:"stderr_allow"`
	Packs         []Pack    `json:"packs"`
	Files         []File    `json:"files"`

	allow  []*regexp.Regexp
	byPath map[string]File
}

var (
	reVersion = regexp.MustCompile(`^\d{1,3}\.\d{1,3}\.\d{1,3}$`)
	reSHA     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reCommit  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	reDriver  = regexp.MustCompile(`^\d{3}(\.\d{1,3})?$`)
	rePack    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)
	reRepo    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,95}/[A-Za-z0-9][A-Za-z0-9._-]{0,95}$`)
	reSeg     = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,120}$`)
	reAsset   = regexp.MustCompile(`^strata-\d{1,3}\.\d{1,3}\.\d{1,3}-windows-amd64\.zip$`)
	rePackSeg = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)
)

var devices = map[string]bool{"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true}

func badSegment(seg string) bool {
	if !reSeg.MatchString(seg) || seg == "." || seg == ".." || strings.HasSuffix(seg, ".") {
		return true
	}
	base := strings.ToUpper(seg)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	if devices[base] {
		return true
	}
	return len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '0' && base[3] <= '9'
}

// SafePath reports whether p is a path the agent may install: control/... or components/..., plain segments only, at most
// 12 deep.
func SafePath(p string) bool {
	segs := strings.Split(p, "/")
	if len(segs) < 2 || len(segs) > 12 || (segs[0] != "control" && segs[0] != "components") {
		return false
	}
	for _, s := range segs[1:] {
		if badSegment(s) {
			return false
		}
	}
	return true
}

// ValidPackPath reports whether p is a pack file path the agent may write under a model's folder: one or two segments, no
// "..", no device names, nothing that could leave the folder.
func ValidPackPath(p string) bool {
	segs := strings.Split(p, "/")
	if len(segs) < 1 || len(segs) > 2 || strings.Contains(p, "..") {
		return false
	}
	for _, s := range segs {
		if !rePackSeg.MatchString(s) || badSegment(s) {
			return false
		}
	}
	return true
}

// Parse reads and checks a lock file.
func Parse(b []byte) (*Lock, error) {
	var l Lock
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("strata.lock: %w", err)
	}
	switch {
	case !reVersion.MatchString(l.Strata) || !reVersion.MatchString(l.Control) || !reVersion.MatchString(l.Engine):
		return nil, fmt.Errorf("strata.lock: bad version")
	case !reCommit.MatchString(l.ControlCommit):
		return nil, fmt.Errorf("strata.lock: bad control_commit")
	case !strings.HasPrefix(l.Upstream, "https://github.com/Niko1221/Strata/releases/download/v"+l.Strata+"/"):
		return nil, fmt.Errorf("strata.lock: upstream is not Strata's own release v%s", l.Strata)
	case !reDriver.MatchString(l.MinDriver):
		return nil, fmt.Errorf("strata.lock: bad min_driver %q", l.MinDriver)
	case l.Asset != "strata-"+l.Strata+"-windows-amd64.zip" || !reAsset.MatchString(l.Asset):
		return nil, fmt.Errorf("strata.lock: the asset must be strata-%s-windows-amd64.zip", l.Strata)
	case len(l.Archives) != 2:
		return nil, fmt.Errorf("strata.lock: want the Control and the engine archive")
	case len(l.Packs) == 0 || len(l.Packs) > 8:
		return nil, fmt.Errorf("strata.lock: packs missing or too many")
	}
	into := map[string]bool{}
	for _, a := range l.Archives {
		if !SafePath(a.Into+"/x") || into[strings.Split(a.Into, "/")[0]] || a.Size <= 0 || !reSHA.MatchString(a.SHA256) ||
			badSegment(a.Name) || !(strings.HasSuffix(a.Name, ".zip") || strings.HasSuffix(a.Name, ".tar.gz")) {
			return nil, fmt.Errorf("strata.lock: bad archive entry %q", a.Name)
		}
		into[strings.Split(a.Into, "/")[0]] = true
	}
	for _, p := range []string{l.Run.Python, l.Run.Server, l.Run.Engine, l.Run.Tools + "/x", l.Run.Control + "/x", l.Run.Components + "/x"} {
		if !SafePath(p) {
			return nil, fmt.Errorf("strata.lock: bad run path %q", p)
		}
	}
	for _, p := range l.StderrAllow {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("strata.lock: stderr_allow: %w", err)
		}
		l.allow = append(l.allow, re)
	}
	seenPack := map[string]bool{}
	for _, p := range l.Packs {
		if err := p.check(); err != nil {
			return nil, err
		}
		if seenPack[p.Pack] {
			return nil, fmt.Errorf("strata.lock: pack %q twice", p.Pack)
		}
		seenPack[p.Pack] = true
	}
	l.byPath = map[string]File{}
	for _, f := range l.Files {
		key := strings.ToLower(f.Path)
		if !SafePath(f.Path) || f.Size < 0 || f.Size > 4<<30 || !reSHA.MatchString(f.SHA256) {
			return nil, fmt.Errorf("strata.lock: bad file entry %q", f.Path)
		}
		if _, dup := l.byPath[key]; dup {
			return nil, fmt.Errorf("strata.lock: file %q twice", f.Path)
		}
		l.byPath[key] = f
	}
	return &l, nil
}

func (p *Pack) check() error {
	bad := func(what string) error { return fmt.Errorf("strata.lock: pack %q: %s", p.Pack, what) }
	switch {
	case !rePack.MatchString(p.Pack):
		return bad("bad name")
	case p.Label == "" || len(p.Label) > 40:
		return bad("bad label")
	case !reRepo.MatchString(p.Repo) || !reCommit.MatchString(p.Commit):
		return bad("bad repo or commit")
	case p.CtxMax < 4096 || p.CtxMax > 262144:
		return bad("ctx_max must be 4096..262144 (ruling B85)")
	case p.MaxParallel < 1 || p.MaxParallel > 4:
		return bad("max_parallel must be 1..4")
	case len(p.KVTypes) == 0:
		return bad("no kv_types")
	case len(p.Files) == 0 || len(p.Files) > 16:
		return bad("files missing or more than 16")
	case len(p.TokenizerConverted) == 0:
		return bad("no converted tokenizer")
	}
	roles := map[string]int{}
	seen := map[string]bool{}
	for _, f := range p.Files {
		if !ValidPackPath(f.Path) || f.Size <= 0 || !reSHA.MatchString(f.SHA256) || seen[strings.ToLower(f.Path)] {
			return bad("bad file " + f.Path)
		}
		seen[strings.ToLower(f.Path)] = true
		switch f.Role {
		case "model", "ple", "mtp":
			if !(strings.HasSuffix(f.Path, ".strata") || strings.HasSuffix(f.Path, ".gguf")) || strings.Contains(f.Path, "/") {
				return bad("a model, PLE or MTP file must be a .strata or .gguf at the top of the repo: " + f.Path)
			}
		case "tokenizer":
			if !strings.HasPrefix(f.Path, "tokenizer/") || !(strings.HasSuffix(f.Path, ".json") || strings.HasSuffix(f.Path, ".jinja")) {
				return bad("a tokenizer file must be tokenizer/<name>.json or .jinja: " + f.Path)
			}
		default:
			return bad("unknown role " + f.Role)
		}
		roles[f.Role]++
	}
	if roles["model"] != 1 || roles["ple"] != 1 || roles["mtp"] > 1 || roles["tokenizer"] < 1 {
		return bad("needs one model, one PLE table, at most one MTP pack and the tokenizer")
	}
	if roles["mtp"] == 0 && p.Drafting {
		return bad("drafting without an MTP pack")
	}
	for _, f := range p.TokenizerConverted {
		if badSegment(f.Path) || f.Size <= 0 || !reSHA.MatchString(f.SHA256) {
			return bad("bad converted tokenizer file " + f.Path)
		}
	}
	return nil
}

// File looks up an installed file by its path (control/... or engine/...).
func (l *Lock) File(path string) (File, bool) {
	f, ok := l.byPath[strings.ToLower(path)]
	return f, ok
}

// Allowed reports whether a line of Strata's output may be written to the agent log (ruling B16). A line with a backslash or
// a drive letter is never written: Strata's error output quotes the model's and the container's paths.
func (l *Lock) Allowed(line string) bool {
	if strings.ContainsAny(line, `\`) || strings.Contains(line, ":/") && !strings.Contains(line, "http://127.0.0.1:") {
		return false
	}
	for _, re := range l.allow {
		if re.MatchString(line) {
			return true
		}
	}
	return false
}

// Pack looks a pack up by its name.
func (l *Lock) Pack(name string) (*Pack, bool) {
	for i := range l.Packs {
		if l.Packs[i].Pack == name {
			return &l.Packs[i], true
		}
	}
	return nil, false
}

// PackOf is the pack whose repo, commit and files are exactly these (in any order), so a download names a whole pack. ok is
// false when they are not; why says what is off without echoing anything the hub sent.
func (l *Lock) PackOf(repo, commit string, files []string) (p *Pack, why string) {
	for i := range l.Packs {
		c := &l.Packs[i]
		if c.Repo != repo {
			continue
		}
		if c.Commit != commit {
			return nil, "the commit is not the one this agent's Strata lock pins for that repo"
		}
		if len(files) != len(c.Files) {
			return nil, "a Strata pack is downloaded whole: every file its lock lists, nothing else"
		}
		want := map[string]bool{}
		for _, f := range c.Files {
			want[f.Path] = true
		}
		for _, f := range files {
			if !want[f] {
				return nil, "a file is not in this agent's Strata lock for that pack"
			}
			delete(want, f)
		}
		if len(want) != 0 {
			return nil, "a Strata pack is downloaded whole: every file its lock lists, nothing else"
		}
		return c, ""
	}
	return nil, "that repo holds no pack this agent's Strata lock lists"
}

// File looks up a pack file by its path in the repo.
func (p *Pack) File(path string) (PackFile, bool) {
	for _, f := range p.Files {
		if f.Path == path {
			return f, true
		}
	}
	return PackFile{}, false
}

// Role is the file of a role ("model", "ple", "mtp"); ok is false when the pack has none.
func (p *Pack) Role(role string) (PackFile, bool) {
	for _, f := range p.Files {
		if f.Role == role {
			return f, true
		}
	}
	return PackFile{}, false
}

// KnowsKV reports whether the pack takes a cache type.
func (p *Pack) KnowsKV(kv string) bool {
	for _, k := range p.KVTypes {
		if k == kv {
			return true
		}
	}
	return false
}

// Size is all of a pack's files together.
func (p *Pack) Size() int64 {
	var n int64
	for _, f := range p.Files {
		n += f.Size
	}
	return n
}

var pinned = func() *Lock {
	l, err := Parse(cragent.StrataLock)
	if err != nil {
		panic(err) // a build with a broken lock must not start
	}
	return l
}()

// Pinned is the lock compiled into this build.
func Pinned() *Lock { return pinned }

// SwapForTest puts another lock in place of the compiled one for the length of a test, and returns what puts it back. It
// panics outside a test binary: no build of the agent can load or install anything a lock other than its own names.
func SwapForTest(l *Lock) (restore func()) {
	if !testing.Testing() {
		panic("stratalock: SwapForTest outside a test")
	}
	old := pinned
	pinned = l
	return func() { pinned = old }
}
