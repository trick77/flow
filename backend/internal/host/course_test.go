package host

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/trick77/flow/internal/course"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/turnfacts"
	"github.com/trick77/ship/kit/waittest"
)

// courseCheck is CourseCheckIn for a command whose directory is not known: every repository's gate counts.
func (h *Host) courseCheck(command string) hostproto.CourseVerdict {
	return h.CourseCheckIn(command, "")
}

// fakeGit is a worktree's push state the test sets, or the error reading it ends in.
type fakeGit struct {
	mu  sync.Mutex
	s   turnfacts.PushState
	err error
}

func (g *fakeGit) set(s turnfacts.PushState) { g.mu.Lock(); g.s = s; g.mu.Unlock() }
func (g *fakeGit) fail(err error)            { g.mu.Lock(); g.err = err; g.mu.Unlock() }
func (g *fakeGit) read(context.Context, string, string) (turnfacts.PushState, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return turnfacts.PushState{}, g.err
	}
	return g.s, nil
}

func orchestrator() Spec {
	s := spec()
	s.Session.Role, s.Session.Replay, s.Session.ProjectID = claude.RoleOrchestrator, false, "p1"
	return s
}

func lastCourse(t *testing.T, evs []event.Event) event.CourseUpdated {
	t.Helper()
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == event.KindCourseUpdated {
			var c event.CourseUpdated
			if err := json.Unmarshal(evs[i].Data, &c); err != nil {
				t.Fatal(err)
			}
			return c
		}
	}
	t.Fatal("no course.updated")
	return event.CourseUpdated{}
}

func TestCourse_guardRefusesThenTheOverrideLetsThrough(t *testing.T) {
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Hook: true, Ahead: 1})
	f := newFake()
	r := startCfg(t, Config{Spec: orchestrator(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
		Push: g.read})
	r.waitKind(event.KindCourseUpdated, 1)

	// Anything but a merge never asks.
	if v := r.h.courseCheck("go test ./..."); v.Deny {
		t.Fatal("a plain command refused")
	}
	// A commit, no code review since: the merge is refused and the refusal logged.
	f.out <- draft(event.KindCommitsAdded, event.CommitsAdded{Repo: "trick77/toolkit", Count: 1, Ahead: 1, Head: "c1"})
	r.waitKind(event.KindCommitsAdded, 1)
	v := r.h.courseCheck("gh pr merge 12 --rebase")
	if !v.Deny || !strings.Contains(v.Reason, "code review") {
		t.Fatalf("verdict %+v", v)
	}
	evs := r.waitKind(event.KindCourseRefused, 1)
	// The course logged after the refusal carries the way back it opened.
	open := event.CourseBack{From: event.CourseStepIdMerge, To: event.CourseStepIdCodeReview, Count: 1, Open: true}
	waittest.For(t, "the refusal's way back in course.updated", func() bool {
		return slices.Contains(lastCourse(t, r.events()).Backs, open)
	})
	var ref event.CourseRefused
	for _, e := range evs {
		if e.Kind == event.KindCourseRefused {
			_ = json.Unmarshal(e.Data, &ref)
		}
	}
	if ref.Head != "c1" || len(ref.Missing) != 1 || ref.Missing[0] != event.CourseStepIdCodeReview {
		t.Fatalf("refusal %+v", ref)
	}
	if _, err := r.h.Command(cmd(t, "o1", event.CmdCourseOverride, event.CourseOverride{Head: "c1"})); err != nil {
		t.Fatal(err)
	}
	r.waitKind(event.KindCourseOverridden, 1)
	if v := r.h.courseCheck("gh pr merge 12 --rebase"); v.Deny {
		t.Fatalf("override not taken: %+v", v)
	}
	// A new commit the override does not cover, and the push hook skipped: both named.
	g.set(turnfacts.PushState{Head: "c2", Pushed: "c1", Hook: true, Ahead: 1})
	if v := r.h.courseCheck("git push --no-verify origin flow/demo:master"); !v.Deny || !strings.Contains(v.Reason, "--no-verify") {
		t.Fatalf("verdict %+v", v)
	}
	// The gate is missing on a worktree: the refusal names its repo, the merge may run in another one.
	if v := r.h.courseCheck("gh pr merge 12 --rebase"); !v.Deny ||
		!strings.Contains(v.Reason, "HEAD c2 of trick77/toolkit") {
		t.Fatalf("verdict %+v", v)
	}
}

// A merge the guard lets through is refused while git cannot be read: the state read last may be a commit behind.
func TestCourse_mergeRefusedWhenGitCannotBeRead(t *testing.T) {
	s := orchestrator()
	s.Worktrees[0].Path = t.TempDir() // one that is there: a worktree that is gone is left out, not an error
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Hook: true, Ahead: 1})
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Push: g.read})
	r.waitKind(event.KindCourseUpdated, 1)
	// A unit and its review.
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "u1", Name: "Agent", Kind: event.ToolKindSubagent,
		AgentType: "implementer"})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "u1", Status: event.ToolStatusOk})
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "r1", Name: "Skill", Kind: event.ToolKindOther,
		Input: []byte(`{"skill":"code-review","args":"high"}`)})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "r1", Status: event.ToolStatusOk, Output: "Result: []"})
	r.waitKind(event.KindToolFinished, 2)
	const merge = "gh pr merge 12 --rebase"
	if v := r.h.courseCheck(merge); v.Deny {
		t.Fatalf("merge refused with git readable: %+v", v)
	}
	g.fail(errors.New("index.lock"))
	if v := r.h.courseCheck(merge); !v.Deny || !strings.Contains(v.Reason, "could not read git") {
		t.Errorf("merge with git unreadable: %+v", v)
	}
	g.fail(nil)
	if v := r.h.courseCheck(merge); v.Deny {
		t.Errorf("merge refused with git readable again: %+v", v)
	}
}

