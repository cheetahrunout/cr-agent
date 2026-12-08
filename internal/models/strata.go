package models

// Strata packs in the model folder (rulings B85 and B89). Strata checks a pack's bounds, not its hashes ("Starting a model
// does not check its files"), and a pack is tested against one engine version, so the agent's own lock decides everything:
// a download of kind strata fetches only files the lock lists for that pack, with that size and hash, at the locked commit;
// strata-engine is on the publisher list for those files alone; every .strata file gets a pre-check of its header; and every
// file is hashed against the lock before its first load, as any model is.

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

// StrataPublisher is the owner whose files download without a prompt when, and only when, the Strata lock lists them.
const StrataPublisher = "strata-engine"

// strataPackOf is the lock's pack for a download: every file must be one of the pack's, the model, the PLE table and the
// tokenizer files among them; the MTP pack may be left out (no drafting then).
func strataPackOf(repo, commit string, files []string) (*stratalock.Pack, string) {
	l := stratalock.Pinned()
	for i := range l.Packs {
		p := &l.Packs[i]
		if p.Repo != repo {
			continue
		}
		if p.Commit != commit {
			return nil, "the commit is not the one this agent's Strata lock pins for that repo"
		}
		got := map[string]bool{}
		for _, f := range files {
			if _, ok := p.File(f); !ok {
				return nil, "a file is not in this agent's Strata lock for that pack"
			}
			if got[f] {
				return nil, "a file is named twice"
			}
			got[f] = true
		}
		for _, f := range p.Files {
			if f.Role != "mtp" && !got[f.Path] {
				return nil, "a Strata pack needs every file its lock lists (the MTP pack may be left out)"
			}
		}
		return p, ""
	}
	return nil, "that repo holds no pack this agent's Strata lock lists"
}

// strataRole is the lock's file a model file is, by its SHA-256 within the entry's pack: what a download named is the lock's
// own path; what the host added may carry another name (Strata saves the MTP pack under a shorter one).
func strataRole(p *stratalock.Pack, f protocol.LocalFile) (stratalock.PackFile, bool) {
	for _, x := range p.Files {
		if x.SHA256 == f.SHA256 && x.Size == f.Size {
			return x, true
		}
	}
	return stratalock.PackFile{}, false
}

// validStrata is what an entry of kind strata read from the index must also satisfy: a pack of the lock, and every file
// one of it with the lock's size and hash; a download at the lock's repo, commit and paths.
func (e *Entry) validStrata() bool {
	p, ok := stratalock.Pinned().Pack(e.Pack)
	if !ok {
		return false
	}
	if !e.imported() && (e.Repo != p.Repo || e.Commit != p.Commit) {
		return false
	}
	for _, n := range e.Names {
		if !e.imported() {
			if _, ok := p.File(n); !ok {
				return false
			}
		}
	}
	for _, f := range e.Files {
		lf, ok := strataRole(p, f)
		if !ok || (!e.imported() && lf.Path != f.Path) {
			return false
		}
	}
	return e.Base == "" || validBase(e.Base)
}

// validBase is the folder of an added pack: one plain folder directly under the model folder.
func validBase(b string) bool {
	return protocol.ValidRepo(LocalOwner+"/"+b) && !strings.Contains(b, "/")
}

// strataTrusted is the lock's word for a pack: every file it holds is one the lock lists for it.
func strataTrusted(e *Entry) bool {
	if e.Kind != protocol.KindStrata || !e.validStrata() {
		return false
	}
	p, _ := stratalock.Pinned().Pack(e.Pack)
	roles := map[string]bool{}
	for _, f := range e.Files {
		lf, _ := strataRole(p, f)
		roles[lf.Path] = true
	}
	for _, f := range p.Files {
		if f.Role != "mtp" && !roles[f.Path] {
			return false
		}
	}
	return true
}

// strataHeaderFrame is the .strata container's header frame: the magic, the flags and the section table.
const strataHeaderFrame = 16 << 10

// checkStrataFile is the pre-check of a .strata file (Strata's engine/src/artifact/strata_reader.cpp, as its reference
// reader tools/qwen4_strata_reader.py reads it): the magic "STRATA\0\x01", a section count of 1..32, a section table inside
// the header frame, each section numbered in order and, unless it is empty, lying inside the file after the frame. It is a sanity filter, not a
// second parser; the hash against the lock is what vouches for the bytes.
func checkStrataFile(p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	size := st.Size()
	if size < strataHeaderFrame {
		return errors.New("shorter than a .strata header")
	}
	hdr := make([]byte, strataHeaderFrame)
	if _, err := io.ReadFull(f, hdr); err != nil {
		return err
	}
	if !bytes.Equal(hdr[:8], []byte("STRATA\x00\x01")) {
		return errors.New("not a .strata file (magic)")
	}
	nsec := int(binary.LittleEndian.Uint16(hdr[14:]))
	if nsec < 1 || nsec > 32 {
		return fmt.Errorf("%d sections", nsec)
	}
	table := 0x20
	if binary.LittleEndian.Uint64(hdr[0x10:]) >= 4096 {
		table = 0x10
	}
	if table+nsec*64 > strataHeaderFrame {
		return errors.New("the section table leaves the header")
	}
	for i := 0; i < nsec; i++ {
		e := hdr[table+i*64:]
		off, n := binary.LittleEndian.Uint64(e), binary.LittleEndian.Uint64(e[8:])
		id := binary.LittleEndian.Uint32(e[48:])
		switch {
		case int(id) != i:
			return fmt.Errorf("section %d is numbered %d", i, id)
		case n == 0: // an empty section (the MTP pack has one): no place in the file
		case off < strataHeaderFrame || off > uint64(size) || n > uint64(size)-off:
			return fmt.Errorf("section %d lies outside the file", i)
		}
	}
	return nil
}

