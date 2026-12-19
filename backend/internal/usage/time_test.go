package usage

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/metering"
)

func zurich(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// held is a status change: status held from start for d.
func held(session, status string, start time.Time, d time.Duration) metering.StatusChange {
	return metering.StatusChange{SessionID: session, ProjectID: "p1", FromStatus: status, FromAt: &start,
		At: start.Add(d)}
}

// withAgent gives every session in changes a minute of agent time at at, ordered before its other rows: only a
// session with agent time in the window counts its waits.
func withAgent(at time.Time, changes []metering.StatusChange) []metering.StatusChange {
	out := slices.Clone(changes)
	seen := map[string]bool{}
	for _, c := range changes {
		if !seen[c.SessionID] {
			seen[c.SessionID] = true
			out = append(out, held(c.SessionID, "working", at, time.Minute))
		}
	}
	return out
}

// chainer builds runs of consecutive rows, numbered from 1 across calls.
func chainer() func(session string, start time.Time, steps ...any) []metering.StatusChange {
	seq := int64(0)
	return func(session string, start time.Time, steps ...any) []metering.StatusChange {
		var out []metering.StatusChange
		for i := 0; i < len(steps); i += 2 {
			seq++
			c := held(session, steps[i].(string), start, steps[i+1].(time.Duration))
			c.Seq = seq
			out = append(out, c)
			start = c.At
		}
		return out
	}
}

func TestTimeOf_classes(t *testing.T) {
	loc := zurich(t)
	from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, loc), time.Date(2026, 12, 2, 0, 0, 0, 0, loc)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, loc)
	minute := time.Minute.Milliseconds()
	cases := []struct {
		status         string
		agent, waiting int64
	}{
		{"working", minute, 0}, {"queued", minute, 0},
		{"approval", 0, minute}, {"plan", 0, minute}, {"question", 0, minute},
		{"idle", 0, minute}, {"done", 0, minute}, {"failed", 0, minute},
		{"", 0, 0}, {"unknown", 0, 0},
	}
	for _, c := range cases {
		t.Run(c.status, func(t *testing.T) {
			changes := withAgent(from.Add(time.Hour), []metering.StatusChange{held("s1", c.status, at, time.Minute)})
			got := timeOf(changes, nil, nil, from, to, loc, nil, nil, nil)
			same(t, "agent", got.AgentMs, c.agent+minute)
			same(t, "waiting", got.WaitingMs, c.waiting)
		})
	}
	t.Run("no from_at", func(t *testing.T) {
		c := held("s1", "working", at, time.Minute)
		c.FromAt = nil
		got := timeOf([]metering.StatusChange{c}, nil, nil, from, to, loc, nil, nil, nil)
		same(t, "agent", got.AgentMs, int64(0))
		same(t, "daily", got.Daily, []apitypes.UsageTimeDay{})
	})
}

func TestTimeOf_clipsToWindow(t *testing.T) {
	loc := zurich(t)
	from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, loc), time.Date(2026, 12, 3, 0, 0, 0, 0, loc)
	changes := []metering.StatusChange{
		held("s1", "working", from.Add(-time.Hour), 3*time.Hour),     // 2 h inside
		held("s1", "question", to.Add(-30*time.Minute), time.Hour),   // 30 min inside
		held("s2", "working", from.Add(-2*time.Hour), time.Hour),     // ends before the window
		held("s2", "working", to, time.Hour),                         // starts at its end
		held("s3", "question", from.Add(-time.Hour), 50*time.Hour+1), // waits only: counts nowhere
	}
	got := timeOf(changes, nil, nil, from, to, loc, nil, nil, nil)
	same(t, "agent", got.AgentMs, (2 * time.Hour).Milliseconds())
	same(t, "waiting", got.WaitingMs, (30 * time.Minute).Milliseconds())
	same(t, "sessions", got.Sessions, 1)
	same(t, "median wait", got.MedianWaitMs, (30 * time.Minute).Milliseconds())
	same(t, "daily", got.Daily, []apitypes.UsageTimeDay{
		{Day: "2026-12-01", AgentMs: (2 * time.Hour).Milliseconds()},
		{Day: "2026-12-02", WaitingMs: (30 * time.Minute).Milliseconds()},
	})
}

