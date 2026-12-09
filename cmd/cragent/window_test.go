package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/approve"
	"github.com/cheetahrunout/cr-agent/internal/models"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func testWindow(t *testing.T) (*window, *syncBuf, chan rune, chan rune) {
	t.Helper()
	out := &syncBuf{}
	w := newWindow(out)
	keys := make(chan rune)
	acted := make(chan rune, 8)
	go w.keyLoop(keys, func(r rune) { acted <- r })
	t.Cleanup(func() { close(keys) })
	for { // the loop has taken the keyboard
		w.mu.Lock()
		k := w.keys
		w.mu.Unlock()
		if k {
			break
		}
		time.Sleep(time.Millisecond)
	}
	return w, out, keys, acted
}

func typeKeys(keys chan rune, s string) {
	for _, r := range s {
		keys <- r
	}
}

// Single keys act; while a question is asked, keys are its answer, typed and edited as a line.
func TestWindowKeysAndQuestions(t *testing.T) {
	w, out, keys, acted := testWindow(t)
	typeKeys(keys, "S")
	if r := <-acted; r != 's' {
		t.Fatalf("key %q", r)
	}
	got := make(chan string, 1)
	go func() {
		a, ok := w.ask(context.Background(), "Allow? [y/N] ")
		if !ok {
			a = "<none>"
		}
		got <- a
	}()
	for !strings.Contains(out.String(), "Allow? [y/N] ") {
		time.Sleep(time.Millisecond)
	}
	w.Println("12:00:00 a log line while the question is open")
	typeKeys(keys, "nx\by\r")
	if a := <-got; a != "ny" {
		t.Fatalf("answer %q", a)
	}
	if len(acted) != 0 {
		t.Fatal("a key of the answer acted as a command")
	}
	if s := out.String(); !strings.Contains(s, "a log line while the question is open\nAllow? [y/N] ") {
		t.Fatalf("the question was not drawn again under the log line: %q", s)
	}
	// No answer by the deadline: nothing typed is taken.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, ok := w.ask(ctx, "Again? "); ok {
		t.Fatal("an answer without typing")
	}
}

// A download from an unknown publisher is asked in the window with the dialog's own text: y allows, anything else denies,
// and the deadline denies.
func TestWindowApprovals(t *testing.T) {
	w, out, keys, _ := testWindow(t)
	q := approve.New(func(string, string) {}, func() {})
	w.approvals(q)
	p := models.Prompt{ModelID: "m1", Repo: "someone/model-GGUF", Commit: "0123456789abcdef", Files: []string{"model-Q4_K_M.gguf"},
		SizeBytes: 9 << 30, Deadline: time.Now().Add(10 * time.Minute)}
	for _, c := range []struct {
		typed string
		allow bool
	}{{"y\r", true}, {"\r", false}, {"yes\r", true}, {"no\r", false}} {
		ctx, cancel := context.WithDeadline(context.Background(), p.Deadline)
		res := make(chan bool, 1)
		go func() { res <- q.Ask(ctx, p) }()
		for !strings.Contains(out.String(), "Allow download someone/model-GGUF > model-Q4_K_M.gguf (9.0 GB, unknown publisher)? [y/N] ") {
			time.Sleep(time.Millisecond)
		}
		typeKeys(keys, c.typed)
		if got := <-res; got != c.allow {
			t.Fatalf("%q: allowed %v", c.typed, got)
		}
		cancel()
		w.mu.Lock()
		out.mu.Lock()
		out.b.Reset()
		out.mu.Unlock()
		w.mu.Unlock()
	}
	// The deadline: denied, and said so.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if q.Ask(ctx, p) {
		t.Fatal("allowed at the deadline")
	}
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(out.String(), "No answer in time") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !strings.Contains(out.String(), "Download a model from a publisher that is not on the built-in list?") ||
		!strings.Contains(out.String(), "No answer in time") {
		t.Fatalf("window: %s", out.String())
	}
}

// Log lines reach the window as plain text, and the file as JSON.
func TestPlainLog(t *testing.T) {
	var lines []string
	var file bytes.Buffer
	log := slog.New(fanout{slog.NewJSONHandler(&file, nil), &plainHandler{print: func(s string) { lines = append(lines, s) }, level: slog.LevelInfo}})
	log.With("version", "0.2.11").Warn("the engine stopped", "why", "a model file changed")
	log.Debug("not shown")
	if len(lines) != 1 || !strings.HasSuffix(lines[0], ` WARN the engine stopped version=0.2.11 why="a model file changed"`) {
		t.Fatalf("window %q", lines)
	}
	if !strings.Contains(file.String(), `"msg":"the engine stopped"`) {
		t.Fatalf("file %s", file.String())
	}
}
