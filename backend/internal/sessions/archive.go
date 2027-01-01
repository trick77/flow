package sessions

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
)

// cleanupIncomplete reports whether err is flowdproto.ErrCleanupIncomplete in every error it joins: the host
// stopped, only leftovers stayed, which the sandbox's next bring-up removes (Sweep). One joined error of any other
// kind (a terminal left open, a failing flowd) is no such failure.
func cleanupIncomplete(err error) bool {
	if err == nil || !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		return false
	}
	if err == flowdproto.ErrCleanupIncomplete { //nolint:errorlint // the sentinel itself ends the walk
		return true
	}
	switch u := err.(type) { //nolint:errorlint // walks the tree by hand: errors.Is answers for any one branch
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			if !cleanupIncomplete(e) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		if inner := u.Unwrap(); errors.Is(inner, flowdproto.ErrCleanupIncomplete) {
			return cleanupIncomplete(inner)
		}
	}
	return true // matched by its own Is (flowdclient's error across the HTTP hop)
}

// Archive closes a session's terminals, stops its host and drops its work (the owner's drop: worktrees dirty or not,
// branches with commits of their own or not, the agent's session state), then marks it archived and ends its
// follower. Its log stays only as long as something reads it: the close of its final recap pass drops it
// (dropLogOf), and with recaps off the archive closes that pass itself and drops it at once; its row and recap stay.
// A stopped sandbox is not started for it: nothing of the session runs there, so the session is marked archived with
// its cleanup pending, which the sandbox's next bring-up does (Sweep), its log drop after it. One that is not warm
// while its instance may run fails the archive. A remove that stopped the host but left leftovers
// (flowdproto.ErrCleanupIncomplete, and no other failure) archives the session with its cleanup pending too.
// Every session it started goes along, in its worktrees or their own: stopped before anything of it is removed and
// archived right after, before it is; one that fails fails the archive. A started session itself is conflict while
// the one that started it is live: it goes with that one, or that one ends it. A build and its spec are archived
// together (groupOf), each with the sessions it started. Archiving an archived session again archives what is left of
// its group, else changes nothing.
func (s *Service) Archive(ctx context.Context, id string) error {
	return s.archive(ctx, id, true, nil)
}

// ArchiveUnlessLoss is Archive for an owner who has not confirmed a loss. Under the locks it stops the hosts and closes
// the terminals of the session and those it started first, so nothing writes any more, then checks them all (lossOf): an
// archive the check finds work in is refused with work_would_be_lost and the check, and the sessions stay stopped, not
// archived (the next message to one starts its host again with resume). A stopped sandbox cannot be checked and is
// refused the same way (reachable false); a failing check is sandbox_unavailable.
func (s *Service) ArchiveUnlessLoss(ctx context.Context, id string) error {
	return s.archive(ctx, id, false, nil)
}

// ErrKept means ArchiveUnlessLossIf's caller kept the session: may answered false.
var ErrKept = errors.New("sessions: session kept")

// ArchiveUnlessLossIf is ArchiveUnlessLoss for a caller that archives unasked (a schedule's later run): may is asked
// with the locks held, of the session as it is then (RunState), before anything is stopped, and false leaves the
// session untouched with ErrKept. The locks are waited for, as long as a host start for the owner's message takes;
// what the caller read before them is old by then. Whatever takes the session over for the owner holds its lock while
// it writes that on the row: a message's send (ownerWrites), a pin (Update).
func (s *Service) ArchiveUnlessLossIf(ctx context.Context, id string, may func(RunState) bool) error {
	return s.archive(ctx, id, false, may)
}

// archive is Archive (drop) or ArchiveUnlessLoss, with may ArchiveUnlessLossIf, of the session's group (groupOf). The
// sessions each member started are locked with it, and no new one starts meanwhile (childCreate holds the same lock
// and looks again after it): it waits for a create_session under way.
// Locks are always taken in this order: children-<member> of each member, their sessions, the members; members and
// sessions by id, so two archives of one group take them alike. The started sessions' reports are held meanwhile;
// refused or failed, the turns its stops cut off count as told (cutOff): a report would start a member's host again.
func (s *Service) archive(ctx context.Context, id string, drop bool, may func(RunState) bool) error {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		return err
	}
	if se.ArchivedAt == nil {
		if err := s.ownerArchives(ctx, se); err != nil {
			return err
		}
	}
	for {
		group, err := s.groupOf(ctx, se)
		if err != nil || len(group) == 0 {
			return err // archived, and the rest of its group too
		}
		if grew, err := s.archiveGroup(ctx, se, group, drop, may); !grew {
			return err
		}
	}
}

