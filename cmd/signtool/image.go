package main

// The signed image record of the container (ruling B86, decision 4): the release key signs a small image.json that names the
// image by digest, in the same minisign form as a release manifest. scripts/build-image.ps1 writes the unsigned record with
// image-record; the owner signs it with sign-image, offline, as a release; verify-image checks it the way an agent does.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cheetahrunout/cr-agent/internal/enginelock"
	"github.com/cheetahrunout/cr-agent/internal/imagerec"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/release"
	"github.com/cheetahrunout/cr-agent/internal/sign"
	"github.com/cheetahrunout/cr-agent/internal/trust"
)

// lockEngines is the record's engine list: the pinned tag and the SHA-256 of its Linux archives, from engine.lock.
func lockEngines() ([]imagerec.Engine, error) {
	pin := enginelock.Pinned()
	if pin.Linux == nil {
		return nil, errors.New("engine.lock has no linux part")
	}
	e := imagerec.Engine{ID: "llama", Tag: pin.Tag}
	for _, a := range pin.Linux.Archives {
		e.SHA256 = append(e.SHA256, a.SHA256)
	}
	return []imagerec.Engine{e}, nil
}

func cmdImageRecord(args []string) error {
	fs := flag.NewFlagSet("image-record", flag.ExitOnError)
	version := fs.String("version", "", "the release version, x.y.z")
	digest := fs.String("digest", "", "the image's digest, sha256:<64 hex>, as docker reports it")
	out := fs.String("out", "", "the folder to write image.json into")
	fs.Parse(args)
	if !release.ValidVersion(*version) || !imagerec.ValidDigest(*digest) || *out == "" {
		return errors.New("image-record needs -version x.y.z, -digest sha256:<64 hex> and -out <folder>")
	}
	engines, err := lockEngines()
	if err != nil {
		return err
	}
	// release_seq is a placeholder: the signer sets it, as for a manifest (ruling B21).
	r := &imagerec.Record{Kind: imagerec.Kind, Version: *version, ReleaseSeq: 1, Platform: imagerec.Platform, Image: imagerec.Image,
		Digest: *digest, Engines: engines, Protocol: protocol.ProtoConnector}
	if err := r.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	path := filepath.Join(*out, imagerec.File)
	if err := os.WriteFile(path, imagerec.Marshal(r), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s (unsigned): version %s, %s\n", path, r.Version, r.Digest)
	return nil
}

type imageSignOptions struct {
	Dir   string // holds image.json
	Prev  string // the latest published image.json, or "" with First
	First bool
}

// previousImageSeq reads the record before this one; with its signature beside it, the signature is checked.
func previousImageSeq(o imageSignOptions, keys []trust.Key) (int64, string, error) {
	if o.First {
		if o.Prev != "" {
			return 0, "", errors.New("-first and -prev exclude each other")
		}
		return 0, "", nil
	}
	if o.Prev == "" {
		return 0, "", errors.New("give -prev <the latest published image.json>, or -first for the very first image")
	}
	raw, err := os.ReadFile(o.Prev)
	if err != nil {
		return 0, "", err
	}
	if sig, serr := os.ReadFile(o.Prev + ".minisig"); serr == nil {
		prev, err := imagerec.Verify(raw, sig, keys)
		if err != nil {
			return 0, "", fmt.Errorf("the previous image record does not verify: %w", err)
		}
		return prev.ReleaseSeq, prev.Version, nil
	}
	var prev imagerec.Record
	if err := json.Unmarshal(raw, &prev); err != nil || prev.Validate() != nil {
		return 0, "", errors.New("the previous image record is not valid")
	}
	fmt.Fprintln(os.Stderr, "warning: no signature beside the previous image record; its sequence is taken as read")
	return prev.ReleaseSeq, prev.Version, nil
}

// signImage sets release_seq, signs image.json with a key from the trust list, and verifies the result.
func signImage(o imageSignOptions, key *sign.Key, keys []trust.Key) (*imagerec.Record, error) {
	if len(keys) == 0 {
		return nil, errors.New("this signtool knows no release key, so it can sign nothing. Nothing was signed")
	}
	if _, ok := trust.Lookup(keys, key.ID); !ok {
		return nil, fmt.Errorf("this passphrase gives key %s, which is not in the trust list of this tool: a typo in the passphrase? Nothing was signed", key.ID)
	}
	path := filepath.Join(o.Dir, imagerec.File)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	r, err := imagerec.Parse(raw)
	if err != nil {
		return nil, err
	}
	engines, err := lockEngines()
	if err != nil {
		return nil, err
	}
	if !sameEngines(r.Engines, engines) {
		return nil, errors.New("the record's engine hashes are not this checkout's engine.lock. Nothing was signed")
	}
	prevSeq, prevVersion, err := previousImageSeq(o, keys)
	if err != nil {
		return nil, err
	}
	if !o.First && prevVersion == r.Version {
		return nil, fmt.Errorf("an image of version %s is already published", r.Version)
	}
	r.ReleaseSeq = prevSeq + 1
	raw = imagerec.Marshal(r)
	sig, err := imagerec.Sign(raw, key)
	if err != nil {
		return nil, err
	}
	if _, err := imagerec.Verify(raw, sig, keys); err != nil {
		return nil, fmt.Errorf("the fresh signature does not verify: %w", err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(o.Dir, imagerec.SigFile), sig, 0o644); err != nil {
		return nil, err
	}
	return r, nil
}

func sameEngines(a, b []imagerec.Engine) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Tag != b[i].Tag || len(a[i].SHA256) != len(b[i].SHA256) {
			return false
		}
		for j := range a[i].SHA256 {
			if a[i].SHA256[j] != b[i].SHA256[j] {
				return false
			}
		}
	}
	return true
}

