package updater

// The container's update check (ruling B86, decision 5). A container never updates itself: its host pulls a new image. The
// running agent fetches the signed image record from the same place releases come from (the fixed GitHub prefix; the hub
// sends nothing of it), verifies it with its compiled-in release key, and says what it found in hello and in `cragent
// status`, with the digest to pull and the two commands. Checked at start and once a day. Whether the running image is a
// signed one it judges by hashing its own two programs at start and comparing them with the files of the signed record of
// its version (protocol 1.3 draft, section 4), so the host names no digest.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/imagerec"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/trust"
)

// ImageConfig configures the check.
type ImageConfig struct {
	Base    string // the release download prefix; "" = release.DownloadPrefix (a debug build may name a local stand-in)
	Keys    []trust.Key
	Version string // this agent's version
	// Digest is the image the host's compose file names (CR_IMAGE_DIGEST), optional since 0.2.10: the agent judges a signed
	// image by its own programs (Hashes) against the files of the signed record of its version. The digest is still read,
	// for a record without files (0.2.9's) and for the status.
	Digest string
	// Hashes are the SHA-256 of the image's programs as this container has them (ProgramHashes, at start). nil: hashed now.
	Hashes    map[string]string
	StatePath string // where the last verified records are kept, re-verified at every read
	Log       *slog.Logger
	Transport http.RoundTripper // tests
}

// maxImageSeqStep bounds how far an image record's release_seq may move in one step, as for releases (ruling B20). Image
// records have a sequence of their own.
const maxImageSeqStep = 1000

// ImageChecker runs the check and remembers what it verified.
type ImageChecker struct {
	cfg ImageConfig
	f   *fetcher

	hashes map[string]string // the programs as this container has them

	mu      sync.Mutex
	own     *imagerec.Record // the record for this agent's own version
	latest  *imagerec.Record // the newest record seen as "latest"
	last    time.Time
	lastErr string
}

// imageState is what is kept between starts: the signed bytes, verified again when read.
type imageState struct {
	OwnRaw, OwnSig       []byte `json:",omitempty"`
	LatestRaw, LatestSig []byte `json:",omitempty"`
}

// NewImageChecker makes a checker. A digest that is not sha256:<64 hex> is dropped (and said so in the log).
func NewImageChecker(cfg ImageConfig) (*ImageChecker, error) {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Digest != "" && !imagerec.ValidDigest(cfg.Digest) {
		cfg.Log.Warn("CR_IMAGE_DIGEST is not sha256:<64 hex>; the image is reported without a digest")
		cfg.Digest = ""
	}
	f, err := newFetcher(cfg.Base, cfg.Transport)
	if err != nil {
		return nil, err
	}
	if cfg.Hashes == nil {
		cfg.Hashes = ProgramHashes()
	}
	c := &ImageChecker{cfg: cfg, f: f, hashes: cfg.Hashes}
	c.load()
	return c, nil
}

func (c *ImageChecker) load() {
	if c.cfg.StatePath == "" {
		return
	}
	b, err := os.ReadFile(c.cfg.StatePath)
	if err != nil {
		return
	}
	var st imageState
	if json.Unmarshal(b, &st) != nil {
		return
	}
	if r, err := c.verify(st.OwnRaw, st.OwnSig); err == nil && r.Version == c.cfg.Version {
		c.own = r
	}
	if r, err := c.verify(st.LatestRaw, st.LatestSig); err == nil {
		c.latest = r
	}
}

func (c *ImageChecker) save(st imageState) {
	if c.cfg.StatePath == "" {
		return
	}
	b, _ := json.Marshal(st)
	tmp := c.cfg.StatePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		_ = os.Rename(tmp, c.cfg.StatePath)
	}
}

func (c *ImageChecker) verify(raw, sig []byte) (*imagerec.Record, error) {
	if len(raw) == 0 || len(sig) == 0 {
		return nil, errors.New("nothing kept")
	}
	return imagerec.Verify(raw, sig, c.cfg.Keys)
}

