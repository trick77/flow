package sessions

import (
	"context"
	"errors"
	"net/http"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/redact"
)

// API implements httpapi.Sessions: list, create, get, update, mark seen, archive (and its check) and the agent
// catalog (the rest answer not_implemented).
type API struct {
	httpapi.NotImplemented
	Service *Service
	// Keys tells the catalog which Claude credential modes are stored; nil lists none.
	Keys Keys
	// ClaudeSignedIn tells the catalog whether the home volume holds a Claude login (sandboxes.Manager, from the
	// last flowd Hello); nil: never listed.
	ClaudeSignedIn func(context.Context) bool
}

// FromRequest is the session the request's sessionId path value names; ok false when it has answered the request
// already (not_found, or the store's error).
func (s *Service) FromRequest(w http.ResponseWriter, r *http.Request) (Session, bool) {
	se, err := s.Store.Get(r.Context(), r.PathValue("sessionId"))
	if errors.Is(err, ErrNotFound) {
		err = apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if err != nil {
		httpapi.WriteError(w, err)
		return se, false
	}
	return se, true
}

// ListSessions implements httpapi.Sessions.
func (a *API) ListSessions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	out, err := a.List(r.Context(), q.Get("projectId"), q.Get("archived") == "true")
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// List is the project's sessions with their summaries (every project when projectID is empty); the archived list
// leaves children out, here and not in Store.List: names and the archive cleanup need them there.
func (a *API) List(ctx context.Context, projectID string, archived bool) (apitypes.SessionList, error) {
	list, err := a.Service.Store.List(ctx, ListFilter{ProjectID: projectID, Archived: archived})
	if err != nil {
		return apitypes.SessionList{}, err
	}
	out := apitypes.SessionList{Items: []apitypes.SessionSummary{}}
	for _, se := range list {
		if archived && se.ParentID != nil {
			continue
		}
		sum, err := a.Service.Summary(ctx, se)
		if err != nil {
			return apitypes.SessionList{}, err
		}
		out.Items = append(out.Items, tokenSummary(ctx, sum))
	}
	return out, nil
}

// tokenSummary is sum as its reader gets it: the recap redacted for a token reader (httpapi.ViaToken), as the log it was
// written from is; the signed-in owner's browser keeps it as written.
func tokenSummary(ctx context.Context, sum apitypes.SessionSummary) apitypes.SessionSummary {
	if httpapi.ViaToken(ctx) {
		sum.Recap = redact.String(sum.Recap)
	}
	return sum
}

// GetSession implements httpapi.Sessions.
func (a *API) GetSession(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Service.FromRequest(w, r)
	if !ok {
		return
	}
	out, err := a.Service.Describe(r.Context(), se)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out.Summary = tokenSummary(r.Context(), out.Summary)
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// CreateSession implements httpapi.Sessions.
func (a *API) CreateSession(w http.ResponseWriter, r *http.Request) {
	var in apitypes.SessionCreate
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out, err := a.Service.Create(r.Context(), in)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	a.Service.Publish(r.Context(), out.Summary.ID)
	httpapi.WriteJSON(w, http.StatusCreated, out)
}

// UpdateSession implements httpapi.Sessions.
func (a *API) UpdateSession(w http.ResponseWriter, r *http.Request) {
	// Pointers for the flags, unlike the generated type's omitempty bools: an absent flag is no change, false clears.
	var in struct {
		Title   string                  `json:"title"`
		Model   string                  `json:"model"`
		Effort  apitypes.Effort         `json:"effort"`
		Mode    apitypes.PermissionMode `json:"mode"`
		Pinned  *bool                   `json:"pinned"`
		Settled *bool                   `json:"settled"`
	}
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	out, err := a.Service.Update(r.Context(), r.PathValue("sessionId"),
		apitypes.SessionUpdate{Title: in.Title, Model: in.Model, Effort: in.Effort, Mode: in.Mode},
		Flags{Pinned: in.Pinned, Settled: in.Settled})
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// MarkSessionSeen implements httpapi.Sessions.
func (a *API) MarkSessionSeen(w http.ResponseWriter, r *http.Request) {
	var in apitypes.SeenMark
	if err := httpapi.Decode(r, &in); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if err := a.Service.MarkSeen(r.Context(), r.PathValue("sessionId"), in.Seq); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ArchiveSession implements httpapi.Sessions.
func (a *API) ArchiveSession(w http.ResponseWriter, r *http.Request) {
	archive := a.Service.ArchiveUnlessLoss
	if r.URL.Query().Get("drop") == "true" {
		archive = a.Service.Archive
	}
	if err := archive(r.Context(), r.PathValue("sessionId")); err != nil {
		httpapi.WriteError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// CheckArchive implements httpapi.Sessions.
func (a *API) CheckArchive(w http.ResponseWriter, r *http.Request) {
	out, err := a.Service.CheckArchive(r.Context(), r.PathValue("sessionId"))
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// Recap is a session's recap with its entries, oldest first, from the database alone.
func (s *Service) Recap(ctx context.Context, se Session) (apitypes.SessionRecap, error) {
	rows, err := s.Store.RecapEntries(ctx, se.ID)
	if err != nil {
		return apitypes.SessionRecap{}, err
	}
	out := apitypes.SessionRecap{Recap: se.Recap, UpdatedAt: se.RecapAt, Entries: []apitypes.RecapEntry{}}
	for _, e := range rows {
		out.Entries = append(out.Entries, apitypes.RecapEntry{FromSeq: e.FromSeq, ToSeq: e.ToSeq, Text: e.Text,
			CreatedAt: e.CreatedAt})
	}
	return out, nil
}

// GetSessionRecap implements httpapi.Sessions.
func (a *API) GetSessionRecap(w http.ResponseWriter, r *http.Request) {
	se, ok := a.Service.FromRequest(w, r)
	if !ok {
		return
	}
	out, err := a.Service.Recap(r.Context(), se)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	if httpapi.ViaToken(r.Context()) { // as tokenSummary
		out.Recap = redact.String(out.Recap)
		for i := range out.Entries {
			out.Entries[i].Text = redact.String(out.Entries[i].Text)
		}
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}
