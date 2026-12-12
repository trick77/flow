package sessions

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/sandboxes"
)

func scheduleStart(target string) ScheduleStart {
	return ScheduleStart{TargetID: target, ProjectID: "p1", Title: "Nightly deps", Prompt: "Check the deps",
		Provider: "claude", Model: "m", Mode: "auto"}
}

// A schedule's session is the owner's create with every repository of the project, the schedule's name as its title
// and the target on its row; a second call for the target answers the same session and runs the prompt once. The
// sandbox is brought up for it (Ensure), as for any create.
func TestCreateForSchedule(t *testing.T) {
	r := newRig(t)
	// Nobody is there to start a stopped sandbox: the create must not go by the no-start path.
	r.sb.warmErr = sandboxes.ErrNotWarm
	// The title is the schedule's: the helper model is not asked for another.
	titles := &fakeTitler{title: "Helper title", ok: true}
	r.svc.Titles = titles
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	r.svc.titling.Wait()
	if n := titles.count(); n != 0 {
		t.Errorf("the helper model was asked for a title %d times", n)
	}
	if n := r.sb.ensures.Load(); n < 1 {
		t.Errorf("sandbox ensured %d times, want at least once", n)
	}
	se, err := r.svc.Store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	wts, _ := r.svc.Store.Worktrees(t.Context(), id)
	if se.Title != "Nightly deps" || se.TitleSource != "parent" || se.TitlePending || se.ScheduleTargetID == nil ||
		*se.ScheduleTargetID != "t1" || se.ClientID != "sched-t1" || se.Mode != "auto" || se.ParentID != nil ||
		len(wts) != 2 {
		t.Errorf("session %+v, %d worktrees", se, len(wts))
	}
	again, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil || again != id {
		t.Errorf("second create for the target = %q, %v; want %q", again, err, id)
	}
	n := 0
	for _, e := range logOf(t, r, id) {
		if e.Kind == event.KindMessageUser {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the prompt ran %d times", n)
	}
}

// A run.report of a session a schedule started reaches ReportRun with the outcome and the sentence. Any other
// session's is refused without asking.
func TestControl_runReport(t *testing.T) {
	type report struct{ session, outcome, summary string }
	var mu sync.Mutex
	var got []report
	r, par := childRig(t, parentAuto, func(s *Service) {
		s.ReportRun = func(_ context.Context, sessionID, outcome, summary string) error {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, report{sessionID, outcome, summary})
			return nil
		}
	})
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	if sp, err := r.svc.Spec(t.Context(), row(t, r, id)); err != nil || !sp.ScheduleRun {
		t.Errorf("spec of a schedule's session: ScheduleRun %v, %v", sp.ScheduleRun, err)
	}

	rep := ask(t, r, "r1", id, flowdproto.ControlRunReport,
		flowdproto.RunReport{Outcome: flowdproto.RunOutcomeChanged, Summary: "Bumped two deps."})
	if rep.Error != "" || string(rep.Data) != "{}" {
		t.Errorf("reply %+v %s", rep, rep.Data)
	}
	refused(t, ask(t, r, "r5", par, flowdproto.ControlRunReport,
		flowdproto.RunReport{Outcome: flowdproto.RunOutcomeChanged, Summary: "x"}), apitypes.ErrorCodeForbidden)
	mu.Lock()
	defer mu.Unlock()
	if want := []report{{id, "changed", "Bumped two deps."}}; !slices.Equal(got, want) {
		t.Errorf("reported %+v, want %+v", got, want)
	}
}

// RunState tells of the sessions a session started what will start another turn of it: the ones not finished, and
// the finished ones whose report it has not had a turn for, sent or not.
func TestRunState_startedSessions(t *testing.T) {
	r, par := reportRows(t, "c1", "cut")
	st := r.svc.Store
	at := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	mirror := func(id string, m Mirror) {
		t.Helper()
		if err := st.ApplyMirror(t.Context(), id, m); err != nil {
			t.Fatal(err)
		}
	}
	want := func(when string, children, reports int) {
		t.Helper()
		got, err := r.svc.RunState(t.Context(), par)
		if err != nil || got.Children != children || got.Reports != reports {
			t.Fatalf("%s: %d children, %d reports, %v; want %d and %d", when, got.Children, got.Reports, err, children, reports)
		}
	}
	// A turn cut off by a sandbox stop is not reported by itself.
	mirror("cut", Mirror{At: at.Add(time.Minute), Status: "failed"})
	// The parent ends its turn to wait for c1.
	mirror(par, Mirror{LastSeq: 5, At: at, Status: "done"})
	want("c1 works", 1, 0)
	mirror("c1", Mirror{LastSeq: 9, At: at.Add(time.Minute), Status: "done"})
	want("c1 done, not reported", 0, 1)
	if err := st.MarkReported(t.Context(), "c1", 9); err != nil {
		t.Fatal(err)
	}
	want("reported, the report's turn not mirrored yet", 0, 1)
	mirror(par, Mirror{LastSeq: 6, At: at.Add(2 * time.Minute), Status: "working"})
	mirror(par, Mirror{LastSeq: 8, At: at.Add(3 * time.Minute), Status: "done"})
	want("after the report's turn", 0, 0)
}

