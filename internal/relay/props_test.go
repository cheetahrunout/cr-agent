package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// fullProps is what b13056's /props holds, with every field the answer must leave out.
func fullProps(template string) string {
	b, _ := json.Marshal(map[string]any{
		"default_generation_settings": map[string]any{"params": map[string]any{"temperature": 0.8}, "n_ctx": 32768},
		"total_slots":                 2, "model_alias": "the-model", "model_path": `C:\Users\host\models\secret.gguf`,
		"modalities":    map[string]any{"vision": true, "audio": false},
		"chat_template": template, "chat_template_tool_use": "tools",
		"chat_template_caps": map[string]any{"supports_tools": true}, "bos_token": "<s>",
		"build_info": "b13056-d7e1e799b", "slots": []any{map[string]any{"prompt": "a secret prompt"}},
		"is_sleeping": false,
	})
	return string(b)
}

func bodyOf(s *sink, id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	for _, f := range s.frames {
		if d, ok := f.(*protocol.ResData); ok && d.ID == id {
			for _, x := range d.D {
				b.WriteString(x)
			}
		}
	}
	return b.String()
}

func TestPropsManaged(t *testing.T) {
	template := "{% if enable_thinking %}<think>{% endif %}"
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.RequestURI()+" "+r.Method+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(fullProps(template)))
	}))
	defer srv.Close()
	loaded := true
	r := New(func(string) (string, string, string, bool) { return srv.URL, "launch-key", "qwen3-14b", loaded }, nil)
	ask := func(model string) *sink {
		s := &sink{}
		r.run(context.Background(), s, &protocol.Req{ID: rid, Path: protocol.PathProps, Model: model})
		return s
	}
	s := ask("qwen3-14b")
	h, end := s.end(t, rid)
	if h.Status != 200 || h.CType != "application/json" || end.Reason != protocol.ReasonDone {
		t.Fatalf("head %+v end %+v", h, end)
	}
	want := `{"chat_template":"{% if enable_thinking %}\u003cthink\u003e{% endif %}","chat_template_truncated":false,"n_ctx":32768,"modalities":{"vision":true},"model_alias":"qwen3-14b"}`
	if got := bodyOf(s, rid); got != want {
		t.Fatalf("answer\n%s\nwant\n%s", got, want)
	}
	if asked[0] != "/props GET Bearer launch-key" {
		t.Fatalf("asked %v", asked)
	}
	// Another model than the loaded one, or nothing loaded: 404, and the hub serves what it cached.
	for _, m := range []string{"other-model"} {
		h, end := ask(m).end(t, rid)
		if h.Status != 404 || end.Reason != protocol.ReasonDone {
			t.Fatalf("%s: %+v %+v", m, h, end)
		}
	}
	loaded = false
	if h, _ := ask("qwen3-14b").end(t, rid); h.Status != 404 {
		t.Fatalf("not loaded: %+v", h)
	}
	loaded = true
	// Strata's bridge has no /props: 404 without asking it.
	r.Engine = func() string { return protocol.EngineStrata }
	n := len(asked)
	if h, _ := ask("qwen3-14b").end(t, rid); h.Status != 404 || len(asked) != n {
		t.Fatalf("strata: %+v, asked %d", h, len(asked)-n)
	}
}

func TestPropsTemplateCap(t *testing.T) {
	// 200 KiB of a two-byte character: cut at 128 KiB on a character boundary, and flagged.
	template := strings.Repeat("é", 100<<10)
	exact := strings.Repeat("a", maxTemplate)
	for tmpl, trunc := range map[string]bool{template: true, exact: false, exact + "b": true} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(fullProps(tmpl))) }))
		r := New(func(string) (string, string, string, bool) { return srv.URL, "", "m", true }, nil)
		s := &sink{}
		r.run(context.Background(), s, &protocol.Req{ID: rid, Path: protocol.PathProps, Model: "m"})
		s.end(t, rid)
		var a PropsAnswer
		if err := json.Unmarshal([]byte(bodyOf(s, rid)), &a); err != nil {
			t.Fatal(err)
		}
		if a.ChatTemplateTruncated != trunc || len(a.ChatTemplate) > maxTemplate || !utf8.ValidString(a.ChatTemplate) ||
			!strings.HasPrefix(tmpl, a.ChatTemplate) || (!trunc && a.ChatTemplate != tmpl) {
			t.Fatalf("template of %d bytes: %d bytes back, truncated %v", len(tmpl), len(a.ChatTemplate), a.ChatTemplateTruncated)
		}
		srv.Close()
	}
}

