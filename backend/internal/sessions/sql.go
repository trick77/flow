package sessions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/store"
)

// SQL is the Store on Flow's database.
type SQL struct{ DB *sql.DB }

var _ Store = SQL{}

const cols = `id, project_id, parent_id, name, title, title_source, title_pending, provider, claude_auth, provider_session_id, model,
	effort, role, composition, kind, spec_approved_at, spec_id, from_spec, revision_of, revision_sent_at, works_in, review_role, mode, mode_cap, branch, status, status_at, status_seq, reported_seq, unseen, seen_seq, last_seq, turn_end_seq, owner_ask_seq, turn_interrupted, recap, recap_seq,
	recap_at, recap_pending_at, recap_closed, last_text, turn_prompt, waiting_for, background_tasks, queued_ids, course, turn_started_at, last_activity_at, archived_at, ended_at, cleanup_pending, log_dropped,
	pinned, settled_at, unsettled_at, reopened_at, client_id, schedule_target_id, signal_target_id, owner_wrote, create_pending, created_at, updated_at,
	(SELECT t.schedule_id FROM schedule_run_targets t WHERE t.id = sessions.schedule_target_id),
	(SELECT t.id FROM signal_targets t WHERE t.id = sessions.signal_target_id),
	(SELECT b.id FROM sessions b WHERE b.spec_id = sessions.id
		AND (b.archived_at IS NULL OR sessions.archived_at IS NOT NULL) ORDER BY b.created_at, b.id LIMIT 1)`

func scan(sc interface{ Scan(...any) error }) (Session, error) {
	var s Session
	var parent, worksIn, recapAt, recapPending, turn, archived, ended, settled, unsettled, reopened, clientID, target, signalTarget,
		schedule, signal, specApproved, specID, builtBy, revisionOf, revisionSent, queued sql.NullString
	var statusAt, activity, created, updated string
	err := sc.Scan(&s.ID, &s.ProjectID, &parent, &s.Name, &s.Title, &s.TitleSource, &s.TitlePending, &s.Provider, &s.ClaudeAuth,
		&s.ProviderSessionID, &s.Model, &s.Effort, &s.Role, &s.Composition, &s.Kind, &specApproved, &specID, &s.FromSpec,
		&revisionOf, &revisionSent, &worksIn, &s.ReviewRole, &s.Mode, &s.ModeCap, &s.Branch, &s.Status, &statusAt,
		&s.StatusSeq, &s.ReportedSeq, &s.Unseen, &s.SeenSeq, &s.LastSeq, &s.TurnEndSeq, &s.OwnerAskSeq, &s.TurnInterrupted, &s.Recap, &s.RecapSeq, &recapAt, &recapPending, &s.RecapClosed, &s.LastText,
		&s.TurnPrompt, &s.WaitingFor, &s.BackgroundTasks, &queued, &s.Course, &turn, &activity, &archived, &ended, &s.CleanupPending, &s.LogDropped, &s.Pinned, &settled, &unsettled, &reopened, &clientID, &target, &signalTarget, &s.OwnerWrote, &s.CreatePending, &created, &updated, &schedule, &signal,
		&builtBy)
	if queued.Valid && json.Unmarshal([]byte(queued.String), &s.QueuedIDs) != nil {
		s.QueuedIDs = nil // not known: read from the log again
	}
	s.ScheduleID = schedule.String
	s.SignalID = signal.String
	if builtBy.Valid {
		s.BuiltBy = &builtBy.String
	}
	if revisionOf.Valid {
		s.RevisionOf = &revisionOf.String
	}
	s.RevisionSentAt = store.ParseNull(revisionSent)
	if parent.Valid {
		s.ParentID = &parent.String
	}
	if target.Valid {
		s.ScheduleTargetID = &target.String
	}
	if signalTarget.Valid {
		s.SignalTargetID = &signalTarget.String
	}
	if worksIn.Valid {
		s.WorksIn = &worksIn.String
	}
	s.ClientID = clientID.String
	s.SpecApprovedAt = store.ParseNull(specApproved)
	if specID.Valid {
		s.SpecID = &specID.String
	}
	s.RecapAt = store.ParseNull(recapAt)
	s.RecapPendingAt = store.ParseNull(recapPending)
	s.TurnStartedAt, s.ArchivedAt, s.EndedAt = store.ParseNull(turn), store.ParseNull(archived), store.ParseNull(ended)
	s.SettledAt, s.UnsettledAt = store.ParseNull(settled), store.ParseNull(unsettled)
	s.ReopenedAt = store.ParseNull(reopened)
	s.StatusAt, s.LastActivityAt = store.Parse(statusAt), store.Parse(activity)
	s.CreatedAt, s.UpdatedAt = store.Parse(created), store.Parse(updated)
	return s, err
}

// nullTime is a nullable time column's value: NULL for nil.
func nullTime(t *time.Time) sql.NullString {
	if t == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: store.Format(*t), Valid: true}
}

// needsOwner: a status that waits for the owner or reports a failure to them.
func needsOwner(status string) bool {
	switch event.SessionStatus(status) {
	case event.SessionStatusApproval, event.SessionStatusQuestion, event.SessionStatusPlan, event.SessionStatusFailed:
		return true
	}
	return false
}

func notFound(err error, what string) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrNotFound, what)
	}
	return err
}

