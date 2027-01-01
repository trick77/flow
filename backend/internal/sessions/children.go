package sessions

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/archivesearch"
	"github.com/trick77/flow/internal/control"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/redact"
	"github.com/trick77/flow/internal/sandboxes"
)

// The child-session rules: flowd raises a session's create_session, send_message, get_status, list_sessions and
// wait_for_sessions calls, and its child.end, on its control stream, and Flow decides them here. A session starts sessions in its
// own project, one level deep (a started session starts or manages none), at most MaxChildren neither archived nor
// finished (done, failed) at a time, never above its own permission mode. The caller picks no provider or model: a
// started session runs on its caller's provider, model and effort; an orchestrator's on
// the composition's implementer, in the orchestrator's own worktrees where the composition implements in sessions; one
// started with a review role reviews there instead, in plan, under every composition; those have a count of
// their own under the same limit. An orchestrator ends a session it started, working or not, with child.end: archived
// for good, no report; one with worktrees of its own only when no work in them would be lost.
// Reading (get_status, list_sessions) reaches every session of every project, from a started session too. So does a
// message, from a turn the owner's own message started: it is a request the other session's turn answers (replies.go).
// The search over archived sessions (list_sessions, scope archived) stays in the caller's project.
// A request flowd drops unanswered (its caller left, its hold ran out) stops being
// decided: a child.wait lets its holds go, a child.create stops unless its session is being made.

const (
	// defaultMaxChildren is MaxChildren when 0.
	defaultMaxChildren = 5
	// defaultMaxPeerMessages is MaxPeerMessages when 0.
	defaultMaxPeerMessages = 5
	// childWaitTick is how often a child.wait reads its sessions' rows besides the hub's session.updated: the hub
	// drops events when a subscriber's buffer is full.
	childWaitTick = 2 * time.Second
	// childWaitMax bounds a child.wait's timeout in seconds, and is the timeout of one that names none. The tool
	// server waits that long in all (its waitMax) and sends the seconds that remain.
	childWaitMax = 600
	// listRecapMax bounds the bytes of each session's recap in a child.list.
	listRecapMax = 300
	// listArchivedMax is how many sessions child.list with scope "archived" answers at most.
	listArchivedMax = 8
)

// ControlHandlers are the control requests this area decides, for the control loop (internal/control). They read the
// Service's fields when a request comes, not when they are registered.
func (s *Service) ControlHandlers() map[flowdproto.ControlKind]control.Handler {
	handlers := map[flowdproto.ControlKind]control.Handler{
		flowdproto.ControlChildCreate: s.childHandler(s.childCaller),
		flowdproto.ControlChildEnd:    s.childHandler(s.childCaller),
		flowdproto.ControlChildSend:   s.childHandler(s.readCaller),
		flowdproto.ControlChildStatus: s.childHandler(s.readCaller),
		flowdproto.ControlChildList:   s.childHandler(s.readCaller),
		flowdproto.ControlChildWait:   s.controlWait,
		flowdproto.ControlRunReport:   s.runReport,
		flowdproto.ControlDeploy: func(ctx context.Context, r flowdproto.ControlRequest) (any, func(bool), error) {
			out, err := s.controlDeploy(ctx, r)
			return out, nil, err
		},
	}
	for kind, h := range handlers {
		handlers[kind] = s.marked(h)
	}
	return handlers
}

// marked is h with its request in inflight while it runs.
func (s *Service) marked(h control.Handler) control.Handler {
	return func(ctx context.Context, r flowdproto.ControlRequest) (any, func(bool), error) {
		s.mu.Lock()
		if s.inflight == nil {
			s.inflight = map[string]bool{}
		}
		s.inflight[r.ID] = true
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			delete(s.inflight, r.ID)
		}()
		return h(ctx, r)
	}
}

// childHandler decides a child request other than a child.wait, its caller looked up by callerOf.
func (s *Service) childHandler(callerOf func(ctx context.Context, id string) (Session, error)) control.Handler {
	return func(ctx context.Context, r flowdproto.ControlRequest) (any, func(bool), error) {
		caller, err := callerOf(ctx, r.Session)
		if err != nil {
			return nil, nil, err
		}
		out, err := s.controlChild(ctx, caller, r)
		return out, nil, err
	}
}

// controlWait decides a child.wait.
func (s *Service) controlWait(ctx context.Context, r flowdproto.ControlRequest) (any, func(bool), error) {
	caller, err := s.childCaller(ctx, r.Session)
	if err != nil {
		return nil, nil, err
	}
	var in flowdproto.ChildWait
	if err := decodeData(r.Data, &in); err != nil {
		return nil, nil, err
	}
	in.Created = r.Created
	return s.childWait(ctx, r.ID, caller, in)
}

// ErrNoScheduleRun is what ReportRun and SignalReport answer for a session with no open run: its schedule is gone,
// or the run is over.
var ErrNoScheduleRun = errors.New("sessions: no open schedule run")

// runReport decides a run.report: what the agent of a session a schedule or a signal started says of its run, handed
// to ReportRun or SignalReport. An archived session's is taken too: the run may still be open. Refused for a session
// neither started, an outcome that is neither of the two, and a session whose run is not open any more.
func (s *Service) runReport(ctx context.Context, r flowdproto.ControlRequest) (any, func(bool), error) {
	var in flowdproto.RunReport
	if err := decodeData(r.Data, &in); err != nil {
		return nil, nil, err
	}
	if in.Outcome != flowdproto.RunOutcomeChanged && in.Outcome != flowdproto.RunOutcomeNothing {
		return nil, nil, refuse("outcome %q is neither %s nor %s", in.Outcome, flowdproto.RunOutcomeChanged,
			flowdproto.RunOutcomeNothing)
	}
	caller, err := s.Store.Get(ctx, r.Session)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, apitypes.Fail(apitypes.ErrorCodeNotFound, "no session "+r.Session)
	}
	if err != nil {
		return nil, nil, err
	}
	report := s.ReportRun
	if caller.SignalTargetID != nil {
		report = s.SignalReport
	}
	if (caller.ScheduleTargetID == nil && caller.SignalTargetID == nil) || report == nil {
		return nil, nil, apitypes.Fail(apitypes.ErrorCodeForbidden,
			"no schedule or signal started this session: nothing to report")
	}
	err = report(ctx, caller.ID, in.Outcome, in.Summary)
	if errors.Is(err, ErrNoScheduleRun) {
		return nil, nil, apitypes.Fail(apitypes.ErrorCodeConflict,
			"this session's run is over: nothing more to report")
	}
	if err != nil {
		return nil, nil, err
	}
	return struct{}{}, nil, nil
}

// controlChild decides a request of caller's other than a child.wait.
func (s *Service) controlChild(ctx context.Context, caller Session, r flowdproto.ControlRequest) (any, error) {
	switch r.Kind {
	case flowdproto.ControlChildCreate:
		var in flowdproto.ChildCreate
		if err := decodeData(r.Data, &in); err != nil {
			return nil, err
		}
		return s.childCreate(ctx, r.ID, caller, in)
	case flowdproto.ControlChildSend:
		var in flowdproto.ChildSend
		if err := decodeData(r.Data, &in); err != nil {
			return nil, err
		}
		return s.childSend(ctx, r.ID, caller, in)
	case flowdproto.ControlChildStatus:
		var in flowdproto.ChildRef
		if err := decodeData(r.Data, &in); err != nil {
			return nil, err
		}
		target, err := s.Store.Get(ctx, in.Session)
		if errors.Is(err, ErrNotFound) {
			return nil, apitypes.Fail(apitypes.ErrorCodeNotFound, "no session "+in.Session)
		}
		if err != nil {
			return nil, err
		}
		names := newNameCache()
		info, err := s.peerInfo(ctx, target, s.worktreesOnce(ctx, target), names)
		if err != nil || buildOf(target) == nil {
			return info, err
		}
		// The build's line is an addition: a build that cannot be read (deleted since) leaves it out, never fails the
		// spec's status.
		if build, err := s.Store.Get(ctx, *buildOf(target)); err == nil {
			if b, err := s.peerInfo(ctx, build, s.worktreesOnce(ctx, build), names); err == nil {
				b.Task, b.Recap = "", ""
				info.Build = &b
			}
		}
		return info, nil
	case flowdproto.ControlChildEnd:
		var in flowdproto.ChildRef
		if err := decodeData(r.Data, &in); err != nil {
			return nil, err
		}
		return s.childEnd(ctx, r.ID, caller, in)
	default: // ControlChildList
		var in flowdproto.ChildList
		if err := decodeData(r.Data, &in); err != nil {
			return nil, err
		}
		switch in.Scope {
		case "", "started":
			return s.listStarted(ctx, caller, in.Query)
		case "all":
			return s.listAll(ctx, caller, in.Query)
		case "archived":
			if strings.TrimSpace(in.Query) == "" {
				return nil, refuse("scope %q needs a query: what the sessions looked for were about", in.Scope)
			}
			return s.listArchived(ctx, caller, in.Query)
		}
		return nil, refuse("scope %q is none of started, all and archived", in.Scope)
	}
}

// listArchived is what caller is told of its project's archived sessions, those closest in meaning to query first. A
// search that is not there or fails is no error: the agent is told to grep the threads instead.
func (s *Service) listArchived(ctx context.Context, caller Session, query string) (flowdproto.ArchivedList, error) {
	off := flowdproto.ArchivedList{Hits: []flowdproto.ArchivedHit{}, Off: true}
	if s.Search == nil {
		return off, nil
	}
	res, err := s.Search.Search(ctx, query, caller.ProjectID, listArchivedMax)
	if ctx.Err() != nil { // the caller left
		return flowdproto.ArchivedList{}, ctx.Err()
	}
	if err != nil {
		if !errors.Is(err, archivesearch.ErrOff) {
			s.Log.Warn("searching archived sessions", "session", caller.ID, logging.Err(err))
		}
		return off, nil
	}
	out := flowdproto.ArchivedList{Hits: []flowdproto.ArchivedHit{}, Pending: res.Pending}
	for _, h := range res.Hits {
		out.Hits = append(out.Hits, flowdproto.ArchivedHit{Session: h.SessionID, Title: h.Title, Branch: h.Branch,
			ArchivedAt: h.ArchivedAt, Recap: apitypes.CutBytes(h.Recap, listRecapMax), InHistory: h.InHistory})
	}
	return out, nil
}

