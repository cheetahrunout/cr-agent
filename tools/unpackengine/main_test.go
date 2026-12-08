package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestNames(t *testing.T) {
	for entry, want := range map[string]string{"llama-b13056/": "", "llama-b13056/llama-server": "llama-server", "./llama-b13056/libggml.so": "libggml.so"} {
		if got, err := name(entry); err != nil || got != want {
			t.Errorf("%q: %q %v", entry, got, err)
		}
	}
	for _, bad := range []string{"/etc/passwd", "llama/../../etc/x", "llama/sub/x", `llama\x`, "llama/.hidden", "a/.."} {
		if _, err := name(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func tgz(t *testing.T, entries ...*tar.Header) string {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	for _, h := range entries {
		if h.Typeflag == tar.TypeReg {
			h.Size = 1
		}
		tw.WriteHeader(h)
		if h.Typeflag == tar.TypeReg {
			tw.Write([]byte("x"))
		}
	}
	tw.Close()
	gz.Close()
	p := filepath.Join(t.TempDir(), "a.tar.gz")
	os.WriteFile(p, b.Bytes(), 0o644)
	return p
}

func TestUnpackRefuses(t *testing.T) {
	for name, a := range map[string]string{
		"a device":           tgz(t, &tar.Header{Name: "top/", Typeflag: tar.TypeDir}, &tar.Header{Name: "top/dev", Typeflag: tar.TypeChar}),
		"a link out":         tgz(t, &tar.Header{Name: "top/x", Typeflag: tar.TypeSymlink, Linkname: "../../etc/passwd"}),
		"a hard link":        tgz(t, &tar.Header{Name: "top/x", Typeflag: tar.TypeLink, Linkname: "top/y"}),
		"a file twice":       tgz(t, &tar.Header{Name: "top/x", Typeflag: tar.TypeReg, Mode: 0o644}, &tar.Header{Name: "top/x", Typeflag: tar.TypeReg, Mode: 0o644}),
		"a climbing file":    tgz(t, &tar.Header{Name: "top/../x", Typeflag: tar.TypeReg, Mode: 0o644}),
		"a nested subfolder": tgz(t, &tar.Header{Name: "top/sub/", Typeflag: tar.TypeDir}),
	} {
		if _, _, err := unpack(a, t.TempDir(), map[string]bool{}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
