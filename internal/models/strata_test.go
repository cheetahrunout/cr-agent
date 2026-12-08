package models

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/gguf/gguftest"
	"github.com/cheetahrunout/cr-agent/internal/hf/hftest"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

const strataCommit = "be0314cb8e869650794a139c336a62af475ec561"

// strataFile is a small .strata file: the header frame, three sections inside it, one empty.
func strataFile(seed byte) []byte {
	b := make([]byte, strataHeaderFrame+4096)
	copy(b, "STRATA\x00\x01")
	binary.LittleEndian.PutUint32(b[8:], 1)
	binary.LittleEndian.PutUint16(b[14:], 3)
	for i, s := range [][2]uint64{{strataHeaderFrame, 1024}, {0, 0}, {strataHeaderFrame + 1024, 3072}} {
		e := b[0x20+i*64:]
		binary.LittleEndian.PutUint64(e, s[0])
		binary.LittleEndian.PutUint64(e[8:], s[1])
		binary.LittleEndian.PutUint32(e[48:], uint32(i))
	}
	for i := strataHeaderFrame; i < len(b); i++ {
		b[i] = seed
	}
	return b
}

// strataPack publishes a small pack on the fake Hugging Face and puts a lock that pins it in place for the test.
func strataPack(t *testing.T, e *env) map[string][]byte {
	t.Helper()
	f := gguftest.Default()
	f.DataBytes = 64 << 10
	files := map[string][]byte{
		"Tiny-Compact.strata": strataFile(1), "Tiny-PLE-Q4.gguf": gguftest.Build(f), "Tiny-MTP-ptq-1.strata": strataFile(2),
		"tokenizer/tokenizer.json": []byte(`{"model":{}}`), "tokenizer/tokenizer_config.json": []byte(`{"eos_token":"x"}`),
		"tokenizer/chat_template.jinja": []byte("{{ x }}"), "tokenizer/generation_config.json": []byte("{}"),
		"Tiny-Ultra.strata": strataFile(3),
	}
	e.srv.AddRepo("strata-engine/Tiny-Strata", strataCommit, false, files)
	raw, err := os.ReadFile(filepath.Join("..", "..", "strata.lock"))
	if err != nil {
		t.Fatal(err)
	}
	var lock map[string]any
	json.Unmarshal(raw, &lock)
	pack := lock["packs"].([]any)[0].(map[string]any)
	pack["repo"], pack["commit"] = "strata-engine/Tiny-Strata", strataCommit
	var pf []map[string]any
	for _, x := range []struct{ path, role string }{{"Tiny-Compact.strata", "model"}, {"Tiny-PLE-Q4.gguf", "ple"}, {"Tiny-MTP-ptq-1.strata", "mtp"},
		{"tokenizer/tokenizer.json", "tokenizer"}, {"tokenizer/tokenizer_config.json", "tokenizer"}, {"tokenizer/chat_template.jinja", "tokenizer"},
		{"tokenizer/generation_config.json", "tokenizer"}} {
		pf = append(pf, map[string]any{"path": x.path, "size": len(files[x.path]), "sha256": hftest.SHA256(files[x.path]), "role": x.role})
	}
	pack["files"] = pf
	b, _ := json.Marshal(lock)
	l, err := stratalock.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stratalock.SwapForTest(l))
	return files
}

func strataArgs(files ...string) *protocol.DownloadArgs {
	return &protocol.DownloadArgs{ModelID: "tiny-strata-compact", Repo: "strata-engine/Tiny-Strata", Commit: strataCommit, Files: files, Kind: protocol.KindStrata}
}

var wholePack = []string{"Tiny-Compact.strata", "Tiny-PLE-Q4.gguf", "Tiny-MTP-ptq-1.strata", "tokenizer/tokenizer.json",
	"tokenizer/tokenizer_config.json", "tokenizer/chat_template.jinja", "tokenizer/generation_config.json"}

// A pack the lock lists downloads without a prompt, every file checked against the lock and against Hugging Face's own hash
// (LFS or git's object id), and the model is reported with its pack; it then resolves for a Strata load.
func TestStrataDownload(t *testing.T) {
	e := newEnv(t)
	files := strataPack(t, e)
	o := e.download(strataArgs(wholePack...))
	if o.Err != nil {
		t.Fatal(o.Err)
	}
	if len(e.ap.asked()) != 0 || e.started.Load() != 1 {
		t.Fatalf("strata-engine for its lock's files: %d prompts, %d notices", len(e.ap.asked()), e.started.Load())
	}
	ms := e.m.Models()
	if len(ms) != 1 || ms[0].Kind != protocol.KindStrata || ms[0].Pack != "qwen4-35b-a3b-compact" || ms[0].State != StateReady {
		t.Fatalf("models %+v", ms)
	}
	sm, err := e.m.ResolveStrata("tiny-strata-compact", nil)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(sm.Model) != "Tiny-Compact.strata" || filepath.Base(sm.MTP) != "Tiny-MTP-ptq-1.strata" || filepath.Base(sm.Tokenizer) != "tokenizer" {
		t.Fatalf("resolved %+v", sm)
	}
	if _, err := e.m.Resolve("tiny-strata-compact"); err == nil || err.Code != protocol.ErrUnsupported {
		t.Fatalf("a pack resolved for llama.cpp: %v", err)
	}
	// A file changed on disk since: refused at the first load in a new process, as any model.
	p := filepath.Join(e.root, "strata-engine", "Tiny-Strata", strataCommit[:12], "tokenizer", "chat_template.jinja")
	os.WriteFile(p, []byte("{{ y }}"), 0o644)
	e.open()
	if _, err := e.m.ResolveStrata("tiny-strata-compact", nil); err == nil || err.Code != protocol.ErrHashMismatch {
		t.Fatalf("a changed file: %v", err)
	}
	_ = files
	// Delete works as for any model.
	if err := e.m.Delete("tiny-strata-compact", false); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(e.root, "strata-engine")) {
		t.Fatal("the pack's folder is left")
	}
}

