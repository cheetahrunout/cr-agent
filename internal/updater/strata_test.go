package updater

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/layout"
	"github.com/cheetahrunout/cr-agent/internal/release"
	"github.com/cheetahrunout/cr-agent/internal/release/reltest"
	"github.com/cheetahrunout/cr-agent/internal/stratainstall"
	"github.com/cheetahrunout/cr-agent/internal/stratainstall/stratatest"
)

// Strata comes only from the running version's own signed release, as an optional asset: fetched when the host asks, never
// by an update, checked against the manifest and then against strata.lock.
func TestStrataFromTheSignedRelease(t *testing.T) {
	name, asset := stratatest.Release(t, nil)
	w := newWorld(t)
	dir := filepath.Join(w.srv.Dir, "v0.2.0")
	os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, name), asset, 0o644); err != nil {
		t.Fatal(err)
	}
	m := w.publish(spec("0.2.0", 2))
	if len(m.Optional) != 1 || m.Optional[0].Name != name || len(m.Archives) != 2 {
		t.Fatalf("manifest: archives %v optional %v", m.Archives, m.Optional)
	}
	for _, f := range m.Files {
		if strings.Contains(f.Path, "strata") {
			t.Fatalf("the asset's contents are listed as installed files: %s", f.Path)
		}
	}
	if err := release.CheckDist(dir, m); err != nil {
		t.Fatal(err)
	}
	// An update to it does not fetch Strata.
	u := w.updater("0.1.0")
	if err := u.Startup(); err != nil {
		t.Fatal(err)
	}
	if err := u.Update(context.Background(), "0.2.0", nil); err != nil {
		t.Fatal(err)
	}
	if n := w.srv.Count(name); n != 0 {
		t.Fatalf("the update fetched the Strata asset %d times", n)
	}
	// The running 0.2.0 installs it when asked.
	u2 := w.updater("0.2.0")
	if err := u2.Startup(); err != nil {
		t.Fatal(err)
	}
	got, err := u2.InstallStrata(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !stratainstall.Installed(got) || stratainstall.Verify(got) != nil || got != layout.StrataDir(w.root, "0.2.29") {
		t.Fatalf("install at %s", got)
	}
	if b, _ := os.ReadFile(filepath.Join(got, "control", "serve", "server.py")); string(b) != "srv" {
		t.Fatalf("server.py: %q", b)
	}
	if err := u2.RemoveStrata(); err != nil || stratainstall.Installed(got) {
		t.Fatalf("remove: %v", err)
	}
}

// A release without the asset says so; a manifest whose optional entry is not the asset's hash installs nothing.
func TestStrataRefusals(t *testing.T) {
	name, asset := stratatest.Release(t, nil)
	w := newWorld(t)
	u := w.updater("0.1.0")
	if err := u.Startup(); err != nil {
		t.Fatal(err)
	}
	if _, err := u.InstallStrata(context.Background(), nil); !errors.Is(err, ErrNoStrataAsset) {
		t.Fatalf("without the asset: %v", err)
	}
	// 0.2.0 carries an asset whose bytes are not what its signed manifest lists.
	dir := filepath.Join(w.srv.Dir, "v0.2.0")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, name), asset, 0o644)
	m := w.publish(spec("0.2.0", 2))
	bad := append([]byte{}, asset...)
	bad[len(bad)/2] ^= 1
	os.WriteFile(filepath.Join(dir, name), bad, 0o644)
	if err := u.Update(context.Background(), "0.2.0", nil); err != nil {
		t.Fatal(err)
	}
	u2 := w.updater("0.2.0")
	if err := u2.Startup(); err != nil {
		t.Fatal(err)
	}
	if _, err := u2.InstallStrata(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("a changed asset: %v", err)
	}
	if stratainstall.Installed(layout.StrataDir(w.root, "0.2.29")) {
		t.Fatal("installed")
	}
	_ = m
}

// An agent before 0.2.9 reads the same manifest: the optional field is unknown to it and its archives are only the zips it
// always unpacked.
func TestOlderAgentsIgnoreTheStrataAsset(t *testing.T) {
	var old struct {
		Archives []release.Archive `json:"archives"`
	}
	m := &release.Manifest{Archives: []release.Archive{{Name: reltest.AgentZip("0.2.0")}}, Optional: []release.Archive{{Name: "strata-0.2.29-windows-amd64.zip"}}}
	if err := json.Unmarshal(release.Marshal(m), &old); err != nil || len(old.Archives) != 1 {
		t.Fatalf("%v %v", err, old)
	}
	for _, a := range m.Zips() {
		if release.OptionalAsset(a.Name) {
			t.Fatal("an update would fetch the Strata asset")
		}
	}
}
