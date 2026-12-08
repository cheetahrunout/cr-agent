// Package enginelock reads the engine pin compiled into the agent (engine.lock, supported_archs.txt
// and supported_pre.txt at the root of the repository).
package enginelock

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	cragent "github.com/cheetahrunout/cr-agent"
)

// Archive is one official llama.cpp zip.
type Archive struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// Platform is a build of the pinned tag for another platform than Windows.
type Platform struct {
	Platform string    `json:"platform"`
	Archives []Archive `json:"archives"`
}

// Lock is engine.lock.
type Lock struct {
	Tag         string    `json:"llama_tag"`
	Commit      string    `json:"commit"`
	Backend     string    `json:"backend"`
	Upstream    string    `json:"upstream"`
	Archives    []Archive `json:"archives"`
	StderrAllow []string  `json:"stderr_allow"`
	// MinDriver is the lowest NVIDIA driver the pinned engine is known to need on any card (CUDA 13.x under minor version
	// compatibility: 580, docs/engine-update-notes.md section 3). A host below it is told to update instead of being
	// offered a weaker sandbox. MinDriverPTX is what a card the build carries only PTX for needs (RTX 20 and GTX cards here:
	// CUDA 13.5's R620 branch); the agent cannot tell those cards apart safely from every name, so it is a hint, and the
	// floor that refuses stays MinDriver.
	MinDriver    string `json:"min_driver"`
	MinDriverPTX string `json:"min_driver_ptx"`
	// Linux is the same tag's Linux build, for the container image (ruling B86): upstream's own tar.gz archives with their
	// SHA-256, checked by scripts/build-image.ps1 and again inside the image build. The Windows agent does not read it.
	Linux *Platform `json:"linux,omitempty"`

	allow []*regexp.Regexp
	archs []string
	pres  []string
}

