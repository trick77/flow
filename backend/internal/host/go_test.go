package host

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/turnfacts"
	"github.com/trick77/ship/kit/waittest"
)

const goHead = "0123456789abcdef0123456789abcdef01234567"

// shipSpec is an owner's standard session that keeps a ship course.
func shipSpec() Spec {
	s := spec()
	s.Session.Replay = false
	return s
}

func sendGo(t *testing.T, id, text string, g *event.CourseGo) event.Command {
	return cmd(t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: text,
		Origin: event.MessageOriginUser, Go: g})
}

// waitCourseGo waits until the last course.updated carries a go through through ("": none) and returns it.
func waitCourseGo(t *testing.T, r *rig, through event.CourseGoThrough) event.CourseUpdated {
	t.Helper()
	var c event.CourseUpdated
	waittest.For(t, "course.updated with go "+string(through), func() bool {
		evs := r.events()
		if !slices.ContainsFunc(evs, func(e event.Event) bool { return e.Kind == event.KindCourseUpdated }) {
			return false
		}
		c = lastCourse(t, evs)
		if through == "" {
			return c.Steps != nil && c.Go == nil
		}
		return c.Go != nil && c.Go.Through == through
	})
	return c
}

// The owner's go rides the message into message.user and message.queued, never to the adapter; the course keeps
// it, stamped with the message's time. A queued go survives the previous turn's end and a restart, which rebuilds the
// queue from the log; its own turn's end clears it.
func TestGo_carriedToTheCourse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := startCfg(t, Config{Spec: shipSpec(), LogPath: path, Adapter: f})
	g1 := &event.CourseGo{Through: event.CourseGoThroughMerge, Repo: "trick77/toolkit", Head: goHead}
	if _, err := r.h.Command(sendGo(t, "m1", "merge it", g1)); err != nil {
		t.Fatal(err)
	}
	if m := nextSend(t, f); m.Go != nil || m.Text != "merge it" {
		t.Errorf("adapter got %+v", m)
	}
	evs := r.waitKind(event.KindMessageUser, 1)
	u := payloads[event.UserMessage](t, evs, event.KindMessageUser)
	if u[0].Go == nil || *u[0].Go != *g1 {
		t.Errorf("message.user %+v", u[0])
	}
	c := waitCourseGo(t, r, event.CourseGoThroughMerge)
	if c.Go.Repo != g1.Repo || c.Go.Head != goHead || c.Go.At == nil || !c.Go.At.Equal(last(t, evs, event.KindMessageUser).TS) {
		t.Errorf("course go %+v", c.Go)
	}
	if c.Deployable {
		t.Error("deployable without the deploy tool")
	}

	// Queued behind the open turn, steer asked: it waits for a turn of its own.
	g2 := &event.CourseGo{Through: event.CourseGoThroughRelease}
	m2 := event.MessageSend{MessageID: "m2", Text: "release it", Origin: event.MessageOriginUser, Go: g2,
		WhenBusy: event.WhenBusySteer}
	if _, err := r.h.Command(cmd(t, "m2", event.CmdMessageSend, m2)); err != nil {
		t.Fatal(err)
	}
	if r.h.Steered("m2") {
		t.Error("a go was handed into the running turn")
	}
	q := payloads[event.MessageQueued](t, r.waitKind(event.KindMessageQueued, 1), event.KindMessageQueued)
	if q[0].Go == nil || *q[0].Go != *g2 || q[0].Steer {
		t.Errorf("message.queued %+v", q[0])
	}
	waitCourseGo(t, r, event.CourseGoThroughMerge) // queued: m1's still holds
	r.stop()

	// The restart ends m1's turn (lost), then sends m2 from the rebuilt queue.
	f = newFake()
	r = startCfg(t, Config{Spec: shipSpec(), LogPath: path, Adapter: f})
	if m := nextSend(t, f); m.MessageID != "m2" || m.Go != nil {
		t.Errorf("adapter got %+v after the restart", m)
	}
	u = payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 2), event.KindMessageUser)
	if u[1].Go == nil || *u[1].Go != *g2 {
		t.Errorf("message.user after the restart %+v", u[1])
	}
	waitCourseGo(t, r, event.CourseGoThroughRelease)
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 2)
	waitCourseGo(t, r, "")

	// A replay of the log rebuilds the same course: none in force.
	r.stop()
	r = startCfg(t, Config{Spec: shipSpec(), LogPath: path, Adapter: newFake()})
	r.h.mu.Lock()
	got := r.h.course.Go()
	r.h.mu.Unlock()
	if got != nil {
		t.Errorf("go after a replay %+v", got)
	}
}

