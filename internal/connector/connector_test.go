package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// logBuf is a log the test can read back, safe for the goroutines that write to it.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func server(t *testing.T, f *fakeLlama, key string) (*Server, *logBuf) {
	t.Helper()
	lb := &logBuf{}
	s, err := New(Options{Addr: f.addr(), Key: key, Log: slog.New(slog.NewJSONHandler(lb, nil)), LoadPoll: 5 * time.Millisecond, Timeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return s, lb
}

func TestParseAddr(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1:8080":           "127.0.0.1:8080",
		"llama:8080":               "llama:8080",
		"Llama-Server.LAN:80":      "llama-server.lan:80",
		"localhost:65535":          "localhost:65535",
		"[::1]:8080":               "[::1]:8080",
		"192.168.1.20:1":           "192.168.1.20:1",
		"my-box.example.com.:8443": "my-box.example.com:8443",
	} {
		got, err := ParseAddr(in)
		if err != nil || got != want {
			t.Errorf("%q → %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{
		"", "llama", "llama:", ":8080", "llama:0", "llama:65536", "llama:08080", "llama:http",
		"http://llama:8080", "llama:8080/v1", "user@llama:8080", "user:pw@llama:8080", "llama:8080?x=1", "llama:8080#x",
		"[fe80::1%eth0]:8080", "lla ma:8080", "llama:8080 ", "-llama:8080", "llama-:8080", "lla_ma:8080", "0.0.0.0:8080",
		"1.2.3:8080", "999.1.1.1:8080", "[::]:8080", "llämä:8080", `llama\x:8080`, "llama:8080\n",
		strings.Repeat("a", 64) + ":8080",
	} {
		if got, err := ParseAddr(bad); err == nil {
			t.Errorf("accepted %q as %q", bad, got)
		}
	}
}

func TestReadKeyFile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if k, err := ReadKeyFile(write("ok", "  sk-secret-123\r\n")); err != nil || k != "sk-secret-123" {
		t.Fatalf("key %q, %v", k, err)
	}
	for name, content := range map[string]string{"empty": " \n", "two": "a\nb", "space": "a b", "big": strings.Repeat("k", maxKeyFile+1)} {
		_, err := ReadKeyFile(write(name, content))
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "a b") || strings.Contains(err.Error(), "kkkk") {
			t.Errorf("%s: the error quotes the file: %v", name, err)
		}
	}
	if _, err := ReadKeyFile(filepath.Join(dir, "missing")); err == nil {
		t.Error("a missing file accepted")
	}
}

func TestIDs(t *testing.T) {
	tb := newIDs()
	odd := []string{
		"ggml-org/MY-MODEL-GGUF:Q8_0", "ggml-org/my-model-gguf:q8_0", "GGML-ORG/My-Model-GGUF:Q8_0", "_hidden", "---", "Ünïcödé Model",
		strings.Repeat("Long", 30), strings.Repeat("long", 30), "qwen4.gguf",
	}
	tb.assign(odd)
	seen := map[string]string{}
	for _, n := range odd {
		id := tb.id(n)
		if !protocol.ValidModelID(id) {
			t.Errorf("%q → %q is not a valid model id", n, id)
		}
		if other, dup := seen[id]; dup {
			t.Errorf("%q and %q share %q", n, other, id)
		}
		seen[id] = n
		if back, ok := tb.name(id); !ok || back != n {
			t.Errorf("%q → %q → %q", n, id, back)
		}
	}
	// The three spellings of one name clash: settled in sorted order, so the same on every start.
	for n, want := range map[string]string{"GGML-ORG/My-Model-GGUF:Q8_0": "ggml-org-my-model-gguf-q8_0", "ggml-org/MY-MODEL-GGUF:Q8_0": "ggml-org-my-model-gguf-q8_0-2",
		"ggml-org/my-model-gguf:q8_0": "ggml-org-my-model-gguf-q8_0-3", "_hidden": "hidden", "---": "model", "Ünïcödé Model": "n-c-d--model", "qwen4.gguf": "qwen4.gguf"} {
		if got := tb.id(n); got != want {
			t.Errorf("%q → %q, want %q", n, got, want)
		}
	}
	if a, b := tb.id(strings.Repeat("Long", 30)), tb.id(strings.Repeat("long", 30)); len(a) != 80 || len(b) != 80 || !strings.HasSuffix(b, "-2") {
		t.Errorf("long names %q %q", a, b)
	}
	// Stable across polls: a new list in another order, with one name gone and one new, moves no id.
	before := map[string]string{}
	for _, n := range odd {
		before[n] = tb.id(n)
	}
	tb.assign([]string{"qwen4.gguf", "new/Model", "ggml-org/my-model-gguf:q8_0", "_hidden"})
	for _, n := range odd {
		if tb.id(n) != before[n] {
			t.Errorf("%q moved from %q to %q", n, before[n], tb.id(n))
		}
	}
	if tb.id("new/Model") != "new-model" {
		t.Errorf("new name %q", tb.id("new/Model"))
	}
}

