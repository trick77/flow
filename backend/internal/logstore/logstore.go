// Package logstore keeps the server's own log: every slog record from info up, redacted, in the log_records table
// (bounded by age and row count), and the last raw stderr lines in memory. Records carry an area, the part of the
// server that logged them.
package logstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/trick77/flow/internal/store"
)

// Defaults for zero Options fields.
const (
	DefaultRingSize = 5000
	DefaultKeep     = 14 * 24 * time.Hour
	DefaultMaxRows  = 50000
)

const (
	// queueSize bounds the records waiting for the writer; past it they are dropped and counted.
	queueSize = 4096
	// batchSize records queued make the writer insert before its tick.
	batchSize = 256
	// flushEvery is the writer's tick.
	flushEvery = time.Second
	// pruneEvery is how often the writer applies Keep and MaxRows after its start.
	pruneEvery = time.Hour
	// closeTimeout bounds the final flush at Close.
	closeTimeout = 10 * time.Second
)

// errOut receives the writer's own failures: never slog, whose records would come back through the writer.
var errOut io.Writer = os.Stderr

// Options configures a Store.
type Options struct {
	// RingSize is how many stderr lines Ring holds.
	RingSize int
	// Keep is how long a stored record is kept.
	Keep time.Duration
	// MaxRows bounds the stored records; the oldest go first.
	MaxRows int
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// OnStored is called once per committed batch, from the writer goroutine, with the batch's highest id and highest
	// level. Once per batch, not per record: a batch of up to batchSize frames would overflow every SSE subscriber's
	// buffer, and that drops the other app events too. SetOnStored replaces it.
	OnStored func(maxID int64, maxLevel slog.Level)
}

// Store queues records from its Handler and, once attached to the database, writes them in batches.
type Store struct {
	o        Options
	ring     *Ring
	queue    chan pending
	dropped  atomic.Int64
	onStored atomic.Pointer[func(maxID int64, maxLevel slog.Level)]
	// db is the database once attached; nil before Attach.
	db atomic.Pointer[sql.DB]

	once sync.Once
	stop chan struct{}
	done chan struct{}
	// attached is set by Attach; Close waits for the writer only then.
	attached atomic.Bool
}

// pending is a record waiting for the writer, with its slog level for OnStored.
type pending struct {
	level slog.Level
	rec   Record
}

