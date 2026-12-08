package models

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/gguf/gguftest"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// A set of three parts whose first holds only the metadata, unpadded, as unsloth's
// Qwen3.8-Flash-Next-GGUF UD-IQ1_M is published: the download that failed on a friend's PC.
func splitSet(t *testing.T) (gguftest.File, [][]byte, []string) {
	t.Helper()
	f := gguftest.Default()
	f.Vocab, f.DataBytes = 101, 64<<10
	parts := gguftest.BuildSplit(f, 3, true)
	if len(parts[0])%32 == 0 {
		t.Fatal("the first part is padded: the test proves nothing")
	}
	var names []string
	for i := range parts {
		names = append(names, fmt.Sprintf("UD-IQ1_M/Big-UD-IQ1_M-%05d-of-00003.gguf", i+1))
	}
	return f, parts, names
}

func addSet(e *env, repo string, names []string, parts [][]byte) {
	files := map[string][]byte{}
	for i, n := range names {
		files[n] = parts[i]
	}
	e.srv.AddRepo(repo, commitA, false, files)
}

func TestDownloadSplitSetWithMetadataOnlyFirstPart(t *testing.T) {
	e := newEnv(t)
	f, parts, names := splitSet(t)
	addSet(e, "unsloth/Big-GGUF", names, parts)
	o := e.download(args("big-ud-iq1_m", "unsloth/Big-GGUF", commitA, names...))
	if o.Err != nil {
		t.Fatal(o.Err)
	}
	var total int64
	for _, p := range parts {
		total += int64(len(p))
	}
	if o.Result["size_bytes"].(int64) != total || e.state("big-ud-iq1_m") != StateReady {
		t.Fatalf("result %v state %q", o.Result, e.state("big-ud-iq1_m"))
	}

	// The first load hashes every part and says how far it got.
	var last, calls int64
	l, lerr := e.m.ResolveProgress("big-ud-iq1_m", func(done, all int64) {
		if all != total || done < last {
			t.Errorf("progress %d of %d after %d", done, all, last)
		}
		last = done
		calls++
	})
	if lerr != nil {
		t.Fatal(lerr)
	}
	if last != total || calls < 3 {
		t.Fatalf("progress ended at %d of %d after %d reports", last, total, calls)
	}
	// Part 1 to the engine, the model's keys from part 1, and the tensors of all parts.
	dir := filepath.Join(e.root, "unsloth", "Big-GGUF", commitA[:12])
	if l.Path != filepath.Join(dir, filepath.FromSlash(names[0])) || l.Size != total || l.Header.Arch != "llama" || l.Header.BlockCount != 2 {
		t.Fatalf("loadable %+v", l)
	}
	if !l.SizesOK || len(l.Sizes) != len(gguftest.Names(f)) {
		t.Fatalf("%d tensor sizes (ok=%v), want %d", len(l.Sizes), l.SizesOK, len(gguftest.Names(f)))
	}
	for _, n := range gguftest.Names(f) {
		if l.Sizes[n] != int64(f.DataBytes) {
			t.Fatalf("tensor %s: %d bytes, want %d", n, l.Sizes[n], f.DataBytes)
		}
	}
}

// A part that fails the check ends the download at once: the parts after it are never fetched.
func TestBadPartStopsTheDownloadEarly(t *testing.T) {
	e := newEnv(t)
	_, parts, names := splitSet(t)
	bad := append([][]byte{[]byte("not a gguf file at all, but Hugging Face lists its hash")}, parts[1:]...)
	addSet(e, "unsloth/Big-GGUF", names, bad)
	before := e.srv.BlobRequests.Load()
	o := e.download(args("big-ud-iq1_m", "unsloth/Big-GGUF", commitA, names...))
	if o.Err == nil || o.Err.Code != protocol.ErrUnsupported {
		t.Fatalf("got %v", o.Err)
	}
	if n := e.srv.BlobRequests.Load() - before; n != 1 {
		t.Fatalf("%d files fetched, want only the first", n)
	}
	dir := filepath.Join(e.root, "unsloth", "Big-GGUF", commitA[:12])
	for _, n := range names {
		if exists(filepath.Join(dir, filepath.FromSlash(n))) {
			t.Fatalf("%s stayed on disk", n)
		}
	}
}

// Parts whose contents disagree with their names: part 3's bytes under part 2's name.
func TestPartInTheWrongPlaceIsRefused(t *testing.T) {
	e := newEnv(t)
	_, parts, names := splitSet(t)
	addSet(e, "unsloth/Big-GGUF", names, [][]byte{parts[0], parts[2], parts[1]})
	o := e.download(args("big-ud-iq1_m", "unsloth/Big-GGUF", commitA, names...))
	if o.Err == nil || o.Err.Code != protocol.ErrUnsupported {
		t.Fatalf("got %v", o.Err)
	}
}

// Names that llama.cpp would not find as one set are refused before anything is fetched.
func TestSetNamesMustBeOneSetInOrder(t *testing.T) {
	_, _, names := splitSet(t)
	for name, files := range map[string][]string{
		"out of order":      {names[0], names[2], names[1]},
		"a part missing":    {names[0], names[1]},
		"two loose files":   {"a.gguf", "b.gguf"},
		"another folder":    {names[0], "Other/Big-UD-IQ1_M-00002-of-00003.gguf", names[2]},
		"a second set":      {names[0], "UD-IQ1_M/Small-00002-of-00003.gguf", names[2]},
		"count in the name": {"x-00001-of-00002.gguf", "x-00002-of-00002.gguf", "x-00003-of-00002.gguf"},
	} {
		if setNames(files) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, ok := range [][]string{names, {"one.gguf"}, {"x-00001-of-00002.gguf", "x-00002-of-00002.gguf"}} {
		if err := setNames(ok); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
	e := newEnv(t)
	before := e.srv.BlobRequests.Load()
	if o := e.download(args("big", "unsloth/Big-GGUF", commitA, names[0], names[2], names[1])); o.Err == nil || o.Err.Code != protocol.ErrUnsupported {
		t.Fatalf("out of order: %v", o.Err)
	}
	if e.srv.BlobRequests.Load() != before || len(e.m.Models()) != 0 {
		t.Fatal("a refused set left something behind")
	}
}

// A part changed on disk after the download is caught at the load, part by part.
func TestLoadChecksEveryPart(t *testing.T) {
	e := newEnv(t)
	_, parts, names := splitSet(t)
	addSet(e, "unsloth/Big-GGUF", names, parts)
	if o := e.download(args("big-ud-iq1_m", "unsloth/Big-GGUF", commitA, names...)); o.Err != nil {
		t.Fatal(o.Err)
	}
	p3 := filepath.Join(e.root, "unsloth", "Big-GGUF", commitA[:12], filepath.FromSlash(names[2]))
	if err := os.WriteFile(p3, parts[1], 0o644); err != nil {
		t.Fatal(err)
	}
	if _, lerr := e.m.Resolve("big-ud-iq1_m"); lerr == nil || lerr.Code != protocol.ErrHashMismatch {
		t.Fatalf("got %v", lerr)
	}
}
