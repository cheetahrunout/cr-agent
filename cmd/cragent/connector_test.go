package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/store"
)

// The mode is chosen on the PC: CR_SERVER, strictly checked, wins; then the tray's stored choice; else managed.
func TestServerChoice(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	addr, key, fromEnv, err := serverChoice(env(map[string]string{"CR_SERVER": "Llama:8080", "CR_SERVER_KEY_FILE": "/run/secrets/llama_key"}), store.Config{ServerAddr: "10.0.0.2:9000"})
	if err != nil || addr != "llama:8080" || key != "/run/secrets/llama_key" || !fromEnv {
		t.Fatalf("env: %q %q %v %v", addr, key, fromEnv, err)
	}
	addr, key, fromEnv, err = serverChoice(env(nil), store.Config{ServerAddr: "10.0.0.2:9000", ServerKeyFile: `C:\keys\llama.txt`})
	if err != nil || addr != "10.0.0.2:9000" || key != `C:\keys\llama.txt` || fromEnv {
		t.Fatalf("tray: %q %q %v %v", addr, key, fromEnv, err)
	}
	if addr, _, _, err := serverChoice(env(nil), store.Config{}); err != nil || addr != "" {
		t.Fatalf("managed: %q %v", addr, err)
	}
	for _, bad := range []string{"http://llama:8080", "llama:8080/v1", "user@llama:8080", "llama", "llama:99999", "llama:8080?x"} {
		if _, _, _, err := serverChoice(env(map[string]string{"CR_SERVER": bad}), store.Config{}); err == nil || !strings.Contains(err.Error(), "CR_SERVER") {
			t.Errorf("CR_SERVER=%q accepted: %v", bad, err)
		}
	}
	// A changed config.json is checked again too.
	if _, _, _, err := serverChoice(env(nil), store.Config{ServerAddr: "evil.example/x:80"}); err == nil {
		t.Error("a stored address with a path accepted")
	}
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// The key file's key goes to the server as Bearer and into no log line; an unreadable file leaves the agent without a key.
func TestServerKeyFile(t *testing.T) {
	const key = "sk-from-the-docker-secret-42"
	var auth []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(200)
		w.Write([]byte(`{"data":[]}`))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "llama_key")
	if err := os.WriteFile(path, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lb := &lockedBuf{}
	log := slog.New(slog.NewJSONHandler(lb, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s, err := newServer(strings.TrimPrefix(srv.URL, "http://"), path, log)
	if err != nil {
		t.Fatal(err)
	}
	s.Poll(context.Background())
	mu.Lock()
	if len(auth) < 2 || auth[1] != "Bearer "+key {
		t.Fatalf("auth %q", auth)
	}
	mu.Unlock()
	s2, err := newServer(strings.TrimPrefix(srv.URL, "http://"), filepath.Join(t.TempDir(), "missing"), log)
	if err != nil || s2.Key() != "" {
		t.Fatalf("missing key file: %v", err)
	}
	lb.mu.Lock()
	defer lb.mu.Unlock()
	if strings.Contains(lb.b.String(), key) || !strings.Contains(lb.b.String(), "key of the host's own server is not used") {
		t.Fatalf("log:\n%s", lb.b.String())
	}
}

// A server chosen on the command line wins over CR_SERVER: --own-server is saved and read back, --managed ignores it.
func TestTypedServerWinsOverTheVariable(t *testing.T) {
	t.Setenv("CR_SERVER", "10.0.0.9:8080")
	t.Setenv("CR_SERVER_KEY_FILE", `C:\keys\variable.txt`)
	if addr, _, _, _ := serverChoice(options{managedAgain: true}.getenv, store.Config{}); addr != "" {
		t.Fatalf("--managed kept CR_SERVER: %s", addr)
	}
	o := options{ownServer: "127.0.0.1:8080", serverKeyFile: `C:\keys\typed.txt`}
	addr, key, fromEnv, err := serverChoice(o.getenv, store.Config{ServerAddr: "127.0.0.1:8080", ServerKeyFile: `C:\keys\typed.txt`})
	if err != nil || addr != "127.0.0.1:8080" || key != `C:\keys\typed.txt` || fromEnv {
		t.Fatalf("--own-server: %s %s %v %v", addr, key, fromEnv, err)
	}
	if addr, _, fromEnv, _ := serverChoice(options{}.getenv, store.Config{}); addr != "10.0.0.9:8080" || !fromEnv {
		t.Fatalf("the variable alone: %s %v", addr, fromEnv)
	}
}
