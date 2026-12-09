package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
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

// A mark left on a child's row does not show: its summary says seen.
func TestSummary_childNeverUnseen(t *testing.T) {
	r := newRig(t)
	par, id := newSession(t, r), newSession(t, r)
	childOf(t, r, par, id)
	if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `UPDATE sessions SET unseen = 1`); err != nil {
		t.Fatal(err)
	}
	for s, want := range map[string]bool{par: true, id: false} {
		if sum, err := r.svc.Summary(t.Context(), row(t, r, s)); err != nil || sum.Unseen != want {
			t.Errorf("unseen %v, %v, want %v", sum.Unseen, err, want)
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

// A child is not pinned, set aside or renamed, its parent archived or not: conflict, nothing written, nothing sent.
// Clearing a flag and the settings stay open.
func TestUpdateSession_child(t *testing.T) {
	r := newRig(t)
	par, id := newSession(t, r), newSession(t, r)
	childOf(t, r, par, id)
	for _, archived := range []bool{false, true} {
		if archived {
			if err := r.svc.Store.Archive(t.Context(), par, false); err != nil {
				t.Fatal(err)
			}
		}
		before := row(t, r, id)
		for body, field := range map[string]string{`{"pinned":true}`: "pinned", `{"settled":true}`: "settled",
			`{"title":"x"}`: "title", `{"settled":false,"title":"x"}`: "title",
			`{"pinned":true,"model":"claude-sonnet-5-5"}`: "pinned"} {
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
	}
	if got := settingsOf(t, r, id); len(got) != 0 {
		t.Errorf("settings reached the agent: %+v", got)
	}
	if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `UPDATE sessions SET pinned = 1 WHERE id = ?`,
		id); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"pinned":false}`, `{"settled":false}`, `{"model":"claude-sonnet-5-5"}`,
		`{"effort":"max"}`, `{"mode":"accept_edits"}`} {
		if w := patch(t, r, id, body); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if row(t, r, id).Pinned {
		t.Error("still pinned")
	}
}

// A parent is not set aside while a child of it is busy, neither by the service nor in the store's write; with its
// children quiet, failed or archived it is.
func TestUpdateSession_settleRefusedWhileChildBusy(t *testing.T) {
	r := newRig(t)
	par, id := newSession(t, r), newSession(t, r)
	childOf(t, r, par, id)
	settled, back := true, false
	mirrored := func(status string) {
		t.Helper()
		if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	for _, status := range []string{"working", "queued", "approval", "question", "plan"} {
		mirrored(status)
		w := patch(t, r, par, `{"settled":true,"model":"claude-sonnet-5-5"}`)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"field":"settled"`) {
			t.Errorf("%s: %d %s", status, w.Code, w.Body)
		}
		if err := r.svc.Store.Update(t.Context(), par, Patch{Settled: &settled}); !errors.Is(err, ErrBusy) {
			t.Errorf("%s: store guard %v", status, err)
		}
		if settledRow(t, r, par) {
			t.Errorf("%s: set aside", status)
		}
	}
	if got := settingsOf(t, r, par); len(got) != 0 {
		t.Errorf("settings reached the agent: %+v", got)
	}
	for _, status := range []string{"idle", "done", "failed", "archived"} {
		if status == "archived" {
			mirrored("working")
			if err := r.svc.Store.Archive(t.Context(), id, false); err != nil {
				t.Fatal(err)
			}
		} else {
			mirrored(status)
		}
		if w := patch(t, r, par, `{"settled":true}`); w.Code != http.StatusOK || !settledRow(t, r, par) {
			t.Errorf("%s: %d %s", status, w.Code, w.Body)
		}
		if err := r.svc.Store.Update(t.Context(), par, Patch{Settled: &back}); err != nil {
			t.Fatal(err)
		}
	}
}

