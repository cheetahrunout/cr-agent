package models

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/gguf/gguftest"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// qwenFile is a model with a BPE tokenizer and the given pre-tokenizer, about 6 MB: larger than the
// first header read, so a download that stops at the header stops before the end of the file.
func qwenFile(pre string) []byte {
	f := gguftest.Default()
	f.Arch = "qwen4exp"
	f.DataBytes = 1 << 20
	f.TokenizerModel, f.Pre = "gpt2", pre
	return gguftest.Build(f)
}

// Inspect reports the name the engine will look up, and only that (ruling B87).
func TestInspectPreTokenizer(t *testing.T) {
	e := newEnv(t)
	spm := gguftest.Default()
	spm.TokenizerModel, spm.Pre = "llama", "qwen4" // the engine ignores the key for this tokenizer
	e.srv.AddRepo("unsloth/Pre-GGUF", commitA, false, map[string][]byte{
		"Q35.gguf": qwenFile("qwen35"), "Q4.gguf": qwenFile("qwen4"), "Spm.gguf": gguftest.Build(spm),
	})
	for file, want := range map[string]string{"Q35.gguf": "qwen35", "Q4.gguf": "qwen4", "Spm.gguf": ""} {
		f, err := e.m.Inspect(context.Background(), &protocol.InspectArgs{Repo: "unsloth/Pre-GGUF", Commit: commitA, File: file})
		if err != nil {
			t.Fatal(err)
		}
		got, ok := f.Result()["pre_tokenizer"]
		if want == "" && ok || want != "" && got != want {
			t.Errorf("%s: pre_tokenizer %v (present %v), want %q", file, got, ok, want)
		}
	}
	// A file without the key reports none.
	f, err := e.m.Inspect(context.Background(), &protocol.InspectArgs{Repo: "unsloth/Tiny-GGUF", Commit: commitA, File: "Tiny-Q4_K_M.gguf"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := f.Result()["pre_tokenizer"]; ok {
		t.Error("a file without tokenizer.ggml.pre reported one")
	}
}

// A model the pinned engine cannot load stops a few MB into its download; one it can load downloads,
// among them Qwen4's qwen4, which b12125 did not know and b13056 does.
func TestDownloadStopsAtUnknownPreTokenizer(t *testing.T) {
	e := newEnv(t)
	q5, q4, q35 := qwenFile("qwen5"), qwenFile("qwen4"), qwenFile("qwen35")
	e.srv.AddRepo("unsloth/Qwen5-GGUF", commitA, false, map[string][]byte{"Q5.gguf": q5, "Q4.gguf": q4, "Q35.gguf": q35})
	o := e.download(args("qwen5-q4", "unsloth/Qwen5-GGUF", commitA, "Q5.gguf"))
	if o.Err == nil || o.Err.Code != protocol.ErrUnsupported || o.Err.Field != "pre_tokenizer" || !bytes.Contains([]byte(o.Err.Message), []byte("'qwen5'")) {
		t.Fatalf("got %+v", o.Err)
	}
	final := filepath.Join(e.root, "unsloth", "Qwen5-GGUF", commitA[:12], "Q5.gguf")
	if exists(final) {
		t.Fatal("a model the engine cannot load was put in place")
	}
	if st, err := os.Stat(final + ".part"); err == nil && st.Size() >= int64(len(q5)) {
		t.Fatalf("the whole file was fetched: %d of %d bytes", st.Size(), len(q5))
	}
	if e.state("qwen5-q4") != StateError {
		t.Fatalf("state %q", e.state("qwen5-q4"))
	}
	for id, file := range map[string]string{"qwen35-q4": "Q35.gguf", "qwen4-q4": "Q4.gguf"} {
		if o := e.download(args(id, "unsloth/Qwen5-GGUF", commitA, file)); o.Err != nil {
			t.Fatalf("%s: %v", file, o.Err)
		}
		if _, lerr := e.m.Resolve(id); lerr != nil {
			t.Fatalf("%s: %v", file, lerr)
		}
	}
}

// A model already on the PC that the engine cannot load is refused at load, before its hash, and is
// left exactly as it is: it loads after an agent update.
func TestLoadRefusesUnknownPreTokenizer(t *testing.T) {
	e := newEnv(t)
	good := qwenFile("qwen35")
	e.srv.AddRepo("unsloth/Qwen-GGUF", commitA, false, map[string][]byte{"Q.gguf": good})
	if o := e.download(args("qwen", "unsloth/Qwen-GGUF", commitA, "Q.gguf")); o.Err != nil {
		t.Fatal(o.Err)
	}
	p := filepath.Join(e.root, "unsloth", "Qwen-GGUF", commitA[:12], "Q.gguf")
	// The same file with a name this engine does not know, as a newer converter would write it.
	newer := bytes.Replace(good, []byte("qwen35"), []byte("qwen4x"), 1)
	if bytes.Equal(newer, good) {
		t.Fatal("the test file has no pre-tokenizer to change")
	}
	if err := os.WriteFile(p, newer, 0o644); err != nil {
		t.Fatal(err)
	}
	_, lerr := e.m.Resolve("qwen")
	if lerr == nil || lerr.Code != protocol.ErrUnsupported || lerr.Field != "pre_tokenizer" {
		t.Fatalf("got %+v", lerr)
	}
	if e.state("qwen") != StateReady || len(e.m.hashed) != 0 {
		t.Fatalf("the refusal changed the model: state %q, %d hashed", e.state("qwen"), len(e.m.hashed))
	}
	if b, _ := os.ReadFile(p); !bytes.Equal(b, newer) {
		t.Fatal("the file on disk was changed")
	}
	if err := os.WriteFile(p, good, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, lerr := e.m.Resolve("qwen"); lerr != nil {
		t.Fatal(lerr)
	}
}
