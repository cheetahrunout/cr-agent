package connector

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeModel is one model of the fake router's list.
type fakeModel struct {
	name    string
	state   string // loaded | unloaded | loading | sleeping
	failed  bool
	ctxLen  int64 // context_length in the list; 0 leaves it out
	metaCtx int64 // meta.n_ctx while running; 0 leaves it out
	slotCtx int64 // /props?model= default_generation_settings.n_ctx; 0 leaves /props for it failing
	slots   int
	image   bool
	// loadsAfter is how many list reads a load takes; failLoad ends it failed; never keeps it loading for good.
	loadsAfter int
	failLoad   bool
	never      bool
	reads      int
	// args is status.args, the command line the router starts the model with; nil leaves it out.
	args []string
	// stopping counts the list reads an unload still takes: llama.cpp answers the unload at once, and the list says loaded
	// until the instance is out.
	stopping int
}

// fakeLlama is an httptest llama-server in either mode, shaped as next-plan.md's "Router mode and Pi, as read" quotes it.
type fakeLlama struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// key, when set, is the Bearer every call but /health needs.
	key    string
	router bool
	models []*fakeModel
	// maxInstances is the router's --models-max; 0 is no limit. unloadReads is how many list reads an unload takes.
	maxInstances, unloadReads int
	// busy is instances on their way out that the list no longer shows: they still count against maxInstances.
	busy int
	// A single-model server: path is the file given to -m, alias the --alias ("" for none; the server then names the model
	// by its path, as llama-server b13056 does).
	path       string
	alias      string
	nctx       int64 // per slot; 0 leaves it out of /props
	slots      int   // 0 leaves total_slots out of /props
	vision     bool
	health     int    // 0: 200
	slotsMode  string // "" none (404) | "501" | "content"
	redirectTo string // every call answers 302 to this URL
	// What came in: "METHOD path?query auth=<header>".
	calls []string
	// loadsAsked and unloadsAsked are the router calls, by name.
	loadsAsked, unloadsAsked []string
}

// secretPrompt is what a /slots answer holds, and must never be kept or passed on.
const secretPrompt = "MY PRIVATE PROMPT about the merger"

func newFakeLlama(t *testing.T) *fakeLlama {
	f := &fakeLlama{t: t, path: `C:\Users\Host\models\Qwen4-35B-A3B-Q8_0.gguf`, alias: "Qwen4-35B-A3B", nctx: 131072, slots: 4,
		vision: true, slotsMode: "501"}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// addr is the fake's host:port.
func (f *fakeLlama) addr() string { return strings.TrimPrefix(f.srv.URL, "http://") }

func (f *fakeLlama) model(name string) *fakeModel {
	for _, m := range f.models {
		if m.name == name {
			return m
		}
	}
	return nil
}

func (f *fakeLlama) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.calls...)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (f *fakeLlama) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := ""
	if r.URL.RawQuery != "" {
		q = "?" + r.URL.RawQuery
	}
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+q+" auth="+r.Header.Get("Authorization"))
	if f.redirectTo != "" {
		http.Redirect(w, r, f.redirectTo, http.StatusFound)
		return
	}
	if r.URL.Path == "/health" {
		code := f.health
		if code == 0 {
			code = 200
		}
		writeJSON(w, code, map[string]string{"status": "ok"})
		return
	}
	if f.key != "" && r.Header.Get("Authorization") != "Bearer "+f.key {
		writeJSON(w, 401, map[string]any{"error": map[string]any{"code": 401, "message": "Invalid API Key"}})
		return
	}
	switch {
	case r.URL.Path == "/v1/models" || r.URL.Path == "/models":
		f.list(w)
	case r.URL.Path == "/props":
		f.props(w, r)
	case r.URL.Path == "/slots":
		switch f.slotsMode {
		case "501":
			writeJSON(w, 501, map[string]any{"error": map[string]any{"code": 501, "message": "This server does not support slots endpoint."}})
		case "content":
			writeJSON(w, 200, []map[string]any{{"id": 0, "prompt": secretPrompt, "n_ctx": 65536}, {"id": 1, "prompt": secretPrompt + " 2"}})
		default:
			http.NotFound(w, r)
		}
	case r.URL.Path == "/models/load" || r.URL.Path == "/models/unload":
		f.switchModel(w, r)
	default:
		http.NotFound(w, r)
	}
}

// name is the single-model server's name for its model: the alias, else the path given to -m.
func (f *fakeLlama) name() string {
	if f.alias != "" {
		return f.alias
	}
	return f.path
}

func (f *fakeLlama) list(w http.ResponseWriter) {
	if !f.router {
		// As llama-server b13056 answers (container-trial/part2/raw/single__v__models_.json): the name in both lists.
		n := f.name()
		writeJSON(w, 200, map[string]any{
			"models": []map[string]any{{"name": n, "model": n, "type": "model", "capabilities": []string{"completion"}}},
			"object": "list",
			"data": []map[string]any{{"id": n, "aliases": []string{n}, "tags": []string{}, "object": "model", "owned_by": "llamacpp",
				"architecture": map[string]any{"input_modalities": []string{"text"}, "output_modalities": []string{"text"}},
				"meta":         map[string]any{"n_ctx": f.nctx, "n_ctx_train": 262144, "n_params": 35000000000}}}})
		return
	}
	var data []map[string]any
	for _, m := range f.models {
		if m.state == "loading" && !m.never {
			m.reads++
			if m.reads >= m.loadsAfter {
				if m.failLoad {
					m.state, m.failed = "unloaded", true
				} else {
					m.state = "loaded"
				}
			}
		}
		shown := m.state
		if m.stopping > 0 {
			m.stopping--
			if m.stopping == 0 {
				m.state = "unloaded"
			}
		}
		st := map[string]any{"value": shown}
		if m.args != nil {
			st["args"] = m.args
		}
		if m.failed {
			st["failed"], st["exit_code"] = true, 99
		}
		in := []string{"text"}
		if m.image {
			in = append(in, "image")
		}
		e := map[string]any{"id": m.name, "aliases": []string{}, "object": "model", "owned_by": "llamacpp", "status": st, "source": "models_dir",
			"architecture": map[string]any{"input_modalities": in, "output_modalities": []string{"text"}}}
		if m.ctxLen > 0 {
			e["context_length"] = m.ctxLen
		}
		if m.metaCtx > 0 && (shown == "loaded" || shown == "sleeping") {
			e["meta"] = map[string]any{"n_ctx": m.metaCtx}
		}
		data = append(data, e)
	}
	writeJSON(w, 200, map[string]any{"data": data})
}

