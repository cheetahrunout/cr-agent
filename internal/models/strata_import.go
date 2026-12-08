package models

// Add model files… for a Strata pack (ruling B64 with B85): the host may add a pack that lies in the model folder, or in one
// folder directly under it, only when every file is one the Strata lock lists for that pack, with its size and SHA-256. The
// host's click is the approval, as for a GGUF file; the files stay where they are and delete only forgets them.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

var errNotLock = errors.New("it is not a file of the Strata pack this agent's lock lists (its size or SHA-256 differs)")

// packFileName is the name rule for a file of an added pack, relative to the model folder: the pack's folder, then the
// file's path in the pack (tokenizer/<name> for the tokenizer files).
func packFileName(rel string) bool {
	segs := strings.Split(rel, "/")
	if len(segs) > 3 {
		return false
	}
	if len(segs) == 3 && !validBase(segs[0]) {
		return false
	}
	return protocol.ValidStrataFile(strings.Join(segs[max(0, len(segs)-2):], "/"))
}

// scanPacks finds the lock's packs in the model folder and in each folder directly under it. A folder that holds a pack's
// model file but not every other file the lock lists, at its size, is shown as refused with what is missing. inPack is
// every file of a pack found, so that none of them is offered on its own.
func (m *Manager) scanPacks(root string, known map[string]bool) (out Scan, inPack map[string]bool) {
	inPack = map[string]bool{}
	folders := []string{""}
	if ents, err := os.ReadDir(root); err == nil {
		for _, d := range ents {
			if d.IsDir() && validBase(d.Name()) && noReparse(root, filepath.Join(root, d.Name())) == nil {
				folders = append(folders, d.Name())
			}
		}
	}
	lock := stratalock.Pinned()
	for _, base := range folders {
		for i := range lock.Packs {
			p := &lock.Packs[i]
			model, _ := p.Role("model")
			key := path.Join(base, model.Path)
			if known[strings.ToLower(key)] {
				inPack[strings.ToLower(key)] = true
				continue
			}
			if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(key))); err != nil {
				continue
			}
			f := Found{Key: key, Pack: p.Pack, Base: base}
			var missing []string
			for _, lf := range p.Files {
				rel := path.Join(base, lf.Path)
				st, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
				if (err != nil || !st.Mode().IsRegular() || st.Size() != lf.Size) && lf.Role == "mtp" {
					rel, st, err = m.otherMTP(root, base, lf.Size)
				}
				switch {
				case err != nil && lf.Role == "mtp":
					continue // no drafting with this pack, which is allowed
				case err != nil || !st.Mode().IsRegular() || st.Size() != lf.Size:
					missing = append(missing, lf.Path)
					continue
				}
				f.Files = append(f.Files, rel)
				f.Seen = append(f.Seen, Stamp{Size: st.Size(), ModTime: st.ModTime()})
				f.Size += st.Size()
				inPack[strings.ToLower(rel)] = true
			}
			if len(missing) > 0 {
				out.Refused = append(out.Refused, Refused{key, fmt.Sprintf("it is a Strata pack, and %s is missing or not the size this agent's lock lists", strings.Join(missing, ", "))})
				continue
			}
			out.Found = append(out.Found, f)
		}
	}
	return out, inPack
}

// otherMTP finds the MTP pack under another name: Strata's own downloader saves it as <model>-MTP.strata.
func (m *Manager) otherMTP(root, base string, size int64) (string, os.FileInfo, error) {
	ents, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(base)))
	if err != nil {
		return "", nil, err
	}
	for _, d := range ents {
		n := d.Name()
		if d.Type().IsRegular() && strings.HasSuffix(n, ".strata") && strings.Contains(strings.ToUpper(n), "MTP") {
			if st, err := d.Info(); err == nil && st.Size() == size {
				return path.Join(base, n), st, nil
			}
		}
	}
	return "", nil, os.ErrNotExist
}