func cmdSignImage(args []string) error {
	fs := flag.NewFlagSet("sign-image", flag.ExitOnError)
	var o imageSignOptions
	fs.StringVar(&o.Dir, "dir", "", "the folder with image.json")
	fs.StringVar(&o.Prev, "prev", "", "the latest published image.json (its .minisig beside it is checked)")
	fs.BoolVar(&o.First, "first", false, "this is the very first image record (release_seq 1)")
	src := keyFlags(fs)
	fs.Parse(args)
	if o.Dir == "" {
		return errors.New("sign-image needs -dir")
	}
	printSelf()
	key, err := src()(false)
	if err != nil {
		return err
	}
	defer key.Wipe()
	r, err := signImage(o, key, trust.Keys())
	if err != nil {
		return err
	}
	fmt.Printf("signed: image %s@%s, version %s, release_seq %d, key %s\n", r.Image, r.Digest, r.Version, r.ReleaseSeq, key.ID)
	return nil
}

// verifyImage checks a signed record against a key list, the compiled-in lock and, when given, the digest that was built.
func verifyImage(dir, digest string, keys []trust.Key) (*imagerec.Record, error) {
	raw, err := os.ReadFile(filepath.Join(dir, imagerec.File))
	if err != nil {
		return nil, err
	}
	sig, err := os.ReadFile(filepath.Join(dir, imagerec.SigFile))
	if err != nil {
		return nil, err
	}
	r, err := imagerec.Verify(raw, sig, keys)
	if err != nil {
		return nil, err
	}
	if digest != "" && r.Digest != digest {
		return nil, fmt.Errorf("the record names %s, not %s", r.Digest, digest)
	}
	engines, err := lockEngines()
	if err != nil {
		return nil, err
	}
	if !sameEngines(r.Engines, engines) {
		return nil, errors.New("the record's engine hashes are not this checkout's engine.lock")
	}
	return r, nil
}

func cmdVerifyImage(args []string) error {
	fs := flag.NewFlagSet("verify-image", flag.ExitOnError)
	dir := fs.String("dir", "", "the folder with image.json and image.json.minisig")
	digest := fs.String("digest", "", "optional: the digest that must be in the record")
	fs.Parse(args)
	if *dir == "" {
		return errors.New("verify-image needs -dir")
	}
	r, err := verifyImage(*dir, *digest, trust.Keys())
	if err != nil {
		return err
	}
	cmds := imagerec.CommandsToPull(r)
	fmt.Printf("ok: image %s@%s, version %s, release_seq %d\nhosts move to it with %s in .env, then: %s, %s\n", r.Image, r.Digest, r.Version, r.ReleaseSeq, imagerec.EnvLine(r), cmds[0], cmds[1])
	return nil
}
