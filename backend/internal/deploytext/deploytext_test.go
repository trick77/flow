package deploytext

import (
	"reflect"
	"testing"
)

// What the server writes the course reads back, but for an empty id, image or version, which reads "?".
func TestRoundTrip(t *testing.T) {
	for name, r := range map[string]Run{
		"done":           {ID: "r1", State: "done", Server: "prod", Project: "app", Service: "web", Before: "1", After: "2"},
		"failed":         {ID: "r1", State: "failed", Server: "prod", Project: "app", Service: "web", Before: "1", After: "?"},
		"running":        {ID: "r1", State: "running", Server: "prod", Project: "app", Service: "web"},
		"before unknown": {ID: "r1", State: "done", Server: "prod", Project: "app", Service: "web", Before: "?", After: "2"},
		"spaced server":  {ID: "r1", State: "done", Server: "my own server", Project: "app", Service: "web", Before: "1", After: "2"},
		"nothing known":  {ID: "?", State: "running", Server: "prod"},
	} {
		if got, ok := ParseRun(FormatRun(r)); !ok || got != r {
			t.Errorf("run, %s: %q read %+v, %v; want %+v", name, FormatRun(r), got, ok, r)
		}
	}
	unknown := Run{State: "done", Server: "prod", Project: "app", Service: "web", After: "2"}
	want := Run{ID: "?", State: "done", Server: "prod", Project: "app", Service: "web", Before: "?", After: "2"}
	if got, ok := ParseRun(FormatRun(unknown)); !ok || got != want {
		t.Errorf("run, empty id and version read %+v, %v", got, ok)
	}

	for _, server := range []string{"prod", "my own server"} {
		for _, version := range []string{"1.2.3", "?"} {
			for _, st := range [][2]string{{"running", "healthy"}, {"running", "unhealthy"}, {"running", ""},
				{"exited", ""}, {"rolled back", ""}, {"", ""}} {
				for _, reason := range []string{"-", "", "self", "no_label", "not_running", "outside_stacks", "no version label"} {
					for _, last := range []*LastRun{nil, {"r1", "done"}, {"r1", "failed"}, {"r1", "rolled back"}, {"?", ""}} {
						in := Target{Server: server, Project: "app", Service: "web", Image: "ghcr.io/o/app:1@sha256:ab",
							Version: version, State: st[0], Health: st[1], Deployable: reason == "-", LastRun: last}
						if !in.Deployable {
							in.Reason = reason
						}
						l := FormatTarget(in)
						if got, ok := ParseTarget(l); !ok || !reflect.DeepEqual(got, in) {
							t.Errorf("target %q read %+v, %v; want %+v", l, got, ok, in)
						}
						got, ok := ParseRanTarget(l)
						if want := last != nil && last.State != ""; ok != want || ok && !reflect.DeepEqual(got, in) {
							t.Errorf("ran target %q read %+v, %v; want %v", l, got, ok, want)
						}
						got, ok = ParseHealthyTarget(l)
						if want := st[1] == "healthy" && in.Deployable; ok != want || ok && !reflect.DeepEqual(got, in) {
							t.Errorf("healthy target %q read %+v, %v; want %v", l, got, ok, want)
						}
						if want := reason != "self" && reason != "no_label" &&
							(reason != "not_running" || last != nil); Labelled(l) != want {
							t.Errorf("%q labelled %v, want %v", l, !want, want)
						}
					}
				}
			}
		}
	}
}

