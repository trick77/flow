package ideas

import (
	"net/http"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
)

// API implements httpapi.Ideas.
type API struct{ Service *Service }

var _ httpapi.Ideas = (*API)(nil)

func view(i Idea) apitypes.Idea {
	return apitypes.Idea{ID: i.ID, ProjectID: i.ProjectID, Text: i.Text, CreatedAt: i.CreatedAt, DoneAt: i.DoneAt}
}

// update is IdeaUpdate as sent: pointers, so an absent field stays (the generated type's plain bool cannot tell an
// absent done from false).
type update struct {
	Text *string `json:"text"`
	Done *bool   `json:"done"`
}

// ListProjectIdeas implements httpapi.Ideas: open and done, newest first.
func (a *API) ListProjectIdeas(w http.ResponseWriter, r *http.Request) {
	list, err := a.Service.List(r.Context(), r.PathValue("projectId"))
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out := make([]apitypes.Idea, 0, len(list))
	for _, i := range list {
		out = append(out, view(i))
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// CreateProjectIdea implements httpapi.Ideas.
func (a *API) CreateProjectIdea(w http.ResponseWriter, r *http.Request) {
	var in apitypes.IdeaCreate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	i, err := a.Service.Create(r.Context(), r.PathValue("projectId"), in.Text)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusCreated, view(i))
}

// UpdateIdea implements httpapi.Ideas.
func (a *API) UpdateIdea(w http.ResponseWriter, r *http.Request) {
	var in update
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	i, err := a.Service.Update(r.Context(), r.PathValue("ideaId"), in.Text, in.Done)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, view(i))
}

// DeleteIdea implements httpapi.Ideas.
func (a *API) DeleteIdea(w http.ResponseWriter, r *http.Request) {
	if err := a.Service.Delete(r.Context(), r.PathValue("ideaId")); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
