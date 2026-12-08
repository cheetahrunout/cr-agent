// Package connector is the agent's side of a host's own llama.cpp server (ruling B88, connector mode). The agent supervises
// no engine there: it reads what the server offers, reports it to the hub, relays the hub's requests to it, and on a server in
// router mode asks it to switch between the models it listed.
//
// One address, as a property of the code: the HTTP client here dials only the host:port the host set, whatever a URL names,
// refuses every redirect, uses no proxy and speaks plain http. The server's own API key goes only there, as a Bearer header,
// and is never logged. Nothing the hub sends can name the address: the hub names only model ids this package made.
package connector

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

// Bounds of protocol 1.1.
const (
	maxModels = 64
	maxSlots  = 64
	maxCtx    = 16777216
	maxBuild  = 64
)

// Caps on what is read from the server: well past any real answer, so a broken or hostile one cannot fill the agent's memory.
const (
	maxList      = 4 << 20
	maxProps     = 1 << 20
	maxSlotsBody = 16 << 20
)

// Errors of Load and Unload.
var (
	ErrUnknownModel = errors.New("the server does not list that model")
	ErrNotRouter    = errors.New("the server runs one model and cannot switch")
	ErrLoadFailed   = errors.New("the server could not load the model")
	ErrUnreachable  = errors.New("the server did not answer")
)

// errRedirect is a 3xx from the server: the client never follows one, and the agent treats it as no answer.
var errRedirect = errors.New("the server answered with a redirect, which is refused")

// Options configure a Server.
type Options struct {
	Addr string // host:port, checked by ParseAddr
	Key  string // the server's own API key; "" sends none
	Log  *slog.Logger
	// Every is how often the server is read (10 s); LoadPoll how often its list is read while it loads a model (1 s);
	// Timeout bounds each look at the server (10 s). Tests shorten them.
	Every, LoadPoll, Timeout time.Duration
}

// Server is the host's own llama-server. It is safe for concurrent use.
type Server struct {
	addr     string
	key      string
	client   *http.Client
	log      *slog.Logger
	every    time.Duration
	loadPoll time.Duration
	timeout  time.Duration
	kick     chan struct{}

	mu     sync.Mutex
	ids    *ids
	last   protocol.ServerReport
	polled bool
	said   map[string]bool // what was logged once
}

