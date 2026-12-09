// Package imagerec is the signed image record of the container (ruling B86, decisions 4 and 5): a small image.json that
// names the image by digest, signed with the release key in the same minisign form as a release manifest. It is published
// beside a release (image.json and image.json.minisig) and uploaded to the hub by an admin. The compose file pins the image
// by that digest; the running agent checks the record itself, so the digest a host is told to pull comes from the trusted
// agent and not from a hub page. Tags alone are never trusted: they can be moved.
package imagerec

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/cheetahrunout/cr-agent/internal/sign"
	"github.com/cheetahrunout/cr-agent/internal/trust"
)

// Fixed facts of the record.
const (
	Kind     = "cr-agent-image"
	Platform = "linux-amd64"
	// Image is the one repository the record may name. A record for another image is refused.
	Image = "ghcr.io/cheetahrunout/cr-agent"
	// File and SigFile are the record's asset names beside a release.
	File    = "image.json"
	SigFile = "image.json.minisig"
	// OldSigFile is the outgoing key's signature during a key rotation (ruling B20).
	OldSigFile = "image.json.old.minisig"
	// MaxSize bounds a record as fetched.
	MaxSize = 16 << 10 // the hub's own bound
)

// Engine is one engine in the image, with the SHA-256 of the upstream archives it was unpacked from.
type Engine struct {
	ID     string   `json:"id"`  // llama | strata
	Tag    string   `json:"tag"` // b13056
	SHA256 []string `json:"sha256"`
}

// ProgramFile is one program of the image and its SHA-256 (protocol 1.3 draft, section 4).
type ProgramFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// Programs are the image's two programs, which image-record hashes from the built image and a running agent hashes again
// to know whether it runs a signed image: the agent itself and the engine service's runner.
var Programs = []string{"/usr/local/bin/cragent", "/usr/local/bin/crengine"}

// Record is image.json (docs/protocol-1.2-draft.md in the hub repository, section The container; files: the 1.3 draft).
type Record struct {
	Kind       string   `json:"kind"`
	Version    string   `json:"version"`
	ReleaseSeq int64    `json:"release_seq"`
	Platform   string   `json:"platform"`
	Image      string   `json:"image"`
	Digest     string   `json:"digest"`
	Engines    []Engine `json:"engines"`
	Protocol   string   `json:"protocol"`
	// Files are the image's programs with their SHA-256 (1..8; absent in 0.2.9's records, which stay valid). The agent
	// judges "a signed image" by them, so the host need not name a digest.
	Files []ProgramFile `json:"files,omitempty"`
}

var (
	reSemver = regexp.MustCompile(`^\d{1,3}\.\d{1,3}\.\d{1,3}$`)
	reDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	reSHA    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	reTag    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	reProto  = regexp.MustCompile(`^\d{1,3}\.\d{1,3}$`)
)

// ValidDigest reports whether s is an image digest of the form sha256:<64 hex>.
func ValidDigest(s string) bool { return reDigest.MatchString(s) }

// Validate checks the record's shape. It says nothing about who signed it.
func (r *Record) Validate() error {
	switch {
	case r.Kind != Kind:
		return fmt.Errorf("image record: kind %q", r.Kind)
	case !reSemver.MatchString(r.Version):
		return errors.New("image record: bad version")
	case r.ReleaseSeq < 1:
		return errors.New("image record: release_seq must be at least 1")
	case r.Platform != Platform:
		return fmt.Errorf("image record: platform %q", r.Platform)
	case r.Image != Image:
		return fmt.Errorf("image record: image %q is not %s", r.Image, Image)
	case !reDigest.MatchString(r.Digest):
		return errors.New("image record: bad digest")
	case !reProto.MatchString(r.Protocol):
		return errors.New("image record: bad protocol")
	case len(r.Engines) == 0 || len(r.Engines) > 4:
		return errors.New("image record: engines missing or too many")
	}
	for _, e := range r.Engines {
		if (e.ID != "llama" && e.ID != "strata") || !reTag.MatchString(e.Tag) || len(e.SHA256) == 0 || len(e.SHA256) > 64 {
			return fmt.Errorf("image record: bad engine %q", e.ID)
		}
		for _, h := range e.SHA256 {
			if !reSHA.MatchString(h) {
				return fmt.Errorf("image record: bad engine hash for %q", e.ID)
			}
		}
	}
	if r.Files != nil && (len(r.Files) == 0 || len(r.Files) > 8) {
		return errors.New("image record: files must be 1..8 entries")
	}
	seen := map[string]bool{}
	for _, f := range r.Files {
		if !validProgramPath(f.Path) || !reSHA.MatchString(f.SHA256) || seen[f.Path] {
			return fmt.Errorf("image record: bad file %q", f.Path)
		}
		seen[f.Path] = true
	}
	return nil
}

