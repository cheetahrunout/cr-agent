package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/cheetahrunout/cr-agent/internal/connector"
	"github.com/cheetahrunout/cr-agent/internal/link"
	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/supervisor"
)

// serverKey is the host's own server's API key: it may go to that server and nowhere else.
const serverKey = "sk-own-server-5f1e2d3c4b5a"

// ownServer is a host's llama-server as the connector meets it, in router or single-model mode.
type ownServer struct {
	srv *httptest.Server

	mu       sync.Mutex
	router   bool
	alias    string            // single-model: the model it runs
	states   map[string]string // router: name → loaded | unloaded | loading
	order    []string
	failNext bool // router: the next load ends failed
	never    bool // router: a load never ends
	calls    []string
	bodies   []map[string]any
}

func newOwnServer(t *testing.T, router bool) *ownServer {
	o := &ownServer{router: router, alias: "Qwen4-35B-A3B", order: []string{"Qwen/Qwen4-35B-A3B:Q8_0", "google/Gemma-3-27B:Q4"},
		states: map[string]string{"Qwen/Qwen4-35B-A3B:Q8_0": "loaded", "google/Gemma-3-27B:Q4": "unloaded"}}
	o.srv = httptest.NewServer(http.HandlerFunc(o.serve))
	t.Cleanup(o.srv.Close)
	return o
}

func (o *ownServer) addr() string { return strings.TrimPrefix(o.srv.URL, "http://") }

func (o *ownServer) seen() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string{}, o.calls...)
}

func (o *ownServer) serve(w http.ResponseWriter, r *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	q := ""
	if r.URL.RawQuery != "" {
		q = "?" + r.URL.RawQuery
	}
	o.calls = append(o.calls, r.Method+" "+r.URL.Path+q)
	js := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	if r.URL.Path != "/health" && r.Header.Get("Authorization") != "Bearer "+serverKey {
		js(401, map[string]any{"error": "Invalid API Key"})
		return
	}
	switch r.URL.Path {
	case "/health":
		js(200, map[string]string{"status": "ok"})
	case "/v1/models":
		if !o.router {
			js(200, map[string]any{"data": []map[string]any{{"id": o.alias}}})
			return
		}
		var data []map[string]any
		for i, n := range o.order {
			st := map[string]any{"value": o.states[n]}
			if o.states[n] == "loading" && !o.never {
				if o.failNext {
					o.states[n], o.failNext = "unloaded", false
					st = map[string]any{"value": "unloaded", "failed": true}
				} else {
					o.states[n] = "loaded"
				}
			}
			data = append(data, map[string]any{"id": n, "status": st, "context_length": 65536 * (i + 1),
				"architecture": map[string]any{"input_modalities": []string{"text"}}})
		}
		js(200, map[string]any{"data": data})
	case "/props":
		if name := r.URL.Query().Get("model"); name != "" {
			if o.states[name] != "loaded" {
				js(400, map[string]any{"error": "not loaded"})
				return
			}
			js(200, map[string]any{"default_generation_settings": map[string]any{"n_ctx": 32768}, "total_slots": 2, "modalities": map[string]any{"vision": true}})
			return
		}
		if o.router {
			js(200, map[string]any{"role": "router", "build_info": "b9100"})
			return
		}
		js(200, map[string]any{"default_generation_settings": map[string]any{"n_ctx": 131072}, "total_slots": 3, "model_alias": o.alias,
			"modalities": map[string]any{"vision": false}, "build_info": "b9001"})
	case "/models/load", "/models/unload":
		var b struct{ Model string }
		json.NewDecoder(r.Body).Decode(&b)
		if r.URL.Path == "/models/load" {
			o.states[b.Model] = "loading"
		} else {
			o.states[b.Model] = "unloaded"
		}
		js(200, map[string]any{"success": true})
	case "/v1/chat/completions":
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		o.bodies = append(o.bodies, b)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	default:
		http.NotFound(w, r)
	}
}

