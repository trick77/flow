package egress

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/store"
)

// LogKeep is how long the target log keeps a day.
const LogKeep = 30 * 24 * time.Hour

// maxPending bounds the rows the recorder holds between flushes: a loop over random names makes one per name. Beyond
// it new rows are counted as dropped until the next flush.
const maxPending = 10_000

// LogStore keeps the target log.
type LogStore interface {
	// Add adds each row's count to the stored row of its key (day, host, port, verdict, project), widening its first
	// and last seen, or stores it as new; all or none.
	Add(ctx context.Context, rows []LogRow) error
	// Prune removes the days before day (YYYY-MM-DD).
	Prune(ctx context.Context, day string) (int64, error)
	// Forget removes the rows of every host and port match takes that were last seen at or before before.
	Forget(ctx context.Context, match func(host string, port int) bool, before time.Time) (int64, error)
}

// forgetKeep is how long a forget still drops late entries: a connection decided before it is recorded after its
// hold and its address lookup, well within this.
const forgetKeep = 2 * time.Minute

// forget is one Recorder.Forget: what it matches, from when back, and whether the store has done it yet.
type forget struct {
	match  func(host string, port int) bool
	at     time.Time
	stored bool
}

// Entry is one connection's decision.
type Entry struct {
	Host      string
	Port      int
	Verdict   Verdict
	ProjectID string
	// At is when it was recorded, its row's last seen. Since is when it came in, its row's first seen (zero: At):
	// earlier for a connection held for a question. Decided is when its verdict was made, what a forget compares
	// (zero: At).
	At, Since, Decided time.Time
}

type logKey struct {
	day, host string
	port      int
	verdict   Verdict
	project   string
}

// Recorder aggregates entries in memory and writes them in batches: SQLite sees one transaction per flush, not one
// write per connection.
type Recorder struct {
	Store LogStore
	Log   *slog.Logger
	// Every is the flush interval (0: 30 s).
	Every time.Duration
	// Flushed is told after Run's flush wrote rows (not the final one); it must not block. nil: none.
	Flushed func()

	// wmu orders the writes: a forget never runs while a flush holds rows outside mu, or those would land after it.
	wmu     sync.Mutex
	mu      sync.Mutex
	pending map[logKey]*LogRow
	// writing is the rows a flush has taken from pending and not stored yet: Pending still has them.
	writing []LogRow
	dropped int
	forgets []forget
}

// Forget drops the log of every host and port match takes up to at, what is pending, what is stored and an entry
// decided by then that comes late: a removed rule's verdicts, and those from before it, are no history the host is
// judged by (a host unblocked is not shown refused). A row seen after at stays: its newest verdict is the policy's
// since. A failed store delete is tried again at the next flush.
func (r *Recorder) Forget(ctx context.Context, match func(host string, port int) bool, at time.Time) error {
	r.wmu.Lock()
	defer r.wmu.Unlock()
	r.mu.Lock()
	r.forgets = slices.DeleteFunc(r.forgets, func(f forget) bool { return f.stored && at.Sub(f.at) > forgetKeep })
	r.forgets = append(r.forgets, forget{match: match, at: at})
	for k, row := range r.pending {
		if !row.LastSeen.After(at) && match(k.host, k.port) {
			delete(r.pending, k)
		}
	}
	r.mu.Unlock()
	return r.storeForgets(ctx)
}

// storeForgets has the store do the forgets it has not done yet. wmu held: only its holder changes the list, so the
// indexes stay; mu guards the flag against Record's reads.
func (r *Recorder) storeForgets(ctx context.Context) error {
	var errs []error
	for i := range r.forgets {
		r.mu.Lock()
		f := r.forgets[i]
		r.mu.Unlock()
		if f.stored {
			continue
		}
		if _, err := r.Store.Forget(ctx, f.match, f.at); err != nil {
			errs = append(errs, err)
			continue
		}
		r.mu.Lock()
		r.forgets[i].stored = true
		r.mu.Unlock()
	}
	return errors.Join(errs...)
}

