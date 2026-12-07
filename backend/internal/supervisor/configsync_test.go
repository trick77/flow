package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	return configRemoteOf(t, base, configRepo)
}

// configRemoteOf is configRemote for the repository full (owner/name).
func configRemoteOf(t *testing.T, base, full string) string {
	t.Helper()
	bare := filepath.Join(base, full+".git")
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
	return r.syncOf(seq, configRepo)
}

// syncOf runs a config sync of repo ("": unlink) to its end.
func (r *rig) syncOf(seq, repo string) flowdproto.JobState {
	r.t.Helper()
	spec := syncSpec(seq)
	spec.Repo = repo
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
// sync's result and log but no setup job's.
func TestConfigSync_cloneThenPull(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	setupSpec := specOf(r.setupRepo("echo hi\n"))
	ctx := context.Background()
	if _, err := r.api.StartJob(ctx, setupSpec); err != nil {
		t.Fatal(err)
	}
	r.waitJob(setupSpec.ID)
	work := configRemote(t, r.base)

	first := r.sync("1")
	if first.ExitCode != 0 || first.Kind != flowdproto.JobConfigSync || len(first.Commit) != 40 || first.Files != 2 {
		t.Fatalf("first sync %+v: %q", first, r.jobLog(syncSpec("1").ID))
	}
	if got := readFile(t, r.memory()); got != memoryLink() ||
		!strings.HasSuffix(got, "\n@"+layout.AgentConfig+"/"+layout.AgentConfigEntry+"\n") {
		t.Errorf("memory %q", got)
	}
	if fi, err := os.Lstat(r.memory()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("memory mode %v, %v", fi.Mode(), err)
	}
	lines := r.jobLog(syncSpec("1").ID)
	if !strings.HasPrefix(lines[0], "[flow] config sync of "+configRepo+" into ") ||
		lines[len(lines)-1] != "[flow] synced "+first.Commit[:12]+", 2 files; memory link written" {
		t.Errorf("log %q", lines)
	}
	props := strings.Join(r.units.rootPropsOf(layout.JobUnit(syncSpec("1").ID)), " ")
	if !strings.Contains(props, "EnvironmentFile="+r.root+layout.JobEnvFile(syncSpec("1").ID)) {
		t.Errorf("unit props %q", props)
	}

	_ = os.WriteFile(filepath.Join(work, "more.md"), []byte("more\n"), 0o644)
	push(t, work)
	second := r.sync("2")
	if second.ExitCode != 0 || second.Commit == first.Commit || second.Files != 3 {
		t.Fatalf("second sync %+v: %q", second, r.jobLog(syncSpec("2").ID))
	}
	if lines := r.jobLog(syncSpec("2").ID); lines[len(lines)-1] != "[flow] synced "+second.Commit[:12]+
		", 3 files; memory link up to date" {
		t.Errorf("log %q", lines)
	}
	if _, err := r.api.Job(ctx, syncSpec("1").ID); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("the earlier sync stayed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.root, layout.JobLog(syncSpec("1").ID))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the earlier sync's log stayed: %v", err)
	}
	if st, err := r.api.Job(ctx, syncSpec("2").ID); err != nil || !st.Done {
		t.Errorf("the current sync: %+v, %v", st, err)
	}
	if st, err := r.api.Job(ctx, setupSpec.ID); err != nil || !st.Done || st.Kind != flowdproto.JobSetup {
		t.Errorf("the setup job: %+v, %v", st, err)
	}
	if again, err := r.api.StartJob(ctx, syncSpec("2")); err != nil || !again.Done || again.Commit != second.Commit {
		t.Errorf("asked again: %+v, %v", again, err)
	}
}