func TestSingleModelReport(t *testing.T) {
	f := newFakeLlama(t)
	s, _ := server(t, f, "")
	r := s.Poll(context.Background())
	want := protocol.ServerReport{Reachable: true, Router: false, Slots: 4, Build: "b9001-0123abc",
		Models: []protocol.ServerModel{{ModelID: "qwen4-35b-a3b", State: "loaded", Ctx: 131072, Vision: true}}}
	if got, _ := json.Marshal(r); string(got) != mustJSON(want) {
		t.Fatalf("report %s\nwant   %s", got, mustJSON(want))
	}
	if st, id := Engine(r); st != "loaded" || id != "qwen4-35b-a3b" {
		t.Fatalf("engine %s %s", st, id)
	}
	if n, ok := s.Name("qwen4-35b-a3b"); !ok || n != "Qwen4-35B-A3B" {
		t.Fatalf("name %q", n)
	}
	if q := s.Query(protocol.PathChat); q != "" {
		t.Fatalf("query %q on a single-model server", q)
	}
	// Loading: /health says 503 and the list too; the model it had shows as loading.
	f.mu.Lock()
	f.health = 503
	f.mu.Unlock()
	r = s.Poll(context.Background())
	if st, id := Engine(r); !r.Reachable || st != "loading" || id != "qwen4-35b-a3b" {
		t.Fatalf("while loading: %+v", r)
	}
	// Without a context the model is left out, rather than offered with a number the agent made up; said once.
	f.mu.Lock()
	f.health, f.nctx = 0, 0
	f.mu.Unlock()
	s2, lb := server(t, f, "")
	for i := 0; i < 3; i++ {
		if r := s2.Poll(context.Background()); !r.Reachable || len(r.Models) != 0 {
			t.Fatalf("without a context: %+v", r)
		}
	}
	if n := strings.Count(lb.String(), "does not say its context"); n != 1 {
		t.Fatalf("said %d times:\n%s", n, lb.String())
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestRouterReport(t *testing.T) {
	f := routerFake(t)
	s, lb := server(t, f, "")
	r := s.Poll(context.Background())
	want := protocol.ServerReport{Reachable: true, Router: true, Slots: 4, Build: "b9100-aa16847", Models: []protocol.ServerModel{
		{ModelID: "unsloth-qwen4-35b-a3b-gguf-q8_0", State: "loaded", Ctx: 524288, Vision: true},
		{ModelID: "ggml-org-gemma-3-27b-it-gguf-q4_k_m", State: "unloaded", Ctx: 131072, Vision: false},
		{ModelID: "broken", State: "failed", Ctx: 8192, Vision: false},
	}}
	if got := mustJSON(r); got != mustJSON(want) {
		t.Fatalf("report %s\nwant   %s", got, mustJSON(want))
	}
	if st, id := Engine(r); st != "loaded" || id != "unsloth-qwen4-35b-a3b-gguf-q8_0" {
		t.Fatalf("engine %s %s", st, id)
	}
	if !strings.Contains(lb.String(), "does not say a model's context") {
		t.Fatalf("the model without a context was not noted:\n%s", lb.String())
	}
	for _, c := range f.seen() {
		if strings.Contains(c, "/models/load") || strings.Contains(c, "/slots") {
			t.Fatalf("a look at the server asked %s", c)
		}
	}
	// The per-slot context falls back to meta.n_ctx when the model's /props does not answer, then to context_length.
	f.mu.Lock()
	f.models[0].slotCtx = 0
	f.mu.Unlock()
	if r := s.Poll(context.Background()); r.Models[0].Ctx != 2097152 {
		t.Fatalf("fallback context %d", r.Models[0].Ctx)
	}
	if q := s.Query(protocol.PathChat) + s.Query(protocol.PathModels) + s.Query(protocol.PathHealth); q != "?autoload=false?autoload=false" {
		t.Fatalf("queries %q", q)
	}
	// Two loaded is neither one: unloaded, so the hub asks for the one it wants.
	if st, _ := Engine(protocol.ServerReport{Reachable: true, Models: []protocol.ServerModel{{ModelID: "a", State: "loaded"}, {ModelID: "b", State: "loaded"}}}); st != "unloaded" {
		t.Fatalf("two loaded: %s", st)
	}
}

func TestSlotsContentIsNeverKept(t *testing.T) {
	f := newFakeLlama(t)
	f.slots, f.slotsMode = 0, "content"
	s, lb := server(t, f, "")
	r := s.Poll(context.Background())
	if r.Slots != 2 {
		t.Fatalf("slots %d from /slots", r.Slots)
	}
	for what, text := range map[string]string{"report": mustJSON(r), "log": lb.String(), "server": fmt.Sprintf("%#v %#v %#v", s, s.ids, s.last)} {
		if strings.Contains(text, "PRIVATE") || strings.Contains(text, "merger") {
			t.Fatalf("the prompt in /slots reached the %s", what)
		}
	}
	// With slots off (501) the count is not readable: one person at a time, said once.
	f.mu.Lock()
	f.slotsMode = "501"
	f.mu.Unlock()
	s2, lb2 := server(t, f, "")
	for i := 0; i < 2; i++ {
		if r := s2.Poll(context.Background()); r.Slots != 1 || !r.Reachable {
			t.Fatalf("501: %+v", r)
		}
	}
	if strings.Count(lb2.String(), "does not say how many slots") != 1 {
		t.Fatalf("log:\n%s", lb2.String())
	}
}

// countingListener accepts connections and counts them; anything sent to it is an address the agent must never dial.
func countingListener(t *testing.T) (string, *atomic.Int32) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var n atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			c.Close()
		}
	}()
	return ln.Addr().String(), &n
}