// List implements Store, most recently active first.
func (s SQL) List(ctx context.Context, f ListFilter) ([]Session, error) {
	var where []string
	var args []any
	if f.Archived {
		where = append(where, "archived_at IS NOT NULL")
	} else {
		where = append(where, "archived_at IS NULL")
	}
	if f.ProjectID != "" {
		where, args = append(where, "project_id = ?"), append(args, f.ProjectID)
	}
	if f.CleanupPending {
		where = append(where, "cleanup_pending = 1")
	}
	// Only constant fragments are joined; every value is a parameter.
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM sessions WHERE `+strings.Join(where, " AND ")+ //nolint:gosec // see above
		` ORDER BY last_activity_at DESC, id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		se, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// Get implements Store.
func (s SQL) Get(ctx context.Context, id string) (Session, error) {
	se, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+cols+` FROM sessions WHERE id = ?`, id))
	return se, notFound(err, "session "+id)
}

// GetByShortID returns every session whose id ends in "-" + short (a preview host's short id, the last group of a
// UUIDv7), archived ones included. A short that is not 12 lowercase hex digits matches none: it must not reach the
// LIKE pattern. A caller treats any count but one as not found.
func (s SQL) GetByShortID(ctx context.Context, short string) ([]Session, error) {
	if len(short) != 12 || strings.Trim(short, "0123456789abcdef") != "" {
		return nil, nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM sessions WHERE id LIKE '%-' || ? ORDER BY id`, short)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		se, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// Children implements Store, oldest first.
func (s SQL) Children(ctx context.Context, parentID string) ([]Session, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM sessions WHERE parent_id = ? AND archived_at IS NULL
		ORDER BY created_at, id`, parentID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		se, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// Linked implements Store.
func (s SQL) Linked(ctx context.Context, id string) ([]Session, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM sessions WHERE (spec_id = ? OR revision_of = ?)
		AND archived_at IS NULL ORDER BY created_at, id`, id, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		se, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// RevisionsDue implements Store, oldest approval first.
func (s SQL) RevisionsDue(ctx context.Context) ([]Session, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM sessions WHERE revision_of IS NOT NULL
		AND revision_sent_at IS NULL AND spec_approved_at IS NOT NULL AND archived_at IS NULL
		AND EXISTS (SELECT 1 FROM sessions b WHERE b.id = sessions.revision_of AND b.archived_at IS NULL)
		ORDER BY spec_approved_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		se, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// RevisionSent implements Store.
func (s SQL) RevisionSent(ctx context.Context, id string, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE sessions SET revision_sent_at = ?, updated_at = ?
		WHERE id = ? AND revision_sent_at IS NULL`, store.Format(at), store.Format(time.Now()), id)
	return err
}

// Branches implements Store.
func (s SQL) Branches(ctx context.Context, projectID string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT branch FROM sessions WHERE project_id = ?
		UNION SELECT w.branch FROM session_worktrees w JOIN sessions s ON s.id = w.session_id WHERE s.project_id = ?`,
		projectID, projectID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ByClientID implements Store.
func (s SQL) ByClientID(ctx context.Context, clientID string) (Session, error) {
	se, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+cols+` FROM sessions WHERE client_id = ?`, clientID))
	return se, notFound(err, "session of client id "+clientID)
}

// CreateDone implements Store. updated_at stays: nothing a browser shows changes.
func (s SQL) CreateDone(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE sessions SET create_pending = 0 WHERE id = ? AND create_pending = 1`, id)
	return err
}

// HalfMade implements Store, oldest first.
func (s SQL) HalfMade(ctx context.Context) ([]Session, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM sessions WHERE create_pending = 1
		AND archived_at IS NULL AND ended_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM schedule_run_targets t
			WHERE t.id = sessions.schedule_target_id AND t.status = 'pending')
		AND NOT EXISTS (SELECT 1 FROM signal_targets t WHERE t.id = sessions.signal_target_id AND t.status = 'pending')
		ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		se, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// PlanCheckAt implements Store: the earliest review session that works in this one, archived and ended ones
// included.
func (s SQL) PlanCheckAt(ctx context.Context, sessionID string) (time.Time, bool, error) {
	return s.firstTime(ctx, `SELECT min(created_at) FROM sessions WHERE works_in = ? AND review_role = ?`,
		sessionID, string(flowdproto.ReviewRolePlan))
}

// BuildingAt implements Store: the earliest commits.added the metering recorded of the session
// (metering_commits.at), by (session, seq).
func (s SQL) BuildingAt(ctx context.Context, sessionID string) (time.Time, bool, error) {
	return s.firstTime(ctx, `SELECT min(at) FROM metering_commits WHERE session_id = ?`, sessionID)
}

// GateAt implements Store: the earliest gate run the checks recorded of the session (check_runs.started_at), by
// (session, seq).
func (s SQL) GateAt(ctx context.Context, sessionID string) (time.Time, bool, error) {
	return s.firstTime(ctx, `SELECT min(started_at) FROM check_runs WHERE session_id = ?`, sessionID)
}

// firstTime is the one time a min() over one session's rows reads; ok false when the rows hold none.
func (s SQL) firstTime(ctx context.Context, q string, args ...any) (time.Time, bool, error) {
	var at sql.NullString
	if err := s.DB.QueryRowContext(ctx, q, args...).Scan(&at); err != nil || !at.Valid {
		return time.Time{}, false, err
	}
	return store.Parse(at.String), true, nil
}

