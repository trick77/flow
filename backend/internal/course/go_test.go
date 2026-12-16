package course

import (
	"reflect"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// ownerGo logs an owner's message carrying g (nil: none) in a new turn, as the host logs them: message.user, then
// its turn.started.
func (l *log) ownerGo(id string, g *event.CourseGo) *log {
	l.turn = "t-" + id
	l.add(event.KindMessageUser, event.UserMessage{MessageID: id, Text: "go on", Origin: event.MessageOriginUser, Go: g})
	return l.add(event.KindTurnStarted, event.TurnStarted{MessageID: id})
}

func through(t event.CourseGoThrough) *event.CourseGo { return &event.CourseGo{Through: t} }

func wantGo(t *testing.T, l *log, through event.CourseGoThrough) {
	t.Helper()
	if g := l.f.Go(); g == nil || g.Through != through || g.At == nil {
		t.Fatalf("go %+v, want through %s", g, through)
	}
}

func wantNoGo(t *testing.T, l *log) {
	t.Helper()
	if g := l.f.Go(); g != nil {
		t.Fatalf("go %+v still in force", g)
	}
}

// reviewedLog is an orchestrator's course whose unit is reviewed and its turn over: ready to merge.
func reviewedLog(t *testing.T) *log {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	return l.turnEnded()
}

// The go is stamped with its message's time and kept while its steps run; done target steps end it, in the log of a
// real merge, release and deploy run. A replay folds the same.
func TestGo_endsWithItsTargetStep(t *testing.T) {
	t.Run("merge", func(t *testing.T) {
		l := reviewedLog(t)
		l.ownerGo("m1", through(event.CourseGoThroughMerge))
		msgAt := l.events[len(l.events)-2].TS // message.user, before its turn.started
		if g := l.f.Go(); g == nil || !g.At.Equal(msgAt) {
			t.Fatalf("go %+v, want it at its message's time %s", g, msgAt)
		}
		l.run("p", "git push", gateOut, event.ToolStatusOk)
		wantGo(t, l, event.CourseGoThroughMerge)
		l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
		wantNoGo(t, l)
	})
	t.Run("release by its command", func(t *testing.T) {
		l := reviewedLog(t).ownerGo("m1", through(event.CourseGoThroughRelease))
		l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
		wantGo(t, l, event.CourseGoThroughRelease)
		l.bash("x", "gh workflow run Release -f bump=patch", event.ToolStatusError)
		wantGo(t, l, event.CourseGoThroughRelease) // a failed release command leaves the step pending
		l.bash("y", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
		wantNoGo(t, l)
	})
	t.Run("release by its tag", func(t *testing.T) {
		l := reviewedLog(t).ownerGo("m1", through(event.CourseGoThroughRelease))
		l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
		l.add(event.KindCoursePinned, event.CoursePinned{Repo: "o/r", Commit: "e7"})
		wantGo(t, l, event.CourseGoThroughRelease)
		l.add(event.KindCourseTagged, event.CourseTagged{Repo: "o/r", Tag: "0.1.2"})
		wantNoGo(t, l)
	})
	t.Run("deploy", func(t *testing.T) {
		l := reviewedLog(t).ownerGo("m1", through(event.CourseGoThroughDeploy))
		l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
		l.bash("rel", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
		l.deploy("d1", event.ToolStatusOk, "deploy r1 running prod app/web\nstill running")
		wantGo(t, l, event.CourseGoThroughDeploy)
		f := New()
		f.Defaults = []string{"master"}
		for _, e := range l.events {
			f.Apply(e)
		}
		if !reflect.DeepEqual(f.Go(), l.f.Go()) {
			t.Fatalf("replay %+v, live %+v", f.Go(), l.f.Go())
		}
		l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
		wantNoGo(t, l)
	})
	t.Run("a step done before it is not its end", func(t *testing.T) {
		l := reviewedLog(t)
		l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk).turnEnded()
		l.ownerGo("m1", through(event.CourseGoThroughMerge))
		l.bash("ls", "ls", event.ToolStatusOk)
		wantGo(t, l, event.CourseGoThroughMerge)
	})
}

// A covered step that fails ends it: a refused merge, a deploy run found failed.
func TestGo_endsWithAFailedStep(t *testing.T) {
	t.Run("merge refused", func(t *testing.T) {
		l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").turnEnded()
		l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 5", Head: "c3",
			Missing: []event.CourseStepId{event.CourseStepIdCodeReview}})
		l.ownerGo("m1", through(event.CourseGoThroughRelease))
		l.bash("ls", "ls", event.ToolStatusOk)
		wantGo(t, l, event.CourseGoThroughRelease) // the refusal before it is not its
		l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 5", Head: "c3",
			Missing: []event.CourseStepId{event.CourseStepIdCodeReview}})
		wantNoGo(t, l)
	})
	t.Run("a push skipping the gate is no refused merge", func(t *testing.T) {
		l := reviewedLog(t).ownerGo("m1", through(event.CourseGoThroughMerge))
		l.add(event.KindCourseRefused, event.CourseRefused{Command: "git push --no-verify origin x",
			Missing: []event.CourseStepId{event.CourseStepIdGate}})
		wantGo(t, l, event.CourseGoThroughMerge)
	})
	t.Run("deploy failed", func(t *testing.T) {
		l := released(t).turnEnded()
		l.ownerGo("m1", through(event.CourseGoThroughDeploy))
		l.deploy("d1", event.ToolStatusOk, "deploy r1 running prod app/web\nstill running")
		wantGo(t, l, event.CourseGoThroughDeploy)
		l.query("q1", "r1", "deploy r1 failed prod app/web 1 -> ?\nerror: pull failed")
		wantNoGo(t, l)
		// The owner's next go; an answer on the run that failed already is no failure of it, a new run's is.
		l.turnEnded().ownerGo("m2", through(event.CourseGoThroughDeploy))
		l.query("q2", "r1", "deploy r1 failed prod app/web 1 -> ?\nerror: pull failed")
		wantGo(t, l, event.CourseGoThroughDeploy)
		l.deploy("d2", event.ToolStatusOk, "deploy r2 failed prod app/web 1 -> ?\nerror: pull failed")
		wantNoGo(t, l)
	})
	t.Run("a failed deploy is not a release's", func(t *testing.T) {
		l := released(t).turnEnded()
		l.ownerGo("m1", through(event.CourseGoThroughRelease))
		l.deploy("d1", event.ToolStatusOk, "deploy r1 failed prod app/web 1 -> ?")
		wantGo(t, l, event.CourseGoThroughRelease)
	})
}

