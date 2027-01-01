package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/redact"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
	"github.com/trick77/flow/internal/store/storetest"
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
	db := storetest.Open(t)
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

func (r *rig) serve(t *testing.T, id, query string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/sessions/"+id+"/usage"+query, nil)
	req.SetPathValue("sessionId", id)
	w := httptest.NewRecorder()
	r.api.GetSessionUsage(w, req)
	return w
}

// get reads the usage with its turns.
func (r *rig) get(t *testing.T, id string) apitypes.SessionUsage {
	t.Helper()
	w := r.serve(t, id, "?turns=true")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var u apitypes.SessionUsage
	if err := json.Unmarshal(w.Body.Bytes(), &u); err != nil {
		t.Fatal(err)
	}
	return u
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
	r.session(t, "s1", "claude", "subscription_token")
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
	u := r.get(t, "s1")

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
	same(t, "context", u.Turns[0].Context, &apitypes.UsageContext{Tokens: 5000, Limit: 200000})
	if last := u.Turns[2]; last.CostUSD != nil || last.ErrorCode != "overloaded" {
		t.Errorf("turn 3: %+v", last)
	}
	// SessionCost is the usage's total cost of the session.
	if got, err := (SQL{DB: r.db}).SessionCost(t.Context(), "s1"); err != nil || got == nil || *got != 2 {
		t.Errorf("SessionCost %v, %v", got, err)
	}
}

// The turns come only on request, the last tail of them; a bad value names its field.
func TestUsage_query(t *testing.T) {
	r := newRig(t)
	r.subscription(t)
	w := r.serve(t, "s1", "")
	var body map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %s, %v", w.Code, w.Body, err)
	}
	if _, has := body["turns"]; has {
		t.Error("turns without asking")
	}
	w = r.serve(t, "s1", "?turns=true&tail=2")
	var u apitypes.SessionUsage
	if err := json.Unmarshal(w.Body.Bytes(), &u); err != nil || len(u.Turns) != 2 || u.Turns[0].Seq != 20 ||
		u.Totals.Turns != 3 {
		t.Errorf("tail=2: %d %s, %v", w.Code, w.Body, err)
	}
	if w := r.serve(t, "s1", "?turns=true&tail=0"); w.Code != http.StatusBadRequest {
		t.Errorf("tail=0: %d", w.Code)
	}
	if w := r.serve(t, "nope", ""); w.Code != http.StatusNotFound {
		t.Errorf("unknown session: %d", w.Code)
	}
}

func TestUsage_subagents(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "claude", "api_key")
	for i, turn := range []string{"t1", "t2"} {
		r.turn(t, metering.Turn{SessionID: "s1", Seq: int64(i+1) * 10, Turn: turn, Provider: "claude"})
	}
	for _, x := range []metering.Subagent{
		{Seq: 2, Turn: "t1", ToolID: "c1", AgentType: "explore", DurationMs: 100},
		{Seq: 12, Turn: "t2", ToolID: "c3", AgentType: "explore", DurationMs: 300},
		{Seq: 13, Turn: "t2", ToolID: "c4", AgentType: "coder", DurationMs: 400},
	} {
		x.ID, x.SessionID, x.ProjectID, x.StartedAt, x.EndedAt, x.Status = x.ToolID, "s1", "p1", t0, t0, "ok"
		if err := r.meter.RecordSubagent(t.Context(), x); err != nil {
			t.Fatal(err)
		}
	}
	u := r.get(t, "s1")
	if len(u.Turns) != 2 {
		t.Fatalf("turns %+v", u.Turns)
	}
	var got [][]string
	for _, turn := range u.Turns {
		var ids []string
		for _, x := range turn.Subagents {
			ids = append(ids, x.ToolID+" "+x.AgentType)
		}
		got = append(got, ids)
	}
	same(t, "by turn", got, [][]string{{"c1 explore"}, {"c3 explore", "c4 coder"}})
}