// validProgramPath is an absolute, clean Unix path of at most 128 characters.
func validProgramPath(p string) bool {
	return len(p) >= 2 && len(p) <= 128 && p[0] == '/' && path.Clean(p) == p && !strings.ContainsAny(p, "\\\x00")
}

// FileOf is the record's hash of a program, "" when it names none.
func (r *Record) FileOf(p string) string {
	for _, f := range r.Files {
		if f.Path == p {
			return f.SHA256
		}
	}
	return ""
}

// Marshal writes a record the way it is published.
func Marshal(r *Record) []byte {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(b, '\n')
}

// Parse reads a record strictly (unknown fields and trailing data are refused) and validates it. Use it on a record that is
// not signed yet; a fetched record goes through Verify.
func Parse(b []byte) (*Record, error) {
	if len(b) > MaxSize {
		return nil, errors.New("image record too large")
	}
	var r Record
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, fmt.Errorf("image record: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("image record: trailing data")
	}
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return &r, nil
}

// TrustedComment is the signed comment of a record's signature: the manifest's form (release.TrustedComment) with the
// record's own product name, so a manifest's signature can never pass for a record's, nor the other way round.
func TrustedComment(r *Record) string {
	return fmt.Sprintf("product=%s version=%s release_seq=%d", Kind, r.Version, r.ReleaseSeq)
}

var reComment = regexp.MustCompile(`^product=([a-z-]+) version=(\d{1,3}\.\d{1,3}\.\d{1,3}) release_seq=(\d{1,12})$`)

// Errors of Verify.
var (
	ErrUntrustedKey = errors.New("the image record is signed with a key this build does not trust")
	ErrMismatch     = errors.New("the signed comment does not match the image record")
)

// Verify checks, in this order: the key id is in the trust list, the signature covers the record's exact bytes, the global
// signature covers the trusted comment, the comment's product, version and release_seq equal the record's. Only then is
// the record used.
func Verify(raw, sigFile []byte, keys []trust.Key) (*Record, error) {
	if len(raw) > MaxSize {
		return nil, errors.New("image record too large")
	}
	s, err := sign.ParseSignature(sigFile)
	if err != nil {
		return nil, err
	}
	key, ok := trust.Lookup(keys, s.KeyID)
	if !ok {
		return nil, ErrUntrustedKey
	}
	if err := s.Verify(key.Public, raw); err != nil {
		return nil, err
	}
	r, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	c := reComment.FindStringSubmatch(s.TrustedComment)
	if c == nil {
		return nil, ErrMismatch
	}
	seq, _ := strconv.ParseInt(c[3], 10, 64)
	if c[1] != Kind || c[2] != r.Version || seq != r.ReleaseSeq {
		return nil, ErrMismatch
	}
	return r, nil
}

// Sign signs a record's exact bytes with the given key and the record's trusted comment.
func Sign(raw []byte, key *sign.Key) ([]byte, error) {
	r, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	return key.Sign(raw, TrustedComment(r))
}

// EnvLine is the line of the host's .env beside compose.yaml that pins the image a verified record names
// (compose.yaml reads the digest from it: docs/docker.md).
func EnvLine(r *Record) string { return "CR_IMAGE_DIGEST=" + r.Digest }

// CommandsToPull are the two commands a host runs, beside compose.yaml, once EnvLine is in its .env: pull the image the
// digest names, then start the services on it. They are the commands the hub's download page shows.
func CommandsToPull(*Record) [2]string {
	return [2]string{"docker compose pull", "docker compose up -d"}
}