// archiveGroup is archive of se's group as read before the locks. grew: a build or revision of a member was made while
// it waited for them; nothing was done, and the group is to be read anew.
func (s *Service) archiveGroup(ctx context.Context, se Session, group []Session, drop bool, may func(RunState) bool) (
	grew bool, err error) {
	id := se.ID
	byID := make([]string, 0, len(group))
	for _, m := range group {
		byID = append(byID, m.ID)
	}
	slices.Sort(byID)
	for _, m := range byID {
		defer s.Lock("children-" + m)()
	}
	members, err := s.withStarted(ctx, group)
	if err != nil {
		return false, err
	}
	var started []Session
	for _, m := range members {
		started = append(started, m.started...)
	}
	ids := make([]string, 0, len(started))
	for _, c := range started {
		ids = append(ids, c.ID)
	}
	for _, c := range slices.Sorted(slices.Values(ids)) {
		defer s.Lock(c)()
	}
	for _, m := range byID {
		defer s.Lock(m)()
	}
	// From se as first read: an open revision sent meanwhile still goes alone, its build was not asked for.
	now, err := s.groupOf(ctx, se)
	if err != nil {
		return false, err
	}
	for _, m := range now {
		if !slices.Contains(byID, m.ID) {
			return true, nil
		}
	}
	if may != nil {
		st, err := s.RunState(ctx, id)
		if errors.Is(err, ErrNotFound) {
			return false, apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		if err != nil {
			return false, err
		}
		if !st.Archived && !may(st) {
			return false, ErrKept
		}
	}
	var told map[string]int64
	s.holdReports(ids)
	defer func() { s.releaseReports(ctx, ids, told) }()
	// Read again under the locks and the holds: the state the stops meet.
	started = started[:0]
	for i := range members {
		for j, c := range members[i].started {
			if members[i].started[j], err = s.Store.Get(ctx, c.ID); err != nil {
				return false, err
			}
		}
		started = append(started, members[i].started...)
	}
	if err := s.archiveGroupLocked(ctx, members, drop); err != nil {
		told = s.cutOff(ctx, started)
		return false, err
	}
	return false, nil
}

// groupMember is a session archived with its group, and the sessions it started that go along.
type groupMember struct {
	id      string
	started []Session
}

// withStarted reads the sessions each of group started.
func (s *Service) withStarted(ctx context.Context, group []Session) ([]groupMember, error) {
	members := make([]groupMember, len(group))
	for i, m := range group {
		started, err := s.Store.Children(ctx, m.ID)
		if err != nil {
			return nil, err
		}
		members[i] = groupMember{id: m.ID, started: started}
	}
	return members, nil
}

// groupOf is the group of sessions archived as one with se, those not archived: a build session with the spec
// session it was started from (spec_id) and its revisions, open or sent (revision_of), a spec session with the build
// sessions started from it (Store.Linked), a sent revision with its build; an open revision's archive takes only it. So
// archiving one archives all, as a session's archive takes the sessions it started. Builds come first: a fork works
// in its spec session's directory and is stopped and archived before that goes. A session of no group is alone in
// it; se archived is not in it.
func (s *Service) groupOf(ctx context.Context, se Session) ([]Session, error) {
	seen := map[string]bool{se.ID: true}
	all := []Session{se}
	for i := 0; i < len(all); i++ {
		m := all[i]
		next, err := s.Store.Linked(ctx, m.ID)
		if err != nil {
			return nil, err
		}
		// Up: the spec a build was started from, the build a sent revision belongs to (an open one goes alone).
		up := m.SpecID
		if m.RevisionOf != nil && m.RevisionSentAt != nil {
			up = m.RevisionOf
		}
		if up != nil {
			linked, err := s.Store.Get(ctx, *up)
			switch {
			case err == nil:
				next = append(next, linked)
			case !errors.Is(err, ErrNotFound):
				return nil, err
			}
		}
		for _, n := range next {
			if !seen[n.ID] && n.ArchivedAt == nil {
				seen[n.ID] = true
				all = append(all, n)
			}
		}
	}
	all = slices.DeleteFunc(all, func(m Session) bool { return m.ArchivedAt != nil })
	specLast := func(m Session) int {
		if rowKind(m) == apitypes.SessionKindSpec {
			return 1
		}
		return 0
	}
	slices.SortStableFunc(all, func(a, b Session) int { return cmp.Compare(specLast(a), specLast(b)) })
	return all, nil
}

// archiveGroupLocked is archive with the locks held, of a group's members in order. One member is archiveLocked.
// Several are archived as a whole or not at all: without drop every one of them and of the sessions they started is
// stopped first, then the check covers them all (lossOf each; a fork's is empty, its worktrees are its spec's), and
// anything to lose refuses the whole group, all left stopped; then each member is archived as dropped. A failure after
// that fails the archive, the members archived so far stay archived: a retry archives the rest (archive).
func (s *Service) archiveGroupLocked(ctx context.Context, members []groupMember, drop bool) error {
	if len(members) == 1 {
		return s.archiveLocked(ctx, members[0].id, members[0].started, drop)
	}
	if !drop {
		api, _, err := s.archiveSandbox(ctx, false)
		if err != nil {
			return err
		}
		for _, m := range members {
			for _, c := range m.started {
				if err := s.stop(ctx, api, c.ID, false); err != nil {
					return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
				}
			}
		}
		for _, m := range members {
			if err := s.stop(ctx, api, m.id, false); err != nil {
				return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
			}
		}
		if err := refuseLoss(groupLoss(ctx, api, members)); err != nil {
			return err
		}
	}
	// Nothing refuses the group any more, and a part of it must not go alone: the rest goes on without the caller.
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(len(members))*archiveWait)
	defer cancel()
	for _, m := range members {
		if err := s.archiveLocked(ctx, m.id, m.started, true); err != nil {
			return err
		}
	}
	return nil
}

