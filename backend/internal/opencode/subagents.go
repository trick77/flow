package opencode

import (
	"encoding/json"
	"slices"
)

// subagents follows a session's background subagents and the reports the server queues for them, so the adapter can
// tell when a turn that started some is over. The subagent tool returns at once, so the parent's own execution ends
// while the child works on in a session of its own; when the child's execution ends the server puts a synthetic item
// into the parent's inbox by itself and starts the parent again, which is the execution that answers the owner. A
// child that is sent a follow-up works and reports again.
//
// The state is bookkeeping only: it reads frames, holds no timer and no I/O, and the caller decides what to do with
// what it reports — hold the turn, stop the children that still work, give a report up once its grace ran out.
type subagents struct {
	sid string
	// kids are the sessions created under this one and under those, by their ids: a direct child holds the turn, while
	// a grandchild's report goes to its own parent and never to this session.
	kids map[string]*subagent
	// reports are the synthetic items this session was sent that no execution has finished answering, by their inbox
	// id: one waits to be delivered, then the execution that was delivered it answers it.
	reports map[string]*subagentReport
	// queued is a report the record holds that no execution has answered yet: a catch-up knows it is there without its
	// inbox id, so it is kept apart from reports. It is given up when an execution of this session ends, which is the
	// one that answered it.
	queued bool
}

// subagent is one session created under the followed one, or under a session that was: direct tells the two apart,
// and only a direct child holds the turn.
type subagent struct {
	direct bool
	// running: the session's execution has not ended yet, from its creation or its execution's start until its own
	// end. A grandchild works under a session of its own too, so a stop of the turn has to reach it.
	running bool
	// background: a tool result of the parent's session named this child as still running when its call returned, so
	// the child works on in the background and its end owes a report. A tool that waits for its subagent returns only
	// once the child is done and names it not running: such a child never holds the turn past its own end.
	background bool
	// named: a tool result of the parent's session named this child, with the status its call left it in. A child the
	// state holds from its creation alone was not: the call that started it may have returned at once, so its end may
	// owe a report the state does not know of.
	named bool
	// ended: the child's execution ended and the report it queues has not been queued since, so it is still awaited.
	// Only a direct child launched in the background is ever awaited: a grandchild's report goes to its own parent.
	ended bool
	// givenUp: the caller stopped waiting for the report a child's end owed, so the child holds the turn no longer. It
	// stays one of the turn's until a report of it arrives, since the session itself may still be reached by a stop.
	givenUp bool
}

// subagentReport is one synthetic inbox item: present from its enqueuing, answering once an execution of the parent
// was delivered it.
type subagentReport struct {
	answering bool
	// started: an execution of the parent was started since the item was enqueued. The server starts an execution for
	// the reports it has queued, so the end of such an execution is the end of that report — whether or not the item
	// was seen delivered, since the adapter interrupts a follow-up at its start, which can come before that report's
	// delivery frame.
	started bool
}

// newSubagents follows the subagents of the session sid.
func newSubagents(sid string) *subagents {
	return &subagents{sid: sid}
}

// observe takes every frame, of any session, and returns true when the frame changed whether the turn is held.
func (s *subagents) observe(e Envelope) bool {
	before := s.held()
	s.note(e)
	return s.held() != before
}

// note applies one frame's effect on the state. A frame of a session that is neither this one nor one of its known
// subagents changes nothing.
func (s *subagents) note(e Envelope) {
	switch {
	case e.Type == "session.created":
		s.created(e)
	case e.Type == "session.execution.started":
		s.executionStarted(e.SessionID)
	case endsTurn(e.Type):
		s.executionEnded(e.SessionID)
	case e.Type == "session.tool.success":
		s.launched(e)
	case e.Type == "session.inbox.enqueued":
		s.enqueued(e)
	case e.Type == "session.inbox.delivered":
		s.delivered(e)
	}
}

// executionStarted applies an execution's start. A child that executes again — a follow-up the parent or the owner sent
// it — works again, and its next end queues a report of its own; a grandchild works on under a session of its own, which
// a stop has to reach, but its report is its own parent's. Every report this session has queued by now was queued
// before its execution started, so that execution is the one the server started for them and its end answers them.
func (s *subagents) executionStarted(sid string) {
	if sid == s.sid {
		for _, r := range s.reports {
			r.started = true
		}
		return
	}
	if k := s.kids[sid]; k != nil {
		k.running = true
		if k.direct {
			k.ended = false
		}
	}
}

