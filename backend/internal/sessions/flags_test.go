package sessions

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/store"
)

// updatesOf is the session.updated events for id waiting on the subscription now.
func updatesOf(updates <-chan apitypes.AppEvent, id string) []apitypes.SessionSummary {
	var out []apitypes.SessionSummary
	for {
		select {
		case e := <-updates:
			if e.Kind == apitypes.AppEventKindSessionUpdated && e.SessionID == id && e.Session != nil {
				out = append(out, *e.Session)
			}
		default:
			return out
		}
	}
}

// childOf makes session id a child of parent.
func childOf(t *testing.T, r *rig, parent, id string) {
	t.Helper()
	if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `UPDATE sessions SET parent_id = ? WHERE id = ?`, parent,
		id); err != nil {
		t.Fatal(err)
	}
}

// A child is not pinned, set aside or renamed: conflict, nothing written, nothing sent. Clearing a flag and the
// settings stay open.
func TestUpdateSession_child(t *testing.T) {
	r := newRig(t)
	par, id := newSession(t, r), newSession(t, r)
	childOf(t, r, par, id)
	before := row(t, r, id)
	for body, field := range map[string]string{`{"pinned":true}`: "pinned", `{"settled":true}`: "settled",
		`{"title":"x"}`: "title"} {
		w := patch(t, r, id, body)
		var e apitypes.Error
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &e) != nil ||
			e.Code != apitypes.ErrorCodeConflict || e.Field != field {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if se := row(t, r, id); !se.UpdatedAt.Equal(before.UpdatedAt) || se.Title != before.Title {
		t.Errorf("row written %+v", se)
	}
	for _, body := range []string{`{"pinned":false}`, `{"mode":"plan"}`} {
		if w := patch(t, r, id, body); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
}

// Pin, unpin, set aside and bring back touch only the row, exclude each other and announce the session once each.
func TestUpdateSession_flags(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	for _, c := range []struct {
		body             string
		pinned, settled  bool
		unsettledWritten bool
		reopened         bool // only one that was set aside is taken back
	}{
		{`{"pinned":true}`, true, false, true, false},
		{`{"settled":true}`, false, true, false, false},
		{`{"settled":false}`, false, false, true, true},
		{`{"settled":false}`, false, false, true, false},
		{`{"settled":true}`, false, true, false, false},
		{`{"pinned":true}`, true, false, true, true},
	} {
		before, _ := r.svc.Store.Get(t.Context(), id)
		time.Sleep(2 * time.Millisecond) // a later unsettled_at than the last write
		w := patch(t, r, id, c.body)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", c.body, w.Code, w.Body)
		}
		var s apitypes.Session
		_ = json.Unmarshal(w.Body.Bytes(), &s)
		se, _ := r.svc.Store.Get(t.Context(), id)
		if se.Pinned != c.pinned || (se.SettledAt != nil) != c.settled || s.Summary.Pinned != c.pinned ||
			s.Summary.Settled != c.settled {
			t.Errorf("%s: row pinned %v settled %v, answer %+v", c.body, se.Pinned, se.SettledAt, s.Summary)
		}
		moved := se.UnsettledAt != nil && (before.UnsettledAt == nil || se.UnsettledAt.After(*before.UnsettledAt))
		if moved != c.unsettledWritten {
			t.Errorf("%s: unsettled_at %v -> %v", c.body, before.UnsettledAt, se.UnsettledAt)
		}
		back := se.ReopenedAt != nil && (before.ReopenedAt == nil || se.ReopenedAt.After(*before.ReopenedAt))
		if back != c.reopened || (s.Summary.ReopenedAt == nil) != (se.ReopenedAt == nil) {
			t.Errorf("%s: reopened_at %v -> %v, answer %v", c.body, before.ReopenedAt, se.ReopenedAt, s.Summary.ReopenedAt)
		}
		if !se.LastActivityAt.Equal(before.LastActivityAt) {
			t.Errorf("%s: last activity moved", c.body)
		}
		if got := updatesOf(updates, id); len(got) != 1 || got[0].Pinned != c.pinned || got[0].Settled != c.settled {
			t.Errorf("%s: session.updated %+v", c.body, got)
		}
	}
	if len(settingsOf(t, r, id)) != 0 {
		t.Error("a flag reached the agent")
	}
	if w := patch(t, r, id, `{"pinned":true,"settled":true}`); w.Code != http.StatusBadRequest ||
		!strings.Contains(w.Body.String(), `"field":"settled"`) {
		t.Errorf("both true: %d %s", w.Code, w.Body)
	}
}

// settled_at is the session's age on the Done shelf: a second settle keeps it, one after a bring-back starts anew, and
// the answer carries it while the session is set aside.
func TestUpdateSession_settledAt(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	settledAt := func(body string) *time.Time {
		t.Helper()
		w := patch(t, r, id, body)
		var s apitypes.Session
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &s) != nil {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
		return s.Summary.SettledAt
	}
	settledAt(`{"settled":true}`)
	old := time.Now().Add(-10 * day).UTC().Truncate(time.Second)
	if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `UPDATE sessions SET settled_at = ? WHERE id = ?`,
		store.Format(old), id); err != nil {
		t.Fatal(err)
	}
	if at := settledAt(`{"settled":true}`); at == nil || !at.Equal(old) {
		t.Errorf("settled again: %v, want %v", at, old)
	}
	if at := settledAt(`{"settled":false}`); at != nil {
		t.Errorf("brought back: %v", at)
	}
	if at := settledAt(`{"settled":true}`); at == nil || !at.After(old) {
		t.Errorf("settled anew: %v, want after %v", at, old)
	}
}