// ownerArchives refuses (conflict) the owner's archive of a session another one started, while that one is live. With
// it archived or its row gone nothing else would ever archive this one: the owner may.
func (s *Service) ownerArchives(ctx context.Context, se Session) error {
	if se.ParentID == nil {
		return nil
	}
	parent, err := s.Store.Get(ctx, *se.ParentID)
	if errors.Is(err, ErrNotFound) || err == nil && parent.ArchivedAt != nil {
		return nil
	}
	if err != nil {
		return err
	}
	return apitypes.Fail(apitypes.ErrorCodeConflict, "archive the session that started it: this one goes along")
}

// cutOff is, for a failed archive, each of started whose turn its stop cut off with the seq it counts as told up to: the
// log's end at the stop, as the turn's end may not be mirrored yet. started are the rows from before the stops. One not
// archived, whose host does not run and whose turn was open at the stop: the row's, carried on by what the log holds
// after it. A turn that ended by itself before the stop is reported as any other. Also for a request given up meanwhile.
func (s *Service) cutOff(ctx context.Context, started []Session) map[string]int64 {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportSendTimeout)
	defer cancel()
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return nil // nothing was stopped
	}
	told := map[string]int64{}
	for _, c := range started {
		if running, err := hostRunning(ctx, api, c.ID); err != nil || running {
			continue
		}
		cur, err := s.Store.Get(ctx, c.ID)
		if err != nil || cur.ArchivedAt != nil {
			continue
		}
		s.mu.Lock()
		end := s.peekState(c.ID).stoppedSeq
		s.mu.Unlock()
		cut := c.TurnStartedAt != nil || blocksSettle(c)
		if err := readTurn(ctx, api, c.ID, c.LastSeq, end+1, func(e event.Event) {
			switch e.Kind {
			case event.KindTurnStarted:
				cut = true
			case event.KindTurnEnded:
				if p, err := e.Payload(); err == nil {
					o := p.(*event.TurnEnded).Outcome
					cut = o == event.TurnOutcomeInterrupted || o == event.TurnOutcomeLost
				}
			}
		}); err != nil {
			s.Log.Warn("reading how a stopped session's turn ended", "session", c.ID, logging.Err(err))
		}
		if cut {
			told[c.ID] = max(end, cur.StatusSeq)
		}
	}
	return told
}

