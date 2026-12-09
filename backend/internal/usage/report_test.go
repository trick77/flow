package usage

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/metering"
)

type fixedZone string

func (z fixedZone) TimeZone(context.Context) (string, error) { return string(z), nil }

type errorZone struct{}

func (errorZone) TimeZone(context.Context) (string, error) { return "", context.Canceled }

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
	c.Task, c.Outcome = "title", "ok"
	if c.Provider == "" {
		c.Provider = "openai"
	}
	if c.Model == "" {
		c.Model = "mini"
	}
	if c.StartedAt.IsZero() {
		c.StartedAt = t0
	}
	if err := r.meter.RecordHelperCall(t.Context(), c); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) serveUsage(t *testing.T, query string, token bool) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if token {
		ctx = httpapi.WithToken(ctx)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/usage"+query, nil)
	w := httptest.NewRecorder()
	r.api.GetUsage(w, req)
	return w
}

func (r *rig) usageReport(t *testing.T, query string) apitypes.UsageReport {
	t.Helper()
	w := r.serveUsage(t, query, false)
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
	same(t, "session count", rep.Totals.Sessions, 2)
	var days []string
	for _, d := range rep.Daily {
		days = append(days, d.Day)
	}
	same(t, "days", days, []string{"2026-06-09", "2026-06-15"})
}

func TestUsageReport_dstWindow(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 3, 30, 10, 0, 0, 0, time.UTC) } // 12:00 Zurich
	zurich, err := time.LoadLocation("Europe/Zurich")
	if err != nil {
		t.Fatal(err)
	}
	from, to := time.Date(2026, 3, 24, 0, 0, 0, 0, zurich), time.Date(2026, 3, 31, 0, 0, 0, 0, zurich)
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "t1", InputTokens: 1}, "p1",
		time.Date(2026, 3, 29, 10, 0, 0, 0, time.UTC))

	rep := r.usageReport(t, "?days=7")
	if !rep.From.Equal(from) || !rep.To.Equal(to) {
		t.Errorf("window %v .. %v, want %v .. %v", rep.From, rep.To, from, to)
	}
	if d := to.Sub(from); d != 167*time.Hour {
		t.Errorf("window is %v, want 167h", d)
	}
	if len(rep.Daily) != 1 || rep.Daily[0].Day != "2026-03-29" {
		t.Errorf("days %+v, want the one on 2026-03-29", rep.Daily)
	}
}

func TestUsageReport_days(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC) }
	for query, want := range map[string]int{"": 30, "?days=7": 7, "?days=30": 30, "?days=90": 90} {
		if rep := r.usageReport(t, query); rep.Days != want {
			t.Errorf("%q: days %d, want %d", query, rep.Days, want)
		}
	}
	for _, query := range []string{"?days=14", "?days=abc", "?days="} {
		w := r.serveUsage(t, query, false)
		var e apitypes.Error
		if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusBadRequest || e.Code != apitypes.ErrorCodeInvalidRequest || e.Field != "days" {
			t.Errorf("%q: %d %+v", query, w.Code, e)
		}
	}
}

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

func TestUsageReport_nullCost(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	for i, m := range []string{"free-a", "free-b"} {
		r.model(t, metering.TurnModel{SessionID: "s1", Seq: 1, Turn: "free", Provider: "claude", Model: m,
			InputTokens: int64(i + 1)})
	}
	r.model(t, metering.TurnModel{SessionID: "s1", Seq: 2, Turn: "paid", Provider: "claude", Model: "paid",
		InputTokens: 1, CostUSD: usd(1)})
	r.model(t, metering.TurnModel{SessionID: "s1", Seq: 3, Turn: "paid-again", Provider: "claude", Model: "paid",
		InputTokens: 1})
	for _, seq := range []int64{1, 2, 3} {
		r.turnIn(t, metering.Turn{SessionID: "s1", Seq: seq, Turn: map[int64]string{1: "free", 2: "paid",
			3: "paid-again"}[seq], Provider: "claude"}, "p1", t0)
	}

	rep := r.usageReport(t, "?days=7")
	got := map[string]*float64{}
	for _, m := range rep.Models {
		got[m.Model] = m.CostUSD
	}
	if got["free-a"] != nil || got["free-b"] != nil {
		t.Errorf("unpriced models carry a cost: %+v", rep.Models)
	}
	isUSD(t, "paid", got["paid"], 1)
}

