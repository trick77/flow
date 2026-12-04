package sandboxes

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandbox/sandboxfake"
)

// perSandbox dials one fake flowd per sandbox, so each keeps the set pushed to it.
type perSandbox struct {
	mu    sync.Mutex
	rt    *sandboxfake.Runtime
	rel   string
	fakes map[string]*flowdfake.Fake
}

func (d *perSandbox) Dial(e flowdproto.Endpoint) flowdproto.API {
	return reachable{Fake: d.fake(e.Sandbox), rt: d.rt, name: e.Sandbox}
}

func (d *perSandbox) fake(name string) *flowdfake.Fake {
	d.mu.Lock()
	defer d.mu.Unlock()
	f, ok := d.fakes[name]
	if !ok {
		f = flowdfake.New(name)
		f.SetRelease(d.rel)
		d.fakes[name] = f
	}
	return f
}

const pid3 = "01a21998-5a4f-7828-81be-b679dbb3324f"

// Every set pushed carries all projects with their repositories, the sandbox's own project marked current.
func TestPushEnv_projects(t *testing.T) {
	r := newRig(t)
	r.secondProject(t)
	if err := r.ps.Create(t.Context(), projects.Project{ID: pid3, Name: "empty"}, nil); err != nil {
		t.Fatal(err)
	}
	d := &perSandbox{rt: r.rt, rel: r.release(t), fakes: map[string]*flowdfake.Fake{}}
	r.m.Dialer = d
	ctx := t.Context()
	var mu sync.Mutex
	rev := int64(0)
	r.m.Env = func(context.Context) (flowdproto.Env, error) {
		mu.Lock()
		defer mu.Unlock()
		rev++
		return flowdproto.Env{Revision: rev, ClaudeOAuthToken: "fake-token"}, nil
	}
	if _, err := r.m.Ensure(ctx, pid); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Ensure(ctx, pid2); err != nil {
		t.Fatal(err)
	}
	envOf := func(projectID string) flowdproto.Env {
		t.Helper()
		sb, err := r.m.Store.ByProject(ctx, projectID)
		if err != nil {
			t.Fatal(err)
		}
		return d.fake(sb.Instance).Env()
	}
	check := func(projectID string) {
		t.Helper()
		e := envOf(projectID)
		if e.ClaudeOAuthToken != "fake-token" {
			t.Errorf("%s: credentials dropped from the set", projectID)
		}
		want := map[string][]flowdproto.RepoRef{
			pid:  {{FullName: "trick77/toolkit", DefaultBranch: "master"}},
			pid2: {{FullName: "trick77/ship", DefaultBranch: "master"}},
			pid3: {},
		}
		if len(e.Projects) != len(want) {
			t.Fatalf("%s: %d projects pushed, want %d", projectID, len(e.Projects), len(want))
		}
		for _, p := range e.Projects {
			if p.Current != (p.ID == projectID) {
				t.Errorf("%s: project %s current %v", projectID, p.ID, p.Current)
			}
			if p.Repos == nil {
				t.Errorf("%s: project %s repos nil", projectID, p.ID)
			}
			w, ok := want[p.ID]
			if !ok || len(p.Repos) != len(w) {
				t.Errorf("%s: project %s repos %+v, want %+v", projectID, p.ID, p.Repos, w)
				continue
			}
			for i := range w {
				if p.Repos[i] != w[i] {
					t.Errorf("%s: project %s repo %d %+v, want %+v", projectID, p.ID, i, p.Repos[i], w[i])
				}
			}
		}
	}
	// Bring-up.
	check(pid)
	check(pid2)

	before := map[string]int64{}
	for _, id := range []string{pid, pid2} {
		before[id] = envOf(id).Revision
	}
	r.m.PushEnv(ctx)
	for _, id := range []string{pid, pid2} {
		if envOf(id).Revision <= before[id] {
			t.Errorf("%s: no set pushed by PushEnv", id)
		}
		check(id)
	}
}

// failingList is a projects store whose list cannot be read.
type failingList struct{ projects.Store }

func (failingList) List(context.Context) ([]projects.Project, error) {
	return nil, errors.New("table locked")
}

