package sessions

import (
	"context"
	"errors"
	"iter"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/deploy"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/logtest"
	"github.com/trick77/flow/internal/metering"
)

// logTo has another rig log where r does.
func logTo(r, other *rig) *rig {
	other.svc.Log = r.svc.Log
	return other
}

// untilLogged runs loop, one of the service's, until its log holds the line, then ends it.
func untilLogged(t *testing.T, r *rig, level slog.Level, msg string, loop func(context.Context)) {
	t.Helper()
	log, lines := logtest.New()
	both := r.svc.Log
	r.svc.Log = slog.New(slog.NewMultiHandler(both.Handler(), log.Handler()))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		loop(ctx)
	}()
	waittest.For(t, msg, func() bool { return lines.Count(level, msg) > 0 })
	cancel()
	waittest.Done(t, "the loop ended", done)
}

// What a session's log should tell of another, and what is recorded beside it, never fails the call itself.
func TestFailures_startedSessions(t *testing.T) {
	testFailures(t, []failure{
		{"parent not told of its child", slog.LevelWarn, "telling the parent of its started session",
			func(t *testing.T, r *rig) []string {
				r2, lead := leadRig(t, "m")
				logTo(r, r2)
				breakAPI(r2, nil, "Command").refuse = event.CmdChildStart
				kid := worker(t, r2, "a", lead)
				if kid.ParentID == nil || *kid.ParentID != lead.ID {
					t.Errorf("child %+v", kid)
				}
				return []string{"part", "control", "session", lead.ID, "child", kid.ID}
			}},
		{"review session of a failed round", slog.LevelWarn, "ending a review session of a failed round",
			func(t *testing.T, r *rig) []string {
				r2, par := reportRows(t, "kid")
				breakStore(logTo(r, r2), "End")
				r2.svc.endRound(t.Context(), par, []string{"kid"})
				if over(row(t, r2, "kid")) {
					t.Error("ended")
				}
				return []string{"session", par, "review", "kid"}
			}},
		{"spec's review session unreadable", slog.LevelWarn, "reading a spec session's review session to end",
			func(t *testing.T, r *rig) []string {
				spec := approvedSpec(t, r, "p1")
				breakStore(r, "Get")
				if r.svc.endSpecReview(t.Context(), spec) {
					t.Error("told as done, it would not be tried again")
				}
				return []string{"session", spec}
			}},
		{"implementers unreadable", slog.LevelWarn, "stopping an orchestrator's implementers for plan",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				breakStore(r, "Get")
				if r.svc.stopWorkers(t.Context(), id) {
					t.Error("told as done, it would not be tried again")
				}
				return []string{"session", id}
			}},
		{"implementer not stopped", slog.LevelWarn, "stopping an implementer for plan",
			func(t *testing.T, r *rig) []string {
				r2, lead := leadRig(t, apitypes.OrchestratedOpencode)
				logTo(r, r2)
				kid := worker(t, r2, "a", lead)
				setMirror(t, r2, lead.ID, Mirror{Mode: "plan"})
				breakAPI(r2, nil, "StopSession")
				if r2.svc.stopWorkers(t.Context(), lead.ID) {
					t.Error("told as done, it would not be tried again")
				}
				if hostUnit(t, r2, kid.ID) != flowdproto.UnitActive {
					t.Error("the implementer's host is down")
				}
				return []string{"session", kid.ID}
			}},
		{"refused request not dropped", slog.LevelWarn, "dropping a request", func(t *testing.T, r *rig) []string {
			r2 := logTo(r, peerRows(t))
			breakStore(r2, "RequestsSince", "DropRequest")
			err := r2.svc.addRequest(t.Context(), "q1", Session{ID: "par"}, Session{ID: "target"}, time.Time{})
			if !errors.Is(err, errDown) {
				t.Errorf("addRequest: %v, want the count's error", err)
			}
			return []string{"part", "control", "request", "q1"}
		}},
		{"end fails inside", slog.LevelError, "ending a started session", func(t *testing.T, r *rig) []string {
			id := newSession(t, r)
			breakStore(r, "End")
			stopped, err := r.svc.endUnlessLoss(t.Context(), id)
			failsWith(t, "end", err, apitypes.ErrorCodeInternal)
			if !stopped || strings.Contains(err.Error(), errDown.Error()) {
				t.Errorf("stopped %v, %v: the agent is to learn it was stopped, not the store's error", stopped, err)
			}
			return []string{"part", "control", "session", id}
		}},
		{"queued reports not withdrawn", slog.LevelWarn, "withdrawing queued reports",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				breakAPI(r, nil, "Command")
				r.svc.withdrawReports(t.Context(), "q1", id, []string{"kid"})
				defer r.svc.Lock("report-kid")() // released, or this hangs
				return []string{"parent", id, "sessions", "[kid]"}
			}},
		{"told state not recorded", slog.LevelWarn, "marking a session told", func(t *testing.T, r *rig) []string {
			r2, _ := reportRows(t, "kid")
			breakStore(logTo(r, r2), "MarkReported")
			r2.svc.holdReports([]string{"kid"})
			r2.svc.releaseReports(t.Context(), []string{"kid"}, map[string]int64{"kid": 3})
			if r2.svc.reportHeld("kid") {
				t.Error("its report is still held")
			}
			if _, reported := seqs(t, r2, "kid"); reported != 0 {
				t.Errorf("reported up to %d", reported)
			}
			return []string{"session", "kid"}
		}},
		{"wait not recorded", slog.LevelWarn, "recording a wait", func(t *testing.T, r *rig) []string {
			var got metering.Wait
			r.svc.RecordWait = func(_ context.Context, w metering.Wait) error {
				got = w
				return errDown
			}
			r.svc.recordChildWait(t.Context(), Session{ID: "par", ProjectID: "p1"}, time.Now())
			if got.SessionID == nil || *got.SessionID != "par" || got.Reason != metering.WaitStartedSessions {
				t.Errorf("wait %+v", got)
			}
			return []string{"part", "control", "session", "par"}
		}},
	})
}

