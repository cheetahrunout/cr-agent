package stratainstall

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
	"strings"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// fakeRelease makes a Control zip and an engine tar.gz, a lock that pins them, and the agent's asset holding both.
func fakeRelease(t *testing.T, control, engine map[string]string, tamper func(lock map[string]any)) (asset string) {
	t.Helper()
	dir := t.TempDir()
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	for n, c := range control {
		w, _ := zw.Create(n)
		w.Write([]byte(c))
	}
	zw.Close()
	var tb bytes.Buffer
	gz := gzip.NewWriter(&tb)
	tw := tar.NewWriter(gz)
	for n, c := range engine {
		tw.WriteHeader(&tar.Header{Name: n, Mode: 0o644, Size: int64(len(c)), Typeflag: tar.TypeReg})
		tw.Write([]byte(c))
	}
	tw.Close()
	gz.Close()
	var files []map[string]any
	for n, c := range control {
		files = append(files, map[string]any{"path": "control/" + n, "size": len(c), "sha256": sum([]byte(c))})
	}
	for n, c := range engine {
		files = append(files, map[string]any{"path": "components/shapes/q4_lite/engine/t/" + n, "size": len(c), "sha256": sum([]byte(c))})
	}
	var lock map[string]any
	if err := json.Unmarshal(cragentLock(t), &lock); err != nil {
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
	asset = filepath.Join(dir, l.Asset)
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
	if err := os.WriteFile(asset, ab.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return asset
}

func cragentLock(t *testing.T) []byte {
	b, err := os.ReadFile(filepath.Join("..", "..", "strata.lock"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var control = map[string]string{"python/python.exe": "py", "serve/server.py": "srv", "tools/strata_tokenizer.py": "tok"}
var engine = map[string]string{"strata-q4-lite.exe": "eng", "licenses/x.txt": "lic"}

func TestInstallFromTheAsset(t *testing.T) {
	asset := fakeRelease(t, control, engine, nil)
	root := t.TempDir()
	dir := filepath.Join(root, "strata", "0.2.29")
	os.MkdirAll(filepath.Dir(dir), 0o755)
	if err := Install(asset, root, dir); err != nil {
		t.Fatal(err)
	}
	if !Installed(dir) {
		t.Fatal("no marker")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "components", "shapes", "q4_lite", "engine", "t", "strata-q4-lite.exe")); string(b) != "eng" {
		t.Fatalf("engine: %q", b)
	}
	if err := Verify(dir); err != nil {
		t.Fatal(err)
	}
	if err := Install(asset, root, dir); err == nil {
		t.Fatal("installed twice over itself")
	}
}

// A file the lock does not list, a file whose bytes differ, an asset that holds something else: nothing is installed.
func TestInstallRefusesWhatTheLockDoesNotList(t *testing.T) {
	for name, c := range map[string]func(lock map[string]any){
		"extra file": func(lock map[string]any) {
			files := lock["files"].([]map[string]any)
			lock["files"] = files[1:] // the archive holds a file the lock no longer lists
		},
		"hash": func(lock map[string]any) {
			files := lock["files"].([]map[string]any)
			files[0]["sha256"] = strings.Repeat("0", 64)
		},
		"archive": func(lock map[string]any) {
			a := lock["archives"].([]map[string]any)
			a[0]["sha256"] = strings.Repeat("1", 64)
		},
	} {
		t.Run(name, func(t *testing.T) {
			asset := fakeRelease(t, control, engine, c)
			root := t.TempDir()
			dir := filepath.Join(root, "strata", "0.2.29")
			os.MkdirAll(filepath.Dir(dir), 0o755)
			if err := Install(asset, root, dir); err == nil {
				t.Fatal("installed")
			} else {
				t.Logf("refused: %v", err)
			}
			if _, err := os.Stat(dir); err == nil {
				t.Fatal("a folder was left")
			}
			ents, _ := os.ReadDir(filepath.Dir(dir))
			if len(ents) != 0 {
				t.Fatalf("a staging folder was left: %v", ents)
			}
		})
	}
}

// A file changed after the install is found before it runs.
func TestVerifyFindsAChangedFile(t *testing.T) {
	asset := fakeRelease(t, control, engine, nil)
	root := t.TempDir()
	dir := filepath.Join(root, "strata", "0.2.29")
	os.MkdirAll(filepath.Dir(dir), 0o755)
	if err := Install(asset, root, dir); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "control", "serve", "server.py"), []byte("evil"), 0o644)
	if err := Verify(dir); err == nil || !strings.Contains(err.Error(), "server.py") {
		t.Fatalf("verify: %v", err)
	}
}

// TestInstallRealAsset installs the real asset (signtool pack-strata) into a folder and checks every file against the
// compiled-in lock:
//
//	CRAGENT_STRATA_ASSET=<strata-0.2.29-windows-amd64.zip> CRAGENT_STRATA_ROOT=<empty folder> go test -run TestInstallRealAsset ./internal/stratainstall
func TestInstallRealAsset(t *testing.T) {
	asset, root := os.Getenv("CRAGENT_STRATA_ASSET"), os.Getenv("CRAGENT_STRATA_ROOT")
	if asset == "" || root == "" {
		t.Skip("CRAGENT_STRATA_ASSET and CRAGENT_STRATA_ROOT not set")
	}
	dir := filepath.Join(root, "strata", stratalock.Pinned().Strata)
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Install(asset, root, dir); err != nil {
		t.Fatal(err)
	}
	if err := Verify(dir); err != nil {
		t.Fatal(err)
	}
	t.Logf("installed and verified %d files in %s", len(stratalock.Pinned().Files), dir)
}
