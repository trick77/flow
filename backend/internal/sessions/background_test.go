package sessions

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

func backgroundEvent(t *testing.T, seq int64, n int) event.Event {
	t.Helper()
	b, err := json.Marshal(event.SessionBackground{Count: n})
	if err != nil {
		t.Fatal(err)
	}
	return event.Event{V: 1, Seq: seq, TS: time.Now(), Kind: event.KindSessionBackground, Data: b}
}

// published takes the session.updated summaries the hub announces for id until one has backgroundTasks want (or the
// hang guard ends the wait); want < 0 expects none and takes them until none comes for a moment.
func published(updates <-chan apitypes.AppEvent, id string, want int) []apitypes.SessionSummary {
	var out []apitypes.SessionSummary
	guard := time.After(waittest.HangGuard)
	for {
		quiet := guard
		if want < 0 {
			quiet = time.After(200 * time.Millisecond)
		}
		select {
		case e := <-updates:
			if e.Session != nil && e.SessionID == id {
				out = append(out, *e.Session)
				if want >= 0 && e.Session.BackgroundTasks == want {
					return out
				}
			}
		case <-quiet:
			return out
		}
	}
}

// session.background goes into the row and the summary, announced; a stopped sandbox ends every session's background
// tasks, whatever its status, without moving its last activity.
func TestBackground_mirrorAndSandboxStop(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	busy, done, none := newSession(t, r), newSession(t, r), newSession(t, r)
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	for i, id := range []string{busy, done} {
		se, err := r.svc.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{backgroundEvent(t, 1, 1),
			backgroundEvent(t, 2, 2+i)}}, se, map[string]bool{}, map[string]toolInfo{})
	}
	if err := r.svc.Store.ApplyMirror(ctx, done, Mirror{Status: "done"}); err != nil {
		t.Fatal(err)
	}
	se, err := r.svc.Store.Get(ctx, done)
	if err != nil {
		t.Fatal(err)
	}
	if se.BackgroundTasks != 3 {
		t.Fatalf("row background_tasks %d, want 3", se.BackgroundTasks)
	}
	if sum, err := r.svc.Summary(ctx, se); err != nil || sum.BackgroundTasks != 3 {
		t.Errorf("summary backgroundTasks %d, %v, want 3", sum.BackgroundTasks, err)
	}
	got := published(updates, busy, 2)
	if len(got) == 0 || got[len(got)-1].BackgroundTasks != 2 {
		t.Errorf("announced %+v, want backgroundTasks 2 last", got)
	}

	// The sandbox stops: every session of it is cut off.
	for _, id := range []string{busy, done, none} {
		se, err := r.svc.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		r.svc.turnCutOff(ctx, se)
		after, err := r.svc.Store.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if after.BackgroundTasks != 0 {
			t.Errorf("%s: background_tasks %d after the stop, want 0", id, after.BackgroundTasks)
		}
		if !after.LastActivityAt.Equal(se.LastActivityAt) {
			t.Errorf("%s: last activity %v moved to %v", id, se.LastActivityAt, after.LastActivityAt)
		}
		if after.Status != se.Status {
			t.Errorf("%s: status %s became %s, want it kept (no turn ran)", id, se.Status, after.Status)
		}
		want := 0
		if id == none {
			want = -1
		}
		got := published(updates, id, want)
		switch {
		case id == none && len(got) != 0:
			t.Errorf("%s announced %+v, want nothing: nothing changed", id, got)
		case id != none && (len(got) == 0 || got[len(got)-1].BackgroundTasks != 0):
			t.Errorf("%s announced %+v, want backgroundTasks 0", id, got)
		}
	}
}