// course.updated keeps the owner's go among the decisions once the turn that carried it ended, and after a restart.
func TestDecisions_keptPastTheTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := startCfg(t, Config{Spec: shipSpec(), LogPath: path, Adapter: f})
	if _, err := r.h.Command(sendGo(t, "m1", "merge it", &event.CourseGo{Through: event.CourseGoThroughMerge,
		Repo: "trick77/toolkit"})); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	at := last(t, r.waitKind(event.KindMessageUser, 1), event.KindMessageUser).TS
	check := func(when string, ds []event.CourseOwnerDecision) {
		t.Helper()
		if len(ds) != 1 || ds[0].Kind != event.CourseOwnerDecisionKindGo || !ds[0].At.Equal(at) ||
			ds[0].Through != event.CourseGoThroughMerge || ds[0].Repo != "trick77/toolkit" {
			t.Errorf("decisions %s: %+v", when, ds)
		}
	}
	check("with the go in force", waitCourseGo(t, r, event.CourseGoThroughMerge).Decisions)
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 1)
	check("after its turn", waitCourseGo(t, r, "").Decisions)

	r.stop()
	r = startCfg(t, Config{Spec: shipSpec(), LogPath: path, Adapter: newFake()})
	r.h.mu.Lock()
	got := r.h.course.Decisions()
	r.h.mu.Unlock()
	check("after a replay", got)
}

// The owner lets HEAD goHead go; the agent commits on and merges in the same turn. The guard reads git before the
// merge and logs course.moved, before its verdict: the go ends there, not with the turn. A go sent for a HEAD git has
// left already ends at once.
func TestGo_endsWhenTheGuardSeesAnotherHEAD(t *testing.T) {
	const c4 = "fedcba9876543210fedcba9876543210fedcba98"
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: goHead, Pushed: goHead, Hook: true, Ahead: 1})
	f := newFake()
	r := startCfg(t, Config{Spec: orchestrator(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
		Push: g.read})
	r.waitKind(event.KindCourseUpdated, 1)
	if _, err := r.h.Command(sendGo(t, "m1", "release it", &event.CourseGo{Through: event.CourseGoThroughRelease,
		Head: goHead})); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	waitCourseGo(t, r, event.CourseGoThroughRelease)
	if slices.ContainsFunc(r.events(), func(e event.Event) bool { return e.Kind == event.KindCourseMoved }) {
		t.Fatal("course.moved while HEAD is the go's")
	}

	g.set(turnfacts.PushState{Head: c4, Pushed: c4, Hook: true, Ahead: 2})
	r.h.courseCheck("gh pr merge 12 --rebase")
	evs := r.waitKind(event.KindCourseMoved, 1)
	if m := payloads[event.CourseMoved](t, evs, event.KindCourseMoved); m[0].Head != c4 || m[0].Repo != "trick77/toolkit" {
		t.Errorf("course.moved %+v", m[0])
	}
	moved := slices.IndexFunc(evs, func(e event.Event) bool { return e.Kind == event.KindCourseMoved })
	if refused := slices.IndexFunc(evs, func(e event.Event) bool { return e.Kind == event.KindCourseRefused }); refused >= 0 &&
		refused < moved {
		t.Error("course.moved after the guard's verdict")
	}
	waitCourseGo(t, r, "")

	// The turn over, git last read at c4: a go for goHead takes no force.
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 1)
	if _, err := r.h.Command(sendGo(t, "m2", "release it", &event.CourseGo{Through: event.CourseGoThroughRelease,
		Head: goHead})); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	r.waitKind(event.KindCourseMoved, 2)
	waitCourseGo(t, r, "")
}

