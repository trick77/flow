// Package signals holds the signals: the findings an outside system pushes in (Radar today), one unattended
// session per affected repository, followed from its first prompt to its release and deploy.
package signals

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/runs"
	"github.com/trick77/flow/internal/store"
)

// ErrNotFound means no such signal.
var ErrNotFound = errors.New("signals: not found")

// A target's status. Pending and running are open; unmatched is a target no project holds, which never gets a
// session.
const (
	StatusPending    = runs.StatusPending
	StatusRunning    = runs.StatusRunning
	StatusChanged    = runs.StatusChanged
	StatusNothing    = runs.StatusNothing
	StatusUnreported = runs.StatusUnreported
	StatusFailed     = runs.StatusFailed
	StatusUnmatched  = "unmatched"
)

// What an agent reports of its run.
const (
	OutcomeChanged = runs.OutcomeChanged
	OutcomeNothing = runs.OutcomeNothing
)

// Which signals List answers.
const (
	// FilterOpen: what runs or needs the owner (attention).
	FilterOpen = "open"
	// FilterDone: the rest.
	FilterDone = "done"
	// FilterAll: both.
	FilterAll = "all"
)

// SQL is the signals' store on Flow's database.
type SQL struct{ DB *sql.DB }

// querier is what *sql.DB and *sql.Tx share.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func notFound(err error, what string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrNotFound, what)
	}
	return err
}

// changed reports whether a statement changed a row.
func changed(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func collect[T any](rows *sql.Rows, err error, scan func(interface{ Scan(...any) error }) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

const settingsCols = `enabled, token_hash, token_prefix, mcp_server_id, last_delivery_at`

func scanSettings(sc interface{ Scan(...any) error }) (Settings, error) {
	var st Settings
	var server, last sql.NullString
	err := sc.Scan(&st.Enabled, &st.TokenHash, &st.TokenPrefix, &server, &last)
	if server.Valid {
		st.MCPServerID = &server.String
	}
	st.LastDeliveryAt = store.ParseNull(last)
	return st, err
}

// Settings reads the inbound's one row.
func (s SQL) Settings(ctx context.Context) (Settings, error) {
	st, err := scanSettings(s.DB.QueryRowContext(ctx, `SELECT `+settingsCols+` FROM signal_settings WHERE id = 1`))
	return st, notFound(err, "settings")
}

// SaveSettings writes the named fields of the one settings row in a transaction: the inbound's switch, the MCP
// server ("" clears the choice) and the listed projects' switches. A field that is nil is not written at all, so an
// update naming one field leaves every other as it stands, whatever changed meanwhile.
func (s SQL) SaveSettings(ctx context.Context, enabled *bool, mcpServerID *string, projects []ProjectSwitch) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if enabled != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE signal_settings SET enabled = ? WHERE id = 1`, *enabled); err != nil {
			return err
		}
	}
	if mcpServerID != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE signal_settings SET mcp_server_id = ? WHERE id = 1`,
			sql.NullString{String: *mcpServerID, Valid: *mcpServerID != ""}); err != nil {
			return err
		}
	}
	for _, p := range projects {
		if err := setShip(ctx, tx, p.ProjectID, p.Ship); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetShip is a project's release and deploy switch, made for a project with no row yet.
func (s SQL) SetShip(ctx context.Context, projectID string, ship bool) error {
	return setShip(ctx, s.DB, projectID, ship)
}

func setShip(ctx context.Context, q querier, projectID string, ship bool) error {
	_, err := q.ExecContext(ctx, `INSERT INTO signal_projects (project_id, ship) VALUES (?, ?)
		ON CONFLICT (project_id) DO UPDATE SET ship = excluded.ship`, projectID, ship)
	return err
}

// SetToken replaces the pusher's bearer token at once: only its sha256 hash and its first characters are kept.
func (s SQL) SetToken(ctx context.Context, hash, prefix string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE signal_settings SET token_hash = ?, token_prefix = ? WHERE id = 1`,
		hash, prefix)
	return err
}

// Switches are the stored release and deploy switches by project id; a project without a row is missing and runs
// without release and deploy.
func (s SQL) Switches(ctx context.Context) (map[string]bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT project_id, ship FROM signal_projects`)
	out, err := collect(rows, err, func(sc interface{ Scan(...any) error }) (ProjectSwitch, error) {
		var p ProjectSwitch
		return p, sc.Scan(&p.ProjectID, &p.Ship)
	})
	byID := make(map[string]bool, len(out))
	for _, p := range out {
		byID[p.ProjectID] = p.Ship
	}
	return byID, err
}