// A checkout with local commits, local changes or another origin, and a directory with files but no checkout, are
// left as they are (exit 2), the memory file too.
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
	if lines := r.jobLog(syncSpec("2").ID); !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "has local commits")
	}) || lines[len(lines)-1] != "[flow] config sync failed with status 2" {
		t.Errorf("log %q", lines)
	}
	if got := readFile(t, r.memory()); got != marked {
		t.Errorf("memory touched: %q", got)
	}

	// Only ahead of an unchanged upstream: still local commits.
	gitRun(t, r.checkout(), "pull", "--quiet", "--no-rebase", "--no-edit")
	if st := r.sync("3"); st.ExitCode != 2 {
		t.Errorf("local commit ahead: %+v %q", st, r.jobLog(syncSpec("3").ID))
	}

	r2 := newRig(t)
	configRemote(t, r2.base)
	if st := r2.sync("1"); st.ExitCode != 0 {
		t.Fatalf("first sync %+v", st)
	}
	_ = os.WriteFile(filepath.Join(r2.checkout(), layout.AgentConfigEntry), []byte("edited\n"), 0o644)
	if st := r2.sync("2"); st.ExitCode != 2 {
		t.Errorf("local change: %+v %q", st, r2.jobLog(syncSpec("2").ID))
	}
	gitRun(t, r2.checkout(), "remote", "set-url", "origin", "file:///elsewhere.git")
	if st := r2.sync("3"); st.ExitCode != 2 {
		t.Errorf("another origin with a local change: %+v %q", st, r2.jobLog(syncSpec("3").ID))
	}
	if got := readFile(t, filepath.Join(r2.checkout(), layout.AgentConfigEntry)); got != "edited\n" {
		t.Errorf("local change lost: %q", got)
	}

	r3 := newRig(t)
	configRemote(t, r3.base)
	_ = os.WriteFile(filepath.Join(r3.checkout(), "notes.md"), []byte("x\n"), 0o644)
	if st := r3.sync("1"); st.ExitCode != 2 {
		t.Errorf("files without a checkout: %+v", st)
	}
	if lines := r3.jobLog(syncSpec("1").ID); !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "holds files but no git checkout")
	}) {
		t.Errorf("log %q", lines)
	}
	if _, err := os.Lstat(r3.memory()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("memory written: %v", err)
	}

	r4 := newRig(t)
	if st := r4.sync("1"); st.ExitCode == 0 || st.ExitCode == 2 {
		t.Errorf("missing repository: %+v", st)
	}
}

// A memory file of the owner's (no marker) is never touched; a marked one goes when the repository drops common.md.
func TestConfigSync_memoryLink(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	configRemote(t, r.base)
	own := "# my own memory\n"
	_ = os.WriteFile(r.memory(), []byte(own), 0o600)
	if st := r.sync("1"); st.ExitCode != 0 {
		t.Fatalf("sync %+v", st)
	}
	if got := readFile(t, r.memory()); got != own {
		t.Errorf("own memory rewritten: %q", got)
	}
	if lines := r.jobLog(syncSpec("1").ID); !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "the owner's own file, left as it is")
	}) || !strings.HasSuffix(lines[len(lines)-1], "memory link kept (the owner's own file)") {
		t.Errorf("log %q", lines)
	}

	r2 := newRig(t)
	work := configRemote(t, r2.base)
	if st := r2.sync("1"); st.ExitCode != 0 {
		t.Fatalf("sync %+v", st)
	}
	_ = os.Remove(filepath.Join(work, layout.AgentConfigEntry))
	push(t, work)
	if st := r2.sync("2"); st.ExitCode != 0 || st.Files != 1 {
		t.Fatalf("sync %+v %q", st, r2.jobLog(syncSpec("2").ID))
	}
	if _, err := os.Lstat(r2.memory()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("marked memory stayed: %v", err)
	}
	if lines := r2.jobLog(syncSpec("2").ID); !strings.HasSuffix(lines[len(lines)-1], "memory link removed (the "+
		"repository has no common.md)") {
		t.Errorf("log %q", lines)
	}

	// A link at the memory's name is not the sync's file: left alone, never followed.
	target := filepath.Join(t.TempDir(), "target")
	_ = os.WriteFile(target, []byte(memoryMarker+"\nx\n"), 0o600)
	_ = os.Symlink(target, r2.memory())
	if link, err := linkMemory(r2.checkout(), filepath.Join(r2.root, layout.HomeVolume), r2.memory()); err != nil ||
		link != memoryOwn {
		t.Errorf("link at the memory: %s, %v", link, err)
	}
}

