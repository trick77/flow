package usage

import (
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
	"github.com/trick77/toolkit/llmwire"
)

var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

type rig struct {
	db    *sql.DB
	api   *API
	meter metering.SQL
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	r := &rig{db: db, meter: metering.SQL{DB: db},
		api: &API{Sessions: &sessions.Service{Store: sessions.SQL{DB: db}}, Ledger: SQL{DB: db}}}
	r.exec(t, `INSERT INTO projects (id, name) VALUES ('p1', 'demo')`)
	return r
}

func (r *rig) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := r.db.ExecContext(t.Context(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) session(t *testing.T, id, provider, auth string) {
	t.Helper()
	r.exec(t, `INSERT INTO sessions (id, project_id, name, title, provider, claude_auth, model, mode, branch)
		VALUES (?, 'p1', ?, ?, ?, ?, 'session-model', 'auto', ?)`, id, id, "Title "+id, provider, auth, "flow/"+id)
}

func (r *rig) turn(t *testing.T, x metering.Turn) {
	t.Helper()
	x.ID, x.ProjectID = x.SessionID+"-"+x.Turn, "p1"
	if x.StartedAt.IsZero() {
		x.StartedAt = t0.Add(time.Duration(x.Seq) * time.Minute)
	}
	x.DurationMs = 1000
	x.EndedAt = x.StartedAt.Add(time.Second)
	x.Outcome = "completed"
	if err := r.meter.RecordTurn(t.Context(), x); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) model(t *testing.T, m metering.TurnModel) {
	t.Helper()
	m.ID, m.ProjectID, m.EndedAt = m.SessionID+"-"+m.Turn+"-"+m.Model, "p1", t0
	if err := r.meter.RecordTurnModel(t.Context(), m); err != nil {
		t.Fatal(err)
	}
}

func (r *rig) serve(t *testing.T, id, query string, token bool) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if token {
		ctx = httpapi.WithToken(ctx)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/sessions/"+id+"/usage"+query, nil)
	req.SetPathValue("sessionId", id)
	w := httptest.NewRecorder()
	r.api.GetSessionUsage(w, req)
	return w
}

// get reads the usage with its turns.
func (r *rig) get(t *testing.T, id string) (apitypes.SessionUsage, string) {
	t.Helper()
	w := r.serve(t, id, "?turns=true", false)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	body := w.Body.String()
	var u apitypes.SessionUsage
	if err := json.Unmarshal([]byte(body), &u); err != nil {
		t.Fatal(err)
	}
	return u, body
}

func usd(f float64) *float64 { return &f }

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: got %+v, want %+v", what, got, want)
	}
}