// What the log mirrors into a set-aside session brings it back when the owner is needed: a turn start, an unseen
// end, a status waiting for the owner, a failure. Anything else leaves it set aside.
func TestApplyMirror_bringsBackASettledSession(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	settled := true
	for _, c := range []struct {
		name string
		m    Mirror
		back bool
	}{
		{"done", Mirror{Status: "done"}, false},
		{"approval", Mirror{Status: "approval"}, true},
		{"failed", Mirror{Status: "failed"}, true},
		{"turn start", Mirror{TurnStarted: true}, true},
		{"unseen", Mirror{Unseen: true}, true},
	} {
		// Back to idle first: a session left waiting by the previous case cannot be set aside.
		if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: "idle"}); err != nil {
			t.Fatal(err)
		}
		if err := r.svc.Store.Update(t.Context(), id, Patch{Settled: &settled}); err != nil {
			t.Fatal(err)
		}
		if err := r.svc.Store.ApplyMirror(t.Context(), id, c.m); err != nil {
			t.Fatal(err)
		}
		if se, _ := r.svc.Store.Get(t.Context(), id); (se.SettledAt == nil) != c.back {
			t.Errorf("%s: settled_at %v", c.name, se.SettledAt)
		}
	}
}

// The archived list holds only archived sessions with their archive time, children left out; the sidebar's list carries
// the flags.
func TestListSessions_archivedAndFlags(t *testing.T) {
	r := newRig(t)
	kept, pinned, gone := newSession(t, r), newSession(t, r), newSession(t, r)
	child := newSession(t, r)
	childOf(t, r, kept, child)
	archiveStarted(t, r, child)
	if w := patch(t, r, kept, `{"settled":true}`); w.Code != http.StatusOK {
		t.Fatalf("settle: %d %s", w.Code, w.Body)
	}
	if w := patch(t, r, pinned, `{"pinned":true}`); w.Code != http.StatusOK {
		t.Fatalf("pin: %d %s", w.Code, w.Body)
	}
	if err := r.svc.Archive(t.Context(), gone); err != nil {
		t.Fatal(err)
	}
	list := func(url string) map[string]apitypes.SessionSummary {
		t.Helper()
		w := httptest.NewRecorder()
		(&API{Service: r.svc}).ListSessions(w, httptest.NewRequest("GET", url, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", url, w.Code, w.Body)
		}
		var l apitypes.SessionList
		_ = json.Unmarshal(w.Body.Bytes(), &l)
		out := map[string]apitypes.SessionSummary{}
		for _, s := range l.Items {
			out[s.ID] = s
		}
		return out
	}
	side := list("/api/sessions")
	if len(side) != 2 || !side[kept].Settled || side[kept].Pinned || !side[pinned].Pinned || side[pinned].Settled ||
		side[kept].SettledAt == nil || side[pinned].SettledAt != nil || side[kept].ArchivedAt != nil ||
		side[pinned].ArchivedAt != nil {
		t.Errorf("sidebar list %+v", side)
	}
	if arch := list("/api/sessions?archived=true&projectId=p1"); len(arch) != 1 || arch[gone].ArchivedAt == nil {
		t.Errorf("archived: %+v", arch)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), kept, Mirror{Course: `{"head":"5c1e0b2","steps":[]}`}); err != nil {
		t.Fatal(err)
	}
	if with, without := list("/api/sessions"), list("/api/sessions?course=false"); with[kept].Course == nil || without[kept].Course != nil {
		t.Errorf("course: %+v, with course=false %+v", with[kept].Course, without[kept].Course)
	}
}

// A busy session is never set aside: the service refuses with conflict before anything is written, and the store's
// own guard refuses too (a status mirrored after the read). A failure may be put away.
func TestUpdateSession_settleRefusedWhileBusy(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: "approval"}); err != nil {
		t.Fatal(err)
	}
	before, _ := r.svc.Store.Get(t.Context(), id)
	w := patch(t, r, id, `{"settled":true,"title":"never","model":"sonnet"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"field":"settled"`) {
		t.Errorf("busy: %d %s", w.Code, w.Body)
	}
	if se, _ := r.svc.Store.Get(t.Context(), id); se.SettledAt != nil || se.Title != before.Title ||
		!se.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("row written %+v", se)
	}
	if got := settingsOf(t, r, id); len(got) != 0 {
		t.Errorf("settings reached the agent: %+v", got)
	}
	settled := true
	if err := r.svc.Store.Update(t.Context(), id, Patch{Settled: &settled}); !errors.Is(err, ErrBusy) {
		t.Errorf("store guard %v", err)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: "failed"}); err != nil {
		t.Fatal(err)
	}
	if w := patch(t, r, id, `{"settled":true}`); w.Code != http.StatusOK || !settledRow(t, r, id) {
		t.Errorf("failed: %d %s", w.Code, w.Body)
	}
}
