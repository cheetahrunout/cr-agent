package imagerec

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/release"
	"github.com/cheetahrunout/cr-agent/internal/sign"
	"github.com/cheetahrunout/cr-agent/internal/trust"
)

const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func sample() *Record {
	return &Record{Kind: Kind, Version: "0.2.9", ReleaseSeq: 3, Platform: Platform, Image: Image, Digest: digest, Protocol: "1.1",
		Engines: []Engine{{ID: "llama", Tag: "b13056", SHA256: []string{
			"b89d95db93127128f8b74ce5fa1f7a3fcbe0b2386e8e1e3cb844fc76c0b00a20",
			"3641ea2a54ab27b5b05be83ced35baaea0b89357564e0d9820dfe6a4a14153fb"}}}}
}

func keys(k *sign.Key) []trust.Key {
	return []trust.Key{{ID: k.ID, Public: k.Public, Status: "current"}}
}

func TestSignVerify(t *testing.T) {
	key := sign.ThrowawayKey()
	raw := Marshal(sample())
	sig, err := Sign(raw, key)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(sig, []byte("trusted comment: product=cr-agent-image version=0.2.9 release_seq=3")) {
		t.Fatalf("signature: %s", sig)
	}
	r, err := Verify(raw, sig, keys(key))
	if err != nil || r.Digest != digest || r.ReleaseSeq != 3 {
		t.Fatalf("verify: %+v %v", r, err)
	}
	// A changed byte, another key, an untrusted key.
	bad := bytes.Replace(raw, []byte("0123456789abcdef0123"), []byte("ffff456789abcdef0123"), 1)
	if _, err := Verify(bad, sig, keys(key)); err == nil {
		t.Error("a changed digest verified")
	}
	other, _ := sign.KeyFromSeed(bytes.Repeat([]byte{7}, 32))
	if _, err := Verify(raw, sig, keys(other)); !errors.Is(err, ErrUntrustedKey) {
		t.Errorf("untrusted key: %v", err)
	}
	// A release manifest's signature never passes for a record's: the product in the comment differs.
	msig, _ := key.Sign(raw, "product=cr-agent version=0.2.9 release_seq=3")
	if _, err := Verify(raw, msig, keys(key)); !errors.Is(err, ErrMismatch) {
		t.Errorf("manifest comment accepted: %v", err)
	}
	// And a record's signature is no manifest's.
	if _, err := release.Verify(raw, sig, keys(key)); err == nil {
		t.Error("the record verified as a release manifest")
	}
	// A comment whose sequence differs from the record's.
	wsig, _ := key.Sign(raw, "product=cr-agent-image version=0.2.9 release_seq=4")
	if _, err := Verify(raw, wsig, keys(key)); !errors.Is(err, ErrMismatch) {
		t.Errorf("wrong sequence accepted: %v", err)
	}
}

func TestParseRefuses(t *testing.T) {
	good := string(Marshal(sample()))
	if _, err := Parse([]byte(good)); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]string{
		"another image":    strings.Replace(good, Image, "ghcr.io/someone/cr-agent", 1),
		"a tag":            strings.Replace(good, digest, "latest", 1),
		"another platform": strings.Replace(good, `"linux-amd64"`, `"windows-amd64"`, 1),
		"another kind":     strings.Replace(good, `"cr-agent-image"`, `"cr-agent"`, 1),
		"an unknown field": strings.Replace(good, `"kind"`, `"extra": 1, "kind"`, 1),
		"trailing data":    good + "{}",
		"sequence 0":       strings.Replace(good, `"release_seq": 3`, `"release_seq": 0`, 1),
		"a short hash":     strings.Replace(good, "b89d95db93127128f8b74ce5fa1f7a3fcbe0b2386e8e1e3cb844fc76c0b00a20", "b89d", 1),
		"another engine":   strings.Replace(good, `"llama"`, `"vllm"`, 1),
	} {
		if bad == good {
			t.Fatalf("%s: edit did not apply", name)
		}
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// The record's fields are exactly the draft's: kind, version, release_seq, platform, image, digest, engines, protocol.
func TestShapeIsTheDraft(t *testing.T) {
	want := `{
  "kind": "cr-agent-image",
  "version": "0.2.9",
  "release_seq": 3,
  "platform": "linux-amd64",
  "image": "ghcr.io/cheetahrunout/cr-agent",
  "digest": "` + digest + `",
  "engines": [
    {
      "id": "llama",
      "tag": "b13056",
      "sha256": [
        "b89d95db93127128f8b74ce5fa1f7a3fcbe0b2386e8e1e3cb844fc76c0b00a20",
        "3641ea2a54ab27b5b05be83ced35baaea0b89357564e0d9820dfe6a4a14153fb"
      ]
    }
  ],
  "protocol": "1.1"
}
`
	if got := string(Marshal(sample())); got != want {
		t.Fatalf("got\n%s", got)
	}
	c := CommandsToPull(sample())
	if c[0] != "docker compose pull" || c[1] != "docker compose up -d" || EnvLine(sample()) != "CR_IMAGE_DIGEST="+digest {
		t.Fatalf("commands %v", c)
	}
}

// files (protocol 1.3 draft): 1..8 entries, each an absolute path of at most 128 characters and a 64-hex SHA-256; a record
// without them (0.2.9's) stays valid, and they are signed with the rest.
func TestFiles(t *testing.T) {
	h := strings.Repeat("ab", 32)
	ok := func(fs []ProgramFile) error { r := sample(); r.Files = fs; return r.Validate() }
	if err := ok(nil); err != nil {
		t.Fatalf("a record without files: %v", err)
	}
	two := []ProgramFile{{Programs[0], h}, {Programs[1], h}}
	if err := ok(two); err != nil {
		t.Fatalf("two files: %v", err)
	}
	eight := []ProgramFile{}
	for i := 0; i < 8; i++ {
		eight = append(eight, ProgramFile{"/usr/local/bin/p" + string(rune('a'+i)), h})
	}
	if err := ok(eight); err != nil {
		t.Fatalf("eight files: %v", err)
	}
	long := "/" + strings.Repeat("x", 127)
	if err := ok([]ProgramFile{{long, h}}); err != nil {
		t.Fatalf("a path of 128 characters: %v", err)
	}
	for name, fs := range map[string][]ProgramFile{
		"none":           {},
		"nine":           append(append([]ProgramFile{}, eight...), ProgramFile{"/x", h}),
		"relative":       {{"usr/local/bin/cragent", h}},
		"129 characters": {{long + "x", h}},
		"not clean":      {{"/usr/local/../bin/cragent", h}},
		"a backslash":    {{`/usr\bin`, h}},
		"short hash":     {{Programs[0], "abc"}},
		"upper hex":      {{Programs[0], strings.ToUpper(h)}},
		"twice":          {{Programs[0], h}, {Programs[0], h}},
	} {
		if err := ok(fs); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// Signed, parsed strictly and read back.
	key := sign.ThrowawayKey()
	r := sample()
	r.Files = two
	raw := Marshal(r)
	sig, _ := Sign(raw, key)
	got, err := Verify(raw, sig, keys(key))
	if err != nil || got.FileOf(Programs[1]) != h || got.FileOf("/bin/sh") != "" {
		t.Fatalf("verify: %+v %v", got, err)
	}
	if _, err := Parse(bytes.Replace(raw, []byte(`"files": [`), []byte(`"files": [], "x": [`), 1)); err == nil {
		t.Fatal("an unknown field accepted")
	}
}
