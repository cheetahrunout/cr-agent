package release

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

// PackStrata writes the Strata asset of a release: the two archives strata.lock pins, each checked against the lock, stored
// unchanged in one zip under their own names, in the lock's order, with one fixed time, so the same archives give the same
// asset byte for byte. out must be named as the lock's asset. It returns the asset's name.
func PackStrata(out, dl string) (string, error) {
	lock := stratalock.Pinned()
	if filepath.Base(out) != lock.Asset {
		return "", fmt.Errorf("the asset must be named %s", lock.Asset)
	}
	for _, a := range lock.Archives {
		sum, size, err := HashFile(filepath.Join(dl, a.Name))
		if err != nil {
			return "", err
		}
		if sum != a.SHA256 || size != a.Size {
			return "", fmt.Errorf("%s: size %d, SHA-256 %s; strata.lock says %d and %s", a.Name, size, sum, a.Size, a.SHA256)
		}
	}
	f, err := os.Create(out)
	if err != nil {
		return "", err
	}
	zw := zip.NewWriter(f)
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	fail := func(err error) (string, error) {
		f.Close()
		os.Remove(out)
		return "", err
	}
	for _, a := range lock.Archives {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: a.Name, Method: zip.Store, Modified: stamp})
		if err != nil {
			return fail(err)
		}
		src, err := os.Open(filepath.Join(dl, a.Name))
		if err != nil {
			return fail(err)
		}
		h := sha256.New()
		_, err = io.Copy(io.MultiWriter(w, h), src)
		src.Close()
		if err != nil {
			return fail(err)
		}
		if hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
			return fail(fmt.Errorf("%s changed while it was packed", a.Name))
		}
	}
	if err := zw.Close(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(out)
		return "", err
	}
	return lock.Asset, nil
}
