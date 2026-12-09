package relay

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// TestRealEngineThinkingAndProps runs thinking and /props through the relay against a real llama-server started with the
// agent's own flags (--jinja --reasoning-format deepseek --no-slots --api-key ...), a thinking model loaded:
//
//	CR_REAL_ENGINE=http://127.0.0.1:39211 CR_REAL_ENGINE_KEY=<key> CR_REAL_ALIAS=<alias> go test -v -run TestRealEngine ./internal/relay
func TestRealEngineThinkingAndProps(t *testing.T) {
	base := os.Getenv("CR_REAL_ENGINE")
	if base == "" {
		t.Skip("CR_REAL_ENGINE is not set")
	}
	key, alias := os.Getenv("CR_REAL_ENGINE_KEY"), os.Getenv("CR_REAL_ALIAS")
	r := New(func(string) (string, string, string, bool) { return base, key, alias, true }, nil)

	// /props: only the five fields, the template whole or cut.
	s := &sink{}
	t0 := time.Now()
	r.run(context.Background(), s, &protocol.Req{ID: rid, Path: protocol.PathProps, Model: alias})
	h, end := s.end(t, rid)
	body := bodyOf(s, rid)
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &keys); err != nil || h.Status != 200 || end.Reason != protocol.ReasonDone {
		t.Fatalf("/props: %+v %+v %.200s", h, end, body)
	}
	var a PropsAnswer
	json.Unmarshal([]byte(body), &a)
	names := []string{}
	for k := range keys {
		names = append(names, k)
	}
	t.Logf("/props through the relay in %v: fields %v, template %d bytes (truncated %v), mentions enable_thinking %v, reasoning_effort %v, n_ctx %d, vision %v, alias %q",
		time.Since(t0).Round(time.Millisecond), names, len(a.ChatTemplate), a.ChatTemplateTruncated, strings.Contains(a.ChatTemplate, "enable_thinking"),
		strings.Contains(a.ChatTemplate, "reasoning_effort"), a.NCtx, a.Modalities.Vision, a.ModelAlias)
	if len(keys) != 5 || a.ChatTemplate == "" || a.NCtx <= 0 || a.ModelAlias != alias || strings.Contains(body, "model_path") {
		t.Fatalf("/props answer %.300s", body)
	}
	if caps := r.templateCaps(context.Background(), base, key, alias); caps != nil {
		t.Logf("the engine's template caps: levels %v, rejected %v", caps.Levels, caps.Rejected)
	}

	// A streamed chat: does it carry reasoning_content?
	chat := func(extra string) (reasoning, content int, status int) {
		s := &sink{}
		r.run(context.Background(), s, &protocol.Req{ID: rid, Path: protocol.PathChat, Stream: true, Body: protocol.RawObject(
			`{"messages":[{"role":"user","content":"What is 17 times 23? Answer with the number only."}],"max_tokens":160,"temperature":0,"stream":true` + extra + `}`)})
		h, _ := s.end(t, rid)
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, f := range s.frames {
			d, ok := f.(*protocol.ResData)
			if !ok {
				continue
			}
			for _, ev := range d.D {
				var c struct {
					Choices []struct {
						Delta struct {
							ReasoningContent string `json:"reasoning_content"`
							Content          string `json:"content"`
						} `json:"delta"`
					} `json:"choices"`
				}
				if json.Unmarshal([]byte(ev), &c) == nil && len(c.Choices) > 0 {
					reasoning += len(c.Choices[0].Delta.ReasoningContent)
					content += len(c.Choices[0].Delta.Content)
				}
			}
		}
		return reasoning, content, h.Status
	}
	for _, c := range []struct {
		name, extra string
		thinks      bool
	}{
		{"enable_thinking true", `,"chat_template_kwargs":{"enable_thinking":true}`, true},
		{"enable_thinking false", `,"chat_template_kwargs":{"enable_thinking":false}`, false},
		{"reasoning_effort none", `,"reasoning_effort":"none"`, false},
		{"reasoning_effort high", `,"reasoning_effort":"high"`, true},
		{"reasoning_effort low", `,"reasoning_effort":"low"`, true},
		{"reasoning_effort minimal", `,"reasoning_effort":"minimal"`, true},
		{"reasoning_effort medium", `,"reasoning_effort":"medium"`, true},
		{"reasoning_effort xhigh", `,"reasoning_effort":"xhigh"`, true},
		{"reasoning_effort max", `,"reasoning_effort":"max"`, true},
	} {
		t0 := time.Now()
		reasoning, content, status := chat(c.extra)
		t.Logf("%s: HTTP %d, reasoning_content %d bytes, content %d bytes, %v", c.name, status, reasoning, content, time.Since(t0).Round(time.Millisecond))
		if status != 200 || (reasoning > 0) != c.thinks {
			t.Errorf("%s: HTTP %d, reasoning %d bytes", c.name, status, reasoning)
		}
	}
}
