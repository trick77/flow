package course

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

func TestDeployRun(t *testing.T) {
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
		r, ok := deployRun(c.out)
		if r.state != c.state || ok != c.ok {
			t.Errorf("deployRun(%q) = %q, %v; want %q, %v", c.out, r.state, ok, c.state, c.ok)
		}
	}
}

func (l *log) deploy(id string, st event.ToolStatus, out string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"server": "prod", "project": "app", "service": "web"})})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: st, Output: out})
}

// released is a released cycle of a project with a deploy target.
func released(t *testing.T) *log {
	l := newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3").review("r", twoFindings)
	l.f.Deployable = true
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
	// The target's last run decides: a later failed one takes the done one back.
	l.deploy("d5", event.ToolStatusOk, "deploy r2 failed prod app/web 2 -> ?")
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 1)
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

// In a project with a target the deploy step shows once the session called deploy, in any form; a reset leaves it
// shown, pending.
func TestDeployHiddenUntilCalled(t *testing.T) {
	l := released(t)
	if _, ok := stepOf(l.f.Steps(pushed), event.CourseStepIdDeploy); ok {
		t.Fatal("deploy shown before any deploy call")
	}
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "ls", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{})})
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "ls", Status: event.ToolStatusOk,
		Output: "prod app/web ghcr.io/o/app:1 version=1 running"})
	l.proposed()
	want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
}