// closePlan lets an archive end a plan or question the session's log still holds open (flowd's status plan or
// question), and reports whether there is one. A plain stop leaves the request open (the idle stop's, or this
// archive's own before its loss check), and only a host told to shut down for an archive expires it: when none runs,
// one is started held, as for a held command (it leaves the queue alone), for the remove stop that follows to tell.
// A start that fails is logged and the archive goes on: the log then ends in the open request, the row is set all
// the same. Never called for a sandbox that does not run. The session's lock is held.
func (s *Service) closePlan(ctx context.Context, api flowdproto.API, id string) bool {
	st, err := api.Session(ctx, id)
	if err != nil || (st.Status != event.SessionStatusPlan && st.Status != event.SessionStatusQuestion) {
		return false
	}
	if st.Unit.Running() {
		return true // the remove stop tells this host
	}
	defer s.markSend()()
	se, err := s.Store.Get(ctx, id)
	if err == nil {
		var spec flowdproto.SessionSpec
		if spec, err = s.Spec(ctx, se); err == nil {
			spec.ResumeReason = event.ResumeReasonCommand
			_, err = api.EnsureSession(ctx, spec)
		}
	}
	if err != nil {
		s.Log.Warn("starting a host to close an archived session's plan or question: left open in its log",
			"session", id, logging.Err(err))
	}
	return true
}

// archiveSandbox is the sandbox an archive works in. pending: it is proven stopped (ErrNotWarm, ErrNotFound), so
// nothing runs and the removal waits for its next bring-up; refused (work_would_be_lost, unchecked) without drop, as
// nothing can be checked. Any other failure (sandboxes.ErrMayRun among them: not warm, the instance not proven
// stopped) may leave a host with the session's credential running and fails the archive.
func (s *Service) archiveSandbox(ctx context.Context, drop bool) (api flowdproto.API, pending bool, err error) {
	api, err = s.Sandboxes.Warm(ctx)
	switch {
	case errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrNotFound):
		if !drop {
			check := unchecked()
			return nil, true, &apitypes.Error{Code: apitypes.ErrorCodeWorkWouldBeLost, ArchiveCheck: &check}
		}
		return nil, true, nil
	case errors.Is(err, sandboxes.ErrMayRun):
		return nil, false, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
	}
	return api, false, err
}

// refuseLoss refuses an archive whose check (lossOf, groupLoss) finds work to lose, or could not look.
func refuseLoss(check apitypes.ArchiveCheck, err error) error {
	if err != nil {
		return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
	}
	if losesWork(check) {
		return &apitypes.Error{Code: apitypes.ErrorCodeWorkWouldBeLost, ArchiveCheck: &check}
	}
	return nil
}

// archiveWait bounds what is left of one session's archive once it goes on without its caller (archiveLocked): as long
// as one call to flowd may take, a removal of large worktrees included.
const archiveWait = 5 * time.Minute

