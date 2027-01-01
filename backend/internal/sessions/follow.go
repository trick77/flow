package sessions

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sandboxwait"
)

// follower is one session's running follow; cancel ends it (Archive), stopStream (guarded by Service.mu) the
// stream of its pass (cutStream).
type follower struct{ cancel, stopStream context.CancelFunc }

// noActivity are the event kinds that do not refresh the idle clock: a session waiting for the owner is idle, and
// what an idle stop logs must not restart the clock: the permission it expires, the status behind the turn it ends.
// A plan or question it does not expire: those stay open for the owner's answer, which starts the host again
// (ReplyPlan, ReplyQuestion). A schedule snapshot is no work either, nor is a
// context window value (an adapter may report a limit it learned between turns), nor the course the host logs after
// reading git, nor an MCP status the adapter reads behind a turn's end.
var noActivity = []event.EventKind{event.KindPermissionRequested, event.KindQuestionAsked, event.KindPlanProposed,
	event.KindPermissionResolved, event.KindQuestionResolved, event.KindPlanResolved, event.KindSessionStatus,
	event.KindScheduleUpdated, event.KindContextUpdated, event.KindCourseUpdated, event.KindMCPStatus}

// keepHeld leaves out of a mirrored session.settings the fields a held change sets: that event was logged before
// the change was held (the host is down while one is), and would put the value the owner changed back in the row.
// A read that fails keeps the mirror as it is.
func (s *Service) keepHeld(ctx context.Context, id string, m *Mirror) {
	held, err := s.Store.PendingSettings(ctx, id)
	if err != nil {
		return
	}
	for _, p := range held {
		if p.Model != "" {
			m.Model = ""
		}
		if p.Effort != "" {
			m.Effort = ""
		}
		if p.Mode != "" {
			m.Mode = ""
		}
	}
}

// Follow starts following a session's log (once per session) for as long as Start's context lives.
func (s *Service) Follow(id string) { s.follow1(id, false) }

// follow1 is Follow; recoverSchedule: the follower reads the session's scheduled work back from its log once the
// sandbox runs (Start's sessions, which ran before Flow did).
func (s *Service) follow1(id string, recoverSchedule bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Once Start's context ended no follower starts: WaitFollowers may be waiting already.
	if s.base == nil || s.base.Err() != nil || s.follows[id] != nil {
		return
	}
	if s.follows == nil {
		s.follows = map[string]*follower{}
	}
	ctx, cancel := context.WithCancel(s.base)
	f := &follower{cancel: cancel}
	s.follows[id] = f
	s.following.Go(func() { s.follow(ctx, id, f, recoverSchedule) })
}

// unfollow ends a session's follower, also one blocked in a stream (flowd keeps following an archived session's
// log); it runs its own cleanup as it ends.
func (s *Service) unfollow(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.follows[id]; f != nil {
		f.cancel()
	}
}

// cutStream ends the stream a session's follower reads (between two events), so it reads the row again: an end
// (endLocked) turns it into a follower that catches up with the log and stops.
func (s *Service) cutStream(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.follows[id]; f != nil && f.stopStream != nil {
		f.stopStream()
	}
}

// WaitFollowers waits, after Start's context ended, for the followers and what they started beside the mirror (the
// schedules' read-backs, the implementers' stops, the reviews' ends): each may still write the database.
func (s *Service) WaitFollowers() {
	s.following.Wait()
	s.recovering.Wait()
	s.planning.Wait()
	s.reviewing.Wait()
}