// A push that names no branch is judged by the one checked out when it is asked for: git is read for it too.
func TestCourse_guardReadsTheBranchOfABarePush(t *testing.T) {
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Branch: "flow/demo", Hook: true, Ahead: 1})
	f := newFake()
	r := startCfg(t, Config{Spec: orchestrator(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
		Push: g.read})
	r.waitKind(event.KindCourseUpdated, 1)
	f.out <- draft(event.KindCommitsAdded, event.CommitsAdded{Repo: "trick77/toolkit", Count: 1, Ahead: 1, Head: "c1"})
	r.waitKind(event.KindCommitsAdded, 1)
	dir := r.h.worktrees[0].Path
	if v := r.h.CourseCheckIn("git push", dir); v.Deny {
		t.Fatalf("a push of the session's branch refused: %+v", v)
	}
	// Where it runs is not known: it may be the default branch, and the refusal says the way out.
	if v := r.h.courseCheck("git push"); !v.Deny || !strings.Contains(v.Reason, "name it (git push origin <branch>)") {
		t.Fatalf("a push from nowhere known: %+v", v)
	}
	if v := r.h.courseCheck("git push origin flow/demo"); v.Deny {
		t.Fatalf("a push that names its branch refused: %+v", v)
	}
	g.set(turnfacts.PushState{Head: "c1", Branch: "master", Hook: true, Ahead: 1})
	if v := r.h.CourseCheckIn("git push", dir); !v.Deny || !strings.Contains(v.Reason, "code review") {
		t.Fatalf("a push of master let through: %+v", v)
	}
}

// stalledRepos is a fakeRepos whose Identify answers only with its deadline while stalled is set.
type stalledRepos struct {
	*fakeRepos
	stalled atomic.Bool
}

func (r *stalledRepos) Identify(ctx context.Context, dir string) (turnfacts.RepoID, error) {
	if r.stalled.Load() {
		<-ctx.Done()
		return turnfacts.RepoID{}, ctx.Err()
	}
	return r.fakeRepos.Identify(ctx, dir)
}

// The first command that names a clone is judged as that clone's, whose default branch no other repository has. While
// git does not say in time which repository it is, a merge or push there is refused, not judged as the first one's.
func TestCourse_guardIdentifiesTheCloneFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // the deadline passes on the bubble's clock
		base := t.TempDir()
		flowDir, toolDir := filepath.Join(base, "s", "flow"), filepath.Join(base, "s", "tool")
		for _, d := range []string{flowDir, filepath.Join(toolDir, ".git")} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		s := orchestrator()
		s.Dir = filepath.Join(base, "s")
		s.Worktrees[0].Repo, s.Worktrees[0].Path = "trick77/flow", flowDir
		pushes := &fakePushes{by: map[string]turnfacts.PushState{
			flowDir: {Head: "f1", Pushed: "f1", Hook: true}, // nothing of its own: no merge of the first repository is held
			toolDir: {Head: "t1", Hook: true, Ahead: 1},
		}}
		repos := &stalledRepos{fakeRepos: newFakeRepos()}
		repos.ids[toolDir] = turnfacts.RepoID{Top: toolDir, Repo: "trick77/tool", Default: "main"}
		repos.stalled.Store(true)
		r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: newFake(),
			Push: pushes.read, Repos: repos})
		r.waitKind(event.KindCourseUpdated, 1)

		const push = "cd ../tool && git push origin HEAD:main"
		for command, deny := range map[string]bool{
			"cd ../tool && gh pr merge 5":        true,
			push:                                 true,
			"git -C ../tool commit -m 'push it'": false,
			"cd ../tool && git status; echo 'git push'": false,
			push + " 2>&1":           true,
			push + " 2>&1 | tail -3": true,
			push + " # the fix":      true,
			"timeout 600 git -C ../tool push origin HEAD:main":      true,
			"env -C ../tool git push origin HEAD:main":              true,
			"git --git-dir=../tool/.git push origin HEAD:main":      true,
			"GIT_DIR=../tool/.git git push origin HEAD:main":        true,
			"out=$(" + push + " 2>&1)":                              true,
			"cd ../tool && git status 2>&1 | tail -3 # git push":    false,
			"out=$(cd ../tool && git status 2>&1); echo 'git push'": false,
		} {
			v := r.h.CourseCheckIn(command, flowDir)
			if v.Deny != deny || deny && !strings.Contains(v.Reason, "could not read git in "+toolDir) {
				t.Errorf("not identified in time, %q: %+v", command, v)
			}
		}
		repos.stalled.Store(false)
		if v := r.h.CourseCheckIn(push, flowDir); !v.Deny || !strings.Contains(v.Reason, "HEAD t1 of trick77/tool") {
			t.Errorf("the clone's first push to its default branch: %+v", v)
		}
		if v := r.h.CourseCheckIn("out=$("+push+" 2>&1)", flowDir); !v.Deny || !strings.Contains(v.Reason, "HEAD t1 of trick77/tool") {
			t.Errorf("the clone's push in a substitution: %+v", v)
		}

		// A repository the line itself makes is not there yet to be read.
		freshDir := filepath.Join(base, "s", "fresh")
		const clone = "git clone https://github.com/trick77/fresh ../fresh"
		for command, deny := range map[string]bool{
			clone + " && cd ../fresh && git commit --allow-empty -m x && git push origin HEAD:main": true,
			clone + " && timeout 600 git -C ../fresh push origin feature 2>&1 | tail -3":            true,
			clone + "; X=\"a;b\" git -C ../fresh push origin HEAD:main":                             true,
			"cd ../fresh && gh pr merge 5":                                                          true,
			clone + " && cd ../fresh && git status":                                                 false,
			clone + " && git push origin feature":                                                   false,
			"(cd ../fresh && ls); git push origin feature":                                          false,
			"cd ../fresh && ls; X=\"a;b\" git -C ../flow push origin feature":                       false,
			"cd ../fresh && gh pr merge 5 -R trick77/flow":                                          false,
			"cd /tmp && ls; git push origin feature":                                                false,
			"mkdir -p sub && cd sub && git push origin feature":                                     false,
			"cd ../tool/sub && git push origin feature":                                             false,
		} {
			v := r.h.CourseCheckIn(command, flowDir)
			if (v.Deny && strings.Contains(v.Reason, "no repository in "+freshDir)) != deny {
				t.Errorf("no repository there yet, %q: %+v", command, v)
			}
		}
	})
}

