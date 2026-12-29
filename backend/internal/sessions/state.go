package sessions

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
)

// sessionState is what several parts of the service share of one session, in memory only, dropped as a whole
// (forgetSession). Guarded by Service.mu; read through peekState, written through stateOf.
type sessionState struct {
	// scheduled is whether the session's host has work scheduled (the last schedule.updated was not empty) and when
	// that snapshot was written. scheduleKnown false: not looked at since Flow started, recoverScheduled reads its log.
	scheduled     schedState
	scheduleKnown bool
	// stoppedSeq is the log's last seq when Flow last stopped the session's host: a snapshot at or before it came from
	// a host that is gone, however late the mirror reads it.
	stoppedSeq int64
	// recoverRetry is the backoff of a recovery read that failed; nil: none did.
	recoverRetry *recoverBackoff
	// rename is the helper title whose branch rename waits for the running turn's end (renameWhenIdle); nil: none waits.
	rename *string
	// settleOwed: the session is a revision sent whose settle waits for a status that does not block it (settleSent).
	settleOwed bool
}

// setSchedule records st as the session's scheduled work, known from here on.
func (st *sessionState) setSchedule(sched schedState) { st.scheduled, st.scheduleKnown = sched, true }

// peekState is a copy of the session's shared state, the zero value when there is none. Callers hold mu.
func (s *Service) peekState(id string) sessionState {
	if st := s.state[id]; st != nil {
		return *st
	}
	return sessionState{}
}

// stateOf is the session's shared state to write to, made on first use. Callers hold mu.
func (s *Service) stateOf(id string) *sessionState {
	st := s.state[id]
	if st == nil {
		if s.state == nil {
			s.state = map[string]*sessionState{}
		}
		st = &sessionState{}
		s.state[id] = st
	}
	return st
}

// perSession holds something in memory per session until it is told to forget it. Each takes its own lock: callers hold
// none of the service's.
type perSession interface {
	Forget(id string)
	Holds(id string) bool
	// IDs lists the sessions it holds something of.
	IDs() []string
}

// holders lists everything that keeps an entry per session until forgetSession. A map by session id that is not on it
// frees its own entries (TestState_everyMapHasAHolder names each and why).
func (s *Service) holders() []perSession {
	hs := []perSession{
		clockHolder{heldMap(&s.mu, &s.lastActive), heldMap(&s.mu, &s.releaseChecked)},
		heldMap(&s.mu, &s.state),
		wordsHolder{heldMap(&s.words.mu, &s.words.byID), &s.words},
		heldMap(&s.toolSetsMu, &s.toolSets),
		&s.pulls,
	}
	if s.Meter != nil {
		hs = append(hs, meterHolder{s.Meter})
	}
	return hs
}

// forgetSession drops what Flow keeps in memory for a session that is archived, gone or never mirrored again: its
// follower's end, a failed create's undo (whose host start and first message filled some of it before any follower),
// an archive or its cleanup with no follower left. Read from the log again should it come back.
func (s *Service) forgetSession(id string) {
	for _, h := range s.holders() {
		h.Forget(id)
	}
}

// forgetUnfollowed is forgetSession unless a follower runs for the session: that one may still mirror an event and
// forgets as it ends.
func (s *Service) forgetUnfollowed(id string) {
	s.mu.Lock()
	followed := s.follows[id] != nil
	s.mu.Unlock()
	if !followed {
		s.forgetSession(id)
	}
}

// forgetIfGone is forgetUnfollowed for a session whose row is archived or deleted. Background work that notes something
// of a session without its lock calls it after the note: the archive may have forgotten the session before.
func (s *Service) forgetIfGone(ctx context.Context, id string) {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) || err == nil && se.ArchivedAt != nil {
		s.forgetUnfollowed(id)
	}
}

// heldIDs lists every session a holder holds something of; one may be named more than once.
func (s *Service) heldIDs() []string {
	var ids []string
	for _, h := range s.holders() {
		ids = append(ids, h.IDs()...)
	}
	return ids
}

// forgetMissing forgets each session of held that list, the rows not archived, does not name: archived or deleted.
// held was read before list, so a session made since is never taken for a missing one.
func (s *Service) forgetMissing(held []string, list []Session) {
	there := make(map[string]bool, len(list))
	for _, se := range list {
		there[se.ID] = true
	}
	for _, id := range held {
		if !there[id] {
			s.forgetUnfollowed(id)
		}
	}
}

// mapHolder is a map by session id under mu as a perSession.
type mapHolder[V any] struct {
	mu *sync.Mutex
	m  *map[string]V
}

func heldMap[V any](mu *sync.Mutex, m *map[string]V) mapHolder[V] { return mapHolder[V]{mu, m} }

// Forget implements perSession.
func (h mapHolder[V]) Forget(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(*h.m, id)
}

// Holds implements perSession.
func (h mapHolder[V]) Holds(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := (*h.m)[id]
	return ok
}

// IDs implements perSession.
func (h mapHolder[V]) IDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Collect(maps.Keys(*h.m))
}

// clockHolder is the idle rule's state: the clock and the release a host was checked against.
type clockHolder struct{ clock, checked perSession }

// Forget implements perSession.
func (h clockHolder) Forget(id string) {
	h.clock.Forget(id)
	h.checked.Forget(id)
}

// Holds implements perSession.
func (h clockHolder) Holds(id string) bool { return h.clock.Holds(id) || h.checked.Holds(id) }

// IDs implements perSession.
func (h clockHolder) IDs() []string { return append(h.clock.IDs(), h.checked.IDs()...) }

// wordsHolder is the running turns' words; its Forget also stops a call waiting for its minute.
type wordsHolder struct {
	mapHolder[*doing]
	words *doingTracker
}

// Forget implements perSession.
func (h wordsHolder) Forget(id string) { h.words.doingEnd(id) }

// meterHolder is the Meter, which cannot say what it holds.
type meterHolder struct{ Meter }

// Holds implements perSession.
func (meterHolder) Holds(string) bool { return false }

// IDs implements perSession.
func (meterHolder) IDs() []string { return nil }