// Without a target known at the host's start no deploy call shows the step, answered, denied or refused; an answer that
// lists a target or a run of the session's does (the targets could not be read then), past the next release too.
func TestDeployHiddenWithoutATarget(t *testing.T) {
	undeployable := func(t *testing.T) *log {
		l := released(t)
		l.f.Deployable = false
		return l
	}
	hidden := func(t *testing.T, l *log) {
		t.Helper()
		if s, ok := stepOf(l.f.Steps(pushed), event.CourseStepIdDeploy); ok {
			t.Fatalf("deploy shown: %+v", s)
		}
	}
	t.Run("calls without a run", func(t *testing.T) {
		l := undeployable(t)
		for _, c := range []struct {
			status event.ToolStatus
			out    string
		}{
			{event.ToolStatusOk, "no target of this project runs on a deploy server"},
			{event.ToolStatusError, "Permission for this action was denied"},
			{event.ToolStatusOk, "prod: unreachable"}, // a server that could not be asked
			{event.ToolStatusOk, "prod app/web ghcr.io/o/app:1 version=1 running not deployable: no_label\n" +
				"prod app/agent ghcr.io/o/app-agent:1 version=1 running not deployable: self last deploy r1 done\n" +
				"prod app/db ghcr.io/o/app-db:1 version=1 exited not deployable: not_running"},
		} {
			l.add(event.KindToolStarted, event.ToolStarted{ToolID: "ls", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
				Input: raw(map[string]string{})})
			hidden(t, l)
			l.add(event.KindToolFinished, event.ToolFinished{ToolID: "ls", Status: c.status, Output: c.out})
			hidden(t, l)
		}
		l.deploy("d", event.ToolStatusError, "not_found: no such target or run")
		l.query("q", "r9", "deploy r9 done prod app/web 1 -> 2") // another session's run
		hidden(t, l)
	})
	for name, line := range map[string]string{
		"target listed":                "prod app/web ghcr.io/o/app:1 version=1 running",
		"labelled, not deployable now": "edge: unreachable\nprod app/web ghcr.io/o/app:1 version=? running not deployable: outside_stacks",
		"stopped, deployed before":     "prod app/web ghcr.io/o/app:1 version=1 exited not deployable: not_running last deploy r1 failed",
	} {
		t.Run(name, func(t *testing.T) {
			l := undeployable(t)
			l.add(event.KindToolStarted, event.ToolStarted{ToolID: "ls", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
				Input: raw(map[string]string{})})
			l.add(event.KindToolFinished, event.ToolFinished{ToolID: "ls", Status: event.ToolStatusOk, Output: line})
			want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
		})
	}
	t.Run("own run", func(t *testing.T) {
		l := undeployable(t).deploy("d", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
		l.bash("rel2", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("own run answered after the next release", func(t *testing.T) {
		l := undeployable(t)
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "d", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
			Input: raw(map[string]string{"server": "prod", "project": "app", "service": "web"})})
		l.bash("rel2", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "d", Status: event.ToolStatusOk,
			Output: "deploy r1 done prod app/web 1 -> 2"})
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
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
	if v := l.f.CheckIn("gh pr merge 5", "", pushed); len(v.Missing) != 0 {
		t.Fatalf("missing %v", v.Missing)
	}
}

// A run the agent reported failed because the container was not healthy in time is done once a list of targets shows
// it healthy on the version the start asked for, and only then.
func TestDeployFailedThenHealthy(t *testing.T) {
	start := func(l *log, version string) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "d", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
			Input: raw(map[string]string{"server": "prod", "project": "app", "service": "web", "version": version})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "d", Status: event.ToolStatusOk,
			Output: "deploy r1 failed prod app/web 1 -> ?\nerror: up: exit status 1: container app-web-1 is unhealthy"})
	}
	listed := func(l *log, out string) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "ls", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
			Input: raw(map[string]string{})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "ls", Status: event.ToolStatusOk, Output: out})
	}
	const healthy = "prod app/web ghcr.io/o/app:latest version=2 running/healthy last deploy r1 failed"
	t.Run("healthy later", func(t *testing.T) {
		l := released(t)
		start(l, "2")
		listed(l, "prod app/web ghcr.io/o/app:latest version=2 running/unhealthy last deploy r1 failed")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
		if d := l.f.Deploy(); d == nil || d.State != event.CourseDeployStateFailed {
			t.Fatalf("unhealthy: deploy %+v, want failed", d)
		}
		listed(l, "staging app/web ghcr.io/o/app:latest version=1 running/healthy last deploy r7 done\n"+healthy)
		// The run's own status goes on saying failed.
		l.query("q", "r1", "deploy r1 failed prod app/web 1 -> ?")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
		if d := l.f.Deploy(); d == nil || d.State != event.CourseDeployStateDone || d.Version != "2" ||
			d.Server != "prod" || d.Target != "app/web" {
			t.Fatalf("healthy: deploy %+v, want 2 done on prod app/web", d)
		}
		if l.f.deployFails != 1 {
			t.Fatalf("%d fails, want 1", l.f.deployFails)
		}
	})
	for name, c := range map[string]struct{ version, out string }{
		"other version":    {"3", healthy},
		"no version asked": {"", healthy},
		"unknown version":  {"2", "prod app/web ghcr.io/o/app:latest version=? running/healthy last deploy r1 failed"},
		"other target":     {"2", "prod app/api ghcr.io/o/app:latest version=2 running/healthy last deploy r1 failed"},
		"other server":     {"2", "staging app/web ghcr.io/o/app:latest version=2 running/healthy last deploy r1 failed"},
		"older version":    {"0.1.350", "prod app/web ghcr.io/o/app:latest version=0.1.349 running/healthy last deploy r2 done"},
		"newer, unhealthy": {"0.1.350", "prod app/web ghcr.io/o/app:latest version=0.1.353 running/unhealthy last deploy r2 failed"},
		"newer, not plain": {"0.1.350", "prod app/web ghcr.io/o/app:latest version=0.2.0-rc.1 running/healthy last deploy r2 done"},
		"no health check":  {"2", "prod app/web ghcr.io/o/app:latest version=2 running last deploy r1 failed"},
	} {
		t.Run(name, func(t *testing.T) {
			l := released(t)
			start(l, c.version)
			listed(l, c.out)
			want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
			if d := l.f.Deploy(); d == nil || d.State != event.CourseDeployStateFailed {
				t.Fatalf("deploy %+v, want failed", d)
			}
		})
	}
	// Whoever's run is the target's last, the asked version or a newer release is live.
	for name, c := range map[string]struct{ asked, out, version string }{
		"asked, by another run": {"2", "prod app/web ghcr.io/o/app:latest version=2 running/healthy last deploy r2 done", "2"},
		"newer, own run":        {"0.1.350", "prod app/web ghcr.io/o/app:latest version=0.1.353 running/healthy last deploy r1 failed", "0.1.353"},
		"newer, by another run": {"0.1.350", "prod app/web ghcr.io/o/app:latest version=0.1.353 running/healthy last deploy r2 done", "0.1.353"},
		"newer, no run listed":  {"0.1.350", "prod app/web ghcr.io/o/app:latest version=0.1.353 running/healthy", "0.1.353"},
	} {
		t.Run(name, func(t *testing.T) {
			l := released(t)
			start(l, c.asked)
			listed(l, c.out)
			want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
			if d := l.f.Deploy(); d == nil || d.State != event.CourseDeployStateDone || d.Version != c.version {
				t.Fatalf("deploy %+v, want %s done", d, c.version)
			}
		})
	}
	// The old container may be the healthy one: the run never replaced it, or nobody knows.
	for name, versions := range map[string]string{"redeploy": " 2 -> ?", "before unknown": " ? -> 2", "no versions": ""} {
		t.Run(name, func(t *testing.T) {
			l := released(t)
			l.add(event.KindToolStarted, event.ToolStarted{ToolID: "d", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
				Input: raw(map[string]string{"server": "prod", "project": "app", "service": "web", "version": "2"})})
			l.add(event.KindToolFinished, event.ToolFinished{ToolID: "d", Status: event.ToolStatusOk,
				Output: "deploy r1 failed prod app/web" + versions + "\nerror: pull failed"})
			listed(l, healthy)
			if d := l.f.Deploy(); d == nil || d.State != event.CourseDeployStateFailed {
				t.Fatalf("deploy %+v, want failed", d)
			}
		})
	}
	t.Run("the turn that finds it healthy ships nothing", func(t *testing.T) {
		l := newShipLog(t)
		start(l, "2")
		l.turn = "t2"
		listed(l, healthy)
		if d := l.f.Deploy(); d == nil || d.State != event.CourseDeployStateDone {
			t.Fatalf("deploy %+v, want done", d)
		}
		l.commit("c2")
		if d := l.f.Deploy(); d != nil {
			t.Fatalf("deploy %+v after new work, want the next cycle without one", d)
		}
	})
	t.Run("a new release forgets", func(t *testing.T) {
		l := released(t)
		start(l, "2")
		l.bash("rel2", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
		listed(l, healthy)
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
		if d := l.f.Deploy(); d != nil {
			t.Fatalf("deploy %+v, want none", d)
		}
	})
}

