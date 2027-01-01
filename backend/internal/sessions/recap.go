package sessions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/helper"
	"github.com/trick77/flow/internal/sandboxwait"
)

const (
	// DefaultRecapQuiet is how long a session stays quiet before its finished turns are recapped when RecapQuiet is
	// 0: an owner still at it would get an entry per message (DefaultRecapEvery takes their finished turns anyway).
	DefaultRecapQuiet = 15 * time.Minute
	// DefaultRecapEvery is how long finished turns wait before a recap in a session that never goes quiet, and how
	// often a turn still running is recapped once it is that old: what it logged since the cursor, from its first
	// look on at most one entry or look an interval. A small slice alone waits for what follows it.
	DefaultRecapEvery = 15 * time.Minute
	// DefaultRecapTick is how often RunRecap looks when RecapTick is 0.
	DefaultRecapTick = time.Minute
)

const (
	// recapParallel is how many sessions one pass recaps at a time: each holds a helper call.
	recapParallel = 2
	// recapMaxChunks bounds the calls of one run; the rest of a long delta waits for the next pass.
	recapMaxChunks = 5
	// recapSmallRunes: a chunk with less owner and agent text than this, and no commit or pull request, is no stage
	// worth an entry. Its cursor still moves, so the pass does not read the same turns every minute; unless it is the
	// last in a session still at work, or a running turn's slice: those wait an interval for what follows.
	recapSmallRunes = 200
	// recapMaxShrink is the highest power of two the budget is divided by after input faults.
	recapMaxShrink = 3
	// recapPauseAfter failures of one kind in a row pause a session, for recapPauses in turn.
	recapPauseAfter = 3
	// recapStateTTL drops a session's failure state not touched for this long: a deleted session's goes with it.
	recapStateTTL = 7 * 24 * time.Hour
)

// recapReadWait bounds one read of a session's log delta (a var: tests shorten it).
var recapReadWait = 30 * time.Second

// recapFinalReadWait bounds one read of an archived session's final pass: it must reach the log's end in one read
// when no turn ended (a var: tests shorten it).
var recapFinalReadWait = 2 * time.Minute

// recapPauses are the pauses after recapPauseAfter failures on one cursor. A stage the model fails on through all of
// them for its input (unusable, refused, filtered) is skipped by the next run: it would otherwise hold back every
// later turn and repeat a paid call for good. A helper outage or an unreadable log stays at the last pause instead:
// the stage is fine, it must not be lost.
var recapPauses = []time.Duration{10 * time.Minute, time.Hour, 6 * time.Hour}

// recapSkipAfter is the input fault count on one cursor at which the next run skips the first stage.
var recapSkipAfter = recapPauseAfter + len(recapPauses)

// recapCloseAfterReads is the failed read count on one cursor at which an archived session's final pass closes: a log
// that stayed unreadable through every pause would otherwise keep the row due for good.
var recapCloseAfterReads = recapPauseAfter + len(recapPauses)

// recapFail is a session's failures on the cursor seq since its last recap, each kind counted in a row: input
// faults shrink the next call's budget and lead to the skip; other helper failures, failed reads and failures of the
// store only pause. until is the pause, at the last change (for recapStateTTL).
type recapFail struct {
	seq    int64
	input  int
	helper int
	reads  int
	store  int
	until  time.Time
	at     time.Time
}

// recapFailKind is what failed.
type recapFailKind int

const (
	recapInputFault recapFailKind = iota
	recapHelperFailed
	recapReadFailed
	recapStoreFault
)

// recapTurn is one finished turn's items; to is the seq of its turn.ended. said counts the runes of every top-level
// text of the agent in the turn, not only the last one that became an item: a long turn says most of it on the way.
// running: the turn still runs, to is the last seq read of it. end, set on the head turn only (the one the cursor
// stands inside, recapFolder.head), says how it ended: the item recapOne adds when an earlier entry found it running.
type recapTurn struct {
	items   []helper.RecapItem
	to      int64
	said    int
	running bool
	end     *helper.RecapItem
}

// recapChunk is the turns one call covers, up to to; said is the sum of theirs. running: its last turn still runs.
// end and headLen: the head turn's end item and its count of items, which come first (the head turn is the first read).
type recapChunk struct {
	items   []helper.RecapItem
	to      int64
	said    int
	running bool
	end     *helper.RecapItem
	headLen int
}

// recapStore is what the recap pass reads and writes (Store holds it).
type recapStore interface {
	RecapDue(ctx context.Context, quietBefore, pendingBefore time.Time) ([]Session, error)
	RecapEntries(ctx context.Context, sessionID string) ([]RecapEntry, error)
	AddRecap(ctx context.Context, id string, archived bool, after, to, upTo int64, entry, recap string, now time.Time) (
		applied bool, err error)
	RecapPostpone(ctx context.Context, id string, after int64, now time.Time) error
	CloseRecap(ctx context.Context, id string) error
}

