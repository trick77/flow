package sessions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/deploy"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/versions"
)

// Deployer is what the deploy tools ask: the deploy servers (*deploy.Service). Flow talks to the agents; their
// tokens never reach a sandbox.
type Deployer interface {
	// Any reports whether a deploy server is registered.
	Any(ctx context.Context) (bool, error)
	Targets(ctx context.Context, projectID string) ([]deploy.ProjectTarget, []deploy.ServerView, error)
	// Targeted reports whether the project has a target on a server, kept a short while (deploy's targetedTTL);
	// an error when that cannot be known.
	Targeted(ctx context.Context, projectID string) (bool, error)
	// Deploy starts a deploy; requestID makes it idempotent (the same id answers the run it started).
	Deploy(ctx context.Context, projectID, server, composeProject, service, expectVersion, requestID string) (
		deploy.ServerInfo, deploy.Run, error)
	Status(ctx context.Context, server, id string) (deploy.ServerInfo, deploy.Run, error)
}

const (
	// deployWait is how long a deploy request follows the run it started before it answers "running", counted from
	// the request's creation in flowd: within the hold flowd gives a request from then (300 s), with room for the
	// start and the last status call.
	deployWait = 280 * time.Second
	// deployPoll is the wait between two status calls.
	deployPoll = 2 * time.Second
	// deployBound ends a status call still out after deployWait, from the same start: the answer must reach flowd
	// within its hold.
	deployBound = 295 * time.Second
	// deployLogLines and deployLogBytes are how much of a failed run's log the answer carries, from its end.
	deployLogLines = 20
	deployLogBytes = 4 << 10
	// deployLineBytes caps one log line; deployFieldBytes any other string an agent sent.
	deployLineBytes  = 400
	deployFieldBytes = 200
	// deployAnswerBytes is what a whole answer stays under.
	deployAnswerBytes = 8 << 10
)

const (
	deployNoServer = "no deploy server is registered"
	deployNoTarget = "no target of this project runs on a deploy server"
	// deployStillRuns names both tools: a session keeps the tool server its host started with, and an older one's
	// has no deploy_status, only a deploy that takes server and id.
	deployStillRuns = "still running: read the result with deploy_status (server and id), or deploy with server and " +
		"id where that tool is missing"
)

// deployOffered reports whether the tool server of a session no session started offers deploy: a deploy server is
// registered. A failed read offers none; the start goes on.
func (s *Service) deployOffered(ctx context.Context) bool {
	if s.Deploy == nil {
		return false
	}
	ok, err := s.Deploy.Any(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.partLog("deploy").Warn("reading the deploy servers", logging.Err(err))
		}
		return false
	}
	return ok
}

// deployTargetWait bounds deployTargeted: Spec runs on every message's ensureHost (flowd reads the spec only when it
// starts the host, but Flow cannot tell without asking), and a deploy server that does not answer must not hold the
// send for the inventory's full askTimeout. The lookup goes on behind it and answers the next start.
const deployTargetWait = 3 * time.Second

// deployTargeted reports whether a project has a target on a registered deploy server, as deploy_status's target
// list reads them (deployTargets): only then may the owner's go reach a deploy (SessionSpec.DeployTarget). A server
// that cannot be asked counts as none, as does a failed read.
func (s *Service) deployTargeted(ctx context.Context, projectID string) bool {
	ctx, cancel := context.WithTimeout(ctx, deployTargetWait)
	defer cancel()
	ok, err := s.Deploy.Targeted(ctx, projectID)
	if err != nil {
		if ctx.Err() == nil {
			s.partLog("deploy").Warn("reading the project's targets", "project", projectID, logging.Err(err))
		}
		return false
	}
	return ok
}

