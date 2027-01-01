package sessions

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
)

// fakePulls is GitHub: open holds the pull requests that wait for a merge (the others are closed), past what it says
// of a failed run, by its page: done, or running again (false); a run not in it is still failed. down fails every
// call; asked counts the calls per pull request number and run.
type fakePulls struct {
	mu    sync.Mutex
	open  map[apitypes.OpenPull]bool
	past  map[string]bool
	down  bool
	asked map[any]int
}

func (f *fakePulls) PullState(_ context.Context, repo string, number int) (bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked[number]++
	if f.down {
		return false, false, errors.New("503")
	}
	open := f.open[apitypes.OpenPull{Repo: repo, Number: number}]
	return open, !open, nil
}

func (f *fakePulls) RunPast(_ context.Context, run string, failed time.Time) (bool, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked[run]++
	if f.down || failed.IsZero() {
		return false, false, errors.New("503")
	}
	done, past := f.past[run]
	return past, done, nil
}

func (f *fakePulls) set(p apitypes.OpenPull, open, down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open[p], f.down = open, down
}

// calls is how often GitHub was asked about what, since the last calls.
func (f *fakePulls) calls() map[any]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.asked
	f.asked = map[any]int{}
	return out
}

const onePull = `{"steps":[],"pull":{"number":7}}`

// pullRig is a rig with a clock and a GitHub on which toolkit #7 is open.
func pullRig(t *testing.T) (*rig, *fakePulls, *time.Time) {
	t.Helper()
	r := newRig(t)
	now := time.Now()
	f := &fakePulls{open: map[apitypes.OpenPull]bool{{Repo: "trick77/toolkit", Number: 7}: true},
		past: map[string]bool{}, asked: map[any]int{}}
	r.svc.Now = func() time.Time { return now }
	r.svc.PullState, r.svc.RunPast = f.PullState, f.RunPast
	return r, f, &now
}

// pullRow adds a main session at rest with one worktree of toolkit per path and the course.
func pullRow(t *testing.T, r *rig, id, course string, repos ...string) {
	t.Helper()
	var wts []Worktree
	for _, repo := range repos {
		wts = append(wts, Worktree{ID: id + repo, SessionID: id, RepoID: repo, Branch: "b", Path: "/w/" + id + repo,
			BaseRef: "origin/master"})
	}
	if err := r.svc.Store.Create(t.Context(), Session{ID: id, ProjectID: "p1", Name: id, Provider: "claude", Model: "m",
		Mode: "auto", Branch: "b"}, wts); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), id, Mirror{LastSeq: 1, Status: "done", Course: course}); err != nil {
		t.Fatal(err)
	}
}

