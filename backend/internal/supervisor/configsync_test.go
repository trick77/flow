package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/trick77/ship/kit/waittest"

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

func (r *rig) skills() string { return filepath.Join(r.root, layout.ClaudeSkills) }

func (r *rig) checkout() string { return filepath.Join(r.root, layout.AgentConfig) }

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A sync started while another one still runs (Flow restarted during it) touches nothing until that one ended.
func TestConfigSync_waitsForTheOneRunning(t *testing.T) {
	r := newRig(t)
	configRemote(t, r.base)
	if err := os.MkdirAll(filepath.Join(r.root, layout.JobDir), 0o700); err != nil {
		t.Fatal(err)
	}
	running, err := os.Create(filepath.Join(r.root, layout.JobDir, configSyncLock))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = running.Close() }()
	if err := syscall.Flock(int(running.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	spec := syncSpec("2")
	if _, err := r.api.StartJob(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	waittest.For(t, "the sync waiting", func() bool {
		if st, err := r.api.Job(context.Background(), spec.ID); err == nil && st.Done {
			t.Fatalf("the sync ran beside the other one: %+v %q", st, r.jobLog(spec.ID))
		}
		b, _ := os.ReadFile(filepath.Join(r.root, layout.JobLog(spec.ID)))
		return strings.Contains(string(b), "waiting for the config sync still running")
	})
	if _, err := os.Lstat(filepath.Join(r.checkout(), ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the waiting sync cloned: %v", err)
	}
	if err := running.Close(); err != nil {
		t.Fatal(err)
	}
	if st := r.waitJob(spec.ID); st.ExitCode != 0 || st.Files != 2 {
		t.Errorf("the sync after the other one ended: %+v %q", st, r.jobLog(spec.ID))
	}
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

	_ = os.MkdirAll(filepath.Join(work, "skills", "demo"), 0o755)
	_ = os.WriteFile(filepath.Join(work, "skills", "demo", "SKILL.md"), []byte("# demo\n"), 0o644)
	_ = os.WriteFile(filepath.Join(work, "more.md"), []byte("more\n"), 0o644)
	push(t, work)
	second := r.sync("2")
	if second.ExitCode != 0 || second.Commit == first.Commit || second.Files != 4 {
		t.Fatalf("second sync %+v: %q", second, r.jobLog(syncSpec("2").ID))
	}
	if target, err := os.Readlink(r.skills()); err != nil ||
		target != filepath.Join(r.checkout(), layout.AgentConfigSkills) {
		t.Errorf("skills link %q, %v", target, err)
	}
	if got := readFile(t, filepath.Join(r.skills(), "demo", "SKILL.md")); got != "# demo\n" {
		t.Errorf("through the skills link: %q", got)
	}
	if !slices.ContainsFunc(r.jobLog(syncSpec("2").ID), func(l string) bool {
		return strings.Contains(l, "skills link written")
	}) {
		t.Errorf("no skills link in the second sync's log: %q", r.jobLog(syncSpec("2").ID))
	}
	if _, err := r.api.Job(ctx, syncSpec("1").ID); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("the earlier sync stayed: %v", err)
	}
}

// A sync stopped in the middle of its clone is made up for by the next one, which must not take the rest for the
// owner's changes; a checkout of the previous config repository stays whole until the clone is complete.
func TestConfigSync_cutOffCloneIsMadeAgain(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, replacing := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacing %v", replacing), func(t *testing.T) {
			ctx := context.Background()
			r := newRig(t)
			configRemote(t, r.base)
			if replacing {
				spec := syncSpec("1")
				spec.Repo = "trick77/toolkit"
				if _, err := r.api.StartJob(ctx, spec); err != nil {
					t.Fatal(err)
				}
				if st := r.waitJob(spec.ID); st.ExitCode != 0 {
					t.Fatalf("the previous repository's sync %+v", st)
				}
			}
			// A git whose clone stands still before its files are checked out, until the file go is there.
			bin := t.TempDir()
			script := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = clone ] && [ ! -e %[1]s/go ] || exec %[2]s \"$@\"\n"+
				"%[2]s \"$@\" --no-checkout && touch %[1]s/cloned\nwhile [ -d %[1]s ]; do sleep 0.1; done\n", bin, git)
			if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil { //nolint:gosec // run by the test
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
			cut := syncSpec("2")
			if _, err := r.api.StartJob(ctx, cut); err != nil {
				t.Fatal(err)
			}
			waittest.For(t, "the clone under way", func() bool {
				_, err := os.Stat(filepath.Join(bin, "cloned"))
				return err == nil
			})
			if err := r.units.Stop(ctx, layout.JobUnit(cut.ID)); err != nil {
				t.Fatal(err)
			}
			if replacing {
				if got := gitOut(t, r.checkout(), "status", "--porcelain"); got != "" {
					t.Errorf("the previous checkout after the cut: %q", got)
				}
			}
			if err := os.WriteFile(filepath.Join(bin, "go"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if st := r.sync("3"); st.ExitCode != 0 || st.Files != 2 {
				t.Errorf("the next sync %+v %q", st, r.jobLog(syncSpec("3").ID))
			}
			if got := readFile(t, filepath.Join(r.checkout(), layout.AgentConfigEntry)); got != "# rules\n" {
				t.Errorf("entry %q", got)
			}
			clone, old := aside(filepath.Base(r.checkout()))
			for _, name := range []string{clone, old} {
				if _, err := os.Lstat(filepath.Join(filepath.Dir(r.checkout()), name)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s left: %v", name, err)
				}
			}
		})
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

// linkSkills' outcomes: written, up to date, own, removed, absent; a skills path not below home is refused, and the
// skills' directory swapped for a link is never followed. Flow's link is the one pointing at the checkout's skills
// directory exactly: a directory or a link elsewhere there is the owner's own.
func TestLinkSkills_outcomes(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	skills := filepath.Join(home, "claude", "skills")
	checkout := filepath.Join(home, "agent-config")
	source := filepath.Join(checkout, layout.AgentConfigSkills)
	// The skills' parent does not exist below home: only a removal could be due (no repository), nothing is created.
	if link, err := linkSkills(checkout, home, skills, false); err != nil || link != skillsAbsent {
		t.Fatalf("no parent %s, %v", link, err)
	}
	if _, err := os.Lstat(filepath.Dir(skills)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the skills' parent was created: %v", err)
	}
	for _, d := range []string{filepath.Dir(skills), source} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "SKILL.md"), []byte("# demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{skillsWritten, skillsCurrent} {
		if link, err := linkSkills(checkout, home, skills, true); err != nil || link != want {
			t.Fatalf("link %s, %v; want %s", link, err, want)
		}
	}
	if target, err := os.Readlink(skills); err != nil || target != source {
		t.Errorf("target %q, %v; want %q", target, err, source)
	}
	if got := readFile(t, filepath.Join(skills, "SKILL.md")); got != "# demo\n" {
		t.Errorf("through the link: %q", got)
	}
	// The repository drops its skills directory: Flow's dangling link goes, and nothing is there to link.
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	if link, err := linkSkills(checkout, home, skills, true); err != nil || link != skillsRemoved {
		t.Errorf("repository without skills %s, %v", link, err)
	}
	if _, err := os.Lstat(skills); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("link still there: %v", err)
	}
	for _, repo := range []bool{true, false} {
		if link, err := linkSkills(checkout, home, skills, repo); err != nil || link != skillsAbsent {
			t.Errorf("nothing there (repo %v): %s, %v", repo, link, err)
		}
	}
	// No repository, but Flow's link and the checkout's skills directory still there: the link goes.
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if link, err := linkSkills(checkout, home, skills, true); err != nil || link != skillsWritten {
		t.Fatalf("rewrite %s, %v", link, err)
	}
	if link, err := linkSkills(checkout, home, skills, false); err != nil || link != skillsRemoved {
		t.Errorf("unlink %s, %v", link, err)
	}
	if _, err := os.Lstat(skills); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("link still there: %v", err)
	}
	// A directory or a link of the owner's at the name is kept as it is.
	own := "mine\n"
	if err := os.MkdirAll(skills, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skills, "own.md"), []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	if link, err := linkSkills(checkout, home, skills, true); err != nil || link != skillsOwn {
		t.Errorf("own directory %s, %v", link, err)
	}
	if got := readFile(t, filepath.Join(skills, "own.md")); got != own {
		t.Errorf("own directory touched: %q", got)
	}
	if err := os.RemoveAll(skills); err != nil {
		t.Fatal(err)
	}
	foreign := t.TempDir()
	if err := os.Symlink(foreign, skills); err != nil {
		t.Fatal(err)
	}
	if link, err := linkSkills(checkout, home, skills, true); err != nil || link != skillsOwn {
		t.Errorf("foreign link %s, %v", link, err)
	}
	if target, err := os.Readlink(skills); err != nil || target != foreign {
		t.Errorf("foreign link now %q, %v", target, err)
	}
	// A committed skills symlink (or a plain file) in the checkout is not followed: nothing is linked, and a link
	// of Flow's still goes.
	if err := os.RemoveAll(skills); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(checkout, "elsewhere")
	if err := os.MkdirAll(elsewhere, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, source); err != nil {
		t.Fatal(err)
	}
	if link, err := linkSkills(checkout, home, skills, true); err != nil || link != skillsAbsent {
		t.Errorf("symlinked source %s, %v", link, err)
	}
	if err := os.Symlink(source, skills); err != nil { // Flow's link of an earlier sync
		t.Fatal(err)
	}
	if link, err := linkSkills(checkout, home, skills, true); err != nil || link != skillsRemoved {
		t.Errorf("symlinked source, Flow's link %s, %v", link, err)
	}
	if _, err := os.Lstat(skills); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("link still there: %v", err)
	}
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if link, err := linkSkills(checkout, home, skills, true); err != nil || link != skillsAbsent {
		t.Errorf("file source %s, %v", link, err)
	}
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	// A skills path not below home is refused, a checkout whose name is a file fails on the source's Lstat, and a
	// linked parent is never followed.
	if _, err := linkSkills(checkout, home, filepath.Join(t.TempDir(), "skills"), true); err == nil {
		t.Error("skills outside home: no error")
	}
	notDir := filepath.Join(home, "not-a-dir")
	if err := os.WriteFile(notDir, []byte("file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := linkSkills(notDir, home, skills, true); err == nil {
		t.Error("a file as the checkout: no error")
	}
	if err := os.RemoveAll(filepath.Dir(skills)); err != nil {
		t.Fatal(err)
	}
	planted := t.TempDir()
	if err := os.Symlink(planted, filepath.Dir(skills)); err != nil {
		t.Fatal(err)
	}
	if link, err := linkSkills(checkout, home, skills, true); err == nil {
		t.Errorf("write through a linked parent: %s", link)
	}
	if entries, err := os.ReadDir(planted); err != nil || len(entries) != 0 {
		t.Errorf("foreign dir %v, %v", entries, err)
	}
}