// What the lock does not list is refused before anything is asked of Hugging Face; a file whose bytes differ is refused once
// it is in.
func TestStrataDownloadRefusals(t *testing.T) {
	e := newEnv(t)
	strataPack(t, e)
	calls := e.hfCalls.Load()
	for name, a := range map[string]*protocol.DownloadArgs{
		"a file not in the lock":   strataArgs(append(append([]string{}, wholePack...), "Tiny-Ultra.strata")...),
		"a pack without its table": strataArgs("Tiny-Compact.strata", "tokenizer/tokenizer.json"),
		"another commit":           {ModelID: "x", Repo: "strata-engine/Tiny-Strata", Commit: strings.Repeat("a", 40), Files: wholePack, Kind: protocol.KindStrata},
		"another repo":             {ModelID: "x", Repo: "strata-engine/Other", Commit: strataCommit, Files: wholePack, Kind: protocol.KindStrata},
	} {
		if o := e.download(a); o.Err == nil || o.Err.Code != protocol.ErrDenied {
			t.Errorf("%s: %v", name, o.Err)
		}
	}
	if e.hfCalls.Load() != calls {
		t.Fatal("Hugging Face was asked about files the lock does not list")
	}
	// The bytes on Hugging Face are not the lock's: the file is refused and nothing is kept.
	e.srv.Lock()
	e.srv.Corrupt = true
	e.srv.Unlock()
	if o := e.download(strataArgs(wholePack...)); o.Err == nil || o.Err.Code != protocol.ErrHashMismatch {
		t.Fatalf("corrupt bytes: %v", o.Err)
	}
}

// Add model files: a pack whose every file matches the lock is offered and added as one model; one file that differs and
// nothing is added.
func TestStrataImport(t *testing.T) {
	e := newEnv(t)
	files := strataPack(t, e)
	dir := filepath.Join(e.root, "mypack")
	for _, n := range wholePack {
		p := filepath.Join(dir, filepath.FromSlash(n))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, files[n], 0o644)
	}
	scan := e.m.Scan()
	var pick []Found
	for _, f := range scan.Found {
		if f.Pack != "" {
			pick = append(pick, f)
		} else if strings.Contains(f.Key, "PLE") {
			t.Fatalf("the PLE table was offered on its own: %+v", f)
		}
	}
	if len(pick) != 1 || len(pick[0].Files) != len(wholePack) {
		t.Fatalf("scan: %+v", scan)
	}
	res := e.m.Import(context.Background(), pick, nil)
	if len(res) != 1 || res[0].Err != "" {
		t.Fatalf("import: %+v", res)
	}
	sm, err := e.m.ResolveStrata(res[0].ModelID, nil)
	if err != nil || filepath.Dir(sm.Model) != dir {
		t.Fatalf("resolve: %v %+v", err, sm)
	}
	// A pack with one file that is not the lock's.
	dir2 := filepath.Join(e.root, "otherpack")
	for _, n := range wholePack {
		p := filepath.Join(dir2, filepath.FromSlash(n))
		os.MkdirAll(filepath.Dir(p), 0o755)
		b := files[n]
		if n == "tokenizer/tokenizer.json" {
			b = []byte(`{"model":[]}`) // same size, other bytes
		}
		os.WriteFile(p, b, 0o644)
	}
	pick = nil
	for _, f := range e.m.Scan().Found {
		if f.Pack != "" && f.Base == "otherpack" {
			pick = append(pick, f)
		}
	}
	if len(pick) != 1 {
		t.Fatal("the second pack was not offered")
	}
	if res := e.m.Import(context.Background(), pick, nil); len(res) != 1 || res[0].Err == "" {
		t.Fatalf("a pack with a file not the lock's was added: %+v", res)
	}
}

func TestStrataPreCheck(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "a.strata")
	os.WriteFile(good, strataFile(1), 0o644)
	if err := checkStrataFile(good); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(b []byte){
		"magic":    func(b []byte) { b[0] = 'X' },
		"sections": func(b []byte) { binary.LittleEndian.PutUint16(b[14:], 0) },
		"outside":  func(b []byte) { binary.LittleEndian.PutUint64(b[0x20+8:], 1<<40) },
		"order":    func(b []byte) { binary.LittleEndian.PutUint32(b[0x20+48:], 5) },
		"in frame": func(b []byte) { binary.LittleEndian.PutUint64(b[0x20:], 64) },
	} {
		b := strataFile(1)
		mod(b)
		p := filepath.Join(dir, name+".strata")
		os.WriteFile(p, b, 0o644)
		if err := checkStrataFile(p); err == nil {
			t.Errorf("%s: passed", name)
		}
	}
}
