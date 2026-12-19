package usage

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/chats"
	"github.com/trick77/flow/internal/metering"
)

// turnIn records a turn that ended at ended in projectID.
func (r *rig) turnIn(t *testing.T, x metering.Turn, projectID string, ended time.Time) {
	t.Helper()
	x.ID, x.ProjectID = x.SessionID+"-"+x.Turn, projectID
	x.StartedAt, x.EndedAt = ended.Add(-time.Second), ended
	x.DurationMs, x.Outcome = 1000, "completed"
	if err := r.meter.RecordTurn(t.Context(), x); err != nil {
		t.Fatal(err)
	}
}

// helper records one of the backend's own model calls.
func (r *rig) helper(t *testing.T, c metering.HelperCall) {
	t.Helper()
	c.Task, c.Outcome, c.Provider, c.Model, c.StartedAt = "title", "ok", "openai", "mini", t0
	if err := r.meter.RecordHelperCall(t.Context(), c); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) serveUsage(t *testing.T, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/usage"+query, nil)
	w := httptest.NewRecorder()
	r.api.GetUsage(w, req)
	return w
}

func (r *rig) usageReport(t *testing.T, query string) apitypes.UsageReport {
	t.Helper()
	w := r.serveUsage(t, query)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var out apitypes.UsageReport
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// The Flow chat's usage is its own line, named here (no project row names it), and its rows carry the chat's title
// and link to no session; a helper call bound to no project stays the unnamed line it was.
func TestUsageReport_flowChat(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return t0.Add(12 * time.Hour) }
	r.exec(t, `INSERT INTO chats (id, title, created_at, updated_at) VALUES ('chat-1', 'Why does the cache miss?',
		?, ?)`, t0, t0)
	r.turnIn(t, metering.Turn{SessionID: "chat-1", Turn: "t1", Model: "claude-opus-5-5"}, chats.UsageProject,
		t0.Add(time.Hour))
	r.helper(t, metering.HelperCall{ID: "h1", ProjectID: ""})
	rep := r.usageReport(t, "?days=7")
	var chat, empty apitypes.UsageProject
	for _, p := range rep.Projects {
		switch p.ProjectID {
		case chats.UsageProject:
			chat = p
		case "":
			empty = p
		}
	}
	if chat.Name != chats.UsageName {
		t.Errorf("the chat's line %+v, want named %q", chat, chats.UsageName)
	}
	if empty.ProjectID != "" || empty.Name != "" {
		t.Errorf("the helper calls' line %+v: the empty id must stay unnamed", empty)
	}
	var row apitypes.UsageSessionRow
	for _, s := range rep.Sessions {
		if s.SessionID == "chat-1" {
			row = s
		}
	}
	if row.Title != "Why does the cache miss?" || !row.Deleted || row.ProjectName != chats.UsageName {
		t.Errorf("the chat's row %+v", row)
	}
}

func TestUsageReport_windowBounds(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) }
	zurich, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	from, to := time.Date(2026, 6, 9, 0, 0, 0, 0, zurich), time.Date(2026, 6, 16, 0, 0, 0, 0, zurich)
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "before", InputTokens: 1}, "p1",
		from.UTC().Add(-time.Millisecond))
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 2, Turn: "at-from", InputTokens: 1}, "p1", from.UTC())
	r.turnIn(t, metering.Turn{SessionID: "s2", Seq: 1, Turn: "at-to", InputTokens: 1}, "p1", to.UTC())
	r.turnIn(t, metering.Turn{SessionID: "s3", Seq: 1, Turn: "late", InputTokens: 1}, "p1",
		time.Date(2026, 6, 14, 23, 30, 0, 0, time.UTC))

	rep := r.usageReport(t, "?days=7")
	if !rep.From.Equal(from) || !rep.To.Equal(to) {
		t.Errorf("window %v .. %v, want %v .. %v", rep.From, rep.To, from, to)
	}
	same(t, "zone", rep.TimeZone, "Europe/Zurich")
	same(t, "turn count", rep.Totals.Turns, 2)
	var days []string
	for _, d := range rep.Daily {
		days = append(days, d.Day)
	}
	same(t, "days", days, []string{"2026-06-09", "2026-06-15"})
	if rep := r.usageReport(t, ""); rep.Days != 30 {
		t.Errorf("default days %d", rep.Days)
	}
	if w := r.serveUsage(t, "?days=14"); w.Code != http.StatusBadRequest {
		t.Errorf("days=14: %d", w.Code)
	}
}