// controlDeploy decides a deploy request: only a session that no session started deploys (childCaller).
func (s *Service) controlDeploy(ctx context.Context, r flowdproto.ControlRequest) (any, error) {
	if s.Deploy == nil {
		return nil, apitypes.Fail(apitypes.ErrorCodeNotImplemented, "this Flow deploys nothing")
	}
	caller, err := s.childCaller(ctx, r.Session)
	if err != nil {
		return nil, err
	}
	if rowKind(caller) == apitypes.SessionKindSpec {
		return nil, apitypes.Fail(apitypes.ErrorCodeForbidden, "a spec session deploys nothing")
	}
	var in flowdproto.Deploy
	if err := decodeData(r.Data, &in); err != nil {
		return nil, err
	}
	text, err := s.deploy(ctx, r, caller, in)
	if err != nil {
		return nil, err
	}
	return flowdproto.DeployReply{Text: text}, nil
}

// deploy is the answer to request r of caller's, which the tools deploy and deploy_status both send: a run's status
// (ID; deploy_status), a deploy followed to its end or for deployWait (Project or Service; deploy), else the
// project's targets (deploy_status).
func (s *Service) deploy(ctx context.Context, r flowdproto.ControlRequest, caller Session, in flowdproto.Deploy) (
	string, error) {
	switch {
	case in.ID != "":
		if in.Server == "" {
			return "", refuse("name the server of run %s", in.ID)
		}
		sv, run, err := s.Deploy.Status(ctx, in.Server, in.ID)
		if err != nil {
			return "", s.deployErr(ctx, in.Server, err)
		}
		s.signalDeployed(ctx, caller, run, false)
		return runText(sv, run, in), nil
	case in.Project != "" || in.Service != "":
		var missing []string
		for _, f := range []struct{ name, v string }{{"server", in.Server}, {"project", in.Project},
			{"service", in.Service}} {
			if f.v == "" {
				missing = append(missing, f.name)
			}
		}
		if len(missing) > 0 {
			return "", refuse("a deploy needs server, project and service; missing: %s", strings.Join(missing, ", "))
		}
		return s.deployAndWait(ctx, r, caller, in)
	}
	return s.deployTargets(ctx, caller)
}

// deployAndWait starts the deploy and polls its run every deployPoll until it ended or deployWait passed, both
// counted from r's creation in flowd (flowd's hold counts from there; a request sent again after a Flow restart is
// older than its dispatch). The start carries r's id: a request sent again attaches to the run its first send
// started. A failed status call is tried again at the next poll (the agent may be restarting, the network away); one
// that cannot pass by trying again (pollFinal) ends the wait. A run answered with a status call failing still
// carries its id. A deploy of a signal session that ended in StateDone is told on (SignalDeployed), as is a later
// status read of the run it started here.
func (s *Service) deployAndWait(ctx context.Context, r flowdproto.ControlRequest, caller Session,
	in flowdproto.Deploy) (string, error) {
	start := time.Now()
	if !r.Created.IsZero() && r.Created.Before(start) {
		start = r.Created
	}
	sv, run, err := s.Deploy.Deploy(ctx, caller.ProjectID, in.Server, in.Project, in.Service, in.Version, r.ID)
	if err != nil {
		return "", s.deployErr(ctx, in.Server, err)
	}
	server := cmp.Or(sv.ID, in.Server)
	s.startedDeploy(ctx, caller, OwnDeploy{RunID: run.ID, Server: server, Project: in.Project, Service: in.Service,
		Version: in.Version})
	bounded, cancel := context.WithDeadline(ctx, start.Add(deployBound))
	defer cancel()
	unreadable := func(err error) string {
		first, rest, _ := strings.Cut(runText(sv, run, in), "\n")
		return answer([]string{first, "status unreadable: " + agentErr(err), rest})
	}
	var last error // the last status call's error, nil once one passed
	for !run.Ended() && time.Since(start) < deployWait {
		t := time.NewTimer(deployPoll)
		select {
		case <-ctx.Done():
			t.Stop()
			return "", ctx.Err()
		case <-t.C:
		}
		_, next, err := s.Deploy.Status(bounded, server, run.ID)
		switch {
		case ctx.Err() != nil:
			return "", ctx.Err()
		case err != nil && bounded.Err() != nil:
			return runText(sv, run, in), nil // out of time: running
		case err != nil:
			s.partLog("deploy").Warn("reading a run", "server", sv.Name, "run_id", run.ID, logging.Err(err))
			if pollFinal(err) {
				return unreadable(err), nil
			}
			last = err
			continue
		}
		run, last = next, nil
	}
	if last != nil {
		return unreadable(last), nil
	}
	s.signalDeployed(ctx, caller, run, true)
	return runText(sv, run, in), nil
}

