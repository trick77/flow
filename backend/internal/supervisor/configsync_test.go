package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

const configRepo = "trick77/agent-config"

// configRemote makes the bare repository of the config repository with common.md and one more file, and returns a
// clone of it to push later commits from.
func configRemote(t *testing.T, base string) string {
	t.Helper()
	bare := filepath.Join(base, configRepo+".git")
	_ = os.MkdirAll(bare, 0o755)
	gitRun(t, bare, "init", "--quiet", "--bare", "--initial-branch=master")
	work := filepath.Join(t.TempDir(), "w")
	gitRun(t, "", "clone", "--quiet", bare, work)
	_ = os.WriteFile(filepath.Join(work, layout.AgentConfigEntry), []byte("# rules\n"), 0o644)
	_ = os.WriteFile(filepath.Join(work, "shared.md"), []byte("# shared\n"), 0o644)
	gitRun(t, work, "add", ".")
	gitRun(t, work, "commit", "--quiet", "-m", "config")
	gitRun(t, work, "push", "--quiet", "origin", "HEAD:master")
	return work
}

// push commits everything in work and pushes it.
func push(t *testing.T, work string) {
	t.Helper()
	gitRun(t, work, "add", "-A")
	gitRun(t, work, "commit", "--quiet", "-m", "change")
	gitRun(t, work, "push", "--quiet", "origin", "HEAD:master")
}

func syncSpec(seq string) flowdproto.JobSpec {
	return flowdproto.JobSpec{ID: layout.ConfigSyncJobID(seq), Kind: flowdproto.JobConfigSync, Repo: configRepo}
}

// sync runs a config sync to its end.
func (r *rig) sync(seq string) flowdproto.JobState {
	r.t.Helper()
	spec := syncSpec(seq)
	if _, err := r.api.StartJob(context.Background(), spec); err != nil {
		r.t.Fatal(err)
	}
	return r.waitJob(spec.ID)
}

func (r *rig) memory() string { return filepath.Join(r.root, layout.ClaudeMemory) }

func (r *rig) checkout() string { return filepath.Join(r.root, layout.AgentConfig) }

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The first sync clones and writes the memory link; the next pulls a new commit, and starting it prunes the earlier
// sync's result.
func TestConfigSync_cloneThenPull(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	work := configRemote(t, r.base)

	first := r.sync("1")
	if first.ExitCode != 0 || first.Kind != flowdproto.JobConfigSync || len(first.Commit) != 40 || first.Files != 2 {
		t.Fatalf("first sync %+v: %q", first, r.jobLog(syncSpec("1").ID))
	}
	if got := readFile(t, r.memory()); got != memoryLink() ||
		!strings.HasSuffix(got, "\n@"+layout.AgentConfig+"/"+layout.AgentConfigEntry+"\n") {
		t.Errorf("memory %q", got)
	}

	_ = os.WriteFile(filepath.Join(work, "more.md"), []byte("more\n"), 0o644)
	push(t, work)
	second := r.sync("2")
	if second.ExitCode != 0 || second.Commit == first.Commit || second.Files != 3 {
		t.Fatalf("second sync %+v: %q", second, r.jobLog(syncSpec("2").ID))
	}
	if _, err := r.api.Job(ctx, syncSpec("1").ID); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("the earlier sync stayed: %v", err)
	}
}

// A checkout with local commits is left as it is (exit 2), the memory file too.
func TestConfigSync_refusesWhatItCannotFastForward(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	work := configRemote(t, r.base)
	if st := r.sync("1"); st.ExitCode != 0 {
		t.Fatalf("first sync %+v", st)
	}
	marked := memoryMarker + "\nedited\n"
	_ = os.WriteFile(r.memory(), []byte(marked), 0o600)

	_ = os.WriteFile(filepath.Join(r.checkout(), "local.md"), []byte("mine\n"), 0o644)
	gitRun(t, r.checkout(), "add", ".")
	gitRun(t, r.checkout(), "commit", "--quiet", "-m", "local")
	_ = os.WriteFile(filepath.Join(work, "more.md"), []byte("more\n"), 0o644)
	push(t, work)
	if st := r.sync("2"); st.ExitCode != 2 {
		t.Errorf("local commit, upstream moved: %+v %q", st, r.jobLog(syncSpec("2").ID))
	}
	if got := readFile(t, r.memory()); got != marked {
		t.Errorf("memory touched: %q", got)
	}
	if _, err := os.Lstat(filepath.Join(r.checkout(), "local.md")); err != nil {
		t.Errorf("local commit lost: %v", err)
	}
}

// linkMemory's outcomes: written, up to date, own, removed, absent; a memory not below home is refused, and the
// memory's directory swapped for a link is never followed.
func TestLinkMemory_outcomes(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	memory := filepath.Join(home, "claude", "CLAUDE.md")
	checkout := filepath.Join(home, "agent-config")
	for _, d := range []string{filepath.Dir(memory), checkout} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(checkout, layout.AgentConfigEntry), []byte("# rules\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{memoryWritten, memoryCurrent} {
		if link, err := linkMemory(checkout, home, memory); err != nil || link != want {
			t.Fatalf("link %s, %v; want %s", link, err, want)
		}
	}
	if got := readFile(t, memory); got != memoryLink() {
		t.Errorf("memory %q", got)
	}
	if link, err := linkMemory("", home, memory); err != nil || link != memoryRemoved {
		t.Errorf("unlink %s, %v", link, err)
	}
	own := "# mine\n"
	_ = os.WriteFile(memory, []byte(own), 0o600)
	if link, err := linkMemory(checkout, home, memory); err != nil || link != memoryOwn {
		t.Errorf("own %s, %v", link, err)
	}
	if got := readFile(t, memory); got != own {
		t.Errorf("own memory touched: %q", got)
	}
	if _, err := linkMemory(checkout, home, filepath.Join(t.TempDir(), "CLAUDE.md")); err == nil {
		t.Error("memory outside home: no error")
	}

	foreign := t.TempDir()
	if err := os.RemoveAll(filepath.Dir(memory)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, filepath.Dir(memory)); err != nil {
		t.Fatal(err)
	}
	if link, err := linkMemory(checkout, home, memory); err == nil {
		t.Errorf("write through a linked parent: %s", link)
	}
	if entries, err := os.ReadDir(foreign); err != nil || len(entries) != 0 {
		t.Errorf("foreign dir %v, %v", entries, err)
	}
}