// A schedule's worker reads whether the session is the owner's by now: a message the owner sent after the schedule's
// prompt, steered or not, or a pin. The prompt itself and another session's message are no writing of the owner's.
func TestRunState_ownerWroteAndPinned(t *testing.T) {
	r := newRig(t)
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	turnEnded := func(after int64) Session {
		t.Helper()
		waitRow(t, r, id, func(se Session) bool {
			return se.TurnEndSeq > after && se.TurnStartedAt == nil && se.Status == string(event.SessionStatusDone)
		})
		se, err := r.svc.Store.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return se
	}
	send := func(cmd string, origin event.MessageOrigin, from string) {
		t.Helper()
		if _, err := r.svc.Command(t.Context(), id, cmd, event.CmdMessageSend, event.MessageSend{MessageID: cmd,
			Text: "go on", Origin: origin, FromSession: from}); err != nil {
			t.Fatal(err)
		}
	}
	se := turnEnded(0)
	if st, _ := r.svc.RunState(t.Context(), id); st.OwnerWrote || st.Pinned {
		t.Fatalf("after the schedule's prompt alone: %+v", st)
	}
	send("peer-1", event.MessageOriginPeerSession, "other")
	se = turnEnded(se.TurnEndSeq)
	if st, _ := r.svc.RunState(t.Context(), id); st.OwnerWrote {
		t.Fatal("another session's message counts as the owner's")
	}
	send("m2", event.MessageOriginUser, "")
	turnEnded(se.TurnEndSeq)
	if st, _ := r.svc.RunState(t.Context(), id); !st.OwnerWrote || st.Pinned {
		t.Errorf("after the owner's message: %+v", st)
	}
	pinned := true
	if _, err := r.svc.Update(t.Context(), id, apitypes.SessionUpdate{}, Flags{Pinned: &pinned}); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.svc.RunState(t.Context(), id); !st.Pinned {
		t.Error("a pinned session reads as not pinned")
	}
}

// doneScheduleSession is a schedule's session whose first turn ended.
func doneScheduleSession(t *testing.T, r *rig) string {
	t.Helper()
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	waitRow(t, r, id, func(se Session) bool {
		return se.TurnStartedAt == nil && se.Status == string(event.SessionStatusDone)
	})
	return id
}

// ArchiveUnlessLossIf asks its caller with the session's lock held, of the session as it is then: what happened
// while the archive waited for the lock (a host start for the owner's message holds it) decides. A no leaves the
// session as it is, its host running; a yes archives it.
func TestArchiveUnlessLossIf_asksUnderTheLock(t *testing.T) {
	r := newRig(t)
	id := doneScheduleSession(t, r)
	unpinned := func(st RunState) bool { return !st.Pinned && !st.OwnerWrote }
	unlock := r.svc.Lock(id)
	done := make(chan error, 1)
	go func() { done <- r.svc.ArchiveUnlessLossIf(t.Context(), id, unpinned) }()
	waittest.For(t, "the session's lock is waited for", func() bool {
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		return r.svc.locks[id].users == 2
	})
	pinned := true
	if err := r.svc.Store.Update(t.Context(), id, Patch{Pinned: &pinned}); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err := waittest.Recv(t, "the archive's answer", done); !errors.Is(err, ErrKept) {
		t.Fatalf("archive of a session pinned while it waited: %v, want ErrKept", err)
	}
	if row(t, r, id).ArchivedAt != nil || hostUnit(t, r, id) != flowdproto.UnitActive {
		t.Errorf("a kept session: archived %v, host %s", row(t, r, id).ArchivedAt, hostUnit(t, r, id))
	}
	pinned = false
	if err := r.svc.Store.Update(t.Context(), id, Patch{Pinned: &pinned}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.ArchiveUnlessLossIf(t.Context(), id, unpinned); err != nil || row(t, r, id).ArchivedAt == nil {
		t.Errorf("archive of a session nothing keeps: %v, archived %v", err, row(t, r, id).ArchivedAt)
	}
}

// SettleIf asks may with the session's lock held: a yes sets it aside and announces it, a no keeps it as it is. A
// busy session is refused as Update refuses it, whatever may says.
func TestSettleIf(t *testing.T) {
	r := newRig(t)
	t.Run("yes", func(t *testing.T) {
		id := newSession(t, r)
		updates, unsub, _ := r.hub.Subscribe("")
		defer unsub()
		asked := false
		if err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { asked = true; return true }); err != nil {
			t.Fatal(err)
		}
		if !asked || !settledRow(t, r, id) {
			t.Errorf("may asked %v, settled %v", asked, settledRow(t, r, id))
		}
		if got := updatesOf(updates, id); len(got) != 1 || !got[0].Settled {
			t.Errorf("session.updated %+v", got)
		}
	})
	t.Run("no", func(t *testing.T) {
		id := newSession(t, r)
		updates, unsub, _ := r.hub.Subscribe("")
		defer unsub()
		asked := false
		err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { asked = true; return false })
		if !errors.Is(err, ErrKept) || !asked || settledRow(t, r, id) {
			t.Errorf("may asked %v, settled %v, err %v; want ErrKept and the row untouched", asked,
				settledRow(t, r, id), err)
		}
		if got := updatesOf(updates, id); len(got) != 0 {
			t.Errorf("a kept session was announced: %+v", got)
		}
	})
	t.Run("busy", func(t *testing.T) {
		id := newSession(t, r)
		if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{Status: "working"}); err != nil {
			t.Fatal(err)
		}
		err := r.svc.SettleIf(t.Context(), id, func(RunState) bool { return true })
		var ae *apitypes.Error
		if !errors.As(err, &ae) || ae.Code != apitypes.ErrorCodeConflict || ae.Field != "settled" {
			t.Errorf("busy session: %v, want conflict (field settled)", err)
		}
		if settledRow(t, r, id) {
			t.Error("a busy session was set aside")
		}
	})
}

