package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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
	if err := cmdImageRecord(append([]string{"-version", "0.2.9", "-digest", testDigest, "-out", first}, testProgs(t)...)); err != nil {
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
	cmdImageRecord(append([]string{"-version", "0.3.0", "-digest", "sha256:" + strings.Repeat("3", 64), "-out", second}, testProgs(t)...))
	r, err = signImage(imageSignOptions{Dir: second, Prev: filepath.Join(first, imagerec.File)}, key, keys)
	if err != nil || r.ReleaseSeq != 2 {
		t.Fatalf("second: %+v %v", r, err)
	}
	// The same version again, neither -first nor -prev, a tampered previous record, an untrusted key.
	again := t.TempDir()
	cmdImageRecord(append([]string{"-version", "0.3.0", "-digest", "sha256:" + strings.Repeat("4", 64), "-out", again}, testProgs(t)...))
	if _, err := signImage(imageSignOptions{Dir: again, Prev: filepath.Join(second, imagerec.File)}, key, keys); err == nil {
		t.Error("the same version signed twice")
	}
	if _, err := signImage(imageSignOptions{Dir: again}, key, keys); err == nil {
		t.Error("signed without the previous record")
	}
	raw, _ := os.ReadFile(filepath.Join(second, imagerec.File))
	os.WriteFile(filepath.Join(second, imagerec.File), bytes.Replace(raw, []byte(`"release_seq": 2`), []byte(`"release_seq": 900`), 1), 0o644)
	third := t.TempDir()
	cmdImageRecord(append([]string{"-version", "0.3.1", "-digest", "sha256:" + strings.Repeat("5", 64), "-out", third}, testProgs(t)...))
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
		if err := cmdImageRecord(append(args, testProgs(t)...)); err == nil {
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

// testProgs writes two stand-in programs and returns the image-record flags that name them.
func testProgs(t *testing.T) []string {
	dir := t.TempDir()
	a, e := filepath.Join(dir, "cragent"), filepath.Join(dir, "crengine")
	os.WriteFile(a, []byte("the agent"), 0o755)
	os.WriteFile(e, []byte("the runner"), 0o755)
	return []string{"-cragent", a, "-crengine", e}
}

// image-record hashes the two programs into files (protocol 1.3 draft); sign-image refuses a record without them, and
// verify-image checks the programs when given.
func TestImageRecordFiles(t *testing.T) {
	key := sign.ThrowawayKey()
	keys := reltest.Trusting(key)
	dir := t.TempDir()
	progs := testProgs(t)
	if err := cmdImageRecord(append([]string{"-version", "0.2.10", "-digest", testDigest, "-out", dir}, progs...)); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, imagerec.File))
	r, err := imagerec.Parse(raw)
	// sha256("the agent") and sha256("the runner")
	if err != nil || len(r.Files) != 2 || r.Files[0].Path != "/usr/local/bin/cragent" || r.Files[1].Path != "/usr/local/bin/crengine" ||
		r.Files[0].SHA256 != sha("the agent") || r.Files[1].SHA256 != sha("the runner") {
		t.Fatalf("record %s %v", raw, err)
	}
	if _, err := signImage(imageSignOptions{Dir: dir, First: true}, key, keys); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyImage(dir, testDigest, keys, progs[1], progs[3]); err != nil {
		t.Fatalf("the same programs: %v", err)
	}
	other := filepath.Join(t.TempDir(), "cragent")
	os.WriteFile(other, []byte("another agent"), 0o755)
	if _, err := verifyImage(dir, testDigest, keys, other, progs[3]); err == nil {
		t.Fatal("another program verified")
	}
	// No programs: image-record refuses; a record without files (0.2.9's) is not signed.
	if err := cmdImageRecord([]string{"-version", "0.2.10", "-digest", testDigest, "-out", t.TempDir()}); err == nil {
		t.Fatal("a record without its programs written")
	}
	old := t.TempDir()
	r.Files = nil
	os.WriteFile(filepath.Join(old, imagerec.File), imagerec.Marshal(r), 0o644)
	if _, err := signImage(imageSignOptions{Dir: old, First: true}, key, keys); err == nil {
		t.Fatal("a record without files signed")
	}
}

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