// Create implements Store: the session and its worktrees in one transaction.
func (s SQL) Create(ctx context.Context, se Session, worktrees []Worktree) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if se.TitleSource == "" {
		se.TitleSource = "derived"
	}
	if se.Status == "" {
		se.Status = "idle"
	}
	if se.Effort == "" {
		se.Effort = "default"
	}
	if se.Role == "" {
		se.Role = "standard"
	}
	se.Kind = string(rowKind(se))
	se.FromSpec = se.FromSpec || se.SpecID != nil // the fact goes with the reference, and outlives it
	var clientID sql.NullString
	if se.ClientID != "" {
		clientID = sql.NullString{String: se.ClientID, Valid: true}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO sessions (id, project_id, parent_id, name, title, title_source, title_pending,
		provider, claude_auth, provider_session_id, model, effort, role, composition, kind, spec_approved_at, spec_id, from_spec,
		revision_of, revision_sent_at, works_in,
		review_role, mode, mode_cap, branch, status, pinned, settled_at, unsettled_at, client_id, schedule_target_id,
		signal_target_id, create_pending, queued_ids)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '[]')`,
		se.ID, se.ProjectID, se.ParentID, se.Name, se.Title, se.TitleSource, se.TitlePending, se.Provider, se.ClaudeAuth,
		se.ProviderSessionID, se.Model, se.Effort, se.Role, se.Composition, se.Kind, nullTime(se.SpecApprovedAt), se.SpecID,
		se.FromSpec, se.RevisionOf, nullTime(se.RevisionSentAt), se.WorksIn, se.ReviewRole, se.Mode, se.ModeCap, se.Branch,
		se.Status, se.Pinned, nullTime(se.SettledAt), nullTime(se.UnsettledAt), clientID, se.ScheduleTargetID,
		se.SignalTargetID, se.CreatePending)
	if err != nil {
		if strings.Contains(err.Error(), "sessions.client_id") {
			return fmt.Errorf("%w: %w", ErrClientIDTaken, err)
		}
		return err
	}
	for _, w := range worktrees {
		if err := addWorktree(ctx, tx, w); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Update implements Store: the patch's fields only.
func (s SQL) Update(ctx context.Context, id string, p Patch) error {
	q := `UPDATE sessions SET updated_at = ?`
	args := []any{store.Format(time.Now())}
	if p.Title != "" {
		q, args = q+`, title = ?, title_source = 'owner', title_pending = 0`, append(args, p.Title)
	}
	// Pinning and setting aside exclude each other; last_activity_at stays, as for the title. SET reads the row as it
	// was: only one set aside is taken back.
	const reopened = `, reopened_at = CASE WHEN settled_at IS NOT NULL THEN ? ELSE reopened_at END`
	switch {
	case p.Pinned == nil:
	case *p.Pinned:
		q, args = q+`, pinned = 1, settled_at = NULL, unsettled_at = ?`+reopened, append(args, args[0], args[0])
	default:
		q, args = q+`, pinned = 0, unsettled_at = ?`, append(args, args[0])
	}
	where := ` WHERE id = ?`
	switch {
	case p.Settled == nil:
	case *p.Settled:
		// A busy session, or one with a busy child, is never set aside, also when the mirror wrote that status after
		// the caller read the rows (blocksSettle). Nor is a spec ready to build (specReady). One already set aside
		// keeps its settled_at: a second settle must not reset its days on the Done shelf.
		q, args = q+`, settled_at = COALESCE(settled_at, ?), pinned = 0`, append(args, args[0])
		where += ` AND status NOT IN ('working', 'queued', 'approval', 'question', 'plan')
			AND NOT EXISTS (SELECT 1 FROM sessions c WHERE c.parent_id = sessions.id AND c.archived_at IS NULL
				AND c.status IN ('working', 'queued', 'approval', 'question', 'plan'))
			AND NOT ` + readySpec
	default:
		q, args = q+`, settled_at = NULL, unsettled_at = ?`+reopened, append(args, args[0], args[0])
	}
	res, err := s.DB.ExecContext(ctx, q+where, append(args, id)...)
	if err == nil && p.Settled != nil && *p.Settled {
		if n, _ := res.RowsAffected(); n == 0 {
			if _, err := s.Get(ctx, id); err != nil {
				return err
			}
			return fmt.Errorf("%w: session %s", ErrBusy, id)
		}
	}
	return affected(res, err, "session "+id)
}

// readySpec is specReady on a sessions row; the build it looks for is cols' (BuiltBy).
const readySpec = `(kind = 'spec' AND spec_approved_at IS NOT NULL AND revision_of IS NULL AND revision_sent_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM sessions b WHERE b.spec_id = sessions.id
				AND (b.archived_at IS NULL OR sessions.archived_at IS NOT NULL)))`

// SetBranches implements Store.
func (s SQL) SetBranches(ctx context.Context, id, branch string, byPath map[string]string) (bool, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	now := store.Format(time.Now())
	// The guard first, also for a call with nothing on the session row: an archived session keeps its rows.
	res, err := tx.ExecContext(ctx, `UPDATE sessions SET branch = CASE WHEN ? = '' THEN branch ELSE ? END,
		updated_at = ? WHERE id = ? AND archived_at IS NULL`, branch, branch, now, id)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	for p, b := range byPath {
		if _, err := tx.ExecContext(ctx, `UPDATE session_worktrees SET branch = ?, updated_at = ?
			WHERE session_id = ? AND path = ?`, b, now, id, p); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

// HelperTitle implements Store.
func (s SQL) HelperTitle(ctx context.Context, id, title string) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `UPDATE sessions SET title = ?, title_source = 'helper', title_pending = 0,
		updated_at = ? WHERE id = ? AND title_source = 'derived' AND archived_at IS NULL`, title,
		store.Format(time.Now()), id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ScheduleTitle implements Store. One statement by the schedule, not a list of sessions read before: a session
// created meanwhile is in it as soon as its row is.
func (s SQL) ScheduleTitle(ctx context.Context, scheduleID, title string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `UPDATE sessions SET title = ?, updated_at = ?
		WHERE archived_at IS NULL AND title_source = 'parent' AND title <> ?
			AND schedule_target_id IN (SELECT t.id FROM schedule_run_targets t WHERE t.schedule_id = ?)
		RETURNING id`, title, store.Format(time.Now()), title, scheduleID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// OwnerWrote implements Store. updated_at stays: nothing a browser shows changes.
func (s SQL) OwnerWrote(ctx context.Context, id, messageID string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE sessions SET owner_wrote = 1
		WHERE id = ? AND owner_wrote = 0 AND (client_id IS NULL OR client_id <> ?)`, id, messageID)
	return err
}

