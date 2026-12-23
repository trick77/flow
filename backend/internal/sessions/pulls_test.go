package sessions

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
)

// fakePulls answers PullOpen: open holds the open ones, down fails every call.
type fakePulls struct {
	mu    sync.Mutex
	open  map[apitypes.OpenPull]bool
	down  bool
	calls int
}

func (f *fakePulls) PullOpen(_ context.Context, repo string, number int) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.down {
		return false, errors.New("503")
	}
	return f.open[apitypes.OpenPull{Repo: repo, Number: number}], nil
}

func (f *fakePulls) set(p apitypes.OpenPull, open, down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open[p], f.down = open, down
}

const onePull = `{"steps":[],"pull":{"number":7}}`

// pullRig is a rig with a clock and a GitHub on which toolkit #7 is open.
func pullRig(t *testing.T) (*rig, *fakePulls, *time.Time) {
	t.Helper()
	r := newRig(t)
	now := time.Now()
	f := &fakePulls{open: map[apitypes.OpenPull]bool{{Repo: "trick77/toolkit", Number: 7}: true}}
	r.svc.Now = func() time.Time { return now }
	r.svc.PullOpen = f.PullOpen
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
	f.set(apitypes.OpenPull{Repo: "trick77/ship", Number: 9}, true, false)
	pullRow(t, r, "one", onePull, "r1")
	pullRow(t, r, "merged", `{"steps":[],"pull":{"number":7,"mergedAt":"2026-12-23T10:00:00Z"}}`, "r1")
	pullRow(t, r, "closed", `{"steps":[],"pull":{"number":8}}`, "r1")
	pullRow(t, r, "unknown repo", onePull, "r1", "r2")
	pullRow(t, r, "several", `{"steps":[],"pull":{"number":7},"pulls":[{"number":7,"repo":"trick77/toolkit",`+
		`"mergedAt":"2026-12-23T10:00:00Z"},{"number":9,"repo":"trick77/ship"}]}`, "r1", "r2")
	pullRow(t, r, "none", `{"steps":[]}`, "r1")
	if got := summaryOf(t, r, "one").OpenPulls; got != nil {
		t.Errorf("before any answer: %v", got)
	}
	readPulls(t, r)
	for id, want := range map[string]apitypes.OpenPull{"one": {Repo: "trick77/toolkit", Number: 7},
		"several": {Repo: "trick77/ship", Number: 9}, "merged": {}, "closed": {}, "unknown repo": {}, "none": {}} {
		got := summaryOf(t, r, id).OpenPulls
		if want.Number == 0 && len(got) != 0 || want.Number != 0 && (len(got) != 1 || got[0] != want) {
			t.Errorf("%s: %v, want %v", id, got, want)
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
	step("back", true, true)
	f.set(seven, false, false)
	step("merged on GitHub", false, true)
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
	if err := r.svc.Store.ApplyMirror(t.Context(), "one", Mirror{LastSeq: 2, Status: "working"}); err != nil {
		t.Fatal(err)
	}
	if got := summaryOf(t, r, "one").OpenPulls; len(got) != 0 {
		t.Errorf("while a turn runs: %v", got)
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
	if n, err := r.svc.SettleIdle(t.Context()); err != nil || n != 1 {
		t.Errorf("merged: settled %d, %v", n, err)
	}
}

// RunPulls reads at once and again when a turn ended, without waiting for its clock.
func TestRunPulls(t *testing.T) {
	r, f, _ := pullRig(t)
	pullRow(t, r, "one", onePull, "r1")
	ctx, cancel := context.WithCancel(t.Context())
	r.svc.GoPulls(ctx)
	calls := func(n int) func() bool {
		return func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.calls >= n }
	}
	waittest.For(t, "the first read", calls(1))
	r.svc.pullsAgain("one")
	waittest.For(t, "the read at a turn's end", calls(2))
	cancel()
	r.svc.WaitPulls()
}