// A turn with two subagents on another model splits that model's cost between them by their tokens.
func TestUsage_subagentShares(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "claude", "api_key")
	r.turn(t, metering.Turn{SessionID: "s1", Seq: 10, Turn: "t1", Provider: "claude", Model: "haiku",
		CostUSD: usd(1)})
	if err := r.meter.RecordTurnStart(t.Context(), metering.TurnStart{ID: "ts1", SessionID: "s1", ProjectID: "p1",
		Seq: 1, Turn: "t1", Provider: "claude", Model: "opus", At: t0}); err != nil {
		t.Fatal(err)
	}
	r.model(t, metering.TurnModel{SessionID: "s1", Seq: 10, Turn: "t1", Provider: "claude", Model: "opus",
		InputTokens: 600, CostUSD: usd(0.6)})
	r.model(t, metering.TurnModel{SessionID: "s1", Seq: 10, Turn: "t1", Provider: "claude", Model: "haiku",
		InputTokens: 400, CostUSD: usd(0.4)})
	for _, x := range []metering.Subagent{
		{Seq: 2, Turn: "t1", ToolID: "c1", AgentType: "explore", DurationMs: 100, Tokens: intp(100)},
		{Seq: 3, Turn: "t1", ToolID: "c2", AgentType: "coder", DurationMs: 200, Tokens: intp(300)},
	} {
		x.ID, x.SessionID, x.ProjectID, x.StartedAt, x.EndedAt, x.Status = x.ToolID, "s1", "p1", t0, t0, "ok"
		if err := r.meter.RecordSubagent(t.Context(), x); err != nil {
			t.Fatal(err)
		}
	}
	u := r.get(t, "s1")
	if len(u.Turns) != 1 || len(u.Turns[0].Subagents) != 2 {
		t.Fatalf("turns %+v", u.Turns)
	}
	s1, s2 := u.Turns[0].Subagents[0], u.Turns[0].Subagents[1]
	if s1.Tokens != 100 || s2.Tokens != 300 {
		t.Errorf("tokens: %d, %d", s1.Tokens, s2.Tokens)
	}
	if s1.CostUSD == nil || math.Abs(*s1.CostUSD-0.1) > 1e-9 ||
		s2.CostUSD == nil || math.Abs(*s2.CostUSD-0.3) > 1e-9 {
		t.Errorf("cost shares: %v, %v", s1.CostUSD, s2.CostUSD)
	}
}

// A turn with work rows answers its own calls and splits by them; one without keeps the estimate and has no own.
func TestUsage_measuredTurn(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "claude", "api_key")
	for i, turn := range []string{"t1", "t2"} {
		seq := int64(i+1) * 10
		r.turn(t, metering.Turn{SessionID: "s1", Seq: seq, Turn: turn, Provider: "claude", Model: "claude-opus-5-5",
			CostUSD: usd(1)})
		r.model(t, metering.TurnModel{SessionID: "s1", Seq: seq, Turn: turn, Provider: "claude",
			Model: "claude-opus-5-5", InputTokens: 1000, CostUSD: usd(1)})
		x := metering.Subagent{ID: "c-" + turn, SessionID: "s1", ProjectID: "p1", Seq: seq - 1, Turn: turn,
			ToolID: "c-" + turn, AgentType: "explore", StartedAt: t0, EndedAt: t0, DurationMs: 100,
			Tokens: intp(100), Status: "ok"}
		if err := r.meter.RecordSubagent(t.Context(), x); err != nil {
			t.Fatal(err)
		}
	}
	for i, w := range []metering.TurnWork{
		{InputTokens: 100},
		{ParentTool: "c-t2", InputTokens: 300},
		{OutputTokens: 20},
		{ParentTool: "skill", UnseenMs: 5},
	} {
		w.ID, w.SessionID, w.ProjectID, w.Seq, w.Idx, w.Turn = "w"+string(rune('0'+i)), "s1", "p1", 20, int64(i), "t2"
		w.At, w.EndedAt, w.Model = t0.Add(time.Duration(i)*time.Second), t0, "claude-opus-5-5"
		if err := r.meter.RecordTurnWork(t.Context(), "s1", w); err != nil {
			t.Fatal(err)
		}
	}
	u := r.get(t, "s1")
	if len(u.Turns) != 2 || len(u.Turns[0].Subagents) != 1 || len(u.Turns[1].Subagents) != 1 {
		t.Fatalf("turns %+v", u.Turns)
	}
	before, measured := u.Turns[0], u.Turns[1]
	if before.Own != nil {
		t.Errorf("own calls of a turn not measured: %+v", before.Own)
	}
	sameShares(t, "estimate", []*float64{before.Subagents[0].CostUSD}, []*float64{usd(0.1)})
	sameShares(t, "measured", []*float64{measured.Subagents[0].CostUSD}, []*float64{usd(0.3)})
	var costs []*float64
	for i, o := range measured.Own {
		costs = append(costs, o.CostUSD)
		if want := t0.Add(time.Duration([]int{0, 2, 3}[min(i, 2)]) * time.Second); !o.At.Equal(want) ||
			o.Model != "claude-opus-5-5" {
			t.Errorf("own call %d: %+v, want at %v", i, o, want)
		}
	}
	sameShares(t, "own", costs, []*float64{usd(0.1), usd(0.1), usd(0.5)})
}