// The spec guard's plan_check answers from the fold, over the host's socket: no check pass in the cycle, then one a
// reviewer session's call began.
func TestCourse_planCheck(t *testing.T) {
	s := spec()
	s.Session.Replay, s.Session.ProjectID, s.Session.Spec = false, "p1", true
	dir, err := os.MkdirTemp("", "host") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(dir, "events.jsonl"), Adapter: f})
	r.waitKind(event.KindCourseUpdated, 1)
	l, err := net.Listen("unix", filepath.Join(dir, "h.sock"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = r.h.Serve(ctx, l) }()
	conn, err := net.Dial("unix", filepath.Join(dir, "h.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	enc, dec := json.NewEncoder(conn), json.NewDecoder(bufio.NewReader(conn))
	ask := func() hostproto.Response {
		t.Helper()
		if err := enc.Encode(hostproto.Request{ID: "plan", Op: hostproto.OpPlanCheck}); err != nil {
			t.Fatal(err)
		}
		var resp hostproto.Response
		if err := dec.Decode(&resp); err != nil {
			t.Fatal(err)
		}
		return resp
	}
	if resp := ask(); resp.Error != "" || resp.Plan == nil || resp.Plan.Checked {
		t.Fatalf("before a check: %+v", resp)
	}
	in, _ := json.Marshal(map[string]string{"prompt": "check", "role": "plan-reviewer"})
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "c1", Name: "mcp__flow__create_session",
		Kind: event.ToolKindMCP, Input: in})
	r.waitKind(event.KindToolStarted, 1)
	if resp := ask(); resp.Error != "" || resp.Plan == nil || resp.Plan.Checked {
		t.Fatalf("reviewer call in flight: %+v", resp)
	}
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "c1", Status: event.ToolStatusError})
	r.waitKind(event.KindToolFinished, 1)
	if resp := ask(); resp.Error != "" || resp.Plan == nil || !resp.Plan.Checked {
		t.Fatalf("after the reviewer call: %+v", resp)
	}
}

// A host without a course answers plan_check as one stopping: the hook denies.
func TestCourse_planCheckWithoutACourse(t *testing.T) {
	r := start(t, filepath.Join(t.TempDir(), "events.jsonl"), replay(t))
	if _, ok := r.h.PlanCheck(); ok {
		t.Fatal("a replay session answered plan_check")
	}
}