// lostStart is a start for version whose answer named no run: Flow deployed itself and restarted under the call.
func (l *log) lostStart(tool, version string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"server": "prod", "project": "app", "service": "web", "version": version})})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusError,
		Output: "Flow does not answer (flowd_unreachable). Try again later."})
}

// A start whose answer was lost: the next run of its target and version a later answer reports is its run, from the
// start's begin; another target, another version or a run a later start answered is not.
func TestDeployLostStart(t *testing.T) {
	t.Run("self deploy", func(t *testing.T) {
		l := released(t).lostStart("d", "2")
		lost := l.at // the lost start's end
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "ls", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
			Input: raw(map[string]string{})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "ls", Status: event.ToolStatusOk,
			Output: "prod app/web ghcr.io/o/app:2 version=2 running/healthy last deploy r1 done"})
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
		if b := l.f.deployRuns["r1"].at; !b.Before(lost) {
			t.Fatalf("r1 began %v, want the lost start's begin, before its end %v", b, lost)
		}
	})
	t.Run("self deploy, run queried", func(t *testing.T) {
		l := released(t).lostStart("d", "2")
		l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
	})
	// The list of targets claims only a done run whose target runs the asked version, on the start's server and
	// target, not named before the start.
	listed := func(l *log, tool, out string) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
			Input: raw(map[string]string{})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusOk, Output: out})
	}
	for name, c := range map[string]struct {
		version, out string
		done         bool
	}{
		"listed among others": {"2", "staging app/web ghcr.io/o/app:1 version=1 running last deploy r7 done\n" +
			"prod app/web ghcr.io/o/app:2 version=2 running/healthy last deploy r1 done", true},
		"listed v prefix":        {"v2", "prod app/web ghcr.io/o/app:2 version=2 running last deploy r1 done", true},
		"listed rolled back":     {"2", "prod app/web ghcr.io/o/app:1 version=1 running last deploy r1 rolled back", false},
		"listed failed":          {"2", "prod app/web ghcr.io/o/app:2 version=2 running last deploy r1 failed", false},
		"listed running":         {"2", "prod app/web ghcr.io/o/app:1 version=1 running last deploy r1 running", false},
		"listed other version":   {"3", "prod app/web ghcr.io/o/app:2 version=2 running last deploy r1 done", false},
		"listed other target":    {"2", "prod app/api ghcr.io/o/api:2 version=2 running last deploy r1 done", false},
		"listed other server":    {"2", "staging app/web ghcr.io/o/app:2 version=2 running last deploy r1 done", false},
		"listed unknown version": {"2", "prod app/web ghcr.io/o/app:2 version=? running last deploy r1 done", false},
		"listed no version":      {"", "prod app/web ghcr.io/o/app:2 version=2 running last deploy r1 done", false},
	} {
		t.Run(name, func(t *testing.T) {
			l := released(t).lostStart("d", c.version)
			listed(l, "ls", c.out)
			state := event.CourseStatePending
			if c.done {
				state = event.CourseStateDone
			}
			want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, state, 0)
		})
	}
	t.Run("listed run named before the start", func(t *testing.T) {
		l := released(t)
		listed(l, "ls0", "prod app/web ghcr.io/o/app:2 version=2 running last deploy r0 done")
		l.lostStart("d", "2")
		listed(l, "ls", "prod app/web ghcr.io/o/app:2 version=2 running last deploy r0 done")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("v prefix", func(t *testing.T) {
		l := released(t).lostStart("d", "v2")
		l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
	})
	t.Run("other version", func(t *testing.T) {
		l := released(t).lostStart("d", "3")
		l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("other target", func(t *testing.T) {
		l := released(t).lostStart("d", "2")
		l.query("q", "r1", "deploy r1 done prod app/api 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("other server", func(t *testing.T) {
		l := released(t).lostStart("d", "2")
		l.query("q", "r1", "deploy r1 done staging app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("refused start", func(t *testing.T) {
		l := released(t)
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "d", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
			Input: raw(map[string]string{"server": "prod", "project": "app", "service": "web", "version": "2"})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "d", Status: event.ToolStatusError,
			Output: "conflict: a deploy of that compose project is running"})
		l.query("q", "rB", "deploy rB done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("run named before the start", func(t *testing.T) {
		l := released(t)
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "ls", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
			Input: raw(map[string]string{})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "ls", Status: event.ToolStatusOk,
			Output: "prod app/web ghcr.io/o/app:2 version=2 rolled back last deploy r0 rolled back"})
		l.lostStart("d", "2")
		l.query("q", "r0", "deploy r0 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
		// The lost start is still looked for: its own run claims.
		l.query("q2", "r1", "deploy r1 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
	})
	t.Run("run named by a call begun before the start", func(t *testing.T) {
		l := released(t)
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "ls", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
			Input: raw(map[string]string{})})
		l.lostStart("d", "2")
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "ls", Status: event.ToolStatusOk,
			Output: "prod app/web ghcr.io/o/app:2 version=2 running last deploy r0 done"})
		l.query("q", "r0", "deploy r0 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("no version", func(t *testing.T) {
		l := released(t).lostStart("d", "")
		l.query("q", "r0", "deploy r0 done prod app/web 0 -> 1")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("claimed once", func(t *testing.T) {
		l := released(t).lostStart("d", "2")
		l.query("q", "r1", "deploy r1 failed prod app/web 1 -> 2")
		l.query("q2", "r9", "deploy r9 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("a later start answered", func(t *testing.T) {
		l := released(t).lostStart("d", "2")
		l.deploy("d2", event.ToolStatusOk, "deploy r2 failed prod app/web 1 -> ?")
		l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("a new release forgets", func(t *testing.T) {
		l := released(t).lostStart("d", "2")
		l.bash("rel2", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
		l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
}

// status is a deploy_status call with input, answered out.
func (l *log) status(tool string, input map[string]string, out string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__deploy_status", Kind: event.ToolKindMCP,
		Input: raw(input)})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: event.ToolStatusOk, Output: out})
}

// A deploy_status call reads: a run of this session's it reports done stamps the step, a lost start is claimed from
// its list, and it is no start whatever its input names.
func TestDeployStatus(t *testing.T) {
	const listed = "prod app/web ghcr.io/o/app:2 version=2 running/healthy last deploy r1 done"
	start := func(l *log, out string) {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: "d", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
			Input: raw(map[string]string{"server": "prod", "project": "app", "service": "web", "version": "2"})})
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: "d", Status: event.ToolStatusError, Output: out})
	}
	t.Run("own run", func(t *testing.T) {
		l := released(t).deploy("d", event.ToolStatusOk, "deploy r1 running prod app/web\nstill running")
		l.status("q", map[string]string{"server": "prod", "id": "r1"}, "deploy r1 done prod app/web 1 -> 2")
		s := want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
		if s.At == nil || !s.At.Equal(l.at) {
			t.Fatalf("deploy at %v, want the status call's end %v", s.At, l.at)
		}
	})
	t.Run("lost start listed", func(t *testing.T) {
		l := released(t)
		start(l, "Flow does not answer (flowd_unreachable): it may be restarting, as when it deploys itself. The "+
			"deploy may still run: do not repeat it. Wait 45 s, then read it with deploy_status.")
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
		l.status("ls", map[string]string{}, listed)
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 0)
	})
	t.Run("nothing started", func(t *testing.T) {
		l := released(t)
		start(l, "Flow does not answer; nothing was started. Try again in a moment.")
		l.status("ls", map[string]string{}, listed)
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
	t.Run("naming a target", func(t *testing.T) {
		l := released(t)
		l.status("q", map[string]string{"server": "prod", "project": "app", "service": "web"},
			"deploy r9 done prod app/web 1 -> 2")
		if len(l.f.deployRuns) != 0 {
			t.Fatalf("runs %v, want none of this session's", l.f.deployRuns)
		}
		want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0)
	})
}

// start is a deploy call of service, for version when one is named, still running.
func (l *log) start(tool, service, version string) *log {
	in := map[string]string{"server": "prod", "project": "app", "service": service}
	if version != "" {
		in["version"] = version
	}
	return l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__deploy",
		Kind: event.ToolKindMCP, Input: raw(in)})
}