// archiveLocked is archive with the locks held, of any session; started are the sessions to take along. Until its check
// passed (with drop: until the sessions it started are stopped) the end of ctx ends it with nothing removed; from then
// on it goes on without ctx, for up to archiveWait: a browser's reload would otherwise leave the worktrees gone and the
// row not archived, or archived with nobody told.
func (s *Service) archiveLocked(ctx context.Context, id string, started []Session, drop bool) error {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil || se.ArchivedAt != nil {
		return err
	}
	api, pending, err := s.archiveSandbox(ctx, drop)
	if err != nil {
		return err
	}
	// The sessions it started are only stopped before its own removal worked: an archive refused or failed until then
	// leaves them as it leaves this one, not archived.
	if !pending {
		for _, c := range started {
			if err := s.stop(ctx, api, c.ID, false); err != nil {
				return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
			}
		}
	}
	if !drop {
		// Stopped first: the agent and a shell must not write after the check looked.
		if err := s.stop(ctx, api, id, false); err != nil {
			return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
		}
		if err := refuseLoss(lossOf(ctx, api, id, started)); err != nil {
			return err
		}
	}
	// Nothing refuses the archive any more: ctx's end is looked at once more, then no longer.
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), archiveWait)
	defer cancel()
	// A plan or question still open ends with the session (closePlan).
	planOpen := !pending && s.closePlan(ctx, api, id)
	var stopErr error
	if !drop {
		// Terminals and host are stopped already: only the remove is left. From here the worktrees may go while the
		// session stays unarchived (a failure below): its next start is no resume.
		s.setWorktreesUnsure(id, true)
		if stopErr = api.StopSession(ctx, id, true); errors.Is(stopErr, flowdproto.ErrNotFound) {
			stopErr = nil
		}
	} else if !pending {
		s.setWorktreesUnsure(id, true) // as above
		stopErr = s.stop(ctx, api, id, true)
	}
	if stopErr != nil {
		if !cleanupIncomplete(stopErr) {
			return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, stopErr.Error())
		}
		pending = true
		s.Log.Warn("archived session's cleanup incomplete, retried at the next sandbox start", "session", id,
			logging.Err(stopErr))
	}
	for _, c := range started {
		if err := s.archiveLocked(ctx, c.ID, nil, true); err != nil {
			return err // a retry removes nothing twice and archives the rest
		}
	}
	if api != nil {
		s.awaitMirror(ctx, api, id) // before the row says archived: a follower whose stream broke would not read on
	}
	err = s.Store.Archive(ctx, id, pending)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	// ErrNotFound: archived meanwhile by another call.
	archived := err == nil
	s.setWorktreesUnsure(id, false) // archived: never started again
	if n, err := s.Store.FailRequestsTo(ctx, id, replyArchived); err != nil {
		s.Log.Warn("answering the messages to an archived session", "session", id, logging.Err(err))
	} else if n > 0 {
		s.kickReports()
	}
	if s.Recaps == nil && archived {
		// No final pass runs for it now: closed here, so its log is due and a later switch to recaps finds nothing
		// open. Rows an earlier run left open stay as they are.
		if err := s.Store.CloseRecap(ctx, id); err != nil {
			s.Log.Warn("closing an archived session's recap", "session", id, logging.Err(err))
		} else {
			s.kickSearch()
		}
	}
	// The follower goes first: it must never be attached to a log being removed.
	s.unfollow(id)
	// The row of a session that waited on a plan or question is set here: the follower may be gone before it mirrors
	// what the stopping host logged for the request, and in a stopped sandbox nothing is logged at all (no sandbox is
	// started to close one). Written without an event, so it is no status to report to a session that started this
	// one.
	if cur, err := s.Store.Get(ctx, id); err == nil && (planOpen ||
		cur.Status == string(event.SessionStatusPlan) || cur.Status == string(event.SessionStatusQuestion)) {
		if err := s.Store.ApplyMirror(ctx, id, Mirror{Status: string(event.SessionStatusDone), At: cur.LastActivityAt,
			SetWaitingFor: true}); err != nil {
			s.Log.Warn("closing an archived session's plan on its row", "session", id, logging.Err(err))
		}
	}
	if !pending {
		// Due at once only when the pass is closed; with recaps on, the final pass reads the log first and its close
		// drops it.
		s.dropLogOf(ctx, api, id)
	}
	// The stops above noted something of it, after its follower forgot it if that was gone before (an ended session's).
	s.forgetUnfollowed(id)
	s.gone(ctx, id)
	return nil
}

// gone tells everyone of a session archived or ended for good, its row already saying so.
func (s *Service) gone(ctx context.Context, id string) {
	s.Publish(ctx, id)
	s.forgetDeploys(ctx, id)
	if s.Archived != nil {
		s.Archived(id)
	}
}

// mirrorWait bounds awaitMirror, mirrorPoll is how often it looks.
const (
	mirrorWait = 10 * time.Second
	mirrorPoll = 50 * time.Millisecond
)

// awaitMirror waits, for up to mirrorWait, until the session's follower has mirrored what its stopped host logged: the
// cut-off turn's end carries its usage, and the log may be gone right after the archive. No follower: nothing to wait for.
func (s *Service) awaitMirror(ctx context.Context, api flowdproto.API, id string) {
	ctx, cancel := context.WithTimeout(ctx, mirrorWait)
	defer cancel()
	st, err := api.Session(ctx, id)
	if err != nil {
		if !errors.Is(err, flowdproto.ErrNotFound) {
			s.Log.Warn("reading the log's end before an archive", "session", id, logging.Err(err))
		}
		return
	}
	tick := time.NewTicker(mirrorPoll)
	defer tick.Stop()
	for {
		s.mu.Lock()
		followed := s.follows[id] != nil
		s.mu.Unlock()
		if !followed {
			return
		}
		if se, err := s.Store.Get(ctx, id); err == nil && se.LastSeq >= st.LastSeq {
			return
		}
		select {
		case <-ctx.Done():
			s.Log.Warn("archiving a session whose log is not mirrored to its end", "session", id, "seq", st.LastSeq)
			return
		case <-tick.C:
		}
	}
}

// stopForGood is the stop of endLocked: an open plan or question expires (closePlan), the host, its terminals and
// what else runs in the session's directory stop, every file stays (flowdproto.API's EndSession). What did not go is
// logged: the owner's archive looks again.
func (s *Service) stopForGood(ctx context.Context, api flowdproto.API, id string) error {
	s.closePlan(ctx, api, id)
	// As stop: a terminal that fails to close does not keep the host running.
	termErr := s.closeTerminals(ctx, api, id)
	err := api.EndSession(ctx, id)
	switch {
	case errors.Is(err, flowdproto.ErrCleanupIncomplete):
		s.Log.Warn("an ended session left processes or containers, gone with its archive", "session", id, logging.Err(err))
	case err != nil && !errors.Is(err, flowdproto.ErrNotFound):
		return errors.Join(termErr, err)
	}
	s.hostStopped(ctx, api, id)
	return termErr
}

