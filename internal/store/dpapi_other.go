//go:build !windows

package store

import (
	"errors"
	"fmt"
	"os"
)

// On other platforms there is no DPAPI. A secret is a file only its owner can read: mode 0600 in the state folder, which is
// 0700 (ruling B86, the container's state volume). It is not encrypted: whoever can read that volume holds the key. The hub's
// notice on every new connection, and its revoke after three replacements, are the defence against a copied one (§9.2).
type fileProtector struct{}

func defaultProtector() Protector { return fileProtector{} }

func (fileProtector) Protect(_ string, plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errors.New("empty secret")
	}
	return append([]byte(nil), plain...), nil
}

func (fileProtector) Unprotect(_ string, blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errors.New("empty secret file")
	}
	return append([]byte(nil), blob...), nil
}

// checkPrivate refuses a secret file others could read: one copied or changed by hand is not used until it is private again.
func checkPrivate(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("the file can be read by others (mode %04o); make it 0600", perm)
	}
	return nil
}
