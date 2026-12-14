package sessions

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// revisionBody is a create of a spec session revising spec, with its first message's clientId.
func revisionBody(spec, clientID string) string {
	return `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"claude-opus-5-5","mode":"plan","kind":"spec",` +
		`"revises":"` + spec + `","message":{"clientId":"` + clientID + `","text":"Change the scope"}}`
}

// builtSpec is an approved spec session of p1 with a plan in its log and its cold build session: their ids.
func builtSpec(t *testing.T, r *rig) (spec, build string) {
	t.Helper()
	spec = approvedSpec(t, r, "p1")
	seedSpecLog(t, r, spec)
	w := create(t, r, buildBody(spec, "b-"+spec))
	if w.Code != http.StatusCreated {
		t.Fatalf("build: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	return spec, s.Summary.ID
}

// revision creates a revision of spec and returns its row.
func revision(t *testing.T, r *rig, spec, clientID string) Session {
	t.Helper()
	w := create(t, r, revisionBody(spec, clientID))
	if w.Code != http.StatusCreated {
		t.Fatalf("revision: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	return row(t, r, s.Summary.ID)
}

// approve gives revision id an approved plan ("Plan two") and mirrors the owner's approval, which sends it.
func approve(t *testing.T, r *rig, id string) {
	t.Helper()
	seedSpecLog(t, r, id)
	se := row(t, r, id)
	e := ev(t, se.LastSeq+1, 0, event.KindPlanResolved, event.PlanResolved{RequestID: "q2",
		Decision: event.PlanDecisionApproved, Mode: event.PermissionModePlan})
	r.svc.mirror(t.Context(), scripted{API: r.sb.api, evs: []event.Event{e}}, se, map[string]bool{},
		map[string]toolInfo{})
	r.svc.reviewing.Wait()
}

// A revision is a spec session naming a built spec, the original or a revision sent: its row belongs to the build,
// and its first message carries the spec the build works by now, marked as the base. Refused: revises without kind
// spec, an unknown id or no spec session, a spec not built, a second open revision; a build from a revision.
func TestRevision_create(t *testing.T) {
	r := newRig(t)
	spec, build := builtSpec(t, r)
	for name, c := range map[string]struct {
		body string
		code int
	}{
		"a build session": {`{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"claude-sonnet-5-5",` +
			`"mode":"auto","revises":"` + spec + `","message":{"clientId":"x1","text":"go"}}`, http.StatusBadRequest},
		"unknown":   {revisionBody("nope", "x2"), http.StatusBadRequest},
		"the build": {revisionBody(build, "x3"), http.StatusBadRequest},
		"not built": {revisionBody(approvedSpec(t, r, "p1"), "x4"), http.StatusConflict},
	} {
		if w := create(t, r, c.body); w.Code != c.code || !strings.Contains(w.Body.String(), `"field":"revises"`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	rev := revision(t, r, spec, "v1")
	if rev.RevisionOf == nil || *rev.RevisionOf != build || rev.RevisionSentAt != nil || rowKind(rev) != "spec" {
		t.Fatalf("revision row %+v", rev)
	}
	want := event.MessageSpec{SessionID: spec, Title: "The spec", Version: 2, Plan: "Plan two",
		Revision: event.SpecRevisionBase}
	if got := userMessages(t, r, rev.ID); len(got) != 1 || got[0].Text != "Change the scope" || got[0].Spec == nil ||
		*got[0].Spec != want {
		t.Errorf("first message %+v", got)
	}
	if w := create(t, r, revisionBody(spec, "v2")); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), "open revision") {
		t.Errorf("second open revision: %d %s", w.Code, w.Body)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), rev.ID, Mirror{SpecApproved: &noteNow}); err != nil {
		t.Fatal(err)
	}
	if w := create(t, r, buildBody(rev.ID, "b2")); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), `"field":"specId"`) {
		t.Errorf("a build from the revision: %d %s", w.Code, w.Body)
	}
}

// The approval sends the revision's plan to its build once, as a message with the plan marked approved; the
// revision is frozen then, and the next revision starts from it. A build whose host is down is started for it.
func TestRevision_delivered(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	spec, build := builtSpec(t, r)
	rev := revision(t, r, spec, "v1")
	if err := r.sb.api.StopSession(ctx, build, false); err != nil {
		t.Fatal(err)
	}
	approve(t, r, rev.ID)
	want := event.MessageSpec{SessionID: rev.ID, Title: rev.Title, Version: 2, Plan: "Plan two",
		Revision: event.SpecRevisionApproved}
	got := userMessages(t, r, build)
	if len(got) != 2 || got[1].Text != "" || got[1].Spec == nil || *got[1].Spec != want {
		t.Fatalf("build's messages %+v", got)
	}
	if u := hostUnit(t, r, build); u != flowdproto.UnitActive {
		t.Errorf("build's host %s", u)
	}
	se := row(t, r, rev.ID)
	if se.RevisionSentAt == nil || !frozen(se) {
		t.Errorf("revision sent at %v", se.RevisionSentAt)
	}
	// Tried again (the idle tick, a repeat of the approval's send): nothing more.
	r.svc.deliverRevision(ctx, rev.ID)
	r.svc.deliverRevisions(ctx)
	if got := userMessages(t, r, build); len(got) != 2 {
		t.Errorf("sent again: %d messages", len(got))
	}
	if _, err := r.svc.Command(ctx, rev.ID, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1",
		Text: "more", Origin: event.MessageOriginUser}); !isConflict(err, "") {
		t.Errorf("message to the sent revision: %v", err)
	}
	next := revision(t, r, rev.ID, "v2")
	if next.RevisionOf == nil || *next.RevisionOf != build {
		t.Fatalf("next revision of %v", next.RevisionOf)
	}
	if got := userMessages(t, r, next.ID); len(got) != 1 || got[0].Spec == nil || got[0].Spec.SessionID != rev.ID {
		t.Errorf("next revision's base %+v", got)
	}
}