// A sync with no repository unlinks: Flow's memory file and skills link go, the checkout is left as it is. An unlink
// with nothing left there says so.
func TestConfigSync_unlinkRemovesSkillsLink(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	work := configRemote(t, r.base)
	_ = os.MkdirAll(filepath.Join(work, layout.AgentConfigSkills, "demo"), 0o755)
	_ = os.WriteFile(filepath.Join(work, layout.AgentConfigSkills, "demo", "SKILL.md"), []byte("# demo\n"), 0o644)
	push(t, work)
	if st := r.sync("1"); st.ExitCode != 0 {
		t.Fatalf("sync %+v: %q", st, r.jobLog(syncSpec("1").ID))
	}
	if _, err := os.Lstat(r.skills()); err != nil {
		t.Fatalf("no skills link after the sync: %v", err)
	}
	spec := flowdproto.JobSpec{ID: layout.ConfigSyncJobID("2"), Kind: flowdproto.JobConfigSync}
	if _, err := r.api.StartJob(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if st := r.waitJob(spec.ID); st.ExitCode != 0 {
		t.Fatalf("unlink %+v: %q", st, r.jobLog(spec.ID))
	}
	if _, err := os.Lstat(r.skills()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the skills link is still there: %v", err)
	}
	if _, err := os.Lstat(r.memory()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the memory file is still there: %v", err)
	}
	logged := r.jobLog(spec.ID)
	if !slices.ContainsFunc(logged, func(l string) bool { return strings.Contains(l, "unlinked:") }) ||
		!slices.ContainsFunc(logged, func(l string) bool { return strings.Contains(l, "skills link removed") }) {
		t.Errorf("log %v", logged)
	}
	// An unlink when no memory file and no skills link of Flow's are there: nothing to do, and the log says so.
	again := flowdproto.JobSpec{ID: layout.ConfigSyncJobID("3"), Kind: flowdproto.JobConfigSync}
	if _, err := r.api.StartJob(context.Background(), again); err != nil {
		t.Fatal(err)
	}
	if st := r.waitJob(again.ID); st.ExitCode != 0 {
		t.Fatalf("unlink %+v: %q", st, r.jobLog(again.ID))
	}
	if logged := r.jobLog(again.ID); !slices.ContainsFunc(logged, func(l string) bool {
		return strings.Contains(l, "skills link none there")
	}) {
		t.Errorf("log %v", logged)
	}
}

// A job whose skills path lies outside the home volume fails the skills step after the memory link was written:
// exit syncFailed, the note names the path. The runner is called directly: the supervisor's argv puts the skills
// path under the home volume, where no arrangement fails the skills step while the memory step succeeds.
func TestConfigSync_skillsLinkFailureFailsTheJob(t *testing.T) {
	t.Parallel()
	base := filepath.Join(t.TempDir(), "remote")
	work := configRemote(t, base)
	_ = os.MkdirAll(filepath.Join(work, layout.AgentConfigSkills, "demo"), 0o755)
	_ = os.WriteFile(filepath.Join(work, layout.AgentConfigSkills, "demo", "SKILL.md"), []byte("# demo\n"), 0o644)
	push(t, work)
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "skills")
	logPath, resultPath := filepath.Join(t.TempDir(), "sync.log"), filepath.Join(t.TempDir(), "sync.json")
	args := []string{"--kind", string(flowdproto.JobConfigSync), "--id", layout.ConfigSyncJobID("fail"),
		"--repo", configRepo, "--clone-url", "file://" + filepath.Join(base, configRepo+".git"),
		"--dir", filepath.Join(home, "agent-config"), "--memory", filepath.Join(home, "claude", "CLAUDE.md"),
		"--skills", outside, "--home", home, "--log", logPath, "--result", resultPath, "--timeout", "2m"}
	if err := RunJob(context.Background(), args, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	var res jobResult
	b, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != syncFailed {
		t.Errorf("exit %d, want %d: %q", res.ExitCode, syncFailed, readFile(t, logPath))
	}
	if got := readFile(t, filepath.Join(home, "claude", "CLAUDE.md")); got != memoryLink() {
		t.Errorf("the memory step did not write: %q", got)
	}
	if _, err := os.Lstat(outside); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("something at the skills path: %v", err)
	}
	if logged := readFile(t, logPath); !strings.Contains(logged, "could not be linked") {
		t.Errorf("log %q", logged)
	}
}