// memoryHome is a home volume with the memory's directory and a checkout, with or without the entry.
func memoryHome(t *testing.T, entry bool) (home, checkout, memory string) {
	t.Helper()
	home = t.TempDir()
	memory = filepath.Join(home, "claude", "CLAUDE.md")
	checkout = filepath.Join(home, "agent-config")
	for _, d := range []string{filepath.Dir(memory), checkout} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if entry {
		if err := os.WriteFile(filepath.Join(checkout, layout.AgentConfigEntry), []byte("# rules\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home, checkout, memory
}

// linkMemory's outcomes through the anchored parent: written, up to date, own, removed, absent (also with no
// parent at all).
func TestLinkMemory_outcomes(t *testing.T) {
	t.Parallel()
	home, checkout, memory := memoryHome(t, true)
	for _, want := range []string{memoryWritten, memoryCurrent} {
		if link, err := linkMemory(checkout, home, memory); err != nil || link != want {
			t.Fatalf("link %s, %v; want %s", link, err, want)
		}
	}
	if got := readFile(t, memory); got != memoryLink() {
		t.Errorf("memory %q", got)
	}
	if fi, err := os.Lstat(memory); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("memory mode %v, %v", fi, err)
	}
	if link, err := linkMemory("", home, memory); err != nil || link != memoryRemoved {
		t.Errorf("unlink %s, %v", link, err)
	}
	if _, err := os.Lstat(memory); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("marked memory stayed: %v", err)
	}
	if link, err := linkMemory("", home, memory); err != nil || link != memoryAbsent {
		t.Errorf("unlink again %s, %v", link, err)
	}
	own := "# mine\n"
	_ = os.WriteFile(memory, []byte(own), 0o600)
	if link, err := linkMemory(checkout, home, memory); err != nil || link != memoryOwn {
		t.Errorf("own %s, %v", link, err)
	}
	if got := readFile(t, memory); got != own {
		t.Errorf("own memory touched: %q", got)
	}

	// No memory directory at all: nothing to write is absent, something to write fails.
	bare := t.TempDir()
	if link, err := linkMemory("", bare, filepath.Join(bare, "claude", "CLAUDE.md")); err != nil ||
		link != memoryAbsent {
		t.Errorf("no parent, unlink: %s, %v", link, err)
	}
	if _, err := linkMemory(checkout, bare, filepath.Join(bare, "claude", "CLAUDE.md")); err == nil {
		t.Error("no parent, write: no error")
	}

	// A memory not below home is refused.
	if _, err := linkMemory(checkout, home, filepath.Join(t.TempDir(), "CLAUDE.md")); err == nil {
		t.Error("memory outside home: no error")
	}
}

// The memory's directory swapped for a link is never followed: a write fails with nothing written into the link's
// target; a removal finds no memory (absent) and leaves a marked file there.
func TestLinkMemory_linkedParent(t *testing.T) {
	t.Parallel()
	home, checkout, memory := memoryHome(t, true)
	foreign := t.TempDir()
	claude := filepath.Dir(memory)
	if err := os.Remove(claude); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, claude); err != nil {
		t.Fatal(err)
	}
	if link, err := linkMemory(checkout, home, memory); err == nil {
		t.Errorf("write through a linked parent: %s", link)
	}
	if entries, err := os.ReadDir(foreign); err != nil || len(entries) != 0 {
		t.Errorf("foreign dir %v, %v", entries, err)
	}

	home2, checkout2, memory2 := memoryHome(t, false)
	foreign2 := t.TempDir()
	marked := filepath.Join(foreign2, "CLAUDE.md")
	if err := os.WriteFile(marked, []byte(memoryMarker+"\n@x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	claude2 := filepath.Dir(memory2)
	if err := os.Remove(claude2); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign2, claude2); err != nil {
		t.Fatal(err)
	}
	if link, err := linkMemory(checkout2, home2, memory2); err != nil || link != memoryAbsent {
		t.Errorf("remove through a linked parent: %s, %v", link, err)
	}
	if _, err := os.Lstat(marked); err != nil {
		t.Errorf("foreign marked file removed: %v", err)
	}
}

// Ids and repositories are checked; a config sync's id is a valid job id for reading.
func TestConfigSync_refusals(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	for _, spec := range []flowdproto.JobSpec{
		{ID: "setup-x", Kind: flowdproto.JobConfigSync, Repo: configRepo},
		{ID: layout.ConfigSyncJobID("../1"), Kind: flowdproto.JobConfigSync, Repo: configRepo},
		{ID: layout.ConfigSyncJobID("1"), Kind: flowdproto.JobConfigSync, Repo: "nope"},
		{ID: layout.ConfigSyncJobID("1"), Kind: flowdproto.JobConfigSync, Repo: configRepo, TimeoutSeconds: -1},
	} {
		if _, err := r.api.StartJob(ctx, spec); !errors.Is(err, flowdproto.ErrInvalid) {
			t.Errorf("%+v: %v", spec, err)
		}
	}
	if _, err := r.api.Job(ctx, layout.ConfigSyncJobID("9")); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("unknown sync: %v", err)
	}
}

