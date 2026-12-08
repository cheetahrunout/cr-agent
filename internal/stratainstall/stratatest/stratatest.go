// Package stratatest makes a small Strata release for tests: a Control zip, an engine tar.gz, a lock that pins them (put
// in place of the compiled one for the test), and the agent's asset holding both.
package stratatest

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// Control and Engine are the files of the small release.
var (
	Control = map[string]string{"python/python.exe": "py", "serve/server.py": "srv", "tools/strata_tokenizer.py": "tok"}
	Engine  = map[string]string{"strata-q4-lite.exe": "eng", "licenses/x.txt": "lic"}
)

// Release puts a lock for the small release in place for the test, after tamper changed its JSON, and returns the asset's
// name and bytes.
func Release(t *testing.T, tamper func(lock map[string]any)) (name string, asset []byte) {
	t.Helper()
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	for n, c := range Control {
		w, _ := zw.Create(n)
		w.Write([]byte(c))
	}
	zw.Close()
	var tb bytes.Buffer
	gz := gzip.NewWriter(&tb)
	tw := tar.NewWriter(gz)
	for n, c := range Engine {
		tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(c)), Typeflag: tar.TypeReg})
		tw.Write([]byte(c))
	}
	tw.Close()
	gz.Close()
	var files []map[string]any
	for n, c := range Control {
		files = append(files, map[string]any{"path": "control/" + n, "size": len(c), "sha256": sum([]byte(c))})
	}
	for n, c := range Engine {
		files = append(files, map[string]any{"path": "components/shapes/q4_lite/engine/t/" + n, "size": len(c), "sha256": sum([]byte(c))})
	}
	_, here, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(here), "..", "..", "..", "strata.lock"))
	if err != nil {
		t.Fatal(err)
	}
	var lock map[string]any
	if err := json.Unmarshal(raw, &lock); err != nil {
		t.Fatal(err)
	}
	lock["archives"] = []map[string]any{
		{"name": "c.zip", "size": zb.Len(), "sha256": sum(zb.Bytes()), "into": "control"},
		{"name": "e.tar.gz", "size": tb.Len(), "sha256": sum(tb.Bytes()), "into": "components/shapes/q4_lite/engine/t"},
	}
	lock["files"] = files
	if tamper != nil {
		tamper(lock)
	}
	b, _ := json.Marshal(lock)
	l, err := stratalock.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stratalock.SwapForTest(l))
	var ab bytes.Buffer
	aw := zip.NewWriter(&ab)
	for _, x := range []struct {
		n string
		b []byte
	}{{"c.zip", zb.Bytes()}, {"e.tar.gz", tb.Bytes()}} {
		w, _ := aw.CreateHeader(&zip.FileHeader{Name: x.n, Method: zip.Store})
		w.Write(x.b)
	}
	aw.Close()
	return l.Asset, ab.Bytes()
}