// signalDeployed tells the signals area of a signal session's deploy that ended in StateDone (SignalDeployed). Only
// a run the session's own deploy request started counts: one deployAndWait followed to its end (own), and one its
// status call read done when this session started it, by its id or as its target's last run (signalListed).
func (s *Service) signalDeployed(ctx context.Context, caller Session, run deploy.Run, own bool) {
	if s.SignalDeployed == nil || caller.SignalTargetID == nil || !run.Ended() || run.State != deploy.StateDone {
		return
	}
	if !own && !slices.ContainsFunc(s.ownDeploys(ctx, caller.ID), func(d OwnDeploy) bool { return d.RunID == run.ID }) {
		return
	}
	s.SignalDeployed(ctx, caller.ID)
}

// signalListed tells the signals area what the list of targets (`deploy_status` without arguments) proves of a signal
// session's own runs: one that is its target's last run and done, as when Flow deployed itself and restarted under
// the call, or a failed one whose target turned out healthy (healthyAnyway). A target's last run that is somebody
// else's, or an older signal's, proves nothing.
func (s *Service) signalListed(ctx context.Context, caller Session, targets []deploy.ProjectTarget) {
	if s.SignalDeployed == nil || caller.SignalTargetID == nil {
		return
	}
	own := s.ownDeploys(ctx, caller.ID)
	for _, pt := range targets {
		i := slices.IndexFunc(own, func(d OwnDeploy) bool {
			return d.Server == pt.Server.ID && d.Project == pt.Target.Project && d.Service == pt.Target.Service
		})
		if i < 0 {
			continue
		}
		last := pt.Target.LastDeploy
		if last != nil && last.ID == own[i].RunID && last.State == deploy.StateDone || s.healthyAnyway(ctx, pt, own[i]) {
			s.SignalDeployed(ctx, caller.ID)
		}
	}
}

// healthyAnyway reports whether d, a session's latest run for target pt, failed and the target turns out healthy on
// what d asked for or on a newer release (versions.Reached), whoever's run is the target's last. The same rule as the
// course's listedHealthy: only a passed health check proves it. The run is read for its state and the version before
// it; one that cannot be read proves nothing.
func (s *Service) healthyAnyway(ctx context.Context, pt deploy.ProjectTarget, d OwnDeploy) bool {
	t := pt.Target
	if !t.Deployable || t.State != "running" || t.Health != "healthy" ||
		!versions.Same(t.Version, d.Version) && !versions.Newer(t.Version, d.Version) {
		return false
	}
	_, run, err := s.Deploy.Status(ctx, pt.Server.ID, d.RunID)
	if err != nil {
		if ctx.Err() == nil {
			s.partLog("deploy").Warn("reading a run", "server", pt.Server.Name, "run_id", d.RunID, logging.Err(err))
		}
		return false
	}
	return run.Ended() && run.State != deploy.StateDone && versions.Reached(d.Version, run.Before.Version, t.Version)
}

// ownDeploys lists the runs session's own deploy requests started, the last first; none when they cannot be read: a
// run that may not have been this session's marks nothing.
func (s *Service) ownDeploys(ctx context.Context, sessionID string) []OwnDeploy {
	own, err := s.Store.Deploys(ctx, sessionID)
	if err != nil && ctx.Err() == nil {
		s.partLog("deploy").Error("reading a session's own runs", "session", sessionID, logging.Err(err))
	}
	return own
}

// startedDeploy records that caller's own deploy request started d, so a later read of that run counts as its deploy
// (signalDeployed, signalListed). Signal sessions alone are kept. The run is under way whatever ctx does: a shutdown
// right after the start (Flow deploying itself) must not lose it.
func (s *Service) startedDeploy(ctx context.Context, caller Session, d OwnDeploy) {
	if caller.SignalTargetID == nil || d.RunID == "" {
		return
	}
	if err := s.Store.AddDeploy(context.WithoutCancel(ctx), caller.ID, d); err != nil {
		s.partLog("deploy").Error("recording a session's own run", "session", caller.ID, "run_id", d.RunID, logging.Err(err))
	}
}