// EndTitlePending implements Store.
func (s SQL) EndTitlePending(ctx context.Context, id string) (bool, error) {
	q, args := `UPDATE sessions SET title_pending = 0, updated_at = ? WHERE title_pending = 1`,
		[]any{store.Format(time.Now())}
	if id != "" {
		q, args = q+` AND id = ?`, append(args, id)
	}
	res, err := s.DB.ExecContext(ctx, q, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func affected(res sql.Result, err error, what string) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, what)
	}
	return nil
}

// ApplyMirror implements Store; LastSeq never moves backwards.
func (s SQL) ApplyMirror(ctx context.Context, id string, m Mirror) error {
	now := store.Format(time.Now())
	at := now
	if !m.At.IsZero() {
		at = store.Format(m.At)
	}
	q := `UPDATE sessions SET last_seq = max(last_seq, ?), last_activity_at = ?, updated_at = ?`
	args := []any{m.LastSeq, at, now}
	if m.Status != "" {
		q += `, status_at = CASE WHEN status = ? THEN status_at ELSE ? END, status = ?`
		args = append(args, m.Status, at, m.Status)
		// A status from an event moves status_seq on a change. One written without an event (a turn cut off by a
		// stop) is not reported by itself: it sets status_seq to 0 and counts the status it replaces as told, so the
		// cut-off is not reported under that status's seq either. The event that later confirms it (the restarted
		// host logs the lost turn's failed) finds status_seq 0 and moves it, so the confirmed status is reported once.
		// SET reads the row as it was in every expression.
		if m.LastSeq > 0 {
			q, args = q+`, status_seq = CASE WHEN status = ? AND status_seq > 0 THEN status_seq ELSE ? END`,
				append(args, m.Status, m.LastSeq)
		} else {
			q, args = q+`, status_seq = CASE WHEN status = ? THEN status_seq ELSE 0 END,
				reported_seq = CASE WHEN status = ? THEN reported_seq ELSE max(reported_seq, status_seq) END`,
				append(args, m.Status, m.Status)
		}
	}
	// A child is the business of the session that started it: never unseen.
	switch {
	case m.Unseen && m.LastSeq > 0:
		q, args = q+`, unseen = CASE WHEN parent_id IS NULL AND seen_seq < ? THEN 1 ELSE unseen END`,
			append(args, m.LastSeq)
	case m.Unseen:
		q += `, unseen = CASE WHEN parent_id IS NULL THEN 1 ELSE unseen END`
	}
	if m.ProviderSessionID != "" {
		q += `, provider_session_id = ?`
		args = append(args, m.ProviderSessionID)
	}
	if m.TurnStarted {
		q += `, turn_started_at = ?, turn_interrupted = 0`
		args = append(args, at)
	}
	if m.TurnEnded {
		q, args = q+`, turn_started_at = NULL, turn_interrupted = ?`, append(args, m.Interrupted)
		// A turn cut off by a stop ends with no seq: no turn.ended for the recap to cover. An archived row's stays: a
		// mirror landing between the archive and the unfollow changes nothing its final recap pass relies on.
		if m.LastSeq > 0 {
			q += `, turn_end_seq = CASE WHEN archived_at IS NULL THEN max(turn_end_seq, ?) ELSE turn_end_seq END`
			args = append(args, m.LastSeq)
			// The first turn end no entry covers stamps when the recap is due at the latest. A repeated turn end the
			// recap already covers must not stamp: the next real turn would inherit an old stamp and be due at once.
			// For that a turn end the recap already covers clears a stamp a look at the running turn left (the look
			// read its turn.ended before the mirror did).
			q += `, recap_pending_at = CASE WHEN archived_at IS NOT NULL THEN recap_pending_at
				WHEN max(turn_end_seq, ?) <= recap_seq THEN NULL
				WHEN recap_pending_at IS NULL AND ? > recap_seq THEN ? ELSE recap_pending_at END`
			args = append(args, m.LastSeq, m.LastSeq, at)
		} else {
			// A turn a stop cut off leaves no turn to wait for: a look's stamp goes unless finished turns still wait.
			q += `, recap_pending_at = CASE WHEN archived_at IS NULL AND turn_end_seq <= recap_seq THEN NULL
				ELSE recap_pending_at END`
		}
	}
	// A set-aside session never hides something that needs the owner: it comes back to the main list. An unseen mark
	// brings it back only where it marks the row unseen (the owner has not seen that seq yet); SET reads the row as it
	// was, so seen_seq is the same here as in unseen's CASE.
	switch {
	case m.TurnStarted || needsOwner(m.Status):
		q += `, settled_at = NULL`
	case m.Unseen && m.LastSeq > 0:
		q, args = q+`, settled_at = CASE WHEN seen_seq >= ? THEN settled_at ELSE NULL END`, append(args, m.LastSeq)
	case m.Unseen:
		q += `, settled_at = NULL`
	}
	if m.Model != "" {
		q, args = q+`, model = ?`, append(args, m.Model)
	}
	if m.Effort != "" {
		q, args = q+`, effort = ?`, append(args, m.Effort)
	}
	if m.Mode != "" {
		q, args = q+`, mode = ?`, append(args, m.Mode)
	}
	if m.ModeCap != "" {
		q, args = q+`, mode_cap = ?`, append(args, m.ModeCap)
	}
	if m.SetLastText {
		q, args = q+`, last_text = ?`, append(args, m.LastText)
	}
	if m.SetTurnPrompt {
		q, args = q+`, turn_prompt = ?`, append(args, m.TurnPrompt)
	}
	if m.SetWaitingFor {
		q, args = q+`, waiting_for = ?`, append(args, m.WaitingFor)
	}
	if m.Background != nil {
		q, args = q+`, background_tasks = ?`, append(args, max(*m.Background, 0))
	}
	if m.QueuedIDs != nil {
		ids, err := json.Marshal(m.QueuedIDs)
		if err != nil {
			return err
		}
		q, args = q+`, queued_ids = ?`, append(args, string(ids))
	}
	if m.Course != "" {
		q, args = q+`, course = ?`, append(args, m.Course)
	}
	if m.OwnerWrote {
		q += `, owner_wrote = 1`
	}
	switch {
	case m.SpecApproved != nil:
		q, args = q+`, spec_approved_at = ?`, append(args, store.Format(*m.SpecApproved))
	case m.SpecProposed:
		q += `, spec_approved_at = NULL`
	}
	q, args = q+` WHERE id = ?`, append(args, id)
	if !m.TurnStarted && m.Background == nil && !blocksSettle(Session{Status: m.Status}) {
		res, err := s.DB.ExecContext(ctx, q, args...)
		return affected(res, err, "session "+id)
	}
	// What the follower still reads of an ended session's log must not make its row busy again: no host runs that
	// would ever take it out of that status.
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, q, args...)
	if err := affected(res, err, "session "+id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sessions SET `+restEnded+` WHERE id = ? AND ended_at IS NOT NULL`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// restEnded takes an ended session's row out of every busy status: done, its turn interrupted, and that counted as
// told its parent. SET reads the row as it was in every expression.
const restEnded = `turn_interrupted = CASE WHEN status IN ('working', 'queued', 'approval', 'question', 'plan') THEN 1
		ELSE turn_interrupted END,
	reported_seq = max(reported_seq, status_seq),
	status_seq = CASE WHEN status IN ('working', 'queued', 'approval', 'question', 'plan') THEN 0 ELSE status_seq END,
	status = CASE WHEN status IN ('working', 'queued', 'approval', 'question', 'plan') THEN 'done' ELSE status END,
	turn_started_at = NULL, waiting_for = '', background_tasks = 0`

// End implements Store.
func (s SQL) End(ctx context.Context, id string) error {
	now := store.Format(time.Now())
	res, err := s.DB.ExecContext(ctx, `UPDATE sessions SET ended_at = ?, updated_at = ?, `+restEnded+`
		WHERE id = ? AND parent_id IS NOT NULL AND ended_at IS NULL AND archived_at IS NULL`, now, now, id)
	return affected(res, err, "session "+id)
}

// Unreported implements Store, oldest status first.
func (s SQL) Unreported(ctx context.Context) ([]Session, error) {
	return s.oldestStatus(ctx, `parent_id IS NOT NULL AND ended_at IS NULL
		AND status IN ('done', 'failed', 'approval', 'question', 'plan') AND status_seq > reported_seq`)
}

// StuckReviews implements Store, oldest status first.
func (s SQL) StuckReviews(ctx context.Context) ([]Session, error) {
	return s.oldestStatus(ctx, `review_role != '' AND status IN ('approval', 'question', 'plan')`)
}

// oldestStatus lists the sessions not archived that where, a constant, keeps, oldest status first.
func (s SQL) oldestStatus(ctx context.Context, where string) ([]Session, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM sessions WHERE archived_at IS NULL AND `+where+ //nolint:gosec // see above
		` ORDER BY status_at, id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		se, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// MarkReported implements Store.
func (s SQL) MarkReported(ctx context.Context, id string, seq int64) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE sessions SET reported_seq = max(reported_seq, ?) WHERE id = ?`, seq, id)
	return affected(res, err, "session "+id)
}

