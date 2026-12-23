package metering

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/store"
)

// SQL is the Store on Flow's database.
type SQL struct{ DB *sql.DB }

var _ Store = SQL{}

// insert runs one INSERT that leaves an existing row (same id, or same session and seq) alone: ON CONFLICT DO
// NOTHING covers uniqueness only, so a CHECK or NOT NULL violation still fails.
func (s SQL) insert(ctx context.Context, q string, args ...any) error {
	_, err := s.DB.ExecContext(ctx, q+` ON CONFLICT DO NOTHING`, args...)
	return err
}

// RecordTurnStart implements Store.
func (s SQL) RecordTurnStart(ctx context.Context, t TurnStart) error {
	return s.insert(ctx, `INSERT INTO metering_turn_starts (id, session_id, project_id, seq, turn, provider, model, effort,
		at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, t.ID, t.SessionID, t.ProjectID, t.Seq, t.Turn, t.Provider, t.Model,
		effortOr(t.Effort), store.Format(t.At))
}

// effortOr is e, or default for a row recorded without one.
func effortOr(e string) string {
	if e == "" {
		return string(event.EffortDefault)
	}
	return e
}

const turnStartCols = `id, session_id, project_id, seq, turn, provider, model, effort, at, recorded_at`

func (s SQL) turnStart(ctx context.Context, q string, args ...any) (TurnStart, bool, error) {
	var t TurnStart
	var at, recorded string
	err := s.DB.QueryRowContext(ctx, `SELECT `+turnStartCols+` FROM metering_turn_starts WHERE `+q+ //nolint:gosec // constant fragments
		` ORDER BY seq DESC LIMIT 1`, args...).Scan(&t.ID, &t.SessionID, &t.ProjectID, &t.Seq, &t.Turn, &t.Provider,
		&t.Model, &t.Effort, &at, &recorded)
	if errors.Is(err, sql.ErrNoRows) {
		return TurnStart{}, false, nil
	}
	if err != nil {
		return TurnStart{}, false, err
	}
	t.At, t.RecordedAt = store.Parse(at), store.Parse(recorded)
	return t, true, nil
}

// TurnStart implements Store.
func (s SQL) TurnStart(ctx context.Context, sessionID, turn string, beforeSeq int64) (TurnStart, bool, error) {
	return s.turnStart(ctx, `session_id = ? AND turn = ? AND seq < ?`, sessionID, turn, beforeSeq)
}

// LastTurnStart implements Store.
func (s SQL) LastTurnStart(ctx context.Context, sessionID string, beforeSeq int64) (TurnStart, bool, error) {
	return s.turnStart(ctx, `session_id = ? AND seq < ?`, sessionID, beforeSeq)
}

// SessionRepos implements Store from the sessions and projects tables (docs/schema.md): read-only, so metering
// needs neither area's package and both can call it.
func (s SQL) SessionRepos(ctx context.Context, sessionID string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT r.full_name FROM session_worktrees w JOIN project_repos r
		ON r.id = w.repo_id WHERE w.session_id = ? ORDER BY w.created_at, w.rowid`, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out, rows.Err()
}

// RecordTurn implements Store.
func (s SQL) RecordTurn(ctx context.Context, t Turn) error {
	repos, err := json.Marshal(t.Repos)
	if err != nil {
		return err
	}
	if t.Repos == nil {
		repos = []byte("[]")
	}
	return s.insert(ctx, `INSERT INTO metering_turns (id, session_id, project_id, parent_session_id, seq, turn, repos,
		provider, model, effort, started_at, ended_at, duration_ms, outcome, error_code, input_tokens, output_tokens,
		cache_read_tokens, cache_write_tokens, context_tokens, context_limit, cost_usd)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.SessionID, t.ProjectID, t.ParentSessionID, t.Seq, t.Turn, string(repos), t.Provider, t.Model,
		effortOr(t.Effort), store.Format(t.StartedAt), store.Format(t.EndedAt), t.DurationMs, t.Outcome, t.ErrorCode,
		t.InputTokens, t.OutputTokens, t.CacheReadTokens, t.CacheWriteTokens, t.ContextTokens, t.ContextLimit, t.CostUSD)
}

// RecordTurnModel implements Store.
func (s SQL) RecordTurnModel(ctx context.Context, m TurnModel) error {
	return s.insert(ctx, `INSERT INTO metering_turn_models (id, session_id, project_id, parent_session_id, seq, turn,
		provider, model, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_usd, ended_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.SessionID, m.ProjectID, m.ParentSessionID, m.Seq, m.Turn, m.Provider, m.Model, m.InputTokens,
		m.OutputTokens, m.CacheReadTokens, m.CacheWriteTokens, m.CostUSD, store.Format(m.EndedAt))
}

// RecordTurnWork implements Store.
func (s SQL) RecordTurnWork(ctx context.Context, sessionID string, rows ...TurnWork) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM metering_open_work WHERE session_id = ?`, sessionID); err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO metering_turn_work (id, session_id, project_id, parent_session_id,
		seq, idx, turn, at, model, parent_tool, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
		cache_write_1h_tokens, unseen_ms, ended_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, w := range rows {
		if _, err := stmt.ExecContext(ctx, w.ID, w.SessionID, w.ProjectID, w.ParentSessionID, w.Seq, w.Idx, w.Turn,
			store.Format(w.At), w.Model, w.ParentTool, w.InputTokens, w.OutputTokens, w.CacheReadTokens,
			w.CacheWriteTokens, w.CacheWrite1hTokens, w.UnseenMs, store.Format(w.EndedAt)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RecordOpenWork implements Store. The table references sessions, and a chat's events come through the same recorder:
// without the EXISTS its insert would fail and hold the chat's follower up.
func (s SQL) RecordOpenWork(ctx context.Context, rows ...OpenWork) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO metering_open_work (id, session_id, project_id, parent_session_id,
		seq, idx, turn, at, model, parent_tool, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
		cache_write_1h_tokens) SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15
		WHERE EXISTS (SELECT 1 FROM sessions WHERE id = ?2) ON CONFLICT DO NOTHING`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, w := range rows {
		if _, err := stmt.ExecContext(ctx, w.ID, w.SessionID, w.ProjectID, w.ParentSessionID, w.Seq, w.Idx, w.Turn,
			store.Format(w.At), w.Model, w.ParentTool, w.InputTokens, w.OutputTokens, w.CacheReadTokens,
			w.CacheWriteTokens, w.CacheWrite1hTokens); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// TurnEnded implements Store.
func (s SQL) TurnEnded(ctx context.Context, sessionID, turn string) (ended bool, err error) {
	err = s.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM metering_turns WHERE session_id = ? AND turn = ?)`,
		sessionID, turn).Scan(&ended)
	return ended, err
}

// RecordStatusChange implements Store.
func (s SQL) RecordStatusChange(ctx context.Context, c StatusChange) error {
	return s.insert(ctx, `INSERT INTO metering_status_changes (id, session_id, project_id, seq, from_status, from_at,
		to_status, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.SessionID, c.ProjectID, c.Seq, c.FromStatus, store.Null(c.FromAt), c.ToStatus, store.Format(c.At))
}

// LastStatusChange implements Store.
func (s SQL) LastStatusChange(ctx context.Context, sessionID string, beforeSeq int64) (StatusChange, bool, error) {
	var c StatusChange
	var from sql.NullString
	var at, recorded string
	err := s.DB.QueryRowContext(ctx, `SELECT id, session_id, project_id, seq, from_status, from_at, to_status, at,
		recorded_at FROM metering_status_changes WHERE session_id = ? AND seq < ? ORDER BY seq DESC LIMIT 1`,
		sessionID, beforeSeq).Scan(&c.ID, &c.SessionID, &c.ProjectID, &c.Seq, &c.FromStatus, &from, &c.ToStatus, &at,
		&recorded)
	if errors.Is(err, sql.ErrNoRows) {
		return StatusChange{}, false, nil
	}
	if err != nil {
		return StatusChange{}, false, err
	}
	c.FromAt, c.At, c.RecordedAt = store.ParseNull(from), store.Parse(at), store.Parse(recorded)
	return c, true, nil
}

// RecordWait implements Store.
func (s SQL) RecordWait(ctx context.Context, w Wait) error {
	return s.insert(ctx, `INSERT INTO metering_waits (id, session_id, project_id, reason, started_at, ended_at,
		duration_ms, resource, position, holder_session_id, holder_repo, seq) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ID, w.SessionID, w.ProjectID, w.Reason, store.Format(w.StartedAt), store.Format(w.EndedAt), w.DurationMs,
		w.Resource, w.Position, w.HolderSessionID, w.HolderRepo, w.Seq)
}

// RecordHelperCall implements Store.
func (s SQL) RecordHelperCall(ctx context.Context, c HelperCall) error {
	return s.insert(ctx, `INSERT INTO metering_helper_calls (id, task, session_id, project_id, provider, model,
		started_at, duration_ms, prompt_tokens, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
		reasoning_tokens, cost_usd, outcome, error_class)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Task, c.SessionID, c.ProjectID, c.Provider, c.Model, store.Format(c.StartedAt), c.DurationMs,
		c.PromptTokens, c.InputTokens, c.OutputTokens, c.CacheReadTokens, c.CacheWriteTokens, c.ReasoningTokens,
		c.CostUSD, c.Outcome, c.ErrorClass)
}

// RecordPermissionRequest implements Store.
func (s SQL) RecordPermissionRequest(ctx context.Context, r PermissionRequest) error {
	return s.insert(ctx, `INSERT INTO metering_permission_requests (id, session_id, project_id, seq, request_id, tool,
		kind, mode, requested_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.SessionID, r.ProjectID, r.Seq, r.RequestID, r.Tool, r.Kind, r.Mode, store.Format(r.RequestedAt))
}

// PermissionRequest implements Store.
func (s SQL) PermissionRequest(ctx context.Context, sessionID, requestID string, beforeSeq int64) (PermissionRequest, bool, error) {
	var r PermissionRequest
	var requested, recorded string
	err := s.DB.QueryRowContext(ctx, `SELECT id, session_id, project_id, seq, request_id, tool, kind, mode,
		requested_at, recorded_at FROM metering_permission_requests WHERE session_id = ? AND request_id = ? AND seq < ?
		ORDER BY seq DESC LIMIT 1`, sessionID, requestID, beforeSeq).Scan(&r.ID, &r.SessionID, &r.ProjectID, &r.Seq,
		&r.RequestID, &r.Tool, &r.Kind, &r.Mode, &requested, &recorded)
	if errors.Is(err, sql.ErrNoRows) {
		return PermissionRequest{}, false, nil
	}
	if err != nil {
		return PermissionRequest{}, false, err
	}
	r.RequestedAt, r.RecordedAt = store.Parse(requested), store.Parse(recorded)
	return r, true, nil
}

// RecordPermissionDecision implements Store.
func (s SQL) RecordPermissionDecision(ctx context.Context, d PermissionDecision) error {
	return s.insert(ctx, `INSERT INTO metering_permission_decisions (id, session_id, project_id, seq, request_id, tool,
		kind, decision, requested_at, decided_at, wait_ms) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.ID, d.SessionID, d.ProjectID, d.Seq, d.RequestID, d.Tool, d.Kind, d.Decision, store.Null(d.RequestedAt),
		store.Format(d.DecidedAt), d.WaitMs)
}

// RecordPullRequest implements Store. The insert's bare ON CONFLICT DO NOTHING covers both unique keys: the same
// event and pull request again, and a second `opened` of the same session, repo and number at another seq.
func (s SQL) RecordPullRequest(ctx context.Context, p PullRequest) error {
	return s.insert(ctx, `INSERT INTO metering_pull_requests (id, session_id, project_id, repo, number, action, seq, at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, p.ID, p.SessionID, p.ProjectID, p.Repo, p.Number, p.Action, p.Seq,
		store.Format(p.At))
}

// RecordFileChange implements Store.
func (s SQL) RecordFileChange(ctx context.Context, c FileChange) error {
	return s.insert(ctx, `INSERT INTO metering_file_changes (id, session_id, project_id, seq, turn, repo, files,
		lines_added, lines_removed, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.SessionID, c.ProjectID, c.Seq, c.Turn, c.Repo, c.Files, c.LinesAdded, c.LinesRemoved, store.Format(c.At))
}

// RecordSubagentStart implements Store.
func (s SQL) RecordSubagentStart(ctx context.Context, x SubagentStart) error {
	return s.insert(ctx, `INSERT INTO metering_subagent_starts (id, session_id, project_id, seq, turn, tool_id,
		agent_type, background, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, x.ID, x.SessionID, x.ProjectID, x.Seq,
		x.Turn, x.ToolID, x.AgentType, x.Background, store.Format(x.At))
}

const subagentStartCols = `x.id, x.session_id, x.project_id, x.seq, x.turn, x.tool_id, x.agent_type, x.background,
	x.at, x.recorded_at`

// SubagentStart implements Store: the latest start of the tool id in the same turn below beforeSeq that no finish
// already closed. A provider's call id can come again in a later turn, so a non-subagent call, or a second finish,
// that carries a reused id must not close an old start: a start counts only while it is of this turn and no finish of
// the same tool id sits between it and this finish. A start whose turn the stream lost never gets a finish, and a
// later call with a reused id, of any tool, must not close it.
func (s SQL) SubagentStart(ctx context.Context, sessionID, toolID, turn string, beforeSeq int64) (SubagentStart, bool, error) {
	var x SubagentStart
	var at, recorded string
	err := s.DB.QueryRowContext(ctx, `SELECT `+subagentStartCols+` FROM metering_subagent_starts x
		WHERE x.session_id = ? AND x.tool_id = ? AND x.turn = ? AND x.seq < ?
		AND NOT EXISTS (SELECT 1 FROM metering_subagents f WHERE f.session_id = x.session_id
			AND f.tool_id = x.tool_id AND f.seq > x.seq AND f.seq < ?)
		ORDER BY x.seq DESC LIMIT 1`, sessionID, toolID, turn, beforeSeq, beforeSeq).
		Scan(&x.ID, &x.SessionID, &x.ProjectID, &x.Seq, &x.Turn, &x.ToolID, &x.AgentType, &x.Background, &at, &recorded)
	if errors.Is(err, sql.ErrNoRows) {
		return SubagentStart{}, false, nil
	}
	if err != nil {
		return SubagentStart{}, false, err
	}
	x.At, x.RecordedAt = store.Parse(at), store.Parse(recorded)
	return x, true, nil
}

// RecordSubagent implements Store.
func (s SQL) RecordSubagent(ctx context.Context, x Subagent) error {
	return s.insert(ctx, `INSERT INTO metering_subagents (id, session_id, project_id, parent_session_id, seq, turn,
		tool_id, agent_type, background, started_at, ended_at, duration_ms, tokens, status)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, x.ID, x.SessionID, x.ProjectID, x.ParentSessionID, x.Seq,
		x.Turn, x.ToolID, x.AgentType, x.Background, store.Format(x.StartedAt), store.Format(x.EndedAt), x.DurationMs,
		x.Tokens, x.Status)
}

// SetSubagentTokens implements Store: the newest row of the tool id in the session when it has no tokens yet.
func (s SQL) SetSubagentTokens(ctx context.Context, sessionID, toolID string, tokens int64) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `UPDATE metering_subagents SET tokens = ?
		WHERE session_id = ? AND tool_id = ? AND tokens IS NULL
		AND id = (SELECT id FROM metering_subagents WHERE session_id = ? AND tool_id = ?
			ORDER BY seq DESC LIMIT 1)`, tokens, sessionID, toolID, sessionID, toolID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// RecordCommits implements Store.
func (s SQL) RecordCommits(ctx context.Context, c Commits) error {
	return s.insert(ctx, `INSERT INTO metering_commits (id, session_id, project_id, parent_session_id, seq, turn, repo,
		commits, ahead, at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, c.SessionID, c.ProjectID,
		c.ParentSessionID, c.Seq, c.Turn, c.Repo, c.Commits, c.Ahead, store.Format(c.At))
}

// RecordCounter implements Store.
func (s SQL) RecordCounter(ctx context.Context, c Counter) error {
	return s.insert(ctx, `INSERT INTO metering_counters (id, counter, class, session_id, project_id, seq, at, count)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, c.Counter, c.Class, c.SessionID, c.ProjectID, c.Seq, store.Format(c.At),
		c.Count)
}

// RecordLimit implements Store in one statement, so two sessions' followers cannot both read the series' latest row
// and then both write. Times are stored with store.Format and compare as text.
func (s SQL) RecordLimit(ctx context.Context, l Limit) error {
	at, resets := store.Format(l.At), store.Null(l.ResetsAt)
	return s.insert(ctx, `INSERT INTO metering_limits (id, provider, limit_type, utilization, resets_at, status,
		session_id, seq, at) SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?
		WHERE NOT EXISTS (SELECT 1 FROM metering_limits WHERE provider = ? AND limit_type = ? AND at >= ?)
		AND NOT EXISTS (SELECT 1 FROM (SELECT utilization, resets_at, status FROM metering_limits
			WHERE provider = ? AND limit_type = ? AND at < ? ORDER BY at DESC LIMIT 1) p
			WHERE p.utilization IS ? AND p.resets_at IS ? AND p.status = ?)`,
		l.ID, l.Provider, l.LimitType, l.Utilization, resets, l.Status, l.SessionID, l.Seq, at,
		l.Provider, l.LimitType, at,
		l.Provider, l.LimitType, at, l.Utilization, resets, l.Status)
}
