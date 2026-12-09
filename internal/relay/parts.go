package relay

// Chunked request bodies (protocol 1.3 draft, section 1; capability chunked_bodies). A body larger than 192 KiB comes as a req
// with body_parts N (1..128) and no body, then N req.body frames with seq 0..N-1, each the base64 of the next slice of the
// UTF-8 JSON body. Parts arrive in order on the one link. A part out of order, a part that came before, a part missing when
// PartTimeout has passed since the req, or more than MaxBody decoded ends the request with an error and frees what it held;
// a req with more than 128 parts is refused by the decoder (413 request_too_large). The assembled body then goes through the
// same checks as an inline one (rewriteBody).
//
// Memory: a request holds at most one body being assembled, and at most MaxAssembling requests assemble at once (a further
// req with body_parts is answered 503 machine_busy). So at most MaxAssembling × MaxBody of decoded parts are held: 64 MiB
// (with the slack of a growing slice, up to about 80 MiB of capacity), plus the one frame being read (the link's read limit,
// 1 MiB). The hub sends at most four requests to a machine at once.

import (
	"context"
	"encoding/base64"
	"net/http"
	"sync"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
)

const (
	// PartTimeout is how long all parts of a body may take, counted from its req.
	PartTimeout = 30 * time.Second
	// MaxAssembling is how many request bodies may be assembled at once.
	MaxAssembling = 8
)

// assembly is one body being put together.
type assembly struct {
	mu     sync.Mutex
	want   int    // body_parts
	next   int    // the seq the next part must have
	buf    []byte // the decoded parts so far
	closed bool   // complete, failed or given up: later parts are dropped
	done   chan struct{}
	status int // set on a failure
	code   string
	msg    string
}

func newAssembly(parts int) *assembly { return &assembly{want: parts, done: make(chan struct{})} }

// failLocked ends the assembly with an error. The caller holds a.mu.
func (a *assembly) failLocked(status int, code, msg string) {
	if a.closed {
		return
	}
	a.closed, a.status, a.code, a.msg, a.buf = true, status, code, msg, nil
	close(a.done)
}

// add takes one part. The caller holds a.mu.
func (a *assembly) addLocked(seq int, data string) {
	if a.closed {
		return
	}
	switch {
	case seq < a.next:
		a.failLocked(http.StatusBadRequest, "invalid_request", "a body part came twice")
		return
	case seq > a.next:
		a.failLocked(http.StatusBadRequest, "invalid_request", "a body part came out of order")
		return
	}
	// Bound the decoded size before decoding: base64 never decodes to more than DecodedLen.
	if len(a.buf)+base64.StdEncoding.DecodedLen(len(data)) > MaxBody+2 {
		a.failLocked(http.StatusRequestEntityTooLarge, "request_too_large", "request body over 8 MiB")
		return
	}
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		a.failLocked(http.StatusBadRequest, "invalid_request", "a body part is not base64")
		return
	}
	if len(a.buf)+len(b) > MaxBody {
		a.failLocked(http.StatusRequestEntityTooLarge, "request_too_large", "request body over 8 MiB")
		return
	}
	a.buf = append(a.buf, b...)
	a.next++
	if a.next == a.want {
		a.closed = true
		close(a.done)
	}
}

// assemblingLocked counts the requests whose body is being assembled. The caller holds r.mu.
func (r *Relay) assemblingLocked() int {
	n := 0
	for _, f := range r.inflight {
		if f.asm != nil {
			n++
		}
	}
	return n
}

// Part takes one req.body frame. It reports whether its id is a request whose body is being assembled; a part for any
// other id (unknown, finished, or whose assembly already ended) is dropped by the caller.
func (r *Relay) Part(f *protocol.ReqBody) bool {
	r.mu.Lock()
	fl, ok := r.inflight[f.ID]
	r.mu.Unlock()
	if !ok || fl.asm == nil {
		return false
	}
	fl.asm.mu.Lock()
	defer fl.asm.mu.Unlock()
	if fl.asm.closed {
		return false
	}
	fl.asm.addLocked(f.Seq, f.Data)
	return true
}

// assemble waits for the last part, the time limit or the end of the request. It returns the body, or answers the request
// itself (an error, or res.end cancelled) and returns false. Either way the assembly is let go of here, so the parts are freed
// and later parts for the id are dropped.
func (r *Relay) assemble(ctx context.Context, s Sender, id string, a *assembly) ([]byte, bool) {
	d := r.PartTimeout
	if d <= 0 {
		d = PartTimeout
	}
	t := time.NewTimer(d)
	defer t.Stop()
	timedOut := false
	select {
	case <-a.done:
	case <-t.C:
		timedOut = true
	case <-ctx.Done():
	}
	a.mu.Lock()
	complete := a.closed && a.status == 0 && a.next == a.want
	switch {
	case complete:
	case ctx.Err() != nil:
		a.failLocked(0, "", "")
	case timedOut:
		a.failLocked(http.StatusBadRequest, "invalid_request", "a body part did not come within 30 s")
	}
	body, status, code, msg := a.buf, a.status, a.code, a.msg
	a.buf = nil
	a.mu.Unlock()
	r.mu.Lock()
	if fl, ok := r.inflight[id]; ok {
		fl.asm = nil
		r.inflight[id] = fl
	}
	r.mu.Unlock()
	switch {
	case complete && ctx.Err() == nil:
		return body, true
	case ctx.Err() != nil:
		r.end(s, id, protocol.ReasonCancelled, "")
		r.Log.Info("req finished", "id", id, "result", "cancelled_while_its_body_arrived", "cause", causeName(ctx))
	default:
		r.localError(s, id, status, code, msg)
	}
	return nil, false
}