// fetchVerified fetches a record and its signature (the outgoing key's during a rotation, ruling B20) and verifies them.
func (c *ImageChecker) fetchVerified(ctx context.Context, get func(name string, max int64) ([]byte, error)) (*imagerec.Record, []byte, []byte, error) {
	raw, err := get(imagerec.File, imagerec.MaxSize)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the image record could not be fetched: %w", err)
	}
	sig, err := get(imagerec.SigFile, 4096)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the image record's signature could not be fetched: %w", err)
	}
	r, err := imagerec.Verify(raw, sig, c.cfg.Keys)
	if errors.Is(err, imagerec.ErrUntrustedKey) {
		if old, oerr := get(imagerec.OldSigFile, 4096); oerr == nil {
			sig = old
			r, err = imagerec.Verify(raw, sig, c.cfg.Keys)
		}
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the image record was refused: %w", err)
	}
	return r, raw, sig, nil
}

// Check fetches the record of this agent's own version and the latest one, and keeps what verifies. A latest record with a
// lower release_seq than one verified before is ignored (it went back).
func (c *ImageChecker) Check(ctx context.Context) error {
	var errs []error
	own, ownRaw, ownSig, err := c.fetchVerified(ctx, func(name string, max int64) ([]byte, error) {
		return c.f.small(ctx, "v"+c.cfg.Version+"/"+name, max)
	})
	if err == nil && own.Version != c.cfg.Version {
		err = fmt.Errorf("the record of v%s names version %s", c.cfg.Version, own.Version)
	}
	if err != nil {
		errs = append(errs, fmt.Errorf("this version: %w", err))
	}
	latest, latRaw, latSig, lerr := c.fetchVerified(ctx, func(name string, max int64) ([]byte, error) {
		return c.f.latestFile(ctx, name, max)
	})
	if lerr != nil {
		errs = append(errs, fmt.Errorf("latest: %w", lerr))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st := imageState{}
	if err == nil {
		c.own, st.OwnRaw, st.OwnSig = own, ownRaw, ownSig
	}
	if lerr == nil && c.latest != nil && latest.ReleaseSeq > c.latest.ReleaseSeq+maxImageSeqStep {
		errs = append(errs, fmt.Errorf("latest: release_seq %d jumps more than %d past %d", latest.ReleaseSeq, maxImageSeqStep, c.latest.ReleaseSeq))
		lerr = errors.New("sequence jump")
	}
	if lerr == nil && (c.latest == nil || latest.ReleaseSeq >= c.latest.ReleaseSeq) {
		c.latest, st.LatestRaw, st.LatestSig = latest, latRaw, latSig
	}
	if err == nil || lerr == nil {
		// Keep what was verified before for the half that failed now.
		c.saveLocked(st)
	}
	c.last = time.Now()
	c.lastErr = ""
	if e := errors.Join(errs...); e != nil {
		c.lastErr = e.Error()
	}
	return errors.Join(errs...)
}

func (c *ImageChecker) saveLocked(st imageState) {
	old := imageState{}
	if c.cfg.StatePath != "" {
		if b, err := os.ReadFile(c.cfg.StatePath); err == nil {
			_ = json.Unmarshal(b, &old)
		}
	}
	if st.OwnRaw == nil {
		st.OwnRaw, st.OwnSig = old.OwnRaw, old.OwnSig
	}
	if st.LatestRaw == nil {
		st.LatestRaw, st.LatestSig = old.LatestRaw, old.LatestSig
	}
	c.save(st)
}

// Loop checks at start and then once a day, with up to an hour of jitter so hosts do not all ask at one moment.
func (c *ImageChecker) Loop(ctx context.Context, changed func()) {
	for {
		cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err := c.Check(cctx)
		cancel()
		if err != nil {
			c.cfg.Log.Info("the image record check found nothing usable", "err", err.Error())
		} else {
			c.cfg.Log.Info("image record checked", "verified", c.Hello() != nil && c.Hello().Verified)
		}
		if changed != nil {
			changed()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(24*time.Hour + time.Duration(rand.Int64N(int64(time.Hour)))):
		}
	}
}

// signedLocked judges whether this agent runs a signed image (protocol 1.3 draft, section 4): the record of its own version
// names its programs, and each hashes as this agent found them at start. A record without files (0.2.9's) is judged by the
// digest the host named, CR_IMAGE_DIGEST, as before. why says what is missing when it is not. The caller holds c.mu.
func (c *ImageChecker) signedLocked() (bool, string) {
	switch {
	case c.own == nil:
		return false, "no signed image record of version " + c.cfg.Version + " has been found"
	case len(c.own.Files) == 0 && c.cfg.Digest != "" && c.own.Digest == c.cfg.Digest:
		return true, ""
	case len(c.own.Files) == 0:
		return false, "the signed record of version " + c.cfg.Version + " names no programs to compare"
	case c.own.FileOf(imagerec.Programs[0]) == "":
		return false, "the signed record of version " + c.cfg.Version + " does not name this agent's program"
	}
	for _, f := range c.own.Files {
		got, ok := c.hashes[f.Path]
		if !ok {
			return false, f.Path + " could not be read, or is not a program this agent compares"
		}
		if got != f.SHA256 {
			return false, f.Path + " is not the program the signed record of version " + c.cfg.Version + " names"
		}
	}
	return true, ""
}

// Hello is hello.image: in a container always, with the record's digest only when the image is a signed one.
func (c *ImageChecker) Hello() *protocol.ImageInfo {
	c.mu.Lock()
	defer c.mu.Unlock()
	info := &protocol.ImageInfo{Version: c.cfg.Version}
	if ok, _ := c.signedLocked(); ok {
		info.Digest, info.Version, info.Verified = c.own.Digest, c.own.Version, true
	}
	return info
}

// ImageStatus is what `cragent status` says of the image.
type ImageStatus struct {
	Digest    string           // what the compose file names (CR_IMAGE_DIGEST), "" when not set
	Verified  bool             // a signed image: its programs match the signed record of this version
	Why       string           // when not: why not
	Own       *imagerec.Record // the verified record of this version
	Latest    *imagerec.Record // the verified latest record
	Newer     bool             // Latest is a newer image than the one running: pull it
	EnvLine   string           // the .env line that pins Latest, when Newer (for a compose file pinned by digest)
	Commands  [2]string        // the two commands to pull Latest, when Newer
	Checked   time.Time        // the last check
	LastError string           // what the last check could not do
}

// Status is the check's state for the local status command.
func (c *ImageChecker) Status() ImageStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := ImageStatus{Digest: c.cfg.Digest, Own: c.own, Latest: c.latest, Checked: c.last, LastError: c.lastErr}
	s.Verified, s.Why = c.signedLocked()
	running := c.cfg.Digest
	if s.Verified {
		running = c.own.Digest
	}
	if c.latest != nil && c.latest.Digest != running && (c.own == nil || c.latest.ReleaseSeq > c.own.ReleaseSeq) &&
		semverLess(c.cfg.Version, c.latest.Version) {
		s.Newer = true
		s.EnvLine, s.Commands = imagerec.EnvLine(c.latest), imagerec.CommandsToPull(c.latest)
	}
	return s
}

// ProgramHashes hashes the image's programs (imagerec.Programs) as they are in this container: what the agent compares with
// the signed record. A program that cannot be read is left out.
func ProgramHashes() map[string]string {
	out := map[string]string{}
	for _, p := range imagerec.Programs {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		f.Close()
		if err == nil {
			out[p] = hex.EncodeToString(h.Sum(nil))
		}
	}
	return out
}

// ImageStatePath is where the checker keeps its records in the state folder.
func ImageStatePath(stateDir string) string { return filepath.Join(stateDir, "image-records.json") }