func TestUsageReport_helpers(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.session(t, "s1", "claude", "api_key")
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "claude", Model: "opus",
		InputTokens: 5, CostUSD: usd(2)}, "p1", t0)
	s1, prompt := "s1", int64(100)
	r.helper(t, metering.HelperCall{ID: "h1", SessionID: &s1, ProjectID: "p1", Provider: "openai", Model: "mini",
		PromptTokens: &prompt, InputTokens: 5, OutputTokens: 1, CostUSD: usd(1)})
	r.helper(t, metering.HelperCall{ID: "h2", InputTokens: 7, OutputTokens: 2})

	rep := r.usageReport(t, "?days=7")
	same(t, "helpers", rep.Helpers,
		apitypes.UsageHelpers{Calls: 2, InputTokens: 107, OutputTokens: 3, CostUSD: usd(1)})
	same(t, "totals usage", rep.Totals.Usage, apitypes.TokenUsage{InputTokens: 112, OutputTokens: 3})
	isUSD(t, "totals cost", rep.Totals.CostUSD, 3)
	same(t, "roles", rep.Roles, []apitypes.UsageRole{
		{Role: apitypes.UsageRoleKindStandard, Usage: apitypes.TokenUsage{InputTokens: 5}, CostUSD: usd(2)},
	})
	if len(rep.Sessions) != 1 || rep.Sessions[0].SessionID != "s1" {
		t.Errorf("sessions %+v, want only s1", rep.Sessions)
	}
	var models []string
	for _, m := range rep.Models {
		models = append(models, m.Model)
	}
	same(t, "models", models, []string{"opus", "mini"})
	projects := map[string]apitypes.UsageProject{}
	for _, p := range rep.Projects {
		projects[p.ProjectID] = p
	}
	if _, ok := projects[""]; !ok {
		t.Errorf("no project for the unbound helper: %+v", rep.Projects)
	}
	isUSD(t, "project p1 cost", projects["p1"].CostUSD, 3)
	if len(rep.Daily) != 1 || len(rep.Daily[0].Models) != 2 {
		t.Errorf("daily %+v, want the one day with both models", rep.Daily)
	}
}

func TestUsageReport_helperLabel(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.session(t, "s1", "claude", "api_key")
	// An agent model llmwire knows too keeps the catalog's name: no label.
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "claude", Model: "glm-5.3-flash",
		InputTokens: 5, CostUSD: usd(3)}, "p1", t0)
	r.helper(t, metering.HelperCall{ID: "h1", Provider: "zai", Model: "glm-5.3-flash", InputTokens: 7,
		CostUSD: usd(2)})
	r.helper(t, metering.HelperCall{ID: "h2", InputTokens: 1, CostUSD: usd(1)})
	// A helper call folded into an agent model's sum leaves it the catalog's name too.
	r.helper(t, metering.HelperCall{ID: "h3", Provider: "claude", Model: "glm-5.3-flash", InputTokens: 1})

	labels := map[string]string{}
	for _, m := range r.usageReport(t, "?days=7").Models {
		labels[m.Provider+"/"+m.Model] = m.Label
	}
	same(t, "labels", labels, map[string]string{
		"claude/glm-5.3-flash": "", "zai/glm-5.3-flash": "GLM 5.3 Flash", "openai/mini": "",
	})
}

func TestUsageReport_helperCacheLanes(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.session(t, "s1", "claude", "api_key")
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "claude", Model: "opus",
		InputTokens: 5}, "p1", t0)
	s1, prompt, read := "s1", int64(10000), int64(8000)
	r.helper(t, metering.HelperCall{ID: "h1", SessionID: &s1, ProjectID: "p1", Provider: "openai", Model: "mini",
		PromptTokens: &prompt, InputTokens: 2000, CacheReadTokens: &read, OutputTokens: 500, CostUSD: usd(1)})

	rep := r.usageReport(t, "?days=7")
	same(t, "helper row lanes", rep.Totals.Usage,
		apitypes.TokenUsage{InputTokens: 2005, OutputTokens: 500, CacheReadTokens: 8000})
	same(t, "helper summary keeps the prompt total", rep.Helpers,
		apitypes.UsageHelpers{Calls: 1, InputTokens: 10000, OutputTokens: 500, CostUSD: usd(1)})
	var roles apitypes.TokenUsage
	for _, role := range rep.Roles {
		addTokens(&roles, role.Usage)
	}
	rolePrompt := roles.InputTokens + roles.CacheReadTokens + roles.CacheWriteTokens
	totalPrompt := rep.Totals.Usage.InputTokens + rep.Totals.Usage.CacheReadTokens +
		rep.Totals.Usage.CacheWriteTokens
	if got := rolePrompt + rep.Helpers.InputTokens; got != totalPrompt {
		t.Errorf("roles + helper prompt %d, want %d", got, totalPrompt)
	}
	if got := roles.OutputTokens + rep.Helpers.OutputTokens; got != rep.Totals.Usage.OutputTokens {
		t.Errorf("roles + helper output %d, want %d", got, rep.Totals.Usage.OutputTokens)
	}
}

