package sessions

import (
	"context"
	"encoding/json"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// withSpec puts the approved plan of the spec session id was started from on c, when c is the owner's message.send
// and id has had no turn yet; callers hold id's lock. The row is the mirror and may lag behind the log, so a message
// sent before the first one is mirrored gets the plan too: the host keeps it only on the session's first message
// (Host.messaged), which also holds across server restarts and retries. A plan that cannot be read (log dropped,
// sandbox trouble, a spec planned anew with no approval) sends the message without it: never a failed send.
func (s *Service) withSpec(ctx context.Context, api flowdproto.API, id string, c *event.Command) {
	if c.Kind != event.CmdMessageSend {
		return
	}
	var m event.MessageSend
	if json.Unmarshal(c.Data, &m) != nil || m.Origin != event.MessageOriginUser || m.Spec != nil {
		return
	}
	se, err := s.Store.Get(ctx, id)
	if err != nil || se.SpecID == nil || se.TurnStartedAt != nil || se.TurnEndSeq != 0 {
		return
	}
	spec, ok := s.approvedSpec(ctx, api, *se.SpecID)
	if !ok {
		return
	}
	m.Spec = spec
	out, err := event.NewCommand(c.ID, c.Session, c.Kind, m)
	if err != nil {
		s.Log.Warn("from spec: the first message with its plan", "session", id, "err", err)
		return
	}
	*c = out
}

// approvedSpec is the spec session's plan the owner approved last before it was continued, read from its log, with
// its title and, when its course said, the plan's version; ok false (logged) when there is none to read.
func (s *Service) approvedSpec(ctx context.Context, api flowdproto.API, specID string) (*event.MessageSpec, bool) {
	spec, err := s.Store.Get(ctx, specID)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("from spec: reading the spec session", "spec", specID, "err", err)
		}
		return nil, false
	}
	if spec.LogDropped {
		s.Log.Info("from spec: the spec session's log is gone, the message goes without its plan", "spec", specID)
		return nil, false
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
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("from spec: reading the spec session's log", "spec", specID, "err", err)
		}
		return nil, false
	}
	if approved == nil || approved.plan == "" {
		s.Log.Info("from spec: no approved plan in the spec session's log", "spec", specID)
		return nil, false
	}
	// The owner's text fits a log line alone (ValidMessage); together with a plan that does too, the message still
	// does (event.MaxText is a quarter of a line).
	if !event.TextFits(approved.plan) {
		s.Log.Warn("from spec: the approved plan is too long to send along", "spec", specID)
		return nil, false
	}
	return &event.MessageSpec{SessionID: specID, Title: spec.Title, Version: approved.version, Plan: approved.plan}, true
}
