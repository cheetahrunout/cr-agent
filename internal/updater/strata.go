package updater

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/cheetahrunout/cr-agent/internal/layout"
	"github.com/cheetahrunout/cr-agent/internal/release"
	"github.com/cheetahrunout/cr-agent/internal/stratainstall"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

// ErrNoStrataAsset means the running release carries no Strata: nothing can be installed until one that does is installed.
var ErrNoStrataAsset = errors.New("this release of the agent does not carry Strata")

// InstallStrata puts Strata on this PC (rulings B85 and B89), only because the host turned it on in the tray: the asset
// strata.lock names, from the running version's own signed release, checked against the manifest by size and SHA-256 as
// any archive is, then unpacked by stratainstall, which checks every file against the lock. It returns the install folder.
// The hub has no part in it: no frame leads here.
func (u *Updater) InstallStrata(ctx context.Context, progress Progress) (string, error) {
	if progress == nil {
		progress = func(string, float64) {}
	}
	lock := stratalock.Pinned()
	dir := layout.StrataDir(u.cfg.Root, lock.Strata)
	if stratainstall.Installed(dir) {
		return dir, nil
	}
	u.mu.Lock()
	m := u.manifest
	u.mu.Unlock()
	if m == nil {
		return "", errors.New("the running version's signed manifest is not checked yet; try again in a while")
	}
	a, ok := m.OptionalFile(lock.Asset)
	if !ok {
		return "", ErrNoStrataAsset
	}
	os.RemoveAll(dir) // a folder without the marker is what a crash left: never an install
	progress("downloading", 0)
	part, err := u.download(ctx, m.Version, release.Archive{Name: a.Name, Size: a.Size, SHA256: a.SHA256}, func(n int64) {
		progress("downloading", float64(int64(float64(n)/float64(a.Size)*1000))/10)
	})
	if err != nil {
		return "", err
	}
	defer os.Remove(part)
	progress("installing", 100)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return "", err
	}
	if err := stratainstall.Install(part, u.cfg.Root, dir); err != nil {
		return "", err
	}
	u.log.Info("Strata installed from the signed release", "strata", lock.Strata, "version", m.Version)
	return dir, nil
}

// RemoveStrata takes Strata off this PC when the host turns it off: its folder, and nothing else.
func (u *Updater) RemoveStrata() error {
	return os.RemoveAll(filepath.Join(u.cfg.Root, "strata"))
}
