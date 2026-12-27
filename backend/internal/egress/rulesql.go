package egress

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/trick77/flow/internal/store"
)

// ErrNotFound is returned for no such rule or question.
var ErrNotFound = errors.New("egress: not found")

// ErrNoProject is returned when a rule names a project Flow does not know.
var ErrNoProject = errors.New("egress: no such project")

// RuleStore keeps the sandbox's rules, hour allowances and mode.
type RuleStore interface {
	Rules(ctx context.Context) ([]RuleRow, error)
	// PutRule stores r, replacing the verdict of a rule with the same pattern and port; the replaced rule keeps its
	// first asker. The ends of ended are stored with it or not at all. ErrNoProject for a project that is not there.
	PutRule(ctx context.Context, r RuleRow, ended ...Allowance) (RuleRow, error)
	// PutGlobalRule stores r like PutRule, but the stored rule ends up with no project and no session, a replaced
	// one's included: a project's delete must not take it (cascade).
	PutGlobalRule(ctx context.Context, r RuleRow, ended ...Allowance) (RuleRow, error)
	// DeleteRule removes the rule; ErrNotFound when there is none.
	DeleteRule(ctx context.Context, id int64) error
	Mode(ctx context.Context) (Mode, error)
	SetMode(ctx context.Context, m Mode) error
	// SeenAt is up to when the owner has seen the unapproved targets; ok false: never.
	SeenAt(ctx context.Context) (t time.Time, ok bool, err error)
	// SetSeenAt moves that mark to t, forward only.
	SetSeenAt(ctx context.Context, t time.Time) error
	// GroupedAt is when the stored single-host rules of generated names were grouped into their *.domain pattern
	// once (Service.GroupStored); ok false: never.
	GroupedAt(ctx context.Context) (t time.Time, ok bool, err error)
	// SetGroupedAt marks that grouping as attempted, before the attempt (plain set).
	SetGroupedAt(ctx context.Context, t time.Time) error
	// Allowances reads every stored allowance, running and ended.
	Allowances(ctx context.Context) ([]Allowance, error)
	// PutAllowance stores a, replacing the times of the one for its host and port.
	PutAllowance(ctx context.Context, a Allowance) error
	// EndAllowance sets the end of the allowance for host and port to t; ErrNotFound when there is none.
	EndAllowance(ctx context.Context, host string, port int, t time.Time) error
	// PruneAllowances removes the allowances that ended before before.
	PruneAllowances(ctx context.Context, before time.Time) error
	// LogSince reads the target log from day (YYYY-MM-DD) on.
	LogSince(ctx context.Context, day string) ([]LogRow, error)
}

var _ RuleStore = SQL{}

const ruleColumns = `id, kind, pattern, coalesce(port, 0), verdict, coalesce(project_id, ''),
	coalesce(session_id, ''), asked, created_at`

func scanRule(sc interface{ Scan(...any) error }) (RuleRow, error) {
	var r RuleRow
	var kind, verdict, created string
	err := sc.Scan(&r.ID, &kind, &r.Pattern, &r.Port, &verdict, &r.ProjectID, &r.SessionID, &r.Asked, &created)
	r.Kind, r.Verdict, r.CreatedAt = RuleKind(kind), Verdict(verdict), store.Parse(created)
	return r, err
}

