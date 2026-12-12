package sessions

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/sandboxes"
)

// With recaps on the archive never drops the log: the final pass reads it, still there, closes, and only then is
// the log dropped. A later pass and a sweep ask nothing more.
func TestLogDrop_afterTheFinalRecap(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	ctx := t.Context()
	id := newSession(t, r)
	lg.mu.Lock()
	lg.logs[id] = []event.Event{owner(t, 1, long(300)), agentText(t, 2, "done"), turnEnd(t, 3)}
	lg.mu.Unlock()
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{LastSeq: 3, TurnEnded: true, At: *now}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	if drops := r.sb.api.SessionLogDrops(); len(drops) != 0 {
		t.Fatalf("archive dropped the log with recaps on: %v", drops)
	}
	var atRead []string
	var readErr error
	rc.before = func() {
		_, readErr = r.sb.api.Session(ctx, id)
		atRead = r.sb.api.SessionLogDrops()
	}
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d", n)
	}
	if readErr != nil || len(atRead) != 0 {
		t.Errorf("log at the final pass: %v, drops %v", readErr, atRead)
	}
	if se := row(t, r, id); !se.RecapClosed || !se.LogDropped ||
		!slices.Equal(r.sb.api.SessionLogDrops(), []string{id}) {
		t.Errorf("closed %v, dropped %v, drops %v", se.RecapClosed, se.LogDropped, r.sb.api.SessionLogDrops())
	}
	recapPass(t, r)
	r.svc.Sweep(ctx, r.sb.api)
	if drops := r.sb.api.SessionLogDrops(); len(drops) != 1 {
		t.Errorf("asked again: %v", drops)
	}
	se := row(t, r, id)
	if se.Recap == "" {
		t.Error("recap gone with the log")
	}
	// The history file's head is what the row holds when the log goes, the final recap included.
	p, err := r.svc.Projects.Get(ctx, se.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	h, ok := r.sb.api.DroppedHistory(id)
	if !ok || h.Title != se.Title || h.Title == "" || h.Project != p.Name || h.Branch != se.Branch ||
		h.Recap != se.Recap || se.ArchivedAt == nil || !h.ArchivedAt.Equal(*se.ArchivedAt) {
		t.Errorf("history head %+v (%v), row %q %q %q %v, project %q", h, ok, se.Title, se.Branch, se.Recap,
			se.ArchivedAt, p.Name)
	}
}

// A child ended by its parent keeps its log while the parent keeps its own: neither its archive nor a sweep drops it,
// whatever its recap columns say. The parent's archive (recaps off: its log goes at once) takes it along, and the next
// sweep drops the child's log.
func TestLogDrop_child(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	par, ended, open := newSession(t, r), newSession(t, r), newSession(t, r)
	childOf(t, r, par, ended)
	childOf(t, r, par, open)
	archiveStarted(t, r, ended)
	if se := row(t, r, ended); se.LogDropped || len(r.sb.api.SessionLogDrops()) != 0 {
		t.Fatalf("child's archive: dropped %v, drops %v", se.LogDropped, r.sb.api.SessionLogDrops())
	}
	r.svc.Sweep(ctx, r.sb.api)
	if due, err := r.svc.Store.LogsDue(ctx, 10); err != nil || len(due) != 0 {
		t.Fatalf("due before the parent's archive: %v, %v", due, err)
	}
	if row(t, r, ended).LogDropped || len(r.sb.api.SessionLogDrops()) != 0 {
		t.Fatalf("sweep before the parent's archive: drops %v", r.sb.api.SessionLogDrops())
	}
	if err := r.svc.Archive(ctx, par); err != nil {
		t.Fatal(err)
	}
	if !row(t, r, par).LogDropped || row(t, r, open).ArchivedAt == nil {
		t.Fatalf("parent's archive: parent dropped %v, open child archived %v, drops %v", row(t, r, par).LogDropped,
			row(t, r, open).ArchivedAt != nil, r.sb.api.SessionLogDrops())
	}
	r.svc.Sweep(ctx, r.sb.api)
	drops := r.sb.api.SessionLogDrops()
	if !row(t, r, ended).LogDropped || !row(t, r, open).LogDropped || len(drops) != 3 || drops[0] != par {
		t.Errorf("sweep after the parent's archive: drops %v", drops)
	}
}

// With recaps off the archive closes the final pass itself and drops the log at once.
func TestLogDrop_recapsOff(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	id := newSession(t, r)
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	if se, _ := r.svc.Store.Get(ctx, id); !se.RecapClosed || !se.LogDropped ||
		!slices.Equal(r.sb.api.SessionLogDrops(), []string{id}) {
		t.Errorf("closed %v, dropped %v, drops %v", se.RecapClosed, se.LogDropped, r.sb.api.SessionLogDrops())
	}
}

// An archive made while the sandbox was stopped drops nothing until a sweep finished its cleanup, also when the final
// recap pass closes first; the sweep then drops the log.
func TestLogDrop_waitsForTheCleanup(t *testing.T) {
	r := newRig(t)
	r.svc.Recaps = &fakeRecapper{}
	ctx := t.Context()
	id := newSession(t, r)
	r.sb.warmErr = sandboxes.ErrNotWarm
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	r.sb.warmErr = nil
	// The pass reads the log, which holds no stage, and closes; the cleanup is still pending.
	if _, err := r.svc.RecapPass(ctx); err != nil {
		t.Fatal(err)
	}
	if se, _ := r.svc.Store.Get(ctx, id); !se.RecapClosed || !se.CleanupPending || se.LogDropped ||
		len(r.sb.api.SessionLogDrops()) != 0 {
		t.Fatalf("closed %v, pending %v, dropped %v, drops %v", se.RecapClosed, se.CleanupPending, se.LogDropped,
			r.sb.api.SessionLogDrops())
	}
	r.svc.Sweep(ctx, r.sb.api)
	if se, _ := r.svc.Store.Get(ctx, id); se.CleanupPending || !se.LogDropped ||
		!slices.Equal(r.sb.api.SessionLogDrops(), []string{id}) {
		t.Errorf("pending %v, dropped %v, drops %v", se.CleanupPending, se.LogDropped, r.sb.api.SessionLogDrops())
	}
}