// New is a store with o's sizes (zero fields take the defaults). Its handler queues from the start; nothing is
// written before Attach.
func New(o Options) *Store {
	if o.RingSize <= 0 {
		o.RingSize = DefaultRingSize
	}
	if o.Keep <= 0 {
		o.Keep = DefaultKeep
	}
	if o.MaxRows <= 0 {
		o.MaxRows = DefaultMaxRows
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	s := &Store{o: o, ring: NewRing(o.RingSize), queue: make(chan pending, queueSize),
		stop: make(chan struct{}), done: make(chan struct{})}
	s.SetOnStored(o.OnStored)
	return s
}

// SetOnStored makes fn the call for every committed batch (nil: none), as Options.OnStored; meant before Attach, safe
// at any time.
func (s *Store) SetOnStored(fn func(maxID int64, maxLevel slog.Level)) {
	if fn == nil {
		s.onStored.Store(nil)
		return
	}
	s.onStored.Store(&fn)
}

// Ring is the store's line ring, for the server's stderr writer.
func (s *Store) Ring() *Ring { return s.ring }

func (s *Store) now() time.Time { return s.o.Now() }

// enqueue queues p without ever blocking: with the queue full it is dropped and counted.
func (s *Store) enqueue(p pending) {
	select {
	case s.queue <- p:
	default:
		s.dropped.Add(1)
	}
}

// Attach starts the single writer on db: it prunes, then inserts the queued records every second or every batchSize
// records, and prunes hourly. Call it once. The writer ends at Close, not with ctx (records logged during the
// shutdown still reach the database); ctx's values carry to its statements.
func (s *Store) Attach(ctx context.Context, db *sql.DB) {
	if !s.attached.CompareAndSwap(false, true) {
		return
	}
	s.db.Store(db)
	go s.run(context.WithoutCancel(ctx), db)
}

// Close stops the writer after a final flush of what is queued and waits for it; call it before the database
// closes. Without Attach it does nothing.
func (s *Store) Close() {
	s.once.Do(func() { close(s.stop) })
	if s.attached.Load() {
		<-s.done
	}
}

func (s *Store) run(ctx context.Context, db *sql.DB) {
	defer close(s.done)
	s.prune(ctx, db)
	tick := time.NewTicker(flushEvery)
	defer tick.Stop()
	prune := time.NewTicker(pruneEvery)
	defer prune.Stop()
	batch := make([]pending, 0, batchSize)
	for {
		select {
		case p := <-s.queue:
			batch = append(batch, p)
			if len(batch) >= batchSize {
				batch = s.flush(ctx, db, batch)
			}
		case <-tick.C:
			batch = s.flush(ctx, db, batch)
		case <-prune.C:
			batch = s.flush(ctx, db, batch)
			s.prune(ctx, db)
		case <-s.stop:
			ctx, cancel := context.WithTimeout(ctx, closeTimeout)
			defer cancel()
			s.drain(ctx, db, batch)
			return
		}
	}
}

// drain is the final flush: batch and everything still queued.
func (s *Store) drain(ctx context.Context, db *sql.DB, batch []pending) {
	for {
		select {
		case p := <-s.queue:
			batch = append(batch, p)
			if len(batch) >= batchSize {
				batch = s.flush(ctx, db, batch)
			}
		default:
			s.flush(ctx, db, batch)
			return
		}
	}
}

// flush inserts batch, plus a record of the drops since the last flush, in one transaction and calls OnStored once
// for all of them; returns batch emptied for reuse. A failed insert loses the batch and says so on stderr once; the
// drop count goes back, so the next flush that succeeds still reports it.
func (s *Store) flush(ctx context.Context, db *sql.DB, batch []pending) []pending {
	n := s.dropped.Swap(0)
	if n > 0 {
		batch = append(batch, pending{level: slog.LevelWarn, rec: Record{At: s.now(), Level: levelName(slog.LevelWarn),
			Area: defaultArea, Msg: "log records dropped", Attrs: map[string]string{"count": fmt.Sprint(n)}}})
	}
	if len(batch) == 0 {
		return batch
	}
	maxID, err := insert(ctx, db, batch)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "logstore: %d log records not stored: %v\n", len(batch), err)
		s.dropped.Add(n)
		return batch[:0]
	}
	if fn := s.onStored.Load(); fn != nil {
		maxLevel := batch[0].level
		for _, p := range batch[1:] {
			maxLevel = max(maxLevel, p.level)
		}
		(*fn)(maxID, maxLevel)
	}
	clear(batch)
	return batch[:0]
}

// insert writes batch in one transaction and returns the highest new id.
func insert(ctx context.Context, db *sql.DB, batch []pending) (maxID int64, err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO log_records (at, level, area, msg, attrs, project, sandbox, session)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, err
	}
	defer func() { _ = stmt.Close() }()
	for _, p := range batch {
		r := p.rec
		attrs := "{}"
		if len(r.Attrs) > 0 {
			if attrs, err = marshalAttrs(r.Attrs); err != nil {
				return 0, err
			}
		}
		res, err := stmt.ExecContext(ctx, store.Format(r.At), r.Level, r.Area, r.Msg, attrs,
			nullString(r.Project), nullString(r.Sandbox), nullString(r.Session))
		if err != nil {
			return 0, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return 0, err
		}
		maxID = max(maxID, id)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return maxID, nil
}

// marshalAttrs is attrs as stored JSON, without the HTML escaping of <, > and &: the stored text stays readable as
// logged.
func marshalAttrs(attrs map[string]string) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(attrs); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

func nullString(s *string) sql.NullString {
	if s == nil {
		return sql.NullString{}
	}
	return sql.NullString{String: *s, Valid: true}
}

// prune drops the records older than Keep, then all but the newest MaxRows. A failure says so on stderr.
func (s *Store) prune(ctx context.Context, db *sql.DB) {
	if _, err := db.ExecContext(ctx, `DELETE FROM log_records WHERE at < ?`,
		store.Format(s.now().Add(-s.o.Keep))); err != nil {
		_, _ = fmt.Fprintf(errOut, "logstore: pruning log records by age: %v\n", err)
		return
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM log_records WHERE id <= (SELECT id FROM log_records
		ORDER BY id DESC LIMIT 1 OFFSET ?)`, s.o.MaxRows); err != nil {
		_, _ = fmt.Fprintf(errOut, "logstore: pruning log records by count: %v\n", err)
	}
}