// New makes a Server for an address that ParseAddr accepted.
func New(o Options) (*Server, error) {
	addr, err := ParseAddr(o.Addr)
	if err != nil {
		return nil, err
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Every <= 0 {
		o.Every = 10 * time.Second
	}
	if o.LoadPoll <= 0 {
		o.LoadPoll = time.Second
	}
	if o.Timeout <= 0 {
		o.Timeout = 10 * time.Second
	}
	return &Server{addr: addr, key: o.Key, client: NewClient(addr), log: o.Log, every: o.Every, loadPoll: o.LoadPoll,
		timeout: o.Timeout, kick: make(chan struct{}, 1), ids: newIDs(), said: map[string]bool{},
		last: protocol.ServerReport{Slots: 1, Models: []protocol.ServerModel{}}}, nil
}

// NewClient is the only HTTP client that talks to the host's server. Its dialer ignores the address it is handed and always
// dials addr, so no URL, redirect or Host header can send a request (or the key) anywhere else; it refuses TLS, so a URL
// cannot switch it to another protocol; it never uses a proxy, so no environment variable can route it elsewhere; and it
// returns every 3xx as it came, unfollowed. Callers treat a 3xx as an error.
func NewClient(addr string) *http.Client {
	d := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", addr)
		},
		DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("the host's server is spoken to over plain http only")
		},
		// No HTTP/2 upgrade either: the one protocol is plain HTTP/1.1.
		TLSNextProto:        map[string]func(string, *tls.Conn) http.RoundTripper{},
		DisableCompression:  true,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
	return &http.Client{
		Transport:     onlyHTTP{tr},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// onlyHTTP refuses any request that is not plain http before the transport sees it.
type onlyHTTP struct{ rt http.RoundTripper }

func (o onlyHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL == nil || r.URL.Scheme != "http" {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, errors.New("the host's server is spoken to over plain http only")
	}
	return o.rt.RoundTrip(r)
}

// Addr is the address the host set, for the tray and the log on this PC. It is never sent to the hub.
func (s *Server) Addr() string { return s.addr }

// Base is the base URL of every request to the server.
func (s *Server) Base() string { return "http://" + s.addr }

// Key is the server's own API key, for the relay's Authorization header. "" when the host set none.
func (s *Server) Key() string { return s.key }

// Client is the pinned client (NewClient) for this server.
func (s *Server) Client() *http.Client { return s.client }

// Kick asks for a look at the server now, outside the 10 s rhythm: after a 5xx or a dial error, or a wake.
func (s *Server) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Trouble is the relay's word that the server failed a request (a dial error or a 5xx).
func (s *Server) Trouble() { s.Kick() }

// Query is what the agent itself appends to a relayed path: ?autoload=false on the chat and model-list calls to a router-mode
// server, so the server never loads a model behind the hub's claims. Before the first look at the server it is added too: it
// costs a single-model server nothing to ignore, and a router must never be caught without it.
func (s *Server) Query(path string) string {
	if path != protocol.PathChat && path != protocol.PathModels {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.polled && s.last.Reachable && !s.last.Router {
		return ""
	}
	return "?autoload=false"
}

// Name is the server's own name for a model id this package reported.
func (s *Server) Name(id string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ids.name(id)
}

// Last is the report of the last look at the server.
func (s *Server) Last() protocol.ServerReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clone(s.last)
}

func clone(r protocol.ServerReport) protocol.ServerReport {
	r.Models = append([]protocol.ServerModel{}, r.Models...)
	return r
}

// Engine is what hello and status say of a report: loaded when exactly one model is loaded, loading while one loads, else
// unloaded; with the id of that model.
func Engine(r protocol.ServerReport) (state, modelID string) {
	if !r.Reachable {
		return protocol.EngineUnloaded, ""
	}
	var loaded, loading []string
	for _, m := range r.Models {
		switch m.State {
		case protocol.ServerLoaded:
			loaded = append(loaded, m.ModelID)
		case protocol.ServerLoading:
			loading = append(loading, m.ModelID)
		}
	}
	switch {
	case len(loading) == 1:
		return protocol.EngineLoading, loading[0]
	case len(loading) == 0 && len(loaded) == 1:
		return protocol.EngineLoaded, loaded[0]
	}
	return protocol.EngineUnloaded, ""
}

// Watch looks at the server every Every, and at once after Kick (at most once a second), and hands each report on.
// It returns when ctx ends. The caller has made the first look itself.
func (s *Server) Watch(ctx context.Context, report func(protocol.ServerReport)) {
	last := time.Now()
	for {
		t := time.NewTimer(s.every)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		case <-s.kick:
			t.Stop()
			if wait := time.Second - time.Since(last); wait > 0 {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
			}
		}
		last = time.Now()
		report(s.Poll(ctx))
	}
}

// once logs a message the first time it comes up, so a server that lacks a field does not fill the log every 10 s.
func (s *Server) once(key, msg string, args ...any) {
	s.mu.Lock()
	said := s.said[key]
	s.said[key] = true
	s.mu.Unlock()
	if !said {
		s.log.Warn(msg, args...)
	}
}

// call makes one request to the server. path is the agent's own; body, when not nil, is sent as JSON. It returns the status
// and the body read up to limit, or an error when the server did not answer (or answered with a redirect).
func (s *Server) call(ctx context.Context, method, path string, body any, limit int64) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.Base()+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.key != "" {
		req.Header.Set("Authorization", "Bearer "+s.key)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, ErrUnreachable // the cause names the address and says nothing the host needs here
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return resp.StatusCode, nil, errRedirect
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return resp.StatusCode, nil, ErrUnreachable
	}
	if int64(len(b)) > limit {
		return resp.StatusCode, nil, fmt.Errorf("the answer to %s is larger than %d bytes", path, limit)
	}
	return resp.StatusCode, b, nil
}

// entry is one model of the server's list, as read.
type entry struct {
	ID     string `json:"id"`
	Status *struct {
		Value  string `json:"value"`
		Failed bool   `json:"failed"`
	} `json:"status"`
	Architecture *struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
	ContextLength *int64 `json:"context_length"`
	Meta          *struct {
		NCtx *int64 `json:"n_ctx"`
	} `json:"meta"`
}