// recapRunner recaps the sessions that are due. Everything but fails is set once, before its first pass
// (Service.recaps).
type recapRunner struct {
	wired       sync.Once
	recapper    Recapper
	store       recapStore
	quiet, tick time.Duration
	log         *slog.Logger
	now         func() time.Time
	// warm is the flowd of a sandbox that runs, never starting one (Sandboxes.Warm).
	warm func(ctx context.Context) (flowdproto.API, error)
	// publish tells the browsers a session changed.
	publish func(ctx context.Context, id string)
	// dropLog removes an archived session's log once nothing reads it any more (Service.dropLogOf).
	dropLog func(ctx context.Context, api flowdproto.API, id string)
	// kickSearch has the archive search take in a session whose final pass closed (Service.kickSearch).
	kickSearch func()

	// running holds the loop GoRecap started (WaitRecap waits for it).
	running sync.WaitGroup

	// mu guards fails and is held for the map alone: never across a call to a field above, some of which take the
	// Service's mutex.
	mu sync.Mutex
	// fails is each session's failures on its cursor, kept while the owner works on (the session leaves the due list)
	// and dropped once the cursor moved or it is older than recapStateTTL; in memory only: a restart asks again with
	// the full budget.
	fails map[string]recapFail
}

// recaps is the service's recap pass, wired from the service's fields on first use: they are set after the service is
// made (the helper model comes late), and never once it runs. Callers check Recaps first.
func (s *Service) recaps() *recapRunner {
	r := &s.recapWork
	r.wired.Do(func() {
		r.recapper, r.store, r.log, r.now = s.Recaps, s.Store, s.Log, s.now
		r.quiet, r.tick = cmp.Or(s.RecapQuiet, DefaultRecapQuiet), cmp.Or(s.RecapTick, DefaultRecapTick)
		r.warm, r.publish, r.dropLog = s.Sandboxes.Warm, s.Publish, s.dropLogOf
		r.kickSearch = s.kickSearch
	})
	return r
}

// kickSearch kicks Search, when there is one.
func (s *Service) kickSearch() {
	if s.Search != nil {
		s.Search.Kick()
	}
}

// RunRecap runs RecapPass at once and then every RecapTick until ctx ends; at once returns without Recaps. A failed
// pass is logged and the next one tries again.
func (s *Service) RunRecap(ctx context.Context) {
	if s.Recaps != nil {
		s.recaps().run(ctx)
	}
}

// GoRecap runs RunRecap in the background, held for WaitRecap.
func (s *Service) GoRecap(ctx context.Context) { s.recapWork.running.Go(func() { s.RunRecap(ctx) }) }

// WaitRecap waits for the RunRecap that GoRecap started to return (after its ctx ended): no write of it lands after
// the database closed.
func (s *Service) WaitRecap() { s.recapWork.running.Wait() }

// RecapPass recaps the sessions that are due; it returns how many entries it stored, none without Recaps.
func (s *Service) RecapPass(ctx context.Context) (int, error) {
	if s.Recaps == nil {
		return 0, nil
	}
	return s.recaps().pass(ctx)
}