// syncBuf is a log the test reads back.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// setupConnector is an agent in connector mode beside o, connected to a fake hub. Every frame the hub reads is kept in frames.
func setupConnector(t *testing.T, o *ownServer, deadline time.Duration) (*Agent, chan *hub, *syncBuf, *connector.Server) {
	t.Helper()
	lb := &syncBuf{}
	log := slog.New(slog.NewJSONHandler(lb, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srv, err := connector.New(connector.Options{Addr: o.addr(), Key: serverKey, Log: log, Every: 30 * time.Millisecond, LoadPoll: 5 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	a := New(Config{
		Version: "0.2.9", LlamaTag: "b0", Log: log, Connector: srv, Runtime: protocol.RuntimeContainer, LoadDeadline: deadline,
		Hardware: func(context.Context) protocol.Hardware { return protocol.Hardware{OS: "Linux", RAMMB: 64000} },
		Start: func(context.Context, supervisor.Config) (Engine, error) {
			t.Error("a connector started an engine")
			return nil, fmt.Errorf("no engine")
		},
		TuneLink: func(c *link.Config) { c.BaseDelay, c.MaxDelay = 10*time.Millisecond, 50*time.Millisecond },
	})
	t.Cleanup(a.Shutdown)
	hubs := make(chan *hub, 4)
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.SetReadLimit(link.MaxPayload)
		hubs <- &hub{t: t, conn: c, ctx: context.Background()}
		<-r.Context().Done()
	}))
	t.Cleanup(hs.Close)
	a.Connect("ws"+strings.TrimPrefix(hs.URL, "http")+"/agent", "crm_x_y")
	t.Cleanup(a.Disconnect)
	return a, hubs, lb, srv
}

func nextHub(t *testing.T, hubs chan *hub) *hub {
	t.Helper()
	select {
	case h := <-hubs:
		return h
	case <-time.After(5 * time.Second):
		t.Fatal("the agent did not connect")
	}
	return nil
}

// raw reads frames until one of type typ arrives and returns it as sent.
func (h *hub) raw(typ string, d time.Duration) []byte {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.ctx, d)
	defer cancel()
	for {
		_, b, err := h.conn.Read(ctx)
		if err != nil {
			h.t.Fatalf("waiting for %s: %v", typ, err)
		}
		var m struct{ T string }
		json.Unmarshal(b, &m)
		if m.T == typ {
			return b
		}
	}
}

// statusUntil reads status frames until ok says it is the one.
func (h *hub) statusUntil(d time.Duration, ok func(map[string]any) bool) map[string]any {
	h.t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if s := h.next("status", time.Until(end)); ok(s) {
			return s
		}
	}
	h.t.Fatal("no such status")
	return nil
}

const welcome11 = `{"v":1,"t":"welcome","proto":"1.1","mode":"normal","ping_interval_s":25,"limits":{}}`

func TestConnectorHelloAndStatus(t *testing.T) {
	o := newOwnServer(t, false)
	a, hubs, lb, _ := setupConnector(t, o, 0)
	h := nextHub(t, hubs)
	raw := h.raw("hello", 2*time.Second)
	f, err := protocol.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	hello := f.(*protocol.Hello)
	if hello.Proto != "1.1" || hello.Mode != "connector" || hello.Runtime != "container" || mustJSON(hello.Capabilities) != `["config","chunked_bodies","thinking","props"]` ||
		len(hello.Models) != 0 || hello.SettingsInUse != nil || len(hello.Hardware.Pools) != 0 || hello.Hardware.RAMMB != 0 || hello.Hardware.OS != "Linux" ||
		hello.Engine != "loaded" || hello.ModelID != "qwen4-35b-a3b" || hello.Server == nil || hello.SupportedPre != nil {
		t.Fatalf("hello %s", raw)
	}
	if mustJSON(hello.Server) != `{"reachable":true,"router":false,"slots":3,"build":"b9001","models":[{"model_id":"qwen4-35b-a3b","state":"loaded","ctx":131072,"vision":false}]}` {
		t.Fatalf("server %s", mustJSON(hello.Server))
	}
	if strings.Contains(string(raw), o.addr()) || strings.Contains(string(raw), serverKey) || strings.Contains(string(raw), "127.0.0.1") {
		t.Fatalf("the hello names the server's address or key: %s", raw)
	}
	h.send(welcome11)
	// The config a connector is told: only an idle unload of 0.
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2TA","op":"config","args":{"idle_unload_min":0}}`)
	h.next("cmd.done", 2*time.Second)

	// The host restarts the server with another model: a status says so.
	o.mu.Lock()
	o.alias = "gemma-3-27b"
	o.mu.Unlock()
	st := h.statusUntil(3*time.Second, func(s map[string]any) bool { return s["model_id"] == "gemma-3-27b" })
	if st["engine"] != "loaded" || st["server"].(map[string]any)["models"].([]any)[0].(map[string]any)["model_id"] != "gemma-3-27b" {
		t.Fatalf("status %v", st)
	}
	// It goes away: reachable false, nothing loaded.
	o.srv.Close()
	st = h.statusUntil(3*time.Second, func(s map[string]any) bool { return s["server"].(map[string]any)["reachable"] == false })
	if st["engine"] != "unloaded" || st["model_id"] != nil {
		t.Fatalf("status %v", st)
	}
	in := a.Snapshot(true)
	if in.Server != o.addr() || in.ServerAnswers {
		t.Fatalf("snapshot %+v", in)
	}
	if strings.Contains(lb.String(), serverKey) {
		t.Fatal("the server's key is in the log")
	}
}

