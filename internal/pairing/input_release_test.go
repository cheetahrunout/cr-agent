//go:build !debug

package pairing

import (
	"errors"
	"testing"
)

const prod = "wss://cr-ai.apps.grovestreet.zip/agent"

func TestParseInputRelease(t *testing.T) {
	for _, in := range []string{"K7M2-9QWD-X3", " k7m2 9qwd x3 ", "https://cr-ai.apps.grovestreet.zip/agent#K7M2-9QWD-X3"} {
		hub, code, err := ParseInput(in, prod)
		if err != nil || hub != prod || code != "K7M29QWDX3" {
			t.Errorf("%q → %q %q %v", in, hub, code, err)
		}
	}
	for in, want := range map[string]Problem{
		"https://evil.example/agent#K7M2-9QWD-X3":                       ProblemHost,
		"http://localhost:9000/agent#K7M2-9QWD-X3":                      ProblemHost,
		"https://cr-ai.apps.grovestreet.zip/other#K7M2-9QWD-X3":         ProblemHost,
		"https://cr-ai.apps.grovestreet.zip.evil.io/agent#K7M2-9QWD-X3": ProblemHost,
		"https://cr-ai.apps.grovestreet.zip/agent":                      ProblemInput,
		"https://cr-ai.apps.grovestreet.zip/agent#nope":                 ProblemInput,
		"hello": ProblemInput,
		"":      ProblemInput,
	} {
		_, _, err := ParseInput(in, prod)
		var pe *Error
		if !errors.As(err, &pe) || pe.Problem != want {
			t.Errorf("%q: got %v, want problem %d", in, err, want)
		}
	}
	// A bare code never pairs with a hub this build refuses.
	if _, _, err := ParseInput("K7M2-9QWD-X3", "ws://localhost:9000/agent"); err == nil {
		t.Error("bare code accepted for a local hub in a release build")
	}
}

// The hub's compose files fill CR_PAIR_CODE with the whole pairing string (issue #6's file had one), which pairFromVariable
// passes to ParseInput as it is: the hub and the code both come out of it.
func TestParseInputPairingStringFromCompose(t *testing.T) {
	hub, code, err := ParseInput("https://cr-ai.apps.grovestreet.zip/agent#VB17-Z39E-6K", prod)
	if err != nil || hub != prod || code != "VB17Z39E6K" {
		t.Fatalf("%q %q %v", hub, code, err)
	}
	if _, code, err := ParseInput("  https://cr-ai.apps.grovestreet.zip/agent#vb17z39e6k\n", prod); err != nil || code != "VB17Z39E6K" {
		t.Fatalf("with white space and lower case: %q %v", code, err)
	}
}