func (s *Service) follow(ctx context.Context, id string, f *follower, recoverSchedule bool) {
	retry, maxRetry := sandboxwait.FollowWaits(s.Retry, s.MaxRetry)
	// Ending frees the place, so a later Follow (a session created again under its id cannot be, but an unarchived
	// one could) starts a new follower.
	defer func() {
		f.cancel()
		s.mu.Lock()
		mine := s.follows[id] == f
		if mine {
			delete(s.follows, id)
		}
		s.mu.Unlock()
		if mine {
			s.forgetSession(id) // here, not at the archive: an event still mirrored after it would touch it again
		}
	}()
	// A sandbox that does not run is asked again ever more rarely, each time a lock and a look at the instance; a
	// change of the sandbox (a start) asks at once.
	changes, unsubscribe := sandboxwait.Changes(s.Hub)
	defer unsubscribe()
	wait := retry
	unknown := map[string]bool{}
	tools := map[string]toolInfo{} // open tools, kept across stream reconnects
	notes := &noteState{}          // likewise
	untold := recoverSchedule      // the session ran before Flow did: its last done may not be told yet
	for ctx.Err() == nil {
		sandboxwait.Drain(changes) // only changes after this look count
		next := retry
		// The pass's stream is cut by an end (cutStream): set up before the row is read, so an end after the read
		// cuts it and one before shows in the row.
		stream, stopStream := context.WithCancel(ctx)
		s.mu.Lock()
		f.stopStream = stopStream
		s.mu.Unlock()
		se, err := s.Store.Get(ctx, id)
		switch {
		case errors.Is(err, ErrNotFound) || err == nil && se.ArchivedAt != nil:
			return
		case err != nil:
			// A transient store error (locked, I/O): try again after the wait rather than freeze the sidebar status.
			s.partLog("follow").Warn("reading the session", "session", id, logging.Err(err))
		default:
			api, err := s.Sandboxes.Warm(ctx)
			switch {
			case err == nil:
				// An ended session's host never runs again: nothing of it is scheduled, and a read-back landing after
				// the follower's end would leave an entry behind.
				if recoverSchedule && !over(se) {
					// Beside the mirror, which reads on from the row's last seq: the snapshot may lie before it.
					recoverSchedule = false
					s.recovering.Go(func() { s.recoverScheduled(ctx, api, id) })
				}
				if untold {
					untold = false
					s.holdUntold(notes, se)
				}
				if se, err = s.rewound(ctx, api, se); err != nil {
					s.partLog("follow").Warn("taking the row back to its log's end", "session", id, logging.Err(err))
					break
				}
				// An ended session's host never starts again and its stop is logged before the row ends: once a pass
				// caught up with the log, nothing is left to mirror, and the follower (with flowd's stream) goes.
				if s.mirrorStream(ctx, stream, api, se, unknown, tools, notes, over(se)) {
					stopStream()
					return
				}
				if stream.Err() != nil && ctx.Err() == nil {
					stopStream()
					continue // cut for an end: read the row again at once
				}
			case errors.Is(err, sandboxes.ErrNotWarm):
				s.clearScheduled(ctx, id) // a stopped sandbox ended the host and its schedules
				s.turnCutOff(ctx, se)
			}
			if sandboxwait.NotRunning(err) {
				next, wait = wait, min(wait*2, maxRetry)
			} else {
				wait = retry
			}
		}
		stopStream()
		sandboxwait.Wait(ctx, changes, next)
	}
}

// meterFails is what a follower keeps of a failing Meter across its passes: the event it fails at, how often and since
// when, and once the follower gave up waiting for it, the kind of that event.
type meterFails struct {
	seq    int64
	tries  int
	since  time.Time
	gaveUp event.EventKind
}

// An event the Meter refuses is tried again this often and this long before the follower goes on without it: a locked
// or full database passes, a fault in the event or the Meter does not, and the session's status would stand still.
const (
	meterTries = 10
	meterWait  = time.Minute
)

// observe hands e to every Meter and reports whether the mirror goes on with it; false: the pass ends and the next one
// tries the event again.
func (s *Service) observe(ctx context.Context, ms metering.Session, e event.Event, ns *noteState) bool {
	if s.Meter == nil {
		return true
	}
	meters, ok := s.Meter.(Meters)
	if !ok {
		meters = Meters{s.Meter}
	}
	if ns.meters == nil {
		ns.meters = make([]meterFails, len(meters))
	}
	goOn := true
	for i, m := range meters {
		err := m.Observe(ctx, ms, e)
		if err != nil && ctx.Err() != nil {
			return false // a shutdown cutting a write off is no error
		}
		if !s.metered(ms.ID, e, fmt.Sprintf("%T", m), &ns.meters[i], err) {
			goOn = false
		}
	}
	return goOn
}