func TestConnectorRelay(t *testing.T) {
	for _, router := range []bool{false, true} {
		t.Run(fmt.Sprintf("router=%v", router), func(t *testing.T) {
			o := newOwnServer(t, router)
			a, hubs, lb, _ := setupConnector(t, o, 0)
			h := nextHub(t, hubs)
			hello := h.next("hello", 2*time.Second)
			model := hello["model_id"].(string)
			h.send(welcome11)
			before := len(o.seen())
			h.send(`{"v":1,"t":"req","id":"r-01JCKZ3Q9X8YB7N6M5P4R3S2T3","path":"/v1/chat/completions","stream":true,"body":{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}}`)
			if hd := h.next("res.head", 2*time.Second); hd["status"].(float64) != 200 {
				t.Fatalf("head %v", hd)
			}
			if e := h.next("res.end", 2*time.Second); e["reason"] != "done" {
				t.Fatalf("end %v", e)
			}
			h.send(`{"v":1,"t":"req","id":"r-01JCKZ3Q9X8YB7N6M5P4R3S2T4","path":"/v1/models","stream":false}`)
			h.next("res.end", 2*time.Second)
			h.send(`{"v":1,"t":"req","id":"r-01JCKZ3Q9X8YB7N6M5P4R3S2T5","path":"/health","stream":false}`)
			h.next("res.end", 2*time.Second)
			var relayed []string
			for _, c := range o.seen()[before:] {
				if strings.HasPrefix(c, "POST /v1/chat") || (strings.HasPrefix(c, "GET /v1/models") && !strings.Contains(c, "x")) || c == "GET /health" || strings.HasPrefix(c, "GET /health?") {
					relayed = append(relayed, c)
				}
			}
			q := ""
			if router {
				q = "?autoload=false"
			}
			joined := strings.Join(relayed, "\n")
			for _, want := range []string{"POST /v1/chat/completions" + q, "GET /v1/models" + q} {
				if !strings.Contains(joined+"\n", want+"\n") {
					t.Fatalf("relayed:\n%s\nwant %s", joined, want)
				}
			}
			if strings.Contains(joined, "/health?") {
				t.Fatalf("health with a query:\n%s", joined)
			}
			o.mu.Lock()
			name := o.bodies[0]["model"]
			o.mu.Unlock()
			if want := map[bool]string{false: "Qwen4-35B-A3B", true: "Qwen/Qwen4-35B-A3B:Q8_0"}[router]; name != want {
				t.Fatalf("model sent as %v, want the server's own name %s", name, want)
			}
			// An id the agent never reported reaches nothing.
			n := len(o.seen())
			h.send(`{"v":1,"t":"req","id":"r-01JCKZ3Q9X8YB7N6M5P4R3S2T6","path":"/v1/chat/completions","stream":true,"body":{"model":"not-reported","messages":[{"role":"user","content":"hi"}]}}`)
			if hd := h.next("res.head", 2*time.Second); hd["status"].(float64) != 503 {
				t.Fatalf("unknown model head %v", hd)
			}
			for _, c := range o.seen()[n:] {
				if strings.Contains(c, "chat") {
					t.Fatalf("an unknown id was relayed: %s", c)
				}
			}
			if strings.Contains(lb.String(), serverKey) {
				t.Fatal("the key is in the log")
			}
			_ = a
		})
	}
}