// Rules implements RuleStore, newest first.
func (s SQL) Rules(ctx context.Context) ([]RuleRow, error) {
	q, err := s.DB.QueryContext(ctx, `SELECT `+ruleColumns+` FROM egress_rules ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = q.Close() }()
	var out []RuleRow
	for q.Next() {
		r, err := scanRule(q)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, q.Err()
}

// PutRule implements RuleStore. The project's existence is checked in the statement's transaction: a project
// deleted meanwhile fails it instead of the foreign key.
func (s SQL) PutRule(ctx context.Context, r RuleRow, ended ...Allowance) (RuleRow, error) {
	return s.putRule(ctx, r, `project_id = coalesce(egress_rules.project_id, excluded.project_id),
		session_id = coalesce(egress_rules.session_id, excluded.session_id)`, ended)
}

// PutGlobalRule implements RuleStore.
func (s SQL) PutGlobalRule(ctx context.Context, r RuleRow, ended ...Allowance) (RuleRow, error) {
	r.ProjectID, r.SessionID = "", ""
	return s.putRule(ctx, r, `project_id = NULL, session_id = NULL`, ended)
}

// putRule inserts r and stores the ends of ended; owner is the SET clause for project_id and session_id when the rule
// is there already.
func (s SQL) putRule(ctx context.Context, r RuleRow, owner string, ended []Allowance) (RuleRow, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return RuleRow{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if r.ProjectID != "" {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE id = ?`, r.ProjectID).Scan(&n); err != nil {
			return RuleRow{}, err
		}
		if n == 0 {
			return RuleRow{}, fmt.Errorf("%w: %s", ErrNoProject, r.ProjectID)
		}
	}
	if r.Kind == "" {
		r.Kind = KindHost
	}
	out, err := scanRule(tx.QueryRowContext(ctx, `INSERT INTO egress_rules (kind, pattern, port, verdict, project_id,
		session_id, asked, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (pattern, coalesce(port, 0)) DO UPDATE SET verdict = excluded.verdict, `+owner+`,
		asked = egress_rules.asked OR excluded.asked
		RETURNING `+ruleColumns, string(r.Kind), r.Pattern, sql.NullInt64{Int64: int64(r.Port), Valid: r.Port != 0},
		string(r.Verdict),
		sql.NullString{String: r.ProjectID, Valid: r.ProjectID != ""},
		sql.NullString{String: r.SessionID, Valid: r.SessionID != ""}, r.Asked,
		store.Format(r.CreatedAt)))
	if err != nil {
		return RuleRow{}, err
	}
	for _, a := range ended {
		if _, err := tx.ExecContext(ctx, `UPDATE egress_allowances SET until = ? WHERE host = ? AND port = ?`,
			store.Format(a.Until), a.Host, a.Port); err != nil {
			return RuleRow{}, err
		}
	}
	return out, tx.Commit()
}

// DeleteRule implements RuleStore.
func (s SQL) DeleteRule(ctx context.Context, id int64) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM egress_rules WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: rule %d", ErrNotFound, id)
	}
	return nil
}

// Mode implements RuleStore.
func (s SQL) Mode(ctx context.Context) (Mode, error) {
	var m string
	err := s.DB.QueryRowContext(ctx, `SELECT egress_mode FROM owner_profile`).Scan(&m)
	return Mode(m), err
}

// SetMode implements RuleStore.
func (s SQL) SetMode(ctx context.Context, m Mode) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE owner_profile SET egress_mode = ?`, string(m))
	return err
}

// SeenAt implements RuleStore.
func (s SQL) SeenAt(ctx context.Context) (time.Time, bool, error) {
	var at sql.NullString
	if err := s.DB.QueryRowContext(ctx, `SELECT egress_seen_at FROM owner_profile`).Scan(&at); err != nil {
		return time.Time{}, false, err
	}
	if !at.Valid {
		return time.Time{}, false, nil
	}
	return store.Parse(at.String), true, nil
}

// SetSeenAt implements RuleStore. The stored format sorts as text.
func (s SQL) SetSeenAt(ctx context.Context, t time.Time) error {
	at := store.Format(t)
	_, err := s.DB.ExecContext(ctx, `UPDATE owner_profile SET egress_seen_at = ?
		WHERE egress_seen_at IS NULL OR egress_seen_at < ?`, at, at)
	return err
}

// GroupedAt implements RuleStore.
func (s SQL) GroupedAt(ctx context.Context) (time.Time, bool, error) {
	var at sql.NullString
	if err := s.DB.QueryRowContext(ctx, `SELECT egress_grouped_at FROM owner_profile`).Scan(&at); err != nil {
		return time.Time{}, false, err
	}
	if !at.Valid {
		return time.Time{}, false, nil
	}
	return store.Parse(at.String), true, nil
}

// SetGroupedAt implements RuleStore: plain set, the one attempt counts even when it fails.
func (s SQL) SetGroupedAt(ctx context.Context, t time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE owner_profile SET egress_grouped_at = ?`, store.Format(t))
	return err
}