// Where the clocks go forward at midnight the day before ends at the change, and the new day keeps its own label.
func TestSplitDays_noMidnight(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	type share struct {
		day string
		ms  int64
	}
	var got []share
	splitDays(time.Date(2026, 9, 5, 22, 0, 0, 0, loc), time.Date(2026, 9, 7, 2, 0, 0, 0, loc), loc,
		func(day string, ms int64) {
			got = append(got, share{day, ms})
			if len(got) > 3 {
				t.Fatalf("no progress: %+v", got)
			}
		})
	same(t, "shares", got, []share{{"2026-09-05", (2 * time.Hour).Milliseconds()},
		{"2026-09-06", (23 * time.Hour).Milliseconds()}, {"2026-09-07", (2 * time.Hour).Milliseconds()}})
}

// A day is cut at local midnight, and the day the clocks go forward has 23 hours.
func TestTimeOf_localDays(t *testing.T) {
	loc := zurich(t)
	from, to := time.Date(2026, 3, 1, 0, 0, 0, 0, loc), time.Date(2026, 4, 1, 0, 0, 0, 0, loc)
	start := time.Date(2026, 3, 28, 22, 0, 0, 0, loc)
	end := time.Date(2026, 3, 30, 1, 0, 0, 0, loc)
	got := timeOf([]metering.StatusChange{held("s1", "working", start, end.Sub(start))}, nil, nil, from, to, loc,
		nil, nil, nil)
	same(t, "daily", got.Daily, []apitypes.UsageTimeDay{
		{Day: "2026-03-28", AgentMs: (2 * time.Hour).Milliseconds()},
		{Day: "2026-03-29", AgentMs: (23 * time.Hour).Milliseconds()},
		{Day: "2026-03-30", AgentMs: (1 * time.Hour).Milliseconds()},
	})
	same(t, "agent", got.AgentMs, (26 * time.Hour).Milliseconds())
}

func TestTimeOf_medians(t *testing.T) {
	loc := zurich(t)
	from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, loc), time.Date(2026, 12, 2, 0, 0, 0, 0, loc)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, loc)
	changes := []metering.StatusChange{
		held("s1", "working", at, 10*time.Minute),
		held("s1", "approval", at.Add(10*time.Minute), 2*time.Minute),
		held("s1", "idle", at.Add(12*time.Minute), 20*time.Minute),
		held("s2", "working", at, 30*time.Minute),
		held("s3", "working", at, 40*time.Minute),
		held("s3", "question", at.Add(40*time.Minute), 4*time.Minute),
		held("s4", "idle", at, time.Hour), // waits only: no agent time, counts nowhere
	}
	turns := []WindowTurn{{SessionID: "s1", DurationMs: 1000}, {SessionID: "s1", DurationMs: 3000},
		{SessionID: "s2", DurationMs: 2000}, {SessionID: "s3", DurationMs: 9000}}
	inWindow := SessionFact{Merges: []time.Time{at.Add(time.Hour)}}
	facts := map[string]SessionFact{"s1": inWindow, "s2": inWindow, "s3": inWindow, "s4": inWindow}
	got := timeOf(changes, turns, nil, from, to, loc, facts, nil, nil)
	same(t, "sessions", got.Sessions, 3)
	same(t, "merged sessions", got.MergedSessions, 3)
	same(t, "waiting", got.WaitingMs, (26 * time.Minute).Milliseconds())
	same(t, "median session agent", got.MedianSessionAgentMs, (30 * time.Minute).Milliseconds())
	// s1 32 min, s2 30 min, s3 44 min
	same(t, "median session", got.MedianSessionMs, (32 * time.Minute).Milliseconds())

	// Without a merge in the window s2 leaves the medians, and only them: s1 and s3 are left. Its merges fall
	// before the window and on its end, which belongs to the next one.
	facts["s2"] = SessionFact{Merges: []time.Time{from.Add(-time.Minute), to}}
	unmerged := timeOf(changes, turns, nil, from, to, loc, facts, nil, nil)
	same(t, "sessions without s2's merge", unmerged.Sessions, 3)
	same(t, "merged sessions without s2's merge", unmerged.MergedSessions, 2)
	same(t, "agent without s2's merge", unmerged.AgentMs, got.AgentMs)
	same(t, "longest without s2's merge", len(unmerged.Longest), 3)
	same(t, "median session agent without s2's merge", unmerged.MedianSessionAgentMs,
		(25 * time.Minute).Milliseconds())
	same(t, "median session without s2's merge", unmerged.MedianSessionMs, (38 * time.Minute).Milliseconds())
	same(t, "turns", got.Turns, 4)
	same(t, "median turn", got.MedianTurnMs, int64(2500))
	// waits: s1 approval and idle joined 22, s3 4 min
	same(t, "median wait", got.MedianWaitMs, (13 * time.Minute).Milliseconds())

	empty := timeOf(nil, nil, nil, from, to, loc, nil, nil, nil)
	same(t, "empty", empty, apitypes.UsageTime{Daily: []apitypes.UsageTimeDay{},
		Longest: []apitypes.UsageTimeSession{}})
}