func TestConnectorRefusesAnOlderHub(t *testing.T) {
	o := newOwnServer(t, true)
	a, hubs, lb, _ := setupConnector(t, o, 0)
	h := nextHub(t, hubs)
	h.next("hello", 2*time.Second)
	h.send(`{"v":1,"t":"welcome","proto":"1.0","mode":"normal","ping_interval_s":25,"limits":{}}`)
	h.send(`{"v":1,"t":"req","id":"r-01JCKZ3Q9X8YB7N6M5P4R3S2T3","path":"/v1/chat/completions","stream":true,"body":{"model":"qwen-qwen4-35b-a3b-q8_0","messages":[{"role":"user","content":"hi"}]}}`)
	if hd := h.next("res.head", 2*time.Second); hd["status"].(float64) != 503 {
		t.Fatalf("head %v", hd)
	}
	if d := h.next("res.data", 2*time.Second); !strings.Contains(d["d"].([]any)[0].(string), "machine_offline") {
		t.Fatalf("data %v", d)
	}
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T1","op":"load","args":{"model_id":"google-gemma-3-27b-q4","settings":{"ctx":4096,"gpu_layers":"all","threads":1,"kv_type":"f16","flash_attn":"auto","parallel":1}}}`)
	if e := h.next("cmd.err", 2*time.Second); e["code"] != "unsupported" {
		t.Fatalf("load from an old hub: %v", e)
	}
	for _, c := range o.seen() {
		if strings.Contains(c, "chat") || strings.Contains(c, "/models/load") {
			t.Fatalf("an old hub reached the server: %s", c)
		}
	}
	if in := a.Snapshot(true); !in.HubTooOld || !strings.Contains(lb.String(), "too old") {
		t.Fatalf("the tray and log do not say so: %+v", in)
	}
}

const loadGemma = `{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T1","op":"load","args":{"model_id":"google-gemma-3-27b-q4","settings":{"ctx":4096,"gpu_layers":"all","threads":1,"kv_type":"f16","flash_attn":"auto","parallel":1}}}`

func TestConnectorRouterLoadAndUnload(t *testing.T) {
	o := newOwnServer(t, true)
	_, hubs, _, _ := setupConnector(t, o, 300*time.Millisecond)
	h := nextHub(t, hubs)
	if hello := h.next("hello", 2*time.Second); hello["model_id"] != "qwen-qwen4-35b-a3b-q8_0" || hello["engine"] != "loaded" {
		t.Fatalf("hello %v", hello)
	}
	h.send(welcome11)
	// The settings are the protocol's bounds only: the server runs its own flags, and is asked only for the model.
	h.send(loadGemma)
	h.next("cmd.ack", 2*time.Second)
	if st := h.next("status", 2*time.Second); st["engine"] != "loading" || st["model_id"] != "google-gemma-3-27b-q4" {
		t.Fatalf("status %v", st)
	}
	if d := h.next("cmd.done", 3*time.Second); d["id"] != "c-01JCKZ3Q9X8YB7N6M5P4R3S2T1" {
		t.Fatalf("done %v", d)
	}
	o.mu.Lock()
	states := fmt.Sprint(o.states)
	o.mu.Unlock()
	if states != "map[Qwen/Qwen4-35B-A3B:Q8_0:unloaded google/Gemma-3-27B:Q4:loaded]" {
		t.Fatalf("server %s", states)
	}
	for _, c := range o.seen() {
		if strings.Contains(c, "ctx") || strings.Contains(c, "threads") {
			t.Fatalf("a setting reached the server: %s", c)
		}
	}
	// A load the server marks failed.
	o.mu.Lock()
	o.failNext = true
	o.mu.Unlock()
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T2","op":"load","args":{"model_id":"qwen-qwen4-35b-a3b-q8_0","settings":{"ctx":4096,"gpu_layers":"all","threads":1,"kv_type":"f16","flash_attn":"auto"}}}`)
	if e := h.next("cmd.err", 3*time.Second); e["code"] != "engine_failed" {
		t.Fatalf("failed load %v", e)
	}
	// One that never comes up ends at the load deadline.
	o.mu.Lock()
	o.never = true
	o.mu.Unlock()
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T3","op":"load","args":{"model_id":"qwen-qwen4-35b-a3b-q8_0","settings":{"ctx":4096,"gpu_layers":"all","threads":1,"kv_type":"f16","flash_attn":"auto"}}}`)
	if e := h.next("cmd.err", 3*time.Second); e["code"] != "engine_failed" || !strings.Contains(e["message"].(string), "in time") {
		t.Fatalf("deadline %v", e)
	}
	o.mu.Lock()
	o.never = false
	o.mu.Unlock()
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T4","op":"load","args":{"model_id":"not-listed","settings":{"ctx":4096,"gpu_layers":"all","threads":1,"kv_type":"f16","flash_attn":"auto"}}}`)
	if e := h.next("cmd.err", 2*time.Second); e["code"] != "not_found" {
		t.Fatalf("unknown %v", e)
	}
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T5","op":"unload","args":{}}`)
	h.next("cmd.done", 3*time.Second)
	o.mu.Lock()
	for n, s := range o.states {
		if s != "unloaded" {
			t.Errorf("%s still %s after unload", n, s)
		}
	}
	o.mu.Unlock()
	// Downloads, inspects and deletes are not for a connector.
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T6","op":"delete","args":{"model_id":"google-gemma-3-27b-q4"}}`)
	if e := h.next("cmd.err", 2*time.Second); e["code"] != "unsupported" {
		t.Fatalf("delete %v", e)
	}
}

