// Package schedules holds the schedules: sessions the server starts unattended, one per project at each slot, their
// runs, and the reading of the owner's interval text into a cron (interpret.go).
package schedules

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/trick77/flow/internal/runs"
	"github.com/trick77/flow/internal/store"
)

// ErrNotFound means no such schedule, run or target.
var ErrNotFound = errors.New("schedules: not found")

// ErrBusy means Claim found no project of the schedule without an open target: nothing was started.
var ErrBusy = errors.New("schedules: every project still has an open target")

// ErrNotDue means a timed Claim found the schedule disabled or its slot not reached: another claim took the slot,
// or the owner paused it meanwhile.
var ErrNotDue = errors.New("schedules: not due")

// A target's status. Pending and running are open: the project takes no other target of the schedule meanwhile.
const (
	StatusPending    = runs.StatusPending
	StatusRunning    = runs.StatusRunning
	StatusChanged    = runs.StatusChanged
	StatusNothing    = runs.StatusNothing
	StatusUnreported = runs.StatusUnreported
	StatusFailed     = runs.StatusFailed
)

// What an agent reports of its run.
const (
	OutcomeChanged = runs.OutcomeChanged
	OutcomeNothing = runs.OutcomeNothing
)

// Why Flow disabled a schedule.
const (
	ReasonFailures   = "failures"
	ReasonNoProjects = "no_projects"
)

// Where a target stands whose session a later run replaces (Target.Replacement).
const (
	ReplacePending = "pending"
	ReplaceDone    = "done"
)

// Who wrote a schedule's name.
const (
	// SourceOwner: the owner typed it.
	SourceOwner = "owner"
	// SourcePrompt: the prompt's first line (derivedName).
	SourcePrompt = "prompt"
	// SourceHelper: the helper model wrote it from the prompt.
	SourceHelper = "helper"
)

const (
	// KeepRuns is how many runs of a schedule Prune keeps, the newest.
	KeepRuns = 100
	// KeepFor is how long Prune keeps a run.
	KeepFor = 90 * 24 * time.Hour
)

// SQL is the schedules' store on Flow's database.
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

const scheduleCols = `id, name, name_source, prompt, provider, model, effort, claude_auth, mode, interval_text,
	cron_template, cron, time_zone, enabled, disabled_reason, disabled_at, next_run_at, failures, created_at, updated_at`

func scanSchedule(sc interface{ Scan(...any) error }) (Schedule, error) {
	var s Schedule
	var disabled, next sql.NullString
	var created, updated string
	err := sc.Scan(&s.ID, &s.Name, &s.NameSource, &s.Prompt, &s.Provider, &s.Model, &s.Effort, &s.ClaudeAuth, &s.Mode,
		&s.IntervalText, &s.CronTemplate, &s.Cron, &s.TimeZone, &s.Enabled, &s.DisabledReason, &disabled, &next,
		&s.Failures, &created, &updated)
	s.DisabledAt, s.NextRunAt = store.ParseNull(disabled), store.ParseNull(next)
	s.CreatedAt, s.UpdatedAt = store.Parse(created), store.Parse(updated)
	return s, err
}

const targetCols = `t.id, t.run_id, t.schedule_id, t.project_id, t.project_name, t.session_id, t.status,
	t.reported_outcome, t.summary, t.error, t.started_at, t.waited_at, t.finished_at, t.duration_ms, t.cost_usd,
	t.archive_pending, t.archive_tries, t.replacement, t.set_aside, t.left_open, t.acknowledged_at,
	t.spec_request, (SELECT se.id FROM sessions se WHERE se.client_id = t.spec_request AND t.spec_request != '')`

func scanTarget(sc interface{ Scan(...any) error }) (Target, error) {
	var t Target
	var project, session, started, waited, finished, acked, spec sql.NullString
	var duration sql.NullInt64
	var cost sql.NullFloat64
	err := sc.Scan(&t.ID, &t.RunID, &t.ScheduleID, &project, &t.ProjectName, &session, &t.Status, &t.ReportedOutcome,
		&t.Summary, &t.Error, &started, &waited, &finished, &duration, &cost, &t.ArchivePending, &t.ArchiveTries,
		&t.Replacement, &t.SetAside, &t.LeftOpen, &acked, &t.SpecRequest, &spec)
	t.WaitedAt = store.ParseNull(waited)
	if spec.Valid {
		t.SpecSessionID = &spec.String
	}
	if project.Valid {
		t.ProjectID = &project.String
	}
	if session.Valid {
		t.SessionID = &session.String
	}
	if duration.Valid {
		t.DurationMs = &duration.Int64
	}
	if cost.Valid {
		t.CostUSD = &cost.Float64
	}
	t.StartedAt, t.FinishedAt, t.AcknowledgedAt = store.ParseNull(started), store.ParseNull(finished), store.ParseNull(acked)
	return t, err
}