// metered takes one Meter's answer for e and reports whether the mirror need not wait for it. Once given up on, the
// Meter is still handed every event but not waited for, until it takes one of the kind it failed at: a fault of its
// own would hold the mirror a minute per event otherwise. Taking another kind says nothing, most it does not record.
func (s *Service) metered(id string, e event.Event, meter string, f *meterFails, err error) bool {
	log := s.Log.With("meter", meter, "session", id, "seq", e.Seq, "kind", e.Kind)
	if f.gaveUp != "" {
		if err == nil && e.Kind == f.gaveUp {
			log.Info("the meter takes events again")
			*f = meterFails{}
		}
		return true
	}
	if err == nil {
		*f = meterFails{}
		return true
	}
	if f.tries == 0 || f.seq != e.Seq {
		*f = meterFails{seq: e.Seq, since: s.now()}
		log.Warn("the meter failed, trying again", logging.Err(err))
	}
	f.tries++
	if f.tries < meterTries || s.now().Sub(f.since) < meterWait {
		return false
	}
	f.gaveUp = e.Kind
	log.Error("going on without the meter, its numbers miss events from here", logging.Err(err))
	return true
}

// turnCutOff ends the mirrored turn of a session whose sandbox is proven stopped: a stop ends every unit without a
// turn.ended in the log, so the row would show the session working (or waiting for the owner) until a message
// restarts the host. The host logs that turn lost when it starts again (docs/events.md: failed); the row says so
// now. The row keeps turn_started_at: the log still ends in that open turn until a host closes it, and the
// sandbox's next bring-up starts the hosts of exactly those sessions (CloseLostTurns). Only ErrNotWarm proves the
// stop (never ErrMayRun).
//
// The stop ended the session's background tasks too, whatever its status (a session with background work is done,
// not running): its count goes to 0 without touching the session's last activity.
//
// A session waiting for a plan or question answer keeps waiting: a stop leaves the request open (the host that
// closes the lost turn logs neither its resolution nor failed), and the owner's answer starts sandbox and host
// (ReplyPlan, ReplyQuestion). Its row stays as it is, status, waiting_for and all.
func (s *Service) turnCutOff(ctx context.Context, se Session) {
	cut := true
	switch event.SessionStatus(se.Status) {
	case event.SessionStatusFailed, event.SessionStatusPlan, event.SessionStatusQuestion:
		cut = false // cut off already, or the turn failed; or its plan or question stays open
	case event.SessionStatusIdle, event.SessionStatusDone:
		cut = se.TurnStartedAt != nil
	}
	var m Mirror
	if se.BackgroundTasks != 0 {
		zero := 0
		m.Background, m.At = &zero, se.LastActivityAt
	}
	if cut || m.Background != nil {
		// Neither a turn.ended nor the tasks' end comes: the rename that waited for one is dropped, the branch keeps
		// its name.
		s.mu.Lock()
		s.takeRename(se.ID)
		s.mu.Unlock()
	}
	if cut {
		m.Status, m.Unseen, m.At = string(event.SessionStatusFailed), true, time.Time{}
		m.WaitingFor, m.SetWaitingFor = "", true
	}
	if !cut && m.Background == nil {
		return
	}
	if err := s.Store.ApplyMirror(ctx, se.ID, m); err != nil {
		s.partLog("follow").Warn("ending the turn of a stopped sandbox", "session", se.ID, logging.Err(err))
		return
	}
	// No Notify: the stop ended every running turn at once, the sandbox's own note covers them.
	s.Publish(ctx, se.ID)
}

