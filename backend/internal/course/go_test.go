package course

import (
	"reflect"
	"slices"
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

// reviewedLog is an orchestrator's course whose unit is reviewed and its turn over: ready to merge. Its commits.added
// comes with the turn's end facts, right before turn.ended, as the host logs it.
func reviewedLog(t *testing.T) *log {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").review("r", twoFindings)
	return l.commit("c3").turnEnded()
}

// read is a git read in the host: the fold takes it, then the host logs course.moved when the fold says (GoMoved).
func (l *log) read(git []Git) *log {
	l.saw(git)
	if m, ok := l.f.GoMoved(git); ok {
		l.add(event.KindCourseMoved, m)
	}
	return l
}

// replayGo folds the log so far afresh: what a restart rebuilds.
func replayGo(l *log) *event.CourseGo {
	f := New()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	return f.Go()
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
	t.Run("deploy of two targets", func(t *testing.T) {
		l := released(t).turnEnded().ownerGo("m1", through(event.CourseGoThroughDeploy))
		l.start("d1", "web", "").start("d2", "api", "")
		l.answer("d1", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
		wantGo(t, l, event.CourseGoThroughDeploy)
		l.answer("d2", event.ToolStatusOk, "deploy r2 done prod app/api 1 -> 2")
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
	t.Run("one of two deploys failed", func(t *testing.T) {
		l := released(t).turnEnded().ownerGo("m1", through(event.CourseGoThroughDeploy))
		l.start("d1", "web", "").start("d2", "api", "")
		wantGo(t, l, event.CourseGoThroughDeploy)
		l.answer("d1", event.ToolStatusOk, "deploy r1 failed prod app/web 1 -> ?")
		wantNoGo(t, l)
	})
	t.Run("a failed deploy is not a release's", func(t *testing.T) {
		l := released(t).turnEnded()
		l.ownerGo("m1", through(event.CourseGoThroughRelease))
		l.deploy("d1", event.ToolStatusOk, "deploy r1 failed prod app/web 1 -> ?")
		wantGo(t, l, event.CourseGoThroughRelease)
	})
}

// The owner lets c3 go; in that turn the agent commits c4, pushes and merges. commits.added comes only with the
// turn's end, so it is git, read after the push or by the guard before the merge, that shows HEAD off c3: the host
// logs course.moved and the go ends there, before the merge. A replay folds the same.
func TestGo_endsWhenHEADLeavesItsHeadBeforeTheMerge(t *testing.T) {
	c4 := []Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 2}}
	l := reviewedLog(t)
	l.saw(pushed)
	l.ownerGo("m1", &event.CourseGo{Through: event.CourseGoThroughRelease, Head: "c3"})
	l.read(pushed) // the read after the message: HEAD is still c3
	wantGo(t, l, event.CourseGoThroughRelease)
	l.bash("c", "git commit -qam fix", event.ToolStatusOk)
	l.run("p", "git push", gateOut, event.ToolStatusOk)
	l.read(c4)
	if e := l.events[len(l.events)-1]; e.Kind != event.KindCourseMoved {
		t.Fatalf("no course.moved after the read, last %s", e.Kind)
	}
	wantNoGo(t, l)
	if g := replayGo(l); g != nil {
		t.Fatalf("replay keeps %+v", g)
	}
	l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk).commit("c4").turnEnded()
	wantNoGo(t, l)

	// The same head, another repository's, or HEAD moved only after the merge: it stands until its turn ends.
	l = reviewedLog(t)
	l.saw(pushed)
	l.ownerGo("m1", &event.CourseGo{Through: event.CourseGoThroughRelease, Head: "c3"})
	l.read(append(slices.Clone(pushed), Git{Repo: "o/other", Head: "x9", Ahead: 1}))
	l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
	l.read([]Git{{Repo: "o/r", Head: "c5", Pushed: "c5", Hook: true, Ahead: 1}})
	wantGo(t, l, event.CourseGoThroughRelease)
	l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/other", Count: 1, Ahead: 1, Head: "x9"}).commit("c5")
	wantGo(t, l, event.CourseGoThroughRelease) // the turn's end facts, after its merge
	if g := replayGo(l); !reflect.DeepEqual(g, l.f.Go()) {
		t.Fatalf("replay %+v, live %+v", g, l.f.Go())
	}
	l.turnEnded()
	wantNoGo(t, l)

	// Without a head nothing to compare.
	l = reviewedLog(t).ownerGo("m1", through(event.CourseGoThroughMerge)).read(c4)
	wantGo(t, l, event.CourseGoThroughMerge)
}

// A go queued behind a turn that committed is logged after that turn's end facts: a head it names that the log has
// seen pass takes no force; the HEAD the log holds now does.
func TestGo_queuedBehindATurnThatCommitted(t *testing.T) {
	queued := func(head string) *log {
		l := reviewedLog(t).ownerGo("m1", nil)
		l.add(event.KindMessageQueued, event.MessageQueued{MessageID: "m2", Text: "ship it", Origin: event.MessageOriginUser,
			Go: &event.CourseGo{Through: event.CourseGoThroughRelease, Head: head}})
		l.commit("c4").turnEnded()
		return l.ownerGo("m2", &event.CourseGo{Through: event.CourseGoThroughRelease, Head: head})
	}
	l := queued("c3")
	wantNoGo(t, l)
	if g := replayGo(l); g != nil {
		t.Fatalf("replay keeps %+v", g)
	}
	wantGo(t, queued("c4"), event.CourseGoThroughRelease)

	// No commits.added in the log yet: nothing to hold it against but git, as the host reads it.
	l = newLog(t).proposed().approved().agent("u1", "implementer").done("u1").review("r", twoFindings).turnEnded()
	l.ownerGo("m1", &event.CourseGo{Through: event.CourseGoThroughMerge, Head: "c9"})
	wantGo(t, l, event.CourseGoThroughMerge)

	// Merged already: the go reaches past its merge, a later HEAD is the next cycle's.
	l = reviewedLog(t)
	l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk).commit("c4").turnEnded()
	l.ownerGo("m2", &event.CourseGo{Through: event.CourseGoThroughRelease, Head: "c3"})
	wantGo(t, l, event.CourseGoThroughRelease)
}

