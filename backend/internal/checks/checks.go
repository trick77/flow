// Package checks keeps ship's gate runs per project (check.ran, written by the host from the records ship leaves in
// the git dir) and names the project's flaky tests from them: a test red in one run and green in another. Passive and
// exact: nothing an agent does or reports goes in, only what the gate itself saw. The sessions follower hands every
// event to the Recorder; the API lists a project's flaky tests.
package checks

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/metering"
)

// KeepRuns is how many runs a project keeps, newest first: some weeks of pushes, enough for a test red one push in
// twenty to show more than once.
const KeepRuns = 500

// Store keeps the runs.
type Store interface {
	// Insert adds a run and its failures once (added true): a run already there by (session, seq), or by the session's
	// repository, head and start, adds nothing. A project gone meanwhile adds nothing either. It then drops the
	// project's runs beyond the newest keep.
	Insert(ctx context.Context, r Run, failed []Failure, keep int) (added bool, err error)
	// HasProject says whether the project exists.
	HasProject(ctx context.Context, projectID string) (bool, error)
	// Project is the project's name and its directory in the sandbox; ok false when it is gone or has no directory yet.
	Project(ctx context.Context, projectID string) (name, dir string, ok bool, err error)
	// Runs is a project's runs, oldest first, with each run's failures by its id.
	Runs(ctx context.Context, projectID string) ([]Run, map[int64][]Failure, error)
}

// Sandbox is the sandbox's flowd when it runs (sessions.Sandboxes.Warm), never starting it.
type Sandbox interface {
	Warm(ctx context.Context) (flowdproto.API, error)
}

// fileTimeout bounds a follower's wait for one write of the flaky tests file, its turn included.
const fileTimeout = 10 * time.Second

// Recorder takes check.ran from the sessions follower (sessions.Meter): idempotent (Store.Insert). After a run
// it adds, it writes the project's flaky tests to layout.FlakyTestsFile in the sandbox (Sandbox nil: no file), where
// an agent told to fix them reads them. The file is a view: a write that fails is logged, never the follower's
// error, and the next run writes it whole again.
type Recorder struct {
	Store   Store
	Sandbox Sandbox
	Log     *slog.Logger

	// writing orders the file's writes, each from its read of the runs to flowd's answer: two sessions' followers
	// observe at once, and a write from the older read landing last would leave the newer run out. A channel of one
	// (turn), so the wait for it ends with a context.
	writing   chan struct{}
	writeOnce sync.Once
}

func (r *Recorder) turn() chan struct{} {
	r.writeOnce.Do(func() { r.writing = make(chan struct{}, 1) })
	return r.writing
}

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
	added, err := r.Store.Insert(ctx, run, failed, KeepRuns)
	if err != nil || !added || r.Sandbox == nil {
		return err
	}
	if err := r.writeFile(ctx, se.ProjectID); err != nil && ctx.Err() == nil {
		r.log().Warn("flaky tests file", "project", se.ProjectID, logging.Err(err))
	}
	return nil
}

func (r *Recorder) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// writeFile has the project's file written and waits for it until ctx ends, fileTimeout at most. The write runs on a
// goroutine of its own: Warm goes on past its context once it reconnects to flowd. One left behind keeps its turn
// until it ends, and writes nothing then, its context being over.
func (r *Recorder) writeFile(ctx context.Context, projectID string) error {
	ctx, cancel := context.WithTimeout(ctx, fileTimeout)
	defer cancel()
	turn := r.turn()
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	done := make(chan error, 1)
	go func() {
		defer func() { <-turn }()
		done <- r.putFile(ctx, projectID)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// putFile writes the project's flaky tests, as the API lists them, to its file in the sandbox.
func (r *Recorder) putFile(ctx context.Context, projectID string) error {
	name, dir, ok, err := r.Store.Project(ctx, projectID)
	if err != nil || !ok {
		return err
	}
	runs, failed, err := r.Store.Runs(ctx, projectID)
	if err != nil {
		return err
	}
	api, err := r.Sandbox.Warm(ctx)
	if err != nil {
		return err
	}
	return api.PutFlakyTests(ctx, dir, []byte(render(name, flaky(runs, failed))))
}

// render is the file an agent reads: the tests grouped by repository, each with its step, package or file and how
// often it was red.
func render(project string, tests []apitypes.FlakyTest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Flaky tests of %s\n\n", project)
	b.WriteString("Tests ship's gate saw red in one run and green in another on the same code, from the project's " +
		"last " + strconv.Itoa(KeepRuns) + " gate runs. Flow rewrites this file after every gate run.\n")
	if len(tests) == 0 {
		b.WriteString("\nNone seen.\n")
		return b.String()
	}
	b.WriteString("A fixed test stays listed until its red runs are too old: with many green runs since the last red, " +
		"look for a fix in the git log first.\n")
	byRepo := map[string][]apitypes.FlakyTest{}
	var repos []string
	for _, t := range tests {
		if _, ok := byRepo[t.Repo]; !ok {
			repos = append(repos, t.Repo)
		}
		byRepo[t.Repo] = append(byRepo[t.Repo], t)
	}
	left := len(tests)
	for _, repo := range repos {
		fmt.Fprintf(&b, "\n## %s\n\n", repo)
		for _, t := range byRepo[repo] {
			name := "(the whole package or file: it failed without a test named)"
			if t.Name != "" {
				name = "`" + t.Name + "`"
			}
			line := fmt.Sprintf("- %s in `%s`, step `%s`: red in %d of %d runs, last %s, green runs since: %d\n", name,
				t.Scope, t.Step, t.Red, t.Runs, t.LastRedAt.UTC().Format(time.DateOnly), t.GreenSinceLastRed)
			if b.Len()+len(line) > fileBudget {
				fmt.Fprintf(&b, "\n%d more, left out for the file's size: the project page lists them all.\n", left)
				return b.String()
			}
			b.WriteString(line)
			left--
		}
	}
	return b.String()
}

// fileBudget keeps the file within what flowd takes, with room for the closing line.
const fileBudget = flowdproto.MaxFlakyTests - 256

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
// reached its step from its first red on, red or green. A fixed flake stays listed until its red runs are past
// KeepRuns: hiding it after so many greens would hide a rare one too, so GreenSinceLastRed leaves that to the reader.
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
		last := red[len(red)-1]
		var green int64
		for _, i := range greens[step] {
			if i > last {
				green++
			}
		}
		out = append(out, apitypes.FlakyTest{Repo: k.repo, Step: k.step, Scope: k.scope, Name: k.name,
			Red: int64(len(red)), Runs: int64(max(since, len(red))), LastRedAt: runs[last].StartedAt,
			GreenSinceLastRed: green})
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
