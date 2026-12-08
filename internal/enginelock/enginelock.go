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

// Lock is engine.lock.
type Lock struct {
	Tag         string    `json:"llama_tag"`
	Commit      string    `json:"commit"`
	Backend     string    `json:"backend"`
	Upstream    string    `json:"upstream"`
	Archives    []Archive `json:"archives"`
	StderrAllow []string  `json:"stderr_allow"`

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

var pinned = func() *Lock {
	l, err := Parse(cragent.EngineLock, cragent.SupportedArchs, cragent.SupportedPre)
	if err != nil {
		panic(err) // a build with a broken pin must not start
	}
	return l
}()

// Pinned is the lock compiled into this build.
func Pinned() *Lock { return pinned }