type ownServer struct {
	upstream
	perPerson int
}

func (o *ownServer) PerPerson(string) (int, bool) { return o.perPerson, o.perPerson > 0 }

func TestPropsConnector(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	code := 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.RequestURI())
		c := code
		mu.Unlock()
		w.WriteHeader(c)
		w.Write([]byte(fullProps("tmpl")))
	}))
	defer srv.Close()
	r := New(func(id string) (string, string, string, bool) {
		if id == "my-org-small-model-q8_0" {
			return srv.URL, "", "my-org/Small Model:Q8_0", true
		}
		return srv.URL, "", "", id == ""
	}, nil)
	up := &ownServer{upstream: upstream{query: "?autoload=false"}, perPerson: 4096}
	r.Upstream = up
	ask := func(model string) *sink {
		s := &sink{}
		r.run(context.Background(), s, &protocol.Req{ID: rid, Path: protocol.PathProps, Model: model})
		return s
	}
	s := ask("my-org-small-model-q8_0")
	if h, _ := s.end(t, rid); h.Status != 200 {
		t.Fatalf("head %+v", h)
	}
	// The server's own name goes only to the server; the hub sees its own id, and the context each person gets.
	if got := bodyOf(s, rid); got != `{"chat_template":"tmpl","chat_template_truncated":false,"n_ctx":4096,"modalities":{"vision":true},"model_alias":"my-org-small-model-q8_0"}` {
		t.Fatalf("answer %s", got)
	}
	if asked[0] != "/props?model=my-org%2FSmall+Model%3AQ8_0&autoload=false" {
		t.Fatalf("asked %v", asked)
	}
	for _, m := range []string{"unknown-id", ""} {
		if h, _ := ask(m).end(t, rid); h.Status != 404 {
			t.Fatalf("%q: %+v", m, h)
		}
	}
	// A router holding the model unloaded answers an error: 404, never a load.
	mu.Lock()
	code = 400
	mu.Unlock()
	if h, _ := ask("my-org-small-model-q8_0").end(t, rid); h.Status != 404 {
		t.Fatalf("unloaded on the server: %+v", h)
	}
	up.perPerson = 0
	mu.Lock()
	code = 200
	mu.Unlock()
	s = ask("my-org-small-model-q8_0")
	s.end(t, rid)
	if !strings.Contains(bodyOf(s, rid), `"n_ctx":32768`) {
		t.Fatalf("without the report's figure the server's own is used: %s", bodyOf(s, rid))
	}
}

func TestPropsDecode(t *testing.T) {
	for frame, ok := range map[string]bool{
		`{"v":1,"t":"req","id":"` + rid + `","path":"/props","stream":false,"model":"qwen3-14b"}`:                    true,
		`{"v":1,"t":"req","id":"` + rid + `","path":"/props","stream":false}`:                                        true,
		`{"v":1,"t":"req","id":"` + rid + `","path":"/props","stream":false,"model":"../x"}`:                         false,
		`{"v":1,"t":"req","id":"` + rid + `","path":"/props","stream":false,"body":{}}`:                              false,
		`{"v":1,"t":"req","id":"` + rid + `","path":"/v1/models","stream":false,"model":"qwen3-14b"}`:                false,
		`{"v":1,"t":"req","id":"` + rid + `","path":"/props?model=x","stream":false}`:                                false,
		`{"v":1,"t":"req","id":"` + rid + `","path":"/v1/chat/completions","stream":false,"body":{},"body_parts":1}`: false,
	} {
		if _, err := protocol.Decode([]byte(frame)); (err == nil) != ok {
			t.Errorf("%s: %v", frame, err)
		}
	}
}