// Record counts e. An entry a forget since its decision takes is dropped.
func (r *Recorder) Record(e Entry) {
	at := e.At.UTC()
	first, decided := at, at
	if !e.Since.IsZero() && e.Since.Before(at) {
		first = e.Since.UTC()
	}
	if !e.Decided.IsZero() {
		decided = e.Decided
	}
	k := logKey{day: at.Format(time.DateOnly), host: e.Host, port: e.Port, verdict: e.Verdict, project: e.ProjectID}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, f := range r.forgets {
		if !decided.After(f.at) && f.match(e.Host, e.Port) {
			return
		}
	}
	if r.pending == nil {
		r.pending = map[logKey]*LogRow{}
	}
	if row, ok := r.pending[k]; ok {
		row.Count++
		row.FirstSeen, row.LastSeen = minTime(row.FirstSeen, first), maxTime(row.LastSeen, at)
		return
	}
	if len(r.pending) >= maxPending {
		r.dropped++
		return
	}
	r.pending[k] = &LogRow{Day: k.day, Host: e.Host, Port: e.Port, Verdict: e.Verdict, ProjectID: e.ProjectID,
		Count: 1, FirstSeen: first, LastSeen: at}
}

// Pending is a copy of the rows recorded and not written yet, those a running flush writes included; a key can be
// there twice then.
func (r *Recorder) Pending() []LogRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]LogRow, 0, len(r.pending)+len(r.writing))
	out = append(out, r.writing...)
	for _, row := range r.pending {
		out = append(out, *row)
	}
	return out
}

// Flush writes what was recorded since the last flush, and tries the forgets the store failed again. Rows a failed
// write held are kept for the next one.
func (r *Recorder) Flush(ctx context.Context) error {
	_, err := r.flush(ctx)
	return err
}

// flush is Flush; wrote: rows were written.
func (r *Recorder) flush(ctx context.Context) (wrote bool, _ error) {
	r.wmu.Lock()
	defer r.wmu.Unlock()
	ferr := r.storeForgets(ctx) // the pending rows are past every forget already: writing them stays right
	r.mu.Lock()
	r.forgets = slices.DeleteFunc(r.forgets, func(f forget) bool { return f.stored && time.Since(f.at) > forgetKeep })
	rows, dropped := make([]LogRow, 0, len(r.pending)), r.dropped
	for _, row := range r.pending {
		rows = append(rows, *row)
	}
	r.pending, r.writing, r.dropped = nil, rows, 0
	r.mu.Unlock()
	if dropped > 0 {
		r.Log.Warn("egress log rows dropped, too many distinct targets between two writes", "dropped", dropped)
	}
	if len(rows) == 0 {
		return false, ferr
	}
	err := r.Store.Add(ctx, rows)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.writing = nil
	if err != nil {
		for _, row := range rows {
			r.mergeLocked(row)
		}
		return false, errors.Join(ferr, err)
	}
	return true, ferr
}

func (r *Recorder) mergeLocked(row LogRow) {
	if r.pending == nil {
		r.pending = map[logKey]*LogRow{}
	}
	k := logKey{day: row.Day, host: row.Host, port: row.Port, verdict: row.Verdict, project: row.ProjectID}
	if p, ok := r.pending[k]; ok {
		p.Count += row.Count
		p.FirstSeen, p.LastSeen = minTime(p.FirstSeen, row.FirstSeen), maxTime(p.LastSeen, row.LastSeen)
		return
	}
	if len(r.pending) >= maxPending {
		r.dropped++
		return
	}
	r.pending[k] = &row
}

