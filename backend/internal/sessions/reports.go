package sessions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxwait"
)

// The reports: a started session that is done, failed or waits for the owner tells its parent once per status
// change (child.report to the parent's host, which queues it behind a running turn and delivers it as a turn of its
// own). What is due comes from the row alone (status_seq above reported_seq), so a Flow restart loses none and sends
// none twice: the command id names the status, and the host answers a repeat as a duplicate. A review session
// reports nothing in any state: its result is read with a wait.

const (
	// reportTick is how often RunReports looks besides its wakes: the hub drops events when a subscriber's buffer is
	// full, and a sandbox coming up is no session.updated.
	reportTick = 5 * time.Second
	// reportSummaryMax bounds a report's summary in bytes, cut at a rune boundary, the cut line included.
	reportSummaryMax = 4000
	// reportSendTimeout bounds one report's send.
	reportSendTimeout = 30 * time.Second
	// reportBackoffMin and reportBackoffMax bound how long a parent whose send failed is skipped: from the first,
	// doubling per failure up to the second, gone with the next success.
	reportBackoffMin = 5 * time.Second
	reportBackoffMax = 5 * time.Minute
	// reportParents bounds the parents sent to at once: each parent's reports go out in order on their own, and no
	// pass waits for them, so a slow parent holds up only its own.
	reportParents = 8
)

// outbox holds the sends under way, one per session sent to. Passes start them and do not wait: a send can take as
// long as its session's host start, which no timeout of the send ends. The reports and the replies have one each.
type outbox struct {
	kick func() // wakes RunReports
	sem  chan struct{}
	wg   sync.WaitGroup

	mu   sync.Mutex
	open map[string]*outSend
}

// outSend is a session's send: over and failed once it returned, skipped when a pass found more due meanwhile.
type outSend struct{ over, failed, skipped bool }

func newOutbox(kick func()) *outbox {
	return &outbox{kick: kick, sem: make(chan struct{}, reportParents), open: map[string]*outSend{}}
}

// settle takes the sends that are over out and books them in backoff: failed backs the session off, success clears it.
// A pass calls it before it reads what is due, so that it sends nothing a send still under way then has delivered.
func (o *outbox) settle(backoff backoffs, now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for id, e := range o.open {
		switch {
		case !e.over:
			continue
		case e.failed:
			backoff.fail(id, now)
		default:
			delete(backoff, id)
		}
		delete(o.open, id)
	}
}

// busy reports whether a send to id is under way or not settled; what the pass skips for it gets a pass after it.
func (o *outbox) busy(id string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	e := o.open[id]
	if e == nil {
		return false
	}
	if e.over {
		o.kick()
	}
	e.skipped = true
	return true
}

// start runs send, which returns false for a failed send, for id in the background; id must not be busy.
func (o *outbox) start(id string, send func() bool) {
	e := &outSend{}
	o.mu.Lock()
	o.open[id] = e
	o.mu.Unlock()
	o.wg.Go(func() {
		o.sem <- struct{}{}
		ok := send()
		<-o.sem
		o.mu.Lock()
		defer o.mu.Unlock()
		e.over, e.failed = true, !ok
		// Not after every send: a row that stays due without a failed send (the store is down) waits for the tick.
		if e.failed || e.skipped {
			o.kick()
		}
	})
}

// reportBackoff is a parent's back-off after a failed send: its reports are skipped until until; delay is the one
// that set until, the next failure doubles it.
type reportBackoff struct {
	until time.Time
	delay time.Duration
}

// backoffs are the back-offs of what is tried again after a failure, by id.
type backoffs map[string]reportBackoff

// fail backs id off from now, twice as long as the last time.
func (b backoffs) fail(id string, now time.Time) {
	d := min(max(b[id].delay*2, reportBackoffMin), reportBackoffMax)
	b[id] = reportBackoff{until: now.Add(d), delay: d}
}

// wait is how long id is still backed off at now; not positive: it may be tried.
func (b backoffs) wait(id string, now time.Time) time.Duration {
	if e, ok := b[id]; ok {
		return e.until.Sub(now)
	}
	return 0
}

// keep drops the back-offs of the ids not due.
func (b backoffs) keep(due func(id string) bool) {
	maps.DeleteFunc(b, func(id string, _ reportBackoff) bool { return !due(id) })
}

// GoReports runs RunReports in the background, held for WaitReports.
func (s *Service) GoReports(ctx context.Context) { s.reporting.Go(func() { s.RunReports(ctx) }) }

// WaitReports waits for the RunReports that GoReports started to return (after its ctx ended): no write of it lands
// after the database closed.
func (s *Service) WaitReports() { s.reporting.Wait() }

