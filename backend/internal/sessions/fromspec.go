package sessions

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// frozen reports whether se is a built spec: a spec session a build session was started from (BuiltBy), or a
// revision whose approved plan was sent to its build (RevisionSentAt). From then on the owner talks to the build
// session; the spec session takes nothing that would change it (refuseFrozen).
func frozen(se Session) bool {
	return rowKind(se) == apitypes.SessionKindSpec && (se.BuiltBy != nil || se.RevisionSentAt != nil)
}

// specReady reports whether se is an approved spec no build was started from: the owner's open work, so never set
// aside (readySpec is the rule in SQL). A revision never is: its plan goes to its build by itself.
func specReady(se Session) bool {
	return rowKind(se) == apitypes.SessionKindSpec && se.SpecApprovedAt != nil && se.RevisionOf == nil && !frozen(se)
}

// errFrozen refuses what would change a built spec.
func errFrozen() error {
	return apitypes.Fail(apitypes.ErrorCodeConflict, "the spec is built: write to its build session")
}

// changesSpec reports whether a command would start or steer a turn of the session or change how it runs: a message
// (the owner's, another session's, a report), a queued one sent now, a shell command, a plan or question reply (a
// request a stop left open gets its own turn of theirs), a settings change. What only ends something (an interrupt,
// a queued message's removal, a permission reply) does not.
func changesSpec(k event.CommandKind) bool {
	switch k {
	case event.CmdMessageSend, event.CmdMessageSendNow, event.CmdShellRun, event.CmdPlanReply, event.CmdQuestionReply,
		event.CmdSettingsSet, event.CmdChildReport:
		return true
	}
	return false
}

// refuseFrozen is errFrozen for a command of kind that would change id, a built spec not archived (an archived one
// answers session_archived where it is read next). Callers hold id's lock, which a build's create takes while it
// decides: a build made meanwhile is seen. A row that cannot be read is the caller's own read to answer.
func (s *Service) refuseFrozen(ctx context.Context, id string, kind event.CommandKind) error {
	if !changesSpec(kind) {
		return nil
	}
	if s.isFreezing(id) {
		return errFrozen()
	}
	se, err := s.Store.Get(ctx, id)
	if err == nil && se.ArchivedAt == nil && frozen(se) {
		return errFrozen()
	}
	return nil
}

// errSpecBusy refuses a freeze (a build's create) while the spec session works.
func errSpecBusy() error {
	return apitypes.Fail(apitypes.ErrorCodeConflict, "the spec session is still working")
}

// specBusy reports whether spec session id has a turn open (its host's live status: one may have started since the
// row's mirror), a command on its way to its host (sending) or a plan or question of its own still waiting for the
// owner's answer: frozen now, that turn would run on a built spec, and a
// plan it proposed again would take the approval back while plan and question replies are refused. A message left
// queued in its
// log counts too, its host down or idle (a host stopped mid-turn, one started held): frozen, it would wait unseen
// until some later start of the host ran it on the built spec; a log that cannot be read counts as busy, the owner
// tries again. Callers hold id's lock, which every send takes from its freeze check until it is on its way
// (hostForCommand), so no send passes between this look and the freeze. A sandbox not warm runs no host and its log
// is not read: only a send on its way counts then. A host from before the status in its hello: the row's open turn.
func (s *Service) specBusy(ctx context.Context, se Session) bool {
	if s.isSending(se.ID) {
		return true
	}
	// A plan or question the owner has not answered yet waits for their answer, which starts a turn (a plan's
	// approval or a question's reply). Frozen now, that answer would be refused (refuseFrozen), so the build waits
	// until the request is answered or gone, as the UI's build step does (buildWaits).
	if se.Status == string(event.SessionStatusPlan) || se.Status == string(event.SessionStatusQuestion) {
		return true
	}
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return false
	}
	if hostBusy(ctx, api, se) {
		return true
	}
	queued, err := hasQueued(ctx, api, se.ID)
	if err != nil && ctx.Err() == nil {
		s.Log.Warn("reading a spec session's queue", "session", se.ID, logging.Err(err))
	}
	return queued || err != nil
}