// An orchestrator from an approved spec: its course begins with the spec, done, and the facts of the first message's
// spec; its start carries the role text without planning. Without the flag (a session logged before it) the planned
// shape and text.
func TestCourse_fromSpec(t *testing.T) {
	s := orchestrator()
	s.Session.FromSpec = true
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
	r.waitKind(event.KindCourseUpdated, 1)
	if _, err := r.h.Command(sendSpec(t, "m1", "Build it")); err != nil {
		t.Fatal(err)
	}
	ref := event.CourseSpec{SessionID: approved.SessionID, Title: approved.Title, Version: approved.Version}
	waittest.For(t, "the spec's facts in course.updated", func() bool {
		steps := lastCourse(t, r.events()).Steps
		return len(steps) > 0 && steps[0].ID == event.CourseStepIdSpec && steps[0].State == event.CourseStateDone &&
			steps[0].Spec != nil && *steps[0].Spec == ref
	})
	if steps := newCourse(orchestrator()).Steps(nil); slices.ContainsFunc(steps,
		func(st event.CourseStep) bool { return st.ID == event.CourseStepIdSpec }) {
		t.Fatalf("spec step without the flag: %+v", steps)
	}

	paths := Paths{Node: layout.NodeBin, Claude: layout.ClaudeCLI, Settings: layout.Settings}
	prompt := func(fromSpec bool) string {
		t.Helper()
		s := orchestrator()
		s.Session.FromSpec = fromSpec
		a, err := newAdapter(s, Pace{}, paths, filepath.Join(t.TempDir(), "events.jsonl"), "1.2.3", nil,
			func() AgentState { return AgentState{} }, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		return claude.NewStartSpec(a.(*claude.Adapter).Config().Session, AgentState{}).RolePrompt
	}
	if p := prompt(true); !strings.Contains(p, "IS the plan") || strings.Contains(p, "- Plan check:") {
		t.Errorf("from a spec: %q", p)
	}
	if p := prompt(false); strings.Contains(p, "IS the plan") || !strings.Contains(p, "- Plan check:") {
		t.Errorf("not from a spec: %q", p)
	}
}

// With no unpushed repo named by git, the refusal names the short HEAD.
func TestRefusal_namesTheUnpushedRepos(t *testing.T) {
	t.Parallel()
	if r := refusal([]event.CourseStepId{event.CourseStepIdGate}, "a1", nil, nil, false, nil, "gh pr merge 3"); !strings.Contains(r, "HEAD a1 (") {
		t.Fatalf("without git: %q", r)
	}
}

// The worktrees a further review has yet to cover are named, one no review named is not.
func TestRefusal_namesTheWorktreesToReview(t *testing.T) {
	t.Parallel()
	for want, missing := range map[string][]string{
		"at level medium, still missing for: /a, /b)": {"/a", "/b"},
		"at level medium, still missing for: /a)":     {"", "/a"},
		"at level medium)":                            {""},
	} {
		r := refusal([]event.CourseStepId{event.CourseStepIdCodeReview}, "a1", nil, nil, false,
			&course.ReviewDebt{Count: 12, Missing: missing}, "gh pr merge 3")
		if !strings.Contains(r, want) {
			t.Errorf("%q: refusal %q", missing, r)
		}
	}
}

// A heavy review whose fixes nobody reviewed: the refusal tells what that review had and asks for the further one, not
// for a first one, also where the refused command holds the first fix itself. The course hands it over with the
// verdict.
func TestCourse_staleReviewRefuses(t *testing.T) {
	const more = " and its fixes were not reviewed (once all fixes are done, run one more code review of the whole diff " +
		"at level medium, still missing for: /w)"
	finding := `{"file": "a.go", "line": 1, "summary": "s"}`
	for name, c := range map[string]struct {
		findings    int
		cut         bool
		fix, refuse string
		want        string
	}{
		"counted": {12, false, "git commit -am fix", "gh pr merge 12 --rebase", "the code review had 12 findings" + more},
		"cut":     {1, true, "git commit -am fix", "gh pr merge 12 --rebase", "the code review's output was cut" + more},
		"commit and merge in one": {12, false, "git status", "git commit -am fix && gh pr merge 12 --rebase",
			"the code review had 12 findings" + more},
	} {
		t.Run(name, func(t *testing.T) {
			g := &fakeGit{}
			g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Hook: true, Ahead: 1})
			f := newFake()
			r := startCfg(t, Config{Spec: orchestrator(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
				Push: g.read})
			r.waitKind(event.KindCourseUpdated, 1)
			f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "u", Name: "Agent", Kind: event.ToolKindSubagent,
				AgentType: "implementer"})
			f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "u", Status: event.ToolStatusOk})
			f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "r", Name: "Skill", Kind: event.ToolKindOther,
				Input: json.RawMessage(`{"skill": "code-review", "args": "high /w origin/master...HEAD"}`)})
			f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "r", Status: event.ToolStatusOk,
				Output: "Result:\n[" + strings.TrimSuffix(strings.Repeat(finding+",", c.findings), ",") + "]", OutputTruncated: c.cut})
			f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "b", Name: "Bash", Kind: event.ToolKindBash,
				Command: c.fix})
			f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "b", Status: event.ToolStatusOk})
			r.waitKind(event.KindToolFinished, 3)
			if v := r.h.courseCheck(c.refuse); !v.Deny || !strings.Contains(v.Reason, c.want) ||
				strings.Contains(v.Reason, "no code review ran") {
				t.Fatalf("verdict %+v", v)
			}
		})
	}
}

// A merge in a repository with a gate but no hook, beside a hooked one: the refusal asks for the hook.
func TestCourse_gatedWithoutAHookBesideAHookedRepo(t *testing.T) {
	s := orchestrator()
	s.Worktrees = append(s.Worktrees, flowdproto.WorktreeState{Repo: "trick77/other", Branch: "flow/demo",
		Path: "/home/flow/work/.sessions/demo/other", BaseRef: "origin/master", BaseSHA: "abc"})
	hooked, hookless := &fakeGit{}, &fakeGit{}
	hooked.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Hook: true, Ahead: 1})
	hookless.set(turnfacts.PushState{Head: "d1", Pushed: "d1", Gated: true, Ahead: 1})
	read := func(ctx context.Context, path, base string) (turnfacts.PushState, error) {
		if path == s.Worktrees[1].Path {
			return hookless.read(ctx, path, base)
		}
		return hooked.read(ctx, path, base)
	}
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Push: read})
	r.waitKind(event.KindCourseUpdated, 1)
	v := r.h.courseCheck("gh pr merge 12 --rebase -R trick77/other")
	if !v.Deny || !strings.Contains(v.Reason, "make hooks") {
		t.Fatalf("verdict %+v", v)
	}
}