// A message goes to the host as it is when nobody can say whether the host runs on an old credential.
func TestFailures_credential(t *testing.T) {
	const asking = "asking for a session host's credential"
	testFailures(t, []failure{
		{"sandbox away", slog.LevelWarn, asking, func(t *testing.T, r *rig) []string {
			id := newSession(t, r)
			r.sb.warmErr = errDown
			r.svc.refreshCredential(t.Context(), id)(nil)
			if !running(t, r, id) {
				t.Error("the host was stopped")
			}
			return []string{"session", id}
		}},
		{"host's state unreadable", slog.LevelWarn, asking, func(t *testing.T, r *rig) []string {
			id := newSession(t, r)
			breakAPI(r, nil, "Session")
			r.svc.refreshCredential(t.Context(), id)(nil)
			if !running(t, r, id) {
				t.Error("the host was stopped")
			}
			return []string{"session", id}
		}},
		{"secrets of a failed restart", slog.LevelWarn, "removing the secrets of a session whose restart failed",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				r.sb.api.SetCredentialStale(id)
				api := breakAPI(r, nil, "StopSession")
				api.state = func(st *flowdproto.SessionState) { st.CredentialFailed = true }
				undo := r.svc.refreshCredential(t.Context(), id)
				if running(t, r, id) {
					t.Error("the host still runs on the old credential")
				}
				undo(errors.New("no host came up"))
				return []string{"session", id}
			}},
		{"dead background tasks stay on the row", slog.LevelWarn, "clearing the background tasks of a stopped host",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				two := 2
				setMirror(t, r, id, Mirror{Background: &two})
				r.sb.api.SetCredentialStale(id)
				breakAPI(r, nil).state = func(st *flowdproto.SessionState) { st.CredentialFailed = true }
				breakStore(r, "ApplyMirror")
				r.svc.refreshCredential(t.Context(), id)(nil)
				if se := row(t, r, id); running(t, r, id) || se.BackgroundTasks != 2 {
					t.Errorf("running %v, %d tasks", running(t, r, id), se.BackgroundTasks)
				}
				return []string{"session", id}
			}},
	})
}

// A deploy run that cannot be read or recorded marks no signal deployed.
func TestFailures_ownDeploys(t *testing.T) {
	testFailures(t, []failure{
		{"run unreadable", slog.LevelWarn, "reading a run", func(t *testing.T, r *rig) []string {
			r.svc.Deploy = &fakeDeployer{statusErr: errDown, statusErrAfter: 1}
			target := deploy.Target{Deployable: true, State: "running", Health: "healthy", Version: "1.2.0"}
			if r.svc.healthyAnyway(t.Context(), deploy.ProjectTarget{Server: edge, Target: target},
				OwnDeploy{RunID: "run1", Version: "1.2.0"}) {
				t.Error("an unread run proves the target healthy")
			}
			return []string{"part", "deploy", "server", "edge", "run_id", "run1"}
		}},
		{"runs unreadable", slog.LevelError, "reading a session's own runs", func(t *testing.T, r *rig) []string {
			breakStore(r, "Deploys")
			if own := r.svc.ownDeploys(t.Context(), "sig"); len(own) != 0 {
				t.Errorf("runs %v", own)
			}
			return []string{"part", "deploy", "session", "sig"}
		}},
		{"run not recorded", slog.LevelError, "recording a session's own run", func(t *testing.T, r *rig) []string {
			r2 := logTo(r, signalRows(t, "sig"))
			breakStore(r2, "AddDeploy")
			r2.svc.startedDeploy(t.Context(), row(t, r2, "sig"), OwnDeploy{RunID: "run1"})
			if own := r2.svc.ownDeploys(t.Context(), "sig"); len(own) != 0 {
				t.Errorf("runs %v", own)
			}
			return []string{"part", "deploy", "session", "sig", "run_id", "run1"}
		}},
	})
}

