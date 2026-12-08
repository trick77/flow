package usage

import (
	"context"
	"database/sql"

	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/store"
)

// SQL is the Ledger on Flow's database; it only reads.
type SQL struct{ DB *sql.DB }

var _ Ledger = SQL{}

// Turns implements Ledger.
func (s SQL) Turns(ctx context.Context, sessionID string) ([]metering.Turn, error) {
	return s.turns(ctx, `session_id = ? ORDER BY seq`, sessionID)
}

// StartedTurns implements Ledger.
func (s SQL) StartedTurns(ctx context.Context, parentID string) ([]metering.Turn, error) {
	return s.turns(ctx, `parent_session_id = ? ORDER BY session_id, seq`, parentID)
}

// TurnModels implements Ledger.
func (s SQL) TurnModels(ctx context.Context, sessionID string) ([]metering.TurnModel, error) {
	return s.turnModels(ctx, `session_id = ? ORDER BY seq, model`, sessionID)
}

// StartedTurnModels implements Ledger.
func (s SQL) StartedTurnModels(ctx context.Context, parentID string) ([]metering.TurnModel, error) {
	return s.turnModels(ctx, `parent_session_id = ? ORDER BY session_id, seq, model`, parentID)
}

const turnCols = `session_id, seq, turn, provider, model, effort, credential_mode, started_at, ended_at, duration_ms,
	outcome, error_code, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, context_tokens,
	context_limit, cost_usd, api_equivalent_usd`

func (s SQL) turns(ctx context.Context, where, id string) ([]metering.Turn, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+turnCols+` FROM metering_turns WHERE `+where, id) //nolint:gosec // constant fragments
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []metering.Turn
	for rows.Next() {
		var t metering.Turn
		var started, ended string
		var tokens, limit sql.NullInt64
		var cost, equivalent sql.NullFloat64
		if err := rows.Scan(&t.SessionID, &t.Seq, &t.Turn, &t.Provider, &t.Model, &t.Effort, &t.CredentialMode,
			&started, &ended, &t.DurationMs, &t.Outcome, &t.ErrorCode, &t.InputTokens, &t.OutputTokens,
			&t.CacheReadTokens, &t.CacheWriteTokens, &tokens, &limit, &cost, &equivalent); err != nil {
			return nil, err
		}
		t.StartedAt, t.EndedAt = store.Parse(started), store.Parse(ended)
		t.ContextTokens, t.ContextLimit = intPtr(tokens), intPtr(limit)
		t.CostUSD, t.APIEquivalentUSD = floatPtr(cost), floatPtr(equivalent)
		out = append(out, t)
	}
	return out, rows.Err()
}

const turnModelCols = `session_id, seq, turn, provider, model, input_tokens, output_tokens, cache_read_tokens,
	cache_write_tokens, cost_usd, api_equivalent_usd`

func (s SQL) turnModels(ctx context.Context, where, id string) ([]metering.TurnModel, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+turnModelCols+` FROM metering_turn_models WHERE `+where, id) //nolint:gosec // constant fragments
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []metering.TurnModel
	for rows.Next() {
		var m metering.TurnModel
		var cost, equivalent sql.NullFloat64
		if err := rows.Scan(&m.SessionID, &m.Seq, &m.Turn, &m.Provider, &m.Model, &m.InputTokens, &m.OutputTokens,
			&m.CacheReadTokens, &m.CacheWriteTokens, &cost, &equivalent); err != nil {
			return nil, err
		}
		m.CostUSD, m.APIEquivalentUSD = floatPtr(cost), floatPtr(equivalent)
		out = append(out, m)
	}
	return out, rows.Err()
}

// Subagents implements Ledger.
func (s SQL) Subagents(ctx context.Context, sessionID string) ([]metering.Subagent, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT session_id, seq, turn, tool_id, agent_type, background, started_at,
		ended_at, duration_ms, status FROM metering_subagents WHERE session_id = ? ORDER BY seq`, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []metering.Subagent
	for rows.Next() {
		var x metering.Subagent
		var started, ended string
		if err := rows.Scan(&x.SessionID, &x.Seq, &x.Turn, &x.ToolID, &x.AgentType, &x.Background, &started, &ended,
			&x.DurationMs, &x.Status); err != nil {
			return nil, err
		}
		x.StartedAt, x.EndedAt = store.Parse(started), store.Parse(ended)
		out = append(out, x)
	}
	return out, rows.Err()
}

// Helpers implements Ledger.
func (s SQL) Helpers(ctx context.Context, sessionID string) (calls int, in, out int64, cost *float64, err error) {
	var sum sql.NullFloat64
	err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(COALESCE(prompt_tokens, input_tokens)), 0),
		COALESCE(SUM(output_tokens), 0), SUM(cost_usd)
		FROM metering_helper_calls WHERE session_id = ?`, sessionID).Scan(&calls, &in, &out, &sum)
	return calls, in, out, floatPtr(sum), err
}

func intPtr(n sql.NullInt64) *int64 {
	if !n.Valid {
		return nil
	}
	return &n.Int64
}

func floatPtr(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	return &n.Float64
}
