package approve

import (
	"errors"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/ui"
)

// Approvals from the agent's local command line (ruling B86, decision 1): in a container there is no tray and no dialog, so
// the host answers with `cragent approvals`, `cragent approve [id]` and `cragent deny [id]`, run in the container. The
// question is the dialog's own text, the deadline the same 10 minutes, the memory the same per (repo, commit, file): only
// the place of the click changes. These are reached only through the agent's local control socket, never from a hub frame.

// Item is a waiting approval as the command line shows it.
type Item struct {
	ID       string    // the model id the hub asked for: what approve and deny take
	Label    string    // the short form of the tray menu
	Text     string    // the dialog's question, word for word
	Deadline time.Time // after it, the download is denied
}

// ErrNothingWaiting is the answer to approve or deny when no approval (or none with that id) waits.
var ErrNothingWaiting = errors.New("no download is waiting for an answer with that id")

// List is every waiting approval, oldest first.
func (q *Queue) List() []Item {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Item, 0, len(q.pending))
	for _, a := range q.pending {
		out = append(out, Item{ID: a.id, Label: ui.ApprovalLabel(a.prompt), Text: ui.ApprovalText(a.prompt), Deadline: a.prompt.Deadline})
	}
	return out
}

// Decide answers a waiting approval (id "" = the oldest), as a click in its dialog would. The answer is taken once: a second
// answer, or one after the deadline, finds nothing waiting.
func (q *Queue) Decide(id string, allow bool) (Item, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, a := range q.pending {
		if id != "" && a.id != id {
			continue
		}
		if a.ctx.Err() != nil { // past its deadline: Ask is about to deny it
			continue
		}
		select {
		case a.decided <- allow:
		default:
			continue // answered already, the answer not yet taken
		}
		return Item{ID: a.id, Label: ui.ApprovalLabel(a.prompt), Text: ui.ApprovalText(a.prompt), Deadline: a.prompt.Deadline}, nil
	}
	return Item{}, ErrNothingWaiting
}