// The revision's files are copied into the build's worktrees before its plan is sent; a copy that fails is logged and
// the plan goes anyway, marked so the agent is told.
func TestRevision_filesCopied(t *testing.T) {
	r := newRig(t)
	spec, build := builtSpec(t, r)
	rev := revision(t, r, spec, "v1")
	approve(t, r, rev.ID)
	if got := r.sb.api.SpecFileCopies(); !slices.Equal(got, []string{build + " " + rev.ID}) {
		t.Errorf("copies %v", got)
	}
	if got := userMessages(t, r, build); len(got) != 2 || got[1].Spec == nil || got[1].Spec.FilesNotCopied {
		t.Fatalf("build's messages %+v", got)
	}

	r = newRig(t)
	r.sb.api.SpecFilesErr = errors.New("disk full")
	spec, build = builtSpec(t, r)
	rev = revision(t, r, spec, "v1")
	approve(t, r, rev.ID)
	if got := userMessages(t, r, build); len(got) != 2 || got[1].Spec == nil || !got[1].Spec.FilesNotCopied {
		t.Fatalf("build's messages after a failed copy %+v", got)
	}
	if row(t, r, rev.ID).RevisionSentAt == nil {
		t.Error("not stamped sent")
	}
}

// A revision approved while it still works (its turn open, a message on its way to it) is sent once that is over:
// at its turn's end. Messages to it meanwhile go through, the freeze comes after them.
func TestRevision_waitsForItsTurn(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	r.sb.api.Script = holdScript(t)
	spec, build := builtSpec(t, r)
	rev := revision(t, r, spec, "v1")
	seedSpecLog(t, r, rev.ID)
	if _, err := r.svc.Command(ctx, rev.ID, "h1", event.CmdMessageSend, event.MessageSend{MessageID: "h1",
		Text: "hold on", Origin: event.MessageOriginUser}); err != nil {
		t.Fatal(err)
	}
	se := row(t, r, rev.ID)
	e := ev(t, se.LastSeq+1, 0, event.KindPlanResolved, event.PlanResolved{RequestID: "q2",
		Decision: event.PlanDecisionApproved, Mode: event.PermissionModePlan})
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{e}}, se, map[string]bool{}, map[string]toolInfo{})
	r.svc.reviewing.Wait()
	if row(t, r, rev.ID).SpecApprovedAt == nil {
		t.Fatal("not approved")
	}
	if got := userMessages(t, r, build); len(got) != 1 {
		t.Fatalf("sent while the revision works: %+v", got)
	}
	if row(t, r, rev.ID).RevisionSentAt != nil {
		t.Fatal("stamped sent while the revision works")
	}
	if err := r.sb.api.StopSession(ctx, rev.ID, false); err != nil {
		t.Fatal(err)
	}
	done := r.svc.markSending(rev.ID)
	r.svc.deliverRevision(ctx, rev.ID)
	if row(t, r, rev.ID).RevisionSentAt != nil {
		t.Fatal("stamped sent while a message is on its way to the revision")
	}
	done()
	se = row(t, r, rev.ID)
	e = ev(t, se.LastSeq+1, 0, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
	r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{e}}, se, map[string]bool{}, map[string]toolInfo{})
	r.svc.reviewing.Wait()
	if got := userMessages(t, r, build); len(got) != 2 || got[1].Spec == nil || got[1].Spec.SessionID != rev.ID {
		t.Fatalf("build's messages after the turn's end %+v", got)
	}
}

