package relay

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// engine is a fake llama-server that keeps the chat bodies it was sent.
type engine struct {
	mu     sync.Mutex
	bodies [][]byte
	srv    *httptest.Server
}

func newEngine(t *testing.T) *engine {
	e := &engine{}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.Write([]byte(`{}`))
			return
		}
		b, _ := io.ReadAll(r.Body)
		e.mu.Lock()
		e.bodies = append(e.bodies, b)
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"choices":[]}`))
	}))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *engine) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.bodies)
}

func (e *engine) last() map[string]any {
	e.mu.Lock()
	defer e.mu.Unlock()
	var m map[string]any
	if len(e.bodies) > 0 {
		json.Unmarshal(e.bodies[len(e.bodies)-1], &m)
	}
	return m
}

func (e *engine) relay() *Relay {
	return New(func(string) (string, string, string, bool) { return e.srv.URL, "k", "the-model", true }, nil)
}

// end waits for the request's res.end and returns it with its res.head.
func (s *sink) end(t *testing.T, id string) (*protocol.ResHead, *protocol.ResEnd) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		var h *protocol.ResHead
		for _, f := range s.frames {
			switch f := f.(type) {
			case *protocol.ResHead:
				if f.ID == id {
					h = f
				}
			case *protocol.ResEnd:
				if f.ID == id {
					s.mu.Unlock()
					return h, f
				}
			}
		}
		s.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no res.end for %s", id)
	return nil, nil
}

const rid = "r-01JCKZ3Q9X8YB7N6M5P4R3S2T3"

// split cuts a body into base64 parts of at most 144 KiB of bytes each, as the hub does.
func split(body []byte) []string {
	var parts []string
	for len(body) > 0 {
		n := min(len(body), 144<<10)
		parts = append(parts, base64.StdEncoding.EncodeToString(body[:n]))
		body = body[n:]
	}
	return parts
}

func chatBody(size int) []byte {
	head, tail := `{"messages":[{"role":"user","content":"`, `"}]}`
	return []byte(head + strings.Repeat("a", size-len(head)-len(tail)) + tail)
}

func startParts(r *Relay, s *sink, id string, n int) {
	r.Handle(s, &protocol.Req{ID: id, Path: protocol.PathChat, Stream: false, BodyParts: &n})
}

func TestPartsInOrder(t *testing.T) {
	e := newEngine(t)
	r := e.relay()
	s := &sink{}
	body := chatBody(400 << 10)
	parts := split(body)
	startParts(r, s, rid, len(parts))
	for i, p := range parts {
		if !r.Part(&protocol.ReqBody{ID: rid, Seq: i, Data: p}) {
			t.Fatalf("part %d not taken", i)
		}
	}
	h, end := s.end(t, rid)
	if h == nil || h.Status != 200 || end.Reason != protocol.ReasonDone || e.count() != 1 {
		t.Fatalf("head %+v end %+v engine calls %d", h, end, e.count())
	}
	msgs := e.last()["messages"].([]any)
	if c := msgs[0].(map[string]any)["content"].(string); len(c) != len(body)-len(`{"messages":[{"role":"user","content":""}]}`) || e.last()["model"] != "the-model" {
		t.Fatalf("the engine got a body of another size: %d", len(c))
	}
	if r.Part(&protocol.ReqBody{ID: rid, Seq: len(parts), Data: parts[0]}) {
		t.Fatal("a part after the request ended was taken")
	}
}

func refused(t *testing.T, s *sink, id string, status int, code string) {
	t.Helper()
	h, end := s.end(t, id)
	if h == nil || h.Status != status || end.Reason != protocol.ReasonError || end.Error != code {
		t.Fatalf("want %d %s, got head %+v end %+v", status, code, h, end)
	}
}

func TestPartsOutOfOrderAndDuplicate(t *testing.T) {
	e := newEngine(t)
	r := e.relay()
	parts := split(chatBody(300 << 10))

	s := &sink{}
	startParts(r, s, rid, len(parts))
	r.Part(&protocol.ReqBody{ID: rid, Seq: 1, Data: parts[1]})
	refused(t, s, rid, 400, "invalid_request")
	r.Wait()
	if r.Part(&protocol.ReqBody{ID: rid, Seq: 0, Data: parts[0]}) {
		t.Fatal("a part was taken after the request failed")
	}

	s = &sink{}
	startParts(r, s, rid, len(parts))
	r.Part(&protocol.ReqBody{ID: rid, Seq: 0, Data: parts[0]})
	r.Part(&protocol.ReqBody{ID: rid, Seq: 0, Data: parts[0]})
	refused(t, s, rid, 400, "invalid_request")

	s = &sink{}
	startParts(r, s, rid, 2)
	r.Part(&protocol.ReqBody{ID: rid, Seq: 0, Data: "not base64!"})
	refused(t, s, rid, 400, "invalid_request")
	r.Wait()
	if e.count() != 0 || len(r.Inflight()) != 0 {
		t.Fatalf("engine calls %d, in flight %v", e.count(), r.Inflight())
	}
}

func TestPartMissingTimesOut(t *testing.T) {
	e := newEngine(t)
	r := e.relay()
	r.PartTimeout = 150 * time.Millisecond
	s := &sink{}
	parts := split(chatBody(200 << 10))
	t0 := time.Now()
	startParts(r, s, rid, len(parts))
	r.Part(&protocol.ReqBody{ID: rid, Seq: 0, Data: parts[0]})
	refused(t, s, rid, 400, "invalid_request")
	if d := time.Since(t0); d < 150*time.Millisecond {
		t.Fatalf("ended after %v, before the time limit", d)
	}
	r.Wait()
	if e.count() != 0 || len(r.Inflight()) != 0 {
		t.Fatal("the request was not let go of")
	}
	if PartTimeout != 30*time.Second {
		t.Fatalf("the time limit is %v", PartTimeout)
	}
}

func TestPartsTooManyAndTooLarge(t *testing.T) {
	// 128 parts is the most a req may name; 129 is refused by the decoder as too large.
	for n, want := range map[int]bool{128: true, 129: false} {
		f, err := protocol.Decode([]byte(`{"v":1,"t":"req","id":"` + rid + `","path":"/v1/chat/completions","stream":false,"body_parts":` + itoa(n) + `}`))
		var re *protocol.ReqError
		switch {
		case want && (err != nil || *f.(*protocol.Req).BodyParts != n):
			t.Fatalf("%d parts refused: %v", n, err)
		case !want && (!errors.As(err, &re) || re.Status != 413 || re.Code != "request_too_large"):
			t.Fatalf("%d parts: %v", n, err)
		}
	}

	e := newEngine(t)
	r := e.relay()
	// A body just at 8 MiB is taken, in 57 parts; one byte more is refused as it arrives, and the engine never sees it.
	for size, ok := range map[int]bool{MaxBody: true, MaxBody + 1: false} {
		s := &sink{}
		parts := split(chatBody(size))
		startParts(r, s, rid, len(parts))
		for i, p := range parts {
			r.Part(&protocol.ReqBody{ID: rid, Seq: i, Data: p})
		}
		if ok {
			h, end := s.end(t, rid)
			if h.Status != 200 || end.Reason != protocol.ReasonDone {
				t.Fatalf("a body of %d bytes: %+v %+v", size, h, end)
			}
		} else {
			refused(t, s, rid, 413, "request_too_large")
		}
		r.Wait()
	}
	if e.count() != 1 {
		t.Fatalf("engine calls %d", e.count())
	}
	// An inline body over 8 MiB is refused the same way (ruling B7's checks).
	if _, status, code, _ := rewriteBody(chatBody(MaxBody+1), "a", false); status != 413 || code != "request_too_large" {
		t.Fatalf("inline over 8 MiB: %d %s", status, code)
	}
	if _, status, _, _ := rewriteBody(chatBody(MaxBody), "a", false); status != 0 {
		t.Fatalf("inline at 8 MiB: %d", status)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestPartsCancelMidway(t *testing.T) {
	e := newEngine(t)
	r := e.relay()
	s := &sink{}
	parts := split(chatBody(300 << 10))
	startParts(r, s, rid, len(parts))
	r.Part(&protocol.ReqBody{ID: rid, Seq: 0, Data: parts[0]})
	if !r.Cancel(rid) {
		t.Fatal("the request being assembled is not known to cancel")
	}
	_, end := s.end(t, rid)
	if end.Reason != protocol.ReasonCancelled {
		t.Fatalf("end %+v", end)
	}
	r.Wait()
	if r.Part(&protocol.ReqBody{ID: rid, Seq: 1, Data: parts[1]}) || e.count() != 0 || len(r.Inflight()) != 0 {
		t.Fatal("the cancelled request still holds its parts")
	}

	// A lost socket ends the assembly too.
	ctx, lose := context.WithCancel(context.Background())
	cs := &ctxSink{ctx: ctx}
	n := 2
	r.Handle(cs, &protocol.Req{ID: rid, Path: protocol.PathChat, BodyParts: &n})
	lose()
	r.Wait()
	if len(r.Inflight()) != 0 {
		t.Fatal("the request outlived its socket")
	}
}

type ctxSink struct {
	sink
	ctx context.Context
}

func (s *ctxSink) Context() context.Context { return s.ctx }

// At most MaxAssembling bodies are assembled at once: the memory a hub can make the agent hold is bounded.
func TestPartsBounded(t *testing.T) {
	e := newEngine(t)
	r := e.relay()
	r.PartTimeout = time.Minute
	s := &sink{}
	ids := []string{}
	for i := 0; i <= MaxAssembling; i++ {
		id := "r-01JCKZ3Q9X8YB7N6M5P4R3S2" + string(rune('A'+i)) + "0"
		ids = append(ids, id)
		startParts(r, s, id, 2)
	}
	refused(t, s, ids[MaxAssembling], 503, "machine_busy")
	r.CancelAll()
	r.Wait()
}

// The golden pair: a req with body_parts and its one req.body, as the hub sends them.
func TestPartsGoldenPair(t *testing.T) {
	var frames []protocol.Frame
	for _, name := range []string{"req-chat-parts.json", "req-body.json"} {
		raw, err := os.ReadFile(filepath.Join("../../protocol/golden", name))
		if err != nil {
			t.Fatal(err)
		}
		f, err := protocol.Decode(raw)
		if err != nil {
			t.Fatal(err)
		}
		frames = append(frames, f)
	}
	e := newEngine(t)
	r := e.relay()
	s := &sink{}
	req := frames[0].(*protocol.Req)
	r.Handle(s, req)
	if !r.Part(frames[1].(*protocol.ReqBody)) {
		t.Fatal("the golden part was not taken")
	}
	if _, end := s.end(t, req.ID); end.Reason != protocol.ReasonDone {
		t.Fatalf("end %+v", end)
	}
	m := e.last()
	if m["reasoning_effort"] != "high" || m["chat_template_kwargs"].(map[string]any)["enable_thinking"] != true || m["model"] != "the-model" {
		t.Fatalf("the engine got %v", m)
	}
}