// A mirror pass that cannot write stops at the event, which the next pass takes again; what only the log lacks never
// holds it up.
func TestFailures_follow(t *testing.T) {
	testFailures(t, []failure{
		{"cut-off turn stays open", slog.LevelWarn, "ending the turn of a stopped sandbox",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				setMirror(t, r, id, Mirror{Status: "working", TurnStarted: true})
				breakStore(r, "ApplyMirror")
				r.svc.turnCutOff(t.Context(), row(t, r, id))
				if se := row(t, r, id); se.Status != "working" || se.TurnStartedAt == nil {
					t.Errorf("status %s, turn since %v", se.Status, se.TurnStartedAt)
				}
				return []string{"part", "follow", "session", id}
			}},
		{"request not moved", slog.LevelError, "storing the requests", func(t *testing.T, r *rig) []string {
			r2 := logTo(r, requestRig(t))
			breakStore(r2, "StartRequest")
			if se := followed(t, r2, userMessage(t, 1, "req-1", event.MessageOriginPeerSession)); se.LastSeq != 0 {
				t.Errorf("the row is past the event: %d", se.LastSeq)
			}
			return []string{"part", "mirror", "session", "s1", "seq", "1"}
		}},
		{"queue unreadable", slog.LevelDebug, "reading the queue from the log", func(t *testing.T, r *rig) []string {
			r2 := logTo(r, requestRig(t))
			// A row from before queued_ids: its queue is read from the log.
			if _, err := r2.svc.Store.(SQL).DB.ExecContext(t.Context(),
				`UPDATE sessions SET queued_ids = NULL, last_seq = 3 WHERE id = 's1'`); err != nil {
				t.Fatal(err)
			}
			r2.svc.mirror(t.Context(), &firstReadOnly{evs: queueLog(t)[3:4]}, row(t, r2, "s1"), map[string]bool{},
				map[string]toolInfo{})
			if se := row(t, r2, "s1"); se.LastSeq != 4 || queuedOf(t, r2, "s1") != 0 {
				t.Errorf("row at %d with %d queued, want 4 and 0", se.LastSeq, queuedOf(t, r2, "s1"))
			}
			return []string{"part", "follow", "session", "s1"}
		}},
		{"turn's text unreadable", slog.LevelDebug, "reading the open turn's text from the log",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				text, store := r.svc.turnText(t.Context(), breakAPI(r, nil, "Events"), id, &noteState{}, 9)
				if text != "" || store {
					t.Errorf("text %q, stored %v: the row's text would go", text, store)
				}
				return []string{"part", "follow", "session", id}
			}},
		{"held note given up", slog.LevelWarn, "a held note dropped, the session could not be read",
			func(t *testing.T, r *rig) []string {
				breakStore(r, "Get")
				ns := &noteState{held: "done", heldStatus: "done"}
				for i := range maxHeldFails {
					if ns.held == "" {
						t.Fatalf("dropped after %d reads", i)
					}
					if what, _ := r.svc.heldDueLocked(t.Context(), "s1", ns); what != "" {
						t.Errorf("told %q of an unread session", what)
					}
				}
				if ns.held != "" {
					t.Error("still held")
				}
				return []string{"part", "follow", "session", "s1", "note", "done"}
			}},
	})
}

// firstReadOnly streams its events to the first read, the follower's, and fails every read after it.
type firstReadOnly struct {
	flowdproto.API
	evs   []event.Event
	reads int
}

func (l *firstReadOnly) Events(context.Context, string, int64) iter.Seq2[event.Event, error] {
	return func(yield func(event.Event, error) bool) {
		if l.reads++; l.reads > 1 {
			yield(event.Event{}, errDown)
			return
		}
		for _, e := range l.evs {
			if !yield(e, nil) {
				return
			}
		}
	}
}

// The lines of a session's own events: a meter that works again, a turn's error, a command's exit code.
func TestLogEvent_failedTurnAndTool(t *testing.T) {
	log, lines := logtest.New()
	s := &Service{Log: log}
	se := Session{ID: "s1", ProjectID: "p1"}
	f := meterFails{seq: 4, gaveUp: event.KindTurnEnded}
	e := ev(t, 5, 0, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeError, ErrorCode: "rate_limit",
		DurationMs: 1500})
	if !s.metered("s1", e, "costs", &f, nil) || f != (meterFails{}) {
		t.Errorf("the meter is still given up on: %+v", f)
	}
	lines.Want(t, slog.LevelInfo, "the meter takes events again", "meter", "costs", "session", "s1", "seq", "5")
	tools := map[string]toolInfo{}
	s.logEvent(se, e, tools)
	lines.Want(t, slog.LevelInfo, "turn ended", "session", "s1", "project", "p1", "outcome", "error", "error_code",
		"rate_limit", "took", "1.5s")
	s.logEvent(se, ev(t, 6, 0, event.KindToolStarted, event.ToolStarted{ToolID: "a", Name: "Bash",
		Kind: event.ToolKindBash}), tools)
	s.logEvent(se, ev(t, 7, 0, event.KindToolFinished, event.ToolFinished{ToolID: "a", Status: event.ToolStatusError,
		DurationMs: 20, Result: &event.ToolResult{ExitCode: 3}}), tools)
	lines.Want(t, slog.LevelInfo, "tool finished", "tool", "Bash", "outcome", "error", "took", "20ms", "exit_code", "3")
}

