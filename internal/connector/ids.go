package connector

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// maxID is the longest model id the protocol takes.
const maxID = 80

// maxTable bounds the table: names the server stopped listing are forgotten only past it.
const maxTable = 1024

// ids maps the server's own model names to ids the hub accepts, and back. An id, once given, stays with its name for as long
// as the agent runs, so the hub's claims and routes do not move when the server's list changes order or a model comes and goes.
type ids struct {
	byName map[string]string
	byID   map[string]string
}

func newIDs() *ids { return &ids{byName: map[string]string{}, byID: map[string]string{}} }

// baseID is a name made into an id: lowercased, every character outside [a-z0-9._-] made '-', a leading '.', '_' or '-'
// dropped (an id starts with a letter or digit), cut to 80.
func baseID(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.TrimLeft(b.String(), "._-")
	if s == "" {
		s = "model"
	}
	if len(s) > maxID {
		s = s[:maxID]
	}
	return s
}

// assign gives every name an id, the new ones in sorted order so that a clash is settled the same way on every start.
// current are the names the server lists now: past maxTable, only names it no longer lists are forgotten.
func (t *ids) assign(current []string) { t.assignAs(current, nil) }

// assignAs is assign where a name's id is made from label(name) instead of the name itself: a single-model server names its
// model by the path given to -m, and the hub is told only the file's name. The table still maps the id back to the server's
// own name, which is what the server is sent.
func (t *ids) assignAs(current []string, label func(string) string) {
	var fresh []string
	for _, n := range current {
		if _, ok := t.byName[n]; !ok {
			fresh = append(fresh, n)
		}
	}
	if len(fresh) == 0 {
		return
	}
	if len(t.byName)+len(fresh) > maxTable {
		keep := map[string]bool{}
		for _, n := range current {
			keep[n] = true
		}
		for n, id := range t.byName {
			if !keep[n] {
				delete(t.byName, n)
				delete(t.byID, id)
			}
		}
	}
	sort.Strings(fresh)
	for _, n := range fresh {
		l := n
		if label != nil {
			l = label(n)
		}
		base := baseID(l)
		id := base
		for k := 2; t.byID[id] != ""; k++ {
			suffix := "-" + strconv.Itoa(k)
			b := base
			if len(b)+len(suffix) > maxID {
				b = b[:maxID-len(suffix)]
			}
			id = b + suffix
		}
		t.byName[n], t.byID[id] = id, n
	}
}

func (t *ids) id(name string) string { return t.byName[name] }

// reSplit is the part llama.cpp's gguf-split adds to each file of a split model: -00001-of-00003.
var reSplit = regexp.MustCompile(`(?i)-\d{5}-of-\d{5}$`)

// fileLabel is the name a model file is known by: the part after the last / or \, without .gguf and, for a split model,
// without -00001-of-0000N. The folders before it (a user name, a folder layout) never reach the hub.
func fileLabel(path string) string {
	b := path[strings.LastIndexAny(path, `/\`)+1:]
	if len(b) > 5 && strings.EqualFold(b[len(b)-5:], ".gguf") {
		b = b[:len(b)-5]
	}
	b = reSplit.ReplaceAllString(b, "")
	if b == "" {
		return "model"
	}
	return b
}

// singleLabel is the label of a single-model server's name. llama-server names its model by the path given to -m unless the
// host set --alias, and then by the alias (in /v1/models and in /props model_alias alike); /props model_path is the path
// either way. So a name that is the model path, or one that ends in .gguf, is a path and gives its file's name; anything
// else is the host's alias, and wins as it is.
func singleLabel(name, modelPath string) string {
	if (modelPath != "" && name == modelPath) || (len(name) > 5 && strings.EqualFold(name[len(name)-5:], ".gguf")) {
		return fileLabel(name)
	}
	return name
}

func (t *ids) name(id string) (string, bool) {
	n, ok := t.byID[id]
	return n, ok
}