// endLocked ends a started session for good, with its lock held: stopped, mid-turn too, no file removed
// (stopForGood). It never starts again (ensureHost), but its row stays listed under the session that started it until the
// owner archives that one: only the owner archives, and an archive takes every child along (archiveLocked). One ended or
// archived already is left as it is. A sandbox that does not run has nothing to stop.
func (s *Service) endLocked(ctx context.Context, id string) error {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil || over(se) {
		return err
	}
	api, err := s.Sandboxes.Warm(ctx)
	switch {
	case err == nil:
		if err := s.stopForGood(ctx, api, id); err != nil {
			return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
		}
	case errors.Is(err, sandboxes.ErrMayRun):
		return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
	case !errors.Is(err, sandboxes.ErrNotWarm) && !errors.Is(err, sandboxes.ErrNotFound):
		return err
	}
	if err := s.Store.End(ctx, id); err != nil {
		return err
	}
	s.cutStream(id) // its follower catches up with what the stop logged, then goes
	if n, err := s.Store.FailRequestsTo(ctx, id, replyArchived); err != nil {
		s.Log.Warn("answering the messages to an ended session", "session", id, logging.Err(err))
	} else if n > 0 {
		s.kickReports()
	}
	s.gone(ctx, id)
	return nil
}

// CheckArchive reports what archiving the session, and with it its group and the sessions each member started, would
// lose now (checkLoss). An archived session is session_archived, one a live session started conflict (ownerArchives).
func (s *Service) CheckArchive(ctx context.Context, id string) (apitypes.ArchiveCheck, error) {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return apitypes.ArchiveCheck{}, apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		return apitypes.ArchiveCheck{}, err
	}
	if se.ArchivedAt != nil {
		return apitypes.ArchiveCheck{}, apitypes.Fail(apitypes.ErrorCodeSessionArchived, "")
	}
	if err := s.ownerArchives(ctx, se); err != nil {
		return apitypes.ArchiveCheck{}, err
	}
	group, err := s.groupOf(ctx, se)
	if err != nil {
		return apitypes.ArchiveCheck{}, err
	}
	members, err := s.withStarted(ctx, group)
	if err != nil {
		return apitypes.ArchiveCheck{}, err
	}
	return s.checkLoss(ctx, members)
}

// checkLoss is groupLoss in the sandbox as it is. One that does not run is never started for it: reachable false,
// nothing listed. One that may run but is not reachable, or a failing check, is sandbox_unavailable.
func (s *Service) checkLoss(ctx context.Context, members []groupMember) (apitypes.ArchiveCheck, error) {
	api, err := s.Sandboxes.Warm(ctx)
	if errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrNotFound) {
		return unchecked(), nil
	}
	if errors.Is(err, sandboxes.ErrMayRun) {
		return apitypes.ArchiveCheck{}, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
	}
	if err != nil {
		return apitypes.ArchiveCheck{}, err
	}
	check, err := groupLoss(ctx, api, members)
	if err != nil {
		return apitypes.ArchiveCheck{}, apitypes.OrSandboxUnavailable(err)
	}
	return check, nil
}

// groupLoss sums lossOf over the members, a repository in several of them once (addLoss).
func groupLoss(ctx context.Context, api flowdproto.API, members []groupMember) (apitypes.ArchiveCheck, error) {
	check := apitypes.ArchiveCheck{Reachable: true, Repos: []apitypes.RepoLoss{}}
	for _, m := range members {
		l, err := lossOf(ctx, api, m.id, m.started)
		if err != nil {
			return apitypes.ArchiveCheck{}, err
		}
		addLoss(&check, l)
	}
	return check, nil
}

