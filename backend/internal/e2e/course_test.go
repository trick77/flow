package e2e

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
)

const branch = "flow/e2e"

// gate is the pre-push hook: red while the worktree holds a file named red. It leaves the record ship leaves
// (turnfacts.CheckRuns), numbered in place of the start in nanoseconds.
const gate = `#!/bin/sh
result=pass
[ -e red ] && result=fail
dir=$(git rev-parse --git-path ship/runs)
mkdir -p "$dir"
n=$(($(cat "$dir/../n" 2>/dev/null || echo 0) + 1))
echo $n > "$dir/../n"
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
printf '{"head":"%s","started":"%s","ended":"%s","result":"%s","steps":[{"name":"test","status":"%s"}]}' \
	"$(git rev-parse HEAD)" "$now" "$now" $result $result > "$dir/$(printf %019d $n).json"
echo "gate: $result"
[ $result = pass ]
`

func (r *rig) git(dir string, args ...string) string {
	r.t.Helper()
	return run(r.t, dir, r.env(), "git", args...)
}

// gitRepo makes owner/name with one commit on master, its bare origin, and the session's worktree on branch. origin
// carries its GitHub address, which git maps to the bare repository: the host reads owner/name from it.
func (r *rig) gitRepo(repo string) flowdproto.WorktreeState {
	r.t.Helper()
	name := filepath.Base(repo)
	bare, clone, wt := filepath.Join(r.dir, "origin", repo+".git"), filepath.Join(r.dir, "clone", name),
		filepath.Join(r.dir, "work", name)
	for k, v := range map[string]string{"user.name": "e2e", "user.email": "e2e@example.invalid",
		"init.defaultBranch": "master",
		"url." + filepath.Join(r.dir, "origin") + "/.insteadOf": "https://github.com/"} {
		r.git(r.dir, "config", "--global", k, v)
	}
	r.git(r.dir, "init", "-q", "--bare", bare)
	r.git(r.dir, "clone", "-q", "https://github.com/"+repo+".git", clone)
	for file, content := range map[string]string{"clone/" + name + "/ship.yaml": "visibility: public\n",
		"clone/" + name + "/.git/hooks/pre-push": gate} {
		r.write(file, content, 0o700)
	}
	r.git(clone, "add", "-A")
	r.git(clone, "commit", "-qm", "start")
	r.git(clone, "push", "-q", "origin", "HEAD:master")
	r.git(clone, "remote", "set-head", "origin", "master")
	r.git(clone, "worktree", "add", "-q", "-b", branch, wt, "origin/master")
	return flowdproto.WorktreeState{Repo: repo, Branch: branch, Path: wt, BaseRef: "origin/master",
		BaseSHA: r.git(wt, "rev-parse", "HEAD")}
}

// orchestrated makes the session an orchestrator that plans first, in a worktree of each repository. It runs on Opus,
// not on the composition's own model: the owner's decision for this run.
func orchestrated(repos ...string) func(*rig) {
	return func(r *rig) {
		for _, repo := range repos {
			r.spec.Worktrees = append(r.spec.Worktrees, r.gitRepo(repo))
		}
		r.spec.Cwd = r.spec.Dir
		if len(repos) == 1 {
			r.spec.Cwd = r.spec.Worktrees[0].Path
		}
		s := &r.spec.Session
		s.ProjectID, s.Role, s.Composition, s.Mode = "p1", claude.RoleOrchestrator, "orchestrated", event.PermissionModePlan
		s.Agents = []flowdproto.AgentSpec{{Name: "Explore", Model: "sonnet"}, {Name: "implementer", Model: "opus"},
			{Name: "plan-reviewer", Model: "opus"}, {Name: claude.CodeReviewer, Model: "opus"}}
	}
}

// begin starts an orchestrated session on the script.
func begin(t *testing.T, repos []string, steps ...[]step) *rig {
	t.Helper()
	fixedOnly(t)
	t.Parallel()
	r := &rig{}
	m := orchestra(t, r, steps...)
	r.init(t, m.URL, orchestrated(repos...))
	t.Cleanup(func() {
		for _, u := range m.unanswered() {
			t.Errorf("no scripted answer for: %s", u)
		}
	})
	r.start()
	return r
}

// turn sends an owner's message and waits for the end of its turn.
func (r *rig) turn(s string) {
	r.t.Helper()
	n := r.count(event.KindTurnEnded)
	r.say(s)
	r.ended(n + 1)
}

// ended waits for the n-th turn's end, which must be a clean one.
func (r *rig) ended(n int) {
	r.t.Helper()
	r.wait("the turn's end", func() bool { return r.count(event.KindTurnEnded) >= n })
	var end event.TurnEnded
	r.last(event.KindTurnEnded, &end)
	if end.Outcome != event.TurnOutcomeCompleted {
		r.dump()
		r.t.Fatalf("turn ended %s %s", end.Outcome, end.ErrorCode)
	}
}