// A clean checkout of the previous config repository is replaced by a clone of the new one; one with a commit of its
// own stays.
func TestConfigSync_repositoryChange(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	configRemote(t, r.base)
	const other = "trick77/agent-config-b"
	work := configRemoteOf(t, r.base, other)
	_ = os.WriteFile(filepath.Join(work, "b.md"), []byte("b\n"), 0o644)
	push(t, work)
	first := r.sync("1")
	if first.ExitCode != 0 {
		t.Fatalf("first sync %+v", first)
	}

	second := r.syncOf("2", other)
	if second.ExitCode != 0 || second.Commit == first.Commit || second.Files != 3 {
		t.Fatalf("switch to %s: %+v %q", other, second, r.jobLog(syncSpec("2").ID))
	}
	if _, err := os.Lstat(filepath.Join(r.checkout(), "b.md")); err != nil {
		t.Errorf("not a checkout of %s: %v", other, err)
	}
	if fi, err := os.Lstat(r.checkout()); err != nil || !fi.IsDir() {
		t.Errorf("checkout directory: %v", err)
	}
	if got := readFile(t, r.memory()); got != memoryLink() {
		t.Errorf("memory %q", got)
	}
	lines := r.jobLog(syncSpec("2").ID)
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "replaced by a clone of") }) ||
		lines[len(lines)-1] != "[flow] synced "+second.Commit[:12]+", 3 files; memory link up to date" {
		t.Errorf("log %q", lines)
	}

	_ = os.WriteFile(filepath.Join(r.checkout(), "local.md"), []byte("mine\n"), 0o644)
	gitRun(t, r.checkout(), "add", ".")
	gitRun(t, r.checkout(), "commit", "--quiet", "-m", "local")
	if st := r.sync("3"); st.ExitCode != 2 {
		t.Errorf("switch back with a local commit: %+v %q", st, r.jobLog(syncSpec("3").ID))
	}
	if lines := r.jobLog(syncSpec("3").ID); !slices.ContainsFunc(lines, func(l string) bool {
		return strings.Contains(l, "has local commits: left as it is")
	}) {
		t.Errorf("log %q", lines)
	}
	for _, f := range []string{"local.md", "b.md"} {
		if _, err := os.Lstat(filepath.Join(r.checkout(), f)); err != nil {
			t.Errorf("checkout changed: %v", err)
		}
	}
}

// A sync without a repository runs no git: it removes the sync's memory file, keeps the owner's and the checkout.
func TestConfigSync_unlink(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	configRemote(t, r.base)
	if st := r.sync("1"); st.ExitCode != 0 {
		t.Fatalf("sync %+v", st)
	}
	st := r.syncOf("2", "")
	if st.ExitCode != 0 || st.Commit != "" || st.Files != 0 || st.Kind != flowdproto.JobConfigSync {
		t.Fatalf("unlink %+v %q", st, r.jobLog(syncSpec("2").ID))
	}
	if _, err := os.Lstat(r.memory()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("marked memory stayed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(r.checkout(), layout.AgentConfigEntry)); err != nil {
		t.Errorf("checkout touched: %v", err)
	}
	if lines := r.jobLog(syncSpec("2").ID); lines[len(lines)-1] != "[flow] unlinked: memory link removed" {
		t.Errorf("log %q", lines)
	}

	own := "# mine\n"
	_ = os.WriteFile(r.memory(), []byte(own), 0o600)
	if st := r.syncOf("3", ""); st.ExitCode != 0 {
		t.Fatalf("unlink %+v", st)
	}
	if got := readFile(t, r.memory()); got != own {
		t.Errorf("own memory touched: %q", got)
	}
	if lines := r.jobLog(syncSpec("3").ID); lines[len(lines)-1] !=
		"[flow] unlinked: memory link kept (the owner's own file)" {
		t.Errorf("log %q", lines)
	}
	if props := r.units.rootPropsOf(layout.JobUnit(syncSpec("3").ID)); props == nil {
		t.Error("no unit started")
	}
}

// Starting a sync prunes the log of an earlier one that was cut off (no result), never the current one's or a setup
// job's.
func TestConfigSync_prunesCutOffLogs(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	configRemote(t, r.base)
	dir := filepath.Join(r.root, layout.JobDir)
	_ = os.MkdirAll(dir, 0o700)
	cut := filepath.Join(r.root, layout.JobLog(syncSpec("5").ID))
	setupLog := filepath.Join(r.root, layout.JobLog("setup-x"))
	for _, p := range []string{cut, setupLog} {
		if err := os.WriteFile(p, []byte("line\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if st := r.sync("6"); st.ExitCode != 0 {
		t.Fatalf("sync %+v", st)
	}
	if _, err := os.Lstat(cut); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("cut-off sync's log stayed: %v", err)
	}
	for _, p := range []string{setupLog, filepath.Join(r.root, layout.JobLog(syncSpec("6").ID)),
		filepath.Join(r.root, layout.JobResult(syncSpec("6").ID))} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s pruned: %v", p, err)
		}
	}
}
