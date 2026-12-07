package opencode_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/opencode"
)

// shellServer is opencode serve's job list and shell output API over one shell's captured output.
type shellServer struct {
	mu     sync.Mutex
	jobs   []opencode.Job
	output map[string]string // by shell id
	reads  []string          // the cursor and limit of each output read, "cursor/limit"
}

func (s *shellServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.URL.Path == "/api/experimental/job":
		if r.URL.Query().Get("sessionID") != "ses_s1" {
			http.Error(w, "wrong session", http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": s.jobs})
	case strings.HasPrefix(r.URL.Path, "/api/shell/") && strings.HasSuffix(r.URL.Path, "/output"):
		id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/shell/"), "/output")
		out, ok := s.output[id]
		// The shell routes are location-scoped: without the session's directory the server looks in its default
		// one, where the shell is not.
		if r.URL.Query().Get("location[directory]") != sessionDir {
			ok = false
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"name":"ShellNotFoundError","message":"no shell"}`))
			return
		}
		cursor, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		s.reads = append(s.reads, strconv.Itoa(cursor)+"/"+strconv.Itoa(limit))
		start := min(cursor, len(out))
		end := min(start+limit, len(out))
		_ = json.NewEncoder(w).Encode(map[string]any{"location": map[string]any{}, "data": map[string]any{
			"output": out[start:end], "cursor": end, "size": len(out), "truncated": false}})
	default:
		http.NotFound(w, r)
	}
}

func newShellAdapter(t *testing.T, s *shellServer) *opencode.Adapter {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return opencode.New(opencode.Config{Client: opencode.NewClient(srv.URL, "pw"), Session: "s1", Dir: sessionDir})
}

// sessionDir is the session's working directory, the location its shells live in.
const sessionDir = "/home/flow/work/_sessions/spike"

// Without the location the server does not find the session's shell.
func TestShellOutputNeedsLocation(t *testing.T) {
	s := &shellServer{output: map[string]string{"sh_job1": "hi"}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	c := opencode.NewClient(srv.URL, "pw")
	if _, err := c.ShellOutput(t.Context(), "", "sh_job1", 0, 64); !opencode.IsNotFound(err) {
		t.Fatalf("no location: %v", err)
	}
	got, err := c.ShellOutput(t.Context(), sessionDir, "sh_job1", 0, 64)
	if err != nil || got.Output != "hi" || got.Size != 2 {
		t.Fatalf("with location: %+v %v", got, err)
	}
}

// A shell job listed without its shell id is read by its job id, which is the shell's on 2.4.5.
func TestTaskOutputShellIDFallback(t *testing.T) {
	s := &shellServer{
		jobs:   []opencode.Job{{Kind: "shell", ID: "sh_24f5e2acb001DyKwKxdKnyKVML", SessionID: "ses_s1", Status: "running"}},
		output: map[string]string{"sh_24f5e2acb001DyKwKxdKnyKVML": "done\n"},
	}
	a := newShellAdapter(t, s)
	got, err := a.TaskOutput(t.Context(), hostproto.TaskRead{ID: "sh_24f5e2acb001DyKwKxdKnyKVML", Offset: -1, Limit: 64})
	if err != nil || string(got.Data) != "done\n" || got.Size != 5 || got.Truncated {
		t.Fatalf("got %+v %v", got, err)
	}
}

// A shell job listed under another id than its shell's is read by either: its task has the shell's.
func TestTaskOutputShellJobID(t *testing.T) {
	s := &shellServer{
		jobs:   []opencode.Job{{Kind: "shell", ID: "job_1", SessionID: "ses_s1", Status: "running", ShellID: "sh_1"}},
		output: map[string]string{"sh_1": "hi\n"},
	}
	a := newShellAdapter(t, s)
	for _, id := range []string{"sh_1", "job_1"} {
		got, err := a.TaskOutput(t.Context(), hostproto.TaskRead{ID: id, Offset: -1, Limit: 64})
		if err != nil || string(got.Data) != "hi\n" {
			t.Errorf("%s: %+v %v", id, got, err)
		}
	}
}

func TestTaskOutputShellJob(t *testing.T) {
	out := strings.Repeat("0123456789", 100) // 1000 bytes
	s := &shellServer{
		jobs: []opencode.Job{
			{Kind: "shell", ID: "sh_job1", SessionID: "ses_s1", Status: "running", ShellID: "sh_job1"},
			{Kind: "subagent", ID: "job_sub", SessionID: "ses_s1", Status: "running", ChildSessionID: "ses_c"},
		},
		output: map[string]string{"sh_job1": out},
	}
	a := newShellAdapter(t, s)

	got, err := a.TaskOutput(t.Context(), hostproto.TaskRead{ID: "sh_job1", Offset: 990, Limit: 64})
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Data) != out[990:] || got.Offset != 990 || got.Size != 1000 || got.Truncated {
		t.Fatalf("offset read: %+v", got)
	}

	// From the end: a read of none for the size, then the last page.
	s.reads = nil
	got, err = a.TaskOutput(t.Context(), hostproto.TaskRead{ID: "sh_job1", Offset: -1, Limit: 64})
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Data) != out[936:] || got.Offset != 936 || got.Size != 1000 || !got.Truncated {
		t.Fatalf("tail read: %+v", got)
	}
	if strings.Join(s.reads, " ") != "0/0 936/64" {
		t.Fatalf("reads %v", s.reads)
	}

	// Past the end: nothing, at the end.
	got, err = a.TaskOutput(t.Context(), hostproto.TaskRead{ID: "sh_job1", Offset: 5000, Limit: 64})
	if err != nil || len(got.Data) != 0 || got.Offset != 1000 || got.Size != 1000 {
		t.Fatalf("past the end: %+v %v", got, err)
	}
}

// A subagent's own shell job is in the session's list (descendants) and lives in the same directory: its output reads
// like the session's own.
func TestTaskOutputChildShellJob(t *testing.T) {
	s := &shellServer{
		jobs:   []opencode.Job{{Kind: "shell", ID: "sh_child", SessionID: "ses_c", Status: "running", ShellID: "sh_child"}},
		output: map[string]string{"sh_child": "child\n"},
	}
	a := newShellAdapter(t, s)
	got, err := a.TaskOutput(t.Context(), hostproto.TaskRead{ID: "sh_child", Offset: -1, Limit: 64})
	if err != nil || string(got.Data) != "child\n" || got.Size != 6 {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestTaskOutputNotFound(t *testing.T) {
	s := &shellServer{
		jobs: []opencode.Job{
			{Kind: "subagent", ID: "job_sub", SessionID: "ses_s1", Status: "running", ChildSessionID: "ses_c"},
			{Kind: "shell", ID: "sh_gone", SessionID: "ses_s1", Status: "running", ShellID: "sh_gone"},
		},
		output: map[string]string{},
	}
	a := newShellAdapter(t, s)
	for _, id := range []string{"job_sub", "sh_unknown", "sh_gone"} {
		if _, err := a.TaskOutput(t.Context(), hostproto.TaskRead{ID: id, Offset: -1, Limit: 64}); !errors.Is(err,
			fs.ErrNotExist) {
			t.Errorf("%s: %v", id, err)
		}
	}
}