// run is RunRecap's loop.
func (r *recapRunner) run(ctx context.Context) {
	t := time.NewTicker(r.tick)
	defer t.Stop()
	for {
		if n, err := r.pass(ctx); err != nil {
			if ctx.Err() == nil {
				r.log.Warn("recap sessions", logging.Err(err))
			}
		} else if n > 0 {
			r.log.Debug("recapped sessions", "entries", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// pass is one RecapPass. What is due comes from the database every pass, so a restart loses nothing. The log is only
// readable in a warm sandbox, and the pass never starts one.
func (r *recapRunner) pass(ctx context.Context) (int, error) {
	api, err := r.warm(ctx)
	if sandboxwait.NotRunning(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	// Archived sessions are listed at once: their log stays readable while the sandbox is warm until their final
	// pass closes, and no follower exists for them.
	due, err := r.store.RecapDue(ctx, r.now().Add(-r.quiet), r.now().Add(-DefaultRecapEvery))
	if err != nil {
		return 0, err
	}
	run := r.recapPick(due)
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		total int
	)
	slots := make(chan struct{}, recapParallel)
	for _, se := range run {
		if ctx.Err() != nil {
			break
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			n := r.recapOne(ctx, api, se)
			mu.Lock()
			total += n
			mu.Unlock()
		})
	}
	wg.Wait()
	return total, ctx.Err()
}

// recapInTurn: the live session's running turn is due itself, RecapDue's arm for it: running since before, logged
// past the cursor, and neither an entry (recap_at) nor a look (recap_pending_at: a postponement, a cursor moved into
// the turn) after before. Its run reads past turn_end_seq to the log's end. All of it is on the row, so a restart
// neither repeats a look nor brings every running turn at once. Status failed with turn_started_at is a turn a
// sandbox stop cut off (turnCutOff; the host sets failed only at a turn's end): it runs no more, and its lost
// turn.ended comes with the next bring-up (CloseLostTurns), after which the ordinary rule recaps it.
func recapInTurn(se Session, before time.Time) bool {
	notAfter := func(t *time.Time) bool { return t == nil || !t.After(before) }
	return se.ArchivedAt == nil && se.TurnStartedAt != nil && !se.TurnStartedAt.After(before) &&
		se.Status != string(event.SessionStatusFailed) && se.LastSeq > se.RecapSeq && notAfter(se.RecapAt) &&
		notAfter(se.RecapPendingAt)
}

// recapPick prunes the failure state counted on another cursor than the due one or older than recapStateTTL, and
// returns the due sessions not paused. A session that left the due list keeps its failures: it comes back when a turn
// ends or its pending turn's interval runs out, and its count must still reach the pause and the skip.
func (r *recapRunner) recapPick(due []Session) []Session {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	cursor := make(map[string]int64, len(due))
	for _, se := range due {
		cursor[se.ID] = se.RecapSeq
	}
	for id, f := range r.fails {
		if seq, ok := cursor[id]; (ok && seq != f.seq) || now.Sub(f.at) > recapStateTTL {
			delete(r.fails, id)
		}
	}
	var run []Session
	for _, se := range due {
		if !now.Before(r.fails[se.ID].until) {
			run = append(run, se)
		}
	}
	return run
}

// recapFailures is the session's failure state on cursor seq; zero for none or one counted on another cursor.
func (r *recapRunner) recapFailures(id string, seq int64) recapFail {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.fails[id]; ok && f.seq == seq {
		return f
	}
	return recapFail{seq: seq}
}

// recapFailed counts a failure of kind on cursor seq; from the recapPauseAfter-th of a kind in a row the session
// pauses. Input faults stop pausing once they went through every pause (the next run skips the stage); the other
// kinds stay at the last pause. Nothing reaches the owner: one Warn when a pause starts.
func (r *recapRunner) recapFailed(id string, seq int64, kind recapFailKind, why error) {
	now := r.now()
	r.mu.Lock()
	if r.fails == nil {
		r.fails = map[string]recapFail{}
	}
	f := r.fails[id]
	if f.seq != seq {
		f = recapFail{seq: seq}
	}
	var n int
	switch kind {
	case recapInputFault:
		f.input++
		f.helper = 0 // the call itself worked
		n = f.input
	case recapHelperFailed:
		f.helper++
		n = f.helper
	case recapReadFailed:
		f.reads++
		n = f.reads
	case recapStoreFault:
		f.store++
		n = f.store
	}
	f.at, f.until = now, time.Time{}
	if n >= recapPauseAfter && (kind != recapInputFault || n < recapSkipAfter) {
		f.until = now.Add(recapPauses[min(n-recapPauseAfter, len(recapPauses)-1)])
	}
	r.fails[id] = f
	r.mu.Unlock()
	attrs := []any{"session", id, "kind", kind.String(), "failures", n, logging.Err(why)}
	if !f.until.IsZero() {
		r.log.Warn("session recap paused", append(attrs, "until", f.until)...)
		return
	}
	r.log.Debug("session recap failed", attrs...)
}

// recapReadOK ends a row of failed reads; the other counts stay.
func (r *recapRunner) recapReadOK(id string, seq int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if f, ok := r.fails[id]; ok && f.seq == seq && f.reads > 0 {
		f.reads = 0
		r.fails[id] = f
	}
}

func (r *recapRunner) recapSucceeded(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.fails, id)
}

func (k recapFailKind) String() string {
	switch k {
	case recapInputFault:
		return "input"
	case recapHelperFailed:
		return "helper"
	case recapStoreFault:
		return "store"
	}
	return "read"
}

var (
	// errRecapNoTurn: the log holds no turn.ended past the cursor up to the row's turn_end_seq (archived, or a
	// running turn due itself: no stage up to the log's end).
	errRecapNoTurn = errors.New("no finished turn in the log past the recap cursor")
	// errRecapNotUsed: the helper gave no usable recap; it logged why.
	errRecapNotUsed = errors.New("no usable recap")
)

// recapOne recaps the session's finished turns past its cursor in up to recapMaxChunks calls, and the slice of a
// running turn due itself (recapInTurn); the count of entries stored. Nothing is stored once ctx ended: the database closes next, and the call is redone after the restart. An
// archived session's run that read to the log's end and handled every stage closes its final pass; a run cut at
// recapMaxChunks, a failure or the end of ctx leaves it open.
func (r *recapRunner) recapOne(ctx context.Context, api flowdproto.API, se Session) int {
	fails := r.recapFailures(se.ID, se.RecapSeq)
	budget := helper.RecapDeltaRunes / (1 << min(fails.input, recapMaxShrink))
	inTurn := recapInTurn(se, r.now().Add(-DefaultRecapEvery))
	chunks, end, err := r.recapRead(ctx, api, se, budget, inTurn)
	if ctx.Err() != nil {
		return 0
	}
	if se.ArchivedAt != nil {
		switch {
		case errors.Is(err, flowdproto.ErrNotFound):
			r.log.With("part", "recap").Warn("log not found, final pass closed", "session", se.ID, logging.Err(err))
			r.recapClose(ctx, api, se.ID, se.RecapSeq)
			return 0
		case errors.Is(err, errRecapNoTurn) && end:
			r.log.With("part", "recap").Debug("nothing to recap, final pass closed", "session", se.ID,
				"from", se.RecapSeq+1)
			r.recapClose(ctx, api, se.ID, se.RecapSeq)
			return 0
		case err != nil:
			// The stream ended before the log's end, failed or ran out of time: no fault of the input, read again,
			// until the reads went through every pause.
			if fails.reads+1 >= recapCloseAfterReads {
				r.log.With("part", "recap").Warn("log unreadable through every pause, final pass closed", "session", se.ID,
					"cursor", se.RecapSeq, logging.Err(err))
				r.recapClose(ctx, api, se.ID, se.RecapSeq)
				return 0
			}
			r.recapFailed(se.ID, se.RecapSeq, recapReadFailed, err)
			return 0
		}
	} else if (errors.Is(err, errRecapNoTurn) || errors.Is(err, flowdproto.ErrNotFound)) &&
		se.TurnEndSeq <= se.RecapSeq {
		// Only the running turn lies past the cursor, and none of it is worth an entry yet (or flowd knows no log):
		// the cursor stays, the next look waits an interval. The read itself worked (it reached the log's end, or
		// flowd answered): it ends a row of failed reads, which no cursor move would prune here.
		r.recapReadOK(se.ID, se.RecapSeq)
		if err := r.store.RecapPostpone(ctx, se.ID, se.RecapSeq, r.now()); err != nil {
			r.recapStoreFailed(ctx, se.ID, se.RecapSeq, err)
		}
		return 0
	} else if errors.Is(err, errRecapNoTurn) || errors.Is(err, flowdproto.ErrNotFound) {
		// Nothing up to turn_end_seq can ever be read (no turn.ended there, or flowd knows no such session or log);
		// without the move the session would be read every pass.
		r.log.With("part", "recap").Warn("nothing readable in the log, cursor moved", "session", se.ID,
			"from", se.RecapSeq+1, "to", se.TurnEndSeq, logging.Err(err))
		if _, err := r.store.AddRecap(ctx, se.ID, false, se.RecapSeq, se.TurnEndSeq, se.TurnEndSeq, "", "",
			r.now()); err != nil {
			r.recapStoreFailed(ctx, se.ID, se.RecapSeq, err)
			return 0
		}
		r.recapSucceeded(se.ID)
		return 0
	}
	if err != nil {
		// flowd unreachable, the sandbox stopping, the read bound: no fault of the input. Counted, so a log that
		// stays unreadable pauses instead of being asked for every minute.
		r.recapFailed(se.ID, se.RecapSeq, recapReadFailed, err)
		return 0
	}
	r.recapReadOK(se.ID, se.RecapSeq)
	// The rest of a turn the last entry found running is never small: the recap would say the turn is under way for
	// good. Its end item says how it ended. The last entry found it running when it ends inside the turn the cursor
	// stands in: only a running slice or an archived tail ends mid-turn, never a finished turn. Most often it ends at
	// the cursor (head says the rest); a skip may have moved the cursor on in the same turn since (recapRanInTurn). A
	// cursor a skip moved into a turn no entry ends in forces nothing: the rest is a stage like any.
	forced := false
	if len(chunks) > 0 && chunks[0].end != nil && chunks[0].to > se.RecapSeq {
		entries, err := r.store.RecapEntries(ctx, se.ID)
		if err != nil {
			r.recapStoreFailed(ctx, se.ID, se.RecapSeq, err)
			return 0
		}
		if len(entries) > 0 {
			to := entries[len(entries)-1].ToSeq
			forced = to == se.RecapSeq
			if to > 0 && to < se.RecapSeq {
				if forced, err = r.recapRanInTurn(ctx, api, se, to); err != nil {
					r.recapFailed(se.ID, se.RecapSeq, recapReadFailed, err)
					return 0
				}
			}
		}
		if forced {
			c := &chunks[0]
			c.items = slices.Insert(slices.Clone(c.items), c.headLen, *c.end)
		}
	}
	skip := fails.input >= recapSkipAfter
	archived := se.ArchivedAt != nil
	now := r.now()
	quiet := se.TurnStartedAt == nil && !se.LastActivityAt.After(now.Add(-r.quiet))
	after, recap := se.RecapSeq, se.Recap
	stored, handled := 0, 0
	for i, c := range chunks {
		if ctx.Err() != nil {
			break
		}
		if c.to <= after { // nothing past the cursor: no write, AddRecap would refuse it every pass
			handled++
			continue
		}
		// An archived session without a recap gets its first stage recapped however short: it is not followed
		// anymore, and would otherwise end with none.
		first := archived && recap == "" && stored == 0 && recapHasText(c.items)
		worth := first || (forced && i == 0)
		if skip || (recapSmall(c) && !worth) {
			// A small slice alone in a session still at work would be skipped for good; postpone it and pack it
			// with what follows. A quiet session or one with turns left past this chunk keeps today's cursor move.
			if !skip && !archived && !quiet && i == len(chunks)-1 && c.to >= se.TurnEndSeq {
				if err := r.store.RecapPostpone(ctx, se.ID, after, now); err != nil {
					r.recapStoreFailed(ctx, se.ID, after, err)
				}
				break
			}
			applied, err := r.store.AddRecap(ctx, se.ID, archived, after, c.to, se.TurnEndSeq, "", "", now)
			if err != nil || !applied {
				r.recapStoreFailed(ctx, se.ID, after, err)
				break
			}
			if skip {
				r.log.With("part", "recap").Warn("stage skipped after failing through every pause", "session", se.ID,
					"from", after+1, "to", c.to)
				r.recapSucceeded(se.ID)
				skip = false
			}
			after = c.to
			handled++
			continue
		}
		entries, err := r.store.RecapEntries(ctx, se.ID)
		if err != nil {
			r.recapStoreFailed(ctx, se.ID, after, err)
			break
		}
		texts := make([]string, len(entries))
		for i, e := range entries {
			texts[i] = e.Text
		}
		res, ok := r.recapper.Recap(ctx, se.ID, se.ProjectID, helper.RecapInput{Title: se.Title, Entries: texts,
			Delta: c.items, Recap: recap, Running: c.running})
		if ctx.Err() != nil {
			break
		}
		if !ok {
			kind := recapHelperFailed // an outage: the stage is fine, it only waits
			if res.InputFault {
				kind = recapInputFault
			}
			r.recapFailed(se.ID, after, kind, errRecapNotUsed)
			break
		}
		next := nextRecap(recap, res)
		applied, err := r.store.AddRecap(ctx, se.ID, archived, after, c.to, se.TurnEndSeq, res.Entry, next, now)
		if err != nil || !applied { // applied false: another run wrote this delta, or the session was archived
			r.recapStoreFailed(ctx, se.ID, after, err)
			break
		}
		r.recapSucceeded(se.ID)
		stored++
		if next != "" {
			recap = next
		}
		after = c.to
		handled++
	}
	// Every chunk handled up to the log's end: the archived session's final pass is done.
	if end && handled == len(chunks) && ctx.Err() == nil {
		r.recapClose(ctx, api, se.ID, after)
	}
	// Every entry stored moved recap_at, which the UI reloads the entries on. Publish reports an archived session as
	// removed again: the sidebar has dropped it already, and the Archived page reloads its list on that frame.
	if stored > 0 {
		r.publish(ctx, se.ID)
	}
	return stored
}

// recapClose ends an archived session's final recap pass; its failure state goes with it, it is never due again.
// A failed write leaves the pass open: the next one reads the rest of the log again, which holds nothing new. Once
// closed nothing reads the log any more: it is dropped through api (dropLogOf; a failure, and a child's
// whose parent still has its own, is left to Sweep).
func (r *recapRunner) recapClose(ctx context.Context, api flowdproto.API, id string, seq int64) {
	if err := r.store.CloseRecap(ctx, id); err != nil {
		r.recapStoreFailed(ctx, id, seq, err)
		return
	}
	r.recapSucceeded(id)
	r.kickSearch()
	r.dropLog(ctx, api, id)
}

// recapStoreFailed logs a store error on cursor seq and counts it as a kind of its own, never the model's failure: the
// next pass would pay for the same entry again, so a store that keeps failing (a full disk) pauses the session. err nil
// is another run that wrote first, which is fine.
func (r *recapRunner) recapStoreFailed(ctx context.Context, id string, seq int64, err error) {
	if err != nil && ctx.Err() == nil {
		r.log.Warn("storing a session recap", "session", id, logging.Err(err))
		r.recapFailed(id, seq, recapStoreFault, err)
	}
}

// nextRecap is the recap to store with res: the model's, or, when it gave none, the entry itself for a session
// without a recap (its first entry names the subject); "" keeps the old one, which says what the session is about,
// as an entry appended to it would not.
func nextRecap(old string, res helper.RecapResult) string {
	switch {
	case res.Recap != "":
		return res.Recap
	case old == "":
		return res.Entry
	}
	return ""
}

// recapRead reads the session's log past its cursor and folds it into chunks as it arrives, so a long log is never
// held: it stops at the row's turn_end_seq (events after it belong to a turn not finished when the row was read,
// never half a turn, unless inTurn below) or once the chunks are full. A read cut off by recapReadWait with a finished turn collected is
// used; errRecapNoTurn when the log ended without one.
//
// Frames without a seq (live ones flowd interleaves) are passed over. An archived session's final pass reads to
// stream.caught_up instead, within recapFinalReadWait, the log's real end, whatever was mirrored:
// a turn.ended past turn_end_seq counts, and a cut-off last turn with owner or agent text is a stage up to the last
// seq read. end: the read reached the log's end with every stage packed, nothing is left for a later run.
//
// inTurn (a live turn due itself, recapInTurn) reads to stream.caught_up too, within recapReadWait, and packs the
// events after the last turn.ended as a running turn up to the last seq read (recapFolder.running): the next run goes
// on after it. A read cut off before caught_up keeps its finished turns only.
func (r *recapRunner) recapRead(ctx context.Context, api flowdproto.API, se Session, budget int, inTurn bool) (
	chunks []recapChunk, end bool, err error) {
	archived := se.ArchivedAt != nil
	toEnd := archived || inTurn
	wait := recapReadWait
	if archived {
		wait = recapFinalReadWait
	}
	rctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	f := recapFolder{pack: recapPacker{budget: budget}}
	var readErr error
	caughtUp := false
	last := se.RecapSeq
	// The read starts at the cursor's own event, covered already: no turn.ended there puts the cursor inside a turn.
	for e, err := range api.Events(rctx, se.ID, max(se.RecapSeq-1, 0)) {
		if err != nil {
			readErr = err
			break
		}
		if e.Kind == event.KindStreamCaughtUp {
			caughtUp = true
			break
		}
		if e.Seq <= 0 { // a live frame without a seq: in no stage, and no end for one
			continue
		}
		if e.Seq <= se.RecapSeq {
			f.head = e.Seq == se.RecapSeq && e.Kind != event.KindTurnEnded
			continue
		}
		if !toEnd && e.Seq > se.TurnEndSeq {
			break
		}
		f.add(e)
		last = max(last, e.Seq)
		if f.pack.full || (!toEnd && e.Seq >= se.TurnEndSeq) {
			break
		}
	}
	if readErr == nil && !caughtUp {
		readErr = rctx.Err()
	}
	if readErr != nil {
		// Only the read's own bound leaves a usable part; a failed stream or the end of ctx do not.
		if ctx.Err() == nil && rctx.Err() != nil && f.pack.any() {
			return f.pack.result(), false, nil
		}
		return nil, false, fmt.Errorf("reading the log for a recap: %w", readErr)
	}
	switch {
	case !caughtUp || f.pack.full:
	case archived:
		f.tail(last)
	case inTurn:
		f.running(last)
	}
	end = archived && caughtUp && !f.pack.full
	if !f.pack.any() {
		return nil, end, errRecapNoTurn
	}
	return f.pack.result(), end, nil
}

// recapRanInTurn reads the log from seq to on up to the cursor: true when the event at to is no turn.ended and no
// turn boundary (turn.ended, turn.started) follows up to the cursor, so an entry ending at to ended inside the turn the
// cursor stands in. Within recapReadWait; only a skip of a running slice leaves an entry before the cursor in its turn.
func (r *recapRunner) recapRanInTurn(ctx context.Context, api flowdproto.API, se Session, to int64) (bool, error) {
	rctx, cancel := context.WithTimeout(ctx, recapReadWait)
	defer cancel()
	in := false
	for e, err := range api.Events(rctx, se.ID, to-1) {
		switch {
		case err != nil:
			return false, fmt.Errorf("reading the log for a recap: %w", err)
		case e.Kind == event.KindStreamCaughtUp:
			return in, nil
		case e.Seq <= 0 || e.Seq < to:
			continue
		case e.Seq == to:
			in = e.Kind != event.KindTurnEnded
		case e.Kind == event.KindTurnEnded || e.Kind == event.KindTurnStarted:
			return false, nil
		}
		if !in || e.Seq >= se.RecapSeq {
			return in, nil
		}
	}
	return false, fmt.Errorf("reading the log for a recap: %w", cmp.Or(rctx.Err(), io.ErrUnexpectedEOF))
}

// recapFolder groups events into finished turns as they are read, each ending at its turn.ended, and hands each to
// the packer; an unfinished turn's events are dropped, unless tail or running packs them. Owner messages, the spec one carries and commits keep their
// place, the plan proposed last, the last pull request snapshot and the agent's last top-level reply close the turn.
// A plan the owner rejected or that expired is no item. A last reply that is the provider's error line ("You've hit
// your limit": the adapter logs a notice with the provider's error right after it) gives way to the reply before it
// when there is one; a turn that failed any other way keeps its last reply, the agent's own word. A subagent's text
// and a child's report are left out, and every text is kept only up to helper.RecapItemRunes, as the helper cuts it
// anyway.
type recapFolder struct {
	pack    recapPacker
	cur     []helper.RecapItem
	agent   string
	prev    string // the top-level reply before agent
	errLine bool   // agent is the provider's error line
	said    int
	plan    string
	planOut bool // a plan proposed and not decided yet
	// head: the cursor stands inside a turn (the event at it is no turn.ended, and no turn.started followed), and the
	// events read so far are that turn's rest; its end (turn.ended, tail) carries an end item, then head is false.
	head bool
}

func (f *recapFolder) add(e event.Event) {
	switch e.Kind {
	case event.KindTurnStarted:
		f.head = false // the cursor stood between turns (after a turn.ended, before this)
		return
	case event.KindTurnEnded:
		t := recapTurn{items: f.items(), to: e.Seq, said: f.said}
		if f.head {
			outcome := event.TurnOutcomeCompleted
			if p, err := e.Payload(); err == nil {
				if te, ok := p.(*event.TurnEnded); ok && te.Outcome != "" {
					outcome = te.Outcome
				}
			}
			t.end = recapEndItem(outcome)
		}
		f.pack.add(t)
		f.reset()
		return
	case event.KindAssistantText, event.KindNotice:
		if e.ParentTool != "" {
			return
		}
	case event.KindMessageUser, event.KindCommitsAdded, event.KindCourseRefused, event.KindCourseOverridden,
		event.KindPlanProposed, event.KindPlanResolved:
	default:
		return
	}
	p, err := e.Payload()
	if err != nil {
		return
	}
	switch p := p.(type) {
	case *event.UserMessage:
		switch p.Origin {
		case event.MessageOriginUser, event.MessageOriginParentSession, event.MessageOriginPeerSession,
			event.MessageOriginHandoff, event.MessageOriginChat:
			spec := ""
			if p.Spec != nil {
				spec = strings.TrimSpace(p.Spec.Title + "\n" + p.Spec.Plan)
			}
			if spec == "" { // no spec, or one whose plan is not to be had: the message as it reads
				f.cur = append(f.cur, recapItem(helper.RecapOwner, messageText(p)))
				break
			}
			// The spec says what the session is about; messageText's stand-in for a message without text would
			// only repeat its title. A revision's first message carries the plan in force, which the session is
			// to change: not its subject.
			kind := helper.RecapSpec
			if p.Spec.Revision == event.SpecRevisionBase {
				kind = helper.RecapSpecInForce
			}
			f.cur = append(f.cur, recapItem(kind, spec))
			if p.Text != "" {
				f.cur = append(f.cur, recapItem(helper.RecapOwner, p.Text))
			}
		}
	case *event.PlanProposed:
		f.plan, f.planOut = strings.TrimSpace(firstRunes(p.Plan, helper.RecapItemRunes)), true
	case *event.PlanResolved:
		f.planOut = false
		if p.Decision != event.PlanDecisionApproved {
			f.plan = ""
		}
	case *event.Notice:
		if p.Params["error"] != "" && f.agent != "" {
			f.errLine = true
		}
	case *event.AssistantText:
		if f.agent != "" && !f.errLine {
			f.prev = f.agent
		}
		f.agent, f.errLine = firstRunes(p.Text, helper.RecapItemRunes), false
		f.said += utf8.RuneCountInString(strings.TrimSpace(p.Text))
	case *event.CommitsAdded:
		f.cur = append(f.cur, recapItem(helper.RecapCommit, fmt.Sprintf("%d commit(s) in %s", p.Count, p.Repo)))
	case *event.CourseRefused:
		missing := make([]string, 0, len(p.Missing))
		for _, m := range p.Missing {
			missing = append(missing, strings.ReplaceAll(string(m), "_", " "))
		}
		f.cur = append(f.cur, recapItem(helper.RecapMergeGuard,
			"merge refused, missing: "+strings.Join(missing, ", ")))
	case *event.CourseOverridden:
		f.cur = append(f.cur, recapItem(helper.RecapMergeGuard, "the person let commit "+short(p.Head)+" merge anyway"))
	}
}

// short is a commit id cut to git's short form.
func short(sha string) string { return sha[:min(len(sha), 7)] }

// items is the current turn's items as its end closes them.
func (f *recapFolder) items() []helper.RecapItem {
	items := f.cur
	if f.plan != "" {
		items = append(items, recapItem(helper.RecapPlan, f.plan))
	}
	agent := f.agent
	if f.errLine && f.prev != "" {
		agent = f.prev
	}
	if agent != "" {
		items = append(items, recapItem(helper.RecapAgent, agent))
	}
	return items
}

// tail packs the events after the last turn.ended as a turn ending at to, when they hold owner or agent text: an
// archived session's cut-off last turn. Without text they are dropped.
// The head turn's rest is packed even without text: when an earlier entry found it running, its end item alone is
// worth an entry (recapOne), else it is a small stage like any.
func (f *recapFolder) tail(to int64) {
	if items := f.items(); f.head {
		f.pack.add(recapTurn{items: items, to: to, said: f.said,
			end: &helper.RecapItem{Kind: helper.RecapTurnEnd, Text: "the session was archived before the turn ended"}})
	} else if recapHasText(items) {
		f.pack.add(recapTurn{items: items, to: to, said: f.said})
	}
	f.reset()
}

// running packs the events after the last turn.ended as a running turn ending at to: a live turn's slice so far.
// Only one worth an entry alone (not recapSmall) and with no plan waiting for the person's decision: the plan would
// make the slice worth a call while the turn idles, and may yet be rejected. Otherwise nothing is packed and the
// cursor stays before the slice, which waits with what follows it.
func (f *recapFolder) running(to int64) {
	items := f.items()
	if !f.planOut && !recapSmall(recapChunk{items: items, said: f.said}) {
		f.pack.add(recapTurn{items: items, to: to, said: f.said, running: true})
	}
	f.reset()
}

// reset starts the next turn: never a head one.
func (f *recapFolder) reset() {
	f.cur, f.agent, f.prev, f.errLine, f.said, f.plan, f.planOut = nil, "", "", false, 0, "", false
	f.head = false
}

// recapEndItem says how the head turn ended, for an entry that found it running.
func recapEndItem(o event.TurnOutcome) *helper.RecapItem {
	text := "the turn finished"
	switch o {
	case event.TurnOutcomeInterrupted:
		text = "the turn was interrupted"
	case event.TurnOutcomeError:
		text = "the turn ended in an error"
	case event.TurnOutcomeLost:
		text = "the turn was cut off: its sandbox stopped"
	}
	return &helper.RecapItem{Kind: helper.RecapTurnEnd, Text: text}
}

func recapItem(kind, text string) helper.RecapItem {
	return helper.RecapItem{Kind: kind, Text: firstRunes(text, helper.RecapItemRunes)}
}

// firstRunes is s cut to at most n runes.
func firstRunes(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j]
		}
		i++
	}
	return s
}