// Switch is one project's release and deploy switch (false for none stored).
func (s SQL) Switch(ctx context.Context, projectID string) (bool, error) {
	var ship bool
	err := s.DB.QueryRowContext(ctx, `SELECT ship FROM signal_projects WHERE project_id = ?`, projectID).Scan(&ship)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return ship, err
}

const targetCols = `t.id, t.repo, t.project_id, t.project_name, t.session_id, t.status, t.ship, t.reported_outcome,
	t.summary, t.error, t.created_at, t.started_at, t.finished_at, t.deployed_at, t.waited_at, t.duration_ms,
	t.cost_usd, t.acknowledged_at, t.archive_pending, t.archive_tries`

func scanTarget(sc interface{ Scan(...any) error }) (Target, error) {
	var t Target
	var project, session, created, started, finished, deployed, waited, acked sql.NullString
	var duration sql.NullInt64
	var cost sql.NullFloat64
	err := sc.Scan(&t.ID, &t.Repo, &project, &t.ProjectName, &session, &t.Status, &t.Ship, &t.ReportedOutcome,
		&t.Summary, &t.Error, &created, &started, &finished, &deployed, &waited, &duration, &cost, &acked,
		&t.ArchivePending, &t.ArchiveTries)
	if project.Valid {
		t.ProjectID = &project.String
	}
	if session.Valid {
		t.SessionID = &session.String
	}
	t.CreatedAt = store.Parse(created.String)
	t.StartedAt = store.ParseNull(started)
	t.FinishedAt = store.ParseNull(finished)
	t.DeployedAt = store.ParseNull(deployed)
	t.WaitedAt = store.ParseNull(waited)
	t.AcknowledgedAt = store.ParseNull(acked)
	if duration.Valid {
		t.DurationMs = &duration.Int64
	}
	if cost.Valid {
		t.CostUSD = &cost.Float64
	}
	return t, err
}

// attention is what counts on Signals until the owner acknowledges it: a target that failed, ended without a
// report or found no project, and a changed one whose project may not release and deploy (the owner's to take
// further).
const attention = `t.acknowledged_at IS NULL AND (t.status IN ('failed','unreported','unmatched')
	OR (t.status = 'changed' AND t.ship = 0))`

// Targets lists the signals as the page shows them, newest first: filter FilterOpen (what runs or needs the
// owner), FilterDone (the rest) or FilterAll. An unknown filter is invalid_request (field filter).
func (s SQL) Targets(ctx context.Context, filter string) ([]Target, error) {
	where := ""
	open := `t.status IN ('pending','running') OR ` + attention
	switch filter {
	case "", FilterAll:
	case FilterOpen:
		where = ` WHERE (` + open + `)`
	case FilterDone:
		where = ` WHERE NOT (` + open + `)`
	default:
		return nil, apitypes.Invalid("filter")
	}
	// The query as one value at the call: the filter only chooses among fixed clauses (G202's shape otherwise), and
	// every value anywhere in it is a parameter.
	q := `SELECT ` + targetCols + ` FROM signal_targets t` + where +
		` ORDER BY t.created_at DESC, t.rowid DESC`
	rows, err := s.DB.QueryContext(ctx, q)
	return collect(rows, err, scanTarget)
}

// Target is one signal; ErrNotFound for none.
func (s SQL) Target(ctx context.Context, id string) (Target, error) {
	t, err := scanTarget(s.DB.QueryRowContext(ctx, `SELECT `+targetCols+` FROM signal_targets t WHERE t.id = ?`, id))
	return t, notFound(err, "signal "+id)
}