// listStarted is what caller is told of the sessions it started that query matches.
func (s *Service) listStarted(ctx context.Context, caller Session, query string) ([]flowdproto.ChildInfo, error) {
	list, err := s.Store.Children(ctx, caller.ID)
	if err != nil {
		return nil, err
	}
	out := []flowdproto.ChildInfo{}
	names := newNameCache()
	for _, se := range list {
		info, ok, err := s.listed(ctx, se, names, query)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		info.Project, info.StartedBy, info.Branch = "", "", ""
		out = append(out, info)
	}
	return out, nil
}

// listAll is what caller is told of every other session neither archived nor ended that query matches, most recently
// active first, at most flowdproto.ListAllMax: ended ones take no message and would push live ones out.
func (s *Service) listAll(ctx context.Context, caller Session, query string) ([]flowdproto.ChildInfo, error) {
	list, err := s.Store.List(ctx, ListFilter{})
	if err != nil {
		return nil, err
	}
	out := []flowdproto.ChildInfo{}
	names := newNameCache()
	for _, se := range list {
		if len(out) == flowdproto.ListAllMax {
			break
		}
		if se.ID == caller.ID || over(se) {
			continue
		}
		info, ok, err := s.listed(ctx, se, names, query)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, info)
		}
	}
	return out, nil
}

// listed is what a list tells of the session: peerInfo without its last text, its recap cut, and left out when the
// last turn ended after it. ok is false when query does not match, or the session's project or repository is gone
// (deleted since the list was read).
func (s *Service) listed(ctx context.Context, se Session, names nameCache, query string) (info flowdproto.ChildInfo,
	ok bool, err error) {
	wts := s.worktreesOnce(ctx, se)
	ok, err = s.peerMatches(ctx, se, wts, names, query)
	if ok && err == nil {
		info, err = s.peerInfo(ctx, se, wts, names)
	}
	if errors.Is(err, projects.ErrNotFound) {
		return flowdproto.ChildInfo{}, false, nil
	}
	if err != nil || !ok {
		return flowdproto.ChildInfo{}, false, err
	}
	info.LastText = ""
	info.Recap = apitypes.CutBytes(info.Recap, listRecapMax)
	if se.RecapSeq < se.TurnEndSeq {
		info.Recap = ""
	}
	return info, true, nil
}

// nameCache holds the names one request has read so far, by project and repository id.
type nameCache struct{ projects, repos map[string]string }

func newNameCache() nameCache {
	return nameCache{projects: map[string]string{}, repos: map[string]string{}}
}

// worktreesOnce reads the worktrees the session works in at its first call, its parent's for one that works in those;
// later calls answer the same.
func (s *Service) worktreesOnce(ctx context.Context, se Session) func() ([]Worktree, error) {
	return sync.OnceValues(func() ([]Worktree, error) {
		id, err := s.workplaceOf(ctx, se)
		if err != nil {
			return nil, err
		}
		return s.Store.Worktrees(ctx, id)
	})
}

// peerMatches reports whether query is in the session's texts, branches, project or repository names, whatever the case; an empty one always is. What is not on the row is read only when the row does not match.
func (s *Service) peerMatches(ctx context.Context, se Session, worktrees func() ([]Worktree, error),
	names nameCache, query string) (bool, error) {
	query = strings.ToLower(query)
	matches := func(t string) bool { return strings.Contains(strings.ToLower(t), query) }
	if slices.ContainsFunc([]string{se.Title, se.Recap, se.TurnPrompt, se.Branch}, matches) {
		return true, nil
	}
	project, err := s.projectName(ctx, se.ProjectID, names)
	if err != nil {
		return false, err
	}
	wts, err := worktrees()
	if err != nil {
		return false, err
	}
	repos, err := s.repoNames(ctx, wts, names)
	if err != nil {
		return false, err
	}
	in := append([]string{project}, repos...)
	for _, w := range wts {
		in = append(in, w.Branch)
	}
	return slices.ContainsFunc(in, matches), nil
}

// decodeData reads a request's data; invalid_request when it does not fit.
func decodeData(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return apitypes.Fail(apitypes.ErrorCodeInvalidRequest, "the arguments cannot be read")
	}
	return nil
}

// readCaller is the session a request came from, if it may read or message sessions: it exists and is not archived.
func (s *Service) readCaller(ctx context.Context, id string) (Session, error) {
	se, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return Session{}, apitypes.Fail(apitypes.ErrorCodeNotFound, "no session "+id)
	}
	if err != nil {
		return Session{}, err
	}
	if se.ArchivedAt != nil {
		return Session{}, apitypes.Fail(apitypes.ErrorCodeSessionArchived, "this session is archived")
	}
	return se, nil
}

// childCaller is the session a request came from, if it may start or manage sessions: it exists, is not archived and
// was not started by another session itself.
func (s *Service) childCaller(ctx context.Context, id string) (Session, error) {
	se, err := s.readCaller(ctx, id)
	if err != nil {
		return Session{}, err
	}
	if se.ParentID != nil {
		return Session{}, apitypes.Fail(apitypes.ErrorCodeForbidden, "a started session cannot start or manage sessions")
	}
	return se, nil
}

// childTarget is a session the caller started, in its project; a foreign and a missing id get the same answer.
func (s *Service) childTarget(ctx context.Context, caller Session, id string) (Session, error) {
	se, err := s.Store.Get(ctx, id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Session{}, err
	}
	if err != nil || se.ParentID == nil || *se.ParentID != caller.ID || se.ProjectID != caller.ProjectID {
		return Session{}, apitypes.Fail(apitypes.ErrorCodeNotFound, "no session "+id+" started by this session")
	}
	return se, nil
}

// childInfo is what a parent is told of a session it started.
func (s *Service) childInfo(ctx context.Context, se Session) (flowdproto.ChildInfo, error) {
	return s.infoOf(ctx, se, s.worktreesOnce(ctx, se), newNameCache())
}

// infoOf is childInfo with the session's worktrees (worktreesOnce). Its texts, and those peerInfo adds, are masked:
// they go to the asking session's model provider, and the owner may have pasted a token into the other session.
func (s *Service) infoOf(ctx context.Context, se Session, worktrees func() ([]Worktree, error), names nameCache) (
	flowdproto.ChildInfo, error) {
	wts, err := worktrees()
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	repos, err := s.repoNames(ctx, wts, names)
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	return flowdproto.ChildInfo{Session: se.ID, Title: redact.String(se.Title), Repos: repos,
		Mode: event.PermissionMode(se.Mode), Status: event.SessionStatus(childStatus(se)), ReviewRole: se.ReviewRole,
		LastText: redact.String(childText(se)), Ended: over(se)}, nil
}

// peerInfo is what any session is told of another: infoOf plus its project, task, recap, starter and branch.
func (s *Service) peerInfo(ctx context.Context, se Session, worktrees func() ([]Worktree, error),
	names nameCache) (flowdproto.ChildInfo, error) {
	info, err := s.infoOf(ctx, se, worktrees, names)
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	project, err := s.projectName(ctx, se.ProjectID, names)
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	info.Project, info.Task, info.Recap = project, redact.String(se.TurnPrompt), redact.String(se.Recap)
	if se.ParentID != nil {
		info.StartedBy = *se.ParentID
	}
	info.Branch = se.Branch
	return info, nil
}

// projectName is a project's name, read once per names.
func (s *Service) projectName(ctx context.Context, id string, names nameCache) (string, error) {
	if name, ok := names.projects[id]; ok {
		return name, nil
	}
	p, err := s.Projects.Get(ctx, id)
	if err != nil {
		return "", err
	}
	names.projects[id] = p.Name
	return p.Name, nil
}

// repoNames are the full names of the worktrees' repositories, in their order, each read once per names.
func (s *Service) repoNames(ctx context.Context, wts []Worktree, names nameCache) ([]string, error) {
	out := []string{}
	for _, w := range wts {
		name, ok := names.repos[w.RepoID]
		if !ok {
			r, err := s.Projects.Repo(ctx, w.RepoID)
			if err != nil {
				return nil, err
			}
			name = r.FullName
			names.repos[w.RepoID] = name
		}
		out = append(out, name)
	}
	return out, nil
}

// refuse is an invalid_request with one sentence for the agent.
func refuse(format string, args ...any) error {
	return apitypes.Fail(apitypes.ErrorCodeInvalidRequest, fmt.Sprintf(format, args...))
}

// roundID is the request id of the review session at index i of a round (0: the first): reqID, then reqID/2, reqID/3…
func roundID(reqID string, i int) string {
	if i == 0 {
		return reqID
	}
	return reqID + "/" + strconv.Itoa(i+1)
}