// A turn's per-model rows replace its own usage and cost; tokens the turn has beyond its rows go to its own model,
// so the report counts them as the session page does.
func TestUsageReport_turnRows(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "own", Provider: "claude", Model: "own-model",
		InputTokens: 100, OutputTokens: 10, CostUSD: usd(1)}, "p1", t0)
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 2, Turn: "rows", Provider: "claude", Model: "own-model",
		InputTokens: 8, CostUSD: usd(9)}, "p1", t0.Add(time.Minute))
	r.model(t, metering.TurnModel{SessionID: "s1", Seq: 2, Turn: "rows", Provider: "claude", Model: "row-model",
		InputTokens: 10, CostUSD: usd(2)})

	rep := r.usageReport(t, "?days=7")
	same(t, "usage", rep.Totals.Usage, apitypes.TokenUsage{InputTokens: 110, OutputTokens: 10})
	isUSD(t, "cost", rep.Totals.CostUSD, 3)
	same(t, "models", rep.Models, []apitypes.UsageModel{
		{Provider: "claude", Model: "row-model", Turns: 1, Usage: apitypes.TokenUsage{InputTokens: 10}, CostUSD: usd(2)},
		{Provider: "claude", Model: "own-model", Turns: 1,
			Usage: apitypes.TokenUsage{InputTokens: 100, OutputTokens: 10}, CostUSD: usd(1)},
	})

	// Incomplete rows, the turn's own model among them, then not.
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 3, Turn: "short", Provider: "claude", Model: "row-model",
		InputTokens: 25, OutputTokens: 4}, "p1", t0.Add(2*time.Minute))
	r.model(t, metering.TurnModel{SessionID: "s1", Seq: 3, Turn: "short", Provider: "claude", Model: "row-model",
		InputTokens: 5, OutputTokens: 9})
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 4, Turn: "missing", Provider: "claude", Model: "own-model",
		InputTokens: 30}, "p1", t0.Add(3*time.Minute))
	r.model(t, metering.TurnModel{SessionID: "s1", Seq: 4, Turn: "missing", Provider: "claude", Model: "row-model",
		InputTokens: 10})
	rep = r.usageReport(t, "?days=7")
	same(t, "models", rep.Models, []apitypes.UsageModel{
		{Provider: "claude", Model: "row-model", Turns: 3,
			Usage: apitypes.TokenUsage{InputTokens: 10 + 25 + 10, OutputTokens: 9}, CostUSD: usd(2)},
		{Provider: "claude", Model: "own-model", Turns: 2,
			Usage: apitypes.TokenUsage{InputTokens: 100 + 20, OutputTokens: 10}, CostUSD: usd(1)},
	})
}

// Where the clocks go forward at midnight the window ends and starts at that day's first moment, 1:00.
func TestUsageReport_windowWithoutMidnight(t *testing.T) {
	for zone, day := range map[string]time.Time{
		"America/Santiago": time.Date(2026, 9, 6, 0, 0, 0, 0, time.UTC),
		"America/Havana":   time.Date(2026, 3, 8, 0, 0, 0, 0, time.UTC),
	} {
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		first := time.Date(day.Year(), day.Month(), day.Day(), 1, 0, 0, 0, loc)
		if got := dayStart(day.Year(), day.Month(), day.Day(), loc); !got.Equal(first) {
			t.Errorf("%s starts %s at %v, want %v", zone, day.Format(time.DateOnly), got, first)
		}
		r := newRig(t)
		r.api.Zone = fixedZone(zone)
		r.api.Now = func() time.Time { return first.Add(-12 * time.Hour) }
		if rep := r.usageReport(t, "?days=7"); !rep.To.Equal(first) {
			t.Errorf("%s: window ends %v, want %v", zone, rep.To, first)
		}
	}
}

type fixedZone string

func (z fixedZone) TimeZone(context.Context) (string, error) { return string(z), nil }

