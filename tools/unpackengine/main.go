// Command unpackengine checks the pinned engine's Linux archives against engine.lock and unpacks them into one folder, for
// the container image (ruling B86). It runs inside the image build (Dockerfile) on the files scripts/build-image.ps1 has
// checked already: an archive whose SHA-256 is not the lock's stops the build before a byte of it is read further.
//
//	go run ./tools/unpackengine -dl <folder with the .tar.gz> -out <engine folder>
//
// Each archive holds one top folder; its regular files are written flat into -out, its links are kept only when they name
// another file of the same folder (libggml.so.1 -> libggml.so.1.2.0). Nothing may climb out, nothing may be written twice,
// and nothing but files, folders and such links is accepted.
package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/cheetahrunout/cr-agent/internal/enginelock"
)

func main() {
	dl := flag.String("dl", "", "the folder holding the archives engine.lock names")
	out := flag.String("out", "", "the folder to unpack into (created; must not exist)")
	flag.Parse()
	if *dl == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "usage: unpackengine -dl <folder> -out <folder>")
		os.Exit(2)
	}
	if err := run(*dl, *out); err != nil {
		fmt.Fprintln(os.Stderr, "unpackengine:", err)
		os.Exit(1)
	}
}

func run(dl, out string) error {
	pin := enginelock.Pinned()
	if pin.Linux == nil {
		return errors.New("engine.lock has no linux part")
	}
	if _, err := os.Stat(out); err == nil {
		return fmt.Errorf("%s exists already", out)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	seen := map[string]bool{}
	var links [][2]string
	files := 0
	for _, a := range pin.Linux.Archives {
		p := filepath.Join(dl, a.Name)
		sum, err := hashFile(p)
		if err != nil {
			return err
		}
		if sum != a.SHA256 {
			return fmt.Errorf("%s: SHA-256 is %s, engine.lock says %s", a.Name, sum, a.SHA256)
		}
		n, l, err := unpack(p, out, seen)
		if err != nil {
			return fmt.Errorf("%s: %w", a.Name, err)
		}
		files += n
		links = append(links, l...)
		fmt.Printf("%s: SHA-256 matches engine.lock; %d files\n", a.Name, n)
	}
	for _, l := range links {
		if !seen[l[1]] {
			return fmt.Errorf("link %s names %s, which is not a file of the engine", l[0], l[1])
		}
		if err := os.Symlink(l[1], filepath.Join(out, l[0])); err != nil {
			return err
		}
	}
	if fi, err := os.Stat(filepath.Join(out, "llama-server")); err != nil || fi.Mode()&0o111 == 0 {
		return errors.New("llama-server is not in the archives")
	}
	fmt.Printf("engine %s unpacked: %d files, %d links\n", pin.Tag, files, len(links))
	return nil
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// name is an entry's name inside the archive's one top folder: a single plain segment, or "" for the folder itself.
func name(entry string) (string, error) {
	clean := path.Clean(strings.TrimPrefix(entry, "./"))
	parts := strings.Split(clean, "/")
	if path.IsAbs(clean) || strings.Contains(entry, "..") || strings.ContainsRune(entry, 0x5c) { // 0x5c: a backslash
		return "", fmt.Errorf("entry %q climbs or is absolute", entry)
	}
	switch len(parts) {
	case 1:
		return "", nil
	case 2:
		if parts[1] == "" || parts[1] == "." || strings.HasPrefix(parts[1], ".") {
			return "", fmt.Errorf("entry %q", entry)
		}
		return parts[1], nil
	}
	return "", fmt.Errorf("entry %q is in a subfolder", entry)
}

func unpack(archive, out string, seen map[string]bool) (int, [][2]string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return 0, nil, err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return 0, nil, err
	}
	tr := tar.NewReader(gz)
	n := 0
	var links [][2]string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return n, links, nil
		}
		if err != nil {
			return n, nil, err
		}
		nm, err := name(h.Name)
		if err != nil {
			return n, nil, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if nm != "" {
				return n, nil, fmt.Errorf("subfolder %q", h.Name)
			}
			continue
		case tar.TypeReg:
		case tar.TypeSymlink:
			if nm == "" || strings.ContainsAny(h.Linkname, "/\\") || h.Linkname == "." || h.Linkname == ".." || seen[nm] {
				return n, nil, fmt.Errorf("link %q -> %q", h.Name, h.Linkname)
			}
			seen[nm] = true
			links = append(links, [2]string{nm, h.Linkname})
			continue
		default:
			return n, nil, fmt.Errorf("entry %q is not a file, a folder or a link", h.Name)
		}
		if nm == "" || seen[nm] {
			return n, nil, fmt.Errorf("file %q twice or unnamed", h.Name)
		}
		seen[nm] = true
		mode := os.FileMode(0o644)
		if h.Mode&0o111 != 0 {
			mode = 0o755
		}
		w, err := os.OpenFile(filepath.Join(out, nm), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if err != nil {
			return n, nil, err
		}
		if _, err := io.Copy(w, io.LimitReader(tr, 4<<30)); err != nil {
			w.Close()
			return n, nil, err
		}
		if err := w.Close(); err != nil {
			return n, nil, err
		}
		n++
	}
}
