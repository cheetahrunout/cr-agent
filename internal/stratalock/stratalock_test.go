package stratalock

import (
	"strings"
	"testing"
)

// The compiled-in lock is Strata 0.2.29 as the spike pinned it (docs/strata-spike.md, "The version and cache types to pin").
func TestPinned(t *testing.T) {
	l := Pinned()
	if l.Strata != "0.2.29" || l.Control != "0.1.77" || l.Engine != "0.1.77" || l.MinDriver != "580.65" || l.Asset != "strata-0.2.29-windows-amd64.zip" {
		t.Fatalf("lock %+v", l)
	}
	sums := map[string]string{
		"strata-control-0.1.77-windows-x86_64.zip":                "3326137c8e8a575a9fba5e82ba214d36337b2c662e208d807297f619120aab12",
		"strata-q4-lite-0.1.77-windows-x86_64-cuda-cuda13.tar.gz": "01fadbf3d2e33d00c9a1be936c80a99563525a59e82b1d6fd6141341fc52b808",
	}
	for _, a := range l.Archives {
		if sums[a.Name] != a.SHA256 {
			t.Errorf("%s: %s", a.Name, a.SHA256)
		}
	}
	if len(l.Files) != 3550 {
		t.Errorf("%d files", len(l.Files))
	}
	if f, ok := l.File(l.Run.Engine); !ok || f.SHA256 != "7016d4bb7d0a38fd2f7f5debaf2d1a35c41adf48a1e8034bbea2d0531115d63c" {
		t.Errorf("the engine program: %+v", f)
	}
	if len(l.Packs) != 1 || l.Packs[0].Label != "Compact" || !l.Packs[0].KnowsKV("int8") || l.Packs[0].KnowsKV("fp16") || l.Packs[0].CtxMax != 262144 {
		t.Errorf("packs %+v", l.Packs)
	}
	for _, f := range l.Packs[0].Files {
		if strings.Contains(f.Path, "Ultra") || strings.Contains(f.Path, "Balanced") {
			t.Errorf("a pack B89 does not offer: %s", f.Path)
		}
	}
}

func TestPackOf(t *testing.T) {
	l := Pinned()
	p := l.Packs[0]
	var all []string
	for _, f := range p.Files {
		all = append(all, f.Path)
	}
	if got, why := l.PackOf(p.Repo, p.Commit, all); got == nil {
		t.Fatal(why)
	}
	if got, _ := l.PackOf(p.Repo, strings.Repeat("0", 40), all); got != nil {
		t.Error("another commit")
	}
	if got, _ := l.PackOf(p.Repo, p.Commit, append(all, "Qwen4-35B-A3B-Ultra.strata")); got != nil {
		t.Error("a file not in the lock")
	}
	if got, _ := l.PackOf(p.Repo, p.Commit, all[1:]); got != nil {
		t.Error("a part of a pack")
	}
}

func TestPaths(t *testing.T) {
	for _, p := range []string{"control/serve/server.py", "components/shapes/q4_lite/engine/0.1.77-windows-x86_64-cuda-cuda13/strata.exe"} {
		if !SafePath(p) {
			t.Errorf("refused %s", p)
		}
	}
	for _, p := range []string{"engine/x", "control/../x", "control/CON", "control/a/", "/control/x", `control\x`, "other/x"} {
		if SafePath(p) {
			t.Errorf("took %s", p)
		}
	}
}
