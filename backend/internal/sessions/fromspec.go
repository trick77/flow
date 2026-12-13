package sessions

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// errNoSpec is approvedSpec's answer when the plan is not to be had, however often the send is tried: the spec
// session or its log is gone, it holds no approved plan, or the plan is too long to send along.
var errNoSpec = errors.New("from spec: the approved plan is not available")

// withSpec puts the approved plan of the spec session id was started from on c, when c is the owner's message.send
// and id has had no turn yet; callers hold id's lock. The row is the mirror and may lag behind the log, so a message
// sent before the first one is mirrored gets the plan too: the host keeps it only on the session's first message
// (Host.messaged), which also holds across server restarts and retries. The host never attaches it later, and the
// agent's role text (an orchestrator's: the spec in the first message is its plan) counts on it, so a plan that
// cannot be read now (sandbox trouble, a read that timed out) fails the send as sandbox_unavailable, nothing sent,
// and the owner's retry attaches it. One that is not to be had at all (errNoSpec) sends the message with a spec
// that holds no plan: the host tells the agent to ask the owner for it (host.specText).
func (s *Service) withSpec(ctx context.Context, api flowdproto.API, id string, c *event.Command) error {
	if c.Kind != event.CmdMessageSend {
		return nil
	}
	var m event.MessageSend
	if json.Unmarshal(c.Data, &m) != nil || m.Origin != event.MessageOriginUser || m.Spec != nil {
		return nil //nolint:nilerr // a command that does not read goes on as it is: the host refuses it
	}
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		return err
	}
	if !se.FromSpec || se.TurnStartedAt != nil || se.TurnEndSeq != 0 {
		return nil
	}
	spec := &event.MessageSpec{}
	if se.SpecID == nil {
		s.Log.Warn("from spec: the spec session is deleted, the first message goes without its plan", "session", id)
		err = errNoSpec
	} else {
		spec, err = s.approvedSpec(ctx, api, *se.SpecID)
	}
	switch {
	case errors.Is(err, errNoSpec):
		spec = &event.MessageSpec{SessionID: spec.SessionID, Title: spec.Title}
	case err != nil:
		return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, "the approved spec could not be read: "+err.Error())
	}
	m.Spec = spec
	out, err := event.NewCommand(c.ID, c.Session, c.Kind, m)
	if err != nil {
		return err
	}
	*c = out
	return nil
}

// approvedSpec is the spec session's plan the owner approved last before it was continued, read from its log, with
// its title and, when its course said, the plan's version. errNoSpec (logged, with the spec's id and title as far as
// known) when there is none to be had; any other error is a read that may succeed when tried again.
func (s *Service) approvedSpec(ctx context.Context, api flowdproto.API, specID string) (*event.MessageSpec, error) {
	none := &event.MessageSpec{SessionID: specID}
	spec, err := s.Store.Get(ctx, specID)
	if errors.Is(err, ErrNotFound) {
		s.Log.Warn("from spec: the spec session is deleted, the first message goes without its plan", "spec", specID)
		return none, errNoSpec
	}
	if err != nil {
		return nil, err
	}
	none.Title = spec.Title
	if spec.LogDropped {
		s.Log.Warn("from spec: the spec session's log is gone, the first message goes without its plan", "spec", specID)
		return none, errNoSpec
	}
	type proposal struct {
		request, plan string
		version       int
	}
	var cur, approved *proposal
	// continued: the spec session's cap was lifted (the owner's continue, as the mirror stamps it). A plan it proposes
	// after that is build work of its own, not the spec: the approval that may come right behind the lift still
	// counts (an approval that continues logs the lift first), a later proposal does not.
	continued := false
	// upTo past any seq: the read ends where the log does (stream.caught_up).
	err = readTurn(ctx, api, specID, 0, 1<<62, func(e event.Event) {
		p, err := e.Payload()
		if err != nil {
			return
		}
		switch p := p.(type) {
		case *event.SessionSettings:
			continued = continued || liftsCap(string(p.ModeCap))
		case *event.PlanProposed:
			if continued {
				cur = nil
				return
			}
			cur = &proposal{request: p.RequestID, plan: p.Plan}
		case *event.CourseUpdated:
			// The course folds a proposal into the plan step's version and logs it right after.
			if cur != nil {
				for _, st := range p.Steps {
					if st.ID == event.CourseStepIdPlan && st.Version > 0 {
						cur.version = st.Version
					}
				}
			}
		case *event.PlanResolved:
			if cur != nil && p.RequestID == cur.request && p.Decision == event.PlanDecisionApproved {
				a := *cur
				approved = &a
			}
		}
	})
	if errors.Is(err, flowdproto.ErrNotFound) {
		// flowd knows no such session: its log went with the sandbox's.
		s.Log.Warn("from spec: the spec session's log is not in the sandbox, the first message goes without its plan",
			"spec", specID)
		return none, errNoSpec
	}
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("from spec: reading the spec session's log", "spec", specID, "err", err)
		}
		return nil, err
	}
	if approved == nil || approved.plan == "" {
		s.Log.Warn("from spec: no approved plan in the spec session's log, the first message goes without it",
			"spec", specID)
		return none, errNoSpec
	}
	// The owner's text fits a log line alone (ValidMessage); together with a plan that does too, the message still
	// does (event.MaxText is a quarter of a line).
	if !event.TextFits(approved.plan) {
		s.Log.Warn("from spec: the approved plan is too long to send along", "spec", specID)
		return none, errNoSpec
	}
	return &event.MessageSpec{SessionID: specID, Title: spec.Title, Version: approved.version, Plan: approved.plan}, nil
}