// RunReports sends the reports due until ctx ends. A pass runs on a kick (a wait released its holds), a
// session.updated, every reportTick, and when the earliest done held for its quiet time is due. The first pass runs
// one tick after the start, not at once: after a Flow restart flowd first sends the waits still open again, so
// their holds are known before a report could tell the same state. Beside the passes, and over
// with them, runStuck ends stuck review sessions.
func (s *Service) RunReports(ctx context.Context) {
	kick := s.reportKicks()
	var updates <-chan apitypes.AppEvent
	if s.Hub != nil {
		if ch, unsubscribe, ok := s.Hub.Subscribe(""); ok {
			defer unsubscribe()
			updates = ch
		}
	}
	tick := time.NewTicker(cmp.Or(s.reportTick, reportTick))
	defer tick.Stop()
	due := time.NewTimer(time.Hour)
	due.Stop()
	defer due.Stop()
	select {
	case <-ctx.Done():
		return
	case <-tick.C:
	}
	var stuck sync.WaitGroup
	defer stuck.Wait()
	stuck.Go(func() { s.runStuck(ctx) })
	// The back-offs live as long as this loop: a Flow restart sends to every parent at once again.
	backoff := backoffs{}
	reports, replies := newOutbox(s.kickReports), newOutbox(s.kickReports)
	defer reports.wg.Wait()
	defer replies.wg.Wait()
	for {
		if next := s.startReports(ctx, backoff, reports); next > 0 {
			due.Reset(next)
		} else {
			due.Stop()
		}
		s.replyPass(ctx, replies) // the replies to other sessions' messages (replies.go)
		if !waitReportWake(ctx, kick, tick.C, due.C, &updates) {
			return
		}
	}
}

// waitReportWake waits for RunReports' next pass: true; false once ctx ended. A closed hub leaves the tick.
func waitReportWake(ctx context.Context, kick <-chan struct{}, tick, due <-chan time.Time,
	updates *<-chan apitypes.AppEvent) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-kick:
			return true
		case <-tick:
			return true
		case <-due:
			return true
		case e, ok := <-*updates:
			if !ok {
				*updates = nil
				continue
			}
			if e.Kind == apitypes.AppEventKindSessionUpdated {
				return true
			}
		}
	}
}

// reportKicks is the channel kickReports sends on, made on first use.
func (s *Service) reportKicks() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reportKick == nil {
		s.reportKick = make(chan struct{}, 1)
	}
	return s.reportKick
}

// kickReports wakes RunReports for a pass; one wake pending is enough.
func (s *Service) kickReports() {
	select {
	case s.reportKicks() <- struct{}{}:
	default:
	}
}

// startReports starts sending the reports due, in out. It returns how long until the earliest done held for its quiet
// time or the earliest back-off of a parent with reports due ends (0: none). A report never starts the sandbox: not
// warm, the pass sends nothing and the rows stay due. Each parent's reports go out in order, the parents' side by side
// (at most reportParents at once); a parent still being sent to is skipped until that is over, one whose send failed is
// backed off (backoff, by parent id) and skipped until its back-off ends, the others are not held up. A back-off goes
// with a success and once its parent has nothing due (also when the parent or its children were archived or deleted). A
// review session is marked reported whatever its parent's back-off.
func (s *Service) startReports(ctx context.Context, backoff backoffs, out *outbox) time.Duration {
	out.settle(backoff, s.now())
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		if !sandboxwait.NotRunning(err) && ctx.Err() == nil {
			s.partLog("reports").Debug("reaching the sandbox", logging.Err(err))
		}
		return 0
	}
	list, err := s.Store.Unreported(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.partLog("reports").Warn("reading the sessions due", logging.Err(err))
		}
		return 0
	}
	quiet := cmp.Or(s.doneQuiet, doneQuiet)
	now := s.now()
	var next time.Duration
	sooner := func(d time.Duration) {
		if d > 0 && (next == 0 || d < next) {
			next = d
		}
	}
	due := map[string]bool{}
	var parents []string
	send := map[string][]Session{}
	for _, child := range list {
		par := ""
		if child.ParentID != nil {
			par = *child.ParentID
		}
		review := child.ReviewRole != ""
		if !review { // nothing is sent for one: it keeps no back-off
			due[par] = true
		}
		// A queued message starts the next turn within the quiet time: a done younger than that is not final.
		if child.Status == string(event.SessionStatusDone) {
			if wait := child.StatusAt.Add(quiet).Sub(now); wait > 0 {
				sooner(wait)
				continue
			}
		}
		if s.reportHeld(child.ID) {
			continue
		}
		if review {
			s.report(ctx, api, child) // only marks it: neither its parent's back-off nor a failed send delays that
			continue
		}
		if out.busy(par) {
			continue
		}
		if wait := backoff.wait(par, now); wait > 0 {
			sooner(wait)
			continue
		}
		if _, ok := send[par]; !ok {
			parents = append(parents, par)
		}
		send[par] = append(send[par], child)
	}
	backoff.keep(func(par string) bool { return due[par] })
	for _, par := range parents {
		out.start(par, func() bool {
			for _, child := range send[par] {
				if ctx.Err() != nil {
					return true
				}
				if !s.report(ctx, api, child) {
					return false // the rest waits for the back-off: a send to that parent is likely to fail too
				}
			}
			return true
		})
	}
	return next
}