// TargetBySession is the signal the session was started for.
func (s SQL) TargetBySession(ctx context.Context, sessionID string) (Target, error) {
	t, err := scanTarget(s.DB.QueryRowContext(ctx, `SELECT `+targetCols+` FROM signal_targets t
		WHERE t.session_id = ? ORDER BY t.rowid DESC LIMIT 1`, sessionID))
	return t, notFound(err, "signal of session "+sessionID)
}

// PendingTargets lists the targets that wait for their session, oldest push first, without those of a repository
// that still runs one (their follow-up starts when that one ended).
func (s SQL) PendingTargets(ctx context.Context, limit int) ([]Target, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+targetCols+` FROM signal_targets t WHERE t.status = 'pending'
		AND NOT EXISTS (SELECT 1 FROM signal_targets r WHERE r.status = 'running' AND r.repo = t.repo COLLATE NOCASE)
		ORDER BY t.created_at, t.rowid LIMIT ?`, limit)
	return collect(rows, err, scanTarget)
}

// AnyPending reports whether a target waits for its session, whether a target of its repository still runs or not.
func (s SQL) AnyPending(ctx context.Context) (bool, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM signal_targets WHERE status = 'pending'`).Scan(&n)
	return n > 0, err
}

// RunningTargets lists the targets whose session runs.
func (s SQL) RunningTargets(ctx context.Context) ([]Target, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+targetCols+` FROM signal_targets t WHERE t.status = 'running'
		ORDER BY t.created_at, t.rowid`)
	return collect(rows, err, scanTarget)
}

// TakePrompt settles which findings the prompt of a pending target's session holds, before that session is made, and
// answers them: the first fit(all) of those the target holds now, or, once settled, the same ones again (a start cut
// off and run again, whose session may have its prompt already).
func (s SQL) TakePrompt(ctx context.Context, id string, fit func([]Finding) int) ([]Finding, error) {
	all, err := s.Findings(ctx, []string{id})
	if err != nil {
		return nil, err
	}
	list := all[id]
	if slices.ContainsFunc(list, func(f Finding) bool { return f.InPrompt }) {
		return slices.DeleteFunc(list, func(f Finding) bool { return !f.InPrompt }), nil
	}
	list = list[:fit(list)]
	ids := make([]string, 0, len(list))
	for i := range list {
		list[i].InPrompt = true
		ids = append(ids, list[i].ID)
	}
	in, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	_, err = s.DB.ExecContext(ctx, `UPDATE signal_findings SET in_prompt = 1
		WHERE id IN (SELECT value FROM json_each(?))`, string(in))
	return list, err
}

// StartTarget makes a pending target running with its session and the switch it starts under; it reports whether it
// did (false: not pending any more). The findings its prompt does not hold move to a follow-up (splitLate).
func (s SQL) StartTarget(ctx context.Context, id, sessionID string, ship bool, at time.Time) (
	followUp string, ok bool, err error) {
	// A write transaction holds the database's write lock from BEGIN (store.Open): a push cannot land between the
	// move and the start, and so none of its findings is left on a target whose prompt missed it.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = tx.Rollback() }()
	ok, err = changed(tx.ExecContext(ctx, `UPDATE signal_targets SET status = 'running', session_id = ?, ship = ?,
		started_at = ? WHERE id = ? AND status = 'pending'`, sessionID, ship, store.Format(at), id))
	if err != nil || !ok {
		return "", false, err
	}
	if followUp, err = splitLate(ctx, tx, id, at); err != nil {
		return "", false, err
	}
	return followUp, true, tx.Commit()
}

// splitLate moves the findings of a target that its session's prompt does not hold (their push arrived later) to a
// fresh pending target of the same repository and project, to run of its own later: its id, "" when there are none.
// It runs in the transaction that takes the target off pending, so the repository has no other pending one.
func splitLate(ctx context.Context, tx *sql.Tx, id string, at time.Time) (followUp string, err error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM signal_findings WHERE target_id = ? AND in_prompt = 0`,
		id).Scan(&n); err != nil || n == 0 {
		return "", err
	}
	followUp = store.NewID()
	if _, err := tx.ExecContext(ctx, `INSERT INTO signal_targets (id, repo, project_id, project_name, status,
		created_at) SELECT ?, repo, project_id, project_name, 'pending', ? FROM signal_targets WHERE id = ?`, followUp,
		store.Format(at), id); err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `UPDATE signal_findings SET target_id = ? WHERE target_id = ? AND in_prompt = 0`,
		followUp, id)
	return followUp, err
}