// childCreate starts a session for caller; reqID is the request's id, the first message's clientId, so a request
// flowd sends again answers the session it made. A create with a role starts a round: one review session per model
// that can read the plan (planReviewers), all on the same prompt; the reply is the first, the others in its Reviews.
func (s *Service) childCreate(ctx context.Context, reqID string, caller Session, in flowdproto.ChildCreate) (
	flowdproto.ChildInfo, error) {
	defer s.Lock("children-" + caller.ID)()
	if in.Kind != "" {
		return s.handoff(ctx, reqID, caller, in)
	}
	mine := func(se Session) bool { return se.ParentID != nil && *se.ParentID == caller.ID }
	se, found, err := s.repeated(ctx, reqID, caller.ID, mine, func() string { return in.Prompt })
	switch {
	case err != nil:
		return flowdproto.ChildInfo{}, err
	case found && !mine(se):
		return flowdproto.ChildInfo{}, refuse("request id %s is taken", reqID)
	case found && se.ReviewRole == "":
		return s.startedInfo(ctx, se), nil
	case found:
		return s.replayRound(ctx, reqID, caller.ID, se, in)
	}
	// Read again: an archive of the caller may have held the lock (archive), and it took along what the caller started.
	caller, err = s.childCaller(ctx, caller.ID)
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	table := s.providers()
	inWorktree := in.Role != "" || table.implementsInSessions(caller)
	comp, orchestrates := table.rowComposition(caller)
	// A spec session starts its plan's review session and nothing else: it builds nothing.
	spec := rowKind(caller) == apitypes.SessionKindSpec
	// A signal session checks its plan the way a spec session does.
	signal := caller.SignalTargetID != nil
	if spec && in.Role == "" {
		return flowdproto.ChildInfo{}, refuse("a spec session starts only its plan review session (role plan-reviewer)")
	}
	if in.Role != "" {
		if !orchestrates && !spec && !signal {
			return flowdproto.ChildInfo{}, refuse("role is for sessions an orchestrator or a spec session starts")
		}
		if in.Role != flowdproto.ReviewRolePlan {
			return flowdproto.ChildInfo{}, refuse("unknown role %s", in.Role)
		}
		if len(in.Repos) > 0 {
			return flowdproto.ChildInfo{}, refuse("leave repos out: a reviewer works in your worktree")
		}
		in.Mode = event.PermissionModePlan // whatever was asked for: a reviewer never writes
	}
	if strings.TrimSpace(in.Title) == "" {
		return flowdproto.ChildInfo{}, refuse("a title is required")
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return flowdproto.ChildInfo{}, refuse("a prompt is required")
	}
	_, keyed, err := storedKeys(ctx, s.Keys)
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	// The whole round is checked before any of it is made: its models, an open round, the limit.
	var reviewers []apitypes.CompositionRole
	if in.Role != "" {
		if reviewers, err = s.roundReviewers(table, keyed, spec || signal, caller); err != nil {
			return flowdproto.ChildInfo{}, err
		}
	}
	children, err := s.Store.Children(ctx, caller.ID)
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	// A spec session keeps its review round, finished or not, until the owner approves: each session holds the version
	// it read and its objections, so a further check goes to them, and an open round is the answer whatever the count.
	// A signal session's is kept until its target ends (EndReviews), but an open round never blocks its next one: a
	// signal session has no end_session, and a reviewer that hangs would hold every round after it. Its rounds run
	// one after the other, so the open one ends here (as a failed round's sessions do) and the new one takes over.
	// An ordinary child of a signal session is no round and checks nothing here.
	if spec || (signal && in.Role != "") {
		var open []string
		for _, c := range children {
			if c.ReviewRole != "" && !over(c) {
				open = append(open, c.ID)
			}
		}
		if len(open) > 0 {
			if signal {
				s.endRound(ctx, caller.ID, open)
				// Read again: what just ended counts as over for the limit below.
				if children, err = s.Store.Children(ctx, caller.ID); err != nil {
					return flowdproto.ChildInfo{}, err
				}
			} else if len(open) == 1 {
				return flowdproto.ChildInfo{}, apitypes.Fail(apitypes.ErrorCodeTooManySessions, "your review session "+
					open[0]+" is still open: send_message to it with what changed, then wait_for_sessions")
			} else {
				return flowdproto.ChildInfo{}, apitypes.Fail(apitypes.ErrorCodeTooManySessions, "your review sessions "+
					strings.Join(open, ", ")+" are still open: send_message to each with what changed, then "+
					"wait_for_sessions with all of them")
			}
		}
	}
	limit := cmp.Or(s.MaxChildren, defaultMaxChildren)
	count, what, n := unfinished(children), "started", 1
	if in.Role != "" {
		count, what, n = unfinishedReviews(children), "review", len(reviewers)
	}
	// A round larger than the limit still starts when no review is unfinished: it is refused only for those that are.
	if count+n > max(limit, n) {
		return flowdproto.ChildInfo{}, apitypes.Fail(apitypes.ErrorCodeTooManySessions,
			fmt.Sprintf("at most %d %s sessions at a time", limit, what))
	}
	// Never above the caller's mode as it is now; the caller's mode is the cap the started session keeps.
	mode := cmp.Or(in.Mode, event.PermissionMode(caller.Mode))
	if ModeRank(mode) < 0 {
		return flowdproto.ChildInfo{}, refuse("unknown mode %s", mode)
	}
	if ModeRank(mode) > ModeRank(event.PermissionMode(caller.Mode)) {
		mode = event.PermissionMode(caller.Mode)
	}
	create := apitypes.SessionCreate{ProjectID: caller.ProjectID, Mode: apitypes.PermissionMode(mode), Title: in.Title,
		Message: &apitypes.MessageCreate{ClientID: reqID, Text: in.Prompt}}
	impl, known := table.implementer(comp)
	if in.Role == "" && orchestrates && !known {
		return flowdproto.ChildInfo{}, refuse("composition %s has no leading provider", comp.ID)
	}
	switch {
	case in.Role != "":
		// Each reviewer's model, set as its session is made; no effort: the model's default.
	case inWorktree:
		if len(in.Repos) > 0 {
			return flowdproto.ChildInfo{}, refuse("leave repos out: a session started here implements in your worktree")
		}
		if caller.Mode == string(event.PermissionModePlan) {
			return flowdproto.ChildInfo{}, refusePlan()
		}
		if mode == event.PermissionModePlan {
			return flowdproto.ChildInfo{}, refuse("an implementer cannot write in plan")
		}
		create.Provider, create.Model, create.Effort = impl.Provider, impl.Model, impl.Effort
	case orchestrates:
		create.Provider, create.Model, create.Effort = impl.Provider, impl.Model, impl.Effort
		create.ClaudeAuth = apitypes.ClaudeAuth(caller.ClaudeAuth)
	default:
		create.Provider, create.Model = apitypes.Provider(caller.Provider), caller.Model
		create.Effort = apitypes.Effort(rowEffort(caller))
		create.ClaudeAuth = apitypes.ClaudeAuth(caller.ClaudeAuth)
	}
	// The composition's model, not the caller's own: without its key the session would start (flowd refuses only
	// when no provider key is stored at all) and fail its first turn.
	if s.Keys != nil && in.Role == "" && (inWorktree || orchestrates) {
		if via := table.missingKey(create.Provider, create.Model, keyed); via != "" {
			return flowdproto.ChildInfo{}, apitypes.Fail(apitypes.ErrorCodeProviderUnavailable,
				fmt.Sprintf("no key of the provider %s is stored: %s cannot run", via, create.Model))
		}
	}
	if !inWorktree {
		create.RepoIds, err = s.childRepos(ctx, caller, in.Repos)
		if err != nil {
			return flowdproto.ChildInfo{}, err
		}
	}
	// From here on a drop of the request no longer stops it: the session's row comes next and the session reports to
	// its parent as any other.
	if err := ctx.Err(); err != nil {
		return flowdproto.ChildInfo{}, err
	}
	ctx = control.Undropped(ctx)
	if in.Role == "" {
		return s.startChild(ctx, caller, create,
			&parentLink{ID: caller.ID, ModeCap: caller.Mode, WorksIn: inWorktree})
	}
	infos, err := s.startReviews(ctx, caller, create, reviewLink(caller.ID, in.Role), reviewers, reqID, 0, in.Prompt, nil)
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	first := infos[0]
	first.Reviews = infos[1:]
	return first, nil
}

// repeated looks up the session an earlier send of the request reqID made (found: there is one). One that is the
// caller's (mine) and whose create was cut off before its first message went out has it finished first, under the
// create's lock (answerCreate); text is that message's, asked only then. found with an error: finishing it failed. The
// caller's log is told of one that is not over in any case: the host takes the command once.
func (s *Service) repeated(ctx context.Context, reqID, caller string, mine func(Session) bool, text func() string) (
	se Session, found bool, err error) {
	defer s.Lock("create-" + reqID)()
	se, err = s.Store.ByClientID(ctx, reqID)
	if errors.Is(err, ErrNotFound) {
		return Session{}, false, nil
	}
	if err != nil {
		return Session{}, false, err
	}
	if !mine(se) || over(se) {
		return se, true, nil
	}
	if !se.CreatePending {
		// Flow may have stopped before the caller's log had it, or that command failed.
		s.tellStarted(ctx, caller, se, s.startedInfo(ctx, se).Repos)
		return se, true, nil
	}
	// As for a new session: from here on a drop of the request no longer stops it.
	if err := ctx.Err(); err != nil {
		return Session{}, false, err
	}
	ctx = control.Undropped(ctx)
	first := event.MessageSend{MessageID: reqID, Text: text(), Origin: event.MessageOriginParentSession, FromSession: caller}
	if se.ParentID == nil {
		first.Origin = event.MessageOriginHandoff
	}
	if _, err := s.answerCreate(ctx, se, first, false); err != nil {
		return se, true, err
	}
	if cur, err := s.Store.Get(ctx, se.ID); err == nil { // it runs now: a failed read leaves the row from before
		se = cur
	}
	s.Publish(ctx, se.ID)
	s.tellStarted(ctx, caller, se, s.startedInfo(ctx, se).Repos)
	return se, true, nil
}

// tellStarted tells caller's log, and so the owner, of the session it started or handed over; the create stands
// without it.
func (s *Service) tellStarted(ctx context.Context, caller string, se Session, repos []string) {
	card := event.ChildStart{Session: se.ID, Title: se.Title, Repos: repos, Mode: event.PermissionMode(se.Mode),
		Provider: event.Provider(se.Provider), Model: se.Model}
	failed := "telling the parent of its started session"
	if se.ParentID == nil {
		card.Kind, failed = event.SessionKind(se.Kind), "telling the source of its handed-over session"
	}
	if _, err := s.Command(ctx, caller, "child-"+se.ID, event.CmdChildStart, card); err != nil {
		s.partLog("control").Warn(failed, "session", caller, "child", se.ID, logging.Err(err))
	}
}

// reviewLink ties a review session to the session that starts it: in its worktrees, in plan for good (nobody raises a
// reviewer, the owner neither).
func reviewLink(caller, role string) *parentLink {
	return &parentLink{ID: caller, ModeCap: string(event.PermissionModePlan), WorksIn: true, ReviewRole: role}
}

// roundReviewers are the models a review round of caller's runs on, one session each (planReviewers).
func (s *Service) roundReviewers(table providerTable, keyed map[string]bool, spec bool, caller Session) (
	[]apitypes.CompositionRole, error) {
	reviewers, ok := table.planReviewers(keyed)
	switch {
	case ok:
		return reviewers, nil
	case spec:
		return nil, apitypes.Fail(apitypes.ErrorCodeProviderUnavailable,
			"the model that reads a spec of "+caller.Model+" has no stored key")
	case s.Keys == nil:
		// No credentials to go by: OpenCode's default model alone.
		return []apitypes.CompositionRole{{Name: planReviewerName, Provider: apitypes.ProviderOpencode,
			Session: true, Model: table.defaultModel(apitypes.ProviderOpencode)}}, nil
	default:
		return nil, apitypes.Fail(apitypes.ErrorCodeProviderUnavailable,
			"no key of an OpenCode model is stored: no model can read the plan")
	}
}