// A spec whose plan cannot be had is answered with none, and one whose state cannot be written stays as it was.
func TestFailures_fromSpec(t *testing.T) {
	noPlan := func(t *testing.T, r *rig, id string) []string {
		t.Helper()
		got, err := r.svc.approvedSpec(t.Context(), r.sb.api, id)
		if !errors.Is(err, errNoSpec) || got.Plan != "" || got.SessionID != id {
			t.Errorf("spec %+v, %v", got, err)
		}
		return []string{"part", "from_spec", "spec", id}
	}
	// The three say what is missing, not an error.
	for _, tc := range []struct {
		name, msg string
		seed      func(t *testing.T, r *rig) string
	}{
		{"deleted", "the spec session is deleted, the first message goes without its plan",
			func(*testing.T, *rig) string { return "gone" }},
		{"never approved", "no approved plan in the spec session's log, the first message goes without it",
			func(t *testing.T, r *rig) string {
				id := approvedSpec(t, r, "p1")
				l := &specLog{t: t, id: id}
				l.add(event.KindPlanProposed, event.PlanProposed{RequestID: "q1", Plan: "Plan one"})
				r.sb.api.Seed(id, l.log, 1)
				return id
			}},
		{"too long", "the approved plan is too long to send along", func(t *testing.T, r *rig) string {
			id := approvedSpec(t, r, "p1")
			l := &specLog{t: t, id: id}
			l.add(event.KindPlanProposed, event.PlanProposed{RequestID: "q1", Plan: strings.Repeat("x", event.MaxText+1)})
			l.add(event.KindPlanResolved, event.PlanResolved{RequestID: "q1", Decision: event.PlanDecisionApproved})
			r.sb.api.Seed(id, l.log, 2)
			return id
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			log, lines := logtest.New()
			r.svc.Log = log
			lines.Want(t, slog.LevelWarn, tc.msg, noPlan(t, r, tc.seed(t, r))...)
		})
	}
	testFailures(t, []failure{
		{"queue unreadable counts as busy", slog.LevelWarn, "reading a spec session's queue",
			func(t *testing.T, r *rig) []string {
				spec := approvedSpec(t, r, "p1")
				breakAPI(r, nil, "Events")
				if !r.svc.specBusy(t.Context(), row(t, r, spec)) {
					t.Error("not busy: its build would freeze a queued message")
				}
				return []string{"session", spec}
			}},
		{"host not stopped", slog.LevelWarn, "stopping a built spec session's host",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				breakAPI(r, nil, "StopSession")
				r.svc.stopFrozen(t.Context(), id)
				if !running(t, r, id) {
					t.Error("the host is down")
				}
				return []string{"session", id}
			}},
		{"not brought back", slog.LevelWarn, "bringing back a spec whose build failed to start",
			func(t *testing.T, r *rig) []string {
				spec := approvedSpec(t, r, "p1")
				setMirror(t, r, spec, Mirror{Status: "done"})
				builtRow(t, r, spec)
				settled := true
				if err := r.svc.Store.Update(t.Context(), spec, Patch{Settled: &settled}); err != nil {
					t.Fatal(err)
				}
				// The build is gone again: its start failed.
				if _, err := r.svc.Store.(SQL).DB.ExecContext(t.Context(), `DELETE FROM sessions WHERE spec_id = ?`,
					spec); err != nil {
					t.Fatal(err)
				}
				breakStore(r, "Update")
				r.svc.unsettleUnbuilt(t.Context(), spec)
				if row(t, r, spec).SettledAt == nil {
					t.Error("brought back")
				}
				return []string{"session", spec}
			}},
		{"not set aside", slog.LevelWarn, "setting a built or sent spec session aside",
			func(t *testing.T, r *rig) []string {
				spec := approvedSpec(t, r, "p1")
				breakStore(r, "Update")
				if r.svc.setAside(t.Context(), spec) {
					t.Error("told as busy")
				}
				if row(t, r, spec).SettledAt != nil {
					t.Error("set aside")
				}
				return []string{"session", spec}
			}},
		{"set aside, not seen", slog.LevelWarn, "marking a spec session set aside seen",
			func(t *testing.T, r *rig) []string {
				spec := approvedSpec(t, r, "p1")
				builtRow(t, r, spec)
				setMirror(t, r, spec, Mirror{LastSeq: 4, Status: "done", Unseen: true, TurnEnded: true})
				breakStore(r, "MarkSeen")
				r.svc.setAside(t.Context(), spec)
				if se := row(t, r, spec); se.SettledAt == nil || !se.Unseen {
					t.Errorf("set aside %v, unseen %v", se.SettledAt, se.Unseen)
				}
				return []string{"session", spec}
			}},
	})
}