// lossOf sums what archiving the session and those of started with worktrees or a directory of their own would lose; the
// work of one in this session's worktrees is in this session's check. An ended one's commits do not count: its end found
// none unpushed (endUnlessLoss), and a squash merge whose remote branch is gone makes them look so again. Files changed
// since do.
func lossOf(ctx context.Context, api flowdproto.API, id string, started []Session) (apitypes.ArchiveCheck, error) {
	l, err := api.ArchiveCheck(ctx, id)
	if err != nil {
		return apitypes.ArchiveCheck{}, err
	}
	check := archiveCheck(l)
	for _, c := range started {
		if c.WorksIn != nil {
			continue
		}
		l, err := api.ArchiveCheck(ctx, c.ID)
		if err != nil {
			return apitypes.ArchiveCheck{}, err
		}
		if c.EndedAt != nil {
			l.Repos = slices.Clone(l.Repos)
			for i := range l.Repos {
				l.Repos[i].UnpushedCommits = 0
			}
		}
		addLoss(&check, archiveCheck(l))
	}
	return check, nil
}

// addLoss adds src to dst, a repository in both under its one name.
func addLoss(dst *apitypes.ArchiveCheck, src apitypes.ArchiveCheck) {
	dst.Reachable = dst.Reachable && src.Reachable
	dst.StrayFiles += src.StrayFiles
	for _, r := range src.Repos {
		i := slices.IndexFunc(dst.Repos, func(d apitypes.RepoLoss) bool { return d.Repo == r.Repo })
		if i < 0 {
			dst.Repos = append(dst.Repos, r)
			continue
		}
		dst.Repos[i].ChangedFiles += r.ChangedFiles
		dst.Repos[i].UnpushedCommits += r.UnpushedCommits
	}
}

// unchecked is the check of a sandbox that does not run: nothing could be looked at.
func unchecked() apitypes.ArchiveCheck {
	return apitypes.ArchiveCheck{Repos: []apitypes.RepoLoss{}}
}

// archiveCheck is flowd's loss as the API reports it: reachable, only the worktrees with something to lose.
func archiveCheck(l flowdproto.ArchiveLoss) apitypes.ArchiveCheck {
	c := apitypes.ArchiveCheck{Reachable: true, Repos: []apitypes.RepoLoss{}, StrayFiles: l.Stray}
	for _, r := range l.Repos {
		if r.ChangedFiles > 0 || r.UnpushedCommits > 0 {
			c.Repos = append(c.Repos, apitypes.RepoLoss{Repo: r.Repo, ChangedFiles: r.ChangedFiles,
				UnpushedCommits: r.UnpushedCommits})
		}
	}
	return c
}

// losesWork reports whether the check found anything an archive would drop.
func losesWork(c apitypes.ArchiveCheck) bool {
	return c.StrayFiles > 0 || len(c.Repos) > 0
}

// Sweep finishes the archives of every project made while the sandbox was stopped (terminals, host, worktrees), now
// that api reaches its flowd, and those whose cleanup failed: called after every bring-up and by RunIdle every
// SweepEvery while the sandbox is warm. A failure is logged once per session and try, and stays pending. Then it
// drops the logs that are due (dropLogs), those of the archives it just finished among them.
func (s *Service) Sweep(ctx context.Context, api flowdproto.API) {
	s.sweeping.Lock()
	defer s.sweeping.Unlock()
	list, err := s.Store.List(ctx, ListFilter{Archived: true, CleanupPending: true})
	if err != nil {
		s.Log.Warn("archived sessions to clean up", logging.Err(err))
	}
	for _, se := range list {
		err := s.stop(ctx, api, se.ID, true)
		s.forgetUnfollowed(se.ID) // what the stop noted, a failed one too
		if err != nil {
			s.Log.Warn("cleaning up an archived session", "session", se.ID, logging.Err(err))
			continue
		}
		if err := s.Store.CleanedUp(ctx, se.ID); err != nil {
			s.Log.Warn("cleaning up an archived session", "session", se.ID, logging.Err(err))
			continue
		}
		s.Log.Info("archived session cleaned up", "session", se.ID)
	}
	s.dropLogs(ctx, api)
}

// logDropBatch bounds the log drops of one Sweep: a backlog (rows archived before the drop existed) is worked off a
// batch per sweep, not in one long call while the sandbox serves sessions.
const logDropBatch = 50

// logDue: the archived session's log directory may go. Its cleanup is done (flowd refuses before) and its final
// recap pass is closed: nothing reads the log any more. A pass left open keeps its log until a recap pass closes it,
// also while recaps are off (an archive made then closes its pass itself). The owner reads a child from its parent
// (a plan check, an implementer's turn) long after it ended: its log waits for the parent's to go too
// (parentDropped). A child's open pass holds its log only while recaps are on: with recapsOff nothing would ever
// close it, and dropLog does. LogsDue is the same rule.
func logDue(se Session, parentDropped, recapsOff bool) bool {
	if se.ArchivedAt == nil || se.CleanupPending || se.LogDropped {
		return false
	}
	if se.ParentID == nil {
		return se.RecapClosed
	}
	return parentDropped && (se.RecapClosed || recapsOff)
}