// TargetWaited records that a running target's session was seen waiting for the owner at at (waited_at).
func (s SQL) TargetWaited(ctx context.Context, id string, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE signal_targets SET waited_at = ? WHERE id = ? AND status = 'running'`,
		store.Format(at), id)
	return err
}

// FailTarget fails a target that got no session, with an error code; it reports whether it did.
func (s SQL) FailTarget(ctx context.Context, id, code string, at time.Time) (bool, error) {
	return changed(s.DB.ExecContext(ctx, `UPDATE signal_targets SET status = 'failed', error = ?, finished_at = ?
		WHERE id = ? AND status = 'pending'`, code, store.Format(at), id))
}

// Report stores what the agent of the target's session reports of its run (an Outcome* constant and one sentence)
// on the open target; a later report replaces it. ErrNotFound for no such target and for one that ended.
func (s SQL) Report(ctx context.Context, id, outcome, summary string) error {
	ok, err := changed(s.DB.ExecContext(ctx, `UPDATE signal_targets SET reported_outcome = ?, summary = ?
		WHERE id = ? AND status IN ('pending','running')`, outcome, summary, id))
	if err == nil && !ok {
		return fmt.Errorf("%w: open signal %s", ErrNotFound, id)
	}
	return err
}

// Deployed records the deploy Flow saw of a session's running target, the first one only (deployed_at); the id of
// the target it landed on, "" when the session has none running.
func (s SQL) Deployed(ctx context.Context, sessionID string, at time.Time) (string, error) {
	var id string
	err := s.DB.QueryRowContext(ctx, `UPDATE signal_targets SET deployed_at = coalesce(deployed_at, ?)
		WHERE session_id = ? AND status = 'running' RETURNING id`, store.Format(at), sessionID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, notFound(err, "signal of session "+sessionID)
}

// Final is how an open target ended.
type Final = runs.Final

// Finalize ends an open target, once: it reports whether it did, false for a target that already ended. A nothing
// target's session is then to be archived (NothingToArchive). A pending target is one whose session (SessionID)
// ended before StartTarget made it running: it gets that session, and At as its start, so it reads as a target that
// had a session, and the findings its prompt does not hold move to a follow-up, whose id it answers ("" for none).
func (s SQL) Finalize(ctx context.Context, id string, f Final) (followUp string, ok bool, err error) {
	switch f.Status {
	case StatusChanged, StatusNothing, StatusUnreported, StatusFailed:
	default:
		return "", false, fmt.Errorf("signals: %q is no final status", f.Status)
	}
	var cost sql.NullFloat64
	if f.CostUSD != nil {
		cost = sql.NullFloat64{Float64: *f.CostUSD, Valid: true}
	}
	if f.SessionID == "" {
		ok, err = changed(s.DB.ExecContext(ctx, `UPDATE signal_targets SET status = ?, error = ?, finished_at = ?,
			duration_ms = ?, cost_usd = ?, archive_pending = ? WHERE id = ? AND status = 'running'`,
			f.Status, f.Error, store.Format(f.At), f.DurationMs, cost, f.Status == StatusNothing, id))
		return "", ok, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = tx.Rollback() }()
	ok, err = changed(tx.ExecContext(ctx, `UPDATE signal_targets SET status = ?, error = ?, finished_at = ?,
		duration_ms = ?, cost_usd = ?, archive_pending = ?, session_id = coalesce(session_id, ?),
		started_at = coalesce(started_at, ?) WHERE id = ? AND status IN ('pending','running')`,
		f.Status, f.Error, store.Format(f.At), f.DurationMs, cost, f.Status == StatusNothing, f.SessionID,
		store.Format(f.At), id))
	if err != nil || !ok {
		return "", false, err
	}
	if followUp, err = splitLate(ctx, tx, id, f.At); err != nil {
		return "", false, err
	}
	return followUp, true, tx.Commit()
}

// NothingToArchive lists the nothing targets whose session is still to be archived. One leaves the list by
// ArchiveDone or FlipChanged, so a session the owner brings back later is not archived again.
func (s SQL) NothingToArchive(ctx context.Context) ([]Target, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+targetCols+` FROM signal_targets t
		WHERE t.archive_pending = 1 AND t.session_id IS NOT NULL`)
	return collect(rows, err, scanTarget)
}

// ArchiveDone marks a nothing target's session archived.
func (s SQL) ArchiveDone(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE signal_targets SET archive_pending = 0 WHERE id = ?`, id)
	return err
}