const runCols = `id, schedule_id, slot_at, manual, started_at, finished_at`

func scanRun(sc interface{ Scan(...any) error }) (Run, error) {
	var r Run
	var slot, started string
	var finished sql.NullString
	err := sc.Scan(&r.ID, &r.ScheduleID, &slot, &r.Manual, &started, &finished)
	r.SlotAt, r.StartedAt, r.FinishedAt = store.Parse(slot), store.Parse(started), store.ParseNull(finished)
	return r, err
}

// orNow is t, or the current time for the zero one.
func orNow(t time.Time) time.Time {
	if t.IsZero() {
		return time.Now()
	}
	return t
}

// fillProjects sets ProjectIDs on every schedule of list.
func fillProjects(ctx context.Context, q querier, list []Schedule) error {
	if len(list) == 0 {
		return nil
	}
	at := make(map[string]int, len(list))
	for i := range list {
		at[list[i].ID] = i
		list[i].ProjectIDs = []string{}
	}
	rows, err := q.QueryContext(ctx, `SELECT schedule_id, project_id FROM schedule_projects
		ORDER BY schedule_id, position, project_id`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var sid, pid string
		if err := rows.Scan(&sid, &pid); err != nil {
			return err
		}
		if i, ok := at[sid]; ok {
			list[i].ProjectIDs = append(list[i].ProjectIDs, pid)
		}
	}
	return rows.Err()
}

func setProjects(ctx context.Context, tx *sql.Tx, scheduleID string, projectIDs []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM schedule_projects WHERE schedule_id = ?`, scheduleID); err != nil {
		return err
	}
	for i, pid := range projectIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO schedule_projects (schedule_id, project_id, position)
			VALUES (?, ?, ?)`, scheduleID, pid, i); err != nil {
			return err
		}
	}
	return nil
}

// Create inserts the schedule with its projects, as given: the caller chose the id, Enabled and NextRunAt. CreatedAt
// (zero: now) is both of its times.
func (s SQL) Create(ctx context.Context, sch Schedule) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	at := store.Format(orNow(sch.CreatedAt))
	if sch.Effort == "" {
		sch.Effort = "default"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schedules (id, name, name_source, prompt, provider, model, effort,
		claude_auth, mode, interval_text, cron_template, cron, time_zone, enabled, disabled_reason, disabled_at,
		next_run_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sch.ID, sch.Name, sch.NameSource, sch.Prompt, sch.Provider, sch.Model, sch.Effort, sch.ClaudeAuth, sch.Mode, sch.IntervalText,
		sch.CronTemplate, sch.Cron, sch.TimeZone, sch.Enabled, sch.DisabledReason, store.Null(sch.DisabledAt),
		store.Null(sch.NextRunAt), at, at); err != nil {
		return err
	}
	if err := setProjects(ctx, tx, sch.ID, sch.ProjectIDs); err != nil {
		return err
	}
	return tx.Commit()
}

// Get is one schedule with its projects.
func (s SQL) Get(ctx context.Context, id string) (Schedule, error) {
	sch, err := scanSchedule(s.DB.QueryRowContext(ctx, `SELECT `+scheduleCols+` FROM schedules WHERE id = ?`, id))
	if err != nil {
		return Schedule{}, notFound(err, "schedule "+id)
	}
	list := []Schedule{sch}
	if err := fillProjects(ctx, s.DB, list); err != nil {
		return Schedule{}, err
	}
	return list[0], nil
}

// List is every schedule with its projects, oldest first.
func (s SQL) List(ctx context.Context) ([]Schedule, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+scheduleCols+` FROM schedules ORDER BY created_at, id`)
	list, err := collect(rows, err, scanSchedule)
	if err != nil {
		return nil, err
	}
	return list, fillProjects(ctx, s.DB, list)
}

