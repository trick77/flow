package sessions

import (
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// queuedOf is what the session's summary says waits in its queue.
func queuedOf(t *testing.T, r *rig, id string) int {
	t.Helper()
	sum, err := r.svc.Summary(t.Context(), row(t, r, id))
	if err != nil {
		t.Fatal(err)
	}
	return sum.Queued
}

// queueLog is a log of five queue events: m1 and m2 queued, m1 again (sent now: it moves to the head), then m1 sent and
// m2 removed.
func queueLog(t *testing.T) []event.Event {
	t.Helper()
	queued := func(seq int64, id string, front bool) event.Event {
		return ev(t, seq, 0, event.KindMessageQueued, event.MessageQueued{MessageID: id, Text: "x",
			Origin: event.MessageOriginUser, Front: front})
	}
	dequeued := func(seq int64, id string, why event.DequeueReason) event.Event {
		return ev(t, seq, 0, event.KindMessageDequeued, event.MessageDequeued{MessageID: id, Reason: why})
	}
	return []event.Event{queued(1, "m1", false), queued(2, "m2", false), queued(3, "m1", true),
		dequeued(4, "m1", event.DequeueReasonSent), dequeued(5, "m2", event.DequeueReasonRemoved)}
}

// pass mirrors evs as one stream of a follower that just attached.
func pass(t *testing.T, r *rig, id string, evs []event.Event) {
	t.Helper()
	r.svc.mirror(t.Context(), scripted{API: r.sb.api, evs: evs}, row(t, r, id), map[string]bool{}, map[string]toolInfo{})
}

// The summary counts the messages waiting in the session's queue, a moved one once, whatever took one out, over a
// re-attach that brings events again and a server restart; each changed count is announced, an unchanged one is not.
func TestQueued_mirrored(t *testing.T) {
	r := newRig(t)
	id := quietRow(t, r)
	log := queueLog(t)
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	pass(t, r, id, log[:3])
	if n := queuedOf(t, r, id); n != 2 {
		t.Errorf("after the moved message %d queued, want 2", n)
	}
	pass(t, r, id, log[:3]) // a stream that starts over
	if n := queuedOf(t, r, id); n != 2 {
		t.Errorf("after the replay %d queued, want 2", n)
	}
	// A restart: a new service on the same database, its follower reading on.
	r.svc = &Service{Store: r.svc.Store, Projects: r.svc.Projects, Sandboxes: r.sb, Hub: r.hub, Log: r.svc.Log}
	for i, want := range []int{1, 0} {
		pass(t, r, id, log[:4+i])
		if n := queuedOf(t, r, id); n != want {
			t.Errorf("after event %d %d queued, want %d", 4+i, n, want)
		}
	}
	var told []int
	for len(updates) > 0 {
		if e := <-updates; e.Kind == apitypes.AppEventKindSessionUpdated {
			told = append(told, e.Session.Queued)
		}
	}
	if len(told) != 4 || told[0] != 1 || told[1] != 2 || told[2] != 1 || told[3] != 0 {
		t.Errorf("announced %v, want 1 2 1 0", told)
	}
}

// A session from before the column, with messages waiting, counts none until its next queue event, which reads the rest
// of the queue from the log.
func TestQueued_fromBeforeTheColumn(t *testing.T) {
	r := newRig(t)
	id := quietRow(t, r)
	if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(),
		`UPDATE sessions SET queued_ids = NULL, last_seq = 3 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	if n := queuedOf(t, r, id); n != 0 {
		t.Errorf("%d queued before any event", n)
	}
	pass(t, r, id, queueLog(t)[:4])
	if n := queuedOf(t, r, id); n != 1 {
		t.Errorf("%d queued, want 1 (m2)", n)
	}
}

// Nothing waits in a session that is over.
func TestQueued_over(t *testing.T) {
	r := newRig(t)
	par, child := quietRow(t, r), quietRow(t, r)
	childOf(t, r, par, child)
	for _, id := range []string{par, child} {
		pass(t, r, id, queueLog(t)[:3])
	}
	if err := r.svc.Store.End(t.Context(), child); err != nil {
		t.Fatal(err)
	}
	if n, live := queuedOf(t, r, child), queuedOf(t, r, par); n != 0 || live != 2 {
		t.Errorf("ended: %d queued, its live parent %d, want 0 and 2", n, live)
	}
	if err := r.svc.Store.Archive(t.Context(), par, false); err != nil {
		t.Fatal(err)
	}
	if n := queuedOf(t, r, par); n != 0 {
		t.Errorf("archived: %d queued", n)
	}
}
