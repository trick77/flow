package course

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

func TestDeployEnded(t *testing.T) {
	for _, c := range []struct {
		out   string
		state string
		ok    bool
	}{
		{"deploy r1 done prod app/web 1.2.0 -> 1.3.0", "done", true},
		{"deploy r1 done prod app/web", "done", true},
		{"deploy r1 failed prod app/web 1.2.0 -> ?\nerror: pull failed\nlog line", "failed", true},
		{"deploy r1 running prod app/web\nstill running: call deploy with server and id to read the result", "running", true},
		{"deploy r1 done prod app/web 1.2.0 -> 1.3.0\nstatus unreadable: timed out", "done", true},
		{"deploy r1 done my server app/web", "done", true},
		// the list of targets
		{"prod app/web ghcr.io/o/app:1.2.0 version=1.2.0 running/healthy last deploy r1 done", "", false},
		{"no deploy server is registered", "", false},
		{"", "", false},
		{"deploy r1 queued prod app/web", "", false},
		{"deploy r1 done", "", false},
		{"garbage\ndeploy r1 done prod app/web", "", false},
		{" deploy r1 done prod app/web", "", false},
	} {
		state, ok := DeployEnded(c.out)
		if state != c.state || ok != c.ok {
			t.Errorf("DeployEnded(%q) = %q, %v; want %q, %v", c.out, state, ok, c.state, c.ok)
		}
	}
}

func (l *log) deploy(id string, st event.ToolStatus, out string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"server": "prod", "project": "app", "service": "web"})})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: st, Output: out})
}

func released(t *testing.T) *log {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	l.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
	l.bash("rel", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
	return l
}

// The deploy follows the release: done only by a deploy call whose run the server's agent reported done.
func TestDeployStampedByADoneRun(t *testing.T) {
	l := released(t)
	l.deploy("d0", event.ToolStatusOk, "prod app/web ghcr.io/o/app:1 version=1 running")
	l.deploy("d1", event.ToolStatusOk, "deploy r1 running prod app/web\nstill running")
	l.deploy("d2", event.ToolStatusOk, "deploy r1 failed prod app/web 1 -> ?\nerror: pull failed")
	l.deploy("d3", event.ToolStatusError, "deploy r1 done prod app/web 1 -> 2")
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	l.deploy("d4", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
	if s := want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 1); s.At == nil {
		t.Fatal("deploy without its time")
	}
	// A later failed run leaves the done one standing.
	l.deploy("d5", event.ToolStatusOk, "deploy r2 failed prod app/web 2 -> ?")
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 1)
}

// query is a deploy status call by id.
func (l *log) query(tool, id, out string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"server": "prod", "id": id})})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusOk, Output: out})
}

// A status query by id that reports done stamps the step the same way, at the query's time, for a run this
// session's start answered.
func TestDeployStampedByAQuery(t *testing.T) {
	l := released(t)
	l.deploy("d", event.ToolStatusOk, "deploy r1 running prod app/web\nstill running")
	l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
	s := want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
	if s.At == nil || !s.At.Equal(l.at) {
		t.Fatalf("deploy at %v, want the query's end %v", s.At, l.at)
	}
}

// A run this session did not start stamps nothing: a query by an id another session (or the owner) started, done or
// not.
func TestDeployForeignRunStampsNothing(t *testing.T) {
	l := released(t)
	l.query("q", "r9", "deploy r9 done prod app/web 1 -> 2")
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	// A start that answers another run does not make r9 this session's.
	l.deploy("d", event.ToolStatusOk, "deploy r1 running prod app/web\nstill running")
	l.query("q2", "r9", "deploy r9 done prod app/web 1 -> 2")
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
}

// A run started before the current release deploys an older build: it stamps nothing, whether its start ends before
// the release and a query reads it done after, or its start is still running when the release is made.
func TestDeployOlderThanTheRelease(t *testing.T) {
	t.Run("queried after", func(t *testing.T) {
		l := released(t)
		l.deploy("d", event.ToolStatusOk, "deploy r1 running prod app/web\nstill running")
		l.bash("rel2", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
		l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("start running across", func(t *testing.T) {
		l := released(t)
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "d", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
			Input: raw(map[string]string{"server": "prod", "project": "app", "service": "web"})})
		l.bash("rel2", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "d", Status: event.ToolStatusOk,
			Output: "deploy r1 done prod app/web 1 -> 2"})
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
		l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
		// A start after the release stamps.
		l.deploy("d2", event.ToolStatusOk, "deploy r2 done prod app/web 2 -> 3")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
	})
	t.Run("a new cycle forgets", func(t *testing.T) {
		l := released(t)
		l.deploy("d", event.ToolStatusOk, "deploy r1 running prod app/web\nstill running").proposed()
		l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
}

// A call with an id is a status query, as the server decides, even when it names a service too: a run it reads is not
// this session's start.
func TestDeployQueryNamingAService(t *testing.T) {
	l := released(t)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "q", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"server": "prod", "id": "r9", "project": "app", "service": "web"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "q", Status: event.ToolStatusOk,
		Output: "deploy r9 done prod app/web 1 -> 2"})
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	// A start naming only the project is one.
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "d", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"server": "prod", "project": "app"})})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "d", Status: event.ToolStatusOk,
		Output: "deploy r1 done prod app/web 1 -> 2"})
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
}

