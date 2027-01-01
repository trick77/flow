package host

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/turnfacts"
	"github.com/trick77/ship/kit/waittest"
)

func TestDeployAsks(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(*Spec)
		want bool
	}{
		"an owner's session":     {func(*Spec) {}, true},
		"an orchestrator":        {func(s *Spec) { s.Session.Role = claude.RoleOrchestrator }, true},
		"no deploy server":       {func(s *Spec) { s.Session.Deploy = false }, false},
		"a spec session":         {func(s *Spec) { s.Session.Spec = true }, false},
		"a started session":      {func(s *Spec) { s.Session.ParentID = "p" }, false},
		"a replay":               {func(s *Spec) { s.Session.Replay = true }, false},
		"a spec by orchestrator": {func(s *Spec) { s.Session.Role, s.Session.Spec = claude.RoleOrchestrator, true }, false},
	} {
		s := spec()
		s.Session.Replay, s.Session.Deploy = false, true
		c.edit(&s)
		if got := deployAsks(s); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// A deploy is of the session's own release only while GitHub says its run succeeded and origin has the version's tag
// on the commit that run was of. A tag alone proves nothing: it may be there before the image, or be another's.
func TestDeployCheck(t *testing.T) {
	const run = "https://github.com/trick77/toolkit/actions/runs/7"
	s := spec()
	s.Session.Replay, s.Session.ProjectID = false, "p1"
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Ahead: 1})
	repos := newFakeRepos()
	repos.tip = "m1"
	repos.runs = map[string]turnfacts.Run{run: {Attempt: 1, Head: "m1"}}
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
		Push: g.read, Repos: repos})
	r.waitKind(event.KindCourseUpdated, 1)
	call := func(id, name, cmd, out string) {
		kind := event.ToolKindBash
		if name != "Bash" {
			kind = event.ToolKindMCP
		}
		f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: name, Kind: kind, Command: cmd})
		f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk, Output: out})
	}
	check := func(what, service, version string, want bool) {
		t.Helper()
		d := hostproto.DeployCheck{Server: "prod", Project: "app", Service: service, Version: version}
		if got := r.h.DeployCheck(t.Context(), d); got != want {
			t.Fatalf("%s: %v, want %v", what, got, want)
		}
	}
	origin := func(run1 turnfacts.Run, tags ...turnfacts.Tag) {
		repos.set(func(r *fakeRepos) { r.runs, r.tags = map[string]turnfacts.Run{run: run1}, tags })
	}
	call("m", "Bash", "gh pr merge 12 --rebase", "")
	call("ls", "mcp__flow__deploy_status", "", "prod app/web ghcr.io/trick77/toolkit:latest version=1.2.2 running/healthy\n"+
		"prod app/db docker.io/library/postgres:17 version=17 running/healthy")
	r.waitKind(event.KindToolFinished, 2)
	tag := turnfacts.Tag{Name: "v1.2.3", SHA: "m1"}
	done := turnfacts.Run{Attempt: 1, Ended: true, Conclusion: "success", Head: "m1"}
	origin(done, tag)
	check("no release of the session's", "web", "1.2.3", false)

	call("rel", "Bash", "gh workflow run Release -f bump=patch", run+"\n")
	r.waitKind(event.KindToolFinished, 3)
	waittest.For(t, "the session's own release", func() bool {
		return r.h.DeployCheck(t.Context(), hostproto.DeployCheck{Server: "prod", Project: "app", Service: "web",
			Version: "1.2.3"})
	})
	check("with its v", "web", "v1.2.3", true)
	check("another service's image", "db", "1.2.3", false)
	check("another version", "web", "1.2.4", false)
	check("no version", "web", "", false)

	origin(turnfacts.Run{Attempt: 1, Head: "m1"}, tag)
	check("tagged, the run still builds", "web", "1.2.3", false)
	origin(turnfacts.Run{Attempt: 1, Ended: true, Conclusion: "failure", Head: "m1"}, tag)
	check("tagged, the run failed", "web", "1.2.3", false)
	origin(done, tag, turnfacts.Tag{Name: "v1.2.4", SHA: "m2"})
	check("another session's later release", "web", "1.2.4", false)
	check("the session's beside it", "web", "1.2.3", true)
	origin(done, tag, turnfacts.Tag{Name: "v1.3.0", SHA: "m1"})
	check("another session's release of the same commit", "web", "1.3.0", false)
	check("which of the two is the session's, nobody can tell", "web", "1.2.3", false)

	origin(done, tag)
	repos.set(func(r *fakeRepos) { r.runErr = errors.New("github away") })
	check("the run unreadable", "web", "1.2.3", false)
	repos.set(func(r *fakeRepos) { r.runErr, r.tagsErr = nil, errors.New("origin away") })
	check("the tags unreadable", "web", "1.2.3", false)
	repos.set(func(r *fakeRepos) { r.tagsErr = nil })
	check("both readable again", "web", "1.2.3", true)
}