func TestOnlyTheConfiguredAddressIsDialled(t *testing.T) {
	f := newFakeLlama(t)
	other, hits := countingListener(t)
	// Not even a proxy from the environment takes it elsewhere.
	t.Setenv("HTTP_PROXY", "http://"+other)
	t.Setenv("http_proxy", "http://"+other)
	s, _ := server(t, f, "k")
	for _, u := range []string{"http://" + other + "/health", "http://example.invalid:9/health", "http://169.254.169.254/latest/meta-data"} {
		resp, err := s.Client().Get(u)
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		resp.Body.Close()
	}
	if _, err := s.Client().Get("https://" + other + "/health"); err == nil {
		t.Fatal("https was spoken")
	}
	time.Sleep(50 * time.Millisecond)
	if n := hits.Load(); n != 0 {
		t.Fatalf("the other address got %d connections", n)
	}
	if n := len(f.seen()); n != 3 {
		t.Fatalf("the configured server got %d requests, want 3", n)
	}
}

func TestRedirectIsRefused(t *testing.T) {
	f := newFakeLlama(t)
	other, hits := countingListener(t)
	f.redirectTo = "http://" + other + "/health"
	s, lb := server(t, f, "k")
	r := s.Poll(context.Background())
	if r.Reachable {
		t.Fatalf("a server that redirects counted as answering: %+v", r)
	}
	resp, err := s.Client().Get(s.Base() + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("the client followed the redirect: %d", resp.StatusCode)
	}
	time.Sleep(50 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatal("the redirect's target was dialled")
	}
	if !strings.Contains(lb.String(), "redirect") {
		t.Fatalf("log:\n%s", lb.String())
	}
}

func TestKeyIsSentAsBearerAndNeverLogged(t *testing.T) {
	const key = "sk-host-server-key-0123456789"
	f := routerFake(t)
	f.key = key
	s, lb := server(t, f, key)
	r := s.Poll(context.Background())
	if !r.Reachable || len(r.Models) != 3 {
		t.Fatalf("with the key: %+v", r)
	}
	for _, c := range f.seen() {
		if !strings.HasPrefix(c, "GET /health") && !strings.HasSuffix(c, "auth=Bearer "+key) {
			t.Fatalf("a call without the key: %s", c)
		}
	}
	// A wrong key: not answering, said once, and the key in neither the log nor the report.
	bad, lb2 := server(t, f, "sk-wrong-key-987")
	for i := 0; i < 2; i++ {
		if r := bad.Poll(context.Background()); r.Reachable {
			t.Fatal("a refused key counted as answering")
		}
	}
	if strings.Count(lb2.String(), "did not accept the key") != 1 {
		t.Fatalf("log:\n%s", lb2.String())
	}
	for _, text := range []string{lb.String(), lb2.String(), mustJSON(r)} {
		if strings.Contains(text, key) || strings.Contains(text, "sk-wrong") {
			t.Fatalf("a key reached a log or the report:\n%s", text)
		}
	}
}

