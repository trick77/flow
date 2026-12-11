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

const pid3 = "01a21998-5a4f-7828-81be-b679dbb3324f"

// Every set pushed carries all projects with their repositories, none marked current.
func TestPushEnv_projects(t *testing.T) {
	r := envRig(t)
	r.secondProject(t)
	if err := r.ps.Create(t.Context(), projects.Project{ID: pid3, Name: "empty"}, nil); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	check := func(what string) {
		t.Helper()
		e := r.d.fake.Env()
		if e.ClaudeOAuthToken != "fake-token" {
			t.Errorf("%s: credentials dropped from the set", what)
		}
		want := map[string][]flowdproto.RepoRef{
			pid:  {{FullName: "trick77/toolkit", DefaultBranch: "master"}},
			pid2: {{FullName: "trick77/ship", DefaultBranch: "master"}},
			pid3: {},
		}
		if len(e.Projects) != len(want) {
			t.Fatalf("%s: %d projects pushed, want %d", what, len(e.Projects), len(want))
		}
		for _, p := range e.Projects {
			if p.Current {
				t.Errorf("%s: project %s marked current", what, p.ID)
			}
			if p.Repos == nil {
				t.Errorf("%s: project %s repos nil", what, p.ID)
			}
			w, ok := want[p.ID]
			if !ok || len(p.Repos) != len(w) {
				t.Errorf("%s: project %s repos %+v, want %+v", what, p.ID, p.Repos, w)
				continue
			}
			for i := range w {
				if p.Repos[i] != w[i] {
					t.Errorf("%s: project %s repo %d %+v, want %+v", what, p.ID, i, p.Repos[i], w[i])
				}
			}
		}
	}
	check("bring-up")
	before := r.d.fake.Env().Revision
	r.m.PushEnv(ctx)
	if r.d.fake.Env().Revision <= before {
		t.Error("no set pushed by PushEnv")
	}
	check("PushEnv")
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

// A project list that cannot be read never fails a push: the set goes out without one. A bring-up needs the list
// for the checkouts, so it fails, and says why.
func TestPushEnv_projectsUnreadable(t *testing.T) {
	r := envRig(t)
	r.m.Projects = failingList{r.ps}
	f := flowdfake.New()
	if err := r.m.pushEnv(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	e := f.Env()
	if e.ClaudeOAuthToken != "fake-token" {
		t.Error("credentials not pushed")
	}
	if e.Projects != nil {
		t.Errorf("projects %+v pushed, want none", e.Projects)
	}
	if _, err := r.m.Ensure(t.Context()); err == nil || !strings.Contains(err.Error(), "table locked") {
		t.Errorf("bring-up without the project list: %v", err)
	}
	if e := r.d.fake.Env(); e.ClaudeOAuthToken != "fake-token" || e.Projects != nil {
		t.Errorf("set pushed before the failure %+v", e)
	}
}

// PushProjects pushes only a changed list: a rename does, an unchanged list and a colour change do not.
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
	if got := r.d.fake.Env().Projects; len(got) != 1 || got[0].Name != name || got[0].Current {
		t.Errorf("pushed projects %+v", got)
	}
	step("same list again", false)
	if err := r.ps.Update(ctx, pid, projects.Patch{Color: &color}); err != nil {
		t.Fatal(err)
	}
	step("colour change", false)
	// The merge guard reaches the hosts through the list.
	off := false
	if err := r.ps.Update(ctx, pid, projects.Patch{MergeGuard: &off}); err != nil {
		t.Fatal(err)
	}
	step("merge guard off", true)
	if got := r.d.fake.Env().Projects; len(got) != 1 || !got[0].MergeGuardOff {
		t.Errorf("pushed projects %+v", got)
	}
	// A new project changes the list.
	r.secondProject(t)
	step("new project", true)
}

// The last project deleted: the push carries an empty list, sent as [] so flowd empties its file; a set without a
// list leaves the key out.
func TestPushProjects_noProjectLeft(t *testing.T) {
	r := envRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	r.m.PushProjects(ctx)
	if err := r.ps.Delete(ctx, pid); err != nil {
		t.Fatal(err)
	}
	pushes := r.d.fake.EnvPushes()
	r.m.PushProjects(ctx)
	if r.d.fake.EnvPushes() <= pushes {
		t.Fatal("deleting the last project pushed nothing")
	}
	e := r.d.fake.Env()
	if e.Projects == nil || len(e.Projects) != 0 {
		t.Fatalf("pushed projects %#v, want an empty non-nil list", e.Projects)
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"projects":[]`) {
		t.Errorf("empty list not on the wire: %s", b)
	}
	e.Projects = nil
	if b, err = json.Marshal(e); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"projects"`) {
		t.Errorf("a set without a list carries one: %s", b)
	}
}

// Two changes in quick succession: the second call waits for the first's push and ends with its newer list
// recorded, so a later identical call pushes nothing and the sandbox holds the newer list.
func TestPushProjects_concurrent(t *testing.T) {
	r := envRig(t)
	ctx := t.Context()
	if _, err := r.m.Ensure(ctx); err != nil {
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

// Every set pushed carries the egress setting while the switch is on, a copy; none while it is off.
func TestPushEnv_egress(t *testing.T) {
	r := envRig(t)
	f := flowdfake.New()
	if err := r.m.pushEnv(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	if e := f.Env(); e.Egress != nil {
		t.Errorf("egress off: pushed %+v", e.Egress)
	}
	r.m.Egress = &flowdproto.Egress{Proxy: "172.30.1.2:3128", Address: "172.30.128.1"}
	if err := r.m.pushEnv(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	e := f.Env()
	if e.Egress == nil || *e.Egress != *r.m.Egress || e.Egress == r.m.Egress {
		t.Errorf("egress %+v, want a copy of %+v", e.Egress, r.m.Egress)
	}
	if st, err := f.EgressStatus(t.Context(), "140.82.121.4:443"); err != nil || !st.Engaged ||
		st.Proxy != "172.30.1.2:3128" || st.DirectTarget != "140.82.121.4:443" || f.EgressDirect != st.DirectTarget {
		t.Errorf("fake status %+v %v", st, err)
	}
}

// Every set pushed carries the preview settings the manager holds, a copy of them; none while previews are off.
func TestPushEnv_preview(t *testing.T) {
	r := envRig(t)
	f := flowdfake.New()
	if err := r.m.pushEnv(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	if e := f.Env(); e.Preview != nil {
		t.Errorf("previews off: pushed %+v", e.Preview)
	}
	r.m.Preview = &flowdproto.Preview{Scheme: "https", Domain: "preview.example.com"}
	if err := r.m.pushEnv(t.Context(), f); err != nil {
		t.Fatal(err)
	}
	e := f.Env()
	if e.Preview == nil || *e.Preview != *r.m.Preview || e.Preview == r.m.Preview {
		t.Errorf("preview %+v, want a copy of %+v", e.Preview, r.m.Preview)
	}
	if e.ClaudeOAuthToken != "fake-token" {
		t.Error("credentials not pushed")
	}
}
