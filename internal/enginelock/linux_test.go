package enginelock

import (
	"strings"
	"testing"

	cragent "github.com/cheetahrunout/cr-agent"
)

// The Linux part names upstream's two b13056 Ubuntu CUDA 13.5 archives, with the digests measured on the files the container
// trial downloaded and the release API gave (docs/container-findings.md, section 2).
func TestPinnedLinux(t *testing.T) {
	l := Pinned()
	if l.Linux == nil || l.Linux.Platform != "linux-amd64" || len(l.Linux.Archives) != 2 {
		t.Fatalf("linux part %+v", l.Linux)
	}
	want := map[string]string{
		"llama-b13056-bin-ubuntu-cuda-13.5-x64.tar.gz":        "b89d95db93127128f8b74ce5fa1f7a3fcbe0b2386e8e1e3cb844fc76c0b00a20",
		"cudart-llama-b13056-bin-ubuntu-cuda-13.5-x64.tar.gz": "3641ea2a54ab27b5b05be83ced35baaea0b89357564e0d9820dfe6a4a14153fb",
	}
	for _, a := range l.Linux.Archives {
		if want[a.Name] != a.SHA256 {
			t.Errorf("%s: %s", a.Name, a.SHA256)
		}
	}
	// The Windows archives are unchanged by it.
	for _, a := range l.Archives {
		if !strings.HasSuffix(a.Name, ".zip") {
			t.Errorf("windows archive %q", a.Name)
		}
	}
}

func TestLinuxPartChecked(t *testing.T) {
	good := string(cragent.EngineLock)
	for name, bad := range map[string]string{
		"another platform": strings.Replace(good, `"linux-amd64"`, `"linux-arm64"`, 1),
		"a zip":            strings.Replace(good, "llama-b13056-bin-ubuntu-cuda-13.5-x64.tar.gz", "llama-b13056-bin-ubuntu-cuda-13.5-x64.zip", 1),
		"another tag":      strings.Replace(good, "llama-b13056-bin-ubuntu", "llama-b13057-bin-ubuntu", 1),
		"a path":           strings.Replace(good, "llama-b13056-bin-ubuntu-cuda-13.5-x64.tar.gz", "../llama-b13056-bin-ubuntu-cuda-13.5-x64.tar.gz", 1),
		"a short hash":     strings.Replace(good, "b89d95db93127128f8b74ce5fa1f7a3fcbe0b2386e8e1e3cb844fc76c0b00a20", "b89d95db", 1),
	} {
		if bad == good {
			t.Fatalf("%s: the test edit did not apply", name)
		}
		if _, err := Parse([]byte(bad), cragent.SupportedArchs, cragent.SupportedPre); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