// Run flushes every Every and prunes days older than LogKeep once a day, until ctx ends; then it flushes once more,
// bounded, so a shutdown keeps what was recorded.
func (r *Recorder) Run(ctx context.Context) {
	every := r.Every
	if every <= 0 {
		every = 30 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	var pruned string
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if err := r.Flush(fctx); err != nil {
				r.Log.Warn("final egress log write failed", logging.Err(err))
			}
			return
		case <-t.C:
		}
		wrote, err := r.flush(ctx)
		if err != nil {
			r.Log.Warn("egress log write failed", logging.Err(err))
		}
		if wrote && r.Flushed != nil {
			r.Flushed()
		}
		if today := time.Now().UTC().Format(time.DateOnly); today != pruned {
			cut := time.Now().UTC().Add(-LogKeep).Format(time.DateOnly)
			if n, err := r.Store.Prune(ctx, cut); err != nil {
				r.Log.Warn("egress log prune failed", logging.Err(err))
			} else {
				pruned = today
				if n > 0 {
					r.Log.Info("egress log pruned", "count", n, "before", cut)
				}
			}
		}
	}
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// SQL is the LogStore on Flow's database.
type SQL struct{ DB *sql.DB }

var _ LogStore = SQL{}

// Add implements LogStore. A project deleted since the entry was recorded stores as none.
func (s SQL) Add(ctx context.Context, rows []LogRow) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, row := range rows {
		project := sql.NullString{String: row.ProjectID, Valid: row.ProjectID != ""}
		if project.Valid {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM projects WHERE id = ?`, row.ProjectID).
				Scan(&n); err != nil {
				return err
			}
			project.Valid = n > 0
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO egress_log (day, host, port, verdict, project_id, count,
			first_seen, last_seen) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (day, host, port, verdict, coalesce(project_id, '')) DO UPDATE SET
			count = count + excluded.count, first_seen = min(first_seen, excluded.first_seen),
			last_seen = max(last_seen, excluded.last_seen)`, row.Day, row.Host, row.Port, string(row.Verdict),
			project, row.Count, store.Format(row.FirstSeen), store.Format(row.LastSeen)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Prune implements LogStore.
func (s SQL) Prune(ctx context.Context, day string) (int64, error) {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM egress_log WHERE day < ?`, day)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Forget implements LogStore.
func (s SQL) Forget(ctx context.Context, match func(host string, port int) bool, before time.Time) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	q, err := tx.QueryContext(ctx, `SELECT DISTINCT host, port FROM egress_log`)
	if err != nil {
		return 0, err
	}
	var gone []hostPort
	for q.Next() {
		var host string
		var port int
		if err := q.Scan(&host, &port); err != nil {
			_ = q.Close()
			return 0, err
		}
		if match(host, port) {
			gone = append(gone, hostPort{host, port})
		}
	}
	if err := cmp.Or(q.Err(), q.Close()); err != nil {
		return 0, err
	}
	var n int64
	for _, k := range gone {
		res, err := tx.ExecContext(ctx, `DELETE FROM egress_log WHERE host = ? AND port = ? AND last_seen <= ?`,
			k.host, k.port, store.Format(before))
		if err != nil {
			return 0, err
		}
		m, _ := res.RowsAffected()
		n += m
	}
	return n, tx.Commit()
}

// rows reads the log rows from day on ("": all), newest day first.
func (s SQL) rows(ctx context.Context, day string) ([]LogRow, error) {
	q, err := s.DB.QueryContext(ctx, `SELECT day, host, port, verdict, coalesce(project_id, ''), count, first_seen,
		last_seen FROM egress_log WHERE day >= ? ORDER BY day DESC, host, port, verdict, project_id`, day)
	if err != nil {
		return nil, err
	}
	defer func() { _ = q.Close() }()
	var out []LogRow
	for q.Next() {
		var r LogRow
		var verdict, first, last string
		if err := q.Scan(&r.Day, &r.Host, &r.Port, &verdict, &r.ProjectID, &r.Count, &first, &last); err != nil {
			return nil, err
		}
		r.Verdict, r.FirstSeen, r.LastSeen = Verdict(verdict), store.Parse(first), store.Parse(last)
		out = append(out, r)
	}
	return out, q.Err()
}
