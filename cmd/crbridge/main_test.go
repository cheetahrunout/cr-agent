package main

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The bridge passes the three requests the agent makes, streams the answer as it comes, and answers 404 to everything else
// of Strata's: its page, /props, /metrics, /slots, /v1/telemetry, /v1/messages, and any query string.
func TestBridgePassesOnlyWhatTheAgentAsks(t *testing.T) {
	var seen []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "text/event-stream")
			for i := 0; i < 3; i++ {
				io.WriteString(w, "data: {\"n\":"+string(rune('0'+i))+"}\n\n")
				w.(http.Flusher).Flush()
				time.Sleep(50 * time.Millisecond)
			}
			return
		}
		io.WriteString(w, `{"ok":true}`)
	}))
	defer up.Close()
	port := up.Listener.Addr().(*net.TCPAddr).Port
	b := httptest.NewServer(Handler(port))
	defer b.Close()

	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/health", 200}, {"GET", "/v1/models", 200}, {"POST", "/v1/chat/completions", 200},
		{"GET", "/", 404}, {"GET", "/props", 404}, {"GET", "/metrics", 404}, {"GET", "/slots", 404}, {"GET", "/v1/telemetry", 404},
		{"POST", "/v1/messages", 404}, {"GET", "/health?x=1", 404}, {"POST", "/health", 404}, {"GET", "/v1/chat/completions", 404},
		{"GET", "/v1/../props", 404},
	} {
		req, _ := http.NewRequest(c.method, b.URL+c.path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer k")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, resp.StatusCode, c.want)
		}
		if c.path == "/v1/chat/completions" && c.want == 200 {
			// The first piece arrives before the last is written: nothing is held back.
			sc := bufio.NewScanner(resp.Body)
			t0 := time.Now()
			sc.Scan()
			if time.Since(t0) > 80*time.Millisecond || !strings.HasPrefix(sc.Text(), "data:") {
				t.Errorf("the stream was not passed on as it came: %q after %v", sc.Text(), time.Since(t0))
			}
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	for _, s := range seen {
		if !strings.HasSuffix(s, "Bearer k") || strings.Contains(s, "?") {
			t.Errorf("upstream saw %q", s)
		}
	}
	if len(seen) != 3 {
		t.Errorf("upstream saw %d requests, want the 3 allowed: %v", len(seen), seen)
	}
}

func TestBridgeRefusesBadArguments(t *testing.T) {
	if err := run("x.sock", "80"); err == nil {
		t.Error("a port below 1024 was taken")
	}
	if err := run("x.txt", "8080"); err == nil {
		t.Error("a socket path without .sock was taken")
	}
}