var (
	reTag = regexp.MustCompile(`^b\d{3,6}$`)
	reSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Parse reads and checks a lock file, its architecture list and its pre-tokenizer list. Both lists
// must have been generated for the lock's tag.
func Parse(lock []byte, archs, pres string) (*Lock, error) {
	var l Lock
	if err := json.Unmarshal(lock, &l); err != nil {
		return nil, fmt.Errorf("engine.lock: %w", err)
	}
	if !reTag.MatchString(l.Tag) {
		return nil, fmt.Errorf("engine.lock: bad tag %q", l.Tag)
	}
	if !strings.HasPrefix(l.Upstream, "https://github.com/ggml-org/llama.cpp/releases/download/"+l.Tag+"/") {
		return nil, fmt.Errorf("engine.lock: upstream is not the official release of %s", l.Tag)
	}
	if len(l.Archives) == 0 {
		return nil, fmt.Errorf("engine.lock: no archives")
	}
	for _, a := range l.Archives {
		if !strings.HasSuffix(a.Name, ".zip") || strings.ContainsAny(a.Name, `/\`) || !reSHA.MatchString(a.SHA256) {
			return nil, fmt.Errorf("engine.lock: bad archive entry %q", a.Name)
		}
	}
	if err := l.Linux.check(l.Tag); err != nil {
		return nil, err
	}
	for _, d := range []string{l.MinDriver, l.MinDriverPTX} {
		if d != "" && driverParts(d) == nil {
			return nil, fmt.Errorf("engine.lock: bad driver version %q", d)
		}
	}
	if l.MinDriver == "" && l.MinDriverPTX != "" {
		return nil, fmt.Errorf("engine.lock: min_driver_ptx without min_driver")
	}
	for _, p := range l.StderrAllow {
		re, err := regexp.Compile(p)
		if err != nil {
			return nil, fmt.Errorf("engine.lock: stderr_allow: %w", err)
		}
		l.allow = append(l.allow, re)
	}
	var err error
	if l.archs, err = list("supported_archs.txt", archs, l.Tag); err != nil {
		return nil, err
	}
	if l.pres, err = list("supported_pre.txt", pres, l.Tag); err != nil {
		return nil, err
	}
	return &l, nil
}

// check: the Linux part names linux-amd64 and only upstream's tar.gz archives of the same tag, each with its SHA-256.
func (p *Platform) check(tag string) error {
	if p == nil {
		return nil
	}
	if p.Platform != "linux-amd64" {
		return fmt.Errorf("engine.lock: linux platform %q", p.Platform)
	}
	if len(p.Archives) == 0 || len(p.Archives) > 4 {
		return fmt.Errorf("engine.lock: linux archives missing or too many")
	}
	for _, a := range p.Archives {
		if !strings.HasSuffix(a.Name, ".tar.gz") || !strings.Contains(a.Name, "-"+tag+"-") || strings.ContainsAny(a.Name, `/\`) ||
			strings.HasPrefix(a.Name, ".") || !reSHA.MatchString(a.SHA256) {
			return fmt.Errorf("engine.lock: bad linux archive entry %q", a.Name)
		}
	}
	return nil
}

// list reads a generated list: one name a line, "#" comments, and the tag it was made for in the text.
func list(name, text, tag string) ([]string, error) {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s is empty: run tools/genarchs", name)
	}
	if !strings.Contains(text, tag) {
		return nil, fmt.Errorf("%s was not generated for %s: run tools/genarchs", name, tag)
	}
	return out, nil
}

// Allowed reports whether a line of engine output may be written to the agent log. Everything else
// is counted, never written (ruling B16).
func (l *Lock) Allowed(line string) bool {
	for _, re := range l.allow {
		if re.MatchString(line) {
			return true
		}
	}
	return false
}

// Archs is the architecture list of the pinned build.
func (l *Lock) Archs() []string { return append([]string(nil), l.archs...) }

// Supports reports whether the pinned build knows an architecture.
func (l *Lock) Supports(arch string) bool {
	for _, a := range l.archs {
		if a == arch {
			return true
		}
	}
	return false
}

// PreTokenizers is the pre-tokenizer list of the pinned build (tokenizer.ggml.pre names).
func (l *Lock) PreTokenizers() []string { return append([]string(nil), l.pres...) }

// KnowsPre reports whether the pinned build accepts a pre-tokenizer name. No name, and "default",
// are what a file without the key amounts to, and the engine loads those as it always did.
func (l *Lock) KnowsPre(pre string) bool {
	if pre == "" || pre == "default" {
		return true
	}
	for _, p := range l.pres {
		if p == pre {
			return true
		}
	}
	return false
}

// bpeTokenizers are the tokenizer.ggml.model values for which llama.cpp b13056 looks up
// tokenizer.ggml.pre (llama_vocab::impl::load, the same three as at b12125). The engine ignores the key
// for every other tokenizer ("gemma4" sets its own name), so a stray name in such a file must not stop
// a model that loads.
// Read that function again when the engine moves.
var bpeTokenizers = map[string]bool{"gpt2": true, "hybriddna": true, "whitespace": true}

// PreTokenizer is the pre-tokenizer name the engine will look up for a file with these two keys:
// tokenizer.ggml.pre when the tokenizer reads it, else "".
func PreTokenizer(tokenizerModel, pre string) string {
	if !bpeTokenizers[tokenizerModel] {
		return ""
	}
	return pre
}

// driverParts reads an NVIDIA driver version ("581.42", "620") as its numbers; nil for anything else.
func driverParts(v string) []int {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 32 {
		return nil
	}
	var out []int
	for _, f := range strings.Split(v, ".") {
		if f == "" || len(f) > 6 {
			return nil
		}
		n := 0
		for _, c := range f {
			if c < '0' || c > '9' {
				return nil
			}
			n = n*10 + int(c-'0')
		}
		out = append(out, n)
	}
	if len(out) > 5 {
		return nil
	}
	return out
}

// CompareDriver compares two driver versions number by number, so 581.42 is older than 620.10 and 620.9 older than
// 620.10: negative when a is older, positive when newer, 0 when the same. ok is false when either is not a version.
func CompareDriver(a, b string) (c int, ok bool) {
	x, y := driverParts(a), driverParts(b)
	if x == nil || y == nil {
		return 0, false
	}
	for i := 0; i < max(len(x), len(y)); i++ {
		var p, q int
		if i < len(x) {
			p = x[i]
		}
		if i < len(y) {
			q = y[i]
		}
		if p != q {
			return p - q, true
		}
	}
	return 0, true
}

// PTXCard reports whether an nvidia-smi card name is one the pinned build carries only PTX for, as far as the name tells
// safely: a GeForce RTX 20 or a GTX card.
func PTXCard(name string) bool {
	n := strings.TrimSpace(name)
	for _, p := range []string{"NVIDIA ", "GeForce "} {
		n = strings.TrimPrefix(n, p)
	}
	return strings.HasPrefix(n, "RTX 20") || strings.HasPrefix(n, "GTX ")
}

// Driver is what the pin says of a PC's NVIDIA driver.
type Driver struct {
	Version string // as nvidia-smi gave it; "" when not known
	Card    string // the first card's name
	Floor   string // MinDriver
	// Need is the version to tell the host to install: MinDriverPTX for a PTX card, else MinDriver.
	Need string
	// TooOld: the driver is below MinDriver. Unknown versions are never too old: nothing is said on a guess.
	TooOld bool
	// Hint: a PTX card whose driver meets MinDriver but not MinDriverPTX; loads may fail until it is updated.
	Hint bool
}

// CheckDriver says what the pin needs of a driver version on a card.
func (l *Lock) CheckDriver(version, card string) Driver {
	d := Driver{Version: strings.TrimSpace(version), Card: strings.TrimSpace(card), Floor: l.MinDriver, Need: l.MinDriver}
	ptx := l.MinDriverPTX != "" && PTXCard(card)
	if ptx {
		d.Need = l.MinDriverPTX
	}
	if c, ok := CompareDriver(d.Version, l.MinDriver); ok && c < 0 {
		d.TooOld = true
	} else if c, ok := CompareDriver(d.Version, l.MinDriverPTX); ok && c < 0 && ptx {
		d.Hint = true
	}
	return d
}

var pinned = func() *Lock {
	l, err := Parse(cragent.EngineLock, cragent.SupportedArchs, cragent.SupportedPre)
	if err != nil {
		panic(err) // a build with a broken pin must not start
	}
	return l
}()

// Pinned is the lock compiled into this build.
func Pinned() *Lock { return pinned }