func TestUsageReport_emptyModelStays(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "opencode", InputTokens: 9}, "p1", t0)

	rep := r.usageReport(t, "?days=7")
	if len(rep.Models) != 1 || rep.Models[0].Model != "" || rep.Models[0].Provider != "opencode" {
		t.Fatalf("models %+v, want the empty model", rep.Models)
	}
	same(t, "tokens", rep.Models[0].Usage, apitypes.TokenUsage{InputTokens: 9})
}

func TestUsageReport_helperNilPromptAddsCache(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	read := int64(8000)
	r.helper(t, metering.HelperCall{ID: "h1", InputTokens: 2000, CacheReadTokens: &read, OutputTokens: 500})

	rep := r.usageReport(t, "?days=7")
	same(t, "helpers", rep.Helpers,
		apitypes.UsageHelpers{Calls: 1, InputTokens: 10000, OutputTokens: 500})
	same(t, "totals", rep.Totals.Usage,
		apitypes.TokenUsage{InputTokens: 2000, OutputTokens: 500, CacheReadTokens: 8000})
}

func TestUsageReport_ledgerParentKeepsStarted(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.session(t, "child", "claude", "api_key")
	parent := "gone"
	r.turnIn(t, metering.Turn{SessionID: "child", ParentSessionID: &parent, Seq: 1, Turn: "t1",
		Provider: "claude", InputTokens: 1}, "p1", t0)

	rep := r.usageReport(t, "?days=7")
	if len(rep.Roles) != 1 || rep.Roles[0].Role != apitypes.UsageRoleKindStarted {
		t.Errorf("roles %+v, want started from the ledger parent", rep.Roles)
	}
}

func TestUsageReport_zoneErrorAnswers(t *testing.T) {
	r := newRig(t)
	r.api.Zone = errorZone{}
	w := r.serveUsage(t, "?days=7", false)
	var e apitypes.Error
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusInternalServerError || e.Code != apitypes.ErrorCodeInternal {
		t.Errorf("%d %+v, want internal", w.Code, e)
	}
}

func TestUsageReport_helperModelHasNoTurns(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.session(t, "s1", "claude", "api_key")
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "claude", Model: "opus"}, "p1", t0)
	r.model(t, metering.TurnModel{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "claude", Model: "opus"})
	r.helper(t, metering.HelperCall{ID: "h1", InputTokens: 10, OutputTokens: 2})

	rep := r.usageReport(t, "?days=7")
	turns := map[string]int{}
	for _, m := range rep.Models {
		turns[modelKeyOf(m)] = m.Turns
	}
	same(t, "turn model", turns["claude/opus"], 1)
	same(t, "helper-only model", turns["openai/mini"], 0)
}

func modelKeyOf(m apitypes.UsageModel) string { return m.Provider + "/" + m.Model }

func TestUsageReport_sessionProvider(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "opencode", Model: "x/y"}, "p1", t0)
	r.model(t, metering.TurnModel{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "opencode", Model: "x/y"})

	rep := r.usageReport(t, "?days=7")
	if len(rep.Sessions) != 1 || rep.Sessions[0].Provider != "opencode" || rep.Sessions[0].Model != "x/y" {
		t.Errorf("session %+v, want opencode x/y", rep.Sessions)
	}
}

func TestUsageReport_localZoneFallsBack(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.api.Zone = fixedZone("Local")
	rep := r.usageReport(t, "?days=7")
	same(t, "zone", rep.TimeZone, "Europe/Zurich")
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
	// A turn in a project that is deleted afterwards keeps its id but loses the name.
	r.exec(t, `INSERT INTO projects (id, name) VALUES ('p2', 'gone-project')`)
	r.turnIn(t, metering.Turn{SessionID: "standard", Seq: 2, Turn: "t2", Provider: "claude", InputTokens: 1},
		"p2", t0.Add(time.Hour))
	r.exec(t, `DELETE FROM projects WHERE id = 'p2'`)

	rep := r.usageReport(t, "?days=7")
	var roles []apitypes.UsageRoleKind
	for _, x := range rep.Roles {
		roles = append(roles, x.Role)
	}
	same(t, "roles", roles, []apitypes.UsageRoleKind{
		apitypes.UsageRoleKindStandard, apitypes.UsageRoleKindOrchestrator, apitypes.UsageRoleKindImplementer,
		apitypes.UsageRoleKindPlanReviewer, apitypes.UsageRoleKindReviewer, apitypes.UsageRoleKindStarted,
		apitypes.UsageRoleKindDeleted,
	})
	for _, p := range rep.Projects {
		if p.ProjectID == "p2" && p.Name != "" {
			t.Errorf("deleted project has name %q", p.Name)
		}
	}
}

