package tray

import (
	"strings"
	"testing"
)

func TestOwnServerItems(t *testing.T) {
	has := func(s State, label string) *Item {
		for _, it := range Menu(s) {
			if strings.HasPrefix(it.Label, label) {
				return &it
			}
		}
		return nil
	}
	managed := State{Paired: true, ModelsDir: `D:\Models`, OwnServerChoice: true}
	if it := has(managed, "Use my own llama-server…"); it == nil || it.Action != ActOwnServer || it.Disabled {
		t.Fatalf("managed: %+v", it)
	}
	own := State{Paired: true, OwnServer: "127.0.0.1:8080", OwnServerChoice: true}
	got := labels(Menu(own))
	for _, part := range []string{"\nPause hosting\n", "Own llama-server…   127.0.0.1:8080\n", "Let CR Agent manage models again…\n"} {
		if !strings.Contains(got, part) {
			t.Errorf("missing %q in\n%s", part, got)
		}
	}
	for _, gone := range []string{"Hugging Face", "Model folder", "Add model files", "frees your GPU", "Use my own"} {
		if strings.Contains(got, gone) {
			t.Errorf("%q shown beside the host's own server:\n%s", gone, got)
		}
	}
	// Set by CR_SERVER: shown, not changeable here.
	own.OwnServerChoice = false
	if it := has(own, "Own llama-server…"); it == nil || !it.Disabled || has(own, "Let CR Agent") != nil {
		t.Fatalf("env-chosen: %+v", it)
	}
	if has(State{ModelsDir: "x"}, "Use my own") != nil {
		t.Fatal("offered where the choice is not the tray's")
	}
	if it := has(managed, "Use my own"); it == nil {
		t.Fatal("no offer")
	}
}