// A revision that cannot be sent or stamped stays due.
func TestFailures_revision(t *testing.T) {
	due := func(t *testing.T, r *rig) (rev, build string) {
		t.Helper()
		spec, build := builtSpec(t, r)
		rev = revision(t, r, spec, "c1").ID
		seedSpecLog(t, r, rev)
		at := time.Now().UTC()
		setMirror(t, r, rev, Mirror{SpecApproved: &at, Status: "done"})
		if err := r.sb.api.StopSession(t.Context(), rev, false); err != nil {
			t.Fatal(err)
		}
		return rev, build
	}
	testFailures(t, []failure{
		{"build does not take it", slog.LevelWarn, "sending the approved plan to the build session",
			func(t *testing.T, r *rig) []string {
				rev, build := due(t, r)
				breakAPI(r, nil, "Command")
				if r.svc.deliverRevision(t.Context(), rev) || row(t, r, rev).RevisionSentAt != nil {
					t.Error("told as sent")
				}
				return []string{"part", "revision", "session", rev, "build", build}
			}},
		{"not stamped", slog.LevelWarn, "stamping it sent", func(t *testing.T, r *rig) []string {
			rev, _ := due(t, r)
			breakStore(r, "RevisionSent")
			if r.svc.deliverRevision(t.Context(), rev) || row(t, r, rev).RevisionSentAt != nil {
				t.Error("told as sent")
			}
			return []string{"part", "revision", "session", rev}
		}},
		{"due ones unreadable", slog.LevelWarn, "revisions to send", func(t *testing.T, r *rig) []string {
			rev, build := due(t, r)
			before := len(userMessages(t, r, build))
			breakStore(r, "RevisionsDue")
			r.svc.deliverRevisions(t.Context())
			if len(userMessages(t, r, build)) != before || row(t, r, rev).RevisionSentAt != nil {
				t.Error("sent all the same")
			}
			return nil
		}},
	})
}

// The loops log a pass that failed and leave the hosts and rows as they are.
func TestFailures_idleLoops(t *testing.T) {
	sweepDue := func(r *rig) {
		now := time.Now()
		r.svc.Now = func() time.Time { return now }
		r.svc.sweptAt = now.Add(-SweepEvery)
	}
	testFailures(t, []failure{
		{"flowd's release unknown", slog.LevelWarn, "flowd's release for the upgrade stop",
			func(t *testing.T, r *rig) []string {
				r2, now, _, ids := upgradeRig(t, 1)
				logTo(r, r2)
				breakAPI(r2, nil, "Hello")
				*now = now.Add(upgradeStopAfter)
				if n := idlePass(t, r2); n != 0 || !running(t, r2, ids[0]) {
					t.Errorf("stopped %d", n)
				}
				return nil
			}},
		{"host's own work unreadable", slog.LevelWarn, "looking after a session host's own work",
			func(t *testing.T, r *rig) []string {
				r2, now := idleRig(t)
				logTo(r, r2)
				id := newSession(t, r2)
				one := 1
				setMirror(t, r2, id, Mirror{Background: &one})
				idlePass(t, r2) // first sight
				breakAPI(r2, nil, "Session")
				*now = now.Add(upgradeStopAfter)
				if n := idlePass(t, r2); n != 0 || row(t, r2, id).BackgroundTasks != 1 {
					t.Errorf("stopped %d, %d tasks", n, row(t, r2, id).BackgroundTasks)
				}
				return []string{"session", id}
			}},
		{"idle host not stopped", slog.LevelWarn, "stopping an idle session host",
			func(t *testing.T, r *rig) []string {
				r2, now := idleRig(t)
				logTo(r, r2)
				id := newSession(t, r2)
				idlePass(t, r2) // first sight
				breakAPI(r2, nil, "StopSession")
				*now = now.Add(2 * time.Hour)
				if n := idlePass(t, r2); n != 0 || !running(t, r2, id) {
					t.Errorf("stopped %d", n)
				}
				return []string{"session", id}
			}},
		{"cleanups unreadable", slog.LevelWarn, "archived sessions to clean up", func(t *testing.T, r *rig) []string {
			id := archivedRow(t, r)
			sweepDue(r)
			breakStore(r, "List")
			r.svc.sweepPending(t.Context())
			if row(t, r, id).LogDropped {
				t.Error("swept all the same")
			}
			return nil
		}},
		{"logs due unreadable", slog.LevelWarn, "archived sessions whose log is due",
			func(t *testing.T, r *rig) []string {
				id := archivedRow(t, r)
				sweepDue(r)
				breakStore(r, "LogsDue")
				r.svc.sweepPending(t.Context())
				if row(t, r, id).LogDropped {
					t.Error("swept all the same")
				}
				return nil
			}},
		{"sandbox away", slog.LevelWarn, "archived sessions to clean up", func(t *testing.T, r *rig) []string {
			id := archivedRow(t, r)
			sweepDue(r)
			r.sb.warmErr = errDown
			r.svc.sweepPending(t.Context())
			if row(t, r, id).LogDropped {
				t.Error("swept all the same")
			}
			return nil
		}},
		{"idle loop", slog.LevelWarn, "stop idle session hosts", func(t *testing.T, r *rig) []string {
			breakStore(r, "List")
			r.svc.IdleTick = time.Hour
			untilLogged(t, r, slog.LevelWarn, "stop idle session hosts", r.svc.RunIdle)
			return nil
		}},
		{"settle loop", slog.LevelError, "settle idle sessions", func(t *testing.T, r *rig) []string {
			breakStore(r, "SettleIdle")
			r.svc.SettleAfter, r.svc.SettleTick = time.Hour, time.Hour
			untilLogged(t, r, slog.LevelError, "settle idle sessions", r.svc.RunSettle)
			return nil
		}},
		{"pulls loop", slog.LevelWarn, "reading the open pull requests", func(t *testing.T, r *rig) []string {
			r2, f, _ := pullRig(t)
			breakStore(logTo(r, r2), "List")
			untilLogged(t, r2, slog.LevelWarn, "reading the open pull requests", r2.svc.RunPulls)
			if n := len(f.calls()); n != 0 {
				t.Errorf("GitHub asked %d times about nothing", n)
			}
			return nil
		}},
		{"recap loop", slog.LevelWarn, "recap sessions", func(t *testing.T, r *rig) []string {
			r2, _, rc, _ := recapRig(t)
			breakStore(logTo(r, r2), "RecapDue")
			untilLogged(t, r2, slog.LevelWarn, "recap sessions", r2.svc.RunRecap)
			if n := len(rc.inputs()); n != 0 {
				t.Errorf("%d recaps asked for", n)
			}
			return nil
		}},
	})
}