// answer ends a deploy call.
func (l *log) answer(tool string, st event.ToolStatus, out string) *log {
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: tool, Status: st, Output: out})
}

// list is a deploy call without arguments: the list of targets.
func (l *log) list(tool, out string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: tool, Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{})})
	return l.answer(tool, event.ToolStatusOk, out)
}

const (
	unreachable = "Flow does not answer (flowd_unreachable). Try again later."
	busy        = "conflict: a deploy of that compose project is running"
)

func wantDeployPending(t *testing.T, l *log) {
	t.Helper()
	if s := want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStatePending, 0); s.At != nil {
		t.Fatalf("pending deploy with a time %v", s.At)
	}
}

func wantDeployDone(t *testing.T, l *log, at time.Time) {
	t.Helper()
	if s := want(t, l.f.Steps(pushed), event.CourseStepIdDeploy, event.CourseStateDone, 1); s.At == nil || !s.At.Equal(at) {
		t.Fatalf("deploy done at %v, want %v", s.At, at)
	}
}

// wantShown holds Deploy to a target and its run's state.
func wantShown(t *testing.T, l *log, target string, state event.CourseDeployState) {
	t.Helper()
	if d := l.f.Deploy(); d == nil || d.Target != target || d.State != state || d.Server != "prod" {
		t.Fatalf("deploy %+v, want %s %s", d, target, state)
	}
}