// importPack adds a pack the host chose: every file hashed through the handle it was checked with, each one a file of the
// pack the lock lists, the .strata files and the PLE table pre-checked; nothing is recorded until all of them are.
func (m *Manager) importPack(ctx context.Context, root string, f Found, progress func(string, int64)) (string, error) {
	p, ok := stratalock.Pinned().Pack(f.Pack)
	if !ok || (f.Base != "" && !validBase(f.Base)) {
		return "", stopped("it is not a pack this agent's Strata lock lists")
	}
	files := make([]protocol.LocalFile, 0, len(f.Files))
	var names []string
	var done int64
	for i, rel := range f.Files {
		sum, size, err := m.hashPackFile(ctx, root, rel, f.Seen[i], func(n int64) { progress(rel, done+n) })
		if err != nil {
			return "", err
		}
		done += size
		inPack := strings.TrimPrefix(rel, f.Base+"/")
		if f.Base == "" {
			inPack = rel
		}
		lf := protocol.LocalFile{Path: inPack, Size: size, SHA256: sum}
		if _, ok := strataRole(p, lf); !ok {
			return "", errNotLock
		}
		files = append(files, lf)
		names = append(names, inPack)
	}
	for _, rel := range f.Files {
		if err := checkPackFile(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			m.log.Warn("an added Strata file failed its pre-check", "err", err.Error())
			return "", errNotLock
		}
	}
	slug := p.Pack
	if f.Base != "" {
		slug = f.Base
	}
	e := &Entry{Repo: LocalOwner + "/" + localSlug(slug), Commit: importCommit(files), Kind: protocol.KindStrata, Pack: p.Pack, Base: f.Base,
		Names: names, Files: files, State: StateReady}
	m.mu.Lock()
	if m.dir != root {
		m.mu.Unlock()
		return "", stopped("the model folder changed")
	}
	var old *Entry
	for _, x := range m.index {
		if x.imported() && x.Kind == protocol.KindStrata && x.Base == f.Base && x.Pack == f.Pack {
			old = x
		}
	}
	if old != nil {
		e.ModelID = old.ModelID
	} else {
		e.ModelID = m.uniqueIDLocked(p.Pack)
	}
	if !e.valid() {
		m.mu.Unlock()
		return "", stopped("no valid entry can be made for it")
	}
	if old != nil {
		if err := m.forget(old); err != nil {
			m.mu.Unlock()
			return "", stopped("the agent's protected records cannot be read or written")
		}
	}
	err := m.remember(e.Repo, e.Commit, e.Names)
	if err == nil {
		err = m.recordHashes(e)
	}
	if err != nil {
		m.forget(e)
		m.mu.Unlock()
		return "", stopped("the agent's protected records cannot be read or written")
	}
	m.index[e.ModelID] = e
	m.saveLocked()
	m.mu.Unlock()
	m.o.OnChange(true)
	return e.ModelID, nil
}

// hashPackFile hashes one file of a pack through the handle it was checked with, refusing one that changed since the scan.
func (m *Manager) hashPackFile(ctx context.Context, root, rel string, seen Stamp, progress func(int64)) (string, int64, error) {
	f, st, err := openConfinedAs(root, rel, packFileName)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	if !seen.same(st) {
		return "", 0, stopped("it changed after you chose it; choose it again")
	}
	h := sha256.New()
	var n int64
	buf := make([]byte, 4<<20)
	last := time.Now()
	progress(0)
	for {
		if err := ctx.Err(); err != nil {
			return "", 0, err
		}
		r, rerr := f.Read(buf)
		h.Write(buf[:r])
		n += int64(r)
		if time.Since(last) > 250*time.Millisecond {
			last = time.Now()
			progress(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", 0, rerr
		}
	}
	progress(n)
	after, err := f.Stat()
	if err != nil || n != st.Size() || after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) {
		return "", 0, stopped("it changed while it was being checked")
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
