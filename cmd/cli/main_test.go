package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A run loops under the launcher's rules; a command, a line the table refuses, and a run while an agent runs start once.
func TestLoops(t *testing.T) {
	for _, c := range []struct {
		args    []string
		running bool
		want    bool
	}{
		{nil, false, true},
		{[]string{"--own-server", "127.0.0.1:8080"}, false, true},
		{[]string{"pair", "K7M2-9QWD-X3"}, false, true},
		{[]string{"--update"}, false, true},
		{nil, true, false},
		{[]string{"--update"}, true, false},
		{[]string{"--status"}, false, false},
		{[]string{"status"}, false, false},
		{[]string{"--help"}, false, false},
		{[]string{"--no-such-option"}, false, false},
	} {
		if got := loops(c.args, c.running); got != c.want {
			t.Errorf("%v running=%v: %v", c.args, c.running, got)
		}
	}
}

// A restart (after an update, or a mode changed since) starts without the first start's settings, keeping --log-level and
// the agent's own flags.
func TestAfterFirstStart(t *testing.T) {
	for _, c := range []struct{ in, want []string }{
		{[]string{"--home", `C:\cr`, "--console", "--update"}, []string{"--home", `C:\cr`, "--console"}},
		{[]string{"--home", `C:\cr`, "--console", "update", "--log-level", "debug"}, []string{"--home", `C:\cr`, "--console", "--log-level", "debug"}},
		{[]string{"--home", "update", "--console"}, []string{"--home", "update", "--console"}},
		{[]string{"--console", "--pair", "update"}, []string{"--console"}},
		{[]string{"--console", "pair", "K7M2-9QWD-X3", "-v"}, []string{"--console", "-v"}},
		{[]string{"--console", "--own-server", "127.0.0.1:8080", "--server-key-file=k.txt", "--log-level=debug"}, []string{"--console", "--log-level=debug"}},
		{[]string{"--console", "--managed", "--models-dir", `D:\models`}, []string{"--console"}},
		{[]string{"--console", "own-server", "127.0.0.1:8080"}, []string{"--console"}},
	} {
		if got := afterFirstStart(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%v: %v", c.in, got)
		}
	}
}

func TestRemoveOld(t *testing.T) {
	bin := t.TempDir()
	for _, n := range []string{"cragent.exe", "cragent.old", "cragent.old.2"} {
		os.WriteFile(filepath.Join(bin, n), []byte("x"), 0o600)
	}
	removeOld(bin)
	left, _ := os.ReadDir(bin)
	if len(left) != 1 || left[0].Name() != "cragent.exe" {
		t.Fatalf("left %v", left)
	}
}