// launched reads a tool result of this session that names a child as still running: the call returned while the child
// works on in a session of its own, so the child's end is a report the server queues later. A result that does not name
// such a child is a call that waited for its subagent, and its child owes nothing when its execution ends: the answer
// the parent reads is the call's own result. A result naming a child is that child's launch, whatever status it carries.
func (s *subagents) launched(e Envelope) {
	if e.SessionID != s.sid {
		return
	}
	var d struct {
		Metadata struct {
			SessionID string `json:"sessionID"`
			Status    string `json:"status"`
		} `json:"metadata"`
	}
	if json.Unmarshal(e.Data, &d) != nil || d.Metadata.SessionID == "" {
		return
	}
	k := s.kids[d.Metadata.SessionID]
	if k == nil || !k.direct {
		return
	}
	k.named = true
	if d.Metadata.Status == "running" {
		k.background = true
	}
}

// created records a session the server created under this one, or under a session already known: a direct child is
// working from here, since the tool that started it returns before the child's first execution frame, and a
// grandchild is remembered so that its step frames are known to be this turn's and a stop reaches it: it works from its
// own execution's start.
func (s *subagents) created(e Envelope) {
	var d struct {
		SessionID string `json:"sessionID"`
		ParentID  string `json:"parentID"`
	}
	if json.Unmarshal(e.Data, &d) != nil || d.SessionID == "" || d.ParentID == "" {
		return
	}
	if _, known := s.kids[d.SessionID]; known {
		// A session this state holds already: what its own frames said about it stands, a second creation of the same
		// id is no new work.
		return
	}
	direct := d.ParentID == s.sid
	if !direct {
		if _, parent := s.kids[d.ParentID]; !parent {
			// Another session's subagent: nothing of it is this session's.
			return
		}
	}
	if s.kids == nil {
		s.kids = map[string]*subagent{}
	}
	s.kids[d.SessionID] = &subagent{direct: direct, running: direct}
}

// executionEnded applies an execution's end: a child's leaves it waiting for the report its launch in the background
// promised, a grandchild's only says it works no longer, while this session's ends the execution that answers the
// reports it was started for. Those are dropped with it, delivered or not: an execution the server starts for a queued
// report answers it even when the item's delivery frame never came, which is what a follow-up the adapter interrupts at
// its start looks like. A report queued since that execution started is not one of its: the server starts another one
// for it, which the adapter interrupts in turn.
func (s *subagents) executionEnded(sid string) {
	if sid == s.sid {
		for id, r := range s.reports {
			if r.started || r.answering {
				delete(s.reports, id)
			}
		}
		// The execution that ended took what the record held queued: it was the one that answered it.
		s.queued = false
		return
	}
	if k := s.kids[sid]; k != nil {
		k.running = false
		if k.direct && k.background {
			k.ended = true
		}
	}
}

// enqueued is an item the server put in this session's inbox. The owner's own prompt is no report, while every
// synthetic one is — whatever its source names, and whether or not this state knows the child it names, since the
// execution answering it is the turn's business either way. An item that names a known child answers its end.
func (s *subagents) enqueued(e Envelope) {
	if e.SessionID != s.sid {
		return
	}
	var d struct {
		InboxID string `json:"inboxID"`
		Item    struct {
			Type    string `json:"type"`
			Payload struct {
				// A recorded 2.4.1 item carries the metadata inside its payload, as the message list's synthetic
				// entry carries it beside its text.
				Metadata struct {
					ChildID string `json:"childID"`
				} `json:"metadata"`
			} `json:"payload"`
		} `json:"item"`
	}
	if json.Unmarshal(e.Data, &d) != nil || d.Item.Type != "synthetic" || d.InboxID == "" {
		// Without an inbox id the item could never be seen delivered, so waiting for it would wait for good.
		return
	}
	if s.reports == nil {
		s.reports = map[string]*subagentReport{}
	}
	s.reports[d.InboxID] = &subagentReport{}
	if k := s.kids[d.Item.Payload.Metadata.ChildID]; k != nil && k.direct {
		// The report the child owed is here, so it owes nothing any more, also when the caller had given up on it.
		k.ended, k.givenUp = false, false
	}
}

// delivered is this session taking an item out of its inbox: a report among them is from here on the execution's to
// answer.
func (s *subagents) delivered(e Envelope) {
	if e.SessionID != s.sid {
		return
	}
	if r := s.reports[inboxID(e.Data)]; r != nil {
		r.answering = true
	}
}

// held reports whether the turn must stay open: a direct child still works or ended and waits for its report to be
// queued, a report the record holds is not answered yet, or a synthetic report this session was sent is queued or being
// answered.
func (s *subagents) held() bool {
	for _, k := range s.kids {
		if k.direct && (k.running || k.ended) {
			return true
		}
	}
	return s.queued || len(s.reports) > 0
}

