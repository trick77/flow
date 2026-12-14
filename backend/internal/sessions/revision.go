package sessions

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// A revision is a spec session that changes the scope of a built spec: it starts from the spec its build works by
// now, the owner plans the change in it as in any spec session, and its approved plan goes to the running build
// session as a message (deliverRevision). Its row names the build (revision_of); the build's specs are its spec_id
// and its revisions.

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
	build := spec.BuiltBy
	if spec.RevisionSentAt != nil {
		build = spec.RevisionOf
	}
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

// deliverRevision sends revision id's approved plan to its build session as a message (MessageSend.spec, revision
// approved), through the path of any message: a busy build queues it, one whose host is down is started for it. Once,
// stamped revision_sent_at: the mirror calls it at the approval, RunIdle again for one not sent (a sandbox away, a
// restart in between). A build archived or deleted takes none: the revision stays approved and not sent. A plan that
// cannot be had is sent as none, so the build is told to ask the owner.
func (s *Service) deliverRevision(ctx context.Context, id string) {
	defer s.Lock("deliver-" + id)()
	se, err := s.Store.Get(ctx, id)
	if err != nil || se.RevisionOf == nil || se.RevisionSentAt != nil || se.SpecApprovedAt == nil || se.ArchivedAt != nil {
		return
	}
	build, err := s.Store.Get(ctx, *se.RevisionOf)
	if err != nil || build.ArchivedAt != nil {
		return
	}
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return // RunIdle tries again while the sandbox runs
	}
	spec, err := s.approvedSpec(ctx, api, id)
	switch {
	case errors.Is(err, errNoSpec):
		spec = &event.MessageSpec{SessionID: id, Title: se.Title}
	case err != nil:
		return // logged by approvedSpec
	}
	spec.Revision = event.SpecRevisionApproved
	msg := revisionMessageID(id, *se.SpecApprovedAt)
	if _, err := s.Command(ctx, build.ID, msg, event.CmdMessageSend, event.MessageSend{MessageID: msg,
		Origin: event.MessageOriginUser, Spec: spec}); err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("revision: sending the approved plan to the build session", "session", id, "build", build.ID,
				"err", err)
		}
		return
	}
	if err := s.Store.RevisionSent(ctx, id, s.now()); err != nil {
		s.Log.Warn("revision: stamping it sent", "session", id, "err", err)
		return
	}
	s.Log.Info("revision sent to its build session", "session", id, "build", build.ID)
	s.Publish(ctx, id)
	s.stopFrozen(ctx, id)
}

// deliverRevisions runs deliverRevision for every revision approved and not sent, while the sandbox is warm: it
// never starts a stopped one for them.
func (s *Service) deliverRevisions(ctx context.Context) {
	list, err := s.Store.RevisionsDue(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("revisions to send", "err", err)
		}
		return
	}
	if len(list) == 0 {
		return
	}
	if _, err := s.Sandboxes.Warm(ctx); err != nil {
		return
	}
	for _, se := range list {
		s.deliverRevision(ctx, se.ID)
	}
}
