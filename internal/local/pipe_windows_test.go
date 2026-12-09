//go:build windows

package local

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The control pipe carries a command and its answer, refuses a second agent on the same name, and is this user's only.
func TestControlPipe(t *testing.T) {
	dir := t.TempDir()
	if !strings.Contains(Path(dir), `\\.\pipe\CRAgent-S-1-`) || !strings.HasSuffix(Path(dir), InstanceID(dir)) {
		t.Fatalf("pipe name %s", Path(dir))
	}
	ln, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if _, err := Listen(dir); err == nil {
		t.Fatal("a second listener took the same pipe")
	}
	got := make(chan Request, 1)
	gone := make(chan struct{})
	s := &Server{Handle: func(ctx context.Context, r Request, out func(string)) int {
		if r.Cmd == "wait" { // ends only when the client goes away
			<-ctx.Done()
			close(gone)
			return 0
		}
		got <- r
		out("line one")
		out("line two")
		AfterReply(ctx, func() { out("too late: never read") })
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
	// Many calls one after the other, and two at once: a new instance waits for each client.
	for i := 0; i < 20; i++ {
		w.Reset()
		if code, err := Call(context.Background(), dir, Request{Cmd: "status"}, &w); err != nil || code != 3 {
			t.Fatalf("call %d: %d %v", i, code, err)
		}
		<-got
	}
	// A client that goes away cancels its command.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := Call(ctx, dir, Request{Cmd: "wait"}, &w); err == nil {
		t.Fatal("a cancelled call returned no error")
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the command went on after its client left")
	}
	// No agent: ErrNoAgent.
	if _, err := Call(context.Background(), t.TempDir(), Request{Cmd: "status"}, &w); !errors.Is(err, ErrNoAgent) {
		t.Fatalf("no agent: %v", err)
	}
	// A peer check that fails: the handler never runs.
	dir2 := t.TempDir()
	ln2, err := Listen(dir2)
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	s2 := &Server{Handle: func(context.Context, Request, func(string)) int { t.Error("ran for a refused peer"); return 0 },
		CheckPeer: func(net.Conn) error { return errors.New("not you") }}
	go s2.Serve(ln2)
	if _, err := Call(context.Background(), dir2, Request{Cmd: "approve"}, &w); err == nil {
		t.Fatal("a refused peer got an answer")
	}
	// After Close the name is free again.
	ln.Close()
	time.Sleep(50 * time.Millisecond)
	ln3, err := Listen(dir)
	if err != nil {
		t.Fatalf("listen after close: %v", err)
	}
	ln3.Close()
}

// The pipe's one access entry is this user's SID, with a medium label; this process passes its own check.
func TestPipeSecurity(t *testing.T) {
	labelled, _, err := pipeSD()
	if err != nil {
		t.Fatal(err)
	}
	u, _ := windows.GetCurrentProcessToken().GetTokenUser()
	s := labelled.String()
	// Windows writes a well-known SID by its alias (LA for the built-in Administrator, as on CI runners), so the entry
	// expected is written back the same way before comparing.
	want, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + u.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s, want.String()) || strings.Count(s, "(A;") != 1 || !strings.Contains(s, "ML;;NW;;;ME") {
		t.Fatalf("security descriptor %s", s)
	}
	if err := sameUser(uint32(os.Getpid())); err != nil {
		t.Fatalf("own process refused: %v", err)
	}
	if err := sameUser(0); err == nil {
		t.Fatal("no process accepted")
	}
}

// Deadlines end a read that nothing answers, and Close ends one too.
func TestPipeDeadlineAndClose(t *testing.T) {
	dir := t.TempDir()
	ln, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	c, err := dial(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	srv := <-accepted
	defer srv.Close()
	srv.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := srv.Read(make([]byte, 8)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("deadline: %v", err)
	}
	srv.SetReadDeadline(time.Time{})
	done := make(chan error, 1)
	go func() {
		_, err := srv.Read(make([]byte, 8))
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	srv.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a read on a closed connection returned data")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not end the read")
	}
	// The client sees the end.
	if _, err := c.Read(make([]byte, 8)); err == nil {
		t.Fatal("the client read past the end")
	}
	// The listener's mutex helper: nothing holds this folder's mutex.
	if Running(dir) {
		t.Fatal("Running without an agent")
	}
	name, _ := windows.UTF16PtrFromString(MutexName(dir))
	h, err := windows.CreateMutex(nil, false, name)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	if !Running(dir) {
		t.Fatal("Running missed the mutex")
	}
}