// hostBusy is specBusy's look at the host's live status.
func hostBusy(ctx context.Context, api flowdproto.API, se Session) bool {
	st, err := api.Session(ctx, se.ID)
	if err != nil || st.Unit != flowdproto.UnitActive && st.Unit != flowdproto.UnitActivating {
		return false
	}
	if !st.Hello {
		return se.TurnStartedAt != nil
	}
	switch st.Status {
	case event.SessionStatusIdle, event.SessionStatusDone, event.SessionStatusFailed, "":
		return false
	}
	return true
}

// stopFrozen stops the host of spec session id, built just now, unless a turn of it runs (the owner's message sent
// just before the build; it ends as it would have). A stopped host runs nothing it scheduled itself (a cron, a
// wake-up), and every start that takes a message is refused (refuseFrozen). Its terminals stay. A stopped sandbox is
// not started for it; a failure is logged.
func (s *Service) stopFrozen(ctx context.Context, id string) {
	defer s.Lock(id)()
	se, err := s.Store.Get(ctx, id)
	if err != nil || se.ArchivedAt != nil || se.TurnStartedAt != nil {
		return
	}
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return
	}
	running, err := hostRunning(ctx, api, id)
	if err != nil || !running {
		return
	}
	if err := api.StopSession(ctx, id, false); err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		s.Log.Warn("stopping a built spec session's host", "session", id, logging.Err(err))
		return
	}
	s.hostStopped(ctx, api, id)
}

// settleBuilt sets spec session id, built just now, aside (setAside); a refusal (a status mirrored busy meanwhile) is
// logged and never fails the build's create.
func (s *Service) settleBuilt(ctx context.Context, id string) {
	if s.setAside(ctx, id) {
		s.Log.Warn("setting a built spec session aside: it is busy", "session", id)
	}
}

// unsettleUnbuilt brings spec session id back to the list once its failed build is gone: while that one's host was
// starting, which can take minutes, the spec counted as built and the idle rule or the owner may have set it aside.
func (s *Service) unsettleUnbuilt(ctx context.Context, id string) {
	se, err := s.Store.Get(ctx, id)
	if err == nil && (se.SettledAt == nil || se.ArchivedAt != nil || !specReady(se)) {
		return
	}
	if err == nil {
		settled := false
		err = s.Store.Update(ctx, id, Patch{Settled: &settled})
	}
	if err != nil && !errors.Is(err, ErrNotFound) {
		s.Log.Warn("bringing back a spec whose build failed to start", "session", id, logging.Err(err))
	}
}

// setAside sets spec session id, built or a revision sent to its build (settleSent), aside (the Done shelf), as the
// owner's "mark done" does: the owner works on in its build session, the spec is finished work in the list. A pinned
// spec too, which clears its pin: frozen, it is a line under its build, with no action to unpin it. Set aside, it is
// marked seen, as a schedule's settled run is: a turn end
// the owner has not looked at would count on the tab's badge while no row of the main list shows it. Callers hold none
// of id's locks (SettleIf takes it). Not on the request's context: the build is made, a client gone now must not leave
// the spec in the list (its retry answers early, settling nothing). A failure is logged; a spec archived or gone is no
// failure (a build from an archived spec is allowed). Whether it was refused for a busy status (conflict, field
// settled), not logged here.
func (s *Service) setAside(ctx context.Context, id string) (busy bool) {
	ctx = context.WithoutCancel(ctx)
	err := s.SettleIf(ctx, id, func(RunState) bool { return true })
	var ae *apitypes.Error
	switch {
	case err == nil:
		if err := s.MarkAllSeen(ctx, id); err != nil {
			s.Log.Warn("marking a spec session set aside seen", "session", id, logging.Err(err))
		}
	case errors.As(err, &ae) && (ae.Code == apitypes.ErrorCodeNotFound || ae.Code == apitypes.ErrorCodeSessionArchived):
	case errors.As(err, &ae) && ae.Code == apitypes.ErrorCodeConflict && ae.Field == "settled":
		return true
	default:
		s.Log.Warn("setting a built or sent spec session aside", "session", id, logging.Err(err))
	}
	return false
}

