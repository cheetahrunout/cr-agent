// genstrata fills the "files" list of strata.lock from Strata's two release archives: every regular file of the Control zip
// (under control/) and of the strata-q4-lite archive (under engine/), with its size and SHA-256. It refuses an archive whose
// size or SHA-256 is not what the lock says, and any entry that is a link, a device, an absolute path or one with "..". The
// agent installs, checks and runs nothing that is not in that list (ruling B85).
//
//	go run ./tools/genstrata -dl <folder with the two archives>
//
// scripts/fetch-strata.ps1 fetches and checks the archives first. Run this after changing the release in strata.lock.
package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

func main() {
	dl := flag.String("dl", "", "the folder holding the archives strata.lock names")
	lockPath := flag.String("lock", "strata.lock", "the lock file to update")
	flag.Parse()
	if err := run(*dl, *lockPath); err != nil {
		fmt.Fprintln(os.Stderr, "genstrata:", err)
		os.Exit(1)
	}
}

func run(dl, lockPath string) error {
	if dl == "" {
		return errors.New("give -dl <folder with the archives>")
	}
	raw, err := os.ReadFile(lockPath)
	if err != nil {
		return err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	var archives []stratalock.Archive
	if err := json.Unmarshal(doc["archives"], &archives); err != nil {
		return err
	}
	var files []stratalock.File
	for _, a := range archives {
		p := filepath.Join(dl, a.Name)
		sum, size, err := hashFile(p)
		if err != nil {
			return err
		}
		if sum != a.SHA256 || size != a.Size {
			return fmt.Errorf("%s: size %d, SHA-256 %s; the lock says %d and %s", a.Name, size, sum, a.Size, a.SHA256)
		}
		var got []stratalock.File
		switch {
		case strings.HasSuffix(a.Name, ".zip"):
			got, err = zipList(p, a.Into)
		case strings.HasSuffix(a.Name, ".tar.gz"):
			got, err = tarList(p, a.Into)
		default:
			err = fmt.Errorf("%s: not a .zip or .tar.gz", a.Name)
		}
		if err != nil {
			return err
		}
		files = append(files, got...)
		fmt.Printf("%s: %d files\n", a.Name, len(got))
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	// One file a line, so a diff of a Strata update reads file by file.
	var b bytes.Buffer
	b.WriteString("[\n")
	for i, f := range files {
		line, _ := json.Marshal(f)
		b.WriteString("    ")
		b.Write(line)
		if i < len(files)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("  ]")
	out, err := replaceFiles(raw, b.Bytes())
	if err != nil {
		return err
	}
	if _, err := stratalock.Parse(out); err != nil {
		return fmt.Errorf("the new lock does not parse: %w", err)
	}
	if err := os.WriteFile(lockPath, out, 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: %d files\n", lockPath, len(files))
	return nil
}

// replaceFiles puts the list after the lock's "files": key, which must be the last key of the object.
func replaceFiles(raw, list []byte) ([]byte, error) {
	key := []byte(`"files": `)
	i := bytes.LastIndex(raw, key)
	if i < 0 {
		return nil, errors.New(`strata.lock has no "files": key (it must be the last key)`)
	}
	return append(append(append([]byte{}, raw[:i+len(key)]...), list...), []byte("\n}\n")...), nil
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

func entry(into, name string, r io.Reader) (stratalock.File, error) {
	clean := path.Clean(name)
	if name == "" || path.IsAbs(name) || strings.Contains(name, `\`) || clean != name || strings.HasPrefix(clean, "../") || clean == ".." {
		return stratalock.File{}, fmt.Errorf("entry %q is not a plain relative path", name)
	}
	p := into + "/" + clean
	if !stratalock.SafePath(p) {
		return stratalock.File{}, fmt.Errorf("entry %q has a name the agent refuses", name)
	}
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return stratalock.File{}, err
	}
	return stratalock.File{Path: p, Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

func zipList(p, into string) ([]stratalock.File, error) {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	var out []stratalock.File
	for _, e := range zr.File {
		if strings.HasSuffix(e.Name, "/") && e.UncompressedSize64 == 0 {
			continue
		}
		if !e.Mode().IsRegular() {
			return nil, fmt.Errorf("%s: entry %q is not a regular file", filepath.Base(p), e.Name)
		}
		rc, err := e.Open()
		if err != nil {
			return nil, err
		}
		f, err := entry(into, e.Name, rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

func tarList(p, into string) ([]stratalock.File, error) {
	fh, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	gz, err := gzip.NewReader(fh)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	var out []stratalock.File
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
		default:
			return nil, fmt.Errorf("%s: entry %q is not a regular file", filepath.Base(p), h.Name)
		}
		f, err := entry(into, strings.TrimPrefix(h.Name, "./"), tr)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
}