// IncArchiveTries counts a failed attempt to archive a target's session: the attempts so far.
func (s SQL) IncArchiveTries(ctx context.Context, id string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `UPDATE signal_targets SET archive_tries = archive_tries + 1 WHERE id = ?
		RETURNING archive_tries`, id).Scan(&n)
	return n, notFound(err, "signal "+id)
}

// Flip turns a nothing target into what its work left behind: StatusChanged, or StatusFailed with code when the
// project's standing word asked for a deploy that never came. It ends the archiving and reports whether it did.
func (s SQL) Flip(ctx context.Context, id, status, code string) (bool, error) {
	switch status {
	case StatusChanged, StatusFailed:
	default:
		return false, fmt.Errorf("signals: %q is no flip status", status)
	}
	return changed(s.DB.ExecContext(ctx, `UPDATE signal_targets SET status = ?, error = ?, archive_pending = 0
		WHERE id = ? AND status = 'nothing'`, status, code, id))
}

// Acknowledge marks one signal as seen by the owner. ErrNotFound for none.
func (s SQL) Acknowledge(ctx context.Context, id string, at time.Time) error {
	ok, err := changed(s.DB.ExecContext(ctx, `UPDATE signal_targets SET acknowledged_at = ? WHERE id = ?`,
		store.Format(at), id))
	if err == nil && !ok {
		return fmt.Errorf("%w: signal %s", ErrNotFound, id)
	}
	return err
}

const findingCols = `f.id, f.delivery_id, f.target_id, f.repo, f.image, f.product_id, f.vuln_id, f.level,
	f.triggers, f.ecosystem, f.package, f.version, f.fixed_in, f.running, f.url, f.in_prompt`

func scanFinding(sc interface{ Scan(...any) error }) (Finding, error) {
	var f Finding
	var triggers string
	err := sc.Scan(&f.ID, &f.DeliveryID, &f.TargetID, &f.Repo, &f.Image, &f.ProductID, &f.VulnID, &f.Level,
		&triggers, &f.Ecosystem, &f.Package, &f.Version, &f.FixedIn, &f.Running, &f.URL, &f.InPrompt)
	if err := json.Unmarshal([]byte(triggers), &f.Triggers); err != nil {
		f.Triggers = []string{}
	}
	return f, err
}

// Findings are the findings of the targets, by target id, in the order they were stored.
func (s SQL) Findings(ctx context.Context, targetIDs []string) (map[string][]Finding, error) {
	out := make(map[string][]Finding, len(targetIDs))
	if len(targetIDs) == 0 {
		return out, nil
	}
	// The ids as one JSON array parameter: the statement keeps its shape and every id is a value in it, never SQL.
	ids, err := json.Marshal(targetIDs)
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+findingCols+` FROM signal_findings f
		WHERE f.target_id IN (SELECT value FROM json_each(?)) ORDER BY f.rowid`, string(ids))
	list, err := collect(rows, err, scanFinding)
	for _, f := range list {
		out[f.TargetID] = append(out[f.TargetID], f)
	}
	return out, err
}