func TestUsageReport_helpers(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.session(t, "s1", "claude", "api_key")
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "claude", Model: "opus",
		InputTokens: 5, CostUSD: usd(2)}, "p1", t0)
	s1, prompt := "s1", int64(100)
	r.helper(t, metering.HelperCall{ID: "h1", SessionID: &s1, ProjectID: "p1", PromptTokens: &prompt, InputTokens: 5,
		OutputTokens: 1, CostUSD: usd(1)})
	r.helper(t, metering.HelperCall{ID: "h2", InputTokens: 7, OutputTokens: 2})

	rep := r.usageReport(t, "?days=7")
	same(t, "helpers", rep.Helpers,
		apitypes.UsageHelpers{Calls: 2, InputTokens: 107, OutputTokens: 3, CostUSD: usd(1)})
	isUSD(t, "totals cost", rep.Totals.CostUSD, 3)
	if len(rep.Sessions) != 1 || rep.Sessions[0].SessionID != "s1" {
		t.Errorf("sessions %+v, want only s1", rep.Sessions)
	}
	projects := map[string]apitypes.UsageProject{}
	for _, p := range rep.Projects {
		projects[p.ProjectID] = p
	}
	if _, ok := projects[""]; !ok {
		t.Errorf("no project for the unbound helper: %+v", rep.Projects)
	}
	isUSD(t, "project p1 cost", projects["p1"].CostUSD, 3)
}

func TestUsageReport_roles(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.session(t, "parent", "claude", "api_key")
	for _, x := range []struct{ id, set string }{
		{"standard", ""},
		{"orc", `role = 'orchestrator'`},
		{"impl", `works_in = 'parent', parent_id = 'parent'`},
		{"plan", `review_role = 'plan-reviewer', works_in = 'parent'`},
		{"rev", `review_role = 'reviewer', works_in = 'parent'`},
		{"started", `parent_id = 'parent'`},
		// A build forked from its spec session: works in it, nobody started it.
		{"fork", `works_in = 'parent', spec_id = 'parent', from_spec = 1`},
	} {
		r.session(t, x.id, "claude", "api_key")
		if x.set != "" {
			r.exec(t, `UPDATE sessions SET `+x.set+` WHERE id = ?`, x.id)
		}
	}
	for i, id := range []string{"standard", "orc", "impl", "plan", "rev", "started", "fork"} {
		r.turnIn(t, metering.Turn{SessionID: id, Seq: 1, Turn: "t1", Provider: "claude", InputTokens: 1}, "p1",
			t0.Add(time.Duration(i)*time.Minute))
	}
	// A ledger row whose session row is gone.
	r.session(t, "deleted-later", "claude", "api_key")
	r.turnIn(t, metering.Turn{SessionID: "deleted-later", Seq: 1, Turn: "t1", Provider: "claude", InputTokens: 1},
		"p1", t0)
	r.exec(t, `DELETE FROM sessions WHERE id = 'deleted-later'`)

	var roles []apitypes.UsageRoleKind
	for _, x := range r.usageReport(t, "?days=7").Roles {
		roles = append(roles, x.Role)
	}
	same(t, "roles", roles, []apitypes.UsageRoleKind{
		apitypes.UsageRoleKindStandard, apitypes.UsageRoleKindOrchestrator, apitypes.UsageRoleKindImplementer,
		apitypes.UsageRoleKindPlanReviewer, apitypes.UsageRoleKindReviewer, apitypes.UsageRoleKindStarted,
		apitypes.UsageRoleKindDeleted,
	})
}