// A child is never marked unseen, by an event or by a turn cut off without one; its parent is.
func TestApplyMirror_childNeverUnseen(t *testing.T) {
	r := newRig(t)
	for _, m := range []Mirror{{LastSeq: 1000, TurnEnded: true, Unseen: true}, {Status: "failed", Unseen: true}} {
		par, id := newSession(t, r), newSession(t, r)
		childOf(t, r, par, id)
		for _, s := range []string{par, id} {
			if err := r.svc.Store.ApplyMirror(t.Context(), s, m); err != nil {
				t.Fatal(err)
			}
		}
		if !row(t, r, par).Unseen || row(t, r, id).Unseen {
			t.Errorf("%+v: parent unseen %v, child %v", m, row(t, r, par).Unseen, row(t, r, id).Unseen)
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
	}{
		{`{"pinned":true}`, true, false, true},
		{`{"settled":true}`, false, true, false},
		{`{"pinned":true}`, true, false, true},
		{`{"pinned":false}`, false, false, true},
		{`{"settled":true}`, false, true, false},
		{`{"settled":false}`, false, false, true},
		{`{"pinned":false,"settled":false}`, false, false, true},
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
	if len(updatesOf(updates, id)) != 0 {
		t.Error("a refused update was announced")
	}
	if err := r.svc.Archive(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"pinned":true}`, `{"settled":true}`} {
		if w := patch(t, r, id, body); w.Code != http.StatusConflict ||
			!strings.Contains(w.Body.String(), "session_archived") {
			t.Errorf("archived %s: %d %s", body, w.Code, w.Body)
		}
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
		{"working", Mirror{Status: "working"}, false},
		{"done", Mirror{Status: "done"}, false},
		{"idle", Mirror{Status: "idle"}, false},
		{"settings", Mirror{Model: "x"}, false},
		{"approval", Mirror{Status: "approval"}, true},
		{"question", Mirror{Status: "question"}, true},
		{"plan", Mirror{Status: "plan"}, true},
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

// Through the follower: a set-aside session whose log shows a turn start and then an approval is back in the main
// list, and the sidebar hears it.
func TestFollow_bringsBackASettledSession(t *testing.T) {
	r := newRig(t)
	r.sb.api.Script = func(string) []event.EventDraft {
		d, _ := json.Marshal(event.PermissionRequested{RequestID: "p1", Tool: "Bash", Kind: event.PermissionKindCommand,
			Mode: event.PermissionModeAuto})
		return []event.EventDraft{{Kind: event.KindPermissionRequested, Data: d}}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := r.svc.Start(ctx); err != nil {
		t.Fatal(err)
	}
	id := newSession(t, r)
	if w := patch(t, r, id, `{"settled":true}`); w.Code != http.StatusOK {
		t.Fatalf("settle: %d %s", w.Code, w.Body)
	}
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	if _, err := r.svc.Command(ctx, id, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go",
		Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	waitRow(t, r, id, func(se Session) bool { return se.Status == "approval" && se.SettledAt == nil })
	deadline := time.After(waittest.HangGuard)
	for {
		select {
		case e := <-updates:
			if e.Session != nil && e.SessionID == id && e.Session.Status == apitypes.SessionStatusApproval {
				if e.Session.Settled {
					t.Errorf("announced still settled: %+v", e.Session)
				}
				return
			}
		case <-deadline:
			t.Fatal("no session.updated with status approval")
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
		side[kept].ArchivedAt != nil || side[pinned].ArchivedAt != nil {
		t.Errorf("sidebar list %+v", side)
	}
	for _, url := range []string{"/api/sessions?archived=true", "/api/sessions?archived=true&projectId=p1"} {
		if arch := list(url); len(arch) != 1 || arch[gone].ArchivedAt == nil {
			t.Errorf("%s: %+v", url, arch)
		}
	}
	if arch := list("/api/sessions?archived=true&projectId=nope"); len(arch) != 0 {
		t.Errorf("archived of another project: %+v", arch)
	}
	if side := list("/api/sessions?archived=false"); len(side) != 2 {
		t.Errorf("archived=false: %+v", side)
	}
}

// A busy session (working, queued, waiting for the owner) is never set aside: the service refuses with conflict before anything is written,
// and the store's own guard refuses too (a status mirrored after the read). A failure may be put away.
func TestUpdateSession_settleRefusedWhileBusy(t *testing.T) {
	r := newRig(t)
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	for _, status := range []string{"working", "queued", "approval", "question", "plan"} {
		id := newSession(t, r)
		if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: status}); err != nil {
			t.Fatal(err)
		}
		updatesOf(updates, id)
		before, _ := r.svc.Store.Get(t.Context(), id)
		w := patch(t, r, id, `{"settled":true,"title":"never"}`)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"field":"settled"`) {
			t.Errorf("%s: %d %s", status, w.Code, w.Body)
		}
		if se, _ := r.svc.Store.Get(t.Context(), id); se.SettledAt != nil || se.Title != before.Title ||
			!se.UpdatedAt.Equal(before.UpdatedAt) {
			t.Errorf("%s: row written %+v", status, se)
		}
		if got := updatesOf(updates, id); len(got) != 0 {
			t.Errorf("%s: published %+v", status, got)
		}
		settled := true
		if err := r.svc.Store.Update(t.Context(), id, Patch{Settled: &settled}); !errors.Is(err, ErrBusy) {
			t.Errorf("%s: store guard %v", status, err)
		}
		if se, _ := r.svc.Store.Get(t.Context(), id); se.SettledAt != nil {
			t.Errorf("%s: store guard wrote", status)
		}
	}
	settled := true
	if err := r.svc.Store.Update(t.Context(), "nope", Patch{Settled: &settled}); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing session: %v", err)
	}
	id := newSession(t, r)
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: "failed"}); err != nil {
		t.Fatal(err)
	}
	if w := patch(t, r, id, `{"settled":true}`); w.Code != http.StatusOK {
		t.Errorf("failed: %d %s", w.Code, w.Body)
	}
	if se, _ := r.svc.Store.Get(t.Context(), id); se.SettledAt == nil {
		t.Error("failed session not set aside")
	}
}