// AddDeploy implements Store.
func (s SQL) AddDeploy(ctx context.Context, sessionID string, d OwnDeploy) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO session_deploys (session_id, run_id, server, project, service,
		version, created_at) VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT (session_id, run_id) DO NOTHING`,
		sessionID, d.RunID, d.Server, d.Project, d.Service, d.Version, store.Format(time.Now()))
	return err
}

// Deploys implements Store.
func (s SQL) Deploys(ctx context.Context, sessionID string) ([]OwnDeploy, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT run_id, server, project, service, version FROM session_deploys
		WHERE session_id = ? ORDER BY rowid DESC`, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []OwnDeploy
	for rows.Next() {
		var d OwnDeploy
		if err := rows.Scan(&d.RunID, &d.Server, &d.Project, &d.Service, &d.Version); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DropDeploys implements Store.
func (s SQL) DropDeploys(ctx context.Context, sessionID string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM session_deploys WHERE session_id = ?`, sessionID)
	return err
}

// AddRequest implements Store.
func (s SQL) AddRequest(ctx context.Context, r Request) (bool, error) {
	now := store.Format(time.Now())
	n, err := s.requests(ctx, `INSERT OR IGNORE INTO session_requests (id, from_session, to_session, started_seq,
		created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`, r.ID, r.FromSession, r.ToSession, r.StartedSeq, now, now)
	return n > 0, err
}

// DropRequest implements Store.
func (s SQL) DropRequest(ctx context.Context, id string) error {
	_, err := s.requests(ctx, `DELETE FROM session_requests WHERE id = ? AND state = 'sent'`, id)
	return err
}

// Request implements Store.
func (s SQL) Request(ctx context.Context, id string) (Request, error) {
	r, err := scanRequest(s.DB.QueryRowContext(ctx, `SELECT `+requestCols+` FROM session_requests WHERE id = ?`, id))
	return r, notFound(err, "request "+id)
}

// RequestsSince implements Store.
func (s SQL) RequestsSince(ctx context.Context, from string, since time.Time) (int, error) {
	n := 0
	err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM session_requests WHERE from_session = ? AND created_at >= ?`,
		from, store.Format(since)).Scan(&n)
	return n, err
}

// StartRequest implements Store.
func (s SQL) StartRequest(ctx context.Context, id string, seq int64) error {
	_, err := s.requests(ctx, `UPDATE session_requests SET state = 'started', started_seq = ?, updated_at = ?
		WHERE id = ? AND state = 'sent'`, seq, store.Format(time.Now()), id)
	return err
}

// TouchRequest implements Store.
func (s SQL) TouchRequest(ctx context.Context, id string, now time.Time) error {
	_, err := s.requests(ctx, `UPDATE session_requests SET updated_at = ? WHERE id = ? AND state IN ('sent', 'started')`,
		store.Format(now), id)
	return err
}

// AnswerStarted implements Store.
func (s SQL) AnswerStarted(ctx context.Context, to, outcome, reply string) (int, error) {
	return s.requests(ctx, `UPDATE session_requests SET state = 'answered', outcome = ?, reply = ?, updated_at = ?
		WHERE to_session = ? AND state = 'started' AND state <> 'delivered'`, outcome, reply, store.Format(time.Now()), to)
}

// AnswerRequest implements Store.
func (s SQL) AnswerRequest(ctx context.Context, id, outcome, reply string) (int, error) {
	return s.requests(ctx, `UPDATE session_requests SET state = 'answered', outcome = ?, reply = ?,
		updated_at = ? WHERE id = ? AND state IN ('sent', 'started')`, outcome, reply, store.Format(time.Now()), id)
}

// FailRequestsTo implements Store.
func (s SQL) FailRequestsTo(ctx context.Context, to, reply string) (int, error) {
	return s.requests(ctx, `UPDATE session_requests SET state = 'answered', outcome = 'failed', reply = ?,
		updated_at = ? WHERE to_session = ? AND state IN ('sent', 'started') AND state <> 'delivered'`, reply,
		store.Format(time.Now()), to)
}

// RequestsDue implements Store.
func (s SQL) RequestsDue(ctx context.Context) ([]Request, error) {
	return s.listRequests(ctx, `state = 'answered' AND state <> 'delivered'`)
}

// StaleRequests implements Store.
func (s SQL) StaleRequests(ctx context.Context, before time.Time) ([]Request, error) {
	return s.listRequests(ctx, `state IN ('sent', 'started') AND state <> 'delivered' AND updated_at < ?`,
		store.Format(before))
}

const requestCols = `id, from_session, to_session, state, started_seq, outcome, reply, created_at, updated_at`

func scanRequest(sc interface{ Scan(...any) error }) (Request, error) {
	var r Request
	var created, updated string
	err := sc.Scan(&r.ID, &r.FromSession, &r.ToSession, &r.State, &r.StartedSeq, &r.Outcome, &r.Reply, &created, &updated)
	r.CreatedAt, r.UpdatedAt = store.Parse(created), store.Parse(updated)
	return r, err
}

// listRequests lists the requests matching the constant condition where, oldest first.
func (s SQL) listRequests(ctx context.Context, where string, args ...any) ([]Request, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+requestCols+` FROM session_requests WHERE `+where+ //nolint:gosec // constants only
		` ORDER BY created_at, rowid`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Request
	for rows.Next() {
		r, err := scanRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RequestDelivered implements Store.
func (s SQL) RequestDelivered(ctx context.Context, id string) error {
	_, err := s.requests(ctx, `UPDATE session_requests SET state = 'delivered', updated_at = ?
		WHERE id = ? AND state = 'answered'`, store.Format(time.Now()), id)
	return err
}

// requests runs a write on session_requests and returns how many rows it changed; none is no error.
func (s SQL) requests(ctx context.Context, q string, args ...any) (int, error) {
	res, err := s.DB.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// SettleIdle implements Store in one statement, so a mirror or an owner's change between a read and the write cannot
// be overwritten: the guard is the UPDATE's own. A child is never set aside; its parent stays in the main list while it
// is busy or waiting. The owner_ask_seq arm is asksOwner's.
func (s SQL) SettleIdle(ctx context.Context, before, now time.Time, keep []string) ([]string, error) {
	b := store.Format(before)
	kept, err := json.Marshal(append([]string{}, keep...)) // never null
	if err != nil {
		return nil, err
	}
	rows, err := s.DB.QueryContext(ctx, `UPDATE sessions SET settled_at = ?
		WHERE parent_id IS NULL AND archived_at IS NULL AND settled_at IS NULL AND pinned = 0 AND unseen = 0
		AND status IN ('idle', 'done', 'failed') AND last_activity_at < ? AND (unsettled_at IS NULL OR unsettled_at < ?)
		AND NOT (status = 'done' AND owner_ask_seq > 0 AND owner_ask_seq = turn_end_seq AND turn_interrupted = 0)
		AND id NOT IN (SELECT value FROM json_each(?)) AND NOT `+readySpec+`
		AND NOT EXISTS (SELECT 1 FROM sessions c WHERE c.parent_id = sessions.id AND c.archived_at IS NULL
			AND c.status NOT IN ('idle', 'done', 'failed'))
		RETURNING id`, store.Format(now), b, b, string(kept))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RecapDue implements Store. A live row is due while a finished turn no entry covers waits: quiet with no turn
// running, or its pending stamp is not after pendingBefore, also mid-turn. A turn running since pendingBefore is due
// itself while it logged past the cursor and neither an entry nor a look (recap_pending_at) is that recent: the arm
// recapInTurn repeats. Not one a sandbox stop cut off (status failed, turn_started_at kept): it runs no more. An archived row is due by recap_closed alone: its final pass reads the log to its end,
// whatever was mirrored, and a turn a sandbox stop cut off keeps turn_started_at.
func (s SQL) RecapDue(ctx context.Context, quietBefore, pendingBefore time.Time) ([]Session, error) {
	pending := store.Format(pendingBefore)
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM sessions
		WHERE parent_id IS NULL AND (
			(archived_at IS NULL AND turn_end_seq > recap_seq AND
				((turn_started_at IS NULL AND last_activity_at <= ?) OR recap_pending_at <= ?))
			OR (archived_at IS NULL AND turn_started_at <= ? AND status <> 'failed' AND last_seq > recap_seq AND
				(recap_at IS NULL OR recap_at <= ?) AND (recap_pending_at IS NULL OR recap_pending_at <= ?))
			OR (archived_at IS NOT NULL AND recap_closed = 0))
		ORDER BY last_activity_at, id`, store.Format(quietBefore), pending, pending, pending, pending)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		se, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// AddRecap implements Store. updated_at and last_activity_at stay: a recap is no activity of the session. recap_at
// moves with every stored entry, also when the recap text stays: the UI reloads the entries when it changes.
// recap_pending_at restamps to now when the run covered everything it read (to reached upTo) and a turn ended since;
// a run that stopped before that keeps the old stamp, so the next pass takes the turns it knew about. A cursor moved
// into the turn still running stamps now, entry or not (a skip writes none): its next look waits an interval. Not
// after a turn a stop cut off (no turn running, no turn.ended): no turn waits, and the next would inherit the stamp.
func (s SQL) AddRecap(ctx context.Context, id string, archived bool, after, to, upTo int64, entry, recap string,
	now time.Time) (bool, error) {
	if to <= after {
		return false, fmt.Errorf("sessions: recap of session %s up to %d not after %d", id, to, after)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	// The cursor is the guard: a second run on the same delta finds it moved and writes nothing. So is the archived
	// state: a live run in flight at the archive must not move the cursor its final pass starts from.
	res, err := tx.ExecContext(ctx, `UPDATE sessions SET recap_seq = ?,
		recap = CASE WHEN ? = '' THEN recap ELSE ? END,
		recap_at = CASE WHEN ? = '' AND ? = '' THEN recap_at ELSE ? END,
		recap_pending_at = CASE
			WHEN archived_at IS NULL AND turn_started_at IS NOT NULL AND turn_end_seq < ? THEN ?
			WHEN turn_end_seq <= ? THEN NULL
			WHEN ? < ? THEN recap_pending_at
			ELSE ? END
		WHERE id = ? AND recap_seq = ? AND (archived_at IS NOT NULL) = ?`,
		to, recap, recap, recap, entry, store.Format(now), to, store.Format(now), to, to, upTo, store.Format(now), id,
		after, archived)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if entry != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO session_recap_entries (session_id, from_seq, to_seq, text,
			created_at) VALUES (?, ?, ?, ?, ?)`, id, after+1, to, entry, store.Format(now)); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// RecapPostpone implements Store.
func (s SQL) RecapPostpone(ctx context.Context, id string, after int64, now time.Time) error {
	// The cursor is the guard: another run that stored this delta meanwhile has already dealt with the stamp.
	_, err := s.DB.ExecContext(ctx, `UPDATE sessions SET recap_pending_at = ?
		WHERE id = ? AND recap_seq = ? AND archived_at IS NULL`, store.Format(now), id, after)
	return err
}

// RecapEntries implements Store.
func (s SQL) RecapEntries(ctx context.Context, sessionID string) ([]RecapEntry, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, session_id, from_seq, to_seq, text, created_at
		FROM session_recap_entries WHERE session_id = ? ORDER BY to_seq, id`, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []RecapEntry{}
	for rows.Next() {
		var e RecapEntry
		var created string
		if err := rows.Scan(&e.ID, &e.SessionID, &e.FromSeq, &e.ToSeq, &e.Text, &created); err != nil {
			return nil, err
		}
		e.CreatedAt = store.Parse(created)
		out = append(out, e)
	}
	return out, rows.Err()
}

// OwnerAsked implements Store.
func (s SQL) OwnerAsked(ctx context.Context, id string, seq int64) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE sessions SET owner_ask_seq = max(owner_ask_seq, ?) WHERE id = ?`, seq, id)
	return affected(res, err, "session "+id)
}

// MarkSeen implements Store.
func (s SQL) MarkSeen(ctx context.Context, id string, seq int64) error {
	// A mark that clears unseen stamps unsettled_at: the idle rule counts its days from when the owner looked.
	res, err := s.DB.ExecContext(ctx, `UPDATE sessions SET seen_seq = max(seen_seq, ?),
		unsettled_at = CASE WHEN unseen = 1 AND ? >= last_seq THEN ? ELSE unsettled_at END,
		unseen = CASE WHEN ? >= last_seq THEN 0 ELSE unseen END WHERE id = ?`,
		seq, seq, store.Format(time.Now()), seq, id)
	return affected(res, err, "session "+id)
}

// Archive implements Store. A row without a recap has no entries either: its cursor goes back to 0, so the stages
// skipped as too short while it was live count in the final pass. Accepted: a stage the live pass skipped for an
// input fault goes to the helper again and its failure ladder restarts; rare, and bounded by the same skip.
// A child gets no recap: its final pass is closed at once, so nothing reads its log once that is dropped.
func (s SQL) Archive(ctx context.Context, id string, cleanupPending bool) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE sessions SET archived_at = ?, cleanup_pending = ?,
		recap_closed = (parent_id IS NOT NULL), recap_seq = CASE WHEN recap = '' THEN 0 ELSE recap_seq END
		WHERE id = ? AND archived_at IS NULL`,
		store.Format(time.Now()), cleanupPending, id)
	return affected(res, err, "session "+id)
}

// CloseRecap implements Store.
func (s SQL) CloseRecap(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE sessions SET recap_closed = 1 WHERE id = ?`, id)
	return affected(res, err, "session "+id)
}

// CleanedUp implements Store.
func (s SQL) CleanedUp(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE sessions SET cleanup_pending = 0 WHERE id = ?`, id)
	return affected(res, err, "session "+id)
}

// CleanupAgain implements Store.
func (s SQL) CleanupAgain(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE sessions SET cleanup_pending = 1 WHERE id = ? AND archived_at IS NOT NULL`,
		id)
	return affected(res, err, "archived session "+id)
}

// LogsDue implements Store, longest archived first. A live session is never due: its log is the session. A child is
// due once its parent's log was dropped (logDue), whatever its own recap columns say: RecapDue never lists it.
func (s SQL) LogsDue(ctx context.Context, limit int) ([]Session, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM sessions
		WHERE archived_at IS NOT NULL AND cleanup_pending = 0 AND log_dropped = 0
			AND (parent_id IS NULL AND recap_closed = 1
				OR EXISTS (SELECT 1 FROM sessions p WHERE p.id = sessions.parent_id AND p.log_dropped = 1))
		ORDER BY archived_at, id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Session
	for rows.Next() {
		se, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, se)
	}
	return out, rows.Err()
}

