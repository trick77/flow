package e2e

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/host/claude"
)

// realLimit ends a run that hangs or wanders: its cost is reported only as turns end, so nothing stops it by amount.
const realLimit = 40 * time.Minute

// realTask is small on purpose, with two parts that share no file: the run measures the course, not the coding.
const realTask = `Add two POSIX shell scripts to this repository:
- hello.sh prints exactly "hello"
- bye.sh prints exactly "bye"
Both executable, no other files. Give each script to its own implementer, both in one wave.

This repository has no GitHub: there is no pull request. Take it to the release without asking again: commit, code
review, fixes if there are any, push the branch (the pre-push hook is the gate), merge with
"git push origin HEAD:master", then release with "git tag v0.1.0 && git push origin v0.1.0".`

// The same course with real models. It checks what came out, never how the agent put it, and logs the cost per model.
func TestReal(t *testing.T) {
	if os.Getenv(modeVar) != "real" {
		t.Skipf("%s is not real", modeVar)
	}
	r := &rig{}
	r.init(t, "", orchestrated("e2e/app"))
	switch {
	case os.Getenv(claude.APIKeyVar) != "":
		r.credential = claude.APIKeyVar
	case os.Getenv(claude.OAuthTokenVar) != "":
		r.credential, r.spec.Session.ClaudeAuth = claude.OAuthTokenVar, event.ClaudeAuthSubscriptionToken
	default:
		t.Fatalf("neither %s nor %s is set", claude.APIKeyVar, claude.OAuthTokenVar)
	}
	defer r.costs()
	r.start()
	ctx, cancel := context.WithTimeout(t.Context(), realLimit)
	defer cancel()
	r.say(realTask)
	r.attend(ctx)

	r.reaches(shipped)
	var c event.CourseUpdated
	r.last(event.KindCourseUpdated, &c)
	at := map[event.CourseStepId]time.Time{}
	for _, s := range c.Steps {
		if s.At != nil {
			at[s.ID] = *s.At
		}
	}
	if review, merge := at[event.CourseStepIdCodeReview], at[event.CourseStepIdMerge]; review.IsZero() || merge.Before(review) {
		t.Errorf("merged at %s, reviewed at %s", merge, review)
	}
	head := r.onOrigin("e2e/app", "master")
	if v := r.onOrigin("e2e/app", "v0.1.0^{commit}"); v != head {
		t.Errorf("v0.1.0 is %s, master %s", v, head)
	}
	out := filepath.Join(r.dir, "out")
	r.git(r.dir, "clone", "-q", filepath.Join(r.dir, "origin", "e2e/app.git"), out)
	for script, want := range map[string]string{"hello.sh": "hello", "bye.sh": "bye"} {
		if got := run(t, out, r.env(), "./"+script); got != want {
			t.Errorf("%s prints %q", script, got)
		}
	}
}

// attend is the owner: approves each plan, and is done when the release is or the agent stopped short of it.
func (r *rig) attend(ctx context.Context) {
	r.t.Helper()
	fail := func(why string) {
		r.dump()
		r.t.Fatalf("%s; course %v", why, r.course())
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	seen, quiet := int64(0), 0
	for {
		select {
		case <-ctx.Done():
			fail("not released within " + realLimit.String())
		case <-r.exited:
			r.cmd = nil
			fail("the host ended")
		case <-tick.C:
		}
		evs := r.events()
		if len(evs) == 0 {
			continue
		}
		if n := evs[len(evs)-1].Seq; n != seen {
			seen, quiet = n, 0
		} else {
			quiet++
		}
		status := event.SessionStatusIdle
		for _, e := range evs {
			var s event.SessionStatusChanged
			if e.Kind == event.KindSessionStatus && json.Unmarshal(e.Data, &s) == nil {
				status = s.Status
			}
		}
		if bad := r.fable(); bad != "" {
			fail(bad + " ran in a measurement on Opus")
		}
		switch status {
		case event.SessionStatusPlan:
			if r.count(event.KindPlanProposed) > r.count(event.KindPlanResolved) {
				r.approve()
			}
		case event.SessionStatusApproval, event.SessionStatusQuestion:
			fail("the agent waits for the owner: " + string(status))
		case event.SessionStatusFailed:
			fail("the turn failed")
		case event.SessionStatusDone:
			if r.course()["release"] == stDone {
				return
			}
			// A subagent in the background wakes the agent again: only a log at rest is a run given up.
			if quiet >= 30 && r.count(event.KindTaskStarted) <= r.count(event.KindTaskEnded) {
				fail("the agent stopped before the release")
			}
		}
	}
}

// used is the usage of all turns per model.
func (r *rig) used() map[string]event.ModelUsage {
	r.t.Helper()
	out := map[string]event.ModelUsage{}
	for _, e := range r.events() {
		var end event.TurnEnded
		if e.Kind != event.KindTurnEnded || json.Unmarshal(e.Data, &end) != nil {
			continue
		}
		for _, m := range end.Models {
			s := out[m.Model]
			s.InputTokens += m.InputTokens
			s.OutputTokens += m.OutputTokens
			s.CacheReadTokens += m.CacheReadTokens
			s.CacheWriteTokens += m.CacheWriteTokens
			if m.CostUSD != nil {
				usd := *m.CostUSD
				if s.CostUSD != nil {
					usd += *s.CostUSD
				}
				s.CostUSD = &usd
			}
			out[m.Model] = s
		}
	}
	return out
}

// fable is a Fable model that did work in the run ("": none).
func (r *rig) fable() string {
	for m := range r.used() {
		if strings.Contains(m, "fable") {
			return m
		}
	}
	return ""
}

// costs logs what the turns that ended cost, red or green.
func (r *rig) costs() {
	used, total := r.used(), 0.0
	for _, name := range slices.Sorted(maps.Keys(used)) {
		m, usd := used[name], 0.0
		if m.CostUSD != nil {
			usd = *m.CostUSD
		}
		total += usd
		r.t.Logf("%s: $%.2f, %d in, %d out, %d cache read, %d cache write", name, usd, m.InputTokens, m.OutputTokens,
			m.CacheReadTokens, m.CacheWriteTokens)
	}
	r.t.Logf("total: $%.2f in %d turns", total, r.count(event.KindTurnEnded))
}