// Models, days and projects each add up to the totals; roles and helpers too, a helper's cache lanes included.
func TestUsageReport_invariants(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.session(t, "s1", "claude", "api_key")
	r.session(t, "s2", "claude", "api_key")
	r.exec(t, `UPDATE sessions SET role = 'orchestrator' WHERE id = 's2'`)
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "claude", Model: "a",
		CostUSD: usd(1)}, "p1", t0)
	r.model(t, metering.TurnModel{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "claude", Model: "a",
		InputTokens: 10, CostUSD: usd(1)})
	r.model(t, metering.TurnModel{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "claude", Model: "b",
		InputTokens: 5, CostUSD: usd(2)})
	r.turnIn(t, metering.Turn{SessionID: "s2", Seq: 1, Turn: "t1", Provider: "opencode", Model: "x/y",
		InputTokens: 7, CostUSD: usd(3)}, "p1", t0.Add(24*time.Hour))
	s1, prompt, read := "s1", int64(10000), int64(8000)
	r.helper(t, metering.HelperCall{ID: "h1", SessionID: &s1, ProjectID: "p1", PromptTokens: &prompt,
		InputTokens: 2000, CacheReadTokens: &read, OutputTokens: 2, CostUSD: usd(1)})
	r.helper(t, metering.HelperCall{ID: "h2", InputTokens: 1, CacheReadTokens: &read, OutputTokens: 1})

	rep := r.usageReport(t, "?days=7")
	var models, days, projects apitypes.TokenUsage
	for _, m := range rep.Models {
		addTokens(&models, m.Usage)
	}
	for _, d := range rep.Daily {
		for _, m := range d.Models {
			addTokens(&days, m.Usage)
		}
	}
	for _, p := range rep.Projects {
		addTokens(&projects, p.Usage)
	}
	same(t, "models == totals", models, rep.Totals.Usage)
	same(t, "daily == totals", days, rep.Totals.Usage)
	same(t, "projects == totals", projects, rep.Totals.Usage)

	var roles apitypes.TokenUsage
	var rolesCost float64
	for _, x := range rep.Roles {
		addTokens(&roles, x.Usage)
		rolesCost += costOf(x.CostUSD)
	}
	rolesPrompt := roles.InputTokens + roles.CacheReadTokens + roles.CacheWriteTokens
	totalPrompt := rep.Totals.Usage.InputTokens + rep.Totals.Usage.CacheReadTokens +
		rep.Totals.Usage.CacheWriteTokens
	if got := rolesPrompt + rep.Helpers.InputTokens; got != totalPrompt {
		t.Errorf("roles + helper prompt %d, want %d", got, totalPrompt)
	}
	if got := roles.OutputTokens + rep.Helpers.OutputTokens; got != rep.Totals.Usage.OutputTokens {
		t.Errorf("roles + helper output %d, want %d", got, rep.Totals.Usage.OutputTokens)
	}
	if got, want := rolesCost+costOf(rep.Helpers.CostUSD), costOf(rep.Totals.CostUSD); got != want {
		t.Errorf("roles + helpers cost %v, want %v", got, want)
	}
}

func costOf(c *float64) float64 {
	if c == nil {
		return 0
	}
	return *c
}