// Allowances implements RuleStore.
func (s SQL) Allowances(ctx context.Context) ([]Allowance, error) {
	q, err := s.DB.QueryContext(ctx, `SELECT host, port, since, until FROM egress_allowances`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = q.Close() }()
	var out []Allowance
	for q.Next() {
		var a Allowance
		var since, until string
		if err := q.Scan(&a.Host, &a.Port, &since, &until); err != nil {
			return nil, err
		}
		a.Since, a.Until = store.Parse(since), store.Parse(until)
		out = append(out, a)
	}
	return out, q.Err()
}

// PutAllowance implements RuleStore.
func (s SQL) PutAllowance(ctx context.Context, a Allowance) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO egress_allowances (host, port, since, until) VALUES (?, ?, ?, ?)
		ON CONFLICT (host, port) DO UPDATE SET since = excluded.since, until = excluded.until`,
		a.Host, a.Port, store.Format(a.Since), store.Format(a.Until))
	return err
}

// EndAllowance implements RuleStore.
func (s SQL) EndAllowance(ctx context.Context, host string, port int, t time.Time) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE egress_allowances SET until = ? WHERE host = ? AND port = ?`,
		store.Format(t), host, port)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: allowance %s", ErrNotFound, ruleName(host, port))
	}
	return nil
}

// PruneAllowances implements RuleStore. The stored format sorts as text.
func (s SQL) PruneAllowances(ctx context.Context, before time.Time) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM egress_allowances WHERE until < ?`, store.Format(before))
	return err
}

var _ HostStore = SQL{}

// Hosts implements HostStore.
func (s SQL) Hosts(ctx context.Context) ([]HostRow, error) {
	q, err := s.DB.QueryContext(ctx, `SELECT host, description, asked_at FROM egress_hosts`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = q.Close() }()
	var out []HostRow
	for q.Next() {
		var r HostRow
		var asked string
		if err := q.Scan(&r.Host, &r.Description, &asked); err != nil {
			return nil, err
		}
		r.AskedAt = store.Parse(asked)
		out = append(out, r)
	}
	return out, q.Err()
}

// PutHosts implements HostStore: one transaction, a host stored again replaces its description.
func (s SQL) PutHosts(ctx context.Context, rows []HostRow) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range rows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO egress_hosts (host, description, asked_at) VALUES (?, ?, ?)
			ON CONFLICT (host) DO UPDATE SET description = excluded.description, asked_at = excluded.asked_at`,
			r.Host, r.Description, store.Format(r.AskedAt)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PruneHosts implements HostStore.
func (s SQL) PruneHosts(ctx context.Context, before time.Time, keep []string) (int64, error) {
	if keep == nil {
		keep = []string{}
	}
	kept, err := json.Marshal(keep)
	if err != nil {
		return 0, err
	}
	res, err := s.DB.ExecContext(ctx, `DELETE FROM egress_hosts WHERE asked_at < ?
		AND host NOT IN (SELECT pattern FROM egress_rules)
		AND host NOT IN (SELECT host FROM egress_log)
		AND host NOT IN (SELECT value FROM json_each(?))`, store.Format(before), string(kept))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// LogSince implements RuleStore, newest first.
func (s SQL) LogSince(ctx context.Context, day string) ([]LogRow, error) {
	return s.rows(ctx, day)
}
