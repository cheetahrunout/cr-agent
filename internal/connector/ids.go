package connector

import (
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
func (t *ids) assign(current []string) {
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
		base := baseID(n)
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

func (t *ids) name(id string) (string, bool) {
	n, ok := t.byID[id]
	return n, ok
}
