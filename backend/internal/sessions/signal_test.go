package sessions

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/deploy"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/store"
)

func signalStart(target string) SignalStart {
	return SignalStart{TargetID: target, ProjectID: "p1", RepoID: "r1", Title: "Radar: trick77/toolkit CVE-1",
		Prompt: "Fix it"}
}

// A signal's session is the owner's create with the one repository the signal names, its title as the session's and
// the Opus model; a second call for the target answers the same session and runs the prompt once. Its summary names
// the signal as long as the target's row is there.
func TestCreateForSignal(t *testing.T) {
	r := newRig(t)
	// Nobody is there to start a stopped sandbox: the create must not go by the no-start path.
	r.sb.warmErr = sandboxes.ErrNotWarm
	// The title is the signal's: the helper model is not asked for another.
	titles := &fakeTitler{title: "Helper title", ok: true}
	r.svc.Titles = titles
	id, err := r.svc.CreateForSignal(t.Context(), signalStart("t1"))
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
	if se.Title != "Radar: trick77/toolkit CVE-1" || se.TitleSource != "parent" || se.TitlePending ||
		se.SignalTargetID == nil || *se.SignalTargetID != "t1" || se.ScheduleTargetID != nil ||
		se.ClientID != "signal-t1" || se.Provider != "claude" || se.Model != apitypes.ModelOpus ||
		se.Mode != "auto" || se.Effort != "default" || se.ClaudeAuth != "subscription_token" ||
		len(wts) != 1 || wts[0].RepoID != "r1" {
		t.Errorf("session %+v, %d worktrees", se, len(wts))
	}
	if sp, err := r.svc.Spec(t.Context(), se); err != nil || !sp.ScheduleRun {
		t.Errorf("spec of a signal's session: ScheduleRun %v, %v", sp.ScheduleRun, err)
	}
	again, err := r.svc.CreateForSignal(t.Context(), signalStart("t1"))
	if err != nil || again != id {
		t.Errorf("second create for the target = %q, %v; want %q", again, err, id)
	}
	if list, _ := r.svc.Store.List(t.Context(), ListFilter{}); len(list) != 1 {
		t.Errorf("%d sessions, want the one", len(list))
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
	sum, err := r.svc.Summary(t.Context(), row(t, r, id))
	if err != nil || sum.SignalID != "" {
		t.Errorf("summary without a target row: SignalID %q, %v", sum.SignalID, err)
	}
	db := r.svc.Store.(SQL).DB
	if _, err := db.ExecContext(t.Context(), `INSERT INTO signal_targets (id, repo, created_at)
		VALUES ('t1', 'trick77/toolkit', ?)`, store.Format(time.Now())); err != nil {
		t.Fatal(err)
	}
	if sum, err = r.svc.Summary(t.Context(), row(t, r, id)); err != nil || sum.SignalID != "t1" {
		t.Errorf("summary with a target row: SignalID %q, %v", sum.SignalID, err)
	}
}

// A signal session starts its plan's review session as a spec session does, and a new round while one is open ends
// the open one and takes over (no end_session of its own: a hanging reviewer must not block every round after it),
// while it still starts ordinary children; a normal build session is refused as before. EndReviews ends the round.
func TestSignalReview_create(t *testing.T) {
	r := newRig(t)
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}
	id, err := r.svc.CreateForSignal(t.Context(), signalStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	sig := row(t, r, id)
	ctx := t.Context()
	if _, err := r.svc.childCreate(ctx, "c0", sig, flowdproto.ChildCreate{Title: "t", Prompt: "p"}); err != nil {
		t.Errorf("a plain child: %v", err)
	}
	rev := reviewer(t, r, "c1", sig)
	if rev.Provider != "opencode" || rev.Mode != "plan" || rev.ReviewRole != "plan-reviewer" ||
		rev.WorksIn == nil || *rev.WorksIn != sig.ID {
		t.Errorf("reviewer %+v", rev)
	}
	next, err := r.svc.childCreate(ctx, "c2", sig, flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Role: "plan-reviewer"})
	if err != nil {
		t.Fatalf("a second round beside an open one: %v", err)
	}
	if !over(row(t, r, rev.ID)) {
		t.Error("the new round left the open review session")
	}
	rev = row(t, r, next.Session)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto",
		"title":"plain"}`)
	var s apitypes.Session
	if err := json.Unmarshal(w.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	_, err = r.svc.childCreate(ctx, "c3", row(t, r, s.Summary.ID), flowdproto.ChildCreate{Title: "t", Prompt: "p",
		Role: "plan-reviewer"})
	failsWith(t, "a build session's reviewer", err, apitypes.ErrorCodeInvalidRequest)
	r.svc.EndReviews(ctx, sig.ID)
	if !over(row(t, r, rev.ID)) {
		t.Error("EndReviews left the review session open")
	}
}

// The review session of a target that ended goes on working when its end fails, or Flow stops before it: the report loop
// ends it. Not while the target runs, and not one the signal session started after its target's end.
func TestSignalReview_endedLater(t *testing.T) {
	r := newRig(t)
	shortReports(r.svc)
	r.svc.Keys = keyList{{kind: apitypes.ApiKeyKindOpencodeProvider, provider: "deepseek"}}
	ctx := t.Context()
	id, err := r.svc.CreateForSignal(ctx, signalStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	rev := reviewer(t, r, "c1", row(t, r, id))
	move(t, r, rev.ID, "working", 100, "")
	db := r.svc.Store.(SQL).DB
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO signal_targets (id, repo, status, created_at) VALUES ('t1', 'trick77/toolkit', 'running', ?)`,
		store.Format(time.Now()))
	stuck := func(want string) {
		t.Helper()
		if list, err := r.svc.Store.StuckReviews(ctx); err != nil || idsOf(list) != want {
			t.Errorf("stuck %q, %v, want %q", idsOf(list), err, want)
		}
	}
	stuck("")
	end := time.Now().Add(time.Second)
	exec(`UPDATE signal_targets SET status = 'failed', finished_at = ? WHERE id = 't1'`, store.Format(end))
	if err := r.svc.Store.Create(ctx, Session{ID: "later", ProjectID: "p1", Name: "later", Provider: "opencode",
		Model: "m", Mode: "plan", ParentID: &id, WorksIn: &id, ReviewRole: flowdproto.ReviewRolePlan,
		Status: "working"}, nil); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE sessions SET created_at = ? WHERE id = 'later'`, store.Format(end.Add(time.Second)))
	stuck(rev.ID)
	goReports(t, r.svc)
	eventually(t, "the review session ended", func() bool { return row(t, r, rev.ID).EndedAt != nil })
	stuck("")
	if u := hostUnit(t, r, rev.ID); u != flowdproto.UnitInactive {
		t.Errorf("its host is %s", u)
	}
	if over(row(t, r, "later")) {
		t.Error("a round started after the target's end is ended too")
	}
}

// A run.report of a session a signal started reaches SignalReport with the outcome and the sentence; a session
// neither a schedule nor a signal started is refused without asking, a run that is over is a conflict.
func TestControl_runReport_signal(t *testing.T) {
	type report struct{ session, outcome, summary string }
	var mu sync.Mutex
	var got []report
	r, par := childRig(t, parentAuto, func(s *Service) {
		s.SignalReport = func(_ context.Context, sessionID, outcome, summary string) error {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, report{sessionID, outcome, summary})
			return nil
		}
	})
	id, err := r.svc.CreateForSignal(t.Context(), signalStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	rep := ask(t, r, "r1", id, flowdproto.ControlRunReport,
		flowdproto.RunReport{Outcome: flowdproto.RunOutcomeChanged, Summary: "Merged the fix."})
	if rep.Error != "" || string(rep.Data) != "{}" {
		t.Errorf("reply %+v %s", rep, rep.Data)
	}
	refused(t, ask(t, r, "r5", par, flowdproto.ControlRunReport,
		flowdproto.RunReport{Outcome: flowdproto.RunOutcomeChanged, Summary: "x"}), apitypes.ErrorCodeForbidden)
	mu.Lock()
	if want := []report{{id, "changed", "Merged the fix."}}; !slices.Equal(got, want) {
		t.Errorf("reported %+v, want %+v", got, want)
	}
	mu.Unlock()
	r.svc.SignalReport = func(context.Context, string, string, string) error { return ErrNoScheduleRun }
	refused(t, ask(t, r, "r6", id, flowdproto.ControlRunReport,
		flowdproto.RunReport{Outcome: flowdproto.RunOutcomeNothing, Summary: "x"}), apitypes.ErrorCodeConflict)
}

// A deploy of a signal session that ends done is told on (SignalDeployed), one followed to its end and one read
// done by a status call alike, so a run may be told of twice (the receiver keeps the first time); a plain session's
// and a failed run's are not.
func TestDeploy_signalDeployed(t *testing.T) {
	var mu sync.Mutex
	var got []string
	svc := signalRows(t, "sig").svc
	svc.SignalDeployed = func(_ context.Context, id string) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, id)
	}
	target := "t1"
	q := flowdproto.ControlRequest{ID: "q1", Created: time.Now()}
	for _, c := range []struct {
		name   string
		caller Session
		run    deploy.Run
		in     flowdproto.Deploy
	}{
		{"signal", Session{ID: "sig", ProjectID: "p1", SignalTargetID: &target}, run("d1", deploy.StateDone),
			deployWeb},
		{"plain", Session{ID: "plain", ProjectID: "p1"}, run("d1", deploy.StateDone), deployWeb},
		{"failed", Session{ID: "sig", ProjectID: "p1", SignalTargetID: &target}, run("d1", deploy.StateFailed),
			deployWeb},
		{"read done by status", Session{ID: "sig", ProjectID: "p1", SignalTargetID: &target},
			run("d1", deploy.StateDone), flowdproto.Deploy{Server: "edge", ID: "d1"}},
	} {
		svc.Deploy = &fakeDeployer{started: c.run, statuses: []deploy.Run{c.run}}
		if _, err := svc.deploy(t.Context(), q, c.caller, c.in); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"sig", "sig"}; !slices.Equal(got, want) {
		t.Errorf("told on %v, want %v", got, want)
	}
}

// SignalFacts reads the plan check from the review sessions of its worktrees and the building and gate steps from
// what the meters recorded of its commits.added and check.ran: no sandbox is asked, an archived review still
// counts, and a session that is gone answers none.
func TestSignalFacts(t *testing.T) {
	r := newRig(t)
	id, err := r.svc.CreateForSignal(t.Context(), signalStart("t1"))
	if err != nil {
		t.Fatal(err)
	}
	rev := Session{ID: "rev", ProjectID: "p1", Name: "rev", Title: "Review", Provider: "opencode", Model: "m",
		Mode: "plan", ParentID: &id, WorksIn: &id, ReviewRole: "plan-reviewer"}
	if err := r.svc.Store.Create(t.Context(), rev, nil); err != nil {
		t.Fatal(err)
	}
	rev = row(t, r, rev.ID)
	db := r.svc.Store.(SQL).DB
	built, checked := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 19, 9, 5, 0, 0, time.UTC)
	for _, st := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO metering_commits (id, session_id, project_id, seq, repo, commits, ahead, at)
			VALUES ('mc1', ?, 'p1', 1, 'trick77/toolkit', 1, 1, ?)`, []any{id, store.Format(built)}},
		{`INSERT INTO check_runs (project_id, session_id, seq, repo, head, started_at, ended_at, result, steps)
			VALUES ('p1', ?, 1, 'trick77/toolkit', 'h', ?, ?, 'pass', '[]')`,
			[]any{id, store.Format(checked), store.Format(checked.Add(time.Minute))}},
	} {
		if _, err := db.ExecContext(t.Context(), st.q, st.args...); err != nil {
			t.Fatal(err)
		}
	}
	warms := r.sb.warms.Load()
	facts, err := r.svc.SignalFacts(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if facts.PlanCheckAt == nil || !facts.PlanCheckAt.Equal(rev.CreatedAt) ||
		facts.BuildingAt == nil || !facts.BuildingAt.Equal(built) || facts.GateAt == nil ||
		!facts.GateAt.Equal(checked) {
		t.Errorf("facts %+v, want the review at %s, %s, %s", facts, rev.CreatedAt, built, checked)
	}
	if r.sb.warms.Load() != warms {
		t.Error("the sandbox was asked")
	}
	if err := r.svc.Store.Archive(t.Context(), rev.ID, false); err != nil {
		t.Fatal(err)
	}
	if facts, err = r.svc.SignalFacts(t.Context(), id); err != nil || facts.PlanCheckAt == nil {
		t.Errorf("an archived review: %+v, %v", facts, err)
	}
	if facts, err = r.svc.SignalFacts(t.Context(), "gone"); err != nil || facts != (SignalFacts{}) {
		t.Errorf("a session that is gone: %+v, %v", facts, err)
	}
}
