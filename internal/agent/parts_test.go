package agent

import (
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A body sent in req.body parts over the socket (protocol 1.3 draft) reaches the engine whole, after the same checks as an
// inline one; /props for a model the engine gives none for answers 404; the hello lists the three new capabilities.
func TestPartsAndPropsThroughTheAgent(t *testing.T) {
	_, fe, hubs, _ := setup(t)
	h := <-hubs
	hello := h.next("hello", 2*time.Second)
	caps := strings.Join(func() []string {
		var s []string
		for _, c := range hello["capabilities"].([]any) {
			s = append(s, c.(string))
		}
		return s
	}(), ",")
	if !strings.Contains(caps, "chunked_bodies,thinking,props") {
		t.Fatalf("capabilities %s", caps)
	}
	h.send(`{"v":1,"t":"welcome","proto":"1.1","mode":"normal","ping_interval_s":25,"limits":{"max_frame":262144,"max_body":8388608}}`)
	h.send(loadOK)
	h.next("cmd.done", 5*time.Second)

	content := strings.Repeat("é", 300<<10) // 600 KiB of two-byte characters: cut mid-character between parts
	body := []byte(`{"messages":[{"role":"user","content":"` + content + `"}],"chat_template_kwargs":{"enable_thinking":false}}`)
	var parts []string
	for len(body) > 0 {
		n := min(len(body), 144<<10)
		parts = append(parts, base64.StdEncoding.EncodeToString(body[:n]))
		body = body[n:]
	}
	id := "r-01JCKZ3Q9X8YB7N6M5P4R3S2TA"
	h.send(`{"v":1,"t":"req","id":"` + id + `","path":"/v1/chat/completions","stream":false,"body_parts":` + strconv.Itoa(len(parts)) + `}`)
	for i, p := range parts {
		h.send(`{"v":1,"t":"req.body","id":"` + id + `","seq":` + strconv.Itoa(i) + `,"data":"` + p + `"}`)
	}
	if head := h.next("res.head", 5*time.Second); head["status"].(float64) != 200 {
		t.Fatalf("head %v", head)
	}
	if end := h.next("res.end", 5*time.Second); end["reason"] != "done" {
		t.Fatalf("end %v", end)
	}
	fe.mu.Lock()
	got := fe.lastBody["messages"].([]any)[0].(map[string]any)["content"]
	kw := fe.lastBody["chat_template_kwargs"].(map[string]any)["enable_thinking"]
	fe.mu.Unlock()
	if got != content || kw != false {
		t.Fatalf("the engine got another body (%d characters)", len(got.(string)))
	}

	h.send(`{"v":1,"t":"req","id":"r-01JCKZ3Q9X8YB7N6M5P4R3S2TB","path":"/props","stream":false,"model":"smollm2-360m-q8_0"}`)
	if head := h.next("res.head", 5*time.Second); head["status"].(float64) != 404 {
		t.Fatalf("/props head %v", head)
	}
}