// askPlan sends the request and waits for the plan.
func (r *rig) askPlan() {
	r.t.Helper()
	r.say("Write the files.")
	r.wait("the plan", func() bool { return r.count(event.KindPlanProposed) == 1 })
}

func (r *rig) approve() {
	r.t.Helper()
	var plan event.PlanProposed
	r.last(event.KindPlanProposed, &plan)
	r.command(event.CmdPlanReply, event.PlanReply{RequestID: plan.RequestID, Decision: event.PlanReplyDecisionApproved,
		Mode: event.PermissionModeAuto})
}

// course is the state of every step, a repository's own as "<step> <repo>".
func (r *rig) course() map[string]event.CourseState {
	r.t.Helper()
	var c event.CourseUpdated
	r.last(event.KindCourseUpdated, &c)
	out := map[string]event.CourseState{}
	for _, s := range c.Steps {
		k := string(s.ID)
		if s.Repo != "" {
			k += " " + s.Repo
		}
		out[k] = s.State
	}
	return out
}

// reaches waits until each named step is in its state: git and origin's tags are read beside the turn.
func (r *rig) reaches(want map[string]event.CourseState) {
	r.t.Helper()
	defer func() {
		if r.t.Failed() {
			r.t.Logf("course %v, want %v", r.course(), want)
		}
	}()
	r.wait("the course", func() bool {
		got := r.course()
		for k, s := range want {
			if got[k] != s {
				return false
			}
		}
		return true
	})
}

// refused is what each refused merge missed, in order.
func (r *rig) refused() [][]event.CourseStepId {
	r.t.Helper()
	var out [][]event.CourseStepId
	for _, e := range r.events() {
		if e.Kind != event.KindCourseRefused {
			continue
		}
		p, err := e.Payload()
		c, ok := p.(*event.CourseRefused)
		if err != nil || !ok {
			r.t.Fatalf("event %d: %v", e.Seq, err)
		}
		out = append(out, c.Missing)
	}
	return out
}

func (r *rig) wantRefused(want ...[]event.CourseStepId) {
	r.t.Helper()
	if got := r.refused(); !slices.EqualFunc(got, want, slices.Equal) {
		r.t.Errorf("refused merges missed %v, want %v", got, want)
	}
}

// onOrigin is the commit origin's ref points at.
func (r *rig) onOrigin(repo, ref string) string {
	r.t.Helper()
	return r.git(filepath.Join(r.dir, "origin", repo+".git"), "rev-parse", ref)
}

const (
	stDone    = event.CourseStateDone
	stPending = event.CourseStatePending
	stFailed  = event.CourseStateFailed
)

// built are two units in one wave, each committed.
var built = []step{
	do(unit("one.txt"), unit("two.txt")),
	bash("git add one.txt && git commit -qm one && git add two.txt && git commit -qm two"),
}

const (
	pushBranch = "git push origin " + branch
	merge      = "git push origin HEAD:master"
	release    = "git tag v0.1.0 && git push origin v0.1.0"
)

var shipped = map[string]event.CourseState{"plan": stDone, "plan_check": stDone, "units": stDone, "code_review": stDone,
	"gate": stDone, "merge": stDone, "release": stDone}

// From the request to the release in one go; a merge tried before the review and the gate is refused.
func TestCourse(t *testing.T) {
	r := begin(t, []string{"e2e/app"}, planned, built, []step{
		bash(merge),
		do(review(".")),
		do(unit("fix.txt")),
		bash("git add fix.txt && git commit -qm fix"),
		bash(pushBranch),
		bash(merge),
		bash(release),
		say("Done."),
	})
	r.askPlan()
	r.approve()
	r.ended(1)
	r.reaches(shipped)
	r.reaches(map[string]event.CourseState{"fixes": stDone})
	r.wantRefused([]event.CourseStepId{event.CourseStepIdCodeReview, event.CourseStepIdGate})
	head := r.git(r.spec.Cwd, "rev-parse", "HEAD")
	if m, v := r.onOrigin("e2e/app", "master"), r.onOrigin("e2e/app", "v0.1.0"); m != head || v != head {
		t.Errorf("origin has master %s, v0.1.0 %s; HEAD is %s", m, v, head)
	}
	var c event.CourseUpdated
	r.last(event.KindCourseUpdated, &c)
	for _, s := range c.Steps {
		want := map[event.CourseStepId]int{event.CourseStepIdUnits: 2, event.CourseStepIdCodeReview: 1, event.CourseStepIdFixes: 1}
		if n, ok := want[s.ID]; ok && s.Count != n {
			t.Errorf("%s counts %d, want %d", s.ID, s.Count, n)
		}
	}
}