// LogDropped implements Store.
func (s SQL) LogDropped(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE sessions SET log_dropped = 1 WHERE id = ? AND archived_at IS NOT NULL`,
		id)
	return affected(res, err, "archived session "+id)
}

// HoldSettings implements Store.
func (s SQL) HoldSettings(ctx context.Context, p PendingSettings) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `UPDATE sessions SET model = CASE WHEN ? = '' THEN model ELSE ? END,
		effort = CASE WHEN ? = '' THEN effort ELSE ? END, mode = CASE WHEN ? = '' THEN mode ELSE ? END, updated_at = ?
		WHERE id = ?`, p.Model, p.Model, p.Effort, p.Effort, p.Mode, p.Mode, store.Format(time.Now()), p.SessionID)
	if err := affected(res, err, "session "+p.SessionID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO session_pending_settings (session_id, cmd_id, model, effort, mode)
		VALUES (?, ?, ?, ?, ?)`, p.SessionID, p.CmdID, p.Model, p.Effort, p.Mode); err != nil {
		return err
	}
	return tx.Commit()
}

// PendingSettings implements Store.
func (s SQL) PendingSettings(ctx context.Context, id string) ([]PendingSettings, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT seq, cmd_id, model, effort, mode FROM session_pending_settings
		WHERE session_id = ? ORDER BY seq`, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []PendingSettings
	for rows.Next() {
		p := PendingSettings{SessionID: id}
		if err := rows.Scan(&p.Seq, &p.CmdID, &p.Model, &p.Effort, &p.Mode); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DropPendingSettings implements Store.
func (s SQL) DropPendingSettings(ctx context.Context, id, cmdID string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM session_pending_settings WHERE session_id = ? AND cmd_id = ?`,
		id, cmdID)
	return err
}

