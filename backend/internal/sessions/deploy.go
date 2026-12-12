package sessions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/deploy"
	"github.com/trick77/flow/internal/flowdproto"
)

// Deployer is what the deploy tool asks: the deploy servers (*deploy.Service). Flow talks to the agents; their
// tokens never reach a sandbox.
type Deployer interface {
	// Any reports whether a deploy server is registered.
	Any(ctx context.Context) (bool, error)
	Targets(ctx context.Context, projectID string) ([]deploy.ProjectTarget, []deploy.ServerView, error)
	Deploy(ctx context.Context, projectID, server, composeProject, service, expectVersion string) (deploy.ServerInfo,
		deploy.Run, error)
	Status(ctx context.Context, server, id string) (deploy.ServerInfo, deploy.Run, error)
}

const (
	// deployWait is how long a deploy request follows the run it started before it answers "running": within the
	// hold flowd and the tool server give a deploy (300 s), with room for the start and the last status call.
	deployWait = 280 * time.Second
	// deployPoll is the wait between two status calls.
	deployPoll = 2 * time.Second
	// deployBound ends a status call still out after deployWait: the answer must reach flowd within its hold.
	deployBound = 295 * time.Second
	// deployLogLines is how much of a failed run's log the answer carries, from its end.
	deployLogLines = 20
)

const (
	deployNoServer  = "no deploy server is registered"
	deployNoTarget  = "no target of this project runs on a deploy server"
	deployStillRuns = "still running: call deploy with server and id to read the result"
)

// deployOffered reports whether an orchestrator's tool server offers deploy: a deploy server is registered. A failed
// read offers none; the start goes on.
func (s *Service) deployOffered(ctx context.Context) bool {
	if s.Deploy == nil {
		return false
	}
	ok, err := s.Deploy.Any(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("deploy: reading the deploy servers", "err", err)
		}
		return false
	}
	return ok
}

// controlDeploy decides a deploy request: only an orchestrator session that no session started deploys.
func (s *Service) controlDeploy(ctx context.Context, r flowdproto.ControlRequest) (any, error) {
	if s.Deploy == nil {
		return nil, apitypes.Fail(apitypes.ErrorCodeNotImplemented, "this Flow deploys nothing")
	}
	caller, err := s.childCaller(ctx, r.Session)
	if err != nil {
		return nil, err
	}
	if rowRole(caller) != apitypes.SessionRoleOrchestrator {
		return nil, apitypes.Fail(apitypes.ErrorCodeForbidden, "only an orchestrator deploys")
	}
	var in flowdproto.Deploy
	if err := decodeData(r.Data, &in); err != nil {
		return nil, err
	}
	text, err := s.deploy(ctx, caller.ProjectID, in)
	if err != nil {
		return nil, err
	}
	return flowdproto.DeployReply{Text: text}, nil
}

// deploy is the deploy tool's answer for a session of project projectID: a run's status (ID), a deploy followed to
// its end or for deployWait (Project or Service), else the project's targets.
func (s *Service) deploy(ctx context.Context, projectID string, in flowdproto.Deploy) (string, error) {
	switch {
	case in.ID != "":
		if in.Server == "" {
			return "", refuse("name the server of run %s", in.ID)
		}
		sv, run, err := s.Deploy.Status(ctx, in.Server, in.ID)
		if err != nil {
			return "", s.deployErr(ctx, in.Server, err)
		}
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
		return s.deployAndWait(ctx, projectID, in)
	}
	return s.deployTargets(ctx, projectID)
}