// A skills directory the repository drops: the next sync removes Flow's link.
func TestConfigSync_repositoryDropsSkills(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	work := configRemote(t, r.base)
	_ = os.MkdirAll(filepath.Join(work, layout.AgentConfigSkills, "demo"), 0o755)
	_ = os.WriteFile(filepath.Join(work, layout.AgentConfigSkills, "demo", "SKILL.md"), []byte("# demo\n"), 0o644)
	push(t, work)
	if st := r.sync("1"); st.ExitCode != 0 {
		t.Fatalf("first sync %+v: %q", st, r.jobLog(syncSpec("1").ID))
	}
	if _, err := os.Lstat(r.skills()); err != nil {
		t.Fatalf("no skills link after the sync: %v", err)
	}
	gitRun(t, work, "rm", "--quiet", "-r", layout.AgentConfigSkills)
	push(t, work)
	if st := r.sync("2"); st.ExitCode != 0 {
		t.Fatalf("second sync %+v: %q", st, r.jobLog(syncSpec("2").ID))
	}
	if _, err := os.Lstat(r.skills()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the skills link is still there: %v", err)
	}
}

// A directory of the owner's already at the skills path is kept as it is through a sync: the log names it the
// owner's own and the outcome says kept.
func TestConfigSync_keepsTheOwnersSkillsDirectory(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	work := configRemote(t, r.base)
	_ = os.MkdirAll(filepath.Join(work, layout.AgentConfigSkills, "demo"), 0o755)
	_ = os.WriteFile(filepath.Join(work, layout.AgentConfigSkills, "demo", "SKILL.md"), []byte("# demo\n"), 0o644)
	push(t, work)
	own := "mine\n"
	if err := os.MkdirAll(r.skills(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.skills(), "own.md"), []byte(own), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := r.sync("1"); st.ExitCode != 0 {
		t.Fatalf("sync %+v: %q", st, r.jobLog(syncSpec("1").ID))
	}
	if got := readFile(t, filepath.Join(r.skills(), "own.md")); got != own {
		t.Errorf("the owner's directory touched: %q", got)
	}
	logged := r.jobLog(syncSpec("1").ID)
	if !slices.ContainsFunc(logged, func(l string) bool {
		return strings.Contains(l, "is not Flow's link: the owner's own, left as it is")
	}) || !slices.ContainsFunc(logged, func(l string) bool {
		return strings.Contains(l, "skills link kept (the owner's own directory or link)")
	}) {
		t.Errorf("log %v", logged)
	}
}

// An unlink job whose skills path lies outside the home volume fails the skills step: exit syncFailed, the note says
// the skills link could not be removed. The runner is called directly, like for the sync above: the supervisor's argv
// puts the skills path under the home volume.
func TestConfigSync_unlinkSkillsFailureFailsTheJob(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "skills")
	logPath, resultPath := filepath.Join(t.TempDir(), "sync.log"), filepath.Join(t.TempDir(), "sync.json")
	args := []string{"--kind", string(flowdproto.JobConfigSync), "--id", layout.ConfigSyncJobID("unlink-fail"),
		"--dir", filepath.Join(home, "agent-config"), "--memory", filepath.Join(home, "claude", "CLAUDE.md"),
		"--skills", outside, "--home", home, "--log", logPath, "--result", resultPath, "--timeout", "2m"}
	if err := RunJob(context.Background(), args, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	var res jobResult
	b, err := os.ReadFile(resultPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &res); err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != syncFailed {
		t.Errorf("exit %d, want %d: %q", res.ExitCode, syncFailed, readFile(t, logPath))
	}
	if logged := readFile(t, logPath); !strings.Contains(logged, "could not be removed") {
		t.Errorf("log %q", logged)
	}
	if _, err := os.Lstat(outside); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("something at the skills path: %v", err)
	}
}