// Delete implements Store; the worktree rows go with the session (ON DELETE CASCADE).
func (s SQL) Delete(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	return affected(res, err, "session "+id)
}

const wtCols = `id, session_id, repo_id, branch, path, base_ref, base_sha, created_at, updated_at`

// Worktrees implements Store, in creation order.
func (s SQL) Worktrees(ctx context.Context, sessionID string) ([]Worktree, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+wtCols+` FROM session_worktrees WHERE session_id = ?
		ORDER BY created_at, rowid`, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []Worktree
	for rows.Next() {
		var w Worktree
		var created, updated string
		if err := rows.Scan(&w.ID, &w.SessionID, &w.RepoID, &w.Branch, &w.Path, &w.BaseRef, &w.BaseSHA, &created,
			&updated); err != nil {
			return nil, err
		}
		w.CreatedAt, w.UpdatedAt = store.Parse(created), store.Parse(updated)
		out = append(out, w)
	}
	return out, rows.Err()
}

func addWorktree(ctx context.Context, ex interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, w Worktree) error {
	_, err := ex.ExecContext(ctx, `INSERT INTO session_worktrees (id, session_id, repo_id, branch, path, base_ref, base_sha)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, w.ID, w.SessionID, w.RepoID, w.Branch, w.Path, w.BaseRef, w.BaseSHA)
	return err
}

// SetBaseSHA implements Store.
func (s SQL) SetBaseSHA(ctx context.Context, id, sha string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE session_worktrees SET base_sha = ?, updated_at = ? WHERE id = ?`, sha,
		store.Format(time.Now()), id)
	return affected(res, err, "worktree "+id)
}