// startReviews makes a review session per reviewer, the first at index from of reqID's round (roundID), one after
// another under the caller's lock: each is made in milliseconds, their turns then run at once. A round stands whole or
// not at all: one that fails ends those made before it and the round's sessions in made.
func (s *Service) startReviews(ctx context.Context, caller Session, create apitypes.SessionCreate, link *parentLink,
	reviewers []apitypes.CompositionRole, reqID string, from int, prompt string, made []string) (
	[]flowdproto.ChildInfo, error) {
	var out []flowdproto.ChildInfo
	for i, r := range reviewers {
		create.Provider, create.Model = r.Provider, r.Model
		create.Message = &apitypes.MessageCreate{ClientID: roundID(reqID, from+i), Text: prompt}
		info, err := s.startChild(ctx, caller, create, link)
		if err != nil {
			s.endRound(ctx, caller.ID, made)
			return nil, err
		}
		made = append(made, info.Session)
		out = append(out, info)
	}
	return out, nil
}

// replayRound answers a request id sent again whose first session, first, is a review session of callerID's: the
// whole round. A round whose first session is over did not start (its create failed and ended it). A round cut short
// (the server stopped between its sessions) gets the sessions it lacks of those that can run now.
func (s *Service) replayRound(ctx context.Context, reqID, callerID string, first Session, in flowdproto.ChildCreate) (
	flowdproto.ChildInfo, error) {
	if over(first) {
		return flowdproto.ChildInfo{}, refuse("the review round of request %s did not start: create it again", reqID)
	}
	rows, made := []Session{first}, []string{first.ID}
	mine := func(se Session) bool { return se.ParentID != nil && *se.ParentID == callerID }
	for i := 1; ; i++ {
		r, found, err := s.repeated(ctx, roundID(reqID, i), callerID, mine, func() string { return in.Prompt })
		if err != nil {
			if found { // as in startReviews: the round stands whole or not at all
				s.endRound(control.Undropped(ctx), callerID, made)
			}
			return flowdproto.ChildInfo{}, err
		}
		if !found || !mine(r) {
			break
		}
		rows, made = append(rows, r), append(made, r.ID)
	}
	info, err := s.childInfo(ctx, first)
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	for _, r := range rows[1:] {
		ri, err := s.childInfo(ctx, r)
		if err != nil {
			return flowdproto.ChildInfo{}, err
		}
		info.Reviews = append(info.Reviews, ri)
	}
	caller, err := s.childCaller(ctx, callerID)
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	_, keyed, err := storedKeys(ctx, s.Keys)
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	table := s.providers()
	// None can run now: the round is what was made.
	reviewers, _ := s.roundReviewers(table, keyed,
		rowKind(caller) == apitypes.SessionKindSpec || caller.SignalTargetID != nil, caller)
	have := map[string]bool{}
	for _, r := range rows {
		have[r.Provider+"/"+r.Model] = true
	}
	var missing []apitypes.CompositionRole
	for _, r := range reviewers {
		if !have[string(r.Provider)+"/"+r.Model] {
			missing = append(missing, r)
		}
	}
	if len(missing) == 0 {
		return info, nil
	}
	if err := ctx.Err(); err != nil {
		return flowdproto.ChildInfo{}, err
	}
	ctx = control.Undropped(ctx)
	create := apitypes.SessionCreate{ProjectID: caller.ProjectID, Mode: apitypes.PermissionMode(event.PermissionModePlan),
		Title: cmp.Or(in.Title, first.Title)}
	infos, err := s.startReviews(ctx, caller, create, reviewLink(caller.ID, first.ReviewRole), missing, reqID,
		len(rows), in.Prompt, made)
	if err != nil {
		return flowdproto.ChildInfo{}, err
	}
	info.Reviews = append(info.Reviews, infos...)
	return info, nil
}

// startChild makes the session create describes, its first message included, for caller and tells caller's log. An error
// means it does not run: once its first message is out, a read that fails after it is none.
func (s *Service) startChild(ctx context.Context, caller Session, create apitypes.SessionCreate, link *parentLink) (
	flowdproto.ChildInfo, error) {
	created, err := s.create(ctx, create, link)
	child, gerr := s.Store.ByClientID(ctx, create.Message.ClientID)
	switch {
	case gerr == nil && (err == nil || started(child, caller.ID)):
	case err != nil:
		return flowdproto.ChildInfo{}, err
	default:
		sum := created.Summary
		child = Session{ID: sum.ID, ProjectID: caller.ProjectID, ParentID: &caller.ID, Title: sum.Title,
			Mode: string(sum.Mode), Provider: string(sum.Provider), Model: sum.Model, Status: string(sum.Status),
			ReviewRole: link.ReviewRole}
	}
	s.Publish(ctx, child.ID)
	info := s.startedInfo(ctx, child)
	s.tellStarted(ctx, caller.ID, child, info.Repos)
	return info, nil
}

// started reports whether se is caller's with its first message out: it runs, whatever its create answered.
func started(se Session, caller string) bool {
	return se.ParentID != nil && *se.ParentID == caller && !se.CreatePending && !over(se)
}

// startedInfo is childInfo for the answer to a create: a session that runs is never told as a failure, the agent would
// start another for the same work. Without its repositories when they cannot be read.
func (s *Service) startedInfo(ctx context.Context, se Session) flowdproto.ChildInfo {
	info, err := s.childInfo(ctx, se)
	if err != nil {
		s.partLog("control").Warn("reading a started session's repositories", "session", se.ID, logging.Err(err))
		info, _ = s.infoOf(ctx, se, func() ([]Worktree, error) { return nil, nil }, newNameCache())
	}
	return info
}

// endRound ends the review sessions of a round whose create failed, as endSpecReview does, with the caller's
// children lock held. A failure is logged only.
func (s *Service) endRound(ctx context.Context, caller string, ids []string) {
	for _, id := range ids {
		func() {
			defer s.Lock(id)()
			if err := s.endLocked(ctx, id); err != nil {
				s.Log.Warn("ending a review session of a failed round", "session", caller, "review", id, logging.Err(err))
			}
		}()
	}
}

// endUnlessQueued ends the review session if no message waits in its queue and it is still abandoned under its lock: a
// message may have come since. The log is read before the lock; a message queued after that counts as activity. queued:
// it was left for a message in its queue; one left as no longer abandoned is neither queued nor an error.
func (s *Service) endUnlessQueued(ctx context.Context, id string) (queued bool, err error) {
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return false, err
	}
	if queued, err := hasQueued(ctx, api, id); err != nil || queued {
		return queued, err
	}
	defer s.Lock(id)()
	se, err := s.Store.Get(ctx, id)
	if err != nil || !s.abandoned(se) {
		return false, err
	}
	return false, s.endLocked(ctx, id)
}

// hasQueued reports whether the session's log leaves a message queued; a log flowd does not know has none.
func hasQueued(ctx context.Context, api flowdproto.API, id string) (bool, error) {
	queued, err := loggedQueue(ctx, api, id, math.MaxInt64)
	if errors.Is(err, flowdproto.ErrNotFound) {
		return false, nil
	}
	return len(queued) > 0, err
}

// loggedQueue is the ids of the messages the session's log leaves queued before seq upTo, read from its start.
func loggedQueue(ctx context.Context, api flowdproto.API, id string, upTo int64) ([]string, error) {
	queued := []string{}
	err := readTurn(ctx, api, id, 0, upTo, func(e event.Event) { queued = queueAfter(queued, e) })
	return queued, err
}

// queueAfter is the ids of the messages queued after event e. A message logged queued again (it moved in the queue,
// docs/events.md) is in it once; any event but message.queued and message.dequeued changes nothing.
func queueAfter(queued []string, e event.Event) []string {
	if e.Kind != event.KindMessageQueued && e.Kind != event.KindMessageDequeued {
		return queued
	}
	p, err := e.Payload()
	if err != nil {
		return queued
	}
	switch p := p.(type) {
	case *event.MessageQueued:
		if !slices.Contains(queued, p.MessageID) {
			queued = append(queued, p.MessageID)
		}
	case *event.MessageDequeued:
		queued = slices.DeleteFunc(queued, func(id string) bool { return id == p.MessageID })
	}
	return queued
}

// interruptedText stands before the last text of a started session whose turn was interrupted.
const interruptedText = "The turn was interrupted before it finished."

// interruptedChild reports whether the row is a started session whose last turn was interrupted. The host calls that
// done; its parent is told it failed, and interruptedText.
func interruptedChild(se Session) bool {
	return se.ParentID != nil && se.TurnInterrupted && se.Status == string(event.SessionStatusDone)
}

// endedMidTurn reports whether the row is a session archived while its turn ran or waited: its log is no longer followed,
// so the row never says how that turn ended.
func endedMidTurn(se Session) bool {
	return se.ArchivedAt != nil &&
		(se.Status == string(event.SessionStatusWorking) || se.Status == string(event.SessionStatusQueued))
}

// cutShort reports whether a parent is told that the session's last turn did not finish.
func cutShort(se Session) bool { return interruptedChild(se) || endedMidTurn(se) }

// childStatus and childText are the status and the last text a parent is told of a session it started.
func childStatus(se Session) string {
	if cutShort(se) {
		return string(event.SessionStatusFailed)
	}
	return se.Status
}

func childText(se Session) string {
	switch {
	case !cutShort(se):
		return se.LastText
	case se.LastText == "":
		return interruptedText
	}
	return interruptedText + "\n\n" + se.LastText
}

// abandoned reports whether the row is a review session waiting for the owner (stuckReview) whose wait counts as
// reported, with no command sent and no event logged within doneQuiet: the owner's answer may be in flight.
func (s *Service) abandoned(se Session) bool {
	if over(se) || !isWorker(se) || !stuckReview(se) || se.ReportedSeq < se.StatusSeq {
		return false
	}
	at, ok := s.stopper().activeAt(se.ID)
	return !ok || s.now().Sub(at) >= cmp.Or(s.doneQuiet, doneQuiet)
}