// Count is the number of schedules.
func (s SQL) Count(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM schedules`).Scan(&n)
	return n, err
}

// SaveEdit writes what the owner edits: prompt, the session settings, the interval with its template, cron and
// time zone, and, when ProjectIDs is not nil, the projects. UpdatedAt (zero: now) is the edit's time. Never enabled,
// its reason or failures: the copy the edit started from may be older than a disable by the worker. The name and who
// wrote it are written only for an edit that changes them (named): the copy's may be the prompt's first line the
// helper has replaced meanwhile (HelperName), and written back that name would be lost. The slot is
// written only with a new interval (newSlot): NextRunAt is then the next slot of the cron being saved, taken only
// while the row is enabled, as the row says and not the copy. Any other edit leaves next_run_at to the row: the
// copy's may be the slot the worker claimed meanwhile, and written back that slot would run twice.
func (s SQL) SaveEdit(ctx context.Context, sch Schedule, named, newSlot bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	q := `UPDATE schedules SET prompt = ?, provider = ?, model = ?, effort = ?,
		claude_auth = ?, mode = ?, interval_text = ?, cron_template = ?, cron = ?, time_zone = ?, updated_at = ?`
	args := []any{sch.Prompt, sch.Provider, sch.Model, sch.Effort, sch.ClaudeAuth, sch.Mode, sch.IntervalText,
		sch.CronTemplate, sch.Cron, sch.TimeZone, store.Format(orNow(sch.UpdatedAt))}
	if named {
		q, args = q+`, name = ?, name_source = ?`, append(args, sch.Name, sch.NameSource)
	}
	if newSlot {
		q, args = q+`, next_run_at = CASE WHEN enabled = 1 THEN ? ELSE NULL END`, append(args, store.Null(sch.NextRunAt))
	}
	// Only constant fragments are joined; every value is a parameter.
	ok, err := changed(tx.ExecContext(ctx, q+` WHERE id = ?`, append(args, sch.ID)...)) //nolint:gosec // see above
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: schedule %s", ErrNotFound, sch.ID)
	}
	if sch.ProjectIDs != nil {
		if err := setProjects(ctx, tx, sch.ID, sch.ProjectIDs); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetEnabled is the owner's switch. On: next becomes the next slot, and the reason and the failures of an earlier
// disable are cleared. Off: no next slot; a schedule already disabled keeps its reason and time.
func (s SQL) SetEnabled(ctx context.Context, id string, enabled bool, next *time.Time, at time.Time) error {
	q := `UPDATE schedules SET enabled = 1, disabled_reason = '', disabled_at = NULL, failures = 0, next_run_at = ?,
		updated_at = ? WHERE id = ?`
	args := []any{store.Null(next), store.Format(at), id}
	if !enabled {
		q = `UPDATE schedules SET enabled = 0, disabled_reason = '', disabled_at = ?, next_run_at = NULL, updated_at = ?
			WHERE id = ? AND enabled = 1`
		args = []any{store.Format(at), store.Format(at), id}
	}
	ok, err := changed(s.DB.ExecContext(ctx, q, args...))
	if err != nil || ok {
		return err
	}
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM schedules WHERE id = ?`, id).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%w: schedule %s", ErrNotFound, id)
	}
	return nil
}

// bumped sets updated_at in a statement of Flow's own (a disable, a claimed slot) that changes what the API shows of
// the schedule's row: to the time given (store.Format), and at least a millisecond past what it was. The page drops
// the answer to the owner's own request when it is older than what the stream showed (updatedAt), so a change made
// after that answer was read must be newer than it, whatever the two clocks read: an edit under way may have taken
// its time after this statement's caller took its own.
const bumped = `updated_at = max(?, strftime('%Y-%m-%dT%H:%M:%fZ', updated_at, '+0.001 seconds'))`

// HelperName stores the name the helper model wrote for prompt, only while the row still waits for it: its name is
// the prompt's first line (SourcePrompt) and its prompt the one the name was written for. An owner's name, an edited
// prompt or a helper's name that landed first keeps what it has. It reports whether it did.
func (s SQL) HelperName(ctx context.Context, id, name, prompt string, at time.Time) (bool, error) {
	return changed(s.DB.ExecContext(ctx, `UPDATE schedules SET name = ?, name_source = ?, `+bumped+`
		WHERE id = ? AND name_source = ? AND prompt = ?`, name, SourceHelper, store.Format(at), id, SourcePrompt, prompt))
}

// Disable is Flow switching a schedule off for reason (a Reason* constant), only while it is enabled: a statement of
// its own, so no edit under way can write over it. It reports whether it did.
func (s SQL) Disable(ctx context.Context, id, reason string, at time.Time) (bool, error) {
	return disable(ctx, s.DB, id, reason, at)
}

func disable(ctx context.Context, q querier, id, reason string, at time.Time) (bool, error) {
	return changed(q.ExecContext(ctx, `UPDATE schedules SET enabled = 0, disabled_reason = ?, disabled_at = ?,
		next_run_at = NULL, `+bumped+` WHERE id = ? AND enabled = 1`, reason, store.Format(at), store.Format(at), id))
}

