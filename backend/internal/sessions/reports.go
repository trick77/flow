package sessions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// The reports: a started session that is done, failed or waits for the owner tells its parent once per status
// change (child.report to the parent's host, which queues it behind a running turn and delivers it as a turn of its
// own). What is due comes from the row alone (status_seq above reported_seq), so a Flow restart loses none and sends
// none twice: the command id names the status, and the host answers a repeat as a duplicate.

const (
	// reportTick is how often RunReports looks besides its wakes: the hub drops events when a subscriber's buffer is
	// full, and a sandbox coming up is no session.updated.
	reportTick = 5 * time.Second
	// reportSummaryMax bounds a report's summary in bytes, cut at a rune boundary.
	reportSummaryMax = 4000
	// reportSendTimeout bounds one report's send: a slow parent must not hold up the others for long.
	reportSendTimeout = 30 * time.Second
)

// GoReports runs RunReports in the background, held for WaitReports.
func (s *Service) GoReports(ctx context.Context) { s.reporting.Go(func() { s.RunReports(ctx) }) }

// WaitReports waits for the RunReports that GoReports started to return (after its ctx ended): no write of it lands
// after the database closed.
func (s *Service) WaitReports() { s.reporting.Wait() }

// RunReports sends the reports due until ctx ends. A pass runs on a kick (a wait released its holds), a
// session.updated, every reportTick, and when the earliest done held for its quiet time is due. The first pass runs
// one tick after the start, not at once: after a Flow restart flowd first sends the waits still open again, so
// their holds are known before a report could tell the same state.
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
	for {
		if next := s.reportPass(ctx); next > 0 {
			due.Reset(next)
		} else {
			due.Stop()
		}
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

// reportPass sends the reports due. It returns how long until the earliest done held for its quiet time is due (0:
// none). A report never starts the sandbox: not warm, the pass sends nothing and the rows stay due.
func (s *Service) reportPass(ctx context.Context) time.Duration {
	if _, err := s.Sandboxes.Warm(ctx); err != nil {
		if !NotRunning(err) && ctx.Err() == nil {
			s.Log.Debug("reports: reaching the sandbox", "err", err)
		}
		return 0
	}
	list, err := s.Store.Unreported(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("reports: reading the sessions due", "err", err)
		}
		return 0
	}
	quiet := cmp.Or(s.doneQuiet, doneQuiet)
	now := s.now()
	var next time.Duration
	for _, child := range list {
		if ctx.Err() != nil {
			return 0
		}
		// A queued message starts the next turn within the quiet time: a done younger than that is not final.
		if child.Status == string(event.SessionStatusDone) {
			if wait := child.StatusAt.Add(quiet).Sub(now); wait > 0 {
				if next == 0 || wait < next {
					next = wait
				}
				continue
			}
		}
		if s.reportHeld(child.ID) {
			continue
		}
		s.report(ctx, child)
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

// report tells child's parent the child's status, read again under the report's lock: still due, the same status,
// no wait holding it. A parent gone or archived is told nothing, and the status counts as told. A failed send leaves
// the row due: the next pass sends the same command again.
func (s *Service) report(ctx context.Context, child Session) {
	defer s.Lock("report-" + child.ID)()
	if s.reportHeld(child.ID) {
		return
	}
	cur, err := s.Store.Get(ctx, child.ID)
	if err != nil || cur.ArchivedAt != nil || cur.StatusSeq != child.StatusSeq || cur.ReportedSeq >= cur.StatusSeq {
		return
	}
	child = cur
	if child.ParentID == nil {
		return
	}
	parent, err := s.Store.Get(ctx, *child.ParentID)
	switch {
	case errors.Is(err, ErrNotFound) || err == nil && parent.ArchivedAt != nil:
		s.markReported(ctx, child)
		return
	case err != nil:
		if ctx.Err() == nil {
			s.Log.Warn("reports: reading the parent", "session", child.ID, "parent", *child.ParentID, "err", err)
		}
		return
	}
	outcome := reportOutcome(child.Status)
	sendCtx, cancel := context.WithTimeout(ctx, reportSendTimeout)
	defer cancel()
	_, err = s.Command(sendCtx, parent.ID, fmt.Sprintf("report-%s-%d", child.ID, child.StatusSeq),
		event.CmdChildReport, event.ChildReport{Session: child.ID, Title: child.Title, Outcome: outcome,
			Summary: apitypes.CutBytes(child.LastText, reportSummaryMax)})
	var ae *apitypes.Error
	switch {
	case err == nil:
	case errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeSessionArchived:
		s.markReported(ctx, child)
		return
	default:
		if ctx.Err() == nil {
			s.Log.Warn("reports: sending", "session", child.ID, "parent", parent.ID, "err", err)
		}
		return
	}
	if !s.markReported(ctx, child) {
		return
	}
	// The child's log tells the owner it reported; the report stands without it.
	if _, _, err := s.CommandIfRunning(sendCtx, child.ID, fmt.Sprintf("sent-%s-%d", child.ID, child.StatusSeq),
		event.CmdReportSent, event.ReportSent{ParentSession: parent.ID, Outcome: outcome}); err != nil &&
		ctx.Err() == nil {
		s.Log.Warn("reports: telling the session it reported", "session", child.ID, "err", err)
	}
}

// markReported records child's status as told its parent; false (logged) when the write failed.
func (s *Service) markReported(ctx context.Context, child Session) bool {
	if err := s.Store.MarkReported(ctx, child.ID, child.StatusSeq); err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("reports: marking a session reported", "session", child.ID, "err", err)
		}
		return false
	}
	return true
}