// CheckSettings answers the effort a schedule's settings run with, or the field it refuses.
func TestCheckSettings(t *testing.T) {
	r := newRig(t)
	for _, tc := range []struct{ provider, auth, model, effort, mode, field, want string }{
		{"claude", "", "opus", "", "auto", "", "default"},
		{"claude", "subscription_token", "opus", "high", "auto", "", "high"},
		{"opencode", "", "deepseek/deepseek-flash", "xhigh", "auto", "", "default"},
		{"nope", "", "opus", "", "auto", "provider", ""},
		{"claude", "nope", "opus", "", "auto", "claudeAuth", ""},
		{"claude", "", "", "", "auto", "model", ""},
		{"claude", "", apitypes.Orchestrated, "", "auto", "model", ""},
		{"claude", "", "opus", "nope", "auto", "effort", ""},
		{"claude", "", "opus", "", "nope", "mode", ""},
	} {
		effort, err := r.svc.CheckSettings(tc.provider, tc.auth, tc.model, tc.effort, tc.mode)
		var ae *apitypes.Error
		switch {
		case tc.field == "" && (err != nil || effort != tc.want):
			t.Errorf("%+v: %q, %v", tc, effort, err)
		case tc.field != "" && (!errors.As(err, &ae) || ae.Field != tc.field):
			t.Errorf("%+v: %v, want invalid %s", tc, err, tc.field)
		}
	}
}

// wroteAtCommand is a flowd that notes, for every command it is sent, whether the session's row says by then that
// the owner wrote.
type wroteAtCommand struct {
	*flowdfake.Fake
	store Store

	mu    sync.Mutex
	wrote map[string]bool
}

func (f *wroteAtCommand) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	se, err := f.store.Get(ctx, c.Session)
	if err != nil {
		return flowdproto.CommandResult{}, err
	}
	f.mu.Lock()
	f.wrote[c.ID] = se.OwnerWrote
	f.mu.Unlock()
	return f.Fake.Command(ctx, c)
}

func (f *wroteAtCommand) at(cmd string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wrote[cmd]
}

// The owner's message is on the row before the host has it, not only once the follower mirrored it: an archive that
// takes the session's lock after the send sees it (ArchiveUnlessLossIf). The message the session was created with
// and another session's are none.
func TestCommand_ownerWroteBeforeTheHostHasTheMessage(t *testing.T) {
	r := newRig(t)
	api := &wroteAtCommand{Fake: r.sb.api, store: r.svc.Store, wrote: map[string]bool{}}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: api}
	id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	send := func(cmd string, origin event.MessageOrigin, from string) {
		t.Helper()
		if _, err := r.svc.Command(t.Context(), id, cmd, event.CmdMessageSend, event.MessageSend{MessageID: cmd,
			Text: "go on", Origin: origin, FromSession: from}); err != nil {
			t.Fatal(err)
		}
	}
	send("peer-1", event.MessageOriginPeerSession, "other")
	if api.at(ScheduleClientID("t1")) || api.at("peer-1") || row(t, r, id).OwnerWrote {
		t.Fatalf("the schedule's prompt or another session's message counts as the owner's: %+v", api.wrote)
	}
	send("m2", event.MessageOriginUser, "")
	if !api.at("m2") {
		t.Error("the host had the owner's message before the row said that the owner wrote")
	}
}