// A merge that puts a done release back to pending holds the deploy until a new release is done; a session that
// never released stamps its deploy.
func TestDeployAfterAMergeWaitsForTheRelease(t *testing.T) {
	l := released(t)
	l.bash("m2", "gh pr merge 13 --rebase", event.ToolStatusOk)
	l.deploy("d", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	l.bash("rel2", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
	l.deploy("d2", event.ToolStatusOk, "deploy r2 done prod app/web 2 -> 3")
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)

	n := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	n.bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
	n.deploy("d", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
	want(t, n.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
}

// A deploy call running when a release comes stays known as a deploy call, stale: its answer records and stamps
// nothing, and its end is matched as its own.
func TestDeployCallStaleAcrossARelease(t *testing.T) {
	l := released(t)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "d", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"server": "prod", "project": "app", "service": "web"})})
	l.bash("rel2", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
	if c, ok := l.f.deploys["d"]; !ok || !c.stale {
		t.Fatalf("call after the release: %+v, %v; want kept, stale", c, ok)
	}
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "d", Status: event.ToolStatusOk,
		Output: "deploy r1 done prod app/web 1 -> 2"})
	if l.f.deploying("d") || len(l.f.deployRuns) != 0 {
		t.Fatalf("after its end: deploying %v, runs %v", l.f.deploying("d"), l.f.deployRuns)
	}
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
}

// The deploy step shows once the session called deploy, in any form; a reset leaves it shown, pending.
func TestDeployHiddenUntilCalled(t *testing.T) {
	l := released(t)
	if _, ok := stepOf(l.f.Steps(pushed), event.CourseStepIdDeploy); ok {
		t.Fatal("deploy shown before any deploy call")
	}
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "ls", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{})})
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "ls", Status: event.ToolStatusOk,
		Output: "no target of this project runs on a deploy server"})
	l.proposed()
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
}

func TestDeployBackToPending(t *testing.T) {
	t.Run("release", func(t *testing.T) {
		l := released(t).deploy("d", event.ToolStatusOk, "deploy r1 done prod app/web")
		l.bash("rel2", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
		want(t, l.f.Steps(pushed), event.CourseStepIdRelease, event.CourseStateDone, 0)
	})
	t.Run("merge", func(t *testing.T) {
		l := released(t).deploy("d", event.ToolStatusOk, "deploy r1 done prod app/web")
		l.bash("m2", "gh pr merge 13 --rebase", event.ToolStatusOk)
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
		want(t, l.f.Steps(pushed), event.CourseStepIdRelease, event.CourseStatePending, 0)
	})
	t.Run("new cycle", func(t *testing.T) {
		l := released(t).deploy("d", event.ToolStatusOk, "deploy r1 done prod app/web").proposed()
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
		wantBacks(t, l.f.Backs(nil), back(event.CourseStepIdDeploy, event.CourseStepIdPlan, 1))
	})
}

// Deploy is the course's last step, and never part of the merge guard.
func TestDeployLastAndUnguarded(t *testing.T) {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	l.deploy("d", event.ToolStatusOk, "deploy r1 running prod app/web")
	steps := l.f.Steps(pushed)
	ids := make([]event.CourseStepId, 0, len(steps))
	for _, s := range steps {
		ids = append(ids, s.ID)
	}
	if n := len(ids); n < 2 || !slices.Equal(ids[n-2:], []event.CourseStepId{event.CourseStepIdRelease,
		event.CourseStepIdDeploy}) {
		t.Fatalf("steps %v", ids)
	}
	if missing, _, _ := l.f.Check("gh pr merge 5", pushed); len(missing) != 0 {
		t.Fatalf("missing %v", missing)
	}
}