// errNoSpec is approvedSpec's answer when the plan is not to be had, however often the send is tried: the spec
// session or its log is gone, it holds no approved plan, or the plan is too long to send along.
var errNoSpec = errors.New("from spec: the approved plan is not available")

// withSpec puts the approved plan of the spec session id was started from on c, when c is the owner's message.send
// and id has had no turn yet; callers hold id's lock. A revision gets the plan its build works by now (currentSpec),
// marked revision base. The row is the mirror and may lag behind the log, so a message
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
	revision := se.RevisionOf != nil && rowKind(se) == apitypes.SessionKindSpec
	if !se.FromSpec && !revision || se.TurnStartedAt != nil || se.TurnEndSeq != 0 {
		return nil
	}
	// A revision starts from the spec its build works by now (currentSpec).
	from := se.SpecID
	if revision {
		cur, err := s.currentSpec(ctx, *se.RevisionOf)
		if err != nil {
			return err
		}
		from = nil
		if cur != "" {
			from = &cur
		}
	}
	spec := &event.MessageSpec{}
	if from == nil {
		s.partLog("from_spec").Warn("the spec session is deleted, the first message goes without its plan", "session", id)
		err = errNoSpec
	} else {
		spec, err = s.approvedSpec(ctx, api, *from)
	}
	switch {
	case errors.Is(err, errNoSpec):
		spec = &event.MessageSpec{SessionID: spec.SessionID, Title: spec.Title}
	case err != nil:
		return apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, "the approved spec could not be read: "+err.Error())
	}
	if revision {
		spec.Revision = event.SpecRevisionBase
	}
	m.Spec = spec
	out, err := event.NewCommand(c.ID, c.Session, c.Kind, m)
	if err != nil {
		return err
	}
	*c = out
	return nil
}

// approvedSpec is the spec session's plan the owner approved last, read from its log, with
// its title and, when its course said, the plan's version. errNoSpec (logged, with the spec's id and title as far as
// known) when there is none to be had; any other error is a read that may succeed when tried again.
func (s *Service) approvedSpec(ctx context.Context, api flowdproto.API, specID string) (*event.MessageSpec, error) {
	none := &event.MessageSpec{SessionID: specID}
	spec, err := s.Store.Get(ctx, specID)
	if errors.Is(err, ErrNotFound) {
		s.partLog("from_spec").Warn("the spec session is deleted, the first message goes without its plan", "spec", specID)
		return none, errNoSpec
	}
	if err != nil {
		return nil, err
	}
	none.Title = spec.Title
	if spec.LogDropped {
		s.partLog("from_spec").Warn("the spec session's log is gone, the first message goes without its plan", "spec", specID)
		return none, errNoSpec
	}
	type proposal struct {
		request, plan string
		version       int
	}
	var cur, approved *proposal
	// upTo past any seq: the read ends where the log does (stream.caught_up).
	err = readTurn(ctx, api, specID, 0, 1<<62, func(e event.Event) {
		p, err := e.Payload()
		if err != nil {
			return
		}
		switch p := p.(type) {
		case *event.PlanProposed:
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
		s.partLog("from_spec").Warn("the spec session's log is not in the sandbox, the first message goes without its plan",
			"spec", specID)
		return none, errNoSpec
	}
	if err != nil {
		if ctx.Err() == nil {
			s.partLog("from_spec").Warn("reading the spec session's log", "spec", specID, logging.Err(err))
		}
		return nil, err
	}
	if approved == nil || approved.plan == "" {
		s.partLog("from_spec").Warn("no approved plan in the spec session's log, the first message goes without it",
			"spec", specID)
		return none, errNoSpec
	}
	// The owner's text fits a log line alone (ValidMessage); together with a plan that does too, the message still
	// does (event.MaxText is a quarter of a line).
	if !event.TextFits(approved.plan) {
		s.partLog("from_spec").Warn("the approved plan is too long to send along", "spec", specID)
		return none, errNoSpec
	}
	return &event.MessageSpec{SessionID: specID, Title: spec.Title, Version: approved.version, Plan: approved.plan}, nil
}
