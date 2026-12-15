package course

import (
	"reflect"
	"testing"

	"github.com/trick77/flow/internal/event"
)

func newShipLog(t *testing.T) *log {
	l := newLog(t)
	l.f = NewShip()
	l.f.Defaults = []string{"master"}
	return l
}

// A ship course has only gate, merge, release and deploy: plan mode, pages written, sessions started and a code
// review are no steps of it.
func TestShip_onlyShipping(t *testing.T) {
	l := newShipLog(t)
	if !l.f.Ship() {
		t.Fatal("not a ship course")
	}
	l.proposed().approved()
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "w", Name: "Write", Kind: event.ToolKindWrite, Path: "/w/mock.html"})
	l.done("w").turnEnded()
	l.session("cs", "kid", "")
	l.agent("a1", "implementer").done("a1")
	l.commit("c3").review("r", twoFindings)
	wantIDs(t, l.f.Steps(pushed), event.CourseStepIdGate, event.CourseStepIdMerge, event.CourseStepIdRelease)
	for _, s := range l.f.Steps(pushed) {
		if s.ID != event.CourseStepIdGate && s.State != event.CourseStatePending {
			t.Fatalf("%s %s", s.ID, s.State)
		}
	}
	if len(l.f.Units()) != 0 || len(l.f.Mocks()) != 0 || len(l.f.Passes()) != 0 {
		t.Fatalf("units %v, mocks %v, passes %v", l.f.Units(), l.f.Mocks(), l.f.Passes())
	}
}

// Merged, released and deployed; the deploy's run says its version. New commits after the merge open the next
// cycle; the merged commit reported at the turn's end, or later, does not.
func TestShip_cycleByNewCommits(t *testing.T) {
	l := newShipLog(t)
	l.commit("c3").created("c", "gh pr create --fill", 7).bash("p", "git push origin x", event.ToolStatusOk)
	l.saw(pushed)
	l.bash("m", "gh pr merge 7 --rebase", event.ToolStatusOk)
	l.saw(pushed)
	l.bash("rel", "gh workflow run Release", event.ToolStatusOk)
	l.deploy("d", event.ToolStatusOk, "deploy r1 done prod app/web 0.1.1 -> 0.1.2")
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateDone, 1)
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 1)
	wantDeploy := &event.CourseDeploy{State: event.CourseDeployStateDone, Version: "0.1.2", Server: "prod",
		Target: "app/web", At: l.at}
	if d := l.f.Deploy(); !reflect.DeepEqual(d, wantDeploy) {
		t.Fatalf("deploy %+v", d)
	}
	l.commit("c3") // the merged commit, at the turn's end
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateDone, 1)
	l.turn = "t2"
	l.commit("c3") // git's word on what the merge took holds in a later turn
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStateDone, 1)
	l.commit("c4")
	want(t, l.f.Steps(pushed), event.CourseStepIdMerge, event.CourseStatePending, 0)
	want(t, l.f.Steps(pushed), event.CourseStepIdRelease, event.CourseStatePending, 0)
	if l.f.Pull() != nil || l.f.Release() != nil || l.f.Deploy() != nil {
		t.Fatalf("pull %+v, release %+v, deploy %+v kept into the new cycle", l.f.Pull(), l.f.Release(), l.f.Deploy())
	}
	if e := l.f.Earlier(); len(e) != 1 || e[0].Pr != 7 {
		t.Fatalf("earlier %+v", e)
	}
}

// Without git's word on what the merge took, a commit in the merge's own turn is the merged one; one in a later
// turn is new work.
func TestShip_mergeTurn(t *testing.T) {
	l := newShipLog(t)
	l.bash("m", "git commit -am x && git push origin HEAD:master", event.ToolStatusOk)
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStateDone, 1)
	l.commit("c5")
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStateDone, 1)
	l.turn = "t2"
	l.commit("c6")
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStatePending, 0)
}