func TestConnectorSingleModelCommands(t *testing.T) {
	o := newOwnServer(t, false)
	a, hubs, _, _ := setupConnector(t, o, 0)
	h := nextHub(t, hubs)
	h.next("hello", 2*time.Second)
	h.send(welcome11)
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T1","op":"load","args":{"model_id":"qwen4-35b-a3b","settings":{"ctx":4096,"gpu_layers":"all","threads":1,"kv_type":"f16","flash_attn":"auto"}}}`)
	h.next("cmd.done", 2*time.Second)
	h.send(loadGemma)
	if e := h.next("cmd.err", 2*time.Second); e["code"] != "unsupported" {
		t.Fatalf("another model %v", e)
	}
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T2","op":"unload","args":{}}`)
	h.next("cmd.done", 2*time.Second)
	// A pause stops the hub's requests and leaves the host's server as it is.
	h.send(`{"v":1,"t":"cmd","id":"c-01JCKZ3Q9X8YB7N6M5P4R3S2T3","op":"pause","args":{}}`)
	h.next("cmd.done", 2*time.Second)
	if !a.Paused() {
		t.Fatal("not paused")
	}
	h.send(`{"v":1,"t":"req","id":"r-01JCKZ3Q9X8YB7N6M5P4R3S2T3","path":"/v1/chat/completions","stream":true,"body":{"model":"qwen4-35b-a3b","messages":[{"role":"user","content":"hi"}]}}`)
	if hd := h.next("res.head", 2*time.Second); hd["status"].(float64) != 503 {
		t.Fatalf("paused head %v", hd)
	}
	a.Shutdown() // a quit leaves it too
	for _, c := range o.seen() {
		if strings.HasPrefix(c, "POST") {
			t.Fatalf("a single-model server was asked %s", c)
		}
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// A change the poll finds between hello and welcome is not lost: the status goes out once the hub has welcomed the agent.
func TestConnectorChangeBeforeWelcome(t *testing.T) {
	o := newOwnServer(t, false)
	_, hubs, _, _ := setupConnector(t, o, 0)
	h := nextHub(t, hubs)
	if hello := h.next("hello", 2*time.Second); hello["model_id"] != "qwen4-35b-a3b" {
		t.Fatalf("hello %v", hello)
	}
	o.mu.Lock()
	o.alias = "gemma-3-27b"
	o.mu.Unlock()
	time.Sleep(200 * time.Millisecond) // several looks at the server, with no welcome yet
	h.send(welcome11)
	if st := h.next("status", 2*time.Second); st["model_id"] != "gemma-3-27b" {
		t.Fatalf("status %v", st)
	}
}
