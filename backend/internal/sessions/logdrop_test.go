package sessions

import (
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/sandboxes"
)

// With recaps on the archive never drops the log: the final pass reads it, still there, closes, and only then is
// the log dropped and the archive search kicked. A later pass and a sweep ask nothing more.
func TestLogDrop_afterTheFinalRecap(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	search := &fakeSearch{}
	r.svc.Search = search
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
	before := search.kicked()
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d", n)
	}
	if readErr != nil || len(atRead) != 0 {
		t.Errorf("log at the final pass: %v, drops %v", readErr, atRead)
	}
	if after := search.kicked(); before != 0 || after != 1 {
		t.Errorf("search kicked %d times before the pass closed, %d after", before, after)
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

// A child's log goes once its own final recap pass closed and its parent's log went, whichever comes first.
func TestLogDrop_childFinalRecap(t *testing.T) {
	for _, parentFirst := range []bool{true, false} {
		t.Run(fmt.Sprint("parent first ", parentFirst), func(t *testing.T) {
			r, _, _, lg := recapRig(t)
			ctx := t.Context()
			par, child := newSession(t, r), newSession(t, r)
			childOf(t, r, par, child)
			lg.mu.Lock()
			for _, id := range []string{par, child} {
				lg.logs[id] = []event.Event{owner(t, 1, long(300)), agentText(t, 2, "done"), turnEnd(t, 3)}
			}
			lg.mu.Unlock()
			if err := r.svc.Archive(ctx, par); err != nil {
				t.Fatal(err)
			}
			order := []string{par, child}
			if !parentFirst {
				order = []string{child, par}
			}
			r.svc.recaps().recapOne(ctx, lg, row(t, r, order[0]))
			r.svc.Sweep(ctx, r.sb.api)
			r.svc.dropLogOf(ctx, r.sb.api, child) // logDue refuses it as LogsDue does
			if p, c := row(t, r, par), row(t, r, child); p.LogDropped != parentFirst || c.RecapClosed == parentFirst ||
				c.LogDropped {
				t.Fatalf("first pass: parent dropped %v, child closed %v, dropped %v", p.LogDropped, c.RecapClosed,
					c.LogDropped)
			}
			r.svc.recaps().recapOne(ctx, lg, row(t, r, order[1]))
			if !parentFirst { // the parent's close drops its own log alone
				r.svc.Sweep(ctx, r.sb.api)
			}
			if c := row(t, r, child); c.Recap == "" || !c.LogDropped ||
				!slices.Equal(r.sb.api.SessionLogDrops(), []string{par, child}) {
				t.Errorf("child: recap %q, dropped %v, drops %v", c.Recap, c.LogDropped, r.sb.api.SessionLogDrops())
			}
		})
	}
}

// A create whose first message failed is undone with the log its host wrote: no row is left for a sweep to find it by.
func TestLogDrop_undoneCreate(t *testing.T) {
	r := newRig(t)
	r.svc.Sandboxes = &fakeSandboxesAPI{api: &failingCommand{Fake: r.sb.api}}
	if w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
		"message":{"clientId":"c1","text":"go"}}`); w.Code < http.StatusInternalServerError {
		t.Fatalf("failing message: %d %s", w.Code, w.Body)
	}
	if list, err := r.svc.Store.List(t.Context(), ListFilter{}); err != nil || len(list) != 0 {
		t.Fatalf("rows %v, %v, want none", list, err)
	}
	if left := r.sb.api.SessionStates(); len(left) != 0 || len(r.sb.api.SessionLogDrops()) != 1 {
		t.Errorf("session logs left %v, drops %v", left, r.sb.api.SessionLogDrops())
	}
}

// A child ended by its parent keeps its log while the parent keeps its own: neither its archive nor a sweep drops it,
// its final recap pass closed (recaps off). The parent's archive (recaps off: its log goes at once) takes it along, and the next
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
	if due, err := r.svc.Store.LogsDue(ctx, 10, false); err != nil || len(due) != 0 {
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

// A child's pass left open (migration 0109, or a start with recaps) holds its log while recaps are on. With recaps off
// nothing would close it: the sweep drops the log and closes the pass, or a later start with recaps would read a log
// that is gone. A main session's open pass keeps its log either way.
func TestLogDrop_childOpenPassRecapsOff(t *testing.T) {
	r := newRig(t)
	search := &fakeSearch{}
	r.svc.Search = search
	ctx := t.Context()
	par, child, main := newSession(t, r), newSession(t, r), newSession(t, r)
	childOf(t, r, par, child)
	for _, id := range []string{par, main} {
		if err := r.svc.Archive(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.svc.Store.(SQL).DB.ExecContext(ctx, `UPDATE sessions SET recap_closed = 0, log_dropped = 0
		WHERE id IN (?, ?)`, child, main); err != nil {
		t.Fatal(err)
	}
	dropped := len(r.sb.api.SessionLogDrops())
	r.svc.Recaps = &fakeRecapper{}
	r.svc.Sweep(ctx, r.sb.api)
	r.svc.dropLogOf(ctx, r.sb.api, child)
	if drops := r.sb.api.SessionLogDrops(); len(drops) != dropped || row(t, r, child).RecapClosed {
		t.Fatalf("recaps on: drops %v, closed %v", drops, row(t, r, child).RecapClosed)
	}
	r.svc.Recaps = nil
	kicked := search.kicked()
	if !logDue(row(t, r, child), true, true) { // the same rule as the sweep's LogsDue
		t.Error("recaps off: logDue refuses the child")
	}
	r.svc.Sweep(ctx, r.sb.api)
	r.svc.dropLogOf(ctx, r.sb.api, main)
	if drops := r.sb.api.SessionLogDrops(); !slices.Equal(drops[dropped:], []string{child}) {
		t.Errorf("recaps off: drops %v, want the child's alone", drops[dropped:])
	}
	if c := row(t, r, child); !c.LogDropped || !c.RecapClosed || search.kicked() != kicked+1 {
		t.Errorf("child: dropped %v, closed %v, search kicked %d times", c.LogDropped, c.RecapClosed,
			search.kicked()-kicked)
	}
	if m := row(t, r, main); m.LogDropped || m.RecapClosed {
		t.Errorf("main session: dropped %v, closed %v", m.LogDropped, m.RecapClosed)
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
