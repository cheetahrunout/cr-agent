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
	if h := c.Hello(); h == nil || h.Verified || h.Digest != running {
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
	if !s.Newer || s.Latest.Digest != newer || !strings.Contains(s.Commands[0], "@"+newer) || !strings.Contains(s.Commands[1], "CR_IMAGE_DIGEST="+newer) {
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
	// No digest set: hello carries no image.
	c5, _ := NewImageChecker(ImageConfig{Keys: keys, Version: "0.2.9", Digest: "latest", Transport: srv.Transport()})
	if c5.Hello() != nil {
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