// endSpecReview ends the review sessions of session id, as childEnd ends one working in an orchestrator's
// worktrees: a spec's once the owner approved its plan, a signal's when its target ended. Mid-turn too, whatever
// its queue holds. It reports nothing, so no report is held or withdrawn. Locks as childEnd's. False: an end failed
// (logged). A plan no longer approved (a new one was proposed meanwhile), an archived spec session or ctx's end:
// nothing to do, the new plan's review session goes on. A signal session has no plan approval to lose: its round
// ends whatever its row holds.
func (s *Service) endSpecReview(ctx context.Context, id string) bool {
	defer s.Lock("children-" + id)()
	spec, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) ||
		err == nil && spec.SignalTargetID == nil && (spec.ArchivedAt != nil || spec.SpecApprovedAt == nil) {
		return true
	}
	var reviews []Session
	if err == nil {
		reviews, err = s.worksIn(ctx, id)
	}
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("reading a spec session's review session to end", "session", id, logging.Err(err))
		}
		return ctx.Err() != nil
	}
	ok := true
	for _, c := range reviews {
		if c.ReviewRole == "" {
			continue
		}
		func() {
			defer s.Lock(c.ID)()
			if err := s.endLocked(ctx, c.ID); err != nil && ctx.Err() == nil {
				s.Log.Warn("ending an approved spec's review session", "session", id, "review", c.ID, logging.Err(err))
				ok = false
			}
		}()
	}
	return ok
}

// keepEndingSpecReview is endSpecReview, tried again ever more rarely while it fails. Until ctx, the follower's, ends and
// not the pass's as keepWorkersStopped: no later pass of the mirror sees the approval again. What Flow's stop leaves
// here, endStuck ends after the next start.
func (s *Service) keepEndingSpecReview(ctx context.Context, id string) {
	s.keepTrying(ctx, func() bool { return s.endSpecReview(ctx, id) })
}

// keepTrying calls do until it says it is done or ctx ends, waiting ever longer (Retry up to MaxRetry) in between.
func (s *Service) keepTrying(ctx context.Context, do func() bool) {
	wait, maxWait := cmp.Or(s.Retry, 2*time.Second), cmp.Or(s.MaxRetry, 30*time.Second)
	for !do() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, maxWait)
	}
}

// stuckReview reports whether the row is a review session waiting for the owner: its orchestrator goes on without it,
// so nobody may ever answer.
func stuckReview(se Session) bool { return se.ReviewRole != "" && waitsForOwner(se.Status) }

// refusePlan is the refusal of work for an implementer whose orchestrator is in plan.
func refusePlan() error {
	return refuse("approve the plan first: an implementer cannot write in plan")
}

// RefuseOwnerText is the refusal of the owner's text, shell command and queue operation in a session another one
// started: its work comes from that session.
func RefuseOwnerText() error {
	return refuse("write to the session that started it: this one takes no text from the owner")
}

// stopWorkers stops the hosts of the implementers working in an orchestrator's worktrees, for its change to plan; its
// review sessions go on. Their
// turns end interrupted and are reported as any other; their queued messages wait, where an interrupt alone would start
// the next one. Every running host, not only one whose row shows a turn: the row may lag behind a message just sent.
// Under the children lock, as childCreate and childSend, and each session's, as every host start, which refuse in plan
// (checkPlan): one that looked before the change is over by now, its session stopped here. False: a stop failed
// (logged). An orchestrator out of plan again meanwhile, or ctx's end: nothing to do.
func (s *Service) stopWorkers(ctx context.Context, id string) bool {
	defer s.Lock("children-" + id)()
	lead, err := s.Store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) ||
		err == nil && (lead.ArchivedAt != nil || lead.Mode != string(event.PermissionModePlan)) {
		return true
	}
	var workers []Session
	if err == nil {
		workers, err = s.worksIn(ctx, id)
		workers = slices.DeleteFunc(workers, func(c Session) bool { return c.ReviewRole != "" })
	}
	if err == nil && len(workers) == 0 {
		return true
	}
	var api flowdproto.API
	if err == nil {
		api, err = s.Sandboxes.Warm(ctx)
		if errors.Is(err, sandboxes.ErrNotWarm) || errors.Is(err, sandboxes.ErrNotFound) {
			return true // nothing runs
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("stopping an orchestrator's implementers for plan", "session", id, logging.Err(err))
		}
		return ctx.Err() != nil
	}
	ok := true
	for _, c := range workers {
		if err := s.stopWorker(ctx, api, c.ID); err != nil && ctx.Err() == nil {
			s.Log.Warn("stopping an implementer for plan", "session", c.ID, logging.Err(err))
			ok = false
		}
	}
	return ok
}

// keepWorkersStopped is stopWorkers, tried again ever more rarely while it fails and the follower's pass goes on; the
// next pass starts it anew.
func (s *Service) keepWorkersStopped(ctx, pass context.Context, id string) {
	s.keepTrying(pass, func() bool { return s.stopWorkers(ctx, id) })
}

// checkPlan refuses work for an implementer whose worktrees' owner is in plan: no host start, no message. What its
// queue holds stays there. A review session, in plan itself, works on.
func (s *Service) checkPlan(ctx context.Context, se Session) error {
	if !isWorker(se) || se.ReviewRole != "" {
		return nil
	}
	lead, err := s.Store.Get(ctx, *se.WorksIn)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err == nil && lead.Mode == string(event.PermissionModePlan) {
		return refusePlan()
	}
	return err
}

// stopWorker stops the session's host if it runs; its terminals stay.
func (s *Service) stopWorker(ctx context.Context, api flowdproto.API, id string) error {
	defer s.Lock(id)()
	if running, err := hostRunning(ctx, api, id); err != nil || !running {
		return err
	}
	return s.stopHost(ctx, api, id)
}

// worksIn lists the workers (isWorker) of the session neither archived nor ended: the sessions it started that work in its
// worktrees. A build forked from it works there too and is none of them.
func (s *Service) worksIn(ctx context.Context, id string) ([]Session, error) {
	list, err := s.Store.Children(ctx, id)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list, func(c Session) bool { return over(c) || !isWorker(c) || *c.WorksIn != id }), nil
}

// isWorker reports whether the session works in the worktrees of the session that started it: an implementer or a
// review session, whose work, plan check, stop for plan, end and messaging follow from its starter. A build
// forked from its spec session works in that one's worktrees as well (forkOf), but the owner started it: it shares
// the workplace (directory, diff, branch shown) and nothing else.
func isWorker(se Session) bool {
	return se.WorksIn != nil && se.ParentID != nil && *se.ParentID == *se.WorksIn
}

// unfinished counts the started sessions that hold a place under MaxChildren: all but ended, done and failed ones (idle,
// working, queued and those waiting for the owner count). A review session never does: there is one per review round,
// never used again, and one its orchestrator gave up on but did not end (childEnd) must not keep implementers from
// starting. unfinishedReviews counts those.
func unfinished(children []Session) int {
	n := 0
	for _, c := range children {
		if !over(c) && c.ReviewRole == "" && c.Status != string(event.SessionStatusDone) &&
			c.Status != string(event.SessionStatusFailed) {
			n++
		}
	}
	return n
}

// unfinishedReviews counts the review sessions, for a create with a role: all but done and failed ones and those
// waiting for the owner.
func unfinishedReviews(children []Session) int {
	n := 0
	for _, c := range children {
		if !over(c) && c.ReviewRole != "" && c.Status != string(event.SessionStatusDone) &&
			c.Status != string(event.SessionStatusFailed) && !stuckReview(c) {
			n++
		}
	}
	return n
}

// childRepos resolves the repositories a create names, by id, full name (owner/name) or bare name, against the
// caller's project; none named: the repositories of the worktrees the caller works in (a forked build's are its spec
// session's).
func (s *Service) childRepos(ctx context.Context, caller Session, names []string) ([]string, error) {
	if len(names) == 0 {
		id, err := s.workplaceOf(ctx, caller)
		if err != nil {
			return nil, err
		}
		wts, err := s.Store.Worktrees(ctx, id)
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, w := range wts {
			if !slices.Contains(ids, w.RepoID) {
				ids = append(ids, w.RepoID)
			}
		}
		return ids, nil
	}
	repos, err := s.Projects.Repos(ctx, caller.ProjectID)
	if err != nil {
		return nil, err
	}
	return ResolveRepos(repos, names)
}

// ResolveRepos are the ids of the repositories names stand for among a project's repos, each once: by id, full name
// (owner/name) or bare name. An unknown and an ambiguous name are refused.
func ResolveRepos(repos []projects.Repo, names []string) ([]string, error) {
	var ids []string
	for _, name := range names {
		var hits []projects.Repo
		for _, r := range repos {
			if r.ID == name || r.FullName == name || path.Base(r.FullName) == name {
				hits = append(hits, r)
			}
		}
		switch {
		case len(hits) == 0:
			return nil, refuse("no repository %s in this project", name)
		case len(hits) > 1:
			return nil, refuse("repository %s is ambiguous: name it as owner/name", name)
		}
		if !slices.Contains(ids, hits[0].ID) {
			ids = append(ids, hits[0].ID)
		}
	}
	return ids, nil
}

// childSend sends a message to another session, queued behind a running turn; reqID is its message id.
func (s *Service) childSend(ctx context.Context, reqID string, caller Session, in flowdproto.ChildSend) (
	flowdproto.ChildSent, error) {
	target, err := s.Store.Get(ctx, in.Session)
	if errors.Is(err, ErrNotFound) {
		return flowdproto.ChildSent{}, apitypes.Fail(apitypes.ErrorCodeNotFound, "no session "+in.Session)
	}
	if err != nil {
		return flowdproto.ChildSent{}, err
	}
	if target.ParentID == nil || *target.ParentID != caller.ID || target.ProjectID != caller.ProjectID {
		return s.peerSend(ctx, reqID, caller, target, in.Text)
	}
	if caller, err = s.childCaller(ctx, caller.ID); err != nil {
		return flowdproto.ChildSent{}, err
	}
	_, err = s.startedSend(ctx, reqID, caller, in)
	return flowdproto.ChildSent{}, err
}