// An archived session's final recap pass ends once its log cannot be had, and stays open while the end is not stored.
func TestFailures_finalRecap(t *testing.T) {
	archived := func(t *testing.T, r *rig) (*rig, *recapLog, *time.Time, string) {
		t.Helper()
		r2, now, _, lg := recapRig(t)
		logTo(r, r2)
		evs, ends := turns(t, 1, long(600))
		return r2, lg, now, archivedSession(t, r2, lg, evs, Mirror{LastSeq: ends[0], TurnEnded: true, Status: "done"})
	}
	testFailures(t, []failure{
		{"log gone", slog.LevelWarn, "log not found, final pass closed", func(t *testing.T, r *rig) []string {
			r2, lg, _, id := archived(t, r)
			lg.err = flowdproto.ErrNotFound
			recapPass(t, r2)
			if !row(t, r2, id).RecapClosed {
				t.Error("the pass is still open")
			}
			return []string{"part", "recap", "session", id, "err", flowdproto.ErrNotFound.Error()}
		}},
		{"log unreadable for good", slog.LevelWarn, "log unreadable through every pause, final pass closed",
			func(t *testing.T, r *rig) []string {
				r2, lg, now, id := archived(t, r)
				lg.err = errDown
				for i := range recapCloseAfterReads {
					if row(t, r2, id).RecapClosed {
						t.Fatalf("closed after %d reads", i)
					}
					recapPass(t, r2)
					*now = now.Add(24 * time.Hour)
				}
				if !row(t, r2, id).RecapClosed {
					t.Error("the pass is still open")
				}
				return []string{"part", "recap", "session", id}
			}},
		{"end not stored", slog.LevelWarn, "storing a session recap", func(t *testing.T, r *rig) []string {
			r2, lg, _, id := archived(t, r)
			lg.err = flowdproto.ErrNotFound
			breakStore(r2, "CloseRecap")
			recapPass(t, r2)
			if row(t, r2, id).RecapClosed {
				t.Error("the pass is closed")
			}
			return []string{"session", id}
		}},
	})
}