// dropLogs drops the log directory of up to logDropBatch archived sessions that are due (logDue), longest archived
// first, through api; the next Sweep takes the rest. It stops at the first failure that is not an unfinished
// archive (flowd unreachable, a flowd without the route, a removal error) with one Warn: the rows stay due.
func (s *Service) dropLogs(ctx context.Context, api flowdproto.API) {
	list, err := s.Store.LogsDue(ctx, logDropBatch, s.Recaps == nil)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("archived sessions whose log is due", logging.Err(err))
		}
		return
	}
	for i, se := range list {
		if ctx.Err() != nil {
			return
		}
		if err := s.dropLog(ctx, api, se); err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("dropping archived sessions' logs, the rest waits for the next sweep", "session", se.ID,
					"left", len(list)-i, logging.Err(err))
			}
			return
		}
	}
}

// dropLogOf drops the archived session's log directory through api when the row, read now, says it is due
// (logDue): a caller can never drop a log a final recap pass may still read. A failure is logged, nothing else; a
// flowd without the route only at Debug, the sweep reports it.
func (s *Service) dropLogOf(ctx context.Context, api flowdproto.API, id string) {
	if ctx.Err() != nil {
		return
	}
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		if !errors.Is(err, ErrNotFound) && ctx.Err() == nil {
			s.Log.Warn("dropping an archived session's log", "session", id, logging.Err(err))
		}
		return
	}
	parentDropped := false
	if se.ParentID != nil {
		// A parent that cannot be read keeps the log: the sweep decides again later.
		p, err := s.Store.Get(ctx, *se.ParentID)
		parentDropped = err == nil && p.LogDropped
	}
	if !logDue(se, parentDropped, s.Recaps == nil) {
		return
	}
	if err := s.dropLog(ctx, api, se); err != nil && ctx.Err() == nil {
		s.Log.Warn("dropping an archived session's log", "session", id, logging.Err(err))
	}
}

// dropLog asks flowd to remove the session's log directory and records the outcome: done (or nothing there) marks
// the row; flowd finding the archive not finished sets its cleanup pending again (one Warn), so the next Sweep
// retries the cleanup and then the log. Any other failure is returned unlogged and leaves the row due. flowd keeps the
// thread's texts in the project's history file, headed by what the row holds (historyOf). A recap pass still open (a
// child's, recaps off) is closed with it.
func (s *Service) dropLog(ctx context.Context, api flowdproto.API, se Session) error {
	id := se.ID
	err := api.DropSessionLog(ctx, id, s.historyOf(ctx, se))
	switch {
	case err == nil || errors.Is(err, flowdproto.ErrNotFound):
		if !se.RecapClosed {
			// Before LogDropped: a failure leaves the row due, never a pass open on a log that is gone.
			if err := s.Store.CloseRecap(ctx, id); err != nil {
				if ctx.Err() == nil {
					s.Log.Warn("dropping an archived session's log", "session", id, logging.Err(err))
				}
				return nil
			}
			s.kickSearch()
		}
		if err := s.Store.LogDropped(ctx, id); err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("dropping an archived session's log", "session", id, logging.Err(err))
			}
			return nil
		}
		s.Log.Debug("archived session's log dropped", "session", id)
		return nil
	case errors.Is(err, flowdproto.ErrCleanupIncomplete):
		s.Log.Warn("archived session's cleanup not finished, retried before its log is dropped", "session", id,
			logging.Err(err))
		if err := s.Store.CleanupAgain(ctx, id); err != nil && ctx.Err() == nil {
			s.Log.Warn("dropping an archived session's log", "session", id, logging.Err(err))
		}
		return nil
	}
	return err
}

// historyOf is the head of se's history file: what the archive list filters on (title, project, branch, recap) and
// when it was archived. A project that cannot be read leaves its name out.
func (s *Service) historyOf(ctx context.Context, se Session) flowdproto.SessionHistory {
	h := flowdproto.SessionHistory{Title: se.Title, Branch: se.Branch, Recap: se.Recap}
	if se.ArchivedAt != nil {
		h.ArchivedAt = *se.ArchivedAt
	}
	if p, err := s.Projects.Get(ctx, se.ProjectID); err == nil {
		h.Project = p.Name
	}
	return h
}