// peerSend sends a message to a session the caller did not start: a request, answered when its turn in target ends.
func (s *Service) peerSend(ctx context.Context, reqID string, caller, target Session, text string) (
	flowdproto.ChildSent, error) {
	none := flowdproto.ChildSent{}
	// A control request flowd sent again: it was decided, whatever the rules say by now.
	switch r, err := s.Store.Request(ctx, reqID); {
	case err == nil && (r.FromSession != caller.ID || r.ToSession != target.ID):
		return none, refuse("request id %s is taken", reqID)
	case err == nil && r.State != "sent":
		return flowdproto.ChildSent{Peer: true, WaitsForOwner: waitsForOwner(target.Status)}, nil
	case err == nil:
		return s.sendRequest(ctx, reqID, caller, target, text, true) // may not have reached the host, which takes it once
	case !errors.Is(err, ErrNotFound):
		return none, err
	}
	switch {
	case target.ID == caller.ID:
		return none, refuse("session %s is this session", target.ID)
	case target.ArchivedAt != nil:
		return none, apitypes.Fail(apitypes.ErrorCodeSessionArchived, "session "+target.ID+" is archived")
	case isWorker(target):
		return none, apitypes.Fail(apitypes.ErrorCodeForbidden, "session "+target.ID+
			" works in another session's worktrees: message that session")
	case target.ParentID != nil:
		// Its turn's end is reported to its parent too: a third session woken.
		return none, apitypes.Fail(apitypes.ErrorCodeForbidden, "session "+target.ID+" was started by session "+
			*target.ParentID+": message that session")
	}
	if field, ok := ValidMessage(reqID, text); !ok {
		return none, refuse("the message's %s is blank or too long", field)
	}
	since, ok := s.ownerTurn(ctx, caller)
	if !ok {
		return none, apitypes.Fail(apitypes.ErrorCodeForbidden, "only a turn the owner's own message started may message "+
			"a session this one did not start: tell the owner instead")
	}
	if err := s.checkPeerHost(ctx, target); err != nil {
		return none, err
	}
	if err := s.addRequest(ctx, reqID, caller, target, since); err != nil {
		return none, err
	}
	return s.sendRequest(ctx, reqID, caller, target, text, false)
}

// checkPeerHost refuses a session whose running host predates peer messages: it would hand its agent the text unmasked
// and without saying that it is not the owner's. A host that does not run is started from the current build, and one
// that answers no hello yet is starting from it.
func (s *Service) checkPeerHost(ctx context.Context, target Session) error {
	api, err := s.Sandboxes.Warm(ctx)
	if err != nil {
		return apitypes.OrSandboxUnavailable(err)
	}
	st, err := api.Session(ctx, target.ID)
	switch {
	case errors.Is(err, flowdproto.ErrNotFound): // never started
	case err != nil:
		return apitypes.OrSandboxUnavailable(err)
	case st.Hello && !st.PeerMessages:
		return apitypes.Fail(apitypes.ErrorCodeForbidden, "session "+target.ID+" still runs on an earlier Flow build: "+
			"it takes messages from other sessions after its next start")
	}
	return nil
}

// ownerTurn reports whether the session's open turn is one the owner's own message started, and since when it runs.
// The message a schedule or signal started the session with is not the owner's turn; a later owner message is. Its
// log decides, not its row: the mirror may lag behind, at an earlier turn. A log that cannot be read is a no.
func (s *Service) ownerTurn(ctx context.Context, se Session) (since time.Time, ok bool) {
	startedRun := se.ScheduleTargetID != nil || se.SignalTargetID != nil
	api, err := s.Sandboxes.Warm(ctx)
	if err == nil {
		origins := map[string]event.MessageOrigin{}
		// Every turn up to the last one mirrored has ended.
		err = readTurn(ctx, api, se.ID, se.TurnEndSeq, math.MaxInt64, func(e event.Event) {
			switch e.Kind {
			case event.KindMessageUser, event.KindTurnStarted, event.KindTurnEnded:
			default:
				return
			}
			p, err := e.Payload()
			switch e.Kind {
			case event.KindMessageUser:
				if err == nil {
					um := p.(*event.UserMessage)
					origins[um.MessageID] = um.Origin
				}
			case event.KindTurnEnded:
				ok = false
			default: // KindTurnStarted
				ok = false
				if err == nil {
					ts := p.(*event.TurnStarted)
					// The owner's answer to a plan or question a stop left open starts a turn as their message does.
					o := origins[ts.MessageID]
					since, ok = e.TS, ts.Origin != event.TurnOriginProvider && ts.MessageID != "" &&
						(o == event.MessageOriginUser || o == event.MessageOriginPlanReply ||
							o == event.MessageOriginQuestionReply) &&
						(!startedRun || ts.MessageID != se.ClientID)
				}
			}
		})
	}
	if err != nil {
		if ctx.Err() == nil {
			s.partLog("control").Warn("reading the open turn from the log", "session", se.ID, logging.Err(err))
		}
		return time.Time{}, false
	}
	return since, ok
}

// sendRequest sends a request's message; again: an earlier try may have sent it. A definite refusal drops the request,
// and so does a failure before anything was sent; after any other the message may have been taken, so the request stays
// and sweepRequests settles it. A full work volume refuses the host's start, not the message: no definite refusal.
func (s *Service) sendRequest(ctx context.Context, reqID string, caller, target Session, text string, again bool) (
	flowdproto.ChildSent, error) {
	if _, sent, err := s.commandSent(ctx, target.ID, reqID, event.CmdMessageSend, event.MessageSend{MessageID: reqID,
		Text: text, Origin: event.MessageOriginPeerSession, FromSession: caller.ID,
		WhenBusy: event.WhenBusyQueue}); err != nil {
		var ae *apitypes.Error
		refused := ctx.Err() == nil && errors.As(err, &ae) && ae.Code != apitypes.ErrorCodeSandboxUnavailable &&
			ae.Code != apitypes.ErrorCodeWorkVolumeFull && ae.Code != apitypes.ErrorCodeInternal
		if refused || !sent && !again {
			s.dropRequest(ctx, reqID)
		}
		return flowdproto.ChildSent{}, err
	}
	return flowdproto.ChildSent{Peer: true, WaitsForOwner: waitsForOwner(target.Status)}, nil
}

// addRequest records the request before its message is sent: an idle target starts at once, and its follower must
// find the row. One past MaxPeerMessages since since, the caller's open turn's start, is refused.
func (s *Service) addRequest(ctx context.Context, reqID string, caller, target Session, since time.Time) error {
	defer s.Lock("peer-" + caller.ID)()
	added, err := s.Store.AddRequest(ctx, Request{ID: reqID, FromSession: caller.ID, ToSession: target.ID,
		StartedSeq: target.LastSeq})
	if err != nil || !added {
		return err
	}
	limit := cmp.Or(s.MaxPeerMessages, defaultMaxPeerMessages)
	n, err := s.Store.RequestsSince(ctx, caller.ID, since) // this one included
	if err == nil && n > limit {
		err = refuse("at most %d messages to other sessions per turn", limit)
	}
	if err != nil {
		s.dropRequest(ctx, reqID)
	}
	return err
}

// dropRequest takes back a request whose message was not sent, also when ctx ended; a failure is logged.
func (s *Service) dropRequest(ctx context.Context, id string) {
	if err := s.Store.DropRequest(context.WithoutCancel(ctx), id); err != nil {
		s.partLog("control").Warn("dropping a request", "request", id, logging.Err(err))
	}
}

// startedSend is childSend to a session the caller started.
func (s *Service) startedSend(ctx context.Context, reqID string, caller Session, in flowdproto.ChildSend) (any, error) {
	target, err := s.childTarget(ctx, caller, in.Session)
	if err != nil {
		return nil, err
	}
	if field, ok := ValidMessage(reqID, in.Text); !ok {
		return nil, refuse("the message's %s is blank or too long", field)
	}
	if isWorker(target) {
		// Held until the message is sent: a change of the caller to plan stops the session after it (stopWorkers).
		defer s.Lock("children-" + caller.ID)()
		if caller, err = s.childCaller(ctx, caller.ID); err != nil {
			return nil, err
		}
		if err := s.checkPlan(ctx, target); err != nil {
			return nil, err
		}
		if target, err = s.childTarget(ctx, caller, in.Session); err != nil {
			return nil, err
		}
	}
	if over(target) {
		return nil, apitypes.Fail(apitypes.ErrorCodeSessionArchived, "session "+target.ID+" has ended")
	}
	// A caller switched to plan after it started target: nobody is asked (the sidecar lets send_message through), so
	// only the owner's own turn sets a session in a broader mode to work.
	if rank := ModeRank(event.PermissionMode(target.Mode)); rank > ModeRank(event.PermissionModePlan) &&
		rank > ModeRank(s.modeNow(ctx, caller)) {
		if _, ok := s.ownerTurn(ctx, caller); !ok {
			// A request flowd sent again was decided: refused now, the agent would send the same work twice.
			if took, err := s.tookMessage(ctx, target.ID, reqID); err != nil {
				return nil, err
			} else if took {
				return struct{}{}, nil
			}
			return nil, apitypes.Fail(apitypes.ErrorCodeForbidden, "session "+target.ID+" runs in mode "+target.Mode+
				", above this session's: only a turn the owner's own message started may message it")
		}
	}
	if _, err := s.Command(ctx, target.ID, reqID, event.CmdMessageSend, event.MessageSend{MessageID: reqID,
		Text: in.Text, Origin: event.MessageOriginParentSession, FromSession: caller.ID,
		WhenBusy: event.WhenBusyQueue}); err != nil {
		return nil, err
	}
	return struct{}{}, nil
}

