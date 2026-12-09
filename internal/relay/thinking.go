package relay

// Thinking (protocol 1.3 draft, section 2; capability thinking). Two more chat fields are taken and passed to the engine:
//
//   - chat_template_kwargs: a JSON object of at most 4 KiB whose values are booleans, numbers or strings of at most 256
//     characters (no nested objects or arrays, no null), e.g. {"enable_thinking": true};
//   - reasoning_effort: a string of at most 16 characters from [a-z].
//
// What llama.cpp b13056 does with them (tools/server/server-common.cpp, oaicompat_chat_params_parse, and
// common/jinja/caps.cpp): chat_template_kwargs is merged into the template's variables, and its enable_thinking (a boolean)
// turns thinking on or off. reasoning_effort is honoured by b13056 itself: none or off turns thinking off; any other value is
// given to the template as its reasoning_effort variable, which a template that has levels reads (a template without them
// ignores it). The one way it fails a request: a level the template raises on (chat_template_caps.reasoning_effort_rejected
// in /props) is answered 400 by the engine. So the agent passes the value unchanged, except a level the loaded template
// rejects, which becomes the nearest level it renders (in b13056's order none, minimal, low, medium, high, xhigh, max; a tie
// goes up), and a word outside that order, which is left out when the template rejects any level. The caps come from the
// engine's own /props, once per launch. Measured with Qwen4-35B-A3B on b13056: levels low, high, xhigh; rejected minimal,
// medium, max (each a 400 from the engine when sent as it is).
//
// Strata (serve/frontend.py and serve/qwen4_dialect.py of the pinned Control 0.1.77) reads both fields itself: enable_thinking
// false turns thinking off, reasoning_effort and the kwargs' reasoning_effort map onto its template's levels, and any other
// kwarg is ignored. It answers 400 for an effort word it does not know, so the agent leaves out a word outside Strata's list.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

const (
	maxKwargs      = 4 << 10 // chat_template_kwargs, as compact JSON
	maxKwargString = 256     // characters of one string value
)

var reEffort = regexp.MustCompile(`^[a-z]{0,16}$`)

// checkTemplateKwargs checks chat_template_kwargs; "" when it is inside its bounds, else why not.
func checkTemplateKwargs(raw json.RawMessage) string {
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return "not JSON"
	}
	if compact.Len() > maxKwargs {
		return "more than 4 KiB"
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(compact.Bytes(), &m); err != nil || m == nil {
		return "must be a JSON object"
	}
	for _, v := range m {
		switch {
		case len(v) == 0:
			return "an empty value"
		case v[0] == 't' || v[0] == 'f': // true, false
		case v[0] == '"':
			var s string
			if json.Unmarshal(v, &s) != nil || utf8.RuneCountInString(s) > maxKwargString {
				return "a string value over 256 characters"
			}
		case v[0] == '-' || (v[0] >= '0' && v[0] <= '9'):
		default: // an object, an array or null
			return "values must be booleans, numbers or strings"
		}
	}
	return ""
}

// checkEffort checks reasoning_effort and returns its value; why is "" when it is inside its bounds.
func checkEffort(raw json.RawMessage) (v, why string) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &v) != nil {
		return "", "must be a string"
	}
	if !reEffort.MatchString(v) {
		return "", "at most 16 letters a-z"
	}
	return v, ""
}

// effortOrder is b13056's candidate list of levels (common/jinja/caps.cpp), lowest first.
var effortOrder = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// strataEfforts are the words Strata's Qwen4 dialect knows (serve/qwen4_dialect.py EFFORT); any other is a 400 there.
var strataEfforts = []string{"none", "off", "minimal", "disabled", "false", "low", "medium", "high", "xhigh", "max", "maximum"}

// templateCaps is what b13056's /props says of the template's levels.
type templateCaps struct {
	Levels   []string `json:"reasoning_effort_levels"`
	Rejected []string `json:"reasoning_effort_rejected"`
}

// fitLlamaEffort is the value to send to a llama.cpp engine whose template has caps; "" leaves the field out.
func fitLlamaEffort(v string, c *templateCaps) string {
	switch {
	case c == nil || v == "none" || v == "off":
		return v
	case slices.Contains(c.Rejected, v):
		return nearestLevel(v, c.Levels)
	case len(c.Rejected) > 0 && !slices.Contains(effortOrder, v):
		return "" // a word outside b13056's order, on a template that raises on what it does not render
	}
	return v
}

// nearestLevel is the level of levels nearest to v in b13056's order; "" when there is none.
func nearestLevel(v string, levels []string) string {
	at := slices.Index(effortOrder, v)
	best, dist := "", len(effortOrder)
	for _, l := range levels {
		i := slices.Index(effortOrder, l)
		if i < 0 {
			continue
		}
		d := i - at
		if d < 0 {
			d = -d
		}
		if d < dist || (d == dist && i > at) { // a tie goes to the higher level, as Strata maps medium for Qwen4
			best, dist = l, d
		}
	}
	return best
}

// fitStrataEffort is the value to send to Strata; "" leaves the field out.
func fitStrataEffort(v string) string {
	if slices.Contains(strataEfforts, v) {
		return v
	}
	return ""
}

// capsCache keeps the managed engine's template caps for one launch: the key is per launch, so a new launch asks again.
type capsCache struct {
	mu   sync.Mutex
	at   string
	caps *templateCaps
}

// fitEffort fits a valid reasoning_effort to the engine that serves the request.
func (r *Relay) fitEffort(ctx context.Context, base, key, alias, v string) string {
	if r.Engine != nil && r.Engine() == protocol.EngineStrata {
		return fitStrataEffort(v)
	}
	if v == "none" || v == "off" {
		return v // b13056 turns thinking off for both, whatever the template
	}
	return fitLlamaEffort(v, r.templateCaps(ctx, base, key, alias))
}

// templateCaps reads chat_template_caps from the engine's /props (a connector's: the model's, never loading it). nil when
// it cannot be read: the value then goes unchanged.
func (r *Relay) templateCaps(ctx context.Context, base, key, alias string) *templateCaps {
	path := "/props"
	if r.Upstream != nil {
		path += "?model=" + url.QueryEscape(alias) + "&autoload=false"
	} else {
		r.caps.mu.Lock()
		if r.caps.at == base+"\x00"+key+"\x00"+alias {
			c := r.caps.caps
			r.caps.mu.Unlock()
			return c
		}
		r.caps.mu.Unlock()
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	b, status, err := r.get(cctx, base, key, path)
	if err != nil || status != http.StatusOK {
		return nil
	}
	var p struct {
		Caps *templateCaps `json:"chat_template_caps"`
	}
	if json.Unmarshal(b, &p) != nil || p.Caps == nil {
		return nil
	}
	if r.Upstream == nil {
		r.caps.mu.Lock()
		r.caps.at, r.caps.caps = base+"\x00"+key+"\x00"+alias, p.Caps
		r.caps.mu.Unlock()
	}
	return p.Caps
}

// get is a GET of one of the agent's own paths from the engine, read up to maxPropsAnswer. A redirect is an error.
func (r *Relay) get(ctx context.Context, base, key, path string) ([]byte, int, error) {
	hr, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return nil, 0, err
	}
	hr.Header.Set("Accept", "application/json")
	if key != "" {
		hr.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := r.Client.Do(hr)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, resp.StatusCode, errRedirect
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxPropsAnswer+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if len(b) > maxPropsAnswer {
		return nil, resp.StatusCode, errTooLarge
	}
	return b, resp.StatusCode, nil
}