// dropUnknown blanks a status, mode or mode cap the contract does not list (a newer contract's value, a tampered
// log line): the sessions table's CHECKs would refuse the whole mirror, and the follower would retry that event
// for good. The event's seq still counts. unknown holds the values logged already for this session.
func (s *Service) dropUnknown(id string, m *Mirror, unknown map[string]bool) {
	drop := func(field string, v *string, ok bool) {
		if *v == "" || ok {
			return
		}
		if key := field + "=" + *v; !unknown[key] {
			unknown[key] = true
			s.partLog("follow").Warn("value not in the contract, not mirrored", "session", id, "field", field, "value", *v)
		}
		*v = ""
	}
	drop("status", &m.Status, slices.Contains(event.SessionStatusValues, event.SessionStatus(m.Status)))
	drop("mode", &m.Mode, ModeRank(event.PermissionMode(m.Mode)) >= 0)
	drop("modeCap", &m.ModeCap, ModeRank(event.PermissionMode(m.ModeCap)) >= 0)
	drop("effort", &m.Effort, validEffort(m.Effort))
}

// rewound is se, taken back to the end of its log when that lies before what the row mirrored: a machine that went
// down lost the log's last second, and the next host numbers its events from the end that is left, so they would pass
// for mirrored ones. A turn the log lost the start of is over: no host ever logs its end. A flowd that cannot say
// where the log ends leaves the row as it is.
func (s *Service) rewound(ctx context.Context, api flowdproto.API, se Session) (Session, error) {
	st, err := api.Session(ctx, se.ID)
	if err != nil || st.LastSeq >= se.LastSeq {
		return se, nil //nolint:nilerr // the stream tells a flowd that is away
	}
	s.partLog("follow").Warn("the session's log is shorter than what was mirrored, reading on from its end", "session",
		se.ID, "mirrored", se.LastSeq, "last_seq", st.LastSeq)
	switch st.Status {
	case event.SessionStatusIdle, event.SessionStatusDone, event.SessionStatusFailed:
		if se.TurnStartedAt == nil {
			break
		}
		if err := s.Store.ApplyMirror(ctx, se.ID, Mirror{Status: string(st.Status), TurnEnded: true,
			SetWaitingFor: true, At: se.LastActivityAt}); err != nil {
			return se, err
		}
	}
	if err := s.Store.RewindMirror(ctx, se.ID, st.LastSeq); err != nil {
		return se, err
	}
	s.Publish(ctx, se.ID)
	return s.Store.Get(ctx, se.ID)
}

// mirrorPass follows one stream from the row's last seq until it fails; unknown is dropUnknown's, tools logEvent's,
// ns the notes', all kept by the follower across passes.
func (s *Service) mirrorPass(ctx context.Context, api flowdproto.API, se Session, unknown map[string]bool,
	tools map[string]toolInfo, ns *noteState) {
	s.mirrorStream(ctx, ctx, api, se, unknown, tools, ns, false)
}