// props is what /props says of the server, or with ?model= of one model of a router.
type props struct {
	DefaultGenerationSettings *struct {
		NCtx *int64 `json:"n_ctx"`
	} `json:"default_generation_settings"`
	TotalSlots *int `json:"total_slots"`
	Modalities *struct {
		Vision bool `json:"vision"`
	} `json:"modalities"`
	ModelAlias string `json:"model_alias"`
	BuildInfo  string `json:"build_info"`
}

// list reads the server's model list. router is known by a status object on the entries; a single-model server has none.
func (s *Server) list(ctx context.Context) ([]entry, bool, int, error) {
	code, b, err := s.call(ctx, http.MethodGet, protocol.PathModels, nil, maxList)
	if err != nil {
		return nil, false, code, err
	}
	if code != http.StatusOK {
		return nil, false, code, fmt.Errorf("the model list answered HTTP %d", code)
	}
	var l struct {
		Data []entry `json:"data"`
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, false, code, errors.New("the model list is not the JSON llama-server sends")
	}
	router := false
	for _, e := range l.Data {
		if e.Status != nil && e.Status.Value != "" {
			router = true
		}
	}
	return l.Data, router, code, nil
}

func (s *Server) props(ctx context.Context, path string) (*props, error) {
	code, b, err := s.call(ctx, http.MethodGet, path, nil, maxProps)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("%s answered HTTP %d", strings.SplitN(path, "?", 2)[0], code)
	}
	var p props
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, errors.New("/props is not the JSON llama-server sends")
	}
	return &p, nil
}

// slotCount counts the entries of /slots, which only a single-model server without total_slots in /props needs. The answer
// holds the prompts being worked on: each entry is decoded into nothing, so no part of it is kept, logged or passed on.
// A 501 means the host started the server with slots off: not readable.
func (s *Server) slotCount(ctx context.Context) (int, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Base()+"/slots", nil)
	if err != nil {
		return 0, false
	}
	if s.key != "" {
		req.Header.Set("Authorization", "Bearer "+s.key)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return 0, false
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, maxSlotsBody))
	if t, err := dec.Token(); err != nil || t != json.Delim('[') {
		return 0, false
	}
	n := 0
	for dec.More() {
		var skip struct{}
		if err := dec.Decode(&skip); err != nil {
			return 0, false
		}
		n++
	}
	return n, n > 0
}

// state maps a router entry's status to the protocol's: sleeping is a loaded model resting (a request wakes it), a failed load
// is unloaded with failed set, and the states about downloads are not served.
func state(e entry) string {
	if e.Status == nil {
		return protocol.ServerUnloaded
	}
	switch e.Status.Value {
	case "loaded", "sleeping":
		return protocol.ServerLoaded
	case "loading":
		return protocol.ServerLoading
	}
	if e.Status.Failed {
		return protocol.ServerFailed
	}
	return protocol.ServerUnloaded
}

func vision(e entry) bool {
	return e.Architecture != nil && slices.Contains(e.Architecture.InputModalities, "image")
}

// Poll looks at the server once and returns the report; it also becomes the report Last gives.
func (s *Server) Poll(ctx context.Context) protocol.ServerReport {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	r, ok := s.read(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok {
		// What the server last listed stays on the hub's card, none of it served; the slots and the mode as they were.
		r = clone(s.last)
		r.Reachable = false
		for i := range r.Models {
			r.Models[i].State = protocol.ServerUnloaded
		}
	}
	s.last, s.polled = clone(r), true
	return r
}

// read is one look at the server; ok is false when it did not answer as a llama-server does.
func (s *Server) read(ctx context.Context) (protocol.ServerReport, bool) {
	r := protocol.ServerReport{Reachable: true, Models: []protocol.ServerModel{}}
	hcode, _, err := s.call(ctx, http.MethodGet, protocol.PathHealth, nil, 64<<10)
	switch {
	case errors.Is(err, errRedirect):
		s.once("redirect", "the host's server answered with a redirect, which the agent never follows")
		return r, false
	case err != nil:
		s.once("unreachable", "the host's server does not answer", "addr", s.addr)
		return r, false
	}
	s.mu.Lock()
	delete(s.said, "unreachable") // said again the next time it goes away
	s.mu.Unlock()
	entries, router, lcode, lerr := s.list(ctx)
	if lerr != nil {
		switch {
		case hcode == http.StatusServiceUnavailable:
			// A single-model server answers 503 while it loads its model: it is there, its model is not ready yet.
			return s.loadingSingle(r), true
		case lcode == http.StatusUnauthorized || lcode == http.StatusForbidden:
			s.once("key", "the host's server did not accept the key the agent sends (CR_SERVER_KEY_FILE, or the key file chosen in the tray)")
		default:
			s.once("list:"+lerr.Error(), "the host's server did not give its model list", "why", lerr.Error())
		}
		return r, false
	}
	s.mu.Lock()
	delete(s.said, "key")
	s.mu.Unlock()
	if router {
		s.readRouter(ctx, &r, entries)
	} else {
		s.readSingle(ctx, &r, entries, hcode)
	}
	return r, true
}

// loadingSingle is the report of a single-model server that is still loading: the model it listed last, loading.
func (s *Server) loadingSingle(r protocol.ServerReport) protocol.ServerReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.Slots, r.Build = s.last.Slots, s.last.Build
	if !s.last.Router && len(s.last.Models) == 1 {
		m := s.last.Models[0]
		m.State = protocol.ServerLoading
		r.Models = []protocol.ServerModel{m}
	}
	return r
}

