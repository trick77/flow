// Package checks keeps ship's gate runs per project (check.ran, written by the host from the records ship leaves in
// the git dir) and names the project's flaky tests from them: a test red in one run and green in another. Passive and
// exact: nothing an agent does or reports goes in, only what the gate itself saw. The sessions follower hands every
// event to the Recorder; the API lists a project's flaky tests.
package checks

import (
	"cmp"
	"context"
	"slices"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/metering"
)

// KeepRuns is how many runs a project keeps, newest first: some weeks of pushes, enough for a test red one push in
// twenty to show more than once.
const KeepRuns = 500

// Store keeps the runs.
type Store interface {
	// Insert adds a run and its failures once: a run already there by (session, seq) adds nothing. A project gone
	// meanwhile adds nothing either. It then drops the project's runs beyond the newest keep.
	Insert(ctx context.Context, r Run, failed []Failure, keep int) error
	// HasProject says whether the project exists.
	HasProject(ctx context.Context, projectID string) (bool, error)
	// Runs is a project's runs, oldest first, with each run's failures by its id.
	Runs(ctx context.Context, projectID string) ([]Run, map[int64][]Failure, error)
}

// Recorder takes check.ran from the sessions follower (sessions.Meter): idempotent by session and seq.
type Recorder struct{ Store Store }

// Observe implements sessions.Meter.
func (r *Recorder) Observe(ctx context.Context, se metering.Session, e event.Event) error {
	if e.Kind != event.KindCheckRan || se.ProjectID == "" {
		return nil
	}
	p, err := e.Payload()
	if err != nil {
		return nil //nolint:nilerr // a payload that does not read is not retried: it never will
	}
	c := p.(*event.CheckRan)
	run := Run{ProjectID: se.ProjectID, SessionID: se.ID, Seq: e.Seq, Repo: c.Repo, Head: c.Head, Dirty: c.Dirty,
		StartedAt: c.Started, EndedAt: c.Ended, Result: c.Result, Steps: c.Steps}
	failed := make([]Failure, 0, len(c.Failed))
	for _, f := range c.Failed {
		failed = append(failed, Failure{Step: f.Step, Scope: f.Scope, Name: f.Name})
	}
	return r.Store.Insert(ctx, run, failed, KeepRuns)
}

// Forget implements sessions.Meter: the Recorder keeps nothing per session.
func (r *Recorder) Forget(string) {}

// Service answers the API.
type Service struct{ Store Store }

// testKey is one test: the repo it lives in, the step that runs it, its package or file, its name.
type testKey struct{ repo, step, scope, name string }

// stepKey is one step of one repo's gate.
type stepKey struct{ repo, step string }

// Flaky lists the project's flaky tests, most often red first. A test counts as flaky when a green run of its step
// (the step passed: every test it runs passed) checked the same code as one of its red runs (same commit, neither
// work tree dirty), or lies between two of its red runs while those came from more than one session. A test red once
// and green ever since is a fixed failure, not a flaky one; so is one red on a branch until fixed there, whatever
// other sessions passed meanwhile, and one an uncommitted edit fixed. Red counts its red runs, Runs the runs that
// reached its step from its first red on, red or green.
func (s *Service) Flaky(ctx context.Context, projectID string) ([]apitypes.FlakyTest, error) {
	ok, err := s.Store.HasProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	runs, failed, err := s.Store.Runs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return flaky(runs, failed), nil
}

func flaky(runs []Run, failed map[int64][]Failure) []apitypes.FlakyTest {
	reds := map[testKey][]int{}
	var order []testKey
	greens := map[stepKey][]int{}
	reached := map[stepKey][]int{} // the runs whose step ran to its end, red or green
	for i, r := range runs {
		for _, st := range r.Steps {
			k := stepKey{r.Repo, st.Name}
			switch st.Status {
			case event.CheckStatusPass:
				greens[k] = append(greens[k], i)
				reached[k] = append(reached[k], i)
			case event.CheckStatusFail:
				reached[k] = append(reached[k], i)
			}
		}
		for _, f := range failed[r.ID] {
			k := testKey{r.Repo, f.Step, f.Scope, f.Name}
			if _, seen := reds[k]; !seen {
				order = append(order, k)
			}
			// A run lists a test once (the failures' key), so i is new here.
			reds[k] = append(reds[k], i)
		}
	}
	out := []apitypes.FlakyTest{}
	for _, k := range order {
		red := reds[k]
		step := stepKey{k.repo, k.step}
		if !isFlaky(runs, red, greens[step]) {
			continue
		}
		// A red run's step failed, so it is among reached; max keeps a red whose run did not list the step.
		since := 0
		for _, i := range reached[step] {
			if i >= red[0] {
				since++
			}
		}
		last := runs[red[len(red)-1]]
		out = append(out, apitypes.FlakyTest{Repo: k.repo, Step: k.step, Scope: k.scope, Name: k.name,
			Red: int64(len(red)), Runs: int64(max(since, len(red))), LastRedAt: last.StartedAt})
	}
	slices.SortStableFunc(out, func(a, b apitypes.FlakyTest) int {
		return cmp.Or(cmp.Compare(b.Red, a.Red), b.LastRedAt.Compare(a.LastRedAt))
	})
	return out
}

// isFlaky: a green run on a red run's code (same commit, both clean), or a green run between the first and the last
// red when the reds came from more than one session. One session's reds with others' greens between are a branch
// broken until fixed: the greens checked other code.
func isFlaky(runs []Run, red, green []int) bool {
	heads := map[string]bool{}
	sessions := map[string]bool{}
	for _, i := range red {
		if !runs[i].Dirty {
			heads[runs[i].Head] = true
		}
		sessions[runs[i].SessionID] = true
	}
	for _, g := range green {
		if !runs[g].Dirty && heads[runs[g].Head] {
			return true
		}
		if len(sessions) > 1 && g > red[0] && g < red[len(red)-1] {
			return true
		}
	}
	return false
}
