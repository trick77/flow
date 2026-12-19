package sandboxes

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/projects"
)

// Every set pushed carries all projects with their repositories, none marked current.
func TestPushEnv_projects(t *testing.T) {
	r := envRig(t)
	r.secondProject(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	e := r.d.fake.Env()
	if e.ClaudeOAuthToken != "fake-token" {
		t.Error("credentials dropped from the set")
	}
	want := map[string]flowdproto.RepoRef{
		pid:  {FullName: "trick77/toolkit", DefaultBranch: "master"},
		pid2: {FullName: "trick77/ship", DefaultBranch: "master"},
	}
	if len(e.Projects) != len(want) {
		t.Fatalf("%d projects pushed, want %d", len(e.Projects), len(want))
	}
	for _, p := range e.Projects {
		if p.Current || len(p.Repos) != 1 || p.Repos[0] != want[p.ID] {
			t.Errorf("project %+v", p)
		}
	}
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

// PushProjects pushes only a changed list: a rename does, an unchanged list and a colour change do not. The last
// project deleted pushes an empty list, sent as [] so flowd empties its file.
func TestPushProjects(t *testing.T) {
	r := envRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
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
	if err := r.ps.Update(ctx, pid, projects.Patch{Color: &color}); err != nil {
		t.Fatal(err)
	}
	step("colour change", false)
	if err := r.ps.Delete(ctx, pid); err != nil {
		t.Fatal(err)
	}
	step("last project deleted", true)
	b, err := json.Marshal(r.d.fake.Env())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"projects":[]`) {
		t.Errorf("empty list not on the wire: %s", b)
	}
}

// A list whose push failed is pushed again by the next call; with the sandbox not warm nothing is owed, its next
// bring-up pushes.
func TestPushProjects_failedPushIsOwed(t *testing.T) {
	r := envRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	env, fail := r.m.Env, true
	r.m.Env = func(ctx context.Context) (flowdproto.Env, error) {
		if fail {
			return flowdproto.Env{}, errors.New("database is locked")
		}
		return env(ctx)
	}
	pushes := r.d.fake.EnvPushes()
	r.m.PushProjects(ctx)
	if r.m.pushedProjects != nil || r.d.fake.EnvPushes() != pushes {
		t.Fatalf("a failed push recorded %+v", r.m.pushedProjects)
	}
	fail = false
	r.m.PushProjects(ctx)
	if n := r.d.fake.EnvPushes(); n != pushes+1 {
		t.Errorf("%d pushes after the failed one, want 1", n-pushes)
	}

	cold := envRig(t)
	cold.m.PushProjects(ctx)
	if cold.m.pushedProjects == nil {
		t.Error("the list counts as owed though no sandbox runs")
	}
}

// Every set pushed carries a copy of the egress and preview settings the manager holds; none while they are off.
func TestPushEnv_egressAndPreview(t *testing.T) {
	r := envRig(t)
	f := flowdfake.New()
	if err := r.m.pushEnv(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	if e := f.Env(); e.Egress != nil || e.Preview != nil {
		t.Errorf("off: pushed %+v %+v", e.Egress, e.Preview)
	}
	r.m.Egress = &flowdproto.Egress{Proxy: "172.30.1.2:3128", Address: "172.30.128.1"}
	r.m.Preview = &flowdproto.Preview{Scheme: "https", Domain: "preview.example.com"}
	if err := r.m.pushEnv(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	e := f.Env()
	if e.Egress == nil || *e.Egress != *r.m.Egress || e.Egress == r.m.Egress {
		t.Errorf("egress %+v, want a copy of %+v", e.Egress, r.m.Egress)
	}
	if e.Preview == nil || *e.Preview != *r.m.Preview || e.Preview == r.m.Preview {
		t.Errorf("preview %+v, want a copy of %+v", e.Preview, r.m.Preview)
	}
}