// A revision sent goes to the Done shelf, marked seen. Sent at its turn's end, while the row still says working (the
// host logs its done status right after turn.ended), it goes at that status, once: brought back (Reopen), it stays.
// A pinned revision is sent and kept.
func TestRevision_setAside(t *testing.T) {
	t.Run("at the approval", func(t *testing.T) {
		r := newRig(t)
		spec, _ := builtSpec(t, r)
		rev := revision(t, r, spec, "v1")
		approve(t, r, rev.ID)
		if se := row(t, r, rev.ID); se.RevisionSentAt == nil || se.SettledAt == nil || se.Pinned || se.Unseen {
			t.Errorf("sent at the approval: sent at %v, settled at %v, pinned %v, unseen %v", se.RevisionSentAt,
				se.SettledAt, se.Pinned, se.Unseen)
		}
	})

	t.Run("at the status after its turn's end", func(t *testing.T) {
		ctx := t.Context()
		r := newRig(t)
		spec, _ := builtSpec(t, r)
		rev := revision(t, r, spec, "v1")
		mirrorOne := func(kind event.EventKind, payload any) Session {
			t.Helper()
			se := row(t, r, rev.ID)
			e := ev(t, se.LastSeq+1, 0, kind, payload)
			r.svc.mirror(ctx, scripted{API: r.sb.api, evs: []event.Event{e}}, se, map[string]bool{},
				map[string]toolInfo{})
			r.svc.reviewing.Wait()
			return row(t, r, rev.ID)
		}
		done := r.svc.markSending(rev.ID) // a message on its way: the approval's send waits for the turn's end
		approve(t, r, rev.ID)
		done()
		status := func(st event.SessionStatus) Session {
			return mirrorOne(event.KindSessionStatus, event.SessionStatusChanged{Status: st})
		}
		if se := status(event.SessionStatusWorking); se.RevisionSentAt != nil {
			t.Fatalf("sent while a message is on its way: sent at %v", se.RevisionSentAt)
		}
		se := mirrorOne(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted})
		if se.RevisionSentAt == nil || se.SettledAt != nil || se.Status != string(event.SessionStatusWorking) {
			t.Fatalf("at the turn's end: sent at %v, settled at %v, status %s", se.RevisionSentAt, se.SettledAt,
				se.Status)
		}
		se = status(event.SessionStatusDone)
		if se.SettledAt == nil || se.Unseen {
			t.Fatalf("at the done status: settled at %v, unseen %v", se.SettledAt, se.Unseen)
		}
		reopen := false
		if _, err := r.svc.Update(ctx, rev.ID, apitypes.SessionUpdate{}, Flags{Settled: &reopen}); err != nil {
			t.Fatal(err)
		}
		if se := status(event.SessionStatusIdle); se.SettledAt != nil {
			t.Errorf("set aside again after Reopen: settled at %v", se.SettledAt)
		}
	})

	t.Run("pinned", func(t *testing.T) {
		r := newRig(t)
		spec, build := builtSpec(t, r)
		rev := revision(t, r, spec, "v1")
		pinned := true
		if err := r.svc.Store.Update(t.Context(), rev.ID, Patch{Pinned: &pinned}); err != nil {
			t.Fatal(err)
		}
		approve(t, r, rev.ID)
		if se := row(t, r, rev.ID); se.RevisionSentAt == nil || !se.Pinned || se.SettledAt != nil {
			t.Errorf("pinned revision: sent at %v, pinned %v, settled at %v", se.RevisionSentAt, se.Pinned,
				se.SettledAt)
		}
		if got := userMessages(t, r, build); len(got) != 2 || got[1].Spec == nil || got[1].Spec.SessionID != rev.ID {
			t.Errorf("pinned revision's send %+v", got)
		}
	})
}

// A queued revision delivery is not the owner's to remove: it is stamped sent and would be lost. Another message's
// removal goes to the host.
func TestRevision_notRemoved(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	spec, build := builtSpec(t, r)
	rev := revision(t, r, spec, "v1")
	approve(t, r, rev.ID)
	msg := revisionMessageID(rev.ID, *row(t, r, rev.ID).SpecApprovedAt)
	if _, _, err := r.svc.CommandHeld(ctx, build, "remove-"+msg, event.CmdMessageRemove,
		event.MessageRemove{MessageID: msg}, false, true); !isConflict(err, "") {
		t.Errorf("removing the revision's delivery: %v", err)
	}
	for _, other := range []string{"m1", "revision-" + spec + "-1"} {
		if _, _, err := r.svc.CommandHeld(ctx, build, "remove-"+other, event.CmdMessageRemove,
			event.MessageRemove{MessageID: other}, false, true); isConflict(err, "") {
			t.Errorf("removing %s: %v", other, err)
		}
	}
}