// DisableProjectless disables every enabled schedule left without a project (ReasonNoProjects): the ids it disabled.
func (s SQL) DisableProjectless(ctx context.Context, at time.Time) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `UPDATE schedules SET enabled = 0, disabled_reason = ?, disabled_at = ?,
		next_run_at = NULL, `+bumped+`
		WHERE enabled = 1 AND NOT EXISTS (SELECT 1 FROM schedule_projects sp WHERE sp.schedule_id = schedules.id)
		RETURNING id`, ReasonNoProjects, store.Format(at), store.Format(at))
	return collect(rows, err, func(sc interface{ Scan(...any) error }) (string, error) {
		var id string
		return id, sc.Scan(&id)
	})
}

// Delete removes the schedule with its runs and targets. Its sessions stay.
func (s SQL) Delete(ctx context.Context, id string) error {
	ok, err := changed(s.DB.ExecContext(ctx, `DELETE FROM schedules WHERE id = ?`, id))
	if err == nil && !ok {
		return fmt.Errorf("%w: schedule %s", ErrNotFound, id)
	}
	return err
}

// Due lists the enabled schedules whose slot is at or before now, earliest slot first.
func (s SQL) Due(ctx context.Context, now time.Time, limit int) ([]Schedule, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+scheduleCols+` FROM schedules
		WHERE enabled = 1 AND next_run_at <= ? ORDER BY next_run_at, id LIMIT ?`, store.Format(now), limit)
	list, err := collect(rows, err, scanSchedule)
	if err != nil {
		return nil, err
	}
	return list, fillProjects(ctx, s.DB, list)
}

// Claim starts a run of the schedule in one transaction: the run and a pending target for every project of the
// schedule without an open target. A project still open from an earlier run is left out.
//
// A timed claim (manual false) takes the slot: it needs the schedule enabled with its slot at or before now
// (ErrNotDue otherwise, so of two claims of a slot one wins) and moves next_run_at to next (nil: no run left). A
// manual one leaves next_run_at alone and takes a disabled schedule too.
//
// ErrBusy when no project is free: no run is stored, and a timed claim has moved next_run_at all the same.
func (s SQL) Claim(ctx context.Context, scheduleID string, now time.Time, next *time.Time, slotAt time.Time,
	manual bool) (Run, error) {
	// A write transaction holds the database's write lock from BEGIN (store.Open), so claims run one after another.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, err
	}
	defer func() { _ = tx.Rollback() }()
	var enabled bool
	if err := tx.QueryRowContext(ctx, `SELECT enabled FROM schedules WHERE id = ?`, scheduleID).Scan(&enabled); err != nil {
		return Run{}, notFound(err, "schedule "+scheduleID)
	}
	if !manual {
		ok, err := changed(tx.ExecContext(ctx, `UPDATE schedules SET next_run_at = ?, `+bumped+`
			WHERE id = ? AND enabled = 1 AND next_run_at <= ?`, store.Null(next), store.Format(now), scheduleID,
			store.Format(now)))
		if err != nil {
			return Run{}, err
		}
		if !ok {
			return Run{}, fmt.Errorf("%w: schedule %s", ErrNotDue, scheduleID)
		}
	}
	type project struct{ id, name string }
	rows, err := tx.QueryContext(ctx, `SELECT sp.project_id, p.name FROM schedule_projects sp
		JOIN projects p ON p.id = sp.project_id
		WHERE sp.schedule_id = ? AND NOT EXISTS (SELECT 1 FROM schedule_run_targets t
			WHERE t.schedule_id = sp.schedule_id AND t.project_id = sp.project_id AND t.status IN ('pending', 'running'))
		ORDER BY sp.position, sp.project_id`, scheduleID)
	free, err := collect(rows, err, func(sc interface{ Scan(...any) error }) (project, error) {
		var p project
		return p, sc.Scan(&p.id, &p.name)
	})
	if err != nil {
		return Run{}, err
	}
	if len(free) == 0 {
		if err := tx.Commit(); err != nil {
			return Run{}, err
		}
		return Run{}, fmt.Errorf("%w: schedule %s", ErrBusy, scheduleID)
	}
	// Read back as stored, so the run answered is the run a later read gives.
	run := Run{ID: store.NewID(), ScheduleID: scheduleID, SlotAt: store.Parse(store.Format(slotAt)), Manual: manual,
		StartedAt: store.Parse(store.Format(now))}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schedule_runs (id, schedule_id, slot_at, manual, started_at)
		VALUES (?, ?, ?, ?, ?)`, run.ID, scheduleID, store.Format(slotAt), manual, store.Format(now)); err != nil {
		return Run{}, err
	}
	for _, p := range free {
		t := Target{ID: store.NewID(), RunID: run.ID, ScheduleID: scheduleID, ProjectID: &p.id, ProjectName: p.name,
			Status: StatusPending}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schedule_run_targets (id, run_id, schedule_id, project_id,
			project_name) VALUES (?, ?, ?, ?, ?)`, t.ID, t.RunID, t.ScheduleID, p.id, p.name); err != nil {
			return Run{}, err
		}
		run.Targets = append(run.Targets, t)
	}
	return run, tx.Commit()
}

