package chats

import (
	"context"
	"errors"
	"slices"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/ideas"
	"github.com/trick77/flow/internal/schedules"
	"github.com/trick77/flow/internal/sessions"
)

// Sessions is what an applied proposal does to sessions (*sessions.Service): never an archive that drops work.
type Sessions interface {
	ArchiveUnlessLoss(ctx context.Context, id string) error
	Update(ctx context.Context, id string, in apitypes.SessionUpdate, f sessions.Flags) (apitypes.Session, error)
	MarkAllSeen(ctx context.Context, id string) error
	// StartFromChat is idempotent by in.ClientID: a repeat answers the session the first call made.
	StartFromChat(ctx context.Context, in sessions.ChatStart) (apitypes.Session, error)
}

// Schedules is what an applied proposal does to schedules (*schedules.Service).
type Schedules interface {
	RunNow(ctx context.Context, id string) (schedules.RunView, error)
	Update(ctx context.Context, id string, p schedules.Patch) (schedules.View, error)
	Acknowledge(ctx context.Context, id string) error
}

// Ideas is what an applied proposal does to ideas (*ideas.Service).
type Ideas interface {
	Create(ctx context.Context, projectID, text string) (ideas.Idea, error)
	Update(ctx context.Context, id string, text *string, done *bool) (ideas.Idea, error)
}

// Proposal reads one proposal of a live chat; an unknown or removed chat, or a proposal of another, is not_found.
func (s *Service) Proposal(ctx context.Context, chatID, id string) (Proposal, error) {
	if _, err := s.Store.Get(ctx, chatID); err != nil {
		return Proposal{}, notFound(err)
	}
	p, err := s.Store.Proposal(ctx, chatID, id)
	return p, notFound(err)
}

// Apply executes the proposal on the items chosen (ids of its items, at least one, each once), one at a time in the
// proposal's order, and records a result per item: an item that fails does not stop the rest. A choice that is not
// a subset of the proposal's items is conflict (field items), and so is a proposal applied already: the claim is
// one statement (ClaimProposal), so of two applies racing exactly one runs. The work runs on past a request that
// went away, so the results get written; the chat list hears of it (chats.updated). A session_create is the exception:
// it may be applied until its session started (applyStart).
func (s *Service) Apply(ctx context.Context, chatID, id string, items []string) (Proposal, error) {
	p, err := s.Proposal(ctx, chatID, id)
	if err != nil {
		return Proposal{}, err
	}
	start := p.Action == apitypes.ChatProposalActionSessionCreate
	if p.AppliedAt != nil && !start {
		return Proposal{}, apitypes.Fail(apitypes.ErrorCodeConflict, "applied already")
	}
	if len(items) == 0 {
		return Proposal{}, apitypes.Invalid("items")
	}
	chosen := map[string]bool{}
	for _, it := range items {
		if chosen[it] {
			return Proposal{}, apitypes.Invalid("items")
		}
		chosen[it] = true
	}
	for it := range chosen {
		if !slices.ContainsFunc(p.Items, func(x apitypes.ChatProposalItem) bool { return x.ID == it }) {
			return Proposal{}, &apitypes.Error{Code: apitypes.ErrorCodeConflict, Field: "items",
				Detail: "not an item of the proposal: " + it}
		}
	}
	if start {
		return s.applyStart(ctx, chatID, id)
	}
	ctx = context.WithoutCancel(ctx)
	at := s.now()
	ok, err := s.Store.ClaimProposal(ctx, id, at)
	if err != nil {
		return Proposal{}, err
	}
	if !ok {
		return Proposal{}, apitypes.Fail(apitypes.ErrorCodeConflict, "applied already")
	}
	p.AppliedAt = &at
	p.Results = []apitypes.ChatProposalResult{}
	for _, it := range p.Items {
		if !chosen[it.ID] {
			continue
		}
		r := apitypes.ChatProposalResult{ID: it.ID, Ok: true}
		if err := s.applyItem(ctx, p.Action, it); err != nil {
			r.Ok, r.Code = false, codeOf(err)
			if r.Code == apitypes.ErrorCodeInternal {
				s.log().Warn("applying a chat proposal's item", "chat", chatID, "proposal", id, "item", it.ID,
					logging.Err(err))
			}
		}
		p.Results = append(p.Results, r)
	}
	// The items ran: their results are the answer whatever the write does. One that fails leaves the row claimed
	// without results (read as cut off), never an error that would invite a retry the claim refuses anyway.
	if err := s.Store.SetProposalResults(ctx, id, p.Results); err != nil && !errors.Is(err, ErrNotFound) {
		s.log().Error("recording a chat proposal's results", "chat", chatID, "proposal", id, logging.Err(err))
	}
	s.publish()
	return p, nil
}