// The turn's end facts still end it: a commits.added of its repository whose head is not the go's, before the merge,
// in the turn that carries it out (before its turn.ended clears it anyway).
func TestGo_endsWithTheTurnsCommitsBeforeTheMerge(t *testing.T) {
	l := reviewedLog(t).ownerGo("m1", &event.CourseGo{Through: event.CourseGoThroughRelease, Head: "c3"})
	l.bash("c", "git commit -qam fix", event.ToolStatusOk)
	l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/other", Count: 1, Ahead: 1, Head: "x9"})
	wantGo(t, l, event.CourseGoThroughRelease) // another repository's
	l.commit("c4")
	wantNoGo(t, l)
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

	// Merged in an earlier turn; commits in the go's turn, at its end, open the next cycle.
	l = newShipLog(t)
	l.commit("c3").saw(pushed)
	l.bash("m", "gh pr merge 7 --rebase", event.ToolStatusOk).turnEnded()
	l.ownerGo("m1", through(event.CourseGoThroughDeploy))
	l.bash("c", "git commit -qam more", event.ToolStatusOk)
	wantGo(t, l, event.CourseGoThroughDeploy)
	l.commit("c4")
	if len(l.f.Earlier()) != 1 {
		t.Fatalf("no new cycle: %+v", l.f.Earlier())
	}
	wantNoGo(t, l)

	// Its head binds before the merge as on any course: git read after the agent's commit and push shows HEAD off it.
	l = newShipLog(t)
	l.commit("c3").turnEnded()
	l.saw(pushed)
	l.ownerGo("m1", &event.CourseGo{Through: event.CourseGoThroughRelease, Head: "c3"})
	l.bash("c", "git commit -qam more", event.ToolStatusOk).run("p", "git push", gateOut, event.ToolStatusOk)
	l.read([]Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 2}})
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
	l.read([]Git{{Repo: "o/a", Head: "a2", Pushed: "a2", Hook: true, Ahead: 2}, git[1]})
	wantGo(t, l, event.CourseGoThroughMerge) // a's HEAD moved: not the repository it named
	l.bashIn("ma", "gh pr merge 1", "/w/s/a", event.ToolStatusOk)
	wantGo(t, l, event.CourseGoThroughMerge)
	l.bashIn("mb", "gh pr merge 2", "/w/s/b", event.ToolStatusOk)
	wantNoGo(t, l)

	l = start(&event.CourseGo{Through: event.CourseGoThroughMerge, Repo: "o/b", Head: "b1"})
	l.read([]Git{git[0], {Repo: "o/b", Head: "b2", Pushed: "b2", Hook: true, Ahead: 2}})
	if m := l.events[len(l.events)-1]; m.Kind != event.KindCourseMoved {
		t.Fatalf("b's HEAD moved, no course.moved: last %s", m.Kind)
	}
	wantNoGo(t, l)

	// Queued behind a turn whose end facts moved b's HEAD: it takes no force.
	l = twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings)
	l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/b", Count: 1, Ahead: 1, Head: "b2"}).turnEnded()
	l.ownerGo("m1", &event.CourseGo{Through: event.CourseGoThroughMerge, Repo: "o/b", Head: "b1"})
	wantNoGo(t, l)

	l = start(through(event.CourseGoThroughMerge))
	l.bashIn("mb", "gh pr merge 2", "/w/s/b", event.ToolStatusOk)
	wantGo(t, l, event.CourseGoThroughMerge) // a's merge still to come
	l.bashIn("ma", "gh pr merge 1", "/w/s/a", event.ToolStatusOk)
	wantNoGo(t, l)
}