// mirrorStream is mirrorPass reading from a stream that ends with stream (between two events; ctx ends the rest);
// untilCaughtUp: the pass ends once it mirrored the log's durable events, and says so with true.
func (s *Service) mirrorStream(ctx, stream context.Context, api flowdproto.API, se Session, unknown map[string]bool,
	tools map[string]toolInfo, ns *noteState, untilCaughtUp bool) bool {
	last := se.LastSeq
	ms := metering.Session{ID: se.ID, ProjectID: se.ProjectID, ParentID: se.ParentID, Provider: se.Provider,
		Model: se.Model, Effort: rowEffort(se)}
	// status follows the mirrored status events (se is read once per pass).
	status := se.Status
	mode := se.Mode // likewise
	turnOpen := se.TurnStartedAt != nil
	spec := rowKind(se) == apitypes.SessionKindSpec // fixed at creation
	queue := se.QueuedIDs                           // the queue at last; nil: not known
	// An orchestrator in plan has no implementer at work (its reviewers go on): looked at when the pass starts (a stop an earlier pass or
	// Flow did not get to) and on each change to plan. Beside the mirror: it waits for the children lock, which a create
	// holds across a sandbox start.
	passCtx, endPass := context.WithCancel(ctx)
	defer endPass()
	inPlan := func() {
		if mode == string(event.PermissionModePlan) && s.providers().implementsInSessions(se) {
			s.planning.Go(func() { s.keepWorkersStopped(ctx, passCtx, se.ID) })
		}
	}
	inPlan()
	// A held note waits for the stream to go quiet in this pass too; the quiet timer ends with the pass.
	s.armHeld(ctx, se.ID, ns)
	defer ns.endPass()
	for e, err := range api.Events(stream, se.ID, last) {
		if err != nil {
			if stream.Err() == nil {
				s.partLog("follow").Debug("event stream broke", "session", se.ID, logging.Err(err))
			}
			return false
		}
		if untilCaughtUp && e.Kind == event.KindStreamCaughtUp {
			// The session ended: no event follows that would cancel a held note, so it is told now instead of after
			// its quiet time, which the pass's end would cut off.
			ns.mu.Lock()
			what, d := s.heldDueLocked(ctx, se.ID, ns)
			ns.mu.Unlock()
			s.tell(se.ID, what, d)
			return true
		}
		if e.Seq <= last {
			continue
		}
		last = e.Seq
		if !slices.Contains(noActivity, e.Kind) {
			s.Touch(se.ID)
		}
		s.doingSaw(se, e)
		if pending, ok := scheduleChange(e); ok {
			s.applySchedule(ctx, se.ID, schedState{pending: pending, at: e.TS}, e.Seq)
		}
		m := Mirror{LastSeq: e.Seq, At: e.TS}
		publish := false
		switch e.Kind {
		case event.KindSessionStatus:
			if p, err := e.Payload(); err == nil {
				m.Status = string(p.(*event.SessionStatusChanged).Status)
				publish = true
				// The request is logged before its status (host.go), so ns holds its excerpt already. A status logged
				// once more for a request still open (a plan outlives the turn a stop ended) may reach a follower
				// that never saw the request: the row keeps what it waits for.
				m.WaitingFor, m.SetWaitingFor = ns.waitingFor(m.Status), true
				if m.Status == status && m.WaitingFor == "" {
					m.SetWaitingFor = false
				}
				// The open turn stopped to wait for the owner: what it said so far is what its parent is told, also
				// nothing yet (the report then says what it waits for).
				if m.Status != status && waitsForOwner(m.Status) {
					m.LastText, m.SetLastText = s.turnText(ctx, api, se.ID, ns, e.Seq)
				}
			}
		case event.KindSessionBackground:
			if p, err := e.Payload(); err == nil {
				n := p.(*event.SessionBackground).Count
				m.Background, publish = &n, true
			}
		case event.KindMessageQueued, event.KindMessageDequeued:
			before := len(queue)
			if queue == nil {
				// A row from before queued_ids: what its log left queued until here. Not readable now: the next queue
				// event asks again, the count stays 0 meanwhile.
				if queue, err = loggedQueue(ctx, api, se.ID, e.Seq); err != nil {
					s.partLog("follow").Debug("reading the queue from the log", "session", se.ID, logging.Err(err))
					queue = nil
					break
				}
			}
			queue = queueAfter(queue, e)
			m.QueuedIDs = queue
			publish = len(queue) != before
		case event.KindMessageUser:
			// Logged right before its turn.started, which publishes the row. A started session's report is no task: the
			// one before it stands. Nor is a message of a turn already open: it was steered into it. Nor the line
			// behind the owner's answer to a plan or question a stop left open (plan_reply, question_reply): the
			// agent goes on with the task it had.
			if p, err := e.Payload(); err == nil {
				um := p.(*event.UserMessage)
				if um.Origin != event.MessageOriginChildReport && um.Origin != event.MessageOriginPlanReply &&
					um.Origin != event.MessageOriginQuestionReply &&
					(!turnOpen || e.Turn == "") {
					m.TurnPrompt, m.SetTurnPrompt = turnPrompt(messageText(um)), true
				}
				// Steered or not: any message of the owner's after the one the session was created with.
				m.OwnerWrote = um.Origin == event.MessageOriginUser && um.MessageID != se.ClientID
				// The create's own message, whoever it is from, or one the owner sent since: the session is in use.
				// Before the apply, which moves the row past this event: one that fails replays it.
				if se.CreatePending && (um.Origin == event.MessageOriginUser || um.MessageID == se.ClientID) {
					if err := s.Store.CreateDone(ctx, se.ID); err != nil {
						if ctx.Err() == nil {
							s.partLog("mirror").Error("ending the session's create", "session", se.ID, logging.Err(err))
						}
						return false
					}
					se.CreatePending = false
				}
			}
		case event.KindTurnStarted:
			m.TurnStarted, publish, turnOpen = true, true, true
			// A turn the provider started (a schedule, a background task's end) answers no message.
			if p, err := e.Payload(); err == nil && p.(*event.TurnStarted).Origin == event.TurnOriginProvider {
				m.TurnPrompt, m.SetTurnPrompt = "", true
			}
			// A report never carries an earlier turn's text.
			m.LastText, m.SetLastText = "", true
			ns.lost, ns.turnKnown = false, true
			ns.lastText, ns.durationMs, ns.errorCode = "", 0, ""
			ns.dropDone()   // the next queued turn: the session is not finished
			ns.stopRename() // nor is its branch free to rename
		case event.KindTurnEnded:
			m.TurnEnded, m.Unseen, publish, turnOpen = true, true, true, false
			// The turn's text is still there: note clears it only at the done or failed status after this event.
			m.LastText, m.SetLastText = s.turnText(ctx, api, se.ID, ns, e.Seq)
			if p, err := e.Payload(); err == nil {
				te := p.(*event.TurnEnded)
				m.Interrupted = te.Outcome == event.TurnOutcomeInterrupted
				ns.lost = te.Outcome == event.TurnOutcomeLost
				ns.durationMs, ns.errorCode = te.DurationMs, te.ErrorCode
			}
		case event.KindAssistantText:
			if e.ParentTool == "" { // a subagent's text is not the session's reply
				if p, err := e.Payload(); err == nil {
					ns.lastText = p.(*event.AssistantText).Text
					m.LastText, m.SetLastText = cut(ns.lastText), true
				}
			}
		case event.KindPermissionRequested:
			if p, err := e.Payload(); err == nil {
				pr := p.(*event.PermissionRequested)
				ns.secret = pr.Kind == event.PermissionKindSecret
				ns.permission = permissionExcerpt(pr)
			}
		case event.KindQuestionAsked:
			if p, err := e.Payload(); err == nil {
				ns.question = ""
				if qs := p.(*event.QuestionAsked).Questions; len(qs) > 0 {
					ns.question = qs[0].Text
				}
			}
		case event.KindPlanProposed:
			if p, err := e.Payload(); err == nil {
				ns.plan = firstLine(p.(*event.PlanProposed).Plan)
				// A spec's plan proposed again (a change the owner asked for) is not approved until its own approval.
				m.SpecProposed = spec
				publish = publish || spec
			}
		case event.KindSessionStarted:
			if p, err := e.Payload(); err == nil {
				m.ProviderSessionID = p.(*event.SessionStarted).ProviderSessionID
			}
		case event.KindMCPStatus:
			s.mcpSeen(se.ID, e)
		case event.KindSessionSettings:
			// What the session runs with now: the owner's change as the host applied it (held to the cap), or the
			// agent's correction (a mode the SDK put in force, a failed change put back).
			if p, err := e.Payload(); err == nil {
				st := p.(*event.SessionSettings)
				m.Model, m.Effort, m.Mode, m.ModeCap = st.Model, string(st.Effort), string(st.Mode), string(st.ModeCap)
				publish = true
				s.keepHeld(ctx, se.ID, &m)
			}
		case event.KindCourseUpdated:
			if _, err := e.Payload(); err == nil {
				m.Course, publish = string(e.Data), true
			}
		case event.KindPlanResolved:
			if p, err := e.Payload(); err == nil {
				pr := p.(*event.PlanResolved)
				if pr.Decision == event.PlanDecisionApproved && pr.Mode != "" {
					m.Mode, publish = string(pr.Mode), true
					s.keepHeld(ctx, se.ID, &m)
				}
				if spec && pr.Decision == event.PlanDecisionApproved {
					m.SpecApproved, publish = &e.TS, true
				}
			}
		}
		s.dropUnknown(se.ID, &m, unknown)
		switch e.Kind {
		case event.KindSessionStatus:
			if m.Status == "" {
				m.SetWaitingFor = false // a status not mirrored leaves the row waiting for what it waited for
			}
		case event.KindPermissionRequested, event.KindQuestionAsked, event.KindPlanProposed:
			// A request that replaces the one the session waits for logs no status (it stays the same): the row
			// takes the new one's text from here.
			if waitsForOwner(status) {
				m.WaitingFor, m.SetWaitingFor, publish = ns.waitingFor(status), true, true
			}
		}
		if !s.observe(ctx, ms, e, ns) {
			return false
		}
		// Before the apply: one that fails replays the event, which repeats this harmlessly.
		if err := s.mirrorRequests(ctx, se.ID, e, m); err != nil {
			if ctx.Err() == nil {
				s.partLog("mirror").Error("storing the requests", "session", se.ID, "seq", e.Seq, logging.Err(err))
			}
			return false
		}
		if err := s.Store.ApplyMirror(ctx, se.ID, m); err != nil {
			s.partLog("mirror").Error("storing the session's row", "session", se.ID, logging.Err(err))
			return false
		}
		// After the apply: a failed one replays the event from the stored seq, which would log it twice.
		s.logEvent(se, e, tools)
		if m.Mode != "" && m.Mode != mode {
			mode = m.Mode
			inPlan() // every change of the mode (the owner's, the agent's own) passes here
		}
		if m.TurnEnded || m.Status == string(event.SessionStatusDone) { // its status comes after its end
			s.pullsAgain(se.ID)
		}
		// The last background task ending within a turn arms nothing: that turn's end does.
		if m.TurnEnded || !turnOpen && m.Background != nil && *m.Background == 0 {
			s.armRename(se.ID, ns)
		}
		if m.TurnEnded {
			if se.RevisionOf != nil {
				// An approval waits for its turn's end (deliverRevision); beside the mirror, as below.
				s.reviewing.Go(func() { s.deliverRevision(ctx, se.ID) })
			}
		}
		if se.RevisionOf != nil && m.Status != "" && !blocksSettle(Session{Status: m.Status}) && s.owesSettle(se.ID) {
			// A revision sent at its turn's end is set aside at the status after it (settleSent); beside the mirror, as
			// SettleIf takes its lock.
			s.reviewing.Go(func() { s.settleSent(ctx, se.ID) })
		}
		if m.SpecApproved != nil {
			// Beside the mirror: the end stops a host and waits for the children lock, which a create holds across a
			// sandbox start.
			s.reviewing.Go(func() { s.keepEndingSpecReview(ctx, se.ID) })
			if se.RevisionOf != nil {
				// Beside the mirror too: the send may start the build session's host.
				s.reviewing.Go(func() { s.deliverRevision(ctx, se.ID) })
			}
		}
		if publish {
			s.Publish(ctx, se.ID)
		}
		fresh := !e.TS.Before(s.now().Add(-noteMaxAge))
		switch {
		case m.Status != "" && m.Status != status:
			status = m.Status
			s.note(se.ID, ns, status, fresh)
		case fresh:
			s.caughtUp(ctx, se.ID, ns) // a waiting status still held is the present
		}
		s.armHeld(ctx, se.ID, ns)
	}
	return false
}

