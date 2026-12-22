package runs

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/sessions"
)

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// done is a session that finished its turn at t0 with nothing of it left to run, changed by fn.
func done(fn func(*sessions.RunState)) sessions.RunState {
	st := sessions.RunState{Status: "done", StatusAt: t0, ScheduledKnown: true}
	if fn != nil {
		fn(&st)
	}
	return st
}

// A done session's run is over once it stayed done, or at once when the done note waited for it; whatever starts
// another turn keeps it going.
func TestEnded(t *testing.T) {
	status := func(s string) sessions.RunState {
		return done(func(st *sessions.RunState) { st.Status = s })
	}
	quiet := t0.Add(DoneQuiet)
	for name, tc := range map[string]struct {
		st           sessions.RunState
		now          time.Time
		told         bool
		over, failed bool
	}{
		"done a moment ago":        {st: done(nil), now: quiet.Add(-time.Nanosecond)},
		"done for the quiet time":  {st: done(nil), now: quiet, over: true},
		"done and told":            {st: done(nil), now: t0, told: true, over: true},
		"turn open":                {st: done(func(st *sessions.RunState) { st.TurnOpen = true }), now: quiet, told: true},
		"background task":          {st: done(func(st *sessions.RunState) { st.BackgroundTasks = 1 }), now: quiet, told: true},
		"timer pending":            {st: done(func(st *sessions.RunState) { st.Scheduled = true }), now: quiet, told: true},
		"timers not read yet":      {st: done(func(st *sessions.RunState) { st.ScheduledKnown = false }), now: quiet, told: true},
		"started session open":     {st: done(func(st *sessions.RunState) { st.Children = 1 }), now: quiet, told: true},
		"report still to come":     {st: done(func(st *sessions.RunState) { st.Reports = 1 }), now: quiet, told: true},
		"failed a moment ago":      {st: status("failed"), now: t0, over: true, failed: true},
		"working":                  {st: status("working"), now: quiet, told: true},
		"waiting for a plan":       {st: status("plan"), now: quiet, told: true},
		"archived while it worked": {st: sessions.RunState{Status: "working", Archived: true, TurnOpen: true}, now: t0, over: true},
		"archived after a failure": {st: sessions.RunState{Status: "failed", Archived: true}, now: t0, over: true, failed: true},
	} {
		if over, failed := Ended(tc.st, tc.now, tc.told); over != tc.over || failed != tc.failed {
			t.Errorf("%s: over %t, failed %t; want %t, %t", name, over, failed, tc.over, tc.failed)
		}
	}
}

// Waiting with the turn open keeps the run, a plan or question left without one ends it; an archived session does
// neither.
func TestWaitsAndParked(t *testing.T) {
	for name, tc := range map[string]struct {
		st            sessions.RunState
		waits, parked bool
	}{
		"plan, turn open":      {st: sessions.RunState{Status: "plan", Waiting: true, TurnOpen: true}, waits: true},
		"plan, host stopped":   {st: sessions.RunState{Status: "plan", Waiting: true}, waits: true, parked: true},
		"question, no turn":    {st: sessions.RunState{Status: "question", Waiting: true}, waits: true, parked: true},
		"approval, no turn":    {st: sessions.RunState{Status: "approval", Waiting: true}, waits: true},
		"started one waits":    {st: sessions.RunState{Status: "done", ChildrenWaiting: true}, waits: true},
		"archived with a plan": {st: sessions.RunState{Status: "plan", Waiting: true, Archived: true}},
		"working":              {st: sessions.RunState{Status: "working", TurnOpen: true}},
	} {
		if waits, parked := Waits(tc.st), Parked(tc.st); waits != tc.waits || parked != tc.parked {
			t.Errorf("%s: waits %t, parked %t; want %t, %t", name, waits, parked, tc.waits, tc.parked)
		}
	}
}

// Flow puts a session away only while nobody has a use for it.
func TestKeeps(t *testing.T) {
	for name, tc := range map[string]struct {
		st   sessions.RunState
		want bool
	}{
		"done":               {st: done(nil)},
		"failed":             {st: done(func(st *sessions.RunState) { st.Status = "failed" })},
		"the owner wrote":    {st: done(func(st *sessions.RunState) { st.OwnerWrote = true }), want: true},
		"pinned":             {st: done(func(st *sessions.RunState) { st.Pinned = true }), want: true},
		"working again":      {st: done(func(st *sessions.RunState) { st.Status = "working" }), want: true},
		"a message queued":   {st: done(func(st *sessions.RunState) { st.Status = "queued" }), want: true},
		"an answer owed":     {st: done(func(st *sessions.RunState) { st.Waiting = true }), want: true},
		"goes on by a timer": {st: done(func(st *sessions.RunState) { st.Scheduled = true }), want: true},
	} {
		if got := Keeps(tc.st); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

// RunMax counts from the target's start, and anew from when its session was last seen waiting.
func TestStuck(t *testing.T) {
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }
	const runMax = time.Hour
	for name, tc := range map[string]struct {
		t    Target
		now  time.Duration
		want bool
	}{
		"just under":          {t: Target{StartedAt: at(0)}, now: runMax - time.Nanosecond},
		"over":                {t: Target{StartedAt: at(0)}, now: runMax, want: true},
		"waited meanwhile":    {t: Target{StartedAt: at(0), WaitedAt: at(30 * time.Minute)}, now: runMax},
		"over after the wait": {t: Target{StartedAt: at(0), WaitedAt: at(30 * time.Minute)}, now: runMax + 30*time.Minute, want: true},
		"no time known":       {now: 100 * runMax},
	} {
		if got := Stuck(tc.t, t0.Add(tc.now), runMax); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

func TestErrorCode(t *testing.T) {
	for want, err := range map[string]error{
		string(apitypes.ErrorCodeConflict): fmt.Errorf("create: %w", apitypes.Fail(apitypes.ErrorCodeConflict, "")),
		CodeTimeout:                        fmt.Errorf("create: %w", context.DeadlineExceeded),
		CodeInternal:                       errors.New("disk full"),
	} {
		if got := ErrorCode(err); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
}
