package host

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/hostproto"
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

// deployable follows the deploy tool's offer: a session no other started, with a deploy server registered. Only then
// is a go through deploy taken; otherwise the host refuses the message.
func TestGo_deployable(t *testing.T) {
	f := newFake()
	r := startCfg(t, Config{Spec: shipSpec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
	_, err := r.h.Command(sendGo(t, "m1", "deploy it", &event.CourseGo{Through: event.CourseGoThroughDeploy}))
	var ce *CommandError
	if !errors.As(err, &ce) || ce.Code != hostproto.CodeInvalid {
		t.Fatalf("go through deploy undeployable: %v", err)
	}
	r.stop()

	s := shipSpec()
	s.Session.Deploy = true
	f = newFake()
	r = startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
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

	// A spec session is offered the tool for its prompt cache alone: its course has no deploy.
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