func TestUsageReport_topSessions(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	for i := 1; i <= 9; i++ {
		id := []string{"s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8", "s9"}[i-1]
		r.turnIn(t, metering.Turn{SessionID: id, Seq: 1, Turn: "t1", Provider: "claude", InputTokens: int64(i),
			CostUSD: usd(float64(10 - i))}, "p1", t0)
	}
	rep := r.usageReport(t, "?days=7")
	if len(rep.Sessions) != 8 {
		t.Fatalf("%d sessions, want 8", len(rep.Sessions))
	}
	var ids []string
	for _, s := range rep.Sessions {
		ids = append(ids, s.SessionID)
	}
	same(t, "ids", ids, []string{"s1", "s2", "s3", "s4", "s5", "s6", "s7", "s8"})

	// Without costs the token count orders them; a costed session still comes first.
	r2 := newRig(t)
	r2.api.Now = r.api.Now
	for id, tokens := range map[string]int64{"costed": 1, "many": 1000, "few": 10} {
		turn := metering.Turn{SessionID: id, Seq: 1, Turn: "t1", Provider: "claude", InputTokens: tokens}
		if id == "costed" {
			turn.CostUSD = usd(1)
		}
		r2.turnIn(t, turn, "p1", t0)
	}
	rep = r2.usageReport(t, "?days=7")
	ids = nil
	for _, s := range rep.Sessions {
		ids = append(ids, s.SessionID)
	}
	same(t, "order by cost, then tokens", ids, []string{"costed", "many", "few"})

	// The session's model: highest cost, without any cost the most tokens, ties by model id.
	r3 := newRig(t)
	r3.api.Now = r.api.Now
	type mx struct {
		model string
		in    int64
		cost  *float64
	}
	for _, x := range []struct {
		session string
		rows    []mx
	}{
		{"costed", []mx{{"a", 1, usd(2)}, {"b", 1, usd(5)}}},
		{"tokens", []mx{{"a", 10, nil}, {"b", 20, nil}}},
		{"tie", []mx{{"b", 10, nil}, {"a", 10, nil}}},
	} {
		r3.turnIn(t, metering.Turn{SessionID: x.session, Seq: 1, Turn: "t1", Provider: "claude"}, "p1", t0)
		for _, m := range x.rows {
			r3.model(t, metering.TurnModel{SessionID: x.session, Seq: 1, Turn: "t1", Provider: "claude",
				Model: m.model, InputTokens: m.in, CostUSD: m.cost})
		}
	}
	rep = r3.usageReport(t, "?days=7")
	models := map[string]string{}
	for _, s := range rep.Sessions {
		models[s.SessionID] = s.Model
	}
	same(t, "session models", models, map[string]string{"costed": "b", "tokens": "b", "tie": "a"})
}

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
	r.turnIn(t, metering.Turn{SessionID: "s3", Seq: 1, Turn: "t1", Provider: "claude", Model: "c", CostUSD: usd(9)},
		"p1", t0.Add(25*time.Hour))
	r.model(t, metering.TurnModel{SessionID: "s3", Seq: 1, Turn: "t1", Provider: "claude", Model: "c",
		InputTokens: 3})
	s1 := "s1"
	r.helper(t, metering.HelperCall{ID: "h1", SessionID: &s1, ProjectID: "p1", InputTokens: 4, OutputTokens: 2,
		CostUSD: usd(1)})
	r.helper(t, metering.HelperCall{ID: "h2", InputTokens: 1, OutputTokens: 1})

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

func TestUsageReport_tokenReadsTheSame(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	r.turnIn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "t1", Provider: "claude", InputTokens: 1, CostUSD: usd(1)},
		"p1", t0)
	owner, token := r.serveUsage(t, "?days=7", false), r.serveUsage(t, "?days=7", true)
	if token.Code != http.StatusOK || token.Body.String() != owner.Body.String() {
		t.Errorf("token: %d %s\nowner: %s", token.Code, token.Body, owner.Body)
	}
}

func TestUsageReport_empty(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	w := r.serveUsage(t, "", false)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	body := w.Body.String()
	for _, k := range []string{"models", "daily", "projects", "roles", "sessions"} {
		if !strings.Contains(body, `"`+k+`":[]`) {
			t.Errorf("%s is not [] in %s", k, body)
		}
	}
	var rep apitypes.UsageReport
	if err := json.Unmarshal(w.Body.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if rep.Totals.Turns != 0 || rep.Totals.Sessions != 0 || rep.Totals.CostUSD != nil {
		t.Errorf("totals %+v", rep.Totals)
	}
	same(t, "usage", rep.Totals.Usage, apitypes.TokenUsage{})
}