// Another session's message carries no go, and a session without a course to record it keeps none.
func TestGo_droppedWhereItMeansNothing(t *testing.T) {
	f := newFake()
	r := startCfg(t, Config{Spec: shipSpec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
	if _, err := r.h.Command(cmd(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "do it",
		Origin: event.MessageOriginParentSession, FromSession: "p", Go: &event.CourseGo{Through: event.CourseGoThroughMerge}})); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	if u := payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 1), event.KindMessageUser); u[0].Go != nil {
		t.Errorf("message.user %+v", u[0])
	}

	f = newFake()
	r = start(t, filepath.Join(t.TempDir(), "events.jsonl"), f) // a replay session: no course
	if _, err := r.h.Command(sendGo(t, "m1", "x", &event.CourseGo{Through: event.CourseGoThroughMerge})); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	if u := payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 1), event.KindMessageUser); u[0].Go != nil {
		t.Errorf("message.user without a course %+v", u[0])
	}
}

// deployable is the deploy tool's offer (a session no other started, with a deploy server registered) to a project
// with a target on one. Only then is a go through deploy taken; otherwise the host refuses the message.
func TestGo_deployable(t *testing.T) {
	refused := func(s Spec, why string) {
		t.Helper()
		f := newFake()
		r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
		_, err := r.h.Command(sendGo(t, "m1", "deploy it", &event.CourseGo{Through: event.CourseGoThroughDeploy}))
		var ce *CommandError
		if !errors.As(err, &ce) || ce.Code != hostproto.CodeInvalid {
			t.Fatalf("go through deploy, %s: %v", why, err)
		}
		if _, err := r.h.Command(sendGo(t, "m2", "x", nil)); err != nil {
			t.Fatal(err)
		}
		nextSend(t, f)
		if c := waitCourseGo(t, r, ""); c.Deployable {
			t.Errorf("deployable, %s: %+v", why, c)
		}
		r.stop()
	}
	refused(shipSpec(), "no deploy tool")
	s := shipSpec()
	s.Session.Deploy = true
	refused(s, "no target of the project's")

	s.Session.DeployTarget = true
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
	if _, err := r.h.Command(sendGo(t, "m1", "deploy it", &event.CourseGo{Through: event.CourseGoThroughDeploy})); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	c := waitCourseGo(t, r, event.CourseGoThroughDeploy)
	if !c.Deployable {
		t.Errorf("course %+v not deployable", c)
	}
	for _, st := range c.Steps {
		if st.ID == event.CourseStepIdDeploy {
			t.Errorf("deploy step listed before the tool was called: %+v", c.Steps)
		}
	}
	r.stop()

	// A spec session is offered the tool for its prompt cache alone: its course has no deploy (Flow never sets the
	// target for one; the host holds to its course all the same).
	s.Session.Spec = true
	f = newFake()
	r = startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
	if _, err := r.h.Command(sendGo(t, "m1", "x", nil)); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	if c := waitCourseGo(t, r, ""); c.Deployable {
		t.Errorf("spec session's course deployable: %+v", c)
	}
}

// A deploy call lists the deploy step only in a project with a target, in a ship course and an orchestrator's.
func TestCourse_deployStepNeedsATarget(t *testing.T) {
	for name, spec := range map[string]Spec{"ship": shipSpec(), "orchestrator": orchestrator()} {
		for _, target := range []bool{false, true} {
			spec.Session.Deploy, spec.Session.DeployTarget = true, target
			f := newFake()
			r := startCfg(t, Config{Spec: spec, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
			if _, err := r.h.Command(sendGo(t, "m1", "x", nil)); err != nil {
				t.Fatal(err)
			}
			nextSend(t, f)
			f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "ls", Name: "mcp__flow__deploy",
				Kind: event.ToolKindMCP, Input: []byte("{}")})
			f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "ls", Status: event.ToolStatusOk,
				Output: "no target of this project runs on a deploy server"})
			waittest.For(t, "the deploy call's end", func() bool {
				return slices.ContainsFunc(r.events(), func(e event.Event) bool { return e.Kind == event.KindToolFinished })
			})
			r.h.mu.Lock()
			c := r.h.courseNow()
			r.h.mu.Unlock()
			listed := slices.ContainsFunc(c.Steps, func(s event.CourseStep) bool { return s.ID == event.CourseStepIdDeploy })
			if listed != target || c.Deployable != target {
				t.Errorf("%s, target %v: listed %v, deployable %v", name, target, listed, c.Deployable)
			}
			r.stop()
		}
	}
}