// forgetDeploys drops the runs remembered for a session that was archived or ended: no run of it marks anything later.
// A deleted session's go with its row.
func (s *Service) forgetDeploys(ctx context.Context, sessionID string) {
	if err := s.Store.DropDeploys(ctx, sessionID); err != nil {
		s.partLog("deploy").Warn("forgetting a session's own runs", "session", sessionID, logging.Err(err))
	}
}

// pollFinal reports whether a failed status call fails the same when tried again: the token refused or unreadable,
// the run unknown. Anything else (unreachable, a timeout, a 5xx) may pass at the next poll.
func pollFinal(err error) bool {
	return errors.Is(err, deploy.ErrUnauthorized) || errors.Is(err, deploy.ErrNotFound) ||
		errors.Is(err, deploy.ErrTokenUnreadable)
}

// deployTargets lists the targets of caller's project, then the servers that could not be asked (by their error code).
func (s *Service) deployTargets(ctx context.Context, caller Session) (string, error) {
	targets, failed, err := s.Deploy.Targets(ctx, caller.ProjectID)
	if err != nil {
		return "", err
	}
	if len(targets) == 0 && len(failed) == 0 {
		registered, err := s.Deploy.Any(ctx)
		if err != nil {
			return "", err
		}
		if !registered {
			return deployNoServer, nil
		}
		return deployNoTarget, nil
	}
	s.signalListed(ctx, caller, targets)
	lines := make([]string, 0, len(targets)+len(failed))
	for _, pt := range targets {
		t := pt.Target
		// Image, version and run id stay one word each: the course reads the line (course's listedTarget).
		l := fmt.Sprintf("%s %s/%s %s version=%s %s", pt.Server.Name, word(t.Project), word(t.Service), field(t.Image),
			field(t.Version), word(t.State))
		if t.Health != "" {
			l += "/" + word(t.Health)
		}
		if !t.Deployable {
			l += " not deployable: " + word(t.Reason)
		}
		if t.LastDeploy != nil {
			l += " last deploy " + field(t.LastDeploy.ID) + " " + word(t.LastDeploy.State)
		}
		lines = append(lines, l)
	}
	for _, v := range failed {
		lines = append(lines, v.Server.Name+": "+word(v.Error))
	}
	return answer(lines), nil
}

// runText renders a run: its first line `deploy <id> <state> <server> <project>/<service>[ <before> -> <after>]`,
// which the session's course reads, state "running" until the run ended, then the agent's done or failed (an ended
// run in a state Flow does not know reads failed, with a line naming the agent's state); then its error, on failed
// the end of its log, while running how to read the result.
func runText(sv deploy.ServerInfo, run deploy.Run, in flowdproto.Deploy) string {
	state, other := "running", ""
	if run.Ended() {
		switch run.State {
		case deploy.StateDone, deploy.StateFailed:
			state = run.State
		default:
			state, other = deploy.StateFailed, cmp.Or(word(run.State), "?")
		}
	}
	l := fmt.Sprintf("deploy %s %s %s %s/%s", field(run.ID), state, word(cmp.Or(sv.Name, in.Server)),
		word(cmp.Or(run.Project, in.Project)), word(cmp.Or(run.Service, in.Service)))
	if run.Before.Version != "" || run.After.Version != "" {
		l += " " + field(run.Before.Version) + " -> " + field(run.After.Version)
	}
	lines := []string{l}
	if other != "" {
		lines = append(lines, "state: "+other)
	}
	if run.Error != "" {
		lines = append(lines, "error: "+word(run.Error))
	}
	switch {
	case !run.Ended():
		lines = append(lines, deployStillRuns)
	case state == deploy.StateFailed:
		lines = append(lines, logTail(run.Log)...)
	}
	return answer(lines)
}