func summaryOf(t *testing.T, r *rig, id string) apitypes.SessionSummary {
	t.Helper()
	se, err := r.svc.Store.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	sum, err := r.svc.Summary(t.Context(), se)
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func readPulls(t *testing.T, r *rig) {
	t.Helper()
	if err := r.svc.readPulls(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// What the course holds as not merged counts only with GitHub's word that it is open, and only with its repository.
func TestOpenPulls(t *testing.T) {
	r, f, _ := pullRig(t)
	toolkit, ship := apitypes.OpenPull{Repo: "trick77/toolkit", Number: 7}, apitypes.OpenPull{Repo: "trick77/ship", Number: 9}
	f.set(ship, true, false)
	want := map[string][]apitypes.OpenPull{}
	row := func(id, course string, open []apitypes.OpenPull, repos ...string) {
		pullRow(t, r, id, course, repos...)
		want[id] = open
	}
	row("one", onePull, []apitypes.OpenPull{toolkit}, "r1")
	row("merged", `{"steps":[],"pull":{"number":7,"mergedAt":"2026-12-23T10:00:00Z"}}`, nil, "r1")
	row("merged just now", `{"steps":[],"pull":{"number":7,"mergedAt":"2026-12-23T10:00:00Z"},`+
		`"opened":[{"repo":"trick77/toolkit","number":7}]}`, nil, "r1")
	row("closed", `{"steps":[],"pull":{"number":8}}`, nil, "r1")
	row("unknown repo", onePull, nil, "r1", "r2")
	row("several", `{"steps":[],"pull":{"number":7},"pulls":[{"number":7,"repo":"trick77/toolkit",`+
		`"mergedAt":"2026-12-23T10:00:00Z"},{"number":9,"repo":"trick77/ship"}]}`, []apitypes.OpenPull{ship}, "r1", "r2")
	// The cycle's own is closed, the one below it in the stack is open.
	row("stack", `{"steps":[],"pull":{"number":8},"opened":[{"repo":"trick77/toolkit","number":7},`+
		`{"repo":"trick77/toolkit","number":8}]}`, []apitypes.OpenPull{toolkit}, "r1")
	// Of a repository the session does not hold: never its worktree's pull request of that number.
	row("elsewhere", `{"steps":[],"pull":{"number":7},"opened":[{"repo":"trick77/other","number":7}]}`, nil, "r1")
	row("none", `{"steps":[]}`, nil, "r1")
	if got := summaryOf(t, r, "one").OpenPulls; got != nil {
		t.Errorf("before any answer: %v", got)
	}
	readPulls(t, r)
	for id, open := range want {
		if got := summaryOf(t, r, id).OpenPulls; !slices.Equal(got, open) {
			t.Errorf("%s: %v, want %v", id, got, open)
		}
	}
}

// A merge or close on GitHub ends the wait and is announced; GitHub away keeps the last answer for pullStale.
func TestOpenPulls_changes(t *testing.T) {
	r, f, now := pullRig(t)
	seven := apitypes.OpenPull{Repo: "trick77/toolkit", Number: 7}
	pullRow(t, r, "one", onePull, "r1")
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	// step reads once and wants the pull request open or not, announced exactly when that changed.
	step := func(name string, open, announced bool) {
		t.Helper()
		readPulls(t, r)
		if got := len(summaryOf(t, r, "one").OpenPulls) == 1; got != open {
			t.Errorf("%s: open %t, want %t", name, got, open)
		}
		told := false
		for len(updates) > 0 {
			e := <-updates
			told = told || e.SessionID == "one"
		}
		if told != announced {
			t.Errorf("%s: announced %t, want %t", name, told, announced)
		}
	}
	step("open", true, true)
	step("still open", true, false)
	f.set(seven, true, true)
	*now = now.Add(pullStale)
	step("GitHub away", true, false)
	*now = now.Add(time.Second)
	step("away for too long", false, true)
	f.set(seven, true, false)
	*now = now.Add(pullRetry)
	step("back", true, true)
	f.set(seven, false, false)
	*now = now.Add(pullEvery)
	step("merged on GitHub", false, true)
}

// GitHub is asked no more than needed: an open one every round, a closed one and a failed question not, and a turn's
// end asks anew about its own session alone.
func TestReadPulls_asksWhatIsDue(t *testing.T) {
	r, f, now := pullRig(t)
	f.set(apitypes.OpenPull{Repo: "trick77/ship", Number: 9}, true, false)
	pullRow(t, r, "open", onePull, "r1")
	pullRow(t, r, "other", `{"steps":[],"opened":[{"repo":"trick77/ship","number":9}]}`, "r2")
	pullRow(t, r, "closed", `{"steps":[],"pull":{"number":8}}`, "r1")
	round := func(name string, want map[any]int) {
		t.Helper()
		readPulls(t, r)
		if got := f.calls(); !maps.Equal(got, want) {
			t.Errorf("%s: asked %v, want %v", name, got, want)
		}
	}
	round("first", map[any]int{7: 1, 8: 1, 9: 1})
	round("at once again", map[any]int{})
	r.svc.pullsAgain("open")
	round("a turn's end", map[any]int{7: 1})
	r.svc.pullsAgain("closed")
	round("a turn's end with a closed one", map[any]int{8: 1})
	*now = now.Add(pullEvery)
	round("the next minute", map[any]int{7: 1, 9: 1})
	f.set(apitypes.OpenPull{}, false, true)
	*now = now.Add(pullEvery)
	round("GitHub refuses", map[any]int{7: 1, 9: 1})
	*now = now.Add(pullEvery)
	round("a minute later", map[any]int{})
	*now = now.Add(pullRetry)
	round("tried again", map[any]int{7: 1, 9: 1})
}

// A refused merge or a failed release GitHub went past is told, once all of them are; what is not known is not.
func TestOvertaken(t *testing.T) {
	r, f, now := pullRig(t)
	const run = "https://github.com/trick77/toolkit/actions/runs/"
	f.past[run+"1"], f.past[run+"2"] = true, false
	f.set(apitypes.OpenPull{Repo: "trick77/toolkit", Number: 7}, true, false)
	merge := func(number, more string) string {
		return `{"steps":[{"id":"merge","state":"refused","round":1}],"pull":{"number":` + number + `}` + more + `}`
	}
	release := func(id string) string {
		return `{"steps":[{"id":"release","state":"failed","round":1,"at":"2026-12-23T10:00:00Z"}],` +
			`"release":{"at":"2026-12-23T09:00:00Z","run":"` + id + `"}}`
	}
	several := func(second string) string {
		return `{"steps":[{"id":"release","state":"failed","round":1,"at":"2026-12-23T10:00:00Z","repo":"a/a"},` +
			`{"id":"release","state":"failed","round":1,"at":"2026-12-23T10:00:00Z","repo":"b/b"}],"releases":[` +
			`{"at":"2026-12-23T09:00:00Z","repo":"a/a","run":"` + run + `1"},` +
			`{"at":"2026-12-23T09:00:00Z","repo":"b/b","run":"` + run + second + `"}]}`
	}
	want := map[string]apitypes.Overtaken{}
	row := func(id, course string, o apitypes.Overtaken) {
		pullRow(t, r, id, course, "r1")
		want[id] = o
	}
	row("merge, open", merge("7", ""), apitypes.Overtaken{})
	row("merge, closed", merge("8", ""), apitypes.Overtaken{Merge: true})
	row("merge, not the session's", merge("8", `,"opened":[{"repo":"trick77/toolkit","number":5}]`), apitypes.Overtaken{})
	row("merge, no pull request", `{"steps":[{"id":"merge","state":"refused","round":1}],`+
		`"opened":[{"repo":"trick77/toolkit","number":5}]}`, apitypes.Overtaken{})
	row("release, done since", release(run+"1"), apitypes.Overtaken{Release: true})
	row("release, runs again", release(run+"2"), apitypes.Overtaken{Release: true})
	row("release, still failed", release(run+"3"), apitypes.Overtaken{})
	row("release, no run", release(""), apitypes.Overtaken{})
	row("releases, one still failed", several("3"), apitypes.Overtaken{})
	row("releases, all past", several("2"), apitypes.Overtaken{Release: true})
	check := func(when string) {
		t.Helper()
		for id, o := range want {
			var got apitypes.Overtaken
			if p := summaryOf(t, r, id).Overtaken; p != nil {
				got = *p
			}
			if got != o {
				t.Errorf("%s, %s: %+v, want %+v", when, id, got, o)
			}
		}
	}
	readPulls(t, r)
	check("read")
	// Without GitHub what is done stays so, a run that ran again is not known any more.
	f.set(apitypes.OpenPull{}, false, true)
	*now = now.Add(pullStale + time.Second)
	readPulls(t, r)
	want["release, runs again"], want["releases, all past"] = apitypes.Overtaken{}, apitypes.Overtaken{}
	check("GitHub away")
}

// What GitHub went past stays so over the session's next turn, however long, and without GitHub: the turn's end does not
// call the owner again. A merge refused in that turn does.
func TestOvertaken_nextTurn(t *testing.T) {
	r, f, now := pullRig(t)
	refused := func(at string) string {
		return `{"steps":[{"id":"merge","state":"refused","round":1,"at":"` + at + `"}],"pull":{"number":8}}`
	}
	past := func(when string, want bool) {
		t.Helper()
		if o := summaryOf(t, r, "one").Overtaken; (o != nil && o.Merge) != want {
			t.Errorf("%s: overtaken %+v, want %t", when, o, want)
		}
	}
	turn := func(seq int64, status, course string) {
		t.Helper()
		if err := r.svc.Store.ApplyMirror(t.Context(), "one", Mirror{LastSeq: seq, Status: status, Course: course}); err != nil {
			t.Fatal(err)
		}
	}
	pullRow(t, r, "one", refused("2026-12-23T10:00:00Z"), "r1")
	readPulls(t, r)
	past("closed", true)
	turn(2, "working", "")
	*now = now.Add(pullEvery)
	readPulls(t, r)
	f.set(apitypes.OpenPull{}, false, true)
	turn(3, "done", "")
	r.svc.pullsAgain("one")
	past("at the turn's end", true)
	readPulls(t, r)
	past("GitHub away", true)
	turn(4, "done", refused("2026-12-23T11:00:00Z"))
	past("refused again", false)
}

// A turn's end forgets the answers before it: the turn may have merged. No turn at rest, no open ones.
func TestOpenPulls_turn(t *testing.T) {
	r, _, _ := pullRig(t)
	pullRow(t, r, "one", onePull, "r1")
	readPulls(t, r)
	r.svc.pullsAgain("one")
	if got := summaryOf(t, r, "one").OpenPulls; len(got) != 0 {
		t.Errorf("after the turn's end: %v", got)
	}
	readPulls(t, r)
	if got := summaryOf(t, r, "one").OpenPulls; len(got) != 1 {
		t.Errorf("asked again: %v", got)
	}
	if err := r.svc.Store.ApplyMirror(t.Context(), "one", Mirror{LastSeq: 2, Status: "working"}); err != nil {
		t.Fatal(err)
	}
	if got := summaryOf(t, r, "one").OpenPulls; len(got) != 0 {
		t.Errorf("while a turn runs: %v", got)
	}
}

// A turn reopened the pull request GitHub had called closed, and the round its end woke failed: the next one still
// asks about it, where a closed one is otherwise never asked about again.
func TestReadPulls_failedRoundAsksAgain(t *testing.T) {
	r, f, _ := pullRig(t)
	st := breakStore(r)
	pr := apitypes.OpenPull{Repo: "trick77/toolkit", Number: 7}
	f.set(pr, false, false)
	pullRow(t, r, "one", onePull, "r1")
	readPulls(t, r)
	f.set(pr, true, false)
	r.svc.pullsAgain("one")
	st.fail["List"] = true
	if err := r.svc.readPulls(t.Context()); !errors.Is(err, errDown) {
		t.Fatalf("the round returned %v, want %v", err, errDown)
	}
	st.fail["List"] = false
	readPulls(t, r)
	if got := summaryOf(t, r, "one").OpenPulls; len(got) != 1 {
		t.Errorf("open %v, want the reopened pull request", got)
	}
}

// A turn that ends while a round waits for GitHub may have merged: the round's answer is from before it and does not
// bring the pull request back; the next round's does.
func TestReadPulls_turnEndsMeanwhile(t *testing.T) {
	r, f, _ := pullRig(t)
	pullRow(t, r, "one", onePull, "r1")
	ended := false
	r.svc.PullState = func(ctx context.Context, repo string, number int) (bool, bool, error) {
		open, done, err := f.PullState(ctx, repo, number)
		if !ended {
			ended = true
			r.svc.pullsAgain("one")
		}
		return open, done, err
	}
	readPulls(t, r)
	if got := summaryOf(t, r, "one").OpenPulls; !ended || len(got) != 0 {
		t.Errorf("turn ended %t, open %v from before its end, want none", ended, got)
	}
	readPulls(t, r)
	if got := summaryOf(t, r, "one").OpenPulls; len(got) != 1 {
		t.Errorf("asked again: %v", got)
	}
}

// The idle rule leaves a session whose pull request is open, also in the first pass after a start.
func TestSettleIdle_openPull(t *testing.T) {
	r, f, now := pullRig(t)
	r.svc.SettleAfter = 7 * day
	pullRow(t, r, "one", onePull, "r1")
	*now = now.Add(30 * day)
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 0 {
		t.Fatalf("open: settled %d, %v", n, err)
	}
	f.set(apitypes.OpenPull{Repo: "trick77/toolkit", Number: 7}, false, false)
	*now = now.Add(pullEvery)
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 1 {
		t.Errorf("merged: settled %d, %v", n, err)
	}
}

// GitHub away when Flow starts sets no session with a pull request aside, but not for good.
func TestSettleIdle_noAnswer(t *testing.T) {
	r, f, now := pullRig(t)
	r.svc.SettleAfter = 7 * day
	pullRow(t, r, "one", onePull, "r1")
	f.set(apitypes.OpenPull{}, false, true)
	*now = now.Add(30 * day)
	for _, c := range []struct {
		after time.Duration
		want  int
	}{{0, 0}, {pullDoubt, 0}, {time.Minute, 1}} {
		*now = now.Add(c.after)
		if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != c.want {
			t.Errorf("%s later: settled %d, %v, want %d", c.after, n, err, c.want)
		}
	}
}

// RunPulls reads at once and again when a turn ended, without waiting for its clock.
func TestRunPulls(t *testing.T) {
	r, f, _ := pullRig(t)
	pullRow(t, r, "one", onePull, "r1")
	ctx, cancel := context.WithCancel(t.Context())
	r.svc.GoPulls(ctx)
	calls := func(n int) func() bool {
		return func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.asked[7] >= n }
	}
	waittest.For(t, "the first read", calls(1))
	r.svc.pullsAgain("one")
	waittest.For(t, "the read at a turn's end", calls(2))
	cancel()
	r.svc.WaitPulls()
}