// Texts are Radar's explanations of the vulnerabilities among a target's findings, one per vulnerability.
func (s SQL) Texts(ctx context.Context, targetID string) ([]Text, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT x.vuln_id, x.plain, x.written_at, x.received_at FROM signal_texts x
		WHERE x.vuln_id IN (SELECT f.vuln_id FROM signal_findings f WHERE f.target_id = ?) ORDER BY x.vuln_id`,
		targetID)
	return collect(rows, err, scanText)
}

func scanText(sc interface{ Scan(...any) error }) (Text, error) {
	var x Text
	var written, received string
	err := sc.Scan(&x.VulnID, &x.Plain, &written, &received)
	x.WrittenAt, x.ReceivedAt = store.Parse(written), store.Parse(received)
	return x, err
}

// Deliveries are the pushes a target's findings came with, oldest first.
func (s SQL) Deliveries(ctx context.Context, targetID string) ([]Delivery, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT d.id, d.idempotency_key, d.received_at, d.payload
		FROM signal_deliveries d WHERE d.id IN (SELECT f.delivery_id FROM signal_findings f WHERE f.target_id = ?)
		ORDER BY d.received_at, d.rowid`, targetID)
	return collect(rows, err, scanDelivery)
}

func scanDelivery(sc interface{ Scan(...any) error }) (Delivery, error) {
	var d Delivery
	var at string
	err := sc.Scan(&d.ID, &d.IdempotencyKey, &at, &d.Payload)
	d.ReceivedAt = store.Parse(at)
	return d, err
}

// IngestGroup is one repository's share of a push.
type IngestGroup struct {
	Repo     string
	Findings []Finding
}

// IngestResult is what one Ingest stored.
type IngestResult struct {
	// Stored: the delivery was new. False: its key was seen before, and nothing was stored or changed.
	Stored bool
	// NewUnmatched are the targets made for a repository no project holds (finished at once, no session).
	NewUnmatched []Target
	// Touched is every target the push reached: the ones its findings joined, the ones made for it and the ones that
	// name a vulnerability it explains.
	Touched []string
}