// The lines as Flow has always written them. Never change one to make this pass: session hosts outlive a Flow update
// and read old logs anew, so the format is only ever extended, never reworded.
func TestGolden(t *testing.T) {
	for line, r := range map[string]Run{
		"deploy d1 done edge app/web 1.2.2 -> 1.2.3": {ID: "d1", State: "done", Server: "edge", Project: "app",
			Service: "web", Before: "1.2.2", After: "1.2.3"},
		"deploy d1 done edge app/web": {ID: "d1", State: "done", Server: "edge", Project: "app", Service: "web"},
		"deploy d1 done edge app/web ? -> 1.2.3": {ID: "d1", State: "done", Server: "edge", Project: "app",
			Service: "web", Before: "?", After: "1.2.3"},
		"deploy d2 running edge app/web 1.2.2 -> ?": {ID: "d2", State: "running", Server: "edge", Project: "app",
			Service: "web", Before: "1.2.2", After: "?"},
		"deploy d3 failed edge app/web": {ID: "d3", State: "failed", Server: "edge", Project: "app", Service: "web"},
		"deploy d_5 done edge app/web 1.2_beta -> 2_0": {ID: "d_5", State: "done", Server: "edge", Project: "app",
			Service: "web", Before: "1.2_beta", After: "2_0"},
		"deploy ? done edge app/web":       {ID: "?", State: "done", Server: "edge", Project: "app", Service: "web"},
		"deploy r1 done my server app/web": {ID: "r1", State: "done", Server: "my server", Project: "app", Service: "web"},
	} {
		if got := FormatRun(r); got != line {
			t.Errorf("wrote %q, want %q", got, line)
		}
		if got, ok := ParseRun(line); !ok || got != r {
			t.Errorf("%q read %+v, %v", line, got, ok)
		}
	}
	// An agent's whitespace never splits a field the course reads.
	spaced := Run{ID: "d 5", State: "done", Server: "edge", Project: "app", Service: "web", Before: "1.2 beta",
		After: " 2\t0 "}
	if got := FormatRun(spaced); got != "deploy d_5 done edge app/web 1.2_beta -> 2_0" {
		t.Errorf("wrote %q", got)
	}

	for line, tg := range map[string]Target{
		"edge app/web ghcr.io/o/app:1.2.2 version=1.2.2 running/healthy last deploy d1 done": {Server: "edge",
			Project: "app", Service: "web", Image: "ghcr.io/o/app:1.2.2", Version: "1.2.2", State: "running",
			Health: "healthy", Deployable: true, LastRun: &LastRun{"d1", "done"}},
		"edge app/worker ghcr.io/o/app:latest version=? exited not deployable: no version label": {Server: "edge",
			Project: "app", Service: "worker", Image: "ghcr.io/o/app:latest", Version: "?", State: "exited",
			Reason: "no version label"},
		"prod app/web ghcr.io/o/app:1 version=1 running": {Server: "prod", Project: "app", Service: "web",
			Image: "ghcr.io/o/app:1", Version: "1", State: "running", Deployable: true},
		"prod app/agent ghcr.io/o/app-agent:1 version=1 running not deployable: self last deploy r1 done": {
			Server: "prod", Project: "app", Service: "agent", Image: "ghcr.io/o/app-agent:1", Version: "1",
			State: "running", Reason: "self", LastRun: &LastRun{"r1", "done"}},
		"prod app/web ghcr.io/o/app:1 version=1 exited not deployable: not_running last deploy r1 failed": {
			Server: "prod", Project: "app", Service: "web", Image: "ghcr.io/o/app:1", Version: "1", State: "exited",
			Reason: "not_running", LastRun: &LastRun{"r1", "failed"}},
		"prod app/web ghcr.io/o/app:latest version=2 running/unhealthy last deploy r1 failed": {Server: "prod",
			Project: "app", Service: "web", Image: "ghcr.io/o/app:latest", Version: "2", State: "running",
			Health: "unhealthy", Deployable: true, LastRun: &LastRun{"r1", "failed"}},
		"prod app/web ghcr.io/o/app:2 version=2 rolled back last deploy r0 rolled back": {Server: "prod",
			Project: "app", Service: "web", Image: "ghcr.io/o/app:2", Version: "2", State: "rolled back",
			Deployable: true, LastRun: &LastRun{"r0", "rolled back"}},
	} {
		if got := FormatTarget(tg); got != line {
			t.Errorf("wrote %q, want %q", got, line)
		}
		if got, ok := ParseTarget(line + "\r\n"); !ok || !reflect.DeepEqual(got, tg) {
			t.Errorf("%q read %+v, %v", line, got, ok)
		}
	}

	for _, line := range []string{"edge: unreachable", "no target of this project runs on a deploy server", "",
		"deploy r1 queued prod app/web", " deploy r1 done prod app/web", "deploy r1 done prod app/web 1 -> 2"} {
		if got, ok := ParseTarget(line); ok {
			t.Errorf("%q read as the target %+v", line, got)
		}
	}
	for _, line := range []string{"edge: unreachable", "deploy r1 queued prod app/web", " deploy r1 done prod app/web",
		"prod app/web ghcr.io/o/app:1.2.0 version=1.2.0 running/healthy last deploy r1 done"} {
		if got, ok := ParseRun(line); ok {
			t.Errorf("%q read as the run %+v", line, got)
		}
	}
}
