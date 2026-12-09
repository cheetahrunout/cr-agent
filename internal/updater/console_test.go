package updater

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/release"
)

// The console program in bin (issue #7) is replaced by an update as the launcher is: the running one moves aside, the new
// one takes its name. An install without a bin folder gets none.
func TestReplaceConsole(t *testing.T) {
	root := t.TempDir()
	staged := filepath.Join(root, "versions", "0.2.12", "bin", "cragent.exe")
	os.MkdirAll(filepath.Dir(staged), 0o755)
	os.WriteFile(staged, []byte("new console"), 0o755)
	sum, size, _ := release.HashFile(staged)
	m := &release.Manifest{Version: "0.2.12", Files: []release.File{{Path: "versions/0.2.12/bin/cragent.exe", Size: size, SHA256: sum}}}
	u := &Updater{cfg: Config{Root: root}}
	if err := u.replaceConsole(m); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "bin")); err == nil {
		t.Fatal("a bin folder was made where the installer made none")
	}
	os.MkdirAll(filepath.Join(root, "bin"), 0o755)
	live := filepath.Join(root, "bin", "cragent.exe")
	os.WriteFile(live, []byte("old console"), 0o755)
	if err := u.replaceConsole(m); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(live); string(b) != "new console" {
		t.Fatalf("bin holds %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "bin", "cragent.old")); string(b) != "old console" {
		t.Fatalf("aside %q", b)
	}
	if err := u.replaceConsole(m); err != nil { // the same one again: nothing to do
		t.Fatal(err)
	}
	// A release without one (before 0.2.11) leaves bin as it is.
	if err := u.replaceConsole(&release.Manifest{Version: "0.2.12"}); err != nil {
		t.Fatal(err)
	}
}
