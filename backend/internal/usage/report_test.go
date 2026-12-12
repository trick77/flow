package usage

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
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

// A turn's per-model rows replace its own usage and cost.
func TestUsageReport_turnRows(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "own", Provider: "claude", Model: "own-model",
		InputTokens: 100, OutputTokens: 10, CostUSD: usd(1)}, "p1", t0)
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 2, Turn: "rows", Provider: "claude", Model: "own-model",
		InputTokens: 999, OutputTokens: 999, CostUSD: usd(9)}, "p1", t0.Add(time.Minute))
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
}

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
		{"impl", `works_in = 'parent'`},
		{"plan", `review_role = 'plan-reviewer', works_in = 'parent'`},
		{"rev", `review_role = 'reviewer', works_in = 'parent'`},
		{"started", `parent_id = 'parent'`},
	} {
		r.session(t, x.id, "claude", "api_key")
		if x.set != "" {
			r.exec(t, `UPDATE sessions SET `+x.set+` WHERE id = ?`, x.id)
		}
	}
	for i, id := range []string{"standard", "orc", "impl", "plan", "rev", "started"} {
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