// The host stops while the plan waits, between build and merge, and after the release: the course read back from the
// log is the one it had, and the run goes on.
func TestCourse_restarts(t *testing.T) {
	r := begin(t, []string{"e2e/app"}, planned, built, []step{
		do(review(".")),
		bash(pushBranch),
		say("Built."),
		say("Still here."),
		bash(merge),
		bash(release),
		say("Released."),
		say("Still here."),
	})
	r.askPlan()
	r.restart()
	r.approve()
	r.wait("the build's end", func() bool {
		var a event.AssistantText
		if r.count(event.KindAssistantText) == 0 {
			return false
		}
		r.last(event.KindAssistantText, &a)
		return a.Text == "Built."
	})
	r.ended(r.count(event.KindTurnStarted))
	built := map[string]event.CourseState{"plan": stDone, "plan_check": stDone, "units": stDone, "code_review": stDone,
		"gate": stDone, "merge": stPending, "release": stPending}
	r.reaches(built)
	r.restart()
	r.turn("Are you there?")
	r.reaches(built)
	r.turn("Release it.")
	r.reaches(shipped)
	r.restart()
	r.turn("Are you there?")
	r.reaches(shipped)
	r.wantRefused()
}

// A red gate stops the push and the merge; green, both go through.
func TestCourse_failedGate(t *testing.T) {
	r := begin(t, []string{"e2e/app"}, planned, built, []step{
		do(review(".")),
		bash(pushBranch),
		bash(merge),
		say("The gate is red."),
		bash(pushBranch),
		bash(merge),
		say("Merged."),
	})
	r.write("work/app/red", "", 0o600)
	start := r.onOrigin("e2e/app", "master")
	r.askPlan()
	r.approve()
	r.ended(1)
	r.reaches(map[string]event.CourseState{"code_review": stDone, "gate": stFailed})
	r.wantRefused([]event.CourseStepId{event.CourseStepIdGate})
	if m := r.onOrigin("e2e/app", "master"); m != start {
		t.Errorf("master moved to %s behind a red gate", m)
	}
	if err := os.Remove(filepath.Join(r.dir, "work/app/red")); err != nil {
		t.Fatal(err)
	}
	r.turn("Fixed, go on.")
	r.reaches(map[string]event.CourseState{"gate": stDone, "merge": stDone, "release": stPending})
}

// Master moved: the rebased commits no gate has seen are refused until the branch is pushed again.
func TestCourse_rebase(t *testing.T) {
	r := begin(t, []string{"e2e/app"}, planned, built, []step{
		do(review(".")),
		bash(pushBranch),
		say("Built."),
		bash("git fetch -q origin && git rebase -q origin/master"),
		bash(merge),
		bash("git push --force-with-lease origin " + branch),
		bash(merge),
		bash(release),
		say("Released."),
	})
	r.askPlan()
	r.approve()
	r.ended(1)
	r.reaches(map[string]event.CourseState{"gate": stDone})
	clone := filepath.Join(r.dir, "clone", "app")
	r.write("clone/app/other.txt", "other\n", 0o600)
	r.git(clone, "add", "other.txt")
	r.git(clone, "commit", "-qm", "other")
	r.git(clone, "push", "-q", "origin", "HEAD:master")
	r.turn("Release it.")
	r.reaches(shipped)
	r.wantRefused([]event.CourseStepId{event.CourseStepIdGate})
}

// Two repositories: each has its own gate, merge and release; the first one's do not let the second merge.
func TestCourse_twoRepositories(t *testing.T) {
	in := func(dir, args string) string { return "git -C " + dir + " " + args }
	commit := func(dir, file string) string {
		return in(dir, "add "+file) + " && " + in(dir, "commit -qm "+file)
	}
	r := begin(t, []string{"e2e/app", "e2e/lib"}, planned, []step{
		do(unit("app/one.txt"), unit("lib/two.txt")),
		bash(commit("app", "one.txt") + " && " + commit("lib", "two.txt")),
		do(review("app"), review("lib")),
		bash(in("app", "push origin "+branch)),
		bash(in("app", "push origin HEAD:master")),
		bash(in("lib", "push origin HEAD:master")), // its own gate has not run
		say("One is merged."),
		bash(in("lib", "push origin "+branch)),
		bash(in("lib", "push origin HEAD:master")),
		say("Both are merged."),
	})
	r.askPlan()
	r.approve()
	r.ended(1)
	r.reaches(map[string]event.CourseState{"code_review": stDone, "gate e2e/app": stDone, "merge e2e/app": stDone,
		"merge e2e/lib": event.CourseStateRefused})
	r.wantRefused([]event.CourseStepId{event.CourseStepIdGate})
	r.turn("The other one too.")
	r.reaches(map[string]event.CourseState{"gate e2e/app": stDone, "merge e2e/app": stDone, "gate e2e/lib": stDone,
		"merge e2e/lib": stDone})
	for _, wt := range r.spec.Worktrees {
		if head := r.git(wt.Path, "rev-parse", "HEAD"); r.onOrigin(wt.Repo, "master") != head {
			t.Errorf("%s: master is not at HEAD", wt.Repo)
		}
	}
}