// An orchestrator's roles name their models: a search on Sonnet costs what Sonnet did, though it read more tokens than
// the review on Opus. One no role names runs on Opus too (the host's policy) and shares that, not the orchestrator's.
func TestUsage_subagentShares_orchestrator(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "claude", "api_key")
	r.exec(t, `UPDATE sessions SET role = 'orchestrator', composition = ? WHERE id = 's1'`, apitypes.Orchestrated)
	r.turn(t, metering.Turn{SessionID: "s1", Seq: 10, Turn: "t1", Provider: "claude", Model: apitypes.ModelFable,
		CostUSD: usd(3)})
	for model, cost := range map[string]float64{apitypes.ModelFable: 1.8, apitypes.ModelOpus: 1, apitypes.ModelSonnet: 0.2} {
		r.model(t, metering.TurnModel{SessionID: "s1", Seq: 10, Turn: "t1", Provider: "claude", Model: model,
			InputTokens: 100, CostUSD: usd(cost)})
	}
	for i, x := range []metering.Subagent{
		{AgentType: "Explore", Tokens: intp(900)},
		{AgentType: "code-reviewer", Tokens: intp(300)},
		{AgentType: "acceptance-reviewer", Tokens: intp(100)},
		{AgentType: "general-purpose", Tokens: intp(400)},
	} {
		x.ID, x.ToolID, x.Seq, x.Turn, x.DurationMs = x.AgentType, x.AgentType, int64(i+2), "t1", 100
		x.SessionID, x.ProjectID, x.StartedAt, x.EndedAt, x.Status = "s1", "p1", t0, t0, "ok"
		if err := r.meter.RecordSubagent(t.Context(), x); err != nil {
			t.Fatal(err)
		}
	}
	u := r.get(t, "s1")
	if len(u.Turns) != 1 || len(u.Turns[0].Subagents) != 4 {
		t.Fatalf("turns %+v", u.Turns)
	}
	var got []*float64
	for _, x := range u.Turns[0].Subagents {
		got = append(got, x.CostUSD)
	}
	sameShares(t, "shares", got, []*float64{usd(0.2), usd(0.375), usd(0.125), usd(0.5)})
}

// asOf is the latest turn end over the session's own and its started sessions' turns, with or without turns; a
// session with no turns has none.
func TestUsage_asOf(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "claude", "api_key")
	r.session(t, "s2", "claude", "api_key")
	if u := r.get(t, "s1"); u.AsOf != nil {
		t.Errorf("no turns: asOf %v", *u.AsOf)
	}
	parent := "s1"
	r.turn(t, metering.Turn{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude", StartedAt: t0,
		CostUSD: usd(1)})
	later := t0.Add(3 * time.Hour)
	r.turn(t, metering.Turn{SessionID: "s2", ParentSessionID: &parent, Seq: 1, Turn: "t1", Provider: "claude",
		StartedAt: later, CostUSD: usd(2)})
	want := later.Add(time.Second)
	for _, query := range []string{"?turns=true", ""} {
		w := r.serve(t, parent, query)
		var u apitypes.SessionUsage
		if err := json.Unmarshal(w.Body.Bytes(), &u); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%q: %d %s, %v", query, w.Code, w.Body, err)
		}
		if u.AsOf == nil || !u.AsOf.Equal(want) {
			t.Errorf("%q: asOf %v, want %v", query, u.AsOf, want)
		}
	}
}

