package deploy

import (
	"errors"
	"net/http"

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
