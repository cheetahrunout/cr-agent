package local

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestReadRequest(t *testing.T) {
	good := `{"cmd":"approve","args":["model-a"]}` + "\n"
	r, err := ReadRequest(strings.NewReader(good))
	if err != nil || r.Cmd != "approve" || r.Args[0] != "model-a" {
		t.Fatalf("good: %+v %v", r, err)
	}
	for name, bad := range map[string]string{
		"an unknown field":    `{"cmd":"status","as":"hub"}` + "\n",
		"not a command":       `{"cmd":"../x"}` + "\n",
		"upper case":          `{"cmd":"Status"}` + "\n",
		"empty":               "\n",
		"too large":           `{"cmd":"status","input":"` + strings.Repeat("x", maxRequest) + `"}` + "\n",
		"too many arguments":  `{"cmd":"status","args":[` + strings.Repeat(`"a",`, maxArgs) + `"a"]}` + "\n",
		"a line break inside": `{"cmd":"pair","args":["a\nb"]}` + "\n",
		"not json":            "status\n",
	} {
		if _, err := ReadRequest(strings.NewReader(bad)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// The control socket answers its own user only, is 0600 in a 0700 folder, and carries a command and its answer.
func TestControlSocket(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the control socket is Linux only")
	}
	dir := t.TempDir()
	os.Chmod(dir, 0o755)
	ln, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fi, _ := os.Stat(Path(dir))
	di, _ := os.Stat(dir)
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("socket %v, folder %v", fi.Mode().Perm(), di.Mode().Perm())
	}
	got := make(chan Request, 1)
	s := &Server{Handle: func(ctx context.Context, r Request, out func(string)) int {
		got <- r
		out("line one")
		out("line two")
		return 3
	}}
	go s.Serve(ln)
	var w bytes.Buffer
	code, err := Call(context.Background(), dir, Request{Cmd: "hf-token", Input: "hf_secret"}, &w)
	if err != nil || code != 3 || w.String() != "line one\nline two\n" {
		t.Fatalf("call: %d %v %q", code, err, w.String())
	}
	if r := <-got; r.Input != "hf_secret" {
		t.Fatalf("input %q", r.Input)
	}
	// A peer that fails the check gets nothing, and the handler never runs.
	s2 := &Server{Handle: func(context.Context, Request, func(string)) int { t.Error("ran for a refused peer"); return 0 },
		CheckPeer: func(net.Conn) error { return errors.New("not you") }}
	dir2 := t.TempDir()
	ln2, _ := Listen(dir2)
	defer ln2.Close()
	go s2.Serve(ln2)
	if _, err := Call(context.Background(), dir2, Request{Cmd: "approve"}, &w); err == nil {
		t.Fatal("a refused peer got an answer")
	}
	// A stale socket from a crash is replaced; a file of that name that is no socket is not touched.
	ln.Close()
	if ln3, err := Listen(dir); err != nil {
		t.Fatalf("stale socket: %v", err)
	} else {
		ln3.Close()
	}
	dir3 := t.TempDir()
	os.WriteFile(filepath.Join(dir3, SocketName), []byte("x"), 0o600)
	if _, err := Listen(dir3); err == nil {
		t.Fatal("a plain file was replaced")
	}
}
