// Package stratainstall puts Strata on a PC and checks it before it runs (rulings B85 and B89). Strata's own release files
// are replaced after publication, so the agent never fetches them from Strata: the release build carries the two archives
// strata.lock pins, byte for byte, as one asset of the agent's own signed release (strata-<version>-windows-amd64.zip), the
// signed manifest lists that asset with its size and SHA-256, and the updater downloads it only from there. This package
// unpacks it: each archive must be the lock's by name, size and SHA-256, and every file in them must be one the lock lists,
// with its size and SHA-256, or nothing is installed.
package stratainstall

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/cheetahrunout/cr-agent/internal/confine"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

// Marker is written last into an install: without it the folder is not an install, whatever a crash left in it.
const Marker = "strata.installed"

// Installed reports whether dir holds a finished install of the pinned release (the marker names it). The files themselves
// are checked by Verify before they run.
func Installed(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, Marker))
	return err == nil && strings.TrimSpace(string(b)) == stratalock.Pinned().Strata
}

var (
	verifyMu sync.Mutex
	verified = map[string]error{}
)

// Verify checks every file strata.lock lists in an install folder, its size and SHA-256, once per process and folder. A
// folder that fails is never run; the host turns Strata off and on again to install it anew.
func Verify(dir string) error {
	verifyMu.Lock()
	defer verifyMu.Unlock()
	if err, done := verified[dir]; done {
		return err
	}
	err := verify(dir)
	verified[dir] = err
	return err
}

func verify(dir string) error {
	for _, f := range stratalock.Pinned().Files {
		p := filepath.Join(dir, filepath.FromSlash(f.Path))
		if err := confine.NoReparse(dir, filepath.Dir(p)); err != nil {
			return fmt.Errorf("%s: %w", f.Path, err)
		}
		sum, n, err := hashFile(p)
		if err != nil {
			return fmt.Errorf("%s is missing (antivirus software may have removed it)", f.Path)
		}
		if n != f.Size || sum != f.SHA256 {
			return fmt.Errorf("%s does not match strata.lock", f.Path)
		}
	}
	return nil
}

func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// Install unpacks the asset (the agent's own release file, already checked against the signed manifest by the caller) into
// dir, which must not exist yet: everything goes into a folder beside it first, and only a complete, checked install is
// renamed into place, with the marker written last. root is the folder no write may leave.
func Install(asset, root, dir string) error {
	lock := stratalock.Pinned()
	if !strings.HasPrefix(strings.ToLower(dir), strings.ToLower(root)+string(filepath.Separator)) {
		return errors.New("the Strata folder is not inside the agent's folder")
	}
	if _, err := os.Lstat(dir); err == nil {
		return errors.New("a Strata folder is already there")
	}
	zr, err := zip.OpenReader(asset)
	if err != nil {
		return errors.New("the Strata asset is not a zip archive")
	}
	defer zr.Close()
	if len(zr.File) != len(lock.Archives) {
		return fmt.Errorf("the Strata asset holds %d files, strata.lock names %d", len(zr.File), len(lock.Archives))
	}
	stage := dir + ".new-" + randHex(4)
	if err := confine.NoReparse(root, filepath.Dir(stage)); err != nil {
		return err
	}
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(stage)
		}
	}()
	want := map[string]stratalock.File{}
	for _, f := range lock.Files {
		want[f.Path] = f
	}
	for _, a := range lock.Archives {
		var e *zip.File
		for _, x := range zr.File {
			if x.Name == a.Name {
				e = x
			}
		}
		if e == nil || !e.Mode().IsRegular() || e.UncompressedSize64 != uint64(a.Size) {
			return fmt.Errorf("the Strata asset does not hold %s as strata.lock pins it", a.Name)
		}
		tmp := filepath.Join(stage, "archive-"+strings.Split(a.Into, "/")[0])
		if err := copyChecked(e, tmp, a); err != nil {
			return err
		}
		into := filepath.Join(stage, filepath.FromSlash(a.Into))
		switch {
		case strings.HasSuffix(a.Name, ".zip"):
			err = unzipChecked(tmp, stage, a.Into, want)
		case strings.HasSuffix(a.Name, ".tar.gz"):
			err = untarChecked(tmp, stage, a.Into, want)
		default:
			err = fmt.Errorf("%s: not a .zip or .tar.gz", a.Name)
		}
		os.Remove(tmp)
		if err != nil {
			os.RemoveAll(into)
			return err
		}
	}
	if len(want) != 0 { // what the lock lists but no archive held
		for p := range want {
			return fmt.Errorf("%s is in strata.lock but in no archive", p)
		}
	}
	if err := os.WriteFile(filepath.Join(stage, Marker), []byte(lock.Strata+"\n"), 0o644); err != nil {
		return err
	}
	if err := os.Rename(stage, dir); err != nil {
		return err
	}
	ok = true
	return nil
}

// copyChecked copies one archive out of the asset and checks it against the lock while it is copied.
func copyChecked(e *zip.File, dst string, a stratalock.Archive) error {
	rc, err := e.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, cerr := io.Copy(io.MultiWriter(out, h), io.LimitReader(rc, a.Size+1))
	if err := out.Close(); cerr == nil {
		cerr = err
	}
	if cerr != nil {
		return cerr
	}
	if n != a.Size || hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return fmt.Errorf("%s in the Strata asset does not match strata.lock", a.Name)
	}
	return nil
}

// put writes one file of an archive where the lock says, checking it against the lock as it goes; want loses each file
// written, so what is left at the end is what no archive held.
func put(stage, into, name string, r io.Reader, want map[string]stratalock.File) error {
	clean := path.Clean(strings.TrimPrefix(name, "./"))
	rel := into + "/" + clean
	f, ok := want[rel]
	if !ok || clean != strings.TrimPrefix(name, "./") || !stratalock.SafePath(rel) {
		return fmt.Errorf("%s holds %q, which strata.lock does not list", into, name)
	}
	dst := filepath.Join(stage, filepath.FromSlash(rel))
	if err := confine.NoReparse(stage, filepath.Dir(dst)); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, cerr := io.Copy(io.MultiWriter(out, h), io.LimitReader(r, f.Size+1))
	if err := out.Close(); cerr == nil {
		cerr = err
	}
	if cerr != nil {
		return cerr
	}
	if n != f.Size || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return fmt.Errorf("%s does not match strata.lock", rel)
	}
	delete(want, rel)
	return nil
}

func unzipChecked(p, stage, into string, want map[string]stratalock.File) error {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, e := range zr.File {
		if strings.HasSuffix(e.Name, "/") && e.UncompressedSize64 == 0 {
			continue
		}
		if !e.Mode().IsRegular() {
			return fmt.Errorf("%s holds %q, which is not a plain file", into, e.Name)
		}
		rc, err := e.Open()
		if err != nil {
			return err
		}
		err = put(stage, into, e.Name, rc, want)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func untarChecked(p, stage, into string, want map[string]stratalock.File) error {
	fh, err := os.Open(p)
	if err != nil {
		return err
	}
	defer fh.Close()
	gz, err := gzip.NewReader(fh)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return fmt.Errorf("%s holds %q, which is not a plain file", into, h.Name)
		}
		if err := put(stage, into, h.Name, tr, want); err != nil {
			return err
		}
	}
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
