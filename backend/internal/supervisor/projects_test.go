package supervisor

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

func TestWriteProjects(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	ctx := context.Background()
	path := s.p(layout.ProjectsFile)
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2, Projects: []flowdproto.ProjectRef{
		{ID: "p1", Name: "riptide", Current: true, Repos: []flowdproto.RepoRef{
			{FullName: "octo/riptide", DefaultBranch: "main"},
			{FullName: "octo/riptide-ui", DefaultBranch: "master"},
		}},
		{ID: "p2", Name: "empty"},
	}})
	want := `{"projects":[{"id":"p1","name":"riptide","current":true,"repos":[` +
		`{"fullName":"octo/riptide","defaultBranch":"main"},{"fullName":"octo/riptide-ui","defaultBranch":"master"}]},` +
		`{"id":"p2","name":"empty","repos":[]}]}` + "\n"
	if got := read(); got != want {
		t.Fatalf("projects.json\n got %s\nwant %s", got, want)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("projects.json mode %v %v", fi, err)
	}

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 3, Projects: []flowdproto.ProjectRef{
		{ID: "p3", Name: "flaky", Repos: []flowdproto.RepoRef{{FullName: "octo/flaky", DefaultBranch: "main"}}},
	}})
	newer := `{"projects":[{"id":"p3","name":"flaky","repos":[{"fullName":"octo/flaky","defaultBranch":"main"}]}]}` + "\n"
	if got := read(); got != newer {
		t.Fatalf("after a newer push %s", got)
	}

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1, Projects: []flowdproto.ProjectRef{{ID: "old", Name: "old"}}})
	if got := read(); got != newer {
		t.Fatalf("an older push replaced it: %s", got)
	}

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 4})
	if got := read(); got != newer {
		t.Fatalf("a push without a list changed it: %s", got)
	}

	// The last project deleted: the push carries an empty list, as it arrives over the wire, and the file lists none.
	var empty flowdproto.Env
	if err := json.Unmarshal([]byte(`{"revision":5,"projects":[]}`), &empty); err != nil {
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, empty)
	if got, want := read(), `{"projects":[]}`+"\n"; got != want {
		t.Fatalf("after an empty list %s, want %s", got, want)
	}
}

func TestWriteProjectsOwed(t *testing.T) {
	t.Parallel()
	s, _, _ := credSupervisor(t)
	ctx := context.Background()
	path := s.p(layout.ProjectsFile)
	// A non-empty directory where the file should be: the rename over it fails.
	if err := os.MkdirAll(path+"/x", 0o755); err != nil {
		t.Fatal(err)
	}
	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 2, Projects: []flowdproto.ProjectRef{{ID: "p1", Name: "riptide"}}})
	s.mu.Lock()
	owed := s.projectsOwed
	s.mu.Unlock()
	if !owed {
		t.Fatal("a failed write is not owed")
	}
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}

	_ = s.PutEnv(ctx, flowdproto.Env{Revision: 1, Projects: []flowdproto.ProjectRef{{ID: "old", Name: "old"}}})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"projects":[{"id":"p1","name":"riptide","repos":[]}]}` + "\n"; string(b) != want {
		t.Fatalf("owed write\n got %s\nwant %s", b, want)
	}
	s.mu.Lock()
	owed = s.projectsOwed
	s.mu.Unlock()
	if owed {
		t.Error("still owed after a write")
	}
}