// A session's helper calls count apart from its turns; a call with a prompt total counts that, its cache included.
func TestUsage_helpers(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "claude", "api_key")
	s1, s2, prompt := "s1", "s2", int64(100)
	for _, c := range []metering.HelperCall{
		{ID: "h1", SessionID: &s1, PromptTokens: &prompt, InputTokens: 10, OutputTokens: 1, CostUSD: usd(0.25), Outcome: "ok"},
		{ID: "h2", SessionID: &s1, InputTokens: 20, OutputTokens: 2, Outcome: "error"},
		{ID: "h3", SessionID: &s2, InputTokens: 1000, OutputTokens: 1000, CostUSD: usd(9), Outcome: "ok"},
	} {
		c.Task, c.Provider, c.Model, c.StartedAt = "title", "openai", "mini", t0
		if err := r.meter.RecordHelperCall(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	u := r.get(t, "s1")
	same(t, "helpers", u.Helpers, apitypes.UsageHelpers{Calls: 2, InputTokens: 120, OutputTokens: 3, CostUSD: usd(0.25)})
	if u.Totals.CostUSD != nil {
		t.Errorf("helper cost in totals: %v", *u.Totals.CostUSD)
	}
}

func TestUsage_startedSessions(t *testing.T) {
	r := newRig(t)
	parent := "s1"
	r.session(t, parent, "claude", "api_key")
	r.session(t, "a-archived", "claude", "subscription_token")
	r.exec(t, `UPDATE sessions SET parent_id = 's1', works_in = 's1', archived_at = ? WHERE id = 'a-archived'`,
		store.Format(t0))
	r.session(t, "b-deleted", "opencode", "")
	r.turn(t, metering.Turn{SessionID: parent, Seq: 1, Turn: "t1", Provider: "claude", CostUSD: usd(0.5)})
	// The archived one's first turn is the later: the order is by start, not by id.
	r.turn(t, metering.Turn{SessionID: "a-archived", ParentSessionID: &parent, Seq: 1, Turn: "t1", Provider: "claude",
		StartedAt: t0.Add(2 * time.Hour), CostUSD: usd(1)})
	r.turn(t, metering.Turn{SessionID: "b-deleted", ParentSessionID: &parent, Seq: 1, Turn: "t1", Provider: "opencode",
		StartedAt: t0.Add(time.Hour), CostUSD: usd(4)})
	r.model(t, metering.TurnModel{SessionID: "b-deleted", ParentSessionID: &parent, Seq: 1, Turn: "t1",
		Provider: "opencode", Model: "x/y", CostUSD: usd(4)})
	r.exec(t, `DELETE FROM sessions WHERE id = 'b-deleted'`)

	u := r.get(t, parent)
	isUSD(t, "parent's cost", u.Totals.CostUSD, 0.5)
	same(t, "started", u.Started, []apitypes.UsageStarted{
		{SessionID: "b-deleted", Provider: "opencode",
			Totals: apitypes.UsageTotals{Turns: 1, DurationMs: 1000, CostUSD: usd(4)},
			Models: []apitypes.UsageModel{{Provider: "opencode", Model: "x/y", Turns: 1, CostUSD: usd(4)}}},
		{SessionID: "a-archived", Title: "Title a-archived", Provider: "claude", Model: "session-model",
			WorksIn: parent, Archived: true,
			Totals: apitypes.UsageTotals{Turns: 1, DurationMs: 1000, CostUSD: usd(1)},
			Models: []apitypes.UsageModel{}},
	})
}

// A title is what the owner typed first: a key in it reaches the owner's browser as written, an API token masked.
func TestUsage_tokenReadsTitlesMasked(t *testing.T) {
	r := newRig(t)
	r.api.Now = func() time.Time { return t0.Add(time.Hour) }
	key := "sk-" + strings.Repeat("dummy0", 6)
	parent := "s1"
	r.session(t, parent, "claude", "api_key")
	r.session(t, "child", "claude", "api_key")
	r.exec(t, `UPDATE sessions SET parent_id = 's1', title = ? WHERE id = 'child'`, "use "+key)
	r.turn(t, metering.Turn{SessionID: "child", ParentSessionID: &parent, Seq: 1, Turn: "t1", Provider: "claude"})

	for name, route := range map[string]http.HandlerFunc{
		"getUsage": r.api.GetUsage, "getSessionUsage": r.api.GetSessionUsage,
	} {
		t.Run(name, func(t *testing.T) {
			get := func(ctx context.Context) string {
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
				req.SetPathValue("sessionId", parent)
				w := httptest.NewRecorder()
				route(w, req)
				if w.Code != http.StatusOK {
					t.Fatalf("status %d: %s", w.Code, w.Body)
				}
				return w.Body.String()
			}
			if body := get(t.Context()); !strings.Contains(body, `"use `+key+`"`) {
				t.Errorf("the owner's answer lacks the title as written: %s", body)
			}
			if body := get(httpapi.WithToken(t.Context())); strings.Contains(body, key) ||
				!strings.Contains(body, `"use `+redact.Mask+`"`) {
				t.Errorf("the token's answer does not mask the title: %s", body)
			}
		})
	}
}

// Every session of a spec and build group lists the others, archived ones too, then the sessions they started; a
// spec not built and a session of no group list none.
func TestUsage_linkedGroup(t *testing.T) {
	r := newRig(t)
	for _, id := range []string{"build", "spec", "sent", "open", "reviewer", "lone", "plain"} {
		r.session(t, id, "claude", "api_key")
	}
	// The spec's build is read from the build's spec_id.
	r.exec(t, `UPDATE sessions SET kind = 'spec' WHERE id = 'spec'`)
	r.exec(t, `UPDATE sessions SET spec_id = 'spec', works_in = 'spec' WHERE id = 'build'`)
	r.exec(t, `UPDATE sessions SET kind = 'spec', revision_of = 'build', revision_sent_at = ?, archived_at = ?
		WHERE id = 'sent'`, store.Format(t0), store.Format(t0))
	r.exec(t, `UPDATE sessions SET kind = 'spec', revision_of = 'build' WHERE id = 'open'`)
	r.exec(t, `UPDATE sessions SET kind = 'spec' WHERE id = 'lone'`)
	r.exec(t, `UPDATE sessions SET parent_id = 'spec', review_role = 'plan-reviewer' WHERE id = 'reviewer'`)
	spec := "spec"
	for i, x := range []struct {
		id     string
		parent *string
		cost   float64
	}{{"spec", nil, 1}, {"reviewer", &spec, 0.5}, {"build", nil, 4}, {"sent", nil, 2}, {"open", nil, 0.25},
		{"lone", nil, 8}, {"plain", nil, 16}} {
		r.turn(t, metering.Turn{SessionID: x.id, ParentSessionID: x.parent, Seq: 1, Turn: "t1", Provider: "claude",
			StartedAt: t0.Add(time.Duration(i) * time.Hour), CostUSD: usd(x.cost)})
	}

	type row struct {
		ID   string
		Link apitypes.UsageLink
		Cost float64
	}
	rows := func(id string) []row {
		out := []row{}
		for _, s := range r.get(t, id).Linked {
			out = append(out, row{s.SessionID, s.Link, *s.Totals.CostUSD})
		}
		return out
	}
	reviewer := row{"reviewer", "", 0.5}
	same(t, "build", rows("build"), []row{{"spec", "spec", 1}, {"sent", "revision", 2}, {"open", "revision", 0.25},
		reviewer})
	same(t, "open revision", rows("open"), []row{{"spec", "spec", 1}, {"build", "build", 4},
		{"sent", "revision", 2}, reviewer})
	same(t, "built spec", rows("spec"), []row{{"build", "build", 4}, {"sent", "revision", 2},
		{"open", "revision", 0.25}})
	same(t, "spec not built", rows("lone"), []row{})
	same(t, "no group", rows("plain"), []row{})
	if u := r.get(t, "build"); !u.Linked[1].Archived {
		t.Errorf("sent revision: not archived: %+v", u.Linked[1])
	}
	// A build archived alone: the spec reads as not built, yet both still count each other.
	r.exec(t, `UPDATE sessions SET archived_at = ? WHERE id = 'build'`, store.Format(t0))
	same(t, "spec of an archived build", rows("spec"), []row{{"build", "build", 4}, {"sent", "revision", 2},
		{"open", "revision", 0.25}})
}

// The baseline prices at the newest Fable the rows report; one llmwire has no rate for yet (released after the
// toolkit) falls back to the newest llmwire prices instead of dropping the baseline.
func TestBaselineRate(t *testing.T) {
	listed := apitypes.NewestRelease(baselineFamily, llmwire.Default().Models())
	for _, c := range []struct {
		name string
		ran  []string
		want string
	}{
		{"reported", []string{"claude-opus-5-5", "claude-fable-5-2"}, "claude-fable-5-2"},
		{"unknown release", []string{"claude-fable-99"}, listed},
	} {
		t.Run(c.name, func(t *testing.T) {
			var rows []metering.TurnModel
			for _, m := range c.ran {
				rows = append(rows, metering.TurnModel{Model: m})
			}
			if id, rate := baselineRate(rows); id != c.want || rate == nil {
				t.Errorf("baselineRate = %q, %v; want %q with a rate", id, rate, c.want)
			}
		})
	}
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

// An orchestrator's baseline prices its own and its started sessions' per-model rows (not the turn totals) at the
// baseline model's rates; a standard session has none.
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

	u := r.get(t, parent)
	if u.Baseline == nil {
		t.Fatalf("no baseline: %+v", u.Totals)
	}
	in, read, write, out := fableRates(t)
	want := (float64(1010)*in + float64(3020)*read + float64(407)*write + float64(205)*out) / 1e15
	if u.Baseline.Model != "claude-fable-5-2" || math.Abs(u.Baseline.CostUSD-want) > 1e-9 ||
		u.Baseline.ComparedCostUSD != 4 || u.Baseline.SkippedTurns != 0 {
		t.Errorf("baseline %+v, want cost %v compared 4", u.Baseline, want)
	}

	r.exec(t, `UPDATE sessions SET role = 'standard' WHERE id = 's1'`)
	if u := r.get(t, parent); u.Baseline != nil {
		t.Errorf("standard session: baseline %+v", u.Baseline)
	}
}

// A turn with a cost but no per-model rows and one with a row without a cost are left out of both sides and counted;
// a turn with neither cost nor rows is not counted: its tokens, if any, come with the next turn's rows.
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

	u := r.get(t, parent)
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

// An OpenCode turn's cost is its models' priced rows; an unpriced one counts as unreported, in the session and as a
// started one.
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
			same(t, "own", r.get(t, "s1").Totals, want)
			cost, err := SQL{DB: r.db}.SessionCost(t.Context(), "s1")
			if err != nil {
				t.Fatal(err)
			}
			same(t, "SessionCost", cost, c.want)
			u := r.get(t, parent)
			if len(u.Started) != 1 {
				t.Fatalf("started: %+v", u.Started)
			}
			same(t, "started", u.Started[0].Totals, want)
		})
	}
}