// A started session waits for its parent between turns, not for the owner: only approval, plan and question count.
func TestTimeOf_startedSessions(t *testing.T) {
	loc := zurich(t)
	from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, loc), time.Date(2026, 12, 2, 0, 0, 0, 0, loc)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, loc)
	parent := "parent"
	cases := []struct {
		name           string
		started        map[string]bool
		facts          map[string]SessionFact
		agent, waiting int64
		medianWait     int64
	}{
		{name: "top-level", agent: 10, waiting: 1 + 2 + 3 + 4 + 5 + 6, medianWait: 21},
		{name: "ledger parent", started: map[string]bool{"s1": true}, agent: 10, waiting: 1 + 2 + 3, medianWait: 6},
		{name: "live parent", facts: map[string]SessionFact{"s1": {ParentID: &parent}},
			agent: 10, waiting: 1 + 2 + 3, medianWait: 6},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			changes := chainer()("s1", at, "working", 10*time.Minute, "approval", time.Minute, "plan", 2*time.Minute,
				"question", 3*time.Minute, "idle", 4*time.Minute, "done", 5*time.Minute, "failed", 6*time.Minute)
			got := timeOf(changes, nil, c.started, from, to, loc, c.facts, nil, nil)
			same(t, "agent", got.AgentMs, c.agent*time.Minute.Milliseconds())
			same(t, "waiting", got.WaitingMs, c.waiting*time.Minute.Milliseconds())
			same(t, "median wait", got.MedianWaitMs, c.medianWait*time.Minute.Milliseconds())
		})
	}
}

// Consecutive owner-wait rows are one wait, cut to the window after joining; agent time or another session ends it.
func TestTimeOf_joinedWaits(t *testing.T) {
	loc := zurich(t)
	from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, loc), time.Date(2026, 12, 2, 0, 0, 0, 0, loc)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, loc)
	chain := chainer()
	m := time.Minute
	cases := []struct {
		name    string
		changes []metering.StatusChange
		want    time.Duration
	}{
		{"same status re-sent", chain("s1", at, "approval", 2*m, "approval", 3*m), 5 * m},
		{"approval then idle", chain("s1", at, "approval", 2*m, "idle", 8*m), 10 * m},
		{"done then idle", chain("s1", at, "done", 4*m, "idle", 6*m, "working", m), 10 * m},
		// 3 and 7 min, split by working: median of two.
		{"agent time ends it", chain("s1", at, "idle", 3*m, "working", m, "idle", 7*m), 5 * m},
		// Starts 30 min before the window: joined 40 min, 10 min inside.
		{"clipped after joining", chain("s1", from.Add(-30*m), "idle", 20*m, "approval", 20*m), 10 * m},
		// Two sessions back to back are two waits: 2 and 6 min, plus s3's 4.
		{"another session", slices.Concat(chain("s1", at, "idle", 2*m), chain("s2", at.Add(2*m), "idle", 6*m),
			chain("s3", at, "idle", 4*m)), 4 * m},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := timeOf(withAgent(from.Add(time.Hour), c.changes), nil, nil, from, to, loc, nil, nil, nil)
			same(t, "median wait", got.MedianWaitMs, c.want.Milliseconds())
		})
	}
}

