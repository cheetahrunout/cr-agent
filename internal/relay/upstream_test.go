package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// sink is a link session that keeps what the relay sends.
type sink struct {
	mu     sync.Mutex
	frames []protocol.Frame
}

func (s *sink) Send(f protocol.Frame) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames = append(s.frames, f)
	return nil
}

func (s *sink) Context() context.Context { return context.Background() }

func (s *sink) head() *protocol.ResHead {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.frames {
		if h, ok := f.(*protocol.ResHead); ok {
			return h
		}
	}
	return nil
}

// upstream is a connector's server as the relay sees it.
type upstream struct {
	query   string
	trouble atomic.Int32
}

func (u *upstream) Query(path string) string {
	if path == protocol.PathHealth {
		return ""
	}
	return u.query
}
func (u *upstream) Trouble() { u.trouble.Add(1) }

func TestUpstreamRelay(t *testing.T) {
	var got []string
	var mu sync.Mutex
	code := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, r.URL.RequestURI()+" auth="+r.Header.Get("Authorization"))
		c := code
		mu.Unlock()
		if c == 302 {
			http.Redirect(w, r, "http://elsewhere.invalid/", c)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(c)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	var asked []string
	r := New(func(id string) (string, string, string, bool) {
		asked = append(asked, id)
		return srv.URL, "", "Server/Name:Q8", id != "unknown"
	}, nil)
	r.Client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	up := &upstream{query: "?autoload=false"}
	r.Upstream = up
	run := func(path, body string) *sink {
		s := &sink{}
		req := &protocol.Req{ID: "r-01JCKZ3Q9X8YB7N6M5P4R3S2T3", Path: path, Stream: false}
		if body != "" {
			req.Body = protocol.RawObject(body)
		}
		r.run(context.Background(), s, req)
		return s
	}
	run(protocol.PathChat, `{"model":"server-name-q8","messages":[{"role":"user","content":"x"}]}`)
	run(protocol.PathModels, "")
	run(protocol.PathHealth, "")
	mu.Lock()
	if strings.Join(got, "\n") != "/v1/chat/completions?autoload=false auth=\n/v1/models?autoload=false auth=\n/health auth=" {
		t.Fatalf("relayed:\n%s", strings.Join(got, "\n"))
	}
	mu.Unlock()
	if strings.Join(asked, ",") != "server-name-q8,," {
		t.Fatalf("the target was asked for %q", asked)
	}
	// A 3xx is never relayed as an answer.
	mu.Lock()
	code = 302
	mu.Unlock()
	if h := run(protocol.PathModels, "").head(); h == nil || h.Status != http.StatusBadGateway {
		t.Fatalf("a redirect relayed: %+v", h)
	}
	// A 5xx is relayed, and the server is looked at again.
	mu.Lock()
	code = 500
	mu.Unlock()
	if h := run(protocol.PathModels, "").head(); h == nil || h.Status != 500 || up.trouble.Load() != 1 {
		t.Fatalf("5xx: %+v, trouble %d", h, up.trouble.Load())
	}
	// No answer at all: a local 502, and the server is looked at again.
	srv.Close()
	if h := run(protocol.PathHealth, "").head(); h == nil || h.Status != http.StatusBadGateway || up.trouble.Load() != 2 {
		t.Fatalf("dial error: %+v, trouble %d", h, up.trouble.Load())
	}
	// An id the target does not know is refused here.
	if h := run(protocol.PathChat, `{"model":"unknown","messages":[{"role":"user","content":"x"}]}`).head(); h == nil || h.Status != http.StatusServiceUnavailable {
		t.Fatalf("unknown id: %+v", h)
	}
}

func TestModelOf(t *testing.T) {
	for body, want := range map[string]string{
		`{"model":"qwen4-35b-a3b","messages":[]}`: "qwen4-35b-a3b",
		`{"model":"anna-pc/qwen"}`:                "",
		`{"model":"../etc"}`:                      "",
		`{"model":1}`:                             "",
		`not json`:                                "",
		``:                                        "",
	} {
		if got := modelOf(protocol.RawObject(body)); got != want {
			t.Errorf("%s → %q, want %q", body, got, want)
		}
	}
}