// Commits before the merge whose head is not the one the owner saw end it; the same head, or commits after the merge,
// do not.
func TestGo_endsWithNewCommitsBeforeTheMerge(t *testing.T) {
	l := reviewedLog(t).ownerGo("m1", &event.CourseGo{Through: event.CourseGoThroughRelease, Head: "c3"})
	l.commit("c3")
	wantGo(t, l, event.CourseGoThroughRelease)
	l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/other", Count: 1, Ahead: 1, Head: "x9"})
	wantGo(t, l, event.CourseGoThroughRelease) // another repository's
	l.commit("c4")
	wantNoGo(t, l)

	l = reviewedLog(t).ownerGo("m1", &event.CourseGo{Through: event.CourseGoThroughRelease, Head: "c3"})
	l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk).commit("c5")
	wantGo(t, l, event.CourseGoThroughRelease)

	// Without a head nothing to compare.
	l = reviewedLog(t).ownerGo("m1", through(event.CourseGoThroughMerge)).commit("c4")
	wantGo(t, l, event.CourseGoThroughMerge)
}

// The owner's later message replaces it: without a go it ends it, with one it is the new one. Another session's
// message does not touch it.
func TestGo_replacedByTheOwnersNextMessage(t *testing.T) {
	l := reviewedLog(t).ownerGo("m1", through(event.CourseGoThroughMerge))
	first := *l.f.Go().At
	l.add(event.KindMessageUser, event.UserMessage{MessageID: "r1", Text: "report", Origin: event.MessageOriginChildReport,
		FromSession: "kid"})
	l.add(event.KindMessageUser, event.UserMessage{MessageID: "p1", Text: "hi", Origin: event.MessageOriginPeerSession,
		FromSession: "peer", Go: through(event.CourseGoThroughDeploy)})
	wantGo(t, l, event.CourseGoThroughMerge)
	l.turnEnded().ownerGo("m2", through(event.CourseGoThroughRelease))
	wantGo(t, l, event.CourseGoThroughRelease)
	if at := *l.f.Go().At; !at.After(first) {
		t.Fatalf("the second go kept the first one's time %s", at)
	}
	l.turnEnded().ownerGo("m3", nil)
	wantNoGo(t, l)
}

// The turn that carries it out ends it, whatever its outcome. A go queued behind a running turn is logged when its own
// turn starts, after that turn's end: that end leaves it alone.
func TestGo_endsWithItsTurn(t *testing.T) {
	l := reviewedLog(t).ownerGo("m1", through(event.CourseGoThroughRelease))
	l.add(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeInterrupted})
	wantNoGo(t, l)

	l = reviewedLog(t).ownerGo("m1", nil)
	l.add(event.KindMessageQueued, event.MessageQueued{MessageID: "m2", Text: "ship it", Origin: event.MessageOriginUser,
		Go: through(event.CourseGoThroughRelease)})
	wantNoGo(t, l) // queued, not yet the owner's word in force
	l.turnEnded()
	l.ownerGo("m2", through(event.CourseGoThroughRelease))
	wantGo(t, l, event.CourseGoThroughRelease)
	l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
	wantGo(t, l, event.CourseGoThroughRelease)
	l.turnEnded()
	wantNoGo(t, l)
}