// Work is git's word per worktree, with a failed gate run on HEAD and the step it failed in; a run on another
// commit says nothing about HEAD. Every course shape keeps it.
func TestWork_gitAndGateRuns(t *testing.T) {
	for _, l := range []*log{newShipLog(t), newLog(t)} {
		if l.f.Work(nil) != nil {
			t.Fatal("work before git was read")
		}
		l.add(event.KindCheckRan, event.CheckRan{Repo: "o/r", Head: "c3", Result: event.CheckResultFail,
			Steps: []event.CheckStep{{Name: "go vet", Status: event.CheckStatusPass}, {Name: "go test", Status: event.CheckStatusFail}}})
		got := l.f.Work([]Git{{Repo: "o/r", Head: "c3", Pushed: "c3", Ahead: 2}, {Repo: "o/b", Head: "b1", Ahead: 1}})
		want := []event.CourseWork{{Repo: "o/r", Ahead: 2, Pushed: true, GateFailed: true, GateStep: "go test"},
			{Repo: "o/b", Ahead: 1}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("work %+v", got)
		}
		if got := l.f.Work([]Git{{Repo: "o/r", Head: "c4", Ahead: 3}}); got[0].GateFailed {
			t.Fatalf("a run on c3 failed c4: %+v", got)
		}
	}
}

// The deploy the tool lost the answer of (Flow deploying itself) is claimed from the list of targets, version and
// all; a failed run is kept as failed.
func TestShip_deployLostAndFailed(t *testing.T) {
	l := newShipLog(t)
	l.bash("m", "git push origin HEAD:master", event.ToolStatusOk).bash("rel", "gh workflow run Release", event.ToolStatusOk)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "d", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"server": "prod", "project": "app", "service": "web", "version": "0.2.0"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "d", Status: event.ToolStatusError,
		Output: "Flow does not answer (flowd_unreachable). Try again later."})
	if l.f.Deploy() != nil {
		t.Fatal("a lost answer deployed")
	}
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "l", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "l", Status: event.ToolStatusOk,
		Output: "prod app/web ghcr.io/o/app:latest version=0.2.0 running/healthy last deploy r9 done"})
	if d := l.f.Deploy(); d == nil || d.State != event.CourseDeployStateDone || d.Version != "0.2.0" {
		t.Fatalf("claimed deploy %+v", d)
	}
	l.deploy("d2", event.ToolStatusOk, "deploy r10 failed prod app/web 0.2.0 -> ?")
	if d := l.f.Deploy(); d == nil || d.State != event.CourseDeployStateFailed || d.Version != "" {
		t.Fatalf("failed deploy with no version known %+v", d)
	}
}

// Git last said the HEAD before a commit and push to the default branch in one call: the commit the turn's end
// reports is the merged one, not the next cycle.
func TestShip_mergeTurnBeatsStaleHead(t *testing.T) {
	l := newShipLog(t)
	l.commit("c1")
	l.saw([]Git{{Repo: "o/r", Head: "c1", Ahead: 1}})
	l.bash("m", "git commit -am fix && git push origin HEAD:master", event.ToolStatusOk)
	l.commit("c2")
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStateDone, 1)
	l.turn = "t2"
	l.commit("c3")
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStatePending, 0)
}

// A deploy without a merge (a redeploy) holds until new commits in a later turn open the next cycle.
func TestShip_cycleAfterDeployWithoutMerge(t *testing.T) {
	l := newShipLog(t)
	l.deploy("d", event.ToolStatusOk, "deploy r1 done prod app/web 0.1.1 -> 0.1.2")
	l.commit("c1") // the deploy's own turn
	if l.f.Deploy() == nil {
		t.Fatal("the deploy's turn dropped it")
	}
	l.turn = "t2"
	l.commit("c2")
	if d := l.f.Deploy(); d != nil {
		t.Fatalf("deploy %+v kept past new work", d)
	}
}

// The course's first repository leads Work, whatever order git was read in.
func TestWork_mainFirst(t *testing.T) {
	l := newShipLog(t)
	l.commit("c1") // o/r is the course's repository
	got := l.f.Work([]Git{{Repo: "o/b", Head: "b1", Ahead: 3}, {Repo: "o/r", Head: "c1", Ahead: 1}})
	if len(got) != 2 || got[0].Repo != "o/r" || got[1].Repo != "o/b" {
		t.Fatalf("work %+v", got)
	}
}
