package relay

// GET /props through the relay (protocol 1.3 draft, section 3; capability props). The agent asks its engine's /props (managed)
// or the host's server's /props?model=<the server's name>&autoload=false (connector), and answers with only these fields,
// never anything else and never slot contents:
//
//	{ "chat_template": string (at most 128 KiB, else cut and flagged), "chat_template_truncated": boolean,
//	  "n_ctx": int (per person), "modalities": { "vision": boolean }, "model_alias": string }
//
// model_alias is the hub's id of the model (the managed engine runs with --alias <model_id>; a connector's server's own name
// never leaves the agent). A model that is not loaded, or an engine without /props (Strata's bridge), answers 404.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

const (
	maxTemplate    = 128 << 10 // chat_template in the answer
	maxPropsAnswer = 4 << 20   // what is read of an engine's /props
)

var (
	errRedirect = errors.New("a redirect, which is refused")
	errTooLarge = errors.New("the answer is too large")
)

// PropsAnswer is the whole answer to /props.
type PropsAnswer struct {
	ChatTemplate          string `json:"chat_template"`
	ChatTemplateTruncated bool   `json:"chat_template_truncated"`
	NCtx                  int64  `json:"n_ctx"`
	Modalities            struct {
		Vision bool `json:"vision"`
	} `json:"modalities"`
	ModelAlias string `json:"model_alias"`
}

// PerPerson is what a connector's Upstream may also say: the context each person gets of a model it reported, which
// allows for a cache the slots share. ok is false when it is not known.
type PerPerson interface {
	PerPerson(modelID string) (int, bool)
}

// cutTemplate cuts a template to maxTemplate bytes on a UTF-8 boundary.
func cutTemplate(s string) (string, bool) {
	if len(s) <= maxTemplate {
		return s, false
	}
	cut := maxTemplate
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

// filterProps reads an engine's /props answer into the answer's fields and nothing else.
func filterProps(b []byte, modelID string) (*PropsAnswer, error) {
	var p struct {
		ChatTemplate *string `json:"chat_template"`
		DGS          *struct {
			NCtx *int64 `json:"n_ctx"`
		} `json:"default_generation_settings"`
		Modalities *struct {
			Vision bool `json:"vision"`
		} `json:"modalities"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, errors.New("/props is not the JSON llama-server sends")
	}
	a := &PropsAnswer{ModelAlias: modelID}
	if p.ChatTemplate != nil {
		a.ChatTemplate, a.ChatTemplateTruncated = cutTemplate(*p.ChatTemplate)
	}
	if p.DGS != nil && p.DGS.NCtx != nil && *p.DGS.NCtx > 0 {
		a.NCtx = *p.DGS.NCtx
	}
	if p.Modalities != nil {
		a.Modalities.Vision = p.Modalities.Vision
	}
	return a, nil
}

// props answers a /props request.
func (r *Relay) props(ctx context.Context, s Sender, req *protocol.Req, t0 time.Time) {
	notLoaded := func(why string) {
		body, _ := json.Marshal(map[string]any{"error": map[string]any{"code": "model_not_loaded", "message": why, "type": "not_found_error"}})
		r.answer(s, req.ID, http.StatusNotFound, body)
		r.Log.Info("req finished", "id", req.ID, "path", req.Path, "status", http.StatusNotFound, "why", why, "ms", time.Since(t0).Milliseconds())
	}
	if r.Engine != nil && r.Engine() == protocol.EngineStrata {
		notLoaded("the loaded engine gives no /props")
		return
	}
	base, key, name, ok := r.Target(req.Model)
	modelID := req.Model
	switch {
	case !ok:
		notLoaded("the model is not loaded")
		return
	case r.Upstream != nil && name == "":
		notLoaded("no model named")
		return
	case r.Upstream == nil && modelID != "" && name != modelID:
		notLoaded("the model is not loaded") // the managed engine runs one model, with its id as the alias
		return
	case r.Upstream == nil:
		modelID = name
	}
	path := "/props"
	if r.Upstream != nil {
		path += "?model=" + url.QueryEscape(name) + "&autoload=false"
	}
	b, status, err := r.get(ctx, base, key, path)
	switch {
	case ctx.Err() != nil:
		r.end(s, req.ID, protocol.ReasonCancelled, "")
		return
	case errors.Is(err, errTooLarge):
		r.localError(s, req.ID, http.StatusBadGateway, "engine_error", "the engine's /props is too large")
		return
	case err != nil:
		r.localError(s, req.ID, http.StatusBadGateway, "engine_unreachable", "the local engine did not answer")
		if r.Upstream != nil {
			r.Upstream.Trouble()
		}
		return
	case status != http.StatusOK:
		// A model that is not (or no longer) loaded, a router asked about a model it holds unloaded, or a server without /props.
		notLoaded("the engine gives no /props for the model now")
		return
	}
	a, err := filterProps(b, modelID)
	b = nil
	if err != nil {
		r.localError(s, req.ID, http.StatusBadGateway, "engine_error", err.Error())
		return
	}
	if pp, ok := r.Upstream.(PerPerson); ok {
		if n, ok := pp.PerPerson(modelID); ok && n > 0 {
			a.NCtx = int64(n)
		}
	}
	out, _ := json.Marshal(a)
	r.answer(s, req.ID, http.StatusOK, out)
	r.Log.Info("req finished", "id", req.ID, "path", req.Path, "status", http.StatusOK, "template_bytes", len(a.ChatTemplate),
		"truncated", a.ChatTemplateTruncated, "ms", time.Since(t0).Milliseconds())
}

// answer sends a whole answer the agent made itself: res.head, the body in res.data pieces, res.end done.
func (r *Relay) answer(s Sender, id string, status int, body []byte) {
	if s.Send(&protocol.ResHead{ID: id, Status: status, CType: "application/json"}) != nil {
		return
	}
	if _, err := r.relayPlain(s, id, bytes.NewReader(body)); err != nil {
		return
	}
	r.end(s, id, protocol.ReasonDone, "")
}