func TestServerGoesAwayAndComesBack(t *testing.T) {
	f := newFakeLlama(t)
	s, _ := server(t, f, "")
	if r := s.Poll(context.Background()); !r.Reachable {
		t.Fatal("not reachable")
	}
	f.srv.Close()
	r := s.Poll(context.Background())
	if r.Reachable || len(r.Models) != 1 || r.Models[0].State != "unloaded" || r.Slots != 4 {
		t.Fatalf("gone: %+v", r)
	}
	if st, _ := Engine(r); st != "unloaded" {
		t.Fatalf("engine %s", st)
	}
	// Not known to be single-model while it is away: autoload=false goes on again.
	if s.Query(protocol.PathChat) != "?autoload=false" {
		t.Fatal("no autoload=false while the server is away")
	}
}

func TestRouterLoadAndUnload(t *testing.T) {
	f := routerFake(t)
	s, _ := server(t, f, "")
	s.Poll(context.Background())
	gemma := "ggml-org-gemma-3-27b-it-gguf-q4_k_m"
	progress := 0
	if err := s.Load(context.Background(), gemma, func() { progress++ }); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	unloaded, loaded := append([]string{}, f.unloadsAsked...), append([]string{}, f.loadsAsked...)
	f.mu.Unlock()
	if mustJSON(unloaded) != `["unsloth/Qwen4-35B-A3B-GGUF:Q8_0"]` || mustJSON(loaded) != `["ggml-org/gemma-3-27b-it-GGUF:Q4_K_M"]` || progress < 2 {
		t.Fatalf("unloaded %v, loaded %v, progress %d", unloaded, loaded, progress)
	}
	if st, id := Engine(s.Poll(context.Background())); st != "loaded" || id != gemma {
		t.Fatalf("after the switch: %s %s", st, id)
	}
	// Loading the loaded one asks nothing.
	if err := s.Load(context.Background(), gemma, nil); err != nil {
		t.Fatal(err)
	}
	// A load the server marks failed.
	f.mu.Lock()
	f.models[0].failLoad, f.models[0].loadsAfter = true, 1
	f.mu.Unlock()
	if err := s.Load(context.Background(), "unsloth-qwen4-35b-a3b-gguf-q8_0", nil); !errors.Is(err, ErrLoadFailed) {
		t.Fatalf("failed load: %v", err)
	}
	// One that never comes up ends at the deadline.
	f.mu.Lock()
	f.models[0].failLoad, f.models[0].never = false, true
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := s.Load(ctx, "unsloth-qwen4-35b-a3b-gguf-q8_0", nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline: %v", err)
	}
	if err := s.Load(context.Background(), "not-listed", nil); !errors.Is(err, ErrUnknownModel) {
		t.Fatalf("unknown: %v", err)
	}
	if err := s.Unload(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st, _ := Engine(s.Poll(context.Background())); st != "unloaded" {
		t.Fatalf("after unload: %s", st)
	}
}

func TestSingleModelServerDoesNotSwitch(t *testing.T) {
	f := newFakeLlama(t)
	s, _ := server(t, f, "")
	s.Poll(context.Background())
	if err := s.Load(context.Background(), "qwen4-35b-a3b", nil); !errors.Is(err, ErrNotRouter) {
		t.Fatalf("load: %v", err)
	}
	before := len(f.seen())
	if err := s.Unload(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.seen()[before:] {
		if strings.HasPrefix(c, "POST") {
			t.Fatalf("unload on a single-model server asked %s", c)
		}
	}
}

func TestWatchLooksAgainAtOnceWhenKicked(t *testing.T) {
	f := newFakeLlama(t)
	s, err := New(Options{Addr: f.addr(), Every: time.Hour, Log: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan protocol.ServerReport, 4)
	go s.Watch(ctx, func(r protocol.ServerReport) { got <- r })
	s.Trouble()
	select {
	case r := <-got:
		if !r.Reachable {
			t.Fatalf("%+v", r)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a kick did not bring a look at the server")
	}
}
