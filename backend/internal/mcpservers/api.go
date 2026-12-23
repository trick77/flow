package mcpservers

import (
	"context"
	"errors"
	"net/http"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// API implements httpapi.MCPServers.
type API struct {
	Service *Service
	// ProjectChanged tells the projects area a project's active servers changed, so its project.updated carries
	// the new mcpServerIds; nil: nobody.
	ProjectChanged func(ctx context.Context, projectID string)
	// SignalServer names the id of the server the signal settings chose, "" for none; nil: none.
	SignalServer func(ctx context.Context) string
}

var _ httpapi.MCPServers = (*API)(nil)

// signalServer is the hook's answer, "" without a hook.
func (a *API) signalServer(ctx context.Context) string {
	if a.SignalServer == nil {
		return ""
	}
	return a.SignalServer(ctx)
}

// serverView is v as the API answers it; signalID is the signal settings' server, "" for none.
func serverView(v View, signalID string) apitypes.McpServer {
	out := apitypes.McpServer{ID: v.ID, Name: v.Name, URL: v.URL,
		Headers:    make([]apitypes.McpServerHeader, 0, len(v.Headers)),
		ProjectIds: v.ProjectIDs, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
		SignalServer: signalID != "" && v.ID == signalID}
	if out.ProjectIds == nil {
		out.ProjectIds = []string{}
	}
	if ls := v.LastSeen; ls != nil {
		out.LastSeen = &apitypes.McpServerLastSeen{Status: apitypes.McpConnectionStatus(ls.Status), Error: ls.Error,
			SessionID: ls.SessionID, At: ls.At}
	}
	for _, h := range v.Headers {
		out.Headers = append(out.Headers, apitypes.McpServerHeader{Name: h.Name, Value: h.Value, Sensitive: h.Sensitive,
			ValueRedacted: h.ValueRedacted})
	}
	return out
}

func headerInputs(in []apitypes.McpServerHeaderInput) []HeaderInput {
	if in == nil {
		return nil
	}
	out := make([]HeaderInput, 0, len(in))
	for _, h := range in {
		out = append(out, HeaderInput{Name: h.Name, Value: h.Value, Sensitive: h.Sensitive})
	}
	return out
}

// writeError answers the service's errors: an InvalidError's detail is the rule's code, never a header value.
func writeError(w http.ResponseWriter, err error) {
	var ie *InvalidError
	switch {
	case errors.As(err, &ie):
		httpapi.WriteError(w, &apitypes.Error{Code: apitypes.ErrorCodeInvalidRequest, Field: ie.Field, Detail: ie.Reason})
	case errors.Is(err, ErrNameTaken):
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeConflict, ""))
	case errors.Is(err, ErrNotFound):
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, ""))
	default:
		httpapi.WriteError(w, err)
	}
}

func (a *API) changed(ctx context.Context, projectIDs ...string) {
	if a.ProjectChanged == nil {
		return
	}
	for _, p := range projectIDs {
		a.ProjectChanged(ctx, p)
	}
}

// ListMcpServers implements httpapi.MCPServers.
func (a *API) ListMcpServers(w http.ResponseWriter, r *http.Request) {
	list, err := a.Service.List(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	out := apitypes.McpServers{Servers: make([]apitypes.McpServer, 0, len(list))}
	signalID := a.signalServer(r.Context())
	for _, v := range list {
		out.Servers = append(out.Servers, serverView(v, signalID))
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// CreateMcpServer implements httpapi.MCPServers.
func (a *API) CreateMcpServer(w http.ResponseWriter, r *http.Request) {
	var in apitypes.McpServerCreate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	v, err := a.Service.Add(r.Context(), Input{Name: in.Name, URL: in.URL, Headers: headerInputs(in.Headers)})
	if err != nil {
		writeError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, serverView(v, a.signalServer(r.Context())))
}

// UpdateMcpServer implements httpapi.MCPServers. An absent name or url (empty) stays; absent headers (null) stay,
// an empty list removes them.
func (a *API) UpdateMcpServer(w http.ResponseWriter, r *http.Request) {
	var in apitypes.McpServerUpdate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	p := Patch{Headers: headerInputs(in.Headers)}
	if in.Name != "" {
		p.Name = &in.Name
	}
	if in.URL != "" {
		p.URL = &in.URL
	}
	v, err := a.Service.Update(r.Context(), r.PathValue("mcpServerId"), p)
	if err != nil {
		writeError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, serverView(v, a.signalServer(r.Context())))
}

// DeleteMcpServer implements httpapi.MCPServers.
func (a *API) DeleteMcpServer(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("mcpServerId")
	v, err := a.Service.Get(r.Context(), id)
	if err != nil {
		writeError(w, err)
		return
	}
	ok, err := a.Service.Delete(r.Context(), id)
	switch {
	case err != nil:
		writeError(w, err)
		return
	case !ok:
		writeError(w, ErrNotFound)
		return
	}
	a.changed(r.Context(), v.ProjectIDs...)
	w.WriteHeader(http.StatusNoContent)
}

// ActivateProjectMcpServer implements httpapi.MCPServers.
func (a *API) ActivateProjectMcpServer(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("projectId")
	if err := a.Service.Activate(r.Context(), projectID, r.PathValue("mcpServerId")); err != nil {
		writeError(w, err)
		return
	}
	a.changed(r.Context(), projectID)
	w.WriteHeader(http.StatusNoContent)
}

// DeactivateProjectMcpServer implements httpapi.MCPServers.
func (a *API) DeactivateProjectMcpServer(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("projectId")
	if err := a.Service.Deactivate(r.Context(), projectID, r.PathValue("mcpServerId")); err != nil {
		writeError(w, err)
		return
	}
	a.changed(r.Context(), projectID)
	w.WriteHeader(http.StatusNoContent)
}
