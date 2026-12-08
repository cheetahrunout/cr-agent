//go:build !windows

package store

import (
	"os"
	"path/filepath"
	"testing"
)

// On Linux (the container) a secret is a file of mode 0600; one others can read is refused until it is private again.
func TestSecretFileIsPrivate(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteSecret(SecretMachineKey, []byte(testKey)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir(), "state", SecretMachineKey+".bin")
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v", fi.Mode().Perm(), err)
	}
	if di, _ := os.Stat(filepath.Dir(path)); di.Mode().Perm() != 0o700 {
		t.Fatalf("state folder mode %v", di.Mode().Perm())
	}
	if k, err := s.MachineKey(); err != nil || k != testKey {
		t.Fatalf("read back: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.MachineKey(); err == nil {
		t.Fatal("a secret others can read was used")
	}
	if err := s.WriteSecret(SecretHFToken, nil); err == nil {
		t.Fatal("an empty secret was written")
	}
}