// A new cycle ends it: its steps were the closing cycle's.
func TestGo_endsWithANewCycle(t *testing.T) {
	l := reviewedLog(t).ownerGo("m1", through(event.CourseGoThroughRelease))
	l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
	wantGo(t, l, event.CourseGoThroughRelease)
	l.agent("u2", "implementer")
	if len(l.f.Earlier()) != 1 {
		t.Fatalf("no new cycle: %+v", l.f.Earlier())
	}
	wantNoGo(t, l)
}

// On a course from a spec the first message carries the spec and may carry a go too: both are read.
func TestGo_onACourseFromASpec(t *testing.T) {
	l := newFromSpecLog(t)
	l.turn = "t-m1"
	l.add(event.KindMessageUser, event.UserMessage{MessageID: "m1", Text: "build", Origin: event.MessageOriginUser,
		Spec: &event.MessageSpec{SessionID: "spec1", Title: "Dark mode", Plan: "p"},
		Go:   through(event.CourseGoThroughMerge)})
	l.add(event.KindTurnStarted, event.TurnStarted{MessageID: "m1"})
	wantGo(t, l, event.CourseGoThroughMerge)
	if s := want(t, l.f.Steps(nil), event.CourseStepIdSpec, event.CourseStateDone, 1); s.Spec == nil {
		t.Fatal("the spec not read beside the go")
	}
	l.agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	l.bash("m", "gh pr merge 3 --rebase", event.ToolStatusOk)
	wantNoGo(t, l)

	// A spec session's course has no merge: it keeps none.
	s := newLog(t)
	s.f = NewSpec()
	s.ownerGo("m1", through(event.CourseGoThroughMerge))
	wantNoGo(t, s)
}

// A standard session's ship course: the go ends with its release, and new commits after the merge (its next cycle).
func TestGo_onAShipCourse(t *testing.T) {
	l := newShipLog(t)
	l.commit("c3").turnEnded().ownerGo("m1", through(event.CourseGoThroughRelease))
	l.bash("m", "gh pr merge 7 --rebase", event.ToolStatusOk)
	wantGo(t, l, event.CourseGoThroughRelease)
	l.bash("rel", "gh workflow run Release", event.ToolStatusOk)
	wantNoGo(t, l)

	// Merged in an earlier turn; commits in the go's turn open the next cycle.
	l = newShipLog(t)
	l.commit("c3").saw(pushed)
	l.bash("m", "gh pr merge 7 --rebase", event.ToolStatusOk).turnEnded()
	l.ownerGo("m1", through(event.CourseGoThroughDeploy))
	l.commit("c3") // the merged commit
	wantGo(t, l, event.CourseGoThroughDeploy)
	l.commit("c4")
	if len(l.f.Earlier()) != 1 {
		t.Fatalf("no new cycle: %+v", l.f.Earlier())
	}
	wantNoGo(t, l)
}

// With two repositories in the cycle a go names one, or is read over every repository of the cycle.
func TestGo_twoRepositories(t *testing.T) {
	git := []Git{{Repo: "o/a", Head: "a1", Pushed: "a1", Hook: true, Ahead: 1},
		{Repo: "o/b", Head: "b1", Pushed: "b1", Hook: true, Ahead: 1}}
	start := func(g *event.CourseGo) *log {
		l := twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings)
		l.f.SawGit(git, l.at)
		return l.turnEnded().ownerGo("m1", g)
	}
	l := start(&event.CourseGo{Through: event.CourseGoThroughMerge, Repo: "o/b", Head: "b1"})
	l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/a", Count: 1, Ahead: 1, Head: "a2"})
	wantGo(t, l, event.CourseGoThroughMerge) // a's commits: not the repository it named
	l.bashIn("ma", "gh pr merge 1", "/w/s/a", event.ToolStatusOk)
	wantGo(t, l, event.CourseGoThroughMerge)
	l.bashIn("mb", "gh pr merge 2", "/w/s/b", event.ToolStatusOk)
	wantNoGo(t, l)

	l = start(&event.CourseGo{Through: event.CourseGoThroughMerge, Repo: "o/b", Head: "b1"})
	l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/b", Count: 1, Ahead: 1, Head: "b2"})
	wantNoGo(t, l)

	l = start(through(event.CourseGoThroughMerge))
	l.bashIn("mb", "gh pr merge 2", "/w/s/b", event.ToolStatusOk)
	wantGo(t, l, event.CourseGoThroughMerge) // a's merge still to come
	l.bashIn("ma", "gh pr merge 1", "/w/s/a", event.ToolStatusOk)
	wantNoGo(t, l)
}