func (s SQL) targets(ctx context.Context, where string, args ...any) ([]Target, error) {
	// rowid is the order of insertion: a run's targets in the schedule's project order.
	const from = `SELECT ` + targetCols + ` FROM schedule_run_targets t JOIN schedule_runs r ON r.id = t.run_id `
	// Only constant fragments are joined; every value is a parameter.
	rows, err := s.DB.QueryContext(ctx, from+where+` ORDER BY r.started_at, t.rowid`, args...) //nolint:gosec // see above
	return collect(rows, err, scanTarget)
}

// PendingTargets lists targets that wait for their session, oldest run first.
func (s SQL) PendingTargets(ctx context.Context, limit int) ([]Target, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+targetCols+` FROM schedule_run_targets t
		JOIN schedule_runs r ON r.id = t.run_id WHERE t.status = 'pending' ORDER BY r.started_at, t.rowid LIMIT ?`, limit)
	return collect(rows, err, scanTarget)
}

// RunningTargets lists the targets whose session runs, across all schedules.
func (s SQL) RunningTargets(ctx context.Context) ([]Target, error) {
	return s.targets(ctx, `WHERE t.status = 'running'`)
}

// OpenTargets is the number of the schedule's pending and running targets.
func (s SQL) OpenTargets(ctx context.Context, scheduleID string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM schedule_run_targets
		WHERE schedule_id = ? AND status IN ('pending', 'running')`, scheduleID).Scan(&n)
	return n, err
}

// Target is one target.
func (s SQL) Target(ctx context.Context, id string) (Target, error) {
	t, err := scanTarget(s.DB.QueryRowContext(ctx, `SELECT `+targetCols+` FROM schedule_run_targets t WHERE t.id = ?`, id))
	return t, notFound(err, "target "+id)
}

// TargetBySession is the target the session was started for.
func (s SQL) TargetBySession(ctx context.Context, sessionID string) (Target, error) {
	t, err := scanTarget(s.DB.QueryRowContext(ctx, `SELECT `+targetCols+` FROM schedule_run_targets t
		WHERE t.session_id = ? ORDER BY t.rowid DESC LIMIT 1`, sessionID))
	return t, notFound(err, "target of session "+sessionID)
}

// StartTarget makes a pending target running with its session; it reports whether it did (false: not pending any
// more).
func (s SQL) StartTarget(ctx context.Context, id, sessionID string, at time.Time) (bool, error) {
	return changed(s.DB.ExecContext(ctx, `UPDATE schedule_run_targets SET status = 'running', session_id = ?,
		started_at = ? WHERE id = ? AND status = 'pending'`, sessionID, store.Format(at), id))
}

// TargetWaited records that a running target's session was seen waiting for the owner at at (waited_at).
func (s SQL) TargetWaited(ctx context.Context, id string, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE schedule_run_targets SET waited_at = ? WHERE id = ? AND status = 'running'`,
		store.Format(at), id)
	return err
}

// FailTarget fails a pending target that got no session, with an error code; it reports whether it did.
func (s SQL) FailTarget(ctx context.Context, id, code string, at time.Time) (bool, error) {
	return changed(s.DB.ExecContext(ctx, `UPDATE schedule_run_targets SET status = 'failed', error = ?,
		finished_at = ? WHERE id = ? AND status = 'pending'`, code, store.Format(at), id))
}