func deploySpans(l *log) int {
	n := 0
	for _, s := range l.f.Spans() {
		if s.Step == event.CourseStepIdDeploy {
			n++
		}
	}
	return n
}

// Nine services deployed side by side: the step is done with the last answer, not the first.
func TestDeployParallelTargets(t *testing.T) {
	l := released(t)
	const n = 9
	service := func(i int) string { return fmt.Sprintf("s%d", i) }
	for i := range n {
		l.start("d"+service(i), service(i), "")
	}
	for i := range n {
		wantDeployPending(t, l)
		l.answer("d"+service(i), event.ToolStatusOk, fmt.Sprintf("deploy r%d done prod app/%s 1 -> 2", i, service(i)))
	}
	wantDeployDone(t, l, l.at)
	wantShown(t, l, "app/s8", event.CourseDeployStateDone)
	if got := deploySpans(l); got != n {
		t.Fatalf("%d passes, want one per run", got)
	}
}

// A failed target holds the step and is the one shown, until its next start is done.
func TestDeployFailedTargetHolds(t *testing.T) {
	l := released(t).start("a", "web", "").start("b", "api", "").start("c", "job", "")
	l.answer("a", event.ToolStatusOk, "deploy r1 failed prod app/web 1 -> ?\nerror: pull failed")
	l.answer("b", event.ToolStatusOk, "deploy r2 done prod app/api 1 -> 2")
	l.answer("c", event.ToolStatusOk, "deploy r3 running prod app/job")
	wantDeployPending(t, l)
	wantShown(t, l, "app/web", event.CourseDeployStateFailed)
	fails := l.f.deployFails
	l.start("a2", "web", "").answer("a2", event.ToolStatusOk, "deploy r4 done prod app/web 1 -> 2")
	wantDeployPending(t, l)
	wantShown(t, l, "app/job", event.CourseDeployStateRunning)
	l.query("q", "r1", "deploy r1 failed prod app/web 1 -> ?") // the target's older run
	wantShown(t, l, "app/job", event.CourseDeployStateRunning)
	l.query("q2", "r3", "deploy r3 done prod app/job 1 -> 2")
	wantDeployDone(t, l, l.at)
	if l.f.deployFails != fails {
		t.Fatalf("%d runs found failed, want %d: r1 counts once", l.f.deployFails, fails)
	}
}