// modeNow is the mode the session runs in: its row's, moved on by what its log holds and the mirror did not bring yet.
// A log that cannot be read is plan, the narrowest.
func (s *Service) modeNow(ctx context.Context, se Session) event.PermissionMode {
	mode := event.PermissionMode(se.Mode)
	api, err := s.Sandboxes.Warm(ctx)
	if err == nil {
		err = readTurn(ctx, api, se.ID, se.LastSeq, math.MaxInt64, func(e event.Event) {
			if e.Kind != event.KindSessionSettings && e.Kind != event.KindPlanResolved {
				return
			}
			p, err := e.Payload()
			if err != nil {
				return
			}
			switch p := p.(type) {
			case *event.SessionSettings:
				mode = cmp.Or(p.Mode, mode)
			case *event.PlanResolved:
				if p.Decision == event.PlanDecisionApproved {
					mode = cmp.Or(p.Mode, mode)
				}
			}
		})
	}
	if err != nil && !errors.Is(err, flowdproto.ErrNotFound) {
		if ctx.Err() == nil {
			s.partLog("control").Warn("reading the mode from the log", "session", se.ID, logging.Err(err))
		}
		return event.PermissionModePlan
	}
	return mode
}

// tookMessage reports whether the session's log holds the message id, read by the agent or still queued.
func (s *Service) tookMessage(ctx context.Context, session, id string) (took bool, err error) {
	api, err := s.Sandboxes.Warm(ctx)
	if err == nil {
		err = readTurn(ctx, api, session, 0, math.MaxInt64, func(e event.Event) {
			if e.Kind != event.KindMessageUser && e.Kind != event.KindMessageQueued {
				return
			}
			p, err := e.Payload()
			if err != nil {
				return
			}
			switch p := p.(type) {
			case *event.UserMessage:
				took = took || p.MessageID == id
			case *event.MessageQueued:
				took = took || p.MessageID == id
			}
		})
	}
	if errors.Is(err, flowdproto.ErrNotFound) { // never started
		return false, nil
	}
	return took, apitypes.OrSandboxUnavailable(err)
}

// childEnd ends a session the orchestrator caller started (endLocked), whatever its turn and its queue hold; one with worktrees
// of its own only when they hold no work (endUnlessLoss). One over already is answered as it is. The caller hears no report of it: held while the stop may end the
// turn, then marked told, also when refused after the stop. Once it is over (by this end or before), a report of it
// already queued in the caller's host is withdrawn (id withdraw-end-<reqID>); refused, the queued report stays: the
// refusal does not carry the session's result. An owner's interrupt of the caller during the end may drain the queue
// first: that report is delivered. Locks as archive's: children-<caller>, then the session; a create under way is waited for.
func (s *Service) childEnd(ctx context.Context, reqID string, caller Session, in flowdproto.ChildRef) (flowdproto.ChildInfo, error) {
	none := flowdproto.ChildInfo{}
	var told map[string]int64
	ended := false
	// First defer, so it runs last: after releaseReports marked the session told (a later report sends nothing) and
	// after every lock of childEnd's is gone (withdrawReports waits for a report being sent, which takes them).
	defer func() {
		if ended {
			s.withdrawReports(ctx, "end-"+reqID, caller.ID, []string{in.Session})
		}
	}()
	if rowRole(caller) != apitypes.SessionRoleOrchestrator {
		return none, apitypes.Fail(apitypes.ErrorCodeForbidden, "only an orchestrator ends sessions")
	}
	if in.Session == "" {
		return none, refuse("name a session")
	}
	target, err := s.childTarget(ctx, caller, in.Session)
	if err != nil {
		return none, err
	}
	if over(target) {
		ended = true
		return s.childInfo(ctx, target)
	}
	defer s.Lock("children-" + caller.ID)()
	defer s.Lock(target.ID)()
	// Read again: an archive of the caller may have held the lock.
	if caller, err = s.childCaller(ctx, caller.ID); err != nil {
		return none, err
	}
	if rowRole(caller) != apitypes.SessionRoleOrchestrator {
		return none, apitypes.Fail(apitypes.ErrorCodeForbidden, "only an orchestrator ends sessions")
	}
	if target, err = s.childTarget(ctx, caller, target.ID); err != nil {
		return none, err
	}
	if over(target) {
		ended = true
		return s.childInfo(ctx, target)
	}
	// From here on a drop of the request no longer stops it: no end is left half done.
	if err := ctx.Err(); err != nil {
		return none, err
	}
	ctx = control.Undropped(ctx)
	ids := []string{target.ID}
	s.holdReports(ids)
	defer func() { s.releaseReports(ctx, ids, told) }()
	if isWorker(target) {
		err = s.endLocked(ctx, target.ID)
	} else {
		var stopped bool
		if stopped, err = s.endUnlessLoss(ctx, target.ID); stopped {
			// The stop's end of the turn may not be mirrored yet: told up to the log's end at the stop.
			s.mu.Lock()
			seq := s.peekState(target.ID).stoppedSeq
			s.mu.Unlock()
			if se, err := s.Store.Get(ctx, target.ID); err == nil {
				seq = max(seq, se.StatusSeq)
			}
			told = map[string]int64{target.ID: seq}
		}
	}
	if err != nil {
		if told == nil { // the stop may have ended the turn all the same (a terminal that did not close, the row not written)
			told = s.cutOff(ctx, []Session{target})
		}
		return none, err
	}
	// Ended: told and withdrawn even when the row cannot be read again.
	ended = true
	told = map[string]int64{target.ID: max(told[target.ID], target.StatusSeq)}
	if target, err = s.Store.Get(ctx, target.ID); err != nil {
		return none, err
	}
	told[target.ID] = max(told[target.ID], target.StatusSeq)
	return s.childInfo(ctx, target)
}

// endUnlessLoss is endLocked, refused with a sentence for the agent while the session's worktrees hold work: nothing of
// it is removed, but no turn of it could finish that work any more, and the owner's archive would drop it. Checked
// before the stop, so a session with work goes on working, and after it, once nothing writes any more. stopped: it
// failed with the host stopped, be it for work that appeared after the first check or any other failure; err says so
// to the agent.
func (s *Service) endUnlessLoss(ctx context.Context, id string) (stopped bool, err error) {
	check, err := s.checkLoss(ctx, []groupMember{{id: id}})
	if err != nil {
		return false, err
	}
	if losesWork(check) {
		return false, &apitypes.Error{Code: apitypes.ErrorCodeWorkWouldBeLost, Detail: lossText(id, check),
			ArchiveCheck: &check}
	}
	// Stopped here, not left to endLocked (whose own stop then finds nothing running), for the second check.
	if api, werr := s.Sandboxes.Warm(ctx); werr == nil {
		if err := s.stop(ctx, api, id, false); err != nil {
			return false, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error())
		}
		stopped = true
	}
	check, err = s.checkLoss(ctx, []groupMember{{id: id}})
	if err == nil && (losesWork(check) || !check.Reachable) {
		err = &apitypes.Error{Code: apitypes.ErrorCodeWorkWouldBeLost, ArchiveCheck: &check}
	}
	if err == nil {
		err = s.endLocked(ctx, id)
	}
	if err == nil {
		return false, nil
	}
	fail := apitypes.Error{Code: apitypes.ErrorCodeInternal, Detail: "Flow could not end session " + id}
	var ae *apitypes.Error
	if errors.As(err, &ae) {
		fail = *ae
	} else {
		s.partLog("control").Error("ending a started session", "session", id, logging.Err(err))
	}
	if fail.Code == apitypes.ErrorCodeWorkWouldBeLost && fail.ArchiveCheck != nil {
		fail.Detail = lossText(id, *fail.ArchiveCheck)
	}
	if stopped {
		fail.Detail = strings.TrimPrefix(strings.TrimSuffix(fail.Detail, ".")+
			". It was stopped; `send_message` restarts it.", ". ")
	}
	return stopped, &fail
}

// lossText tells the agent why the check keeps the session from being ended.
func lossText(id string, c apitypes.ArchiveCheck) string {
	switch {
	case !c.Reachable:
		return "the sandbox is stopped: session " + id + "'s worktrees cannot be checked for work"
	case len(c.Repos) == 0:
		return "session " + id + " has stray files in its session directory: " + strconv.Itoa(c.StrayFiles)
	}
	repos := make([]string, 0, len(c.Repos))
	for _, r := range c.Repos {
		repos = append(repos, r.Repo)
	}
	return "session " + id + " has uncommitted or unpushed work in its own worktrees: " + strings.Join(repos, ", ")
}

// childWait answers once one (Any) or all of the named sessions are ready (childReady), at the timeout, or when ctx
// ends: the info of every named session, in the order given. The wait is recorded as a metering wait.
//
// While it runs, the named sessions' reports are held (waitHolds): its answer may tell the parent the same state.
// after, returned with an answer, must be called once the answer was sent: delivered, the parent has seen every
// session ready in it, so each is marked reported up to the status it was answered with; then the holds go and the
// reports run. On an error the holds are gone already.
//
// A request that names its tool call (in.Wait) first ends an older one of the same call (enterWait).
func (s *Service) childWait(ctx context.Context, reqID string, caller Session, in flowdproto.ChildWait) (
	[]flowdproto.ChildInfo, func(delivered bool), error) {
	if len(in.Sessions) == 0 {
		return nil, nil, refuse("name at least one session")
	}
	// Held before the first read of the rows: a report decided after that read would tell what the answer tells. And
	// before an older wait of the same call lets go: a report it held must not slip out between the two.
	s.holdReports(in.Sessions)
	leave := func() {}
	handed := false
	defer func() {
		if !handed {
			s.releaseReports(ctx, in.Sessions, nil)
			leave()
		}
	}()
	if in.Wait != "" {
		var ok bool
		if leave, ok = s.enterWait(ctx, waitKey{caller: caller.ID, wait: in.Wait}, in.Created); !ok {
			return nil, nil, context.Canceled
		}
	}
	out, seen, err := s.childWaitLoop(ctx, caller, in)
	if err != nil {
		return nil, nil, err
	}
	handed = true
	return out, func(delivered bool) {
		defer leave()
		// Dropped while its reply was on the way (enterWait): the call asked again, so it never got this answer.
		if !delivered || ctx.Err() != nil {
			seen = nil
		}
		// Before the holds go: a newer report waits behind them and is never withdrawn.
		if len(seen) > 0 {
			s.withdrawReports(ctx, reqID, caller.ID, slices.Sorted(maps.Keys(seen)))
		}
		s.releaseReports(ctx, in.Sessions, seen)
	}, nil
}

// waitKey names one wait_for_sessions call: the session calling and the id its tool server gave the call.
type waitKey struct{ caller, wait string }

// runningWait is a child.wait under way (Service.waits).
type runningWait struct {
	created time.Time     // its request's
	drop    func()        // drops its request (control.DropOf)
	done    chan struct{} // closed once its holds are gone
}