// deployAndWait starts the deploy and polls its run every deployPoll until it ended or deployWait passed. A status
// call that fails once the run started still answers its id.
func (s *Service) deployAndWait(ctx context.Context, projectID string, in flowdproto.Deploy) (string, error) {
	start := time.Now()
	sv, run, err := s.Deploy.Deploy(ctx, projectID, in.Server, in.Project, in.Service, in.Version)
	if err != nil {
		return "", s.deployErr(ctx, in.Server, err)
	}
	server := cmp.Or(sv.ID, in.Server)
	bounded, cancel := context.WithDeadline(ctx, start.Add(deployBound))
	defer cancel()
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
			s.Log.Warn("deploy: reading a run", "server", sv.Name, "run", run.ID, "err", err)
			first, rest, _ := strings.Cut(runText(sv, run, in), "\n")
			return first + "\nstatus unreadable: " + agentErr(err) + "\n" + rest, nil
		}
		run = next
	}
	return runText(sv, run, in), nil
}

// deployTargets lists the project's targets, then the servers that could not be asked.
func (s *Service) deployTargets(ctx context.Context, projectID string) (string, error) {
	targets, failed, err := s.Deploy.Targets(ctx, projectID)
	if errors.Is(err, deploy.ErrNoServer) {
		return deployNoServer, nil
	}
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
	lines := make([]string, 0, len(targets)+len(failed))
	for _, pt := range targets {
		t := pt.Target
		l := fmt.Sprintf("%s %s/%s %s version=%s %s", pt.Server.Name, t.Project, t.Service, t.Image,
			cmp.Or(t.Version, "?"), t.State)
		if t.Health != "" {
			l += "/" + t.Health
		}
		if !t.Deployable {
			l += " not deployable: " + t.Reason
		}
		if t.LastDeploy != nil {
			l += " last deploy " + t.LastDeploy.ID + " " + t.LastDeploy.State
		}
		lines = append(lines, l)
	}
	for _, v := range failed {
		lines = append(lines, v.Server.Name+": "+v.Error)
	}
	return strings.Join(lines, "\n"), nil
}

// runText renders a run: its first line `deploy <id> <state> <server> <project>/<service>[ <before> -> <after>]`,
// which the session's course reads, state "running" until the run ended; then its error, on failed the end of its
// log, while running how to read the result.
func runText(sv deploy.ServerInfo, run deploy.Run, in flowdproto.Deploy) string {
	state := "running"
	if run.Ended() {
		state = run.State
	}
	l := fmt.Sprintf("deploy %s %s %s %s/%s", run.ID, state, cmp.Or(sv.Name, in.Server), cmp.Or(run.Project, in.Project),
		cmp.Or(run.Service, in.Service))
	if run.Before.Version != "" || run.After.Version != "" {
		l += " " + cmp.Or(run.Before.Version, "?") + " -> " + cmp.Or(run.After.Version, "?")
	}
	lines := []string{l}
	if run.Error != "" {
		lines = append(lines, "error: "+run.Error)
	}
	switch {
	case !run.Ended():
		lines = append(lines, deployStillRuns)
	case run.State == deploy.StateFailed && strings.TrimSpace(run.Log) != "":
		log := strings.Split(strings.TrimRight(run.Log, "\n"), "\n")
		lines = append(lines, log[max(0, len(log)-deployLogLines):]...)
	}
	return strings.Join(lines, "\n")
}

// deployErr is the refusal for a deploy server's error; one without a sentence of its own is logged.
func (s *Service) deployErr(ctx context.Context, server string, err error) error {
	var nd *deploy.NotDeployableError
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, deploy.ErrNoServer):
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "no deploy server "+server)
	case errors.Is(err, deploy.ErrNotYours):
		return apitypes.Fail(apitypes.ErrorCodeForbidden, "that target's image does not belong to this project")
	case errors.Is(err, deploy.ErrNotFound):
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "no such target or run")
	case errors.Is(err, deploy.ErrBusy):
		return apitypes.Fail(apitypes.ErrorCodeConflict, "a deploy of that compose project is running")
	case errors.As(err, &nd):
		return apitypes.Fail(apitypes.ErrorCodeConflict, "not deployable: "+nd.Reason)
	case errors.Is(err, deploy.ErrTokenUnreadable):
		return apitypes.Fail(apitypes.ErrorCodeInternal, "the server's token is unreadable")
	}
	s.Log.Warn("deploy: asking a deploy server", "server", server, "err", err)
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