// Each failed target is found healthy by itself: the step is done with the last of them, at the list that showed it.
func TestDeployFailedTargetsThenHealthy(t *testing.T) {
	const web = "prod app/web ghcr.io/o/web:2 version=2 running/healthy last deploy r1 failed"
	const api = "prod app/api ghcr.io/o/api:2 version=2 running/healthy last deploy r2 failed"
	failed := func(l *log) *log {
		l.start("a", "web", "2").start("b", "api", "2")
		return l.answer("a", event.ToolStatusOk, "deploy r1 failed prod app/web 1 -> ?").
			answer("b", event.ToolStatusOk, "deploy r2 failed prod app/api 1 -> ?")
	}
	t.Run("one after the other", func(t *testing.T) {
		l := failed(released(t))
		l.list("ls", web+"\n"+strings.Replace(api, "running/healthy", "running/unhealthy", 1))
		wantDeployPending(t, l)
		wantShown(t, l, "app/api", event.CourseDeployStateFailed)
		l.list("ls2", web+"\n"+api)
		at := l.at
		wantDeployDone(t, l, at)
		wantShown(t, l, "app/api", event.CourseDeployStateDone)
		l.query("q", "r1", "deploy r1 failed prod app/web 1 -> ?")
		wantDeployDone(t, l, at)
		if l.f.deployFails != 2 || deploySpans(l) != 2 {
			t.Fatalf("%d fails, %d passes, want 2 and 2", l.f.deployFails, deploySpans(l))
		}
	})
	t.Run("both in one list", func(t *testing.T) {
		l := failed(released(t)).list("ls", web+"\n"+api)
		wantDeployDone(t, l, l.at)
	})
	// A newer release by another session's run ends its own target's failed run only, each by what that one asked for.
	t.Run("newer releases", func(t *testing.T) {
		l := released(t).start("a", "web", "0.1.350").start("b", "api", "0.1.360")
		l.answer("a", event.ToolStatusOk, "deploy r1 failed prod app/web 0.1.349 -> ?")
		l.answer("b", event.ToolStatusOk, "deploy r2 failed prod app/api 0.1.349 -> ?")
		const web = "prod app/web ghcr.io/o/web:latest version=0.1.353 running/healthy last deploy r8 done\n"
		l.list("ls", web+"prod app/api ghcr.io/o/api:latest version=0.1.353 running/healthy last deploy r9 done")
		wantDeployPending(t, l)
		wantShown(t, l, "app/api", event.CourseDeployStateFailed)
		l.list("ls2", web+"prod app/api ghcr.io/o/api:latest version=0.1.361 running/healthy")
		wantDeployDone(t, l, l.at)
		wantShown(t, l, "app/api", event.CourseDeployStateDone)
		if d := l.f.Deploy(); d.Version != "0.1.361" {
			t.Fatalf("version %s, want the one the target runs", d.Version)
		}
	})
	// A list that also names a lost start's run tells a deploy of its turn: that turn's commits are the cycle's.
	for name, lost := range map[string]bool{"only healthy": false, "with a claimed run": true} {
		t.Run(name, func(t *testing.T) {
			l := failed(newShipLog(t))
			out := web + "\n" + api
			if lost {
				l.start("c", "job", "2").answer("c", event.ToolStatusError, unreachable)
				out += "\nprod app/job ghcr.io/o/job:2 version=2 running last deploy r3 done"
			}
			l.turn = "t2"
			l.list("ls", out)
			l.commit("c2")
			if kept := l.f.Deploy() != nil; kept != lost {
				t.Fatalf("deploy kept %v after new work, want %v", kept, lost)
			}
		})
	}
}