// recapPacker packs consecutive turns into at most recapMaxChunks chunks whose items stay within budget runes (each
// item counted up to helper.RecapItemRunes); a turn larger than budget is a chunk of its own. full: a turn overflowed
// the last chunk, nothing more fits this run.
type recapPacker struct {
	budget int
	chunks []recapChunk
	cur    recapChunk
	size   int
	open   bool
	full   bool
}

func (p *recapPacker) add(t recapTurn) {
	if p.full {
		return
	}
	n := 0
	for _, it := range t.items {
		n += min(utf8.RuneCountInString(it.Text), helper.RecapItemRunes)
	}
	if p.open && p.size+n > p.budget {
		p.chunks = append(p.chunks, p.cur)
		p.cur, p.size, p.open = recapChunk{}, 0, false
		if len(p.chunks) == recapMaxChunks {
			p.full = true
			return
		}
	}
	p.cur.items = append(p.cur.items, t.items...)
	p.cur.said += t.said
	p.cur.to, p.cur.running, p.size, p.open = t.to, t.running, p.size+n, true
	if t.end != nil {
		p.cur.end, p.cur.headLen = t.end, len(p.cur.items)
	}
}

// any: at least one finished turn was packed.
func (p *recapPacker) any() bool { return p.open || len(p.chunks) > 0 }

func (p *recapPacker) result() []recapChunk {
	if p.open {
		return append(p.chunks, p.cur)
	}
	return p.chunks
}

// recapSmall: under recapSmallRunes of owner text and of everything the agent said at top level, and no commit, spec
// or plan. The agent's text counts whole, not by its item: a long turn of many short notes that
// ended in an error line is no small one.
func recapSmall(c recapChunk) bool {
	n := c.said
	for _, it := range c.items {
		switch it.Kind {
		case helper.RecapCommit, helper.RecapSpec, helper.RecapSpecInForce, helper.RecapPlan:
			return false
		case helper.RecapAgent:
			continue // in said
		}
		n += utf8.RuneCountInString(strings.TrimSpace(it.Text))
	}
	return n < recapSmallRunes
}

// recapHasText: at least one owner, agent, spec or plan item with text.
func recapHasText(items []helper.RecapItem) bool {
	for _, it := range items {
		switch it.Kind {
		case helper.RecapOwner, helper.RecapAgent, helper.RecapSpec, helper.RecapSpecInForce, helper.RecapPlan:
			if strings.TrimSpace(it.Text) != "" {
				return true
			}
		}
	}
	return false
}