// Report stores what the agent of the target's session reports of its run (an Outcome* constant and one sentence) on
// the open target; a later report replaces it, and with another sentence what was read in it (LeftOpen). A pending one is taken too: its session runs before StartTarget has
// written it, and StartTarget leaves the report as it is. ErrNotFound for no such target and for one that ended.
func (s SQL) Report(ctx context.Context, id, outcome, summary string) error {
	ok, err := changed(s.DB.ExecContext(ctx, `UPDATE schedule_run_targets SET reported_outcome = ?, summary = ?,
		left_open = left_open AND summary = ? WHERE id = ? AND status IN ('pending', 'running')`,
		outcome, summary, summary, id))
	if err == nil && !ok {
		return fmt.Errorf("%w: open target %s", ErrNotFound, id)
	}
	return err
}

// LeftOpen records that something of the run stayed undone by summary, on the target while it is open and that is
// still its sentence; it reports whether it did.
func (s SQL) LeftOpen(ctx context.Context, id, summary string) (bool, error) {
	return changed(s.DB.ExecContext(ctx, `UPDATE schedule_run_targets SET left_open = 1
		WHERE id = ? AND summary = ? AND status IN ('pending', 'running')`, id, summary))
}

// Final is how an open target ended.
type Final struct {
	// Status is StatusChanged, StatusNothing, StatusUnreported or StatusFailed.
	Status string
	// Error is the error code of a failed one.
	Error      string
	At         time.Time
	DurationMs int64
	// CostUSD is nil when no cost is known.
	CostUSD *float64
	// SessionID is the session of a target that ends while still pending: its session ended before StartTarget wrote
	// it. "" for a running one, which has its own.
	SessionID string
	// Replaces: the target ends with a session the owner is shown, which takes the place of the ones before it
	// (replaceEarlier). Never with StatusNothing.
	Replaces bool
	// Removed: the owner archived or deleted the session while the target was open; what it left undone (LeftOpen) is
	// no news then.
	Removed bool
}

