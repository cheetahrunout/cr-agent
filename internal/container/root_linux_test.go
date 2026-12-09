//go:build linux

package container

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// These run as root in a Linux container (the Go image, as the container work's other Linux tests): giving folders to the
// services' user can only be shown by root, and the drop can be made only once, in a process of its own.

func owner(t *testing.T, p string) int {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Lstat(p, &st); err != nil {
		t.Fatal(err)
	}
	return int(st.Uid)
}

func TestGiveToService(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	root := t.TempDir()
	state := filepath.Join(root, "data")
	outside := filepath.Join(root, "outside")
	os.MkdirAll(filepath.Join(state, "logs", "old"), 0o700)
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0o600)
	os.WriteFile(filepath.Join(state, "logs", "old", "agent.log"), []byte("x"), 0o600)
	secret := filepath.Join(outside, "shadow")
	os.WriteFile(secret, []byte("x"), 0o600)
	os.Symlink(secret, filepath.Join(state, "link-out"))             // a link out of the folder
	os.Symlink(outside, filepath.Join(state, "dir-link-out"))        // a link to a folder out of it
	os.Link(secret, filepath.Join(state, "hard-link-out"))           // a hard link to a file out of it
	os.WriteFile(filepath.Join(state, "theirs"), []byte("x"), 0o600) // a file of another user stays theirs
	os.Chown(filepath.Join(state, "theirs"), 1000, 1000)

	n, err := GiveToService(state, true, ServiceUID, ServiceUID)
	if err != nil || n != 5 { // data, config.json, logs, logs/old, logs/old/agent.log
		t.Fatalf("gave %d: %v", n, err)
	}
	for _, p := range []string{"", "config.json", "logs", "logs/old", "logs/old/agent.log"} {
		if owner(t, filepath.Join(state, p)) != ServiceUID {
			t.Errorf("%s still root's", p)
		}
	}
	for p, want := range map[string]int{secret: 0, outside: 0, filepath.Join(state, "link-out"): 0, filepath.Join(state, "theirs"): 1000} {
		if got := owner(t, p); got != want {
			t.Errorf("%s: owner %d, want %d", p, got, want)
		}
	}
	// Again: nothing is root's any more. Without walk only the folder itself; a missing folder is no error.
	if n, err := GiveToService(state, true, ServiceUID, ServiceUID); n != 0 || err != nil {
		t.Fatalf("again: %d %v", n, err)
	}
	models := filepath.Join(root, "models")
	os.MkdirAll(filepath.Join(models, "host-owned"), 0o755)
	if n, _ := GiveToService(models, false, ServiceUID, ServiceUID); n != 1 || owner(t, filepath.Join(models, "host-owned")) != 0 {
		t.Fatal("the model folder's contents were walked")
	}
	if n, err := GiveToService(filepath.Join(root, "none"), true, ServiceUID, ServiceUID); n != 0 || err != nil {
		t.Fatalf("missing: %d %v", n, err)
	}
	// A link given as the folder itself is refused, not followed.
	os.Symlink(outside, filepath.Join(root, "link-dir"))
	if _, err := GiveToService(filepath.Join(root, "link-dir"), true, ServiceUID, ServiceUID); err == nil || owner(t, outside) != 0 {
		t.Fatalf("a link as the folder: %v", err)
	}
}

// TestDropInAChild starts this test binary again as root and has it drop; the child reports its own state.
func TestDropInAChild(t *testing.T) {
	if os.Getenv("CR_DROP_CHILD") == "1" {
		if err := Drop(ServiceUID, ServiceUID); err != nil {
			os.Stdout.WriteString("drop: " + err.Error() + "\n")
			os.Exit(3)
		}
		if err := Verify(ServiceUID, ServiceUID); err != nil {
			os.Stdout.WriteString("verify: " + err.Error() + "\n")
			os.Exit(4)
		}
		st, _ := readStatus("/proc/self/status")
		os.Stdout.WriteString("Uid=" + st["Uid"] + " Gid=" + st["Gid"] + " Groups=" + st["Groups"] + " CapInh=" + st["CapInh"] + " CapPrm=" + st["CapPrm"] +
			" CapEff=" + st["CapEff"] + " CapBnd=" + st["CapBnd"] + " CapAmb=" + st["CapAmb"] + " NoNewPrivs=" + st["NoNewPrivs"] + "\n")
		// Root's file can no longer be read, and root cannot be had back.
		if _, err := os.ReadFile(os.Getenv("CR_DROP_ROOTFILE")); err == nil {
			os.Stdout.WriteString("read a root-only file\n")
			os.Exit(5)
		}
		if err := syscall.Setuid(0); err == nil {
			os.Stdout.WriteString("became root again\n")
			os.Exit(6)
		}
		os.Exit(0)
	}
	if os.Getuid() != 0 {
		t.Skip("needs root")
	}
	rootFile := filepath.Join(t.TempDir(), "root-only")
	os.WriteFile(rootFile, []byte("x"), 0o600)
	os.Chmod(filepath.Dir(rootFile), 0o755)
	cmd := exec.Command(os.Args[0], "-test.run=^TestDropInAChild$")
	cmd.Env = append(os.Environ(), "CR_DROP_CHILD=1", "CR_DROP_ROOTFILE="+rootFile)
	out, err := cmd.CombinedOutput()
	t.Logf("child: %s", strings.TrimSpace(string(out)))
	if err != nil || !strings.Contains(string(out), "CapEff=0000000000000000") || !strings.Contains(string(out), "NoNewPrivs=1") ||
		!strings.Contains(string(out), "Uid=65532 65532 65532 65532") {
		t.Fatalf("child: %v", err)
	}
}