// envRig is a rig whose pushed set carries a credential, every push a newer revision.
func envRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t)
	var mu sync.Mutex
	rev := int64(0)
	r.m.Env = func(context.Context) (flowdproto.Env, error) {
		mu.Lock()
		defer mu.Unlock()
		rev++
		return flowdproto.Env{Revision: rev, ClaudeOAuthToken: "fake-token"}, nil
	}
	return r
}

// A project list that cannot be read never fails a bring-up: the set goes out without one.
func TestPushEnv_projectsUnreadable(t *testing.T) {
	r := envRig(t)
	r.m.Projects = failingList{r.ps}
	if _, err := r.m.Ensure(t.Context(), pid); err != nil {
		t.Fatalf("bring-up failed on the project list: %v", err)
	}
	e := r.d.fake.Env()
	if e.ClaudeOAuthToken != "fake-token" {
		t.Error("credentials not pushed")
	}
	if e.Projects != nil {
		t.Errorf("projects %+v pushed, want none", e.Projects)
	}
}

// An unknown project (projectOf's fallback) gets the set without a list, never one marking no project current.
func TestPushEnv_unknownProject(t *testing.T) {
	r := envRig(t)
	f := flowdfake.New("sb")
	if err := r.m.pushEnv(t.Context(), f, ""); err != nil {
		t.Fatal(err)
	}
	e := f.Env()
	if e.ClaudeOAuthToken != "fake-token" {
		t.Error("credentials not pushed")
	}
	if e.Projects != nil {
		t.Errorf("projects %+v pushed, want none", e.Projects)
	}
}

// PushProjects pushes only a changed list: a rename does, an unchanged list and a colour change do not.
func TestPushProjects(t *testing.T) {
	r := envRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx, pid); err != nil {
		t.Fatal(err)
	}
	pushes := r.d.fake.EnvPushes()
	step := func(what string, want bool) {
		t.Helper()
		r.m.PushProjects(ctx)
		n := r.d.fake.EnvPushes()
		if got := n > pushes; got != want {
			t.Errorf("%s: pushed %v, want %v", what, got, want)
		}
		pushes = n
	}
	step("first call", true)
	step("unchanged list", false)
	name, color := "renamed", "teal"
	if err := r.ps.Update(ctx, pid, projects.Patch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	step("rename", true)
	if got := r.d.fake.Env().Projects; len(got) != 1 || got[0].Name != name || !got[0].Current {
		t.Errorf("pushed projects %+v", got)
	}
	step("same list again", false)
	if err := r.ps.Update(ctx, pid, projects.Patch{Color: &color}); err != nil {
		t.Fatal(err)
	}
	step("colour change", false)
}

// Two changes in quick succession: the second call waits for the first's push and ends with its newer list
// recorded, so a later identical call pushes nothing and the sandbox holds the newer list.
func TestPushProjects_concurrent(t *testing.T) {
	r := envRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx, pid); err != nil {
		t.Fatal(err)
	}
	inner := r.m.Env
	entered, gate := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.m.Env = func(ctx context.Context) (flowdproto.Env, error) {
		once.Do(func() { close(entered) })
		<-gate
		return inner(ctx)
	}
	first := make(chan struct{})
	go func() {
		defer close(first)
		r.m.PushProjects(ctx)
	}()
	<-entered // the first call is inside its push, its list read
	name := "renamed"
	if err := r.ps.Update(ctx, pid, projects.Patch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	second := make(chan struct{})
	go func() {
		defer close(second)
		r.m.PushProjects(ctx)
	}()
	close(gate)
	<-first
	<-second
	r.m.pushMu.Lock()
	got := r.m.pushedProjects
	r.m.pushMu.Unlock()
	if len(got) != 1 || got[0].Name != name {
		t.Errorf("recorded %+v, want the renamed list", got)
	}
	if e := r.d.fake.Env().Projects; len(e) != 1 || e[0].Name != name {
		t.Errorf("sandbox holds %+v, want the renamed list", e)
	}
	pushes := r.d.fake.EnvPushes()
	r.m.PushProjects(ctx)
	if n := r.d.fake.EnvPushes(); n != pushes {
		t.Errorf("an unchanged list pushed again (%d pushes, want %d)", n, pushes)
	}
}
