package usage

import (
	"context"
	"database/sql"
	"errors"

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

// TurnStartModels implements Ledger.
func (s SQL) TurnStartModels(ctx context.Context, sessionID string) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT turn, model FROM metering_turn_starts WHERE session_id = ?
		ORDER BY seq`, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var turn, model string
		if err := rows.Scan(&turn, &model); err != nil {
			return nil, err
		}
		out[turn] = model
	}
	return out, rows.Err()
}

// StartedTurnModels implements Ledger.
func (s SQL) StartedTurnModels(ctx context.Context, parentID string) ([]metering.TurnModel, error) {
	return s.turnModels(ctx, `parent_session_id = ? ORDER BY session_id, seq, model`, parentID)
}

// Group implements Ledger.
func (s SQL) Group(ctx context.Context, buildID string) ([]GroupMember, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, CASE WHEN id = ?1 THEN 'build'
		WHEN revision_of = ?1 THEN 'revision' ELSE 'spec' END FROM sessions
		WHERE id = ?1 OR revision_of = ?1 OR id = (SELECT spec_id FROM sessions WHERE id = ?1)
		ORDER BY created_at, id`, buildID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []GroupMember
	for rows.Next() {
		var m GroupMember
		if err := rows.Scan(&m.ID, &m.Link); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// BuildOf implements Ledger.
func (s SQL) BuildOf(ctx context.Context, specID string) (string, error) {
	var id string
	err := s.DB.QueryRowContext(ctx, `SELECT id FROM sessions WHERE spec_id = ? ORDER BY created_at, id LIMIT 1`,
		specID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

const turnCols = `session_id, seq, turn, provider, model, effort, started_at, ended_at, duration_ms,
	outcome, error_code, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, context_tokens,
	context_limit, cost_usd`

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
		var cost sql.NullFloat64
		if err := rows.Scan(&t.SessionID, &t.Seq, &t.Turn, &t.Provider, &t.Model, &t.Effort,
			&started, &ended, &t.DurationMs, &t.Outcome, &t.ErrorCode, &t.InputTokens, &t.OutputTokens,
			&t.CacheReadTokens, &t.CacheWriteTokens, &tokens, &limit, &cost); err != nil {
			return nil, err
		}
		t.StartedAt, t.EndedAt = store.Parse(started), store.Parse(ended)
		t.ContextTokens, t.ContextLimit = intPtr(tokens), intPtr(limit)
		t.CostUSD = floatPtr(cost)
		out = append(out, t)
	}
	return out, rows.Err()
}

const turnModelCols = `session_id, seq, turn, provider, model, input_tokens, output_tokens, cache_read_tokens,
	cache_write_tokens, cost_usd`

func (s SQL) turnModels(ctx context.Context, where, id string) ([]metering.TurnModel, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+turnModelCols+` FROM metering_turn_models WHERE `+where, id) //nolint:gosec // constant fragments
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []metering.TurnModel
	for rows.Next() {
		var m metering.TurnModel
		var cost sql.NullFloat64
		if err := rows.Scan(&m.SessionID, &m.Seq, &m.Turn, &m.Provider, &m.Model, &m.InputTokens, &m.OutputTokens,
			&m.CacheReadTokens, &m.CacheWriteTokens, &cost); err != nil {
			return nil, err
		}
		m.CostUSD = floatPtr(cost)
		out = append(out, m)
	}
	return out, rows.Err()
}

// TurnWork implements Ledger.
func (s SQL) TurnWork(ctx context.Context, sessionID string) ([]metering.TurnWork, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT session_id, seq, idx, turn, at, model, parent_tool, input_tokens,
		output_tokens, cache_read_tokens, cache_write_tokens, cache_write_1h_tokens, unseen_ms
		FROM metering_turn_work WHERE session_id = ? ORDER BY seq, idx`, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []metering.TurnWork
	for rows.Next() {
		var w metering.TurnWork
		var at string
		if err := rows.Scan(&w.SessionID, &w.Seq, &w.Idx, &w.Turn, &at, &w.Model, &w.ParentTool, &w.InputTokens,
			&w.OutputTokens, &w.CacheReadTokens, &w.CacheWriteTokens, &w.CacheWrite1hTokens, &w.UnseenMs); err != nil {
			return nil, err
		}
		w.At = store.Parse(at)
		out = append(out, w)
	}
	return out, rows.Err()
}

// OpenWork implements Ledger.
func (s SQL) OpenWork(ctx context.Context, sessionID string) ([]metering.OpenWork, error) {
	return s.openWork(ctx, `session_id = ? ORDER BY seq, idx`, sessionID)
}

// StartedOpenWork implements Ledger.
func (s SQL) StartedOpenWork(ctx context.Context, parentID string) ([]metering.OpenWork, error) {
	return s.openWork(ctx, `parent_session_id = ? ORDER BY session_id, seq, idx`, parentID)
}

// openWork takes ParentTool off work under a call that launched no subagent: a skill the main thread forked, its own
// call, as workShares counts it once the turn has ended. The starts tell: a running subagent has no finished row yet.
func (s SQL) openWork(ctx context.Context, where, id string) ([]metering.OpenWork, error) {
	const q = `SELECT session_id, seq, idx, turn, at, model,
		CASE WHEN EXISTS (SELECT 1 FROM metering_subagent_starts x WHERE x.session_id = w.session_id
			AND x.tool_id = w.parent_tool) THEN parent_tool ELSE '' END, input_tokens,
		output_tokens, cache_read_tokens, cache_write_tokens, cache_write_1h_tokens
		FROM metering_open_work w WHERE `
	rows, err := s.DB.QueryContext(ctx, q+where, id) //nolint:gosec // constant fragments
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []metering.OpenWork
	for rows.Next() {
		var w metering.OpenWork
		var at string
		if err := rows.Scan(&w.SessionID, &w.Seq, &w.Idx, &w.Turn, &at, &w.Model, &w.ParentTool, &w.InputTokens,
			&w.OutputTokens, &w.CacheReadTokens, &w.CacheWriteTokens, &w.CacheWrite1hTokens); err != nil {
			return nil, err
		}
		w.At = store.Parse(at)
		out = append(out, w)
	}
	return out, rows.Err()
}

// Subagents implements Ledger.
func (s SQL) Subagents(ctx context.Context, sessionID string) ([]metering.Subagent, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT session_id, seq, turn, tool_id, agent_type, background, started_at,
		ended_at, duration_ms, tokens, status FROM metering_subagents WHERE session_id = ? ORDER BY seq`, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []metering.Subagent
	for rows.Next() {
		var x metering.Subagent
		var started, ended string
		var tokens sql.NullInt64
		if err := rows.Scan(&x.SessionID, &x.Seq, &x.Turn, &x.ToolID, &x.AgentType, &x.Background, &started, &ended,
			&x.DurationMs, &tokens, &x.Status); err != nil {
			return nil, err
		}
		x.StartedAt, x.EndedAt = store.Parse(started), store.Parse(ended)
		x.Tokens = intPtr(tokens)
		out = append(out, x)
	}
	return out, rows.Err()
}

// SessionCost is what the session's ended turns cost, as its usage totals them (dropUnpriced, totals); nil when none
// reported one.
func (s SQL) SessionCost(ctx context.Context, sessionID string) (*float64, error) {
	turns, err := s.Turns(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	models, err := s.TurnModels(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	dropUnpriced(turns, models)
	var sum *float64
	for _, t := range turns {
		sum = addCost(sum, t.CostUSD)
	}
	return sum, nil
}

// Helpers implements Ledger.
func (s SQL) Helpers(ctx context.Context, sessionID string) (calls int, in, out int64, cost *float64, err error) {
	var sum sql.NullFloat64
	err = s.DB.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(COALESCE(prompt_tokens, input_tokens)), 0),
		COALESCE(SUM(output_tokens), 0), SUM(cost_usd)
		FROM metering_helper_calls WHERE session_id = ?`, sessionID).Scan(&calls, &in, &out, &sum)
	return calls, in, out, floatPtr(sum), err
}

// WindowTurns implements Ledger.
func (s SQL) WindowTurns(ctx context.Context, from, to string) ([]WindowTurn, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT session_id, project_id, parent_session_id, seq, provider, model,
		ended_at, duration_ms, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd
		FROM metering_turns WHERE ended_at >= ? AND ended_at < ? ORDER BY ended_at, session_id, seq`, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []WindowTurn
	for rows.Next() {
		var t WindowTurn
		var parent, ended sql.NullString
		var cost sql.NullFloat64
		if err := rows.Scan(&t.SessionID, &t.ProjectID, &parent, &t.Seq, &t.Provider, &t.Model, &ended,
			&t.DurationMs, &t.InputTokens, &t.OutputTokens, &t.CacheReadTokens, &t.CacheWriteTokens, &cost); err != nil {
			return nil, err
		}
		if parent.Valid {
			t.ParentSessionID = &parent.String
		}
		t.EndedAt, t.CostUSD = store.Parse(ended.String), floatPtr(cost)
		out = append(out, t)
	}
	return out, rows.Err()
}

// WindowTurnModels implements Ledger.
func (s SQL) WindowTurnModels(ctx context.Context, from, to string) ([]metering.TurnModel, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT m.session_id, m.seq, m.turn, m.provider, m.model, m.input_tokens,
		m.output_tokens, m.cache_read_tokens, m.cache_write_tokens, m.cost_usd
		FROM metering_turn_models m JOIN metering_turns t ON t.session_id = m.session_id AND t.seq = m.seq
		WHERE t.ended_at >= ? AND t.ended_at < ? ORDER BY t.ended_at, m.session_id, m.seq, m.model`, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []metering.TurnModel
	for rows.Next() {
		var m metering.TurnModel
		var cost sql.NullFloat64
		if err := rows.Scan(&m.SessionID, &m.Seq, &m.Turn, &m.Provider, &m.Model, &m.InputTokens, &m.OutputTokens,
			&m.CacheReadTokens, &m.CacheWriteTokens, &cost); err != nil {
			return nil, err
		}
		m.CostUSD = floatPtr(cost)
		out = append(out, m)
	}
	return out, rows.Err()
}

// WindowHelpers implements Ledger.
func (s SQL) WindowHelpers(ctx context.Context, from, to string) ([]metering.HelperCall, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT session_id, project_id, provider, model, started_at, prompt_tokens,
		input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd
		FROM metering_helper_calls WHERE started_at >= ? AND started_at < ? ORDER BY started_at, id`, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []metering.HelperCall
	for rows.Next() {
		var c metering.HelperCall
		var session sql.NullString
		var started string
		var prompt, read, write sql.NullInt64
		var cost sql.NullFloat64
		if err := rows.Scan(&session, &c.ProjectID, &c.Provider, &c.Model, &started, &prompt, &c.InputTokens,
			&c.OutputTokens, &read, &write, &cost); err != nil {
			return nil, err
		}
		if session.Valid {
			c.SessionID = &session.String
		}
		c.StartedAt = store.Parse(started)
		c.PromptTokens, c.CacheReadTokens, c.CacheWriteTokens = intPtr(prompt), intPtr(read), intPtr(write)
		c.CostUSD = floatPtr(cost)
		out = append(out, c)
	}
	return out, rows.Err()
}

// statusOverlap picks the status changes whose held interval [from_at, at) overlaps the window; a row without
// from_at held nothing.
const statusOverlap = `at > ? AND from_at < ?`

// WindowStatusChanges implements Ledger.
func (s SQL) WindowStatusChanges(ctx context.Context, from, to string) ([]metering.StatusChange, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT session_id, project_id, seq, from_status, from_at, to_status, at
		FROM metering_status_changes WHERE `+statusOverlap+` ORDER BY session_id, seq`, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []metering.StatusChange
	for rows.Next() {
		var c metering.StatusChange
		var fromAt sql.NullString
		var at string
		if err := rows.Scan(&c.SessionID, &c.ProjectID, &c.Seq, &c.FromStatus, &fromAt, &c.ToStatus,
			&at); err != nil {
			return nil, err
		}
		c.FromAt, c.At = store.ParseNull(fromAt), store.Parse(at)
		out = append(out, c)
	}
	return out, rows.Err()
}

// StartedSessions implements Ledger.
func (s SQL) StartedSessions(ctx context.Context, from, to string) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT session_id FROM metering_turns
		WHERE parent_session_id IS NOT NULL AND session_id IN (
		SELECT session_id FROM metering_status_changes WHERE `+statusOverlap+`)`, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// sessionFactsQuery reads the live session rows of the window's turns and status changes.
const sessionFactsQuery = `SELECT id, title, role, review_role, works_in, parent_id, archived_at, course FROM sessions
	WHERE id IN (SELECT session_id FROM metering_turns WHERE ended_at >= ? AND ended_at < ?
	UNION SELECT session_id FROM metering_status_changes WHERE ` + statusOverlap + `)`

// SessionFacts implements Ledger.
func (s SQL) SessionFacts(ctx context.Context, from, to string) (map[string]SessionFact, error) {
	rows, err := s.DB.QueryContext(ctx, sessionFactsQuery, from, to, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]SessionFact{}
	for rows.Next() {
		var id string
		var f SessionFact
		var works, parent, archived sql.NullString
		var course string
		if err := rows.Scan(&id, &f.Title, &f.Role, &f.ReviewRole, &works, &parent, &archived, &course); err != nil {
			return nil, err
		}
		f.Merges = merges(course)
		if works.Valid {
			f.WorksIn = &works.String
		}
		if parent.Valid {
			f.ParentID = &parent.String
		}
		f.ArchivedAt = store.ParseNull(archived)
		out[id] = f
	}
	return out, rows.Err()
}

// ChatTitles implements Ledger: every chat row's title by id. The chats table is the only one that names a chat:
// it has no session row, and its title is what the usage report shows for its rows.
func (s SQL) ChatTitles(ctx context.Context) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, title FROM chats`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var id, title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, err
		}
		out[id] = title
	}
	return out, rows.Err()
}

// projectNamesQuery reads the names of the window's turn, helper and status change projects.
const projectNamesQuery = `SELECT id, name FROM projects WHERE id IN (
	SELECT project_id FROM metering_turns WHERE ended_at >= ? AND ended_at < ?
	UNION SELECT project_id FROM metering_helper_calls WHERE started_at >= ? AND started_at < ?
	UNION SELECT project_id FROM metering_status_changes WHERE ` + statusOverlap + `)`

// ProjectNames implements Ledger.
func (s SQL) ProjectNames(ctx context.Context, from, to string) (map[string]string, error) {
	rows, err := s.DB.QueryContext(ctx, projectNamesQuery, from, to, from, to, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

// LatestLimits implements Ledger. A series never holds two rows at the same at (metering.SQL.RecordLimit).
func (s SQL) LatestLimits(ctx context.Context) ([]metering.Limit, error) {
	return s.limits(ctx, `at = (SELECT MAX(m.at) FROM metering_limits m
		WHERE m.provider = l.provider AND m.limit_type = l.limit_type) ORDER BY provider, limit_type`)
}

// LimitHistory implements Ledger.
func (s SQL) LimitHistory(ctx context.Context, from string) ([]metering.Limit, error) {
	return s.limits(ctx, `at >= ? AND utilization IS NOT NULL ORDER BY at, provider, limit_type`, from)
}

func (s SQL) limits(ctx context.Context, where string, args ...any) ([]metering.Limit, error) {
	q := `SELECT provider, limit_type, utilization, resets_at, status, at FROM metering_limits l WHERE ` + where //nolint:gosec // constant fragments
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []metering.Limit
	for rows.Next() {
		var l metering.Limit
		var util sql.NullFloat64
		var resets sql.NullString
		var at string
		if err := rows.Scan(&l.Provider, &l.LimitType, &util, &resets, &l.Status, &at); err != nil {
			return nil, err
		}
		l.Utilization, l.ResetsAt, l.At = floatPtr(util), store.ParseNull(resets), store.Parse(at)
		out = append(out, l)
	}
	return out, rows.Err()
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
