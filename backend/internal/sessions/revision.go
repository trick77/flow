package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// A revision is a spec session that changes the scope of a built spec: it starts from the spec its build works by
// now, the owner plans the change in it as in any spec session, and its approved plan goes to the running build
// session as a message (deliverRevision). Its row names the build (revision_of); the build's specs are its spec_id
// and its revisions.

// buildOf is the build session a spec session's plan went to: a revision sent, the build it revises; else the build
// started from it; nil: none.
func buildOf(spec Session) *string {
	if spec.RevisionSentAt != nil {
		return spec.RevisionOf
	}
	return spec.BuiltBy
}

// revisedBuild checks that id names a built spec session of the project, the original or a revision sent, and
// returns its build session's id: the build a revision of it belongs to. Unknown, another project's or no spec is
// invalid_request (field revises), as specSession answers; not built or its build archived is conflict.
func (s *Service) revisedBuild(ctx context.Context, projectID, id string) (string, error) {
	spec, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return "", apitypes.Invalid("revises")
	}
	if err != nil {
		return "", err
	}
	if spec.ProjectID != projectID || rowKind(spec) != apitypes.SessionKindSpec {
		return "", apitypes.Invalid("revises")
	}
	build := buildOf(spec)
	if build == nil {
		return "", &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "revises", Detail: "the spec is not built"}
	}
	b, err := s.Store.Get(ctx, *build)
	if err != nil {
		return "", err
	}
	if b.ArchivedAt != nil {
		return "", &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "revises", Detail: "its build is archived"}
	}
	return b.ID, nil
}

// openRevision is conflict (field revises) while build has a revision neither sent nor archived: one change of
// scope at a time.
func (s *Service) openRevision(ctx context.Context, build string) error {
	linked, err := s.Store.Linked(ctx, build)
	if err != nil {
		return err
	}
	for _, r := range linked {
		if r.RevisionOf != nil && *r.RevisionOf == build && r.RevisionSentAt == nil {
			return &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "revises",
				Detail: "the build has an open revision"}
		}
	}
	return nil
}