// A between-turn wait counts its first idleCap; mid-turn waits and agent time are not capped.
func TestTimeOf_idleCap(t *testing.T) {
	loc := zurich(t)
	from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, loc), time.Date(2026, 12, 3, 0, 0, 0, 0, loc)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, loc)
	h := time.Hour
	chain := chainer()
	cases := []struct {
		name           string
		changes        []metering.StatusChange
		agent, waiting time.Duration
		daily          []apitypes.UsageTimeDay
	}{
		{name: "long idle", changes: chain("s1", at, "idle", 5*h), waiting: 2 * h},
		{name: "mid-turn uncapped", changes: chain("s1", at, "approval", 3*h, "idle", 3*h), waiting: 5 * h},
		{name: "joined between-turn rows share the cap", changes: chain("s1", at, "idle", h, "done", 2*h),
			waiting: 2 * h},
		{name: "agent time uncapped", changes: chain("s1", at, "working", 5*h), agent: 5 * h},
		{name: "cap before clipping", changes: chain("s1", from.Add(-h), "idle", 5*h), waiting: h},
		// The cap ran out before the window: the re-sent idle in it counts nothing.
		{name: "cap used before the window", changes: chain("s1", from.Add(-5*h), "idle", 4*h, "idle", 4*h)},
		{name: "across midnight", changes: chain("s1", time.Date(2026, 12, 1, 23, 0, 0, 0, loc), "idle", 4*h),
			waiting: 2 * h, daily: []apitypes.UsageTimeDay{
				{Day: "2026-12-01", AgentMs: time.Minute.Milliseconds(), WaitingMs: h.Milliseconds()},
				{Day: "2026-12-02", WaitingMs: h.Milliseconds()},
			}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := timeOf(withAgent(from.Add(h), c.changes), nil, nil, from, to, loc, nil, nil, nil)
			same(t, "agent", got.AgentMs, (c.agent + time.Minute).Milliseconds())
			same(t, "waiting", got.WaitingMs, c.waiting.Milliseconds())
			same(t, "median wait", got.MedianWaitMs, c.waiting.Milliseconds())
			if c.daily != nil {
				same(t, "daily", got.Daily, c.daily)
			}
		})
	}
}

func TestTimeOf_longest(t *testing.T) {
	loc := zurich(t)
	from, to := time.Date(2026, 12, 1, 0, 0, 0, 0, loc), time.Date(2026, 12, 2, 0, 0, 0, 0, loc)
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, loc)
	var changes []metering.StatusChange
	for i := range 10 {
		changes = append(changes, held(fmt.Sprintf("s%02d", i), "working", at, time.Duration(i/2+1)*time.Minute))
	}
	changes = append(changes, held("s09", "idle", at.Add(time.Hour), time.Minute))
	archived := at
	facts := map[string]SessionFact{"s09": {Title: "Nine", ArchivedAt: &archived}, "s08": {Title: "Eight"}}
	turns := []WindowTurn{{SessionID: "s09"}, {SessionID: "s09"}}
	got := timeOf(changes, turns, nil, from, to, loc, facts, map[string]string{"p1": "demo"}, nil)
	var ids []string
	for _, s := range got.Longest {
		ids = append(ids, s.SessionID)
	}
	same(t, "order", ids, []string{"s08", "s09", "s06", "s07", "s04", "s05", "s02", "s03"})
	same(t, "s09", got.Longest[1], apitypes.UsageTimeSession{SessionID: "s09", ProjectID: "p1",
		Title: "Nine", ProjectName: "demo", Archived: true, AgentMs: 300000, WaitingMs: 60000, Turns: 2})
	if !got.Longest[2].Deleted {
		t.Errorf("s06 has no live row, want deleted: %+v", got.Longest[2])
	}
}
