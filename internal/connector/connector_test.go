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
	"net/http/httptest"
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

// A single-model server names its model by the path given to -m (llama-server b13056): the hub is told the file's name,
// without .gguf and the split suffix; the host's --alias wins. The server is still sent its own name.
func TestSingleModelIDIsTheFileName(t *testing.T) {
	for _, c := range []struct{ path, alias, id string }{
		{`C:\Users\Host\Desktop\AI\models\smollm2-360m-q8_0.gguf`, "", "smollm2-360m-q8_0"},
		{"/models/Qwen4-35B-A3B-UD-Q4_K_XL.gguf", "", "qwen4-35b-a3b-ud-q4_k_xl"},
		{`D:\llm\Qwen4-235B-A22B-Q4_K_M-00001-of-00003.gguf`, "", "qwen4-235b-a22b-q4_k_m"},
		{"/srv/models/big/GLM-5-Q2_K-00001-of-00012.GGUF", "", "glm-5-q2_k"},
		{`C:\Users\Host\models\smollm2-360m-q8_0.gguf`, "my-org/Small-Model:Q8_0", "my-org-small-model-q8_0"},
		{"/models/qwen.gguf", "Qwen4 for everyone", "qwen4-for-everyone"},
	} {
		f := newFakeLlama(t)
		f.path, f.alias = c.path, c.alias
		s, lb := server(t, f, "")
		r := s.Poll(context.Background())
		if len(r.Models) != 1 || r.Models[0].ModelID != c.id {
			t.Errorf("%s (alias %q): %+v, want %q", c.path, c.alias, r.Models, c.id)
			continue
		}
		want := c.alias
		if want == "" {
			want = c.path
		}
		if n, ok := s.Name(c.id); !ok || n != want {
			t.Errorf("%s: the server is sent %q, want its own name %q", c.path, n, want)
		}
		for _, text := range []string{mustJSON(r), lb.String()} {
			if strings.Contains(text, "Host") || strings.Contains(text, `\`) || strings.Contains(text, "/srv") || strings.Contains(text, "/models") {
				t.Errorf("%s: a folder reached the report or the log: %s", c.path, text)
			}
		}
	}
}

// testServer serves recorded answers of a real llama-server b13056 (container-trial/part2/raw, the owner's folders renamed).
func testServer(t *testing.T, routes map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		if m := r.URL.Query().Get("model"); m != "" {
			key += "?model=" + m
		}
		file, ok := routes[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		b, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestRecordedServers(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	single := testServer(t, map[string]string{"/health": "single_props.json", "/v1/models": "single_v1_models.json", "/props": "single_props.json"})
	s, err := New(Options{Addr: strings.TrimPrefix(single.URL, "http://"), Log: log})
	if err != nil {
		t.Fatal(err)
	}
	r := s.Poll(context.Background())
	want := `{"reachable":true,"router":false,"slots":4,"build":"b13056-d7e1e799b","models":[{"model_id":"smollm2-360m-q8_0","state":"loaded","ctx":8192,"vision":false}]}`
	if got := mustJSON(r); got != want {
		t.Fatalf("single:\n%s\nwant\n%s", got, want)
	}
	router := testServer(t, map[string]string{"/health": "router_props.json", "/v1/models": "router_models.json", "/props": "router_props.json",
		"/props?model=smollm2-360m-q8_0": "router_props_model.json"})
	s, err = New(Options{Addr: strings.TrimPrefix(router.URL, "http://"), Log: log})
	if err != nil {
		t.Fatal(err)
	}
	r = s.Poll(context.Background())
	// -c 16384 -np 4: one person's share is 4,096 for the loaded model and for the ones not loaded, not their training length.
	// The router also lists the Hugging Face cache: those are the server's models too.
	want = `{"reachable":true,"router":true,"slots":4,"build":"b13056-d7e1e799b","models":[` +
		`{"model_id":"second-small.q8_0","state":"unloaded","ctx":4096,"vision":false},` +
		`{"model_id":"smollm2-360m-q8_0","state":"loaded","ctx":4096,"vision":false},` +
		`{"model_id":"unsloth-qwen3.8-flash-next-gguf-iq4_xs","state":"unloaded","ctx":4096,"vision":true},` +
		`{"model_id":"unsloth-qwen4-35b-a3b-gguf-q4_k_xl","state":"unloaded","ctx":4096,"vision":true}]}`
	if got := mustJSON(r); got != want {
		t.Fatalf("router:\n%s\nwant\n%s", got, want)
	}
}

// llama.cpp answers an unload at once and stops the instance after; with --models-max 1 a load posted before the old model
// is out gets 500 "model limit reached". The switch waits for the old model, and asks again while the limit is reached.
func TestRouterLoadWaitsForTheOldModelAtTheLimit(t *testing.T) {
	f := routerFake(t)
	f.maxInstances, f.unloadReads = 1, 4
	s, lb := server(t, f, "")
	s.Poll(context.Background())
	gemma := "ggml-org-gemma-3-27b-it-gguf-q4_k_m"
	if err := s.Load(context.Background(), gemma, nil); err != nil {
		t.Fatalf("load at the limit: %v\n%s", err, lb.String())
	}
	f.mu.Lock()
	loads := len(f.loadsAsked)
	f.mu.Unlock()
	if loads != 1 {
		t.Fatalf("%d loads posted: the load did not wait for the old model to go", loads)
	}
	// An instance the agent did not unload (the server's own, still stopping) keeps the limit reached for a while: asked again.
	f.mu.Lock()
	f.models[1].state, f.busy = "unloaded", 1
	f.loadsAsked = nil
	f.mu.Unlock()
	go func() {
		time.Sleep(60 * time.Millisecond)
		f.mu.Lock()
		f.busy = 0
		f.mu.Unlock()
	}()
	if err := s.Load(context.Background(), gemma, nil); err != nil {
		t.Fatalf("load after the limit cleared: %v", err)
	}
	f.mu.Lock()
	loads = len(f.loadsAsked)
	f.mu.Unlock()
	if loads < 2 {
		t.Fatalf("%d loads posted: the limit error was not asked again", loads)
	}
	// A limit that does not clear ends at the deadline.
	f.mu.Lock()
	f.models[0].state, f.models[1].state, f.busy = "unloaded", "unloaded", 1
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := s.Load(ctx, gemma, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("limit for good: %v", err)
	}
}

func TestRouterUnloadReturnsWhenTheModelIsOut(t *testing.T) {
	f := routerFake(t)
	f.unloadReads = 5
	s, _ := server(t, f, "")
	s.Poll(context.Background())
	if err := s.Unload(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	st := f.models[0].state
	f.mu.Unlock()
	if st != "unloaded" {
		t.Fatalf("Unload returned while the model was %s", st)
	}
	// Never out: the deadline ends it.
	f.mu.Lock()
	f.models[0].state = "loaded"
	f.unloadReads = 1000000
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := s.Unload(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an unload that never ends: %v", err)
	}
}

// llama.cpp marks a model it was told to unload while loading as failed (exit code 99) until it loads again. When the agent
// asked for that unload, it is not a failed load: unloaded. A failure the server came to by itself stays failed.
func TestModelUnloadedWhileLoadingIsNotFailed(t *testing.T) {
	f := routerFake(t)
	f.models[1].state, f.models[1].never = "loading", true
	f.models[0].state = "unloaded"
	s, _ := server(t, f, "")
	s.Poll(context.Background())
	if err := s.Unload(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	failed := f.models[1].failed
	f.mu.Unlock()
	if !failed {
		t.Fatal("the fake did not mark the model failed as llama.cpp does")
	}
	r := s.Poll(context.Background())
	if r.Models[1].State != "unloaded" || r.Models[2].State != "failed" {
		t.Fatalf("after the agent's unload during the load: %+v", r.Models)
	}
	// Loaded again, then failed by the server itself: failed.
	f.mu.Lock()
	f.models[1].never, f.models[1].failLoad, f.models[1].loadsAfter = false, true, 1
	f.mu.Unlock()
	if err := s.Load(context.Background(), "ggml-org-gemma-3-27b-it-gguf-q4_k_m", nil); !errors.Is(err, ErrLoadFailed) {
		t.Fatalf("a failing load: %v", err)
	}
	if r := s.Poll(context.Background()); r.Models[1].State != "failed" {
		t.Fatalf("the server's own failure: %+v", r.Models[1])
	}
}

// After a restart with nothing loaded the slots come from the router's -np, which every model's command line holds; when
// nothing says them, the count last read stays.
func TestRouterSlotsWithNothingLoaded(t *testing.T) {
	f := routerFake(t)
	for _, m := range f.models {
		m.state = "unloaded"
		m.args = []string{"llama-server.exe", "--ctx-size", "65536", "--parallel", "3"}
	}
	s, _ := server(t, f, "")
	if r := s.Poll(context.Background()); r.Slots != 3 {
		t.Fatalf("slots %d from -np", r.Slots)
	}
	f.mu.Lock()
	for _, m := range f.models {
		m.args = nil
	}
	f.mu.Unlock()
	if r := s.Poll(context.Background()); r.Slots != 3 {
		t.Fatalf("slots %d: the last count was not kept", r.Slots)
	}
	// A single-model server that stops saying its slots keeps the last count too.
	g := newFakeLlama(t)
	sg, _ := server(t, g, "")
	if r := sg.Poll(context.Background()); r.Slots != 4 {
		t.Fatal(r.Slots)
	}
	g.mu.Lock()
	g.slots = 0
	g.mu.Unlock()
	if r := sg.Poll(context.Background()); r.Slots != 4 {
		t.Fatalf("slots %d after the server stopped saying them", r.Slots)
	}
}

// The context of one person: for a model not loaded, the router's -c over -np (not the training length); for a loaded one
// with a unified cache (-kvu, or no -np), the cache over the slots, not what each slot claims.
func TestRouterContextPerPerson(t *testing.T) {
	f := routerFake(t)
	f.models = []*fakeModel{
		{name: "split", state: "unloaded", ctxLen: 262144, args: []string{"x", "--ctx-size", "131072", "--parallel", "4"}},
		{name: "short", state: "unloaded", ctxLen: 8192, args: []string{"x", "-c", "65536", "-np", "2"}},
		{name: "unified", state: "loaded", ctxLen: 262144, slotCtx: 131072, slots: 4, args: []string{"x", "--ctx-size=131072", "-kvu", "--parallel", "4"}},
		{name: "auto", state: "loaded", ctxLen: 262144, slotCtx: 65536, slots: 4, args: []string{"x", "--ctx-size", "65536"}},
		{name: "whole", state: "unloaded", ctxLen: 32768, args: []string{"x", "--parallel", "2"}},
		{name: "unsaid", state: "unloaded", ctxLen: 40960, args: []string{"x", "--ctx-size", "65536"}},
	}
	s, _ := server(t, f, "")
	want := map[string]int{"split": 32768, "short": 8192, "unified": 32768, "auto": 16384, "whole": 16384, "unsaid": 40960}
	for _, m := range s.Poll(context.Background()).Models {
		if m.Ctx != want[m.ModelID] {
			t.Errorf("%s: ctx %d, want %d", m.ModelID, m.Ctx, want[m.ModelID])
		}
	}
	// A model that ran is offered with the share read then, once it is out and its command line says nothing more.
	f.mu.Lock()
	f.models[3].state = "unloaded"
	f.mu.Unlock()
	for _, m := range s.Poll(context.Background()).Models {
		if m.ModelID == "auto" && m.Ctx != 16384 {
			t.Fatalf("auto after it ran: %d", m.Ctx)
		}
	}
}