// messageText is what a message stands for as a task: its text, or for one the owner sent with none (a build from a
// spec) the build of the spec it carries, named by its title where that is known.
func messageText(um *event.UserMessage) string {
	switch {
	case um.Text != "":
		return um.Text
	case um.Spec != nil && um.Spec.Title != "":
		return "Build the approved spec " + um.Spec.Title
	case um.Origin == event.MessageOriginUser:
		return "Build the approved spec"
	}
	return ""
}

// toolInfo is what the follower keeps of a started tool until it finishes, for its finish line.
type toolInfo struct {
	name       string
	kind       event.ToolKind
	background bool
	started    time.Time // the tool.started event's time
}

// slowTool is the duration from which a finished tool is logged even when it went well.
const slowTool = 60_000 // ms

// logEvent writes what a session does to the server log: turns, bash tools starting, slow or failed tools
// finishing. Never content (messages, commands, paths, output): ids, names, codes and numbers only. tools holds
// the turn's open tools, kept by the follower across stream reconnects; only a tool started before a server
// restart finishes with an empty name.
func (s *Service) logEvent(se Session, e event.Event, tools map[string]toolInfo) {
	attrs := []any{"session", se.ID, "project", se.ProjectID}
	if e.Turn != "" {
		attrs = append(attrs, "turn", e.Turn)
	}
	switch e.Kind {
	case event.KindTurnStarted:
		if p, err := e.Payload(); err == nil {
			ts := p.(*event.TurnStarted)
			origin := ts.Origin
			if origin == "" {
				origin = event.TurnOriginUser
			}
			s.Log.Info("turn started", append(attrs, "origin", origin, "model", ts.Model, "effort", ts.Effort)...)
		}
	case event.KindTurnEnded:
		if p, err := e.Payload(); err == nil {
			te := p.(*event.TurnEnded)
			attrs = append(attrs, "outcome", te.Outcome, "took", time.Duration(te.DurationMs)*time.Millisecond)
			if te.ErrorCode != "" {
				attrs = append(attrs, "error_code", te.ErrorCode)
			}
			if e.Cmd != "" {
				attrs = append(attrs, "cmd", e.Cmd)
			}
			if te.Usage != nil {
				attrs = append(attrs, "input_tokens", te.Usage.InputTokens, "output_tokens", te.Usage.OutputTokens)
				if te.Usage.CacheReadTokens != 0 {
					attrs = append(attrs, "cache_read_tokens", te.Usage.CacheReadTokens)
				}
				if te.Usage.CacheWriteTokens != 0 {
					attrs = append(attrs, "cache_write_tokens", te.Usage.CacheWriteTokens)
				}
			}
			s.Log.Info("turn ended", attrs...)
		}
		clear(tools)
	case event.KindSessionStarted:
		if p, err := e.Payload(); err == nil {
			ss := p.(*event.SessionStarted)
			if len(ss.Tools) == 0 {
				break
			}
			names := slices.Sorted(slices.Values(ss.Tools))
			servers := slices.Sorted(slices.Values(ss.MCPServers))
			toolNames, serverNames := strings.Join(names, ","), strings.Join(servers, ",")
			key := toolNames + "|" + serverNames
			s.toolSetsMu.Lock()
			same := s.toolSets[se.ID] == key
			if !same {
				if s.toolSets == nil {
					s.toolSets = map[string]string{}
				}
				s.toolSets[se.ID] = key
			}
			s.toolSetsMu.Unlock()
			if !same {
				s.Log.Info("session tools", append(attrs, "provider", ss.Provider, "tools", len(names),
					"tool_names", toolNames, "mcp_servers", serverNames)...)
			}
		}
	case event.KindToolStarted:
		if p, err := e.Payload(); err == nil {
			ts := p.(*event.ToolStarted)
			tools[ts.ToolID] = toolInfo{name: ts.Name, kind: ts.Kind, background: ts.Background, started: e.TS}
			if ts.Kind == event.ToolKindBash {
				attrs = append(attrs, "tool", ts.Name, "kind", ts.Kind)
				if ts.Background {
					attrs = append(attrs, "background", true)
				}
				s.Log.Info("tool started", attrs...)
			}
		}
	case event.KindToolFinished:
		if p, err := e.Payload(); err == nil {
			tf := p.(*event.ToolFinished)
			t := tools[tf.ToolID]
			delete(tools, tf.ToolID)
			dur := tf.DurationMs
			if dur == 0 && !t.started.IsZero() {
				// durationMs is optional: the difference of the two event times (host write times, so approximate).
				dur = e.TS.Sub(t.started).Milliseconds()
			}
			if dur < slowTool && tf.Status == event.ToolStatusOk {
				return
			}
			attrs = append(attrs, "tool", t.name, "kind", t.kind, "outcome", tf.Status,
				"took", time.Duration(dur)*time.Millisecond)
			if tf.Result != nil && tf.Result.ExitCode != 0 {
				attrs = append(attrs, "exit_code", tf.Result.ExitCode)
			}
			if t.background {
				attrs = append(attrs, "background", true)
			}
			s.Log.Info("tool finished", attrs...)
		}
	}
}