// An approval the mirror's send missed goes out on the idle tick's look; an archived revision never.
func TestRevision_due(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	spec, build := builtSpec(t, r)
	rev := revision(t, r, spec, "v1")
	seedSpecLog(t, r, rev.ID)
	if err := r.svc.Store.ApplyMirror(ctx, rev.ID, Mirror{SpecApproved: &noteNow}); err != nil {
		t.Fatal(err)
	}
	r.svc.deliverRevisions(ctx)
	if got := userMessages(t, r, build); len(got) != 2 || got[1].Spec == nil || got[1].Spec.SessionID != rev.ID {
		t.Fatalf("build's messages %+v", got)
	}

	gone := revision(t, r, spec, "v2")
	if err := r.svc.Archive(ctx, gone.ID); err != nil {
		t.Fatal(err)
	}
	seedSpecLog(t, r, gone.ID)
	if err := r.svc.Store.ApplyMirror(ctx, gone.ID, Mirror{SpecApproved: &noteNow}); err != nil {
		t.Fatal(err)
	}
	r.svc.deliverRevisions(ctx)
	r.svc.deliverRevision(ctx, gone.ID)
	if got := userMessages(t, r, build); len(got) != 2 {
		t.Errorf("an archived revision was sent: %d messages", len(got))
	}
}

// An approved revision that cannot be sent (a message left queued in its log) is backed off on the idle look: not
// tried again before its back-off ends, the back-off doubling per failed try; sent, it is forgotten.
func TestRevision_dueBackoff(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	r.svc.Now = func() time.Time { return now }
	spec, build := builtSpec(t, r)
	rev := revision(t, r, spec, "v1")
	l := &specLog{t: t, id: rev.ID}
	l.add(event.KindPlanProposed, event.PlanProposed{RequestID: "q1", Plan: "Plan"})
	l.add(event.KindPlanResolved, event.PlanResolved{RequestID: "q1", Decision: event.PlanDecisionApproved})
	l.add(event.KindMessageQueued, event.MessageQueued{MessageID: "m9", Text: "more", Origin: event.MessageOriginUser})
	r.sb.api.Seed(rev.ID, l.log, int64(len(l.log)))
	if err := r.svc.Store.ApplyMirror(ctx, rev.ID, Mirror{SpecApproved: &noteNow}); err != nil {
		t.Fatal(err)
	}
	r.svc.deliverRevisions(ctx)
	if b := r.svc.revisionBackoff[rev.ID]; b.delay != reportBackoffMin || !b.until.Equal(now.Add(reportBackoffMin)) {
		t.Fatalf("back-off after the first try %+v", b)
	}
	r.svc.deliverRevisions(ctx) // within the back-off: not tried, so not doubled
	if b := r.svc.revisionBackoff[rev.ID]; b.delay != reportBackoffMin {
		t.Fatalf("tried within the back-off: %+v", b)
	}
	now = now.Add(reportBackoffMin)
	r.svc.deliverRevisions(ctx)
	if b := r.svc.revisionBackoff[rev.ID]; b.delay != 2*reportBackoffMin {
		t.Fatalf("back-off after the second try %+v", b)
	}
	l.add(event.KindMessageDequeued, event.MessageDequeued{MessageID: "m9", Reason: event.DequeueReasonRemoved})
	r.sb.api.Seed(rev.ID, l.log, int64(len(l.log)))
	now = now.Add(2 * reportBackoffMin)
	r.svc.deliverRevisions(ctx)
	if got := userMessages(t, r, build); len(got) != 2 || got[1].Spec == nil || got[1].Spec.SessionID != rev.ID {
		t.Fatalf("build's messages %+v", got)
	}
	if _, ok := r.svc.revisionBackoff[rev.ID]; ok {
		t.Error("back-off kept after the send")
	}
}

// An open revision is archived alone; the build's archive takes the spec and every revision along, open or sent.
func TestRevision_archiveGroup(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	spec, build := builtSpec(t, r)
	alone := revision(t, r, spec, "v1")
	if err := r.svc.Archive(ctx, alone.ID); err != nil {
		t.Fatal(err)
	}
	if got := archived(t, r, alone.ID, spec, build); !slices.Equal(got, []bool{true, false, false}) {
		t.Errorf("open revision's archive: %v", got)
	}
	sent := revision(t, r, spec, "v2")
	approve(t, r, sent.ID)
	open := revision(t, r, sent.ID, "v3")
	if err := r.svc.Archive(ctx, build); err != nil {
		t.Fatal(err)
	}
	if got := archived(t, r, build, spec, sent.ID, open.ID); slices.Contains(got, false) {
		t.Errorf("build's archive: %v", got)
	}
	if w := create(t, r, revisionBody(spec, "v4")); w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), "archived") {
		t.Errorf("revision of an archived build: %d %s", w.Code, w.Body)
	}
}