// reportHeld reports whether a child.wait running names the session.
func (s *Service) reportHeld(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.waitHolds[id] > 0
}

// reportOutcome is what a report tells of a status.
func reportOutcome(status string) event.ReportOutcome {
	switch event.SessionStatus(status) {
	case event.SessionStatusDone:
		return event.ReportOutcomeDone
	case event.SessionStatusFailed:
		return event.ReportOutcomeFailed
	}
	return event.ReportOutcomeNeedsUser
}

// runStuck is endStuck at once and every reportTick until ctx ends. Not part of a report pass: an end stops a host,
// which takes its time, and no report waits for that.
func (s *Service) runStuck(ctx context.Context) {
	tick := time.NewTicker(cmp.Or(s.reportTick, reportTick))
	defer tick.Stop()
	backoff := backoffs{}
	for {
		s.endStuck(ctx, backoff)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// endStuck ends the review sessions waiting for the owner that nobody will use again (abandoned), and those of an ended
// signal target that its own end (EndReviews) left, mid-turn too: that one tries once, and Flow may stop before it. So
// may it before the end of an approved spec's (keepEndingSpecReview): those likewise. One that fails or is left for a
// message in its queue is tried again after its back-off (by session id, gone once it is listed no more); one no longer
// abandoned under its lock at the next tick. A sandbox not warm is left alone. An ended one is never listed again
// (Store.StuckReviews).
func (s *Service) endStuck(ctx context.Context, backoff backoffs) {
	if _, err := s.Sandboxes.Warm(ctx); err != nil {
		return // startReports logs it
	}
	list, err := s.Store.StuckReviews(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("reading the review sessions waiting for the owner", logging.Err(err))
		}
		return
	}
	stuck := map[string]bool{}
	for _, se := range list {
		stuck[se.ID] = true
		roundOver := !stuckReview(se) // not waiting: listed for its signal target's end or its spec's approval
		if !roundOver && !s.abandoned(se) || backoff.wait(se.ID, s.now()) > 0 {
			continue
		}
		var queued bool
		if roundOver {
			err = s.endOfRound(ctx, se)
		} else {
			queued, err = s.endUnlessQueued(ctx, se.ID)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			s.Log.Warn("ending a review session nobody waits for", "session", se.ID, logging.Err(err))
		}
		// Queued took reading the whole log: not again at the next tick.
		if queued || err != nil {
			backoff.fail(se.ID, s.now())
		} else {
			delete(backoff, se.ID)
		}
	}
	backoff.keep(func(id string) bool { return stuck[id] })
}

// endOfRound ends a review session whose signal target ended, which nothing takes back, or whose spec's plan was
// approved: a new plan does take that back, so it is asked again under the children lock, as in endSpecReview. Taken,
// it is left for the next tick: a create holds that lock across a sandbox start.
func (s *Service) endOfRound(ctx context.Context, se Session) error {
	if se.ParentID != nil {
		unlock, ok := s.tryLock("children-" + *se.ParentID)
		if !ok {
			return nil
		}
		defer unlock()
		lead, err := s.Store.Get(ctx, *se.ParentID)
		if err != nil {
			return err
		}
		if lead.SignalTargetID == nil && lead.SpecApprovedAt == nil {
			return nil
		}
	}
	defer s.Lock(se.ID)()
	return s.endLocked(ctx, se.ID)
}

// report tells child's parent the child's status, read again under the report's lock: still due, the same status,
// no next turn begun, no wait holding it. A review session's parent, and a parent gone, archived or a built spec, is told nothing, and the status counts
// as told. A failed send leaves the row due: the next pass sends the same command again. False only for a failed send.
func (s *Service) report(ctx context.Context, api flowdproto.API, child Session) bool {
	defer s.Lock("report-" + child.ID)()
	if s.reportHeld(child.ID) {
		return true
	}
	cur, err := s.Store.Get(ctx, child.ID)
	if err != nil || over(cur) || cur.StatusSeq != child.StatusSeq || cur.ReportedSeq >= cur.StatusSeq {
		return true
	}
	child = cur
	if child.ReviewRole != "" {
		// Queued behind the open turn, a report would tell what a wait told there again, in a turn of its own; a late one
		// would bring objections to work already done.
		s.markReported(ctx, child)
		return true
	}
	// Its next turn is mirrored, the status after it not yet: the row's text is gone with that start, and the status is
	// no longer the child's. An open turn that waits for the owner is told.
	if child.TurnStartedAt != nil && !waitsForOwner(child.Status) {
		return true
	}
	if child.ParentID == nil {
		return true
	}
	parent, err := s.Store.Get(ctx, *child.ParentID)
	switch {
	case errors.Is(err, ErrNotFound) || err == nil && (parent.ArchivedAt != nil || frozen(parent)):
		s.markReported(ctx, child)
		return true
	case err != nil:
		if ctx.Err() == nil {
			s.partLog("reports").Warn("reading the parent", "session", child.ID, "parent", *child.ParentID, logging.Err(err))
		}
		return true
	}
	outcome := reportOutcome(childStatus(child))
	summary := s.reportSummary(ctx, api, child)
	sendCtx, cancel := context.WithTimeout(ctx, reportSendTimeout)
	defer cancel()
	_, err = s.Command(sendCtx, parent.ID, fmt.Sprintf("report-%s-%d", child.ID, child.StatusSeq),
		event.CmdChildReport, event.ChildReport{Session: child.ID, Title: child.Title, Outcome: outcome,
			Summary: summary})
	var ae *apitypes.Error
	switch {
	case err == nil:
	case errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeSessionArchived:
		s.markReported(ctx, child)
		return true
	default:
		if ctx.Err() == nil {
			s.partLog("reports").Warn("sending", "session", child.ID, "parent", parent.ID, logging.Err(err))
		}
		return false
	}
	if !s.markReported(ctx, child) {
		return true
	}
	// The child's log tells the owner it reported; the report stands without it.
	if _, _, err := s.CommandIfRunning(sendCtx, child.ID, fmt.Sprintf("sent-%s-%d", child.ID, child.StatusSeq),
		event.CmdReportSent, event.ReportSent{ParentSession: parent.ID, Outcome: outcome}); err != nil &&
		ctx.Err() == nil {
		s.partLog("reports").Warn("telling the session it reported", "session", child.ID, logging.Err(err))
	}
	return true
}

// reportCutLine is appended to a cut summary; it counts toward reportSummaryMax.
const reportCutLine = "\n[Flow: cut here. get_status holds the session's last text in full.]"

// cutSummary returns s unchanged up to reportSummaryMax bytes; longer text is cut at a rune boundary so that text and
// reportCutLine fit within reportSummaryMax.
func cutSummary(s string) string {
	if len(s) <= reportSummaryMax {
		return s
	}
	return apitypes.CutBytes(s, reportSummaryMax-len(reportCutLine)) + reportCutLine
}

// reportSummary is a report's summary: the child's last_text (childText); for a session waiting for the owner with none, what
// it waits for; for a plan, the plan the turn proposed after it (a blank line between). Cut to reportSummaryMax
// (cutSummary).
func (s *Service) reportSummary(ctx context.Context, api flowdproto.API, child Session) string {
	sum := childText(child)
	if sum == "" {
		switch event.SessionStatus(child.Status) {
		case event.SessionStatusPlan:
			sum = "Waits for the owner: plan approval."
		case event.SessionStatusQuestion:
			sum = "Waits for the owner: a question."
		case event.SessionStatusApproval:
			sum = "Waits for the owner: a permission."
		}
	}
	if child.Status == string(event.SessionStatusPlan) {
		if plan := s.turnPlan(ctx, api, child); plan != "" {
			sum += "\n\n" + plan
		}
	}
	return cutSummary(sum)
}

// turnPlan is the plan of the last plan.proposed in child's open turn up to its status event, "" for none or a log
// that cannot be read (logged).
func (s *Service) turnPlan(ctx context.Context, api flowdproto.API, child Session) string {
	plan := ""
	err := readTurn(ctx, api, child.ID, child.TurnEndSeq, child.StatusSeq, func(e event.Event) {
		switch e.Kind {
		case event.KindTurnStarted:
			plan = ""
		case event.KindPlanProposed:
			if p, err := e.Payload(); err == nil {
				plan = p.(*event.PlanProposed).Plan
			}
		}
	})
	if err != nil {
		if ctx.Err() == nil {
			s.partLog("reports").Warn("reading the plan from the log", "session", child.ID, logging.Err(err))
		}
		return ""
	}
	return plan
}

// markReported records child's status as told its parent; false (logged) when the write failed.
func (s *Service) markReported(ctx context.Context, child Session) bool {
	if err := s.Store.MarkReported(ctx, child.ID, child.StatusSeq); err != nil {
		if ctx.Err() == nil {
			s.partLog("reports").Warn("marking a session reported", "session", child.ID, logging.Err(err))
		}
		return false
	}
	return true
}
