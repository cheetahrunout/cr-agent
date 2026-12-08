package tray

import "testing"

// The Strata engine… item is there only where the agent has Strata, and says its state.
func TestStrataItem(t *testing.T) {
	find := func(items []Item) *Item {
		for i := range items {
			if items[i].Action == ActStrata {
				return &items[i]
			}
		}
		return nil
	}
	if find(Menu(State{Status: "x"})) != nil {
		t.Fatal("a Strata item without Strata")
	}
	it := find(Menu(State{Status: "x", Strata: "off"}))
	if it == nil || it.Label != "Strata engine…   off" || it.Disabled {
		t.Fatalf("item %+v", it)
	}
	if find(Menu(State{Status: "x", Strata: "on", OwnServer: "127.0.0.1:8080"})) != nil {
		t.Fatal("a Strata item in connector mode")
	}
}