// Finalize ends an open target, once: it reports whether it did, false for a target that already ended. A nothing
// target's session is then to be archived (NothingToArchive). A pending target is one whose session (SessionID)
// ended before StartTarget made it running: it gets that session, and At as its start, so it reads as a target that
// had a session. With Replaces the sessions before it are to be archived (ToReplace), marked in the same
// transaction: an end that is stored replaces, whatever happens to Flow right after.
func (s SQL) Finalize(ctx context.Context, id string, f Final) (bool, error) {
	switch f.Status {
	case StatusChanged, StatusNothing, StatusUnreported, StatusFailed:
	default:
		return false, fmt.Errorf("schedules: %q is no final status", f.Status)
	}
	if f.Replaces && f.Status == StatusNothing {
		return false, errors.New("schedules: a nothing target replaces nothing")
	}
	var cost sql.NullFloat64
	if f.CostUSD != nil {
		cost = sql.NullFloat64{Float64: *f.CostUSD, Valid: true}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	var ok bool
	if f.SessionID == "" {
		ok, err = changed(tx.ExecContext(ctx, `UPDATE schedule_run_targets SET status = ?, error = ?, finished_at = ?,
			duration_ms = ?, cost_usd = ?, archive_pending = ?, left_open = left_open AND ?
			WHERE id = ? AND status = 'running'`,
			f.Status, f.Error, store.Format(f.At), f.DurationMs, cost, f.Status == StatusNothing, !f.Removed, id))
	} else {
		ok, err = changed(tx.ExecContext(ctx, `UPDATE schedule_run_targets SET status = ?, error = ?, finished_at = ?,
			duration_ms = ?, cost_usd = ?, archive_pending = ?, left_open = left_open AND ?,
			session_id = coalesce(session_id, ?),
			started_at = coalesce(started_at, ?) WHERE id = ? AND status IN ('pending', 'running')`,
			f.Status, f.Error, store.Format(f.At), f.DurationMs, cost, f.Status == StatusNothing, !f.Removed,
			f.SessionID, store.Format(f.At), id))
	}
	if err != nil || !ok {
		return false, err
	}
	if f.Replaces {
		if err := replaceEarlier(ctx, tx, id); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// replaceEarlier marks the targets whose session the target's own replaces (replacement pending): those of its
// schedule and project from earlier runs that ended with a session the owner was shown (any final status but
// nothing) and that no run has looked at yet. Nothing for a target without a session. Earlier is by the runs' start,
// then by insertion: a nothing target that becomes changed long after its end (FlipChanged) must not take the
// session of a run that started after it. The tries of an archive counted on the row before start again.
func replaceEarlier(ctx context.Context, q querier, id string) error {
	_, err := q.ExecContext(ctx, `UPDATE schedule_run_targets SET replacement = 'pending', archive_tries = 0
		WHERE replacement = '' AND session_id IS NOT NULL AND status IN ('changed', 'unreported', 'failed')
			AND id IN (SELECT o.id FROM schedule_run_targets n
				JOIN schedule_runs rn ON rn.id = n.run_id
				JOIN schedule_run_targets o ON o.schedule_id = n.schedule_id AND o.project_id = n.project_id
				JOIN schedule_runs ro ON ro.id = o.run_id
				WHERE n.id = ? AND n.session_id IS NOT NULL
					AND (ro.started_at, o.rowid) < (rn.started_at, n.rowid))`, id)
	return err
}

// ToReplace lists the targets whose session is still to be archived for a later run's: all of them, or with a
// schedule those of its project projectID. One leaves the list by ReplaceDone.
func (s SQL) ToReplace(ctx context.Context, scheduleID, projectID string) ([]Target, error) {
	if scheduleID == "" {
		return s.targets(ctx, `WHERE t.replacement = 'pending'`)
	}
	return s.targets(ctx, `WHERE t.replacement = 'pending' AND t.schedule_id = ? AND t.project_id = ?`, scheduleID,
		projectID)
}

// ReplaceDone settles a target's replacement: its session is archived, or stays for good.
func (s SQL) ReplaceDone(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE schedule_run_targets SET replacement = 'done'
		WHERE id = ? AND replacement = 'pending'`, id)
	return err
}

// NothingToArchive lists the nothing targets whose session is still to be archived, one whose session was deleted
// meanwhile too: Prune keeps its run until ArchiveDone. One leaves the list by ArchiveDone or FlipChanged, so a
// session the owner brings back later is not archived again.
func (s SQL) NothingToArchive(ctx context.Context) ([]Target, error) {
	return s.targets(ctx, `WHERE t.archive_pending = 1`)
}

// ArchiveDone marks a nothing target's session archived.
func (s SQL) ArchiveDone(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE schedule_run_targets SET archive_pending = 0 WHERE id = ?`, id)
	return err
}

// IncArchiveTries counts a failed attempt to archive a target's session (a nothing target's, or one a later run
// replaces): the attempts so far.
func (s SQL) IncArchiveTries(ctx context.Context, id string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `UPDATE schedule_run_targets SET archive_tries = archive_tries + 1 WHERE id = ?
		RETURNING archive_tries`, id).Scan(&n)
	return n, notFound(err, "target "+id)
}

// FlipChanged makes a nothing target changed (its session held work after all, or could not be archived) and ends
// the archiving; it reports whether it did. Its session stays, so it replaces the ones before it as a target that
// ended changed does (replaceEarlier). The owner may have seen it as nothing (LeftOpen); the session that stays is news.
func (s SQL) FlipChanged(ctx context.Context, id string) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	ok, err := changed(tx.ExecContext(ctx, `UPDATE schedule_run_targets SET status = 'changed', archive_pending = 0,
		acknowledged_at = NULL WHERE id = ? AND status = 'nothing'`, id))
	if err != nil || !ok {
		return false, err
	}
	if err := replaceEarlier(ctx, tx, id); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// MarkSetAside records that Flow set the changed run's session aside: it counts in unacknowledged until acknowledged.
func (s SQL) MarkSetAside(ctx context.Context, targetID string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE schedule_run_targets SET set_aside = 1 WHERE id = ?`, targetID)
	return err
}

// needsAcknowledge selects what the owner cannot see anywhere else or has not seen on the schedule: a target that
// failed before it had a session, a changed one whose session Flow set aside, and a nothing one that left something
// undone. started_at tells, not session_id: that one is NULL again once a session is deleted.
const needsAcknowledge = `acknowledged_at IS NULL AND ((status = 'failed' AND started_at IS NULL) OR set_aside = 1
	OR (status = 'nothing' AND left_open = 1))`

// Acknowledge marks the schedule's targets that need the owner as seen by the owner.
func (s SQL) Acknowledge(ctx context.Context, scheduleID string, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE schedule_run_targets SET acknowledged_at = ?
		WHERE schedule_id = ? AND `+needsAcknowledge, store.Format(at), scheduleID)
	return err
}

