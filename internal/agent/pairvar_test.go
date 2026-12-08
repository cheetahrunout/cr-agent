package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/pairing"
	"github.com/cheetahrunout/cr-agent/internal/store"
)

// plainProtector stands in for DPAPI or the secrets file, so the test runs the same on every platform.
type plainProtector struct{}

func (plainProtector) Protect(_ string, b []byte) ([]byte, error) {
	return append([]byte(nil), b...), nil
}
func (plainProtector) Unprotect(_ string, b []byte) ([]byte, error) {
	return append([]byte(nil), b...), nil
}

// pairHub mirrors the hub's POST /agent/pair for one code (hub/src/web/pairing.ts): the first key binds the code, a repeat of
// the request that paired gets the same answer, anything else is pairing_code_invalid.
type pairHub struct {
	t     *testing.T
	srv   *httptest.Server
	code  string
	st    func() *store.Store // the agent's store, to see the key saved before the hub is asked
	mu    sync.Mutex
	bound string // the key id the code is bound to
	posts []string
	binds int
}

func newPairHub(t *testing.T, code string) *pairHub {
	h := &pairHub{t: t, code: code}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/agent/pair" {
			http.NotFound(w, r)
			return
		}
		var b struct {
			Code      string `json:"code"`
			KeyID     string `json:"key_id"`
			KeySecret string `json:"key_secret"`
		}
		json.NewDecoder(r.Body).Decode(&b)
		h.mu.Lock()
		defer h.mu.Unlock()
		h.posts = append(h.posts, b.KeyID)
		if h.st != nil {
			// The key is on disk before the hub hears of it.
			raw, err := h.st().ReadSecret(store.SecretPendingPair)
			if err != nil || !strings.Contains(string(raw), b.KeyID) {
				t.Errorf("the key %s was sent before it was saved as pending", b.KeyID)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case b.Code != h.code:
			w.WriteHeader(404)
			w.Write([]byte(`{"error":{"code":"pairing_code_invalid"}}`))
		case h.bound == "" || h.bound == b.KeyID:
			if h.bound == "" {
				h.binds++
			}
			h.bound = b.KeyID
			w.Write([]byte(`{"machine_id":"01JCKZ3Q9X8YB7N6M5P4R3S2T7","slug":"dev-box"}`))
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{"error":{"code":"pairing_code_invalid"}}`))
		}
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *pairHub) ws() string { return "ws" + strings.TrimPrefix(h.srv.URL, "http") + "/agent" }

func (h *pairHub) postCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.posts)
}

// lostAnswer is a transport whose first answer is lost on the way back: the hub did the work, the agent never heard.
type lostAnswer struct {
	mu   sync.Mutex
	lost bool
}

func (l *lostAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil && !l.lost {
		l.lost = true
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return nil, errors.New("connection reset")
	}
	return resp, err
}

// started is the agent as a fresh start finds it: a new process on the same state folder.
func started(t *testing.T, dir string) (*Agent, *store.Store) {
	t.Helper()
	st, err := store.OpenWith(dir, plainProtector{})
	if err != nil {
		t.Fatal(err)
	}
	a := New(Config{Version: "0.2.9", Store: st, Log: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	t.Cleanup(a.Shutdown)
	return a, st
}

func TestPairByCodeAcrossRestarts(t *testing.T) {
	const code = "K7M29QWDX3"
	h := newPairHub(t, code)
	dir := t.TempDir()

	// First start: the hub pairs, the answer is lost, and the process ends before it knows.
	a1, st1 := started(t, dir)
	h.st = func() *store.Store { return st1 }
	_, err := a1.PairByCode(context.Background(), h.ws(), code, &pairing.Client{HTTP: &http.Client{Transport: &lostAnswer{}}}, nil)
	if err == nil || pairing.Final(err) {
		t.Fatalf("a lost answer: %v", err)
	}
	if st1.Paired() || h.binds != 1 {
		t.Fatalf("paired %v, binds %d", st1.Paired(), h.binds)
	}
	a1.Shutdown()

	// Restart: the pending key is presented again, and the hub answers the same; the code is not spent twice.
	a2, st2 := started(t, dir)
	h.st = func() *store.Store { return st2 }
	res, err := a2.PairByCode(context.Background(), h.ws(), code, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a2.Disconnect()
	if h.binds != 1 || len(h.posts) != 2 || h.posts[0] != h.posts[1] || res.KeyID != h.posts[0] {
		t.Fatalf("binds %d, posts %v, key %s", h.binds, h.posts, res.KeyID)
	}
	key, err := st2.MachineKey()
	if err != nil || key != res.Key || !strings.Contains(key, h.posts[0]) {
		t.Fatalf("stored key: %v", err)
	}
	if _, err := st2.ReadSecret(store.SecretPendingPair); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the pending key was kept: %v", err)
	}

	// Restart with the same, now stale, code still set: it is ignored, and the hub hears nothing.
	a3, _ := started(t, dir)
	h.st = nil
	if _, err := a3.PairByCode(context.Background(), h.ws(), code, nil, nil); !errors.Is(err, ErrPairCodeIgnored) {
		t.Fatalf("stale code: %v", err)
	}
	if h.postCount() != 2 {
		t.Fatal("a stale code reached the hub")
	}
}

func TestPairByCodeRefusedStaysUnpaired(t *testing.T) {
	h := newPairHub(t, "K7M29QWDX3")
	dir := t.TempDir()
	a, st := started(t, dir)
	h.st = func() *store.Store { return st }
	_, err := a.PairByCode(context.Background(), h.ws(), "ABCD1234EF", nil, nil)
	var pe *pairing.Error
	if !errors.As(err, &pe) || pe.Problem != pairing.ProblemInvalid || !pairing.Final(err) {
		t.Fatalf("refused: %v", err)
	}
	if st.Paired() || st.Config().PairCodeRefused == "" {
		t.Fatalf("paired %v, refused %q", st.Paired(), st.Config().PairCodeRefused)
	}
	if _, err := st.ReadSecret(store.SecretPendingPair); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("the pending key of a refused code was kept")
	}
	// A restart with the same refused code does not spend another attempt on it.
	a2, _ := started(t, dir)
	h.st = nil
	if _, err := a2.PairByCode(context.Background(), h.ws(), "ABCD1234EF", nil, nil); !errors.Is(err, ErrPairCodeIgnored) {
		t.Fatalf("refused code again: %v", err)
	}
	if h.postCount() != 1 {
		t.Fatal("a refused code was tried again")
	}
	// A new code from the hub is used.
	a3, st3 := started(t, dir)
	h.st = func() *store.Store { return st3 }
	if _, err := a3.PairByCode(context.Background(), h.ws(), "K7M29QWDX3", nil, nil); err != nil {
		t.Fatal(err)
	}
	a3.Disconnect()
	if !st3.Paired() || st3.Config().PairCodeRefused != "" {
		t.Fatal("the new code did not pair")
	}
}
