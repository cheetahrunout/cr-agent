package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/imagerec"
	"github.com/cheetahrunout/cr-agent/internal/release/reltest"
	"github.com/cheetahrunout/cr-agent/internal/sign"
)

const testDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

func TestSignAndVerifyImage(t *testing.T) {
	key := sign.ThrowawayKey() // a test key, as every signing test here: never a real one
	keys := reltest.Trusting(key)
	first := t.TempDir()
	if err := cmdImageRecord([]string{"-version", "0.2.9", "-digest", testDigest, "-out", first}); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyImage(first, "", keys); err == nil {
		t.Fatal("an unsigned record verified")
	}
	r, err := signImage(imageSignOptions{Dir: first, First: true}, key, keys)
	if err != nil || r.ReleaseSeq != 1 {
		t.Fatalf("first: %+v %v", r, err)
	}
	if got, err := verifyImage(first, testDigest, keys); err != nil || got.Digest != testDigest || got.Engines[0].Tag != "b13056" {
		t.Fatalf("verify: %+v %v", got, err)
	}
	if _, err := verifyImage(first, "sha256:"+strings.Repeat("2", 64), keys); err == nil {
		t.Fatal("another digest verified")
	}

	// The next image takes the previous sequence plus one, read from the published, verified record.
	second := t.TempDir()
	cmdImageRecord([]string{"-version", "0.3.0", "-digest", "sha256:" + strings.Repeat("3", 64), "-out", second})
	r, err = signImage(imageSignOptions{Dir: second, Prev: filepath.Join(first, imagerec.File)}, key, keys)
	if err != nil || r.ReleaseSeq != 2 {
		t.Fatalf("second: %+v %v", r, err)
	}
	// The same version again, neither -first nor -prev, a tampered previous record, an untrusted key.
	again := t.TempDir()
	cmdImageRecord([]string{"-version", "0.3.0", "-digest", "sha256:" + strings.Repeat("4", 64), "-out", again})
	if _, err := signImage(imageSignOptions{Dir: again, Prev: filepath.Join(second, imagerec.File)}, key, keys); err == nil {
		t.Error("the same version signed twice")
	}
	if _, err := signImage(imageSignOptions{Dir: again}, key, keys); err == nil {
		t.Error("signed without the previous record")
	}
	raw, _ := os.ReadFile(filepath.Join(second, imagerec.File))
	os.WriteFile(filepath.Join(second, imagerec.File), bytes.Replace(raw, []byte(`"release_seq": 2`), []byte(`"release_seq": 900`), 1), 0o644)
	third := t.TempDir()
	cmdImageRecord([]string{"-version", "0.3.1", "-digest", "sha256:" + strings.Repeat("5", 64), "-out", third})
	if _, err := signImage(imageSignOptions{Dir: third, Prev: filepath.Join(second, imagerec.File)}, key, keys); err == nil {
		t.Error("a tampered previous record was used")
	}
	other, _ := sign.KeyFromSeed(bytes.Repeat([]byte{9}, 32))
	if _, err := signImage(imageSignOptions{Dir: third, First: true}, other, keys); err == nil {
		t.Error("a key outside the trust list signed")
	}
	// A record whose engine hashes are not this checkout's lock is not signed.
	raw, _ = os.ReadFile(filepath.Join(third, imagerec.File))
	os.WriteFile(filepath.Join(third, imagerec.File), bytes.Replace(raw, []byte("b89d95db"), []byte("00000000"), 1), 0o644)
	if _, err := signImage(imageSignOptions{Dir: third, First: true}, key, keys); err == nil {
		t.Error("a record with other engine hashes was signed")
	}
}

func TestImageRecordNeedsADigest(t *testing.T) {
	for _, args := range [][]string{
		{"-version", "0.2.9", "-digest", "latest", "-out", t.TempDir()},
		{"-version", "0.2.9", "-digest", "ghcr.io/cheetahrunout/cr-agent:0.2.9", "-out", t.TempDir()},
		{"-version", "v0.2.9", "-digest", testDigest, "-out", t.TempDir()},
	} {
		if err := cmdImageRecord(args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	// The image commands take the passphrase only from the console, as the rest of the tool.
	src, _ := os.ReadFile("image.go")
	for _, banned := range []string{"os.Getenv", "os.Stdin", "LookupEnv"} {
		if bytes.Contains(src, []byte(banned)) {
			t.Errorf("image.go uses %s", banned)
		}
	}
}
