package main

import (
	"strings"
	"testing"
)

// CRAGENT_STRATA is a debug build's way to a local Strata folder; a build that can be released refuses to start with it, and
// takes Strata only from its own signed release.
func TestStrataVariableIsDebugOnly(t *testing.T) {
	set := func(string) string { return `C:\somewhere` }
	unset := func(string) string { return "" }
	if releaseRefusesStrataVariable(unset) {
		t.Fatal("refused without the variable")
	}
	if got := releaseRefusesStrataVariable(set); got == debugBuild {
		t.Fatalf("debug build %v, refused %v", debugBuild, got)
	}
	if set := debugOnlyFlags(options{approve: "ask", strata: `C:\x`}); len(set) != 1 || set[0] != "--strata-dir" {
		t.Fatalf("--strata-dir is not a debug-only flag: %v", set)
	}
}

// The tray's dialog says what Strata is, its size and its trade, and where it comes from.
func TestStrataDialog(t *testing.T) {
	for _, on := range []bool{false, true} {
		text := strataText(on)
		for _, want := range []string{"1.3 GB", "faster and smaller, less exact with code, spelling and long sums", "own signed release", "The hub cannot turn it on"} {
			if !strings.Contains(text, want) {
				t.Errorf("on=%v: the dialog does not say %q", on, want)
			}
		}
	}
}