// A HEAD pushed with no gate run on record: another push of it runs no gate, so the refusal must not ask for one.
func TestCourse_pushedWithNoGateRun(t *testing.T) {
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Hook: true, Gated: true, Ahead: 1})
	r := startCfg(t, Config{Spec: orchestrator(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: newFake(),
		Push: g.read})
	r.waitKind(event.KindCourseUpdated, 1)
	if v := r.h.courseCheck("gh pr merge 12"); !v.Deny || !strings.Contains(v.Reason, "HEAD c1 of trick77/toolkit was pushed") ||
		strings.Contains(v.Reason, "push that branch") {
		t.Fatalf("verdict %+v", v)
	}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Hook: true, Gated: true, Ran: true, Ahead: 1})
	if v := r.h.courseCheck("gh pr merge 12"); strings.Contains(v.Reason, "no gate run") {
		t.Fatalf("with a run on record: %+v", v)
	}
}

func TestCourse_recoveredAfterRestart(t *testing.T) {
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Hook: true, Ahead: 1})
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := startCfg(t, Config{Spec: orchestrator(), LogPath: path, Adapter: f, Push: g.read})
	f.out <- draft(event.KindCommitsAdded, event.CommitsAdded{Repo: "trick77/toolkit", Count: 1, Ahead: 1, Head: "c1"})
	r.waitKind(event.KindCommitsAdded, 1)
	_, _ = r.h.Command(cmd(t, "o1", event.CmdCourseOverride, event.CourseOverride{Head: "c1"}))
	r.waitKind(event.KindCourseOverridden, 1)
	r.stop()

	r2 := startCfg(t, Config{Spec: orchestrator(), LogPath: path, Adapter: newFake(), Push: g.read, Root: r.root})
	if v := r2.h.courseCheck("gh pr merge 3"); v.Deny {
		t.Fatalf("override lost over the restart: %+v", v)
	}
	g.set(turnfacts.PushState{Head: "c9", Pushed: "c9", Hook: true, Ahead: 1})
	if v := r2.h.courseCheck("gh pr merge 3"); !v.Deny {
		t.Fatal("the commit before the restart did not count")
	}
}

// A push in the background whose end the log lacks died with the agent process: after a restart its gate runs no more.
func TestCourse_recoveredWithABackgroundPush(t *testing.T) {
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Hook: true, Ahead: 1})
	path := filepath.Join(t.TempDir(), "events.jsonl")
	f := newFake()
	r := startCfg(t, Config{Spec: orchestrator(), LogPath: path, Adapter: f, Push: g.read})
	gate := func(r *rig) event.CourseState {
		r.h.mu.Lock()
		defer r.h.mu.Unlock()
		steps := r.h.courseNow().Steps
		i := slices.IndexFunc(steps, func(s event.CourseStep) bool { return s.ID == event.CourseStepIdGate })
		if i < 0 {
			t.Fatalf("no gate in %+v", steps)
		}
		return steps[i].State
	}
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "p", Name: "Bash", Kind: event.ToolKindBash,
		Command: "git push origin flow/demo"})
	started := draft(event.KindTaskStarted, event.TaskStarted{TaskID: "b1", Kind: event.TaskKindShell, Background: true})
	started.ParentTool = "p"
	f.out <- started
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "p", Status: event.ToolStatusOk})
	r.waitKind(event.KindToolFinished, 1)
	waittest.For(t, "the gate running", func() bool { return gate(r) == event.CourseStateRunning })
	r.stop()

	r2 := startCfg(t, Config{Spec: orchestrator(), LogPath: path, Adapter: newFake(), Push: g.read, Root: r.root})
	waittest.For(t, "git read after the restart", func() bool {
		r2.h.mu.Lock()
		defer r2.h.mu.Unlock()
		return r2.h.courseGit != nil
	})
	if s := gate(r2); s != event.CourseStatePending {
		t.Fatalf("gate %s after the restart, want pending", s)
	}
}

// A course that quotes a secret is logged masked, and read back from the log, as a start does, it is still the last
// one logged: the same course is not logged again.
func TestCourse_maskedIsNotLoggedAgain(t *testing.T) {
	f, s := newFake(), orchestrator()
	s.Session.FromSpec = true // every run is a unit, its title the agent's words
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
		Secrets: [][]byte{[]byte(secretValue)}})
	r.waitKind(event.KindCourseUpdated, 1) // the start's
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "u1", Name: "Agent", Kind: event.ToolKindSubagent,
		AgentType: "implementer", Description: "use " + secretValue})
	logged := last(t, r.waitKind(event.KindCourseUpdated, 2), event.KindCourseUpdated)
	isMasked(t, logged, secretValue)

	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	before := r.h.courseLast
	r.h.courseApply(logged)
	if !bytes.Equal(before, r.h.courseLast) {
		t.Errorf("read back %s, written %s", r.h.courseLast, before)
	}
}

