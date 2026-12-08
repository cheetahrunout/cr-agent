package release

import "testing"

// The Strata asset is optional: listed with its hash under optional, never as an archive an update unpacks, and nothing
// else may be optional.
func TestOptionalAsset(t *testing.T) {
	if !OptionalAsset("strata-0.2.29-windows-amd64.zip") || OptionalAsset("agent-0.2.9-windows-amd64.zip") || OptionalAsset("strata-0.2.29-windows-amd64.exe") {
		t.Fatal("OptionalAsset")
	}
	base := func() *Manifest {
		return &Manifest{Product: Product, Platform: Platform, Version: "0.2.9", Protocol: "1.0", ReleaseSeq: 1, LlamaCpp: LlamaCpp{Tag: "b13056"},
			KeyID: "0123456789abcdef", ReleasedAt: "2026-12-08T00:00:00Z",
			Files:    []File{{Path: "versions/0.2.9/cragent.exe", Size: 1, SHA256: "0000000000000000000000000000000000000000000000000000000000000000"}},
			Archives: []Archive{{Name: "agent-0.2.9-windows-amd64.zip", Size: 1, SHA256: "0000000000000000000000000000000000000000000000000000000000000000"}}}
	}
	m := base()
	m.Optional = []Archive{{Name: "strata-0.2.29-windows-amd64.zip", Size: 5, SHA256: "1111111111111111111111111111111111111111111111111111111111111111"}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if a, ok := m.OptionalFile("strata-0.2.29-windows-amd64.zip"); !ok || a.Size != 5 {
		t.Fatal("OptionalFile")
	}
	m = base()
	m.Archives = append(m.Archives, Archive{Name: "strata-0.2.29-windows-amd64.zip", Size: 5, SHA256: "1111111111111111111111111111111111111111111111111111111111111111"})
	if m.Validate() == nil {
		t.Fatal("the Strata asset as an archive an update unpacks")
	}
	m = base()
	m.Optional = []Archive{{Name: "other.zip", Size: 5, SHA256: "1111111111111111111111111111111111111111111111111111111111111111"}}
	if m.Validate() == nil {
		t.Fatal("another optional asset")
	}
}