func (s *Server) readSingle(ctx context.Context, r *protocol.ServerReport, entries []entry, hcode int) {
	r.Router = false
	p, perr := s.props(ctx, "/props")
	if perr != nil {
		s.once("props", "the host's server did not give /props, so its context and slots are not known", "why", perr.Error())
		p = &props{}
	}
	r.Build = cut(p.BuildInfo, maxBuild)
	r.Slots = 0
	if p.TotalSlots != nil {
		r.Slots = *p.TotalSlots
	} else if n, ok := s.slotCount(ctx); ok {
		r.Slots = n
	} else {
		s.once("slots", "the host's server does not say how many slots it has; the hub lets one person use it at a time")
	}
	r.Slots = min(max(r.Slots, 1), maxSlots)
	name := ""
	if len(entries) > 0 {
		name = entries[0].ID
	}
	if name == "" {
		name = p.ModelAlias
	}
	if name == "" {
		s.once("noname", "the host's server names no model, so nothing of it is offered to the hub")
		return
	}
	var ctxPerSlot int64
	if p.DefaultGenerationSettings != nil && p.DefaultGenerationSettings.NCtx != nil {
		ctxPerSlot = *p.DefaultGenerationSettings.NCtx
	}
	if ctxPerSlot <= 0 {
		s.once("ctx:"+name, "the host's server does not say its context, so its model is not offered to the hub")
		return
	}
	st := protocol.ServerLoaded
	if hcode != http.StatusOK {
		st = protocol.ServerLoading
	}
	s.mu.Lock()
	s.ids.assign([]string{name})
	id := s.ids.id(name)
	s.mu.Unlock()
	r.Models = []protocol.ServerModel{{ModelID: id, State: st, Ctx: int(min(ctxPerSlot, maxCtx)), Vision: p.Modalities != nil && p.Modalities.Vision}}
}

