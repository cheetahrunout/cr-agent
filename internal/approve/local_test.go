package approve

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cheetahrunout/cr-agent/internal/models"
)

// The command line answers the same queue the tray does, with the dialog's text and deadline, once per question.
func TestDecideFromTheCommandLine(t *testing.T) {
	r := &rec{}
	q := &Queue{Notify: r.notify, Changed: r.changed, Dialog: func(context.Context, models.Prompt) (bool, bool) {
		t.Error("no dialog in a container")
		return false, false
	}}
	deadline := time.Now().Add(10 * time.Minute)
	ask := func(id string, allowedBefore bool) chan bool {
		out := make(chan bool, 1)
		go func() {
			ctx, cancel := context.WithDeadline(context.Background(), deadline)
			defer cancel()
			out <- q.Ask(ctx, models.Prompt{ModelID: id, Repo: "someone/" + id, Commit: strings.Repeat("c", 40), Files: []string{id + ".gguf"},
				SizeBytes: 9 << 30, AllowedBefore: allowedBefore, Deadline: deadline})
		}()
		return out
	}
	first := ask("model-a", false)
	waitPending(t, q, 1)
	second := ask("model-b", true)
	waitPending(t, q, 2)

	items := q.List()
	if len(items) != 2 || items[0].ID != "model-a" || !items[0].Deadline.Equal(deadline) {
		t.Fatalf("list %+v", items)
	}
	if !strings.Contains(items[0].Text, "publisher that is not on the built-in list") || !strings.Contains(items[0].Text, "someone/model-a") ||
		!strings.Contains(items[1].Text, "new version of a repo you allowed before") {
		t.Fatalf("texts %q / %q", items[0].Text, items[1].Text)
	}
	// An id that does not wait; then the oldest, allowed; then by id, denied.
	if _, err := q.Decide("model-z", true); !errors.Is(err, ErrNothingWaiting) {
		t.Fatalf("unknown id: %v", err)
	}
	if it, err := q.Decide("", true); err != nil || it.ID != "model-a" {
		t.Fatalf("oldest: %+v %v", it, err)
	}
	if !<-first {
		t.Fatal("allowed but denied")
	}
	if _, err := q.Decide("model-b", false); err != nil {
		t.Fatal(err)
	}
	if <-second {
		t.Fatal("denied but allowed")
	}
	waitPending(t, q, 0)
	if _, err := q.Decide("", true); !errors.Is(err, ErrNothingWaiting) {
		t.Fatalf("nothing left: %v", err)
	}
}

// Past the deadline nothing can be allowed any more: the download is denied.
func TestDecideAfterDeadline(t *testing.T) {
	q := &Queue{Notify: func(string, string) {}, Changed: func() {}}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	got := make(chan bool, 1)
	go func() {
		got <- q.Ask(ctx, models.Prompt{ModelID: "m", Repo: "x/m", Deadline: time.Now().Add(50 * time.Millisecond)})
	}()
	waitPending(t, q, 1)
	time.Sleep(80 * time.Millisecond)
	q.Decide("m", true)
	if <-got {
		t.Fatal("allowed after the deadline")
	}
}