// checkPackFile is the pre-check of one file of a pack as it comes in: the .strata header, or the PLE table's GGUF layout.
// The small tokenizer files have their hash only.
func checkPackFile(p string) error {
	switch strings.ToLower(path.Ext(p)) {
	case ".strata":
		return checkStrataFile(p)
	case ".gguf":
		_, _, err := checkFile(p)
		return err
	}
	return nil
}

// gitOID is git's object id of a file: what Hugging Face gives as the only hash of a file not in LFS.
func gitOID(ctx context.Context, p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", st.Size())
	if _, err := io.Copy(h, &ctxReader{ctx: ctx, r: f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// StrataModel is a pack ready for the Strata engine, every path the agent's own.
type StrataModel struct {
	Pack                       *stratalock.Pack
	Model, PLE, MTP, Tokenizer string // MTP is "" when the pack's MTP file is not on the PC
	Size                       int64
	Dir                        string // the folder the pack's files are in
}

// ResolveStrata returns a pack's files for a load, after the checks of Resolve: ready, trusted by the lock, recorded by this
// agent, no link on the way, the .strata and GGUF pre-checks, and every file hashed against the lock before its first load
// in this process.
func (m *Manager) ResolveStrata(modelID string, progress HashProgress) (*StrataModel, *Error) {
	m.refreshImported()
	m.mu.Lock()
	e := m.index[modelID]
	dir := m.dir
	var files []protocol.LocalFile
	state, kind := "", ""
	if e != nil {
		files, state, kind = append(files, e.Files...), e.State, e.Kind
	}
	m.mu.Unlock()
	switch {
	case e == nil || len(files) == 0:
		return nil, &Error{Code: protocol.ErrNotFound, Field: "model_id", Message: "model not on this PC"}
	case state != StateReady:
		return nil, &Error{Code: protocol.ErrNotFound, Field: "model_id", Message: "model is not ready (" + state + ")"}
	case kind != protocol.KindStrata:
		return nil, errf(protocol.ErrUnsupported, "this model is not a Strata pack")
	}
	if !strataTrusted(e) || (e.imported() && !m.approved(e.Repo, e.Commit, e.Names)) {
		m.log.Warn("load refused: the pack is not the one this agent's Strata lock lists", "model_id", modelID)
		return nil, errf(protocol.ErrDenied, "this pack is not one this agent's Strata lock lists")
	}
	if !m.recorded(e) {
		m.log.Warn("load refused: this agent has no record of this pack", "model_id", modelID)
		return nil, errf(protocol.ErrDenied, "this PC has no record of this pack; download it again")
	}
	p, _ := stratalock.Pinned().Pack(e.Pack)
	sm := &StrataModel{Pack: p, Dir: e.dir(dir)}
	for _, f := range files {
		full := e.path(dir, f.Path)
		if err := noReparse(dir, filepath.Dir(full)); err != nil {
			return nil, errf(protocol.ErrEngineFailed, "%v", err)
		}
		lf, _ := strataRole(p, f)
		switch lf.Role {
		case "model":
			sm.Model = full
		case "ple":
			sm.PLE = full
		case "mtp":
			sm.MTP = full
		case "tokenizer":
			if path.Dir(f.Path) != "tokenizer" {
				return nil, errf(protocol.ErrEngineFailed, "the pack's tokenizer files are not in its tokenizer folder")
			}
			sm.Tokenizer = filepath.Dir(full)
		}
		sm.Size += f.Size
	}
	for _, p := range []string{sm.Model, sm.MTP} {
		if p == "" {
			continue
		}
		if err := checkStrataFile(p); err != nil {
			m.log.Warn("pre-load check of a .strata file failed", "model_id", modelID, "err", err.Error())
			return nil, errf(protocol.ErrEngineFailed, "a .strata file of the pack failed its check")
		}
	}
	if _, _, err := checkFile(sm.PLE); err != nil {
		m.log.Warn("pre-load check of the PLE table failed", "model_id", modelID, "err", err.Error())
		return nil, errf(protocol.ErrEngineFailed, "the pack's PLE table failed the GGUF check")
	}
	if herr := m.checkHashes(e, dir, files, progress); herr != nil {
		return nil, herr
	}
	return sm, nil
}

// KindOf is a model's kind and, for a Strata pack, its pack name; ok is false when the model is not on this PC.
func (m *Manager) KindOf(modelID string) (kind, pack string, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.index[modelID]
	if e == nil {
		return "", "", false
	}
	return e.Kind, e.Pack, true
}
