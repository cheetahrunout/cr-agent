//go:build linux

package confine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfineLinux(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "out")); err != nil {
		t.Fatal(err)
	}
	if err := NoReparse(root, filepath.Join(root, "out", "x.gguf")); err == nil {
		t.Fatal("a write through a link was allowed")
	}
	if err := NoReparse(root, filepath.Join(root, "..", "x")); err == nil {
		t.Fatal("a climbing path was allowed")
	}
	if err := NoReparse(root, filepath.Join(root, "a", "b.gguf")); err != nil {
		t.Fatalf("a plain path: %v", err)
	}
	in, _ := os.Create(filepath.Join(root, "in.gguf"))
	defer in.Close()
	if err := UnderRoot(in, root); err != nil {
		t.Fatalf("a file inside: %v", err)
	}
	ex, _ := os.Create(filepath.Join(outside, "x.gguf"))
	defer ex.Close()
	if err := UnderRoot(ex, root); err == nil {
		t.Fatal("a file outside passed")
	}
	via, err := os.Open(filepath.Join(root, "out", "x.gguf")) // opened by a name inside, resolved outside
	if err != nil {
		t.Fatal(err)
	}
	defer via.Close()
	if err := UnderRoot(via, root); err == nil {
		t.Fatal("a file reached through a link passed")
	}
	if n, err := Links(in); err != nil || n != 1 {
		t.Fatalf("links %d %v", n, err)
	}
	os.Link(filepath.Join(root, "in.gguf"), filepath.Join(outside, "hard"))
	if n, _ := Links(in); n != 2 {
		t.Fatalf("a hard link not counted: %d", n)
	}
}
