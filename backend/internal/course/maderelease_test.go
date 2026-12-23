package course

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

const flowTargets = "prod flow/flow ghcr.io/trick77/flow:latest version=0.1.348 running/healthy last deploy r0 done\n" +
	"prod flow/agent ghcr.io/trick77/flow-agent:1@sha256:ab version=0.1.348 running/healthy\n" +
	"prod base/kit ghcr.io/trick77/ship:latest version=0.1.350 running/healthy\n" +
	"staging: unreachable"

func (l *log) targets(out string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "ls", Name: toolDeployStatus, Kind: event.ToolKindMCP,
		Input: raw(map[string]string{})})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: "ls", Status: event.ToolStatusOk, Output: out})
}

func (l *log) wantOwn(t *testing.T, server, project, service string, runs ...string) {
	t.Helper()
	var got []string
	for _, r := range l.f.OwnReleases(server, project, service) {
		got = append(got, r.Run)
	}
	if !slices.Equal(got, runs) {
		t.Fatalf("OwnReleases(%s, %s, %s) = %q, want %q", server, project, service, got, runs)
	}
}

// A release the session dispatched is one for the targets that run its repository's images, once a list named them.
func TestOwnReleases_boundToTheTargetsImage(t *testing.T) {
	l, _ := shipped(t)
	l.wantOwn(t, "prod", "flow", "flow") // no list yet: nobody knows what runs there
	l.targets(flowTargets)
	l.wantOwn(t, "prod", "flow", "flow", shipRun)
	l.wantOwn(t, "prod", "flow", "agent") // may be a repository flow-agent's
	l.wantOwn(t, "prod", "base", "kit")   // another repository's image
	l.wantOwn(t, "staging", "flow", "flow")
	// A run's answer is no list and takes none away.
	l.query("q", "r1", "deploy r1 done prod flow/flow 0.1.348 -> 0.1.350")
	l.wantOwn(t, "prod", "flow", "flow", shipRun)

	// A later merge is not in it.
	l.bashIn("m2", "gh pr merge 395 --rebase", "/w/s/flow", event.ToolStatusOk)
	l.wantOwn(t, "prod", "flow", "flow")
}

// The incident: the command dispatched the release and watched its run, and the host found a tag meanwhile.
func TestOwnReleases_aTagFoundWhileTheCommandRuns(t *testing.T) {
	l, _ := shipped(t)
	l.targets(flowTargets).bashIn("m2", "gh pr merge 395 --rebase", "/w/s/flow", event.ToolStatusOk)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "rel2", Name: "Bash", Kind: event.ToolKindBash,
		Command: "gh workflow run Release -f bump=patch && sleep 8 && gh run watch 49896423847 --exit-status"})
	l.add(event.KindCoursePinned, event.CoursePinned{Repo: "trick77/flow", Commit: "e716b346"})
	l.add(event.KindCourseTagged, event.CourseTagged{Repo: "trick77/flow", Tag: "0.1.350"})
	l.wantOwn(t, "prod", "flow", "flow") // by its tag alone it is anybody's
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "rel2", Status: event.ToolStatusOk, Cwd: "/w/s/flow",
		Output: shipRun + "\nexit 0\n"})
	l.wantOwn(t, "prod", "flow", "flow", shipRun)
}

// A release command that dispatched nothing has no run of its own, whatever run it printed.
func TestOwnReleases_onlyDispatchedRuns(t *testing.T) {
	l, _ := shipped(t)
	l.targets(flowTargets)
	l.bashOut("rel2", "gh release create v1.2.3 --generate-notes 2>&1 | tail -3", "/w/s/flow", shipRun+"9\n")
	l.wantOwn(t, "prod", "flow", "flow")
}

// The run is the session's only when the output can mean no other: a list may end with another session's run.
func TestOnlyRun(t *testing.T) {
	const cmd = "gh workflow run Release -f bump=patch"
	for _, c := range []struct {
		cmd, out string
		want     bool
	}{
		{cmd, shipRun + "\n", true},
		{cmd + " && gh run watch 1", shipRun + "\n" + shipRun + "\nexit 0\n", true},
		{cmd + " && gh run list --json url", shipRun + "\n" + shipRun + "9\n", false},
		{cmd + " >/dev/null; gh workflow run CI", shipRun + "\n", false},
		{cmd, "", false},
	} {
		if got := onlyRun(c.cmd, c.out); got != c.want {
			t.Errorf("onlyRun(%q, %q) = %v", c.cmd, c.out, got)
		}
	}
}

func TestPublishedFrom(t *testing.T) {
	for image, want := range map[string]bool{
		"ghcr.io/trick77/flow":                    true,
		"ghcr.io/Trick77/Flow:1.2@sha256:ab":      true,
		"ghcr.io/trick77/flow-agent:1":            false,
		"ghcr.io/trick77/flowers:1":               false,
		"ghcr.io/other/flow:1":                    false,
		"docker.io/trick77/flow:1":                false,
		"localhost:5000/ghcr.io/trick77/flow":     false,
		"sha256:0123456789abcdef0123456789abcdef": false,
		"?": false,
	} {
		if got := publishedFrom(image, "trick77/flow"); got != want {
			t.Errorf("publishedFrom(%q) = %v", image, got)
		}
	}
}