func (s *Server) readRouter(ctx context.Context, r *protocol.ServerReport, entries []entry) {
	r.Router = true
	if p, err := s.props(ctx, "/props"); err == nil {
		r.Build = cut(p.BuildInfo, maxBuild)
	}
	if len(entries) > maxModels {
		s.once("many", "the host's server lists more models than the hub takes; only the first 64 are offered", "listed", len(entries))
		entries = entries[:maxModels]
	}
	var names []string
	for _, e := range entries {
		if e.ID != "" {
			names = append(names, e.ID)
		}
	}
	s.mu.Lock()
	s.ids.assign(names)
	prevSlots := s.last.Slots
	s.mu.Unlock()
	slots := 0
	for _, e := range entries {
		if e.ID == "" {
			continue
		}
		st := state(e)
		var c int64
		vis := vision(e)
		if st == protocol.ServerLoaded {
			// The model's own /props gives the context per slot and the slots; autoload=false so that asking never loads it.
			if p, err := s.props(ctx, "/props?model="+url.QueryEscape(e.ID)+"&autoload=false"); err == nil {
				if p.DefaultGenerationSettings != nil && p.DefaultGenerationSettings.NCtx != nil {
					c = *p.DefaultGenerationSettings.NCtx
				}
				if p.TotalSlots != nil && slots == 0 {
					slots = *p.TotalSlots
				}
				if p.Modalities != nil {
					vis = vis || p.Modalities.Vision
				}
				if r.Build == "" {
					r.Build = cut(p.BuildInfo, maxBuild)
				}
			} else {
				s.once("props:"+e.ID, "the host's server did not give /props for a loaded model; its list's context is used", "why", err.Error())
			}
		}
		if c <= 0 && e.Meta != nil && e.Meta.NCtx != nil && st != protocol.ServerUnloaded && st != protocol.ServerFailed {
			c = *e.Meta.NCtx
		}
		if c <= 0 && e.ContextLength != nil {
			c = *e.ContextLength
		}
		s.mu.Lock()
		id := s.ids.id(e.ID)
		s.mu.Unlock()
		if c <= 0 {
			s.once("ctx:"+e.ID, "the host's server does not say a model's context, so that model is not offered to the hub", "model_id", id)
			continue
		}
		r.Models = append(r.Models, protocol.ServerModel{ModelID: id, State: st, Ctx: int(min(c, maxCtx)), Vision: vis})
	}
	if slots == 0 {
		slots = prevSlots // nothing loaded to ask: the slots stay as last read
	}
	r.Slots = min(max(slots, 1), maxSlots)
}

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// Load asks a router-mode server to switch to the model with this id: the other models it has loaded are unloaded first, so
// that exactly one is in, then POST /models/load, then its list is read until the model is loaded. progress is called on each
// look. A model the server marks failed ends it with ErrLoadFailed; ctx bounds the whole of it.
func (s *Server) Load(ctx context.Context, id string, progress func()) error {
	name, ok := s.Name(id)
	if !ok {
		return ErrUnknownModel
	}
	entries, router, _, err := s.list(ctx)
	if err != nil {
		s.Kick()
		return ErrUnreachable
	}
	if !router {
		return ErrNotRouter
	}
	i := slices.IndexFunc(entries, func(e entry) bool { return e.ID == name })
	if i < 0 {
		return ErrUnknownModel
	}
	for _, e := range entries {
		if e.ID != name && (state(e) == protocol.ServerLoaded || state(e) == protocol.ServerLoading) {
			if err := s.post(ctx, "/models/unload", e.ID); err != nil {
				return err
			}
		}
	}
	switch state(entries[i]) {
	case protocol.ServerLoaded:
		return nil
	case protocol.ServerLoading:
	default:
		if err := s.post(ctx, "/models/load", name); err != nil {
			return err
		}
	}
	seen := false
	t := time.NewTicker(s.loadPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
		if progress != nil {
			progress()
		}
		entries, _, _, err := s.list(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			continue // a moment without an answer while the server starts the model; the deadline decides
		}
		i := slices.IndexFunc(entries, func(e entry) bool { return e.ID == name })
		if i < 0 {
			return ErrUnknownModel
		}
		switch st := state(entries[i]); {
		case st == protocol.ServerLoaded:
			return nil
		case st == protocol.ServerFailed:
			return ErrLoadFailed
		case st == protocol.ServerLoading:
			seen = true
		case seen:
			// It was loading and is now unloaded without being marked failed: it did not come up.
			return ErrLoadFailed
		}
	}
}

// Unload asks a router-mode server to unload every model it has in. A single-model server is left as it is.
func (s *Server) Unload(ctx context.Context) error {
	entries, router, _, err := s.list(ctx)
	if err != nil {
		s.Kick()
		return ErrUnreachable
	}
	if !router {
		return nil
	}
	for _, e := range entries {
		if st := state(e); st == protocol.ServerLoaded || st == protocol.ServerLoading {
			if err := s.post(ctx, "/models/unload", e.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// post is one of the router's load and unload calls, {"model": name}; anything but a 2xx is an error.
func (s *Server) post(ctx context.Context, path, name string) error {
	code, _, err := s.call(ctx, http.MethodPost, path, map[string]string{"model": name}, 64<<10)
	if err != nil {
		s.Kick()
		return ErrUnreachable
	}
	if code < 200 || code > 299 {
		s.log.Warn("the host's server refused a model switch", "call", path, "status", code)
		if path == "/models/load" {
			return ErrLoadFailed
		}
		return fmt.Errorf("%s answered HTTP %d", path, code)
	}
	return nil
}