// wantDecisions compares the decisions, live and as two fresh folds of the log give them.
func wantDecisions(t *testing.T, l *log, want ...event.CourseOwnerDecision) {
	t.Helper()
	if got := l.f.Decisions(); !reflect.DeepEqual(got, want) {
		t.Fatalf("decisions %+v, want %+v", got, want)
	}
	for range 2 {
		f := New()
		f.Defaults = []string{"master"}
		for _, e := range l.events {
			f.Apply(e)
		}
		if got := f.Decisions(); !reflect.DeepEqual(got, want) {
			t.Fatalf("decisions after a replay %+v, want %+v", got, want)
		}
	}
}

// goDecision is the decision of the ownerGo just logged: its message.user is the last event but one.
func (l *log) goDecision(g *event.CourseGo) event.CourseOwnerDecision {
	return event.CourseOwnerDecision{Kind: event.CourseOwnerDecisionKindGo, At: l.events[len(l.events)-2].TS,
		Through: g.Through, Repo: g.Repo}
}

// A go stays among the decisions whatever ends it, until the next cycle.
func TestDecisions_goStays(t *testing.T) {
	merge := through(event.CourseGoThroughMerge)
	t.Run("target done", func(t *testing.T) {
		l := reviewedLog(t).ownerGo("m1", merge)
		d := l.goDecision(merge)
		wantDecisions(t, l, d)
		l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
		wantNoGo(t, l)
		wantDecisions(t, l, d)
	})
	t.Run("turn ended", func(t *testing.T) {
		l := reviewedLog(t).ownerGo("m1", merge)
		d := l.goDecision(merge)
		l.turnEnded()
		wantNoGo(t, l)
		wantDecisions(t, l, d)
	})
	t.Run("HEAD moved", func(t *testing.T) {
		g := &event.CourseGo{Through: event.CourseGoThroughMerge, Repo: "o/r", Head: "c3"}
		l := reviewedLog(t).ownerGo("m1", g)
		d := l.goDecision(g)
		l.commit("c4")
		wantNoGo(t, l)
		wantDecisions(t, l, d)
	})
	t.Run("two in order", func(t *testing.T) {
		l := reviewedLog(t).ownerGo("m1", merge)
		first := l.goDecision(merge)
		release := through(event.CourseGoThroughRelease)
		l.turnEnded().ownerGo("m2", release)
		second := l.goDecision(release)
		l.turnEnded().ownerGo("m3", nil) // a message without a go decides nothing
		wantDecisions(t, l, first, second)
	})
	t.Run("new cycle", func(t *testing.T) {
		l := reviewedLog(t).ownerGo("m1", merge)
		l.proposed()
		wantDecisions(t, l)
	})
}

// A go for a head the log already left takes no force: it is no decision either.
func TestDecisions_notAPassedHead(t *testing.T) {
	l := reviewedLog(t).ownerGo("m1", &event.CourseGo{Through: event.CourseGoThroughMerge, Head: "c2"})
	wantNoGo(t, l)
	wantDecisions(t, l)
}

// An override names what the merge of its head lacked last; one of a head no merge was refused for names nothing.
func TestDecisions_override(t *testing.T) {
	review, gate := event.CourseStepIdCodeReview, event.CourseStepIdGate
	l := reviewedLog(t)
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 5", Head: "c3", Repo: "o/r",
		Missing: []event.CourseStepId{gate}})
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 5", Head: "c3", Repo: "o/r",
		Missing: []event.CourseStepId{review, gate}})
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 6", Head: "d1", Repo: "o/s",
		Missing: []event.CourseStepId{gate}})
	// No merge: what it lacks is not what the merge lacked.
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "git push --no-verify origin x", Head: "c3",
		Repo: "o/r", Missing: []event.CourseStepId{gate}})
	l.add(event.KindCourseOverridden, event.CourseOverridden{Head: "c3"})
	known := event.CourseOwnerDecision{Kind: event.CourseOwnerDecisionKindOverride, At: l.at, Repo: "o/r",
		Missing: []event.CourseStepId{review, gate}}
	wantDecisions(t, l, known)
	l.add(event.KindCourseOverridden, event.CourseOverridden{Head: "e1"})
	wantDecisions(t, l, known, event.CourseOwnerDecision{Kind: event.CourseOwnerDecisionKindOverride, At: l.at})
	l.proposed()
	wantDecisions(t, l)
}

func TestDecisions_bounded(t *testing.T) {
	l := reviewedLog(t)
	merge := through(event.CourseGoThroughMerge)
	var want []event.CourseOwnerDecision
	for range maxSpans + 1 {
		l.ownerGo("m", merge)
		want = append(want, l.goDecision(merge))
		l.turnEnded()
	}
	wantDecisions(t, l, want[1:]...)
}

func TestDecisions_noneOnASpecCourse(t *testing.T) {
	l := newLog(t)
	l.f = NewSpec()
	l.ownerGo("m1", through(event.CourseGoThroughMerge))
	l.add(event.KindCourseOverridden, event.CourseOverridden{Head: "c3"})
	if got := l.f.Decisions(); got != nil {
		t.Fatalf("decisions %+v", got)
	}
}
