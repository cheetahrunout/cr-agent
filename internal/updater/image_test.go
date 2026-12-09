package updater

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/imagerec"
	"github.com/cheetahrunout/cr-agent/internal/sign"
	"github.com/cheetahrunout/cr-agent/internal/trust"
	"github.com/cheetahrunout/cr-agent/internal/updater/relsrv"
)

func digestOf(c byte) string { return "sha256:" + strings.Repeat(string(c), 64) }

func publishImage(t *testing.T, dir, version string, seq int64, digest string, key *sign.Key) {
	t.Helper()
	r := &imagerec.Record{Kind: imagerec.Kind, Version: version, ReleaseSeq: seq, Platform: imagerec.Platform, Image: imagerec.Image,
		Digest: digest, Protocol: "1.1", Engines: []imagerec.Engine{{ID: "llama", Tag: "b13056", SHA256: []string{strings.Repeat("a", 64)}}}}
	raw := imagerec.Marshal(r)
	sig, err := imagerec.Sign(raw, key)
	if err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(dir, "v"+version)
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, imagerec.File), raw, 0o644)
	os.WriteFile(filepath.Join(d, imagerec.SigFile), sig, 0o644)
}

func TestImageCheck(t *testing.T) {
	key := sign.ThrowawayKey()
	keys := []trust.Key{{ID: key.ID, Public: key.Public, Status: "current"}}
	dir := t.TempDir()
	srv := relsrv.New(dir)
	defer srv.Close()
	state := filepath.Join(t.TempDir(), "image-records.json")
	running := digestOf('a')
	publishImage(t, dir, "0.2.9", 5, running, key)
	srv.Latest = "0.2.9"

	c, err := NewImageChecker(ImageConfig{Keys: keys, Version: "0.2.9", Digest: running, StatePath: state, Transport: srv.Transport()})
	if err != nil {
		t.Fatal(err)
	}
	if h := c.Hello(); h == nil || h.Verified || h.Digest != "" {
		t.Fatalf("before a check: %+v", h)
	}
	if err := c.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if h := c.Hello(); !h.Verified || h.Version != "0.2.9" {
		t.Fatalf("after: %+v", h)
	}
	if s := c.Status(); !s.Verified || s.Newer {
		t.Fatalf("status: %+v", s)
	}
	// Every URL was the fixed prefix: the record of this version and the latest one.
	if srv.Count("/v0.2.9/image.json") < 2 || srv.Count("/latest/download/image.json") != 2 {
		t.Fatalf("requests %v", srv.Requests())
	}

	// A newer image is published: status says to pull it, with its digest from the verified record and the two commands.
	newer := digestOf('b')
	publishImage(t, dir, "0.3.0", 6, newer, key)
	srv.Latest = "0.3.0"
	c.Check(context.Background())
	s := c.Status()
	if !s.Newer || s.Latest.Digest != newer || s.EnvLine != "CR_IMAGE_DIGEST="+newer || s.Commands[0] != "docker compose pull" {
		t.Fatalf("newer: %+v", s)
	}

	// Kept across a restart, verified again on reading.
	c2, _ := NewImageChecker(ImageConfig{Keys: keys, Version: "0.2.9", Digest: running, StatePath: state, Transport: srv.Transport()})
	if h := c2.Hello(); !h.Verified {
		t.Fatalf("not kept: %+v", h)
	}
	if !c2.Status().Newer {
		t.Fatal("latest not kept")
	}
	// A kept file changed by hand is not believed.
	b, _ := os.ReadFile(state)
	os.WriteFile(state, []byte(strings.ReplaceAll(string(b), "a", "b")), 0o600)
	c3, _ := NewImageChecker(ImageConfig{Keys: keys, Version: "0.2.9", Digest: running, StatePath: state, Transport: srv.Transport()})
	if c3.Hello().Verified {
		t.Fatal("a changed state file was believed")
	}

	// "Latest" going back to an older record is ignored.
	srv.Latest = "0.2.9"
	c.Check(context.Background())
	if got := c.Status().Latest.Version; got != "0.3.0" {
		t.Fatalf("latest went back to %s", got)
	}

	// A digest the compose file names that no signed record names is not verified.
	c4, _ := NewImageChecker(ImageConfig{Keys: keys, Version: "0.2.9", Digest: digestOf('c'), Transport: srv.Transport()})
	c4.Check(context.Background())
	if c4.Hello().Verified {
		t.Fatal("an unsigned digest was verified")
	}
	// A digest that is no digest is dropped: hello still says what runs, not verified.
	c5, _ := NewImageChecker(ImageConfig{Keys: keys, Version: "0.2.9", Digest: "latest", Transport: srv.Transport()})
	if h := c5.Hello(); h == nil || h.Verified || h.Digest != "" {
		t.Fatal("a tag was reported as a digest")
	}

	// A record signed by a key this build does not trust is refused.
	other, _ := sign.KeyFromSeed([]byte(strings.Repeat("k", 32)))
	publishImage(t, dir, "0.3.1", 7, digestOf('d'), other)
	srv.Latest = "0.3.1"
	if err := c.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("untrusted latest: %v", err)
	}
	if c.Status().Latest.Version != "0.3.0" {
		t.Fatal("an untrusted record replaced a verified one")
	}
}