// The course cuts a rejection's reason: a secret on the cut is masked before, or its first half is logged.
func TestCourse_masksAReasonBeforeItsCut(t *testing.T) {
	block := "VERDICTS: 1\n1 rejected → " + strings.Repeat("x", 290) + secretValue
	plan, err := json.Marshal(map[string]string{"plan": "# Plan\n\n" + block})
	if err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]event.EventDraft{
		"text": draft(event.KindAssistantText, event.AssistantText{BlockID: "b1", Text: block}),
		"plan": draft(event.KindToolStarted, event.ToolStarted{ToolID: "x1", Name: "ExitPlanMode",
			Kind: event.ToolKindPlan, Input: plan}),
	} {
		t.Run(name, func(t *testing.T) { masksAReason(t, d) })
	}
}

func masksAReason(t *testing.T, verdict event.EventDraft) {
	f := newFake()
	r := startCfg(t, Config{Spec: orchestrator(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
		Secrets: [][]byte{[]byte(secretValue)}})
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "pr1", Name: "Agent", Kind: event.ToolKindSubagent,
		AgentType: "plan-reviewer"})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "pr1", Status: event.ToolStatusOk,
		Output: "OBJECTIONS: 1\n1. a"})
	f.out <- verdict
	var c event.CourseUpdated
	waittest.For(t, "the verdict in the course", func() bool {
		evs := r.events()
		if count(evs, event.KindCourseUpdated) == 0 {
			return false
		}
		c = lastCourse(t, evs)
		return len(c.Objections) == 1 && c.Objections[0].Verdict != ""
	})
	if strings.Contains(c.Objections[0].Reason, secretValue[:8]) {
		t.Error("the reason holds the head of the secret")
	}
}

// The logged plan has no VERDICTS block once the course has the verdicts; one it could not use stays with the plan.
func TestCourse_planLoggedWithoutItsVerdicts(t *testing.T) {
	const plan = "# Plan\n\nVERDICTS: 1\n1 taken"
	in, err := json.Marshal(map[string]string{"plan": plan})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, answer string
		input        json.RawMessage
		want         string
	}{
		{"judged", "OBJECTIONS: 1\n1. a", in, "# Plan\n"},
		{"no objection to judge", "I would not do that.", in, plan},
		{"a call without the plan", "OBJECTIONS: 1\n1. a", json.RawMessage(`{}`), plan},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake()
			r := startCfg(t, Config{Spec: orchestrator(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
			if _, err := r.h.Command(send(t, "m1", "go")); err != nil {
				t.Fatal(err)
			}
			<-f.got
			f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "pr1", Name: "Agent",
				Kind: event.ToolKindSubagent, AgentType: "plan-reviewer"})
			f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "pr1", Status: event.ToolStatusOk,
				Output: c.answer})
			f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "x1", Name: "ExitPlanMode",
				Kind: event.ToolKindPlan, Input: c.input})
			f.out <- draft(event.KindPlanProposed, event.PlanProposed{RequestID: "p1", ToolID: "x1", Plan: plan})
			var p event.PlanProposed
			e := last(t, r.waitKind(event.KindPlanProposed, 1), event.KindPlanProposed)
			if err := json.Unmarshal(e.Data, &p); err != nil {
				t.Fatal(err)
			}
			if p.Plan != c.want {
				t.Errorf("logged plan %q, want %q", p.Plan, c.want)
			}
		})
	}
}

// A standard session keeps a ship course: its merge, release and deploy, git's word per worktree; no guard stops its
// merge and no override is taken. One another session started and a replay keep none.
func TestCourse_shipSession(t *testing.T) {
	s := spec()
	s.Session.Replay, s.Session.ProjectID = false, "p1"
	if !shipOn(s) || courseOn(s) {
		t.Fatal("a standard session keeps no ship course")
	}
	kid := s
	kid.Session.ParentID = "p"
	if shipOn(kid) || shipOn(spec()) || shipOn(orchestrator()) {
		t.Fatal("ship course for a started session, a replay or an orchestrator")
	}
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Ahead: 1})
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Push: g.read})
	r.waitKind(event.KindCourseUpdated, 1)
	waittest.For(t, "git's word in the ship course", func() bool {
		c := lastCourse(t, r.events())
		return c.Ship && len(c.Work) == 1 && c.Work[0] == event.CourseWork{Repo: "trick77/toolkit", Ahead: 1, Pushed: true}
	})
	if v := r.h.courseCheck("gh pr merge 12 --rebase"); v.Deny {
		t.Fatalf("a ship course's merge refused: %+v", v)
	}
	if _, err := r.h.Command(cmd(t, "o1", event.CmdCourseOverride, event.CourseOverride{Head: "c1"})); err == nil {
		t.Fatal("an override taken by a ship course")
	}
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "m", Name: "Bash", Kind: event.ToolKindBash,
		Command: "gh pr merge 12 --rebase"})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "m", Status: event.ToolStatusOk})
	waittest.For(t, "the merge in the ship course", func() bool {
		c := lastCourse(t, r.events())
		i := slices.IndexFunc(c.Steps, func(s event.CourseStep) bool { return s.ID == event.CourseStepIdMerge })
		return i >= 0 && c.Steps[i].State == event.CourseStateDone && c.Ship
	})
	if slices.ContainsFunc(r.events(), func(e event.Event) bool { return e.Kind == event.KindCourseRefused }) {
		t.Fatal("a ship course logged a refusal")
	}
}