// A reply or report that cannot be read, sent or recorded stays due.
func TestFailures_reportsAndReplies(t *testing.T) {
	stale := func(t *testing.T, r *rig) *rig {
		t.Helper()
		r2 := logTo(r, requestRig(t))
		later := time.Now().Add(48 * time.Hour) // the request's row holds the database's time
		r2.svc.Now = func() time.Time { return later }
		return r2
	}
	open := func(t *testing.T, r *rig) {
		t.Helper()
		if s := requestState(t, &rig{svc: &Service{Store: r.svc.Store.(*brokenStore).Store}}, "req-1"); s != "sent" {
			t.Errorf("request %s", s)
		}
	}
	// child is c1 of par in passRig, failed at seq 3 and not reported yet.
	child := func(t *testing.T, r *rig) (*rig, *parentReports, Session) {
		t.Helper()
		r2, api, _ := passRig(t)
		logTo(r, r2)
		move(t, r2, "c1", "failed", 3, "x")
		return r2, api, row(t, r2, "c1")
	}
	unreported := func(t *testing.T, r *rig) {
		t.Helper()
		if se := row(t, r, "c1"); se.ReportedSeq >= se.StatusSeq {
			t.Errorf("reported up to %d", se.ReportedSeq)
		}
	}
	testFailures(t, []failure{
		{"stale requests unreadable", slog.LevelWarn, "reading the stale requests",
			func(t *testing.T, r *rig) []string {
				r2 := stale(t, r)
				breakStore(r2, "StaleRequests")
				r2.svc.sweepRequests(t.Context())
				open(t, r2)
				return []string{"part", "replies"}
			}},
		{"stale request's session unreadable", slog.LevelWarn, "settling stale requests",
			func(t *testing.T, r *rig) []string {
				r2 := stale(t, r)
				breakStore(r2, "Get")
				r2.svc.sweepRequests(t.Context())
				open(t, r2)
				return []string{"part", "replies", "session", "s1"}
			}},
		{"replies due unreadable", slog.LevelWarn, "reading the requests due", func(t *testing.T, r *rig) []string {
			breakStore(r, "RequestsDue")
			r.svc.sendReplies(t.Context())
			return []string{"part", "replies"}
		}},
		{"replies' sandbox away", slog.LevelDebug, "reaching the sandbox", func(t *testing.T, r *rig) []string {
			r2 := logTo(r, requestRig(t))
			if n, err := r2.svc.Store.AnswerRequest(t.Context(), "req-1", "done", "yes"); n != 1 || err != nil {
				t.Fatal(n, err)
			}
			r2.sb.warmErr = errDown
			r2.svc.sendReplies(t.Context())
			if s := requestState(t, r2, "req-1"); s != "answered" {
				t.Errorf("request %s", s)
			}
			return []string{"part", "replies"}
		}},
		{"reports' sandbox away", slog.LevelDebug, "reaching the sandbox", func(t *testing.T, r *rig) []string {
			r2, _, _ := child(t, r)
			r2.svc.Sandboxes = r2.sb
			r2.sb.warmErr = errDown
			r2.svc.reportPass(t.Context(), backoffs{})
			unreported(t, r2)
			return []string{"part", "reports"}
		}},
		{"reports due unreadable", slog.LevelWarn, "reading the sessions due", func(t *testing.T, r *rig) []string {
			r2, api, _ := child(t, r)
			breakStore(r2, "Unreported")
			r2.svc.reportPass(t.Context(), backoffs{})
			if got := api.sentTo("par"); len(got) != 0 {
				t.Errorf("sent %v", got)
			}
			return []string{"part", "reports"}
		}},
		{"parent unreadable", slog.LevelWarn, "reading the parent", func(t *testing.T, r *rig) []string {
			r2, api, c := child(t, r)
			breakStore(r2, "Get").lostID = "par"
			if !r2.svc.report(t.Context(), api, c) {
				t.Error("an unread parent counts as a failed send")
			}
			unreported(t, r2)
			return []string{"part", "reports", "session", "c1", "parent", "par"}
		}},
		{"report not recorded", slog.LevelWarn, "marking a session reported", func(t *testing.T, r *rig) []string {
			r2, api, c := child(t, r)
			breakStore(r2, "MarkReported")
			r2.svc.report(t.Context(), api, c)
			unreported(t, r2)
			if got := api.sentTo("par"); len(got) != 1 {
				t.Errorf("sent %v", got)
			}
			return []string{"part", "reports", "session", "c1"}
		}},
		{"plan unreadable", slog.LevelWarn, "reading the plan from the log", func(t *testing.T, r *rig) []string {
			sum := r.svc.reportSummary(t.Context(), breakAPI(r, nil, "Events"), Session{ID: "c1", Status: "plan",
				StatusSeq: 5})
			if sum != "Waits for the owner: plan approval." {
				t.Errorf("summary %q", sum)
			}
			return []string{"part", "reports", "session", "c1"}
		}},
		{"stuck reviews unreadable", slog.LevelWarn, "reading the review sessions waiting for the owner",
			func(t *testing.T, r *rig) []string {
				breakStore(r, "StuckReviews")
				b := backoffs{"kept": {delay: time.Second}}
				r.svc.endStuck(t.Context(), b)
				if len(b) != 1 {
					t.Error("the back-offs of sessions still stuck are gone")
				}
				return nil
			}},
	})
}