// enterWait registers the child.wait ctx is the run of as the one running for key. An older one of the same call is
// dropped, and enterWait returns once that one let its holds go: the tool server asks again only after it lost the
// connection, and flowd's own drop of the older request may never reach Flow (a flowd restart forgets it), which
// would hold the sessions' reports to that wait's timeout. leave, called once this wait's holds are gone, ends the
// entry.
//
// Not ok: the one running is of a newer request, so this one is dropped itself. flowd sends its open requests again
// on every new stream, an outdated one too, and Flow decides them in no particular order.
func (s *Service) enterWait(ctx context.Context, key waitKey, created time.Time) (leave func(), ok bool) {
	w := &runningWait{created: created, drop: control.DropOf(ctx), done: make(chan struct{})}
	s.mu.Lock()
	old := s.waits[key]
	if old != nil && !created.IsZero() && old.created.After(created) {
		s.mu.Unlock()
		w.drop()
		return func() {}, false
	}
	if s.waits == nil {
		s.waits = map[waitKey]*runningWait{}
	}
	s.waits[key] = w
	s.mu.Unlock()
	if old != nil {
		old.drop()
		select {
		case <-old.done:
		case <-ctx.Done():
		}
	}
	return func() {
		s.mu.Lock()
		if s.waits[key] == w {
			delete(s.waits, key)
		}
		s.mu.Unlock()
		close(w.done)
	}, true
}

// withdrawReports drops from parent's queue the reports of children still waiting there (decided while no wait ran,
// behind an open turn, an owner question say): the wait reqID answered told their state, or the end reqID ended the
// child. One command for all, under every child's report lock (sorted, as report takes one: no lock cycle), so a
// report being sent right now is queued first and none is sent before the withdraw. No session lock may be held: a
// report holding its lock takes the child's and the parent's. Sent as CommandIfRunning: a stopped sandbox is not started; a host that
// is down is started held and stopped again, as for any removal, so the queue does not drain first. A failure is
// logged; the reports then arrive late.
//
// Not closed for a wait: the answer reaches the agent first (only a delivered one may withdraw), so a turn that ends
// within that round trip still delivers the queued report.
func (s *Service) withdrawReports(ctx context.Context, reqID, parent string, children []string) {
	for _, id := range children {
		defer s.Lock("report-" + id)()
	}
	sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportSendTimeout)
	defer cancel()
	if _, _, err := s.CommandIfRunning(sendCtx, parent, "withdraw-"+reqID, event.CmdReportWithdraw,
		event.ReportWithdraw{Sessions: children}); err != nil {
		s.Log.Warn("withdrawing queued reports", "parent", parent, "sessions", children, logging.Err(err))
	}
}

// holdReports counts a hold on each named session's report (waitHolds); releaseReports ends it.
func (s *Service) holdReports(ids []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waitHolds == nil {
		s.waitHolds = map[string]int{}
	}
	for _, id := range ids {
		s.waitHolds[id]++
	}
}

// releaseReports marks each session of seen reported up to its seq, then drops the caller's holds on ids and wakes
// the reports: one held goes out now. A failed mark is logged; the report then tells the state once more.
func (s *Service) releaseReports(ctx context.Context, ids []string, seen map[string]int64) {
	for id, seq := range seen {
		if err := s.Store.MarkReported(context.WithoutCancel(ctx), id, seq); err != nil {
			s.Log.Warn("marking a session told", "session", id, logging.Err(err))
		}
	}
	s.mu.Lock()
	for _, id := range ids {
		if s.waitHolds[id]--; s.waitHolds[id] <= 0 {
			delete(s.waitHolds, id)
		}
	}
	s.mu.Unlock()
	s.kickReports()
}

// childWaitLoop is childWait's wait: the answer, and the StatusSeq of each named session ready in it as read for it.
// The timeout counts from the request's creation in flowd, as flowd's hold (630 s) does: a request sent again after a
// Flow restart is older than its dispatch, and counted from the dispatch its answer would come after flowd told the
// caller busy. Past already, it answers after one look.
func (s *Service) childWaitLoop(ctx context.Context, caller Session, in flowdproto.ChildWait) (
	[]flowdproto.ChildInfo, map[string]int64, error) {
	timeout := in.TimeoutSeconds
	if timeout <= 0 || timeout > childWaitMax {
		timeout = childWaitMax
	}
	startedAt := time.Now()
	end := startedAt
	if !in.Created.IsZero() && in.Created.Before(startedAt) {
		end = in.Created
	}
	end = end.Add(time.Duration(timeout) * time.Second)
	// Subscribed before the first read: a change between the read and the subscription is not missed.
	var updates <-chan apitypes.AppEvent
	if s.Hub != nil {
		if ch, unsubscribe, ok := s.Hub.Subscribe(""); ok {
			defer unsubscribe()
			updates = ch
		}
	}
	for _, id := range in.Sessions {
		if _, err := s.childTarget(ctx, caller, id); err != nil {
			return nil, nil, err
		}
	}
	deadline := time.NewTimer(time.Until(end))
	defer deadline.Stop()
	tick := time.NewTicker(cmp.Or(s.childWaitTick, childWaitTick))
	defer tick.Stop()
	last := map[string]flowdproto.ChildInfo{}
	var out []flowdproto.ChildInfo
	var seen map[string]int64
	for {
		infos, ready, readySeqs, err := s.childLook(ctx, in.Sessions, last)
		if err != nil {
			return nil, nil, err
		}
		out, seen = infos, readySeqs
		if ready > 0 && (in.Any || ready == len(in.Sessions)) {
			break
		}
		if time.Until(end) <= 0 || !waitChange(ctx, deadline.C, tick.C, updates, in.Sessions) {
			break
		}
	}
	s.recordChildWait(ctx, caller, startedAt)
	return out, seen, nil
}

// waitChange waits until one of the sessions may have changed (a session.updated of one, the tick): true; or until
// the deadline or ctx's end: false.
func waitChange(ctx context.Context, deadline, tick <-chan time.Time, updates <-chan apitypes.AppEvent,
	ids []string) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-deadline:
			return false
		case <-tick:
			return true
		case e, ok := <-updates:
			if !ok {
				updates = nil // the hub closed: the tick alone
				continue
			}
			if slices.Contains(ids, e.SessionID) {
				return true
			}
		}
	}
}

// childLook reads the named sessions: their info, in order, how many are ready, and the StatusSeq of each ready one
// with a row. last holds each one's info as last read, for a session deleted since.
func (s *Service) childLook(ctx context.Context, ids []string, last map[string]flowdproto.ChildInfo) (
	[]flowdproto.ChildInfo, int, map[string]int64, error) {
	quiet := cmp.Or(s.doneQuiet, doneQuiet)
	now := s.now()
	out := make([]flowdproto.ChildInfo, 0, len(ids))
	ready := 0
	seqs := map[string]int64{}
	var api flowdproto.API
	warmed := false
	warm := func() flowdproto.API {
		if !warmed {
			warmed = true
			if a, err := s.Sandboxes.Warm(ctx); err == nil {
				api = a
			}
		}
		return api
	}
	for _, id := range ids {
		se, err := s.Store.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			ready++
			info, ok := last[id]
			if !ok {
				info = flowdproto.ChildInfo{Session: id, Repos: []string{}}
			}
			out = append(out, info)
			continue
		}
		if err != nil {
			return nil, 0, nil, err
		}
		info, err := s.childInfo(ctx, se)
		if err != nil {
			return nil, 0, nil, err
		}
		rowReady := childReady(se, now, quiet)
		lagging := rowReady && !over(se) &&
			(se.Status == string(event.SessionStatusFailed) || se.Status == string(event.SessionStatusDone)) &&
			s.childLagging(ctx, se, warm)
		switch {
		case rowReady && !lagging:
			ready++
			seqs[id] = se.StatusSeq
		case lagging:
			info.Status = event.SessionStatusWorking
			info.LastText = ""
		case se.Status == string(event.SessionStatusWorking) || se.Status == string(event.SessionStatusQueued):
			info.LastText = "" // the open turn's text so far is no result
		}
		last[id] = info
		out = append(out, info)
	}
	return out, ready, seqs, nil
}

// childLagging reports whether a finished child's host is ahead of its row: after a send_message the row reads done or
// failed until the follower has mirrored the new turn. The host logs message.user and turn.started before the command
// returns, so its LastSeq is above the row's until the mirror catches up; a unit still activating without hello is on
// its way to that. A command under way counts as ahead too, and covers the start phase (hostForCommand and
// commandHeldLocked set the mark before the host starts), so a running host that does not answer is not ahead; a hung
// host would otherwise hold the wait to its timeout.
func (s *Service) childLagging(ctx context.Context, se Session, warm func() flowdproto.API) bool {
	if s.isSending(se.ID) {
		return true
	}
	api := warm()
	if api == nil {
		return false
	}
	st, err := api.Session(ctx, se.ID)
	if err != nil || !st.Unit.Running() {
		return false
	}
	if st.Unit == flowdproto.UnitActivating && !st.Hello {
		return true
	}
	return st.LastSeq > se.LastSeq
}

// childReady reports whether a parent waiting on the session wakes up for it: archived, ended, failed, waiting for the
// owner, or done for at least quiet (a queued message starts the next turn within it).
func childReady(se Session, now time.Time, quiet time.Duration) bool {
	switch {
	case over(se):
		return true
	case se.Status == string(event.SessionStatusFailed) || waitsForOwner(se.Status):
		return true
	case se.Status == string(event.SessionStatusDone):
		return !now.Before(se.StatusAt.Add(quiet))
	}
	return false
}

// recordChildWait records a finished child.wait; a failure is logged.
func (s *Service) recordChildWait(ctx context.Context, caller Session, startedAt time.Time) {
	if s.RecordWait == nil {
		return
	}
	id := caller.ID
	if err := s.RecordWait(context.WithoutCancel(ctx), metering.Wait{SessionID: &id, ProjectID: caller.ProjectID,
		Reason: metering.WaitStartedSessions, StartedAt: startedAt, EndedAt: time.Now()}); err != nil {
		s.partLog("control").Warn("recording a wait", "session", caller.ID, logging.Err(err))
	}
}