// A start answered running (its wait passed) is done with the query that reads its run done; asked again, the step
// keeps its time and its one pass.
func TestDeployRunningThenQueried(t *testing.T) {
	l := released(t).start("a", "web", "").answer("a", event.ToolStatusOk, "deploy r1 running prod app/web")
	wantDeployPending(t, l)
	l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
	at := l.at
	wantDeployDone(t, l, at)
	l.query("q2", "r1", "deploy r1 done prod app/web 1 -> 2")
	wantDeployDone(t, l, at)
	if n := deploySpans(l); n != 1 {
		t.Fatalf("%d passes, want 1", n)
	}
}

// A start's own answer, older than the query that read its run done meanwhile, does not make it run again.
func TestDeployLateRunningAnswer(t *testing.T) {
	l := released(t).start("a", "web", "").answer("a", event.ToolStatusOk, "deploy r1 running prod app/web")
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "q", Name: "mcp__flow__deploy", Kind: event.ToolKindMCP,
		Input: raw(map[string]string{"server": "prod", "id": "r1"})})
	l.query("q2", "r1", "deploy r1 done prod app/web 1 -> 2")
	at := l.at
	l.answer("q", event.ToolStatusOk, "deploy r1 running prod app/web")
	wantDeployDone(t, l, at)
}