// A session that cannot be brought up or taken down leaves a state the next try starts from.
func TestFailures_hosts(t *testing.T) {
	lost := func(t *testing.T, r *rig) string {
		t.Helper()
		id := newSession(t, r)
		setMirror(t, r, id, Mirror{Status: "working", TurnStarted: true})
		if err := r.sb.api.StopSession(t.Context(), id, false); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const closing = "starting a host to close a lost turn"
	body := `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`
	testFailures(t, []failure{
		{"failed create's host stays", slog.LevelWarn, "removing a failed session in its sandbox",
			func(t *testing.T, r *rig) []string {
				breakAPI(r, nil, "EnsureSession", "StopSession")
				if w := create(t, r, body); w.Code < 400 {
					t.Errorf("create: %d", w.Code)
				}
				if list, err := r.svc.Store.List(t.Context(), ListFilter{}); err != nil || len(list) != 0 {
					t.Errorf("rows %d, %v", len(list), err)
				}
				return nil
			}},
		{"failed create's row stays", slog.LevelError, "removing a failed session",
			func(t *testing.T, r *rig) []string {
				breakAPI(r, nil, "EnsureSession")
				breakStore(r, "Delete")
				if w := create(t, r, body); w.Code < 400 {
					t.Errorf("create: %d", w.Code)
				}
				list, err := r.svc.Store.List(t.Context(), ListFilter{})
				if err != nil || len(list) != 1 {
					t.Fatalf("rows %d, %v", len(list), err)
				}
				if r.svc.worktreesUnsureLen() != 1 {
					t.Error("its worktrees count as there")
				}
				return []string{"session", list[0].ID}
			}},
		{"log's end unknown after a stop", slog.LevelWarn, "reading the log's end after a host stop",
			func(t *testing.T, r *rig) []string {
				r.svc.hostStopped(t.Context(), breakAPI(r, nil, "Session"), "s1")
				if sched, known := r.svc.scheduled["s1"]; !known || sched.pending {
					t.Errorf("schedules %+v, known %v: they died with the host", sched, known)
				}
				return []string{"session", "s1"}
			}},
		{"held setting not taken", slog.LevelWarn, "held settings not sent", func(t *testing.T, r *rig) []string {
			id := newSession(t, r)
			api := breakAPI(r, nil, "Command")
			r.svc.sendHeldSettings(t.Context(), api, id, []flowdproto.HeldSettings{{ID: "h1"}, {ID: "h2"}})
			if n := api.calls["Command"]; n != 1 {
				t.Errorf("%d sent, want the order kept: 1", n)
			}
			return []string{"session", id, "cmd", "h1"}
		}},
		{"rows unreadable", slog.LevelWarn, "sessions with a lost turn", func(t *testing.T, r *rig) []string {
			lost(t, r)
			breakStore(r, "List")
			api := &ensureCounter{API: r.sb.api}
			r.svc.CloseLostTurns(t.Context(), api)
			if len(api.ids) != 0 {
				t.Errorf("started %v", api.ids)
			}
			return nil
		}},
		{"spec unreadable", slog.LevelWarn, closing, func(t *testing.T, r *rig) []string {
			id := lost(t, r)
			breakStore(r, "Worktrees")
			api := &ensureCounter{API: r.sb.api}
			r.svc.CloseLostTurns(t.Context(), api)
			if len(api.ids) != 0 {
				t.Errorf("started %v", api.ids)
			}
			return []string{"session", id}
		}},
		{"host does not start", slog.LevelWarn, closing, func(t *testing.T, r *rig) []string {
			id := lost(t, r)
			api := &ensureCounter{API: breakAPI(r, nil, "EnsureSession")}
			r.svc.CloseLostTurns(t.Context(), api)
			if len(api.stopped) != 0 {
				t.Errorf("stopped %v, which never ran", api.stopped)
			}
			return []string{"session", id}
		}},
		{"host does not stop", slog.LevelWarn, "stopping the host that closed a lost turn",
			func(t *testing.T, r *rig) []string {
				id := lost(t, r)
				r.svc.CloseLostTurns(t.Context(), breakAPI(r, nil, "StopSession"))
				if !running(t, r, id) {
					t.Error("the host is down")
				}
				return []string{"session", id}
			}},
		{"owner ask not recorded", slog.LevelWarn, "recording that a reply asks the owner",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				breakStore(r, "OwnerAsked")
				r.svc.AsksOwner(t.Context(), id, 7)
				if seq := row(t, r, id).OwnerAskSeq; seq != 0 {
					t.Errorf("asked at %d", seq)
				}
				return []string{"session", id, "seq", "7"}
			}},
		{"MCP servers unreadable", slog.LevelWarn,
			"reading the signal's MCP server; the session starts without it", func(t *testing.T, r *rig) []string {
				r2 := logTo(r, signalRows(t, "sig"))
				r2.svc.MCP = &fakeMCP{fail: errDown}
				r2.svc.SignalMCPServer = func(context.Context) string { return "mcp1" }
				spec, err := r2.svc.Spec(t.Context(), row(t, r2, "sig"))
				if err != nil || len(spec.MCPServers) != 0 {
					t.Errorf("servers %v, %v", spec.MCPServers, err)
				}
				return []string{"session", "sig"}
			}},
	})
}