// A turn's tokens take in its models' rows (a subagent's too), per kind the larger of rows and its own usage.
func TestUsage_tokensTakeInSubagents(t *testing.T) {
	tok := func(in, out, read, write int64) apitypes.TokenUsage {
		return apitypes.TokenUsage{InputTokens: in, OutputTokens: out, CacheReadTokens: read, CacheWriteTokens: write}
	}
	for name, c := range map[string]struct {
		own  apitypes.TokenUsage
		rows []apitypes.TokenUsage
		want apitypes.TokenUsage
	}{
		"larger per kind": {tok(1000, 900, 10, 8),
			[]apitypes.TokenUsage{tok(1000, 300, 40, 2), tok(500, 200, 0, 1)}, tok(1500, 900, 40, 8)},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			parent := "s0"
			r.session(t, parent, "claude", "api_key")
			r.session(t, "s1", "claude", "api_key")
			r.turn(t, metering.Turn{SessionID: "s1", ParentSessionID: &parent, Seq: 1, Turn: "t1",
				Provider: "claude", InputTokens: c.own.InputTokens, OutputTokens: c.own.OutputTokens,
				CacheReadTokens: c.own.CacheReadTokens, CacheWriteTokens: c.own.CacheWriteTokens})
			for j, m := range c.rows {
				r.model(t, metering.TurnModel{SessionID: "s1", ParentSessionID: &parent, Seq: 1, Turn: "t1",
					Provider: "claude", Model: []string{"opus", "haiku"}[j], InputTokens: m.InputTokens,
					OutputTokens: m.OutputTokens, CacheReadTokens: m.CacheReadTokens,
					CacheWriteTokens: m.CacheWriteTokens})
			}
			u := r.get(t, "s1")
			same(t, "total", u.Totals.Usage, c.want)
			same(t, "turn", u.Turns[0].Usage, c.want)
			if u := r.get(t, parent); len(u.Started) != 1 || u.Started[0].Totals.Usage != c.want {
				t.Errorf("started: %+v", u.Started)
			}
		})
	}
}