// An orchestrator forked from its spec session has a course from the spec (spec done) and knows the spec session's
// shared worktrees: its code review and gate stamps hold a merge until both land.
func TestCourse_orchestratorForkSharedWorktrees(t *testing.T) {
	s := orchestrator()
	s.Session.FromSpec = true
	s.Session.WorkIn, s.Session.SpecID, s.Session.ForkOf = "spec1", "spec1", "spec1"
	s.Worktrees = nil
	s.Shared = []flowdproto.WorktreeState{{Repo: "trick77/toolkit", Branch: "flow/x", Path: "/w/toolkit",
		BaseRef: "origin/master"}}
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Hook: true, Ahead: 1})
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Push: g.read})
	r.waitKind(event.KindCourseUpdated, 1)
	c := lastCourse(t, r.events())
	if len(c.Steps) == 0 || c.Steps[0].ID != event.CourseStepIdSpec || c.Steps[0].State != event.CourseStateDone {
		t.Fatalf("steps %+v, want spec done first", c.Steps)
	}
	r.h.mu.Lock()
	repo := r.h.course.MainRepo()
	r.h.mu.Unlock()
	if repo != "trick77/toolkit" {
		t.Fatalf("course repo %q, want the shared worktree's", repo)
	}
	v := r.h.courseCheck("gh pr merge 12 --rebase")
	if !v.Deny || !strings.Contains(v.Reason, "code review") || !strings.Contains(v.Reason, "gate") {
		t.Fatalf("verdict %+v, want code review and gate missing", v)
	}
	refEvs := r.waitKind(event.KindCourseRefused, 1)
	var ref event.CourseRefused
	for _, e := range refEvs {
		if e.Kind == event.KindCourseRefused {
			_ = json.Unmarshal(e.Data, &ref)
		}
	}
	if !slices.Contains(ref.Missing, event.CourseStepIdCodeReview) || !slices.Contains(ref.Missing, event.CourseStepIdGate) {
		t.Fatalf("refusal missing %v", ref.Missing)
	}
	// The code review stamp lands.
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "r1", Name: "Skill", Kind: event.ToolKindOther,
		Input: []byte(`{"skill":"code-review","args":"high"}`)})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "r1", Status: event.ToolStatusOk, Output: "Result: []"})
	waittest.For(t, "code review done", func() bool {
		for _, st := range lastCourse(t, r.events()).Steps {
			if st.ID == event.CourseStepIdCodeReview && st.State == event.CourseStateDone {
				return true
			}
		}
		return false
	})
	// The gate stamp lands: git says HEAD is pushed and the pre-push hook passed.
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Hook: true, Ahead: 1})
	f.out <- draft(event.KindCommitsAdded, event.CommitsAdded{Repo: "trick77/toolkit", Count: 1, Ahead: 1, Head: "c1"})
	r.waitKind(event.KindCommitsAdded, 1)
	waittest.For(t, "gate done", func() bool {
		for _, st := range lastCourse(t, r.events()).Steps {
			if st.ID == event.CourseStepIdGate && st.State == event.CourseStateDone {
				return true
			}
		}
		return false
	})
	if v := r.h.courseCheck("gh pr merge 12 --rebase"); v.Deny {
		t.Fatalf("merge refused after review and gate: %+v", v)
	}
}

// An orchestrator fork's shared worktrees take the course path of a logged worktree.added: a merge is pinned and the
// release waits for the tag that holds it, as for an orchestrator with a worktree of its own.
func TestCourse_orchestratorForkSharedWorktreePinAndTag(t *testing.T) {
	s := orchestrator()
	s.Session.FromSpec = true
	s.Session.WorkIn, s.Session.SpecID, s.Session.ForkOf = "spec1", "spec1", "spec1"
	s.Worktrees = nil
	s.Shared = []flowdproto.WorktreeState{{Repo: "trick77/toolkit", Branch: "flow/x", Path: "/w/toolkit",
		BaseRef: "origin/master"}}
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Hook: true, Ahead: 1})
	repos := newFakeRepos()
	repos.tip = "m1"
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
		Push: g.read, Repos: repos})
	r.waitKind(event.KindCourseUpdated, 1)

	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "m", Name: "Bash", Kind: event.ToolKindBash,
		Command: "gh pr merge 12 --rebase"})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "m", Status: event.ToolStatusOk})
	pinned := payloads[event.CoursePinned](t, r.waitKind(event.KindCoursePinned, 1), event.KindCoursePinned)
	if len(pinned) != 1 || pinned[0].Repo != "trick77/toolkit" || pinned[0].Commit != "m1" {
		t.Fatalf("pinned %+v", pinned)
	}
	repos.set(func(r *fakeRepos) {
		r.tags = []turnfacts.Tag{{Name: "v1.2.3", SHA: "t1"}}
		r.holds["m1>t1"] = true
	})
	r.h.tags.poke()
	r.waitKind(event.KindCourseTagged, 1)
	waittest.For(t, "release done by the tag", func() bool {
		for _, st := range lastCourse(t, r.events()).Steps {
			if st.ID == event.CourseStepIdRelease && st.State == event.CourseStateDone {
				return true
			}
		}
		return false
	})
}