// A further start takes a done step back while it is out: done again at its own done, or as it was when refused.
func TestDeployStartAfterDone(t *testing.T) {
	l := released(t).start("a", "web", "").answer("a", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
	l.start("b", "api", "")
	wantDeployPending(t, l)
	l.answer("b", event.ToolStatusOk, "deploy r2 done prod app/api 1 -> 2")
	at := l.at
	wantDeployDone(t, l, at)
	for _, st := range []event.ToolStatus{event.ToolStatusError, event.ToolStatusDenied} {
		l.start("c", "job", "")
		wantDeployPending(t, l)
		l.answer("c", st, busy)
		wantDeployDone(t, l, at)
	}
	wantShown(t, l, "app/api", event.CourseDeployStateDone)
	if n := deploySpans(l); n != 2 {
		t.Fatalf("%d passes, want 2: a refused start is none", n)
	}
}

// Every lost start holds the step until it has its run, from a query or the list of targets, or a later start of its
// target is answered.
func TestDeployLostStarts(t *testing.T) {
	two := func(t *testing.T) *log {
		l := released(t).start("a", "web", "2").start("b", "api", "2")
		return l.answer("a", event.ToolStatusError, unreachable).answer("b", event.ToolStatusError, unreachable)
	}
	t.Run("claimed", func(t *testing.T) {
		l := two(t)
		wantDeployPending(t, l)
		l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
		wantDeployPending(t, l)
		l.list("ls", "prod app/web ghcr.io/o/web:2 version=2 running last deploy r1 done\n"+
			"prod app/api ghcr.io/o/api:2 version=2 running last deploy r2 done")
		wantDeployDone(t, l, l.at)
		wantShown(t, l, "app/api", event.CourseDeployStateDone)
	})
	t.Run("claimed from one list", func(t *testing.T) {
		l := two(t).list("ls", "prod app/web ghcr.io/o/web:2 version=2 running last deploy r1 done\n"+
			"prod app/api ghcr.io/o/api:2 version=2 running last deploy r2 done")
		wantDeployDone(t, l, l.at)
	})
	t.Run("superseded", func(t *testing.T) {
		l := two(t).start("a2", "web", "2").answer("a2", event.ToolStatusOk, "deploy r3 done prod app/web 1 -> 2")
		wantDeployPending(t, l) // api's is still open
		l.start("b2", "api", "2").answer("b2", event.ToolStatusError, busy)
		wantDeployPending(t, l) // refused: the lost one may be what runs
		l.start("b3", "api", "2").answer("b3", event.ToolStatusOk, "deploy r4 done prod app/api 1 -> 2")
		wantDeployDone(t, l, l.at)
	})
	t.Run("lost twice, one run", func(t *testing.T) {
		l := released(t).lostStart("a", "2").lostStart("a2", "2")
		l.query("q", "r1", "deploy r1 done prod app/web 1 -> 2")
		wantDeployDone(t, l, l.at)
	})
	t.Run("after done", func(t *testing.T) {
		l := released(t).start("a", "web", "").answer("a", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
		l.lostStart("b", "3")
		wantDeployPending(t, l)
		l.query("q", "r2", "deploy r2 done prod app/web 2 -> 3")
		wantDeployDone(t, l, l.at)
	})
}

// A start interrupted, or still out when its turn ends, may have started a run: it holds the step until a new
// release.
func TestDeployInterruptedStart(t *testing.T) {
	for name, end := range map[string]func(l *log) *log{
		"interrupted": func(l *log) *log { return l.answer("b", event.ToolStatusInterrupted, "") },
		"turn ended":  func(l *log) *log { return l.turnEnded() },
	} {
		t.Run(name, func(t *testing.T) {
			l := released(t).start("b", "api", "")
			l.start("a", "web", "").answer("a", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
			end(l)
			wantDeployPending(t, l)
			if len(l.f.openStarts) != 1 || len(l.f.deploys) != 0 {
				t.Fatalf("open %+v, running %+v", l.f.openStarts, l.f.deploys)
			}
			l.bash("rel2", "gh workflow run Release -f bump=patch", event.ToolStatusOk)
			wantDeployPending(t, l)
			l.start("a2", "web", "").answer("a2", event.ToolStatusOk, "deploy r2 done prod app/web 2 -> 3")
			wantDeployDone(t, l, l.at)
		})
	}
}

// A new release or merge after some of the answers: the rest are for the one before.
func TestDeployPartlyAnsweredAcrossARelease(t *testing.T) {
	for name, cmd := range map[string]string{"release": "gh workflow run Release -f bump=patch",
		"merge": "gh pr merge 13 --rebase"} {
		t.Run(name, func(t *testing.T) {
			l := released(t).start("a", "web", "").start("b", "api", "").start("c", "job", "")
			l.answer("a", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
			l.answer("b", event.ToolStatusOk, "deploy r2 running prod app/api")
			l.bash("next", cmd, event.ToolStatusOk)
			wantDeployPending(t, l)
			l.answer("c", event.ToolStatusOk, "deploy r3 done prod app/job 1 -> 2")
			l.query("q", "r2", "deploy r2 done prod app/api 1 -> 2")
			wantDeployPending(t, l)
			if d := l.f.Deploy(); d != nil {
				t.Fatalf("deploy %+v kept", d)
			}
		})
	}
}

// The lists stay bounded, and forgetting a target never makes the step done.
func TestDeployListsBounded(t *testing.T) {
	l := released(t).start("f", "bad", "").answer("f", event.ToolStatusOk, "deploy rf failed prod app/bad 1 -> ?")
	for i := range maxDeploys + 5 {
		s := fmt.Sprintf("s%d", i)
		l.start("d"+s, s, "").answer("d"+s, event.ToolStatusOk, "deploy r"+s+" done prod app/"+s+" 1 -> 2")
		l.start("o"+s, "o"+s, "").answer("o"+s, event.ToolStatusInterrupted, "")
	}
	if len(l.f.deployTargets) != maxDeploys || len(l.f.openStarts) != maxDeploys {
		t.Fatalf("%d targets, %d open starts", len(l.f.deployTargets), len(l.f.openStarts))
	}
	wantShown(t, l, "app/bad", event.CourseDeployStateFailed)
}