// restore sets the state from what a break left of it, once the record and the active list have been read: working are
// the sessions that execute now, ended the direct children whose execution is over with no report in the record, and
// report is true when the record holds a report no execution has answered. Every owned session the caller asked is
// answered by one of the three, so a session that is in none works no longer and waits for nothing: a child's report was
// in the record, and a grandchild whose end frame the break swallowed does not work on for good. Children the state
// already knew stay known, and a child it did not know — its creation frame was in the gap — is one of this session's
// from here on. The reports it held are dropped: one seen queued or delivered before the break waits for a delivery and
// an execution's end that may both have been in the gap, while the record's own entry for it and the children's states
// stand in for them.
//
// Only a child launched in the background is owed a report, which is what the record and the frames say of it: a child
// the state never saw comes from the record, which names a child only when its launch left it running in the background,
// so it is taken as one. A child the frames showed keeps that verdict: one whose call waited for it is asked of the
// active list but is owed nothing when its execution is over.
func (s *subagents) restore(working, ended []string, report bool) {
	for _, k := range s.kids {
		k.running = false
		if k.direct {
			k.ended, k.givenUp = false, false
		}
	}
	for _, id := range working {
		k, known := s.kids[id]
		if !known {
			k = s.kid(id)
			k.background = true
		}
		k.running = true
	}
	for _, id := range ended {
		k, known := s.kids[id]
		if !known {
			k = s.kid(id)
			k.background = true
		}
		if k.background {
			k.ended = true
		}
	}
	s.reports = nil
	s.queued = report
}

// kid is the direct child with this id, recorded when the state did not hold it yet: the record named its launch, so the
// call that started it left it in the background.
func (s *subagents) kid(id string) *subagent {
	if s.kids == nil {
		s.kids = map[string]*subagent{}
	}
	k, ok := s.kids[id]
	if !ok {
		k = &subagent{named: true}
		s.kids[id] = k
	}
	k.direct = true
	return k
}

// launchUnknown reports whether a direct child that no longer runs was never named by a tool result: the call that
// started it may have returned at once, and the report its end owes may still be on its way.
func (s *subagents) launchUnknown() bool {
	for _, k := range s.kids {
		if k.direct && !k.named && !k.running {
			return true
		}
	}
	return false
}

// sessions lists every session this state holds, sorted: the sessions a catch-up asks the active list about, the
// grandchildren among them, since a session at any depth runs under one of its own.
func (s *subagents) sessions() []string {
	ids := make([]string, 0, len(s.kids))
	for id := range s.kids {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// working lists the direct children that work now, sorted: the ones the turn waits on.
func (s *subagents) working() []string {
	var ids []string
	for id, k := range s.kids {
		if k.direct && k.running {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// running lists every session the turn owns that works now — its children and its grandchildren alike, sorted: a
// grandchild runs under a session of its own, so a stop that named only the direct children would leave it working.
func (s *subagents) running() []string {
	var ids []string
	for id, k := range s.kids {
		if k.running {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// ended lists the direct children whose execution ended and whose report has not been queued yet, sorted: a report
// that never comes leaves them here until the caller gives up on it.
func (s *subagents) ended() []string {
	var ids []string
	for id, k := range s.kids {
		if k.direct && k.ended {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// owed lists the direct children whose report the turn still waits for or gave up on, sorted: the ones an ending turn
// remembers besides the sessions that still execute, since their sessions may still be reached by a stop. A report that
// never comes leaves them here until the caller gives up on it, and a given-up child stays one of the turn's until the
// turn ends.
func (s *subagents) owed() []string {
	var ids []string
	for id, k := range s.kids {
		if k.direct && (k.ended || k.givenUp) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// queuedReports lists the reports this session was sent that no execution has taken out of its inbox yet, sorted: the
// items a stop drops, since the session that would have answered them stops with them.
func (s *subagents) queuedReports() []string {
	var ids []string
	for id, r := range s.reports {
		if !r.answering {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// giveUp stops waiting for a child's report: it ended and no report came within the caller's grace.
func (s *subagents) giveUp(child string) {
	if k := s.kids[child]; k != nil {
		k.ended, k.givenUp = false, true
	}
}

// owns reports whether the id names a session this one created, grandchild sessions included: their steps count in
// the turn, even though their reports do not hold it.
func (s *subagents) owns(id string) bool {
	_, ok := s.kids[id]
	return ok
}

// reset forgets everything: the turn ended, and the next one starts with no subagent of its own.
func (s *subagents) reset() {
	s.kids, s.reports = nil, nil
	s.queued = false
}