// A turn end brings a set-aside session back only when the owner has not seen it: with seen_seq already at the
// event's seq (a mark from the session stream ahead of the mirror) it stays set aside.
func TestApplyMirror_seenTurnEndKeepsSettled(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	settled := true
	if err := r.svc.Store.MarkSeen(t.Context(), id, 5); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Update(t.Context(), id, Patch{Settled: &settled}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: 5, TurnEnded: true, Unseen: true}); err != nil {
		t.Fatal(err)
	}
	if se, _ := r.svc.Store.Get(t.Context(), id); se.SettledAt == nil || se.Unseen {
		t.Errorf("seen turn end: settled %v, unseen %v", se.SettledAt, se.Unseen)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: 6, TurnEnded: true, Unseen: true}); err != nil {
		t.Fatal(err)
	}
	if se, _ := r.svc.Store.Get(t.Context(), id); se.SettledAt != nil || !se.Unseen {
		t.Errorf("unseen turn end: settled %v, unseen %v", se.SettledAt, se.Unseen)
	}
}

// Setting aside goes to the row before any settings command: a request that also changes model, effort or mode on
// a session waiting for the owner is refused with nothing sent to the agent.
func TestUpdateSession_settleRefusedSendsNothing(t *testing.T) {
	r := newRig(t)
	id := newSession(t, r)
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: "approval"}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"settled":true,"model":"claude-sonnet-5-5"}`, `{"settled":true,"effort":"max"}`,
		`{"settled":true,"mode":"accept_edits","title":"x"}`} {
		w := patch(t, r, id, body)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"field":"settled"`) {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	if got := settingsOf(t, r, id); len(got) != 0 {
		t.Errorf("settings reached the agent: %+v", got)
	}
	// The store's own guard as well (a status mirrored after the service read the row): a store that reports the
	// session idle to the service but holds it waiting.
	r.svc.Store = idleOnGet{SQL: r.svc.Store.(SQL)}
	if w := patch(t, r, id, `{"settled":true,"model":"claude-sonnet-5-5"}`); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), `"field":"settled"`) {
		t.Errorf("guard in the write: %d %s", w.Code, w.Body)
	}
	if got := settingsOf(t, r, id); len(got) != 0 {
		t.Errorf("settings reached the agent past the write's guard: %+v", got)
	}
}

// idleOnGet reads every session as idle: the service's check passes, the write's guard sees the real status.
type idleOnGet struct{ SQL }

func (s idleOnGet) Get(ctx context.Context, id string) (Session, error) {
	se, err := s.SQL.Get(ctx, id)
	se.Status = "idle"
	return se, err
}