// clip cuts s to at most n bytes at a rune boundary, "…" marking the cut; invalid UTF-8 goes.
func clip(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= n {
		return s
	}
	const cut = "…"
	return apitypes.CutBytes(s, n-len(cut)) + cut
}

// breaks turns every line break an agent may send (CR LF, a lone CR, LF) into LF.
var breaks = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// word is a string an agent sent, as one line of the answer: its line breaks become spaces, at most deployFieldBytes.
func word(s string) string {
	return clip(strings.TrimSpace(strings.ReplaceAll(breaks.Replace(s), "\n", " ")), deployFieldBytes)
}

// field is a word that must stay one in the first line the course reads (a run id, a version): its whitespace
// becomes _, empty is ?.
func field(s string) string {
	return cmp.Or(strings.Join(strings.Fields(word(s)), "_"), "?")
}

// logTail is the end of a run's log: its last deployLogLines lines, each at most deployLineBytes, deployLogBytes in
// all.
func logTail(log string) []string {
	all := strings.Split(strings.TrimRight(breaks.Replace(log), "\n \t"), "\n")
	if len(all) == 1 && strings.TrimSpace(all[0]) == "" {
		return nil
	}
	var out []string
	size := 0
	for i := len(all) - 1; i >= 0 && len(out) < deployLogLines; i-- {
		l := clip(all[i], deployLineBytes)
		if size+len(l)+1 > deployLogBytes {
			break
		}
		size += len(l) + 1
		out = append(out, l)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// answer joins an answer's lines, keeping it under deployAnswerBytes: the lines that do not fit go, a last line
// counts them.
func answer(lines []string) string {
	const room = 64 // for the last line
	var b strings.Builder
	for i, l := range lines {
		if b.Len()+len(l)+1 > deployAnswerBytes-room {
			b.WriteString("… " + strconv.Itoa(len(lines)-i) + " more lines cut")
			break
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(l)
	}
	return b.String()
}

// deployErr is the refusal for a deploy server's error; one without a sentence of its own is logged.
func (s *Service) deployErr(ctx context.Context, server string, err error) error {
	var nd *deploy.NotDeployableError
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, deploy.ErrNoServer):
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "no deploy server "+word(server))
	case errors.Is(err, deploy.ErrNotYours):
		return apitypes.Fail(apitypes.ErrorCodeForbidden, "that target's image does not belong to this project")
	case errors.Is(err, deploy.ErrNotAgent):
		return apitypes.Fail(apitypes.ErrorCodeUpstream, "no deploy agent answers at that server's URL")
	case errors.Is(err, deploy.ErrNotFound):
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "no such target or run")
	case errors.Is(err, deploy.ErrBusy):
		return apitypes.Fail(apitypes.ErrorCodeConflict, "a deploy of that compose project is running")
	case errors.Is(err, deploy.ErrRequestIDTaken):
		return apitypes.Fail(apitypes.ErrorCodeConflict, "this request already started a deploy of another target")
	case errors.As(err, &nd):
		return apitypes.Fail(apitypes.ErrorCodeConflict, "not deployable: "+word(nd.Reason))
	case errors.Is(err, deploy.ErrTokenUnreadable):
		return apitypes.Fail(apitypes.ErrorCodeInternal, "the server's token is unreadable")
	}
	s.partLog("deploy").Warn("asking a deploy server", "server", server, logging.Err(err))
	return apitypes.Fail(apitypes.ErrorCodeUpstream, "the deploy server could not be asked; Flow's log has the details")
}

// agentErr is a failed status call in a few words.
func agentErr(err error) string {
	var se *deploy.StatusError
	var ue *url.Error
	switch {
	case errors.Is(err, deploy.ErrUnauthorized):
		return "token refused"
	case errors.Is(err, deploy.ErrNotFound):
		return "no such run"
	case errors.Is(err, deploy.ErrTokenUnreadable):
		return "the server's token is unreadable"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.As(err, &se):
		return fmt.Sprintf("answered %d", se.Code)
	case errors.As(err, &ue):
		return "unreachable"
	}
	return "unreadable answer"
}