// Ingest stores one push in a single transaction: the delivery (a key Flow has seen stores nothing and changes
// nothing), the targets its findings fold into and the findings themselves, the explanations, then the time of the
// last delivery. lookup resolves a repository to the project that holds it (projects.Store.ByRepoFullName), asked of
// a repository with no pending target of its own; ok false makes an unmatched target.
func (s SQL) Ingest(ctx context.Context, key string, raw []byte, at time.Time, groups []IngestGroup, texts []Text,
	lookup func(ctx context.Context, fullName string) (projectID, projectName string, ok bool, err error)) (
	IngestResult, error) {
	var out IngestResult
	// A write transaction holds the database's write lock from BEGIN (store.Open), so the look below and the
	// inserts cannot be interleaved by another push or by the worker's pass.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	deliveryID := store.NewID()
	ok, err := changed(tx.ExecContext(ctx, `INSERT INTO signal_deliveries (id, idempotency_key, received_at, payload)
		VALUES (?, ?, ?, ?) ON CONFLICT (idempotency_key) DO NOTHING`, deliveryID, key, store.Format(at), string(raw)))
	if err != nil || !ok {
		return out, err
	}
	out.Stored = true
	for _, g := range groups {
		t, err := ingestTarget(ctx, tx, g.Repo, at, lookup)
		if err != nil {
			return out, err
		}
		if t.Status == StatusUnmatched {
			out.NewUnmatched = append(out.NewUnmatched, t)
		}
		out.Touched = append(out.Touched, t.ID)
		for _, f := range g.Findings {
			if f.Triggers == nil {
				f.Triggers = []string{}
			}
			triggers, err := json.Marshal(f.Triggers)
			if err != nil {
				return out, err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO signal_findings (id, delivery_id, target_id, repo, image,
				product_id, vuln_id, level, triggers, ecosystem, package, version, fixed_in, running, url)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, store.NewID(), deliveryID, t.ID, f.Repo,
				f.Image, f.ProductID, f.VulnID, f.Level, string(triggers), f.Ecosystem, f.Package, f.Version,
				f.FixedIn, f.Running, f.URL); err != nil {
				return out, err
			}
		}
	}
	for _, x := range texts {
		ids, err := ingestText(ctx, tx, x, at)
		if err != nil {
			return out, err
		}
		for _, id := range ids {
			if !slices.Contains(out.Touched, id) {
				out.Touched = append(out.Touched, id)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE signal_settings SET last_delivery_at = ? WHERE id = 1`,
		store.Format(at)); err != nil {
		return out, err
	}
	return out, tx.Commit()
}

// ingestText keeps an explanation unless a newer one is there (a retried delivery can arrive after its successor):
// the ids of the targets that show it, none when nothing changed.
func ingestText(ctx context.Context, tx *sql.Tx, x Text, at time.Time) ([]string, error) {
	ok, err := changed(tx.ExecContext(ctx, `INSERT INTO signal_texts (vuln_id, plain, written_at, received_at)
		VALUES (?, ?, ?, ?) ON CONFLICT (vuln_id) DO UPDATE SET plain = excluded.plain,
			written_at = excluded.written_at, received_at = excluded.received_at
		WHERE excluded.written_at >= signal_texts.written_at`, x.VulnID, x.Plain, store.Format(x.WrittenAt),
		store.Format(at)))
	if err != nil || !ok {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT target_id FROM signal_findings WHERE vuln_id = ?`, x.VulnID)
	return collect(rows, err, scanID)
}

func scanID(sc interface{ Scan(...any) error }) (string, error) {
	var id string
	err := sc.Scan(&id)
	return id, err
}

// ingestTarget is the target a repository's findings fold into: the one already waiting for its session, else a
// new one, unmatched when no project holds the repository. A repository that still runs a target gets a waiting
// follow-up of its own, which starts when that one ended.
func ingestTarget(ctx context.Context, tx *sql.Tx, repo string, at time.Time,
	lookup func(ctx context.Context, fullName string) (string, string, bool, error)) (Target, error) {
	t, err := scanTarget(tx.QueryRowContext(ctx, `SELECT `+targetCols+` FROM signal_targets t
		WHERE t.status = 'pending' AND t.repo = ? COLLATE NOCASE ORDER BY t.rowid LIMIT 1`, repo))
	switch {
	case err == nil:
		return t, nil
	case !errors.Is(err, sql.ErrNoRows):
		return Target{}, err
	}
	t = Target{ID: store.NewID(), Repo: repo, Status: StatusPending, CreatedAt: at}
	projectID, projectName, ok, err := lookup(ctx, repo)
	if err != nil {
		return Target{}, err
	}
	if !ok {
		t.Status, t.FinishedAt = StatusUnmatched, &at
	} else {
		t.ProjectID, t.ProjectName = &projectID, projectName
	}
	var project sql.NullString
	if t.ProjectID != nil {
		project = sql.NullString{String: *t.ProjectID, Valid: true}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO signal_targets (id, repo, project_id, project_name, status,
		created_at, finished_at) VALUES (?, ?, ?, ?, ?, ?, ?)`, t.ID, t.Repo, project, t.ProjectName, t.Status,
		store.Format(at), store.Null(t.FinishedAt)); err != nil {
		return Target{}, err
	}
	return t, nil
}

// Prune drops the targets that finished more than keep before now, with their findings and the sessions' marks,
// and the deliveries and explanations older than that with no finding left: the ids of the targets it dropped.
func (s SQL) Prune(ctx context.Context, now time.Time, keep time.Duration) ([]string, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `DELETE FROM signal_targets WHERE finished_at IS NOT NULL AND finished_at < ?
		RETURNING id`, store.Format(now.Add(-keep)))
	ids, err := collect(rows, err, scanID)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM signal_deliveries WHERE received_at < ?
		AND NOT EXISTS (SELECT 1 FROM signal_findings f WHERE f.delivery_id = signal_deliveries.id)`,
		store.Format(now.Add(-keep))); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM signal_texts WHERE received_at < ?
		AND NOT EXISTS (SELECT 1 FROM signal_findings f WHERE f.vuln_id = signal_texts.vuln_id)`,
		store.Format(now.Add(-keep))); err != nil {
		return nil, err
	}
	return ids, tx.Commit()
}