func (f *fakeLlama) props(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("model")
	if f.router && name == "" {
		writeJSON(w, 200, map[string]any{"role": "router", "max_instances": f.maxInstances, "models_autoload": true, "model_alias": "llama-server",
			"model_path": "none", "default_generation_settings": map[string]any{"params": nil, "n_ctx": 0}, "build_info": "b9100-aa16847"})
		return
	}
	if f.router {
		if r.URL.Query().Get("autoload") != "false" {
			f.t.Errorf("/props?model= without autoload=false: %s", r.URL.RawQuery)
		}
		m := f.model(name)
		if m == nil || (m.state != "loaded" && m.state != "sleeping") || m.stopping > 0 || m.slotCtx == 0 {
			writeJSON(w, 400, map[string]any{"error": map[string]any{"code": 400, "message": "model is not loaded", "type": "invalid_request_error"}})
			return
		}
		writeJSON(w, 200, map[string]any{"default_generation_settings": map[string]any{"n_ctx": m.slotCtx}, "total_slots": m.slots,
			"modalities": map[string]any{"vision": m.image}, "build_info": "b9100-aa16847"})
		return
	}
	p := map[string]any{"model_alias": f.name(), "model_path": f.path, "build_info": "b9001-0123abc", "modalities": map[string]any{"vision": f.vision}}
	if f.nctx > 0 {
		p["default_generation_settings"] = map[string]any{"n_ctx": f.nctx, "temperature": 0.8}
	}
	if f.slots > 0 {
		p["total_slots"] = f.slots
	}
	writeJSON(w, 200, p)
}

func apiError(w http.ResponseWriter, code int, typ, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]any{"code": code, "message": msg, "type": typ}})
}

// switchModel is POST /models/load and /models/unload as llama-server b13056 answers them (docs/container-findings.md, Part 2 b).
func (f *fakeLlama) switchModel(w http.ResponseWriter, r *http.Request) {
	if !f.router || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var body struct {
		Model string `json:"model"`
	}
	json.NewDecoder(r.Body).Decode(&body)
	m := f.model(body.Model)
	if m == nil {
		apiError(w, 404, "not_found_error", "File Not Found")
		return
	}
	live := func(x *fakeModel) bool { return x.state == "loaded" || x.state == "loading" || x.state == "sleeping" }
	if r.URL.Path == "/models/load" {
		f.loadsAsked = append(f.loadsAsked, body.Model)
		if live(m) && m.stopping == 0 {
			apiError(w, 400, "invalid_request_error", "model is already running")
			return
		}
		if f.maxInstances > 0 {
			n, stopping := f.busy, f.busy > 0
			for _, x := range f.models {
				if x != m && live(x) {
					n++
					stopping = stopping || x.stopping > 0
				}
			}
			if n >= f.maxInstances {
				if stopping {
					apiError(w, 500, "server_error", "model limit reached, try again later")
					return
				}
				for _, x := range f.models { // evicts by itself when nothing is on its way out
					if x != m && live(x) {
						x.state, x.stopping = "unloaded", 0
						break
					}
				}
			}
		}
		m.state, m.failed, m.reads, m.stopping = "loading", false, 0, 0
		writeJSON(w, 200, map[string]any{"success": true})
		return
	}
	f.unloadsAsked = append(f.unloadsAsked, body.Model)
	switch {
	case !live(m) || m.stopping > 0:
		apiError(w, 400, "invalid_request_error", "model is not running")
		return
	case m.state == "loading":
		m.state, m.failed = "unloaded", true // force-killed: failed, exit code 99, until loaded again
	case f.unloadReads > 0:
		m.stopping = f.unloadReads
	default:
		m.state = "unloaded"
	}
	writeJSON(w, 200, map[string]any{"success": true})
}

// routerFake is a router-mode fake with Qwen4 loaded, a Gemma it can load, a model whose last load failed, and one whose
// context the server does not say.
func routerFake(t *testing.T) *fakeLlama {
	f := newFakeLlama(t)
	f.router, f.unloadReads = true, 2
	f.models = []*fakeModel{
		{name: "unsloth/Qwen4-35B-A3B-GGUF:Q8_0", state: "loaded", ctxLen: 262144, metaCtx: 2097152, slotCtx: 524288, slots: 4, image: true},
		{name: "ggml-org/gemma-3-27b-it-GGUF:Q4_K_M", state: "unloaded", ctxLen: 131072, slotCtx: 32768, slots: 4, loadsAfter: 2},
		{name: "broken", state: "unloaded", failed: true, ctxLen: 8192},
		{name: "no-context", state: "unloaded"},
	}
	return f
}