// Unacknowledged is the number of the schedule's targets that need the owner and that the owner has not acknowledged.
func (s SQL) Unacknowledged(ctx context.Context, scheduleID string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM schedule_run_targets
		WHERE schedule_id = ? AND `+needsAcknowledge, scheduleID).Scan(&n)
	return n, err
}

// FinishRun sets the run's end once none of its targets is open, and counts it on its schedule in the same
// transaction, since nothing looks at a finished run again: one in which every target failed is one more failure in a
// row, any other ends the row, and MaxFailures of them disable the schedule (ReasonFailures). finished: this call
// ended the run (false while a target is open, and for a run already finished); disabled: and disabled the schedule.
// The API shows none of the count, so updated_at moves with a disable only.
func (s SQL) FinishRun(ctx context.Context, runID string, at time.Time) (finished, disabled bool, err error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, false, err
	}
	defer func() { _ = tx.Rollback() }()
	finished, err = changed(tx.ExecContext(ctx, `UPDATE schedule_runs SET finished_at = ?
		WHERE id = ? AND finished_at IS NULL AND NOT EXISTS (SELECT 1 FROM schedule_run_targets t
			WHERE t.run_id = schedule_runs.id AND t.status IN ('pending', 'running'))`, store.Format(at), runID))
	if err != nil || !finished {
		return false, false, err
	}
	var total, failed int
	if err := tx.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(status = 'failed'), 0) FROM schedule_run_targets
		WHERE run_id = ?`, runID).Scan(&total, &failed); err != nil {
		return false, false, err
	}
	var scheduleID string
	var failures int
	if err := tx.QueryRowContext(ctx, `UPDATE schedules SET failures = CASE WHEN ? THEN failures + 1 ELSE 0 END
		WHERE id = (SELECT schedule_id FROM schedule_runs WHERE id = ?) RETURNING id, failures`,
		total > 0 && failed == total, runID).Scan(&scheduleID, &failures); err != nil {
		return false, false, err
	}
	if failures >= MaxFailures {
		if disabled, err = disable(ctx, tx, scheduleID, ReasonFailures, at); err != nil {
			return false, false, err
		}
	}
	return true, disabled, tx.Commit()
}

// UnfinishedRuns lists the runs without an end, oldest first, without their targets.
func (s SQL) UnfinishedRuns(ctx context.Context) ([]Run, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+runCols+` FROM schedule_runs WHERE finished_at IS NULL
		ORDER BY started_at, id`)
	return collect(rows, err, scanRun)
}

// Runs lists the schedule's runs with their targets, newest first, limit at most.
func (s SQL) Runs(ctx context.Context, scheduleID string, limit int) ([]Run, error) {
	const newest = `SELECT id FROM schedule_runs WHERE schedule_id = ? ORDER BY started_at DESC, id DESC LIMIT ?`
	rows, err := s.DB.QueryContext(ctx, `SELECT `+runCols+` FROM schedule_runs WHERE id IN (`+newest+`)
		ORDER BY started_at DESC, id DESC`, scheduleID, limit)
	runs, err := collect(rows, err, scanRun)
	if err != nil || len(runs) == 0 {
		return runs, err
	}
	targets, err := s.targets(ctx, `WHERE t.run_id IN (`+newest+`)`, scheduleID, limit)
	if err != nil {
		return nil, err
	}
	at := make(map[string]int, len(runs))
	for i := range runs {
		at[runs[i].ID] = i
	}
	for _, t := range targets {
		// A run claimed between the two reads has targets and no place here.
		if i, ok := at[t.RunID]; ok {
			runs[i].Targets = append(runs[i].Targets, t)
		}
	}
	return runs, nil
}

// LastRun is the schedule's newest run with its targets; nil when it has none.
func (s SQL) LastRun(ctx context.Context, scheduleID string) (*Run, error) {
	runs, err := s.Runs(ctx, scheduleID, 1)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	return &runs[0], nil
}

// Prune deletes, with their targets, the finished runs that started more than KeepFor before now or are not among
// their schedule's KeepRuns newest: the number deleted. A run without an end stays, and so does one with a target
// whose session is still to be archived (archive_pending, replacement pending): the archive works from that row.
// A run that started a spec session stays for KeepFor whatever its place: later runs are told of it (Specs), and an
// hourly schedule would forget within days what the owner dismissed.
func (s SQL) Prune(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM schedule_runs WHERE finished_at IS NOT NULL AND (started_at < ?
		OR id IN (SELECT id FROM (SELECT id, row_number() OVER (PARTITION BY schedule_id
			ORDER BY started_at DESC, id DESC) AS n FROM schedule_runs) WHERE n > ?)
			AND NOT EXISTS (SELECT 1 FROM schedule_run_targets t WHERE t.run_id = schedule_runs.id
				AND t.spec_request != ''))
		AND NOT EXISTS (SELECT 1 FROM schedule_run_targets t WHERE t.run_id = schedule_runs.id
			AND (t.archive_pending = 1 OR t.replacement = 'pending'))`,
		store.Format(now.Add(-KeepFor)), KeepRuns)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