// From 0.2.10 the agent judges a signed image by its own programs against the record's files (protocol 1.3 draft): no
// digest from the host is needed, and hello carries the record's digest only when they match.
func TestImageSignedByItsPrograms(t *testing.T) {
	key := sign.ThrowawayKey()
	keys := []trust.Key{{ID: key.ID, Public: key.Public, Status: "current"}}
	dir := t.TempDir()
	srv := relsrv.New(dir)
	defer srv.Close()
	agentSum, engineSum := strings.Repeat("1", 64), strings.Repeat("2", 64)
	publish := func(version string, seq int64, files []imagerec.ProgramFile) {
		r := &imagerec.Record{Kind: imagerec.Kind, Version: version, ReleaseSeq: seq, Platform: imagerec.Platform, Image: imagerec.Image,
			Digest: digestOf('e'), Protocol: "1.1", Engines: []imagerec.Engine{{ID: "llama", Tag: "b13056", SHA256: []string{strings.Repeat("a", 64)}}},
			Files: files}
		raw := imagerec.Marshal(r)
		sig, _ := imagerec.Sign(raw, key)
		d := filepath.Join(dir, "v"+version)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, imagerec.File), raw, 0o644)
		os.WriteFile(filepath.Join(d, imagerec.SigFile), sig, 0o644)
	}
	both := []imagerec.ProgramFile{{Path: imagerec.Programs[0], SHA256: agentSum}, {Path: imagerec.Programs[1], SHA256: engineSum}}
	publish("0.2.10", 8, both)
	srv.Latest = "0.2.10"
	check := func(hashes map[string]string, digest string) (*ImageChecker, ImageStatus) {
		c, err := NewImageChecker(ImageConfig{Keys: keys, Version: "0.2.10", Digest: digest, Hashes: hashes, Transport: srv.Transport()})
		if err != nil {
			t.Fatal(err)
		}
		c.Check(context.Background())
		return c, c.Status()
	}
	ours := map[string]string{imagerec.Programs[0]: agentSum, imagerec.Programs[1]: engineSum}
	c, s := check(ours, "")
	if h := c.Hello(); !h.Verified || h.Digest != digestOf('e') || h.Version != "0.2.10" || !s.Verified || s.Why != "" {
		t.Fatalf("matching programs: %+v %+v", h, s)
	}
	// One program differs, or cannot be read: not a signed image, and no digest in hello.
	for name, hashes := range map[string]map[string]string{
		"agent differs":  {imagerec.Programs[0]: strings.Repeat("3", 64), imagerec.Programs[1]: engineSum},
		"runner differs": {imagerec.Programs[0]: agentSum, imagerec.Programs[1]: strings.Repeat("3", 64)},
		"runner missing": {imagerec.Programs[0]: agentSum},
	} {
		c, s := check(hashes, "")
		if h := c.Hello(); h.Verified || h.Digest != "" || s.Verified || s.Why == "" {
			t.Errorf("%s: %+v %+v", name, h, s)
		}
	}
	// CR_IMAGE_DIGEST does not make a mismatch signed.
	if c, _ := check(map[string]string{}, digestOf('e')); c.Hello().Verified {
		t.Error("the host's digest made unmatched programs signed")
	}
	// No record of this version at all.
	c, err := NewImageChecker(ImageConfig{Keys: keys, Version: "0.2.11", Hashes: ours, Transport: srv.Transport()})
	if err != nil {
		t.Fatal(err)
	}
	c.Check(context.Background())
	if h := c.Hello(); h.Verified || h.Digest != "" || h.Version != "0.2.11" {
		t.Errorf("no record: %+v", h)
	}
	// A record whose files leave out the agent itself is not enough.
	publish("0.2.12", 9, both[1:])
	c, _ = NewImageChecker(ImageConfig{Keys: keys, Version: "0.2.12", Hashes: ours, Transport: srv.Transport()})
	c.Check(context.Background())
	if c.Hello().Verified {
		t.Error("a record without the agent's program matched")
	}
}