// applyStart starts a session_create's session, again until a result is ok: a start that failed, was cut off by a
// restart or whose results write failed is what the next apply makes good. Never two sessions rests on the client id
// alone, made from the proposal's (sessions.StartFromChat is idempotent by it); the lock only keeps a second click
// waiting for the first one's result. applied_at stays the first apply's.
func (s *Service) applyStart(ctx context.Context, chatID, id string) (Proposal, error) {
	defer s.lock("proposal-" + id)()
	p, err := s.Proposal(ctx, chatID, id)
	if err != nil {
		return Proposal{}, err
	}
	if slices.ContainsFunc(p.Results, func(r apitypes.ChatProposalResult) bool { return r.Ok }) {
		return Proposal{}, apitypes.Fail(apitypes.ErrorCodeConflict, "applied already")
	}
	ctx = context.WithoutCancel(ctx)
	if p.AppliedAt == nil {
		at := s.now()
		if _, err := s.Store.ClaimProposal(ctx, id, at); err != nil {
			return Proposal{}, err
		}
		p.AppliedAt = &at
	}
	it := p.Items[0]
	r := apitypes.ChatProposalResult{ID: it.ID}
	se, err := s.Sessions.StartFromChat(ctx, sessions.ChatStart{ProjectID: it.ProjectID, Kind: it.Kind,
		Title: it.Title, Prompt: it.Prompt, RepoIDs: it.RepoIds, ClientID: "chat-" + id})
	if err == nil {
		r.Ok, r.SessionID = true, se.Summary.ID
	} else if r.Code = codeOf(err); r.Code == apitypes.ErrorCodeInternal {
		s.log().Warn("starting a chat proposal's session", "chat", chatID, "proposal", id, logging.Err(err))
	}
	p.Results = []apitypes.ChatProposalResult{r}
	// A write that fails leaves no ok result: the next apply gets the same session and records it.
	if err := s.Store.SetProposalResults(ctx, id, p.Results); err != nil && !errors.Is(err, ErrNotFound) {
		s.log().Error("recording a chat proposal's results", "chat", chatID, "proposal", id, logging.Err(err))
	}
	s.publish()
	return p, nil
}

// applyItem executes the action on one item on the area's own service, as the owner's click there would.
func (s *Service) applyItem(ctx context.Context, action apitypes.ChatProposalAction, it apitypes.ChatProposalItem) error {
	yes, no := true, false
	switch action {
	case apitypes.ChatProposalActionArchive:
		return s.Sessions.ArchiveUnlessLoss(ctx, it.ID)
	case apitypes.ChatProposalActionSettle:
		return s.flag(ctx, it.ID, sessions.Flags{Settled: &yes})
	case apitypes.ChatProposalActionUnsettle:
		return s.flag(ctx, it.ID, sessions.Flags{Settled: &no})
	case apitypes.ChatProposalActionPin:
		return s.flag(ctx, it.ID, sessions.Flags{Pinned: &yes})
	case apitypes.ChatProposalActionUnpin:
		return s.flag(ctx, it.ID, sessions.Flags{Pinned: &no})
	case apitypes.ChatProposalActionSeen:
		err := s.Sessions.MarkAllSeen(ctx, it.ID)
		if errors.Is(err, sessions.ErrNotFound) {
			return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
		}
		return err
	case apitypes.ChatProposalActionScheduleRun:
		_, err := s.Schedules.RunNow(ctx, it.ID)
		return schedules.APIError(err)
	case apitypes.ChatProposalActionScheduleEnable, apitypes.ChatProposalActionScheduleDisable:
		on := action == apitypes.ChatProposalActionScheduleEnable
		_, err := s.Schedules.Update(ctx, it.ID, schedules.Patch{Enabled: &on})
		return schedules.APIError(err)
	case apitypes.ChatProposalActionScheduleAcknowledge:
		return schedules.APIError(s.Schedules.Acknowledge(ctx, it.ID))
	case apitypes.ChatProposalActionIdeaCreate:
		_, err := s.Ideas.Create(ctx, it.ProjectID, it.Title)
		return err
	case apitypes.ChatProposalActionIdeaDone:
		_, err := s.Ideas.Update(ctx, it.ID, nil, &yes)
		return err
	case apitypes.ChatProposalActionIdeaReopen:
		_, err := s.Ideas.Update(ctx, it.ID, nil, &no)
		return err
	}
	return apitypes.Invalid("action")
}

// flag sets one of a session's sidebar flags and nothing else.
func (s *Service) flag(ctx context.Context, id string, f sessions.Flags) error {
	_, err := s.Sessions.Update(ctx, id, apitypes.SessionUpdate{}, f)
	return err
}

// codeOf is an item's failure as the API would answer it: an *apitypes.Error's code, anything else internal.
func codeOf(err error) apitypes.ErrorCode {
	var ae *apitypes.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return apitypes.ErrorCodeInternal
}
