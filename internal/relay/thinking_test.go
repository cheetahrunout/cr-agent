package relay

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// kwargsOf makes a chat_template_kwargs object of exactly size bytes as compact JSON.
func kwargsOf(size int) string {
	head, tail := `{"pad":"`, `"}`
	return head + strings.Repeat("x", size-len(head)-len(tail)) + tail
}

func TestThinkingFieldBounds(t *testing.T) {
	// The pad string is over 256 characters, so these cases use several keys of at most 256.
	big := func(size int) string {
		var b strings.Builder
		b.WriteString("{")
		n := 0
		for b.Len() < size-300 {
			if n > 0 {
				b.WriteString(",")
			}
			k := `"k` + itoa(n) + `":"`
			b.WriteString(k + strings.Repeat("x", 200) + `"`)
			n++
		}
		if n > 0 {
			b.WriteString(",")
		}
		rest := size - b.Len() - len(`"z":""}`)
		b.WriteString(`"z":"` + strings.Repeat("y", rest) + `"}`)
		return b.String()
	}
	at4k, over4k := big(4096), big(4097)
	if len(at4k) != 4096 || len(over4k) != 4097 {
		t.Fatalf("sizes %d %d", len(at4k), len(over4k))
	}
	for kw, ok := range map[string]bool{
		`{"enable_thinking":true}`:                 true,
		`{"enable_thinking":false,"preserve":1.5}`: true,
		`{"reasoning_effort":"low","n":-3}`:        true,
		`{ "enable_thinking" : true }`:             true, // measured compact
		at4k:                                       true,
		over4k:                                     false,
		`{"s":"` + strings.Repeat("é", 256) + `"}`: true, // characters, not bytes
		`{"s":"` + strings.Repeat("é", 257) + `"}`: false,
		`{"nested":{"a":1}}`:                       false,
		`{"list":[1]}`:                             false,
		`{"none":null}`:                            false,
		`[1]`:                                      false,
		`"x"`:                                      false,
		`null`:                                     false,
		`{}`:                                       true,
		kwargsOf(300):                              false, // one string over 256
	} {
		body := `{"messages":[{"role":"user","content":"x"}],"chat_template_kwargs":` + kw + `}`
		out, status, _, msg := rewriteBody([]byte(body), "a", false)
		if (status == 0) != ok {
			t.Errorf("kwargs %.60s: status %d %s", kw, status, msg)
		}
		if ok {
			var m map[string]json.RawMessage
			json.Unmarshal(out, &m)
			var want, got any
			json.Unmarshal([]byte(kw), &want)
			json.Unmarshal(m["chat_template_kwargs"], &got)
			if mustJSON(want) != mustJSON(got) {
				t.Errorf("kwargs not passed unchanged: %s", m["chat_template_kwargs"])
			}
		}
	}
	for effort, ok := range map[string]bool{
		`"high"`: true, `"none"`: true, `"abcdefghijklmnop"`: true, `"abcdefghijklmnopq"`: false,
		`"High"`: false, `"x1"`: false, `1`: false, `null`: false, `"low "`: false, `""`: true,
	} {
		body := `{"messages":[{"role":"user","content":"x"}],"reasoning_effort":` + effort + `}`
		out, status, _, _ := rewriteBody([]byte(body), "a", false)
		if (status == 0) != ok {
			t.Errorf("effort %s: status %d", effort, status)
		}
		if ok {
			var m map[string]any
			json.Unmarshal(out, &m)
			var want string
			json.Unmarshal([]byte(effort), &want)
			if got, has := m["reasoning_effort"]; (want == "" && has) || (want != "" && got != want) {
				t.Errorf("effort %s sent as %v", effort, got)
			}
		}
	}
}

func mustJSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func TestFitEffort(t *testing.T) {
	// A template with three levels that raises on the others (as b13056's caps probe reports it).
	c := &templateCaps{Levels: []string{"low", "medium", "high"}, Rejected: []string{"minimal", "xhigh", "max"}}
	for in, want := range map[string]string{
		"low": "low", "high": "high", "none": "none", "off": "off",
		"xhigh": "high", "max": "high", "minimal": "low", "extreme": "",
	} {
		if got := fitLlamaEffort(in, c); got != want {
			t.Errorf("%s → %q, want %q", in, got, want)
		}
	}
	// A template that reads no level (Qwen3's: enable_thinking only) rejects nothing: every value goes as it is.
	for _, in := range []string{"low", "high", "xhigh", "extreme"} {
		if got := fitLlamaEffort(in, &templateCaps{}); got != in {
			t.Errorf("no levels: %s → %q", in, got)
		}
		if got := fitLlamaEffort(in, nil); got != in {
			t.Errorf("no caps: %s → %q", in, got)
		}
	}
	// A tie goes to the higher level (Qwen4's template: low, high, xhigh; medium is rejected).
	if got := fitLlamaEffort("medium", &templateCaps{Levels: []string{"low", "high", "xhigh"}, Rejected: []string{"minimal", "medium", "max"}}); got != "high" {
		t.Errorf("tie → %q", got)
	}
	for in, want := range map[string]string{"low": "low", "medium": "medium", "max": "max", "false": "false", "extreme": "", "auto": ""} {
		if got := fitStrataEffort(in); got != want {
			t.Errorf("strata %s → %q, want %q", in, got, want)
		}
	}
}

// The engine's caps are read from its /props, once per launch; a level it would refuse never reaches it.
func TestFitEffortThroughTheRelay(t *testing.T) {
	var mu sync.Mutex
	var propsAsked int
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/props" {
			propsAsked++
			w.Write([]byte(`{"chat_template":"{{ reasoning_effort }}","chat_template_caps":{"reasoning_effort_levels":["low","medium","high"],"reasoning_effort_rejected":["minimal","xhigh","max"]}}`))
			return
		}
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		v, _ := m["reasoning_effort"].(string)
		sent = append(sent, v)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	engineKind := protocol.EngineLlama
	r := New(func(string) (string, string, string, bool) { return srv.URL, "k", "m", true }, nil)
	r.Engine = func() string { return engineKind }
	chat := func(effort string) {
		s := &sink{}
		r.run(context.Background(), s, &protocol.Req{ID: rid, Path: protocol.PathChat,
			Body: protocol.RawObject(`{"messages":[{"role":"user","content":"x"}],"reasoning_effort":"` + effort + `"}`)})
	}
	for _, e := range []string{"xhigh", "low", "none", "max"} {
		chat(e)
	}
	engineKind = protocol.EngineStrata
	chat("extreme")
	chat("xhigh")
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(sent, ",") != "high,low,none,high,,xhigh" || propsAsked != 1 {
		t.Fatalf("sent %q, /props asked %d times", sent, propsAsked)
	}
}