// aheadRepo is an orchestrator whose worktree is a real repository one commit ahead of its base, and its HEAD: the
// risk is read for the commits git names.
func aheadRepo(t *testing.T) (Spec, string) {
	t.Helper()
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=flow test", "-c", "user.email=flow@test.invalid"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main", ".")
	git("commit", "-q", "--allow-empty", "-m", "first")
	git("branch", "base")
	git("commit", "-q", "--allow-empty", "-m", "second")
	s := orchestrator()
	s.Worktrees[0].Path, s.Worktrees[0].BaseRef = dir, "base"
	return s, git("rev-parse", "HEAD")
}

// A risk that cannot be read is left out, and the course and the guard say what they say without a reader.
func TestCourse_riskReadFails(t *testing.T) {
	s, head := aheadRepo(t)
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: head, Pushed: head, Hook: true, Ahead: 1})
	read := make(chan struct{}, 100)
	run := func(repos turnfacts.RepoGit) (string, hostproto.CourseVerdict) {
		r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: newFake(),
			Push: g.read, Repos: repos})
		waittest.For(t, "git in the course", func() bool {
			evs := r.events()
			return slices.ContainsFunc(evs, func(e event.Event) bool { return e.Kind == event.KindCourseUpdated }) &&
				len(lastCourse(t, evs).Work) == 1
		})
		c := lastCourse(t, r.events())
		var b strings.Builder
		fmt.Fprintf(&b, "%+v risk %v gate %q", c.Work[0], c.Work[0].Risk, c.GateLine)
		for _, st := range c.Steps {
			fmt.Fprintf(&b, " %s=%s", st.ID, st.State)
		}
		return b.String(), r.h.courseCheck("gh pr merge 12 --rebase")
	}
	want, verdict := run(newFakeRepos())
	got, v := run(&riskRepos{RepoGit: newFakeRepos(), wait: waittest.HangGuard,
		read: func(context.Context, string, string) (*event.CourseRisk, error) {
			read <- struct{}{}
			return nil, errors.New("git broke")
		}})
	waittest.Recv(t, "the failing read", read)
	if got != want || v != verdict {
		t.Fatalf("with a failing reader %s, %+v\nwithout one %s, %+v", got, v, want, verdict)
	}
}

// The merge guard answers while a risk is being read, and hands on the one remembered for the same commits.
func TestCourse_guardDoesNotWaitForTheRisk(t *testing.T) {
	s, head := aheadRepo(t)
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: head, Hook: true, Ahead: 1})
	entered, block := make(chan struct{}, 100), make(chan struct{})
	release := sync.OnceFunc(func() { close(block) })
	t.Cleanup(release)
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: newFake(), Push: g.read,
		Repos: &riskRepos{RepoGit: newFakeRepos(), wait: waittest.HangGuard,
			read: func(context.Context, string, string) (*event.CourseRisk, error) {
				entered <- struct{}{}
				<-block
				return &event.CourseRisk{Level: event.CourseRiskLevelLook, Items: []event.CourseRiskItem{}}, nil
			}}})
	waittest.Recv(t, "the risk read", entered)
	check := func() {
		t.Helper()
		answered := make(chan hostproto.CourseVerdict, 1)
		go func() { answered <- r.h.courseCheck("gh pr merge 12 --rebase") }()
		if v := waittest.Recv(t, "the guard's answer", answered); !v.Deny || !strings.Contains(v.Reason, "the gate has not passed") {
			t.Fatalf("verdict %+v", v)
		}
	}
	check()
	release()
	hasRisk := func() bool {
		w := lastCourse(t, r.events()).Work
		return len(w) == 1 && w[0].Risk != nil && w[0].Risk.Level == event.CourseRiskLevelLook
	}
	waittest.For(t, "the risk in the course", hasRisk)
	// Newly pushed, so the course is logged again with what this very read brings.
	g.set(turnfacts.PushState{Head: head, Pushed: head, Hook: true, Ahead: 1})
	if r.h.courseCheck("gh pr merge 12 --rebase"); !lastCourse(t, r.events()).Work[0].Pushed || !hasRisk() {
		t.Fatalf("after the guard's read: %+v", lastCourse(t, r.events()).Work)
	}
}

// A build forked from its spec session logs no worktree.added: its ship course takes the spec's worktrees, so a push
// to their default branch is its merge and git is read in them.
func TestCourse_shipForkSharedWorktrees(t *testing.T) {
	s := forkSpec()
	s.Session.Replay, s.Session.ProjectID = false, "p1"
	s.Shared = []flowdproto.WorktreeState{{Repo: "trick77/toolkit", Branch: "flow/x", Path: "/w/toolkit",
		BaseRef: "origin/master"}}
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Ahead: 1})
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Push: g.read})
	waittest.For(t, "the spec's worktree in the ship course", func() bool {
		c := lastCourse(t, r.events())
		return c.Ship && len(c.Work) == 1 && c.Work[0].Repo == "trick77/toolkit"
	})
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "p", Name: "Bash", Kind: event.ToolKindBash,
		Command: "git push origin HEAD:master"})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "p", Status: event.ToolStatusOk})
	waittest.For(t, "the push to the default branch as the merge", func() bool {
		c := lastCourse(t, r.events())
		i := slices.IndexFunc(c.Steps, func(s event.CourseStep) bool { return s.ID == event.CourseStepIdMerge })
		return i >= 0 && c.Steps[i].State == event.CourseStateDone
	})
}