// A session's status changes give its time; one with no ended turn in the window keeps its title and project.
func TestUsageReport_time(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.session(t, "s1", "claude", "api_key")
	r.session(t, "gone", "claude", "api_key")
	r.session(t, "s2", "claude", "api_key")
	r.exec(t, `INSERT INTO projects (id, name) VALUES ('p2', 'other')`)
	r.exec(t, `UPDATE sessions SET project_id = 'p2' WHERE id = 's2'`)
	change := func(id, project string, seq int64, from string, fromAt *time.Time, to string, at time.Time) {
		t.Helper()
		if err := r.meter.RecordStatusChange(t.Context(), metering.StatusChange{ID: fmt.Sprintf("%s-%d", id, seq),
			SessionID: id, ProjectID: project, Seq: seq, FromStatus: from, FromAt: fromAt, ToStatus: to,
			At: at}); err != nil {
			t.Fatal(err)
		}
	}
	at := func(d time.Duration) *time.Time { x := t0.Add(d); return &x }
	change("s1", "p1", 1, "", nil, "working", t0)
	change("s1", "p1", 2, "working", at(0), "approval", t0.Add(10*time.Minute))
	change("s1", "p1", 3, "approval", at(10*time.Minute), "working", t0.Add(12*time.Minute))
	change("s1", "p1", 4, "working", at(12*time.Minute), "idle", t0.Add(20*time.Minute))
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 4, Turn: "t1"}, "p1", t0.Add(20*time.Minute))
	// No turn ended: the hour it worked counts, the queued it still holds does not.
	change("s2", "p2", 1, "", nil, "working", t0)
	change("s2", "p2", 2, "working", at(0), "queued", t0.Add(time.Hour))
	// Before the window: counts nowhere.
	old := t0.Add(-30 * 24 * time.Hour)
	change("gone", "p1", 1, "working", &old, "idle", old.Add(time.Hour))
	r.exec(t, `DELETE FROM sessions WHERE id = 'gone'`)

	got := r.usageReport(t, "?days=7").Time
	same(t, "agent", got.AgentMs, (78 * time.Minute).Milliseconds())
	same(t, "waiting", got.WaitingMs, (2 * time.Minute).Milliseconds())
	same(t, "sessions", got.Sessions, 2)
	same(t, "merged sessions", got.MergedSessions, 0)
	same(t, "median session agent", got.MedianSessionAgentMs, int64(0))
	same(t, "turns", got.Turns, 1)
	same(t, "median turn", got.MedianTurnMs, int64(1000))
	same(t, "daily", got.Daily, []apitypes.UsageTimeDay{{Day: "2026-12-01",
		AgentMs: (78 * time.Minute).Milliseconds(), WaitingMs: (2 * time.Minute).Milliseconds()}})
	same(t, "longest", got.Longest, []apitypes.UsageTimeSession{
		{SessionID: "s2", ProjectID: "p2", Title: "Title s2", ProjectName: "other",
			AgentMs: time.Hour.Milliseconds()},
		{SessionID: "s1", ProjectID: "p1", Title: "Title s1", ProjectName: "demo",
			AgentMs: (18 * time.Minute).Milliseconds(), WaitingMs: (2 * time.Minute).Milliseconds(), Turns: 1},
	})

	// s1's course stamps a merge in the window: the medians are s1's alone. s2's merged long before it.
	r.exec(t, `UPDATE sessions SET course = ? WHERE id = 's1'`,
		`{"steps":[{"id":"merge","state":"done","round":1,"at":"`+t0.Add(20*time.Minute).Format(time.RFC3339)+`"}]}`)
	r.exec(t, `UPDATE sessions SET course = ? WHERE id = 's2'`,
		`{"steps":[],"earlier":[{"seq":1,"mergedAt":"`+old.Format(time.RFC3339)+`"}]}`)
	got = r.usageReport(t, "?days=7").Time
	same(t, "merged sessions after the merge", got.MergedSessions, 1)
	same(t, "median session agent after the merge", got.MedianSessionAgentMs, (18 * time.Minute).Milliseconds())
	same(t, "median session after the merge", got.MedianSessionMs, (20 * time.Minute).Milliseconds())
}

// A wait begun before the window used its cap there, read from the rows before it; a started session stays started
// from an old ledger turn after its parent's deletion cleared the live column.
func TestUsageReport_timeBeforeTheWindow(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	from := time.Date(2026, 11, 25, 23, 0, 0, 0, time.UTC) // local midnight 26.11.2026, 7 days back
	r.session(t, "s3", "claude", "api_key")
	r.session(t, "par", "claude", "api_key")
	r.session(t, "kid", "claude", "api_key")
	r.exec(t, `UPDATE sessions SET parent_id = 'par' WHERE id = 'kid'`)
	seq := map[string]int64{}
	step := func(id, status string, start time.Time, d time.Duration) {
		t.Helper()
		seq[id]++
		if err := r.meter.RecordStatusChange(t.Context(), metering.StatusChange{
			ID: fmt.Sprintf("%s-%d", id, seq[id]), SessionID: id, ProjectID: "p1", Seq: seq[id],
			FromStatus: status, FromAt: &start, ToStatus: "next", At: start.Add(d)}); err != nil {
			t.Fatal(err)
		}
	}
	h := time.Hour
	step("s3", "working", from.Add(-6*h), h)
	step("s3", "idle", from.Add(-5*h), 4*h)
	step("s3", "idle", from.Add(-h), 4*h)
	step("s3", "working", from.Add(3*h), h)
	parent := "par"
	r.turnIn(t, metering.Turn{SessionID: "kid", Seq: 1, Turn: "t0", ParentSessionID: &parent}, "p1",
		from.Add(-30*24*h))
	r.exec(t, `DELETE FROM sessions WHERE id = 'par'`)
	step("kid", "working", from.Add(h), h)
	step("kid", "idle", from.Add(2*h), h)

	got := r.usageReport(t, "?days=7").Time
	same(t, "agent", got.AgentMs, (2 * h).Milliseconds())
	same(t, "waiting", got.WaitingMs, int64(0))
	same(t, "median wait", got.MedianWaitMs, int64(0))
}
