package tray

import (
	"strings"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/status"
)

func labels(items []Item) string {
	var b strings.Builder
	for _, it := range items {
		switch {
		case it.Separator:
			b.WriteString("---\n")
		case it.Disabled:
			b.WriteString("(" + it.Label + ")\n")
		default:
			b.WriteString(it.Label + "\n")
		}
	}
	return b.String()
}

func TestMenu(t *testing.T) {
	unpaired := labels(Menu(State{Status: "Not paired", ModelsDir: `D:\Models`, Version: "0.1.0", HFToken: "absent"}))
	want := "(CR Agent)\n(Not paired)\n---\n(Pause hosting (frees your GPU))\n---\nPair with the hub…\nHugging Face token…   not set\n" +
		"Model folder…   D:\\Models\nAdd model files…\n---\nOpen hub\nOpen log\nOpen log folder\nWhat's new\nAbout · 0.1.0\nQuit (machine goes offline)\n"
	if unpaired != want {
		t.Fatalf("unpaired menu:\n%s\nwant:\n%s", unpaired, want)
	}
	s := State{UpdateAvailable: "0.2.1", SandboxBlocked: true, Status: "Connected · sharing · in use", Paired: true, ModelsDir: `D:\Models`, Version: "0.1.0", HFToken: "present",
		Pending: []Pending{{ID: "wizard-x", Label: "wizard-org/Wizard-X-GGUF (8.0 GB)"}}}
	items := Menu(s)
	got := labels(items)
	for _, part := range []string{"(CR Agent)", "(Connected · sharing · in use)", "Install update 0.2.1…", "use low integrity…", "\nPause hosting (frees your GPU)\n",
		"Waiting for you: wizard-org/Wizard-X-GGUF (8.0 GB)…", "Pair again…", "Hugging Face token…   set"} {
		if !strings.Contains(got, part) {
			t.Errorf("missing %q in\n%s", part, got)
		}
	}
	s.Paused, s.HFToken = true, "invalid"
	got = labels(Menu(s))
	if !strings.Contains(got, "\nResume hosting\n") || strings.Contains(got, "Pause hosting") || !strings.Contains(got, "not accepted") {
		t.Errorf("paused menu:\n%s", got)
	}
	// Every enabled row has an action; the pending row carries its id.
	for _, it := range items {
		if !it.Separator && !it.Disabled && it.Action == ActNone {
			t.Errorf("row %q does nothing", it.Label)
		}
		if it.Action == ActPending && it.Arg != "wizard-x" {
			t.Errorf("pending row arg %q", it.Arg)
		}
	}
}

func TestUpdateAndSandboxItems(t *testing.T) {
	find := func(s State, a Action) *Item {
		for _, it := range Menu(s) {
			if it.Action == a {
				return &it
			}
		}
		return nil
	}
	if find(State{}, ActInstallUpdate) != nil || find(State{}, ActSandbox) != nil {
		t.Fatal("offered with nothing to offer")
	}
	if it := find(State{UpdateAvailable: "0.2.1"}, ActInstallUpdate); it == nil || it.Arg != "0.2.1" || it.Disabled {
		t.Fatalf("update item %+v", it)
	}
	if it := find(State{LowIntegrity: true}, ActSandbox); it == nil || !strings.Contains(it.Label, "again") || !strings.Contains(it.Label, "read your files") {
		t.Fatalf("sandbox item %+v", it)
	}
	if it := find(State{SandboxBlocked: true}, ActSandbox); it == nil || !strings.Contains(it.Label, "low integrity") {
		t.Fatalf("offer %+v", it)
	}
	for _, s := range []State{{LowIntegrity: true}, {SandboxBlocked: true}} {
		for _, it := range Menu(s) {
			if strings.Contains(strings.ToLower(it.Label), "without") || strings.Contains(strings.ToLower(it.Label), "normal") {
				t.Fatalf("offers something weaker: %q", it.Label)
			}
		}
	}
}

func TestTooltipFits(t *testing.T) {
	tip := Tooltip(State{Status: strings.Repeat("long status ", 20)})
	if n := len([]rune(tip)); n > 127 {
		t.Fatalf("tooltip of %d characters", n)
	}
	if !strings.HasPrefix(tip, "CR Agent\n") {
		t.Fatalf("tooltip %q", tip)
	}
}

// Each state has its own shape, so the icon reads without colour.
func TestIconsDiffer(t *testing.T) {
	kinds := []status.Icon{status.IconGrey, status.IconGreyBang, status.IconRing, status.IconGreen, status.IconAmber}
	seen := map[string]status.Icon{}
	for _, k := range kinds {
		px := iconPixels(k)
		if len(px) != iconSize*iconSize*4 {
			t.Fatalf("icon %d: %d bytes", k, len(px))
		}
		// The alpha channel alone is the shape.
		shape := make([]byte, 0, iconSize*iconSize)
		opaque := 0
		for i := 3; i < len(px); i += 4 {
			shape = append(shape, px[i])
			if px[i] > 128 {
				opaque++
			}
			if px[i-1] > px[i] || px[i-2] > px[i] || px[i-3] > px[i] {
				t.Fatalf("icon %d: colour above alpha (not premultiplied)", k)
			}
		}
		if opaque < 60 || px[3] != 0 {
			t.Fatalf("icon %d: %d opaque pixels, corner alpha %d", k, opaque, px[3])
		}
		if k != status.IconGreyBang { // the exclamation mark differs by colour inside a filled dot, as the green dot does by hue
			if other, dup := seen[string(shape)]; dup {
				t.Fatalf("icons %d and %d have the same shape", k, other)
			}
			seen[string(shape)] = k
		}
	}
}

// A driver too old for the engine is said, with the version to install, and low integrity is not offered for it; the
// softer hint leaves the offer where it was.
func TestDriverItems(t *testing.T) {
	base := State{Status: "Connected · NVIDIA driver too old to load a model", Paired: true, ModelsDir: `D:\Models`, Version: "0.2.9", SandboxBlocked: true}
	s := base
	s.DriverNeed = "580"
	got := labels(Menu(s))
	if !strings.Contains(got, "\nUpdate your NVIDIA driver to 580 or newer: this version of CR Agent needs it.\n") || strings.Contains(got, "low integrity") {
		t.Fatalf("too old:\n%s", got)
	}
	for _, it := range Menu(s) {
		if strings.HasPrefix(it.Label, "Update your NVIDIA driver") && (it.Action != ActDriver || it.Disabled) {
			t.Fatalf("row %+v", it)
		}
	}
	s = base
	s.DriverHint = "620"
	got = labels(Menu(s))
	if !strings.Contains(got, "\nIf loads fail, update your NVIDIA driver to 620 or newer.\n") || !strings.Contains(got, "use low integrity…") {
		t.Fatalf("hint:\n%s", got)
	}
	// The way back from low integrity stays offered.
	s = base
	s.DriverNeed, s.LowIntegrity = "580", true
	if got := labels(Menu(s)); !strings.Contains(got, "Use its sandbox again…") {
		t.Fatalf("low integrity:\n%s", got)
	}
}