func isUSD(t *testing.T, what string, got *float64, want float64) {
	t.Helper()
	if got == nil || *got != want {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func (r *rig) subscription(t *testing.T) {
	t.Helper()
	const mode = "subscription_token"
	r.session(t, "s1", "claude", mode)
	limit, tokens := int64(200000), int64(5000)
	base := metering.Turn{SessionID: "s1", Provider: "claude", Model: "opus"}
	x := base
	x.Seq, x.Turn, x.CostUSD = 10, "t1", usd(0.5)
	x.InputTokens, x.OutputTokens, x.CacheReadTokens, x.CacheWriteTokens = 1, 2, 3, 4
	x.ContextTokens, x.ContextLimit = &tokens, &limit
	r.turn(t, x)
	x = base
	x.Seq, x.Turn, x.CostUSD = 20, "t2", usd(1.5)
	x.InputTokens, x.OutputTokens, x.CacheReadTokens, x.CacheWriteTokens = 10, 20, 30, 40
	x.ContextTokens = &tokens
	r.turn(t, x)
	x = base
	x.Seq, x.Turn, x.ErrorCode = 30, "t3", "overloaded"
	r.turn(t, x)
	m := metering.TurnModel{SessionID: "s1", Provider: "claude"}
	for _, row := range []struct {
		seq   int64
		turn  string
		model string
		cost  *float64
	}{
		{10, "t1", "opus", usd(0.5)}, {20, "t2", "opus", usd(0.75)}, {20, "t2", "a-haiku", usd(0.25)},
		{30, "t3", "a-free", nil},
	} {
		m.Seq, m.Turn, m.Model, m.CostUSD = row.seq, row.turn, row.model, row.cost
		m.InputTokens = 7
		r.model(t, m)
	}
}

func TestUsage_subscription(t *testing.T) {
	r := newRig(t)
	r.subscription(t)
	u, _ := r.get(t, "s1")

	same(t, "head", []string{u.SessionID, u.Provider}, []string{"s1", "claude"})
	same(t, "totals", u.Totals, apitypes.UsageTotals{Turns: 3, UnreportedTurns: 1, DurationMs: 3000,
		Usage:   apitypes.TokenUsage{InputTokens: 28, OutputTokens: 22, CacheReadTokens: 33, CacheWriteTokens: 44},
		CostUSD: usd(2)})
	same(t, "models", u.Models, []apitypes.UsageModel{
		{Provider: "claude", Model: "opus", Turns: 2, Usage: apitypes.TokenUsage{InputTokens: 14},
			CostUSD: usd(1.25)},
		{Provider: "claude", Model: "a-haiku", Turns: 1, Usage: apitypes.TokenUsage{InputTokens: 7},
			CostUSD: usd(0.25)},
		{Provider: "claude", Model: "a-free", Turns: 1, Usage: apitypes.TokenUsage{InputTokens: 7}},
	})
	if len(u.Turns) != 3 {
		t.Fatalf("%d turns", len(u.Turns))
	}
	var names []string
	for _, m := range u.Turns[1].Models {
		names = append(names, m.Model)
	}
	same(t, "turn 2's models", names, []string{"a-haiku", "opus"})
	same(t, "seqs", []int64{u.Turns[0].Seq, u.Turns[1].Seq, u.Turns[2].Seq}, []int64{10, 20, 30})
	same(t, "context", u.Turns[0].Context, &apitypes.UsageContext{Tokens: 5000, Limit: 200000})
	same(t, "context without limit", u.Turns[1].Context, &apitypes.UsageContext{Tokens: 5000})
	if last := u.Turns[2]; last.Context != nil || last.CostUSD != nil || last.ErrorCode != "overloaded" {
		t.Errorf("turn 3: %+v", last)
	}
	if got, want := u.Turns[0].StartedAt, t0.Add(10*time.Minute); !got.Equal(want) {
		t.Errorf("startedAt %v, want %v", got, want)
	}
}

// SessionCost is the usage's total cost of the session, and nil for a session no turn reported a cost for.
func TestSessionCost(t *testing.T) {
	r := newRig(t)
	r.subscription(t)
	r.session(t, "s2", "opencode", "")
	u, _ := r.get(t, "s1")
	got, err := SQL{DB: r.db}.SessionCost(t.Context(), "s1")
	if err != nil || got == nil || u.Totals.CostUSD == nil || *got != *u.Totals.CostUSD || *got != 2 {
		t.Errorf("cost %v, %v; the usage's total %v", got, err, u.Totals.CostUSD)
	}
	if got, err := (SQL{DB: r.db}).SessionCost(t.Context(), "s2"); err != nil || got != nil {
		t.Errorf("no turns: %v, %v", got, err)
	}
}

func TestUsage_noTurns(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "opencode", "")
	_, body := r.get(t, "s1")
	for _, k := range []string{"turns", "models", "started", "subagents"} {
		if !strings.Contains(body, `"`+k+`":[]`) {
			t.Errorf("%s is not [] in %s", k, body)
		}
	}
	if strings.Contains(body, `"costUsd"`) {
		t.Errorf("costUsd in %s", body)
	}
}

func TestUsage_subagents(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "claude", "api_key")
	for i, turn := range []string{"t1", "t2", "t3"} {
		r.turn(t, metering.Turn{SessionID: "s1", Seq: int64(i+1) * 10, Turn: turn, Provider: "claude"})
	}
	for _, x := range []metering.Subagent{
		{Seq: 2, Turn: "t1", ToolID: "c1", AgentType: "explore", DurationMs: 100},
		{Seq: 3, Turn: "t1", ToolID: "c2", AgentType: "explore", DurationMs: 200, Background: true},
		{Seq: 12, Turn: "t2", ToolID: "c3", AgentType: "explore", DurationMs: 300},
		{Seq: 13, Turn: "t2", ToolID: "c4", AgentType: "coder", DurationMs: 400},
	} {
		x.ID, x.SessionID, x.ProjectID, x.StartedAt, x.EndedAt, x.Status = x.ToolID, "s1", "p1", t0, t0, "ok"
		if err := r.meter.RecordSubagent(t.Context(), x); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := r.get(t, "s1")
	same(t, "by type", u.Subagents, []apitypes.UsageSubagentType{
		{AgentType: "coder", Calls: 1, Turns: 1, DurationMs: 400},
		{AgentType: "explore", Calls: 3, Turns: 2, DurationMs: 600},
	})
	want := [][]string{{"c1", "c2"}, {"c3", "c4"}, nil}
	for i, turn := range u.Turns {
		var ids []string
		for _, x := range turn.Subagents {
			ids = append(ids, x.ToolID)
		}
		same(t, turn.Turn, ids, want[i])
	}
	if !u.Turns[0].Subagents[1].Background || u.Turns[0].Subagents[0].Background {
		t.Errorf("background: %+v", u.Turns[0].Subagents)
	}
}

func TestUsage_helpers(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "claude", "api_key")
	s1, s2 := "s1", "s2"
	for _, c := range []metering.HelperCall{
		{ID: "h1", SessionID: &s1, InputTokens: 10, OutputTokens: 1, CostUSD: usd(0.25), Outcome: "ok"},
		{ID: "h2", SessionID: &s1, InputTokens: 20, OutputTokens: 2, Outcome: "error"},
		{ID: "h3", SessionID: &s2, InputTokens: 1000, OutputTokens: 1000, CostUSD: usd(9), Outcome: "ok"},
		{ID: "h4", InputTokens: 1000, OutputTokens: 1000, CostUSD: usd(9), Outcome: "ok"},
	} {
		c.Task, c.Provider, c.Model, c.StartedAt = "title", "openai", "mini", t0
		if err := r.meter.RecordHelperCall(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := r.get(t, "s1")
	same(t, "helpers", u.Helpers, apitypes.UsageHelpers{Calls: 2, InputTokens: 30, OutputTokens: 3, CostUSD: usd(0.25)})
	if u.Totals.CostUSD != nil {
		t.Errorf("helper cost in totals: %v", *u.Totals.CostUSD)
	}
}

func TestUsage_startedSessions(t *testing.T) {
	r := newRig(t)
	parent := "s1"
	r.session(t, parent, "claude", "api_key")
	r.exec(t, `UPDATE sessions SET composition = 'duo' WHERE id = 's1'`)
	r.session(t, "a-archived", "claude", "subscription_token")
	r.exec(t, `UPDATE sessions SET parent_id = 's1', works_in = 's1', archived_at = ? WHERE id = 'a-archived'`,
		store.Format(t0))
	r.session(t, "b-deleted", "opencode", "")
	r.turn(t, metering.Turn{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude", CostUSD: usd(0.5)})
	// The archived one's first turn is the later: the order is by start, not by id.
	r.turn(t, metering.Turn{SessionID: "a-archived", ParentSessionID: &parent, Seq: 1, Turn: "t1", Provider: "claude",
		StartedAt: t0.Add(2 * time.Hour), CostUSD: usd(1)})
	r.turn(t, metering.Turn{SessionID: "a-archived", ParentSessionID: &parent, Seq: 2, Turn: "t2", Provider: "claude",
		StartedAt: t0.Add(3 * time.Hour), CostUSD: usd(2)})
	r.turn(t, metering.Turn{SessionID: "b-deleted", ParentSessionID: &parent, Seq: 1, Turn: "t1", Provider: "opencode",
		StartedAt: t0.Add(time.Hour), CostUSD: usd(4)})
	r.model(t, metering.TurnModel{SessionID: "b-deleted", ParentSessionID: &parent, Seq: 1, Turn: "t1",
		Provider: "opencode", Model: "x/y", CostUSD: usd(4)})
	r.exec(t, `DELETE FROM sessions WHERE id = 'b-deleted'`)

	u, _ := r.get(t, parent)
	same(t, "composition", u.Composition, "duo")
	same(t, "parent's turns", u.Totals.Turns, 1)
	isUSD(t, "parent's cost", u.Totals.CostUSD, 0.5)
	same(t, "parent's models", u.Models, []apitypes.UsageModel{})
	same(t, "started", u.Started, []apitypes.UsageStarted{
		{SessionID: "b-deleted", Provider: "opencode",
			Totals: apitypes.UsageTotals{Turns: 1, DurationMs: 1000, CostUSD: usd(4)},
			Models: []apitypes.UsageModel{{Provider: "opencode", Model: "x/y", Turns: 1, CostUSD: usd(4)}}},
		{SessionID: "a-archived", Title: "Title a-archived", Provider: "claude", Model: "session-model",
			WorksIn: parent, Archived: true,
			Totals: apitypes.UsageTotals{Turns: 2, DurationMs: 2000, CostUSD: usd(3)},
			Models: []apitypes.UsageModel{}},
	})
}

// fableRates is the baseline model's list rate per lane, in nano-USD per million tokens.
func fableRates(t *testing.T) (input, read, write, output float64) {
	t.Helper()
	p, err := llmwire.Default().Lookup("claude-fable-5-2")
	if err != nil || p.Cost == nil {
		t.Fatalf("lookup claude-fable-5-2: %v", err)
	}
	c := p.Cost
	if c.Input == nil || c.CacheRead == nil || c.CacheWrite == nil || c.Output == nil {
		t.Fatal("claude-fable-5-2: a lane is missing")
	}
	return float64(*c.Input), float64(*c.CacheRead), float64(*c.CacheWrite), float64(*c.Output)
}

func TestUsage_baseline(t *testing.T) {
	r := newRig(t)
	parent := "s1"
	r.session(t, parent, "claude", "api_key")
	r.exec(t, `UPDATE sessions SET role = 'orchestrator' WHERE id = 's1'`)
	r.session(t, "s2", "claude", "api_key")
	// Distinct counts per kind: a swapped lane does not add up.
	r.turn(t, metering.Turn{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude", Model: "claude-opus-5-5",
		CostUSD: usd(3)})
	r.model(t, metering.TurnModel{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude",
		Model: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 3000,
		CacheWriteTokens: 400, CostUSD: usd(3)})
	r.turn(t, metering.Turn{SessionID: "s2", ParentSessionID: &parent, Seq: 1, Turn: "t1", Provider: "claude",
		Model: "claude-opus-5-5", CostUSD: usd(1)})
	r.model(t, metering.TurnModel{SessionID: "s2", ParentSessionID: &parent, Seq: 1, Turn: "t1",
		Provider: "claude", Model: "claude-opus-5-5", InputTokens: 10, OutputTokens: 5, CacheReadTokens: 20,
		CacheWriteTokens: 7, CostUSD: usd(1)})

	u, _ := r.get(t, parent)
	if u.Baseline == nil {
		t.Fatalf("no baseline: %+v", u.Totals)
	}
	if u.Baseline.Model != "claude-fable-5-2" {
		t.Errorf("model %q", u.Baseline.Model)
	}
	in, read, write, out := fableRates(t)
	own := (float64(1000)*in + float64(3000)*read + float64(400)*write + float64(200)*out) / 1e15
	started := (float64(10)*in + float64(20)*read + float64(7)*write + float64(5)*out) / 1e15
	want := own + started
	if d := u.Baseline.CostUSD - want; d > 1e-9 || d < -1e-9 {
		t.Errorf("cost %v, want %v", u.Baseline.CostUSD, want)
	}
	// Neither the own nor the started tokens alone reach it.
	if !(want > own && want > started) {
		t.Fatalf("%v is not above %v and %v", want, own, started)
	}
	if u.Baseline.ComparedCostUSD != 4 || u.Baseline.SkippedTurns != 0 {
		t.Errorf("compared %v, skipped %d; want 4, 0", u.Baseline.ComparedCostUSD, u.Baseline.SkippedTurns)
	}
}

// TestUsage_baselineSkipsTurns pins that a turn with a cost but no per-model rows and one with a row without a cost
// are left out of both sides, of the session and of a started one, and counted; a turn with neither cost nor rows,
// or a cost of 0, is not counted: its tokens, if any, come with the next turn's rows.
func TestUsage_baselineSkipsTurns(t *testing.T) {
	r := newRig(t)
	parent := "s1"
	r.session(t, parent, "claude", "api_key")
	r.exec(t, `UPDATE sessions SET role = 'orchestrator' WHERE id = 's1'`)
	r.session(t, "s2", "claude", "api_key")
	// Compared: priced rows.
	r.turn(t, metering.Turn{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude", CostUSD: usd(0.5)})
	r.model(t, metering.TurnModel{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude",
		Model: "claude-opus-5-5", InputTokens: 1_000_000, CostUSD: usd(0.5)})
	// Cut short by a stop: no cost, no rows. Not counted.
	r.turn(t, metering.Turn{SessionID: parent, Seq: 2, Turn: "t2", Provider: "claude", InputTokens: 50})
	// No work: a cost of 0, no rows. Not counted.
	r.turn(t, metering.Turn{SessionID: parent, Seq: 4, Turn: "t4", Provider: "claude", CostUSD: usd(0)})
	// The first after a resume: a cost, no rows.
	r.turn(t, metering.Turn{SessionID: parent, Seq: 3, Turn: "t3", Provider: "claude", CostUSD: usd(2),
		InputTokens: 1_000_000})
	// A started session's turn with one row without a cost: its priced row is left out too.
	r.turn(t, metering.Turn{SessionID: "s2", ParentSessionID: &parent, Seq: 1, Turn: "t1", Provider: "claude",
		CostUSD: usd(1)})
	r.model(t, metering.TurnModel{SessionID: "s2", ParentSessionID: &parent, Seq: 1, Turn: "t1",
		Provider: "claude", Model: "claude-opus-5-5", InputTokens: 1_000_000, CostUSD: usd(1)})
	r.model(t, metering.TurnModel{SessionID: "s2", ParentSessionID: &parent, Seq: 1, Turn: "t1",
		Provider: "claude", Model: "claude-haiku-5-5", InputTokens: 1_000_000})

	u, _ := r.get(t, parent)
	if u.Baseline == nil {
		t.Fatalf("no baseline: %+v", u.Totals)
	}
	in, _, _, _ := fableRates(t)
	if want := 1_000_000 * in / 1e15; math.Abs(u.Baseline.CostUSD-want) > 1e-9 {
		t.Errorf("cost %v, want %v", u.Baseline.CostUSD, want)
	}
	if u.Baseline.ComparedCostUSD != 0.5 || u.Baseline.SkippedTurns != 2 {
		t.Errorf("compared %v, skipped %d; want 0.5, 2", u.Baseline.ComparedCostUSD, u.Baseline.SkippedTurns)
	}
}

// TestUsage_baselineCountsRowsOnce pins that the figure prices the per-model rows, not the turn totals that count a
// turn's main-loop tokens again in the next turn's rows; the turn without rows is skipped, its cost not compared.
func TestUsage_baselineCountsRowsOnce(t *testing.T) {
	r := newRig(t)
	parent := "s1"
	r.session(t, parent, "claude", "api_key")
	r.exec(t, `UPDATE sessions SET role = 'orchestrator' WHERE id = 's1'`)
	// Turn 1 ended without model usage: its own tokens are all it has.
	r.turn(t, metering.Turn{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude", Model: "claude-opus-5-5",
		CostUSD: usd(3), InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 3000, CacheWriteTokens: 400})
	// Turn 2's rows span both turns and are therefore larger than its own usage.
	r.turn(t, metering.Turn{SessionID: parent, Seq: 2, Turn: "t2", Provider: "claude", Model: "claude-opus-5-5",
		CostUSD: usd(1), InputTokens: 10, OutputTokens: 5, CacheReadTokens: 20, CacheWriteTokens: 7})
	r.model(t, metering.TurnModel{SessionID: parent, Seq: 2, Turn: "t2", Provider: "claude",
		Model: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 200, CacheReadTokens: 3000,
		CacheWriteTokens: 400, CostUSD: usd(4)})

	u, _ := r.get(t, parent)
	if u.Baseline == nil {
		t.Fatalf("no baseline: %+v", u.Totals)
	}
	if u.Baseline.ComparedCostUSD != 4 || u.Baseline.SkippedTurns != 1 {
		t.Errorf("compared %v, skipped %d; want 4, 1", u.Baseline.ComparedCostUSD, u.Baseline.SkippedTurns)
	}
	in, read, write, out := fableRates(t)
	rows := (float64(1000)*in + float64(3000)*read + float64(400)*write + float64(200)*out) / 1e15
	if d := u.Baseline.CostUSD - rows; d > 1e-9 || d < -1e-9 {
		t.Errorf("cost %v, want the rows' %v", u.Baseline.CostUSD, rows)
	}
	// Totals.Usage counts turn 1's tokens as well, so pricing it would add them a second time.
	double := (float64(2000)*in + float64(6000)*read + float64(800)*write + float64(400)*out) / 1e15
	if u.Baseline.CostUSD >= double {
		t.Errorf("cost %v is not below the totals' %v", u.Baseline.CostUSD, double)
	}
}

func TestUsage_baselineAbsent(t *testing.T) {
	price := func(priced bool) *float64 {
		if !priced {
			return nil
		}
		return usd(1)
	}
	for name, c := range map[string]struct {
		role                   string
		own, ownPriced         bool
		started, startedPriced bool
		rows                   bool
	}{
		"standard session":   {"standard", true, true, true, true, true},
		"no row with a cost": {"orchestrator", true, false, true, false, true},
		"no turns":           {"orchestrator", false, false, false, false, false},
		"no model rows":      {"orchestrator", true, true, true, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			parent := "s1"
			r.session(t, parent, "claude", "api_key")
			r.exec(t, `UPDATE sessions SET role = ? WHERE id = 's1'`, c.role)
			if c.own {
				r.turn(t, metering.Turn{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude",
					InputTokens: 1000, CostUSD: price(c.ownPriced)})
				if c.rows {
					r.model(t, metering.TurnModel{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude",
						Model: "claude-opus-5-5", InputTokens: 1000, CostUSD: price(c.ownPriced)})
				}
			}
			r.session(t, "s2", "claude", "api_key")
			if c.started {
				r.turn(t, metering.Turn{SessionID: "s2", ParentSessionID: &parent, Seq: 1, Turn: "t1",
					Provider: "claude", InputTokens: 10, CostUSD: price(c.startedPriced)})
				if c.rows {
					r.model(t, metering.TurnModel{SessionID: "s2", ParentSessionID: &parent, Seq: 1, Turn: "t1",
						Provider: "claude", Model: "claude-opus-5-5", InputTokens: 10,
						CostUSD: price(c.startedPriced)})
				}
			}
			w := r.serve(t, parent, "?turns=true", false)
			if w.Code != http.StatusOK {
				t.Fatalf("status %d: %s", w.Code, w.Body)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if _, ok := body["baseline"]; ok {
				t.Errorf("baseline in %s", w.Body)
			}
		})
	}
}

func TestUsage_baselineScale(t *testing.T) {
	r := newRig(t)
	parent := "s1"
	r.session(t, parent, "claude", "api_key")
	r.exec(t, `UPDATE sessions SET role = 'orchestrator' WHERE id = 's1'`)
	r.turn(t, metering.Turn{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude", Model: "claude-opus-5-5",
		CostUSD: usd(1)})
	r.model(t, metering.TurnModel{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude",
		Model: "claude-opus-5-5", InputTokens: 1_000_000, CostUSD: usd(1)})

	u, _ := r.get(t, parent)
	if u.Baseline == nil {
		t.Fatalf("no baseline: %+v", u.Totals)
	}
	// Fable's list input rate in USD per million: it moves with llmwire's table.
	if d := u.Baseline.CostUSD - 8; d > 1e-9 || d < -1e-9 {
		t.Errorf("cost %v, want 8", u.Baseline.CostUSD)
	}
}

func TestUsage_startedReviewRole(t *testing.T) {
	r := newRig(t)
	parent := "s1"
	r.session(t, parent, "claude", "api_key")
	want := map[string]apitypes.ReviewRole{"implementer": "", "plan": apitypes.ReviewRolePlanReviewer,
		"code": apitypes.ReviewRoleReviewer, "standard": ""}
	for id, role := range want {
		r.session(t, id, "opencode", "")
		r.exec(t, `UPDATE sessions SET parent_id = 's1', review_role = ? WHERE id = ?`, string(role), id)
		if id != "standard" {
			r.exec(t, `UPDATE sessions SET works_in = 's1' WHERE id = ?`, id)
		}
		r.turn(t, metering.Turn{SessionID: id, ParentSessionID: &parent, Seq: 1, Turn: "t1", Provider: "opencode"})
	}
	u, _ := r.get(t, parent)
	got := map[string]apitypes.ReviewRole{}
	for _, s := range u.Started {
		got[s.SessionID] = s.ReviewRole
	}
	same(t, "review roles", got, want)
}

func TestUsage_unknownSession(t *testing.T) {
	w := newRig(t).serve(t, "nope", "", false)
	var e apitypes.Error
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusNotFound || e.Code != apitypes.ErrorCodeNotFound {
		t.Errorf("%d %+v", w.Code, e)
	}
}

func TestUsage_tokenReadsTheSame(t *testing.T) {
	r := newRig(t)
	r.subscription(t)
	owner, token := r.serve(t, "s1", "?turns=true", false), r.serve(t, "s1", "?turns=true", true)
	if token.Code != http.StatusOK || token.Body.String() != owner.Body.String() {
		t.Errorf("token: %d %s\nowner: %s", token.Code, token.Body, owner.Body)
	}
}

func TestUsage_turnsOnRequest(t *testing.T) {
	r := newRig(t)
	r.subscription(t)
	for query, want := range map[string]bool{"": false, "?turns=false": false, "?turns=true": true} {
		w := r.serve(t, "s1", query, false)
		var body map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		_, has := body["turns"]
		if w.Code != http.StatusOK || has != want {
			t.Errorf("%q: %d, turns %v, want %v", query, w.Code, has, want)
		}
		for _, k := range []string{"totals", "models", "subagents", "helpers", "started"} {
			if _, ok := body[k]; !ok {
				t.Errorf("%q: no %s", query, k)
			}
		}
	}
	for _, query := range []string{"?turns=1", "?turns="} {
		w := r.serve(t, "s1", query, false)
		var e apitypes.Error
		if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusBadRequest || e.Code != apitypes.ErrorCodeInvalidRequest || e.Field != "turns" {
			t.Errorf("%q: %d %+v", query, w.Code, e)
		}
	}
}

func TestUsage_tail(t *testing.T) {
	r := newRig(t)
	r.subscription(t)
	all, _ := r.get(t, "s1")
	for _, c := range []struct {
		tail string
		seqs []int64
	}{
		{"2", []int64{20, 30}}, {"3", []int64{10, 20, 30}}, {"1000", []int64{10, 20, 30}},
	} {
		w := r.serve(t, "s1", "?turns=true&tail="+c.tail, false)
		if w.Code != http.StatusOK {
			t.Fatalf("tail=%s: status %d: %s", c.tail, w.Code, w.Body)
		}
		var u apitypes.SessionUsage
		if err := json.Unmarshal(w.Body.Bytes(), &u); err != nil {
			t.Fatal(err)
		}
		var seqs []int64
		for _, turn := range u.Turns {
			seqs = append(seqs, turn.Seq)
			if turn.Seq == 20 {
				same(t, "tail="+c.tail+" turn 20's models", turn.Models, all.Turns[1].Models)
			}
		}
		same(t, "tail="+c.tail+" seqs", seqs, c.seqs)
		same(t, "tail="+c.tail+" turn count", u.Totals.Turns, 3)
		u.Turns = all.Turns
		same(t, "tail="+c.tail+" the rest", u, all)
	}
	for _, query := range []string{"?turns=true&tail=0", "?turns=true&tail=-1", "?turns=true&tail=1001",
		"?turns=true&tail=x", "?turns=true&tail=", "?tail=2", "?turns=false&tail=2"} {
		w := r.serve(t, "s1", query, false)
		var e apitypes.Error
		if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusBadRequest || e.Code != apitypes.ErrorCodeInvalidRequest || e.Field != "tail" {
			t.Errorf("%q: %d %+v", query, w.Code, e)
		}
	}
}

func TestUsage_unpricedOpenCode(t *testing.T) {
	r := newRig(t)
	parent := "s0"
	r.session(t, parent, "claude", "api_key")
	r.session(t, "s1", "opencode", "")
	for i, turn := range []string{"t1", "t2"} {
		seq := int64(i + 1)
		r.turn(t, metering.Turn{SessionID: "s1", ParentSessionID: &parent, Seq: seq, Turn: turn, Provider: "opencode",
			CostUSD: usd(0)})
		r.model(t, metering.TurnModel{SessionID: "s1", ParentSessionID: &parent, Seq: seq, Turn: turn,
			Provider: "opencode", Model: "x/y"})
	}
	// The same seq as s1's first turn, but its model was priced: at 0.
	r.turn(t, metering.Turn{SessionID: "s2", ParentSessionID: &parent, Seq: 1, Turn: "t1", Provider: "opencode",
		CostUSD: usd(0)})
	r.model(t, metering.TurnModel{SessionID: "s2", ParentSessionID: &parent, Seq: 1, Turn: "t1", Provider: "opencode",
		Model: "x/free", CostUSD: usd(0)})

	u, body := r.get(t, "s1")
	same(t, "unreported", u.Totals.UnreportedTurns, 2)
	if len(u.Turns) != 2 || strings.Contains(body, `"costUsd"`) {
		t.Errorf("costUsd or not two turns in %s", body)
	}

	u, _ = r.get(t, parent)
	if len(u.Started) != 2 {
		t.Fatalf("started: %+v", u.Started)
	}
	for _, s := range u.Started {
		if s.SessionID == "s1" {
			same(t, "started unpriced", s.Totals, apitypes.UsageTotals{Turns: 2, UnreportedTurns: 2, DurationMs: 2000})
		} else {
			same(t, "started free", s.Totals, apitypes.UsageTotals{Turns: 1, DurationMs: 1000, CostUSD: usd(0)})
		}
	}
}

func TestUsage_openCodeCostByItsModels(t *testing.T) {
	for name, c := range map[string]struct {
		cost   float64
		models []*float64
		want   *float64
		unrep  int
	}{
		"no model":      {cost: 0, want: usd(0)},
		"none priced":   {cost: 0, models: []*float64{nil, nil}, unrep: 1},
		"partly priced": {cost: 0.5, models: []*float64{usd(0.5), nil}, want: usd(0.5), unrep: 1},
		"all priced":    {cost: 0.5, models: []*float64{usd(0.25), usd(0.25)}, want: usd(0.5)},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			parent := "s0"
			r.session(t, parent, "claude", "api_key")
			r.session(t, "s1", "opencode", "")
			r.turn(t, metering.Turn{SessionID: "s1", ParentSessionID: &parent, Seq: 1, Turn: "t1",
				Provider: "opencode", CostUSD: &c.cost})
			for i, cost := range c.models {
				r.model(t, metering.TurnModel{SessionID: "s1", ParentSessionID: &parent, Seq: 1, Turn: "t1",
					Provider: "opencode", Model: []string{"x/a", "x/b"}[i], CostUSD: cost})
			}
			want := apitypes.UsageTotals{Turns: 1, UnreportedTurns: c.unrep, DurationMs: 1000, CostUSD: c.want}
			u, _ := r.get(t, "s1")
			same(t, "own", u.Totals, want)
			same(t, "own turn", u.Turns[0].CostUSD, c.want)
			u, _ = r.get(t, parent)
			if len(u.Started) != 1 {
				t.Fatalf("started: %+v", u.Started)
			}
			same(t, "started", u.Started[0].Totals, want)
		})
	}
}

func TestUsage_subagentsWithoutATurn(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "claude", "api_key")
	// Turns without an id, as the calls: those belong to neither.
	for i, id := range []string{"a", "b"} {
		r.turn(t, metering.Turn{SessionID: "s1", Seq: int64(i+1) * 10, Turn: id, Provider: "claude"})
		r.exec(t, `UPDATE metering_turns SET turn = '' WHERE id = ?`, "s1-"+id)
	}
	for i, id := range []string{"c1", "c2", "c3"} {
		if err := r.meter.RecordSubagent(t.Context(), metering.Subagent{ID: id, SessionID: "s1", ProjectID: "p1",
			Seq: int64(i + 1), ToolID: id, AgentType: "explore", StartedAt: t0, EndedAt: t0, Status: "ok"}); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := r.get(t, "s1")
	same(t, "by type", u.Subagents, []apitypes.UsageSubagentType{{AgentType: "explore", Calls: 3}})
	if len(u.Turns) != 2 {
		t.Fatalf("%d turns", len(u.Turns))
	}
	for _, turn := range u.Turns {
		same(t, "a turn's calls", turn.Subagents, []apitypes.UsageSubagent{})
	}
}

func TestUsage_tokensTakeInSubagents(t *testing.T) {
	tok := func(in, out, read, write int64) apitypes.TokenUsage {
		return apitypes.TokenUsage{InputTokens: in, OutputTokens: out, CacheReadTokens: read, CacheWriteTokens: write}
	}
	// A turn's own usage, its models' rows (the main one's, then the subagent's), and what it counts as.
	type turn struct {
		own  apitypes.TokenUsage
		rows []apitypes.TokenUsage
		want apitypes.TokenUsage
	}
	withRows := turn{tok(1000, 100, 0, 0), []apitypes.TokenUsage{tok(1000, 100, 0, 0), tok(5000, 400, 30, 4)},
		tok(6000, 500, 30, 4)}
	noRows := turn{own: tok(1000, 100, 20, 3), want: tok(1000, 100, 20, 3)}
	for name, c := range map[string]struct {
		provider string
		turns    []turn
		total    apitypes.TokenUsage
	}{
		"model rows":    {"claude", []turn{withRows}, tok(6000, 500, 30, 4)},
		"no model rows": {"claude", []turn{noRows}, tok(1000, 100, 20, 3)},
		"mixed":         {"claude", []turn{noRows, withRows}, tok(7000, 600, 50, 7)},
		"larger per kind": {"claude", []turn{{tok(1000, 900, 10, 8),
			[]apitypes.TokenUsage{tok(1000, 300, 40, 2), tok(500, 200, 0, 1)}, tok(1500, 900, 40, 8)}},
			tok(1500, 900, 40, 8)},
		"only the subagent's row": {"claude", []turn{{tok(6000, 100, 0, 0), []apitypes.TokenUsage{tok(400, 10, 0, 0)},
			tok(6000, 100, 0, 0)}}, tok(6000, 100, 0, 0)},
		"opencode, rows equal": {"opencode", []turn{{tok(1500, 300, 40, 5),
			[]apitypes.TokenUsage{tok(1000, 200, 30, 5), tok(500, 100, 10, 0)}, tok(1500, 300, 40, 5)}},
			tok(1500, 300, 40, 5)},
		// A step named no model: it is in the turn's own usage only.
		"opencode, rows fall short": {"opencode", []turn{{tok(1500, 300, 40, 5),
			[]apitypes.TokenUsage{tok(1000, 200, 30, 4)}, tok(1500, 300, 40, 5)}}, tok(1500, 300, 40, 5)},
		// The known double count turnTokens documents: the second turn's rows span both turns, 3000 in all.
		"rows spanning two turns": {"claude", []turn{{own: tok(1000, 0, 0, 0), want: tok(1000, 0, 0, 0)},
			{tok(2000, 0, 0, 0), []apitypes.TokenUsage{tok(3000, 0, 0, 0)}, tok(3000, 0, 0, 0)}}, tok(4000, 0, 0, 0)},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			parent := "s0"
			r.session(t, parent, "claude", "api_key")
			r.session(t, "s1", c.provider, "api_key")
			var want []apitypes.TokenUsage
			for i, x := range c.turns {
				seq, id := int64(i+1), []string{"t1", "t2"}[i]
				r.turn(t, metering.Turn{SessionID: "s1", ParentSessionID: &parent, Seq: seq, Turn: id,
					Provider: c.provider, InputTokens: x.own.InputTokens, OutputTokens: x.own.OutputTokens,
					CacheReadTokens: x.own.CacheReadTokens, CacheWriteTokens: x.own.CacheWriteTokens})
				for j, m := range x.rows {
					r.model(t, metering.TurnModel{SessionID: "s1", ParentSessionID: &parent, Seq: seq, Turn: id,
						Provider: c.provider, Model: []string{"opus", "haiku"}[j], InputTokens: m.InputTokens,
						OutputTokens: m.OutputTokens, CacheReadTokens: m.CacheReadTokens,
						CacheWriteTokens: m.CacheWriteTokens})
				}
				want = append(want, x.want)
			}
			u, _ := r.get(t, "s1")
			same(t, "total", u.Totals.Usage, c.total)
			var got []apitypes.TokenUsage
			for _, x := range u.Turns {
				got = append(got, x.Usage)
			}
			same(t, "turns", got, want)
			u, _ = r.get(t, parent)
			if len(u.Started) != 1 {
				t.Fatalf("started: %+v", u.Started)
			}
			same(t, "started total", u.Started[0].Totals.Usage, c.total)
		})
	}
}

func TestUsage_zeroCostStays(t *testing.T) {
	for provider, modelCost := range map[string]*float64{"opencode": usd(0), "claude": nil} {
		r := newRig(t)
		r.session(t, "s1", provider, "api_key")
		r.turn(t, metering.Turn{SessionID: "s1", Seq: 1, Turn: "t1", Provider: provider, CostUSD: usd(0)})
		r.model(t, metering.TurnModel{SessionID: "s1", Seq: 1, Turn: "t1", Provider: provider, Model: "m",
			CostUSD: modelCost})
		u, _ := r.get(t, "s1")
		isUSD(t, provider+" total", u.Totals.CostUSD, 0)
		isUSD(t, provider+" turn", u.Turns[0].CostUSD, 0)
		same(t, provider+" unreported", u.Totals.UnreportedTurns, 0)
	}
}

func TestUsage_helperPromptWithItsCache(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "claude", "api_key")
	s1, prompt := "s1", int64(12300)
	for _, c := range []metering.HelperCall{
		{ID: "new", PromptTokens: &prompt, InputTokens: 300},
		{ID: "old", InputTokens: 500},
	} {
		c.SessionID, c.Task, c.Provider, c.Model, c.StartedAt, c.Outcome = &s1, "title", "openai", "mini", t0, "ok"
		if err := r.meter.RecordHelperCall(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	u, _ := r.get(t, "s1")
	same(t, "input tokens", u.Helpers.InputTokens, int64(12800))
}