// currentSpec is the spec session build works by now: its revision sent last, else the spec it was started from;
// "" when that one is deleted.
func (s *Service) currentSpec(ctx context.Context, build string) (string, error) {
	linked, err := s.Store.Linked(ctx, build)
	if err != nil {
		return "", err
	}
	var last *Session
	for i, r := range linked {
		if r.RevisionOf != nil && *r.RevisionOf == build && r.RevisionSentAt != nil &&
			(last == nil || r.RevisionSentAt.After(*last.RevisionSentAt)) {
			last = &linked[i]
		}
	}
	if last != nil {
		return last.ID, nil
	}
	b, err := s.Store.Get(ctx, build)
	if errors.Is(err, ErrNotFound) || err == nil && b.SpecID == nil {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return *b.SpecID, nil
}

// revisionMessageID is the message (and command) id of revision id's delivery: the same for every try of one
// approval, so the build's host takes it once (a retry is a duplicate by id, also after a restart); another approval
// of the revision, before the first was sent, is a message of its own.
func revisionMessageID(id string, approved time.Time) string {
	return fmt.Sprintf("revision-%s-%d", id, approved.UnixMilli())
}

// refuseRevisionRemoval is conflict for c when it removes a queued message of build id that delivers one of its
// revisions (revisionMessageID): the revision is stamped sent when it is queued, so removed it would never reach the
// build. Callers hold id's lock.
func (s *Service) refuseRevisionRemoval(ctx context.Context, id string, c event.Command) error {
	if c.Kind != event.CmdMessageRemove {
		return nil
	}
	var p event.MessageRemove
	if err := json.Unmarshal(c.Data, &p); err != nil {
		return nil //nolint:nilerr // an unreadable command is the host's to refuse
	}
	if !strings.HasPrefix(p.MessageID, "revision-") {
		return nil
	}
	linked, err := s.Store.Linked(ctx, id)
	if err != nil {
		return err
	}
	for _, r := range linked {
		if r.RevisionOf != nil && *r.RevisionOf == id && strings.HasPrefix(p.MessageID, "revision-"+r.ID+"-") {
			return apitypes.Fail(apitypes.ErrorCodeConflict,
				"a revised spec cannot be removed: the build works by it once it runs")
		}
	}
	return nil
}

// deliverRevision sends revision id's approved plan to its build session as a message (MessageSend.spec, revision
// approved), through the path of any message: a busy build queues it, one whose host is down is started for it. Once,
// stamped revision_sent_at: the mirror calls it at the approval, RunIdle again for one not sent (a sandbox away, a
// restart in between), and at each of its turn ends. A build archived or deleted takes none: the revision stays
// approved and not sent. A plan that cannot be had is sent as none, so the build is told to ask the owner.
//
// The send freezes the revision, so it waits while the revision works (specBusy, under its lock as a build's create
// decides): the turn of the approval ends first, a message queued or on its way behind it runs first (a plan it
// proposes again takes the approval back, and nothing is sent). Before the send the revision's files (its mocks) are
// copied into the build's scratch directory; a copy that fails is logged and the message goes anyway, telling the agent.
// A revision sent is set aside as a built spec is, a pin cleared (settleSent). Whether it was sent now.
func (s *Service) deliverRevision(ctx context.Context, id string) bool {
	defer s.Lock("deliver-" + id)()
	if !s.sendRevision(ctx, id) {
		return false
	}
	s.Publish(ctx, id)
	s.stopFrozen(ctx, id)
	s.oweSettle(id)
	s.settleSent(ctx, id)
	return true
}

// settleSent sets revision id aside (setAside) while it owes that (oweSettle, at its send), once. The send comes at
// the revision's turn's end, whose turn.ended the host logs right before its done status: the row may still say
// working, and the settle is refused. Then it stays owed, and the mirror's next status of the revision that does not
// block a settle tries again (mirrorPass): after the turn's unseen mark, which would bring it back. The note is taken
// before each try: one try at a time, and none after one that landed, so a revision the owner brings back
// (Reopen) stays. In memory only: a restart between the send and that status leaves the revision in the list.
func (s *Service) settleSent(ctx context.Context, id string) {
	defer s.forgetIfGone(ctx, id) // archived meanwhile
	// Twice at most: a status mirrored between a refusal and the note owed again found no note, so the row is read
	// once more. A refusal on a status that does not block (a busy child) waits for the next status.
	for range 2 {
		if !s.takeSettle(id) || !s.setAside(ctx, id) {
			return
		}
		s.oweSettle(id)
		se, err := s.Store.Get(ctx, id)
		if err != nil || blocksSettle(se) {
			return
		}
	}
}

// oweSettle notes that revision id, sent, is to be set aside (settleSent).
func (s *Service) oweSettle(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stateOf(id).settleOwed = true
}

// owesSettle reports whether revision id is still to be set aside.
func (s *Service) owesSettle(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peekState(id).settleOwed
}

// takeSettle takes revision id's note, whether there was one.
func (s *Service) takeSettle(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	owed := s.peekState(id).settleOwed
	if owed {
		s.stateOf(id).settleOwed = false
	}
	return owed
}

// sendRevision is deliverRevision's send and stamp; whether it was sent. Under the revision's lock it looks whether
// the revision works and, if not, marks it freezing (refuseFrozen refuses from then on, as for one sent); the send
// to the build goes after that lock: holding it there would wait for the build's lock, which an archive of the
// group takes in id order.
func (s *Service) sendRevision(ctx context.Context, id string) bool {
	unlock := s.Lock(id)
	se, err := s.Store.Get(ctx, id)
	if err != nil || se.RevisionOf == nil || se.RevisionSentAt != nil || se.SpecApprovedAt == nil || se.ArchivedAt != nil {
		unlock()
		return false
	}
	build, err := s.Store.Get(ctx, *se.RevisionOf)
	if err != nil || build.ArchivedAt != nil {
		unlock()
		return false
	}
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		unlock()
		return false // RunIdle tries again while the sandbox runs
	}
	if s.specBusy(ctx, se) {
		unlock()
		return false // its turn's end tries again
	}
	defer s.markFreezing(id)()
	unlock()
	spec, err := s.approvedSpec(ctx, api, id)
	switch {
	case errors.Is(err, errNoSpec):
		spec = &event.MessageSpec{SessionID: id, Title: se.Title}
	case err != nil:
		return false // logged by approvedSpec
	}
	spec.Revision = event.SpecRevisionApproved
	if err := api.CopySpecFiles(ctx, build.ID, flowdproto.SpecFilesCopy{Spec: id}); err != nil {
		if ctx.Err() != nil {
			return false
		}
		s.partLog("revision").Warn("copying its files into the build session's scratch directory", "session", id,
			"build", build.ID, logging.Err(err))
		spec.FilesNotCopied = true
	}
	msg := revisionMessageID(id, *se.SpecApprovedAt)
	if _, err := s.Command(ctx, build.ID, msg, event.CmdMessageSend, event.MessageSend{MessageID: msg,
		Origin: event.MessageOriginUser, Spec: spec}); err != nil {
		if ctx.Err() == nil {
			s.partLog("revision").Warn("sending the approved plan to the build session", "session", id, "build", build.ID,
				logging.Err(err))
		}
		return false
	}
	if err := s.Store.RevisionSent(ctx, id, s.now()); err != nil {
		s.partLog("revision").Warn("stamping it sent", "session", id, logging.Err(err))
		return false
	}
	s.Log.Info("revision sent to its build session", "session", id, "build", build.ID)
	return true
}

// deliverRevisions runs deliverRevision for every revision approved and not sent, while the sandbox is warm: it
// never starts a stopped one for them. A revision not sent is backed off as a reply's sender is (reportBackoff):
// each try reads its log, copies its files and may start the build's host, so one that cannot go is not tried every
// tick. Its turn's end (the mirror) still tries at once.
func (s *Service) deliverRevisions(ctx context.Context) {
	list, err := s.Store.RevisionsDue(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("revisions to send", logging.Err(err))
		}
		return
	}
	due := map[string]bool{}
	for _, se := range list {
		due[se.ID] = true
	}
	s.revisionBackoff.keep(func(id string) bool { return due[id] })
	if len(list) == 0 {
		return
	}
	if _, err := s.Sandboxes.Warm(ctx); err != nil {
		return
	}
	for _, se := range list {
		if s.revisionBackoff.wait(se.ID, s.now()) > 0 {
			continue
		}
		if s.deliverRevision(ctx, se.ID) || ctx.Err() != nil {
			delete(s.revisionBackoff, se.ID)
			continue
		}
		if s.revisionBackoff == nil {
			s.revisionBackoff = backoffs{}
		}
		s.revisionBackoff.fail(se.ID, s.now())
	}
}
