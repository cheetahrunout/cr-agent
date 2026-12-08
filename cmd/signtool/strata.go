package main

import (
	"errors"
	"flag"
	"fmt"

	"github.com/cheetahrunout/cr-agent/internal/release"
)

// cmdPackStrata writes the release's Strata asset (rulings B85 and B89): the two archives strata.lock pins, byte for byte,
// stored in one zip, so the agent fetches Strata only from its own signed release. Each archive is checked against the
// lock first; scripts/fetch-strata.ps1 fetched and checked them.
func cmdPackStrata(args []string) error {
	fs := flag.NewFlagSet("pack-strata", flag.ExitOnError)
	out := fs.String("out", "", "the asset to write: strata-<version>-windows-amd64.zip, in the release folder")
	dl := fs.String("dl", "", "the folder with the two archives strata.lock names")
	fs.Parse(args)
	if *out == "" || *dl == "" {
		return errors.New("pack-strata needs -out and -dl")
	}
	name, err := release.PackStrata(*out, *dl)
	if err != nil {
		return err
	}
	fmt.Printf("%s written\n", name)
	return nil
}
