package deploy

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// API implements httpapi.Deploy.
type API struct{ Service *Service }

var _ httpapi.Deploy = (*API)(nil)

func serverView(s ServerInfo) apitypes.DeployServer {
	return apitypes.DeployServer{ID: s.ID, Name: s.Name, URL: s.URL, CreatedAt: s.CreatedAt}
}

func targetView(t Target) apitypes.DeployTarget {
	out := apitypes.DeployTarget{
		Project: t.Project, Service: t.Service, Container: t.Container, Replicas: t.Replicas, Image: t.Image,
		Digest: t.Digest, Version: t.Version, Revision: t.Revision, State: t.State, Health: t.Health,
		StartedAt: t.StartedAt, Deployable: t.Deployable, Reason: t.Reason,
	}
	if l := t.LastDeploy; l != nil {
		out.LastDeploy = &apitypes.DeployLast{ID: l.ID, State: l.State, EndedAt: l.EndedAt}
	}
	return out
}

// ListDeployServers implements httpapi.Deploy: every server, asked live.
func (a *API) ListDeployServers(w http.ResponseWriter, r *http.Request) {
	views, err := a.Service.Overview(r.Context())
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out := apitypes.DeployServers{Servers: make([]apitypes.DeployServerView, 0, len(views))}
	for _, v := range views {
		sv := apitypes.DeployServerView{Server: serverView(v.Server), Targets: []apitypes.DeployTarget{}, Error: v.Error}
		if inv := v.Inventory; inv != nil {
			sv.AgentVersion, sv.Host = inv.Version, inv.Host
			for _, t := range inv.Targets {
				sv.Targets = append(sv.Targets, targetView(t))
			}
		}
		out.Servers = append(out.Servers, sv)
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// CreateDeployServer implements httpapi.Deploy.
func (a *API) CreateDeployServer(w http.ResponseWriter, r *http.Request) {
	var in apitypes.DeployServerCreate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	s, err := a.Service.Add(r.Context(), in.Name, in.URL, in.Token)
	var ie *InvalidError
	switch {
	case errors.As(err, &ie):
		// The detail is the rule's code (Reason*), which the UI words; it never carries the token.
		httpapi.WriteError(w, &apitypes.Error{Code: apitypes.ErrorCodeInvalidRequest, Field: ie.Field, Detail: ie.Reason})
		return
	case errors.Is(err, ErrNameTaken):
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeConflict, ""))
		return
	case err != nil:
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, serverView(s))
}

// DeleteDeployServer implements httpapi.Deploy.
func (a *API) DeleteDeployServer(w http.ResponseWriter, r *http.Request) {
	ok, err := a.Service.Remove(r.Context(), r.PathValue("serverId"))
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if !ok {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, ""))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListDeployTargets implements httpapi.Deploy.
func (a *API) ListDeployTargets(w http.ResponseWriter, r *http.Request) {
	targets, failed, err := a.Service.Released(r.Context(), r.URL.Query().Get("projectId"))
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out := apitypes.DeployTargets{Targets: make([]apitypes.DeployProjectTarget, 0, len(targets)),
		Failed: make([]apitypes.DeployServerView, 0, len(failed))}
	for _, t := range targets {
		view := apitypes.DeployProjectTarget{ProjectID: t.ProjectID, Server: serverView(t.Server),
			Target: targetView(t.Target), Repo: t.Repo, Release: t.Release, Behind: t.Behind()}
		if !t.ReleasedAt.IsZero() {
			view.ReleasedAt = &t.ReleasedAt
		}
		out.Targets = append(out.Targets, view)
	}
	for _, v := range failed {
		out.Failed = append(out.Failed, apitypes.DeployServerView{Server: serverView(v.Server),
			Targets: []apitypes.DeployTarget{}, Error: v.Error})
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

func runView(r Run) apitypes.DeployRun {
	return apitypes.DeployRun{ID: r.ID, State: r.State, Ended: r.Ended(), Error: r.Error}
}

// StartDeploy implements httpapi.Deploy: the owner's own deploy, no session in it.
func (a *API) StartDeploy(w http.ResponseWriter, r *http.Request) {
	var in apitypes.DeployStart
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	for _, f := range []struct {
		name string
		ok   bool
	}{{"serverId", in.ServerID != ""}, {"project", in.Project != ""}, {"service", in.Service != ""},
		{"version", in.Version != ""}, {"requestId", validRequestID(in.RequestID)}} {
		if !f.ok {
			httpapi.WriteError(w, &apitypes.Error{Code: apitypes.ErrorCodeInvalidRequest, Field: f.name})
			return
		}
	}
	// The start goes on when the page is left: its answer is lost, the deploy is not.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), startWait)
	defer cancel()
	sv, run, err := a.Service.Deploy(ctx, r.PathValue("projectId"), in.ServerID, in.Project, in.Service, in.Version,
		in.RequestID)
	if err != nil {
		a.fail(w, in.ServerID, err)
		return
	}
	a.Service.log().Info("deploy started by the owner", "server", sv.Name, "project", in.Project, "service", in.Service,
		"version", in.Version, "run_id", run.ID)
	httpapi.WriteJSON(w, http.StatusAccepted, runView(run))
}

// startWait bounds a start: the inventory and the start itself, each a call to the agent.
const startWait = time.Minute

// GetDeployRun implements httpapi.Deploy.
func (a *API) GetDeployRun(w http.ResponseWriter, r *http.Request) {
	server := r.PathValue("serverId")
	_, run, err := a.Service.Status(r.Context(), server, r.PathValue("runId"))
	if err != nil {
		a.fail(w, server, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, runView(run))
}

// fail answers a deploy server's error; one the code does not tell apart is logged.
func (a *API) fail(w http.ResponseWriter, server string, err error) {
	var nd *NotDeployableError
	code, detail := apitypes.ErrorCodeUpstream, ""
	switch {
	case errors.Is(err, ErrNoServer), errors.Is(err, ErrNotFound):
		code = apitypes.ErrorCodeNotFound
	case errors.Is(err, ErrNotYours):
		code = apitypes.ErrorCodeForbidden
	case errors.As(err, &nd):
		code, detail = apitypes.ErrorCodeConflict, nd.Reason
	case errors.Is(err, ErrBusy), errors.Is(err, ErrRequestIDTaken):
		code = apitypes.ErrorCodeConflict
	case errors.Is(err, ErrTokenUnreadable):
		code = apitypes.ErrorCodeInternal
	default:
		a.Service.log().Warn("asking a deploy server", "server", server, logging.Err(err))
	}
	httpapi.WriteError(w, apitypes.Fail(code, detail))
}
